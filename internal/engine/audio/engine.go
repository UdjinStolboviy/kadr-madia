// Package audio is the audio processing engine (docs/M6-AUDIO-TRANSFORMS-PLAN.md §2).
//
// Like the video engine it works on local files only: the pipeline downloads
// the source, Probe validates it, Process analyses and encodes it. ffmpeg and
// ffprobe never open remote URLs (-protocol_whitelist file,pipe) and demuxers
// are restricted to a whitelist of audio containers.
package audio

import (
	"context"
	"errors"

	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

// Engine processes audio.
type Engine interface {
	// Probe validates the file at path and enforces limits.
	Probe(ctx context.Context, path string, limits preset.AudioLimits) (SourceInfo, error)
	// Process analyses the source and writes the renditions of params into
	// workDir. progress, if non-nil, receives values in [0,100].
	Process(ctx context.Context, src SourceInfo, params preset.AudioParams, workDir string, progress func(pct int)) (*Output, error)
}

// SourceInfo describes a validated source.
type SourceInfo struct {
	Path        string
	Bytes       int64
	Container   string // ffprobe format_name
	Codec       string // ffprobe codec_name of the first audio stream
	Bitrate     int64  // bits per second of the audio stream (estimated when unknown)
	Channels    int
	SampleRate  int
	DurationSec float64
	Lossless    bool
	// HasVideo is true for video containers: the audio track is extracted.
	HasVideo bool
	// CoverStream is the index of an attached picture stream, -1 when none.
	CoverStream int
	Tags        map[string]string // whitelisted, sanitised
	Chapters    []Chapter
}

// Chapter is one chapter marker.
type Chapter struct {
	StartSec float64 `json:"start_sec"`
	Title    string  `json:"title,omitempty"`
}

// Rendition is one encoded audio file.
type Rendition struct {
	Name       string
	Format     string // webm | ogg | m4a | flac | mp3
	Codec      string // opus | aac | flac | mp3 | vorbis
	Path       string
	Bytes      int64
	Bitrate    int64 // average bits per second of the file
	Channels   int
	SampleRate int
	Encoder    string // libopus | aac | flac | copy
}

// Decision records what happened to the main output.
const (
	DecisionEncoded     = "encoded"
	DecisionPassthrough = "passthrough"
	DecisionNoSavings   = "no_savings"
)

// Loudness is the EBU R128 measurement of the source.
type Loudness struct {
	IntegratedLUFS float64  `json:"integrated_lufs"`
	TruePeakDb     float64  `json:"true_peak_db"`
	LRA            float64  `json:"lra"`
	NormalizedTo   *float64 `json:"normalized_to"`
}

// SourceFacts are the facts about the uploaded file reported in the asset.
type SourceFacts struct {
	Codec      string `json:"codec"`
	Bitrate    int64  `json:"bitrate"`
	Channels   int    `json:"channels"`
	SampleRate int    `json:"sample_rate"`
	Lossless   bool   `json:"lossless"`
}

// OutputFacts are per-rendition details (codec, bitrate, channels) that do
// not fit the generic rendition table.
type OutputFacts struct {
	Name       string `json:"name"`
	Format     string `json:"format"`
	Codec      string `json:"codec"`
	Bitrate    int64  `json:"bitrate"`
	Channels   int    `json:"channels"`
	SampleRate int    `json:"sample_rate"`
	Encoder    string `json:"encoder"`
}

// Analysis is stored with the blob (blobs.audio_json) and rendered as the
// "audio" object of the asset.
type Analysis struct {
	Source          SourceFacts       `json:"source"`
	Loudness        *Loudness         `json:"loudness"`
	NearMono        bool              `json:"near_mono"`
	Decision        string            `json:"decision"`
	Tags            map[string]string `json:"tags,omitempty"`
	Chapters        []Chapter         `json:"chapters,omitempty"`
	WaveformPreview []int             `json:"waveform_preview,omitempty"`
	Outputs         []OutputFacts     `json:"outputs"`
}

// Output is the result of Process.
type Output struct {
	Renditions   []Rendition
	WaveformPath string // waveform.json, "" when disabled
	CoverPath    string // PNG extracted from the tags, "" when none (to be compressed by the image engine)
	Analysis     Analysis
	DurationMs   int64
	CPUMillis    int64
}

// Error codes surfaced as asset.failed error.code.
const (
	CodeUnsupportedMedia = "unsupported_media"
	CodeTooLarge         = "too_large"
	CodeTooLong          = "too_long"
	CodeNoAudio          = "no_audio_stream"
	CodeCorrupt          = "corrupt"
	CodeTimeout          = "timeout"
	CodeEngineFailure    = "engine_failure"
)

// Error is a classified engine error.
type Error struct {
	Code      string
	Detail    string
	Retryable bool
	Err       error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Detail + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Detail
}

func (e *Error) Unwrap() error { return e.Err }

// AsError extracts a *Error from err.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// ContentTypes of the audio formats Kadr stores.
var ContentTypes = map[string]string{
	"webm": "audio/webm",
	"ogg":  "audio/ogg",
	"m4a":  "audio/mp4",
	"flac": "audio/flac",
	"mp3":  "audio/mpeg",
}

// FormatsForContentType maps a declared Content-Type to the preset "accept"
// labels it may carry (the engine decides by content); nil when it is not an
// audio type Kadr knows.
func FormatsForContentType(ct string) []string {
	switch ct {
	case "audio/mpeg", "audio/mp3":
		return []string{"mp3"}
	case "audio/aac", "audio/x-aac", "audio/aacp":
		return []string{"aac"}
	case "audio/mp4", "audio/x-m4a", "audio/m4a":
		return []string{"aac", "alac"}
	case "audio/ogg", "audio/opus", "application/ogg":
		return []string{"opus", "vorbis", "flac"}
	case "audio/flac", "audio/x-flac":
		return []string{"flac"}
	case "audio/wav", "audio/x-wav", "audio/wave", "audio/vnd.wave":
		return []string{"wav"}
	case "audio/aiff", "audio/x-aiff":
		return []string{"aiff"}
	case "audio/x-caf":
		return []string{"caf"}
	case "audio/amr", "audio/amr-wb", "audio/3gpp":
		return []string{"amr"}
	case "audio/x-ms-wma":
		return []string{"wma"}
	case "audio/webm":
		return []string{"webm"}
	}
	return nil
}
