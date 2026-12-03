# ADR-0020: Transient transforms as expiring blobs in the private bucket

**Status:** Accepted (implemented in M6)

## Context
Products want "fetch this URL, convert it, give me the result, then delete it" without keeping an asset. Two constraints apply: Kadr has little memory (~60–90 MB idle, 2 GB host) and must stay off the read path (ADR-0005); the Cloudflare Tunnel limits request size and its terms forbid serving video through it.

## Decision
- A **transform** is the existing pipeline producing a blob with `transient = 1` and `expires_at`. Its API object is separate (`/v1/transforms`, `trf_…`), with `ttl` from 5 minutes up to a project maximum (hard cap 7 days).
- Sources stream into the job directory on disk with a byte cap and are deleted when the job ends; they are never written to R2.
- Results are written only to the **private** bucket under `transient/{project}/{yyyy}/{mm}/{dd}/{blob}/…` and read from R2 with presigned GETs or kadr-edge signed URLs that expire no later than the transform. One R2 lifecycle rule on `transient/` (8 days) is the backstop for the sweeper.
- Backend-only exception: `GET /v1/transforms/{id}/content` streams results ≤ 25 MB from R2 to the calling backend on the LAN `/v1` listener (never published through the tunnel).
- A result cache reuses a live blob with the same source sha256 and preset version; transient and permanent blobs are never shared. `POST /v1/transforms/{id}/keep` turns a result into an ordinary asset.
- Own limits (concurrency, daily count, daily media minutes, max TTL) and metering; transient bytes do not count against storage quotas.
- ffmpeg and ffprobe always run with `-protocol_whitelist file,pipe`; no tool opens a remote URL itself.

Details: [M6 plan §3](../M6-AUDIO-TRANSFORMS-PLAN.md#3-stage-b-transient-transforms).

## Consequences
- No media bytes in RAM, no end-user traffic through Kadr or the tunnel, and deletion that does not depend on Kadr being up.
- Reuses engines, queue, webhooks, dedup and GC; new code is the API object, sweeper, cache and limits.
- Results are private only; a public CDN URL would need cache purges on expiry.

## Alternatives considered
- **Download into a memory buffer and return the bytes in the HTTP response:** breaks on any large file, ties up a request for minutes and sends media through the tunnel.
- **Ordinary assets deleted by the product later:** works today but leaves cleanup to every product, counts against quotas and leaks files when a product forgets.
- **A separate R2 bucket for transient results:** cleaner lifecycle rules, but one more bucket and credential per storage profile for the same effect as a prefix.
