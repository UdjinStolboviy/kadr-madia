package audio_test

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/engine/audio"
	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

func engine(t *testing.T) *audio.FFmpeg {
	t.Helper()
	e, err := audio.New(audio.Config{})
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	if opus, aac, flac := e.Encoders(); !opus || !aac || !flac {
		t.Skipf("ffmpeg lacks encoders: opus=%v aac=%v flac=%v", opus, aac, flac)
	}
	return e
}

// ff runs ffmpeg to build a fixture.
func ff(t *testing.T, args ...string) {
	t.Helper()
	full := append([]string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error"}, args...)
	if out, err := exec.Command("ffmpeg", full...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

// musicSrc is a stereo mix of two tones and pink noise (different per channel).
func musicSrc(secs int) []string {
	d := strconv.Itoa(secs)
	return []string{"-f", "lavfi", "-i", "sine=f=440:d=" + d + ":r=44100", "-f", "lavfi", "-i", "sine=f=660:d=" + d + ":r=44100",
		"-f", "lavfi", "-i", "anoisesrc=d=" + d + ":c=pink:a=0.15:r=44100", "-filter_complex",
		"[0:a][2:a]amix=inputs=2:normalize=0[l];[1:a][2:a]amix=inputs=2:normalize=0[r];[l][r]join=inputs=2:channel_layout=stereo"}
}

func fixture(t *testing.T, name string, secs int, extra ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	ff(t, append(append(musicSrc(secs), extra...), p)...)
	return p
}

func params(t *testing.T, slug string) preset.AudioParams {
	t.Helper()
	for _, d := range preset.DefaultPresets() {
		if d.Slug == slug {
			var p preset.AudioParams
			if err := json.Unmarshal(d.Params, &p); err != nil {
				t.Fatal(err)
			}
			if msg := p.Validate(); msg != "" {
				t.Fatalf("preset %s invalid: %s", slug, msg)
			}
			return p
		}
	}
	t.Fatalf("no preset %s", slug)
	return preset.AudioParams{}
}

func run(t *testing.T, e *audio.FFmpeg, src string, p preset.AudioParams) (*audio.Output, audio.SourceInfo) {
	t.Helper()
	ctx := context.Background()
	info, err := e.Probe(ctx, src, p.Limits)
	if err != nil {
		t.Fatalf("probe %s: %v", filepath.Base(src), err)
	}
	out, err := e.Process(ctx, info, p, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	return out, info
}

func main(t *testing.T, o *audio.Output) audio.Rendition {
	t.Helper()
	for _, r := range o.Renditions {
		if r.Name == "main" {
			return r
		}
	}
	t.Fatal("no main rendition")
	return audio.Rendition{}
}

func md5of(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error", "-i", path, "-map", "0:a:0", "-c:a", "pcm_s32le", "-f", "md5", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("md5 %s: %v\n%s", path, err, out)
	}
	return strings.TrimSpace(string(out))
}

func packetMD5(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error", "-i", path, "-map", "0:a:0", "-c", "copy", "-f", "md5", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("packet md5 %s: %v\n%s", path, err, out)
	}
	return strings.TrimSpace(string(out))
}

func tagsOf(t *testing.T, path string) map[string]string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Format  struct{ Tags map[string]string }   `json:"format"`
		Streams []struct{ Tags map[string]string } `json:"streams"`
	}
	_ = json.Unmarshal(out, &v)
	res := map[string]string{}
	for k, val := range v.Format.Tags {
		res[strings.ToLower(k)] = val
	}
	for _, s := range v.Streams {
		for k, val := range s.Tags {
			res[strings.ToLower(k)] = val
		}
	}
	return res
}

func TestProbeFormats(t *testing.T) {
	e := engine(t)
	dir := t.TempDir()
	cases := []struct {
		file, codec string
		args        []string
	}{
		{"a.wav", "pcm_s16le", nil},
		{"a.mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k"}},
		{"a.ogg", "opus", []string{"-c:a", "libopus", "-b:a", "64k"}},
		{"a.m4a", "aac", []string{"-c:a", "aac", "-b:a", "96k"}},
		{"a.flac", "flac", []string{"-c:a", "flac"}},
		{"a.aiff", "pcm_s16be", nil},
		{"a.caf", "pcm_s16be", nil},
		{"a.mka", "opus", []string{"-c:a", "libopus", "-b:a", "64k"}},
		{"a.webm", "opus", []string{"-c:a", "libopus", "-b:a", "64k"}},
	}
	for _, c := range cases {
		path := filepath.Join(dir, c.file)
		ff(t, append(append(musicSrc(2), c.args...), path)...)
		info, err := e.Probe(context.Background(), path, preset.AudioLimits{Accept: preset.DefaultAudioFormats})
		if err != nil {
			t.Errorf("%s: %v", c.file, err)
			continue
		}
		if info.Codec != c.codec || info.Channels != 2 || info.DurationSec < 1.9 || info.DurationSec > 2.2 {
			t.Errorf("%s: codec=%s ch=%d dur=%v", c.file, info.Codec, info.Channels, info.DurationSec)
		}
	}
	// WMA (ASF) is accepted but cannot be stored as is.
	wma := filepath.Join(dir, "a.wma")
	ff(t, append(musicSrc(2), "-c:a", "wmav2", "-b:a", "128k", wma)...)
	info, err := e.Probe(context.Background(), wma, preset.AudioLimits{Accept: preset.DefaultAudioFormats})
	if err != nil || info.Codec != "wmav2" {
		t.Errorf("wma: %v %+v", err, info)
	}
}

func TestProbeRejections(t *testing.T) {
	e := engine(t)
	dir := t.TempDir()
	ctx := context.Background()

	silentVideo := filepath.Join(dir, "v.mp4")
	ff(t, "-f", "lavfi", "-i", "testsrc=d=1:s=64x64:r=10", "-pix_fmt", "yuv420p", silentVideo)
	if _, err := e.Probe(ctx, silentVideo, preset.AudioLimits{}); !hasCode(err, audio.CodeNoAudio) {
		t.Errorf("video without audio: %v", err)
	}
	long := fixture(t, "long.wav", 5)
	if _, err := e.Probe(ctx, long, preset.AudioLimits{MaxDurationSec: 2}); !hasCode(err, audio.CodeTooLong) {
		t.Errorf("too long: %v", err)
	}
	if _, err := e.Probe(ctx, long, preset.AudioLimits{MaxInputBytes: 100}); !hasCode(err, audio.CodeTooLarge) {
		t.Errorf("too large: %v", err)
	}
	junk := filepath.Join(dir, "fake.mp3")
	_ = os.WriteFile(junk, []byte("this is not audio at all, just some text pretending to be an mp3 file"), 0o600)
	if _, err := e.Probe(ctx, junk, preset.AudioLimits{}); !hasCode(err, audio.CodeUnsupportedMedia) {
		t.Errorf("junk named .mp3: %v", err)
	}
	// Accept list narrows: a WAV is refused when only mp3 is accepted.
	if _, err := e.Probe(ctx, long, preset.AudioLimits{Accept: []string{"mp3"}}); !hasCode(err, audio.CodeUnsupportedMedia) {
		t.Errorf("accept list: %v", err)
	}
}

func hasCode(err error, code string) bool {
	e, ok := audio.AsError(err)
	return ok && e.Code == code
}

// ffmpeg must never follow playlist-like inputs to the network or to other files.
func TestPlaylistInputsAreRefused(t *testing.T) {
	e := engine(t)
	dir := t.TempDir()
	hls := filepath.Join(dir, "evil.m3u8")
	_ = os.WriteFile(hls, []byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\nhttp://127.0.0.1:9/x.ts\n#EXT-X-ENDLIST\n"), 0o600)
	concat := filepath.Join(dir, "evil.txt")
	_ = os.WriteFile(concat, []byte("ffconcat version 1.0\nfile '/etc/passwd'\n"), 0o600)
	for _, f := range []string{hls, concat} {
		if _, err := e.Probe(context.Background(), f, preset.AudioLimits{}); !hasCode(err, audio.CodeUnsupportedMedia) {
			t.Errorf("%s: want unsupported_media, got %v", filepath.Base(f), err)
		}
	}
}

func TestBalancedFromMP3(t *testing.T) {
	e := engine(t)
	src := fixture(t, "a.mp3", 8, "-c:a", "libmp3lame", "-b:a", "320k")
	out, info := run(t, e, src, params(t, "audio-balanced"))
	m := main(t, out)
	if m.Format != "webm" || m.Codec != "opus" || m.Encoder != "libopus" {
		t.Fatalf("main = %+v", m)
	}
	if out.Analysis.Decision != audio.DecisionEncoded {
		t.Errorf("decision = %s", out.Analysis.Decision)
	}
	if m.Bytes >= info.Bytes/2 {
		t.Errorf("opus %d B should be well under half of the 320k mp3 (%d B)", m.Bytes, info.Bytes)
	}
	if m.Channels != 2 || m.SampleRate != 48000 {
		t.Errorf("channels=%d rate=%d", m.Channels, m.SampleRate)
	}
	if m.Bitrate > 110_000 {
		t.Errorf("bitrate %d exceeds the 96k target by too much", m.Bitrate)
	}
	if d := time.Duration(out.DurationMs) * time.Millisecond; math.Abs(d.Seconds()-8) > 0.2 {
		t.Errorf("duration %v", d)
	}
	if out.Analysis.Loudness == nil || out.Analysis.Loudness.IntegratedLUFS > 0 || out.Analysis.Loudness.IntegratedLUFS < -60 {
		t.Errorf("loudness = %+v", out.Analysis.Loudness)
	}
	if out.Analysis.Loudness.NormalizedTo != nil {
		t.Error("music modes only measure loudness")
	}
	// Waveform.
	b, err := os.ReadFile(out.WaveformPath)
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Version, Bins int
		DurationMs    int64 `json:"duration_ms"`
		Peaks         []int
	}
	if err := json.Unmarshal(b, &wf); err != nil || wf.Version != 1 || len(wf.Peaks) != wf.Bins || wf.Bins < 100 {
		t.Fatalf("waveform: %v %+v", err, wf)
	}
	if len(out.Analysis.WaveformPreview) != 64 {
		t.Errorf("preview bins = %d", len(out.Analysis.WaveformPreview))
	}
	maxPeak := 0
	for _, v := range wf.Peaks {
		if v > maxPeak {
			maxPeak = v
		}
	}
	if maxPeak < 50 || maxPeak > 255 {
		t.Errorf("max peak %d", maxPeak)
	}
}

func TestNearMonoBecomesMono(t *testing.T) {
	e := engine(t)
	dir := t.TempDir()
	dual := filepath.Join(dir, "dual.wav")
	ff(t, "-f", "lavfi", "-i", "anoisesrc=d=6:c=pink:a=0.2:r=44100", "-filter_complex", "[0:a]asplit=2[a][b];[a][b]join=inputs=2:channel_layout=stereo", dual)
	out, _ := run(t, e, dual, params(t, "audio-balanced"))
	if !out.Analysis.NearMono {
		t.Error("identical channels must be detected as near-mono")
	}
	m := main(t, out)
	if m.Channels != 1 {
		t.Errorf("channels = %d, want mono", m.Channels)
	}
	if m.Bitrate > 60_000 {
		t.Errorf("mono balanced should be ~48k, got %d", m.Bitrate)
	}
	// True stereo stays stereo.
	st := fixture(t, "st.wav", 6)
	out2, _ := run(t, e, st, params(t, "audio-balanced"))
	if out2.Analysis.NearMono || main(t, out2).Channels != 2 {
		t.Errorf("true stereo became mono: near=%v ch=%d", out2.Analysis.NearMono, main(t, out2).Channels)
	}
}

func TestLossySourceBitrateIsNotUpscaled(t *testing.T) {
	e := engine(t)
	src := fixture(t, "low.mp3", 8, "-c:a", "libmp3lame", "-b:a", "64k")
	p := params(t, "audio-music") // 128k target
	p.MinSavingsPercent = 0
	out, _ := run(t, e, src, p)
	m := main(t, out)
	if m.Bitrate > 64_000 {
		t.Errorf("64k mp3 → %d bps opus: bitrate must not exceed 0.8 × source (+overhead)", m.Bitrate)
	}
}

func TestPassthroughKeepsOpusPackets(t *testing.T) {
	e := engine(t)
	src := filepath.Join(t.TempDir(), "note.ogg")
	ff(t, "-f", "lavfi", "-i", "anoisesrc=d=5:c=pink:a=0.1", "-ac", "1", "-c:a", "libopus", "-b:a", "24k", "-application", "voip", src)
	p := params(t, "audio-voice")
	p.Loudness = preset.AudioLoudness{Mode: preset.AudioLoudnessMeasure}
	out, info := run(t, e, src, p)
	t.Logf("source: bitrate=%d bytes=%d dur=%.2f loud=%+v", info.Bitrate, info.Bytes, info.DurationSec, out.Analysis.Loudness)
	m := main(t, out)
	if out.Analysis.Decision != audio.DecisionPassthrough || m.Encoder != "copy" {
		t.Fatalf("decision=%s encoder=%s", out.Analysis.Decision, m.Encoder)
	}
	if packetMD5(t, src) != packetMD5(t, m.Path) {
		t.Error("passthrough must not change the audio packets")
	}
	// Normalisation that needs a big gain change disables passthrough.
	p.Loudness = preset.AudioLoudness{Mode: preset.AudioLoudnessNormalize, TargetLUFS: -10, TruePeakDb: -1.5, LRA: 11}
	out2, _ := run(t, e, src, p)
	if out2.Analysis.Decision != audio.DecisionEncoded {
		t.Errorf("quiet source with a -10 LUFS target must be re-encoded, got %s", out2.Analysis.Decision)
	}
}

func TestKeepSmallerSource(t *testing.T) {
	e := engine(t)
	src := fixture(t, "a.mp3", 8, "-c:a", "libmp3lame", "-b:a", "128k")
	p := params(t, "audio-balanced")
	p.MinSavingsPercent = 60 // an impossible demand: the source is kept
	out, info := run(t, e, src, p)
	m := main(t, out)
	if out.Analysis.Decision != audio.DecisionNoSavings || m.Format != "mp3" || m.Codec != "mp3" {
		t.Fatalf("decision=%s main=%+v", out.Analysis.Decision, m)
	}
	if m.Bytes > info.Bytes {
		t.Errorf("kept file %d B is larger than the source %d B", m.Bytes, info.Bytes)
	}
}

func TestFlacIsBitExact(t *testing.T) {
	e := engine(t)
	for _, tc := range []struct{ name, codec string }{{"16.wav", "pcm_s16le"}, {"24.wav", "pcm_s24le"}} {
		src := fixture(t, tc.name, 4, "-c:a", tc.codec)
		out, info := run(t, e, src, params(t, "audio-lossless"))
		m := main(t, out)
		if m.Format != "flac" || m.Codec != "flac" {
			t.Fatalf("%s: main = %+v", tc.name, m)
		}
		if m.Bytes >= info.Bytes {
			t.Errorf("%s: flac %d B not smaller than wav %d B", tc.name, m.Bytes, info.Bytes)
		}
		if md5of(t, src) != md5of(t, m.Path) {
			t.Errorf("%s: FLAC is not bit-exact", tc.name)
		}
	}
}

func TestLossySourceIsNeverTurnedIntoFlac(t *testing.T) {
	e := engine(t)
	src := fixture(t, "a.mp3", 4, "-c:a", "libmp3lame", "-b:a", "192k")
	out, _ := run(t, e, src, params(t, "audio-lossless"))
	m := main(t, out)
	if m.Codec == "flac" {
		t.Fatalf("mp3 became flac: %+v", m)
	}
	if out.Analysis.Decision != audio.DecisionPassthrough || m.Format != "mp3" {
		t.Errorf("want the mp3 stored as is, got decision=%s main=%+v", out.Analysis.Decision, m)
	}
	// A codec that browsers cannot play (WMA) falls back to Opus, never FLAC.
	wma := filepath.Join(t.TempDir(), "n.wma")
	ff(t, append(musicSrc(3), "-c:a", "wmav2", "-b:a", "128k", wma)...)
	out2, _ := run(t, e, wma, params(t, "audio-lossless"))
	if m2 := main(t, out2); m2.Codec != "opus" {
		t.Errorf("wma in a lossless preset: %+v", m2)
	}
}

func TestLoudnessNormalisation(t *testing.T) {
	e := engine(t)
	src := filepath.Join(t.TempDir(), "quiet.wav")
	ff(t, "-f", "lavfi", "-i", "anoisesrc=d=10:c=pink:a=0.05", "-ac", "1", "-ar", "44100", src)
	p := params(t, "audio-podcast")
	out, _ := run(t, e, src, p)
	if out.Analysis.Loudness == nil || out.Analysis.Loudness.NormalizedTo == nil || *out.Analysis.Loudness.NormalizedTo != -16 {
		t.Fatalf("loudness = %+v", out.Analysis.Loudness)
	}
	// Measure the result with the engine itself.
	res := main(t, out)
	info, err := e.Probe(context.Background(), res.Path, preset.AudioLimits{})
	if err != nil {
		t.Fatal(err)
	}
	probe := preset.AudioParams{Kind: "audio", Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Container: "webm", Bitrate: "64k"}}, Loudness: preset.AudioLoudness{Mode: "measure"}}
	if msg := probe.Validate(); msg != "" {
		t.Fatal(msg)
	}
	after, err := e.Process(context.Background(), info, probe, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Analysis.Loudness.IntegratedLUFS; math.Abs(got-(-16)) > 2 {
		t.Errorf("normalised loudness = %.2f LUFS, want -16 ± 2 (source was %.2f)", got, out.Analysis.Loudness.IntegratedLUFS)
	}
	// Music presets must not change the level.
	outM, _ := run(t, e, src, params(t, "audio-music"))
	if outM.Analysis.Loudness.NormalizedTo != nil {
		t.Error("audio-music must not normalise")
	}
}

func TestTagsAreWhitelisted(t *testing.T) {
	e := engine(t)
	src := fixture(t, "t.mp3", 3, "-c:a", "libmp3lame", "-b:a", "128k",
		"-metadata", "title=Night Drive", "-metadata", "artist=Some Band", "-metadata", "album=Roads", "-metadata", "date=2023-05-01",
		"-metadata", "comment=call me on 555-0100", "-metadata", "location=+51.5074-000.1278/", "-metadata", "encoded_by=secret tool")
	out, _ := run(t, e, src, params(t, "audio-music"))
	tags := out.Analysis.Tags
	if tags["title"] != "Night Drive" || tags["artist"] != "Some Band" || tags["album"] != "Roads" || tags["year"] != "2023" {
		t.Fatalf("api tags = %v", tags)
	}
	for _, k := range []string{"comment", "location", "encoded_by"} {
		if _, ok := tags[k]; ok {
			t.Errorf("%s leaked into the API", k)
		}
	}
	got := tagsOf(t, main(t, out).Path)
	if got["title"] != "Night Drive" || got["artist"] != "Some Band" {
		t.Errorf("file tags = %v", got)
	}
	for k, v := range got {
		if k == "comment" || k == "location" || k == "encoded_by" || strings.Contains(strings.ToLower(v), "lavf") || strings.Contains(v, "555") || strings.Contains(v, "51.50") {
			t.Errorf("file kept private tag %s=%s", k, v)
		}
	}
	// Voice presets keep nothing.
	outV, _ := run(t, e, src, params(t, "audio-voice"))
	if len(outV.Analysis.Tags) != 0 {
		t.Errorf("voice tags = %v", outV.Analysis.Tags)
	}
	if g := tagsOf(t, main(t, outV).Path); g["title"] != "" || g["artist"] != "" {
		t.Errorf("voice file tags = %v", g)
	}
}

func TestCoverIsExtracted(t *testing.T) {
	e := engine(t)
	dir := t.TempDir()
	cover := filepath.Join(dir, "c.png")
	ff(t, "-f", "lavfi", "-i", "testsrc=d=1:s=300x300:r=1", "-frames:v", "1", cover)
	src := filepath.Join(dir, "cov.mp3")
	base := musicSrc(3)
	base[len(base)-1] += "[out]" // name the filter output for -map
	args := append(base, "-i", cover, "-map", "[out]", "-map", "3:v", "-c:a", "libmp3lame", "-b:a", "128k", "-c:v", "mjpeg", "-id3v2_version", "3", "-disposition:v", "attached_pic", src)
	ff(t, args...)
	out, info := run(t, e, src, params(t, "audio-music"))
	if info.CoverStream < 0 {
		t.Fatal("cover stream not detected")
	}
	if out.CoverPath == "" {
		t.Fatal("no cover extracted")
	}
	if st, err := os.Stat(out.CoverPath); err != nil || st.Size() == 0 {
		t.Fatalf("cover file: %v", err)
	}
	// The stored audio carries no picture.
	if o, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries", "stream=codec_name", "-of", "csv=p=0", main(t, out).Path).Output(); strings.TrimSpace(string(o)) != "" {
		t.Errorf("rendition kept a video stream: %q", o)
	}
	// A voice preset has no cover.
	outV, _ := run(t, e, src, params(t, "audio-voice"))
	if outV.CoverPath != "" {
		t.Error("voice preset extracted a cover")
	}
}

func TestModesAreOrdered(t *testing.T) {
	e := engine(t)
	src := fixture(t, "m.wav", 10)
	var sizes []int64
	for _, m := range []string{"audio-compact", "audio-balanced", "audio-quality"} {
		out, _ := run(t, e, src, params(t, m))
		sizes = append(sizes, main(t, out).Bytes)
	}
	if !(sizes[0] < sizes[1] && sizes[1] < sizes[2]) {
		t.Errorf("sizes compact/balanced/quality = %v must be strictly increasing", sizes)
	}
}

func TestVoiceTrimsSilenceAndShrinks(t *testing.T) {
	e := engine(t)
	src := filepath.Join(t.TempDir(), "v.wav")
	ff(t, "-f", "lavfi", "-i", "anullsrc=d=2:r=16000:cl=mono", "-f", "lavfi", "-i", "anoisesrc=d=3:c=pink:a=0.3:r=16000",
		"-f", "lavfi", "-i", "anullsrc=d=2:r=16000:cl=mono", "-filter_complex", "[0:a][1:a][2:a]concat=n=3:v=0:a=1", src)
	out, _ := run(t, e, src, params(t, "audio-voice"))
	m := main(t, out)
	if m.Channels != 1 || m.Codec != "opus" {
		t.Fatalf("main = %+v", m)
	}
	info, err := e.Probe(context.Background(), m.Path, preset.AudioLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if info.DurationSec > 4.6 || info.DurationSec < 2.8 {
		t.Errorf("trimmed duration = %.2f s, want about 3.6", info.DurationSec)
	}
	// All-silence input is not trimmed to nothing.
	sil := filepath.Join(t.TempDir(), "s.wav")
	ff(t, "-f", "lavfi", "-i", "anullsrc=d=3:r=16000:cl=mono", sil)
	out2, _ := run(t, e, sil, params(t, "audio-voice"))
	if info2, err := e.Probe(context.Background(), main(t, out2).Path, preset.AudioLimits{}); err != nil || info2.DurationSec < 2 {
		t.Errorf("silent file: %v %+v", err, info2)
	}
}

func TestMultichannelIsDownmixed(t *testing.T) {
	e := engine(t)
	src := filepath.Join(t.TempDir(), "5.1.wav")
	ff(t, "-f", "lavfi", "-i", "anoisesrc=d=3:c=pink:a=0.1:r=48000", "-filter_complex", "[0:a]asplit=6[a][b][c][d][e][f];[a][b][c][d][e][f]join=inputs=6:channel_layout=5.1", src)
	out, info := run(t, e, src, params(t, "audio-balanced"))
	if info.Channels != 6 {
		t.Fatalf("fixture channels = %d", info.Channels)
	}
	if ch := main(t, out).Channels; ch > 2 {
		t.Errorf("output channels = %d", ch)
	}
}

func TestShortClipAndVideoSource(t *testing.T) {
	e := engine(t)
	short := filepath.Join(t.TempDir(), "s.wav")
	ff(t, "-f", "lavfi", "-i", "sine=f=500:d=0.5", short)
	out, _ := run(t, e, short, params(t, "audio-balanced"))
	if main(t, out).Bytes == 0 {
		t.Error("short clip produced nothing")
	}
	// Audio extracted from a video container.
	vid := filepath.Join(t.TempDir(), "v.mp4")
	ff(t, "-f", "lavfi", "-i", "testsrc=d=3:s=64x64:r=10", "-f", "lavfi", "-i", "sine=f=440:d=3", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", vid)
	out2, info := run(t, e, vid, params(t, "audio-balanced"))
	if !info.HasVideo {
		t.Error("HasVideo not detected")
	}
	if m := main(t, out2); m.Codec != "opus" && m.Codec != "aac" {
		t.Errorf("video audio extraction: %+v", m)
	}
	// A narrow accept list refuses video containers.
	if _, err := e.Probe(context.Background(), vid, preset.AudioLimits{Accept: []string{"mp3", "wav"}}); !hasCode(err, audio.CodeUnsupportedMedia) {
		t.Errorf("accept list must refuse mp4: %v", err)
	}
}

func TestAACCompatOutput(t *testing.T) {
	e := engine(t)
	p := params(t, "audio-podcast")
	p.Outputs = append(p.Outputs, preset.AudioOutput{Name: "compat", Codec: "aac", Container: "m4a", Bitrate: "96k", MonoBitrate: "64k"})
	if msg := p.Validate(); msg != "" {
		t.Fatal(msg)
	}
	src := fixture(t, "a.wav", 6)
	out, _ := run(t, e, src, p)
	if len(out.Renditions) != 2 {
		t.Fatalf("renditions = %d", len(out.Renditions))
	}
	var compat audio.Rendition
	for _, r := range out.Renditions {
		if r.Name == "compat" {
			compat = r
		}
	}
	if compat.Format != "m4a" || compat.Codec != "aac" || compat.Bytes == 0 {
		t.Errorf("compat = %+v", compat)
	}
	// faststart: moov before mdat.
	b, _ := os.ReadFile(compat.Path)
	if i, j := strings.Index(string(b), "moov"), strings.Index(string(b), "mdat"); i < 0 || j < 0 || i > j {
		t.Errorf("m4a is not faststart: moov=%d mdat=%d", i, j)
	}
}

func TestPresetValidation(t *testing.T) {
	bad := []preset.AudioParams{
		{Outputs: nil},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "mp3", Container: "mp3"}}},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Container: "m4a", Bitrate: "96k"}}},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Container: "webm", Bitrate: "900k"}}},
		{Outputs: []preset.AudioOutput{{Name: "x", Codec: "opus", Container: "webm", Bitrate: "96k"}}},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Bitrate: "96k"}}, Loudness: preset.AudioLoudness{Mode: "normalize", TargetLUFS: -5}},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Bitrate: "96k"}}, Limits: preset.AudioLimits{MaxDurationSec: 999999}},
		{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Bitrate: "96k"}}, Tags: "all"},
	}
	for i, p := range bad {
		if msg := p.Validate(); msg == "" {
			t.Errorf("case %d accepted: %+v", i, p)
		}
	}
	ok := preset.AudioParams{Outputs: []preset.AudioOutput{{Name: "main", Codec: "opus", Bitrate: "96k"}}}
	if msg := ok.Validate(); msg != "" || ok.Outputs[0].Container != "webm" || ok.Limits.MaxInputBytes == 0 || ok.Channels != "auto" {
		t.Errorf("defaults not applied: %q %+v", msg, ok)
	}
	for _, d := range preset.DefaultPresets() {
		if d.Kind != "audio" {
			continue
		}
		var p preset.AudioParams
		if err := json.Unmarshal(d.Params, &p); err != nil {
			t.Fatal(err)
		}
		if msg := p.Validate(); msg != "" {
			t.Errorf("built-in %s invalid: %s", d.Slug, msg)
		}
	}
}
