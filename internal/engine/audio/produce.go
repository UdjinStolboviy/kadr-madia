package audio

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

// spec is the resolved encoding of one output after the size rules.
type spec struct {
	codec       string // opus | aac | flac
	container   string // webm | ogg | m4a | flac
	bitrate     int64  // effective bits per second (lossy)
	target      int64  // the preset's nominal bitrate for this channel layout
	channels    int
	sampleRate  int // 0 = keep
	application string
	level       int
	fallback    bool // FLAC requested for a lossy source: Opus instead
}

// remuxFor maps a source codec to the container it is stored in unchanged
// and the codec label, or "" when it cannot be stored as is.
func remuxFor(codec string) (container, label string) {
	switch codec {
	case "opus":
		return "webm", "opus"
	case "aac":
		return "m4a", "aac"
	case "mp3":
		return "mp3", "mp3"
	case "vorbis":
		return "ogg", "vorbis"
	case "flac":
		return "flac", "flac"
	}
	return "", ""
}

func capChannels(n int) int {
	if n > 2 {
		return 2
	}
	if n < 1 {
		return 1
	}
	return n
}

// plan resolves the effective encoding of output o (docs §2.2 rules 2, 3, 6).
func plan(src SourceInfo, p preset.AudioParams, o preset.AudioOutput, wantMono bool) spec {
	sp := spec{codec: o.Codec, container: o.Container, application: o.Application, level: o.Compression}
	if o.Codec == preset.AudioCodecFLAC {
		if src.Lossless {
			sp.channels = src.Channels
			if wantMono && p.Channels == preset.AudioChannelsMono {
				sp.channels = 1
			}
			return sp
		}
		// Rule 6: a lossy source is never turned into FLAC. Passthrough is
		// tried by the caller; otherwise a transparent Opus is stored.
		sp = spec{codec: preset.AudioCodecOpus, container: "webm", application: "audio", fallback: true}
		o = preset.AudioOutput{Name: o.Name, Codec: preset.AudioCodecOpus, Bitrate: "128k", MonoBitrate: "64k", MinBitrate: "32k"}
	}
	sp.channels = capChannels(src.Channels)
	if wantMono {
		sp.channels = 1
	}
	if sp.codec == preset.AudioCodecOpus && sp.application == "" {
		sp.application = "audio"
	}
	target := preset.ParseBitrate(o.Bitrate)
	if sp.channels == 1 {
		if mb := preset.ParseBitrate(o.MonoBitrate); mb > 0 {
			target = mb
		} else {
			target /= 2
		}
	}
	floor := preset.ParseBitrate(o.MinBitrate)
	if floor == 0 {
		floor = 8_000
		if sp.codec == preset.AudioCodecAAC {
			floor = 32_000
		}
	}
	eff := target
	if !src.Lossless && src.Bitrate > 0 {
		cap := int64(float64(src.Bitrate) * lossyBitrateFactor * float64(sp.channels) / float64(capChannels(src.Channels)))
		if cap < eff {
			eff = cap
		}
	}
	if eff < floor {
		eff = floor
	}
	if eff > target && target >= floor {
		eff = target
	}
	sp.bitrate = eff
	sp.target = target
	switch sp.codec {
	case preset.AudioCodecOpus:
		sp.sampleRate = 48000
	case preset.AudioCodecAAC:
		sp.sampleRate = src.SampleRate
		if sp.sampleRate > 48000 {
			sp.sampleRate = 48000
		}
		if sp.sampleRate < 8000 {
			sp.sampleRate = 8000
		}
	}
	return sp
}

func ext(container string) string {
	if container == "mp3" {
		return "mp3"
	}
	return container
}

func formatFor(container string) string { return container }

// produce creates one rendition and reports the decision taken for it.
func (e *FFmpeg) produce(ctx context.Context, src SourceInfo, p preset.AudioParams, o preset.AudioOutput, an *analysis, wantMono bool, workDir string, rep func(int)) (*Rendition, time.Duration, string, error) {
	sp := plan(src, p, o, wantMono)
	srcAudioBytes := src.Bytes
	if src.HasVideo && src.Bitrate > 0 {
		srcAudioBytes = int64(float64(src.Bitrate) * src.DurationSec / 8)
	}
	tags := tagArgs(p, src)

	// Rule 4: passthrough.
	if p.Passthrough && e.canPassthrough(src, p, o, sp, an) {
		cont, label := remuxFor(src.Codec)
		r, cpu, err := e.remux(ctx, src, o.Name, cont, label, workDir, tags, p, rep)
		if err == nil {
			return r, cpu, DecisionPassthrough, nil
		}
		if ctx.Err() != nil {
			return nil, cpu, "", err
		}
		// A remux that fails (odd container) falls back to encoding.
	}
	// Rule 6 fallback without Opus bytes to save: lossy source + FLAC preset
	// stores the source as is when it is already a playable codec.
	if sp.fallback && p.Passthrough {
		if cont, label := remuxFor(src.Codec); cont != "" && !src.Lossless {
			if r, cpu, err := e.remux(ctx, src, o.Name, cont, label, workDir, tags, p, rep); err == nil {
				return r, cpu, DecisionPassthrough, nil
			} else if ctx.Err() != nil {
				return nil, cpu, "", err
			}
		}
	}

	r, cpu, err := e.encode(ctx, src, p, o, sp, an, workDir, tags, true, rep)
	if err != nil {
		return nil, cpu, "", err
	}
	// Rule 5: keep the smaller file.
	if p.MinSavingsPercent > 0 && o.Name == "main" && !src.Lossless && sp.codec != preset.AudioCodecFLAC {
		limit := float64(srcAudioBytes) * float64(100-p.MinSavingsPercent) / 100
		if cont, label := remuxFor(src.Codec); cont != "" && float64(r.Bytes) > limit {
			if rr, c2, rerr := e.remux(ctx, src, o.Name, cont, label, workDir, tags, p, func(int) {}); rerr == nil {
				_ = os.Remove(r.Path)
				return rr, cpu + c2, DecisionNoSavings, nil
			} else if ctx.Err() != nil {
				return nil, cpu, "", rerr
			}
		}
	}
	return r, cpu, DecisionEncoded, nil
}

// canPassthrough implements rule 4: same codec, bitrate not above the
// target, no channel change and loudness already within tolerance.
func (e *FFmpeg) canPassthrough(src SourceInfo, p preset.AudioParams, o preset.AudioOutput, sp spec, an *analysis) bool {
	if sp.fallback {
		return false // handled separately (rule 6)
	}
	cont, _ := remuxFor(src.Codec)
	if cont == "" || src.Codec != o.Codec {
		return false
	}
	if o.Codec == preset.AudioCodecOpus && o.Container == "ogg" && cont == "webm" {
		cont = "ogg"
	}
	if src.Channels > 2 || capChannels(src.Channels) != sp.channels {
		return false
	}
	if o.Codec != preset.AudioCodecFLAC {
		if src.Bitrate <= 0 || float64(src.Bitrate) > float64(sp.target)*passthroughBitrateSlack {
			return false
		}
		if src.SampleRate != 48000 && o.Codec == preset.AudioCodecOpus && src.Codec != "opus" {
			return false
		}
	} else if !src.Lossless {
		return false
	}
	if p.Loudness.Mode == preset.AudioLoudnessNormalize && o.Codec != preset.AudioCodecFLAC {
		if an.loud == nil || math.Abs(an.loud.IntegratedLUFS-p.Loudness.TargetLUFS) > passthroughLoudnessToleranceLU ||
			an.loud.TruePeakDb > p.Loudness.TruePeakDb+0.5 {
			return false
		}
	}
	return true
}

func tagArgs(p preset.AudioParams, src SourceInfo) []string {
	if p.Tags != preset.AudioTagsMusic || len(src.Tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(src.Tags))
	for k := range src.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		name := k
		if k == "year" {
			name = "date"
		}
		args = append(args, "-metadata", name+"="+src.Tags[k])
	}
	return args
}

func chapterArg(p preset.AudioParams, src SourceInfo, container string) string {
	if p.Tags == preset.AudioTagsMusic && len(src.Chapters) > 0 && (container == "webm" || container == "m4a") {
		return "0"
	}
	return "-1"
}

func containerArgs(container string) []string {
	switch container {
	case "webm":
		return []string{"-f", "webm", "-cues_to_front", "1"}
	case "ogg":
		return []string{"-f", "ogg"}
	case "m4a":
		return []string{"-f", "mp4", "-movflags", "+faststart"}
	case "flac":
		return []string{"-f", "flac"}
	case "mp3":
		return []string{"-f", "mp3", "-write_id3v2", "1", "-id3v2_version", "3"}
	}
	return nil
}

// remux copies the audio stream unchanged into a clean container.
func (e *FFmpeg) remux(ctx context.Context, src SourceInfo, name, container, label, workDir string, tags []string, p preset.AudioParams, rep func(int)) (*Rendition, time.Duration, error) {
	path := filepath.Join(workDir, name+"."+ext(container))
	args := []string{"-format_whitelist", formatWhitelist, "-i", src.Path, "-map", "0:a:0", "-vn", "-sn", "-dn", "-map_metadata", "-1",
		"-map_chapters", chapterArg(p, src, container), "-c:a", "copy", "-fflags", "+bitexact", "-flags:a", "+bitexact"}
	args = append(args, tags...)
	args = append(args, containerArgs(container)...)
	args = append(args, "-progress", "pipe:1", path)
	res, err := e.run(ctx, args, src.DurationSec, rep)
	if err != nil {
		_ = os.Remove(path)
		return nil, res.cpu, err
	}
	r, err := e.describe(ctx, path, name, container, label, "copy")
	return r, res.cpu, err
}

// describe measures a finished file.
func (e *FFmpeg) describe(ctx context.Context, path, name, container, codec, encoder string) (*Rendition, error) {
	st, err := os.Stat(path)
	if err != nil || st.Size() == 0 {
		return nil, &Error{Code: CodeEngineFailure, Detail: "ffmpeg produced no output", Retryable: true, Err: err}
	}
	info, err := e.Probe(ctx, path, preset.AudioLimits{})
	if err != nil {
		return nil, &Error{Code: CodeEngineFailure, Detail: "output failed verification", Retryable: true, Err: err}
	}
	r := &Rendition{Name: name, Format: formatFor(container), Codec: codec, Path: path, Bytes: st.Size(), Channels: info.Channels,
		SampleRate: info.SampleRate, Encoder: encoder}
	if info.DurationSec > 0 {
		r.Bitrate = int64(float64(st.Size()) * 8 / info.DurationSec)
	}
	return r, nil
}

// encode runs one encoding pass; a pass with silence trimming that leaves
// (almost) nothing is repeated without trimming.
func (e *FFmpeg) encode(ctx context.Context, src SourceInfo, p preset.AudioParams, o preset.AudioOutput, sp spec, an *analysis, workDir string, tags []string, allowTrim bool, rep func(int)) (*Rendition, time.Duration, error) {
	lossy := sp.codec != preset.AudioCodecFLAC
	path := filepath.Join(workDir, o.Name+"."+ext(sp.container))
	var filters []string
	switch {
	case src.Channels > 2 && sp.channels == 1:
		filters = append(filters, "aformat=channel_layouts=mono")
	case src.Channels > 2 && sp.channels == 2 && lossy:
		filters = append(filters, "aformat=channel_layouts=stereo")
	case src.Channels == 2 && sp.channels == 1:
		filters = append(filters, "pan=mono|c0=0.5*c0+0.5*c1")
	}
	trimmed := false
	if lossy {
		if hp := p.Filters.HighpassHz; hp > 0 {
			filters = append(filters, fmt.Sprintf("highpass=f=%d", hp))
		}
		if t := p.Filters.TrimSilence; t != nil && allowTrim {
			sil := fmt.Sprintf("silenceremove=start_periods=1:start_threshold=%gdB:start_silence=%g:detection=peak", t.ThresholdDb, t.KeepSec)
			filters = append(filters, sil)
			if src.DurationSec <= 900 { // areverse buffers the whole stream
				filters = append(filters, "areverse", sil, "areverse")
			}
			trimmed = true
		}
		if p.Loudness.Mode == preset.AudioLoudnessNormalize && an.measured.ok {
			l := p.Loudness
			filters = append(filters, fmt.Sprintf("loudnorm=I=%g:TP=%g:LRA=%g:measured_I=%.2f:measured_TP=%.2f:measured_LRA=%.2f:measured_thresh=%.2f:offset=%.2f:linear=true",
				l.TargetLUFS, l.TruePeakDb, l.LRA, an.measured.I, an.measured.TP, an.measured.LRA, an.measured.Thresh, an.measured.Offset))
		}
	}
	args := []string{"-format_whitelist", formatWhitelist, "-i", src.Path, "-map", "0:a:0", "-vn", "-sn", "-dn", "-map_metadata", "-1",
		"-map_chapters", chapterArg(p, src, sp.container)}
	if len(filters) > 0 {
		args = append(args, "-af", strings.Join(filters, ","))
	}
	switch sp.codec {
	case preset.AudioCodecOpus:
		args = append(args, "-c:a", "libopus", "-b:a", strconv.FormatInt(sp.bitrate, 10), "-vbr", "constrained", "-compression_level", "10",
			"-application", sp.application, "-frame_duration", "20", "-ar", "48000", "-ac", strconv.Itoa(sp.channels))
	case preset.AudioCodecAAC:
		args = append(args, "-c:a", "aac", "-b:a", strconv.FormatInt(sp.bitrate, 10), "-ar", strconv.Itoa(sp.sampleRate), "-ac", strconv.Itoa(sp.channels))
	case preset.AudioCodecFLAC:
		args = append(args, "-c:a", "flac", "-compression_level", strconv.Itoa(orInt(sp.level, 8)))
		if sp.channels != src.Channels {
			args = append(args, "-ac", strconv.Itoa(sp.channels))
		}
	}
	args = append(args, "-fflags", "+bitexact", "-flags:a", "+bitexact")
	args = append(args, tags...)
	args = append(args, containerArgs(sp.container)...)
	args = append(args, "-progress", "pipe:1", path)
	res, err := e.run(ctx, args, src.DurationSec, rep)
	if err != nil {
		_ = os.Remove(path)
		return nil, res.cpu, err
	}
	r, err := e.describe(ctx, path, o.Name, sp.container, sp.codec, encoderName(sp.codec))
	if trimmed && (err != nil || r.Bytes < 200 || r.Bitrate <= 0) {
		// Silence trimming left (almost) nothing, e.g. the whole file is quiet:
		// encode again without it rather than store an empty file.
		if ctx.Err() != nil {
			return nil, res.cpu, ctx.Err()
		}
		_ = os.Remove(path)
		r2, cpu2, err2 := e.encode(ctx, src, p, o, sp, an, workDir, tags, false, rep)
		return r2, res.cpu + cpu2, err2
	}
	if err != nil {
		return nil, res.cpu, err
	}
	return r, res.cpu, nil
}

func encoderName(codec string) string {
	switch codec {
	case preset.AudioCodecOpus:
		return "libopus"
	case preset.AudioCodecAAC:
		return "aac"
	}
	return "flac"
}

func orInt(v, d int) int {
	if v == 0 {
		return d
	}
	return v
}
