package pipeline_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/webhook"
)

func (e *env) waitTransform(id string) map[string]any {
	e.t.Helper()
	var last map[string]any
	waitUntil(e.t, "transform "+id, func() bool {
		r := e.call("GET", "/v1/transforms/"+id, nil, nil)
		if r.code != 200 {
			return false
		}
		last = r.obj(e.t)
		return last["status"] == "ready" || last["status"] == "failed"
	})
	return last
}

func TestTransientTransformLifecycle(t *testing.T) {
	e := newEnv(t)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(photo(r.URL.Path))
	}))
	t.Cleanup(src.Close)

	r := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/a.jpg", "mode": "balanced", "namespace": "org_t", "ttl": 120}, nil)
	expect(t, r, 202, "")
	tr := r.obj(t)
	id := tr["id"].(string)
	done := e.waitTransform(id)
	if done["status"] != "ready" {
		t.Fatalf("transform: %v", done)
	}
	files := done["files"].([]any)
	if len(files) == 0 || done["result_bytes"].(float64) <= 0 {
		t.Fatalf("no result: %v", done)
	}

	// The result is read straight from the object store through presigned URLs.
	c := e.call("GET", "/v1/transforms/"+id+"/content?ttl=300", nil, nil)
	expect(t, c, 200, "")
	cv := c.obj(t)
	var keys []string
	for _, x := range cv["files"].([]any) {
		f := x.(map[string]any)
		resp, err := http.Get(f["url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || int64(len(b)) != int64(f["bytes"].(float64)) {
			t.Fatalf("presigned GET: %d, %d bytes (want %v)", resp.StatusCode, len(b), f["bytes"])
		}
	}
	tx, _ := e.store.GetTransform(e.ctx, id)
	for _, f := range tx.Files {
		keys = append(keys, f.Key)
		if !e.objectExists(privateBucket, f.Key) || len(f.Key) < 10 || f.Key[:10] != "transient/" {
			t.Fatalf("object %q missing or outside transient/", f.Key)
		}
	}
	if evs := e.events(webhook.EventTransformReady); len(evs) != 1 {
		t.Fatalf("transform.ready events: %d", len(evs))
	}

	// Transient results are not assets: nothing shows up in the library or the quota.
	if l := e.call("GET", "/v1/assets", nil, nil); l.code != 200 || len(l.obj(t)["items"].([]any)) != 0 {
		t.Fatalf("assets: %s", l.body)
	}

	// Result cache: same URL + preset returns the same transform; no_cache makes a new one.
	again := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/a.jpg", "mode": "balanced", "namespace": "org_t"}, nil)
	expect(t, again, 200, "")
	if again.obj(t)["id"] != id || again.obj(t)["cached"] != true {
		t.Fatalf("cache: %s", again.body)
	}
	fresh := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/a.jpg", "mode": "balanced", "namespace": "org_t", "no_cache": true}, nil)
	expect(t, fresh, 202, "")
	freshID := fresh.obj(t)["id"].(string)
	if freshID == id {
		t.Fatal("no_cache reused the transform")
	}
	e.waitTransform(freshID)

	// Explicit delete removes the objects at once.
	expect(t, e.call("DELETE", "/v1/transforms/"+freshID, nil, nil), 204, "")
	fx, _ := e.store.GetTransform(e.ctx, freshID)
	if fx.Status != db.TransformExpired {
		t.Fatalf("status after delete: %s", fx.Status)
	}
	expect(t, e.call("GET", "/v1/transforms/"+freshID+"/content", nil, nil), 410, "transform_expired")

	// The sweeper expires the first one once its TTL has passed.
	e.clock.Add(121 * time.Second)
	if n, err := e.svc.SweepTransforms(e.ctx); err != nil || n < 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	for _, k := range keys {
		if e.objectExists(privateBucket, k) {
			t.Fatalf("object %s survived the sweep", k)
		}
	}
	expect(t, e.call("GET", "/v1/transforms/"+id+"/content", nil, nil), 410, "transform_expired")
}

func TestTransformKeepFailureAndLimits(t *testing.T) {
	e := newEnv(t)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.jpg" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(photo(r.URL.Path))
	}))
	t.Cleanup(src.Close)

	// A permanent failure is reported on the transform and never leaves objects.
	bad := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/missing.jpg", "mode": "balanced", "namespace": "org_t"}, nil)
	expect(t, bad, 202, "")
	b := e.waitTransform(bad.obj(t)["id"].(string))
	if b["status"] != "failed" || b["error"].(map[string]any)["code"] != "import_failed" {
		t.Fatalf("failed transform: %v", b)
	}
	if evs := e.events(webhook.EventTransformFailed); len(evs) != 1 {
		t.Fatalf("transform.failed events: %d", len(evs))
	}

	ok := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/ok.jpg", "mode": "balanced", "namespace": "org_t", "ttl": 60}, nil)
	expect(t, ok, 202, "")
	id := ok.obj(t)["id"].(string)
	e.waitTransform(id)
	k := e.call("POST", "/v1/transforms/"+id+"/keep", nil, nil)
	expect(t, k, 200, "")
	if k.obj(t)["keep"] != true {
		t.Fatalf("keep: %s", k.body)
	}
	e.clock.Add(time.Hour)
	if _, err := e.svc.SweepTransforms(e.ctx); err != nil {
		t.Fatal(err)
	}
	expect(t, e.call("GET", "/v1/transforms/"+id+"/content", nil, nil), 200, "") // kept past its ttl

	// Validation.
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": "ftp://x/y.jpg", "mode": "balanced", "namespace": "org_t"}, nil), 422, "")
	expect(t, e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/z.jpg", "mode": "balanced", "namespace": "org_t", "ttl": 5}, nil), 422, "")
	expect(t, e.call("GET", "/v1/transforms/trf_nope", nil, nil), 404, "transform_not_found")
}

func TestAudioTransform(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	e := newEnv(t)
	mp3 := makeAudio(t, "talk.mp3", "4", "-c:a", "libmp3lame", "-b:a", "192k")
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(mp3) }))
	t.Cleanup(src.Close)
	r := e.call("POST", "/v1/transforms", map[string]any{"url": src.URL + "/talk.mp3", "preset": "audio-voice", "namespace": "org_t"}, nil)
	expect(t, r, 202, "")
	done := e.waitTransform(r.obj(t)["id"].(string))
	if done["status"] != "ready" || done["kind"] != "audio" || done["analysis"] == nil {
		t.Fatalf("audio transform: %v", done)
	}
	if res := done["result_bytes"].(float64); res <= 0 || res >= float64(len(mp3)) {
		t.Errorf("result_bytes = %v, source %d", res, len(mp3))
	}
}
