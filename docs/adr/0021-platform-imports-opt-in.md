# ADR-0021: Platform imports (yt-dlp) are owner opt-in, sandboxed and audited

**Status:** Accepted (implemented in M6)

## Context
Users want to import media from YouTube, TikTok, Instagram and similar sites by link. This is technically easy with yt-dlp, but most platforms forbid downloading in their terms, the content is usually copyrighted, platforms block server IPs, and yt-dlp makes its own network requests outside Kadr's SSRF-safe fetcher.

## Decision
- **Off by default, three switches:** yt-dlp installed on the host, the project setting turned on by an **owner** after a warning modal (two checkboxes, typed project slug, step-up authentication, versioned text, audit log entry), and the `imports:platform` key scope. AI agents can never enable it.
- Allowlisted extractors only (`--use-extractors`), never `generic`; no cookies or accounts, no DRM circumvention (`--allow-unplayable-formats` is never used), no live streams, no playlists, no `--exec`.
- All yt-dlp traffic goes through a per-job local CONNECT proxy that applies the same address checks as `safehttp.Fetcher`; downloads go to the job directory with `--max-filesize` and a duration filter; ffmpeg only touches local files.
- yt-dlp is a pinned, checksum-verified standalone binary in `/opt/kadr/bin`, updated by an owner from the admin console or the CLI (audited), run without a shell, with a minimal environment and timeouts inside the systemd sandbox.
- Per-site backoff on rate limiting, a dedicated pool with concurrency 1, daily limits, alerts, and a takedown action that deletes every asset and transform of a source.

Details: [M6 plan §4](../M6-AUDIO-TRANSFORMS-PLAN.md#4-stage-c-platform-imports-youtube-tiktok-).

## Consequences
- The feature exists for those who need it, while responsibility is explicitly accepted and recorded by the project owner.
- yt-dlp needs regular updates; failures after platform changes surface as `platform_failed` and alerts, not silent breakage.
- The egress proxy is extra code, but it keeps the SSRF guarantees for a tool Kadr does not control.

## Alternatives considered
- **Not supporting platforms at all:** safest, but users would run yt-dlp elsewhere and import the files anyway, without the limits and audit trail.
- **Enabled by default with a disclaimer in the docs:** shifts no responsibility and exposes every installation's IP to blocking.
- **yt-dlp as a Python library or a resident service:** more memory and a Python runtime in the process tree; the one-off CLI matches ADR-0012 (rclone).
