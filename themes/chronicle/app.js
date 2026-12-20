// Chronicle v0.3: an asymmetric broadsheet organized into chronological Issues.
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
const TYPE_WORD = { text: "Dispatch", audio: "Voice", photo: "Photo", video: "Film" };
const VIS_WORD = { private: "Private", family: "Shared with archive", after_death: "After death", public: "Public" };
const ISSUE_MODES = ["auto", "year", "month"];
const ISSUE_MODE_LABEL = { auto: "Auto ▾", year: "Year ▾", month: "Month ▾" };
const A1_CAPACITY = 9;
const INSIDE_PAGE_SIZE = 8;
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

function formatTagTitle(raw) {
  const cleaned = String(raw || "").trim().replace(/[-_]+/g, " ").replace(/\s+/g, " ");
  if (!cleaned) return "General";
  return cleaned.replace(/\b[a-z]/g, (ch) => ch.toUpperCase());
}
function normTag(raw) {
  return String(raw || "").trim().toLowerCase();
}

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
function shortDayLabel(dayStr) {
  const s = parts(dayStr);
  if (!s) return dayStr || "Undated";
  return `${MONTHS_SHORT[s.m]} ${s.d}, ${s.y}`;
}
function dayYearStr(year) {
  return year < 0 ? "-" + String(Math.abs(year)).padStart(4, "0") : String(year).padStart(4, "0");
}
function displayablePhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo" && m.has_thumb) || null;
}

// ---------- state ----------
let caps = { can: {}, ops: [], features: {}, limits: {} };
let opSet = new Set();
let session = null;
let archTitle = "Archive";
let peopleById = new Map();
let filters = { q: "", type: "", person: "", year: null };
let prefs = { order: "newest", issueMode: "auto" };
let summaryAll = null;
let loadedDays = [];
let dayByDate = new Map();
let issues = [];
let issueIdx = 0;
let pageIdx = 0;
let autoPickIssue = true;
let nextCursor = null;
let openEntryId = null;
let feedToken = 0;
let sheetToken = 0;
let articleToken = 0;
let sheetURLs = [];
let articleURLs = [];
let feedError = null;
let loadingMore = false;
let openDrawer = null; // "issues" | "people" | null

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
  issueIdx = 0;
  pageIdx = 0;
  autoPickIssue = true;
  reloadFeed(false);
}

// ---------- Issue bucketing & content-driven editorial scoring ----------
function scoreStory(entry) {
  let score = 0;
  if (displayablePhoto(entry)) score += 45;
  const exLen = (entry.excerpt || "").length;
  score += Math.min(30, Math.floor(exLen / 8));
  if (entry.type === "text" && exLen >= 100) score += 10;
  const hasReadyTranscript = Array.isArray(entry.media) && entry.media.some((m) => m.transcript === "ready");
  if (hasReadyTranscript) score += 18;
  const d = entry.date && entry.date.sort ? dayByDate.get(entry.date.sort) : null;
  if (d) {
    if ((d.count || (d.entries && d.entries.length) || 0) > 1) score += 10;
    if (d.world && d.world.length) score += 12;
  }
  score += Math.min(16, (entry.people || []).length * 4);
  if (entry.seal === "verified") score += 4;
  return score;
}

function makeIssue(key, title, subtitle, sortKey) {
  return {
    key, title, subtitle, sortKey,
    entries: [],
    ranked: [],
    world: [],
    worldKeys: new Set(),
    peopleCounts: new Map(),
    pages: [],
    sectionIndex: [],
  };
}

function addEntryToIssue(iss, entry) {
  iss.entries.push(entry);
  for (const pid of entry.people || []) {
    iss.peopleCounts.set(pid, (iss.peopleCounts.get(pid) || 0) + 1);
  }
  const d = entry.date && entry.date.sort ? dayByDate.get(entry.date.sort) : null;
  if (d && Array.isArray(d.world)) {
    for (const w of d.world) {
      const wk = w.id || `${d.date}:${w.headline}`;
      if (!iss.worldKeys.has(wk)) {
        iss.worldKeys.add(wk);
        iss.world.push({ w, date: d.date });
      }
    }
  }
}

function pushPaginatedSection(iss, letter, title, items) {
  const total = items.length;
  if (!total) return;
  const pageCount = Math.ceil(total / INSIDE_PAGE_SIZE);
  const firstIdx = iss.pages.length;
  for (let p = 0; p < pageCount; p++) {
    const slice = items.slice(p * INSIDE_PAGE_SIZE, (p + 1) * INSIDE_PAGE_SIZE);
    iss.pages.push({
      code: `${letter}${p + 1}`,
      section: letter,
      title,
      kind: "section",
      items: slice,
      sectionTotal: total,
      sectionPage: p + 1,
      sectionPageCount: pageCount,
    });
  }
  iss.sectionIndex.push({
    letter,
    code: `${letter}1`,
    title,
    count: total,
    pageIdx: firstIdx,
  });
}

function finalizeIssue(iss) {
  iss.entries.sort((a, b) => {
    const sa = (a.date && a.date.sort) || "";
    const sb = (b.date && b.date.sort) || "";
    return prefs.order === "oldest" ? sa.localeCompare(sb) : sb.localeCompare(sa);
  });
  iss.ranked = iss.entries.slice().sort((a, b) => {
    const diff = scoreStory(b) - scoreStory(a);
    if (diff !== 0) return diff;
    const sa = (a.date && a.date.sort) || "";
    const sb = (b.date && b.date.sort) || "";
    return prefs.order === "oldest" ? sa.localeCompare(sb) : sb.localeCompare(sa);
  });

  const frontItems = iss.ranked.slice(0, A1_CAPACITY);
  const frontIds = new Set(frontItems.map((e) => e.id));
  iss.pages = [{
    code: "A1",
    section: "A",
    title: "Front Page",
    kind: "front",
    items: frontItems,
    sectionTotal: iss.ranked.length,
    sectionPage: 1,
    sectionPageCount: 1,
  }];
  iss.sectionIndex = [{
    letter: "A",
    code: "A1",
    title: "Front Page",
    count: iss.ranked.length,
    pageIdx: 0,
  }];

  if (iss.ranked.length >= 4) {
    // Case 1: Tag-driven theme sections (B1, C1, D1…) once entries have tags
    const tagCounts = new Map();
    const tagDisplay = new Map();
    for (const e of iss.ranked) {
      const seenTags = new Set();
      for (const raw of e.tags || []) {
        const key = normTag(raw);
        if (!key || seenTags.has(key)) continue;
        seenTags.add(key);
        tagCounts.set(key, (tagCounts.get(key) || 0) + 1);
        if (!tagDisplay.has(key)) tagDisplay.set(key, formatTagTitle(raw));
      }
    }

    if (tagCounts.size > 0) {
      const topTags = [...tagCounts.entries()]
        .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
        .slice(0, 5)
        .map(([k]) => k);
      const buckets = new Map(topTags.map((k) => [k, []]));
      const leftover = [];

      for (const e of iss.ranked) {
        const entryTagKeys = (e.tags || []).map(normTag);
        const match = topTags.find((tk) => entryTagKeys.includes(tk));
        if (match) buckets.get(match).push(e);
        else if (!frontIds.has(e.id)) leftover.push(e);
      }

      let codeChar = 66; // 'B'
      for (const tk of topTags) {
        const items = buckets.get(tk);
        if (items && items.length) {
          pushPaginatedSection(iss, String.fromCharCode(codeChar++), tagDisplay.get(tk), items);
        }
      }
      if (leftover.length) {
        pushPaginatedSection(iss, String.fromCharCode(codeChar), "More Dispatches", leftover);
      }
    } else {
      // Case 2: No tags yet — group into newspaper desks if 2+ distinct desks exist,
      // else paginate overflow cleanly as A2, A3…
      const desks = [
        { title: "Dispatches", items: iss.ranked.filter((e) => e.type === "text" || !["photo", "audio", "video"].includes(e.type)) },
        { title: "Photo Desk", items: iss.ranked.filter((e) => e.type === "photo") },
        { title: "Voice & Film", items: iss.ranked.filter((e) => e.type === "audio" || e.type === "video") },
      ].filter((d) => d.items.length > 0);

      if (desks.length >= 2) {
        let codeChar = 66; // 'B'
        for (const d of desks) {
          pushPaginatedSection(iss, String.fromCharCode(codeChar++), d.title, d.items);
        }
      } else if (iss.ranked.length > A1_CAPACITY) {
        const rest = iss.ranked.slice(A1_CAPACITY);
        const pageCount = Math.ceil(rest.length / INSIDE_PAGE_SIZE);
        for (let p = 0; p < pageCount; p++) {
          iss.pages.push({
            code: `A${p + 2}`,
            section: "A",
            title: "Continued",
            kind: "section",
            items: rest.slice(p * INSIDE_PAGE_SIZE, (p + 1) * INSIDE_PAGE_SIZE),
            sectionTotal: rest.length,
            sectionPage: p + 1,
            sectionPageCount: pageCount,
          });
        }
        iss.sectionIndex.push({
          letter: "A",
          code: "A2",
          title: "Continued",
          count: rest.length,
          pageIdx: 1,
        });
      }
    }
  }
  return iss;
}

function buildIssues() {
  const seen = new Set();
  const allEntries = [];
  dayByDate = new Map();
  for (const d of loadedDays) {
    if (d.date) dayByDate.set(d.date, d);
    for (const e of d.entries || []) {
      if (!seen.has(e.id)) {
        seen.add(e.id);
        allEntries.push(e);
      }
    }
  }

  const byKey = new Map();
  const getOrMake = (key, title, subtitle, sortKey) => {
    if (!byKey.has(key)) byKey.set(key, makeIssue(key, title, subtitle, sortKey));
    return byKey.get(key);
  };

  if (prefs.issueMode === "month") {
    for (const e of allEntries) {
      const p = parts(e.date && e.date.sort);
      if (!p) {
        addEntryToIssue(getOrMake("undated", "Undated Supplement", "Without date", -999999), e);
      } else {
        const key = `${dayYearStr(p.y)}-${String(p.m + 1).padStart(2, "0")}`;
        addEntryToIssue(getOrMake(key, `${MONTHS[p.m]} ${p.y} Edition`, "Monthly Issue", p.y * 100 + (p.m + 1)), e);
      }
    }
  } else if (prefs.issueMode === "year") {
    for (const e of allEntries) {
      const p = parts(e.date && e.date.sort);
      if (!p) {
        addEntryToIssue(getOrMake("undated", "Undated Supplement", "Without date", -999999), e);
      } else {
        const key = `y-${dayYearStr(p.y)}`;
        addEntryToIssue(getOrMake(key, `${p.y} Annual Edition`, "Year in Review", p.y * 100), e);
      }
    }
  } else {
    // Auto mode: busy months (>= 6) -> Monthly; moderate years (>= 3) -> Annual; sparse years -> Decade
    const byYear = new Map();
    const undated = [];
    for (const e of allEntries) {
      const p = parts(e.date && e.date.sort);
      if (!p) undated.push(e);
      else {
        if (!byYear.has(p.y)) byYear.set(p.y, []);
        byYear.get(p.y).push({ e, p });
      }
    }

    for (const [y, rows] of byYear.entries()) {
      const byMonth = new Map();
      for (const r of rows) {
        if (!byMonth.has(r.p.m)) byMonth.set(r.p.m, []);
        byMonth.get(r.p.m).push(r);
      }
      const leftover = [];
      for (const [m, mRows] of byMonth.entries()) {
        if (mRows.length >= 6) {
          const iss = getOrMake(
            `m-${dayYearStr(y)}-${String(m + 1).padStart(2, "0")}`,
            `${MONTHS[m]} ${y} Edition`,
            "Monthly Issue",
            y * 100 + (m + 1)
          );
          for (const r of mRows) addEntryToIssue(iss, r.e);
        } else {
          leftover.push(...mRows);
        }
      }
      if (leftover.length >= 3) {
        const iss = getOrMake(`y-${dayYearStr(y)}`, `${y} Edition`, "Annual Issue", y * 100);
        for (const r of leftover) addEntryToIssue(iss, r.e);
      } else if (leftover.length > 0) {
        const dec = Math.floor(y / 10) * 10;
        const label = dec >= 1000 ? `The ${dec}s Edition` : `${dec}–${dec + 9} Edition`;
        const iss = getOrMake(`d-${dayYearStr(dec)}`, label, "Decade Issue", dec * 100 + 50);
        for (const r of leftover) addEntryToIssue(iss, r.e);
      }
    }
    if (undated.length) {
      const iss = getOrMake("undated", "Undated Supplement", "Without date", -999999);
      for (const e of undated) addEntryToIssue(iss, e);
    }
  }

  issues = [...byKey.values()].map(finalizeIssue);
  issues.sort((a, b) => prefs.order === "oldest" ? a.sortKey - b.sortKey : b.sortKey - a.sortKey);

  // On initial unfiltered load in Auto mode, land on the newest/first rich
  // multi-story issue (>= 4 stories, else >= 3, else largest) so page one
  // isn't a lone stub when the latest decade only has one entry.
  if (autoPickIssue && issues.length > 1) {
    autoPickIssue = false;
    let pick = issues.findIndex((i) => i.entries.length >= 4);
    if (pick < 0) pick = issues.findIndex((i) => i.entries.length >= 3);
    if (pick < 0) pick = 0;
    issueIdx = pick;
    pageIdx = 0;
  } else {
    autoPickIssue = false;
    if (issueIdx >= issues.length) issueIdx = Math.max(0, issues.length - 1);
    if (issues.length && pageIdx >= issues[issueIdx].pages.length) pageIdx = 0;
  }
}

function currentIssue() {
  return issues[issueIdx] || null;
}

// ---------- loading ----------
async function fetchDaysPage(cursor) {
  const args = { order: prefs.order, limit: 50, preview: 50, ...baseFilterArgs(true) };
  if (cursor) args.cursor = cursor;
  if (opSet.has("days")) return call("days", args);

  const tlArgs = { order: prefs.order, limit: 200, ...baseFilterArgs(true) };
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
  }
  return { days: ordered, next_cursor: page.next_cursor };
}

async function reloadFeed(append) {
  const tok = ++feedToken;
  feedError = null;
  if (append) {
    if (!nextCursor || loadingMore) return;
    loadingMore = true;
    const prevKey = currentIssue() ? currentIssue().key : null;
    try {
      const res = await fetchDaysPage(nextCursor);
      if (tok !== feedToken) return;
      loadedDays.push(...(res.days || []));
      nextCursor = res.next_cursor || null;
      buildIssues();
      if (prevKey) {
        const found = issues.findIndex((i) => i.key === prevKey);
        if (found >= 0) issueIdx = found;
      }
      updateChrome();
      renderDrawers();
    } catch (err) {
      if (tok !== feedToken) return;
      console.warn("load more issues failed", err);
    } finally {
      if (tok === feedToken) loadingMore = false;
    }
    return;
  }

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
    issues = [];
    nextCursor = null;
    renderCurrentSheet();
    updateChrome();
    return;
  }

  loadedDays = (resDays && resDays.days) || [];
  nextCursor = (resDays && resDays.next_cursor) || null;
  buildIssues();
  renderCurrentSheet();
  updateChrome();
}

// ---------- navigation ----------
function goToIssue(idx, pIdx, slideDir) {
  if (!issues.length) return;
  autoPickIssue = false;
  const clampedIdx = Math.max(0, Math.min(issues.length - 1, idx));
  const clampedPage = Math.max(0, Math.min(issues[clampedIdx].pages.length - 1, pIdx || 0));
  let dir = slideDir || null;
  if (!dir) {
    if (clampedIdx > issueIdx || (clampedIdx === issueIdx && clampedPage > pageIdx)) dir = "next";
    else if (clampedIdx < issueIdx || (clampedIdx === issueIdx && clampedPage < pageIdx)) dir = "prev";
  }
  issueIdx = clampedIdx;
  pageIdx = clampedPage;
  openDrawer = null;
  if (openEntryId) closeArticle();
  window.scrollTo(0, 0);
  renderCurrentSheet(dir);
  updateChrome();
}

function stepPrev() {
  const iss = currentIssue();
  if (!iss) return;
  if (pageIdx > 0) goToIssue(issueIdx, pageIdx - 1, "prev");
  else if (issueIdx > 0) goToIssue(issueIdx - 1, issues[issueIdx - 1].pages.length - 1, "prev");
}

function stepNext() {
  const iss = currentIssue();
  if (!iss) return;
  if (pageIdx < iss.pages.length - 1) goToIssue(issueIdx, pageIdx + 1, "next");
  else if (issueIdx < issues.length - 1) goToIssue(issueIdx + 1, 0, "next");
}

// ---------- chrome & drawers ----------
function updateChrome() {
  const clean = archTitle.trim() || "Archive";
  if (clean.length <= 28 && !/^the\s+/i.test(clean)) {
    $("masthead-kicker").textContent = "Chronicle Archive Press";
    $("masthead-title").textContent = `The ${clean} Chronicle`;
  } else {
    $("masthead-kicker").textContent = "Chronicle · Archive Broadsheet";
    $("masthead-title").textContent = clean;
  }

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
    const total = issues.reduce((acc, i) => acc + i.entries.length, 0);
    $("ear-left-val").textContent = total ? plural(total, "Story", "Stories") : "Press Ready";
    $("ear-left-sub").textContent = issues.length ? plural(issues.length, "issue", "issues") : "Archive";
  }

  const iss = currentIssue();
  if (iss) {
    $("ear-right-val").textContent = session && session.display_name ? session.display_name : iss.subtitle;
    $("ear-right-sub").textContent = `Issue ${issueIdx + 1} of ${issues.length}` + (nextCursor ? "+" : "");
    $("issue-title-btn").textContent = `${iss.title} · ${plural(iss.entries.length, "story", "stories")} ▾`;
    $("issue-title-btn").disabled = false;
  } else if (feedError) {
    $("ear-right-val").textContent = "Offline";
    $("ear-right-sub").textContent = "Press halted";
    $("issue-title-btn").textContent = "Archive Unavailable";
    $("issue-title-btn").disabled = true;
  } else {
    $("ear-right-val").textContent = session && session.display_name ? session.display_name : "Vol. I";
    $("ear-right-sub").textContent = hasAnyFilter() ? "No matches" : "Press ready";
    $("issue-title-btn").textContent = hasAnyFilter() ? "No Matching Issues" : "Inaugural Issue";
    $("issue-title-btn").disabled = true;
  }

  $("btn-prev-issue").disabled = issueIdx <= 0;
  $("btn-next-issue").disabled = issueIdx >= issues.length - 1;
  $("btn-issue-mode").textContent = ISSUE_MODE_LABEL[prefs.issueMode] || "Auto ▾";
  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest ▾" : "Newest ▾";

  // Page tabs (A1, B1 · Travel, C1 · Family, …)
  const pt = $("page-tabs");
  clear(pt);
  if (iss && iss.pages.length > 1) {
    pt.hidden = false;
    const compact = iss.pages.length > 4;
    iss.pages.forEach((pg, p) => {
      const label = (!compact && pg.kind === "section" && pg.sectionPage === 1)
        ? `${pg.code} · ${pg.title}`
        : pg.code;
      const b = btn(label, "page-tab" + (p === pageIdx ? " on" : ""), () => goToIssue(issueIdx, p));
      b.title = `${pg.code} · ${pg.title}`;
      pt.appendChild(b);
    });
  } else {
    pt.hidden = true;
  }

  // Bottom pager bar
  const pb = $("pager-bar");
  if (iss && (iss.pages.length > 1 || issues.length > 1)) {
    pb.hidden = false;
    const curPg = iss.pages[pageIdx] || iss.pages[0];
    const prevBtn = $("pager-prev");
    const nextBtn = $("pager-next");
    if (pageIdx > 0) {
      const prevPg = iss.pages[pageIdx - 1];
      prevBtn.disabled = false;
      prevBtn.textContent = prevPg.kind === "front" ? `← ${prevPg.code} Front Page` : `← ${prevPg.code} ${prevPg.title}`;
    } else if (issueIdx > 0) {
      prevBtn.disabled = false;
      prevBtn.textContent = `← ${issues[issueIdx - 1].title}`;
    } else {
      prevBtn.disabled = true;
      prevBtn.textContent = "← Start";
    }
    if (pageIdx < iss.pages.length - 1) {
      const nextPg = iss.pages[pageIdx + 1];
      nextBtn.disabled = false;
      nextBtn.textContent = `${nextPg.code} ${nextPg.title} →`;
    } else if (issueIdx < issues.length - 1) {
      nextBtn.disabled = false;
      nextBtn.textContent = `${issues[issueIdx + 1].title} →`;
    } else {
      nextBtn.disabled = true;
      nextBtn.textContent = "End →";
    }
    $("pager-label").textContent = `${curPg.code} · ${curPg.title} · ${iss.title}`;
  } else {
    pb.hidden = true;
  }

  $("colophon-text").textContent = `TimeStamp Chronicle · ${clean}` + (session && session.display_name ? ` · Kept by ${session.display_name}` : "");

  renderDrawers();
  renderActiveFilters();
}

function renderDrawers() {
  const iBtn = $("issue-title-btn"), iDrawer = $("issues-drawer");
  const pBtn = $("btn-people-dir"), pDrawer = $("people-drawer");
  iBtn.setAttribute("aria-expanded", String(openDrawer === "issues"));
  pBtn.setAttribute("aria-expanded", String(openDrawer === "people"));
  iDrawer.hidden = openDrawer !== "issues";
  pDrawer.hidden = openDrawer !== "people";

  if (openDrawer === "issues") {
    clear(iDrawer);
    const top = el("div");
    top.appendChild(el("div", "drawer-section-label", `Back Issues (${ISSUE_MODE_LABEL[prefs.issueMode].replace(" ▾", "")} grouping)`));
    const grid = el("div", "issues-list");
    issues.forEach((iss, idx) => {
      const b = btn("", "issue-card-link" + (idx === issueIdx ? " on" : ""), () => goToIssue(idx, 0));
      b.appendChild(el("span", "", iss.title));
      b.appendChild(el("span", "issue-card-cnt", plural(iss.entries.length, "story", "stories")));
      grid.appendChild(b);
    });
    top.appendChild(grid);
    if (nextCursor) {
      const moreWrap = el("div");
      moreWrap.style.marginTop = "8px";
      moreWrap.appendChild(btn(loadingMore ? "Loading older issues…" : "Load older back issues", "linkish", () => reloadFeed(true)));
      top.appendChild(moreWrap);
    }
    iDrawer.appendChild(top);

    const years = summaryAll && Array.isArray(summaryAll.years) ? summaryAll.years.slice() : [];
    if (years.length > 1) {
      years.sort((a, b) => prefs.order === "oldest" ? a.year - b.year : b.year - a.year);
      const yWrap = el("div");
      yWrap.appendChild(el("div", "drawer-section-label", "Jump to Year"));
      const row = el("div", "years-inline");
      row.appendChild(btn("All Years", "drawer-link" + (filters.year === null ? " on" : ""), () => setFilters({ year: null })));
      for (const y of years) {
        const b = btn("", "drawer-link" + (filters.year === y.year ? " on" : ""), () => {
          setFilters({ year: filters.year === y.year ? null : y.year });
        });
        b.appendChild(el("span", "", String(y.year)));
        b.appendChild(el("span", "drawer-cnt", `(${y.count})`));
        row.appendChild(b);
      }
      yWrap.appendChild(row);
      iDrawer.appendChild(yWrap);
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

// ---------- Sheet Rendering (A1 Front Page & A2+ Inside Pages) ----------
function loadThumb(mediaId, size, imgEl, tok, bucket, fallbackEl) {
  call("media", { mediaId, kind: "thumb", size })
    .then((b) => { if (tok === sheetToken) imgEl.src = trackURL(b, bucket); })
    .catch(() => { if (tok === sheetToken && fallbackEl && fallbackEl.parentNode) fallbackEl.remove(); });
}

function makeSlug(entry, showDate) {
  const s = el("div", "slug");
  s.appendChild(el("span", "", TYPE_WORD[entry.type] || String(entry.type || "Dispatch")));
  if (entry.tags && entry.tags.length && entry.tags[0]) {
    s.appendChild(el("span", "tag-badge", formatTagTitle(entry.tags[0])));
  }
  if (showDate) s.appendChild(el("span", "date-note", dateText(entry.date)));
  return s;
}

function makePhotoFigure(entry, compact, tok) {
  const ph = displayablePhoto(entry);
  if (!ph) return null;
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
  loadThumb(ph.id, compact ? 400 : 1080, img, tok, sheetURLs, fig);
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
    return;
  }
  const body = ent.text || ent.excerpt || "";
  if (!body) return;
  if (isBanner) {
    slot.appendChild(el("p", "lead-columns" + (body.length < 240 ? " single-col" : "") + (body.length >= 160 ? " dropcap" : ""), body));
  } else {
    slot.appendChild(el("p", "copy justified", body.length > 420 ? body.slice(0, 417) + "…" : body));
  }
}

function enrichStory(entryId, slot, isBanner, tok) {
  if (!opSet.has("entry")) return;
  call("entry", { id: entryId }).then((ent) => {
    if (tok !== sheetToken || !ent || !slot.isConnected) return;
    renderEnrichedCopy(slot, ent, isBanner);
  }).catch(() => {});
}

function makeSubjectLeaders(issue) {
  const counts = new Map(issue.peopleCounts);
  if (!counts.size && summaryAll && Array.isArray(summaryAll.people)) {
    for (const r of summaryAll.people) counts.set(r.id, r.count);
  }
  const list = [...counts.entries()]
    .map(([id, count]) => ({ id, count, name: personName(id) }))
    .filter((x) => x.name)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
    .slice(0, 8);
  if (!list.length) return null;
  const wrap = el("div", "index-leader-list");
  for (const s of list) {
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

function renderCurrentSheet(slideDir) {
  const tok = ++sheetToken;
  revokeURLs(sheetURLs);
  const zone = $("sheet-zone");
  zone.classList.remove("slide-next", "slide-prev");
  clear(zone);

  if (feedError) {
    const box = el("div", "press-notice");
    box.appendChild(el("div", "notice-kicker", "Pressroom Interrupted"));
    box.appendChild(el("h2", "", feedError.code === "unavailable" ? "Archive Offline" : "Could Not Print Issue"));
    box.appendChild(el("p", "", feedError.message || "Please try again in a moment."));
    const acts = el("div", "notice-actions");
    acts.appendChild(btn("Retry Press", "press-btn accent", () => reloadFeed(false)));
    box.appendChild(acts);
    zone.appendChild(box);
    return;
  }

  const iss = currentIssue();
  if (!iss || !iss.ranked.length) {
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
    zone.appendChild(box);
    return;
  }

  const pg = iss.pages[pageIdx] || iss.pages[0];
  if (pg.kind === "front") renderFrontPageA1(iss, zone, tok);
  else renderSectionPage(iss, pg, zone, tok);

  if (slideDir && !reduceMotion) {
    void zone.offsetWidth;
    zone.classList.add(slideDir === "next" ? "slide-next" : "slide-prev");
  }
}

function renderFrontPageA1(iss, zone, tok) {
  const ranked = iss.ranked;
  const lead = ranked[0];
  const feature = ranked[1] || null;
  const second = ranked[2] || null;
  const rightLead = ranked[3] || null;
  const rightStack = ranked.slice(4, 6);
  const briefs = ranked.slice(6, 9);
  const world = iss.world.slice(0, 4);

  const sheet = el("div", "front-sheet");
  if (ranked.length === 1) sheet.classList.add(world.length ? "solo-with-wire" : "solo-full");
  else if (ranked.length <= 3) sheet.classList.add("compact-23");

  // ---- Col 1 (1.15fr): The Daily Wire + News in Brief + Subjects in This Issue ----
  const showLeft = (ranked.length === 1 && world.length) || ranked.length >= 4;
  if (showLeft) {
    const colLeft = el("aside", "col-cell col-left");
    if (world.length) {
      colLeft.appendChild(el("h3", "col-label accent", "The Daily Wire"));
      world.forEach((entry, idx) => {
        if (idx > 0) colLeft.appendChild(el("div", "short-rule"));
        const wi = el("div", "wire-item");
        const k = [entry.w.topic, shortDayLabel(entry.date)].filter(Boolean).join(" · ");
        if (k) wi.appendChild(el("div", "wire-topic", k));
        wi.appendChild(el("div", "wire-head", entry.w.headline));
        if (entry.w.summary) wi.appendChild(el("p", "wire-sum", entry.w.summary));
        if (entry.w.source_url) {
          wi.appendChild(btn("Source ↗", "linkish", () => call("open_link", { url: entry.w.source_url }).catch(() => {})));
        }
        colLeft.appendChild(wi);
      });
    } else if (briefs.length) {
      colLeft.appendChild(el("h3", "col-label", "In This Issue"));
      for (const b of briefs) colLeft.appendChild(makeBriefItem(b));
    }

    if (world.length && briefs.length) {
      colLeft.appendChild(el("hr", "double-rule"));
      colLeft.appendChild(el("h3", "col-label", "News in Brief"));
      for (const b of briefs) colLeft.appendChild(makeBriefItem(b));
    }

    const subj = makeSubjectLeaders(iss);
    if (subj) {
      if (colLeft.children.length) colLeft.appendChild(el("hr", "double-rule"));
      colLeft.appendChild(el("h3", "col-label", iss.peopleCounts.size ? "In This Issue" : "Subjects Index"));
      colLeft.appendChild(subj);
    }
    if (colLeft.children.length) sheet.appendChild(colLeft);
  }

  // ---- Col 2 (2.85fr): Content-driven Banner Lead + asymmetric 1.35:1 secondary pair ----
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
  by.textContent = bits.join("  ·  ") || iss.subtitle;
  colCenter.appendChild(by);

  const leadFig = makePhotoFigure(lead, false, tok);
  if (leadFig) colCenter.appendChild(leadFig);

  const leadCopy = el("div");
  if (lead.excerpt) {
    leadCopy.appendChild(el(
      "p",
      "lead-columns" + (lead.excerpt.length < 240 ? " single-col" : "") + (lead.excerpt.length >= 160 ? " dropcap" : ""),
      lead.excerpt
    ));
  }
  colCenter.appendChild(leadCopy);
  colCenter.appendChild(btn("Read full dispatch →", "cont-link", () => openArticle(lead.id)));
  enrichStory(lead.id, leadCopy, true, tok);

  if (ranked.length >= 4 && (feature || second)) {
    const pair = el("div", "sec-pair");
    if (feature) {
      const fCol = el("article", "sec-left");
      fCol.appendChild(makeSlug(feature, true));
      const sb = btn("", "story-btn", () => openArticle(feature.id));
      sb.appendChild(el("h3", "hed hed-italic", feature.title || dateText(feature.date)));
      fCol.appendChild(sb);
      const fig = makePhotoFigure(feature, true, tok);
      if (fig) fCol.appendChild(fig);
      const slot = el("div");
      if (feature.excerpt) slot.appendChild(el("p", "copy justified", feature.excerpt));
      fCol.appendChild(slot);
      fCol.appendChild(btn("Continue →", "cont-link", () => openArticle(feature.id)));
      enrichStory(feature.id, slot, false, tok);
      pair.appendChild(fCol);
    }
    if (second) {
      const sCol = el("article", "sec-right");
      sCol.appendChild(makeSlug(second, true));
      const sb = btn("", "story-btn", () => openArticle(second.id));
      sb.appendChild(el("h3", "hed hed-md", second.title || dateText(second.date)));
      sCol.appendChild(sb);
      const fig = makePhotoFigure(second, true, tok);
      if (fig) sCol.appendChild(fig);
      const slot = el("div");
      if (second.excerpt) slot.appendChild(el("p", "copy justified", second.excerpt));
      sCol.appendChild(slot);
      sCol.appendChild(btn("Read →", "cont-link", () => openArticle(second.id)));
      enrichStory(second.id, slot, false, tok);
      pair.appendChild(sCol);
    }
    colCenter.appendChild(pair);
  }
  sheet.appendChild(colCenter);

  // ---- Col 3 (1.55fr): Right-Column Lead + Compact Stack + Edition Index Box ----
  if (ranked.length >= 2) {
    const colRight = el("aside", "col-cell col-right");
    if (ranked.length <= 3) {
      [feature, second].filter(Boolean).forEach((st, idx) => {
        if (idx > 0) colRight.appendChild(el("hr", "hair-rule"));
        colRight.appendChild(makeSlug(st, true));
        const sb = btn("", "story-btn", () => openArticle(st.id));
        sb.appendChild(el("h3", idx === 0 ? "hed hed-italic" : "hed hed-md", st.title || dateText(st.date)));
        colRight.appendChild(sb);
        const fig = makePhotoFigure(st, true, tok);
        if (fig) colRight.appendChild(fig);
        if (st.excerpt) colRight.appendChild(el("p", "copy justified", st.excerpt));
        colRight.appendChild(btn("Read →", "cont-link", () => openArticle(st.id)));
      });
    } else if (rightLead) {
      colRight.appendChild(el("h3", "col-label", "Featured"));
      colRight.appendChild(makeSlug(rightLead, true));
      const sb = btn("", "story-btn", () => openArticle(rightLead.id));
      sb.appendChild(el("h3", "hed hed-md", rightLead.title || dateText(rightLead.date)));
      colRight.appendChild(sb);
      const fig = makePhotoFigure(rightLead, true, tok);
      if (fig) colRight.appendChild(fig);
      if (rightLead.excerpt) colRight.appendChild(el("p", "copy justified", rightLead.excerpt));
      colRight.appendChild(btn("Read →", "cont-link", () => openArticle(rightLead.id)));

      for (const st of rightStack) {
        colRight.appendChild(el("hr", "hair-rule"));
        colRight.appendChild(makeSlug(st, true));
        const sb2 = btn("", "story-btn", () => openArticle(st.id));
        sb2.appendChild(el("h4", "hed hed-sm", st.title || dateText(st.date)));
        colRight.appendChild(sb2);
        if (st.excerpt) colRight.appendChild(el("p", "copy justified", st.excerpt));
      }
    }

    // Subtle Edition Index box ("In This Edition": sections + neighboring issues)
    if (iss.sectionIndex.length > 1 || issues.length > 1) {
      const box = el("div", "edition-box");
      box.appendChild(el("h4", "", "In This Edition"));
      const list = el("div", "edition-box-list");
      if (iss.sectionIndex.length > 1) {
        for (const s of iss.sectionIndex) {
          const label = s.letter === "A" && s.code === "A1"
            ? "A1 · Front Page"
            : `${s.code} · ${s.title} (${s.count})`;
          list.appendChild(btn(label, "edition-box-btn" + (s.pageIdx === pageIdx ? " on" : ""), () => goToIssue(issueIdx, s.pageIdx)));
        }
      }
      if (issueIdx > 0) {
        list.appendChild(btn(`← ${issues[issueIdx - 1].title}`, "edition-box-btn", () => goToIssue(issueIdx - 1, 0)));
      }
      if (issueIdx < issues.length - 1) {
        list.appendChild(btn(`${issues[issueIdx + 1].title} →`, "edition-box-btn", () => goToIssue(issueIdx + 1, 0)));
      }
      box.appendChild(list);
      colRight.appendChild(box);
    }

    sheet.appendChild(colRight);
  }

  zone.appendChild(sheet);
}

function makeBriefItem(b) {
  const div = el("div", "brief-item");
  div.appendChild(el("div", "brief-date", dateText(b.date)));
  const sb = btn("", "story-btn", () => openArticle(b.id));
  sb.appendChild(el("h4", "hed hed-xs", b.title || dateText(b.date)));
  div.appendChild(sb);
  return div;
}

function renderSectionPage(iss, pg, zone, tok) {
  const items = pg.items;

  const head = el("div", "section-page-head");
  const titleWrap = el("div", "section-page-title-wrap");
  const kicker = pg.section === "A"
    ? `${iss.title} · Page ${pg.code}`
    : `${iss.title} · Section ${pg.section}` + (pg.sectionPageCount > 1 ? ` · Part ${pg.sectionPage} of ${pg.sectionPageCount}` : "");
  titleWrap.appendChild(el("div", "section-page-kicker", kicker));
  titleWrap.appendChild(el("h2", "section-page-title", pg.title));
  head.appendChild(titleWrap);

  const meta = el("div", "section-page-meta");
  meta.appendChild(el("span", "", `Page ${pg.code} · ${plural(pg.sectionTotal, "story", "stories")}`));
  meta.appendChild(btn("← A1 Front Page", "cont-link", () => goToIssue(issueIdx, 0, "prev")));
  head.appendChild(meta);
  zone.appendChild(head);

  // Band 1: asymmetric 2.1 : 1 : 1.4 (enrich section opener for full feature copy)
  if (items.length) {
    const b1 = el("div", "band band-asym-a");
    const c1 = el("div", "band-col");
    const opener = makeInsideArticle(items[0], tok, { wide: true, photo: true, hedClass: "hed-md", enrich: true });
    c1.appendChild(opener);
    b1.appendChild(c1);

    const c2 = el("div", "band-col");
    if (items[1]) c2.appendChild(makeInsideArticle(items[1], tok, { wide: false, photo: false, hedClass: "hed-xs" }));
    if (items[3]) {
      c2.appendChild(el("hr", "hair-rule"));
      c2.appendChild(makeInsideArticle(items[3], tok, { wide: false, photo: false, hedClass: "hed-xs" }));
    }
    b1.appendChild(c2);

    const c3 = el("div", "band-col");
    if (items[2]) c3.appendChild(makeInsideArticle(items[2], tok, { wide: false, photo: true, hedClass: "hed-italic" }));
    b1.appendChild(c3);

    zone.appendChild(b1);
  }

  // Band 2: 4 slender vertical columns
  const rest = items.slice(4);
  if (rest.length) {
    const b2 = el("div", "band band-asym-b");
    rest.forEach((st, idx) => {
      const col = el("div", "band-col");
      col.appendChild(makeInsideArticle(st, tok, {
        wide: false,
        photo: idx === 0 || idx === 2,
        hedClass: idx % 2 === 1 ? "hed-italic" : "hed-sm",
      }));
      b2.appendChild(col);
    });
    zone.appendChild(b2);
  }
}

function makeInsideArticle(entry, tok, opts) {
  const art = el("article");
  art.appendChild(makeSlug(entry, true));
  if (opts.photo) {
    const fig = makePhotoFigure(entry, !opts.wide, tok);
    if (fig) art.appendChild(fig);
  }
  const sb = btn("", "story-btn", () => openArticle(entry.id));
  sb.appendChild(el("h3", "hed " + opts.hedClass, entry.title || dateText(entry.date)));
  art.appendChild(sb);
  const slot = el("div");
  if (entry.excerpt) {
    slot.appendChild(el("p", opts.wide && entry.excerpt.length > 160 ? "lead-columns copy" : "copy justified", entry.excerpt));
  }
  art.appendChild(slot);
  art.appendChild(btn("Read →", "cont-link", () => openArticle(entry.id)));
  if (opts.enrich) enrichStory(entry.id, slot, opts.wide, tok);
  return art;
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
  openDrawer = null;
  renderDrawers();
  revokeURLs(articleURLs);
  for (const m of document.querySelectorAll("audio, video")) m.pause();

  $("front-page").hidden = true;
  const view = $("article-view");
  view.hidden = false;
  clear(view);
  window.scrollTo(0, 0);

  const iss = currentIssue();
  const list = iss ? iss.ranked : [];
  const idx = list.findIndex((e) => e.id === entryId);

  const nav = el("div", "article-nav");
  nav.appendChild(btn(`← Back to ${iss ? iss.title : "Front Page"}`, "folio-btn", closeArticle));
  const navRight = el("div", "article-nav-group");
  const prevBtn = btn("← Prev", "folio-btn subtle", () => { if (idx > 0) openArticle(list[idx - 1].id); });
  prevBtn.disabled = idx <= 0;
  const nextBtn = btn("Next →", "folio-btn subtle", () => { if (idx >= 0 && idx < list.length - 1) openArticle(list[idx + 1].id); });
  nextBtn.disabled = idx < 0 || idx >= list.length - 1;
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
  if (ent.caption && ent.caption !== ent.text) bodyCol.appendChild(el("p", "article-caption", ent.caption));
  if (!bodyCol.children.length) bodyCol.appendChild(el("p", "muted-note", "No text or media attached to this dispatch yet."));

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
      for (const o of others.slice(0, 6)) sec.appendChild(makeBriefItem(o));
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
  if (ent.revisions && ent.revisions.length > 1) actSec.appendChild(el("p", "muted-note", `${ent.revisions.length} archived versions`));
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

$("btn-prev-issue").addEventListener("click", () => goToIssue(issueIdx - 1, 0));
$("btn-next-issue").addEventListener("click", () => goToIssue(issueIdx + 1, 0));
$("pager-prev").addEventListener("click", stepPrev);
$("pager-next").addEventListener("click", stepNext);
$("issue-title-btn").addEventListener("click", () => {
  openDrawer = openDrawer === "issues" ? null : "issues";
  renderDrawers();
});
$("btn-people-dir").addEventListener("click", () => {
  openDrawer = openDrawer === "people" ? null : "people";
  renderDrawers();
});
$("btn-issue-mode").addEventListener("click", () => {
  const idx = ISSUE_MODES.indexOf(prefs.issueMode);
  prefs.issueMode = ISSUE_MODES[(idx + 1) % ISSUE_MODES.length];
  savePrefs();
  issueIdx = 0;
  pageIdx = 0;
  autoPickIssue = false;
  buildIssues();
  renderCurrentSheet();
  updateChrome();
});
$("btn-order").addEventListener("click", () => {
  prefs.order = prefs.order === "oldest" ? "newest" : "oldest";
  savePrefs();
  issueIdx = 0;
  pageIdx = 0;
  autoPickIssue = true;
  reloadFeed(false);
});
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));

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
    const iss = currentIssue();
    const list = iss ? iss.ranked : [];
    const idx = list.findIndex((e) => e.id === openEntryId);
    if (idx > 0) { ev.preventDefault(); openArticle(list[idx - 1].id); }
  } else if (openEntryId && ev.key === "ArrowRight") {
    const iss = currentIssue();
    const list = iss ? iss.ranked : [];
    const idx = list.findIndex((e) => e.id === openEntryId);
    if (idx >= 0 && idx < list.length - 1) { ev.preventDefault(); openArticle(list[idx + 1].id); }
  } else if (!openEntryId && ev.key === "ArrowLeft") {
    ev.preventDefault();
    stepPrev();
  } else if (!openEntryId && ev.key === "ArrowRight") {
    ev.preventDefault();
    stepNext();
  }
});

// Two-finger horizontal trackpad slide turns one broadsheet page per flick with inertia cooldown.
function insideHorizontalScroller(target) {
  let n = target instanceof Element ? target : null;
  while (n && n !== document.body) {
    const ov = getComputedStyle(n).overflowX;
    if ((ov === "auto" || ov === "scroll") && n.scrollWidth > n.clientWidth + 2) return true;
    n = n.parentElement;
  }
  return false;
}
let wheelAcc = 0;
let lastWheelAt = 0;
let wheelLockUntil = 0;
document.querySelector(".broadsheet").addEventListener("wheel", (ev) => {
  if (openEntryId || ev.ctrlKey || insideHorizontalScroller(ev.target)) return;
  const ax = Math.abs(ev.deltaX);
  const ay = Math.abs(ev.deltaY);
  if (ax <= ay * 1.25 || ax < 2) return;
  ev.preventDefault();
  const now = performance.now();
  if (now < wheelLockUntil) return;
  if (now - lastWheelAt > 180) wheelAcc = 0;
  lastWheelAt = now;
  wheelAcc += ev.deltaX;
  if (Math.abs(wheelAcc) >= 42) {
    const forward = wheelAcc > 0;
    wheelAcc = 0;
    wheelLockUntil = now + 640;
    if (forward) stepNext();
    else stepPrev();
  }
}, { passive: false });

// Horizontal touch swipe turns broadsheet pages on touchscreens.
let touchStartX = null;
let touchStartY = null;
$("sheet-zone").addEventListener("touchstart", (ev) => {
  if (openEntryId || ev.touches.length !== 1) { touchStartX = null; return; }
  const t = ev.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLMediaElement) {
    touchStartX = null;
    return;
  }
  touchStartX = ev.touches[0].clientX;
  touchStartY = ev.touches[0].clientY;
}, { passive: true });
$("sheet-zone").addEventListener("touchend", (ev) => {
  if (touchStartX === null || !ev.changedTouches.length) return;
  const dx = ev.changedTouches[0].clientX - touchStartX;
  const dy = ev.changedTouches[0].clientY - touchStartY;
  touchStartX = null; touchStartY = null;
  if (Math.abs(dx) > 55 && Math.abs(dx) > Math.abs(dy) * 1.4) {
    if (dx < 0) stepNext();
    else stepPrev();
  }
}, { passive: true });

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
    renderCurrentSheet();
    updateChrome();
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
      if (v && typeof v === "object") {
        if (v.order === "oldest" || v.order === "newest") prefs.order = v.order;
        if (ISSUE_MODES.includes(v.issueMode)) prefs.issueMode = v.issueMode;
      }
    }
  } catch (_) {}
  await reloadFeed(false);
}
init();
})();
