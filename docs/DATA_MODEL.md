# Data Model

Full schema: [`internal/db/migrations/0001_init.sql`](../internal/db/migrations/0001_init.sql) plus [`0002_images.sql`](../internal/db/migrations/0002_images.sql) (M1: `assets.preset_id/preset_version`, `namespaces.quota_alert_level`, indexes).

## Diagram

```mermaid
erDiagram
  projects ||--o{ api_keys : has
  projects ||--o{ signing_keys : has
  projects }o--|| storage_profiles : uses
  projects ||--o{ presets : has
  presets ||--o{ preset_versions : versions
  projects ||--o{ namespaces : has
  projects ||--o{ uploads : has
  projects ||--o{ assets : has
  assets }o--o| blobs : references
  blobs ||--o{ renditions : has
  projects ||--o{ webhook_endpoints : has
  projects ||--o{ events : emits
  events ||--o{ webhook_deliveries : "fan-out"
  webhook_endpoints ||--o{ webhook_deliveries : receives
  projects ||--o{ cloud_connections : has
  agent_tokens ||--o{ agent_approvals : requests
  assets ||--o| asset_moderation : "moderated by"
```

Later migrations: `0005_files.sql` (documents), `0006_agents.sql` (`agent_tokens`, `agent_approvals`, `asset_moderation`; see [AGENTS.md](AGENTS.md)), `0007_audit_agent_actor.sql` (`audit_log.actor_type = 'agent'`), `0008_rendition_encoder.sql` (`renditions.encoder`), `0009_oauth.sql` (`oauth_clients`, `oauth_grants`, `agent_tokens.oauth_client_id/refresh_hash`), `0010_agent_schedules.sql` (`agent_schedules`, `agent_runs`).

## Key decisions

| Decision | Why |
|---|---|
| **Asset / Blob / Rendition** | An Asset is the product's logical entity (with metadata and namespace). A Blob is the physical processing result, shared by duplicates. A Rendition is a concrete file in R2. This enables dedup, refcount GC and reprocessing without changing the asset ID. |
| **Unique `(project, visibility, preset, version, sha256)` on blobs** | The dedup boundary: different projects never share files (isolation), and private never becomes public through dedup. |
| **Immutable `preset_versions`** | Reproducibility; changing a preset never breaks existing URLs. |
| **`reserved_bytes`** | Quota is reserved when the ticket is created (from `declared_bytes`) and settled after processing — concurrent uploads cannot exceed the limit. |
| **Outbox (`events` + `webhook_deliveries`)** | The event is written in the same transaction as the state change — no lost or "phantom" webhooks. |
| **`jobs` with `lease_until`** | A crashed worker never loses a job: an expired lease puts it back in the queue. |
| **Secrets only as `*_enc`** | AES-256-GCM, envelope encryption with the master key (see SECURITY.md). |
| **API keys as hashes** | The database holds no usable API secret. Agent tokens likewise; held agent requests and their results are AES-GCM envelopes (they may contain credentials or issued keys). |
| **Unix milliseconds, ULIDs** | Time-sortable, no timezone issues; prefixed ULIDs are readable in logs. |

## R2 object keys

```
kadr-private/tmp/{project}/{upload_id}                                  # sources, 1-day lifecycle
kadr-{private|public}/{project}/{kind}/{yyyy}/{mm}/{blob_id}/{file}     # renditions
kadr-{private|public}/{project}/{kind}/{yyyy}/{mm}/{blob_id}/hls/…      # HLS package
kadr-private/originals/{project}/{kind}/{yyyy}/{mm}/{blob_id}.{ext}     # if retainOriginal
kadr-private/transient/{project}/{transform_id}/{file}                  # transient transform results, deleted at expiry (R2 lifecycle backstop)
kadr-system/litestream/kadr.db/…                                        # database replica
```

`{kind}` is `image`, `video`, `file` or `audio`; `{yyyy}/{mm}` is the blob's creation month (UTC). `{file}` says what the object is:

| Rendition | File |
|---|---|
| image / poster / document thumbnail | `main-1080x1350.avif`, `poster-640x360.avif`, `thumb-480x679.webp` (`{name}-{w}x{h}.{format}`) |
| video | `main-720p-av1.mp4`, `main-480p-h264.mp4` (`{name}-{height}p-{codec}.mp4`) |
| document | `main.pdf` |
| audio | `main-opus-96k.webm`, `main-flac.flac`, `waveform.json` (`{name}-{codec}-{bitrate}k.{format}`) |

Why this layout:

- **Browsable and partitioned.** Kind and month prefixes let R2 lifecycle rules, cost reports and bulk operations target a slice ("videos older than a year") without the database; the file name tells what an object is (role, size, codec) when looking at a bucket or a download.
- **No end-user names in keys.** A blob is shared by every asset with the same content and preset (deduplication), file names are personal data that would end up in public URLs and CDN logs, and renaming must not move objects. Downloads get their human name from `Content-Disposition` (`download` in signed URLs; the original filename for documents).
- **Unguessable.** `blob_id` is a ULID (80 bits of randomness), so public URLs cannot be enumerated.
- **Compatible.** Every rendition row stores its full key, so objects written with the earlier `{project}/{blob_id}/{name}.{format}` layout keep working; nothing is moved. Clients must use the `url`/`key` returned by the API and never build keys themselves.

The namespace is not part of the key: this lets Blobs be shared between assets, and namespace deletion is done through the database (`purge_namespace` → refcount → GC).

## Working with SQLite

- One writer connection (writes serialized in the application, no `SQLITE_BUSY`) + a reader pool of `NumCPU`.
- Short transactions; no network calls (R2, webhooks) inside a transaction.
- Queries live in one place per aggregate, ready for `sqlc`; the `Store` interface hides the dialect to keep the Postgres path open (S3 in the ROADMAP).
- Nightly `PRAGMA optimize` and `wal_checkpoint(TRUNCATE)`; `VACUUM INTO` for snapshots.
- Retention: `events` 30 days, `webhook_deliveries` 30 days, `jobs` (succeeded/cancelled) 7 days, `jobs` (dead) 30 days, `idempotency_keys` 24 h, `audit_log` 1 year.


## M6 tables and columns

| Migration | Adds |
|---|---|
| `0012_audio.sql` | `kind = 'audio'` on presets, blobs and assets; `blobs.audio_json` (analysis document: source facts, loudness, tags, waveform preview, decision; shared by deduplicated assets); `namespaces.quota_audio_sec_month`; `usage_daily.audio_sec` |
| `0013_transforms.sql` | `transforms` (status, source URL, preset version, cache key, `keep`, TTL, result files as JSON, analysis, error, `expires_at`). Results are owned by the row, never by blobs, so they do not take part in deduplication or quota |
| `0014_platform_imports.sql` | `projects.platform_imports_*` (enabled at/by/IP, accepted text version, allowed sites, daily limit), `assets.source_json` and `transforms.source_json` (also filled for plain URL and cloud imports), `platform_backoff(project, site, until, failures)`, `platform_downloads(project, day, n)` |
