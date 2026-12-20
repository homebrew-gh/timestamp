// Darkroom: an illuminated photographic light table & 35mm contact sheet for TimeStamp.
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
const TYPE_SHORT = { text: "NOTE", audio: "VOICE", photo: "PHOTO", video: "FILM" };
const VIS_WORD = { private: "Private", family: "Shared with archive", after_death: "After death", public: "Public" };
const LAMPS = ["safelight", "warm", "studio"];
const LAMP_LABEL = { safelight: "● Safelight", warm: "◐ Warm", studio: "☀ Studio" };
const TILTS = [-2.2, 1.6, -1.1, 2.1, -1.6, 0.9, -1.9, 1.3];
const MAX_PICKS = 500;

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
function yearOf(fd) { const s = parts(fd && (fd.sort || fd.start)); return s ? s.y : null; }
function dayYearStr(year) { return year < 0 ? "-" + String(Math.abs(year)).padStart(4, "0") : String(year).padStart(4, "0"); }
function dur(sec) {
  if (!sec && sec !== 0) return "";
  const s = Math.round(sec);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
function displayablePhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo" && m.has_thumb) || null;
}
function anyPhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo") || null;
}
function primaryAV(entry, kind) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === kind) || null;
}
function frameCode(idx) {
  return String(idx + 1).padStart(2, "0") + "A";
}

// ---------- state ----------
let caps = { can: {}, ops: [], features: {}, limits: {} };
let opSet = new Set();
let session = null;
let archTitle = "Darkroom";
let peopleById = new Map();
let filters = { q: "", type: "", person: "", year: null, picksOnly: false };
let prefs = { order: "newest", scale: "m", lamp: "safelight", picks: [] };
let picksSet = new Set();
let summaryAll = null;
let entries = [];
let visibleEntries = [];
let frameCodes = new Map();
let nextCursor = null;
let feedToken = 0;
let loupeToken = 0;
let gridURLs = [];
let loupeURLs = [];
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;
let unclipTimer = 0;
let takenSlotId = null;
let openLoupeId = null;
let loupeZoomed = false;
let peopleOpen = false;
let feedError = null;
let loadingMore = false;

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
  const m = mode === "light" ? "light" : "dark";
  root.setProperty("color-scheme", m);
  document.documentElement.dataset.mode = m;
}
on("tokens", (m) => applyTokens(m.mode, m.tokens || {}));

// ---------- prefs ----------
let prefsTimer = 0;
function savePrefs() {
  if (!opSet.has("prefs.set")) return;
  prefs.picks = [...picksSet].slice(-MAX_PICKS);
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => call("prefs.set", { value: prefs }).catch(() => {}), 500);
}
function applyVisualPrefs() {
  document.documentElement.dataset.scale = prefs.scale;
  document.documentElement.dataset.lamp = prefs.lamp;
  for (const b of $("scale-group").children) {
    b.classList.toggle("on", b.dataset.scale === prefs.scale);
  }
  $("btn-lamp").textContent = LAMP_LABEL[prefs.lamp] || "☀ Studio";
  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest ▾" : "Newest ▾";
  $("picks-count").textContent = String(picksSet.size);
  $("btn-picks").classList.toggle("on", filters.picksOnly);
}
function togglePick(id, cardEl) {
  if (picksSet.has(id)) picksSet.delete(id);
  else {
    if (picksSet.size >= MAX_PICKS) {
      const oldest = picksSet.values().next().value;
      picksSet.delete(oldest);
    }
    picksSet.add(id);
  }
  savePrefs();
  applyVisualPrefs();
  if (cardEl) {
    const picked = picksSet.has(id);
    cardEl.classList.toggle("picked", picked);
    const printEl = cardEl.querySelector(".hanging-print");
    if (printEl) printEl.classList.toggle("picked", picked);
    const pb = cardEl.querySelector(".pick-mark-btn");
    if (pb) pb.setAttribute("aria-pressed", String(picked));
  }
  if (openLoupeId === id) syncLoupePickButton(id);
  if (filters.picksOnly) renderSheets(feedToken, false);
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
  return Boolean(filters.q || filters.type || filters.person || filters.year !== null || filters.picksOnly);
}
function setFilters(patch) {
  filters = { ...filters, ...patch };
  $("q").value = filters.q;
  $("q-clear").hidden = !filters.q;
  for (const b of $("type-tabs").querySelectorAll("button[data-type]")) {
    b.classList.toggle("on", b.dataset.type === filters.type);
  }
  applyVisualPrefs();
  peopleOpen = false;
  if (patch.picksOnly !== undefined && Object.keys(patch).length === 1) {
    renderSheets(feedToken, false);
    updateChrome();
    return;
  }
  reloadFeed(false);
}

// ---------- chrome ----------
function updateChrome() {
  $("archive-title").textContent = archTitle;
  const totalTxt = summaryAll && typeof summaryAll.total === "number"
    ? plural(summaryAll.total, "frame", "frames")
    : plural(entries.length, "frame", "frames");
  $("frame-count").textContent = totalTxt;
  applyVisualPrefs();
  renderPeopleBar();
  renderActiveFilters();
  renderRollRail();
  $("load-more-wrap").hidden = !nextCursor;
}

function renderPeopleBar() {
  const bar = $("people-bar");
  const toggle = $("btn-people");
  toggle.setAttribute("aria-expanded", String(peopleOpen));
  if (!peopleOpen) { bar.hidden = true; return; }
  bar.hidden = false;
  clear(bar);
  const counts = new Map();
  if (summaryAll && Array.isArray(summaryAll.people)) {
    for (const r of summaryAll.people) counts.set(r.id, r.count);
  }
  const list = [...peopleById.values()]
    .map((p) => ({ p, count: counts.get(p.id) || 0, name: p.short_name || p.name }))
    .filter((x) => x.name)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
  if (!list.length) {
    bar.appendChild(el("span", "muted-note", "No people indexed in this archive yet."));
    return;
  }
  if (filters.person) bar.appendChild(btn("All People", "person-chip", () => setFilters({ person: "" })));
  for (const item of list) {
    const b = btn("", "person-chip" + (filters.person === item.p.id ? " on" : ""), () => {
      setFilters({ person: filters.person === item.p.id ? "" : item.p.id });
    });
    const dot = el("span", "person-dot");
    if (item.p.color) dot.style.background = item.p.color;
    b.appendChild(dot);
    b.appendChild(el("span", "", item.name));
    if (item.count) b.appendChild(el("span", "chip-cnt", String(item.count)));
    bar.appendChild(b);
  }
}

function renderActiveFilters() {
  const bar = $("active-filters");
  clear(bar);
  const items = [];
  if (filters.q) items.push({ label: `“${filters.q}”`, clear: () => setFilters({ q: "" }) });
  if (filters.person) items.push({ label: personName(filters.person) || "Person", clear: () => setFilters({ person: "" }) });
  if (filters.year !== null) items.push({ label: `Roll ${filters.year}`, clear: () => setFilters({ year: null }) });
  if (filters.picksOnly) items.push({ label: "Circled Selects", clear: () => setFilters({ picksOnly: false }) });
  if (!items.length) { bar.hidden = true; return; }
  bar.hidden = false;
  for (const it of items) {
    const pill = el("span", "filter-pill", it.label + " ");
    pill.appendChild(btn("✕", "", it.clear));
    bar.appendChild(pill);
  }
  bar.appendChild(btn("Clear all", "linkish", () => setFilters({ q: "", type: "", person: "", year: null, picksOnly: false })));
}

function renderRollRail() {
  const rail = $("roll-rail");
  clear(rail);
  const years = summaryAll && Array.isArray(summaryAll.years) ? summaryAll.years.slice() : [];
  if (years.length < 2) { rail.hidden = true; return; }
  years.sort((a, b) => prefs.order === "oldest" ? a.year - b.year : b.year - a.year);
  rail.hidden = false;
  rail.appendChild(btn("ALL ROLLS", "roll-pill" + (filters.year === null ? " on" : ""), () => setFilters({ year: null })));
  for (const y of years) {
    rail.appendChild(btn(`${y.year} · ${y.count}`, "roll-pill" + (filters.year === y.year ? " on" : ""), () => {
      setFilters({ year: filters.year === y.year ? null : y.year });
    }));
  }
}

// ---------- loading ----------
async function reloadFeed(append) {
  const tok = ++feedToken;
  feedError = null;
  if (append) {
    if (!nextCursor || loadingMore) return;
    loadingMore = true;
    $("btn-load-more").disabled = true;
    $("btn-load-more").textContent = "Developing…";
    try {
      const res = await call("timeline", {
        order: prefs.order,
        limit: 60,
        cursor: nextCursor,
        ...baseFilterArgs(true),
      });
      if (tok !== feedToken) return;
      entries.push(...(res.entries || []));
      nextCursor = res.next_cursor || null;
      renderSheets(tok, true);
      updateChrome();
    } catch (err) {
      if (tok !== feedToken) return;
      console.warn("load more failed", err);
    } finally {
      if (tok === feedToken) {
        loadingMore = false;
        $("btn-load-more").disabled = false;
        $("btn-load-more").textContent = "Load Earlier Film Rolls";
      }
    }
    return;
  }

  revokeURLs(gridURLs);
  loadingMore = false;
  const reqSummary = opSet.has("summary")
    ? call("summary", baseFilterArgs(false)).catch(() => null)
    : Promise.resolve(null);
  const reqEntries = call("timeline", {
    order: prefs.order,
    limit: 60,
    ...baseFilterArgs(true),
  });

  let res;
  try {
    const [sum, page] = await Promise.all([reqSummary, reqEntries]);
    if (tok !== feedToken) return;
    summaryAll = sum;
    res = page;
  } catch (err) {
    if (tok !== feedToken) return;
    feedError = err;
    entries = [];
    visibleEntries = [];
    nextCursor = null;
    renderSheets(tok, false);
    updateChrome();
    return;
  }

  entries = (res && res.entries) || [];
  nextCursor = (res && res.next_cursor) || null;
  renderSheets(tok, false);
  updateChrome();
}

// ---------- Contact Sheet Grouping & Rendering ----------
function groupIntoRolls(list) {
  const distinctYears = new Set(list.map((e) => yearOf(e.date)).filter((y) => y !== null));
  const useDecades = distinctYears.size > 12;
  const map = new Map();
  const rolls = [];
  for (const e of list) {
    const y = yearOf(e.date);
    let key, label;
    if (y === null) {
      key = "undated"; label = "Undated Proofs";
    } else if (useDecades) {
      const dec = Math.floor(y / 10) * 10;
      key = `d-${dec}`;
      label = dec >= 1000 ? `The ${dec}s` : `${dec}–${dec + 9}`;
    } else {
      key = `y-${y}`;
      label = String(y);
    }
    if (!map.has(key)) {
      const r = { key, label, items: [] };
      map.set(key, r);
      rolls.push(r);
    }
    map.get(key).items.push(e);
  }
  return rolls;
}

function renderSheets(tok, preserveURLs) {
  if (!preserveURLs) revokeURLs(gridURLs);
  const container = $("sheets-container");
  clear(container);
  frameCodes = new Map();

  if (feedError) {
    const box = el("div", "studio-notice");
    box.appendChild(el("div", "notice-code", "DARKROOM OFFLINE"));
    box.appendChild(el("h2", "", feedError.code === "unavailable" ? "Light Table Unavailable" : "Could Not Load Contact Sheet"));
    box.appendChild(el("p", "", feedError.message || "Please try again."));
    const acts = el("div", "notice-actions");
    acts.appendChild(btn("Retry", "accent-btn", () => reloadFeed(false)));
    box.appendChild(acts);
    container.appendChild(box);
    return;
  }

  visibleEntries = filters.picksOnly ? entries.filter((e) => picksSet.has(e.id)) : entries.slice();
  if (!visibleEntries.length) {
    const filtered = hasAnyFilter();
    const box = el("div", "studio-notice");
    box.appendChild(el("div", "notice-code", filtered ? "NO MATCHING FRAMES" : "UNEXPOSED ROLL"));
    box.appendChild(el("h2", "", filtered ? "Nothing on This Sheet" : "Your Light Table Is Ready"));
    box.appendChild(el("p", "", filtered
      ? (filters.picksOnly ? "Circle frames with the red grease pencil to collect selects here." : "Try clearing your search or switching film roll filters.")
      : "Add photographs, voice reels, video clips, or field notes to expose your first contact sheet."));
    const acts = el("div", "notice-actions");
    if (filtered) {
      acts.appendChild(btn("Clear Filters", "accent-btn", () => setFilters({ q: "", type: "", person: "", year: null, picksOnly: false })));
    } else {
      if (caps.can.record) acts.appendChild(btn("● Record First Frame", "accent-btn", () => doAction({ kind: "record" })));
      if (caps.can.new) acts.appendChild(btn("+ Add First Memory", "tool-btn", () => doAction({ kind: "new" })));
    }
    box.appendChild(acts);
    container.appendChild(box);
    return;
  }

  const rolls = groupIntoRolls(visibleEntries);
  let globalIdx = 0;
  rolls.forEach((roll, rIdx) => {
    const sec = el("section", "roll-sheet");
    const hdr = el("div", "roll-header");
    const tg = el("div", "roll-title-group");
    tg.appendChild(el("span", "roll-code", `LINE ${String(rIdx + 1).padStart(2, "0")}`));
    tg.appendChild(el("span", "roll-era", roll.label));
    hdr.appendChild(tg);
    hdr.appendChild(el("span", "roll-meta", plural(roll.items.length, "PRINT", "PRINTS")));
    sec.appendChild(hdr);

    const wall = el("div", "line-wall");
    const grid = el("div", "line-grid");
    roll.items.forEach((entry, idx) => {
      const code = frameCode(idx);
      frameCodes.set(entry.id, code);
      grid.appendChild(makeFrameCard(entry, code, tok, globalIdx++));
    });
    wall.appendChild(grid);
    sec.appendChild(wall);
    container.appendChild(sec);
  });
}

function makeTapeReelSVG() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 120 48");
  svg.setAttribute("class", "reel-svg");
  svg.setAttribute("aria-hidden", "true");
  const draw = (tag, attrs) => {
    const n = document.createElementNS(ns, tag);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    svg.appendChild(n);
  };
  draw("rect", { x: "6", y: "4", width: "108", height: "40", rx: "5", fill: "none", stroke: "currentColor", "stroke-width": "1.6" });
  draw("circle", { cx: "36", cy: "24", r: "13", fill: "none", stroke: "currentColor", "stroke-width": "1.6" });
  draw("circle", { cx: "36", cy: "24", r: "4", fill: "currentColor" });
  draw("circle", { cx: "84", cy: "24", r: "13", fill: "none", stroke: "currentColor", "stroke-width": "1.6" });
  draw("circle", { cx: "84", cy: "24", r: "4", fill: "currentColor" });
  draw("line", { x1: "49", y1: "24", x2: "71", y2: "24", stroke: "currentColor", "stroke-width": "1.3", "stroke-dasharray": "3 3" });
  return svg;
}

function makeFrameCard(entry, code, tok, globalIdx) {
  const picked = picksSet.has(entry.id);
  const slot = el("div", "print-slot" + (picked ? " picked" : ""));
  slot.dataset.entryId = entry.id;

  // Sculpted wooden clothespin gripping the drying wire
  const pin = el("div", "clothespin");
  pin.setAttribute("aria-hidden", "true");
  pin.appendChild(el("span", "pin-spring"));
  pin.appendChild(el("span", "pin-tag"));
  slot.appendChild(pin);

  const card = el("article", "hanging-print" + (picked ? " picked" : ""));
  card.style.setProperty("--tilt", `${TILTS[(globalIdx || 0) % TILTS.length]}deg`);

  const openBtn = btn("", "frame-open", () => unclipAndOpenLoupe(entry.id, slot));
  const vp = el("div", "frame-viewport");

  const phThumb = displayablePhoto(entry);
  const phAny = anyPhoto(entry);
  const audioM = primaryAV(entry, "audio");
  const videoM = primaryAV(entry, "video");

  if (phThumb) {
    vp.classList.add("photo-gloss");
    const img = el("img");
    img.alt = entry.title || "Photograph";
    vp.appendChild(img);
    call("media", { mediaId: phThumb.id, kind: "thumb", size: 400 })
      .then((b) => { if (tok === feedToken) img.src = trackURL(b, gridURLs); })
      .catch(() => {
        if (tok === feedToken && img.parentNode) {
          vp.classList.remove("photo-gloss");
          img.replaceWith(el("div", "neg-matte", "Image unavailable"));
        }
      });
  } else if (phAny) {
    const m = el("div", "neg-matte");
    m.appendChild(el("span", "", "External Negative"));
    m.appendChild(el("span", "", "Open to inspect"));
    vp.appendChild(m);
  } else if (videoM) {
    const c = el("div", "cine-card");
    c.appendChild(el("div", "cine-play", "▶"));
    c.appendChild(el("span", "", videoM.duration_sec ? `FILM · ${dur(videoM.duration_sec)}` : "FILM REEL"));
    vp.appendChild(c);
  } else if (audioM) {
    const r = el("div", "reel-card");
    const rh = el("div", "reel-head");
    rh.appendChild(el("span", "", "TAPE"));
    rh.appendChild(el("span", "", audioM.duration_sec ? dur(audioM.duration_sec) : "AUDIO"));
    r.appendChild(rh);
    r.appendChild(makeTapeReelSVG());
    if (entry.excerpt) r.appendChild(el("div", "reel-quote", entry.excerpt));
    vp.appendChild(r);
  } else {
    const n = el("div", "note-proof");
    n.appendChild(el("div", "note-proof-date", entry.date && entry.date.sort ? entry.date.sort : "UNDATED"));
    n.appendChild(el("div", "note-proof-title", entry.title || dateText(entry.date)));
    if (entry.excerpt) n.appendChild(el("div", "note-proof-excerpt", entry.excerpt));
    vp.appendChild(n);
  }
  openBtn.appendChild(vp);

  // Print margin (caption + date + frame code + grease-pencil select stamp)
  const cap = el("div", "print-caption");
  cap.appendChild(el("div", "frame-title", entry.title || dateText(entry.date)));
  const sub = el("div", "frame-sub");
  sub.appendChild(el("span", "", `${code} · ${entry.date && entry.date.sort ? entry.date.sort : dateText(entry.date)}`));
  if (entry.seal === "verified") sub.appendChild(el("span", "seal-dot", "◆"));
  cap.appendChild(sub);

  const pickBtn = el("button", "pick-mark-btn");
  pickBtn.type = "button";
  pickBtn.title = "Circle select with red grease pencil";
  pickBtn.setAttribute("aria-label", `Select print ${code}`);
  pickBtn.setAttribute("aria-pressed", String(picked));
  pickBtn.appendChild(el("span", "pick-circle"));
  pickBtn.addEventListener("click", (ev) => {
    ev.stopPropagation();
    togglePick(entry.id, slot);
  });

  card.appendChild(openBtn);
  const bottomRow = el("div", "print-margin");
  bottomRow.appendChild(cap);
  bottomRow.appendChild(pickBtn);
  cap.addEventListener("click", () => unclipAndOpenLoupe(entry.id, slot));
  cap.style.cursor = "pointer";
  card.appendChild(bottomRow);
  slot.appendChild(card);
  return slot;
}

// ---------- Unclip / Re-clip & Darkroom Proofing Bench Loupe ----------
function slotElById(id) {
  if (!id) return null;
  return document.querySelector(`.print-slot[data-entry-id="${CSS.escape(id)}"]`);
}
function markSlotTaken(id) {
  if (takenSlotId && takenSlotId !== id) {
    const prev = slotElById(takenSlotId);
    if (prev) prev.classList.remove("taken", "unclipping");
  }
  takenSlotId = id;
  const cur = slotElById(id);
  if (cur) {
    cur.classList.remove("unclipping");
    cur.classList.add("taken");
  }
}
function unclipAndOpenLoupe(entryId, slotEl) {
  clearTimeout(unclipTimer);
  // Clear any previously unclipping slot so rapid clicks never strand one invisible
  for (const n of document.querySelectorAll(".print-slot.unclipping")) n.classList.remove("unclipping");
  if (reduceMotion || !slotEl) {
    markSlotTaken(entryId);
    openLoupe(entryId);
    return;
  }
  slotEl.classList.add("unclipping");
  unclipTimer = setTimeout(() => {
    markSlotTaken(entryId);
    openLoupe(entryId);
  }, 260);
}

function syncLoupePickButton(id) {
  const b = $("loupe-pick-btn");
  const picked = picksSet.has(id);
  b.classList.toggle("active", picked);
  b.textContent = picked ? "● Circled Select" : "○ Circle Select";
  const stamp = $("loupe-meta-slot").querySelector(".envelope-stamp");
  if (stamp) stamp.hidden = !picked;
}

function closeLoupe() {
  clearTimeout(unclipTimer);
  loupeToken++;
  const returningId = takenSlotId || openLoupeId;
  openLoupeId = null;
  takenSlotId = null;
  loupeZoomed = false;
  revokeURLs(loupeURLs);
  for (const m of $("loupe-overlay").querySelectorAll("audio, video")) m.pause();
  $("loupe-overlay").hidden = true;
  clear($("loupe-media-slot"));
  clear($("loupe-meta-slot"));
  clear($("loupe-strip"));

  for (const n of document.querySelectorAll(".print-slot.taken, .print-slot.unclipping")) {
    n.classList.remove("taken", "unclipping");
  }
  if (!reduceMotion && returningId) {
    const slot = slotElById(returningId);
    if (slot) {
      slot.classList.remove("reclipping");
      void slot.offsetWidth;
      slot.classList.add("reclipping");
      setTimeout(() => slot.classList.remove("reclipping"), 580);
    }
  }
}

async function openLoupe(entryId) {
  const tok = ++loupeToken;
  openLoupeId = entryId;
  loupeZoomed = false;
  markSlotTaken(entryId);
  revokeURLs(loupeURLs);
  for (const m of $("loupe-overlay").querySelectorAll("audio, video")) m.pause();

  const overlay = $("loupe-overlay");
  overlay.hidden = false;
  const idx = visibleEntries.findIndex((e) => e.id === entryId);
  const fCode = frameCodes.get(entryId) || "01A";
  $("loupe-frame-code").textContent = `FRAME ${fCode}`;
  $("loupe-prev").disabled = idx <= 0;
  $("loupe-next").disabled = idx < 0 || idx >= visibleEntries.length - 1;
  $("loupe-zoom-btn").hidden = true;
  syncLoupePickButton(entryId);
  renderLoupeStrip(idx, tok);

  const mediaSlot = $("loupe-media-slot");
  const metaSlot = $("loupe-meta-slot");
  clear(mediaSlot);
  clear(metaSlot);
  mediaSlot.appendChild(el("p", "muted-note", "Developing print on proofing easel…"));

  let ent;
  try {
    ent = await call("entry", { id: entryId });
  } catch (err) {
    if (tok !== loupeToken) return;
    clear(mediaSlot);
    mediaSlot.appendChild(el("p", "muted-note", err.code === "not_found" ? "This frame is no longer available." : "Could not load frame: " + err.message));
    return;
  }
  if (tok !== loupeToken) return;
  clear(mediaSlot);

  // Media Stage (tactile physical darkroom mounts)
  const primaryPhoto = (ent.media || []).find((m) => m.kind === "photo");
  const primaryAudio = (ent.media || []).find((m) => m.kind === "audio");
  const primaryVideo = (ent.media || []).find((m) => m.kind === "video");

  if (primaryPhoto) {
    const mount = el("div", "loupe-print-mount");
    const wrap = el("div", "loupe-photo-wrap");
    const img = el("img");
    img.alt = ent.caption || ent.title || "Photograph";
    const toggleZoom = (ev) => {
      loupeZoomed = !loupeZoomed;
      wrap.classList.toggle("zoomed", loupeZoomed);
      $("loupe-zoom-btn").classList.toggle("active", loupeZoomed);
      $("loupe-zoom-btn").textContent = loupeZoomed ? "⌕ 1× Fit" : "⌕ 2× Loupe";
      if (loupeZoomed && ev && ev.clientX !== undefined) {
        const rect = img.getBoundingClientRect();
        const px = Math.max(0, Math.min(100, ((ev.clientX - rect.left) / rect.width) * 100));
        const py = Math.max(0, Math.min(100, ((ev.clientY - rect.top) / rect.height) * 100));
        img.style.transformOrigin = `${px}% ${py}%`;
      } else {
        img.style.transformOrigin = "center center";
      }
    };
    wrap.addEventListener("mousemove", (ev) => {
      if (!loupeZoomed) return;
      const rect = wrap.getBoundingClientRect();
      const px = Math.max(0, Math.min(100, ((ev.clientX - rect.left) / rect.width) * 100));
      const py = Math.max(0, Math.min(100, ((ev.clientY - rect.top) / rect.height) * 100));
      img.style.transformOrigin = `${px}% ${py}%`;
    });
    img.addEventListener("click", toggleZoom);
    $("loupe-zoom-btn").hidden = false;
    $("loupe-zoom-btn").classList.remove("active");
    $("loupe-zoom-btn").textContent = "⌕ 2× Loupe";
    $("loupe-zoom-btn").onclick = () => toggleZoom(null);

    wrap.appendChild(img);
    mount.appendChild(wrap);
    const mf = el("div", "mount-footer");
    mf.appendChild(el("span", "mount-title", ent.title || dateText(ent.date)));
    mf.appendChild(el("span", "mount-code", `${fCode} · ${ent.date && ent.date.sort ? ent.date.sort : dateText(ent.date)}`));
    mount.appendChild(mf);
    mediaSlot.appendChild(mount);

    const p = primaryPhoto.has_thumb
      ? call("media", { mediaId: primaryPhoto.id, kind: "thumb", size: 1080 })
      : call("media", { mediaId: primaryPhoto.id, kind: "original" });
    p.then((b) => { if (tok === loupeToken) img.src = trackURL(b, loupeURLs); })
      .catch(() => {
        if (tok === loupeToken) {
          $("loupe-zoom-btn").hidden = true;
          mount.replaceWith(el("p", "muted-note", "This photograph couldn't be displayed here (open it in Reader)."));
        }
      });
  } else if (primaryVideo) {
    const gate = el("div", "loupe-cine-gate");
    const gh = el("div", "gate-head");
    gh.appendChild(el("span", "", `35MM FILM GATE · FRAME ${fCode}`));
    gh.appendChild(el("span", "", primaryVideo.duration_sec ? dur(primaryVideo.duration_sec) : "REEL"));
    gate.appendChild(gh);
    const player = el("video");
    player.controls = true; player.preload = "metadata";
    gate.appendChild(player);
    call("media", { mediaId: primaryVideo.id, kind: "proxy" })
      .catch(() => call("media", { mediaId: primaryVideo.id, kind: "original" }))
      .then((b) => { if (tok === loupeToken) player.src = trackURL(b, loupeURLs); })
      .catch(() => { if (tok === loupeToken) player.replaceWith(el("p", "muted-note", "This film reel couldn't be played here.")); });
    const tr = primaryVideo.transcript || {};
    if (tr.status === "ready") karaoke(player, primaryVideo, gate, tr.text, tok);
    else if (tr.status === "pending") gate.appendChild(el("p", "muted-note", "Transcript pending."));
    else if (tr.status === "failed") gate.appendChild(el("p", "muted-note", "No transcript available."));
    if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
      gate.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: primaryVideo.id })));
    }
    mediaSlot.appendChild(gate);
  } else if (primaryAudio) {
    const deck = el("div", "loupe-tape-deck");
    const dh = el("div", "gate-head");
    dh.appendChild(el("span", "", `STUDIO TAPE DECK · FRAME ${fCode}`));
    dh.appendChild(el("span", "", primaryAudio.duration_sec ? dur(primaryAudio.duration_sec) : "AUDIO"));
    deck.appendChild(dh);
    deck.appendChild(makeTapeReelSVG());
    const player = el("audio");
    player.controls = true; player.preload = "metadata";
    deck.appendChild(player);
    call("media", { mediaId: primaryAudio.id, kind: "proxy" })
      .catch(() => call("media", { mediaId: primaryAudio.id, kind: "original" }))
      .then((b) => { if (tok === loupeToken) player.src = trackURL(b, loupeURLs); })
      .catch(() => { if (tok === loupeToken) player.replaceWith(el("p", "muted-note", "This recording couldn't be played here.")); });
    const tr = primaryAudio.transcript || {};
    if (tr.status === "ready") karaoke(player, primaryAudio, deck, tr.text, tok);
    else if (tr.status === "pending") deck.appendChild(el("p", "muted-note", "Transcript pending."));
    else if (tr.status === "failed") deck.appendChild(el("p", "muted-note", "No transcript available."));
    if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
      deck.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: primaryAudio.id })));
    }
    mediaSlot.appendChild(deck);
  } else {
    const sheet = el("div", "loupe-proof-sheet");
    const clip = el("div", "sheet-clip");
    clip.setAttribute("aria-hidden", "true");
    sheet.appendChild(clip);
    const lh = el("div", "sheet-log-head");
    lh.appendChild(el("span", "", `Exposure Log · Frame ${fCode}`));
    lh.appendChild(el("span", "", ent.date && ent.date.sort ? ent.date.sort : "UNDATED"));
    sheet.appendChild(lh);
    sheet.appendChild(el("h2", "", ent.title || dateText(ent.date)));
    if (ent.body_html) {
      const rich = el("div", "entry-rich");
      rich.innerHTML = ent.body_html; // Safe rich text v1 (SCHEMA §11.8).
      sheet.appendChild(rich);
    } else if (ent.text) {
      sheet.appendChild(el("p", "entry-text", ent.text));
    } else {
      sheet.appendChild(el("p", "muted-note", "No text or media attached to this frame."));
    }
    mediaSlot.appendChild(sheet);
  }

  // Right Rail: Negative Job Envelope
  const envHead = el("div", "envelope-header");
  const envInfo = el("div");
  envInfo.appendChild(el("div", "envelope-tag", `Job Envelope · ${fCode}`));
  envInfo.appendChild(el("h2", "rail-title", ent.title || dateText(ent.date)));
  envHead.appendChild(envInfo);
  const stamp = el("span", "envelope-stamp", "Select");
  stamp.hidden = !picksSet.has(entryId);
  envHead.appendChild(stamp);
  metaSlot.appendChild(envHead);

  const spec = el("div", "spec-grid");
  const addSpec = (k, v) => {
    spec.appendChild(el("div", "spec-k", k));
    spec.appendChild(el("div", "spec-v", v));
  };
  addSpec("Date", dateText(ent.date));
  if (ent.owner && ent.owner.display_name) addSpec("By", ent.owner.display_name);
  if (ent.place) addSpec("Place", ent.place);
  if (ent.filed_by_agent) addSpec("Origin", "Filed by agent");
  addSpec("Access", VIS_WORD[ent.visibility] || ent.visibility || "Private");
  metaSlot.appendChild(spec);

  if ((primaryPhoto || primaryAudio || primaryVideo) && (ent.text || ent.caption)) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Caption & Notes"));
    sec.appendChild(el("p", "muted-note", ent.caption || ent.text));
    metaSlot.appendChild(sec);
  }

  if (ent.world && ent.world.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "The World That Day"));
    const pins = new Set(ent.world_pins || []);
    const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    for (const w of sorted.slice(0, 6)) {
      const wi = el("div", "wire-item");
      const k = [pins.has(w.id) ? "◆ Pinned" : null, w.topic, w.source].filter(Boolean).join(" · ");
      if (k) wi.appendChild(el("div", "wire-kicker", k));
      wi.appendChild(el("div", "wire-head", w.headline));
      if (w.summary) wi.appendChild(el("div", "wire-sum", w.summary));
      if (w.source_url) wi.appendChild(btn("Source ↗", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      sec.appendChild(wi);
    }
    metaSlot.appendChild(sec);
  }

  const tagged = (ent.people || []).filter((id) => personName(id));
  if (tagged.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Mentioned"));
    const chips = el("div", "chips");
    for (const id of tagged) {
      const p = personOf(id);
      const b = btn("", "person-chip", () => { closeLoupe(); setFilters({ person: id }); });
      const dot = el("span", "person-dot");
      if (p && p.color) dot.style.background = p.color;
      b.appendChild(dot);
      b.appendChild(el("span", "", personName(id)));
      chips.appendChild(b);
    }
    sec.appendChild(chips);
    metaSlot.appendChild(sec);
  }

  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Sources"));
    for (const x of srcs) {
      sec.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
    }
    metaSlot.appendChild(sec);
  }

  const sealSec = el("div", "rail-sec");
  sealSec.appendChild(el("h3", "", "Archival Record"));
  const sl = ent.seal || {};
  const sealText = {
    verified: `◆ Sealed · block ${sl.btc_block ? sl.btc_block.toLocaleString() : "?"}`,
    pending: "◇ Sealing",
    failed: "✕ Seal check failed",
    none: "Unsealed",
  }[sl.status] || ("Seal: " + sl.status);
  sealSec.appendChild(el("span", "seal-badge" + (sl.status === "verified" ? " ok" : ""), sealText));
  const detail = [VIS_WORD[ent.visibility] || ent.visibility];
  if (ent.revisions && ent.revisions.length > 1) detail.push(`${ent.revisions.length} versions`);
  sealSec.appendChild(el("p", "muted-note", detail.join(" · ")));
  metaSlot.appendChild(sealSec);

  const actSec = el("div", "rail-sec");
  actSec.appendChild(el("h3", "", "Actions"));
  const acts = el("div", "rail-actions");
  if (ent.can && ent.can.edit) acts.appendChild(btn("Edit", "tool-btn", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) acts.appendChild(btn("Share", "tool-btn", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date && ent.date.sort && ent.date.precision === "exact") {
    acts.appendChild(btn("+ Same Day", "tool-btn", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  }
  if (ent.can && ent.can.delete) acts.appendChild(btn("Delete", "tool-btn danger", () => doAction({ kind: "delete", entryId: ent.id })));
  actSec.appendChild(acts);
  metaSlot.appendChild(actSec);
}

function renderLoupeStrip(activeIdx, tok) {
  const strip = $("loupe-strip");
  clear(strip);
  if (activeIdx < 0 || visibleEntries.length <= 1) { strip.hidden = true; return; }
  strip.hidden = false;
  const start = Math.max(0, activeIdx - 7);
  const end = Math.min(visibleEntries.length, start + 15);
  for (let i = start; i < end; i++) {
    const e = visibleEntries[i];
    const item = el("div", "strip-item");
    const code = frameCodes.get(e.id) || String(i + 1).padStart(2, "0") + "A";
    item.appendChild(el("span", "strip-code", code));
    const b = btn("", "strip-btn" + (i === activeIdx ? " on" : ""), () => openLoupe(e.id));
    b.title = e.title || dateText(e.date);
    const ph = displayablePhoto(e);
    if (ph) {
      const img = el("img");
      img.alt = e.title || "Frame";
      b.appendChild(img);
      call("media", { mediaId: ph.id, kind: "thumb", size: 400 })
        .then((blob) => { if (tok === loupeToken) img.src = trackURL(blob, loupeURLs); })
        .catch(() => {});
    } else {
      b.textContent = TYPE_SHORT[e.type] || "—";
    }
    item.appendChild(b);
    strip.appendChild(item);
  }
}

async function karaoke(player, m, wrap, fallbackText, tok) {
  let words = null;
  try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
  if (tok !== loupeToken) return;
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
      if (args.kind === "delete" && openLoupeId === args.entryId) closeLoupe();
      await reloadFeed(false);
      if (openLoupeId) openLoupe(openLoupeId);
    }
  } catch (err) {
    if (err.code !== "forbidden") console.warn("action failed", err);
  }
}

for (const b of $("type-tabs").querySelectorAll("button[data-type]")) {
  b.addEventListener("click", () => setFilters({ type: b.dataset.type }));
}
$("btn-picks").addEventListener("click", () => setFilters({ picksOnly: !filters.picksOnly }));
for (const b of $("scale-group").children) {
  b.addEventListener("click", () => {
    prefs.scale = b.dataset.scale;
    savePrefs();
    applyVisualPrefs();
  });
}
$("btn-lamp").addEventListener("click", () => {
  const i = LAMPS.indexOf(prefs.lamp);
  prefs.lamp = LAMPS[(i + 1) % LAMPS.length];
  savePrefs();
  applyVisualPrefs();
});
$("btn-people").addEventListener("click", () => {
  peopleOpen = !peopleOpen;
  renderPeopleBar();
});
$("btn-order").addEventListener("click", () => {
  prefs.order = prefs.order === "oldest" ? "newest" : "oldest";
  savePrefs();
  reloadFeed(false);
});
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));
$("btn-load-more").addEventListener("click", () => reloadFeed(true));

$("q").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); }
  else if (ev.key === "Escape") $("q").blur();
});
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
$("q-clear").addEventListener("click", () => setFilters({ q: "" }));

function togglePickById(id) {
  const slot = document.querySelector(`.print-slot[data-entry-id="${CSS.escape(id)}"]`);
  togglePick(id, slot);
}

$("loupe-close").addEventListener("click", closeLoupe);
$("loupe-pick-btn").addEventListener("click", () => {
  if (!openLoupeId) return;
  togglePickById(openLoupeId);
});
$("loupe-reader").addEventListener("click", () => {
  if (openLoupeId) call("open_reader", { entryId: openLoupeId }).catch(() => {});
});
$("loupe-prev").addEventListener("click", () => {
  const idx = visibleEntries.findIndex((e) => e.id === openLoupeId);
  if (idx > 0) openLoupe(visibleEntries[idx - 1].id);
});
$("loupe-next").addEventListener("click", () => {
  const idx = visibleEntries.findIndex((e) => e.id === openLoupeId);
  if (idx >= 0 && idx < visibleEntries.length - 1) openLoupe(visibleEntries[idx + 1].id);
});

// Two-finger trackpad & touch swipe inside Loupe stage
let wheelAcc = 0;
let lastWheelAt = 0;
let wheelLockUntil = 0;
$("loupe-stage").addEventListener("wheel", (ev) => {
  if (!openLoupeId || ev.ctrlKey || loupeZoomed) return;
  const ax = Math.abs(ev.deltaX);
  const ay = Math.abs(ev.deltaY);
  if (ax <= ay * 1.25 || ax < 2) return;
  ev.preventDefault();
  const now = performance.now();
  if (now < wheelLockUntil) return;
  if (now - lastWheelAt > 180) wheelAcc = 0;
  lastWheelAt = now;
  wheelAcc += ev.deltaX;
  if (Math.abs(wheelAcc) >= 40) {
    const dir = wheelAcc > 0 ? 1 : -1;
    wheelAcc = 0;
    wheelLockUntil = now + 520;
    const idx = visibleEntries.findIndex((e) => e.id === openLoupeId);
    const nextIdx = idx + dir;
    if (nextIdx >= 0 && nextIdx < visibleEntries.length) openLoupe(visibleEntries[nextIdx].id);
  }
}, { passive: false });

let touchX = null;
let touchY = null;
$("loupe-stage").addEventListener("touchstart", (ev) => {
  if (!openLoupeId || loupeZoomed || ev.touches.length !== 1) { touchX = null; return; }
  touchX = ev.touches[0].clientX;
  touchY = ev.touches[0].clientY;
}, { passive: true });
$("loupe-stage").addEventListener("touchend", (ev) => {
  if (touchX === null || !ev.changedTouches.length) return;
  const dx = ev.changedTouches[0].clientX - touchX;
  const dy = ev.changedTouches[0].clientY - touchY;
  touchX = null; touchY = null;
  if (Math.abs(dx) > 55 && Math.abs(dx) > Math.abs(dy) * 1.4) {
    const idx = visibleEntries.findIndex((e) => e.id === openLoupeId);
    const nextIdx = idx + (dx < 0 ? 1 : -1);
    if (nextIdx >= 0 && nextIdx < visibleEntries.length) openLoupe(visibleEntries[nextIdx].id);
  }
}, { passive: true });

document.addEventListener("keydown", (ev) => {
  if (ev.target instanceof HTMLInputElement || ev.target instanceof HTMLTextAreaElement || ev.target instanceof HTMLMediaElement) return;
  if (ev.key === "/") {
    ev.preventDefault();
    $("q").focus();
  } else if (ev.key === "Escape" && openLoupeId) {
    ev.preventDefault();
    closeLoupe();
  } else if (ev.key === "Escape" && peopleOpen) {
    ev.preventDefault();
    peopleOpen = false;
    renderPeopleBar();
  } else if (openLoupeId) {
    const idx = visibleEntries.findIndex((e) => e.id === openLoupeId);
    if (ev.key === "ArrowLeft" && idx > 0) {
      ev.preventDefault();
      openLoupe(visibleEntries[idx - 1].id);
    } else if (ev.key === "ArrowRight" && idx >= 0 && idx < visibleEntries.length - 1) {
      ev.preventDefault();
      openLoupe(visibleEntries[idx + 1].id);
    } else if ((ev.key === "p" || ev.key === "P") && openLoupeId) {
      ev.preventDefault();
      togglePickById(openLoupeId);
    } else if ((ev.key === "z" || ev.key === "Z") && !$("loupe-zoom-btn").hidden) {
      ev.preventDefault();
      $("loupe-zoom-btn").click();
    }
  }
});

on("changed", (m) => {
  if (session && m.archive && m.archive !== session.current_archive) return;
  reloadFeed(false);
  if (openLoupeId) openLoupe(openLoupeId);
});

// ---------- start ----------
async function init() {
  try {
    caps = await call("capabilities");
    opSet = new Set(caps.ops || []);
    session = await call("session");
  } catch (err) {
    feedError = err;
    renderSheets(++feedToken, false);
    updateChrome();
    return;
  }
  applyTokens(session.theme.mode, session.theme.tokens || {});
  const arch = (session.archives || []).find((a) => a.slug === session.current_archive);
  archTitle = arch ? arch.title : "Darkroom";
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
        if (["s", "m", "l"].includes(v.scale)) prefs.scale = v.scale;
        if (LAMPS.includes(v.lamp)) prefs.lamp = v.lamp;
        if (Array.isArray(v.picks)) {
          picksSet = new Set(v.picks.filter((x) => typeof x === "string").slice(-MAX_PICKS));
        }
      }
    }
  } catch (_) {}
  applyVisualPrefs();
  await reloadFeed(false);
}
init();
})();
