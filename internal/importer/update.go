package importer

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefaultReleaseURL serves the latest yt-dlp release assets.
const DefaultReleaseURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download"

// maxUpdateBytes bounds the downloaded binary (releases are ~35 MB).
const maxUpdateBytes = 200 << 20

// UpdateAssetName is the release asset for this platform.
func UpdateAssetName(goos, goarch string) (string, error) {
	switch {
	case goos == "linux" && goarch == "amd64":
		return "yt-dlp_linux", nil
	case goos == "linux" && goarch == "arm64":
		return "yt-dlp_linux_aarch64", nil
	case goos == "darwin":
		return "yt-dlp_macos", nil
	}
	return "", fmt.Errorf("no yt-dlp release binary for %s/%s", goos, goarch)
}

// UpdateResult describes a finished update.
type UpdateResult struct {
	Old, New string
	Path     string
	Changed  bool
}

// Update downloads the yt-dlp release binary from baseURL, verifies it against
// the published SHA2-256SUMS, checks that it runs, and replaces the file at
// path atomically. A failure leaves the installed binary untouched.
func Update(ctx context.Context, client *http.Client, baseURL, path string) (*UpdateResult, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	baseURL = strings.TrimRight(baseURL, "/")
	asset, err := UpdateAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	sums, err := fetchSmall(ctx, client, baseURL+"/SHA2-256SUMS")
	if err != nil {
		return nil, fmt.Errorf("download checksums: %w", err)
	}
	want := findSum(sums, asset)
	if want == "" {
		return nil, fmt.Errorf("no checksum for %s in SHA2-256SUMS", asset)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".yt-dlp-update-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	got, err := download(ctx, client, baseURL+"/"+asset, tmp)
	cerr := tmp.Close()
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", asset, err)
	}
	if cerr != nil {
		return nil, cerr
	}
	if got != want {
		return nil, fmt.Errorf("checksum mismatch for %s: got %s, want %s", asset, got, want)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return nil, err
	}
	newVer, err := binVersion(ctx, tmp.Name())
	if err != nil {
		return nil, fmt.Errorf("the downloaded binary does not run: %w", err)
	}
	oldVer, _ := binVersion(ctx, path)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	return &UpdateResult{Old: oldVer, New: newVer, Path: path, Changed: oldVer != newVer}, nil
}

func fetchSmall(ctx context.Context, c *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), err
}

func download(ctx context.Context, c *http.Client, url string, w io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, maxUpdateBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxUpdateBytes {
		return "", fmt.Errorf("larger than %d MiB", maxUpdateBytes>>20)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// findSum reads "<hex>  <name>" lines.
func findSum(sums, name string) string {
	sc := bufio.NewScanner(strings.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0])
		}
	}
	return ""
}

func binVersion(ctx context.Context, bin string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
