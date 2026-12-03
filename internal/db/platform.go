package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// DefaultPlatformDailyLimit is the number of platform downloads per project and day.
const DefaultPlatformDailyLimit = 100

// PlatformSettings is the owner opt-in of a project (ADR 0021).
type PlatformSettings struct {
	EnabledAt  *time.Time
	EnabledBy  *string
	EnabledIP  *string
	AckVersion int
	Sites      []string // nil = every supported site
	DailyLimit int
}

// Enabled reports whether platform imports are on.
func (p PlatformSettings) Enabled() bool { return p.EnabledAt != nil }

// GetPlatformSettings returns the platform settings of a project.
func (s *Store) GetPlatformSettings(ctx context.Context, projectID string) (PlatformSettings, error) {
	var ps PlatformSettings
	var at, ack, limit sql.NullInt64
	var by, ip, sites sql.NullString
	err := s.r.QueryRowContext(ctx,
		`SELECT platform_imports_enabled_at, platform_imports_enabled_by, platform_imports_enabled_ip, platform_imports_ack_version,
		        platform_imports_sites_json, platform_imports_daily_limit FROM projects WHERE id = ?`, projectID).
		Scan(&at, &by, &ip, &ack, &sites, &limit)
	if err != nil {
		return ps, mapErr(err)
	}
	ps.EnabledAt, ps.EnabledBy, ps.EnabledIP = fromNullMs(at), fromNullStr(by), fromNullStr(ip)
	ps.AckVersion = int(ack.Int64)
	ps.DailyLimit = int(limit.Int64)
	if ps.DailyLimit <= 0 {
		ps.DailyLimit = DefaultPlatformDailyLimit
	}
	if sites.Valid {
		if err := json.Unmarshal([]byte(sites.String), &ps.Sites); err != nil {
			return ps, fmt.Errorf("project %s: platform sites: %w", projectID, err)
		}
	}
	return ps, nil
}

// EnablePlatformImports turns the setting on, recording who accepted which text.
func (s *Store) EnablePlatformImports(ctx context.Context, projectID, adminID, ip string, ackVersion int, sites []string, now time.Time) error {
	var sitesJSON sql.NullString
	if sites != nil {
		b, _ := json.Marshal(sites)
		sitesJSON = sql.NullString{String: string(b), Valid: true}
	}
	_, err := s.w.ExecContext(ctx,
		`UPDATE projects SET platform_imports_enabled_at = ?, platform_imports_enabled_by = ?, platform_imports_enabled_ip = ?,
		   platform_imports_ack_version = ?, platform_imports_sites_json = ?, updated_at = ? WHERE id = ?`,
		ms(now), adminID, ip, ackVersion, sitesJSON, ms(now), projectID)
	return mapErr(err)
}

// DisablePlatformImports turns the setting off (the acceptance record stays in the audit log).
func (s *Store) DisablePlatformImports(ctx context.Context, projectID string, now time.Time) error {
	_, err := s.w.ExecContext(ctx,
		`UPDATE projects SET platform_imports_enabled_at = NULL, platform_imports_enabled_by = NULL, platform_imports_enabled_ip = NULL,
		   platform_imports_ack_version = NULL, updated_at = ? WHERE id = ?`, ms(now), projectID)
	return mapErr(err)
}

// SetPlatformSites narrows the allowed sites (nil = every supported site) and the daily limit (0 = default).
func (s *Store) SetPlatformSites(ctx context.Context, projectID string, sites []string, dailyLimit int, now time.Time) error {
	var sitesJSON sql.NullString
	if sites != nil {
		b, _ := json.Marshal(sites)
		sitesJSON = sql.NullString{String: string(b), Valid: true}
	}
	_, err := s.w.ExecContext(ctx,
		`UPDATE projects SET platform_imports_sites_json = ?, platform_imports_daily_limit = ?, updated_at = ? WHERE id = ?`,
		sitesJSON, nullInt(ptrIf(int64(dailyLimit), dailyLimit > 0)), ms(now), projectID)
	return mapErr(err)
}

func ptrIf(v int64, ok bool) *int64 {
	if !ok {
		return nil
	}
	return &v
}

// PlatformBackoff returns when a site may be used again for the project.
func (s *Store) PlatformBackoff(ctx context.Context, projectID, site string) (until time.Time, failures int, err error) {
	var u, f int64
	err = s.r.QueryRowContext(ctx, `SELECT until, failures FROM platform_backoff WHERE project_id = ? AND site = ?`, projectID, site).Scan(&u, &f)
	if err == sql.ErrNoRows {
		return time.Time{}, 0, nil
	}
	if err != nil {
		return time.Time{}, 0, err
	}
	return fromMs(u), int(f), nil
}

// RecordPlatformRateLimit pauses a site: 15 minutes, doubling per consecutive
// failure up to 6 hours. It returns the new end of the pause.
func (s *Store) RecordPlatformRateLimit(ctx context.Context, projectID, site string, now time.Time) (time.Time, error) {
	var until time.Time
	err := s.InTx(ctx, func(tx *Store) error {
		_, failures, err := tx.PlatformBackoff(ctx, projectID, site)
		if err != nil {
			return err
		}
		d := 15 * time.Minute << min(failures, 5)
		d = min(d, 6*time.Hour)
		until = now.Add(d)
		_, err = tx.w.ExecContext(ctx,
			`INSERT INTO platform_backoff (project_id, site, until, failures) VALUES (?, ?, ?, ?)
			 ON CONFLICT(project_id, site) DO UPDATE SET until = excluded.until, failures = excluded.failures`,
			projectID, site, ms(until), failures+1)
		return err
	})
	return until, err
}

// ClearPlatformBackoff forgets the failures of a site after a successful download.
func (s *Store) ClearPlatformBackoff(ctx context.Context, projectID, site string) error {
	_, err := s.w.ExecContext(ctx, `DELETE FROM platform_backoff WHERE project_id = ? AND site = ?`, projectID, site)
	return err
}

// ReservePlatformDownload counts one download for the UTC day of now and
// reports false (without counting) when limit is reached.
func (s *Store) ReservePlatformDownload(ctx context.Context, projectID string, now time.Time, limit int) (bool, error) {
	day := now.UTC().Format("2006-01-02")
	ok := false
	err := s.InTx(ctx, func(tx *Store) error {
		var n int64
		err := tx.r.QueryRowContext(ctx, `SELECT n FROM platform_downloads WHERE project_id = ? AND day = ?`, projectID, day).Scan(&n)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if int(n) >= limit {
			return nil
		}
		ok = true
		_, err = tx.w.ExecContext(ctx,
			`INSERT INTO platform_downloads (project_id, day, n) VALUES (?, ?, 1)
			 ON CONFLICT(project_id, day) DO UPDATE SET n = n + 1`, projectID, day)
		return err
	})
	return ok, err
}

// PlatformDownloadsToday returns today's counter.
func (s *Store) PlatformDownloadsToday(ctx context.Context, projectID string, now time.Time) (int, error) {
	var n int64
	err := s.r.QueryRowContext(ctx, `SELECT n FROM platform_downloads WHERE project_id = ? AND day = ?`, projectID, now.UTC().Format("2006-01-02")).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return int(n), err
}

// SetAssetSource stores the source document of an asset (assets.source_json).
func (s *Store) SetAssetSource(ctx context.Context, assetID string, source json.RawMessage) error {
	_, err := s.w.ExecContext(ctx, `UPDATE assets SET source_json = ? WHERE id = ?`, string(source), assetID)
	return mapErr(err)
}

// SetTransformSource stores the source document of a transform.
func (s *Store) SetTransformSource(ctx context.Context, id string, source json.RawMessage) error {
	_, err := s.w.ExecContext(ctx, `UPDATE transforms SET source_json = ? WHERE id = ?`, string(source), id)
	return mapErr(err)
}

// GetAssetSource returns assets.source_json (nil when unset).
func (s *Store) GetAssetSource(ctx context.Context, assetID string) (json.RawMessage, error) {
	var v sql.NullString
	if err := s.r.QueryRowContext(ctx, `SELECT source_json FROM assets WHERE id = ?`, assetID).Scan(&v); err != nil {
		return nil, mapErr(err)
	}
	if !v.Valid {
		return nil, nil
	}
	return json.RawMessage(v.String), nil
}

// SourceMatch selects assets and transforms by their platform source.
type SourceMatch struct {
	Site string // required
	ID   string // platform video id; empty matches the whole site
}

// ListAssetIDsBySource returns the live asset ids of a project imported from a platform source.
func (s *Store) ListAssetIDsBySource(ctx context.Context, projectID string, m SourceMatch) ([]string, error) {
	q := `SELECT id FROM assets WHERE project_id = ? AND deleted_at IS NULL AND json_extract(source_json, '$.platform.site') = ?`
	args := []any{projectID, m.Site}
	if m.ID != "" {
		q += ` AND json_extract(source_json, '$.platform.id') = ?`
		args = append(args, m.ID)
	}
	return s.queryIDs(ctx, q+` ORDER BY created_at`, args...)
}

// ListTransformIDsBySource returns the unexpired transform ids of a project from a platform source.
func (s *Store) ListTransformIDsBySource(ctx context.Context, projectID string, m SourceMatch) ([]string, error) {
	q := `SELECT id FROM transforms WHERE project_id = ? AND status <> 'expired' AND json_extract(source_json, '$.platform.site') = ?`
	args := []any{projectID, m.Site}
	if m.ID != "" {
		q += ` AND json_extract(source_json, '$.platform.id') = ?`
		args = append(args, m.ID)
	}
	return s.queryIDs(ctx, q+` ORDER BY created_at`, args...)
}

func (s *Store) queryIDs(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
