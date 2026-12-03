package db_test

import (
	"context"
	"testing"

	"github.com/UdjinStolboviy/kadr-madia/internal/db/dbtest"
)

// Migration 0005 relaxes the kind CHECK on presets, blobs and assets in place.
func TestFileKindAllowed(t *testing.T) {
	ctx := context.Background()
	s := dbtest.Open(t)
	w := s.DB().W
	if _, err := w.ExecContext(ctx, `INSERT INTO projects (id, slug, name, created_at, updated_at) VALUES ('prj_1','p','P',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(ctx, `INSERT INTO presets (id, project_id, slug, kind, current_version, created_at) VALUES ('pst_1','prj_1','doc','file',1,1)`); err != nil {
		t.Fatalf("preset kind file rejected: %v", err)
	}
	if _, err := w.ExecContext(ctx, `INSERT INTO presets (id, project_id, slug, kind, current_version, created_at) VALUES ('pst_2','prj_1','bad','bogus',1,1)`); err == nil {
		t.Fatal("unknown kind accepted: the CHECK was removed instead of widened")
	}
	if _, err := w.ExecContext(ctx, `INSERT INTO assets (id, project_id, ns, kind, visibility, status, created_at) VALUES ('ast_1','prj_1','n','file','private','processing',1)`); err != nil {
		t.Fatalf("asset kind file rejected: %v", err)
	}
	var ok string
	if err := w.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("integrity_check: %q %v", ok, err)
	}
	var fk int
	if err := w.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("foreign_key_check: %d %v", fk, err)
	}
}

// Migration 0012 widens the kind CHECK once more for audio and adds the audio columns.
func TestAudioKindAllowed(t *testing.T) {
	ctx := context.Background()
	s := dbtest.Open(t)
	w := s.DB().W
	if _, err := w.ExecContext(ctx, `INSERT INTO projects (id, slug, name, created_at, updated_at) VALUES ('prj_1','p','P',1,1)`); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"image", "video", "file", "audio"} {
		if _, err := w.ExecContext(ctx, `INSERT INTO presets (id, project_id, slug, kind, current_version, created_at) VALUES (?,'prj_1',?,?,1,1)`, "pst_"+k, k, k); err != nil {
			t.Fatalf("preset kind %s rejected: %v", k, err)
		}
	}
	if _, err := w.ExecContext(ctx, `INSERT INTO assets (id, project_id, ns, kind, visibility, status, created_at) VALUES ('ast_1','prj_1','n','audio','private','processing',1)`); err != nil {
		t.Fatalf("asset kind audio rejected: %v", err)
	}
	if _, err := w.ExecContext(ctx, `INSERT INTO assets (id, project_id, ns, kind, visibility, status, created_at) VALUES ('ast_2','prj_1','n','bogus','private','processing',1)`); err == nil {
		t.Fatal("unknown asset kind accepted")
	}
	if _, err := w.ExecContext(ctx, `SELECT quota_audio_sec_month FROM namespaces LIMIT 1`); err != nil {
		t.Fatalf("namespaces.quota_audio_sec_month: %v", err)
	}
	if _, err := w.ExecContext(ctx, `SELECT audio_sec FROM usage_daily LIMIT 1`); err != nil {
		t.Fatalf("usage_daily.audio_sec: %v", err)
	}
	if _, err := w.ExecContext(ctx, `SELECT audio_json FROM blobs LIMIT 1`); err != nil {
		t.Fatalf("blobs.audio_json: %v", err)
	}
	var ok string
	if err := w.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("integrity_check: %q %v", ok, err)
	}
}
