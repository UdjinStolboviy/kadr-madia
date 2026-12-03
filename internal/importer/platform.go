package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Platform error codes (API `code` of the failed import or transform).
const (
	CodePlatformUnsupportedSite = "platform_unsupported_site"
	CodePlatformLive            = "platform_live"
	CodePlatformPlaylist        = "platform_playlist"
	CodePlatformUnavailable     = "platform_unavailable"
	CodePlatformDRM             = "platform_drm"
	CodePlatformTooLong         = "too_long"
	CodePlatformTooLarge        = "too_large"
	CodePlatformRateLimited     = "platform_rate_limited"
	CodePlatformFailed          = "platform_failed"
)

// PlatformError is a classified yt-dlp failure.
type PlatformError struct {
	Code      string
	Detail    string
	Permanent bool
}

func (e *PlatformError) Error() string { return e.Code + ": " + e.Detail }

// Site is one allowlisted platform: yt-dlp extractor names and host suffixes.
type Site struct {
	ID         string
	Extractors []string
	Hosts      []string // lowercase suffixes, matched on a label boundary
}

// PlatformSites is the closed list of supported platforms. The `generic`
// extractor is never used, so yt-dlp cannot be turned into a fetch of arbitrary URLs.
var PlatformSites = []Site{
	{ID: "youtube", Extractors: []string{"youtube", "youtubetab", "youtube:shorts"}, Hosts: []string{"youtube.com", "youtu.be", "music.youtube.com"}},
	{ID: "tiktok", Extractors: []string{"tiktok", "tiktok:short"}, Hosts: []string{"tiktok.com", "vm.tiktok.com"}},
	{ID: "instagram", Extractors: []string{"instagram"}, Hosts: []string{"instagram.com"}},
	{ID: "facebook", Extractors: []string{"facebook"}, Hosts: []string{"facebook.com", "fb.watch"}},
	{ID: "twitter", Extractors: []string{"twitter"}, Hosts: []string{"twitter.com", "x.com"}},
	{ID: "vimeo", Extractors: []string{"vimeo"}, Hosts: []string{"vimeo.com"}},
	{ID: "soundcloud", Extractors: []string{"soundcloud"}, Hosts: []string{"soundcloud.com"}},
	{ID: "bandcamp", Extractors: []string{"bandcamp"}, Hosts: []string{"bandcamp.com"}},
	{ID: "reddit", Extractors: []string{"reddit"}, Hosts: []string{"reddit.com", "redd.it"}},
	{ID: "twitch", Extractors: []string{"twitch:clips"}, Hosts: []string{"clips.twitch.tv", "twitch.tv"}},
}

// SiteID returns the id of the site of rawURL, or "" when it is not on the list.
func SiteID(rawURL string) string {
	u, err := ValidateURL(rawURL)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	return siteOfHost(u.Hostname())
}

func siteOfHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, s := range PlatformSites {
		for _, h := range s.Hosts {
			if host == h || strings.HasSuffix(host, "."+h) {
				return s.ID
			}
		}
	}
	return ""
}

// SiteByID returns a site of the list.
func SiteByID(id string) (Site, bool) {
	for _, s := range PlatformSites {
		if s.ID == id {
			return s, true
		}
	}
	return Site{}, false
}

// PlatformInfo is what the probe learned about a media page.
type PlatformInfo struct {
	Site       string  `json:"site"`
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Uploader   string  `json:"uploader"`
	DurationS  float64 `json:"duration_sec"`
	URL        string  `json:"url"`
	Extractor  string  `json:"-"`
	WebpageURL string  `json:"-"`
}

// Platform runs yt-dlp. The binary is a pinned standalone build installed by
// the operator; it runs without a shell, with a minimal environment, through
// the EgressProxy, and never with cookies or accounts.
type Platform struct {
	Bin string // explicit path; empty = the first existing of Candidates, else "yt-dlp" from PATH
	// Candidates are checked on every use, so a binary installed or replaced
	// while the server runs (kadr yt-dlp update) is picked up without a restart.
	Candidates []string
	// ManagedPath is where the admin console's "update" action installs a
	// binary (a directory the service user may write). It wins over Candidates.
	ManagedPath string
	// ReleaseURL overrides DefaultReleaseURL (tests).
	ReleaseURL string
	Ffmpeg     string // default "ffmpeg"
	// Nice wraps the process in nice(1) when set and available.
	Nice bool
}

func (p *Platform) bin() string {
	if p.Bin != "" {
		return p.Bin
	}
	if p.ManagedPath != "" {
		if _, err := os.Stat(p.ManagedPath); err == nil {
			return p.ManagedPath
		}
	}
	for _, c := range p.Candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return "yt-dlp"
}

func (p *Platform) ffmpeg() string {
	if p.Ffmpeg == "" {
		return "ffmpeg"
	}
	return p.Ffmpeg
}

// Available reports whether the yt-dlp binary can be found.
func (p *Platform) Available() bool {
	if p == nil {
		return false
	}
	_, err := exec.LookPath(p.bin())
	return err == nil
}

// Version returns `yt-dlp --version` (a date such as 2026.11.30).
func (p *Platform) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p.bin(), "--version").Output()
	return strings.TrimSpace(string(out)), err
}

// Options of one yt-dlp run.
type PlatformRequest struct {
	URL      string
	Site     Site
	ProxyURL string
	Dir      string // job directory; also HOME of the child
	MaxBytes int64
	MaxSec   int64 // 0 = no duration limit
	Audio    bool  // audio preset: bestaudio
	MaxW     int   // video preset: never more pixels than the preset keeps
	Info     *PlatformInfo
}

func (r *PlatformRequest) baseArgs() []string {
	args := []string{"--ignore-config", "--no-plugin-dirs", "--no-cache-dir", "--no-playlist", "--no-mtime",
		"--no-write-info-json", "--no-write-thumbnail", "--no-write-subs", "--no-write-comments",
		"--use-extractors", strings.Join(r.Site.Extractors, ","), "--proxy", r.ProxyURL,
		"--socket-timeout", "30", "--retries", "3", "--fragment-retries", "3"}
	return args
}

func (r *PlatformRequest) selector() string {
	if r.Audio {
		return "bestaudio[acodec=opus]/bestaudio/best"
	}
	if r.MaxW > 0 {
		w := strconv.Itoa(r.MaxW)
		return "bv*[width<=?" + w + "]+ba/b[width<=?" + w + "]"
	}
	return "bv*+ba/b"
}

func (p *Platform) run(ctx context.Context, req *PlatformRequest, args []string) ([]byte, string, error) {
	if !strings.HasPrefix(req.URL, "https://") {
		return nil, "", &PlatformError{Code: CodePlatformUnsupportedSite, Detail: "only https links are supported", Permanent: true}
	}
	full := append(append(req.baseArgs(), args...), "--", req.URL)
	cmd := exec.CommandContext(ctx, p.bin(), full...)
	cmd.Dir = req.Dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin:/opt/kadr/bin", "HOME=" + req.Dir, "LC_ALL=C.UTF-8", "NO_COLOR=1"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.String(), err
}

// Probe asks yt-dlp for the metadata without downloading and applies the
// pre-download refusals: playlists, live streams, unavailable and DRM-only media,
// and media longer than MaxSec.
func (p *Platform) Probe(ctx context.Context, req *PlatformRequest) (*PlatformInfo, error) {
	out, stderr, err := p.run(ctx, req, []string{"--dump-single-json", "--skip-download", "--ffmpeg-location", p.ffmpeg()})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, classifyYtdlp(stderr)
	}
	var j struct {
		ID           string  `json:"id"`
		Title        string  `json:"title"`
		Uploader     string  `json:"uploader"`
		Duration     float64 `json:"duration"`
		IsLive       bool    `json:"is_live"`
		LiveStatus   string  `json:"live_status"`
		Availability string  `json:"availability"`
		Type         string  `json:"_type"`
		Extractor    string  `json:"extractor_key"`
		WebpageURL   string  `json:"webpage_url"`
		Formats      []struct {
			HasDRM   any    `json:"has_drm"`
			VCodec   string `json:"vcodec"`
			ACodec   string `json:"acodec"`
			Protocol string `json:"protocol"`
		} `json:"formats"`
	}
	if err := json.Unmarshal(out, &j); err != nil {
		return nil, &PlatformError{Code: CodePlatformFailed, Detail: "yt-dlp returned unreadable metadata"}
	}
	switch {
	case j.Type == "playlist" || j.Type == "multi_video":
		return nil, &PlatformError{Code: CodePlatformPlaylist, Detail: "playlists and channels are not supported; send a link to a single video or track", Permanent: true}
	case j.IsLive || j.LiveStatus == "is_live" || j.LiveStatus == "is_upcoming":
		return nil, &PlatformError{Code: CodePlatformLive, Detail: "live and upcoming streams are not supported", Permanent: true}
	case j.Availability != "" && j.Availability != "public" && j.Availability != "unlisted":
		return nil, &PlatformError{Code: CodePlatformUnavailable, Detail: "the media is " + strings.ReplaceAll(j.Availability, "_", " ") + " and cannot be downloaded", Permanent: true}
	}
	if len(j.Formats) > 0 {
		playable := false
		for _, f := range j.Formats {
			if drm, _ := f.HasDRM.(bool); !drm {
				playable = true
				break
			}
		}
		if !playable {
			return nil, &PlatformError{Code: CodePlatformDRM, Detail: "the media is DRM-protected; Kadr does not circumvent DRM", Permanent: true}
		}
	}
	if req.MaxSec > 0 && j.Duration > float64(req.MaxSec) {
		return nil, &PlatformError{Code: CodePlatformTooLong, Detail: fmt.Sprintf("the media is %d s long, the limit is %d s", int64(j.Duration), req.MaxSec), Permanent: true}
	}
	info := &PlatformInfo{Site: req.Site.ID, ID: j.ID, Title: j.Title, Uploader: j.Uploader, DurationS: j.Duration, URL: req.URL,
		Extractor: j.Extractor, WebpageURL: j.WebpageURL}
	req.Info = info
	return info, nil
}

// Download fetches the media into req.Dir and returns the path of the file.
func (p *Platform) Download(ctx context.Context, req *PlatformRequest) (string, error) {
	args := []string{"--ffmpeg-location", p.ffmpeg(), "-f", req.selector(), "-o", filepath.Join(req.Dir, "src.%(ext)s")}
	if req.MaxBytes > 0 {
		args = append(args, "--max-filesize", strconv.FormatInt(req.MaxBytes, 10))
	}
	if req.MaxSec > 0 {
		args = append(args, "--match-filter", "!is_live & duration <= "+strconv.FormatInt(req.MaxSec, 10))
	}
	_, stderr, err := p.run(ctx, req, args)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", classifyYtdlp(stderr)
	}
	matches, _ := filepath.Glob(filepath.Join(req.Dir, "src.*"))
	var best string
	var size int64
	for _, m := range matches {
		if strings.HasSuffix(m, ".part") || strings.HasSuffix(m, ".ytdl") {
			continue
		}
		if st, err := os.Stat(m); err == nil && !st.IsDir() && st.Size() > size {
			best, size = m, st.Size()
		}
	}
	if best == "" {
		return "", &PlatformError{Code: CodePlatformTooLarge, Detail: "yt-dlp produced no file (the media may exceed the size limit)", Permanent: true}
	}
	return best, nil
}

// classifyYtdlp maps yt-dlp's stderr to an error with a stable code. The detail
// carries the first ERROR line (never the full log, which may hold the proxy token).
func classifyYtdlp(stderr string) error {
	first := ""
	for _, l := range strings.Split(stderr, "\n") {
		if strings.Contains(l, "ERROR:") {
			first = strings.TrimSpace(l[strings.Index(l, "ERROR:")+6:])
			break
		}
	}
	low := strings.ToLower(first + "\n" + stderr)
	switch {
	case strings.Contains(low, "http error 429") || strings.Contains(low, "too many requests") || strings.Contains(low, "sign in to confirm"):
		return &PlatformError{Code: CodePlatformRateLimited, Detail: "the platform is rate limiting this server; try again later"}
	case strings.Contains(low, "drm"):
		return &PlatformError{Code: CodePlatformDRM, Detail: "the media is DRM-protected; Kadr does not circumvent DRM", Permanent: true}
	case strings.Contains(low, "is live") || strings.Contains(low, "live event"):
		return &PlatformError{Code: CodePlatformLive, Detail: "live and upcoming streams are not supported", Permanent: true}
	case strings.Contains(low, "private video") || strings.Contains(low, "video unavailable") || strings.Contains(low, "members-only") ||
		strings.Contains(low, "age-restricted") || strings.Contains(low, "confirm your age") || strings.Contains(low, "has been removed") ||
		strings.Contains(low, "http error 404") || strings.Contains(low, "http error 403"):
		return &PlatformError{Code: CodePlatformUnavailable, Detail: scrubProxy(first), Permanent: true}
	case strings.Contains(low, "unsupported url"):
		return &PlatformError{Code: CodePlatformUnsupportedSite, Detail: "yt-dlp does not support this link", Permanent: true}
	}
	if first == "" {
		first = "yt-dlp failed"
	}
	return &PlatformError{Code: CodePlatformFailed, Detail: scrubProxy(first)}
}

func scrubProxy(s string) string {
	if i := strings.Index(s, "http://job:"); i >= 0 {
		if j := strings.Index(s[i:], "@"); j > 0 {
			s = s[:i] + "http://" + s[i+j+1:]
		}
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// IsPlatformError extracts a PlatformError.
func IsPlatformError(err error) (*PlatformError, bool) {
	var pe *PlatformError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

// CanUpdate reports whether Update has a place to install to.
func (p *Platform) CanUpdate() bool { return p != nil && p.ManagedPath != "" }

// Update installs the latest yt-dlp release at ManagedPath (checksum-verified,
// atomic); the next run uses it without a restart.
func (p *Platform) Update(ctx context.Context) (*UpdateResult, error) {
	if !p.CanUpdate() {
		return nil, errors.New("this server has no writable location for yt-dlp updates")
	}
	url := p.ReleaseURL
	if url == "" {
		url = DefaultReleaseURL
	}
	return Update(ctx, nil, url, p.ManagedPath)
}
