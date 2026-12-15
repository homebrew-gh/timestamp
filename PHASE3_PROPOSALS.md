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
