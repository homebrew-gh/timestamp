// Heirloom: a linen-and-leather hardcover family book for TimeStamp.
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

// ---------- small helpers ----------
const $ = (id) => document.getElementById(id);
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;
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
function toRoman(num) {
  if (num <= 0 || num > 39) return String(num);
  const map = [[10, "X"], [9, "IX"], [5, "V"], [4, "IV"], [1, "I"]];
  let out = "", v = num;
  for (const [n, s] of map) { while (v >= n) { out += s; v -= n; } }
  return out;
}

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
const MONTHS_SHORT = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const TYPE_WORD = { text: "Written", audio: "Voice", photo: "Photo", video: "Video" };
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
function shortDate(fd) {
  if (!fd) return "Undated";
  const s = parts(fd.sort || fd.start);
  if (!s) return fd.label || "Undated";
  if (fd.precision === "exact") return `${MONTHS_SHORT[s.m]} ${s.y}`;
  return String(s.y);
}
function yearOf(fd) { const s = parts(fd && (fd.sort || fd.start)); return s ? s.y : null; }
function dur(sec) {
  if (!sec && sec !== 0) return "";
  const s = Math.round(sec);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

// ---------- state ----------
let caps = { can: {}, ops: [], features: {}, limits: {} };
let session = null;
let peopleById = new Map();
let entries = [];
let chapters = [];         // [{ key, label, shortLabel, firstSpread, indices: [] }]
let expandedChapters = new Set();
let filters = { q: "", type: "", person: "" };
let prefs = { order: "oldest", lastId: null };
let spread = 0;            // 0 = Title Page & TOC, 1..N = entries[spread-1]
let lastMemorySpread = 1;
let tocMode = "chapters";  // "chapters" | "people"
let loadToken = 0;
let spreadToken = 0;
let flipping = false;
let activeFlip = null;
let spreadURLs = [];
let archTitle = "Family Journal";
let loadError = null;

function revokeURLs(list) {
  while (list.length) URL.revokeObjectURL(list.pop());
}
function revokeSpreadURLs() {
  revokeURLs(spreadURLs);
}
function trackURL(blob, bucket) {
  const u = URL.createObjectURL(blob);
  (bucket || spreadURLs).push(u);
  return u;
}
function swapChildren(target, source) {
  clear(target);
  while (source.firstChild) target.appendChild(source.firstChild);
}
function cloneIntoFace(faceEl, sourceEl, scrollTop) {
  clear(faceEl);
  const inner = el("div", "flip-inner");
  for (const child of sourceEl.childNodes) {
    inner.appendChild(child.cloneNode(true));
  }
  if (scrollTop) inner.style.transform = `translateY(-${Math.round(scrollTop)}px)`;
  faceEl.appendChild(inner);
}
function finishActiveFlip(applyPending) {
  const flip = activeFlip;
  if (!flip) return;
  activeFlip = null;
  clearTimeout(flip.timer);
  flip.sheet.removeEventListener("animationend", flip.onEnd);
  flip.sheet.classList.remove("turn-next", "turn-prev");
  flip.shadow.classList.remove("turn-next", "turn-prev");
  clear(flip.front);
  clear(flip.back);
  if (applyPending && flip.pendingTarget && flip.pendingSource) {
    flip.pendingTarget.scrollTop = 0;
    swapChildren(flip.pendingTarget, flip.pendingSource);
  }
  revokeURLs(flip.staleURLs);
  flipping = false;
}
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
  if (typeof tokens.radius === "number") root.setProperty("--radius", Math.min(tokens.radius, 12) + "px");
  const m = mode === "dark" ? "dark" : "light";
  root.setProperty("color-scheme", m);
  document.documentElement.dataset.mode = m;
}
on("tokens", (m) => applyTokens(m.mode, m.tokens || {}));

// ---------- prefs ----------
let prefsTimer = 0;
function savePrefs() {
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => call("prefs.set", { value: prefs }).catch(() => {}), 700);
}

// ---------- chapter building ----------
function buildChapters() {
  chapters = [];
  if (!entries.length) return;
  const distinctYears = new Set(entries.map((e) => yearOf(e.date)));
  const useDecades = distinctYears.size > 10;
  const byKey = new Map();
  entries.forEach((e, i) => {
    const y = yearOf(e.date);
    let key, label, shortLabel;
    if (y === null) {
      key = "undated"; label = "Undated Pages"; shortLabel = "?";
    } else if (useDecades) {
      const dec = Math.floor(y / 10) * 10;
      key = String(dec);
      label = y >= 1000 ? `The ${dec}s` : `${dec}–${dec + 9}`;
      shortLabel = y >= 1000 ? `${dec}s` : String(dec);
    } else {
      key = String(y);
      label = String(y);
      shortLabel = String(y);
    }
    if (!byKey.has(key)) {
      const ch = { key, label, shortLabel, firstSpread: i + 1, indices: [] };
      byKey.set(key, ch);
      chapters.push(ch);
    }
    byKey.get(key).indices.push(i);
  });
}

function chapterForSpread(sp) {
  if (sp <= 0 || !entries[sp - 1]) return null;
  const idx = sp - 1;
  return chapters.find((ch) => ch.indices.includes(idx)) || null;
}

function renderEdgeTabs() {
  const nav = $("edge-tabs");
  clear(nav);
  const tocTab = btn("TOC", "edge-tab toc-tab" + (spread === 0 ? " on" : ""), () => turnTo(0));
  tocTab.title = "Table of Contents";
  nav.appendChild(tocTab);

  const activeCh = chapterForSpread(spread);
  const maxTabs = 9;
  const list = chapters.length <= maxTabs ? chapters : chapters.filter((_, i) => i % Math.ceil(chapters.length / maxTabs) === 0).slice(0, maxTabs);
  for (const ch of list) {
    const isOn = activeCh && activeCh.key === ch.key;
    const t = btn(ch.shortLabel, "edge-tab" + (isOn ? " on" : ""), () => turnTo(ch.firstSpread));
    t.title = `${ch.label} (${plural(ch.indices.length, "memory", "memories")})`;
    nav.appendChild(t);
  }
}

function updateChrome() {
  const n = entries.length;
  $("btn-prev").disabled = spread <= 0;
  $("btn-next").disabled = spread >= n;
  $("corner-prev").disabled = spread <= 0;
  $("corner-next").disabled = spread >= n;
  $("btn-toc").disabled = spread === 0;
  $("btn-random").disabled = n < 2;
  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest first" : "Newest first";

  if (spread === 0) {
    $("page-counter").textContent = n ? `Contents · ${plural(n, "memory", "memories")}` : "Empty book";
    $("ribbon-label").textContent = "TOC";
  } else {
    const e = entries[spread - 1];
    const y = e ? yearOf(e.date) : null;
    $("page-counter").textContent = `Page ${spread} of ${n}` + (y !== null ? ` · ${y}` : "");
    $("ribbon-label").textContent = y !== null ? String(y) : "PG " + spread;
  }

  // Active filter pill
  const pill = $("filter-pill");
  clear(pill);
  if (filters.person) {
    pill.hidden = false;
    pill.appendChild(el("span", "", personName(filters.person) || "Person"));
    pill.appendChild(btn("✕", "", () => setFilters({ person: "" })));
  } else {
    pill.hidden = true;
  }
  $("q-clear").hidden = !filters.q;
  renderEdgeTabs();
}

// ---------- loading ----------
async function reload(keepId, stayOnCurrent) {
  const tok = ++loadToken;
  loadError = null;
  const all = [];
  const limit = caps.limits && caps.limits.timeline_max_limit ? Math.min(200, caps.limits.timeline_max_limit) : 200;
  let cursor = null;
  let first = true;
  do {
    const args = { order: prefs.order, limit };
    if (filters.q) args.q = filters.q;
    if (filters.type) args.types = [filters.type];
    if (filters.person) args.people = [filters.person];
    if (cursor) args.cursor = cursor;
    let page;
    try {
      page = await call("timeline", args);
    } catch (err) {
      if (tok !== loadToken) return;
      loadError = err;
      entries = []; chapters = []; spread = 0;
      renderCurrentSpread();
      return;
    }
    if (tok !== loadToken) return;
    all.push(...page.entries);
    cursor = page.next_cursor;
    if (first) first = false;
  } while (cursor);

  entries = all;
  buildChapters();
  if (stayOnCurrent && keepId) {
    const idx = entries.findIndex((e) => e.id === keepId);
    spread = idx >= 0 ? idx + 1 : 0;
  } else if (stayOnCurrent && spread > entries.length) {
    spread = entries.length;
  } else {
    spread = 0;
  }
  if (spread > 0) lastMemorySpread = spread;
  renderCurrentSpread();
}

function setFilters(nextF) {
  filters = { ...filters, ...nextF };
  $("q").value = filters.q;
  for (const b of $("types").children) b.classList.toggle("on", b.dataset.type === filters.type);
  reload(null, false);
}

// ---------- Spread 0: Title Page & Table of Contents ----------
function populateTOCSpread(left, right) {
  clear(left); clear(right);

  // Left page: Title Page & Bookplate
  const tp = el("div", "title-page");
  const bp = el("div", "bookplate");
  bp.appendChild(el("div", "bp-kicker", "TimeStamp Heirloom Edition"));
  bp.appendChild(el("h1", "bp-title", archTitle));

  if (loadError) {
    bp.appendChild(el("p", "bp-span", loadError.code === "unavailable" ? "Archive offline" : "Couldn't open this book"));
    bp.appendChild(el("p", "bp-meta", loadError.message || ""));
    const acts = el("div", "bp-actions");
    acts.appendChild(btn("Retry", "ink-btn", () => reload(null, false)));
    bp.appendChild(acts);
  } else if (!entries.length) {
    const filtered = Boolean(filters.q || filters.type || filters.person);
    bp.appendChild(el("p", "bp-span", filtered ? "No matching pages" : "An unwritten volume"));
    bp.appendChild(el("p", "bp-meta", filtered ? "Try another search or clear your filters." : "Every family book begins with a single memory."));
    const acts = el("div", "bp-actions");
    if (filtered) {
      acts.appendChild(btn("Clear filters", "ink-btn", () => setFilters({ q: "", type: "", person: "" })));
    } else {
      const row = el("div", "bp-row");
      if (caps.can.record) row.appendChild(btn("● Record First Memory", "ink-btn", () => doAction({ kind: "record" })));
      if (caps.can.new) row.appendChild(btn("+ Write First Page", "ink-btn alt", () => doAction({ kind: "new" })));
      acts.appendChild(row);
    }
    bp.appendChild(acts);
  } else {
    const years = entries.map((e) => yearOf(e.date)).filter((y) => y !== null);
    const span = years.length ? `${Math.min(...years)} — ${Math.max(...years)}` : "Timeless Collection";
    bp.appendChild(el("p", "bp-span", span));
    bp.appendChild(el("div", "ornament", "❦"));
    bp.appendChild(el("p", "bp-meta", `${plural(entries.length, "memory", "memories")} · ${plural(chapters.length, "chapter", "chapters")}`));
    if (session && session.display_name) {
      bp.appendChild(el("p", "bp-meta", `Kept by ${session.display_name}`));
    }

    const acts = el("div", "bp-actions");
    const savedIdx = prefs.lastId ? entries.findIndex((e) => e.id === prefs.lastId) : -1;
    if (savedIdx >= 0) {
      const savedTitle = entries[savedIdx].title || dateText(entries[savedIdx].date);
      acts.appendChild(btn(`Continue: ${savedTitle.length > 28 ? savedTitle.slice(0, 27) + "…" : savedTitle} →`, "ink-btn", () => turnTo(savedIdx + 1)));
      const row = el("div", "bp-row");
      row.appendChild(btn("Start at Page 1", "ghost-btn", () => turnTo(1)));
      if (entries.length > 1) row.appendChild(btn("✦ Surprise Me", "ghost-btn", flipRandom));
      acts.appendChild(row);
    } else {
      acts.appendChild(btn("Open Book →", "ink-btn", () => turnTo(1)));
      if (entries.length > 1) acts.appendChild(btn("✦ Surprise Me", "ghost-btn", flipRandom));
    }
    bp.appendChild(acts);
  }

  tp.appendChild(bp);
  tp.appendChild(el("p", "bp-note", "Use the chapter tabs along the right edge or the arrow keys to turn pages."));
  left.appendChild(tp);
  left.appendChild(el("div", "page-folio-num", "i"));

  // Right page: Table of Contents / People Index
  const rh = el("div", "run-head");
  rh.appendChild(el("span", "", archTitle));
  rh.appendChild(el("span", "run-accent", "Contents"));
  right.appendChild(rh);

  const toggle = el("div", "toc-tabs");
  toggle.setAttribute("role", "tablist");
  const chBtn = btn("Chapters", "", () => { tocMode = "chapters"; if (spread === 0) renderCurrentSpread(); });
  chBtn.setAttribute("role", "tab");
  chBtn.setAttribute("aria-selected", String(tocMode === "chapters"));
  const ppBtn = btn("People Index", "", () => { tocMode = "people"; if (spread === 0) renderCurrentSpread(); });
  ppBtn.setAttribute("role", "tab");
  ppBtn.setAttribute("aria-selected", String(tocMode === "people"));
  toggle.appendChild(chBtn);
  toggle.appendChild(ppBtn);
  right.appendChild(toggle);

  if (!entries.length) {
    right.appendChild(el("h2", "toc-heading", tocMode === "chapters" ? "Table of Contents" : "Index of People"));
    right.appendChild(el("p", "muted-note", "Pages will be listed here as soon as memories are added."));
    right.appendChild(el("div", "page-folio-num", "ii"));
    return;
  }

  if (tocMode === "people") {
    right.appendChild(el("h2", "toc-heading", "Index of People"));
    right.appendChild(el("p", "toc-sub", "Choose a name to read only the pages mentioning them."));
    const counts = new Map();
    for (const e of entries) for (const pid of e.people || []) counts.set(pid, (counts.get(pid) || 0) + 1);
    const list = [...counts.entries()]
      .map(([id, c]) => ({ id, count: c, p: personOf(id), name: personName(id) }))
      .filter((x) => x.name)
      .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
    if (!list.length) {
      right.appendChild(el("p", "muted-note", "No people are tagged on these pages yet."));
    } else {
      const box = el("div", "people-grid");
      for (const row of list) {
        const b = btn("", "person-row", () => setFilters({ person: row.id }));
        const dot = el("span", "person-dot");
        if (row.p && row.p.color) dot.style.background = row.p.color;
        b.appendChild(dot);
        b.appendChild(el("span", "person-name", row.name));
        b.appendChild(el("span", "person-cnt", plural(row.count, "page", "pages")));
        box.appendChild(b);
      }
      right.appendChild(box);
    }
  } else {
    right.appendChild(el("h2", "toc-heading", "Table of Contents"));
    right.appendChild(el("p", "toc-sub", prefs.order === "oldest" ? "Chronological chapters from earliest to latest." : "Chapters arranged from newest to oldest."));

    const largeBook = entries.length > 60;
    const perChapterCap = largeBook ? 4 : 8;
    chapters.forEach((ch, ci) => {
      const sec = el("div", "toc-chapter");
      const head = btn("", "toc-ch-head", () => turnTo(ch.firstSpread));
      head.appendChild(el("span", "", `${toRoman(ci + 1)}. ${ch.label}`));
      head.appendChild(el("span", "toc-ch-count", `${plural(ch.indices.length, "page", "pages")} · p. ${ch.firstSpread}`));
      sec.appendChild(head);

      const ul = el("ul", "toc-list");
      const expanded = expandedChapters.has(ch.key);
      const shown = expanded ? ch.indices : ch.indices.slice(0, perChapterCap);
      for (const idx of shown) {
        const e = entries[idx];
        const li = el("li");
        const row = btn("", "toc-row", () => turnTo(idx + 1));
        row.appendChild(el("span", "toc-row-title", e.title || dateText(e.date)));
        row.appendChild(el("span", "toc-row-date", shortDate(e.date)));
        row.appendChild(el("span", "toc-dots"));
        row.appendChild(el("span", "toc-pg", String(idx + 1)));
        li.appendChild(row);
        ul.appendChild(li);
      }
      sec.appendChild(ul);
      if (!expanded && ch.indices.length > perChapterCap) {
        sec.appendChild(btn(`Show all ${ch.indices.length} pages in ${ch.label}`, "toc-more", () => {
          expandedChapters.add(ch.key);
          if (spread === 0) renderCurrentSpread();
        }));
      }
      right.appendChild(sec);
    });
  }
  right.appendChild(el("div", "page-folio-num", "ii"));
}

// ---------- Spread 1..N: Memory + Context ----------
async function populateMemorySpread(sp, left, right, token, urlBucket, onAsyncUpdate) {
  const summary = entries[sp - 1];
  clear(left); clear(right);
  if (!summary) return populateTOCSpread(left, right);

  const ch = chapterForSpread(sp);
  // Left page running head
  const lh = el("div", "run-head");
  lh.appendChild(el("span", "", ch ? ch.label : archTitle));
  lh.appendChild(el("span", "run-accent", TYPE_WORD[summary.type] || String(summary.type || "Memory")));
  left.appendChild(lh);

  left.appendChild(el("p", "entry-date", dateText(summary.date)));
  left.appendChild(el("h2", "entry-title", summary.title || dateText(summary.date)));
  const byParts = [];
  if (summary.owner && summary.owner.display_name) byParts.push("Kept by " + summary.owner.display_name);
  if (summary.place) byParts.push(summary.place);
  if (summary.filed_by_agent) byParts.push("filed by your agent");
  left.appendChild(el("div", "entry-byline", byParts.join("  ·  ")));

  const contentSlot = el("div");
  if (summary.excerpt) contentSlot.appendChild(el("p", "entry-text dropcap", summary.excerpt));
  left.appendChild(contentSlot);
  left.appendChild(el("div", "page-folio-num", String(sp * 2 - 1)));

  // Right page running head + placeholder
  const rh = el("div", "run-head");
  rh.appendChild(el("span", "", "Marginalia & Context"));
  rh.appendChild(el("span", "run-accent", shortDate(summary.date)));
  right.appendChild(rh);
  const ctxSlot = el("div");
  ctxSlot.appendChild(el("p", "muted-note", "Turning to the details…"));
  right.appendChild(ctxSlot);
  right.appendChild(el("div", "page-folio-num", String(sp * 2)));

  let ent;
  try {
    ent = await call("entry", { id: summary.id });
  } catch (err) {
    if (token !== spreadToken) return;
    clear(ctxSlot);
    ctxSlot.appendChild(el("p", "muted-note", err.code === "not_found" ? "This page is no longer available." : "Could not load details: " + err.message));
    if (onAsyncUpdate) onAsyncUpdate();
    return;
  }
  if (token !== spreadToken) return;

  // Populate full left page media + body
  clear(contentSlot);
  for (const m of ent.media || []) {
    if (m.kind === "photo") {
      const mat = el("figure", "photo-mat");
      for (const c of ["tl", "tr", "bl", "br"]) mat.appendChild(el("span", "photo-corner " + c));
      const img = el("img");
      img.alt = ent.caption || ent.title || "Photograph";
      mat.appendChild(img);
      contentSlot.appendChild(mat);
      const p = m.has_thumb ? call("media", { mediaId: m.id, kind: "thumb", size: 1080 }) : call("media", { mediaId: m.id, kind: "original" });
      p.then((b) => {
          if (token !== spreadToken) return;
          img.src = trackURL(b, urlBucket);
          if (onAsyncUpdate) onAsyncUpdate();
        })
        .catch(() => {
          if (token !== spreadToken) return;
          mat.replaceWith(el("p", "muted-note", "This photograph couldn't be displayed here."));
          if (onAsyncUpdate) onAsyncUpdate();
        });
    } else if (m.kind === "audio" || m.kind === "video") {
      const box = el("div", "media-block");
      const player = el(m.kind);
      player.controls = true; player.preload = "metadata";
      box.appendChild(player);
      contentSlot.appendChild(box);
      call("media", { mediaId: m.id, kind: "proxy" })
        .catch(() => call("media", { mediaId: m.id, kind: "original" }))
        .then((b) => { if (token === spreadToken) player.src = trackURL(b, urlBucket); })
        .catch(() => { if (token === spreadToken) player.replaceWith(el("p", "muted-note", "This recording couldn't be played here.")); });
      const tr = m.transcript || {};
      if (tr.status === "ready") karaoke(player, m, box, tr.text, token);
      else if (tr.status === "pending") box.appendChild(el("p", "muted-note", "Transcript on its way."));
      else if (tr.status === "failed") box.appendChild(el("p", "muted-note", "No transcript available."));
      if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
        box.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: m.id })));
      }
    } else if (m.kind === "file") {
      contentSlot.appendChild(el("p", "muted-note", "An attached file is stored with this page (open it in the Reader)."));
    }
  }

  if (ent.body_html) {
    const rich = el("div", "entry-rich");
    rich.innerHTML = ent.body_html; // Safe rich text v1 (SCHEMA §11.8).
    contentSlot.appendChild(rich);
  } else if (ent.text) {
    contentSlot.appendChild(el("p", "entry-text" + (!ent.media || !ent.media.length ? " dropcap" : ""), ent.text));
  }
  if (ent.caption && ent.caption !== ent.text) {
    contentSlot.appendChild(el("p", "entry-caption", ent.caption));
  }
  if (!contentSlot.children.length) {
    contentSlot.appendChild(el("p", "muted-note", "No words or media on this page yet."));
  }

  // Populate right page context & marginalia
  clear(ctxSlot);
  if (ent.world && ent.world.length) {
    const clip = el("div", "news-clip");
    const mast = el("div", "news-mast");
    mast.appendChild(el("span", "", "The World That Day"));
    mast.appendChild(el("span", "", shortDate(ent.date)));
    clip.appendChild(mast);
    const pins = new Set(ent.world_pins || []);
    const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    for (const w of sorted.slice(0, 6)) {
      const item = el("div", "news-item");
      item.appendChild(el("div", "news-kicker", [pins.has(w.id) ? "◆ Pinned" : null, w.topic, w.source].filter(Boolean).join(" · ")));
      item.appendChild(el("div", "news-head", w.headline));
      if (w.summary) item.appendChild(el("div", "news-sum", w.summary));
      if (w.source_url) item.appendChild(btn("Read source", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      clip.appendChild(item);
    }
    ctxSlot.appendChild(clip);
  }

  const taggedPeople = (ent.people || []).filter((id) => personName(id));
  if (taggedPeople.length) {
    const sec = el("div", "margin-sec");
    sec.appendChild(el("h3", "", "Mentioned on this page"));
    const chips = el("div", "chips");
    for (const id of taggedPeople) {
      const p = personOf(id);
      const b = btn("", "chip", () => setFilters({ person: id }));
      const dot = el("span", "dot");
      if (p && p.color) dot.style.background = p.color;
      b.appendChild(dot);
      b.appendChild(document.createTextNode(personName(id)));
      chips.appendChild(b);
    }
    sec.appendChild(chips);
    ctxSlot.appendChild(sec);
  }

  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const sec = el("div", "margin-sec");
    sec.appendChild(el("h3", "", "Sources"));
    for (const x of srcs) {
      const d = el("div");
      d.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
      sec.appendChild(d);
    }
    ctxSlot.appendChild(sec);
  }

  const sealSec = el("div", "margin-sec");
  sealSec.appendChild(el("h3", "", "Archival Record"));
  const sl = ent.seal || {};
  const sealText = {
    verified: `◆ Sealed · block ${sl.btc_block ? sl.btc_block.toLocaleString() : "?"}`,
    pending: "◇ Sealing in progress",
    failed: "✕ Seal check failed",
    none: "Not sealed",
  }[sl.status] || "Seal: " + sl.status;
  sealSec.appendChild(el("span", "seal-stamp" + (sl.status === "verified" ? " ok" : ""), sealText));
  const detailBits = [VIS_WORD[ent.visibility] || ent.visibility];
  if (ent.revisions && ent.revisions.length > 1) detailBits.push(`${ent.revisions.length} versions`);
  sealSec.appendChild(el("p", "muted-note", detailBits.join(" · ")));
  ctxSlot.appendChild(sealSec);

  const acts = el("div", "folio-actions");
  if (ent.can && ent.can.edit) acts.appendChild(btn("Edit", "ghost-btn", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) acts.appendChild(btn("Share", "ghost-btn", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date && ent.date.sort && ent.date.precision === "exact") {
    acts.appendChild(btn("+ Same day", "ghost-btn", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  }
  acts.appendChild(btn("Reader", "ghost-btn", () => call("open_reader", { entryId: ent.id }).catch(() => {})));
  if (ent.can && ent.can.delete) acts.appendChild(btn("Delete", "ink-btn danger", () => doAction({ kind: "delete", entryId: ent.id })));
  right.insertBefore(acts, right.lastElementChild);
  if (onAsyncUpdate) onAsyncUpdate();
}

async function karaoke(player, m, wrap, fallbackText, token) {
  let words = null;
  try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
  if (token !== spreadToken) return;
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

function populateSpreadInto(sp, leftEl, rightEl, token, urlBucket, onAsyncUpdate) {
  if (sp <= 0 || !entries[sp - 1]) {
    populateTOCSpread(leftEl, rightEl);
    return;
  }
  populateMemorySpread(sp, leftEl, rightEl, token, urlBucket, onAsyncUpdate);
}

function renderCurrentSpread() {
  finishActiveFlip(false);
  const token = ++spreadToken;
  revokeSpreadURLs();
  for (const m of document.querySelectorAll("audio, video")) m.pause();
  const left = $("page-left");
  const right = $("page-right");
  left.scrollTop = 0;
  right.scrollTop = 0;
  if (spread <= 0 || !entries[spread - 1]) {
    spread = 0;
    populateTOCSpread(left, right);
  } else {
    lastMemorySpread = spread;
    const e = entries[spread - 1];
    if (e && prefs.lastId !== e.id) { prefs.lastId = e.id; savePrefs(); }
    populateMemorySpread(spread, left, right, token, spreadURLs, null);
  }
  updateChrome();
}

// ---------- Two-sided 3D page turn ----------
function turnTo(nextSpread) {
  const clamped = Math.max(0, Math.min(entries.length, Math.round(nextSpread)));
  if (clamped === spread || flipping) return;
  const dir = clamped > spread ? "next" : "prev";
  if (reduceMotion || window.innerWidth <= 820) {
    spread = clamped;
    renderCurrentSpread();
    return;
  }

  const left = $("page-left");
  const right = $("page-right");
  const sheet = $("flip-sheet");
  const shadow = $("flip-shadow");
  const front = $("flip-front");
  const back = $("flip-back");

  for (const m of document.querySelectorAll("audio, video")) m.pause();

  // Keep outgoing page media alive until the flip settles so #flip-front never blinks blank.
  const staleURLs = spreadURLs;
  const nextURLs = [];
  spreadURLs = nextURLs;

  // Snapshot the outgoing page face before mutating the live spread.
  if (dir === "next") cloneIntoFace(front, right, right.scrollTop);
  else cloneIntoFace(front, left, left.scrollTop);

  // Build the incoming spread in detached staging containers.
  const stagedLeft = document.createElement("div");
  const stagedRight = document.createElement("div");
  const token = ++spreadToken;

  spread = clamped;
  if (spread > 0) {
    lastMemorySpread = spread;
    const e = entries[spread - 1];
    if (e && prefs.lastId !== e.id) { prefs.lastId = e.id; savePrefs(); }
  }

  const backSource = dir === "next" ? stagedLeft : stagedRight;
  const flip = {
    dir,
    sheet,
    shadow,
    front,
    back,
    staleURLs,
    pendingTarget: dir === "next" ? left : right,
    pendingSource: backSource,
    timer: 0,
    onEnd: null,
  };
  const syncBackFace = () => {
    if (activeFlip === flip) cloneIntoFace(back, backSource, 0);
  };

  populateSpreadInto(spread, stagedLeft, stagedRight, token, nextURLs, syncBackFace);

  // Immediately reveal the opposite half of the new spread underneath the lifting sheet.
  if (dir === "next") {
    right.scrollTop = 0;
    swapChildren(right, stagedRight);
    cloneIntoFace(back, stagedLeft, 0);
  } else {
    left.scrollTop = 0;
    swapChildren(left, stagedLeft);
    cloneIntoFace(back, stagedRight, 0);
  }

  updateChrome();

  flipping = true;
  activeFlip = flip;
  const cls = dir === "next" ? "turn-next" : "turn-prev";
  sheet.classList.remove("turn-next", "turn-prev");
  shadow.classList.remove("turn-next", "turn-prev");
  void sheet.offsetWidth;
  flip.onEnd = (ev) => {
    if (ev.target === sheet) finishActiveFlip(true);
  };
  sheet.addEventListener("animationend", flip.onEnd);
  flip.timer = setTimeout(() => finishActiveFlip(true), 860);
  sheet.classList.add(cls);
  shadow.classList.add(cls);
}

function flipRandom() {
  if (entries.length < 2) return;
  let pick = spread;
  while (pick === spread) pick = 1 + Math.floor(Math.random() * entries.length);
  turnTo(pick);
}

// ---------- actions & events ----------
async function doAction(args) {
  try {
    const out = await call("action", args);
    if (out && out.done) {
      const keep = out.entryId || (args.kind === "delete" ? null : (entries[spread - 1] && entries[spread - 1].id));
      await reload(keep, Boolean(keep));
    }
  } catch (err) {
    if (err.code !== "forbidden") console.warn("action failed", err);
  }
}

$("btn-prev").addEventListener("click", () => turnTo(spread - 1));
$("btn-next").addEventListener("click", () => turnTo(spread + 1));
$("corner-prev").addEventListener("click", () => turnTo(spread - 1));
$("corner-next").addEventListener("click", () => turnTo(spread + 1));
$("btn-toc").addEventListener("click", () => turnTo(0));
$("btn-random").addEventListener("click", flipRandom);
$("ribbon").addEventListener("click", () => {
  if (spread === 0) turnTo(Math.min(entries.length, lastMemorySpread || 1));
  else turnTo(0);
});
$("btn-order").addEventListener("click", () => {
  prefs.order = prefs.order === "oldest" ? "newest" : "oldest";
  savePrefs();
  reload(entries[spread - 1] ? entries[spread - 1].id : null, spread > 0);
});
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));

$("q").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); }
  else if (ev.key === "Escape") $("q").blur();
});
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
$("q-clear").addEventListener("click", () => setFilters({ q: "" }));
for (const b of $("types").children) b.addEventListener("click", () => setFilters({ type: b.dataset.type }));

document.addEventListener("keydown", (ev) => {
  if (ev.target instanceof HTMLInputElement || ev.target instanceof HTMLTextAreaElement || ev.target instanceof HTMLMediaElement) return;
  if (ev.target instanceof HTMLButtonElement && (ev.key === "Enter" || ev.key === " ")) return;
  const k = ev.key;
  if (k === "ArrowRight" || k === "PageDown") turnTo(spread + 1);
  else if (k === "ArrowLeft" || k === "PageUp") turnTo(spread - 1);
  else if (k === "Home") turnTo(0);
  else if (k === "End") turnTo(entries.length);
  else if (k === "/") $("q").focus();
  else return;
  ev.preventDefault();
});

// Two-finger horizontal trackpad swipe turns one page per flick with inertia cooldown.
let wheelAcc = 0;
let lastWheelAt = 0;
let wheelLockUntil = 0;
$("book-stage").addEventListener("wheel", (ev) => {
  if (window.innerWidth <= 820 || ev.ctrlKey) return;
  const ax = Math.abs(ev.deltaX);
  const ay = Math.abs(ev.deltaY);
  if (ax <= ay * 1.25 || ax < 2) return;
  ev.preventDefault();
  const now = performance.now();
  if (now < wheelLockUntil || flipping) return;
  if (now - lastWheelAt > 180) wheelAcc = 0;
  lastWheelAt = now;
  wheelAcc += ev.deltaX;
  if (Math.abs(wheelAcc) >= 42) {
    const dir = wheelAcc > 0 ? 1 : -1;
    wheelAcc = 0;
    wheelLockUntil = now + 920;
    turnTo(spread + dir);
  }
}, { passive: false });

// Horizontal touch swipe turns pages on touchscreens.
let touchStartX = null;
let touchStartY = null;
$("spread").addEventListener("touchstart", (ev) => {
  if (ev.touches.length !== 1) { touchStartX = null; return; }
  const t = ev.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLMediaElement) {
    touchStartX = null;
    return;
  }
  touchStartX = ev.touches[0].clientX;
  touchStartY = ev.touches[0].clientY;
}, { passive: true });
$("spread").addEventListener("touchend", (ev) => {
  if (touchStartX === null || !ev.changedTouches.length) return;
  const dx = ev.changedTouches[0].clientX - touchStartX;
  const dy = ev.changedTouches[0].clientY - touchStartY;
  touchStartX = null; touchStartY = null;
  if (Math.abs(dx) > 55 && Math.abs(dx) > Math.abs(dy) * 1.4) {
    turnTo(spread + (dx < 0 ? 1 : -1));
  }
}, { passive: true });

on("changed", (m) => {
  if (session && m.archive && m.archive !== session.current_archive) return;
  reload(entries[spread - 1] ? entries[spread - 1].id : null, spread > 0);
});

// ---------- start ----------
async function init() {
  try {
    caps = await call("capabilities");
    session = await call("session");
  } catch (err) {
    loadError = err;
    renderCurrentSpread();
    return;
  }
  applyTokens(session.theme.mode, session.theme.tokens || {});
  const arch = session.archives.find((a) => a.slug === session.current_archive);
  archTitle = arch ? arch.title : "Family Journal";
  $("archive-title").textContent = archTitle;
  $("btn-record").hidden = !caps.can.record;
  $("btn-new").hidden = !caps.can.new;
  const ops = new Set(caps.ops || []);
  try {
    if (ops.has("people")) peopleById = new Map((await call("people")).people.map((p) => [p.id, p]));
  } catch (_) {}
  try {
    if (ops.has("prefs.get")) {
      const v = (await call("prefs.get")).value;
      if (v && typeof v === "object") {
        if (v.order === "oldest" || v.order === "newest") prefs.order = v.order;
        if (typeof v.lastId === "string") prefs.lastId = v.lastId;
      }
    }
  } catch (_) {}
  await reload(null, false);
}
init();
})();
