# Phase 3 proposals: agents bring their own audio and transcripts

Status: **proposal, for Sam's review.** Nothing here is spec until it's folded into `SCHEMA.md` with target tests.

## Why

People will increasingly have their own agent, either part of an AI subscription or self-hosted (for example Hermes or openclaw), that already records and transcribes audio. TimeStamp shouldn't compete with that. It should be the place those agents **file** a memory: it stores the original, seals it, keeps the world context, and proves when it existed. Server transcription stays, but as one optional source among several.

Little of Phase 2 is wasted. Uploads, sealing, proxies, world context and the job queue are what an agent needs from TimeStamp. Only the `whisper` job becomes optional.

## What already holds (no change)

- **The seal covers the audio, not the transcript.** `entry.json` holds each original's SHA-256, and `entry.json` is what gets stamped. Machine transcripts live in `entry.state.json` and `media/<id>/transcript.words.json`, which are never stamped (SCHEMA §0 rule 3, §3). A transcript can be replaced at any time without touching the proof.
- **A human correction is authored content.** It is saved as a revision in `transcript_corrections` and sealed like any other edit (§2).
- **Transcription is pluggable.** It goes to any OpenAI-compatible endpoint (`TRANSCRIBE_URL`) and is off when none is set.

## P3-1: Bring your own transcript (REST, Phase 3)

- **New route:** `PUT /api/v1/archives/{slug}/entries/{id}/media/{mediaId}/transcript`
  - Body: `{ "text", "language"?, "source": "<short label, e.g. hermes/whisper-small>", "words": [{ "start", "end", "word", "confidence"? }] }`.
  - The server checks that word times are non-negative and in order, that `end` stays within the media's duration (plus 1 s of slack), and that the words, joined, match `text`. It enforces size caps (10 MiB of JSON, 200,000 words). If any check fails, it answers `400` and changes nothing.
  - The server writes `transcript.words.json` and builds `captions.vtt` from the words itself (the client never sends VTT). It then sets the transcript in `entry.state.json` to `status: "ready"`, `model: "client:<source>"`, `supplied_by_username`, `supplied_utc`, and indexes the text for search.
  - It also accepts `text` with no `words`. The transcript is then searchable, but playback shows no word highlighting.
- **At creation too:** each media item in `POST /entries` (and in draft Done) may carry the same `transcript` object, so an agent can file audio and text in one call.
- **Precedence:** a human correction comes first, then a supplied transcript, then the server's `whisper` output. Supplying a transcript cancels a queued `whisper` job for that media. A later `whisper` result never overwrites a supplied transcript. Re-supplying replaces the earlier supplied one, and the old files go to `revisions/`.
- **Who may supply one:** the same people who may correct a transcript (the owner, or a contributor who can see the entry). For a token, the `write` scope or the agent scope in P3-3 applies. Hidden entries answer the same `404` as missing ones (rule 8).
- **Privacy:** a supplied transcript never leaves the server. It doesn't touch the remote-transcription opt-ins (§10.5). Encrypted entries get no plaintext transcript, as today (§5); the client can supply an encrypted words file once Phase 5 encryption lands.
- **Rebuild:** everything lives on disk next to the media, so live == rebuilt holds without re-running anything.

## P3-2: Server transcription becomes one optional source

- No `TRANSCRIBE_URL` means a new audio item's transcript status is `none` (not `pending`). It waits for a supplied transcript and queues no job.
- An archive setting, `transcription: "server" | "client" | "either"` (default `either`), lets a family that uses agents turn server transcription off for that archive without changing server config.

## P3-3: A thin MCP server over the same API

This pulls a small part of Phase 4 forward. It is the same code paths as REST, with no new storage.
- Tools:
  - `upload_media`: a local file path for stdio MCP, or chunked bytes over HTTP MCP, sent through the tus upload.
  - `create_entry` or `create_draft`: with media and an optional transcript.
  - `attach_transcript`: P3-1.
  - `get_proof`: returns `entry.json`, `entry.json.ots` and the seal status.
  - The existing read tools (`search`, `get`, `get_world_context`, `verify_ots`).
- **Decision needed (Sam):** today SCHEMA §9 says *agents only draft*. Every agent action waits in the person's approval list, and an MCP token can never hold `write`. For "my agent files my voice memo", that means one tap to approve per memo. Options:
  - **(a) Keep drafts only.** Safest. The approval list can offer "approve all from this agent".
  - **(b) Add a narrow `capture` scope** (recommended). The owner's own agent may create **new** entries in the owner's own archives, at `private` visibility only, with media and transcripts. It can never edit, share, widen visibility or delete. Each entry records `revision.drafted_by: "agent:<label>"`, so the person can see what their agent filed and promote it later. This changes SCHEMA §9 security invariant 2 ("agents only draft") for that one scope, so it needs your explicit OK.
- **Phase placement:** P3-1 and P3-2 fit Phase 3 (the daily app needs them anyway). The MCP server could be Phase 3's last item or stay at the start of Phase 4. I recommend **Phase 3's last item**, after the app clients, so dogfooding covers both a person and their agent filing memories.

## P3-4: An "agent recipe" doc

A short `docs/agents.md` showing the three calls an agent makes: upload the audio, create the entry with the transcript, read the proof back. It covers both REST and MCP, so a Hermes or openclaw skill can be written against it in an afternoon.

## Target tests to write once agreed

- Supplied transcript: validation (bad order, past the duration, mismatched text, too big) leaves disk unchanged; on success the words and VTT files exist, search finds the text, and live == rebuilt.
- Precedence: a whisper result after a supplied transcript doesn't overwrite it; a correction beats both; re-supplying keeps the old files in `revisions/`.
- The seal is unchanged by supplying a transcript: `entry.json` and its `.ots` are byte-identical before and after.
- Hidden entry or media: the same `404` as missing, across the new route (added to the privacy sweep).
- No `TRANSCRIBE_URL`: no `whisper` job, and status `none`.
- If (b) is chosen: a `capture` token can create only new private entries of its owner. Every other write is `403` with nothing changed, and it can never widen visibility.

## Decisions

- **2026-12-15, Sam: capture (option b).** In Sam's words, the agent "should probably be able to just file them for you with a tag". A person's own agent files new entries directly, tagged as agent-filed (`revision.drafted_by: "agent:<label>"`, shown in the app). It can't edit, share, widen visibility or delete. SCHEMA §9 security invariant 2 changes for the `capture` scope only, together with its tests, when this is folded into the spec.
- **2026-12-15, Sam: capture reaches wherever it's explicitly allowed.** The agent may file anywhere its token was explicitly given: the archives in `archive_ids` and the visibilities in `allowed_visibilities`. Nothing is implied, so a capture token with no explicit list can file nowhere. It never exceeds its owner's own rights (§9 invariant 5), never files `after_death`, and never files into someone else's private space. The spec must make the grant visible when the token is created ("can file to: family, private") and revocable like any token.

---

# Phase 3 plan (prep, 2026-12-15)

## Where things stand

- **Server:** Phase 2 code is in (`2192068`), and 251 tests pass. Phase 2 stays *In review* until the end-to-end check finishes: tonight's world capture for an entry's own day, then *Sealed* and reference `ots verify` tomorrow. Transcription also needs a service.
- **Front-ends:** `index.html` (Recordist 3D) and `heirloom.html` (Heirloom Journal) run entirely on `js/data.js`. That is a synchronous `TimeStamp.Data` object holding a made-up family (Arthur, Clara, Elena, Sam), a hard-coded world-by-date table, and new entries saved to `localStorage`. Nothing talks to the server yet. Recordist can already record audio (`MediaRecorder` in `js/inspector.js`). Heirloom's "Add Memory" accepts a photo and typed text.
- **Not specified anywhere yet:** how the server serves the web app, browser sign-in for these pages, and the fallback reader.

## Milestones

| # | Milestone | Who | Notes |
|---|---|---|---|
| M0 | Phase 2 close-out | Claude | Finish the end-to-end check; close Phase 2 on Sam's word. |
| M1 | Serve the web app from the binary | spec+tests Claude, code Neon | `embed.FS` at `/`, same origin as `/api/v1`, so the existing cookie sign-in and CSRF rules apply unchanged. Strict CSP, no third-party scripts. Google Fonts are self-hosted or dropped. A sign-in page (password and Nostr). |
| M2 | `TimeStampCore` (shared headless client) | Neon, reviewed by Claude | One small JS module with no build step. Async API: `signIn`, `listArchives`, `listEntries(scope, filters)`, `getEntry`, `createEntry` (tus upload + create), `revise`, `share`, `search`, `world(date)`, `media URLs`, `pins`. It maps server records to the shape the two UIs render (people → entities, `dateAbout` → `date_about`, visibility). `data.js` keeps only presentation helpers (`renderPhotoArt`, date formatting). |
| M3 | Heirloom on the real API | Neon | First, because it is the simpler UI and its form already matches an entry. Add a **record** button (phone microphone through `MediaRecorder`), resumable upload, playback with **word highlighting** from `words.json`, *Sealing… / Sealed* badges, and the day's world items. This makes the full Phase 2 "Done when" demo possible on a phone. |
| M4 | Recordist 3D on the real API | Neon | Same core. The 3D views read the same data. |
| M5 | Fallback reader | spec+tests Claude, code Neon | A plain, accessible, server-rendered HTML reader inside the binary (`/read/...`), with no JavaScript required. It lists entries, shows text, plays audio, shows the transcript and the seal status. It uses the same permission checks, so hidden equals missing applies here too (rule 8). It is always reachable when a theme breaks. |
| M6 | Bring your own transcript + optional server transcription | spec+tests Claude, code Neon | P3-1 and P3-2 above. |
| M7 | `capture` scope + thin MCP server + agent recipe | spec+tests Claude, code Neon | P3-3 and P3-4, with Sam's decisions. |
| M8 | Dogfooding | Sam and family | Several weeks of real use. Every paper cut goes into a running `PHASE3_PAPERCUTS.md` and gets fixed. |

M1 and M6 don't depend on each other, so the server spec for both can be written first while Neon builds M2.

## Decisions for Sam

1. **Serve the app from the binary at `/`** (recommended), or keep the pages as separate static files on another origin? Same origin keeps sign-in simple and safe.
2. **The made-up demo family:** remove it from the real app (recommended). A `timestamp demo` command can seed a separate demo archive through the API, so the themes can still be shown off.
3. **Heirloom first** (recommended), then Recordist.
4. **Phone recording in the browser** (a web app you add to the home screen) is enough for Phase 3 (recommended). Native apps stay under "Later".

## Findings from Phase 3 prep (2026-12-15)

- **E6: new audio is never transcribed.** Nothing sets `transcript.status = "pending"` when audio is created through the API. On the e2e server, the uploaded recording has transcript status `""` on disk and `none` in the index, and no `whisper` job was ever queued. The Phase 2 transcription tests pass only because they plant `pending` by hand. Fixed by SCHEMA §11.1, tested by `TestInvP3NewAudioGetsServerTranscript`.
- **E7: the model name is fixed at `whisper-1`.** Speaches and other local servers need their own model name (for example `Systran/faster-whisper-small`). SCHEMA §11.1 adds `TRANSCRIBE_MODEL`.
- **Route.** The supplied-transcript route sits at `PUT /api/v1/media/{mediaId}/transcript`, next to the existing `GET /api/v1/media/{mediaId}/words.json`, instead of the longer entry path in P3-1. An agent needs only the media id it got back from the create call.

## Sam's decisions on the Phase 3 plan (2026-12-15)

1. **Interchangeable front ends, served by the TimeStamp instance itself.** Each user can pick or configure the interface that suits them; the backend never changes. The front-end primitives and the theme model are still to be discussed with Sam before M1 is specified.
2. **Demo family stays built in for now**, as a reference to check functionality.
3. **Bare-minimum interfaces first.** Neither Heirloom nor Recordist needs its full themed layout in Phase 3; a plain interface that exercises every function is enough. (M3/M4 shrink accordingly.)
4. **Recording from the web app**; native apps later.
5. **E6/E7 are fixed before Phase 3 starts**, as Phase 2 close-out (the Phase 2 "Done when" needs a transcript). The §11.1 supplied-transcript work ships in the same change.

## Theme model agreed (2026-12-15)

Sam confirmed the vision: "personalization on top of a common backend so each user can make it their own and display it any way they choose." It is specified in SCHEMA §11.2: a shell, display-only sandboxed themes, a theme API, style tokens with a contrast guard, personal themes that become family themes only with admin approval, and the fallback reader.

Milestones change to match:
- **M1** becomes the shell, the sandbox, the theme API and the built-in `plain` theme (bare minimum, exercising every op).
- **M3/M4** become ports of Heirloom and Recordist to the theme API. They are no longer required for Phase 3's "Done when".
- **M5** is the fallback reader.
- **New, M7b:** the `theme` token scope and personal and family theme upload, so an agent can build someone a theme.

## Neon notes

- **Part 1 (`§11.1`, protected test updates):**
  - Added `PUT /api/v1/media/{mediaId}/transcript` (`invAuthClassWrite`) to `invAuthRouteTable` in [internal/api/inv_auth_routes_test.go](internal/api/inv_auth_routes_test.go) so `TestInvAuthRouteTableCoversEveryRegisteredRoute` and `TestInvAuthRouteClassSweep` cover the new write route.
  - Added `PUT media/{mediaId}/transcript` (`RULE-8`) to `invPrivSweepRoutes` in [internal/api/inv_priv_sweep_test.go](internal/api/inv_priv_sweep_test.go) so `TestInvPrivHiddenEqualsMissingSweep` and `TestInvPrivSweepCoversEveryRoute` verify hidden == missing parity on the new media route.
- **Part 2 (`§11.2`, protected test & schema updates):**
  - Added `invAuthClassTheme`, `invAuthClassReader` (checks anonymous `303` to `/` without following redirect), and the 9 new shell/theme/reader route rows to [internal/api/inv_auth_routes_test.go](internal/api/inv_auth_routes_test.go).
  - Classified the 9 shell/theme/reader routes in `invPrivExcludedRoutes` in [internal/api/inv_priv_sweep_test.go](internal/api/inv_priv_sweep_test.go).
  - Updated `TestMigration0005UploadsTableAndFKCheck` in [internal/db/db_test.go](internal/db/db_test.go) to call `prov.DownTo(..., 4)` after adding migration `0006_phase3_themes.sql` (`user_themes` table, documented in `SCHEMA.md` §11.2).
  - Added `"user_themes": true` (`SCHEMA §11.2, migration 0006`) to `invStoreDBOnlyTables` in [internal/api/inv_store_rig_test.go](internal/api/inv_store_rig_test.go) because `themes/` is excluded from `reindex` (`[db]` table backed up via `backups/`).
  - Updated `TestInvStoreDBOnlyStateSurvivesReindex` in [internal/api/inv_store_forgiveness_test.go](internal/api/inv_store_forgiveness_test.go#L127) (`PUT /display-defaults`) from `"heirloom"` to `"plain"` because §11.2 validates family archive default themes (`"Until then, family themes are only the built-ins"` -> `400 {"error":"unknown theme"}`), and currently only `"plain"` is built in.
  - Updated `TestInvAuthR4DeviceNeverAuthenticatesAlone` in [internal/api/inv_auth_r4_devices_test.go](internal/api/inv_auth_r4_devices_test.go#L333-L355) so `invAuthClassReader` (`/read/{slug}/` and `/read/{slug}/{entryId}`) uses a non-redirecting client (`ErrUseLastResponse`) and asserts `303` `Location: /` rather than following the redirect to `200 /`.

## Agent access plan (Sam, 2026-12-15)

1. **Keys first**, like Mealie: MCP over stdio (`timestamp mcp`) and HTTP (`/mcp`, bearer key), using the existing scoped, hashed, revocable tokens.
2. **Edit a key's access** (new): add or remove archives and visibilities on an existing key without re-issuing it. Widening needs a human session; changes apply on the next request.
3. **Then hosted-agent connectors** (OAuth sign-in for apps like Claude), because Sam has no self-hosted agent yet. This needs the TimeStamp server reachable over public HTTPS (for example through a tunnel); that is part of its design.

## Claude notes (implementing while Neon is out of quota)

- **Part 3 (§11.3):** finished Neon's capture work. Fixed `TestMigration0006UserThemesAndFKCheck` to use `DownTo(5)` once 0007 existed. Added `TestP3CaptureExternalIDNeverReadsBack`.
- **Step 1 MCP (§11.4), protected test updates:**
  - `inv_auth_routes_test.go`: added class `invAuthClassMCP` (only an `mcp`-kind key passes; sessions and other tokens get 403). Added rows for `POST /mcp` and `GET .../entries/{id}/proof` (read class, family entry). There is no private-proof row: with no proof, a visible entry also answers 404, so that cell can't tell a denial from a missing proof. The privacy sweep covers hidden equals missing instead.
  - `inv_priv_sweep_test.go`: added `GET entries/{id}/proof` (RULE-8).

### E8: transcription cut off after 15 seconds (found 2026-12-16 with a real voice note)
- **Symptom:** a 10 s voice note sent to local CPU Whisper (Speaches) failed with "timeout awaiting response headers".
- **Cause:** every outbound client used the 15 s response-header timeout from §10.4. Whisper servers send no headers until the transcript is ready, so the 10-minute transcription limit could never be reached.
- **Fix:** a client whose whole-request limit is longer than the 20 s default (transcription only) waits for headers for that whole limit. Every other client keeps 15 s. Test: `TestHeaderTimeoutFollowsLongRequestTimeout`.
- **Spec:** SCHEMA §10.4 now says the header limit for transcription is its 10-minute limit.
- **Setup note:** the server needs `--outbound-allowed-hosts 127.0.0.1` for local Whisper at 127.0.0.1. Without it, the call is blocked by policy (as the spec intends). The docs/agents.md recipe should say so.

## Decision: Whisper on Start9 (Sam, 2026-12-16)
- Bundle Speaches inside the TimeStamp Start9 package as an optional second container. Only TimeStamp can reach it; nothing is exposed on the LAN.
- The package config gets a place to choose and load the model: off / a short preset list (e.g. small, distil-large-v3) / a custom Hugging Face model id. Choosing one downloads it into the package's own storage, so it's included in Start9 backups, and sets `TRANSCRIBE_URL`, `TRANSCRIBE_MODEL` and the outbound allowlist automatically.
- Not Ollama for now: stock Ollama doesn't serve `/v1/audio/transcriptions` for Whisper (checked 2026-12-16). Revisit before packaging.
- **Choosing a model** takes a Hugging Face model id, not a URL. Before switching, the package must:
  1. confirm the id is in Speaches' own registry of speech-to-text models (`GET /v1/registry`, filtered to automatic-speech-recognition). Anything else is refused before any download.
  2. check the download size against free disk space, and warn when the model is likely too big for the box's RAM.
  3. after downloading, transcribe a short bundled test clip. TimeStamp switches to the new model only if that succeeds; otherwise the previous model stays.
- **Keeping Speaches current (once the repo is on GitHub):** pin an exact Speaches release and digest in the package (never `latest`). Renovate or Dependabot opens a PR when a new release appears. CI on that PR runs a real test transcription with the new image. Users get it only when Sam publishes a new package version. The same bot covers Go modules.

### E9: a feed's whole history attached to every day (found 2026-12-16 with Sam's Citadel Wire URL)
- **Symptom:** `https://citadelwire.com/feed/daily.xml` carries 13 daily items. The RSS adapter, which Citadel Wire reused, kept every item for every captured day, so each day's world context would have listed two weeks of headlines. Items were also all labeled adapter `rss`, with no `item_time` or `edition`.
- **Fix:** keep only items published on the captured UTC day. Undated items are still kept, since they can't be placed and the Phase 2 world tests rely on them. Also set `item_time`, the real adapter name, and the Citadel Wire `edition`. SCHEMA §10.9 has the new rule. Tests: `TestFeedsKeepOnlyTheCapturedDay` and `TestCitadelWireDailyEdition`. Checked against the live feed: 15 Dec and 14 Dec each get exactly their own Daily Wire.

### E10: the entry list stopped at 200 (found 2026-12-16 in the theme API review)
- **Symptom:** `GET /api/v1/archives/{slug}/entries` ended with a fixed `LIMIT 200` and offered no way to reach older entries. The shell's `timeline` op passed a `cursor` and the MCP tool `list_entries` sent `limit` and `cursor`; the route ignored both, so a theme or an agent could never see entry 201.
- **Fix:** keyset paging in the list's own order: `limit` (1–200, default 200), `cursor`, and `next_cursor` (`null` on the last page). Bad values answer `400 {"error":"invalid limit"}` or `{"error":"invalid cursor"}`. The shell passes `limit` through, and the plain theme shows "Load more". The fallback reader already paged the same way (`?before=`), so it is unchanged.
- **Spec:** SCHEMA §8, "Entries, Timelines & Search". Tests: `TestEntriesListPagesPastTwoHundred`, `TestEntriesListCursorMatchesUnpagedOrderForEveryFilter` (every filter, two callers, ties on one date, limits 1/4/7, private entries never shown), `TestEntriesListRejectsBadLimitAndCursor`, `TestMCPListEntriesPages`.

## Theme API v1 made stable (Sam approved, 2026-12-16/17)
- **Why:** agents should be able to build a working front end from the contract alone. The first shell passed raw route output through, dropped filters, and had no way to test a theme.
- **Contract:** `docs/THEME_API.md` and `docs/theme-api-v1.schema.json` are normative; SCHEMA §11.2 points to them.
- **Server:** read-only view routes, SCHEMA §11.5 (`/view/capabilities`, `/view/entries`, `/view/entries/{id}`, `/view/days/{date}`, `/view/calendar/{year}`, `/view/people`), with filters, `can` flags, `filed_by_agent` and transcript origin. The shell forwards theme ops to them unchanged.
- **Tests:** `p3_view_test.go` checks every route against the JSON Schema, the filters and the `can` flags; the view routes are in the auth route table and both privacy sweeps (hidden equals missing).
- **Theme kit:** `timestamp theme serve` and `timestamp theme check` (`internal/themekit`), a real server on demo data. `kit_test.go` runs the check on the plain theme and on a broken copy when Chrome is installed, and skips otherwise.
- **Not done:** `changed` for changes made elsewhere (needs the Phase 4 sync feed).
- **Light and dark (Sam, 2026-12-17):** a theme may carry a set for the other mode (`tokens.dark` or `tokens.light`, colours only, contrast-checked, gaps filled from plain's set for that mode). Each person picks Auto, Light or Dark (`user_preferences.prefs_json.mode`, per archive like `theme`); `GET .../theme` returns `modes` and `mode_pref`; the shell sends the `tokens` event. Plain has a dark set and follows it. Tests: `p3_theme_modes_test.go`; `theme check` adds a dark screenshot. 
- **Palettes (Sam, 2026-12-17):** colour-only themes, one JSON file (`{id, name, tokens}`, at most 16 KiB) laid over whichever theme the person uses; they replace all the theme's colours and decide the modes offered. Built-ins `high-contrast` and `sepia`; personal ones at `PUT/GET/DELETE /api/v1/me/palettes`, kept as files under `themes/palettes/{user_id}/` (no migration). Chosen with `user_preferences.prefs_json.palette`; `GET .../theme` returns `palette`. The contrast guard now also covers `muted` text on `bg` and `surface` (found while testing a palette with unreadable muted text). `theme serve|check` take a palette file. Tests: `p3_palettes_test.go`.

## Agent access step 2 and the OpenAPI file (Claude, 17 Dec 2026)

- **Edit a key's access (§11.9).** `PATCH /api/v1/auth/tokens/{id}` and an **Edit access** button on the Agent keys screen. Minting and editing now share one check (`auth.checkTokenAccess`), so an edit can never leave a key in a state minting refuses. Tests: `inv_p3_token_edit_test.go` (next-request effect over HTTP and an open MCP session, 22 refusal cases that must leave the stored key byte-identical, hidden == missing for other people's keys, sessions and revoked keys) and `internal/themekit/agent_keys_browser_test.go` (the screen in Chrome).
- **Protected test updates:** `inv_auth_routes_test.go` gets a `PATCH /api/v1/auth/tokens/{id}` row (class human); `inv_priv_sweep_test.go` classifies it as the caller's own tokens; `inv_auth_session_test.go` adds it to the cookie-write Origin/JSON list.
- **Small behaviour change in minting:** all `400` checks now run before the `403` rights checks. A request with both a bad value and a scope beyond the caller's rights now gets `400` where it got `403` before. Sessions hold every scope, so only that mixed case changes.
- **OpenAPI.** `docs/openapi.json` (98 operations) and `internal/api/openapi_test.go`. The ROADMAP reuse map said "code-first, generated from handlers"; Sam asked for a spec plus a drift test, so the file is hand-written and the test compares it against the registered routes, their auth wrappers and the real mux. ROADMAP's row is updated to match. Request and response schemas are exact for keys, archives, entry lists and the view routes (which point at `theme-api-v1.schema.json`); the rest are described loosely and get tightened in Phase 6.
- **For other work in progress:** any new route now also needs its operation in `docs/openapi.json`, or `TestOpenAPICoversEveryRoute` fails.
- **Drill fix (Sam approved, 18 Dec 2026):** `TestDrillRestore` (`internal/drills/restore_test.go`) listed entries with `?limit=500`. Since E10, a `limit` over 200 answers `400 {"error":"invalid limit"}`, so the drill failed on `41acd7c` too. It now asks for `?limit=200`; the drill has only a handful of entries, so it still sees every one.
