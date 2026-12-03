package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// PrefixTransform is the id prefix of transient transforms.
const PrefixTransform = "trf"

// Transform statuses (transforms.status).
const (
	TransformQueued     = "queued"
	TransformProcessing = "processing"
	TransformReady      = "ready"
	TransformFailed     = "failed"
	TransformExpired    = "expired"
)

// TransformFile is one result object of a transform.
type TransformFile struct {
	Name        string `json:"name"`
	Format      string `json:"format"`
	Key         string `json:"key"`
	Bytes       int64  `json:"bytes"`
	ContentType string `json:"content_type"`
}

// Transform is a transient transform and its result files.
type Transform struct {
	ID               string
	ProjectID        string
	NS               string
	Status           string
	SourceURL        string
	PresetID         string
	PresetVersion    int
	Kind             string
	CacheKey         string
	StorageProfileID *string
	Keep             bool
	TTLSec           int64
	SourceBytes      int64
	ResultBytes      int64
	DurationMs       int64
	Files            []TransformFile
	Analysis         json.RawMessage
	Source           json.RawMessage
	Metadata         json.RawMessage
	ErrorCode        *string
	ErrorDetail      *string
	CreatedAt        time.Time
	FinishedAt       *time.Time
	ExpiresAt        time.Time
}

const transformCols = `id, project_id, ns, status, source_url, preset_id, preset_version, kind, cache_key, storage_profile_id, keep, ttl_sec,
	source_bytes, result_bytes, duration_ms, result_json, analysis_json, source_json, metadata_json, error_code, error_detail, created_at, finished_at, expires_at`

func scanTransform(row interface{ Scan(...any) error }) (*Transform, error) {
	var t Transform
	var profile, analysis, source, ecode, edetail sql.NullString
	var keep int
	var files, meta string
	var created, expires int64
	var finished sql.NullInt64
	if err := row.Scan(&t.ID, &t.ProjectID, &t.NS, &t.Status, &t.SourceURL, &t.PresetID, &t.PresetVersion, &t.Kind, &t.CacheKey, &profile,
		&keep, &t.TTLSec, &t.SourceBytes, &t.ResultBytes, &t.DurationMs, &files, &analysis, &source, &meta, &ecode, &edetail, &created, &finished, &expires); err != nil {
		return nil, mapErr(err)
	}
	t.StorageProfileID, t.ErrorCode, t.ErrorDetail = fromNullStr(profile), fromNullStr(ecode), fromNullStr(edetail)
	t.Keep = keep != 0
	if err := json.Unmarshal([]byte(files), &t.Files); err != nil {
		return nil, fmt.Errorf("decode transform %s files: %w", t.ID, err)
	}
	if analysis.Valid {
		t.Analysis = json.RawMessage(analysis.String)
	}
	if source.Valid {
		t.Source = json.RawMessage(source.String)
	}
	t.Metadata = json.RawMessage(meta)
	t.CreatedAt, t.FinishedAt, t.ExpiresAt = fromMs(created), fromNullMs(finished), fromMs(expires)
	return &t, nil
}

// CreateTransform inserts a queued transform.
func (s *Store) CreateTransform(ctx context.Context, t *Transform) error {
	meta := string(t.Metadata)
	if meta == "" {
		meta = "{}"
	}
	var source sql.NullString
	if len(t.Source) > 0 {
		source = sql.NullString{String: string(t.Source), Valid: true}
	}
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO transforms (id, project_id, ns, status, source_url, source_json, preset_id, preset_version, kind, cache_key, storage_profile_id,
		   keep, ttl_sec, metadata_json, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.NS, t.Status, t.SourceURL, source, t.PresetID, t.PresetVersion, t.Kind, t.CacheKey, nullStr(t.StorageProfileID),
		boolInt(t.Keep), t.TTLSec, meta, ms(t.CreatedAt), ms(t.ExpiresAt))
	if err != nil {
		return fmt.Errorf("create transform: %w", mapErr(err))
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetTransform returns a transform by id.
func (s *Store) GetTransform(ctx context.Context, id string) (*Transform, error) {
	return scanTransform(s.r.QueryRowContext(ctx, `SELECT `+transformCols+` FROM transforms WHERE id = ?`, id))
}

// ListTransforms returns the newest transforms of a project (limit capped at 200).
func (s *Store) ListTransforms(ctx context.Context, projectID, status string, limit int) ([]*Transform, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q, args := `SELECT `+transformCols+` FROM transforms WHERE project_id = ?`, []any{projectID}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Transform
	for rows.Next() {
		t, err := scanTransform(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// StartTransform moves a queued transform to processing.
func (s *Store) StartTransform(ctx context.Context, id string) (bool, error) {
	res, err := s.w.ExecContext(ctx, `UPDATE transforms SET status = 'processing' WHERE id = ? AND status IN ('queued','processing')`, id)
	if err != nil {
		return false, mapErr(err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// FinishTransform stores the result and marks the transform ready; expires_at
// is recomputed from the finish time so the TTL starts when the result exists.
func (s *Store) FinishTransform(ctx context.Context, t *Transform, now time.Time) (bool, error) {
	files, err := json.Marshal(t.Files)
	if err != nil {
		return false, err
	}
	var analysis sql.NullString
	if len(t.Analysis) > 0 {
		analysis = sql.NullString{String: string(t.Analysis), Valid: true}
	}
	res, err := s.w.ExecContext(ctx,
		`UPDATE transforms SET status = 'ready', source_bytes = ?, result_bytes = ?, duration_ms = ?, result_json = ?, analysis_json = ?,
		   storage_profile_id = ?, finished_at = ?, expires_at = ?
		 WHERE id = ? AND status IN ('queued','processing')`,
		t.SourceBytes, t.ResultBytes, t.DurationMs, string(files), analysis, nullStr(t.StorageProfileID), ms(now), ms(t.ExpiresAt), t.ID)
	if err != nil {
		return false, mapErr(err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// FailTransform marks a transform failed. Its row stays until expires_at so the
// client can read the error.
func (s *Store) FailTransform(ctx context.Context, id, code, detail string, now time.Time) (bool, error) {
	res, err := s.w.ExecContext(ctx,
		`UPDATE transforms SET status = 'failed', error_code = ?, error_detail = ?, finished_at = ?
		 WHERE id = ? AND status IN ('queued','processing')`, code, detail, ms(now), id)
	if err != nil {
		return false, mapErr(err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetTransformExpiry changes when a live transform expires and whether it was kept.
func (s *Store) SetTransformExpiry(ctx context.Context, id string, expires time.Time, keep bool) (bool, error) {
	res, err := s.w.ExecContext(ctx,
		`UPDATE transforms SET expires_at = ?, keep = ? WHERE id = ? AND status IN ('queued','processing','ready','failed')`,
		ms(expires), boolInt(keep), id)
	if err != nil {
		return false, mapErr(err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ExpireTransform marks a transform expired and clears its file list.
func (s *Store) ExpireTransform(ctx context.Context, id string) error {
	_, err := s.w.ExecContext(ctx, `UPDATE transforms SET status = 'expired', result_json = '[]' WHERE id = ?`, id)
	return mapErr(err)
}

// ListExpiredTransforms returns transforms whose time is up, oldest first.
func (s *Store) ListExpiredTransforms(ctx context.Context, now time.Time, limit int) ([]*Transform, error) {
	rows, err := s.r.QueryContext(ctx,
		`SELECT `+transformCols+` FROM transforms WHERE status <> 'expired' AND expires_at <= ? ORDER BY expires_at LIMIT ?`, ms(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Transform
	for rows.Next() {
		t, err := scanTransform(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindCachedTransform returns a ready, unexpired transform with cacheKey.
func (s *Store) FindCachedTransform(ctx context.Context, projectID, cacheKey string, now time.Time) (*Transform, error) {
	return scanTransform(s.r.QueryRowContext(ctx,
		`SELECT `+transformCols+` FROM transforms WHERE project_id = ? AND cache_key = ? AND status = 'ready' AND expires_at > ?
		 ORDER BY created_at DESC LIMIT 1`, projectID, cacheKey, ms(now)))
}

// TransformLoad is a project's live transform count and stored bytes.
type TransformLoad struct{ Active, Bytes int64 }

// TransformLoad counts unfinished transforms and bytes held by ready ones.
func (s *Store) TransformLoad(ctx context.Context, projectID string) (TransformLoad, error) {
	var l TransformLoad
	err := s.r.QueryRowContext(ctx,
		`SELECT coalesce(sum(status IN ('queued','processing')), 0), coalesce(sum(CASE WHEN status = 'ready' THEN result_bytes ELSE 0 END), 0)
		 FROM transforms WHERE project_id = ? AND status <> 'expired'`, projectID).Scan(&l.Active, &l.Bytes)
	return l, mapErr(err)
}
