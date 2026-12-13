# TimeStamp: planning

A self-hosted diary that also records what was happening in the world, built so that family members' diaries can be merged into one timeline for future generations.

Status (13 Dec 2026): interactive local 3D Chamber UI prototype in root `index.html` (original static mockup in [`Mockup/`](Mockup/)). Scope anchor in [`BRIEF.md`](BRIEF.md), schema in [`SCHEMA.md`](SCHEMA.md), and build phases in [`ROADMAP.md`](ROADMAP.md).

## The idea

- You write, dictate (audio) or record (video) a diary entry.
- The original audio or video is kept, and a transcript is made from it. Playback highlights each word as it is spoken, like karaoke.
- Each day is automatically tagged with "what happened that day" for topics you choose: news, weather, music, prices.
- Several people's diaries can be merged into one family timeline, including memories written today about long-ago dates.

Nothing I know of does all of this together. Day One and Journey add weather and location to entries, and Apple Journal and Exist.io pull in your own activity, but none of them add world news by topic, and none are built for merging diaries across generations.

## Decisions so far

### Hosting, privacy, and legacy

- **Self-hosted family server with personal-first timelines.** Not for social publishing. Each family member has their own individual timeline (defaulting to `Private`) and selectively shares entries onto the merged **Family Timeline**. Visibility is per entry with unlimited entries per day, and `family/` vs. `private/<person>/` stay strictly separated on disk and in exports. Sharing makes a sealed copy in `family/` and leaves the private original (and its drafts) where it is, so earlier versions are never exposed. Anything derived from a private entry (that a day has entries, wall counts, people mentioned, pinned headlines) stays private too.
- **No default encryption (opt-in symmetric encryption).** By default, entries are stored as plain files + SQLite protected by server disk encryption, encrypted backups, and user permissions—because over decades, a lost key is a bigger risk to the archive than a breach. Family members who want privacy even from the server admin can opt into **256-bit symmetric passphrase encryption** (`age` passphrase mode / ChaCha20-Poly1305, which is simple and quantum-resistant). The entry's date, type and owner stay readable so it can still be placed on the timeline; everything else, media included, is encrypted. Encrypted entries are transcribed on the client before encrypting, or not at all. Server-side transcription (in RAM, never written to disk) is an opt-in that protects the stored files but means the server sees the audio while processing it. Details in SCHEMA.md §5.
- **Visibility levels:** `Private (Never Release)`, `Family`, `After Death (Legacy)`, optional `Unlock on Date` (app-level access control, not cryptographic time-locking), and `Public` (reserved: behaves like `Family` until a read-only share feature exists).
- **Legacy & Recovery (`After Death`):**
  - **Live server:** **Steward Request + Veto Window** — designate 1–3 family stewards (with optional 2-of-3 approval) and an alert/veto window (default 21 days, adjustable from 7 to 90) so the author can cancel a premature request, avoiding fragile dead-man's-switch timers.
  - **The owner must hear about a request:** legacy release can only be turned on after at least one notification channel has delivered a test the owner confirmed. Requests, approvals and veto-window reminders go to every verified channel, and the owner sees any open request full-screen the next time they sign in. While legacy is on, the app asks once a year at sign-in to re-confirm each channel, because an inbox nobody reads still "accepts" mail. If no message gets through at all, the window pauses instead of releasing. Since a dead person's accounts often get closed, a pause can't last forever: after 90 days, every steward can approve again to start a second full veto window.
  - **Offline / dead-server backup:** A per-person setting, separate from legacy release (anyone can use it, and there is one key per person however many archives they're in). It uses `age` **public-key (`age1…`)** encryption: the browser generates a keypair client-side, the server stores only the public `age1…` recipient key (enabling background/scheduled encrypted offline backups without the server ever holding or queuing a secret), and the matching `AGE-SECRET-KEY-1…` is printed **only** on a one-click **Paper Recovery Kit** (text, QR code, and plain-English `age -d` instructions, optionally alongside a user's dedicated TimeStamp `nsec`) to store in a safe or will. The person types back the end of the printed key before the setting saves, so an unsaved key is caught on day one. Separate from any `Private (Never Release)` entry encryption.
- **Notifications: four durable channels, the person picks.** Each person adds as many channels as they want:
  - **Email (SMTP)** — durable multi-decade baseline for non-technical family members, configured once by the admin.
  - **Nostr DM (`nostr_dm`, NIP-17)** — sovereign, device-portable channel; users either paste an existing `npub` or use an optional guided client-side flow to generate a dedicated TimeStamp `npub` (with a QR code to import into Primal, Damus, or Amethyst; the server never holds user `nsec`s). Setup asks them to follow the server's own `npub` so alerts don't get filed under DM "requests".
  - **Shoutrrr** — one service URL covering Telegram, Discord, Matrix, Pushover, `ntfy`, and dozens more.
  - **Webhook** — for Apprise servers or custom routing.

  Every channel is verified with a test message before it counts (`webpush` is omitted from v0.1 because browser subscriptions silently rot across phone upgrades while push endpoints still return HTTP 201). Legacy alerts always go to every verified channel; backup failures are on by default; everything else (sealed, transcript ready, shared with me) is opt-in. Messages never contain entry text. Details in SCHEMA.md §7.
- **Nostr for identity, not storage.** **Sign in with Nostr** is the primary button (browser extension, Amber on Android, or a remote signer); **email and password** sits underneath for family members who don't use Nostr, and one person can have both. The key never leaves the signer, and losing it never touches anyone's data: the account is the person, a key is just one way in, and keys can be added and removed (which is also how rotation works). Data lives on the self-hosted server, and a plain API handles syncing. Joining is by invitation (email link or npub).
- **Built to interoperate.** TimeStamp is the reference app for the homebrew suite's interop contract: records have suite-wide references (`timestamp:entry:<id>`), any app can show a TimeStamp record as a small card, and entries, people and shared events can link to records in other apps (a CypherLog project, a FiatLife budget). Agents work across the suite through each app's MCP tools and can only propose drafts that a person approves.

### Backend stack, storage, and multi-client API

- **Go (Golang) single binary.** Chosen for decades-long backwards compatibility, low memory footprint (~25 MB idle), native goroutine background workers (`ffmpeg` proxy encoding, WhisperX HTTP calls, OpenTimestamps `stamp`/`upgrade`, Citadel Wire staging buffer, Immich/NAS sync) without external queue brokers, and embedded web UI (`embed.FS`).
- **SQLite (`WAL` mode + `FTS5`) via pure-Go `modernc.org/sqlite` + plain files on disk.** Zero-CGO cross-compilation for Linux, macOS, Windows, and ARM; 50-year archival longevity, trivial backups (`VACUUM INTO`), and built-in full-text search. Keep `timestamp.db` on local disk/SSD (never SMB/NFS).
- **Media stays on disk, not in DB blobs.** Original audio, video, photos, canonical `entry.json` manifests, and `.ots` proofs live in a clean folder tree; SQLite indexes them.
- **Multi-client `/api/v1/...` API (Web, Desktop, Mobile, Apple TV, Roku).** Clean JSON API + HTTP Range streaming (`H.264/AAC` MP4), standard `.vtt` captions alongside word-level karaoke JSON, server-resized image thumbnails (`/media/{id}/thumb?w=...`), resumable uploads (`tus` protocol), and standard OAuth 2.0 device sign-in (RFC 8628) for TVs. Native desktop apps can wrap the Go server via **Wails**; opaque `user_preferences` JSON keeps UI/theme state 100% separate from canonical records.
- **Built-in MCP (Model Context Protocol) server.** Exposed via `stdio` (local desktop) and opt-in Streamable HTTP with **scoped per-archive, per-visibility Bearer tokens** so AI agents can search, transcribe, organize, cross-link, and verify archives on a user's behalf without bypassing privacy boundaries or accessing encrypted private vaults.
- **The format outlives the software.** Because no single app is guaranteed to stay in use for 30–50 years, the self-describing plain-folder archive (UUIDv7 IDs, `entry.json`, standard media formats, `.ots` proofs, GEDCOM, and `README.md`) is the true long-term artifact so any future viewer can read or merge it.

### Entries

- **Types:** text, audio, video and photo, plus a separate provenance (typed, dictated, recorded, transcribed letter, imported). An entry can hold several media files, each with its own transcript.
- **Each entry stores three times:**
  - when it was written (UTC),
  - the writer's time zone,
  - the date it is *about*, which may be fuzzy ("summer 1987", "around 1962").
- **The timeline is sorted by the date an entry is about**, so a memory recorded in 2026 about 1969 sits in 1969.
- **Drafts autosave; Done seals.** Writing or editing autosaves to a private draft as you go. Only tapping Done writes and seals the entry, so an evening of writing makes one sealed version, not hundreds.
- **Only the owner changes an entry.** Family members can pin a headline to a shared entry or fix its transcript (the fix is saved as a revision under their name), but only the owner edits its content, changes who sees it, or deletes it.
- **Transcription (pluggable OpenAI-compatible HTTP endpoint):** Decoupled from the core app via settings (`TRANSCRIBE_URL` + optional API key and model name) so Whisper isn't baked into TimeStamp:
  - **Self-hosted sidecar (default for privacy):** local WhisperX container (best forced-alignment word timings for karaoke playback), with faster-whisper / Speaches or whisper.cpp server as lighter CPU fallbacks (same machine or over LAN/Tailscale).
  - **Hosted Whisper API option:** for people who don't want to host a model, allow entering an API key and endpoint (OpenAI Whisper, Groq, or any compatible Whisper API) directly in settings.
  - **Graceful fallback:** if no endpoint is configured yet, recordings still save normally as `"pending transcript"` and backfill once a model is connected.
- **Playback:** word timings drive the follow-along highlight. Hyperaudio Lite is one existing library for this.

### Video

- Transcribe it like audio: extract the audio track with ffmpeg, run WhisperX, show highlighted captions over the video.
- **Keep two copies:**
  - the original exactly as recorded, which is the true record and what the timestamp proof covers;
  - a smaller copy for everyday playback (H.265 or AV1 at about 15–25 MB per minute).
- **Long-term format:** MP4 with H.264 video and AAC audio is the safest bet for decades.
- **Storage:** phone video is about 100–200 MB per minute raw. 5 minutes a day is about 30–45 GB a year after re-encoding.
- **Phone metadata:** decide on purpose whether to keep GPS location and device info or strip them, especially for family-visible entries.
- Transcoding and transcription run in the background on the server.

### Media sources and sync

- **Curated import over firehose sync:** External libraries connect as sources rather than dumping an entire camera roll into the diary. Users attach media via an **"On this day in your library"** date picker or by dropping items into a dedicated `TimeStamp` watch album/folder.
- **Immich (self-hosted):** Connects via a per-user API key. Supports querying by date range, watching a `TimeStamp` album/tag, streaming playback proxies without duplicating originals, and mapping Immich face/people tags to TimeStamp person records.
- **Home video / photo archive (NAS or local folders):** Mounted read-only (SMB/NFS/local path) so originals are never altered or corrupted. A background indexer reads EXIF/`ffprobe` dates with filename/folder date fallbacks (e.g. `1984-07-14_maine-super8.mp4`) for digitized VHS/Hi8/Super-8 reels, caching lightweight playback proxies and WhisperX transcripts while leaving master files untouched.
- **Google Drive (for non-self-hosting family members):** Connects via per-folder OAuth (`drive.file` scope + Google Picker) — or `rclone` as an early zero-code bridge — and copies attached files into local archive storage so cloud link rot or closed accounts cannot break entries. Drive can also act as an automated backup target for plain-folder exports.
- **Self-contained exports:** Running a plain-folder export resolves any referenced Immich or NAS media and copies the actual files into the export directory so long-term backups have zero external dependencies.

### Multi-archive support and family timelines (designed in from the start)

- **Multiple isolated `archives` on one server.** Supports `personal`, `family`, `research`, and `case` archives in separate top-level disk folders (`/data/archives/<slug>/`) with independent permissions, default themes, and world-news settings—so a work investigation or research timeline never mixes with a personal or family diary.
- **Single shared family instance first, portable exports always.** The primary personal setup is one shared family server with family-tree navigation and selective personal-to-family sharing, while UUIDv7 identifiers and self-describing exports allow separate archives to be merged later without locking into TimeStamp.
- **Generic `entities` + `entity_links` + optional `sources[]`.** Entities (`person | organization | place | project`) and typed links (`parent_of`, `spouse_of`, `worked_at`, `witness_to`, `cited_in`) plus optional `sources[]` citations power both **People & Family Trees** (with GEDCOM export) and **investigative / research timelines** from the exact same tables.
- **Tagging** the entities mentioned in an entry links entries across timelines.
- **Shared events:** an optional event ID links several people's accounts of the same thing (a wedding, the moon landing), shown side by side.
- **Export to GEDCOM**, the standard family-tree format, so it works with genealogy software.
- **Plain-folder export** readable without the app:
  - entries as UTF-8 Markdown or JSON,
  - audio as FLAC or Opus,
  - video as MP4,
  - the timestamp proofs,
  - a README explaining the layout.

  This export is the real long-term archive.
- **OpenTimestamps (no hardware/device signing keys):** Stamp a canonical `entry.json` manifest (covering text, metadata, and SHA-256 hashes of all original attachments) against the Bitcoin blockchain so anyone can prove decades later when an entry existed and that it hasn't changed—without keys to lose or fees to pay. Edits stay append-only so originals remain verifiable; background `ots stamp` + `ots upgrade` finalizes `.ots` proofs once mined into a block, and `.ots` files ship beside entries in exports. The stamped `entry.json` is never rewritten: everything that changes later (transcripts, proxies, proof status) lives in a separate `entry.state.json`.
- **Bitcoin stays under the hood.** The UI never says Bitcoin, blockchain, OpenTimestamps or block numbers. People see plain-language status: *Sealing…* (right after saving), then *Sealed: this entry existed by 4 March 2026 and hasn't changed since*. The details live only in technical places: a "How sealing works" page, the export README (so anyone can check the `.ots` proofs with standard OpenTimestamps tools, no TimeStamp needed), and the API/MCP `verify_ots` output. No wallet, coins or fees are ever involved.

### "The world that day": the news cache

- **No central service: each server fetches for itself.** Every TimeStamp server runs a small nightly job that pulls from sources that have already done the aggregating and summarizing, and saves a private snapshot for its own household (like an RSS reader keeping an archive). The project runs no news infrastructure, pays no LLM bills, and never republishes anyone's content.
- **A shared global cache stays optional and later.** If it ever exists, summarize once for everyone and publish a static daily file (cheap: one small-model run a day plus near-free static hosting). Content licensing must be settled first. If a paid tier ever exists, it is hosted TimeStamp (running the server for people), not news access; self-hosted stays free and fully featured.
- **Only keep snapshots on days with entries.** News, market, and weather snapshots are only saved into the permanent archive and shown in the UI on days that have a photo, video, voice memo, or diary entry — never as standalone news-only days. World context stays attached to the day's memories rather than filling empty calendar dates.
- **Source adapters.** Each source is a small plug-in with one job: given a date, return items (headline, short summary, time, topic tags, link, provenance) in TimeStamp's snapshot format. A source that shuts down or changes format breaks only its own adapter. Each archive chooses which adapters are on, and users can add their own (a hometown paper's RSS, a team's feed).
- **Store a local snapshot:** headline, source, time, topic tags, the concise summary, a link, and provenance (e.g. a Nostr event ID and signature) in plain JSON/Markdown so past days stay owned locally even if an upstream feed disappears. Never store full article text.
- **Adapters:**

| Adapter | What it gives | Coverage | Default |
|---|---|---|---|
| Citadel Wire (`citadelwire.com`) | Daily Wire (21:30 UTC): one-paragraph day summary, numbered top stories, price line (BTC, gold, oil, S&P 500, US 10Y, block height). Also Morning/Editor wires | 18 Apr 2025 onward. Geopolitics, markets, Bitcoin, security, software | On |
| Open-Meteo | Weather, live and historical | 1940 onward | On |
| Prices | Citadel Wire's daily price line for recent days; FRED (St. Louis Fed, free API key) for historical prices and rates | Decades back | On |
| Chronicling America (Library of Congress) | Scanned newspaper front pages with OCR text, public domain, free API | 1756–1963 | On for historical dates |
| TheSportsDB | Scores and results | Varies | Optional |
| RSS (generic) | Any feed the user chooses: local paper, team, trusted outlets | Live only | Optional, user-configured |
| GDELT | Machine-coded world events; article links from 2015 | 1979 onward | Optional |
| Wikipedia | Current-events portal and year/month pages | ~2002 onward / centuries | Optional, off by default (user's call) |

- **Citadel Wire notes** (checked 13 Dec 2026):
  - Curated by ODELL, reader-funded, no paywall. Summaries are written by AI models, so store them marked as AI-written with the source link.
  - Every post is signed on Nostr (`wire@primal.net`); store `nostr_event_id` for provenance, and posts stay retrievable from relays if the site goes away.
  - Feeds: `/feed/briefings.json` (JSON Feed 1.1, with `tags`), `/feed/briefings.xml`, `/posts/<slug>/index.md` (Markdown with YAML frontmatter), `/archive/search-index.json` (full archive), `/llms.txt` (endpoint map).
  - No license or terms are published, so default copyright applies. Private per-household capture is fine; ask ODELL (reachable on Nostr) before any shared cache or public use.
- **Known gap: 1964 to April 2025.** No free, curated, non-Wikipedia news source covers it well. For that era, show weather, prices, the user's own pins and RSS, and GDELT if enabled, until a better adapter turns up.
- **Avoid** paid news APIs such as NewsAPI, whose licenses forbid republishing cached content.
- **Pipeline:**
  1. **Nightly capture:** each enabled adapter fetches today (Citadel Wire's Daily Wire, weather, prices) into a short staging buffer. Since Citadel Wire's archive is retrievable by date, the buffer is protection against the site going away, not a requirement.
  2. **Promote on entry:** when an entry lands on a date, that day's snapshot moves into the permanent archive (links saved on archive.org). For an entry near midnight, promote both adjacent UTC days. Fuzzy-date entries (season, approximate year) get no daily snapshot.
  3. **Older dates:** fetched on demand when an entry is created, from the historical adapters (Chronicling America, FRED, Open-Meteo, GDELT if on).
  4. **Normalize:** map each adapter's own categories to TimeStamp topics (`Geopolitics`, `Markets`, `Tech`, `Culture`, `Sports`, `Weather`, `Local`).
  5. **Optional summarize step:** off by default. Anyone with a local model (e.g. Ollama) or an API key can turn it on to summarize raw RSS adapters.
- **Filtering in the UI:**
  - **Wire / tier toggle:** `Briefing / Editor` (default compact daily summary) vs. `Main Wire` / `Code Wire`.
  - **Topic tags:** simple category chips so readers can mute or focus on specific topics.
  - **One-click pin:** pin the 1–2 headlines that mattered most to that day's entry.
- **Time zones:** bundle news by UTC day, with a time on every item. The app builds each reader's local day from the bundles on either side.
- **Too many headlines is the biggest design risk.** Keep each day short, and let people pin the story that mattered to them.

### Themeability, personalization, and UI separation

- **Core vs. presentation:** TimeStamp's core job is keeping memories **protected, organized, timestamped, and retrievable**—both for the built-in UI and for **AI agents or external UIs** interacting over a clean, versioned backend API (`/api/v1/...`) and the self-describing plain-folder archive. Visual presentation is completely decoupled so users (or their agents) can personalize how they experience their archive without ever touching data integrity.
- **3-layer boundary:**
  - **UI-agnostic backend & data model:** SQLite, `entry.json`, and `/api/v1/...` store pure archival facts only—zero presentation state (no card colors, 3D angles, or theme settings mixed into entries).
  - **Shared headless core client (`TimeStampCore`):** One theme-independent client layer owns auth/permissions, search/filtering, karaoke word-timing sync, MediaRecorder capture, and optional client-side passphrase decryption. Themes consume clean state and invoke actions without re-implementing security or playback logic.
  - **Two tiers of theming inside `/themes/<name>/`:**
    - *Tier A — CSS Token Packs (zero-JS, safe):* Semantic CSS custom properties (`--ts-bg`, `--ts-surface`, `--ts-accent`, `--ts-font-display`, etc.) + a drop-in `theme.css` so anyone can restyle the app safely.
    - *Tier B — Pluggable Stage Renderers:* Layouts (`RING`, `TUNNEL`, `WALL`, or custom community/agent-built views such as a paper scrapbook or minimalist feed) implement a minimal `mount / update / focusEntry / unmount` contract.
- **Built-in Safe Fallback:** Ship a plain, accessible reader view inside core; if a custom theme fails to load or throws an error, TimeStamp catches it and falls back cleanly so cosmetics can never lock anyone out of their memories.

## Look and feel

The *Fringe* Recordist Chamber is TimeStamp's **default flagship theme**, built on top of the themeable architecture above.

Inspired by the Recordists' archive room in *Fringe* season 5, episode 3, "The Recordist":

- **The look:** an off-white room, glowing cyan holograms, thin rings, translucent panels.
- **The wall:** a year of days as lit tiles. Brighter tiles are days with more entries.
- **The rings:** time shown as a dial around the selected day.
- **Entry panels:** a transcript highlighted as the audio plays, with that day's headlines beside it.

Interactive local 3D Chamber prototype is in root [`index.html`](index.html):
- `RING` 3D cylindrical archive, `TUNNEL` chronological Z-depth corridor with era gates, and `WALL` 365-day storage matrix.
- Interactive Concentric Orbital Dial with true calendar dates, per-person rings, and radial shared-event alignment beams.
- Focus Inspector (karaoke word-sync playback, live Canvas video player, photo Meta Loupe, `"The World That Day"` sidebar) and `+ RECORD` booth.

Second standalone theme prototype is in [`heirloom.html`](heirloom.html) (Dieter Rams / Braun / Leica gallery aesthetic sharing `js/data.js` with `index.html`):
- Interactive 3D page-flipping hardcover `Book` view, `Scroll` view, matte-graphite `Videos (TV)` channel surfer, light-table `Photos (Slides)` magazine, Braun SK-4 inspired `Voice (Radio)` tuner, and `PRESS ARCHIVE` world clippings.

The original static mockup is in [`Mockup/`](Mockup/):
- `index.html` opens in any browser.
- `Main.dc.html` is the design-canvas source.

Live canvas: https://claude.ai/artifact/7L3dy7EJNK41GoZnL6htXW

## Open questions and next steps

The phases, exit checks, open-source reuse map and remaining decisions are in [ROADMAP.md](ROADMAP.md).

## Shelved for later

- **Physical archive cubes:** 3D-printed cubes holding a USB drive or NFC tag with an exported archive, plus a Raspberry Pi pedestal that plays a cube's timeline when one is set on it.
