// Chronicle: an asymmetric Sunday broadsheet newspaper theme for TimeStamp.
// Built only from docs/THEME_API.md and theme-api-v1.schema.json.
(function () {
"use strict";

// ---------- Theme API v1 helper (docs/THEME_API.md §4) ----------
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

// ---------- helpers ----------
const $ = (id) => document.getElementById(id);
function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined && text !== null) n.textContent = String(text);
  return n;
}
function btn(text, cls, onClick) {
  const b = el("button", cls, text);
  b.type = "button";
  b.addEventListener("click", onClick);
  return b;
}
function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
const MONTHS_SHORT = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const WEEKDAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const TYPE_WORD = { text: "Dispatch", audio: "Voice", photo: "Photo", video: "Film" };
const VIS_WORD = { private: "Private", family: "Shared with archive", after_death: "After death", public: "Public" };

function parts(day) {
  if (!day) return null;
  const m = /^(-?\d{1,4})-(\d{2})-(\d{2})$/.exec(day);
  if (!m) return null;
  return { y: parseInt(m[1], 10), m: parseInt(m[2], 10) - 1, d: parseInt(m[3], 10) };
}
function season(m) { return m <= 1 || m === 11 ? "Winter" : m <= 4 ? "Spring" : m <= 7 ? "Summer" : "Autumn"; }
function dateText(fd) {
  if (!fd) return "Undated";
  if (fd.label) return fd.label;
  const s = parts(fd.sort || fd.start);
  if (!s) return "Undated";
  switch (fd.precision) {
    case "exact": return `${MONTHS[s.m]} ${s.d}, ${s.y}`;
    case "month": return `${MONTHS[s.m]} ${s.y}`;
    case "season": return `${season(s.m)} ${s.y}`;
    case "year": return String(s.y);
    case "range": {
      const a = parts(fd.start), b = parts(fd.end);
      return a && b && a.y !== b.y ? `${a.y}–${b.y}` : String(s.y);
    }
    case "approx": return `c. ${s.y}`;
    default: return fd.sort || "Undated";
  }
}
function editionDateLabel(dayStr) {
  const s = parts(dayStr);
  if (!s) return dayStr || "Undated";
  const d = new Date(Date.UTC(s.y, s.m, s.d));
  const wk = s.y >= 100 && !isNaN(d.getTime()) ? WEEKDAYS[d.getUTCDay()] + ", " : "";
  return `${wk}${MONTHS[s.m]} ${s.d}, ${s.y}`;
}
function shortDayLabel(dayStr) {
  const s = parts(dayStr);
  if (!s) return dayStr || "Undated";
  return `${MONTHS_SHORT[s.m]} ${s.d}, ${s.y}`;
}
function dayYearStr(year) {
  return year < 0 ? "-" + String(Math.abs(year)).padStart(4, "0") : String(year).padStart(4, "0");
}
function primaryPhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo") || null;
}

// ---------- state ----------
let caps = { can: {}, ops: [], features: {}, limits: {} };
let opSet = new Set();
let session = null;
let archTitle = "Archive";
let peopleById = new Map();
let filters = { q: "", type: "", person: "", year: null };
let prefs = { order: "newest" };
let summaryAll = null;
let loadedDays = [];
let storyList = [];
let nextCursor = null;
let openEntryId = null;
let feedToken = 0;
let articleToken = 0;
let feedURLs = [];
let articleURLs = [];
let feedError = null;
let loadingMore = false;
let openDrawer = null; // "years" | "people" | null
let bandCursor = 0;    // tracks alternating Band A / Band B on pagination
let frontUsedIds = new Set();

function revokeURLs(list) { while (list.length) URL.revokeObjectURL(list.pop()); }
function trackURL(blob, list) { const u = URL.createObjectURL(blob); list.push(u); return u; }
function personOf(id) { return peopleById.get(id) || null; }
function personName(id) { const p = personOf(id); return p ? (p.short_name || p.name) : null; }

// ---------- tokens ----------
const TOKEN_VARS = {
  "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text", "color.muted": "--muted",
  "color.accent": "--accent", "color.on_accent": "--on-accent", "color.danger": "--danger",
};
function applyTokens(mode, tokens) {
  const root = document.documentElement.style;
  for (const [k, v] of Object.entries(TOKEN_VARS)) {
    if (typeof tokens[k] === "string" && tokens[k]) root.setProperty(v, tokens[k]);
  }
  if (typeof tokens["font.body"] === "string") root.setProperty("--font-body", tokens["font.body"]);
  if (typeof tokens["font.heading"] === "string") root.setProperty("--font-heading", tokens["font.heading"]);
  const m = mode === "dark" ? "dark" : "light";
  root.setProperty("color-scheme", m);
  document.documentElement.dataset.mode = m;
}
on("tokens", (m) => applyTokens(m.mode, m.tokens || {}));

// ---------- prefs ----------
let prefsTimer = 0;
function savePrefs() {
  if (!opSet.has("prefs.set")) return;
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => call("prefs.set", { value: prefs }).catch(() => {}), 600);
}

// ---------- filters ----------
function baseFilterArgs(includeYear) {
  const args = {};
  if (filters.q) args.q = filters.q;
  if (filters.type) args.types = [filters.type];
  if (filters.person) args.people = [filters.person];
  if (includeYear && filters.year !== null) {
    const y = dayYearStr(filters.year);
    args.from = `${y}-01-01`;
    args.to = `${y}-12-31`;
  }
  return args;
}
function hasAnyFilter() {
  return Boolean(filters.q || filters.type || filters.person || filters.year !== null);
}
function setFilters(patch) {
  filters = { ...filters, ...patch };
  $("q").value = filters.q;
  $("q-clear").hidden = !filters.q;
  for (const b of $("sections").children) b.classList.toggle("on", b.dataset.type === filters.type);
  if (openEntryId) closeArticle();
  openDrawer = null;
  reloadFeed(false);
}

// ---------- masthead & drawers ----------
function updateMasthead() {
  const clean = archTitle.trim() || "Archive";
  if (clean.length <= 28 && !/^the\s+/i.test(clean)) {
    $("masthead-kicker").textContent = "Sunday Archive Edition";
    $("masthead-title").textContent = `The ${clean} Chronicle`;
  } else {
    $("masthead-kicker").textContent = "Chronicle · Archive Broadsheet";
    $("masthead-title").textContent = clean;
  }

  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest ▾" : "Newest ▾";
  $("ear-right-val").textContent = session && session.display_name ? session.display_name : "Sunday Edition";
  $("ear-right-sub").textContent = prefs.order === "oldest" ? "Earliest first" : "Latest first";

  if (summaryAll && typeof summaryAll.total === "number") {
    $("ear-left-val").textContent = plural(summaryAll.total, "Dispatch", "Dispatches");
    const yrs = (summaryAll.years || []).map((y) => y.year).filter((y) => typeof y === "number");
    if (yrs.length) {
      const a = Math.min(...yrs), b = Math.max(...yrs);
      $("ear-left-sub").textContent = a === b ? String(a) : `${a}–${b}`;
    } else {
      $("ear-left-sub").textContent = hasAnyFilter() ? "Filtered" : "Press ready";
    }
  } else {
    $("ear-left-val").textContent = storyList.length ? plural(storyList.length, "Story", "Stories") : "Press Ready";
    $("ear-left-sub").textContent = loadedDays.length ? plural(loadedDays.length, "edition", "editions") : "Archive";
  }

  if (loadedDays.length) {
    $("dateline-text").textContent = shortDayLabel(loadedDays[0].date);
  } else if (feedError) {
    $("dateline-text").textContent = "Offline";
  } else {
    $("dateline-text").textContent = hasAnyFilter() ? "No Matches" : "Vol. I";
  }

  const years = summaryAll && Array.isArray(summaryAll.years) ? summaryAll.years : [];
  $("btn-years").hidden = years.length < 2;
  $("btn-surprise").disabled = storyList.length < 2;
  $("colophon-text").textContent = `TimeStamp Chronicle · ${clean}` + (session && session.display_name ? ` · Kept by ${session.display_name}` : "");

  renderDrawers();
  renderActiveFilters();
}

function renderDrawers() {
  const yBtn = $("btn-years"), yDrawer = $("years-drawer");
  const pBtn = $("btn-people-dir"), pDrawer = $("people-drawer");
  yBtn.setAttribute("aria-expanded", String(openDrawer === "years"));
  pBtn.setAttribute("aria-expanded", String(openDrawer === "people"));
  yDrawer.hidden = openDrawer !== "years";
  pDrawer.hidden = openDrawer !== "people";

  if (openDrawer === "years") {
    clear(yDrawer);
    const years = (summaryAll && Array.isArray(summaryAll.years) ? summaryAll.years.slice() : [])
      .sort((a, b) => prefs.order === "oldest" ? a.year - b.year : b.year - a.year);
    yDrawer.appendChild(btn("All Years", "drawer-link" + (filters.year === null ? " on" : ""), () => setFilters({ year: null })));
    for (const y of years) {
      const b = btn("", "drawer-link" + (filters.year === y.year ? " on" : ""), () => {
        setFilters({ year: filters.year === y.year ? null : y.year });
      });
      b.appendChild(el("span", "", String(y.year)));
      b.appendChild(el("span", "drawer-cnt", `(${y.count})`));
      yDrawer.appendChild(b);
    }
  } else if (openDrawer === "people") {
    clear(pDrawer);
    const counts = new Map();
    if (summaryAll && Array.isArray(summaryAll.people)) {
      for (const r of summaryAll.people) counts.set(r.id, r.count);
    }
    const list = [...peopleById.values()]
      .map((p) => ({ p, count: counts.get(p.id) || 0, name: p.short_name || p.name }))
      .filter((x) => x.name)
      .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
    if (!list.length) {
      pDrawer.appendChild(el("span", "muted-note", "No people indexed yet."));
      return;
    }
    if (filters.person) {
      pDrawer.appendChild(btn("All People", "drawer-link", () => setFilters({ person: "" })));
    }
    for (const item of list) {
      const b = btn("", "drawer-link" + (filters.person === item.p.id ? " on" : ""), () => {
        setFilters({ person: filters.person === item.p.id ? "" : item.p.id });
      });
      const dot = el("span", "dot");
      if (item.p.color) dot.style.background = item.p.color;
      b.appendChild(dot);
      b.appendChild(el("span", "", item.name));
      if (item.count) b.appendChild(el("span", "drawer-cnt", String(item.count)));
      pDrawer.appendChild(b);
    }
  }
}

function renderActiveFilters() {
  const bar = $("active-filters");
  clear(bar);
  const items = [];
  if (filters.q) items.push({ label: `Search: “${filters.q}”`, clear: () => setFilters({ q: "" }) });
  if (filters.person) items.push({ label: `Subject: ${personName(filters.person) || "Person"}`, clear: () => setFilters({ person: "" }) });
  if (filters.year !== null) items.push({ label: `Year: ${filters.year}`, clear: () => setFilters({ year: null }) });
  if (!items.length) { bar.hidden = true; return; }
  bar.hidden = false;
  for (const it of items) {
    const tag = el("span", "filter-note", it.label + " ");
    tag.appendChild(btn("✕", "", it.clear));
    bar.appendChild(tag);
  }
  bar.appendChild(btn("Clear all", "linkish", () => setFilters({ q: "", type: "", person: "", year: null })));
}

// ---------- loading ----------
function rebuildStoryList() {
  const seen = new Set();
  storyList = [];
  for (const d of loadedDays) {
    for (const e of d.entries || []) {
      if (!seen.has(e.id)) { seen.add(e.id); storyList.push(e); }
    }
  }
}

async function fetchDaysPage(cursor) {
  const args = { order: prefs.order, limit: 24, preview: 6, ...baseFilterArgs(true) };
  if (cursor) args.cursor = cursor;
  if (opSet.has("days")) return call("days", args);

  const tlArgs = { order: prefs.order, limit: 120, ...baseFilterArgs(true) };
  if (cursor) tlArgs.cursor = cursor;
  const page = await call("timeline", tlArgs);
  const byDate = new Map();
  const ordered = [];
  for (const e of page.entries || []) {
    const d = (e.date && e.date.sort) || "undated";
    if (!byDate.has(d)) {
      const card = { date: d, count: 0, world: [], entries: [], photos: [] };
      byDate.set(d, card);
      ordered.push(card);
    }
    const card = byDate.get(d);
    card.count++;
    card.entries.push(e);
    const ph = primaryPhoto(e);
    if (ph && card.photos.length < 8) card.photos.push({ entry_id: e.id, media_id: ph.id });
  }
  return { days: ordered, next_cursor: page.next_cursor };
}

async function reloadFeed(append) {
  const tok = ++feedToken;
  feedError = null;
  if (append) {
    if (!nextCursor || loadingMore) return;
    loadingMore = true;
    $("btn-load-more").disabled = true;
    $("btn-load-more").textContent = "— Printing… —";
    try {
      const res = await fetchDaysPage(nextCursor);
      if (tok !== feedToken) return;
      const newDays = res.days || [];
      loadedDays.push(...newDays);
      nextCursor = res.next_cursor || null;
      rebuildStoryList();
      appendBands(newDays, tok);
      updateEditionsFooter();
      updateMasthead();
    } catch (err) {
      if (tok !== feedToken) return;
      console.warn("load more failed", err);
    } finally {
      if (tok === feedToken) {
        loadingMore = false;
        $("btn-load-more").disabled = false;
        $("btn-load-more").textContent = "— Load Earlier Editions —";
      }
    }
    return;
  }

  revokeURLs(feedURLs);
  loadingMore = false;
  bandCursor = 0;
  frontUsedIds = new Set();

  const reqSummary = opSet.has("summary")
    ? call("summary", baseFilterArgs(false)).catch(() => null)
    : Promise.resolve(null);
  const reqDays = fetchDaysPage(null);

  let resDays;
  try {
    const [sum, dp] = await Promise.all([reqSummary, reqDays]);
    if (tok !== feedToken) return;
    summaryAll = sum;
    resDays = dp;
  } catch (err) {
    if (tok !== feedToken) return;
    feedError = err;
    loadedDays = [];
    storyList = [];
    nextCursor = null;
    renderFrontPage(tok);
    updateMasthead();
    return;
  }

  loadedDays = (resDays && resDays.days) || [];
  nextCursor = (resDays && resDays.next_cursor) || null;
  rebuildStoryList();
  renderFrontPage(tok);
  updateMasthead();
}

// ---------- Front Page: Asymmetric 6-Column Broadsheet ----------
function loadThumb(mediaId, size, imgEl, token, bucket, fallbackEl) {
  call("media", { mediaId, kind: "thumb", size })
    .then((b) => { if (token === feedToken) imgEl.src = trackURL(b, bucket); })
    .catch(() => {
      if (token === feedToken && fallbackEl && fallbackEl.parentNode) fallbackEl.remove();
    });
}

function makeSlug(entry, showDate) {
  const s = el("div", "slug");
  s.appendChild(el("span", "", TYPE_WORD[entry.type] || String(entry.type || "Dispatch")));
  if (showDate) s.appendChild(el("span", "date-note", dateText(entry.date)));
  return s;
}

function displayablePhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo" && m.has_thumb) || null;
}

function findDayThumb(day) {
  if (!day) return null;
  const photos = Array.isArray(day.photos) ? day.photos : [];
  if (!photos.length) return null;
  const entries = Array.isArray(day.entries) ? day.entries : [];
  for (const ph of photos) {
    const owner = entries.find((e) => e.id === ph.entry_id);
    if (!owner) continue;
    const m = (owner.media || []).find((x) => x.id === ph.media_id);
    if (m && m.has_thumb) return ph;
  }
  return null;
}

function makePhotoFigure(photo, entry, compact, tok) {
  if (!photo || !photo.has_thumb) return null;
  const fig = el("figure", "news-photo" + (compact ? " compact" : ""));
  const img = el("img");
  img.alt = entry.title || "Photograph";
  img.addEventListener("click", () => openArticle(entry.id));
  fig.appendChild(img);
  if (!compact) {
    const cap = el("figcaption");
    cap.appendChild(el("span", "", entry.place || dateText(entry.date)));
    cap.appendChild(el("span", "", entry.owner && entry.owner.display_name ? `Photo: ${entry.owner.display_name}` : "Archive"));
    fig.appendChild(cap);
  }
  loadThumb(photo.id, compact ? 400 : 1080, img, tok, feedURLs, fig);
  return fig;
}

function renderEnrichedCopy(slot, ent, isBanner) {
  clear(slot);
  if (ent.body_html) {
    const rich = el("div", isBanner ? "lead-columns copy-rich" : "copy justified copy-rich");
    rich.innerHTML = ent.body_html; // Safe rich text v1 (SCHEMA §11.8).
    const txtLen = (rich.textContent || "").length;
    if (isBanner && txtLen < 240) rich.classList.add("single-col");
    if (isBanner && txtLen >= 160 && !rich.querySelector("h2,h3,blockquote")) rich.classList.add("dropcap");
    slot.appendChild(rich);
    return true;
  }
  const body = ent.text || ent.excerpt || "";
  if (!body) return false;
  if (isBanner) {
    const p = el("p", "lead-columns" + (body.length < 240 ? " single-col" : "") + (body.length >= 160 ? " dropcap" : ""), body);
    slot.appendChild(p);
  } else {
    slot.appendChild(el("p", "copy justified", body.length > 420 ? body.slice(0, 417) + "…" : body));
  }
  return true;
}

function enrichFrontStory(entryId, slot, isBanner, tok) {
  if (!opSet.has("entry")) return;
  call("entry", { id: entryId }).then((ent) => {
    if (tok !== feedToken || !ent || !slot.isConnected) return;
    renderEnrichedCopy(slot, ent, isBanner);
  }).catch(() => {});
}

function collectWorldItems(limit) {
  const out = [];
  for (const d of loadedDays) {
    for (const w of d.world || []) {
      out.push({ w, date: d.date });
      if (out.length >= limit) return out;
    }
  }
  return out;
}

function buildTopSubjects(limit) {
  if (!summaryAll || !Array.isArray(summaryAll.people)) return [];
  return summaryAll.people
    .map((r) => ({ id: r.id, count: r.count, p: personOf(r.id), name: personName(r.id) }))
    .filter((x) => x.name)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
    .slice(0, limit);
}

function renderFrontPage(tok) {
  const leadZone = $("lead-zone");
  const edZone = $("editions-zone");
  const edBands = $("editions-bands");
  clear(leadZone);
  clear(edBands);

  if (feedError) {
    edZone.hidden = true;
    const box = el("div", "press-notice");
    box.appendChild(el("div", "notice-kicker", "Pressroom Interrupted"));
    box.appendChild(el("h2", "", feedError.code === "unavailable" ? "Archive Offline" : "Could Not Print Edition"));
    box.appendChild(el("p", "", feedError.message || "Please try again in a moment."));
    const acts = el("div", "notice-actions");
    acts.appendChild(btn("Retry Press", "press-btn accent", () => reloadFeed(false)));
    box.appendChild(acts);
    leadZone.appendChild(box);
    return;
  }

  if (!storyList.length) {
    edZone.hidden = true;
    const filtered = hasAnyFilter();
    const box = el("div", "press-notice");
    box.appendChild(el("div", "notice-kicker", filtered ? "Morgue Search" : "Inaugural Edition — Press Ready"));
    box.appendChild(el("h2", "", filtered ? "No Dispatches Found" : "Your Broadsheet Awaits"));
    box.appendChild(el("p", "", filtered ? "No stories match the active section, subject, year, or search." : "File your first written dispatch, photo, or voice recording to print page one."));
    const acts = el("div", "notice-actions");
    if (filtered) {
      acts.appendChild(btn("Clear Filters", "press-btn accent", () => setFilters({ q: "", type: "", person: "", year: null })));
    } else {
      if (caps.can.record) acts.appendChild(btn("● Record First Dispatch", "press-btn accent", () => doAction({ kind: "record" })));
      if (caps.can.new) acts.appendChild(btn("+ File First Story", "press-btn", () => doAction({ kind: "new" })));
    }
    box.appendChild(acts);
    leadZone.appendChild(box);
    return;
  }

  const worldItems = collectWorldItems(5);
  const subjects = buildTopSubjects(10);

  // Like a real broadsheet editor, promote the newest story with a displayable
  // photograph to the Banner Lead when browsing the unfiltered front page.
  let pool = storyList.slice();
  if (!hasAnyFilter() && prefs.order === "newest" && pool.length >= 4 && !displayablePhoto(pool[0])) {
    const photoIdx = pool.findIndex((s) => Boolean(displayablePhoto(s)));
    if (photoIdx > 0) {
      const [picked] = pool.splice(photoIdx, 1);
      pool.unshift(picked);
    }
  }

  const lead = pool[0];
  const secLeft = pool[1] || null;
  const secRight = pool[2] || null;
  const rightColStory = pool[3] || null;
  const briefs = pool.length >= 6 ? pool.slice(4, 9) : [];

  frontUsedIds = new Set();
  for (const s of [lead, secLeft, secRight, rightColStory]) if (s) frontUsedIds.add(s.id);

  // Determine layout mode gracefully by archive size
  const sheet = el("div", "front-sheet");
  if (storyList.length === 1) {
    sheet.classList.add(worldItems.length ? "solo-with-wire" : "solo-full");
  } else if (storyList.length <= 3) {
    sheet.classList.add("compact-23");
  }

  // ---- Column 1: Narrow Left Rail (The Daily Wire + News in Brief) ----
  const showLeftWire = (storyList.length === 1 && worldItems.length) || storyList.length >= 4;
  if (showLeftWire) {
    const colWire = el("aside", "col-cell col-wire");
    if (worldItems.length) {
      colWire.appendChild(el("h3", "col-label accent", "The Daily Wire"));
      worldItems.forEach((entry, idx) => {
        if (idx > 0) colWire.appendChild(el("div", "short-rule"));
        const wi = el("div", "wire-item");
        const k = [entry.w.topic, shortDayLabel(entry.date)].filter(Boolean).join(" · ");
        if (k) wi.appendChild(el("div", "wire-topic", k));
        wi.appendChild(el("div", "wire-head", entry.w.headline));
        if (entry.w.summary) wi.appendChild(el("p", "wire-sum", entry.w.summary));
        if (entry.w.source_url) {
          wi.appendChild(btn("Source ↗", "linkish", () => call("open_link", { url: entry.w.source_url }).catch(() => {})));
        }
        colWire.appendChild(wi);
      });
    } else if (briefs.length) {
      colWire.appendChild(el("h3", "col-label", "Latest Filings"));
      for (const b of briefs.slice(0, 4)) {
        const div = el("div", "brief-item");
        div.appendChild(el("div", "brief-date", dateText(b.date)));
        const sb = btn("", "story-btn", () => openArticle(b.id));
        sb.appendChild(el("h4", "hed hed-xs", b.title || dateText(b.date)));
        div.appendChild(sb);
        colWire.appendChild(div);
      }
    }
    if (worldItems.length && briefs.length) {
      colWire.appendChild(el("hr", "double-rule"));
      colWire.appendChild(el("h3", "col-label", "News in Brief"));
      for (const b of briefs) {
        const div = el("div", "brief-item");
        div.appendChild(el("div", "brief-date", dateText(b.date)));
        const sb = btn("", "story-btn", () => openArticle(b.id));
        sb.appendChild(el("h4", "hed hed-xs", b.title || dateText(b.date)));
        div.appendChild(sb);
        colWire.appendChild(div);
      }
    }
    if (!colWire.children.length && subjects.length) {
      colWire.appendChild(el("h3", "col-label", "Subjects"));
      colWire.appendChild(makeSubjectLeaders(subjects.slice(0, 6)));
    }
    if (colWire.children.length) sheet.appendChild(colWire);
  }

  // ---- Columns 2–5: Dominant Center Lead + Asymmetric Secondary Pair ----
  const colCenter = el("div", "col-cell col-center");
  colCenter.appendChild(makeSlug(lead, true));
  const leadBtn = btn("", "story-btn", () => openArticle(lead.id));
  leadBtn.appendChild(el("h2", "hed hed-banner", lead.title || dateText(lead.date)));
  colCenter.appendChild(leadBtn);

  const by = el("p", "byline");
  const bits = [];
  if (lead.owner && lead.owner.display_name) bits.push(`By ${lead.owner.display_name}`);
  if (lead.place) bits.push(lead.place);
  if (lead.filed_by_agent) bits.push("Filed by agent");
  if (lead.seal === "verified") bits.push("◆ Sealed");
  by.textContent = bits.join("  ·  ") || editionDateLabel(lead.date && lead.date.sort);
  colCenter.appendChild(by);

  const leadPhoto = displayablePhoto(lead);
  if (leadPhoto) {
    const fig = makePhotoFigure(leadPhoto, lead, false, tok);
    if (fig) colCenter.appendChild(fig);
  }

  const leadCopySlot = el("div");
  if (lead.excerpt) {
    leadCopySlot.appendChild(el(
      "p",
      "lead-columns" + (lead.excerpt.length < 240 ? " single-col" : "") + (lead.excerpt.length >= 160 ? " dropcap" : ""),
      lead.excerpt
    ));
  }
  colCenter.appendChild(leadCopySlot);
  colCenter.appendChild(btn("Read full dispatch →", "cont-link", () => openArticle(lead.id)));
  // Fetch full entry for the banner lead so the front page reads like a real story, not a stub
  enrichFrontStory(lead.id, leadCopySlot, true, tok);

  // Asymmetric 3fr : 2fr secondary pair (for full 6-col view)
  if (storyList.length >= 4 && (secLeft || secRight)) {
    const pair = el("div", "sec-pair");
    if (secLeft) {
      const leftSub = el("article", "sec-left");
      leftSub.appendChild(makeSlug(secLeft, true));
      const sb = btn("", "story-btn", () => openArticle(secLeft.id));
      sb.appendChild(el("h3", "hed hed-italic", secLeft.title || dateText(secLeft.date)));
      leftSub.appendChild(sb);
      const sp = displayablePhoto(secLeft);
      if (sp) {
        const fig = makePhotoFigure(sp, secLeft, true, tok);
        if (fig) leftSub.appendChild(fig);
      }
      const slot = el("div");
      if (secLeft.excerpt) slot.appendChild(el("p", "copy justified", secLeft.excerpt));
      leftSub.appendChild(slot);
      leftSub.appendChild(btn("Continue →", "cont-link", () => openArticle(secLeft.id)));
      enrichFrontStory(secLeft.id, slot, false, tok);
      pair.appendChild(leftSub);
    }
    if (secRight) {
      const rightSub = el("article", "sec-right");
      rightSub.appendChild(makeSlug(secRight, true));
      const sb = btn("", "story-btn", () => openArticle(secRight.id));
      sb.appendChild(el("h3", "hed hed-md", secRight.title || dateText(secRight.date)));
      rightSub.appendChild(sb);
      const sp = displayablePhoto(secRight);
      if (sp) {
        const fig = makePhotoFigure(sp, secRight, true, tok);
        if (fig) rightSub.appendChild(fig);
      }
      if (secRight.excerpt) rightSub.appendChild(el("p", "copy justified", secRight.excerpt));
      rightSub.appendChild(btn("Read →", "cont-link", () => openArticle(secRight.id)));
      pair.appendChild(rightSub);
    }
    colCenter.appendChild(pair);
  }
  sheet.appendChild(colCenter);

  // ---- Column 6: Far-Right Vertical Column (or stacked 2–3 entries) ----
  if (storyList.length >= 2) {
    const colRight = el("aside", "col-cell col-right");
    if (storyList.length <= 3) {
      [secLeft, secRight].filter(Boolean).forEach((st, idx) => {
        if (idx > 0) colRight.appendChild(el("hr", "hair-rule"));
        colRight.appendChild(makeSlug(st, true));
        const sb = btn("", "story-btn", () => openArticle(st.id));
        sb.appendChild(el("h3", idx === 0 ? "hed hed-italic" : "hed hed-md", st.title || dateText(st.date)));
        colRight.appendChild(sb);
        const ph = displayablePhoto(st);
        if (ph) {
          const fig = makePhotoFigure(ph, st, true, tok);
          if (fig) colRight.appendChild(fig);
        }
        if (st.excerpt) colRight.appendChild(el("p", "copy justified", st.excerpt));
        colRight.appendChild(btn("Read →", "cont-link", () => openArticle(st.id)));
      });
    } else if (rightColStory) {
      colRight.appendChild(el("h3", "col-label", "Featured"));
      colRight.appendChild(makeSlug(rightColStory, true));
      const sb = btn("", "story-btn", () => openArticle(rightColStory.id));
      sb.appendChild(el("h3", "hed hed-md", rightColStory.title || dateText(rightColStory.date)));
      colRight.appendChild(sb);
      const ph = displayablePhoto(rightColStory);
      if (ph) {
        const fig = makePhotoFigure(ph, rightColStory, true, tok);
        if (fig) colRight.appendChild(fig);
      }
      if (rightColStory.excerpt) colRight.appendChild(el("p", "copy justified", rightColStory.excerpt));
      colRight.appendChild(btn("Read →", "cont-link", () => openArticle(rightColStory.id)));
    }

    if (subjects.length) {
      colRight.appendChild(el("hr", "double-rule"));
      colRight.appendChild(el("h3", "col-label", "Subjects Index"));
      colRight.appendChild(makeSubjectLeaders(subjects));
    }
    sheet.appendChild(colRight);
  }

  leadZone.appendChild(sheet);

  // ---- Below the Fold: Remaining editions in alternating asymmetric bands ----
  const remainingDays = loadedDays.filter((d) => (d.entries || []).some((e) => !frontUsedIds.has(e.id)));
  if (remainingDays.length) {
    edZone.hidden = false;
    appendBands(remainingDays, tok);
    updateEditionsFooter();
  } else {
    edZone.hidden = true;
  }
}

function makeSubjectLeaders(subjects) {
  const wrap = el("div", "index-leader-list");
  for (const s of subjects) {
    const b = btn("", "index-leader" + (filters.person === s.id ? " on" : ""), () => {
      setFilters({ person: filters.person === s.id ? "" : s.id });
    });
    b.appendChild(el("span", "index-name", s.name));
    b.appendChild(el("span", "index-dots"));
    b.appendChild(el("span", "index-num", String(s.count)));
    wrap.appendChild(b);
  }
  return wrap;
}

function makeEditionBlock(day, tok, opts) {
  const entries = (day.entries || []).filter((e) => !frontUsedIds.has(e.id));
  if (!entries.length) return null;
  const lead = entries[0];
  const block = el("article", opts.sub ? "band-story-sub" : "band-story");
  const slug = el("div", "slug");
  slug.appendChild(el("span", "", shortDayLabel(day.date)));
  if (day.count > 1) slug.appendChild(el("span", "date-note", plural(day.count, "story", "stories")));
  block.appendChild(slug);

  if (opts.photo) {
    const ph = findDayThumb(day);
    if (ph) {
      const box = el("div", "ed-thumb");
      const img = el("img");
      img.alt = lead.title || "Edition photo";
      box.appendChild(img);
      box.addEventListener("click", () => openArticle(ph.entry_id || lead.id));
      block.appendChild(box);
      loadThumb(ph.media_id, opts.wide ? 1080 : 400, img, tok, feedURLs, box);
    }
  }

  const sb = btn("", "story-btn", () => openArticle(lead.id));
  sb.appendChild(el("h3", "hed " + (opts.hedClass || "hed-sm"), lead.title || dateText(lead.date)));
  block.appendChild(sb);

  if (lead.excerpt) {
    const p = el("p", opts.wide && lead.excerpt.length > 160 ? "lead-columns copy" : "copy justified", lead.excerpt);
    block.appendChild(p);
  }

  const extras = entries.slice(1, opts.wide ? 5 : 3);
  if (extras.length) {
    const ul = el("ul", "ed-sub-list");
    for (const ex of extras) {
      const li = el("li");
      li.appendChild(btn(ex.title || dateText(ex.date), "ed-sub-btn", () => openArticle(ex.id)));
      ul.appendChild(li);
    }
    block.appendChild(ul);
  }

  if (opts.showWire && day.world && day.world.length) {
    const wn = el("div", "ed-wire-note");
    wn.appendChild(el("strong", "", "Wire: "));
    wn.appendChild(document.createTextNode(day.world[0].headline));
    block.appendChild(wn);
  }
  return block;
}

function appendBands(days, tok) {
  const container = $("editions-bands");
  let i = 0;
  while (i < days.length) {
    if (bandCursor % 2 === 0 && days.length - i >= 3) {
      // Band A: asymmetric 2.2fr (wide feature) | 1fr (stacked pair) | 1.3fr (italic feature + wire)
      const band = el("div", "band band-asym");
      const c1 = el("div", "band-col");
      const b1 = makeEditionBlock(days[i], tok, { wide: true, photo: true, hedClass: "hed-md", showWire: false });
      if (b1) c1.appendChild(b1);
      band.appendChild(c1);

      const c2 = el("div", "band-col");
      const b2a = makeEditionBlock(days[i + 1], tok, { wide: false, photo: false, hedClass: "hed-xs", showWire: false });
      if (b2a) c2.appendChild(b2a);
      if (i + 3 < days.length) {
        const b2b = makeEditionBlock(days[i + 3], tok, { wide: false, photo: false, hedClass: "hed-xs", showWire: false, sub: true });
        if (b2b) c2.appendChild(b2b);
      }
      band.appendChild(c2);

      const c3 = el("div", "band-col");
      const b3 = makeEditionBlock(days[i + 2], tok, { wide: false, photo: true, hedClass: "hed-italic", showWire: true });
      if (b3) c3.appendChild(b3);
      band.appendChild(c3);

      container.appendChild(band);
      i += i + 3 < days.length ? 4 : 3;
    } else {
      // Band B: 4 slender vertical newspaper columns of natural height
      const band = el("div", "band band-four");
      const slice = days.slice(i, i + 4);
      slice.forEach((d, idx) => {
        const col = el("div", "band-col");
        const blk = makeEditionBlock(d, tok, {
          wide: false,
          photo: idx === 0 || idx === 2,
          hedClass: idx % 2 === 1 ? "hed-italic" : "hed-sm",
          showWire: idx === 3,
        });
        if (blk) col.appendChild(blk);
        band.appendChild(col);
      });
      container.appendChild(band);
      i += slice.length;
    }
    bandCursor++;
  }
}

function updateEditionsFooter() {
  const remainingCount = loadedDays.filter((d) => (d.entries || []).some((e) => !frontUsedIds.has(e.id))).length;
  $("editions-banner-title").textContent = hasAnyFilter() ? "Matching Editions" : "From the Archive";
  $("editions-banner-count").textContent = plural(remainingCount, "edition", "editions");
  $("editions-more").hidden = !nextCursor;
}

// ---------- Full-Sheet Article Reader ----------
function closeArticle() {
  articleToken++;
  openEntryId = null;
  revokeURLs(articleURLs);
  for (const m of document.querySelectorAll("audio, video")) m.pause();
  $("article-view").hidden = true;
  clear($("article-view"));
  $("front-page").hidden = false;
}

async function openArticle(entryId) {
  const tok = ++articleToken;
  openEntryId = entryId;
  openDrawer = null;
  renderDrawers();
  revokeURLs(articleURLs);
  for (const m of document.querySelectorAll("audio, video")) m.pause();

  $("front-page").hidden = true;
  const view = $("article-view");
  view.hidden = false;
  clear(view);
  window.scrollTo(0, 0);

  const nav = el("div", "article-nav");
  nav.appendChild(btn("← Back to Front Page", "folio-btn", closeArticle));
  const navRight = el("div", "article-nav-group");
  const idx = storyList.findIndex((e) => e.id === entryId);
  const prevBtn = btn("← Prev", "folio-btn subtle", () => { if (idx > 0) openArticle(storyList[idx - 1].id); });
  prevBtn.disabled = idx <= 0;
  const nextBtn = btn("Next →", "folio-btn subtle", () => { if (idx >= 0 && idx < storyList.length - 1) openArticle(storyList[idx + 1].id); });
  nextBtn.disabled = idx < 0 || idx >= storyList.length - 1;
  navRight.appendChild(prevBtn);
  navRight.appendChild(nextBtn);
  navRight.appendChild(btn("Reader", "folio-btn subtle", () => call("open_reader", { entryId }).catch(() => {})));
  nav.appendChild(navRight);
  view.appendChild(nav);

  const loadingMsg = el("p", "muted-note", "Typesetting full dispatch…");
  view.appendChild(loadingMsg);

  let ent;
  try {
    ent = await call("entry", { id: entryId });
  } catch (err) {
    if (tok !== articleToken) return;
    loadingMsg.textContent = err.code === "not_found" ? "This dispatch is no longer available." : "Could not load dispatch: " + err.message;
    return;
  }
  if (tok !== articleToken) return;
  loadingMsg.remove();

  const header = el("header", "article-header");
  header.appendChild(makeSlug(ent, true));
  header.appendChild(el("h2", "article-headline", ent.title || dateText(ent.date)));
  const meta = el("div", "article-meta");
  if (ent.owner && ent.owner.display_name) meta.appendChild(el("span", "", `By ${ent.owner.display_name}`));
  if (ent.place) meta.appendChild(el("span", "", ent.place));
  if (ent.filed_by_agent) meta.appendChild(el("span", "", "Filed by your agent"));
  const vis = VIS_WORD[ent.visibility] || ent.visibility;
  if (vis) meta.appendChild(el("span", "", vis));
  const sl = ent.seal || {};
  const sealText = {
    verified: `◆ Sealed · block ${sl.btc_block ? sl.btc_block.toLocaleString() : "?"}`,
    pending: "◇ Sealing",
    failed: "✕ Seal check failed",
    none: "Unsealed",
  }[sl.status] || ("Seal: " + sl.status);
  meta.appendChild(el("span", "seal-inline" + (sl.status === "verified" ? " ok" : ""), sealText));
  header.appendChild(meta);
  view.appendChild(header);

  const grid = el("div", "article-grid");
  const bodyCol = el("div", "article-body-col");
  const railCol = el("aside", "article-rail-col");

  for (const m of ent.media || []) {
    if (m.kind === "photo") {
      const fig = el("figure", "news-photo");
      const img = el("img");
      img.alt = ent.caption || ent.title || "Photograph";
      fig.appendChild(img);
      bodyCol.appendChild(fig);
      const p = m.has_thumb ? call("media", { mediaId: m.id, kind: "thumb", size: 1080 }) : call("media", { mediaId: m.id, kind: "original" });
      p.then((b) => { if (tok === articleToken) img.src = trackURL(b, articleURLs); })
        .catch(() => { if (tok === articleToken) fig.replaceWith(el("p", "muted-note", "This photograph couldn't be displayed here.")); });
    } else if (m.kind === "audio" || m.kind === "video") {
      const box = el("div", "media-block");
      const player = el(m.kind);
      player.controls = true; player.preload = "metadata";
      box.appendChild(player);
      bodyCol.appendChild(box);
      call("media", { mediaId: m.id, kind: "proxy" })
        .catch(() => call("media", { mediaId: m.id, kind: "original" }))
        .then((b) => { if (tok === articleToken) player.src = trackURL(b, articleURLs); })
        .catch(() => { if (tok === articleToken) player.replaceWith(el("p", "muted-note", "This recording couldn't be played here.")); });
      const tr = m.transcript || {};
      if (tr.status === "ready") karaoke(player, m, box, tr.text, tok);
      else if (tr.status === "pending") box.appendChild(el("p", "muted-note", "Transcript pending."));
      else if (tr.status === "failed") box.appendChild(el("p", "muted-note", "No transcript available."));
      if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
        box.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: m.id })));
      }
    } else if (m.kind === "file") {
      bodyCol.appendChild(el("p", "muted-note", "An attached file is stored with this dispatch (open it in the Reader)."));
    }
  }

  if (ent.body_html) {
    const rich = el("div", "article-rich");
    rich.innerHTML = ent.body_html; // Safe rich text v1 (SCHEMA §11.8).
    bodyCol.appendChild(rich);
  } else if (ent.text) {
    const noMedia = !ent.media || !ent.media.length;
    bodyCol.appendChild(el("p", "article-text" + (noMedia && ent.text.length >= 180 ? " dropcap" : ""), ent.text));
  }
  if (ent.caption && ent.caption !== ent.text) {
    bodyCol.appendChild(el("p", "article-caption", ent.caption));
  }
  if (!bodyCol.children.length) {
    bodyCol.appendChild(el("p", "muted-note", "No text or media attached to this dispatch yet."));
  }

  if (ent.world && ent.world.length) {
    const sec = el("div");
    sec.appendChild(el("h3", "col-label accent", "The World That Day"));
    const pins = new Set(ent.world_pins || []);
    const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    sorted.forEach((w, i) => {
      if (i > 0) sec.appendChild(el("div", "short-rule"));
      const wi = el("div", "wire-item");
      const k = [pins.has(w.id) ? "◆ Pinned" : null, w.topic, w.source].filter(Boolean).join(" · ");
      if (k) wi.appendChild(el("div", "wire-topic", k));
      wi.appendChild(el("div", "wire-head", w.headline));
      if (w.summary) wi.appendChild(el("p", "wire-sum", w.summary));
      if (w.source_url) wi.appendChild(btn("Read source ↗", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      sec.appendChild(wi);
    });
    railCol.appendChild(sec);
  }

  const sibSlot = el("div");
  railCol.appendChild(sibSlot);
  if (opSet.has("day") && ent.date && ent.date.sort) {
    call("day", { date: ent.date.sort }).then((res) => {
      if (tok !== articleToken) return;
      const others = (res.entries || []).filter((x) => x.id !== ent.id);
      if (!others.length) return;
      const sec = el("div");
      sec.appendChild(el("h3", "col-label", "Also on This Day"));
      for (const o of others.slice(0, 6)) {
        const div = el("div", "brief-item");
        div.appendChild(el("div", "brief-date", TYPE_WORD[o.type] || String(o.type || "Dispatch")));
        const sb = btn("", "story-btn", () => openArticle(o.id));
        sb.appendChild(el("h4", "hed hed-xs", o.title || dateText(o.date)));
        div.appendChild(sb);
        sec.appendChild(div);
      }
      sibSlot.appendChild(sec);
    }).catch(() => {});
  }

  const tagged = (ent.people || []).filter((id) => personName(id));
  if (tagged.length) {
    const sec = el("div");
    sec.appendChild(el("h3", "col-label", "Subjects Mentioned"));
    const wrap = el("div", "index-drawer");
    wrap.style.borderBottom = "0";
    wrap.style.padding = "0";
    for (const id of tagged) {
      const p = personOf(id);
      const b = btn("", "drawer-link", () => setFilters({ person: id }));
      const dot = el("span", "dot");
      if (p && p.color) dot.style.background = p.color;
      b.appendChild(dot);
      b.appendChild(el("span", "", personName(id)));
      wrap.appendChild(b);
    }
    sec.appendChild(wrap);
    railCol.appendChild(sec);
  }

  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const sec = el("div");
    sec.appendChild(el("h3", "col-label", "Sources"));
    for (const x of srcs) {
      const d = el("div");
      d.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
      sec.appendChild(d);
    }
    railCol.appendChild(sec);
  }

  const actSec = el("div");
  actSec.appendChild(el("h3", "col-label", "Pressroom"));
  const acts = el("div", "pressroom-actions");
  if (ent.can && ent.can.edit) acts.appendChild(btn("Edit", "press-btn", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) acts.appendChild(btn("Share", "press-btn", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date && ent.date.sort && ent.date.precision === "exact") {
    acts.appendChild(btn("+ Same Day", "press-btn", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  }
  if (ent.can && ent.can.delete) acts.appendChild(btn("Delete", "press-btn danger", () => doAction({ kind: "delete", entryId: ent.id })));
  actSec.appendChild(acts);
  if (ent.revisions && ent.revisions.length > 1) {
    actSec.appendChild(el("p", "muted-note", `${ent.revisions.length} archived versions`));
  }
  railCol.appendChild(actSec);

  grid.appendChild(bodyCol);
  grid.appendChild(railCol);
  view.appendChild(grid);
}

async function karaoke(player, m, wrap, fallbackText, tok) {
  let words = null;
  try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
  if (tok !== articleToken) return;
  if (!Array.isArray(words) || !words.length) {
    if (fallbackText) wrap.appendChild(el("p", "words", fallbackText));
    return;
  }
  const line = el("p", "words");
  const spans = words.map((w) => {
    const s = el("span", "todo", w.word + " ");
    s.addEventListener("click", () => { player.currentTime = w.start; player.play().catch(() => {}); });
    line.appendChild(s);
    return s;
  });
  wrap.appendChild(line);
  const paint = () => {
    const t = player.currentTime;
    for (let i = 0; i < words.length; i++) {
      const w = words[i];
      spans[i].className = t >= w.start && t < w.end ? "now" : t >= w.end ? "said" : "todo";
    }
  };
  player.addEventListener("timeupdate", paint);
  player.addEventListener("seeked", paint);
}

// ---------- actions & events ----------
async function doAction(args) {
  try {
    const out = await call("action", args);
    if (out && out.done) {
      if (args.kind === "delete" && openEntryId === args.entryId) closeArticle();
      await reloadFeed(false);
      if (openEntryId) openArticle(openEntryId);
    }
  } catch (err) {
    if (err.code !== "forbidden") console.warn("action failed", err);
  }
}

$("btn-order").addEventListener("click", () => {
  prefs.order = prefs.order === "oldest" ? "newest" : "oldest";
  savePrefs();
  reloadFeed(false);
});
$("btn-surprise").addEventListener("click", () => {
  if (storyList.length < 2) return;
  let pick = openEntryId;
  while (pick === openEntryId) pick = storyList[Math.floor(Math.random() * storyList.length)].id;
  openArticle(pick);
});
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));
$("btn-load-more").addEventListener("click", () => reloadFeed(true));
$("btn-years").addEventListener("click", () => {
  openDrawer = openDrawer === "years" ? null : "years";
  renderDrawers();
});
$("btn-people-dir").addEventListener("click", () => {
  openDrawer = openDrawer === "people" ? null : "people";
  renderDrawers();
});

$("q").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); }
  else if (ev.key === "Escape") $("q").blur();
});
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
$("q-clear").addEventListener("click", () => setFilters({ q: "" }));
for (const b of $("sections").children) {
  b.addEventListener("click", () => setFilters({ type: b.dataset.type }));
}

document.addEventListener("keydown", (ev) => {
  if (ev.target instanceof HTMLInputElement || ev.target instanceof HTMLTextAreaElement || ev.target instanceof HTMLMediaElement) return;
  if (ev.key === "/") {
    ev.preventDefault();
    $("q").focus();
  } else if (ev.key === "Escape" && openEntryId) {
    ev.preventDefault();
    closeArticle();
  } else if (ev.key === "Escape" && openDrawer) {
    ev.preventDefault();
    openDrawer = null;
    renderDrawers();
  } else if (openEntryId && ev.key === "ArrowLeft") {
    const idx = storyList.findIndex((e) => e.id === openEntryId);
    if (idx > 0) { ev.preventDefault(); openArticle(storyList[idx - 1].id); }
  } else if (openEntryId && ev.key === "ArrowRight") {
    const idx = storyList.findIndex((e) => e.id === openEntryId);
    if (idx >= 0 && idx < storyList.length - 1) { ev.preventDefault(); openArticle(storyList[idx + 1].id); }
  }
});

on("changed", (m) => {
  if (session && m.archive && m.archive !== session.current_archive) return;
  reloadFeed(false);
  if (openEntryId) openArticle(openEntryId);
});

// ---------- start ----------
async function init() {
  try {
    caps = await call("capabilities");
    opSet = new Set(caps.ops || []);
    session = await call("session");
  } catch (err) {
    feedError = err;
    renderFrontPage(++feedToken);
    updateMasthead();
    return;
  }
  applyTokens(session.theme.mode, session.theme.tokens || {});
  const arch = (session.archives || []).find((a) => a.slug === session.current_archive);
  archTitle = arch ? arch.title : "Archive";
  $("btn-record").hidden = !caps.can.record;
  $("btn-new").hidden = !caps.can.new;
  try {
    if (opSet.has("people")) {
      const res = await call("people");
      peopleById = new Map((res.people || []).map((p) => [p.id, p]));
    }
  } catch (_) {}
  try {
    if (opSet.has("prefs.get")) {
      const v = (await call("prefs.get")).value;
      if (v && typeof v === "object" && (v.order === "oldest" || v.order === "newest")) prefs.order = v.order;
    }
  } catch (_) {}
  await reloadFeed(false);
}
init();
})();
