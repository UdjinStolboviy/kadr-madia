package pipeline_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
	"github.com/UdjinStolboviy/kadr-madia/internal/pipeline"
)

func photoServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(photo(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTransformWaitReturnsTheFinishedResult(t *testing.T) {
	e := newEnv(t)
	src := photoServer(t)
	r := e.call("POST", "/v1/transforms?wait=20s", map[string]any{"url": src.URL + "/w.jpg", "mode": "balanced", "namespace": "org_t"}, nil)
	expect(t, r, 200, "")
	if v := r.obj(t); v["status"] != "ready" || len(v["files"].([]any)) == 0 {
		t.Fatalf("wait did not return the finished transform: %s", r.body)
	}
	// GET can wait too; a bad value is a validation error.
	id := r.obj(t)["id"].(string)
	expect(t, e.call("GET", "/v1/transforms/"+id+"?wait=2s", nil, nil), 200, "")
	expect(t, e.call("GET", "/v1/transforms/"+id+"?wait=soon", nil, nil), 422, "validation_failed")
}

func TestTransformLimitsPerProjectAndPurge(t *testing.T) {
	e := newEnv(t)
	src := photoServer(t)

	view, err := e.svc.TransformLimitsOf(e.ctx, e.project.ID)
	if err != nil || view.MaxActive != pipeline.TransformMaxActive || view.MaxTTLSec != int(pipeline.TransformMaxTTL/time.Second) {
		t.Fatalf("defaults: %+v %v", view, err)
	}
	// Validation: nothing past the hard ceilings.
	if err := e.svc.SetTransformLimits(e.ctx, e.project.ID, db.TransformLimits{MaxActive: 1000}); err == nil {
		t.Fatal("accepted max_active above the ceiling")
	}
	if err := e.svc.SetTransformLimits(e.ctx, e.project.ID, db.TransformLimits{MaxTTLSec: 5}); err == nil {
		t.Fatal("accepted a ttl under a minute")
	}

	// A shorter maximum ttl applies to new transforms.
	must(t, e.svc.SetTransformLimits(e.ctx, e.project.ID, db.TransformLimits{MaxTTLSec: 120}))
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/a.jpg", "mode": "balanced", "namespace": "org_t", "ttl": 3600}, nil), 422, "validation_failed")
	r := e.call("POST", "/v1/transforms?wait=20s", map[string]any{"url": src.URL + "/a.jpg", "mode": "balanced", "namespace": "org_t", "ttl": 90}, nil)
	expect(t, r, 200, "")
	first := r.obj(t)["id"].(string)

	tx, _ := e.store.GetTransform(e.ctx, first)
	// Raise the cap to prove the limit is read per project, then purge.
	must(t, e.svc.SetTransformLimits(e.ctx, e.project.ID, db.TransformLimits{MaxActive: 1}))
	view, _ = e.svc.TransformLimitsOf(e.ctx, e.project.ID)
	if view.MaxActive != 1 || view.Counts["ready"] != 1 {
		t.Fatalf("view: %+v", view)
	}

	if n, err := e.svc.PurgeTransforms(e.ctx, e.project.ID, "ready", time.Hour); err != nil || n != 0 {
		t.Fatalf("purge keeps recent ones: %d %v", n, err)
	}
	n, err := e.svc.PurgeTransforms(e.ctx, e.project.ID, "ready", 0)
	if err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	for _, f := range tx.Files {
		if e.objectExists(privateBucket, f.Key) {
			t.Fatalf("object %s survived the purge", f.Key)
		}
	}
	if _, err := e.svc.PurgeTransforms(e.ctx, e.project.ID, "everything", 0); err == nil {
		t.Fatal("accepted an unknown scope")
	}
	// Restoring zeros brings the defaults back.
	must(t, e.svc.SetTransformLimits(e.ctx, e.project.ID, db.TransformLimits{}))
	view, _ = e.svc.TransformLimitsOf(e.ctx, e.project.ID)
	if view.MaxActive != pipeline.TransformMaxActive {
		t.Fatalf("defaults not restored: %+v", view)
	}
}

func TestMessengerPresetWritesAnOggCopy(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	e := newEnv(t)
	wav := makeAudio(t, "note.wav", "3")
	a := e.uploadAudio(wav, "audio/wav", "note.wav", map[string]any{"preset": "audio-messenger"})
	if a["status"] != "ready" {
		t.Fatalf("messenger: %v", a)
	}
	got := map[string]string{}
	for _, x := range a["renditions"].([]any) {
		r := x.(map[string]any)
		got[r["name"].(string)] = r["format"].(string)
	}
	if got["main"] != "webm" || got["messenger"] != "ogg" {
		t.Fatalf("renditions: %v", got)
	}
}

func TestPlatformTransformCacheIsPerMediaNotPerLink(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	plat := fakeYtdlpBin(t, makeAudio(t, "talk.mp3", "3", "-c:a", "libmp3lame", "-b:a", "128k"))
	e := newEnv(t, func(c *pipeline.Config) {
		c.Platform = plat
		c.PlatformEgress = &importer.EgressProxy{AllowAddr: func(netip.Addr) bool { return true }}
	})
	e.enablePlatform()
	mk := func(url string) response {
		return e.call("POST", "/v1/transforms", map[string]any{"url": url, "preset": "audio-voice", "namespace": "org_p", "platform": true}, nil)
	}
	r := mk("https://www.youtube.com/watch?v=abcdEFGhijk")
	expect(t, r, 202, "")
	if done := e.waitTransform(r.obj(t)["id"].(string)); done["status"] != "ready" {
		t.Fatalf("transform: %v", done)
	}
	for _, link := range []string{"https://youtu.be/abcdEFGhijk?si=track", "https://m.youtube.com/watch?v=abcdEFGhijk&utm_source=x"} {
		c := mk(link)
		expect(t, c, 200, "")
		if c.obj(t)["cached"] != true {
			t.Fatalf("%s was not served from the cache: %s", link, c.body)
		}
	}
	// Another video is not.
	expect(t, mk("https://www.youtube.com/watch?v=zzzzYYYYxxx"), 202, "")
}
