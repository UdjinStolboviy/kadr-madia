package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/UdjinStolboviy/kadr-madia/internal/capabilities"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
)

// cmdYtDlp handles `kadr yt-dlp update`: it replaces the pinned yt-dlp binary
// with the latest release after verifying its published SHA2-256 checksum.
func cmdYtDlp(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "update" {
		return fmt.Errorf("%w: kadr yt-dlp update [--bin PATH] [--url URL]", errUsage)
	}
	fs := flag.NewFlagSet("yt-dlp update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bin := fs.String("bin", envOr("KADR_YTDLP_BIN", capabilities.YtDlpPinnedPath), "path of the yt-dlp binary to replace")
	url := fs.String("url", importer.DefaultReleaseURL, "release download base URL")
	if err := fs.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%w: unexpected argument %q", errUsage, fs.Arg(0))
	}
	res, err := importer.Update(ctx, nil, *url, *bin)
	if err != nil {
		return err
	}
	if !res.Changed {
		fmt.Fprintf(stdout, "yt-dlp %s at %s is already the latest release\n", res.New, res.Path)
		return nil
	}
	old := res.Old
	if old == "" {
		old = "none"
	}
	fmt.Fprintf(stdout, "yt-dlp updated %s -> %s at %s (restart not needed; the next download uses it)\n", old, res.New, res.Path)
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
