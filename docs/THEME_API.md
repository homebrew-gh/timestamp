# TimeStamp Theme API v1

Status: **implemented (17 Dec 2026).** This page and the JSON Schema are the normative theme contract; `SCHEMA.md` §11.2 points here, and §11.5 specifies the server routes the shell forwards to. Go tests check every route's output against the schema. Section 10 lists what changed from the first shell.

This page is the whole contract for building a TimeStamp front end. An agent, or a person, should be able to build a working theme from this page and [`theme-api-v1.schema.json`](theme-api-v1.schema.json) alone, without reading the server code or the rest of `SCHEMA.md`.

It says **what a theme can do**. It never says what a theme should look like. A timeline, a calendar, a photo wall, a family tree, a team's project history, a printed-book look, a single "on this day" card: all of these are built from the same few calls.

An **archive** is one group's shared timeline: a family, a group of friends, a club or a company. Everyone in it adds their own entries, and each entry's visibility decides who else sees it. The examples on this page use a family because the demo data is one; nothing in the API assumes it.

---

## 1. What a theme is

A theme is a folder of static files (HTML, JS, CSS, images, fonts, sounds) that shows a person's archive however it likes.

**A theme can:**
- read everything its person can see: entries, people, media, transcripts with word timings, the world on any day, and each entry's seal;
- play audio and video, and show photos;
- keep its own settings for its person (up to 64 KiB of JSON);
- ask TimeStamp to open a built-in screen to record, add, edit, share or delete, or to correct a transcript.

**A theme cannot**, by design:
- change anything by itself. Every change goes through a built-in screen that the person completes;
- see anything its person can't see;
- talk to the network, including TimeStamp's own API and any other website;
- read cookies, sign-in details or other people's settings.

Because of this, a broken or badly written theme can never lose data or leak it. The worst it can do is look wrong, and the plain reader (`/read/…`) is always one click away.

## 2. Three layers

| Layer | Who makes it | What it does |
|---|---|---|
| **Shell** | TimeStamp, built in | Signs the person in, loads their theme, answers the theme's calls, owns every screen that changes data. |
| **Theme** | Anyone, often the person's agent | Shows the archive. Display only. |
| **Plain reader** | TimeStamp, built in | Server-rendered HTML with no JavaScript. Always works. |

## 3. The frame a theme runs in

The shell loads the theme's entry file in `<iframe sandbox="allow-scripts">`, with a strict content policy. In practice this means:

| You can | You can't (and what to do instead) |
|---|---|
| Run your own scripts (classic or `<script type="module">` with `import`), styles and fonts from the theme folder | Load scripts, styles or fonts from a CDN. Put them in the theme folder. |
| Use font files in the theme folder with `@font-face`, or fonts installed on the person's device | Use `data:` URLs for fonts; the content policy (`font-src 'self'`) blocks them. Put the font file in the folder. |
| Use inline `style` attributes and `<style>` blocks | Use inline `<script>`. Put scripts in `.js` files. |
| Show images from the folder, `blob:` and `data:` URLs | Use `fetch`, `XMLHttpRequest`, `WebSocket` or `EventSource`. Use the calls in section 5. |
| Play media from `blob:` URLs | Use `localStorage`, `sessionStorage`, `indexedDB` or cookies; they throw. Use `prefs.get` / `prefs.set`. |
| Use the keyboard, pointer, `requestAnimationFrame`, canvas, CSS 3D, WebGL | Use `alert`, `confirm`, `prompt`, `window.open` or forms that submit. Draw your own dialogs; use `open_link` for links. |
|  | Navigate the page. Use `open_reader` or `action`. |
|  | Use `<form>`, even with a script that cancels submission: without `allow-forms` the `submit` event never fires. Listen for Enter on the input instead. |
|  | Call `focus()` before the person has clicked or tapped inside the theme; it is a permissions-policy violation and `theme check` fails it. Keyboard shortcuts work once the person has clicked into the theme. |

**Modules and fonts.** The frame has no origin of its own (`sandbox` without `allow-same-origin`), so the browser fetches fonts and module scripts in CORS mode. Theme files are served with `Access-Control-Allow-Origin: *` for this reason, so both load from the theme folder. Servers before 17 Dec 2026 didn't send that header; on those, use classic scripts and device font stacks.

The theme fills the whole window under the shell's thin top bar. On screens under 600 px wide the bar is one row, with its controls behind a Menu button that opens over the theme. It should work from 360 px wide (a phone) upward.

## 4. Talking to the shell

Every call is a message to `parent`, and every answer comes back as a message.

```js
// Request
parent.postMessage({ v: 1, id: "7", op: "timeline", args: { limit: 50 } }, "*");

// Success
{ v: 1, id: "7", ok: true,  result: { … } }

// Failure
{ v: 1, id: "7", ok: false, error: { code: "not_found", message: "not found" } }
```

- `id` is any string you choose; the answer carries the same `id`. Calls may overlap.
- `args` may be left out when an op takes none.
- The shell also sends **events**, which have `event` and no `id`: `{ v: 1, event: "changed", archive: "family" }`.

A complete helper, which you can copy into any theme. It is a classic script (no `export`), so it works on every server; put it at the top of your `app.js`, or in its own file loaded with `<script src>` before it. If you use modules, add `export` to what you need.

```js
const pending = new Map(); let next = 1;
function call(op, args = {}) {
  return new Promise((resolve, reject) => {
    const id = String(next++);
    pending.set(id, { resolve, reject });
    parent.postMessage({ v: 1, id, op, args }, "*");
  });
}
const listeners = {};
function on(event, fn) { (listeners[event] ||= []).push(fn); }
addEventListener("message", (e) => {
  const m = e.data;
  if (e.source !== parent || !m || m.v !== 1) return;
  if (m.event) return (listeners[m.event] || []).forEach((fn) => fn(m));
  const p = pending.get(m.id); if (!p) return;
  pending.delete(m.id);
  m.ok ? p.resolve(m.result) : p.reject(Object.assign(new Error(m.error.message), { code: m.error.code }));
});
```

**Start-up.** Call `capabilities` first, then `session`. Don't assume any op or field that `capabilities` doesn't list.

### Error codes

| `code` | Meaning | What a theme should do |
|---|---|---|
| `not_found` | The record doesn't exist **or** the person can't see it. The two are deliberately identical. | Show "not found" and move on. |
| `forbidden` | The person can't do this (for example, a reader asking to edit). | Hide or disable that control. |
| `invalid_args` | The arguments don't match the schema. | Fix the call. |
| `unknown_op` | The op doesn't exist in this server's version. | Check `capabilities` and degrade. |
| `too_large` | `prefs.set` is over 64 KiB. | Store less. |
| `unavailable` | The server can't be reached or is busy. | Show a retry option. |

## 5. Operations

Every data op takes an optional `archive` (the archive's slug). Leaving it out means the archive the person currently has open. All reads use the person's own permissions.

Exact argument and result shapes are in [`theme-api-v1.schema.json`](theme-api-v1.schema.json), under `ops.<name>.args` and `ops.<name>.result`. The shared shapes, such as `EntrySummary`, are in section 6.

| Op | Args | Returns |
|---|---|---|
| `capabilities` | none | What this server offers: API version, ops, events, limits, features, and what this person may do here. |
| `session` | none | The person (`username`, `display_name`), their archives, the current archive, and `theme`: its id, the `mode` shown now (`light` or `dark`), the `tokens` shown now, the `modes` it offers, the `palette` the person laid over it (or `null`), `view`: `theme`, or `wall` when the wall is showing (section 7), and `group_by_day`: whether the person wants feeds grouped by day (see "Group by day" below). |
| `timeline` | `archive?, scope?, from?, to?, q?, people?, owners?, types?, order?, limit?, cursor?` | `{ entries: EntrySummary[], next_cursor }` |
| `summary` | `archive?, scope?, from?, to?, q?, people?, owners?, types?` | `{ total, years: [{year, count}], people: [{id, count}], types: [{type, count}] }` for the entries `timeline` would list with the same filters. Use it for "12 of 340", a year strip or person chips without paging through everything. |
| `entry` | `archive?, id` | `Entry`: an `EntrySummary` plus the full text, media details, transcripts, seal, revisions, world pins and that day's world. |
| `day` | `archive?, date` | `{ date, world: WorldItem[], entries: EntrySummary[] }` |
| `days` | `archive?`, `timeline`'s filters and `order`, `limit?, preview?, cursor?` | `{ days: [{ date, count, world: WorldItem[], entries: EntrySummary[], photos: [{ entry_id, media_id }] }], next_cursor }`: what `timeline` would list, one card per day. `limit` is days per page (1–50, default 20), `preview` is how many of each day's entries to include (0–50, default 3). See "Group by day" below. |
| `calendar` | `archive?, year` | `{ year, days: [{ date, count }] }`, for heat maps and year walls. Days with no entries are left out. |
| `people` | `archive?` | `{ people: Person[] }`: people, places, organizations and projects. |
| `media` | `mediaId, kind, size?` | `kind` is `proxy`, `thumb`, `original`, `words` or `vtt`. `words` returns `Word[]`; the others return a `Blob`. `size` is `400` or `1080` for thumbnails. |
| `seal` | `archive?, entryId` | `Seal` |
| `prefs.get` | none | `{ value }`: this theme's own settings for this person (`{}` at first). |
| `prefs.set` | `value` | `{ ok: true }`. Any JSON up to 64 KiB. |
| `action` | `kind, entryId?, mediaId?, prefill?` | Opens a built-in screen. Resolves `{ done, entryId? }` when the person finishes (`done: true`) or cancels. |
| `open_reader` | `entryId?` | Opens the plain reader, at that entry if given. |
| `open_link` | `url` | Opens a web link in a new tab. Only links that the shell itself returned to the theme (a world item's `source_url`, an entry's `sources[].url`) are allowed; anything else is `forbidden`. |

### `timeline` in detail

- `scope`: `all` (default, everything the person can see), `mine` (entries they own) or `family` (entries shared with everyone in the archive; the value is called `family` for historical reasons, whatever kind of group the archive is).
- `from`, `to`: `YYYY-MM-DD`, inclusive, compared with each entry's `date.sort`.
- `q`: full-text search over titles, text, captions and transcripts.
- `people`: an array of up to 50 `Person` ids; an entry matches if it mentions **any** of them.
- `owners`: an array of up to 50 usernames; an entry matches if **any** of them owns it ("memories by Elena", where `people` is "memories about Elena"). An unknown username matches nothing.
- `types`: an array of `text`, `audio`, `video`, `photo`.
- `order`: `newest` (default) or `oldest`.
- `limit`: 1–200, default 200.
- `cursor`: pass the `next_cursor` from the previous page. `next_cursor` is `null` when there is nothing more. Cursors are opaque strings; don't build them.

### Group by day

A person can ask for feeds to be grouped by day (the **Days** button in the shell's top bar, off by default, saved for them). A busy day then takes one card instead of forty posts. A theme opts in with `"group_by_day": true` in `theme.json` (section 7); the button only shows while a page that opted in is in the frame, and the built-in wall always has.

- Read the setting from `session.theme.group_by_day`, and listen for the `view` event, which carries the new `group_by_day` when the person presses the button.
- With it on, page through `days` instead of `timeline`, passing the same filters. Each day has its `count`, its `world` items (weather, headlines, the Daily Wire), the first `preview` entries, and up to 8 `photos` from the whole day for a strip of thumbnails (fetch each with `media`, kind `thumb`).
- To open a whole day in place, call `timeline` with the same filters and `from` and `to` both set to the day's `date`. That list matches the card's `count`.
- A day is an entry's `date.sort`, the same day `day` and `calendar` use. Days, counts and world items only ever cover entries the person can see.
- `days` cursors and `timeline` cursors aren't interchangeable; passing one to the other is `invalid_args`.

The built-in wall (`internal/web/themes/wall/app.js`) is a complete example.

### `action` kinds

| `kind` | Needs | What the person sees |
|---|---|---|
| `record` | none | The record screen: microphone, title, date, who can see it. |
| `new` | none | The new-entry screen: text, photo or file upload. |
| `edit` | `entryId` | The edit screen for that entry. |
| `share` | `entryId` | The share screen (private, everyone in the archive, and so on). |
| `delete` | `entryId` | The delete screen with its confirmation. |
| `correct_transcript` | `entryId`, `mediaId` | The transcript editor. |

`prefill` may carry `{ date, people: [id…], title }` for `record` and `new`, so a theme can open "add a memory for this day" or "for Grandma" (or "for the launch team"). `date` is `"YYYY-MM-DD"` or a `FuzzyDate` (section 6) with `sort`, `start` and `end` all set and `start <= sort <= end`; a fuzzy one shows as its label and is saved as given, so "Summers in the 70s" stays a range. A malformed one is `invalid_args`. The person can still change everything before saving.

Check `capabilities.can` (archive-wide) and `entry.can` (per entry) before showing a button. Asking anyway is harmless: the shell answers `forbidden`.

### Events

| Event | When | What to do |
|---|---|---|
| `tokens` | The light or dark look changed: the person picked another mode, or their device switched under "Auto". Carries `mode` and `tokens`. | Re-apply your colours. |
| `view` | The person switched group by day on or off in the shell. Carries `group_by_day`. Only sent to pages that opted in (section 7). | Reload your feed as day cards or as posts. |
| `changed` | Something in the archive changed: the person finished an action, or the shell saw a change from another device or person in the sync feed (`SCHEMA.md` §12.2, live updates). Carries only `archive`. Held while the shell's action screen is open, then sent once. | Reload what's on screen, in place (keep scroll position and anything playing where you can). |

## 6. Shared shapes

Every field below is present on every object (as `null` when unknown), unless it is marked optional. **Ignore fields you don't know**, because later versions add fields. **Expect new enum values** (for example a new entry `type`) and render something generic for them.

### `FuzzyDate`

Memories often have vague dates ("summer 1969", "the early 50s"). Every date in TimeStamp is one of these.

```json
{ "sort": "1969-07-20", "start": "1969-07-20", "end": "1969-07-20", "precision": "exact", "label": null }
```

- `sort` is the day to place it on a line or grid. Always present on entries; a person's birth or death date may leave `sort`, `start`, `end` or `precision` as `null`.
- `start` and `end` are the earliest and latest it could be (`YYYY-MM-DD`).
- `precision` is `exact`, `month`, `season`, `year`, `range` or `approx`, and for people's birth and death also `before` or `after`.
- `label` is the person's own wording ("Christmas, around 1958") or `null`. When present, show it instead of a formatted date.

### `EntrySummary`

```json
{
  "id": "0195a8b2-…",
  "type": "audio",
  "title": "The night of the landing",
  "excerpt": "Grandpa Arthur remembers watching Apollo 11 at the neighbors' house.",
  "date": { "sort": "1969-07-20", "start": "1969-07-20", "end": "1969-07-20", "precision": "exact", "label": null },
  "recorded_utc": "2026-03-03T19:42:10Z",
  "visibility": "family",
  "owner": { "username": "sam", "display_name": "Sam", "person_id": "0195a8a1-…12" },
  "author": "0195a8a1-…10",
  "mine": true,
  "people": ["0195a8a1-…10", "0195a8a1-…11"],
  "tags": ["apollo-11"],
  "place": "Oak Ridge Living Room",
  "media": [
    { "id": "0195a8b3-…", "kind": "audio", "role": "primary", "duration_sec": 38.4,
      "width": null, "height": null, "has_thumb": false, "transcript": "ready" }
  ],
  "seal": "verified",
  "filed_by_agent": false,
  "shared_event_id": null
}
```

- `type`: `text`, `audio`, `video`, `photo`.
- `title` may be `null`; fall back to the date.
- `excerpt` is the start of the caption or text, at most 280 characters, or `null`.
- `visibility`: `private`, `family` (everyone in the archive, whatever kind of group it is), `after_death` or `public`.
- `media[].kind`: `audio`, `video`, `photo` or `file`. `transcript` is `none`, `pending`, `ready` or `failed`.
- `seal`: `none`, `pending` (stamped, waiting for a Bitcoin block), `verified` or `failed`.
- `filed_by_agent` is `true` only for the owner, for entries their agent filed. Everyone else sees `false`.
- `owner.person_id` is the `Person` record linked to the owner's account, when there is one you can see, else `null`. Use it to put the owner's colour or name from `people` beside the entry. A member sets it by marking a person as "this is me" (`SCHEMA.md` §11.6).
- `author` is the `Person` whose memory this is (Grandpa telling a story that Sam recorded), or `null`. The owner is who filed it; the author is whose voice or words it holds.

### `Entry`

An `EntrySummary` plus:

```json
{
  "text": "…the full body, as plain text…",
  "body_html": null,
  "hidden_from_agents": false,
  "caption": "…",
  "location": { "label": "Oak Ridge Living Room", "lat": null, "lon": null },
  "sources": [{ "url": "https://…", "citation": "NASA Apollo 11 mission page", "note": null }],
  "media": [ { "…every MediaSummary field…": "",
               "mime": "audio/flac",
               "transcript": { "status": "ready", "origin": "server", "language": "en", "text": "…" } } ],
  "seal": { "status": "verified", "btc_block": 938412, "verified_utc": "2026-03-04T01:12:00Z" },
  "revisions": [{ "version": 1, "created_utc": "2026-03-03T19:42:10Z", "by": "sam", "filed_by_agent": false }],
  "world_pins": ["0195a8c0-…42"],
  "world": [ "…WorldItem…" ],
  "can": { "edit": true, "share": true, "delete": true, "correct_transcript": true }
}
```

- `text` is always plain text. When the person wrote the entry in the writing editor, `body_html` holds the formatted version: a strict HTML subset (`p`, `h2`, `h3`, `ul`, `ol`, `li`, `blockquote`, `hr`, `br`, `strong`, `em`, `u`, `s`, `span data-size="small|large|x-large"` and `a href` to `http(s)`/`mailto` only), checked by the server, with no scripts, styles or event handlers, so a theme may set it as `innerHTML`. Otherwise it is `null`; show `text`. The grammar is `SCHEMA.md` §11.8.
- `hidden_from_agents` is `true` when the owner hid the entry from every AI agent and connected app (`SCHEMA.md` §12.5). You may mark it ("Hidden from AI"); changing it is the shell's Edit screen.
- In `Entry`, `media[].transcript` is an object rather than a status string. `origin` is `server`, `supplied` (from the person's agent) or `corrected` (by a person). Word timings come from `media {kind: "words"}`.
- `seal` is a `Seal` object rather than a status string.
- `world` is that day's world, the same as `day.world`. `world_pins` are the items someone marked as mattering to this memory.

### `Word`

```json
{ "word": "landing", "start": 12.48, "end": 12.91 }
```

Seconds from the start of the media. Use them to highlight words during playback.

### `Seal`

```json
{ "status": "verified", "btc_block": 938412, "verified_utc": "2026-03-04T01:12:00Z" }
```

A sealed entry is provably unchanged since that Bitcoin block. Show it however you like; "Sealed in block 938,412" is plenty.

### `Person`

```json
{
  "id": "0195a8a1-…10", "kind": "person", "name": "Arthur Cornwell", "short_name": "Grandpa Arthur",
  "birth": { "…FuzzyDate…": "" }, "death": null, "shared": true, "color": "#0e7490"
}
```

- `kind`: `person`, `place`, `organization` or `project`.
- `color` is the colour chosen for this person (lowercase `#rrggbb`), or `null`. Use it for their dot, ring or avatar so every theme shows them alike; pick your own only when it's `null`. It is one colour for both modes, so check it against your background.
- `shared` is `true` for archive-wide records and `false` for the person's own private ones.

### `WorldItem`

```json
{
  "id": "0195a8c0-…42", "date": "1969-07-20", "time": "20:17", "topic": "Tech",
  "headline": "Eagle has landed", "summary": "…", "ai_generated": false,
  "source": "AP", "source_url": "https://…", "edition": null
}
```

`topic` is one of `Geopolitics`, `Markets`, `Tech`, `Culture`, `Sports`, `Weather`, `Local`, and may gain more.

### `Archive`

```json
{ "slug": "family", "title": "The Cornwells", "kind": "family", "role": "contributor" }
```

`role` is the person's role there: `owner`, `contributor` or `reader`.

## 7. The theme package

```
my-theme/
  theme.json
  index.html
  app.js
  style.css
  fonts/…  images/…  sounds/…
```

`theme.json`:

```json
{
  "id": "my-theme",
  "name": "My theme",
  "version": "1.0.0",
  "api": 1,
  "entry": "index.html",
  "wall": "wall.html",
  "description": "A calm, large-print timeline.",
  "tokens": {
    "mode": "light",
    "color.bg": "#ffffff", "color.surface": "#f5f5f5", "color.text": "#1a1a1a",
    "color.muted": "#555555", "color.accent": "#1d4ed8", "color.on_accent": "#ffffff",
    "color.danger": "#b91c1c",
    "font.body": "'Atkinson Hyperlegible', system-ui, sans-serif", "font.heading": "Georgia, serif",
    "radius": 8, "space": 10,
    "dark": {
      "color.bg": "#121417", "color.surface": "#1c1f24", "color.text": "#e8e8e8",
      "color.muted": "#a0a4ab", "color.accent": "#7aa2f7", "color.on_accent": "#0b0d10",
      "color.danger": "#ff8a80"
    }
  }
}
```

- `id`: 1–40 characters of `a-z`, `0-9` and `-`.
- Allowed file types: `.html .js .css .json .png .jpg .jpeg .webp .svg .woff2 .woff .ttf .otf .mp3 .ogg .wav .opus`. Font files load with `@font-face` from the theme folder (section 3). There is no `.txt`: put licence notices for bundled assets in a comment in your CSS or JS.
- At most 2,000 files and 50 MiB.
- **`wall`** is optional. Every theme gets a wall: a plain feed of posts, newest first, that the person opens with the Wall button in the shell's top bar and that wears your tokens and their palette. Leave `wall` out and the built-in one is used; that suits most themes. To bring your own, name an `.html` file in your package; it runs in the same frame under the same rules, and shares your theme's `prefs`. A `wall` that isn't such a file fails the upload. The built-in wall is `internal/web/themes/wall/` in the source: copy it as a starting point, or as an example of a complete feed (paging as you scroll, photos, audio, search).
- **`group_by_day`** is optional: `true` says your pages (the entry page and your own `wall`, if any) honour the person's group-by-day setting (section 5, "Group by day"). Anything other than `true` or `false` fails the upload. Leave it out and the shell hides its Days button while your pages show; the built-in wall still has it.
- **Tokens** style the built-in screens (record, edit, share, delete), so they match the theme. Every token is optional. `font.body` and `font.heading` are CSS `font-family` values; give a full stack. The built-in screens can't load the theme's font files, so only fonts on the person's device apply there. Any text and background pair below a 4.5:1 contrast ratio is replaced with the plain theme's colours, so warnings stay readable.
- **Light and dark.** The top-level colours are the theme's `mode`. To offer the other mode too, add an object named after it (`dark` above, or `light` in a dark theme) with just its colours; fonts, `radius` and `space` are shared. Any colour it leaves out comes from the plain theme's set for that mode. Each person picks Auto, Light or Dark in the shell's top bar; a theme with one mode always shows that one. Use the colours from `session.theme.tokens` and the `tokens` event, rather than hard-coding them, and your theme follows the switch for free. The `plain` theme shows how.

**Palettes: colours without code.** If you only want different colours, make a palette instead of a theme. A palette is one JSON file, and it restyles whichever theme the person uses:

```json
{
  "id": "ocean",
  "name": "Ocean",
  "tokens": {
    "color.bg": "#eef6fb", "color.surface": "#dcecf5", "color.text": "#0b2533",
    "color.accent": "#0b6e99", "color.on_accent": "#ffffff",
    "dark": { "color.bg": "#0b1d26", "color.surface": "#12303f", "color.text": "#d8eef7",
              "color.accent": "#4fc3f7", "color.on_accent": "#0b1d26" }
  }
}
```

- `tokens` follows the rules above. A palette replaces **all** of the theme's colours, in both modes, so it decides which modes are offered. It may also set fonts, `radius` and `space`; otherwise the theme's are kept.
- At most 16 KiB. The `id` follows the theme id rules and can't be a built-in's (`high-contrast`, `sepia`).
- Install it with `PUT /api/v1/me/palettes/{id}` and `Content-Type: application/json`, using the same `theme`-scope key. The person picks it under Themes, in the Colours list. `GET /api/v1/me/palettes` lists the built-ins and the person's own; `DELETE` removes one.
- A theme needs nothing special to support palettes: if it takes its colours from `session.theme.tokens` and the `tokens` event, palettes just work.
- **Any theme can end up light or dark.** A palette decides the modes, so a theme designed dark-only is shown light under a light palette (Sepia, for one). If you add colours of your own beyond the tokens (a second accent, glows, shadows), give them a variant for each `mode`.

**Installing.** Zip the folder (with `theme.json` at the top of the zip) and send it with `PUT /api/v1/me/themes/{id}` and `Content-Type: application/zip`. Use a key with only the `theme` scope: it can install themes and nothing else, and it can't read the archive. The person then picks the theme in Settings.

## 8. Building one: the recipe

1. Copy the `plain` theme as a starting point (it is in the TimeStamp source at `internal/web/themes/plain/`), or start from an empty folder with the helper in section 4.
2. Call `capabilities` and `session`. Render the person's name and archives.
3. Page through `timeline` with `cursor` until `next_cursor` is `null`, or only as far as you need.
4. On a click, call `entry`. Get thumbnails with `media {kind: "thumb", size: 400}`, and audio with `media {kind: "proxy"}`. Turn each `Blob` into `URL.createObjectURL(blob)`.
5. Offer `action {kind: "record"}` where it makes sense, and reload when `changed` arrives.
6. Keep any settings with `prefs.set`.
7. Check the theme with the theme kit (section 9), then install it.

Things that commonly go wrong:
- **Assuming every entry has a title, media or an exact date.** Many don't. Use `label`, then `sort`, then "Undated".
- **Loading every entry's details up front.** Use `EntrySummary` for lists and call `entry` only when it's opened.
- **Forgetting to revoke object URLs.** Call `URL.revokeObjectURL` when an item leaves the screen.
- **Hard-coding archive slugs, people or the demo data.** Everything comes from `session` and `people`.
- **Assuming the archive is a family.** It may be friends, a club or a company. Take wording from `Archive.title` and `Archive.kind`.

## 9. The theme kit

The kit is a real TimeStamp server and the real shell, started on your own machine with made-up demo data in a temporary folder. It is part of the `timestamp` command; to build that from the TimeStamp source, run `go build -o timestamp ./cmd/timestamp` (Go 1.22 or later). Nothing is real and nothing is kept, so a theme behaves exactly as it will when installed, including errors.

- **`timestamp theme serve [--listen 127.0.0.1:18480] [--data family] <folder>`** checks the package, installs the theme for a demo person and prints the address. If the default port is busy (another kit, say), it takes the next free one and says so; a busy port you chose yourself is an error that says to pick another. Sign in as `demo` / `demo-theme-kit`. When a file in the folder changes, the theme is reinstalled; refresh the browser.
- Both commands also take a palette file (`timestamp theme check ocean.json`) instead of a folder. They then check the palette and show it over the built-in `plain` theme. To see your own theme under a palette, run `theme serve` on your theme and pick a palette (Sepia or High contrast are built in) under Themes, in the Colours list.
- **`timestamp theme check [--data a,b] [--out theme-check] [--chrome path] [--settle 3s] <folder>`** checks the package (section 7), then loads the theme in headless Chrome or Chromium against each demo archive, at desktop (1280×800) and phone (360×740) sizes, then with the device switched to dark, and last at desktop size with reduced motion asked for (`prefers-reduced-motion: reduce`), so a theme that moves by itself can be seen at rest. `--settle` is how long it waits before the screenshots. It fails on script errors, blocked network requests (the CSP), theme API misuse (`invalid_args`, `unknown_op`, `too_large`) and a theme that never calls the shell. Each problem is cut to 200 characters, so a long `data:` URL doesn't flood the report. It saves the screenshots to `--out`, because a theme can pass and still look wrong: look at them. It needs Chrome or Chromium installed; it looks in the usual places, and `--chrome` points it at another. It doesn't type or click, so test search boxes, dialogs and keyboard handling by hand with `theme serve`.

The demo archives (`--data`). Each has the slug `family` and a title naming its dataset (`Demo: large dataset`), so a screenshot shows which one it is:

| Name | What's in it |
|---|---|
| `empty` | No entries. |
| `one` | One text entry, dated today. |
| `family` | The demo family: a few people and places, about 30 entries over 70 years, photos, voice notes with word timings, an agent-filed entry and world items. |
| `large` | 1,000 text entries, for paging. |
| `odd` | Entries without a title, a very long title, emoji and other scripts, season and range dates, a year before 1000 and one in 2099, a photo kept elsewhere, and audio with no transcript. |

The shell also logs every misuse to the browser console as `[theme-api] misuse: <op> -> <code>: <message>`, so it shows up while building too.

## 10. What changed from the first shell

The first shell (Phase 3, before 17 Dec 2026) passed the server's raw route output through. No third-party themes existed, so the API stayed `api: 1`, and the built-in `plain` theme was updated at the same time.

| Area | Before | Now |
|---|---|---|
| `capabilities` | Missing | New op. |
| `timeline` paging | Fixed 16 Dec 2026 (E10). | `limit` and `cursor`, `next_cursor`. |
| `timeline` filters | `people` and `types` dropped, no `q`. | `q`, `people` (any of), `owners` (any of), `types`, `order`. |
| Counts | Only by paging through `timeline`. | `summary` op (`SCHEMA.md` §11.6). |
| Result shapes | Raw rows and files. | `EntrySummary` and `Entry`, from the view routes of `SCHEMA.md` §11.5. Summaries carry `media`, `people` and `excerpt`. |
| `archive` argument | Only `timeline`. | Every data op. |
| `calendar`, `people` | Not ops. | New ops. |
| `media {kind: "words"}` | A `Blob`. | Parsed `Word[]`. |
| `entry.can`, `capabilities.can` | Missing | New. |
| `action` `prefill` | Missing | New. |
| `open_link` | Missing | New, limited to links the shell returned. |
| Errors | A plain string. | `{code, message}`. |
| `changed` event | Without `archive`. | Carries `archive`, and also comes for changes made elsewhere (the shell follows the sync feed). |
| Theme kit | Missing | `timestamp theme serve` and `timestamp theme check`. |
| Palettes | Colours came only with a whole theme. | Colour-only palettes laid over any theme; two built-ins. |
| Light and dark | One look per theme. | A theme may carry both; each person picks Auto, Light or Dark; `tokens` event. |
| Wall | Missing | A built-in feed every theme can switch to, in its style; a theme may bring its own (`wall`); `session.theme.view`. |
| Group by day | Missing | A per-person Days switch; the `days` op, `session.theme.group_by_day` and the `view` event for themes that opt in (`SCHEMA.md` §11.11). |
| People and owners | Themes hashed ids into colours; no link from an entry's owner to a person. | `Person.color`, `EntrySummary.owner.person_id` and `author` (`SCHEMA.md` §11.6). |

`changed` for changes made outside this browser tab: the shell follows the sync feed (`GET .../changes?start=now`, then every 20 seconds while visible; `SCHEMA.md` §12.2, live updates).
