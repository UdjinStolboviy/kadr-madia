# M6 plan: audio, transient transforms, platform imports

**Status:** Implemented (stages A, B and C; see "Implementation notes" at the end for the differences from this plan). Decisions: [ADR-0019](adr/0019-audio-opus-first.md), [ADR-0020](adr/0020-transient-transforms.md), [ADR-0021](adr/0021-platform-imports-opt-in.md).

This document is the implementation plan. When a stage ships, its contract moves into [API.md](API.md), [PIPELINES.md](PIPELINES.md), [DATA_MODEL.md](DATA_MODEL.md) and [SECURITY.md](SECURITY.md), and this file keeps only what is still open.

## 0. Goals and non-negotiables

| Goal | What it means |
|---|---|
| **Audio as a first-class kind** | Voice messages, podcasts and music: upload, import, compress, store, deliver, exactly like images, video and documents. |
| **Save space without audible loss, or save as much as possible** | Modern codecs (Opus, FLAC), measured choices instead of fixed bitrates, never store a file larger than needed, never upscale the bitrate of a lossy source. |
| **Transient transforms** | "Here is a URL: fetch it, convert it, give me the result, then forget it." The result lives for a TTL and is deleted with its source. |
| **Platform downloads (YouTube, TikTok, …)** | Possible, but **off by default**. Only the project owner turns them on, after a warning modal they have to confirm, recorded in the audit log. |

Principles that do not change (ADR-0004, ADR-0005):

1. **Kadr stays off the read path.** End users never download results through Kadr or the tunnel. Results go to R2 and are read from there (CDN, kadr-edge or presigned GET).
2. **No media in RAM.** Every download streams into the job's directory `/var/lib/kadr/tmp/<job_id>/` with a byte cap. The directory is removed in a `defer` and by the startup sweeper. ffmpeg reads local files only.
3. **One pipeline.** Audio, transforms and platform imports reuse the queue, leases, retries, webhooks, quotas, dedup, GC and storage drivers. New code covers only what is really new.

## 1. Stages and estimates

| Stage | Scope | Estimate | Depends on |
|---|---|---|---|
| **A0** | Playback matrix and fixtures for audio formats (§2.9) | 1 day | — |
| **A** | `kind = audio`: engine, presets, modes, analysis, waveform, cover, tags, API/SDK/admin | 7–8 days | A0 |
| **B** | Transient transforms: `expires_at`, `/v1/transforms`, cache, sweeper, limits | 4–5 days | A (for audio outputs), works for image/video without A |
| **C** | Platform imports: yt-dlp, egress proxy, owner opt-in with warning modal | 4 days | B |
| **D** | Follow-ups: transcription (whisper.cpp), Opus audio in AV1 video, audio previews | later | A |

Each stage ships on its own and is usable without the next one.

---

## 2. Stage A: audio (`kind = "audio"`)

### 2.1 Formats and why

| Role | Codec / container | File | Why |
|---|---|---|---|
| **Main (lossy)** | **Opus** in WebM | `main-opus-96k.webm` | Best quality per bit of any widely supported codec; one codec for speech and music (SILK + CELT hybrid switches by itself); always 48 kHz; open and royalty-free. At 96–128 kbit/s stereo it is transparent for most music; at 24–32 kbit/s mono speech is clear. |
| Compatibility (optional) | **AAC-LC** in M4A (`+faststart`) | `compat-aac-64k.m4a` | Plays everywhere, including old iOS and e-mail/in-app players. Only stored when a preset asks for it (§2.9 decides the default). |
| Messaging (optional) | Opus in **Ogg** | `main-opus-24k.ogg` | The voice-note format of Telegram, WhatsApp and Signal; useful when a product forwards voice notes to messengers. |
| **Lossless** | **FLAC** (level 8) | `main-flac.flac` | 40–60 % smaller than WAV with bit-exact audio. Used only for lossless sources (WAV, AIFF, ALAC, FLAC). |

Not produced: MP3 (worse than Opus and AAC at every bitrate), WAV/AIFF (uncompressed), HE-AAC (the Debian ffmpeg has no `libfdk_aac`; Opus beats it anyway), Vorbis (superseded by Opus).

**Accepted inputs** (detected by content with ffprobe, never by name): MP3, AAC/M4A, ALAC, Opus/Ogg, Vorbis, FLAC, WAV, AIFF, CAF, AMR-NB/WB (phone voice notes), WMA, WebM/MKA, and **video containers** (MP4, MOV, WebM, MKV) whose audio track is extracted when the preset is an audio preset. A preset's `limits.accept` narrows the list.

### 2.2 Size rules: save space without losing quality

These rules apply to every audio preset, in this order:

1. **Analysis first** (one decode pass, §2.4): loudness, true peak, near-mono, silence and source bitrate.
2. **Near-mono → mono.** A "stereo" file whose side signal is ≥ 40 dB below the mid signal (typical for phone recordings, many podcasts and old records) is encoded as mono. Same sound, about half the bitrate.
3. **Never upscale a lossy source.** Effective Opus bitrate = `max(minBitrate, min(target, 0.8 × source_kbps))` when the source is lossy (MP3, AAC, Vorbis, AMR, WMA). Opus at 80 % of an MP3/AAC bitrate is at least as good, and encoding a 64k MP3 at 128k only wastes bytes. A second lossy generation is still a loss, which rule 4 avoids.
4. **Passthrough when it is already good.** If the source is already Opus or AAC at or below the effective bitrate and needs no processing (no loudness normalisation, trim or downmix), it is **remuxed** with metadata stripped and not re-encoded: no generation loss, no CPU. WhatsApp/Telegram voice notes (Opus 16–32k) take this path.
5. **Keep the smaller file.** If the encoded result is not at least `minSavingsPercent` (default 5 %) smaller than the source and the source is a format the clients play (Opus, AAC, MP3), the source is stored remuxed instead (reason `no_savings`, the same rule as PDFs).
6. **Lossless stays lossless.** In `audio-lossless`, a lossless source becomes FLAC. A lossy source is never "converted to lossless" (a bigger file with the same quality): it is passed through as in rule 4.

Expected sizes per minute (encoded at the target bitrate):

| Preset | Bitrate | Per minute | Typical source | Saving |
|---|---|---|---|---|
| `audio-voice` | Opus 24k mono | ~180 KB | iPhone Voice Memo AAC 64k (~480 KB) | ~62 % |
| `audio-podcast` | Opus 48k mono | ~360 KB | MP3 128k stereo (~960 KB) | ~62 % |
| `audio-music` | Opus 128k stereo | ~960 KB | MP3 320k (~2.4 MB) | ~60 % |
| `audio-music` | Opus 128k stereo | ~960 KB | WAV 16/44.1 (~10 MB) | ~90 % |
| `audio-lossless` | FLAC 8 | ~5–6 MB | WAV 16/44.1 (~10 MB) | 40–50 %, bit-exact |

Golden tests (§2.10) turn these into ceilings.

### 2.3 Presets and modes

Seeded into every project, like the image/video/file modes (`internal/pipeline/modes.go`). `mode` on uploads, imports and transforms resolves to `audio-<mode>` for audio content.

| slug | Purpose | Encoding | Processing |
|---|---|---|---|
| `audio-compact` (mode) | Smallest file that still sounds good | Opus VBR 48k stereo / 32k mono | near-mono → mono |
| `audio-balanced` (mode, default) | The golden middle | Opus VBR 96k stereo / 48k mono | near-mono → mono |
| `audio-quality` (mode) | Transparent | Opus VBR 160k stereo / 80k mono | near-mono → mono |
| `audio-voice` | Voice messages, calls | Opus 24k mono, `application=voip` | high-pass 80 Hz, trim leading/trailing silence, loudness −16 LUFS |
| `audio-podcast` | Podcasts, lectures, audiobooks | Opus 48k mono / 64k stereo, `application=audio` | loudness −16 LUFS, true peak −1.5 dBTP; chapters kept |
| `audio-music` | Music | Opus 128k stereo | **no** loudness change (the master is untouched); loudness is measured and returned for client-side normalisation |
| `audio-lossless` | Archive, masters | FLAC level 8 (lossless sources), passthrough otherwise | none |

All of them strip metadata from the file except the tag whitelist (§2.6), produce a waveform, and extract the cover art when present.

**Parameter schema (`params_json`, kind `audio`):**

```jsonc
{
  "kind": "audio",
  "outputs": [
    { "name": "main",   "codec": "opus", "container": "webm", "bitrate": "96k", "monoBitrate": "48k", "minBitrate": "16k", "application": "audio" },
    { "name": "compat", "codec": "aac",  "container": "m4a",  "bitrate": "96k", "monoBitrate": "64k" }   // optional
    // { "name": "main", "codec": "flac", "container": "flac", "compressionLevel": 8 }
    // { "name": "voice", "codec": "opus", "container": "ogg", "bitrate": "24k" }
  ],
  "channels": "auto",            // "auto" (near-mono → mono) | "mono" | "stereo" | "source"
  "nearMonoThresholdDb": -40,
  "loudness": { "mode": "measure" },   // "measure" | "normalize" (+ "targetLufs": -16, "truePeakDb": -1.5, "lra": 11)
  "filters": { "highpassHz": null, "trimSilence": null },   // trimSilence: { "thresholdDb": -50, "keepSec": 0.3 }
  "passthrough": true,           // rule 4
  "minSavingsPercent": 5,        // rule 5
  "tags": "music",               // "strip" | "music" (whitelist §2.6)
  "waveform": { "bins": 1000, "previewBins": 64 },   // null = off
  "cover": { "maxSide": 512, "maxBytes": 20480, "formats": ["avif"] },  // null = off
  "limits": { "maxInputBytes": 2147483648, "maxDurationSec": 14400, "accept": ["mp3","aac","alac","opus","vorbis","flac","wav","aiff","caf","amr","wma","webm","mp4","mov","mkv"] },
  "retainOriginal": false
}
```

Admin validation: `codec` opus | aac | flac; `container` webm | ogg | m4a | flac, with a valid pair (opus → webm/ogg, aac → m4a, flac → flac); Opus bitrate 6k–256k, AAC 32k–320k; `targetLufs` −30…−9; `truePeakDb` −9…0; `maxDurationSec` ≤ 6 h; at most one `main` output.

### 2.4 Engine (`internal/engine/audio`)

A new engine next to `engine/video`, using the same ffmpeg/ffprobe helpers (process runner, `-progress`, timeouts, `nice`/`ionice`).

```mermaid
flowchart LR
  A[source in job dir] --> B[ffprobe: format whitelist,<br/>audio stream, duration, codec, bitrate]
  B -- no audio / too long --> X[failed]
  B --> C[analysis pass:<br/>loudnorm measure + mid/side energy<br/>+ silence + PCM peaks for waveform]
  C --> D{passthrough?}
  D -- yes --> E[remux, -map_metadata -1, tag whitelist]
  D -- no --> F[encode pass per output<br/>filters → loudnorm linear → libopus / aac / flac]
  E & F --> G{smaller than source?}
  G -- no --> E
  C --> H[waveform.json]
  B --> I[attached picture → image engine → cover AVIF ≤ 20 KB + ThumbHash]
  E & F & H & I --> J[PUT to R2] --> K[asset.ready]
```

**Probe.** `ffprobe -v error -format_whitelist <list> -protocol_whitelist file -show_streams -show_format -of json in`, 10 s timeout. Errors: no audio stream → `no_audio_stream`; duration over the limit → `too_long`; an unknown demuxer → `unsupported_media`. The existing video probe's "no video stream found" stays for video presets.

**Analysis pass** (one decode, all measurements at once):

```bash
ffmpeg -hide_banner -nostdin -protocol_whitelist file,pipe -i in -vn \
  -filter_complex "[0:a:0]asplit=3[a][b][c];
     [a]loudnorm=I=-16:TP=-1.5:LRA=11:print_format=json[la];[la]anullsink;
     [b]pan=stereo|c0=0.5*c0+0.5*c1|c1=0.5*c0-0.5*c1,astats=metadata=1:reset=0[ms];[ms]anullsink;
     [c]aresample=8000,aformat=sample_fmts=s16:channel_layouts=mono[pcm]" \
  -map "[pcm]" -f s16le pipe:1
```

- `loudnorm` JSON on stderr → integrated LUFS, true peak, LRA, plus the measured values for the linear second pass.
- `astats` on mid/side → near-mono decision (side RMS − mid RMS ≤ `nearMonoThresholdDb`). Skipped for mono sources.
- 8 kHz mono PCM streamed to Go → peaks computed on the fly into `bins` buckets (constant memory, no PCM on disk).
- Silence for `trimSilence` from `silencedetect` (voice preset only).

**Encode pass (example `audio-podcast`, stereo source that is near-mono):**

```bash
nice -n 10 ionice -c3 ffmpeg -hide_banner -nostdin -y -protocol_whitelist file,pipe -i in \
  -map 0:a:0 -vn -sn -dn -map_metadata -1 -map_chapters 0 \
  -af "aresample=48000,pan=mono|c0=0.5*c0+0.5*c1,loudnorm=I=-16:TP=-1.5:LRA=11:measured_I=…:measured_TP=…:measured_LRA=…:measured_thresh=…:offset=…:linear=true" \
  -c:a libopus -b:a 48k -vbr on -compression_level 10 -application audio -frame_duration 20 \
  -f webm -cues_to_front 1 -progress pipe:1 out.webm
```

- Opus: `-vbr on`, `compression_level 10` (cheap for audio), `frame_duration 20`. Voice uses `-application voip`.
- AAC: native `aac` encoder, `-movflags +faststart`.
- FLAC: `-c:a flac -compression_level 8`, original sample rate and bit depth.
- WebM gets cues at the front (`-cues_to_front 1`) so seeking works before the whole file arrives; M4A gets `+faststart`.

**Cost.** Opus and FLAC encode at roughly 100–300× realtime on one core; the analysis pass costs about the same as one encode. A one-hour podcast takes well under a minute of CPU. Memory per job is ~30–60 MB. Timeout per pass: `duration × 0.5 + 60 s`.

**Pool.** A new `audio` pool, `KADR_AUDIO_CONCURRENCY` (default 2), job kind `process_audio`, heartbeat leases like `video`. Progress from `-progress` (0–20 % analysis, 20–95 % encode, 95–100 % upload).

### 2.5 Renditions and storage keys

Following ADR-0016:

```
{project}/audio/{yyyy}/{mm}/{blob_id}/main-opus-96k.webm
{project}/audio/{yyyy}/{mm}/{blob_id}/compat-aac-64k.m4a
{project}/audio/{yyyy}/{mm}/{blob_id}/main-flac.flac
{project}/audio/{yyyy}/{mm}/{blob_id}/cover-512x512.avif
{project}/audio/{yyyy}/{mm}/{blob_id}/waveform.json
```

`{file}` for audio is `{name}-{codec}-{kbps}k.{ext}` (lossy) or `{name}-{codec}.{ext}` (lossless). The bitrate in the name is the **effective** one after rules 2–4. Content types: `audio/webm`, `audio/ogg`, `audio/mp4`, `audio/flac`, `application/json`. Cache headers as for other renditions. Audio is delivered **inline** (players need it), with `download` available on signed URLs as for every kind.

### 2.6 Tags and privacy

- Files never keep arbitrary metadata (`-map_metadata -1`); for `tags: "music"` only a whitelist is written back into the file **and** returned in the API: `title`, `artist`, `album`, `album_artist`, `track`, `disc`, `year`, `genre`, `composer`.
- Never kept: comments, encoder/software, `location` / `com.apple.quicktime.location` (GPS in iPhone recordings), lyrics, embedded files, URLs, ID3 `PRIV`/`GEOB` frames.
- `tags: "strip"` (voice) keeps nothing.
- Tag values are sanitised: valid UTF-8, control characters removed, ≤ 256 chars each, ≤ 4 KB in total.
- Cover art (ID3 `APIC`, MP4 `covr`, FLAC `PICTURE`, attached-pic streams) goes through the image engine like a poster: ≤ 512 px, ≤ 20 KB AVIF, ThumbHash and dominant colour. The original picture is never stored.

### 2.7 Waveform

`waveform.json` (≈ 2–4 KB, cached like a rendition):

```json
{ "version": 1, "duration_ms": 183420, "bins": 1000, "peaks": [0, 12, 87, 255, …] }
```

`peaks` are the max absolute amplitude per bin, scaled 0–255 (log-ish curve so speech is visible). A 64-bin `waveform_preview` is inlined in the asset object (~200 B), so lists can draw a waveform without another request, like `placeholder.thumbhash` for images.

### 2.8 API changes

**Asset object** (new and reused fields, `kind: "audio"`):

```jsonc
{
  "kind": "audio",
  "duration_sec": 183.42,
  "renditions": [
    { "name": "main", "format": "webm", "codec": "opus", "bitrate": 96000, "channels": 2, "sample_rate": 48000, "bytes": 2201040, "encoder": "libopus", "url": "…" },
    { "name": "cover", "format": "avif", "width": 512, "height": 512, "bytes": 18211, "url": "…" },
    { "name": "waveform", "format": "json", "bytes": 3120, "url": "…" }
  ],
  "audio": {
    "source": { "codec": "mp3", "bitrate": 320000, "channels": 2, "sample_rate": 44100 },
    "loudness": { "integrated_lufs": -9.8, "true_peak_db": -0.3, "lra": 6.1, "normalized_to": null },
    "near_mono": false,
    "decision": "encoded",            // "encoded" | "passthrough" | "no_savings"
    "tags": { "title": "…", "artist": "…", "album": "…", "year": "2024" },
    "chapters": [ { "start_sec": 0, "title": "Intro" } ],
    "waveform_preview": [0, 34, 120, …]
  },
  "placeholder": { "thumbhash": "…", "dominant_color": "#22334a" }   // from the cover, when present
}
```

- `kind` filters (`GET /v1/assets?kind=audio`) and mode resolution gain `audio`. `audio/*` content types and audio extensions resolve to `audio-<mode>`.
- **Audio from video:** sending a video file with an audio preset (or `"mode"` plus the new optional `"kind": "audio"` on uploads/imports/transforms) extracts the first audio track into an audio asset. Video files with no audio fail with `no_audio_stream`.
- Upload limits: audio uses the video/document thresholds (multipart above `KADR_MULTIPART_THRESHOLD_MB`).
- New `asset.failed` codes: `no_audio_stream`, `too_long`.
- **Quotas:** `audio_sec_month` in namespace usage, `quota_audio_sec_month` in the quota body (same semantics as video), `usage_daily.audio_sec` for analytics and the invoice preview.

### 2.9 Stage A0: playback matrix (gate before defaults are frozen)

Before the default presets are final, a 1-day check of Opus/WebM, Opus/Ogg, AAC/M4A and FLAC on: Chrome, Firefox, Edge (desktop + Android), Safari macOS (current and previous major), iOS Safari and WKWebView (iOS 16, 17, 18+), Android WebView, the in-app browsers of Telegram/Instagram/Facebook, and `<audio>` seeking with Range requests through the CDN and kadr-edge.

Decision rule, written into PIPELINES.md with the results:
- If Opus/WebM plays on the clients that make up ≥ 95 % of the design partners' traffic → default presets store **Opus only** (smallest storage; `compat` stays opt-in).
- Otherwise `audio-podcast` and `audio-music` get a `compat` AAC output by default (~+50–70 % storage per asset), and `@kadr/react` picks the source with `canPlayType`.

### 2.10 Tests

- **Fixtures** (`test/fixtures/audio`, CC0/public domain only): speech (LibriVox), a phone voice memo (AAC, true stereo vs near-mono), WhatsApp-style Opus voice note, MP3 128k/320k music, WAV and FLAC 16/44.1 and 24/96, AMR, an MP4 with audio, an MP4 without audio, a file with GPS in tags, a file with cover art, a 0.5 s clip, a corrupt file, a file with a fake `.mp3` name.
- **Golden tests** per preset: bytes/minute ≤ ceiling; duration ±50 ms; loudness ±1 LU for `normalize` presets; `normalize` off ⇒ PCM peak unchanged ±0.1 dB for music; FLAC decode is bit-exact with the WAV source; near-mono fixtures come out mono; GPS and comment tags absent (`ffprobe` on the result); passthrough fixtures are not re-encoded (same packet hashes).
- **Ordering:** `audio-compact` < `audio-balanced` < `audio-quality` in bytes on every fixture (like `TestVideoModesAreOrdered`).
- **E2E:** ticket upload → `asset.ready`, server-side upload, URL import, dedup, visibility change, private signed URL plays with Range.

### 2.11 Admin console, SDK, MCP

- **Admin:** an audio player with waveform in the asset explorer; an Audio column in the Compression modes tab; an audio preset editor (outputs, channels, loudness, filters, tags, waveform, cover); Playground for audio with A/B playback of the source and the result, size and bitrate per variant; System → capabilities shows `libopus`, `flac`, `aac` encoders; analytics shows audio minutes and savings.
- **SDKs:** `@kadr/node` types (generated from OpenAPI); `@kadr/web` accepts audio files (multipart for big ones, no client-side resizing); `@kadr/react` `<KadrAudio>`: `<audio>` with ordered `<source>`s (Opus first, AAC when present), the waveform from `waveform_preview` immediately and the full one lazily, cover with ThumbHash, chapters.
- **MCP:** existing asset tools accept `kind: "audio"`; preset tools know the audio schema. Nothing new to grant.
- **i18n:** every new UI string in en, uk, es.

### 2.12 Database (`0012_audio.sql`)

- Allow `kind = 'audio'` on `presets`, `blobs`, `assets`: the same `sqlite_schema` rewrite as `0005_files.sql`, with its migration test.
- `namespaces.quota_audio_sec_month INTEGER NULL`; `usage_daily.audio_sec INTEGER NOT NULL DEFAULT 0` (and the monthly counter next to the video one).
- `assets.audio_json TEXT NULL` (the `audio` object above, written once at `ready`).
- Jobs: new kind `process_audio`.
- Seed the seven audio presets for every project (on create and on the next start, as the modes were).

---

## 3. Stage B: transient transforms

### 3.1 Model

A **transform** is a request to fetch → process → hand over → delete. Internally it is the existing pipeline producing a **blob with an expiry**: same engines, presets, modes, queue and webhooks; only the lifetime and the API object differ.

- Results are always **private** (transient outputs are not cached on a CDN) and live under a separate root prefix in the private bucket:

  `kadr-private/transient/{project}/{yyyy}/{mm}/{dd}/{blob_id}/{file}`

  This lets **one** R2 lifecycle rule (`transient/` → delete after 8 days) act as a safety net that does not depend on Kadr.
- The source never touches R2: the fetcher streams it into the job directory, which is deleted when the job ends (success or failure).
- Results are read **from R2** with a presigned GET (ADR-0018) or a kadr-edge signed URL, whose expiry is `min(url_ttl, expires_at)`. Kadr does not serve the bytes to end users.
- Backend-only exception (LAN, `/v1`, never through the tunnel): `GET /v1/transforms/{id}/content` streams a result ≤ 25 MB from R2 to the calling backend, the same limit as `POST /v1/assets`. For a backend that wants the bytes in hand (a bot that re-sends a voice note) without a second HTTP client.

### 3.2 API

Scopes: `transforms:write` (create, delete) and `transforms:read` (get, list, content). Platform sources additionally need `imports:platform` (stage C).

**`POST /v1/transforms`**

```jsonc
{
  "source": { "type": "url", "url": "https://example.com/talk.mp4" },   // or { "type": "platform", "url": "https://youtu.be/…" } (stage C)
  "namespace": "org_8f2c",
  "preset": "audio-podcast",          // or "mode": "compact" | "balanced" | "quality" (+ optional "kind": "audio" | "video" | "image")
  "ttl": "1h",                        // 5m … project max (default 1h, hard cap 7d)
  "filename": "talk",                 // download name; the extension comes from the result
  "metadata": { "chat_id": "…" }      // ≤ 16 KB, echoed in webhooks
}
```

→ `202` with a `Transform`. `?wait=30s` behaves like `complete?wait` (returns `ready` when it finishes in time).

**`Transform` object**

```jsonc
{
  "id": "trf_01je…",
  "status": "queued",                 // queued → fetching → processing → ready | failed; ready → expired
  "progress": 0.42,
  "namespace": "org_8f2c",
  "kind": "audio",
  "preset": "audio-podcast", "preset_version": 1,
  "source": { "type": "url", "url": "https://example.com/talk.mp4", "bytes": 81233920, "content_type": "video/mp4",
              "platform": null },     // stage C: { "site": "youtube", "id": "…", "title": "…", "uploader": "…", "duration_sec": 912 }
  "result": {                         // when ready
    "renditions": [ { "name": "main", "format": "webm", "codec": "opus", "bytes": 5472000, "url": "https://…?X-Amz-…", "url_expires_at": "…" } ],
    "duration_sec": 912.1, "audio": { … }, "savings_ratio": 0.93
  },
  "error": null,                      // { "code", "detail" }
  "cached": false,                    // true when served from the transform cache (§3.4)
  "metadata": { … },
  "expires_at": "2026-12-03T15:00:00Z",
  "created_at": "…", "ready_at": "…"
}
```

| Method | Path | Scope | Description |
|---|---|---|---|
| POST | `/v1/transforms` | `transforms:write` | Create (Idempotency-Key supported) |
| GET | `/v1/transforms/{id}?wait=` | `transforms:read` | Status; fresh result URLs on every call |
| GET | `/v1/transforms?namespace=&status=&limit=&cursor=` | `transforms:read` | List, newest first |
| GET | `/v1/transforms/{id}/content?rendition=main` | `transforms:read` | Backend-only stream, ≤ 25 MB, `413 too_large` otherwise |
| DELETE | `/v1/transforms/{id}` | `transforms:write` | Delete now: cancels a running job or deletes the result. `204` |

**Webhooks:** `transform.ready`, `transform.failed`, `transform.expired` (`data: { transform, metadata }`).

**Errors:** the import codes (`import_blocked`, `import_failed`, `too_large`), engine codes, plus `ttl_out_of_range` (422), `transform_limit_reached` (429, §3.5), `transform_expired` (410 on `content` and on result URLs that are requested after expiry).

**Keeping a result:** `POST /v1/transforms/{id}/keep` `{ "visibility": "public" | "private", "metadata"? }` → `201` asset. It copies the result into the normal layout as an ordinary asset (counted against storage quotas), so "try first, keep if wanted" needs no second download or encode.

### 3.3 Lifecycle

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> fetching: worker leases the job
  fetching --> processing: source in the job dir
  processing --> ready: renditions in transient/
  fetching --> failed
  processing --> failed
  ready --> expired: expires_at reached (sweeper)
  ready --> expired: DELETE
  queued --> failed: DELETE (cancelled)
  failed --> [*]
  expired --> [*]
```

- **Sweeper** (every minute, the same maintenance loop as expired uploads): selects `ready` transforms past `expires_at`, sets `expired`, emits `transform.expired`, decrements the blob refcount; `gc_blob` deletes the objects when it reaches zero. Deletion SLA: ≤ 2 minutes after expiry; the R2 lifecycle rule is the backstop.
- Failed transforms keep no files; their rows are kept 7 days for debugging (like jobs).
- Rows of expired transforms are kept 30 days (without URLs) for analytics and audit, then deleted.

### 3.4 Cache

Repeating a conversion should cost no CPU:

- **Result cache:** when a ready, unexpired transform blob exists with the same `(project, source sha256, preset version)`, a new transform reuses it immediately (`cached: true`, refcount +1). The blob's expiry becomes the latest `expires_at` among its transforms. This is the blob dedup key plus the `transient` flag; transient and permanent blobs are never shared (different lifecycles).
- **Source cache for platforms (stage C):** the key `(site, video id, format selector)` skips the download when a matching result is still alive.
- Plain URLs are always fetched again (content behind a URL can change); dedup happens after download by sha256.

### 3.5 Limits and abuse protection

A transient converter is attractive to abuse (free converter, open proxy), so it has its own limits on top of key rate limits:

| Limit | Default | Where |
|---|---|---|
| Concurrent transforms per project | 4 | project setting |
| Transforms per project per day | 2 000 | project setting |
| Processed media minutes per project per day (audio + video) | 600 | project setting |
| Source bytes per transform | preset `maxInputBytes` | preset |
| Max TTL | 24 h (hard cap 7 d) | project setting |
| Free tmp disk required to start a fetch | `KADR_TRANSFORM_MIN_FREE_GB`, default 5 | host |

Over a limit → `429 transform_limit_reached` with `Retry-After`. Transforms count into `usage_daily` (`transform_count`, `transform_source_bytes`, `transform_media_sec`) and the invoice preview, and their transient bytes do **not** count against storage quotas.

Every URL fetch keeps all existing SSRF rules (`internal/importer/safehttp.go`). **ffmpeg never opens a URL**: all inputs are local files and every ffmpeg/ffprobe call gets `-protocol_whitelist file,pipe` (this also protects against HLS/concat playlists that point at internal addresses).

### 3.6 Database (`0013_transforms.sql`)

- `transforms(id, project_id, namespace, status, kind, preset_id, preset_version, source_type, source_url, source_json, blob_id NULL, ttl_sec, expires_at, error_code, error_detail, metadata_json, cached, created_at, ready_at, expired_at)` with indexes `(project_id, created_at)`, `(status, expires_at)`.
- `blobs.transient INTEGER NOT NULL DEFAULT 0`, `blobs.expires_at INTEGER NULL`; the dedup unique index includes `transient`.
- Job kind `transform` (fetch + process in one job, so the source never outlives it).
- `projects` settings: `transform_max_ttl_sec`, `transform_concurrency`, `transform_daily_count`, `transform_daily_media_sec`.

### 3.7 Admin, SDK, MCP

- **Admin:** a Transforms page (status, source, preset, size, savings, time left, cache hits, Delete), limits on the project settings page, transforms in analytics.
- **`@kadr/node`:** `kadr.transforms.create()`, `get()`, `waitUntilReady()`, `delete()`, `keep()`, `content()` (stream).
- **MCP:** `transforms_list`, `transforms_get`, `transforms_delete` (edit level); creation at full level (it spends CPU and egress).

### 3.8 Tests

Fetch → result → expiry → objects gone (with the fake storage driver and a clock); cancel during fetch removes the job dir; cache hit extends the blob expiry; refcount with two transforms on one blob; limits return 429; `content` refuses > 25 MB; `keep` produces an ordinary asset with the right quotas; a URL to an HLS playlist pointing at 127.0.0.1 never reaches the address (ffmpeg whitelist); the lifecycle prefix is the only place transient objects are written.

---

## 4. Stage C: platform imports (YouTube, TikTok, …)

### 4.1 Off by default, enabled only by the owner

Three switches, all required:

1. **Host:** `yt-dlp` installed (System → capabilities shows its version; `kadr doctor` lists it as optional). Without it the project setting cannot be turned on.
2. **Project:** *Platform imports*, off by default. Only a project **owner** can turn it on, in the admin console, after the warning modal (§4.2), with step-up authentication (passkey or TOTP within the last 5 minutes). AI agents can never turn it on: the action is not grantable, not even with `full` (AGENTS.md).
3. **Key:** the API key needs the `imports:platform` scope, which is not granted by default and not shown in the key dialog until the project setting is on.

Turning it off takes effect immediately: queued platform jobs fail with `platform_disabled`; running jobs finish.

### 4.2 The warning modal

Shown when the owner turns the setting on. The **Enable** button stays disabled until both checkboxes are ticked and the project slug is typed. The text is versioned (`ack_version`), translated (en, uk, es), and the accepted version, admin, time and IP are stored and written to the audit log (`project.platform_imports.enable`). A new text version requires a new confirmation.

> **Enable downloads from video and audio platforms?**
>
> Kadr will be able to download media from YouTube, TikTok, Instagram, Vimeo, SoundCloud and other supported sites by link.
>
> - Most platforms forbid downloading in their terms of service. Your accounts and the server's IP address can be blocked.
> - Content on these platforms is usually protected by copyright. You are responsible for having the right to download, store and process every file.
> - Kadr does not bypass DRM, does not download private, paid or age-restricted content, and does not sign in to platforms.
> - Every download is recorded in the audit log with its link, so a takedown request can be traced and the files deleted.
>
> ☐ I understand the platforms' terms and the legal risks.
> ☐ I confirm that this project downloads only content it has the right to use.
>
> Type the project slug `acme` to confirm. **[Cancel]** **[Enable platform downloads]**

Ukrainian text (uk):

> **Увімкнути завантаження з відео- та аудіоплатформ?**
>
> Kadr зможе завантажувати медіа за посиланням з YouTube, TikTok, Instagram, Vimeo, SoundCloud та інших підтримуваних сайтів.
>
> - Більшість платформ забороняє завантаження у своїх умовах використання. Ваші акаунти та IP-адресу сервера можуть заблокувати.
> - Вміст на цих платформах зазвичай захищений авторським правом. Ви відповідаєте за наявність права завантажувати, зберігати й обробляти кожен файл.
> - Kadr не обходить DRM, не завантажує приватний, платний чи вміст з віковими обмеженнями і не входить в акаунти платформ.
> - Кожне завантаження записується в журнал аудиту разом із посиланням, тож запит на видалення можна відстежити, а файли — видалити.
>
> ☐ Я розумію умови платформ і юридичні ризики.
> ☐ Я підтверджую, що цей проєкт завантажує лише вміст, який має право використовувати.
>
> Введіть slug проєкту `acme` для підтвердження. **[Скасувати]** **[Увімкнути завантаження з платформ]**

The project settings card shows, while the setting is on: who enabled it and when, the allowed sites (§4.3), today's downloads, and a **Disable** button (no modal needed to disable).

### 4.3 Allowed sites

- yt-dlp runs **only** with an explicit extractor allowlist (`--use-extractors`), never the `generic` extractor (which would turn any URL into an arbitrary fetch).
- Default list: YouTube (incl. Shorts, Music), TikTok, Instagram, Facebook, X/Twitter, Vimeo, SoundCloud, Bandcamp, Reddit, Twitch clips (not live). The owner can remove sites; adding a site outside the supported list needs a Kadr release.
- The URL host is checked against the list before yt-dlp starts (`platform_unsupported_site`).

### 4.4 How a download runs

One `platform_fetch` step inside the import/transform job, in the job directory:

1. **Probe:** `yt-dlp --dump-single-json --no-playlist …` → id, title, uploader, duration, `is_live`, `availability`, format list. Refused before downloading: live and upcoming streams (`platform_live`), playlists and channels (`platform_playlist`), duration over the preset limit (`too_long`), `availability` other than public/unlisted (`platform_unavailable`), DRM-only formats (`platform_drm`).
2. **Format selection** by the target kind, preferring formats that need no re-encode:
   - audio presets: `bestaudio[acodec=opus]/bestaudio` (YouTube Opus is often passed through by rule 4, so no generation loss);
   - video presets: `bv*[height<=?{preset maxHeight}]+ba/b[height<=?{maxHeight}]` (never more pixels than the preset keeps);
   - `--max-filesize` = preset `maxInputBytes`.
3. **Download** to `<job_dir>/src.%(ext)s`, then the ordinary pipeline (probe, engine, upload) as for a URL import.

**yt-dlp invocation hardening:**

```bash
yt-dlp --ignore-config --no-plugin-dirs --no-cache-dir --no-playlist --no-mtime \
  --no-write-info-json --no-write-thumbnail --no-write-subs --no-write-comments \
  --use-extractors "youtube,tiktok,…" --proxy "http://job:<token>@127.0.0.1:<port>" \
  --socket-timeout 30 --retries 3 --fragment-retries 3 --max-filesize <bytes> \
  --match-filter "!is_live & duration <= <maxSec>" -f "<selector>" \
  --ffmpeg-location /usr/bin/ffmpeg -o "<job_dir>/src.%(ext)s" -- "<url>"
```

- Run like rclone (ADR-0012): `exec.Command` with an argument array (no shell), `--` before the URL, a minimal environment (`HOME=<job_dir>`, no inherited proxies or credentials), `nice`/`ionice`, an overall timeout (`10 min + duration × 0.5`), inside the systemd sandbox.
- **No cookies, no accounts, no `--allow-unplayable-formats`, no `--exec`**: no credential handling, no DRM circumvention, no command execution.
- **Egress proxy (SSRF for yt-dlp):** yt-dlp makes its own requests (API calls, CDN, HLS/DASH fragments), so `safehttp.Fetcher` cannot wrap it. Kadr starts a per-job HTTP CONNECT proxy on `127.0.0.1` with a random port and a one-time token; every dial goes through the same `IsBlocked` check and port allowlist (80/443) as the fetcher. yt-dlp is forced through it with `--proxy`, and its native HLS/DASH downloader is used so fragments go through the proxy as well; ffmpeg only merges local files.
- **Version:** yt-dlp breaks when platforms change, and the Debian package lags behind. It is installed as the official standalone binary into `/opt/kadr/bin/yt-dlp`, pinned, verified against the published SHA-256, and updated from the admin console (System → Tools → Update, owner only, audit-logged) or with `kadr tools update yt-dlp`. Some YouTube formats need a JavaScript runtime for yt-dlp (check the yt-dlp release notes at install time); `provision.sh` installs what the pinned version requires.

### 4.5 Rate limits and blocking

- A dedicated `platform` pool, concurrency 1 by default (`KADR_PLATFORM_CONCURRENCY`), and a per-project limit (default 100 platform downloads per day).
- A per-site backoff: on `HTTP 429` or "sign in to confirm" answers the site is paused for that project (15 min, then doubling up to 6 h); jobs fail fast with `platform_rate_limited` and `Retry-After`.
- Built-in alert (Telegram): ≥ 5 `platform_rate_limited` in 15 minutes, or a yt-dlp version older than 60 days.

### 4.6 API

- `source: { "type": "platform", "url": "…" }` in `POST /v1/transforms`, and the same in `POST /v1/imports/url` with `"platform": true` for permanent assets.
- The asset/transform gets `source.platform = { site, id, title, uploader, duration_sec, url }`. For assets it is stored in `assets.source_json` and visible in the admin console.
- Errors: `platform_disabled` (403), `insufficient_scope` (403, missing `imports:platform`), `platform_unsupported_site` (422), `platform_live`, `platform_playlist`, `platform_unavailable`, `platform_drm`, `platform_rate_limited` (429), `platform_failed` (502, yt-dlp failure after retries; `detail` carries yt-dlp's first error line).

### 4.7 Takedowns

Admin → Assets gets a filter by `source.platform.site` and by source URL/ID, and a **Takedown** action: delete every asset and transform of a given source in a project (approval-gated for agents, audit-logged, `asset.deleted` webhooks as usual).

### 4.8 Database (`0014_platform_imports.sql`)

- `projects.platform_imports_enabled_at`, `platform_imports_enabled_by`, `platform_imports_ack_version`, `platform_imports_sites_json`, `platform_imports_daily_limit`.
- `assets.source_json TEXT NULL` (also filled for plain URL and cloud imports from now on).
- `platform_backoff(project_id, site, until, failures)`.
- Scope `imports:platform` in the scope list; job kind stays `import_url`/`transform` with a platform step.

### 4.9 Tests

A fake `yt-dlp` binary in tests (as for rclone) covering: setting off ⇒ 403; scope missing ⇒ 403; unknown site ⇒ 422; live/playlist/too long refused at the probe; format selector by preset; proxy refuses a 10.0.0.0/8 dial; backoff after 429; disable while queued ⇒ `platform_disabled`; audit entries for enable/disable/update; the modal cannot be submitted without both checkboxes and the slug (web test); agents get `agent.denied` for the enable action.

---

## 5. Stage D: follow-ups (not planned in detail yet)

- **Transcription (whisper.cpp, CPU, self-hosted):** `text.json` + WebVTT subtitles for audio and video, language detection, full-text search in the admin, speech moderation in AI moderation. A separate `transcribe` pool so it never delays encodes.
- **Opus audio in AV1/WebM video presets**, and an Opus + AV1 pair next to H.264/AAC.
- **Audio previews:** a 30-second clip rendition (`preview-opus-64k.webm`) for music catalogs.
- **Objective quality check** (ViSQOL) in the Playground to show "transparent / near-transparent" for a chosen bitrate on the user's own file.

## 6. Documentation to update when each stage ships

| Stage | Documents |
|---|---|
| A | PIPELINES.md §5 Audio (formats, rules §2.2, presets, A0 results), API.md (asset object, kinds, quotas, codes), DATA_MODEL.md (0012), OPERATIONS.md (pool, metrics), SECURITY.md (tags, format whitelist), INTEGRATION.md (`<KadrAudio>`), `api/openapi.yaml` |
| B | API.md (Transforms, webhooks, scopes), DATA_MODEL.md (0013, `transient/` key layout), OPERATIONS.md (R2 lifecycle rule `transient/` 8 days, limits), SECURITY.md (ffmpeg protocol whitelist), `api/openapi.yaml` |
| C | API.md (platform sources, errors), SECURITY.md (yt-dlp hardening, egress proxy, opt-in), AGENTS.md (non-grantable action), OPERATIONS.md (installing/updating yt-dlp, alerts), PRODUCT.md (positioning: off by default, user's responsibility) |

## 7. Open questions

1. **Defaults after A0:** Opus-only vs Opus + AAC for `audio-podcast` and `audio-music` (decided by the playback matrix, §2.9).
2. **Music loudness:** measure-only (current plan) or optional R128 normalisation per project for streaming-style catalogs.
3. **Transform result visibility:** private-only (current plan). A public transient result would need a CDN purge on expiry, which costs more than it gives.
4. **Who pays for platform downloads in the invoice preview:** a separate unit price for platform downloads, or the same as transform minutes.


## 8. Implementation notes (what differs from the plan above)

Shipped as designed unless listed here.

- **Transient results are not blobs.** A transform owns its files (`transforms.result_json`, keys under `transient/{project}/{transform_id}/`), so no salted hash, no refcount and no change to the blob uniqueness index. The result cache is keyed by `(namespace, URL, preset id, preset version)` and a ready, unexpired transform is returned with `cached: true`; the platform cache key `(site, video id, selector)` was not built. `keep` extends the expiry to 7 days. The sweeper (`sweep_transforms`, every minute) deletes expired objects; the R2 lifecycle rule on `transient/` is the backstop.
- **`GET /v1/transforms/{id}` has no `?wait=`**; the Node SDK polls (`transforms.waitUntilDone`). `source: {type: "platform"}` is sent as `platform: true` next to `url`.
- **Limits** of transforms are constants (8 unfinished, 2 GiB of results per project; TTL 60 s to 24 h), not per-project settings yet.
- **Platform imports:** the opt-in is enforced at the request (project setting, `imports:platform` scope, allowlisted site, per-site backoff, daily limit) and again when the job starts (disabled while queued ⇒ `platform_disabled`). Step-up is the owner's password plus the TOTP code when TOTP is on. The warning text is version 1 (`ack_version`), accepted version, admin and IP are stored on the project and the audit entry `project.platform_imports.enable`. `platform:manage` is owner-only and never grantable to agents; the takedown action uses `assets:delete`.
- **Follow-ups done:** `kadr yt-dlp update` and an owner-only **Update yt-dlp** button (installs into `KADR_YTDLP_DIR`, found on every use, no restart), Telegram alerts for ≥ 3 dead audio/platform jobs (with an update hint) and for an active per-site 429 backoff, the "Take down…" button, per-project transform limits (`max_active`, `max_bytes`, `max_ttl_sec` with hard ceilings) and a purge of finished results in Project → Settings, `?wait=` on `POST` and `GET /v1/transforms`, a platform cache keyed by site and media id taken from the link (`CanonicalPlatformURL`: youtu.be, watch, shorts, embed, TikTok, Vimeo; other sites by normalised URL), the `audio-messenger` preset (Opus/Ogg extra output), mock audio presets and the playback-matrix procedure in PIPELINES.md §5 (the device checks themselves are still to be run). The cache id comes from the URL, not from yt-dlp's own id, so an unusual link form is simply a cache miss.
- **Platform downloads use the `platform` pool** (`KADR_PLATFORM_CONCURRENCY`, default 1) for the whole job, including the encode.
