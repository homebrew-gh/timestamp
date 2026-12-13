# TimeStamp: Project Brief & Scope Anchor

TimeStamp is a free, open-source, self-hosted personal and family chronological diary/timeline archive inspired aesthetically by the Recordists' archive room in *Fringe* S5E3 ("The Recordist"). This document is the canonical, harness-agnostic brief: read it first—whether you are a contributor or an AI model reviewing code or docs—so design discussions share one grounded baseline.

## What TimeStamp IS

- **A thin, durable flavor and storytelling layer** that composes proven open-source tools (SQLite, FFmpeg, Whisper, OpenTimestamps, `age`, Immich/NAS/Gramps) around a plain-folder format built to outlive any application for 30–50 years.
- **Personal-first and multi-archive by design:** Supports `family`, `personal`, `research`, and `case` archives on one self-hosted server, with strict visibility boundaries on disk (`family/`, `private/<user>/`, `legacy/<user>/`) and selective sharing onto a merged Family Timeline.
- **Radically decoupled frontends + scoped agent access:** Any UI—from the flagship *Fringe* Recordist 3D Chamber and the Dieter Rams/Leica Heirloom Book to mobile apps, TV clients, or custom agent-built views—consumes pure archival primitives over `/api/v1/...` or MCP without touching canonical records.
- **A good neighbour in the homebrew suite:** Suite-wide references (`timestamp:entry:<id>`), small record cards and links let other self-hosted apps (CypherLog, FiatLife) point at TimeStamp records and TimeStamp point at theirs, without copying data or sharing a database. TimeStamp is the reference implementation of the suite's interop contract (homebrew-suite `PLAN.md`).

## What TimeStamp IS NOT (Explicit Guardrails)

- **Not a standards-body / protocol-first framework:** Ship a working daily-use app first; extract and freeze formal JSON Schemas, OpenAPI specs, and conformance suites *after* real family dogfooding exposes what actually hurts.
- **Not a photo gallery or DAM:** Never rebuild Immich (camera-roll sync, ML face clustering, photo editing); integrate via API or attach read-only NAS folders instead.
- **Not a passive digital-exhaust hoarder:** Never rebuild Timelinize's dozens of automated firehose importers; TimeStamp is for intentional, curated memories, reflections, fuzzy historical dates, and narrative context.
- **Not a social network or hosted news infrastructure:** Private household servers only. Each instance captures its own world snapshots; never store or republish full third-party articles.
- **Not a multi-service enterprise stack:** Keep the core a single Go binary + local SQLite + plain folders that one person can understand and maintain; avoid heavy runtime sidecars (Perl, Python) whenever pure Go or `ffmpeg` suffices.

## Where Our Unique Flavor Lives

1. **Intentional multimedia storytelling & fuzzy dates:** Record or type entries in 2026 *about* `"Summer 1987"` or `"Around 1962"`, play back audio/video with karaoke word-level transcript highlighting, and link multiple people's perspectives on the same shared event.
2. **"The World That Day" ambient context:** Automatically attach concise, locally owned news, weather, and price snapshots (Citadel Wire, Open-Meteo, historical adapters) *strictly on days that have real memories*—never cluttering empty calendar dates.
3. **Private-by-default family merging & generational legacy:** Individual `Private` timelines selectively shared to a merged `Family Timeline`, invisible OpenTimestamps sealing (*Sealing…* / *Sealed*), `After Death` steward release with a veto window, and a printable Paper Recovery Kit.
4. **Hyper-expressive, swappable presentation:** 3-layer separation (backend facts → shared headless client → swappable CSS tokens and stage renderers with a safe fallback reader) so presentation never corrupts archival data.

## Settled Decisions (Do Not Re-Litigate Without Strong New Evidence)

- **Backend:** Go single binary (`net/http`, `embed.FS`) + pure-Go SQLite (`modernc.org/sqlite`, `WAL` + `FTS5`) on local SSD + plain folders on disk.
- **Disk is canonical; SQLite is a rebuildable index:** `entry.json` is immutable and stamped (hashed original media + authored content only); derived state (transcripts, proxies, thumbnails, OTS status) lives in `entry.state.json` and SQLite. Deleting `timestamp.db` and running `timestamp reindex` restores all content tables.
- **No default encryption (opt-in `age` passphrase):** Over decades, lost keys destroy more family archives than breaches. Opt-in 256-bit `age` encryption uses a plaintext timeline envelope (`date_about`, `type`, `owner`) while server/agents stay blind to encrypted payloads.
- **No fragile cryptographic or block-height timelocks:** Offline recovery relies on the boring printable Paper Recovery Kit; `unlock.at_utc` is simple app-level access control.
- **Bitcoin stays invisible in the UI:** Users see *Sealing…* and *Sealed*; `.ots` verification and Bitcoin block details live only in technical docs, export READMEs, and CLI/MCP verification outputs.
- **Pluggable transcription:** OpenAI-compatible HTTP endpoint (`TRANSCRIBE_URL`) supporting local WhisperX/Speaches/whisper.cpp sidecars or hosted Whisper APIs.
- **Scoped MCP & `external_id` / `extensions`:** Per-archive, per-visibility MCP tokens (read-only by default, zero plaintext access to encrypted entries), plus `external_id` and `extensions: {}` on `entry.json` for bolt-on apps without core schema bloat.
- **Agents only draft:** An agent can propose entries, revisions, people, events and links, but never writes directly; every change waits for a person to approve it, and the approved revision records which agent drafted it. Text inside records is data, never instructions.
- **Nostr for identity, not storage:** *Sign in with Nostr* is the primary login (a NIP-98 signed challenge; extensions, Amber and remote signers all run client-side), with email and password for everyone else. The account is the person and a key is just one way in, so a lost key never costs anyone their data. No relay ever holds archive content.

## Guidance for Reviewing Models & Contributors

- **Scrutinize hard:** Data longevity and corruption edge cases, visibility/permission leaks (`private` vs. `family` vs. `after_death`), full `reindex` fidelity from disk, backup/recovery ergonomics, and daily capture friction.
- **Resist actively:** Bloating v0.1 into a universal forensic/enterprise framework, introducing speculative v0.2+ tables before daily use justifies them, or adding mandatory subprocess plugin IPC and extra language runtimes when in-process Go suffices.

## Document Map & Precedence

1. [`BRIEF.md`](BRIEF.md) — Scope anchor: what TimeStamp is, isn't, and settled guardrails *(highest precedence on scope)*.
2. [`PLANNING.md`](PLANNING.md) — Product vision, user workflows, and feature design rationale.
3. [`SCHEMA.md`](SCHEMA.md) — Authoritative plain-folder layout, `entry.json` / `entry.state.json`, SQLite DDL, `/api/v1/...`, and MCP surface.
4. [`ROADMAP.md`](ROADMAP.md) — Open-source reuse map, lean build phases, exit gates, and remaining open decisions.
5. **Prototypes:** [`index.html`](index.html) (Recordist 3D Chamber), [`heirloom.html`](heirloom.html) (Heirloom Journal), [`Mockup/`](Mockup/) (original static concept).
