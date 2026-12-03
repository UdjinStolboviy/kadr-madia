package audio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

// Config configures the ffmpeg audio engine.
type Config struct {
	FFmpeg  string // default "ffmpeg"
	FFprobe string // default "ffprobe"
	Nice    bool   // lower CPU priority of children
	// TimeoutPerMediaSecond bounds one ffmpeg pass to duration*value+MinTimeout
	// (default 0.5 s per second of audio plus 60 s).
	TimeoutPerMediaSecond time.Duration
	MinTimeout            time.Duration
	ProbeTimeout          time.Duration
}

// FFmpeg is the ffmpeg/ffprobe implementation of Engine.
type FFmpeg struct {
	cfg  Config
	opus bool
	aac  bool
	flac bool
}

// New checks that ffmpeg and ffprobe are installed and lists the encoders.
func New(cfg Config) (*FFmpeg, error) {
	if cfg.FFmpeg == "" {
		cfg.FFmpeg = "ffmpeg"
	}
	if cfg.FFprobe == "" {
		cfg.FFprobe = "ffprobe"
	}
	if cfg.TimeoutPerMediaSecond <= 0 {
		cfg.TimeoutPerMediaSecond = 500 * time.Millisecond
	}
	if cfg.MinTimeout <= 0 {
		cfg.MinTimeout = time.Minute
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = 20 * time.Second
	}
	for _, b := range []string{cfg.FFmpeg, cfg.FFprobe} {
		if _, err := exec.LookPath(b); err != nil {
			return nil, fmt.Errorf("%s not found: %w", b, err)
		}
	}
	e := &FFmpeg{cfg: cfg}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, cfg.FFmpeg, "-hide_banner", "-encoders").Output(); err == nil {
		s := string(out)
		e.opus = strings.Contains(s, "libopus")
		e.aac = strings.Contains(s, " aac ")
		e.flac = strings.Contains(s, " flac ")
	}
	return e, nil
}

// Encoders reports which audio encoders ffmpeg offers.
func (e *FFmpeg) Encoders() (opus, aac, flac bool) { return e.opus, e.aac, e.flac }

// ───────────── analysis ─────────────

// analysis is the result of the single analysis pass.
type analysis struct {
	loud     *Loudness
	measured loudnormMeasured
	midDb    float64 // RMS level of the mid signal (stereo sources)
	sideDb   float64 // RMS level of the side signal
	hasMid   bool
	peaks    []byte // peak per 40 ms window, 0–255 (sqrt scale)
}

type loudnormMeasured struct {
	I, TP, LRA, Thresh, Offset float64
	ok                         bool
}

const (
	peakRate   = 8000 // Hz of the PCM stream used for the waveform
	peakWindow = 320  // samples per window = 40 ms
)

var (
	reLoudKey = func(key string) *regexp.Regexp {
		return regexp.MustCompile(`"` + key + `"\s*:\s*"?(-?[0-9.]+|-inf|inf|nan)"?`)
	}
	reInputI      = reLoudKey("input_i")
	reInputTP     = reLoudKey("input_tp")
	reInputLRA    = reLoudKey("input_lra")
	reInputThresh = reLoudKey("input_thresh")
	reTargetOff   = reLoudKey("target_offset")
	reChannel     = regexp.MustCompile(`Channel: (\d+)`)
	reRMS         = regexp.MustCompile(`RMS level dB: (-?[0-9.]+|-inf|inf|nan)`)
)

func (e *FFmpeg) timeoutFor(durationSec float64) time.Duration {
	t := time.Duration(durationSec*float64(e.cfg.TimeoutPerMediaSecond)) + e.cfg.MinTimeout
	if t < e.cfg.MinTimeout {
		t = e.cfg.MinTimeout
	}
	return t
}

// analyze runs one decode pass that measures loudness (loudnorm), mid/side
// energy (astats) and streams 8 kHz mono PCM for the waveform.
func (e *FFmpeg) analyze(ctx context.Context, src SourceInfo) (*analysis, error) {
	stereo := src.Channels >= 2
	// Branches: a = loudness, b = mid/side (stereo only), c = waveform PCM.
	// Multichannel sources are downmixed to stereo first.
	pre := "[0:a:0]"
	if src.Channels > 2 {
		pre += "aformat=channel_layouts=stereo,"
	}
	var fg string
	if stereo {
		fg = pre + "asplit=3[a][b][c];" +
			"[a]loudnorm=I=-16:TP=-1.5:LRA=11:print_format=json[la];[la]anullsink;" +
			"[b]pan=stereo|c0=0.5*c0+0.5*c1|c1=0.5*c0-0.5*c1,astats=measure_overall=none:measure_perchannel=RMS_level[ms];[ms]anullsink;" +
			"[c]aresample=" + strconv.Itoa(peakRate) + ",aformat=sample_fmts=s16:channel_layouts=mono[pcm]"
	} else {
		fg = pre + "asplit=2[a][c];" +
			"[a]loudnorm=I=-16:TP=-1.5:LRA=11:print_format=json[la];[la]anullsink;" +
			"[c]aresample=" + strconv.Itoa(peakRate) + ",aformat=sample_fmts=s16:channel_layouts=mono[pcm]"
	}
	args := []string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "info", "-protocol_whitelist", protocolWhitelist,
		"-format_whitelist", formatWhitelist, "-i", src.Path, "-vn", "-sn", "-dn", "-filter_complex", fg,
		"-map", "[pcm]", "-f", "s16le", "pipe:1"}
	tctx, cancel := context.WithTimeout(ctx, e.timeoutFor(src.DurationSec))
	defer cancel()
	cmd := e.command(tctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, &Error{Code: CodeEngineFailure, Detail: "ffmpeg failed to start", Retryable: true, Err: err}
	}
	peaks, rerr := readPeaks(stdout)
	werr := cmd.Wait()
	if werr != nil || rerr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if tctx.Err() != nil {
			return nil, &Error{Code: CodeTimeout, Detail: "audio analysis timed out", Retryable: true, Err: werr}
		}
		return nil, classify("audio analysis failed", stderr.String(), firstErr(werr, rerr))
	}
	a := &analysis{peaks: peaks}
	log := stderr.String()
	a.loud, a.measured = parseLoudnorm(log)
	if stereo {
		a.midDb, a.sideDb, a.hasMid = parseMidSide(log)
	}
	return a, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// readPeaks consumes s16le mono PCM and returns the peak of every window.
func readPeaks(r io.Reader) ([]byte, error) {
	var peaks []byte
	buf := make([]byte, 64<<10)
	var carry []byte
	var cur int
	n := 0
	flush := func() {
		v := math.Sqrt(float64(cur) / 32768)
		peaks = append(peaks, byte(math.Round(255*math.Min(v, 1))))
		cur, n = 0, 0
	}
	for {
		k, err := r.Read(buf)
		data := buf[:k]
		if len(carry) > 0 {
			data = append(carry, data...)
			carry = nil
		}
		i := 0
		for ; i+1 < len(data); i += 2 {
			s := int(int16(uint16(data[i]) | uint16(data[i+1])<<8))
			if s < 0 {
				s = -s
			}
			if s > cur {
				cur = s
			}
			n++
			if n == peakWindow {
				flush()
			}
		}
		if i < len(data) {
			carry = append([]byte(nil), data[i:]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return peaks, err
		}
	}
	if n > 0 {
		flush()
	}
	return peaks, nil
}

func parseFloat(s string) (float64, bool) {
	switch s {
	case "-inf":
		return math.Inf(-1), true
	case "inf":
		return math.Inf(1), true
	case "nan", "":
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func lastMatch(re *regexp.Regexp, s string) (float64, bool) {
	ms := re.FindAllStringSubmatch(s, -1)
	if len(ms) == 0 {
		return 0, false
	}
	return parseFloat(ms[len(ms)-1][1])
}

func parseLoudnorm(log string) (*Loudness, loudnormMeasured) {
	i, ok1 := lastMatch(reInputI, log)
	tp, ok2 := lastMatch(reInputTP, log)
	lra, ok3 := lastMatch(reInputLRA, log)
	if !ok1 || !ok2 || !ok3 {
		return nil, loudnormMeasured{}
	}
	th, ok4 := lastMatch(reInputThresh, log)
	off, ok5 := lastMatch(reTargetOff, log)
	m := loudnormMeasured{I: i, TP: tp, LRA: lra, Thresh: th, Offset: off, ok: ok4 && ok5 && !math.IsInf(i, 0) && !math.IsInf(th, 0)}
	l := &Loudness{IntegratedLUFS: round2(i), TruePeakDb: round2(tp), LRA: round2(lra)}
	if math.IsInf(i, 0) {
		l.IntegratedLUFS = -70
	}
	if math.IsInf(tp, 0) {
		l.TruePeakDb = -70
	}
	return l, m
}

// parseMidSide returns the RMS levels (dB) of the mid and side channels
// printed by astats at the end of the pass.
func parseMidSide(log string) (mid, side float64, ok bool) {
	lines := strings.Split(log, "\n")
	cur := 0
	got := map[int]float64{}
	for _, ln := range lines {
		if m := reChannel.FindStringSubmatch(ln); m != nil {
			cur, _ = strconv.Atoi(m[1])
			continue
		}
		if m := reRMS.FindStringSubmatch(ln); m != nil && cur > 0 {
			if f, ok := parseFloat(m[1]); ok {
				got[cur] = f
			}
		}
	}
	mid, ok1 := got[1]
	side, ok2 := got[2]
	return mid, side, ok1 && ok2
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// ───────────── running ffmpeg ─────────────

func (e *FFmpeg) command(ctx context.Context, args ...string) *exec.Cmd {
	if e.cfg.Nice {
		return exec.CommandContext(ctx, "nice", append([]string{"-n", "10", e.cfg.FFmpeg}, args...)...)
	}
	return exec.CommandContext(ctx, e.cfg.FFmpeg, args...)
}

// classify turns an ffmpeg failure into an engine error.
func classify(detail, stderr string, err error) error {
	msg := strings.TrimSpace(stderr)
	if len(msg) > 800 {
		msg = msg[len(msg)-800:]
	}
	code, retry := CodeCorrupt, false
	if strings.Contains(msg, "No such file") || strings.Contains(msg, "Cannot allocate memory") || strings.Contains(msg, "signal") || strings.Contains(msg, "No space left") {
		code, retry = CodeEngineFailure, true
	}
	if msg == "" && err != nil {
		msg = err.Error()
	}
	return &Error{Code: code, Detail: detail, Retryable: retry, Err: errors.New(msg)}
}

type runResult struct{ cpu time.Duration }

// run executes ffmpeg and reports progress (0–100 of the pass) from -progress.
func (e *FFmpeg) run(ctx context.Context, args []string, durationSec float64, progress func(int)) (runResult, error) {
	tctx, cancel := context.WithTimeout(ctx, e.timeoutFor(durationSec))
	defer cancel()
	args = append([]string{"-hide_banner", "-nostdin", "-y", "-nostats", "-loglevel", "error", "-protocol_whitelist", protocolWhitelist}, args...)
	cmd := e.command(tctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return runResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return runResult{}, &Error{Code: CodeEngineFailure, Detail: "ffmpeg failed to start", Retryable: true, Err: err}
	}
	last := -1
	buf := make([]byte, 4096)
	var line []byte
	for {
		n, rerr := stdout.Read(buf)
		for _, c := range buf[:n] {
			if c != '\n' {
				line = append(line, c)
				continue
			}
			k, v, ok := strings.Cut(string(line), "=")
			line = line[:0]
			if !ok || progress == nil || durationSec <= 0 || (k != "out_time_us" && k != "out_time_ms") {
				continue
			}
			us, perr := strconv.ParseInt(v, 10, 64)
			if perr != nil {
				continue
			}
			pct := int(float64(us) / 1e6 / durationSec * 100)
			if pct > 99 {
				pct = 99
			}
			if pct > last && pct >= 0 {
				last = pct
				progress(pct)
			}
		}
		if rerr != nil {
			break
		}
	}
	werr := cmd.Wait()
	var res runResult
	if cmd.ProcessState != nil {
		res.cpu = cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	}
	if werr != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if tctx.Err() != nil {
			return res, &Error{Code: CodeTimeout, Detail: "audio encode timed out", Retryable: true, Err: werr}
		}
		return res, classify("ffmpeg failed", stderr.String(), werr)
	}
	return res, nil
}

// ───────────── Process ─────────────

// Tolerances of the passthrough rule.
const (
	passthroughBitrateSlack        = 1.05 // source may exceed the target by 5 %
	passthroughLoudnessToleranceLU = 4.0
	lossyBitrateFactor             = 0.8
)

// Process implements Engine.
func (e *FFmpeg) Process(ctx context.Context, src SourceInfo, p preset.AudioParams, workDir string, progress func(int)) (*Output, error) {
	if progress == nil {
		progress = func(int) {}
	}
	for _, o := range p.Outputs {
		switch o.Codec {
		case preset.AudioCodecOpus:
			if !e.opus {
				return nil, &Error{Code: CodeEngineFailure, Detail: "ffmpeg has no libopus encoder", Retryable: true}
			}
		case preset.AudioCodecAAC:
			if !e.aac {
				return nil, &Error{Code: CodeEngineFailure, Detail: "ffmpeg has no aac encoder", Retryable: true}
			}
		case preset.AudioCodecFLAC:
			if !e.flac {
				return nil, &Error{Code: CodeEngineFailure, Detail: "ffmpeg has no flac encoder", Retryable: true}
			}
		}
	}
	started := time.Now()
	progress(1)
	an, err := e.analyze(ctx, src)
	if err != nil {
		return nil, err
	}
	progress(20)

	out := &Output{DurationMs: int64(math.Round(src.DurationSec * 1000))}
	nearMono := an.isNearMono(p.NearMonoThresholdDb)
	out.Analysis = Analysis{
		Source:   SourceFacts{Codec: src.Codec, Bitrate: src.Bitrate, Channels: src.Channels, SampleRate: src.SampleRate, Lossless: src.Lossless},
		Loudness: an.loud, NearMono: nearMono, Tags: nil, Chapters: nil,
	}
	if p.Tags == preset.AudioTagsMusic {
		out.Analysis.Tags = src.Tags
		out.Analysis.Chapters = src.Chapters
	}
	wantMono := false
	switch p.Channels {
	case preset.AudioChannelsMono:
		wantMono = true
	case preset.AudioChannelsStereo, preset.AudioChannelsSource:
	default: // auto
		wantMono = src.Channels == 1 || nearMono
	}

	var cpu time.Duration
	var cpuMu = &cpu
	for i, o := range p.Outputs {
		base := 20 + 75*i/len(p.Outputs)
		span := 75 / len(p.Outputs)
		rep := func(pct int) { progress(base + pct*span/100) }
		r, usedCPU, decision, err := e.produce(ctx, src, p, o, an, wantMono, workDir, rep)
		if err != nil {
			return nil, err
		}
		*cpuMu += usedCPU
		out.Renditions = append(out.Renditions, *r)
		if o.Name == "main" {
			out.Analysis.Decision = decision
			if decision == DecisionEncoded && p.Loudness.Mode == preset.AudioLoudnessNormalize && an.measured.ok && o.Codec != preset.AudioCodecFLAC {
				t := p.Loudness.TargetLUFS
				out.Analysis.Loudness.NormalizedTo = &t
			}
		}
		out.Analysis.Outputs = append(out.Analysis.Outputs, OutputFacts{Name: r.Name, Format: r.Format, Codec: r.Codec,
			Bitrate: r.Bitrate, Channels: r.Channels, SampleRate: r.SampleRate, Encoder: r.Encoder})
	}
	if p.Waveform != nil && len(an.peaks) > 0 {
		path := filepath.Join(workDir, "waveform.json")
		bins, preview := downsamplePeaks(an.peaks, p.Waveform.Bins), downsamplePeaks(an.peaks, p.Waveform.PreviewBins)
		doc := map[string]any{"version": 1, "duration_ms": out.DurationMs, "bins": len(bins), "peaks": bins}
		b, _ := json.Marshal(doc)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
		out.WaveformPath = path
		out.Analysis.WaveformPreview = preview
	}
	if p.Cover != nil && src.CoverStream >= 0 {
		path := filepath.Join(workDir, "cover.png")
		if _, err := e.run(ctx, []string{"-format_whitelist", formatWhitelist, "-i", src.Path, "-map", "0:" + strconv.Itoa(src.CoverStream), "-frames:v", "1", path}, 0, nil); err == nil {
			if st, serr := os.Stat(path); serr == nil && st.Size() > 0 {
				out.CoverPath = path
			}
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		} // a broken cover never fails the audio
	}
	out.CPUMillis = cpu.Milliseconds()
	if out.CPUMillis == 0 {
		out.CPUMillis = time.Since(started).Milliseconds()
	}
	progress(100)
	return out, nil
}

// isNearMono reports whether the side signal is at least |thresholdDb| dB
// below the mid signal. Silence (no mid energy) is never near-mono: there is
// nothing to save.
func (a *analysis) isNearMono(thresholdDb float64) bool {
	if thresholdDb == 0 {
		thresholdDb = -40
	}
	if !a.hasMid || math.IsInf(a.midDb, 0) || math.IsNaN(a.midDb) || a.midDb < -80 {
		return false
	}
	return a.sideDb-a.midDb <= thresholdDb
}

// downsamplePeaks max-pools peaks into n bins (fewer when there are fewer windows).
func downsamplePeaks(peaks []byte, n int) []int {
	if n <= 0 || len(peaks) == 0 {
		return nil
	}
	if n > len(peaks) {
		n = len(peaks)
	}
	out := make([]int, n)
	for i := 0; i < n; i++ {
		lo, hi := i*len(peaks)/n, (i+1)*len(peaks)/n
		if hi <= lo {
			hi = lo + 1
		}
		m := 0
		for _, v := range peaks[lo:hi] {
			if int(v) > m {
				m = int(v)
			}
		}
		out[i] = m
	}
	return out
}
