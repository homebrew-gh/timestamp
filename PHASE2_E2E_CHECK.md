# Phase 2 "Done when" check, run through the API

Started 2026-12-15 against `4fc14a6`, on a fresh data dir (not the repo), with a 5-second test tone standing in for a phone memo. Server: `timestamp serve --ots --ots-calendars a.pool.opentimestamps.org,b.pool.opentimestamps.org,a.pool.eternitywall.com`.

| Step | Result |
|---|---|
| Upload (tus) and attach to a new `audio` entry | Works. Original stored, SHA-256 recorded, type detected as `audio/mp4`. |
| Playback proxy | Works. `proxy.opus` made by ffmpeg, served `200`; duration probed (5 s). |
| Transcript, word timings, captions | Not run yet: needs a transcription service (`TRANSCRIBE_URL`). No job is queued without one. |
| Today's world context (weather, Citadel Wire) attaches | **Fails.** Open-Meteo adapter configured; `GET /world/{today}` stays empty. |
| Sealing starts on save | Works once calendars are given: `entry.json.ots` written, status `pending`. |
| Reference client reads our proof | Works. `ots info` parses it; the file hash matches `entry.json`; `ots verify` reports "Pending confirmation in Bitcoin blockchain". |
| *Sealed* the next day, `ots verify` passes | To check on 2026-12-16. |

## Findings

- **E1 (must): world context never captures or attaches.** `world_capture` and `world_promote` job handlers are registered, but nothing ever queues them: no nightly schedule, no promote-on-entry, and the startup sweep doesn't cover them. The roadmap's "today's Citadel Wire + weather attaches automatically" can't happen on a running server. The Phase 2 tests call the handlers directly, so they didn't catch it.
- **E2 (must): `--ots` without `--ots-calendars` silently does nothing.** The stamp job finishes as `done`, the entry stays `none`, and nothing is logged. Either default to the public calendars or refuse to start with `--ots` and no calendars.
- **E3 (should): a proof is stamped at one calendar only.** `ots.Stamp` stops at the first calendar that answers. If that calendar goes away before Bitcoin confirms, the proof can never be upgraded. The reference client stamps at several and merges them.
- **E4 (should, to confirm tomorrow): the upgrade may give up too early.** `ots_upgrade` has 10 attempts with backoff capped at 1 hour, roughly 3 hours in total, then the job fails and the startup sweep skips failed jobs. Bitcoin anchoring often takes longer than that.
- **E5 (should): the weather item's summary is the raw Open-Meteo JSON, cut at 512 bytes.** It should be a readable line (high, low, precipitation).
- **Needs from Sam:** the Citadel Wire feed URL, and a transcription service.

## Target tests (SCHEMA §10.9)

All fail on `4fc14a6` for the reason they were written for; everything else passes (242 tests, race run clean).

| Finding | Test |
|---|---|
| E1 | `TestInvP2WorldSchedulerQueuesYesterdayOnce`, `TestInvP2WorldCaptureAttachesToEntryDays` (`internal/api/inv_p2_worldseal_test.go`) |
| E2 | `TestInvP2OTSNoCalendarsNeverSilentlyDone` |
| E3 | `TestInvP2OTSStampsAtEveryCalendar`, plus `TestInvP2OTSReferenceClientReadsProof` (runs when `TIMESTAMP_OTS_CLI` names the reference `ots` client; passes today) |
| E4 | `TestInvP2OTSUpgradeWaitsForBitcoin` (confirmed: today the upgrade fails after 10 attempts) |
| E5 | `TestOpenMeteoSummaryIsReadableForCapturedDate` (`internal/world/world_openmeteo_test.go`) |
