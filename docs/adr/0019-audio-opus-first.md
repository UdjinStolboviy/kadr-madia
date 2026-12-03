# ADR-0019: Audio as a kind, Opus first, measured size rules

**Status:** Accepted (implemented in M6)

## Context
Products need voice messages, podcasts and music next to photos, video and documents. Today ffprobe refuses files without a video stream and the schema allows only `image`, `video` and `file`. The goal is the same as for images: store as few bytes as possible without an audible loss, and use modern formats.

## Decision
- A new asset kind `audio` with its own engine (`internal/engine/audio`, ffmpeg/ffprobe CLI), job kind `process_audio` and pool `audio`.
- **Opus** (in WebM; Ogg for messenger voice notes) is the main lossy format for speech and music. **FLAC** is the lossless format, used only for lossless sources. **AAC-LC/M4A** is an optional compatibility output. MP3, WAV, HE-AAC and Vorbis are not produced.
- Size rules applied by every preset: analyse first; near-mono → mono; never encode a lossy source above 0.8 × its bitrate; passthrough (remux without re-encoding) when the source is already Opus/AAC at or below the target and needs no processing; keep the source when the result is not at least `minSavingsPercent` smaller; never turn a lossy source into FLAC.
- Presets: modes `audio-compact` / `audio-balanced` / `audio-quality` and purpose presets `audio-voice`, `audio-podcast`, `audio-music`, `audio-lossless`. Loudness is normalised (EBU R128, two-pass, linear) for voice and podcasts and only **measured** for music, so masters stay untouched.
- File metadata is stripped except a music tag whitelist (never GPS, comments or embedded files). Cover art goes through the image engine. A waveform rendition and an inline 64-bin preview are produced.
- Default outputs (Opus-only vs Opus + AAC) are decided by a playback matrix before the defaults are frozen.

Details: [M6 plan §2](../M6-AUDIO-TRANSFORMS-PLAN.md#2-stage-a-audio-kind--audio).

## Consequences
- 60–90 % less storage than typical MP3/WAV sources; voice notes from messengers are stored without re-encoding.
- One analysis pass and one encode pass per output; audio is cheap (100–300× realtime) and needs no GPU.
- Old clients without Opus need the AAC output, which adds ~50–70 % storage per asset where enabled.
- A schema rewrite migration like `0005_files.sql`, plus new quota counters (`audio_sec_month`).

## Alternatives considered
- **AAC as the main format:** plays everywhere, but needs ~1.5–2× the bitrate of Opus for the same quality, and the good encoder (`libfdk_aac`) is not in Debian.
- **MP3:** universal, but the least efficient of all options.
- **Treating audio as `video` without a picture:** reuses code, but quotas, presets, renditions and the API would lie about the content.
- **Fixed bitrates without analysis:** simpler, but wastes bytes on mono and low-bitrate sources and adds generation loss on already compressed files.
