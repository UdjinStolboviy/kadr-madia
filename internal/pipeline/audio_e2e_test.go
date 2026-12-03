package pipeline_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UdjinStolboviy/kadr-madia/internal/engine/audio"
)

func audioEngine() audio.Engine {
	e, err := audio.New(audio.Config{})
	if err != nil {
		return nil
	}
	if opus, aac, flac := e.Encoders(); !opus || !aac || !flac {
		return nil
	}
	return e
}

// makeAudio builds a real stereo test file with ffmpeg.
func makeAudio(t *testing.T, name string, secs string, args ...string) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	full := append([]string{"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=f=440:d=" + secs + ":r=44100", "-f", "lavfi", "-i", "anoisesrc=d=" + secs + ":c=pink:a=0.1:r=44100",
		"-filter_complex", "[0:a][1:a]amix=inputs=2:normalize=0,asplit=2[a][b];[a]volume=1[l];[b]volume=0.7[r];[l][r]join=inputs=2:channel_layout=stereo"}, args...)
	full = append(full, p)
	if out, err := exec.Command("ffmpeg", full...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *env) uploadAudio(data []byte, ct, filename string, extra map[string]any) map[string]any {
	e.t.Helper()
	body := map[string]any{"namespace": "org_audio", "visibility": "private", "filename": filename, "content_type": ct, "size": len(data)}
	for k, v := range extra {
		body[k] = v
	}
	r := e.call("POST", "/v1/uploads", body, nil)
	expect(e.t, r, 201, "")
	tk := r.obj(e.t)
	e.putTicket(tk, data)
	c := e.call("POST", "/v1/uploads/"+tk["upload_id"].(string)+"/complete?wait=30s", nil, nil)
	expect(e.t, c, 200, "")
	return c.obj(e.t)
}

func TestAudioUploadEndToEnd(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	e := newEnv(t)
	mp3 := makeAudio(t, "song.mp3", "6", "-c:a", "libmp3lame", "-b:a", "256k", "-metadata", "title=Night Drive", "-metadata", "comment=private note")

	// A mode with an audio content type picks audio-balanced.
	a := e.uploadAudio(mp3, "audio/mpeg", "song.mp3", map[string]any{"mode": "balanced"})
	if a["status"] != "ready" || a["kind"] != "audio" || a["preset"] != "audio-balanced" {
		t.Fatalf("asset: %v", a)
	}
	if d, _ := a["duration_sec"].(float64); d < 5.8 || d > 6.3 {
		t.Errorf("duration_sec = %v", a["duration_sec"])
	}
	var main, wave map[string]any
	for _, x := range a["renditions"].([]any) {
		r := x.(map[string]any)
		switch r["name"] {
		case "main":
			main = r
		case "waveform":
			wave = r
		}
	}
	if main == nil || main["format"] != "webm" || main["codec"] != "opus" || main["key"] == nil {
		t.Fatalf("main rendition: %v", a["renditions"])
	}
	if br, _ := main["bitrate"].(float64); br <= 0 || br > 110_000 {
		t.Errorf("bitrate = %v", main["bitrate"])
	}
	if main["channels"].(float64) != 2 || main["sample_rate"].(float64) != 48000 {
		t.Errorf("channels/rate: %v", main)
	}
	key := main["key"].(string)
	if !strings.Contains(key, "/audio/") || !strings.Contains(key, "/main-opus-") || !strings.HasSuffix(key, "k.webm") {
		t.Errorf("key layout: %s", key)
	}
	opts, _ := e.driver.opts(privateBucket, key)
	if opts.ContentType != "audio/webm" || opts.ContentDisposition != "" {
		t.Errorf("stored headers: %+v", opts)
	}
	if wave == nil || wave["format"] != "json" || !e.objectExists(privateBucket, wave["key"].(string)) {
		t.Fatalf("waveform: %v", a["renditions"])
	}
	au, ok := a["audio"].(map[string]any)
	if !ok {
		t.Fatalf("no audio object: %v", a)
	}
	if au["decision"] != "encoded" || au["tags"].(map[string]any)["title"] != "Night Drive" {
		t.Errorf("audio object: %v", au)
	}
	if _, leaked := au["tags"].(map[string]any)["comment"]; leaked {
		t.Error("comment tag leaked")
	}
	if len(au["waveform_preview"].([]any)) != 64 {
		t.Errorf("waveform_preview: %v", au["waveform_preview"])
	}
	if au["source"].(map[string]any)["codec"] != "mp3" || au["loudness"] == nil {
		t.Errorf("source/loudness: %v", au)
	}
	if r := a["savings_ratio"].(float64); r < 0.4 {
		t.Errorf("savings_ratio = %v", r)
	}

	// Usage: audio seconds are metered separately from video.
	u := e.call("GET", "/v1/namespaces/org_audio/usage", nil, nil)
	expect(t, u, 200, "")
	uv := u.obj(t)
	if uv["audio_sec_month"].(float64) < 5 || uv["video_sec_month"].(float64) != 0 {
		t.Errorf("usage: %v", uv)
	}

	// Dedup: the same bytes under the same preset share the blob.
	again := e.uploadAudio(mp3, "audio/mpeg", "copy.mp3", map[string]any{"mode": "balanced"})
	if again["status"] != "ready" || again["id"] == a["id"] {
		t.Fatalf("dedup: %v", again)
	}

	// An explicit preset; lossless FLAC from a WAV.
	wav := makeAudio(t, "master.wav", "3")
	f := e.uploadAudio(wav, "audio/wav", "master.wav", map[string]any{"preset": "audio-lossless"})
	if f["status"] != "ready" {
		t.Fatalf("lossless: %v", f)
	}
	fm := f["renditions"].([]any)[0].(map[string]any)
	if fm["format"] != "flac" || fm["codec"] != "flac" || !strings.HasSuffix(fm["key"].(string), "/main-flac.flac") {
		t.Errorf("flac rendition: %v", fm)
	}

	// An audio preset refuses non-audio content types.
	r := e.call("POST", "/v1/uploads", map[string]any{"namespace": "org_audio", "visibility": "private", "preset": "audio-voice",
		"content_type": "application/pdf", "size": 100}, nil)
	expect(t, r, 415, "unsupported_media")

	// A file that is not audio fails by content, not by name.
	bad := e.uploadAudio([]byte("RIFF....not really a wav file, just text pretending"), "audio/wav", "evil.wav", map[string]any{"mode": "compact"})
	if bad["status"] != "failed" || bad["error"].(map[string]any)["code"] != "unsupported_media" {
		t.Fatalf("junk wav: %v", bad)
	}

	// The audio kind is listed and filterable.
	l := e.call("GET", "/v1/assets?kind=audio&namespace=org_audio", nil, nil)
	expect(t, l, 200, "")
	if n := len(l.obj(t)["items"].([]any)); n < 3 {
		t.Errorf("listed %d audio assets", n)
	}
}

func TestAudioFromVideoAndServerUpload(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	e := newEnv(t)
	dir := t.TempDir()
	mp4 := filepath.Join(dir, "clip.mp4")
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=s=64x64:r=10:d=3",
		"-f", "lavfi", "-i", "sine=f=500:d=3", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", mp4).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	data, _ := os.ReadFile(mp4)

	// kind=audio makes the mode preset audio-<mode> although the file is a video.
	a := e.uploadAudio(data, "video/mp4", "clip.mp4", map[string]any{"mode": "compact", "kind": "audio"})
	if a["status"] != "ready" || a["kind"] != "audio" || a["preset"] != "audio-compact" {
		t.Fatalf("audio from video: %v", a)
	}
	// Without it the same mode gives a video asset.
	expect(t, e.call("POST", "/v1/uploads", map[string]any{"namespace": "org_audio", "visibility": "private", "mode": "compact", "kind": "bogus",
		"content_type": "video/mp4", "size": len(data)}, nil), 422, "validation_failed")

	// Server-side upload with the kind form field.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "clip.mp4")
	fw.Write(data)
	mw.WriteField("mode", "balanced")
	mw.WriteField("kind", "audio")
	mw.WriteField("namespace", "org_audio")
	mw.WriteField("visibility", "private")
	mw.Close()
	sr := e.call("POST", "/v1/assets?wait=30s", buf.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType()})
	expect(t, sr, 201, "")
	sa := sr.obj(t)
	if sa["kind"] != "audio" || sa["status"] != "ready" {
		t.Fatalf("server upload: %v", sa)
	}

	// A video file without a duration of audio fails with no_audio_stream.
	silent := filepath.Join(dir, "silent.mp4")
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=s=64x64:r=10:d=2", "-pix_fmt", "yuv420p", silent).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	sd, _ := os.ReadFile(silent)
	f := e.uploadAudio(sd, "video/mp4", "silent.mp4", map[string]any{"preset": "audio-podcast"})
	if f["status"] != "failed" || f["error"].(map[string]any)["code"] != "no_audio_stream" {
		t.Fatalf("silent video: %v", f)
	}
}

func TestAudioImportURL(t *testing.T) {
	if audioEngine() == nil {
		t.Skip("ffmpeg with libopus/aac/flac not installed")
	}
	e := newEnv(t)
	data := makeAudio(t, "r.mp3", "4", "-c:a", "libmp3lame", "-b:a", "192k")
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(data)
	}))
	defer src.Close()
	// The file extension alone selects the kind for mode imports.
	r := e.call("POST", "/v1/imports/url", map[string]any{"url": src.URL + "/talk.mp3", "mode": "compact", "namespace": "org_i", "visibility": "private"}, nil)
	expect(t, r, 202, "")
	a := e.waitStatus(r.obj(t)["id"].(string), "ready")
	if a["kind"] != "audio" || a["preset"] != "audio-compact" {
		t.Fatalf("import: %v", a)
	}
}
