package importer

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeYtdlp writes a shell script that answers like yt-dlp for a few URLs and
// records its arguments next to itself.
func fakeYtdlp(t *testing.T) *Platform {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "yt-dlp")
	script := `#!/bin/sh
echo "$@" >> "` + dir + `/args.log"
for last; do :; done
mode=run
case "$*" in *--dump-single-json*) mode=probe;; esac
case "$last" in
  *429*) echo "ERROR: [youtube] x: HTTP Error 429: Too Many Requests via http://job:secret@127.0.0.1:1" >&2; exit 1;;
  *private*) echo "ERROR: [youtube] x: Private video. Sign in" >&2; exit 1;;
esac
if [ $mode = probe ]; then
  case "$last" in
    *live*) echo '{"id":"l1","title":"Live","duration":0,"is_live":true,"live_status":"is_live","availability":"public"}';;
    *playlist*) echo '{"_type":"playlist","id":"p1","title":"List"}';;
    *drm*) echo '{"id":"d1","title":"Film","duration":60,"availability":"public","formats":[{"has_drm":true}]}';;
    *long*) echo '{"id":"x1","title":"Long","duration":9999,"availability":"public","formats":[{"has_drm":false}]}';;
    *) echo '{"id":"abc123","title":"A talk","uploader":"Someone","duration":42.5,"availability":"public","extractor_key":"Youtube","formats":[{"has_drm":false}]}';;
  esac
  exit 0
fi
out=""
while [ $# -gt 0 ]; do [ "$1" = "-o" ] && out="$2"; shift; done
printf 'media-bytes' > "$(echo "$out" | sed 's/%(ext)s/webm/')"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Platform{Bin: bin}
}

func TestSiteID(t *testing.T) {
	for url, want := range map[string]string{
		"https://www.youtube.com/watch?v=abc": "youtube",
		"https://youtu.be/abc":                "youtube",
		"https://m.tiktok.com/@a/video/1":     "tiktok",
		"https://soundcloud.com/a/b":          "soundcloud",
		"http://youtube.com/watch?v=abc":      "", // https only
		"https://evilyoutube.com/x":           "", // label boundary
		"https://youtube.com.evil.example/x":  "",
		"https://example.com/a.mp3":           "",
		"https://user:pw@youtube.com/x":       "",
	} {
		if got := SiteID(url); got != want {
			t.Errorf("SiteID(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestPlatformProbeAndDownload(t *testing.T) {
	p := fakeYtdlp(t)
	site, _ := SiteByID("youtube")
	req := func(u string) *PlatformRequest {
		return &PlatformRequest{URL: u, Site: site, ProxyURL: "http://job:secret@127.0.0.1:9", Dir: t.TempDir(), MaxBytes: 1 << 20, MaxSec: 600, Audio: true}
	}
	r := req("https://youtu.be/ok")
	info, err := p.Probe(context.Background(), r)
	if err != nil || info.ID != "abc123" || info.Title != "A talk" || info.DurationS != 42.5 || info.Site != "youtube" {
		t.Fatalf("probe: %+v %v", info, err)
	}
	path, err := p.Download(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "media-bytes" {
		t.Fatalf("downloaded %q", b)
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(p.Bin), "args.log"))
	for _, want := range []string{"--ignore-config", "--no-playlist", "--use-extractors youtube,youtubetab,youtube:shorts", "--proxy http://job:secret@127.0.0.1:9",
		"--max-filesize 1048576", "bestaudio[acodec=opus]/bestaudio/best", "--match-filter !is_live & duration <= 600", "-- https://youtu.be/ok"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("yt-dlp args lack %q:\n%s", want, log)
		}
	}
	for _, bad := range []string{"--cookies", "--allow-unplayable-formats", "--exec"} {
		if strings.Contains(string(log), bad) {
			t.Errorf("forbidden flag %s passed", bad)
		}
	}

	// Video presets cap the height instead of taking the best stream.
	vr := req("https://youtu.be/ok")
	vr.Audio, vr.MaxW = false, 1280
	if _, err := p.Download(context.Background(), vr); err != nil {
		t.Fatal(err)
	}
	log, _ = os.ReadFile(filepath.Join(filepath.Dir(p.Bin), "args.log"))
	if !strings.Contains(string(log), "bv*[width<=?1280]+ba/b[width<=?1280]") {
		t.Errorf("video selector missing:\n%s", log)
	}

	for url, code := range map[string]string{
		"https://youtu.be/live":     CodePlatformLive,
		"https://youtu.be/playlist": CodePlatformPlaylist,
		"https://youtu.be/drm":      CodePlatformDRM,
		"https://youtu.be/long":     CodePlatformTooLong,
		"https://youtu.be/private":  CodePlatformUnavailable,
		"https://youtu.be/429":      CodePlatformRateLimited,
	} {
		_, err := p.Probe(context.Background(), req(url))
		pe, ok := IsPlatformError(err)
		if !ok || pe.Code != code {
			t.Errorf("probe %s: %v, want %s", url, err, code)
		}
		if ok && strings.Contains(pe.Detail, "secret") {
			t.Errorf("proxy token leaked in %q", pe.Detail)
		}
	}
	if _, err := p.Probe(context.Background(), req("http://youtu.be/ok")); err == nil {
		t.Error("plain http accepted")
	}
}

func proxyConnect(t *testing.T, p *EgressProxy, target, token string) (int, string) {
	t.Helper()
	c, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	auth := ""
	if token != "" {
		auth = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("job:"+token)) + "\r\n"
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, auth)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Status
}

func TestEgressProxyRefusesInternalTargets(t *testing.T) {
	p, err := StartEgressProxy(&EgressProxy{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if code, _ := proxyConnect(t, p, "example.com:443", ""); code != http.StatusProxyAuthRequired {
		t.Errorf("without token: %d", code)
	}
	for _, target := range []string{"10.0.0.5:443", "127.0.0.1:443", "169.254.169.254:80", "[::1]:443", "192.168.1.1:443", "93.184.216.34:22"} {
		if code, status := proxyConnect(t, p, target, p.Token()); code != http.StatusForbidden {
			t.Errorf("CONNECT %s: %s, want 403", target, status)
		}
	}
	if len(p.Dials()) != 6 {
		t.Errorf("dials: %v", p.Dials())
	}
}

func TestEgressProxyTunnels(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 4)
		if _, err := c.Read(buf); err == nil {
			c.Write([]byte("pong"))
		}
	}()
	p, err := StartEgressProxy(&EgressProxy{AllowAnyPort: true, AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	target := ln.Addr().String()
	auth := base64.StdEncoding.EncodeToString([]byte("job:" + p.Token()))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", target, target, auth)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("connect: %v %v", resp, err)
	}
	fmt.Fprint(c, "ping")
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := br.Read(buf); err != nil || string(buf) != "pong" {
		t.Fatalf("tunnel: %q %v", buf, err)
	}
	if errors.Is(nil, nil) && !strings.HasPrefix(p.URL(), "http://job:") {
		t.Errorf("proxy url %q", p.URL())
	}
}
