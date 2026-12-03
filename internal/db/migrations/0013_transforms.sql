-- Transient transforms (ADR 0020): fetch a URL, run a preset, hand the result
-- out through short-lived presigned URLs and delete everything afterwards.
-- Results live under transient/ in the private bucket and are owned by the
-- transform row, not by blobs, so they never take part in deduplication.
CREATE TABLE transforms (
  id                 TEXT PRIMARY KEY,
  project_id         TEXT NOT NULL REFERENCES projects(id),
  ns                 TEXT NOT NULL,
  status             TEXT NOT NULL CHECK (status IN ('queued','processing','ready','failed','expired')),
  source_url         TEXT NOT NULL,
  preset_id          TEXT NOT NULL,
  preset_version     INTEGER NOT NULL,
  kind               TEXT NOT NULL,
  cache_key          TEXT NOT NULL,
  storage_profile_id TEXT,
  keep               INTEGER NOT NULL DEFAULT 0,
  ttl_sec            INTEGER NOT NULL,
  source_bytes       INTEGER NOT NULL DEFAULT 0,
  result_bytes       INTEGER NOT NULL DEFAULT 0,
  duration_ms        INTEGER NOT NULL DEFAULT 0,
  result_json        TEXT NOT NULL DEFAULT '[]',
  analysis_json      TEXT,
  metadata_json      TEXT NOT NULL DEFAULT '{}',
  error_code         TEXT,
  error_detail       TEXT,
  created_at         INTEGER NOT NULL,
  finished_at        INTEGER,
  expires_at         INTEGER NOT NULL
);
CREATE INDEX transforms_project ON transforms (project_id, created_at DESC);
CREATE INDEX transforms_expiry  ON transforms (expires_at) WHERE status <> 'expired';
CREATE INDEX transforms_cache   ON transforms (project_id, cache_key) WHERE status = 'ready';
