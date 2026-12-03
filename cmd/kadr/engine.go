package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/capabilities"
	"github.com/UdjinStolboviy/kadr-madia/internal/engine/audio"
	"github.com/UdjinStolboviy/kadr-madia/internal/engine/fakeimage"
	"github.com/UdjinStolboviy/kadr-madia/internal/engine/file"
	"github.com/UdjinStolboviy/kadr-madia/internal/engine/image"
	"github.com/UdjinStolboviy/kadr-madia/internal/engine/video"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
	"github.com/UdjinStolboviy/kadr-madia/internal/preset"
)

// newImageEngine returns the libvips engine, the fake engine with
// --fake-engine, or an engine that reports a retryable failure when libvips
// is missing (the server still starts so the admin console can show the
// problem under System → Capabilities).
func newImageEngine(concurrency int, fake bool, log *slog.Logger) image.Engine {
	if fake {
		log.Warn("using the fake image engine: renditions are placeholders, not images (--fake-engine)")
		return fakeimage.New()
	}
	e, err := image.NewVipsCLI(image.VipsConfig{Nice: true, Timeout: 90 * time.Second, MaxConcurrency: concurrency})
	if err != nil {
		log.Error("image engine unavailable; image jobs will fail until libvips is installed", "err", err)
		return unavailableEngine{err: err}
	}
	return e
}

type unavailableEngine struct{ err error }

func (u unavailableEngine) fail() error {
	return &image.Error{Code: image.CodeEngineFailure, Detail: "libvips is not available", Retryable: true, Err: u.err}
}

func (u unavailableEngine) Probe(context.Context, string, preset.ImageLimits) (image.SourceInfo, error) {
	return image.SourceInfo{}, u.fail()
}

func (u unavailableEngine) Process(context.Context, image.SourceInfo, preset.ImageParams, string) (*image.Output, error) {
	return nil, u.fail()
}

// newVideoEngine returns the ffmpeg engine, or nil when ffmpeg/ffprobe are
// missing (video presets then fail with a retryable engine error).
func newVideoEngine(log *slog.Logger, av1LP int) video.Engine {
	e, err := video.New(video.Config{Nice: true, AV1LP: av1LP})
	if err != nil {
		log.Error("video engine unavailable; video jobs will fail until ffmpeg is installed", "err", err)
		return nil
	}
	log.Info("video engine ready", "vaapi", e.HasVAAPI())
	return e
}

// newFileEngine returns the document engine. It always works: without
// Ghostscript/qpdf documents are validated and stored as uploaded.
func newFileEngine(log *slog.Logger) file.Engine {
	e := file.New(file.Config{Nice: true})
	log.Info("document engine ready", "ghostscript", e.HasGhostscript(), "qpdf", e.HasQPDF(), "pdftotext", e.HasPDFToText())
	return e
}

// newAudioEngine returns the ffmpeg audio engine, or nil when ffmpeg/ffprobe
// are missing (audio presets then fail with a retryable engine error).
func newAudioEngine(log *slog.Logger) audio.Engine {
	e, err := audio.New(audio.Config{Nice: true})
	if err != nil {
		log.Error("audio engine unavailable; audio jobs will fail until ffmpeg is installed", "err", err)
		return nil
	}
	opus, aac, flac := e.Encoders()
	log.Info("audio engine ready", "opus", opus, "aac", aac, "flac", flac)
	return e
}

// newPlatform builds the yt-dlp runner: KADR_YTDLP_BIN, else the pinned binary
// in /opt/kadr/bin when present, else yt-dlp from PATH. Whether platform
// downloads are available at all is decided per project by an owner (ADR 0021).
func newPlatform(bin, dir string) *importer.Platform {
	p := &importer.Platform{Bin: bin, Candidates: []string{capabilities.YtDlpPinnedPath}}
	if bin == "" && dir != "" { // an explicit KADR_YTDLP_BIN is never overridden
		p.ManagedPath = filepath.Join(dir, "yt-dlp")
	}
	return p
}
