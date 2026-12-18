# Phase 4 proposals: local-day dates, missed world days, the approval list

Status: **P4-1 built (Sam asked for it, 18 Dec 2026). P4-2 approved by Sam (18 Dec: "the server should hopefully never be offline for more than 14 days") and built. P4-3: Sam chose (a), "that workflow for the agents is fine" (18 Dec).** Nothing here is spec until it is folded into `SCHEMA.md` with target tests.

## What is actually dated in UTC today (checked 18 Dec 2026)

- **Entry dates are already local.** Since `9b80b46` (15 Dec) the shell fills the date box with the browser's local day. On the test server, an entry recorded at 00:56 UTC on 16 Dec (7:56 PM in New York) has `date_sort` 2026-12-15. Every client that sends its own date is fine.
- **The time zone written into each entry is wrong.** The shell sends no zone, so the server stamps `recorded_timezone` and `date_about.timezone` as `"UTC"` (`handlers_entries.go`, `createEntryOnDiskAndDB`). SCHEMA §2 says dates are calendar dates in `date_about.timezone`, so those entries claim a UTC day that is really a New York day. Stamped entries stay as they are (rule: `entry.json` is never rewritten).
- **The day's weather and news are UTC days.** The scheduler captures "yesterday" by the UTC calendar (§10.9). Open-Meteo is asked for `timezone=UTC`, so the high, low and rain cover midnight to midnight UTC (7 PM to 7 PM in New York). A headline published at 9 PM New York time on 17 Dec is 02:00 UTC on 18 Dec, so it lands on the 18th, not on the evening of the 17th it belongs to.
- **An agent is told to use UTC.** The MCP tool `get_world_context` describes its `date` as "UTC date YYYY-MM-DD".
- **An agent must always send a date.** `POST .../entries` without `date_about.date_sort` is `400`. An agent filing "now" has to work out the person's day itself, and most will use UTC.

## P4-1: One local day for entries and their world context (building)

**The server's time zone.** One home zone per server, for a family that lives in one place: `serve --timezone <IANA zone>` (or `TIMESTAMP_TIMEZONE`). With neither set, `serve` uses the machine's own zone (`TZ`, else `/etc/localtime`), and UTC if that can't be read. Sam's laptop resolves to America/New_York with no setting; the Start9 package will need the setting, because containers usually run in UTC. Code that builds `config.Config` directly (tests) gets UTC unless it sets one, so every existing test keeps its meaning.

A zone per archive was considered and dropped: it would change the `world_capture:<D>` job key that a permanent invariant test pins (`inv_p2_worldseal_test.go`), touch `archive.json`, and add a settings route, for families split across zones, which TimeStamp doesn't serve yet. Entries still carry their own zone, so someone travelling is dated correctly.

**Entries.**
- The shell sends `recorded_timezone` and `date_about.timezone` as the browser's zone (`Intl.DateTimeFormat().resolvedOptions().timeZone`).
- When a client sends no zone, the server uses the server's zone instead of `"UTC"`.
- When a client sends no `date_about.date_sort` on create (or on draft Done of a new entry), the server dates the entry **today in its `date_about.timezone`**, `precision` `exact`. A date that is sent is never changed.

**World days are days in the server's zone.**
- The scheduler queues `D` = yesterday in the server's zone. The job key and payload are unchanged (`world_capture:<D>`, `{"utc_date": "<D>"}`), so days captured before the change are not taken twice.
- Feeds keep items whose own time, converted to the server's zone, falls on `D`. `item_time` stays a UTC timestamp.
- Open-Meteo is asked with `timezone=<server zone>` (a custom URL that sets its own `timezone` keeps it), so the high, low and rain cover the local day.
- The world day file and `world_items` keep the field name `utc_date` (renaming a disk field isn't worth a format change); its meaning becomes "the day, in the server's zone", and a file taken in a zone other than UTC also records `"timezone"`. A file without it is a UTC day.
- Promote-on-entry is unchanged: it already matches an entry's local `date_start..date_end` to `D`.
- MCP: `get_world_context` describes `date` as a local calendar day.
- Days already captured stay as they were.

**Target tests.** No zone sent: the entry gets the server's zone. No date sent: a seam clock at 23:30 New York time on 17 Dec (04:30 UTC on the 18th) dates it 2026-12-17; a sent date is kept; the same through draft Done. Scheduler at 03:00 UTC on 18 Dec with the server in New York queues 16 Dec (it is still the 17th there), and 17 Dec once New York's 18th begins. A feed item at 02:00 UTC on the 18th lands on New York's 17th and not on the 18th. The Open-Meteo request carries the server's zone, and a custom URL's own zone wins. With no zone configured, every existing test passes unchanged.

## P4-2: Fill in days missed while the server was off (approved, built)

Today capture never goes back (§10.9). If the server is off all of 17 Dec, 16 Dec's weather and news are never taken.

As built: each scheduler pass looks back over the **last 14 finished days** in the server's zone (yesterday and the 13 before it) and queues any day `D` that has no `world_capture:<D>` job in any status. Simpler than the first draft, which also checked for files on disk and each archive's creation date: capture merges by item id, so re-taking a day only adds items, and a day before an archive existed just sits in staging until it expires (or attaches to a back-dated entry).
- 14 days, because Citadel Wire's feed carries about two weeks and staging keeps 14 days.
- Weather for a past day comes from the same Open-Meteo forecast endpoint, which serves recent past days through `start_date`/`end_date` (checked 18 Dec: 4 Dec in New York's zone came back with its high, low and rain). No new host.
- Feed items come from what the feed still lists, so a day older than the feed's window gets weather only.
- After a `reindex` (which clears finished jobs), the next pass re-takes the window; that only merges items in.

## P4-3: The approval list and agents filing directly (Sam chose (a))

**What exists.** Drafts with `drafted_by` and a one-line `note`, `create_draft` over MCP (`draft` scope), `GET .../drafts?drafted_by=agent`, and Done to approve. **What's missing:** no screen shows the list, and Done only approves new or revised **entries**; an agent's proposed entity, shared event or link can only be discarded.

**The overlap.** SCHEMA §2 and ROADMAP Phase 4 say "agents only draft; every change waits in the approval list", and the Phase 4 done-when says the agent test writes "nothing unapproved". Sam decided on 15 Dec (§11.3) that a `capture` key files new entries directly, tagged agent-filed, only where explicitly granted, and can't edit, share or delete. §9 invariant 2 was already restated to allow that, but ROADMAP and §2 still read as if every agent change waits.

Options:
- **(a) Both, as two separate permissions (recommended).** `capture` keeps filing new memories directly; everything else an agent proposes (revisions, people, events, links, and new entries from a `draft`-only key) waits in the approval list. Update the wording in §2 and ROADMAP, and run the Phase 4 agent test with a `draft`-only key so "nothing unapproved" still means something.
- **(b) Same, and also list capture filings for review.** The approval list gets a second section, "Filed by your agents", that the person can mark seen. Filing stays immediate; nothing is undone.
- **(c) Retire direct filing.** Every agent write waits for approval, including voice memos. Simplest rule, one tap per memo.

Whichever is chosen, the build is: the approval list screen in the shell (who drafted it, the reason, a preview, Approve and Discard, a count on the button), Done approving entity, shared event and link drafts, and the same in the plain reader so a broken theme can't hide pending proposals.

## P4-4: Gaps in the sync feed as written (for Sam, 18 Dec 2026)

Status: **approved by Sam (18 Dec 2026: "that all sounds reasonable") on the recommended options; folded into SCHEMA §12.2.**

§8 Sync describes the feed, and most of its storage already exists (`entries.change_seq`, `entry_removals`, `server_meta.sync_epoch`). Reading it against the code and the privacy rule ("never reveal entries, or that changes happened, that the caller can't see") turned up these gaps.

1. **The cursor gives away other people's activity.** A cursor is `<sync_epoch>.<change_seq>`, and `change_seq` is one counter for the whole server. The gap between two numbers a person sees counts the changes made in between that they can't see (a spouse's private entries, another archive), and an empty page that returned the current counter would tell a polling agent that something happened. **Recommended:** the cursor becomes opaque: the same values (epoch, position, plus items 3 and 4 below) sealed with AES-256-GCM under a key derived from `sync_epoch` (never shown to clients). Items carry their order within the page (`pos`), not the server-wide number. A cursor that is not well formed is `400 {"error":"invalid cursor"}`; one that is well formed but doesn't open under the current epoch (the index was rebuilt) or was made for another archive, person or key access is `410 {"error":"resync"}`, so the client lists everything again.
2. **Time-locked entries never arrive.** An entry with `unlock_at_utc` in the future is hidden from everyone but its owner. When the time passes nothing writes, so it gets no new change number and the feed never delivers it to people who synced earlier. **Recommended:** each scheduler pass gives a new change number to every undeleted entry whose `unlock_at_utc` fell in (last pass, now], remembered as `server_meta.unlocks_announced_utc`.
3. **Removals for entries the person never could see.** (a) Narrowing or deleting an entry while it is still time-locked writes a removal that other members would receive, revealing that it existed. (b) Adding a future `unlock_at_utc` to a visible family entry hides it from others but writes no removal, so their synced copies keep it. (c) A full listing that pages through old numbers would also hand over every old removal, including entries deleted before the person joined. **Recommended:** a removal goes to others only if the entry was visible to them at that moment (family or public, and not time-locked), stored as a new column `entry_removals.was_locked` (migration 0011); "narrowed" means the entry stops being visible to others, whether by visibility or by a new time lock; and a full listing remembers where it started and leaves out removals from before then.
4. **An agent key whose access is edited (§11.9) drifts out of step.** Widening a key's visibilities doesn't resend older entries, and narrowing it sends no removals. **Recommended:** the cursor records the archive, the person, and the key's archives and visibilities; if any differ on the next call, the answer is `410` and the client lists again. No new column is needed.
5. **Writes that don't take a change number today**, though §4 says they should: sealing, a transcript or proxy becoming ready, pins, and the fail-closed safeguard. Not a spec change; fixed as part of building the feed.
6. **A database restored from the nightly copy** keeps the old epoch while numbers are handed out again, so a client could skip changes. Not built here: noted for the backup work (restoring the database file should rotate `sync_epoch`).

What a client receives is also left open by §8. **Recommended:** `changed` items are the view route's `EntrySummary` (§11.5) plus `ref`, `pos` and `deleted`; a soft-deleted entry is only `{ref, id, pos, deleted: true}` (for its owner too, since lists hide soft-deleted entries from everyone), sent to the owner and to others who could see it when it was deleted, and never inside a full listing. `removed` items are `{ref, id, pos}`.
