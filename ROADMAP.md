# TimeStamp: roadmap

How we get from planning documents to a lean, durable, open-source self-hosted archive that real families use and agents/frontends can bolt onto. See [BRIEF.md](BRIEF.md) for what TimeStamp is and isn't, [PLANNING.md](PLANNING.md) for product rationale, and [SCHEMA.md](SCHEMA.md) for the data model.

Revised 18 Dec 2026.

## What we are building

A **self-hosted personal and family timeline application**—a small, stable Go backend and self-describing plain-folder archive that composes existing open-source tools around our own storytelling, world-context, legacy, and hyper-themeable presentation layer. Frontends and connectors are meant to be personalized and replaceable; the plain-folder archive and core server are what last.

It is not a commercial SaaS, not a passive digital-exhaust hoarder, and not project-management software.

The deliverables, in order of priority:

1. **The working core server & plain-folder archive:** a small Go binary + SQLite index + self-describing disk folders that rebuild cleanly from disk.
2. **The daily-use app & themes:** a shell with swappable themes (plus a plain accessible fallback reader) used day to day.
3. **Agent & connector interop:** scoped MCP tools and clean API hooks (`external_id`, `extensions`) for Immich, NAS archives, and bolt-on apps.
4. **The published specification & conformance suite:** formal JSON Schemas, OpenAPI 3.1, a sample archive, and validation tests *extracted from the battle-tested v0.1 implementation*.

## Principles

These settle arguments before they start.

1. **Borrow before building.** Use a standard, library, or existing tool wherever one fits; build only the flavor that is uniquely ours (see "Reuse map" below).
2. **The core stays small enough for one person to understand.** Every feature must justify the code it adds to the core. Keep optional bolt-ons in `extensions` or external connectors.
3. **Working software first; formal spec extracted from it.** [`SCHEMA.md`](SCHEMA.md) guides v0.1, and real daily dogfooding resolves rough edges before we freeze formal JSON Schemas, OpenAPI specs, and conformance suites.
4. **Files outlive software.** The plain-folder archive is the record; SQLite and everything derived can be rebuilt from disk.
5. **Append-only.** People, connectors, and agents add and revise; nothing silently rewrites stamped history.
6. **Keep built-in adapters simple and in-process; external plug-ins are optional.** Built-in world adapters implement a small Go interface with timeouts and panic isolation inside the single binary—no subprocess IPC supervisor required in v0.1. External CLI/webhook/MCP adapters can bolt on cleanly later.
7. **Bitcoin stays under the hood.** Users see *Sealing…* and *Sealed*.

## Reuse map: where other open-source projects fit

How to read the "How" column:
- **Library:** linked into the Go server.
- **Sidecar:** a separate program the server calls over HTTP or CLI.
- **Pattern:** an idea we copy, no code shared.
- **Interop:** something TimeStamp imports from, exports to, or bolts onto.

| Area | Project | How | Notes |
|---|---|---|---|
| Database | SQLite via `modernc.org/sqlite` | Library | Pure Go, zero CGO. `WAL` mode + `FTS5` for full-text search |
| Database migrations | `pressly/goose` | Library | Versioned schema changes, embedded in the binary |
| HTTP server | Go standard library `net/http` | Library | Go 1.22+ routing; no heavy web framework |
| API definition | OpenAPI 3.1 file checked against the real routes ([`docs/openapi.json`](docs/openapi.json)) | Pattern | Written by hand, no generator dependency; a test fails when the file and the registered routes or their auth wrappers drift apart (Sam, 17 Dec 2026). Phase 6 tightens request and response schemas |
| IDs | UUIDv7 via `google/uuid` | Library | Time-ordered IDs, already in the schema |
| Resumable uploads | tus protocol + `tus/tusd` | Library | Standard resumable uploads for phones and large videos |
| Media processing | FFmpeg / ffprobe | Sidecar | Playback proxies, audio extraction, thumbnails, durations, container metadata |
| Photo metadata | Pure-Go EXIF (`evanoberholster/imagemeta`) + `ffprobe` | Library / sidecar | Keeps Perl/ExifTool out of core runtime requirements; ExifTool stays optional |
| Transcription | WhisperX, Speaches, whisper.cpp server | Sidecar | Any OpenAI-compatible transcription endpoint; WhisperX gives word timings |
| Search by meaning | Ollama, llama.cpp server, TEI or Infinity with a small embedding model (e.g. nomic-embed-text) | Sidecar (optional) | Any OpenAI-compatible `/v1/embeddings` endpoint (`EMBED_URL`), local hosts only; the Start9 package ships it as an optional container. SCHEMA §11.10 |
| Sealing | OpenTimestamps public calendar HTTP API (pure Go) | Library / pattern | Stamps and upgrades `.ots` proofs without bundling Python; proofs verify independently with the reference `ots` CLI |
| Opt-in encryption | `age` (`filippo.io/age`) | Library | 256-bit passphrase mode (`scrypt`) |
| Passwords | `golang.org/x/crypto` (argon2id) | Library | Password and token hashing |
| TV / device sign-in | OAuth 2.0 Device Authorization Grant (RFC 8628) | Pattern | Standard "enter this code on your phone" flow |
| AI-agent tools | MCP official Go SDK (`modelcontextprotocol/go-sdk`) | Library | `stdio` first, scoped Streamable HTTP later |
| Notification router | Shoutrrr (`github.com/nicholas-fedor/shoutrrr`) | Library | Actively maintained community fork replacing unmaintained `containrrr/shoutrrr`. One URL reaches Telegram, Discord, Matrix, Pushover, ntfy and more |
| Nostr sign-in & DMs | `go-nostr` (NIP-98 verification; NIP-17 / NIP-44 DMs) | Library | Phase 1: verify NIP-98 signed events (Schnorr signatures) for sign-in, with no relay connections. Phase 5: encrypted DMs to a user's `npub` from the server's own sender key, plus optional guided client-side dedicated `npub` onboarding |
| Email | `wneessen/go-mail` | Library | SMTP sending, configured once by the admin (durable baseline for legacy alerts) |
| News feeds | `mmcdole/gofeed` | Library | Reads RSS, Atom, and JSON Feed (Citadel Wire, user feeds) |
| Nostr provenance | Plain metadata fields (`nostr_event_id`, `pubkey`, `sig`) | Pattern | Stored as provenance JSON on Citadel Wire snapshots; optional signature verification can reuse `go-nostr` once added in Phase 5 |
| Weather | Open-Meteo API | Interop | Live and historical weather |
| Prices | FRED API (St. Louis Fed) | Interop | Historical prices and rates |
| Old newspapers | Chronicling America (Library of Congress) API | Interop | Front pages 1756–1963 |
| Web capture | SingleFile CLI, ArchiveBox | Sidecar / interop | Optional archival links or single-file web snapshots |
| Photo library | Immich API | Interop | Curated attach/import without duplicating originals until export |
| Existing digital history | Timelinize | Interop / pattern | Decided in Phase 0: stay independent; build an optional read-only importer later using `external_id = "timelinize:<id>"` |
| Genealogy | GEDCOM 5.5.1 / 7.0, Gramps | Interop | Export GEDCOM; verify imports using Gramps |
| Revisions | Perkeep permanodes and claims | Pattern | Permanent anchor plus append-only revisions; matches `entry.json` + `revisions/` |
| Playback in browser | Hyperaudio Lite, native `<video>` + WebVTT | Library (frontend) | Word-by-word karaoke highlighting |
| UI prototypes & 3D themes | Zero-dependency CSS 3D + HTML5 Canvas (current); `three.js` (optional) | Frontend | Current prototypes (`index.html`, `heirloom.html`) have zero dependencies; WebGL/`three.js` remains optional for future themes |
| Packaging | Docker, StartOS (`start-sdk`), Umbrel | Interop | Docker first; Start9 for home server; Umbrel later |

What is genuinely ours to build: the plain-folder format and rules (`entry.json`, `entry.state.json`, fuzzy dates, disk visibility), `timestamp reindex`, append-only revisions + OTS sealing workflow, personal-to-family visibility and legacy release, curated world-context promotion, and expressive swappable UIs.

## Phases

Each phase ends with a check that must pass before moving on. No fixed dates: this moves at whatever pace life allows.

### Phase 0: Quick study & v0.1 schema lock — Completed (13 Dec 2026)

- **Timelinize study (`github.com/timelinize/timelinize`) → Stay independent + build optional read-only importer later:**
  - *What works well (patterns & interop):* Go + SQLite local-first design, entity-attribute cross-source matching, multi-dimensional temporal fields, and source-path provenance—all cleanly accommodated by TimeStamp's fuzzy dates, `media_assets.origin`/`external_ref`, `entity_same_as`, and `extensions_json`.
  - *Why not build on top:* (1) SQLite is Timelinize's canonical store (users are warned against touching internal folders, and evolving schemas can force re-imports), conflicting with TimeStamp's 50-year plain-folder `entry.json` + `.ots` invariant; (2) Timelinize is a single-user local firehose archive without multi-user auth, `private`/`family`/`after_death` visibility boundaries, sealed-copy sharing, drafts/agent approvals, or legacy release; (3) Timelinize is licensed **AGPL-3.0**, which would force copyleft onto TimeStamp if linked directly.
  - *Interop path:* A read-only Timelinize SQLite importer can later propose curated memories and entities as drafts (`external_id = "timelinize:<id>"`) with zero code or license coupling.
- **Maintained Shoutrrr fork confirmed:** `github.com/nicholas-fedor/shoutrrr` (actively maintained community successor to `containrrr/shoutrrr`).
- **Locked [`SCHEMA.md`](SCHEMA.md) as v0.1:** Preserved `entry.json` + `entry.state.json`, fuzzy dates, entities/links, shared events, drafts/sync/interop hooks, Nostr NIP-98 + email/password sign-in, legacy tables, `tus` uploads, RFC 8628 device auth, and `external_id` + `extensions: {}`. Speculative v0.2+ ideas (revision cryptographic signatures, access audit logs, certainty levels, recording span annotations, normalized source tables, AT-Proto-style lexicon registry) remain deferred.
- **Environment note before Phase 1:** `go` (1.23+ recommended) and `ffmpeg`/`ffprobe` (needed in Phase 2) are not yet installed in the local workspace `PATH`.

**Done when (Met 13 Dec 2026):** Timelinize notes and Shoutrrr fork are recorded, and [`SCHEMA.md`](SCHEMA.md) (v0.1) + [`BRIEF.md`](BRIEF.md) + [`ROADMAP.md`](ROADMAP.md) are clean and consistent.

### Phase 1: Core server & basic multi-user — Completed (14 Dec 2026)

- Go binary: config, `/data/secrets/server.key` initialization on first startup, SQLite (`WAL` + `FTS5`) with `goose` migrations, plain-folder layout, stdlib `net/http` handlers.
- Accounts and sign-in: **Sign in with Nostr** as the primary method, email and password for everyone else, several keys per account (rotation = add new, remove old, which ends that key's sessions), invitation-only joining by email link or npub, and admin password resets. The server only verifies one kind of thing, a NIP-98 signed event: the browser extension (NIP-07), Amber (NIP-55) and remote signers (NIP-46 `bunker://`) all run on the client and produce that same event, so the server opens no relay connections in this phase. Archive membership, and strict `private` vs. `family` visibility enforcement on every read (included early so real family dogfooding works cleanly).
- Create, read, and revise text entries through autosaving drafts (sealed only on Done); entities, entity links, and shared events; FTS5 search.
- The edit rule: only the owner changes an entry's content, visibility or existence; contributors can correct transcripts and pin headlines.
- Crash-safe writes (temporary file, `fsync`, rename) and the one-filesystem startup check; edit conflicts rejected with `409` via `expected_revision`.
- Sharing as a sealed copy (`shared_from`, stripping private entity and shared-event IDs unless promoted first), private entities and shared events, and visibility filtering on everything derived from entries (wall counts, world days, pins, entity and event lists).
- **Reserve the interop fields now, build the endpoints later:** `entry.json` and `entities.json` already carry `links: []` and `revision.drafted_by` (written and read back unchanged), so no stamped file needs a new format when Phase 4 adds the endpoints that use them.
- `timestamp reindex`: rebuild every `[disk]` table from archive folders (creating locked `'unclaimed'` placeholder accounts on fresh DB recovery, checking foreign keys at commit so entries can point at each other in any order, and tolerating `shared_from` links to hard-deleted originals).
- Plain-folder export with the per-person export rules, and nightly `VACUUM INTO` database backup.

**Done when:**
1. Delete `timestamp.db`, run `timestamp reindex`, and every entry, entity, link, and visibility boundary comes back intact.
2. Two family accounts keep `private` entries strictly isolated while selectively sharing entries onto the `family` timeline: after sharing an edited entry, the family can see only the shared version, never its drafts, and nothing about the other person's private days shows up in wall counts, world days, pins, or entity or shared-event lists.
3. Plain-folder export produces valid self-describing manifests and Markdown/JSON files.
4. **Restore drill:** copy the archive folders, the nightly backup and `secrets/` onto a fresh machine, start the server, and everything works, accounts included.
5. **Crash drill:** kill the server mid-edit many times in a loop; every entry still has a readable `entry.json` afterwards.
6. **Sign-in drill:** one person signs in with Amber and with a browser extension, another with only email and password; removing a key ends its sessions, and neither person can remove their last way in.
7. **Invariant suites and drills pass** (`go test ./...` and `go test -tags drills ./internal/drills ./internal/api -timeout 40m`) as committed in `f62d094`, with no invariant test weakened and the mechanisms built as SCHEMA.md §6 and §8 specify. Spec changes go through a written proposal first, and any test changes in the same commit.

**Phase 1 close-out (fixed 14 Dec 2026; met 14 Dec 2026 at `e6c57b7`, see [PHASE1_ROUND6_REVIEW.md](PHASE1_ROUND6_REVIEW.md)).** Phase 1 is done when checks 1–7 are met. The review after that round is a check against this bar, not a fresh hunt:
- It replays every earlier exploit, runs the suites and drills, and confirms no test was weakened and no spec rule was quietly bypassed.
- Anything else noticed along the way blocks Phase 1 only if ordinary use or an ordinary member can trigger it: data loss, a privacy leak, or account takeover.
- Everything else goes on the Phase 2 list.

The server is assumed to face the internet someday, so the auth hardening stays in scope.

### Phase 2: Media, transcripts, sealing & core world context — Completed (16 Dec 2026)

- **Carried over from Phase 1 review** (the full list is in [PHASE1_ROUND5_REVIEW.md](PHASE1_ROUND5_REVIEW.md), "Not blocking: Phase 2 list"). Do these first:
  - R5-D4: make every migration re-runnable after a crash, before writing the next one.
  - R5-D5: keep unknown fields in shared copies.
  - R5-D2 and R5-D3: the two fail-open cases.
- Resumable uploads via `tus/tusd`; originals SHA-256 hashed on arrival.
- `ffmpeg`/`ffprobe` playback proxies and thumbnails + pure-Go EXIF extraction.
- Pluggable OpenAI-compatible transcription endpoint (`TRANSCRIBE_URL`), generating word timings (`transcript.words.json`) and WebVTT (`captions.vtt`), with transcripts indexed in FTS5.
- OpenTimestamps sealing via pure-Go calendar HTTP client: stamp on save, upgrade in background (*Sealing…* → *Sealed*). Because we write the `.ots` format ourselves, CI checks every generated proof against the reference OpenTimestamps client.
- Store encrypted transcription endpoint and adapter API keys in SQLite using `/data/secrets/server.key`.
- SQLite job queue with leases, retries, and `dedupe_key`.
- First notification channels: `email` and `shoutrrr`, each verified by a confirmed test message, sending `backup_failure` and `adapter_failure` alerts, so problems surface during family dogfooding in Phase 3. The same SMTP setup turns on email verification and password-reset links (respecting each person's `email_reset_allowed`).
- **In-process Go world adapters** behind a small `WorldAdapter` interface (`context.WithTimeout` + panic recovery): Citadel Wire, Open-Meteo, and generic RSS, plus nightly staging buffer, promote-on-entry, and headline pins.

**Done when:** Dictate an entry on a phone → it plays back with words highlighted → today's Citadel Wire + weather attaches automatically → it shows *Sealed* the next day → the `.ots` proof verifies independently with the reference OpenTimestamps CLI.

**Closed by Sam on 16 Dec 2026.** What was seen working on the local test server:
- An entry sealed in Bitcoin block 980292. Its `.ots` proof was read by the reference OpenTimestamps client, and the block's merkle root was checked against a public explorer.
- Weather attached automatically (Open-Meteo).
- A real voice note was recorded in the browser and transcribed by local Whisper (Speaches, distil-large-v3), with word timings stored.

Not yet shown, carried into Phase 3:
- Recording from a **phone**. The server so far only answers on the laptop; phone access arrives with the Start9 package. The Grokbot tunnel test waits until the Start9 package is built (Sam, 18 Dec 2026).
- **Citadel Wire** attaching. Shown on 18 Dec 2026 after the E9 fix (3a5b256): an entry dated 17 Dec got exactly one Daily Wire, the 17 Dec edition (21:30 UTC, edition `daily`), next to that day's weather, through staging and promote-on-entry. 16 Dec could not be shown because the server was off all of 17 Dec UTC, and capture never goes back for missed days (SCHEMA §10.9).
- **Word highlighting** during playback, checked by eye in a theme.

### Phase 3: Daily family app — Completed (18 Dec 2026)

- **Interfaces** (SCHEMA §11.2, §11.5, §11.6): a shell with sandboxed, display-only themes, the theme API and theme kit, personal themes, light and dark mode, colour palettes, the built-in wall view, and the plain fallback reader at `/read/` inside the core binary, so a broken theme never locks anyone out. This replaced the earlier plan to port the Recordist 3D and Heirloom Journal demos onto a shared client; which theme comes standard is decided later (Sam, 18 Dec 2026).
- **Agents file memories too** (see [PHASE3_PROPOSALS.md](PHASE3_PROPOSALS.md)): clients and personal agents bring their own transcript with word timings, server transcription is optional, a narrow `capture` scope lets a person's own agent file entries wherever it was explicitly allowed (§11.3), and a thin MCP server over the same API with revocable, editable keys and an OpenAPI spec (§11.4, §11.9).
- **Video recording** (§11.7) and **a writing editor for typed entries** (§11.8).
- **Search by meaning** (§11.10), pulled forward from Phase 4.

**Closed by Sam on 18 Dec 2026.** The original gate, several weeks of real family use, was dropped as unrealistic. Problems found in daily use are fixed as they come up. Carried forward:
- Recording from a **phone**, and the Phase 2 demo end to end on one. Phone access arrives with the Start9 package (Phase 6), and the Grokbot tunnel test waits for that package.
- **Word highlighting** during playback, checked by eye in a theme.

### Phase 4: Agents (MCP), external media & bolt-ons

- `timestamp mcp` over `stdio` with scoped per-archive, per-visibility tokens, offering the suite's common tools (`search`, `get`, `get_card`, `list_links`, `recent_changes`, `create_draft`) plus TimeStamp's own. Lookup tools built 18 Dec 2026, in review: `search` (words and meaning), `get_related`, `recent_changes`, `list_entities`, `list_entity_links`, `list_shared_events` (SCHEMA §12.3); `get_card` and `list_links` built with the interop routes (SCHEMA §12.4). Agents only draft, and every change waits in the approval list, except that a person's own agent with a `capture` key files new entries directly where it was granted (Sam, 18 Dec 2026; SCHEMA §11.3, §12.1).
- The approval list: drafts proposed by agents and importers wait for a person, labelled with who drafted them and why.
- The `/changes` sync feed (`change_seq`, `entry_removals`, `sync_epoch`), for phone and TV clients and for other apps following TimeStamp. Adding `change_seq` to an existing database numbers every entry the same way `reindex` does. **Built 18 Dec 2026, in review** (SCHEMA §12.2; privacy gaps closed as PHASE4_PROPOSALS.md P4-4, Sam agreed). The shell follows it for live `changed` events (built 18 Dec 2026, in review).
- Interop endpoints from the suite contract: `timestamp:<type>:<id>` refs, cards (`/cards`), the `record_links` index and link endpoints, backlink notices (`record_backlinks`, `POST /backlinks`), and peer cards (`/peer-cards`, using tokens each person grants in other apps). **Links and cards between TimeStamp's own records built 18 Dec 2026, in review** (SCHEMA §12.4, INVARIANTS rule 31): cards, link lists in both directions, links on people and events, edits to people and events, link and edit proposals in the approval list, and the MCP tools `get_card` and `list_links`. Backlink notices and peer cards wait for the suite test, when another app exists to send and confirm them.
- **Hide an entry from AI agents** (Sam, 19 Dec 2026): the owner can hide one sensitive entry from every agent key and connected app, whatever the key's access, while the people who can see it still do. It still goes through the server's own models, so people can find it by meaning. **Built 19 Dec 2026, in review** (SCHEMA §12.5, INVARIANTS rule 32).
- Curated media attach from Immich API and read-only NAS/home-video folders (NAS-linked media, Sam 18 Dec 2026) (plus Google Drive / `rclone` copy-on-attach).
- **Search by meaning** (Sam, 18 Dec 2026): an optional, local embedding model so search finds entries by what they are about, not only their exact words, blended with full-text search and limited to what each person can see; with "related entries"; themes later. Built ahead of the rest of Phase 4 with nomic-embed-text as the default model and stemmed full-text search (SCHEMA §11.10, INVARIANTS rule 29, decisions in [SEMANTIC_SEARCH_PROPOSALS.md](SEMANTIC_SEARCH_PROPOSALS.md)).
- **Entry dates in local time** (Sam, 18 Dec 2026): entries are dated in UTC today, so anything recorded after about 7 PM Eastern lands on the next day. **Built, in review** (`PHASE4_PROPOSALS.md` P4-1, `internal/api/p4_localday_test.go`, `internal/themekit/localday_browser_test.go`).
- **Group by day** (Sam, 18 Dec 2026), built ahead of the rest of Phase 4: a per-person Days switch, off by default, that compacts a feed into one card per day (the day's weather and headlines once, a short preview, a photo strip, and "+N more" that opens the day in place). The built-in wall honours it and themes can opt in (SCHEMA.md §11.11). It groups by the entry's date, so it follows the local-time change above when that lands.
- **Phone and tablet companion as an installable web app (PWA)** (Sam, 18 Dec 2026): no app store and no native Android app. Phones and tablets are where most capture happens, so it records video, voice and text, accepts photos and videos from the share menu, keeps uploads resuming over a weak connection, and offers a light view of the archives. It needs HTTPS, which the Start9 package provides; a native app is reconsidered only for what a browser can't do (long background uploads, a lock-screen record button, automatic camera-roll pickup).
- **PDF and document uploads** (Sam, 18 Dec 2026), which the agent test below needs.
- **Search by meaning for images and video** (Sam, 18 Dec 2026), for example with EmbeddingGemma 2, which places text, images, video and audio in one space.
- **Filling in missed world days** (Sam, 18 Dec 2026): the weather and news snapshots for days the server was off, which nightly capture never goes back for today (SCHEMA §10.9). **Built, in review** (`PHASE4_PROPOSALS.md` P4-2, `internal/api/p4_backfill_test.go`).
- Historical world adapters (FRED, Chronicling America) + optional external CLI/webhook adapter hook if an out-of-process adapter is genuinely needed.
- **Agent test:** give an AI agent the MCP tools and mixed material (documents, emails, photos) and ask it to assemble a timeline; log every point of friction.
- **Suite test** (the homebrew-suite plan's first thin slice): a rebuilt CypherLog links a home project to a TimeStamp shared event and a FiatLife budget card; an agent answers "how's the kitchen remodel going?" across the three apps and drafts a TimeStamp entry that a person approves.

**Done when:**
1. The agent, holding a `draft`-only key, builds a sensible timeline with zero core schema changes and without writing anything unapproved.
2. Immich/NAS attachments resolve into self-contained exports.
3. The suite test runs solely through the public API, cards, links and `extensions`.
4. A card requested for a record the caller can't see looks exactly like a record that doesn't exist, and a backlink notice reveals nothing either way.
5. Narrowing a shared entry back to private removes it from the other person's synced copy, and the sync feed pages through a mixed stream of changes and removals without skipping or repeating anything.

### Phase 5: Legacy, opt-in encryption & genealogy

- Remaining notification channels (`nostr_dm`, `webhook`), with the optional guided client-side dedicated `npub` + QR onboarding flow and the follow-the-server step for `nostr_dm`; yearly channel re-confirmation while legacy release is on.
- `after_death` visibility, stewards, multi-steward approvals, alert/veto window with reminders, and release as a traceable system revision. Legacy release cannot be enabled without a verified channel; the window transitions to `paused` if no notification gets through; after 90 days paused, a round 2 (every steward approves, second full veto window) keeps a closed inbox from blocking release forever. Open requests show full-screen at the owner's sign-in.
- Opt-in 256-bit `age` passphrase encryption with the plaintext timeline envelope (server and MCP agents stay blind to encrypted payloads).
- Per-person offline backups encrypted to `users.backup_age_recipient` (`age1…` public key so background jobs never see or store secrets; independent of legacy release), and the printable Paper Recovery Kit holding the matching `AGE-SECRET-KEY-1…` (plus optional dedicated TimeStamp `nsec`) that opens them with the plain `age` tool, confirmed by typing back the end of the key.
- GEDCOM 5.5.1 / 7.0 export verified by importing into Gramps, carrying vague birth and death dates as `ABT`, `BEF`, `AFT` and `BET … AND …`.

**Done when:**
1. A complete legacy release runs end-to-end on a test archive (testing veto, release, `paused`-when-unreachable, and round-2-after-a-long-pause paths), and the owner is notified at every step across at least two verified channels.
2. An encrypted entry stays unreadable to the server and to MCP agents.
3. The GEDCOM export imports cleanly into Gramps, vague dates included.

### Phase 6: Extract formal spec, conformance suite & `v0.1.0` release

- Freeze what daily use proved out: publish JSON Schemas (`entry.json`, `entry.state.json`, `archive.json`, `entities.json`, `legacy.json`, world snapshots), OpenAPI 3.1, MCP tool schemas, a sample archive, and a validation/conformance suite.
- Write concise docs: export `README.md`, "Build a frontend in an afternoon", "Write a world adapter", and "How sealing works".
- Publish Docker image and StartOS package; apply license; tag `v0.1.0`.
- Grokbot tunnel test, once the StartOS package is built (moved here from Phase 3 by Sam, 18 Dec 2026).

**Done when:** Someone outside the project can validate the sample archive, deploy via Docker/StartOS, and build a minimal custom frontend or importer from the docs alone.

### Later (deliberately not now)

- Apple TV and Roku clients (using RFC 8628 device sign-in).
- MCP over Streamable HTTP.
- Web Push notifications (optional convenience alerts only, never a sole legacy-release channel).
- Outbound webhooks and embeddable read-only timeline view.
- A read-only share feature that gives `public` visibility a meaning (reserved and treated as `family` until then).
- v0.2 schema additions if real demand emerges (revision cryptographic signatures, audit logs, certainty levels, recording span annotations).
- Shared news cache (only with explicit permission from sources).
- Umbrel package.
- Physical archive cubes.
- A 3D museum theme (Sam, 18 Dec 2026). Themes do not wait on phases, so this can happen any time.

## Decisions needed

| Decision | Options | Leaning |
|---|---|---|
| Repository license | Single license across the whole repo (`MIT`, `Apache-2.0`, or `AGPL-3.0`) | `Apache-2.0` (cleanest for a hackable FOSS project unless you want `AGPL-3.0` to require hosted SaaS forks to share changes) |
| Where the repository lives | `homebrew-gh`, `RogerUp-Labs`, a new organization | Owner's call |
| Project name | Keep "TimeStamp", or check for name clashes first | Check before public `v0.1.0` release |
