// Chronicle: a Sunday broadsheet newspaper theme for TimeStamp.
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
const TYPE_WORD = { text: "Dispatch", audio: "Voice Wire", photo: "Photo Desk", video: "Newsreel" };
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
  if (!s) return dayStr || "Undated Edition";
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
  if (year < 0) return "-" + String(Math.abs(year)).padStart(4, "0");
  return String(year).padStart(4, "0");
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
let peopleDrawerOpen = false;
let expandedLeadDay = false;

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
  if (typeof tokens.radius === "number") root.setProperty("--radius", Math.min(tokens.radius, 8) + "px");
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

// ---------- filter args ----------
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
  expandedLeadDay = false;
  reloadFeed(false);
}

// ---------- masthead & chrome ----------
function updateMasthead() {
  const clean = archTitle.trim() || "Archive";
  if (clean.length <= 28 && !/^the\s+/i.test(clean)) {
    $("masthead-kicker").textContent = "Archive Broadsheet";
    $("masthead-title").textContent = `The ${clean} Chronicle`;
  } else {
    $("masthead-kicker").textContent = "Chronicle · Archive Broadsheet";
    $("masthead-title").textContent = clean;
  }

  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest first" : "Newest first";
  $("ear-right-sub").textContent = prefs.order === "oldest" ? "Chronological" : "Latest first";
  if (session && session.display_name) {
    $("ear-right-val").textContent = session.display_name;
  } else {
    $("ear-right-val").textContent = "Sunday";
  }

  if (summaryAll && typeof summaryAll.total === "number") {
    $("ear-left-val").textContent = plural(summaryAll.total, "Dispatch", "Dispatches");
    const yrs = (summaryAll.years || []).map((y) => y.year).filter((y) => typeof y === "number");
    if (yrs.length) {
      const minY = Math.min(...yrs), maxY = Math.max(...yrs);
      $("ear-left-sub").textContent = minY === maxY ? String(minY) : `${minY}–${maxY}`;
    } else {
      $("ear-left-sub").textContent = hasAnyFilter() ? "Filtered view" : "Press ready";
    }
  } else {
    $("ear-left-val").textContent = loadedDays.length ? plural(storyList.length, "Story", "Stories") : "—";
    $("ear-left-sub").textContent = loadedDays.length ? plural(loadedDays.length, "edition", "editions") : "Archive";
  }

  if (loadedDays.length) {
    const topDay = loadedDays[0];
    $("dateline-text").textContent = `${editionDateLabel(topDay.date)} · ${plural(loadedDays.length, "Edition", "Editions")} Loaded`;
  } else if (feedError) {
    $("dateline-text").textContent = "Pressroom Unavailable";
  } else {
    $("dateline-text").textContent = hasAnyFilter() ? "No Matching Dispatches" : "Inaugural Edition";
  }

  $("btn-surprise").disabled = storyList.length < 2;
  $("colophon-text").textContent = `TimeStamp Chronicle · ${clean}` + (session && session.display_name ? ` · Kept by ${session.display_name}` : "");

  renderActiveFilters();
  renderYearStrip();
  renderPeopleDrawer();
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
    const tag = el("span", "filter-tag", it.label + " ");
    tag.appendChild(btn("✕", "", it.clear));
    bar.appendChild(tag);
  }
  bar.appendChild(btn("Clear all", "linkish", () => setFilters({ q: "", type: "", person: "", year: null })));
}

function renderYearStrip() {
  const strip = $("year-strip");
  clear(strip);
  const years = summaryAll && Array.isArray(summaryAll.years) ? summaryAll.years.slice() : [];
  if (years.length < 2) { strip.hidden = true; return; }
  years.sort((a, b) => prefs.order === "oldest" ? a.year - b.year : b.year - a.year);
  strip.hidden = false;
  const allBtn = btn("All years", filters.year === null ? "on" : "", () => setFilters({ year: null }));
  strip.appendChild(allBtn);
  for (const y of years) {
    const b = btn(`${y.year} (${y.count})`, filters.year === y.year ? "on" : "", () => {
      setFilters({ year: filters.year === y.year ? null : y.year });
    });
    strip.appendChild(b);
  }
}

function renderPeopleDrawer() {
  const drawer = $("people-drawer");
  const toggleBtn = $("btn-people-dir");
  toggleBtn.setAttribute("aria-expanded", String(peopleDrawerOpen));
  if (!peopleDrawerOpen) { drawer.hidden = true; return; }
  drawer.hidden = false;
  clear(drawer);
  const counts = new Map();
  if (summaryAll && Array.isArray(summaryAll.people)) {
    for (const row of summaryAll.people) counts.set(row.id, row.count);
  }
  const list = [...peopleById.values()]
    .map((p) => ({ p, count: counts.get(p.id) || 0, name: p.short_name || p.name }))
    .filter((x) => x.name)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
  if (!list.length) {
    drawer.appendChild(el("span", "muted-note", "No people are indexed in this archive yet."));
    return;
  }
  if (filters.person) {
    drawer.appendChild(btn("All subjects", "person-chip", () => { peopleDrawerOpen = false; setFilters({ person: "" }); }));
  }
  for (const item of list) {
    const b = btn("", "person-chip" + (filters.person === item.p.id ? " on" : ""), () => {
      peopleDrawerOpen = false;
      setFilters({ person: filters.person === item.p.id ? "" : item.p.id });
    });
    const dot = el("span", "person-dot");
    if (item.p.color) dot.style.background = item.p.color;
    b.appendChild(dot);
    b.appendChild(el("span", "person-chip-label", item.name));
    if (item.count) b.appendChild(el("span", "person-cnt", String(item.count)));
    drawer.appendChild(b);
  }
}

// ---------- loading feed ----------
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
  if (opSet.has("days")) {
    return call("days", args);
  }
  // Fallback when server lacks `days`: group a timeline page client-side by date.sort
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
    $("btn-load-more").textContent = "Printing…";
    try {
      const res = await fetchDaysPage(nextCursor);
      if (tok !== feedToken) return;
      const startLen = loadedDays.length;
      loadedDays.push(...(res.days || []));
      nextCursor = res.next_cursor || null;
      rebuildStoryList();
      appendEditionCards(loadedDays.slice(startLen), tok);
      updateEditionsFooter();
      updateMasthead();
    } catch (err) {
      if (tok !== feedToken) return;
      console.warn("load more failed", err);
    } finally {
      if (tok === feedToken) {
        loadingMore = false;
        $("btn-load-more").disabled = false;
        $("btn-load-more").textContent = "Load Earlier Editions";
      }
    }
    return;
  }

  revokeURLs(feedURLs);
  loadingMore = false;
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

// ---------- Front Page rendering ----------
function loadThumb(mediaId, size, imgEl, token, bucket, fallbackEl) {
  call("media", { mediaId, kind: "thumb", size })
    .then((b) => { if (token === feedToken) imgEl.src = trackURL(b, bucket); })
    .catch(() => {
      if (token === feedToken && fallbackEl && fallbackEl.parentNode) fallbackEl.remove();
    });
}

function renderFrontPage(tok) {
  const leadZone = $("lead-zone");
  const edZone = $("editions-zone");
  const edGrid = $("editions-grid");
  clear(leadZone);
  clear(edGrid);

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

  if (!loadedDays.length || !loadedDays[0].entries || !loadedDays[0].entries.length) {
    edZone.hidden = true;
    const filtered = hasAnyFilter();
    const box = el("div", "press-notice");
    box.appendChild(el("div", "notice-kicker", filtered ? "Morgue Search" : "Inaugural Edition — Press Ready"));
    box.appendChild(el("h2", "", filtered ? "No Dispatches Found" : "Your Broadsheet Awaits"));
    box.appendChild(el("p", "", filtered ? "No stories match your current section, subject, year, or search query." : "File your first written dispatch, photo, or voice recording to set the front page."));
    const acts = el("div", "notice-actions");
    if (filtered) {
      acts.appendChild(btn("Clear All Filters", "press-btn accent", () => setFilters({ q: "", type: "", person: "", year: null })));
    } else {
      if (caps.can.record) acts.appendChild(btn("● Record First Dispatch", "press-btn accent", () => doAction({ kind: "record" })));
      if (caps.can.new) acts.appendChild(btn("+ File First Story", "press-btn", () => doAction({ kind: "new" })));
    }
    box.appendChild(acts);
    leadZone.appendChild(box);
    return;
  }

  const leadDay = loadedDays[0];
  const leadEntry = leadDay.entries[0];
  const grid = el("div", "lead-grid");

  // Left: Banner Lead Story + Also in This Edition
  const main = el("div", "lead-main");
  const kick = el("div", "story-kicker");
  kick.appendChild(el("span", "", TYPE_WORD[leadEntry.type] || String(leadEntry.type || "Dispatch")));
  kick.appendChild(el("span", "muted-kicker", editionDateLabel(leadDay.date)));
  if (leadDay.count > 1) kick.appendChild(el("span", "muted-kicker", plural(leadDay.count, "dispatch", "dispatches")));
  main.appendChild(kick);

  const hBtn = btn("", "lead-headline-btn", () => openArticle(leadEntry.id));
  hBtn.appendChild(el("h2", "lead-headline", leadEntry.title || dateText(leadEntry.date)));
  main.appendChild(hBtn);

  const by = el("div", "lead-byline");
  if (leadEntry.owner && leadEntry.owner.display_name) by.appendChild(el("span", "", `By ${leadEntry.owner.display_name}`));
  if (leadEntry.place) by.appendChild(el("span", "", leadEntry.place));
  if (leadEntry.filed_by_agent) by.appendChild(el("span", "", "Filed by agent"));
  if (leadEntry.seal === "verified") by.appendChild(el("span", "", "◆ Sealed"));
  main.appendChild(by);

  const leadPhoto = primaryPhoto(leadEntry);
  if (leadPhoto) {
    const fig = el("figure", "news-photo");
    const img = el("img");
    img.alt = leadEntry.title || "Lead photograph";
    img.addEventListener("click", () => openArticle(leadEntry.id));
    fig.appendChild(img);
    const cap = el("figcaption");
    cap.appendChild(el("span", "", leadEntry.place || dateText(leadEntry.date)));
    cap.appendChild(el("span", "", leadEntry.owner && leadEntry.owner.display_name ? `Photo: ${leadEntry.owner.display_name}` : "Archive Photo"));
    fig.appendChild(cap);
    main.appendChild(fig);
    loadThumb(leadPhoto.id, 1080, img, tok, feedURLs, fig);
  }

  if (leadEntry.excerpt) {
    const cls = "lead-body"
      + (leadEntry.excerpt.length >= 140 ? " dropcap" : "")
      + (leadEntry.excerpt.length > 180 ? " multicol" : "");
    main.appendChild(el("p", cls, leadEntry.excerpt));
  }
  const actRow = el("div", "lead-actions-row");
  actRow.appendChild(btn("Read Full Dispatch →", "read-more-link", () => openArticle(leadEntry.id)));
  if (leadEntry.people && leadEntry.people.length) {
    const firstP = leadEntry.people.map((id) => ({ id, name: personName(id) })).filter((x) => x.name).slice(0, 3);
    for (const p of firstP) {
      actRow.appendChild(btn(p.name, "person-chip", () => setFilters({ person: p.id })));
    }
  }
  main.appendChild(actRow);

  // Also in This Edition
  const siblings = leadDay.entries.slice(1);
  if (siblings.length || leadDay.count > leadDay.entries.length) {
    const sh = el("div", "subhead-bar");
    sh.appendChild(el("span", "", "Also in This Edition"));
    sh.appendChild(el("span", "", shortDayLabel(leadDay.date)));
    main.appendChild(sh);

    const listWrap = el("div", "also-list");
    for (const s of siblings) listWrap.appendChild(makeAlsoItem(s));
    main.appendChild(listWrap);

    if (leadDay.count > leadDay.entries.length && !expandedLeadDay) {
      const wrap = el("div", "also-expand-wrap");
      const moreBtn = btn(`View all ${leadDay.count} dispatches from ${shortDayLabel(leadDay.date)}`, "press-btn subtle", async () => {
        moreBtn.disabled = true;
        moreBtn.textContent = "Loading edition…";
        try {
          const res = await call("timeline", {
            ...baseFilterArgs(false),
            from: leadDay.date,
            to: leadDay.date,
            order: prefs.order,
            limit: Math.min(200, (caps.limits && caps.limits.timeline_max_limit) || 200),
          });
          if (tok !== feedToken) return;
          expandedLeadDay = true;
          clear(listWrap);
          const rest = (res.entries || []).filter((x) => x.id !== leadEntry.id);
          for (const item of rest) listWrap.appendChild(makeAlsoItem(item));
          wrap.remove();
        } catch (_) {
          moreBtn.disabled = false;
          moreBtn.textContent = `Retry loading ${shortDayLabel(leadDay.date)}`;
        }
      });
      wrap.appendChild(moreBtn);
      main.appendChild(wrap);
    }
  }
  grid.appendChild(main);

  // Right rail: Daily Wire + Proof Strip + Subjects
  const rail = el("aside", "lead-rail");
  const wireDay = (leadDay.world && leadDay.world.length)
    ? leadDay
    : loadedDays.find((d) => d.world && d.world.length);
  if (wireDay && wireDay.world.length) {
    const wb = el("div", "wire-box");
    const mast = el("div", "wire-mast");
    mast.appendChild(el("span", "wire-title", "The Daily Wire"));
    mast.appendChild(el("span", "wire-date", shortDayLabel(wireDay.date)));
    wb.appendChild(mast);
    for (const w of wireDay.world.slice(0, 5)) {
      const wi = el("div", "wire-item");
      const k = [w.topic, w.source].filter(Boolean).join(" · ");
      if (k) wi.appendChild(el("div", "wire-kicker", k));
      wi.appendChild(el("div", "wire-head", w.headline));
      if (w.summary) wi.appendChild(el("div", "wire-sum", w.summary));
      if (w.source_url) wi.appendChild(btn("Read source ↗", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      wb.appendChild(wi);
    }
    rail.appendChild(wb);
  }

  const photos = (leadDay.photos || []).slice(0, 6);
  if (photos.length > 1) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Photo Proof Strip"));
    const strip = el("div", "proof-strip");
    for (const ph of photos) {
      const b = btn("", "proof-btn", () => openArticle(ph.entry_id));
      const img = el("img");
      img.alt = "Edition photo";
      b.appendChild(img);
      strip.appendChild(b);
      loadThumb(ph.media_id, 400, img, tok, feedURLs, b);
    }
    sec.appendChild(strip);
    rail.appendChild(sec);
  }

  const topSubjects = buildTopSubjects(8);
  if (topSubjects.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Subjects in the News"));
    const wrap = el("div", "subjects-list");
    for (const s of topSubjects) {
      const b = btn("", "person-chip" + (filters.person === s.id ? " on" : ""), () => {
        setFilters({ person: filters.person === s.id ? "" : s.id });
      });
      const dot = el("span", "person-dot");
      if (s.p && s.p.color) dot.style.background = s.p.color;
      b.appendChild(dot);
      b.appendChild(el("span", "person-chip-label", s.name));
      b.appendChild(el("span", "person-cnt", String(s.count)));
      wrap.appendChild(b);
    }
    sec.appendChild(wrap);
    rail.appendChild(sec);
  }

  if (rail.children.length) {
    grid.appendChild(rail);
  } else {
    grid.classList.add("no-rail");
  }
  leadZone.appendChild(grid);

  // Earlier / Archived Editions
  if (loadedDays.length > 1) {
    edZone.hidden = false;
    appendEditionCards(loadedDays.slice(1), tok);
    updateEditionsFooter();
  } else {
    edZone.hidden = true;
  }
}

function makeAlsoItem(entry) {
  const b = btn("", "also-item", () => openArticle(entry.id));
  b.appendChild(el("span", "also-kicker", TYPE_WORD[entry.type] || String(entry.type || "Dispatch")));
  b.appendChild(el("span", "also-title", entry.title || dateText(entry.date)));
  if (entry.excerpt) b.appendChild(el("span", "also-excerpt", entry.excerpt));
  return b;
}

function buildTopSubjects(limit) {
  if (!summaryAll || !Array.isArray(summaryAll.people)) return [];
  return summaryAll.people
    .map((r) => ({ id: r.id, count: r.count, p: personOf(r.id), name: personName(r.id) }))
    .filter((x) => x.name)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
    .slice(0, limit);
}

function appendEditionCards(days, tok) {
  const grid = $("editions-grid");
  for (const d of days) {
    if (!d.entries || !d.entries.length) continue;
    const card = el("article", "edition-card");
    const head = el("div", "ed-head");
    head.appendChild(el("span", "ed-date", shortDayLabel(d.date)));
    head.appendChild(el("span", "ed-count", plural(d.count || d.entries.length, "story", "stories")));
    card.appendChild(head);

    const lead = d.entries[0];
    const thumb = (d.photos && d.photos[0]) || null;
    if (thumb) {
      const box = el("div", "ed-thumb");
      const img = el("img");
      img.alt = lead.title || "Edition photo";
      box.appendChild(img);
      box.addEventListener("click", () => openArticle(thumb.entry_id || lead.id));
      card.appendChild(box);
      loadThumb(thumb.media_id, 400, img, tok, feedURLs, box);
    }

    const lb = btn("", "ed-lead-btn", () => openArticle(lead.id));
    lb.appendChild(el("h3", "ed-title", lead.title || dateText(lead.date)));
    card.appendChild(lb);

    if (lead.excerpt) card.appendChild(el("p", "ed-excerpt", lead.excerpt));

    const extras = d.entries.slice(1, 5);
    if (extras.length) {
      const ul = el("ul", "ed-more-list");
      for (const ex of extras) {
        const li = el("li");
        li.appendChild(btn(ex.title || dateText(ex.date), "ed-more-btn", () => openArticle(ex.id)));
        ul.appendChild(li);
      }
      card.appendChild(ul);
    }

    if (d.world && d.world.length) {
      const wt = el("div", "ed-wire-teaser");
      wt.appendChild(el("strong", "", "Wire: "));
      wt.appendChild(document.createTextNode(d.world[0].headline));
      card.appendChild(wt);
    }
    grid.appendChild(card);
  }
}

function updateEditionsFooter() {
  const edCount = Math.max(0, loadedDays.length - 1);
  $("editions-banner-title").textContent = hasAnyFilter() ? "Matching Editions" : "Archived Editions";
  $("editions-banner-count").textContent = plural(edCount, "edition", "editions");
  $("editions-more").hidden = !nextCursor;
}

// ---------- Full-Sheet Article View ----------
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
  revokeURLs(articleURLs);
  for (const m of document.querySelectorAll("audio, video")) m.pause();

  $("front-page").hidden = true;
  const view = $("article-view");
  view.hidden = false;
  clear(view);
  window.scrollTo(0, 0);

  // Top nav bar
  const nav = el("div", "article-nav");
  nav.appendChild(btn("← Back to Front Page", "press-btn", closeArticle));
  const navRight = el("div", "article-nav-group");
  const idx = storyList.findIndex((e) => e.id === entryId);
  const prevBtn = btn("← Prev", "press-btn subtle", () => { if (idx > 0) openArticle(storyList[idx - 1].id); });
  prevBtn.disabled = idx <= 0;
  const nextBtn = btn("Next →", "press-btn subtle", () => { if (idx >= 0 && idx < storyList.length - 1) openArticle(storyList[idx + 1].id); });
  nextBtn.disabled = idx < 0 || idx >= storyList.length - 1;
  navRight.appendChild(prevBtn);
  navRight.appendChild(nextBtn);
  navRight.appendChild(btn("Reader", "press-btn subtle", () => call("open_reader", { entryId }).catch(() => {})));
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

  // Article header
  const header = el("header", "article-header");
  const kick = el("div", "story-kicker");
  kick.appendChild(el("span", "", TYPE_WORD[ent.type] || String(ent.type || "Dispatch")));
  kick.appendChild(el("span", "muted-kicker", dateText(ent.date)));
  header.appendChild(kick);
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
  meta.appendChild(el("span", "seal-stamp" + (sl.status === "verified" ? " ok" : ""), sealText));
  header.appendChild(meta);
  view.appendChild(header);

  const grid = el("div", "article-grid");
  const bodyCol = el("div", "article-body-col");
  const railCol = el("aside", "article-rail-col");

  // Media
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

  // Right rail: World That Day
  if (ent.world && ent.world.length) {
    const wb = el("div", "wire-box");
    const mast = el("div", "wire-mast");
    mast.appendChild(el("span", "wire-title", "The World That Day"));
    mast.appendChild(el("span", "wire-date", ent.date && ent.date.sort ? shortDayLabel(ent.date.sort) : ""));
    wb.appendChild(mast);
    const pins = new Set(ent.world_pins || []);
    const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    for (const w of sorted) {
      const wi = el("div", "wire-item");
      const k = [pins.has(w.id) ? "◆ Pinned" : null, w.topic, w.source].filter(Boolean).join(" · ");
      if (k) wi.appendChild(el("div", "wire-kicker", k));
      wi.appendChild(el("div", "wire-head", w.headline));
      if (w.summary) wi.appendChild(el("div", "wire-sum", w.summary));
      if (w.source_url) wi.appendChild(btn("Read source ↗", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      wb.appendChild(wi);
    }
    railCol.appendChild(wb);
  }

  // Also on This Day slot (async via `day`)
  const sibSlot = el("div");
  railCol.appendChild(sibSlot);
  if (opSet.has("day") && ent.date && ent.date.sort) {
    call("day", { date: ent.date.sort }).then((res) => {
      if (tok !== articleToken) return;
      const others = (res.entries || []).filter((x) => x.id !== ent.id);
      if (!others.length) return;
      const sec = el("div", "rail-sec");
      sec.appendChild(el("h3", "", "Also on This Day"));
      const list = el("div", "sibling-list");
      for (const o of others.slice(0, 6)) {
        const b = btn("", "sibling-btn", () => openArticle(o.id));
        b.appendChild(el("div", "sibling-kicker", TYPE_WORD[o.type] || String(o.type || "Dispatch")));
        b.appendChild(el("div", "sibling-title", o.title || dateText(o.date)));
        list.appendChild(b);
      }
      sec.appendChild(list);
      sibSlot.appendChild(sec);
    }).catch(() => {});
  }

  const tagged = (ent.people || []).filter((id) => personName(id));
  if (tagged.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Subjects Mentioned"));
    const wrap = el("div", "subjects-list");
    for (const id of tagged) {
      const p = personOf(id);
      const b = btn("", "person-chip", () => setFilters({ person: id }));
      const dot = el("span", "person-dot");
      if (p && p.color) dot.style.background = p.color;
      b.appendChild(dot);
      b.appendChild(el("span", "person-chip-label", personName(id)));
      wrap.appendChild(b);
    }
    sec.appendChild(wrap);
    railCol.appendChild(sec);
  }

  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Sources"));
    for (const x of srcs) {
      const d = el("div");
      d.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
      sec.appendChild(d);
    }
    railCol.appendChild(sec);
  }

  const actSec = el("div", "rail-sec");
  actSec.appendChild(el("h3", "", "Pressroom Actions"));
  const acts = el("div", "pressroom-actions");
  if (ent.can && ent.can.edit) acts.appendChild(btn("Edit", "press-btn", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) acts.appendChild(btn("Share", "press-btn", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date && ent.date.sort && ent.date.precision === "exact") {
    acts.appendChild(btn("+ Add to This Day", "press-btn", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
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
  while (pick === openEntryId) {
    pick = storyList[Math.floor(Math.random() * storyList.length)].id;
  }
  openArticle(pick);
});
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));
$("btn-load-more").addEventListener("click", () => reloadFeed(true));
$("btn-people-dir").addEventListener("click", () => {
  peopleDrawerOpen = !peopleDrawerOpen;
  renderPeopleDrawer();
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
  } else if (ev.key === "Escape" && peopleDrawerOpen) {
    ev.preventDefault();
    peopleDrawerOpen = false;
    renderPeopleDrawer();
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
      if (v && typeof v === "object" && (v.order === "oldest" || v.order === "newest")) {
        prefs.order = v.order;
      }
    }
  } catch (_) {}
  await reloadFeed(false);
}
init();
})();
