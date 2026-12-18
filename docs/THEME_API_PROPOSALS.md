# Theme API v1: problems found building a theme from the docs alone

Date: 17 Dec 2026. Written while building `themes/nightglass` (a neon-noir cover-flow theme) as a new user's agent would: only `docs/THEME_API.md`, `docs/theme-api-v1.schema.json`, the `capabilities` call and `timestamp theme serve` / `theme check`. Server source and `SCHEMA.md` were not read. Each finding says what happened, why it matters and a proposed fix.

**Status (17 Dec, later):** the guide and schema now cover findings 1–9 and 11 as they behave today, plus the positioning notes: classic-script helper, the §3 rows on modules, fonts, forms and focus, how to get the kit and `plain`, fonts as CSS stacks, `light`/`dark` in the schema's `Tokens`, palettes making any theme light or dark, the licence-notice tip, and archive-neutral wording. The server-side fixes (a CORS header for theme files so modules and fonts work, the phone top bar, the HiDPI check and the kit polish in 15–20) are in a separate thread. Findings 10, 12, 13 and 14 are still open.

Where I had to step outside the allowed sources:
- **Built the `timestamp` binary from the repo** (`go build ./cmd/timestamp`), because the guide never says where the kit comes from (finding 6).
- **Read the built-in `plain` theme's files** in `internal/web/themes/plain/`, because §8 says "copy the plain theme" without saying where it is (finding 7). I didn't read any server Go code.

## Blockers: things the guide tells you to do that fail

### 1. The §4 helper can't be loaded as written (ES modules are blocked)
The helper uses `export`, so it has to be loaded with `<script type="module">`. The theme frame is `sandbox="allow-scripts"` without `allow-same-origin`, so its origin is `null`, and module scripts are fetched in CORS mode. The theme file server sends no `Access-Control-Allow-Origin`, so the script is blocked and the theme never starts. `theme check` reports it only as "the theme never called the shell", alongside a CORS line in the browser log.
- **Fix (pick one):** serve theme files with `Access-Control-Allow-Origin: *` (they're static and keyed by an unguessable path), which makes modules work; or rewrite the §4 helper as a classic script and add "ES modules aren't supported" to the §3 table. The first is friendlier, because agents reach for modules by default.
- **Workaround used:** the helper without `export`, inlined into one classic `app.js` file.

### 2. Bundled fonts can't load at all
§3 says "Load scripts, styles or fonts from a CDN [you can't]. Put them in the theme folder", and §7 allows `.woff2 .woff .ttf .otf`. But `@font-face` fetches are always CORS-mode, so a font at `url(fonts/x.otf)` is blocked for the same reason as finding 1. A `data:` font is also blocked, because the CSP is `font-src 'self'`. In practice a theme can use only fonts already installed on the device, and the four font file types in §7 do nothing.
- **Fix:** the same CORS header as finding 1 fixes this too. Otherwise, add `data:` to `font-src` and say so in §3.
- **Workaround used:** system font stacks.

### 3. `<form>` with a JS submit handler silently does nothing
§3 says "forms that submit" are not allowed. An agent reads that as "don't let forms navigate" and writes `<form onsubmit=preventDefault>` for a search box. Without `allow-forms`, Chrome never fires the `submit` event, so pressing Enter in the search box does nothing. The only trace is a console line. `theme check` can't catch it because it doesn't type.
- **Fix:** change the §3 row to "Use `<form>` at all (pressing Enter won't fire `submit`). Listen for Enter on the input instead."

### 4. Calling `focus()` on start-up fails `theme check`
A theme that focuses its own stage on load, so the arrow keys work at once, gets `Permissions policy violation: focus-without-user-activation`, and `theme check` fails every archive. That's reasonable, but it isn't in the §3 table, and it means **keyboard navigation can't work until the person clicks inside the theme.** For a keyboard-driven theme like a cover flow, that's a real limitation.
- **Fix:** add it to §3. Better still, the shell could move focus into the frame after load (it has user activation from the sign-in or navigation) and forward key presses while its own top bar isn't focused.

## Gaps: things a new agent can't find out from the docs

5. **How fonts in tokens reach the built-in screens.** §7 shows `"font.heading": "Fraunces"`, but nothing says whether the built-in screens can load a font file from the theme. The `plain` theme uses CSS font stacks instead. Say that `font.*` is a CSS `font-family` value, that only device fonts work, and use a stack in the example.
6. **Where `timestamp` comes from.** §9 assumes the binary is installed. Nothing says how to install it, or that `theme check` needs Chrome (found automatically, `--chrome` otherwise). A user's agent outside this repo has no way to get it.
7. **Where the `plain` theme is.** §8 step 1 says to copy it, but there's no path, download or `timestamp theme init`. Suggest a `timestamp theme new <folder>` command that writes a copy of `plain`.
8. **The schema's `Tokens` has no `light`/`dark` sub-objects.** §7 relies on them, but `$defs.Tokens` lists only flat keys. It validates only because `additionalProperties` isn't false. Add them to the schema.
9. **A palette can make a dark-only theme light, and the theme can't opt out.** "A palette replaces all of the theme's colours, in both modes, so it decides which modes are offered." That's useful, but a theme author learns it only by testing. A deliberately dark design (like this one) suddenly gets a light background, and any colour the theme adds itself, such as a second neon or shadows, needs a light variant. §7 should say plainly: "Any theme can be shown light or dark once a palette is applied. Style your own extra colours from `mode`."
10. **You can't test your theme under a palette in the kit.** `theme serve palette.json` shows the palette over `plain`, not over your theme. Workaround: pick the built-in Sepia or High contrast palette in the kit's Themes screen. Suggest `theme serve --palette x.json <folder>`, and a `palette` pass in `theme check`.
11. **No licence file allowed.** OFL fonts (and most open assets) must ship with their licence, but `.txt` and `.md` aren't allowed file types. Allow `.txt`/`.md`, or say to put the notice in a CSS comment.
12. **The §7 tokens rule says "Any text and background pair below 4.5:1 is replaced"**, but not which pairs are checked (does `muted` on `surface` count?) or whether anything tells the author it happened. `theme check` could print "token X replaced: contrast 3.2:1".
13. **Starting at the newest entry is costly.** `timeline` with `order: newest` gives the newest first, but a left-to-right flow (oldest left) that opens on "now" has to page through everything first (5 calls for `large`, more for a real archive). An `around: <entryId or date>` argument, or a `total` count, would let a theme open in the middle.
14. **Media `size` on non-thumbnails.** The schema says `size` is "Thumbnails only", but `plain` passes `size: 400` with `kind: "original"` and it works. Say whether it's ignored or an error.

## Kit and shell problems

15. **On a phone the shell's top bar takes almost a third of the screen.** At 360×740 its buttons wrap onto 5 rows (about 230 px) and leave the theme about 500 px. It should collapse into a menu below about 600 px.
16. **Possible HiDPI bug (not confirmed).** With Playwright at `deviceScaleFactor: 2`, the theme frame was 1280 px wide in the shell, but inside it `innerWidth` was 640, and it drew into the top-left quarter. It could be a headless Chromium quirk with out-of-process iframes. Please check it on a real Retina or phone screen before anything else, because if it's real, every theme is broken on HiDPI. `theme check` only uses scale 1, so it can't see this.
17. **`theme check` floods the output with whole `data:` URLs.** One blocked 360 KB font prints the entire base64 string in every archive's report. Cut messages to about 200 characters.
18. **The `--data family` shell shows "The Demo Family" for every dataset** (`odd`, `large`, `empty`), so screenshots don't show which dataset you're looking at.
19. **The mode menu showed "Light" for a dark-only theme** after a palette that offers light was set and then removed. The theme correctly drew dark, so the menu and the screen disagreed.
20. **Every sign-in logs a 401 for `/api/v1/me/profile` and a 404**, both from the shell. That's noise in the console a theme author is told to watch.

## Positioning (Sam's note, 17 Dec)

Sam wants TimeStamp presented as a shared timeline for any group (friends, companies, clubs), not just families. The theme guide frames it as family-only in these places:
- §1: "a family tree" and "a single 'today in your family' card" as example themes.
- §5 `timeline` `scope`: `family` is the name of the shared scope ("family-visible entries"). It's a wire value, so renaming means a v2 or an alias, but the docs could describe it as "shared with the archive".
- §5 `action` `prefill` example: "for Grandma".
- §6 `EntrySummary` and `Person` examples: Grandpa Arthur, "The Cornwells", `visibility: family`, `Archive.kind: "family"`. The visibility list includes `family` without saying what other archive kinds exist.
- §7 description example: "A calm, large-print timeline for Grandma."
- §8: "Hard-coding archive slugs, people or the demo family."
- §9: the main demo dataset is named `family`, described as "the demo family".
- The `share` action row says "(private to family, and so on)".

Suggested: say early on that an archive is any group's shared timeline (a family, a group of friends, a team), use mixed examples, and describe `family` visibility as "everyone in this archive".

## Workarounds that a future version could remove

- One classic `app.js` with the §4 helper inlined (finding 1).
- System font stacks only (findings 2 and 5).
- No `<form>`, Enter handled on the input (finding 3).
- Focus taken only on user activation (finding 4).

## Server and shell follow-up (17 Dec 2026)

Each fix has a failing test first: `internal/api/p3_theme_cors_test.go` and `internal/themekit/shell_browser_test.go` (the browser tests skip without Chrome; set `TIMESTAMP_TEST_CHROME`).

- **Findings 1 and 2, fixed.** Every `/themes/` response, a `404` included, now carries `Access-Control-Allow-Origin: *` (never with credentials; nothing outside `/themes/` gets it). Module scripts and bundled fonts load in the frame. `SCHEMA.md` §11.2 and `THEME_API.md` §3, §4 and §7 say so. `data:` fonts stay blocked by `font-src 'self'`; the folder is the place for fonts.
- **Finding 15, fixed.** Under 600 px the top bar is one row (about 60 px), with its controls behind a Menu button that opens over the theme. Choosing something, Escape, or a tap outside closes it.
- **Finding 16, not a TimeStamp bug.** Reproduced with Playwright at `deviceScaleFactor: 2`, then reproduced the same halving with a plain page holding a sandboxed iframe, served by `python3 -m http.server` with no TimeStamp code at all (1000 px iframe, `innerWidth` 500). With site isolation off (the frame in the page's process), the theme frame reports the right 1280 px at ratio 2. So it is headless Chromium's device-metrics emulation not reaching out-of-process frames. `theme check` already keeps the frame in-process. Still worth one look on a real phone or Retina screen, which no test here can do.
- **Finding 17, fixed.** `theme check` cuts each problem to 200 characters and says how many were cut.
- **Finding 18, fixed.** The kit's archive is titled after its dataset (`Demo: large dataset`); the slug stays `family`.
- **Finding 19, fixed.** The mode menu shows the person's setting when the theme offers it (or Auto), and otherwise the mode actually shown. Modes the theme doesn't offer are disabled. The saved setting is kept, so it applies again under a theme or palette that offers it.
- **Finding 20, half fixed.** The `404` was `/favicon.ico`; the shell now declares an empty icon. The `401` is the shell asking `/api/v1/me/profile` whether anyone is signed in when the page opens. Removing it needs an auth change, so it is a proposal: add `GET /api/v1/auth/session`, answering `200 {"signed_in": false}` or `200 {"signed_in": true}` (no user detail), and have the shell ask that first. `theme check` already ignores this `401`.
- **Wall view (Sam, 17 Dec), done.** A built-in feed every theme can switch to with the shell's Wall button, in the theme's own tokens and palette; a theme may bring its own (`"wall"` in `theme.json`). Spec in `SCHEMA.md` §11.2 "The wall"; tests in `p3_wall_test.go` and `shell_browser_test.go`.
- **Finding 23, fixed.** `prefill.date` takes a `FuzzyDate` too; the new-entry screen shows its label and saves the range as given. A malformed one is `invalid_args`.
- **Finding 25, fixed.** `theme check` takes a last screenshot at desktop size with `prefers-reduced-motion: reduce`, and has `--settle`.
- **Finding 26, fixed.** A busy `--listen` port is an error that says to pick another; the default port moves on to the next free one and says so.

## Second theme: `themes/chamber` (17 Dec 2026)

Built the same way as Nightglass, from the guide, the schema and the kit, as a version of the original chamber prototype in the repo's root `index.html`: a white archive room with a slowly turning ring of memory panels, a year strip, an "orbit" dial of the current year, and an inspector with word-synced transcripts. It passes `theme check` on all five datasets. It uses the guide's older workarounds (one classic script, device font stacks) so it runs on servers with or without the CORS fix. Nothing in it is a blocker; these are the new gaps it found.

**Status (18 Dec):** 21 (colour only), 22 and 24 are in the server: `SCHEMA.md` §11.6, tests in `internal/api/p3_people_summary_test.go`. `Person.color`, `PATCH .../entities/{id}` for the colour, `EntrySummary.owner.person_id` and `author` reach themes now. The `summary` op and the `owners` argument of `timeline` need the shell to forward them, so they're with the shell work, together with 23, 25 and 26. Still open: a person's photo (the other half of 21), which needs a rule for which photo a viewer may see, A way to link a person record to an account ("this is me") is now in too: `POST`/`DELETE .../entities/{id}/claim`, rules in `SCHEMA.md` §11.6, tests in `internal/api/p3_claim_test.go`. It needs a button in the shell or a theme action before people can use it without the API.

21. **People have no colour or picture.** `Person` has no `color` and no avatar media, so every theme invents its own colour by hashing the id, and Grandpa is teal in one theme and purple in another. Proposal: an optional `color` (hex) and `avatar_media_id` on `Person`, set once in the shell's people screen.
22. **An entry's owner can't be matched to a `Person`.** `EntrySummary.owner` is `{username, display_name}`, and nothing links a username to a `Person` id, so a theme can't put the owner's face or colour next to the people mentioned, or filter "memories by Elena" as opposed to "memories about Elena". Proposal: `owner.person_id` (nullable), and an `owners` filter on `timeline`.
23. **`prefill.date` can't carry a fuzzy date.** The `+ memory for this day` button only makes sense for exact dates: for "Summers in the 70s" the only thing a theme can pass is `date.sort`, which the new-entry screen would show as a made-up exact day. Chamber hides the button for non-exact dates. Proposal: let `prefill.date` take a `FuzzyDate` as well as `YYYY-MM-DD`.
24. **No count per person or per year.** The person chips show the people who appear most, and the year strip shows the years that exist, but both need every page of `timeline` first. `calendar` gives counts per day for one year only. Proposal: a `summary` op returning `{ total, years: [{year, count}], people: [{id, count}] }` for the current filters. It also answers finding 13's "where am I out of how many".
25. **`theme check` screenshots catch a moving theme mid-motion.** Chamber turns by itself, so the screenshots sometimes land between two panels. Proposal: `theme check` emulates `prefers-reduced-motion: reduce` for one extra pass (themes should honour it anyway, and Chamber does), or takes a `--settle 3s` option.
26. **`theme serve` on a busy port just fails.** With the default port taken by another kit, it exits with `bind: address already in use`. Proposal: say "use --listen 127.0.0.1:<port>" in the error, or pick the next free port and print it.
