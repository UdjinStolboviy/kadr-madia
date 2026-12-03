-- kadr:bump-schema-version
-- Audio: allow kind = 'audio' on presets, blobs and assets (same writable_schema
-- procedure as 0005_files.sql, no stored data changes), plus the audio quota and
-- usage counters and the per-blob analysis document (blobs.audio_json: source
-- facts, loudness, tags, waveform preview and per-rendition codec details;
-- stored on the blob because deduplicated assets share it).
ALTER TABLE namespaces ADD COLUMN quota_audio_sec_month INTEGER;
ALTER TABLE usage_daily ADD COLUMN audio_sec INTEGER NOT NULL DEFAULT 0;
ALTER TABLE blobs ADD COLUMN audio_json TEXT;
PRAGMA writable_schema = ON;
UPDATE sqlite_master
   SET sql = replace(sql, 'CHECK (kind IN (''image'',''video'',''file''))', 'CHECK (kind IN (''image'',''video'',''file'',''audio''))')
 WHERE type = 'table' AND name IN ('presets', 'blobs', 'assets');
PRAGMA writable_schema = OFF;
