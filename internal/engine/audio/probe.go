package audio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

// formatWhitelist restricts the demuxers ffprobe/ffmpeg may use on untrusted
// input: audio containers and the video containers whose audio is extracted.
// Playlist-like demuxers (hls, concat, sdp, image2, …) are not listed.
const formatWhitelist = "mov,mp4,m4a,3gp,3g2,mj2,mp3,aac,ogg,flac,wav,w64,aiff,caf,amr,amrnb,amrwb,asf,matroska,webm,ac3,eac3"

// protocolWhitelist: no network, no concat/subfile tricks.
const protocolWhitelist = "file,pipe"

type ffprobeOut struct {
	Streams []struct {
		Index         int               `json:"index"`
		CodecType     string            `json:"codec_type"`
		CodecName     string            `json:"codec_name"`
		Channels      int               `json:"channels"`
		SampleRate    string            `json:"sample_rate"`
		BitRate       string            `json:"bit_rate"`
		BitsPerRaw    string            `json:"bits_per_raw_sample"`
		BitsPerSample int               `json:"bits_per_sample"`
		Duration      string            `json:"duration"`
		Tags          map[string]string `json:"tags"`
		Disposition   struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		FormatName string            `json:"format_name"`
		Duration   string            `json:"duration"`
		Size       string            `json:"size"`
		BitRate    string            `json:"bit_rate"`
		Tags       map[string]string `json:"tags"`
	} `json:"format"`
	Chapters []struct {
		StartTime string            `json:"start_time"`
		Tags      map[string]string `json:"tags"`
	} `json:"chapters"`
}

// tagWhitelist is what survives into files and the API (docs §2.6): never
// GPS, comments, encoder, lyrics, embedded files or URLs.
var tagWhitelist = map[string]string{
	"title": "title", "artist": "artist", "album": "album", "album_artist": "album_artist", "albumartist": "album_artist",
	"track": "track", "tracknumber": "track", "disc": "disc", "discnumber": "disc", "date": "year", "year": "year",
	"genre": "genre", "composer": "composer",
}

const (
	maxTagLen    = 256
	maxTagsBytes = 4 << 10
	maxChapters  = 200
)

// Probe implements Engine.
func (e *FFmpeg) Probe(ctx context.Context, path string, limits preset.AudioLimits) (SourceInfo, error) {
	st, err := os.Stat(path)
	if err != nil {
		return SourceInfo{}, &Error{Code: CodeEngineFailure, Detail: "source is not readable", Retryable: true, Err: err}
	}
	if limits.MaxInputBytes > 0 && st.Size() > limits.MaxInputBytes {
		return SourceInfo{}, &Error{Code: CodeTooLarge, Detail: fmt.Sprintf("file is %d bytes, limit is %d", st.Size(), limits.MaxInputBytes)}
	}
	pctx, cancel := context.WithTimeout(ctx, e.cfg.ProbeTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(pctx, e.cfg.FFprobe, "-v", "error", "-protocol_whitelist", protocolWhitelist,
		"-format_whitelist", formatWhitelist, "-print_format", "json", "-show_streams", "-show_format", "-show_chapters", path)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return SourceInfo{}, ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return SourceInfo{}, &Error{Code: CodeUnsupportedMedia, Detail: "ffprobe could not read the file as audio", Err: errors.New(strings.TrimSpace(stderr.String()))}
		}
		return SourceInfo{}, &Error{Code: CodeEngineFailure, Detail: "ffprobe failed to run", Retryable: true, Err: err}
	}
	var out ffprobeOut
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return SourceInfo{}, &Error{Code: CodeCorrupt, Detail: "unparseable ffprobe output", Err: err}
	}
	info := SourceInfo{Path: path, Bytes: st.Size(), Container: out.Format.FormatName, CoverStream: -1}
	info.DurationSec, _ = strconv.ParseFloat(out.Format.Duration, 64)
	found := false
	var streamBitrate int64
	for _, s := range out.Streams {
		switch s.CodecType {
		case "audio":
			if found {
				continue
			}
			found = true
			info.Codec, info.Channels = s.CodecName, s.Channels
			info.SampleRate, _ = strconv.Atoi(s.SampleRate)
			streamBitrate, _ = strconv.ParseInt(s.BitRate, 10, 64)
			if info.DurationSec == 0 {
				info.DurationSec, _ = strconv.ParseFloat(s.Duration, 64)
			}
		case "video":
			if s.Disposition.AttachedPic == 1 {
				if info.CoverStream < 0 {
					info.CoverStream = s.Index
				}
			} else {
				info.HasVideo = true
			}
		}
	}
	if !found || info.Channels <= 0 || info.SampleRate <= 0 {
		return SourceInfo{}, &Error{Code: CodeNoAudio, Detail: "no audio stream found"}
	}
	if info.DurationSec <= 0 || math.IsNaN(info.DurationSec) || math.IsInf(info.DurationSec, 0) {
		return SourceInfo{}, &Error{Code: CodeCorrupt, Detail: "could not determine the duration"}
	}
	if limits.MaxDurationSec > 0 && info.DurationSec > float64(limits.MaxDurationSec) {
		return SourceInfo{}, &Error{Code: CodeTooLong, Detail: fmt.Sprintf("audio is %.0fs, limit is %ds", info.DurationSec, limits.MaxDurationSec)}
	}
	info.Lossless = isLossless(info.Codec)
	info.Bitrate = streamBitrate
	if info.Bitrate <= 0 {
		if fb, _ := strconv.ParseInt(out.Format.BitRate, 10, 64); fb > 0 && !info.HasVideo {
			info.Bitrate = fb
		}
	}
	if info.Bitrate <= 0 && !info.HasVideo {
		info.Bitrate = int64(float64(st.Size()) * 8 / info.DurationSec)
	}
	if len(limits.Accept) > 0 && !acceptsAny(limits.Accept, sourceLabels(info)) {
		return SourceInfo{}, &Error{Code: CodeUnsupportedMedia, Detail: fmt.Sprintf("%s audio in a %s container is not accepted by this preset", info.Codec, firstToken(info.Container))}
	}
	info.Tags = sanitizeTags(out.Format.Tags, collectStreamTags(out))
	for _, c := range out.Chapters {
		if len(info.Chapters) >= maxChapters {
			break
		}
		start, err := strconv.ParseFloat(c.StartTime, 64)
		if err != nil || start < 0 || start > info.DurationSec+1 {
			continue
		}
		info.Chapters = append(info.Chapters, Chapter{StartSec: math.Round(start*1000) / 1000, Title: cleanText(c.Tags["title"])})
	}
	return info, nil
}

func collectStreamTags(out ffprobeOut) map[string]string {
	for _, s := range out.Streams {
		if s.CodecType == "audio" {
			return s.Tags
		}
	}
	return nil
}

func isLossless(codec string) bool {
	switch {
	case codec == "flac", codec == "alac", codec == "wavpack", codec == "ape", codec == "tta", codec == "truehd", codec == "mlp":
		return true
	case strings.HasPrefix(codec, "pcm_"):
		return true
	}
	return false
}

// sourceLabels are the preset "accept" labels a source matches.
func sourceLabels(i SourceInfo) []string {
	var l []string
	c, cont := i.Codec, i.Container
	switch {
	case c == "mp3":
		l = append(l, "mp3")
	case c == "aac":
		l = append(l, "aac")
	case c == "alac":
		l = append(l, "alac")
	case c == "opus":
		l = append(l, "opus")
	case c == "vorbis":
		l = append(l, "vorbis")
	case c == "flac":
		l = append(l, "flac")
	case strings.HasPrefix(c, "pcm_"):
		switch {
		case strings.Contains(cont, "wav"), strings.Contains(cont, "w64"):
			l = append(l, "wav")
		case strings.Contains(cont, "aiff"):
			l = append(l, "aiff")
		case strings.Contains(cont, "caf"):
			l = append(l, "caf")
		default:
			l = append(l, "wav")
		}
	case strings.HasPrefix(c, "amr"):
		l = append(l, "amr")
	case strings.HasPrefix(c, "wma"):
		l = append(l, "wma")
	}
	if strings.Contains(cont, "caf") {
		l = append(l, "caf")
	}
	if i.HasVideo || strings.Contains(cont, "matroska") || strings.Contains(cont, "webm") || strings.Contains(cont, "mov") {
		switch {
		case strings.Contains(cont, "webm"):
			l = append(l, "webm")
		case strings.Contains(cont, "matroska"):
			l = append(l, "mkv", "webm")
		case strings.Contains(cont, "mov"):
			if i.HasVideo {
				l = append(l, "mp4", "mov")
			}
		}
	}
	return l
}

func acceptsAny(accept, have []string) bool {
	for _, a := range accept {
		for _, h := range have {
			if a == h {
				return true
			}
		}
	}
	return false
}

func firstToken(s string) string {
	t, _, _ := strings.Cut(s, ",")
	return t
}

// sanitizeTags keeps the whitelisted tags, case-insensitively, as clean UTF-8
// of bounded size. Stream-level tags fill in what the format lacks.
func sanitizeTags(format, stream map[string]string) map[string]string {
	out := map[string]string{}
	total := 0
	add := func(src map[string]string) {
		for k, v := range src {
			name, ok := tagWhitelist[strings.ToLower(strings.TrimSpace(k))]
			if !ok || out[name] != "" {
				continue
			}
			v = cleanText(v)
			if name == "year" {
				v = firstYear(v)
			}
			if name == "track" || name == "disc" {
				v, _, _ = strings.Cut(v, "/")
			}
			if v == "" || total+len(v) > maxTagsBytes {
				continue
			}
			out[name] = v
			total += len(v)
		}
	}
	add(format)
	add(stream)
	if len(out) == 0 {
		return nil
	}
	return out
}

func firstYear(s string) string {
	for i := 0; i+4 <= len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' && s[i+1] >= '0' && s[i+1] <= '9' && s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' {
			return s[i : i+4]
		}
	}
	return ""
}

// cleanText returns valid UTF-8 without control characters, at most maxTagLen runes.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			continue
		}
		if n >= maxTagLen {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
