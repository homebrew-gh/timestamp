// Nightglass: a cypherpunk terminal cover flow for a TimeStamp archive.
// Built only from docs/THEME_API.md and theme-api-v1.schema.json.
(function () {
"use strict";
// The helper from docs/THEME_API.md section 4, minus `export`: a sandboxed
// theme has origin null, so ES module scripts are blocked by CORS.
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


const $ = (id) => document.getElementById(id);
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

// ---------- small helpers ----------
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
function hash(s) { let h = 2166136261; for (let i = 0; i < s.length; i++) { h ^= s.charCodeAt(i); h = Math.imul(h, 16777619); } return h >>> 0; }
const HUES = ["var(--accent)", "var(--neon2)", "var(--amber)", "var(--violet)"];
const hueFor = (id) => HUES[hash(id) % HUES.length];
const clamp = (v, a, b) => Math.max(a, Math.min(b, v));

const MONTHS = ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"];
function season(m) { return m <= 1 || m === 11 ? "WINTER" : m <= 4 ? "SPRING" : m <= 7 ? "SUMMER" : "AUTUMN"; }
function parts(day) {
  if (!day) return null;
  const [y, m, d] = day.split("-").map((x) => parseInt(x, 10));
  return { y, m: m - 1, d };
}
// FuzzyDate -> words. The person's own label always wins (THEME_API §6).
function dateText(fd) {
  if (!fd) return "UNDATED";
  if (fd.label) return fd.label;
  const s = parts(fd.sort || fd.start);
  if (!s) return "UNDATED";
  switch (fd.precision) {
    case "exact": return `${String(s.d).padStart(2, "0")} ${MONTHS[s.m]} ${s.y}`;
    case "month": return `${MONTHS[s.m]} ${s.y}`;
    case "season": return `${season(s.m)} ${s.y}`;
    case "year": return String(s.y);
    case "range": {
      const a = parts(fd.start), b = parts(fd.end);
      return a && b && a.y !== b.y ? `${a.y}–${b.y}` : String(s.y);
    }
    case "approx": return `C. ${s.y}`;
    default: return fd.sort || "UNDATED";
  }
}
function yearOf(fd) { const s = parts(fd && (fd.sort || fd.start)); return s ? s.y : null; }
function bigYear(fd) {
  const y = yearOf(fd);
  if (y === null) return "????";
  const approx = fd.precision === "approx" || fd.precision === "range";
  return (approx ? "~" : "") + String(y);
}
function dur(sec) {
  if (!sec && sec !== 0) return "";
  const s = Math.round(sec);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
const TYPE_WORD = { text: "TEXT", audio: "VOICE", video: "VIDEO", photo: "PHOTO" };

// ---------- blob cache (object URLs are revoked when evicted) ----------
const blobCache = new Map(); // key -> Promise<url>
const BLOB_MAX = 90;
function mediaURL(mediaId, kind, size) {
  const key = `${mediaId}|${kind}|${size || ""}`;
  if (blobCache.has(key)) {
    const p = blobCache.get(key);
    blobCache.delete(key); blobCache.set(key, p); // refresh LRU order
    return p;
  }
  const args = { mediaId, kind };
  if (size) args.size = size;
  const p = call("media", args).then((blob) => URL.createObjectURL(blob));
  p.catch(() => blobCache.delete(key));
  blobCache.set(key, p);
  while (blobCache.size > BLOB_MAX) {
    const [oldKey, oldP] = blobCache.entries().next().value;
    blobCache.delete(oldKey);
    oldP.then((u) => URL.revokeObjectURL(u), () => {});
  }
  return p;
}

// ---------- state ----------
let caps = null;
let session = null;
let peopleById = new Map();
let entries = [];
let nextCursor = null;
let loadToken = 0;
let filters = { q: "", type: "", person: "" };
let prefs = { lastId: null };
let pos = 0;       // where the flow is drawn (float)
let target = 0;    // where it is heading (int)
let centerIdx = -1;
let userMoved = false;
let detailOpen = false;

// ---------- tokens: follow light/dark, palettes and fonts ----------
const TOKEN_VARS = {
  "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text", "color.muted": "--muted",
  "color.accent": "--accent", "color.on_accent": "--on-accent", "color.danger": "--danger",
};
function applyTokens(mode, tokens) {
  const root = document.documentElement.style;
  for (const [k, v] of Object.entries(TOKEN_VARS)) if (typeof tokens[k] === "string") root.setProperty(v, tokens[k]);
  if (typeof tokens["font.body"] === "string") root.setProperty("--font-body", tokens["font.body"]);
  if (typeof tokens["font.heading"] === "string") root.setProperty("--font-mono", tokens["font.heading"]);
  if (typeof tokens.radius === "number") root.setProperty("--radius", Math.min(tokens.radius, 6) + "px");
  root.setProperty("color-scheme", mode === "light" ? "light" : "dark");
  document.documentElement.dataset.mode = mode;
}
on("tokens", (m) => applyTokens(m.mode, m.tokens || {}));

// ---------- prefs ----------
let prefsTimer = 0;
function savePrefs() {
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => call("prefs.set", { value: prefs }).catch(() => {}), 800);
}

// ---------- timeline loading ----------
function timelineArgs(cursor) {
  const a = { order: "oldest", limit: caps ? Math.min(200, caps.limits.timeline_max_limit || 200) : 200 };
  if (filters.q) a.q = filters.q;
  if (filters.type) a.types = [filters.type];
  if (filters.person) a.people = [filters.person];
  if (cursor) a.cursor = cursor;
  return a;
}

async function reload(keepId) {
  const token = ++loadToken;
  const wanted = keepId || null;
  entries = []; nextCursor = null; centerIdx = -1;
  for (const c of cards.values()) c.node.remove();
  cards.clear();
  showEmpty(null);
  let first = true;
  let cursor = null;
  do {
    let page;
    try {
      page = await call("timeline", timelineArgs(cursor));
    } catch (err) {
      if (token !== loadToken) return;
      if (first) showEmpty(err.code === "unavailable" ? "offline" : "error", err);
      return;
    }
    if (token !== loadToken) return;
    entries.push(...page.entries);
    nextCursor = page.next_cursor;
    cursor = nextCursor;
    if (first) {
      first = false;
      if (!entries.length) { showEmpty(filters.q || filters.type || filters.person ? "nomatch" : "empty"); updateReadout(true); drawTicks(); kick(); return; }
      pos = target = 0;
      userMoved = false;
    }
    // Land on the remembered memory once it turns up, unless the person already moved.
    if (wanted && !userMoved) {
      const i = entries.findIndex((e) => e.id === wanted);
      if (i >= 0) { target = i; pos = i; userMoved = true; }
    }
    drawTicks();
    kick();
  } while (cursor);
}

function showEmpty(kind, err) {
  const box = $("empty");
  clear(box);
  if (!kind) { box.hidden = true; return; }
  box.hidden = false;
  const msg = {
    empty: ["NO MEMORIES YET", "The node is quiet. Record the first memory."],
    nomatch: ["NOTHING MATCHES", "Try another search or clear the filters."],
    offline: ["SIGNAL LOST", "The archive can't be reached right now."],
    error: ["SOMETHING BROKE", err ? err.message : ""],
  }[kind];
  box.appendChild(el("div", "big", msg[0]));
  box.appendChild(el("div", "dim", msg[1]));
  const row = el("div", "d-actions");
  row.style.justifyContent = "center";
  if (kind === "empty" && caps && caps.can.record) row.appendChild(btn("● record", "neon", () => doAction({ kind: "record" })));
  if (kind === "empty" && caps && caps.can.new) row.appendChild(btn("+ new", "neon alt", () => doAction({ kind: "new" })));
  if (kind === "nomatch") row.appendChild(btn("clear filters", "neon alt", () => { setFilters({ q: "", type: "", person: "" }); }));
  if (kind === "offline" || kind === "error") row.appendChild(btn("retry", "neon", () => reload(currentId())));
  box.appendChild(row);
}

function currentId() { return entries[centerIdx] ? entries[centerIdx].id : prefs.lastId; }

// ---------- cards ----------
const cards = new Map(); // index -> { node, id }
const flow = $("flow");

function cardPx() {
  const h = stage ? stage.clientHeight : innerHeight * 0.5;
  return Math.round(clamp(Math.min(h * 0.6, innerWidth * 0.46), 130, 340));
}

function buildSleeve(e) {
  const hue = hueFor(e.id);
  const sleeve = el("div", "sleeve");
  sleeve.style.setProperty("--hue", hue);
  const photo = e.media.find((m) => m.kind === "photo" && m.has_thumb);
  const primary = e.media.find((m) => m.role === "primary") || e.media[0];

  const textSleeve = (kind, extra) => {
    const s = el("div", "s-" + kind);
    const k = el("div", "s-kicker");
    k.appendChild(el("span", "", TYPE_WORD[e.type] || String(e.type || "ENTRY").toUpperCase()));
    k.appendChild(el("span", "", extra || ""));
    s.appendChild(k);
    if (kind === "audio" || kind === "video") {
      const w = el("div", "wave");
      const h = hash(e.id);
      for (let i = 0; i < 18; i++) {
        const bar = el("i");
        bar.style.setProperty("--h", 20 + ((h >> (i % 24)) & 63) * 1.25 + "%");
        bar.style.setProperty("--d", (i * 0.07).toFixed(2) + "s");
        w.appendChild(bar);
      }
      s.appendChild(w);
    } else {
      s.appendChild(el("div", "s-year", bigYear(e.date)));
    }
    s.appendChild(el("div", "s-title", e.title || dateText(e.date)));
    return s;
  };

  if (photo) {
    const img = el("img");
    img.alt = e.title || "photo";
    img.decoding = "async";
    sleeve.appendChild(img);
    sleeve.appendChild(el("div", "tint"));
    const cap = el("div", "s-photo-cap");
    cap.appendChild(el("div", "s-kicker", bigYear(e.date)));
    cap.appendChild(el("div", "s-title", e.title || dateText(e.date)));
    sleeve.appendChild(cap);
    mediaURL(photo.id, "thumb", 400).then((u) => { img.src = u; }).catch(() => {
      sleeve.replaceChildren(textSleeve("text", "NO PREVIEW"));
    });
  } else if (e.type === "audio" || e.type === "video") {
    sleeve.appendChild(textSleeve(e.type, primary ? dur(primary.duration_sec) : ""));
  } else {
    sleeve.appendChild(textSleeve(e.type === "text" || e.type === "photo" ? "text" : "file", e.type === "photo" ? "NO PREVIEW" : ""));
  }
  if (e.seal === "verified") sleeve.appendChild(el("div", "badge", "◆ SEALED"));
  else if (e.seal === "pending") sleeve.appendChild(el("div", "badge", "◇ SEALING"));
  return sleeve;
}

function ensureCard(i) {
  let c = cards.get(i);
  if (c && c.id === entries[i].id) return c;
  if (c) c.node.remove();
  const e = entries[i];
  const node = el("div", "card");
  node.dataset.index = String(i);
  node.setAttribute("role", "button");
  node.setAttribute("aria-label", (e.title || dateText(e.date)) + ", " + dateText(e.date));
  node.appendChild(buildSleeve(e));
  node.appendChild(el("div", "shade"));
  node.appendChild(el("div", "sweep"));
  flow.appendChild(node);
  c = { node, id: e.id };
  cards.set(i, c);
  return c;
}

function layout() {
  const n = entries.length;
  const W = cardPx();
  document.documentElement.style.setProperty("--card", W + "px");
  const R = innerWidth < 640 ? 4 : 7;
  const c = Math.round(pos);
  const lo = Math.max(0, c - R), hi = Math.min(n - 1, c + R);
  for (const [i, card] of cards) if (i < lo || i > hi) { card.node.remove(); cards.delete(i); }
  for (let i = lo; i <= hi; i++) {
    const card = ensureCard(i);
    const d = i - pos;
    const a = clamp(d, -1, 1);
    const ad = Math.abs(d);
    const near = W * (innerWidth < 640 ? 0.62 : 0.78);
    const step = W * (innerWidth < 640 ? 0.16 : 0.27);
    const x = ad <= 1 ? d * near : Math.sign(d) * (near + (ad - 1) * step);
    const z = -Math.abs(a) * W * 0.5 - Math.max(0, ad - 1) * 6;
    const ry = -a * 68;
    card.node.style.transform = `translate3d(${x.toFixed(1)}px,0,${z.toFixed(1)}px) rotateY(${ry.toFixed(2)}deg)`;
    card.node.style.zIndex = String(1000 - Math.round(ad * 10));
    card.node.lastChild.previousSibling.style.opacity = String(Math.min(0.7, ad * 0.2));
    card.node.classList.toggle("center", i === c);
  }
  // scrub thumb
  $("thumb").style.left = (n > 1 ? (pos / (n - 1)) * 100 : 0) + "%";
  $("count").textContent = n ? `${String(c + 1).padStart(String(n).length, "0")}/${n}${nextCursor ? "+" : ""}` : "";
  if (c !== centerIdx && n) {
    centerIdx = c;
    onCenter();
  }
}

// ---------- motion ----------
let raf = 0;
let dragging = false;
function frame() {
  raf = 0;
  if (!dragging) {
    const diff = target - pos;
    if (Math.abs(diff) < 0.002) pos = target;
    else pos += diff * (reduceMotion ? 1 : Math.min(0.22, 0.12 + Math.abs(diff) * 0.01));
  }
  layout();
  if (!dragging && pos !== target) kick();
}
function kick() { if (!raf) raf = requestAnimationFrame(frame); }
function go(i) {
  if (!entries.length) return;
  userMoved = true;
  target = clamp(Math.round(i), 0, entries.length - 1);
  kick();
}

// ---------- readout ----------
let scrambleTimer = 0;
const GLYPHS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789#%&@$<>/\\";
function scramble(node, text) {
  clearInterval(scrambleTimer);
  if (reduceMotion) { node.textContent = text; return; }
  const chars = [...text];
  let frameNo = 0;
  const total = 14;
  scrambleTimer = setInterval(() => {
    frameNo++;
    const reveal = Math.floor((frameNo / total) * chars.length);
    node.textContent = chars.map((ch, i) => (i < reveal || ch === " " ? ch : GLYPHS[(Math.random() * GLYPHS.length) | 0])).join("");
    if (frameNo >= total) { clearInterval(scrambleTimer); node.textContent = text; }
  }, 28);
}
function personName(id) { const p = peopleById.get(id); return p ? (p.short_name || p.name) : null; }
function updateReadout(blank) {
  const e = entries[centerIdx];
  if (blank || !e) { $("r-date").textContent = ""; $("r-title").textContent = ""; $("r-meta").textContent = ""; return; }
  const d = $("r-date");
  d.textContent = dateText(e.date);
  d.classList.remove("flicker"); void d.offsetWidth; d.classList.add("flicker");
  scramble($("r-title"), e.title || dateText(e.date));
  const bits = [];
  const names = e.people.map(personName).filter(Boolean);
  if (names.length) bits.push(names.join(", "));
  if (e.place) bits.push(e.place);
  if (e.excerpt) bits.push(e.excerpt);
  $("r-meta").textContent = bits.join("  ·  ");
}
let centerTimer = 0;
function onCenter() {
  clearTimeout(centerTimer);
  centerTimer = setTimeout(() => {
    updateReadout();
    const e = entries[centerIdx];
    if (e && prefs.lastId !== e.id) { prefs.lastId = e.id; savePrefs(); }
  }, 70);
}

// ---------- scrubber ----------
function drawTicks() {
  const box = $("ticks");
  clear(box);
  const n = entries.length;
  if (n < 2) return;
  const width = $("track").clientWidth || 600;
  let lastLabelX = -999;
  let prevYear = null;
  for (let i = 0; i < n; i++) {
    const y = yearOf(entries[i].date);
    if (y === prevYear) continue;
    const decadeTurn = prevYear === null || Math.floor(y / 10) !== Math.floor(prevYear / 10);
    prevYear = y;
    const x = (i / (n - 1)) * width;
    if (!decadeTurn && n > 400) continue;
    const t = el("div", "tick" + (decadeTurn ? " major" : ""));
    t.style.left = (i / (n - 1)) * 100 + "%";
    if (decadeTurn && x - lastLabelX > 46) {
      t.appendChild(el("span", "", y < 0 ? String(y) : (y >= 1000 ? Math.floor(y / 10) * 10 + "s" : String(y))));
      lastLabelX = x;
    }
    box.appendChild(t);
  }
}
function trackTo(clientX) {
  const r = $("track").getBoundingClientRect();
  const f = clamp((clientX - r.left) / r.width, 0, 1);
  go(f * (entries.length - 1));
}
$("track").addEventListener("pointerdown", (ev) => {
  $("track").setPointerCapture(ev.pointerId);
  trackTo(ev.clientX);
  const move = (e) => trackTo(e.clientX);
  const up = () => { $("track").removeEventListener("pointermove", move); $("track").removeEventListener("pointerup", up); };
  $("track").addEventListener("pointermove", move);
  $("track").addEventListener("pointerup", up);
});
$("prev").addEventListener("click", () => go(target - 1));
$("next").addEventListener("click", () => go(target + 1));

// ---------- dragging, clicking, wheel ----------
const stage = $("stage");
let drag = null;
stage.addEventListener("pointerdown", (ev) => {
  if (!entries.length || ev.button !== 0) return;
  drag = { x: ev.clientX, start: pos, moved: false, lastX: ev.clientX, lastT: performance.now(), v: 0, id: ev.pointerId };
});
stage.addEventListener("pointermove", (ev) => {
  if (!drag) return;
  const dx = ev.clientX - drag.x;
  if (!drag.moved && Math.abs(dx) > 6) { drag.moved = true; dragging = true; stage.setPointerCapture(drag.id); userMoved = true; }
  if (!drag.moved) return;
  const now = performance.now();
  drag.v = (ev.clientX - drag.lastX) / Math.max(1, now - drag.lastT);
  drag.lastX = ev.clientX; drag.lastT = now;
  pos = clamp(drag.start - dx / (cardPx() * 0.32), -0.4, entries.length - 0.6);
  target = Math.round(pos);
  layout();
});
function endDrag(ev) {
  if (!drag) return;
  const d = drag; drag = null;
  if (d.moved) {
    dragging = false;
    go(pos - d.v * 4.5); // flick
    return;
  }
  const card = ev.target.closest && ev.target.closest(".card");
  if (!card) return;
  const i = parseInt(card.dataset.index, 10);
  if (i === Math.round(pos)) openDetail(entries[i]);
  else go(i);
}
stage.addEventListener("pointerup", endDrag);
stage.addEventListener("pointercancel", () => { if (drag && drag.moved) { dragging = false; go(pos); } drag = null; });

let wheelAcc = 0, wheelTimer = 0;
stage.addEventListener("wheel", (ev) => {
  if (!entries.length) return;
  ev.preventDefault();
  wheelAcc += Math.abs(ev.deltaX) > Math.abs(ev.deltaY) ? ev.deltaX : ev.deltaY;
  const stepPx = 60;
  while (Math.abs(wheelAcc) >= stepPx) { go(target + Math.sign(wheelAcc)); wheelAcc -= Math.sign(wheelAcc) * stepPx; }
  clearTimeout(wheelTimer); wheelTimer = setTimeout(() => { wheelAcc = 0; }, 160);
}, { passive: false });

document.addEventListener("keydown", (ev) => {
  if (detailOpen) { if (ev.key === "Escape") closeDetail(); return; }
  if (ev.target instanceof HTMLInputElement) { if (ev.key === "Escape") ev.target.blur(); return; }
  const k = ev.key;
  if (k === "ArrowRight" || k === "ArrowDown") go(target + 1);
  else if (k === "ArrowLeft" || k === "ArrowUp") go(target - 1);
  else if (k === "PageDown") go(target + 10);
  else if (k === "PageUp") go(target - 10);
  else if (k === "Home") go(0);
  else if (k === "End") go(entries.length - 1);
  else if ((k === "Enter" || k === " ") && entries[centerIdx]) openDetail(entries[centerIdx]);
  else if (k === "/") { $("q").focus(); }
  else return;
  ev.preventDefault();
});

// ---------- filters ----------
function setFilters(f) {
  filters = { ...filters, ...f };
  $("q").value = filters.q;
  for (const b of document.querySelectorAll(".types button")) b.classList.toggle("on", b.dataset.type === filters.type);
  const pill = $("filter-person");
  clear(pill);
  if (filters.person) {
    pill.hidden = false;
    pill.appendChild(el("span", "", "◎ " + (personName(filters.person) || "person")));
    pill.appendChild(btn("✕", "", () => setFilters({ person: "" })));
  } else pill.hidden = true;
  reload(currentId());
}
// No <form>: in a sandbox without allow-forms the submit event never fires.
$("q").addEventListener("keydown", (ev) => { if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); } });
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
for (const b of document.querySelectorAll(".types button")) b.addEventListener("click", () => setFilters({ type: b.dataset.type }));

// ---------- actions ----------
async function doAction(args) {
  try {
    const out = await call("action", args);
    if (out && out.done) {
      if (detailOpen) closeDetail(true);
      await reload(out.entryId || (args.kind === "delete" ? null : currentId()));
    }
  } catch (err) {
    if (err.code !== "forbidden") console.warn("action failed", err);
  }
}
$("btn-record").addEventListener("click", () => doAction({ kind: "record" }));
$("btn-new").addEventListener("click", () => doAction({ kind: "new" }));

// ---------- the back of the sleeve ----------
let detailURLs = [];
let detailToken = 0;
function sec(title) { const s = el("div", "d-sec"); s.appendChild(el("h3", "", title)); return s; }

async function openDetail(summary) {
  if (!summary) return;
  const token = ++detailToken;
  detailOpen = true;
  const box = $("detail"), body = $("d-body");
  $("detail-card").style.setProperty("--hue", hueFor(summary.id));
  clear(body);
  body.appendChild(el("div", "d-kicker", (TYPE_WORD[summary.type] || "ENTRY") + " · " + dateText(summary.date)));
  const h = el("h2", "d-title", summary.title || dateText(summary.date)); h.id = "d-title";
  body.appendChild(h);
  body.appendChild(el("div", "mutedsmall", "Decrypting…"));
  box.hidden = false;
  box.classList.remove("closing"); box.classList.add("opening");
  $("d-close").focus();

  let ent;
  try { ent = await call("entry", { id: summary.id }); }
  catch (err) {
    if (token !== detailToken) return;
    body.lastChild.textContent = err.code === "not_found" ? "This memory isn't available." : "Couldn't open it: " + err.message;
    return;
  }
  if (token !== detailToken) return;
  renderDetail(ent);
}

function renderDetail(ent) {
  const body = $("d-body");
  clear(body);
  body.appendChild(el("div", "d-kicker", (TYPE_WORD[ent.type] || "ENTRY") + " · " + dateText(ent.date)));
  const h = el("h2", "d-title", ent.title || dateText(ent.date)); h.id = "d-title";
  body.appendChild(h);
  const meta = [`by ${ent.owner ? ent.owner.display_name : "someone"}`, ent.visibility];
  if (ent.location && ent.location.label) meta.push(ent.location.label);
  else if (ent.place) meta.push(ent.place);
  if (ent.filed_by_agent) meta.push("filed by your agent");
  body.appendChild(el("div", "d-meta", meta.join("  ·  ")));

  // media
  for (const m of ent.media) {
    if (m.kind === "photo") {
      const img = el("img", "d-photo"); img.alt = ent.caption || ent.title || "photo";
      body.appendChild(img);
      const p = m.has_thumb ? call("media", { mediaId: m.id, kind: "thumb", size: 1080 }) : call("media", { mediaId: m.id, kind: "original" });
      p.then((b) => { const u = URL.createObjectURL(b); detailURLs.push(u); img.src = u; })
        .catch(() => { img.replaceWith(el("div", "mutedsmall", "This photo can't be shown here.")); });
    } else if (m.kind === "audio" || m.kind === "video") {
      const wrap = el("div");
      const player = el(m.kind); player.controls = true; player.preload = "metadata";
      wrap.appendChild(player);
      body.appendChild(wrap);
      call("media", { mediaId: m.id, kind: "proxy" })
        .catch(() => call("media", { mediaId: m.id, kind: "original" }))
        .then((b) => { const u = URL.createObjectURL(b); detailURLs.push(u); player.src = u; })
        .catch(() => { player.replaceWith(el("div", "mutedsmall", "This recording can't be played here.")); });
      const t = m.transcript || {};
      if (t.status === "ready") karaoke(player, m, wrap, t.text);
      else if (t.status === "pending") wrap.appendChild(el("div", "mutedsmall", "Transcript on its way."));
      else if (t.status === "failed") wrap.appendChild(el("div", "mutedsmall", "No transcript could be made."));
      if (ent.can && ent.can.correct_transcript && t.status === "ready") {
        wrap.appendChild(btn("correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: m.id })));
      }
    } else if (m.kind === "file") {
      body.appendChild(el("div", "mutedsmall", "An attached file (open it in the reader)."));
    }
  }

  if (ent.text) body.appendChild(el("p", "d-text", ent.text));
  if (ent.caption && ent.caption !== ent.text) body.appendChild(el("p", "d-text dim", ent.caption));

  // people
  if (ent.people.length) {
    const s = sec("Who's in it");
    const chips = el("div", "chips");
    for (const id of ent.people) {
      const name = personName(id);
      if (!name) continue;
      chips.appendChild(btn(name, "chip", () => { closeDetail(true); setFilters({ person: id }); }));
    }
    s.appendChild(chips);
    body.appendChild(s);
  }

  // the world that day
  if (caps.features.world_context || (ent.world && ent.world.length)) {
    const s = sec("The world that day");
    const pins = new Set(ent.world_pins || []);
    if (!ent.world || !ent.world.length) s.appendChild(el("div", "mutedsmall", "No transmissions recorded for this day."));
    for (const w of (ent.world || []).slice().sort((a, b) => (pins.has(b.id) - pins.has(a.id)))) {
      const row = el("div", "world-item");
      row.appendChild(el("div", "wt", (pins.has(w.id) ? "◆ " : "") + (w.time || w.topic || "").toString().toUpperCase()));
      row.appendChild(el("div", "wh", w.headline));
      const sub = el("div", "ws");
      sub.appendChild(document.createTextNode([w.topic, w.source].filter(Boolean).join(" · ") + (w.summary ? " — " + w.summary : "") + " "));
      if (w.source_url) sub.appendChild(btn("source", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      row.appendChild(sub);
      s.appendChild(row);
    }
    body.appendChild(s);
  }

  // sources
  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const s = sec("Sources");
    for (const x of srcs) s.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
    body.appendChild(s);
  }

  // seal
  const sealSec = sec("Seal");
  const sl = ent.seal || {};
  const sealText = {
    verified: `◆ Sealed in Bitcoin block ${sl.btc_block ? sl.btc_block.toLocaleString() : "?"}` + (sl.verified_utc ? ` · ${sl.verified_utc.slice(0, 10)}` : ""),
    pending: "◇ Stamped, waiting for a Bitcoin block",
    failed: "✕ Sealing failed",
    none: "Not sealed",
  }[sl.status] || "Seal: " + sl.status;
  sealSec.appendChild(el("div", "seal" + (sl.status === "verified" ? " ok" : ""), sealText));
  if (ent.revisions && ent.revisions.length > 1) sealSec.appendChild(el("div", "mutedsmall", `${ent.revisions.length} versions`));
  body.appendChild(sealSec);

  // actions
  const row = el("div", "d-actions");
  if (ent.can && ent.can.edit) row.appendChild(btn("edit", "neon alt", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) row.appendChild(btn("share", "neon alt", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new) row.appendChild(btn("+ memory for this day", "neon alt", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  row.appendChild(btn("open in reader", "ghost", () => call("open_reader", { entryId: ent.id }).catch(() => {})));
  if (ent.can && ent.can.delete) row.appendChild(btn("delete", "neon danger", () => doAction({ kind: "delete", entryId: ent.id })));
  body.appendChild(row);
}

// Word-by-word highlighting while a recording plays.
async function karaoke(player, m, wrap, fallbackText) {
  let words = null;
  try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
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
    words.forEach((w, i) => {
      spans[i].className = t >= w.start && t < w.end ? "now" : t >= w.end ? "said" : "todo";
    });
  };
  player.addEventListener("timeupdate", paint);
  player.addEventListener("seeked", paint);
}

function closeDetail(instant) {
  if (!detailOpen) return;
  detailOpen = false;
  detailToken++;
  const box = $("detail");
  for (const m of box.querySelectorAll("audio,video")) m.pause();
  const done = () => {
    box.hidden = true;
    box.classList.remove("closing", "opening");
    clear($("d-body"));
    detailURLs.forEach((u) => URL.revokeObjectURL(u));
    detailURLs = [];
    if (navigator.userActivation && navigator.userActivation.isActive) stage.focus();
  };
  if (instant || reduceMotion) return done();
  box.classList.remove("opening"); box.classList.add("closing");
  setTimeout(done, 260);
}
$("d-close").addEventListener("click", () => closeDetail());
$("detail").addEventListener("click", (ev) => { if (ev.target === $("detail")) closeDetail(); });

// ---------- cypherpunk terminal & perspective grid backdrop ----------
function startBackdrop() {
  const cv = $("backdrop"), ctx = cv.getContext("2d");
  if (!ctx) return;
  let w = 0, h = 0, cols = [], nodes = [];
  let bg = "#07080d", accent = "#ff3d8b", neon2 = "#19e3ff", muted = "#8f99b0", text = "#e4eefc", mono = "ui-monospace, Menlo, monospace";

  const HEX_TOKENS = [
    "sha256", "sig:ok", "ots", "blk", "key", "mac", "0x", "aes", "age", "hash", "node", "v1"
  ];
  const makeToken = (i) => {
    if (i % 5 === 0) return HEX_TOKENS[(i * 7 + ((Math.random() * 12) | 0)) % HEX_TOKENS.length];
    return ((Math.random() * 0xffff) | 0).toString(16).padStart(4, "0");
  };

  const readColors = () => {
    const cs = getComputedStyle(document.documentElement);
    bg = cs.getPropertyValue("--bg").trim() || bg;
    accent = cs.getPropertyValue("--accent").trim() || accent;
    neon2 = cs.getPropertyValue("--neon2").trim() || neon2;
    muted = cs.getPropertyValue("--muted").trim() || muted;
    text = cs.getPropertyValue("--text").trim() || text;
    mono = cs.getPropertyValue("--font-mono").trim() || mono;
  };

  const buildScene = () => {
    const dpr = Math.min(2, devicePixelRatio || 1);
    w = cv.clientWidth || innerWidth;
    h = cv.clientHeight || innerHeight;
    cv.width = Math.max(1, Math.round(w * dpr));
    cv.height = Math.max(1, Math.round(h * dpr));
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    const cell = w < 640 ? 64 : 84;
    const colCount = Math.max(6, Math.floor(w / (w < 640 ? 58 : 74)));
    cols = Array.from({ length: colCount }, (_, i) => {
      const x = ((i + 0.5) / colCount) * w;
      const distCenter = Math.abs(x - w * 0.5) / (w * 0.5); // 0 center .. 1 edge
      const len = 7 + (i % 5) * 2;
      const items = Array.from({ length: len }, (_, j) => makeToken(i * 13 + j));
      return {
        x,
        y: Math.random() * h * 0.55,
        speed: 0.14 + (i % 4) * 0.06 + Math.random() * 0.08,
        alpha: 0.065 + distCenter * 0.11,
        items,
        accent: i % 6 === 0,
        stepY: 16,
      };
    });

    nodes = [];
    const hy = h * 0.54;
    for (let gx = cell; gx < w; gx += cell) {
      for (let gy = cell; gy < hy - 16; gy += cell) {
        if (Math.random() < 0.22) {
          nodes.push({ x: gx, y: gy, phase: Math.random() * Math.PI * 2, accent: Math.random() < 0.35 });
        }
      }
    }
  };

  let tScroll = 0;
  let tPhase = 0;
  const draw = () => {
    const hy = h * 0.54;
    const cx = w * 0.5;
    const cell = w < 640 ? 64 : 84;

    ctx.clearRect(0, 0, w, h);

    // 1. Upper terminal coordinate grid + quiet crosshairs.
    ctx.lineWidth = 1;
    ctx.strokeStyle = neon2;
    ctx.globalAlpha = 0.055;
    ctx.beginPath();
    for (let x = cell; x < w; x += cell) {
      ctx.moveTo(x + 0.5, 0);
      ctx.lineTo(x + 0.5, hy);
    }
    for (let y = cell; y < hy; y += cell) {
      ctx.moveTo(0, y + 0.5);
      ctx.lineTo(w, y + 0.5);
    }
    ctx.stroke();

    ctx.globalAlpha = 0.13;
    ctx.beginPath();
    for (let x = cell; x < w; x += cell) {
      for (let y = cell; y < hy; y += cell) {
        ctx.moveTo(x - 3, y + 0.5); ctx.lineTo(x + 4, y + 0.5);
        ctx.moveTo(x + 0.5, y - 3); ctx.lineTo(x + 0.5, y + 4);
      }
    }
    ctx.stroke();

    // Subtle pulsing node highlights at selected grid intersections.
    for (const nd of nodes) {
      const pulse = reduceMotion ? 0.55 : 0.3 + 0.7 * (0.5 + 0.5 * Math.sin(tPhase * 1.1 + nd.phase));
      ctx.fillStyle = nd.accent ? accent : neon2;
      ctx.globalAlpha = 0.18 * pulse;
      ctx.fillRect(nd.x - 1.5, nd.y - 1.5, 3, 3);
    }

    // 2. Faint drifting SHA-256 / hex & signature telemetry streams in upper field.
    ctx.font = `10px ${mono}`;
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    for (const col of cols) {
      const totalH = col.items.length * col.stepY;
      for (let j = 0; j < col.items.length; j++) {
        let yy = (col.y + j * col.stepY) % (hy + totalH);
        yy -= totalH * 0.4;
        if (yy < 36 || yy > hy - 8) continue;
        const fadeBottom = Math.min(1, (hy - yy) / 90);
        const fadeTop = Math.min(1, (yy - 28) / 56);
        const head = j === col.items.length - 1;
        ctx.fillStyle = head ? (col.accent ? accent : neon2) : muted;
        ctx.globalAlpha = col.alpha * fadeTop * fadeBottom * (head ? 1.65 : 1);
        ctx.fillText(col.items[j], col.x, yy);
      }
    }

    // 3. Lower perspective wireframe grid from horizon to bottom edge.
    const floorH = h - hy;
    const rays = w < 640 ? 12 : 20;
    ctx.lineWidth = 1;
    for (let i = -rays; i <= rays; i++) {
      const f = i / rays;
      const bx = cx + f * w * 1.45;
      const edgeFade = 1 - Math.abs(f) * 0.52;
      const grad = ctx.createLinearGradient(cx, hy, bx, h);
      grad.addColorStop(0, "transparent");
      grad.addColorStop(0.18, i % 4 === 0 ? accent : neon2);
      grad.addColorStop(1, i % 4 === 0 ? accent : neon2);
      ctx.strokeStyle = grad;
      ctx.globalAlpha = (i % 4 === 0 ? 0.24 : 0.14) * edgeFade;
      ctx.beginPath();
      ctx.moveTo(cx + f * 30, hy);
      ctx.lineTo(bx, h);
      ctx.stroke();
    }

    const lines = 14;
    for (let i = 0; i < lines; i++) {
      const u = (i + tScroll) / lines;
      const p = Math.pow(u, 2.25);
      const y = hy + p * floorH;
      const accentRow = i % 4 === 0;
      ctx.strokeStyle = accentRow ? accent : neon2;
      ctx.globalAlpha = (accentRow ? 0.22 : 0.15) * (0.15 + 0.85 * p);
      ctx.beginPath();
      ctx.moveTo(0, y + 0.5);
      ctx.lineTo(w, y + 0.5);
      ctx.stroke();
    }

    // Soft horizon fog gradient so perspective lines emerge smoothly out of the terminal haze.
    ctx.globalAlpha = 1;
    const fog = ctx.createLinearGradient(0, hy, 0, hy + Math.min(90, floorH * 0.34));
    fog.addColorStop(0, bg);
    fog.addColorStop(1, "transparent");
    ctx.fillStyle = fog;
    ctx.fillRect(0, hy, w, Math.min(90, floorH * 0.34));

    // 4. Crisp phosphor horizon hairline with calibration ticks.
    const hGrad = ctx.createLinearGradient(0, hy, w, hy);
    hGrad.addColorStop(0, "transparent");
    hGrad.addColorStop(0.18, neon2);
    hGrad.addColorStop(0.5, text);
    hGrad.addColorStop(0.82, neon2);
    hGrad.addColorStop(1, "transparent");
    ctx.strokeStyle = hGrad;
    ctx.globalAlpha = 0.42;
    ctx.beginPath();
    ctx.moveTo(0, hy + 0.5);
    ctx.lineTo(w, hy + 0.5);
    ctx.stroke();

    const tickStep = w < 640 ? 48 : 64;
    ctx.strokeStyle = neon2;
    ctx.globalAlpha = 0.28;
    ctx.beginPath();
    for (let x = cx % tickStep; x < w; x += tickStep) {
      const dist = Math.abs(x - cx) / cx;
      if (dist > 0.92) continue;
      const th = Math.abs(x - cx) < 1 ? 6 : 3;
      ctx.moveTo(x + 0.5, hy - th);
      ctx.lineTo(x + 0.5, hy + th);
    }
    ctx.stroke();
    ctx.globalAlpha = 1;
  };

  readColors();
  buildScene();
  draw();

  addEventListener("resize", () => { buildScene(); draw(); });
  on("tokens", () => { readColors(); draw(); });

  if (reduceMotion) return;
  let last = performance.now();
  const step = (now) => {
    const dt = Math.min(0.05, (now - last) / 1000);
    last = now;
    if (!document.hidden) {
      tScroll = (tScroll + dt * 0.32) % 1;
      tPhase += dt;
      const hy = h * 0.54;
      for (let i = 0; i < cols.length; i++) {
        const col = cols[i];
        col.y += col.speed * dt * 60;
        const limit = hy + col.items.length * col.stepY;
        if (col.y > limit) {
          col.y -= limit;
          col.items[col.items.length - 1] = makeToken(i + ((now / 100) | 0));
        }
      }
      draw();
    }
    requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
}

addEventListener("resize", () => { drawTicks(); kick(); });

// ---------- start ----------
on("changed", (m) => {
  if (session && m.archive && m.archive !== session.current_archive) return;
  reload(currentId());
});

async function init() {
  try {
    caps = await call("capabilities");
    session = await call("session");
  } catch (err) {
    showEmpty(err.code === "unavailable" ? "offline" : "error", err);
    return;
  }
  applyTokens(session.theme.mode, session.theme.tokens || {});
  const arch = session.archives.find((a) => a.slug === session.current_archive);
  $("archive-title").textContent = arch ? arch.title : "TimeStamp";
  $("who").textContent = "// " + session.display_name;
  $("btn-record").hidden = !caps.can.record;
  $("btn-new").hidden = !caps.can.new;
  const ops = new Set(caps.ops);
  try {
    if (ops.has("people")) peopleById = new Map((await call("people")).people.map((p) => [p.id, p]));
  } catch (_) {}
  try {
    if (ops.has("prefs.get")) {
      const v = (await call("prefs.get")).value;
      if (v && typeof v === "object") prefs = { ...prefs, ...v };
    }
  } catch (_) {}
  startBackdrop();
  await reload(prefs.lastId);
}
init();
})();
