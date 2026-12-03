package pipeline_test

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UdjinStolboviy/kadr-madia/internal/auth"
	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
	"github.com/UdjinStolboviy/kadr-madia/internal/pipeline"
)

// fakeYtdlpBin is a yt-dlp stand-in: the probe answers by URL, the download
// copies media into the requested output template.
func fakeYtdlpBin(t *testing.T, media []byte) *importer.Platform {
	t.Helper()
	dir := t.TempDir()
	mediaPath := filepath.Join(dir, "media.mp3")
	if err := os.WriteFile(mediaPath, media, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
for last; do :; done
case "$last" in --version) echo 2026.11.30; exit 0;; esac
mode=run
case "$*" in *--dump-single-json*) mode=probe;; esac
case "$last" in
  *429*) echo "ERROR: [youtube] x: HTTP Error 429: Too Many Requests" >&2; exit 1;;
esac
if [ $mode = probe ]; then
  case "$last" in
    *live*) echo '{"id":"l1","title":"Live","is_live":true,"live_status":"is_live","availability":"public"}';;
    *) echo '{"id":"abc123","title":"A talk","uploader":"Someone","duration":4,"availability":"public","extractor_key":"Youtube","formats":[{"has_drm":false}]}';;
  esac
  exit 0
fi
out=""
while [ $# -gt 0 ]; do [ "$1" = "-o" ] && out="$2"; shift; done
cp '` + mediaPath + `' "$(echo "$out" | sed 's/%(ext)s/mp3/')"
`
	bin := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &importer.Platform{Bin: bin}
}

func (e *env) enablePlatform() {
	e.t.Helper()
	must(e.t, e.svc.EnablePlatformImports(e.ctx, e.project.ID, "adm_test", "203.0.113.9", pipeline.EnablePlatformInput{
		AckVersion: pipeline.PlatformAckVersion, AckTerms: true, AckRights: true, Slug: e.project.Slug}))
}

func (e *env) keyWith(scopes ...string) string {
	e.t.Helper()
	gen, _ := auth.GenerateAPIKey("live", pepper)
	must(e.t, e.store.CreateAPIKey(e.ctx, &db.APIKey{ID: db.NewID(db.PrefixAPIKey), ProjectID: e.project.ID, Name: "limited", Prefix: gen.Prefix,
		SecretHash: gen.Hash, Scopes: scopes, CreatedAt: e.clock.Now()}))
	return gen.Secret
}

func TestPlatformImports(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	mp3 := makeAudio(t, "talk.mp3", "4", "-c:a", "libmp3lame", "-b:a", "192k")
	plat := fakeYtdlpBin(t, mp3)
	e := newEnv(t, func(c *pipeline.Config) {
		c.Platform = plat
		c.PlatformEgress = &importer.EgressProxy{AllowAddr: func(netip.Addr) bool { return true }}
	})
	body := map[string]any{"url": "https://youtu.be/ok", "preset": "audio-voice", "namespace": "org_p", "platform": true}

	// Off by default.
	expect(t, e.call("POST", "/v1/transforms", body, nil), 403, "platform_disabled")
	expect(t, e.call("POST", "/v1/imports/url", map[string]any{"url": "https://youtu.be/ok", "preset": "audio-voice", "namespace": "org_p", "visibility": "private", "platform": true}, nil), 403, "platform_disabled")

	// Enabling needs the exact confirmation.
	err := e.svc.EnablePlatformImports(e.ctx, e.project.ID, "adm_test", "203.0.113.9", pipeline.EnablePlatformInput{AckVersion: pipeline.PlatformAckVersion, AckTerms: true, Slug: "wrong"})
	if pe, ok := err.(*pipeline.Error); !ok || pe.Fields["ack_rights"] == "" || pe.Fields["slug"] == "" {
		t.Fatalf("enable without full confirmation: %v", err)
	}
	e.enablePlatform()
	ps, _ := e.svc.PlatformSettings(e.ctx, e.project.ID)
	if !ps.Enabled || ps.AckVersion != pipeline.PlatformAckVersion || ps.EnabledBy == nil || *ps.EnabledBy != "adm_test" {
		t.Fatalf("settings: %+v", ps)
	}

	// The key scope is separate.
	narrow := e.keyWith(auth.ScopeTransformsWrite, auth.ScopeImportsWrite)
	expect(t, e.call("POST", "/v1/transforms", body, map[string]string{"Authorization": "Bearer " + narrow}), 403, "insufficient_scope")

	// Unknown sites never reach yt-dlp.
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": "https://example.com/a.mp3", "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil), 422, "")

	// A transient transform from a platform page.
	r := e.call("POST", "/v1/transforms", body, nil)
	expect(t, r, 202, "")
	done := e.waitTransform(r.obj(t)["id"].(string))
	if done["status"] != "ready" {
		t.Fatalf("platform transform: %v", done)
	}
	src := done["source"].(map[string]any)
	pl := src["platform"].(map[string]any)
	if src["type"] != "platform" || pl["site"] != "youtube" || pl["id"] != "abc123" || pl["title"] != "A talk" {
		t.Fatalf("source: %v", src)
	}

	// A permanent asset records the source and can be taken down by it.
	ar := e.call("POST", "/v1/imports/url", map[string]any{"url": "https://youtu.be/ok2", "preset": "audio-voice", "namespace": "org_p", "visibility": "private", "platform": true}, nil)
	expect(t, ar, 202, "")
	aid := ar.obj(t)["id"].(string)
	waitUntil(t, "platform asset", func() bool {
		g := e.call("GET", "/v1/assets/"+aid, nil, nil)
		return g.code == 200 && g.obj(t)["status"] == "ready"
	})
	raw, _ := e.store.GetAssetSource(e.ctx, aid)
	if !strings.Contains(string(raw), `"id":"abc123"`) || !strings.Contains(string(raw), `"site":"youtube"`) {
		t.Fatalf("asset source: %s", raw)
	}
	assets, transforms, err := e.svc.TakedownSource(e.ctx, e.project.ID, db.SourceMatch{Site: "youtube", ID: "abc123"})
	if err != nil || assets != 1 || transforms != 1 {
		t.Fatalf("takedown: %d %d %v", assets, transforms, err)
	}
	expect(t, e.call("GET", "/v1/assets/"+aid, nil, nil), 404, "not_found")

	// Refused at the probe.
	live := e.call("POST", "/v1/transforms", map[string]any{"url": "https://youtu.be/live", "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil)
	expect(t, live, 202, "")
	lf := e.waitTransform(live.obj(t)["id"].(string))
	if lf["status"] != "failed" || lf["error"].(map[string]any)["code"] != "platform_live" {
		t.Fatalf("live: %v", lf)
	}

	// A 429 pauses the site; new requests are answered 429 without a job.
	rl := e.call("POST", "/v1/transforms", map[string]any{"url": "https://youtu.be/429", "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil)
	expect(t, rl, 202, "")
	rf := e.waitTransform(rl.obj(t)["id"].(string))
	if rf["status"] != "failed" || rf["error"].(map[string]any)["code"] != "platform_rate_limited" {
		t.Fatalf("429: %v", rf)
	}
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": "https://youtu.be/fresh", "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil), 429, "platform_rate_limited")

	// Turning it off takes effect at once.
	must(t, e.svc.DisablePlatformImports(e.ctx, e.project.ID))
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": "https://vimeo.com/1", "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil), 403, "platform_disabled")
}

func TestPlatformUnavailableWithoutBinary(t *testing.T) {
	e := newEnv(t, func(c *pipeline.Config) { c.Platform = &importer.Platform{Bin: "/nonexistent/yt-dlp"} })
	err := e.svc.EnablePlatformImports(e.ctx, e.project.ID, "adm_test", "", pipeline.EnablePlatformInput{
		AckVersion: pipeline.PlatformAckVersion, AckTerms: true, AckRights: true, Slug: e.project.Slug})
	if pe, ok := err.(*pipeline.Error); !ok || pe.Code != pipeline.CodePlatformNotInstalled {
		t.Fatalf("enable without yt-dlp: %v", err)
	}
}
