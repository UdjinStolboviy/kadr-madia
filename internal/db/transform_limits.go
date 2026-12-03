package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// TransformLimits are the per-project limits of transient transforms. A zero
// field means "the server default".
type TransformLimits struct {
	MaxActive int   `json:"max_active,omitempty"` // unfinished transforms at once
	MaxBytes  int64 `json:"max_bytes,omitempty"`  // result bytes held
	MaxTTLSec int   `json:"max_ttl_sec,omitempty"`
}

// GetTransformLimits returns the stored limits (zero values when never set).
func (s *Store) GetTransformLimits(ctx context.Context, projectID string) (TransformLimits, error) {
	var raw sql.NullString
	var l TransformLimits
	if err := s.r.QueryRowContext(ctx, `SELECT transform_limits_json FROM projects WHERE id = ?`, projectID).Scan(&raw); err != nil {
		return l, mapErr(err)
	}
	if raw.Valid && raw.String != "" {
		_ = json.Unmarshal([]byte(raw.String), &l)
	}
	return l, nil
}

// SetTransformLimits stores the limits; the zero value restores the defaults.
func (s *Store) SetTransformLimits(ctx context.Context, projectID string, l TransformLimits, now time.Time) error {
	var v sql.NullString
	if l != (TransformLimits{}) {
		b, _ := json.Marshal(l)
		v = sql.NullString{String: string(b), Valid: true}
	}
	_, err := s.w.ExecContext(ctx, `UPDATE projects SET transform_limits_json = ?, updated_at = ? WHERE id = ?`, v, ms(now), projectID)
	return mapErr(err)
}

// PlatformBackoffRow is one site that is currently backed off for a project.
type PlatformBackoffRow struct {
	ProjectID string
	Site      string
	Until     time.Time
	Failures  int
}

// ListActivePlatformBackoffs returns the backoffs that are still in force.
func (s *Store) ListActivePlatformBackoffs(ctx context.Context, now time.Time) ([]PlatformBackoffRow, error) {
	rows, err := s.r.QueryContext(ctx,
		`SELECT b.project_id, b.site, b.until, b.failures FROM platform_backoff b WHERE b.until > ? ORDER BY b.until DESC`, ms(now))
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []PlatformBackoffRow
	for rows.Next() {
		var r PlatformBackoffRow
		var until int64
		if err := rows.Scan(&r.ProjectID, &r.Site, &until, &r.Failures); err != nil {
			return nil, err
		}
		r.Until = time.UnixMilli(until).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountTransformsByStatus returns the number of transforms of a project per status.
func (s *Store) CountTransformsByStatus(ctx context.Context, projectID string) (map[string]int, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT status, count(*) FROM transforms WHERE project_id = ? GROUP BY status`, projectID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}
