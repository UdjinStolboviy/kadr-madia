-- Platform imports (ADR 0021): owner opt-in settings per project, the source
-- of an import (also filled for plain URL imports), a per-site backoff and a
-- daily download counter.
ALTER TABLE projects ADD COLUMN platform_imports_enabled_at INTEGER;
ALTER TABLE projects ADD COLUMN platform_imports_enabled_by TEXT;
ALTER TABLE projects ADD COLUMN platform_imports_enabled_ip TEXT;
ALTER TABLE projects ADD COLUMN platform_imports_ack_version INTEGER;
ALTER TABLE projects ADD COLUMN platform_imports_sites_json TEXT;
ALTER TABLE projects ADD COLUMN platform_imports_daily_limit INTEGER;
ALTER TABLE assets ADD COLUMN source_json TEXT;
ALTER TABLE transforms ADD COLUMN source_json TEXT;
CREATE INDEX assets_platform_source ON assets (project_id, json_extract(source_json, '$.platform.site'), json_extract(source_json, '$.platform.id'))
  WHERE source_json IS NOT NULL;
CREATE TABLE platform_backoff (
  project_id TEXT NOT NULL REFERENCES projects(id),
  site       TEXT NOT NULL,
  until      INTEGER NOT NULL,
  failures   INTEGER NOT NULL,
  PRIMARY KEY (project_id, site)
) WITHOUT ROWID;
CREATE TABLE platform_downloads (
  project_id TEXT NOT NULL REFERENCES projects(id),
  day        TEXT NOT NULL,
  n          INTEGER NOT NULL,
  PRIMARY KEY (project_id, day)
) WITHOUT ROWID;
