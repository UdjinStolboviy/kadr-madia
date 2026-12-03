package preset

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// AudioParams is params_json for kind=audio presets (docs/M6-AUDIO-TRANSFORMS-PLAN.md §2.3).
//
// Audio is encoded with Opus (WebM/Ogg), AAC-LC (M4A) or FLAC. The engine
// analyses the source first and then applies the size rules: near-mono →
// mono, no bitrate above 0.8 × a lossy source, passthrough of Opus/AAC
// sources that need no processing, keep the source when the result is not
// smaller, never turn a lossy source into FLAC.
type AudioParams struct {
	Kind    string        `json:"kind"`
	Outputs []AudioOutput `json:"outputs"`
	// Channels: auto (near-mono → mono) | mono | stereo | source.
	Channels            string         `json:"channels"`
	NearMonoThresholdDb float64        `json:"nearMonoThresholdDb,omitempty"` // default -40
	Loudness            AudioLoudness  `json:"loudness"`
	Filters             AudioFilters   `json:"filters"`
	Passthrough         bool           `json:"passthrough"`
	MinSavingsPercent   int            `json:"minSavingsPercent"`
	Tags                string         `json:"tags"` // strip | music
	Waveform            *AudioWaveform `json:"waveform,omitempty"`
	Cover               *AudioCover    `json:"cover,omitempty"`
	Limits              AudioLimits    `json:"limits"`
	RetainOrigin        bool           `json:"retainOriginal"`
}

// AudioOutput is one encoded audio rendition.
type AudioOutput struct {
	Name        string `json:"name"`                       // main | compat | voice …
	Codec       string `json:"codec"`                      // opus | aac | flac
	Container   string `json:"container"`                  // webm | ogg | m4a | flac
	Bitrate     string `json:"bitrate,omitempty"`          // stereo target, e.g. "96k"
	MonoBitrate string `json:"monoBitrate,omitempty"`      // mono target, defaults to bitrate/2
	MinBitrate  string `json:"minBitrate,omitempty"`       // floor when the source bitrate scales the target down
	Application string `json:"application,omitempty"`      // opus: audio | voip
	Compression int    `json:"compressionLevel,omitempty"` // flac level 0–12
}

// AudioLoudness selects loudness handling: "measure" only reports EBU R128
// values, "normalize" applies a two-pass linear loudnorm.
type AudioLoudness struct {
	Mode       string  `json:"mode"` // measure | normalize
	TargetLUFS float64 `json:"targetLufs,omitempty"`
	TruePeakDb float64 `json:"truePeakDb,omitempty"`
	LRA        float64 `json:"lra,omitempty"`
}

// AudioFilters are optional voice clean-ups.
type AudioFilters struct {
	HighpassHz  int           `json:"highpassHz,omitempty"`
	TrimSilence *AudioSilence `json:"trimSilence,omitempty"`
}

// AudioSilence trims leading and trailing silence, keeping KeepSec on each side.
type AudioSilence struct {
	ThresholdDb float64 `json:"thresholdDb"`
	KeepSec     float64 `json:"keepSec"`
}

// AudioWaveform controls waveform.json.
type AudioWaveform struct {
	Bins        int `json:"bins"`
	PreviewBins int `json:"previewBins"`
}

// AudioCover controls the cover art rendition (extracted from tags).
type AudioCover struct {
	MaxSide  int      `json:"maxSide"`
	MaxBytes int      `json:"maxBytes"`
	Formats  []string `json:"formats,omitempty"`
}

// AudioLimits guard input size, duration and formats.
type AudioLimits struct {
	MaxInputBytes  int64    `json:"maxInputBytes"`
	MaxDurationSec int      `json:"maxDurationSec"`
	Accept         []string `json:"accept"`
}

// Audio output constants.
const (
	AudioCodecOpus = "opus"
	AudioCodecAAC  = "aac"
	AudioCodecFLAC = "flac"

	AudioLoudnessMeasure   = "measure"
	AudioLoudnessNormalize = "normalize"

	AudioChannelsAuto   = "auto"
	AudioChannelsMono   = "mono"
	AudioChannelsStereo = "stereo"
	AudioChannelsSource = "source"

	AudioTagsStrip = "strip"
	AudioTagsMusic = "music"

	// MaxAudioDurationSec is the hard cap of AudioLimits.MaxDurationSec (6 h).
	MaxAudioDurationSec = 6 * 3600
)

// DefaultAudioFormats are the inputs accepted by the built-in audio presets:
// audio formats plus the video containers whose audio track is extracted.
var DefaultAudioFormats = []string{"mp3", "aac", "alac", "opus", "vorbis", "flac", "wav", "aiff", "caf", "amr", "wma", "webm", "mp4", "mov", "mkv"}

// AudioContainersFor lists the valid containers of a codec.
var AudioContainersFor = map[string][]string{
	AudioCodecOpus: {"webm", "ogg"},
	AudioCodecAAC:  {"m4a"},
	AudioCodecFLAC: {"flac"},
}

// ParseBitrate parses "96k", "1.5M" or "64000" into bits per second (0 on error).
func ParseBitrate(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	mul := 1.0
	switch {
	case strings.HasSuffix(s, "k"):
		mul, s = 1000, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mul, s = 1_000_000, strings.TrimSuffix(s, "m")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return int64(f*mul + 0.5)
}

// Validate checks the audio parameters and fills defaults. It returns a
// human-readable message, empty when valid.
func (p *AudioParams) Validate() string {
	if p.Kind == "" {
		p.Kind = "audio"
	}
	if p.Kind != "audio" {
		return `kind must be "audio"`
	}
	if len(p.Outputs) == 0 || len(p.Outputs) > 4 {
		return "outputs: 1–4 audio outputs are required"
	}
	mains := 0
	names := map[string]bool{}
	for i := range p.Outputs {
		o := &p.Outputs[i]
		if o.Name == "" {
			o.Name = "main"
		}
		if names[o.Name] {
			return fmt.Sprintf("outputs: duplicate name %q", o.Name)
		}
		names[o.Name] = true
		if o.Name == "main" {
			mains++
		}
		conts, ok := AudioContainersFor[o.Codec]
		if !ok {
			return fmt.Sprintf("outputs[%d].codec must be opus, aac or flac", i)
		}
		if o.Container == "" {
			o.Container = conts[0]
		}
		if !slices.Contains(conts, o.Container) {
			return fmt.Sprintf("outputs[%d].container %q is not valid for %s (use %s)", i, o.Container, o.Codec, strings.Join(conts, " or "))
		}
		switch o.Codec {
		case AudioCodecOpus:
			if msg := checkBitrate(o.Bitrate, 6_000, 256_000, fmt.Sprintf("outputs[%d].bitrate", i), true); msg != "" {
				return msg
			}
			if msg := checkBitrate(o.MonoBitrate, 6_000, 256_000, fmt.Sprintf("outputs[%d].monoBitrate", i), false); msg != "" {
				return msg
			}
			if msg := checkBitrate(o.MinBitrate, 6_000, 256_000, fmt.Sprintf("outputs[%d].minBitrate", i), false); msg != "" {
				return msg
			}
			if o.Application == "" {
				o.Application = "audio"
			}
			if o.Application != "audio" && o.Application != "voip" {
				return fmt.Sprintf("outputs[%d].application must be audio or voip", i)
			}
		case AudioCodecAAC:
			if msg := checkBitrate(o.Bitrate, 32_000, 320_000, fmt.Sprintf("outputs[%d].bitrate", i), true); msg != "" {
				return msg
			}
			if msg := checkBitrate(o.MonoBitrate, 32_000, 320_000, fmt.Sprintf("outputs[%d].monoBitrate", i), false); msg != "" {
				return msg
			}
			if msg := checkBitrate(o.MinBitrate, 32_000, 320_000, fmt.Sprintf("outputs[%d].minBitrate", i), false); msg != "" {
				return msg
			}
		case AudioCodecFLAC:
			if o.Compression < 0 || o.Compression > 12 {
				return fmt.Sprintf("outputs[%d].compressionLevel must be 0–12", i)
			}
			if o.Compression == 0 {
				o.Compression = 8
			}
		}
	}
	if mains != 1 {
		return `outputs: exactly one output must be named "main"`
	}
	switch p.Channels {
	case "":
		p.Channels = AudioChannelsAuto
	case AudioChannelsAuto, AudioChannelsMono, AudioChannelsStereo, AudioChannelsSource:
	default:
		return "channels must be auto, mono, stereo or source"
	}
	if p.NearMonoThresholdDb == 0 {
		p.NearMonoThresholdDb = -40
	}
	if p.NearMonoThresholdDb > -10 || p.NearMonoThresholdDb < -90 {
		return "nearMonoThresholdDb must be between -90 and -10"
	}
	switch p.Loudness.Mode {
	case "":
		p.Loudness.Mode = AudioLoudnessMeasure
	case AudioLoudnessMeasure:
	case AudioLoudnessNormalize:
		if p.Loudness.TargetLUFS == 0 {
			p.Loudness.TargetLUFS = -16
		}
		if p.Loudness.TruePeakDb == 0 {
			p.Loudness.TruePeakDb = -1.5
		}
		if p.Loudness.LRA == 0 {
			p.Loudness.LRA = 11
		}
		if p.Loudness.TargetLUFS < -30 || p.Loudness.TargetLUFS > -9 {
			return "loudness.targetLufs must be between -30 and -9"
		}
		if p.Loudness.TruePeakDb < -9 || p.Loudness.TruePeakDb > 0 {
			return "loudness.truePeakDb must be between -9 and 0"
		}
		if p.Loudness.LRA < 1 || p.Loudness.LRA > 50 {
			return "loudness.lra must be between 1 and 50"
		}
	default:
		return "loudness.mode must be measure or normalize"
	}
	if p.Filters.HighpassHz < 0 || p.Filters.HighpassHz > 400 {
		return "filters.highpassHz must be 0–400"
	}
	if t := p.Filters.TrimSilence; t != nil {
		if t.ThresholdDb >= 0 || t.ThresholdDb < -90 {
			return "filters.trimSilence.thresholdDb must be between -90 and 0"
		}
		if t.KeepSec < 0 || t.KeepSec > 5 {
			return "filters.trimSilence.keepSec must be 0–5"
		}
	}
	if p.MinSavingsPercent < 0 || p.MinSavingsPercent > 90 {
		return "minSavingsPercent must be 0–90"
	}
	switch p.Tags {
	case "":
		p.Tags = AudioTagsStrip
	case AudioTagsStrip, AudioTagsMusic:
	default:
		return "tags must be strip or music"
	}
	if w := p.Waveform; w != nil {
		if w.Bins <= 0 {
			w.Bins = 1000
		}
		if w.PreviewBins <= 0 {
			w.PreviewBins = 64
		}
		if w.Bins < 16 || w.Bins > 4000 || w.PreviewBins < 8 || w.PreviewBins > 256 {
			return "waveform.bins must be 16–4000 and previewBins 8–256"
		}
	}
	if c := p.Cover; c != nil {
		if c.MaxSide <= 0 {
			c.MaxSide = 512
		}
		if c.MaxBytes <= 0 {
			c.MaxBytes = 20 << 10
		}
		if c.MaxSide < 64 || c.MaxSide > 2048 {
			return "cover.maxSide must be 64–2048"
		}
		if c.MaxBytes < 2<<10 || c.MaxBytes > 1<<20 {
			return "cover.maxBytes must be 2 KB–1 MB"
		}
		if !ValidDerivedFormats(c.Formats) {
			return "cover.formats must be a list of distinct avif/webp values"
		}
	}
	if p.Limits.MaxInputBytes <= 0 {
		p.Limits.MaxInputBytes = defaultAudioLimits.MaxInputBytes
	}
	if p.Limits.MaxInputBytes > 5<<30 {
		return "limits.maxInputBytes must be at most 5 GB"
	}
	if p.Limits.MaxDurationSec <= 0 {
		p.Limits.MaxDurationSec = defaultAudioLimits.MaxDurationSec
	}
	if p.Limits.MaxDurationSec > MaxAudioDurationSec {
		return "limits.maxDurationSec must be at most 21600 (6 hours)"
	}
	if len(p.Limits.Accept) == 0 {
		p.Limits.Accept = slices.Clone(DefaultAudioFormats)
	}
	for _, f := range p.Limits.Accept {
		if !slices.Contains(DefaultAudioFormats, f) {
			return fmt.Sprintf("limits.accept: unknown format %q", f)
		}
	}
	return ""
}

func checkBitrate(s string, lo, hi int64, field string, required bool) string {
	if s == "" {
		if required {
			return field + " is required"
		}
		return ""
	}
	b := ParseBitrate(s)
	if b == 0 {
		return field + ` must look like "96k"`
	}
	if b < lo || b > hi {
		return fmt.Sprintf("%s must be between %dk and %dk", field, lo/1000, hi/1000)
	}
	return ""
}

var defaultAudioLimits = AudioLimits{MaxInputBytes: 1 << 30, MaxDurationSec: 4 * 3600, Accept: DefaultAudioFormats}

var (
	defaultWaveform = &AudioWaveform{Bins: 1000, PreviewBins: 64}
	defaultCover    = &AudioCover{MaxSide: 512, MaxBytes: 20 << 10, Formats: defaultDerived}
)

func opusOut(name, bitrate, mono, min, app string) AudioOutput {
	return AudioOutput{Name: name, Codec: AudioCodecOpus, Container: "webm", Bitrate: bitrate, MonoBitrate: mono, MinBitrate: min, Application: app}
}

// AudioPurposePresets returns the built-in audio presets that are not
// compression modes (audio-voice, audio-podcast, audio-music, audio-lossless);
// the mode presets come from ModePresets.
func AudioPurposePresets() []DefaultPreset {
	var out []DefaultPreset
	for _, d := range DefaultPresets() {
		if d.Kind == "audio" && !IsModeSlug(d.Slug) {
			out = append(out, d)
		}
	}
	return out
}

// audioPresets returns the eight built-in audio presets (three modes plus
// five purpose presets).
func audioPresets() []struct {
	slug, kind, desc string
	params           any
} {
	type item = struct {
		slug, kind, desc string
		params           any
	}
	mode := func(m, desc, stereo, mono string) item {
		return item{ModeSlug("audio", m), "audio", desc, AudioParams{
			Kind: "audio", Outputs: []AudioOutput{opusOut("main", stereo, mono, "16k", "audio")},
			Channels: AudioChannelsAuto, NearMonoThresholdDb: -40, Loudness: AudioLoudness{Mode: AudioLoudnessMeasure},
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsMusic, Waveform: defaultWaveform, Cover: defaultCover, Limits: defaultAudioLimits,
		}}
	}
	norm := AudioLoudness{Mode: AudioLoudnessNormalize, TargetLUFS: -16, TruePeakDb: -1.5, LRA: 11}
	return []item{
		mode(ModeCompact, "Compact: the smallest audio that still sounds good", "48k", "32k"),
		mode(ModeBalanced, "Balanced: the golden middle", "96k", "48k"),
		mode(ModeQuality, "Quality: transparent audio", "160k", "80k"),
		{"audio-voice", "audio", "Voice messages and calls", AudioParams{
			Kind: "audio", Outputs: []AudioOutput{opusOut("main", "24k", "24k", "12k", "voip")},
			Channels: AudioChannelsMono, NearMonoThresholdDb: -40, Loudness: norm,
			Filters:     AudioFilters{HighpassHz: 80, TrimSilence: &AudioSilence{ThresholdDb: -50, KeepSec: 0.3}},
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsStrip, Waveform: defaultWaveform, Limits: defaultAudioLimits,
		}},
		{"audio-messenger", "audio", "Voice messages that are also forwarded to messengers (extra Opus/Ogg file)", AudioParams{
			Kind: "audio", Outputs: []AudioOutput{
				opusOut("main", "24k", "24k", "12k", "voip"),
				{Name: "messenger", Codec: AudioCodecOpus, Container: "ogg", Bitrate: "24k", MonoBitrate: "24k", MinBitrate: "12k", Application: "voip"},
			},
			Channels: AudioChannelsMono, NearMonoThresholdDb: -40, Loudness: norm,
			Filters:     AudioFilters{HighpassHz: 80, TrimSilence: &AudioSilence{ThresholdDb: -50, KeepSec: 0.3}},
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsStrip, Waveform: defaultWaveform, Limits: defaultAudioLimits,
		}},
		{"audio-podcast", "audio", "Podcasts, lectures and audiobooks", AudioParams{
			Kind: "audio", Outputs: []AudioOutput{opusOut("main", "64k", "48k", "16k", "audio")},
			Channels: AudioChannelsAuto, NearMonoThresholdDb: -40, Loudness: norm,
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsMusic, Waveform: defaultWaveform, Cover: defaultCover, Limits: defaultAudioLimits,
		}},
		{"audio-music", "audio", "Music", AudioParams{
			Kind: "audio", Outputs: []AudioOutput{opusOut("main", "128k", "64k", "32k", "audio")},
			Channels: AudioChannelsAuto, NearMonoThresholdDb: -40, Loudness: AudioLoudness{Mode: AudioLoudnessMeasure},
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsMusic, Waveform: defaultWaveform, Cover: defaultCover, Limits: defaultAudioLimits,
		}},
		{"audio-lossless", "audio", "Archive and masters, bit-exact", AudioParams{
			Kind: "audio", Outputs: []AudioOutput{{Name: "main", Codec: AudioCodecFLAC, Container: "flac", Compression: 8}},
			Channels: AudioChannelsSource, NearMonoThresholdDb: -40, Loudness: AudioLoudness{Mode: AudioLoudnessMeasure},
			Passthrough: true, MinSavingsPercent: 5, Tags: AudioTagsMusic, Waveform: defaultWaveform, Cover: defaultCover, Limits: defaultAudioLimits,
		}},
	}
}
