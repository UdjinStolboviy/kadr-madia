-- Per-project limits of transient transforms (NULL = the built-in defaults).
ALTER TABLE projects ADD COLUMN transform_limits_json TEXT;
