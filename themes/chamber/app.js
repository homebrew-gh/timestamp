// Chamber: a glass-walled circular archive rotunda lit from an overhead skylight oculus.
// Built from docs/THEME_API.md and theme-api-v1.schema.json only.
// One classic script, so it also runs on servers that block module scripts in the theme frame.
(function () {
"use strict";

// ---------- the helper from THEME_API.md section 4 ----------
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
const clamp = (v, a, b) => Math.max(a, Math.min(b, v));
const mod = (a, n) => ((a % n) + n) % n;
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
// Avatar colours: dark enough for white initials in both modes.
const SWATCH = ["#0e7490", "#0369a1", "#b45309", "#7e22ce", "#be185d", "#047857", "#4338ca", "#9a3412"];
const swatch = (key) => SWATCH[hash(key || "?") % SWATCH.length];
// A person's own colour (Person.color) when they have one, so they look the same in every theme.
const colorOf = (personId) => { const p = peopleById.get(personId); return (p && p.color) || swatch(personId); };
function initials(name) {
  const w = String(name || "?").trim().split(/\s+/).filter(Boolean);
  return ((w[0] || "?")[0] + (w.length > 1 ? w[w.length - 1][0] : "")).toUpperCase();
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
function parts(day) {
  if (!day) return null;
  const m = /^(-?\d{1,4})-(\d{2})-(\d{2})$/.exec(day);
  if (!m) return null;
  return { y: parseInt(m[1], 10), m: parseInt(m[2], 10) - 1, d: parseInt(m[3], 10) };
}
function season(m) { return m <= 1 || m === 11 ? "Winter" : m <= 4 ? "Spring" : m <= 7 ? "Summer" : "Autumn"; }
// FuzzyDate -> words. The person's own label always wins (THEME_API section 6).
function dateText(fd, long) {
  if (!fd) return "Undated";
  if (fd.label) return fd.label;
  const s = parts(fd.sort || fd.start);
  if (!s) return "Undated";
  switch (fd.precision) {
    case "exact": {
      const base = `${s.d} ${MONTHS[s.m]} ${s.y}`;
      if (!long || s.y < 1) return base;
      const dt = new Date(Date.UTC(2000, s.m, s.d)); dt.setUTCFullYear(s.y);
      return `${WEEKDAYS[dt.getUTCDay()]} ${base}`;
    }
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
function dayOfYear(fd) {
  const s = parts(fd && (fd.sort || fd.start));
  if (!s) return null;
  const a = Date.UTC(2001, s.m, s.d), b = Date.UTC(2001, 0, 1); // a common year keeps leap days harmless
  return Math.round((a - b) / 864e5);
}
function dur(sec) {
  if (!sec && sec !== 0) return "";
  const s = Math.round(sec);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
const TYPE_WORD = { text: "WRITTEN", audio: "VOICE", video: "VIDEO", photo: "PHOTO" };
const TYPE_LETTER = { text: "W", audio: "V", video: "R", photo: "P" };
const typeWord = (t) => TYPE_WORD[t] || String(t || "entry").toUpperCase();
function plateCode(e) {
  const y = yearOf(e.date), d = dayOfYear(e.date);
  const yy = y === null ? "????" : String(y);
  const dd = d === null ? "---" : String(d + 1).padStart(3, "0");
  return `ARC-${yy}.${dd}-${TYPE_LETTER[e.type] || "X"}`;
}

// ---------- blob cache (object URLs are revoked when evicted) ----------
const blobCache = new Map();
const BLOB_MAX = 60;
function mediaURL(mediaId, kind, size) {
  const key = `${mediaId}|${kind}|${size || ""}`;
  if (blobCache.has(key)) {
    const p = blobCache.get(key);
    blobCache.delete(key); blobCache.set(key, p);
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
let entries = [];        // newest first: turning the wall forward walks back in time
let loading = false;
let loadToken = 0;
let filters = { q: "", type: "", person: "" };
let prefs = { lastId: null, spin: true };
let pos = 0;             // where the wall is drawn, in panels (unbounded; wraps around the archive)
let target = 0;          // where it is easing to
let frontIdx = -1;
let lastInteract = -1e9;
let detailOpen = false;
let peopleChipsBuilt = false;

// ---------- tokens ----------
const TOKEN_VARS = {
  "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text", "color.muted": "--muted",
  "color.accent": "--accent", "color.on_accent": "--on-accent", "color.danger": "--danger",
};
function applyTokens(mode, tokens) {
  const root = document.documentElement.style;
  for (const [k, v] of Object.entries(TOKEN_VARS)) if (typeof tokens[k] === "string") root.setProperty(v, tokens[k]);
  if (typeof tokens["font.body"] === "string") root.setProperty("--font-body", tokens["font.body"]);
  if (typeof tokens["font.heading"] === "string") root.setProperty("--font-head", tokens["font.heading"]);
  if (typeof tokens.radius === "number") root.setProperty("--radius", clamp(tokens.radius, 0, 18) + "px");
  document.documentElement.dataset.mode = mode === "dark" ? "dark" : "light";
  atmoColors = null;
  if (drawAtmoNow) drawAtmoNow();
}
on("tokens", (m) => applyTokens(m.mode, m.tokens || {}));

// ---------- prefs ----------
let prefsTimer = 0;
function savePrefs() {
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => call("prefs.set", { value: prefs }).catch(() => {}), 900);
}
function paintToggles() {
  $("btn-spin").textContent = prefs.spin ? "SPIN ON" : "SPIN OFF";
  $("btn-spin").classList.toggle("on", !!prefs.spin);
}

// ---------- loading ----------
function timelineArgs(cursor) {
  const a = { order: "newest", limit: caps ? Math.min(200, caps.limits.timeline_max_limit || 200) : 200 };
  if (filters.q) a.q = filters.q;
  if (filters.type) a.types = [filters.type];
  if (filters.person) a.people = [filters.person];
  if (cursor) a.cursor = cursor;
  return a;
}

async function reload(keepId) {
  const token = ++loadToken;
  loading = true;
  entries = []; frontIdx = -1;
  for (const c of cards.values()) c.node.remove();
  cards.clear();
  showEmpty(null);
  let first = true, cursor = null, placed = !keepId;
  do {
    let page;
    try {
      page = await call("timeline", timelineArgs(cursor));
    } catch (err) {
      if (token !== loadToken) return;
      loading = false;
      if (first) showEmpty(err.code === "unavailable" ? "offline" : "error", err);
      return;
    }
    if (token !== loadToken) return;
    entries.push(...page.entries);
    cursor = page.next_cursor;
    if (first) {
      first = false;
      pos = target = 0;
      if (!entries.length) {
        loading = false;
        showEmpty(filters.q || filters.type || filters.person ? "nomatch" : "empty");
        paintHud(); drawYears(); drawDial(); return;
      }
    }
    // Land on the remembered memory when it turns up, unless the person already moved the wall.
    if (!placed) {
      const i = entries.findIndex((e) => e.id === keepId);
      if (i >= 0) { placed = true; if (performance.now() - lastInteract > 1500) pos = target = i; }
    }
    kick();
  } while (cursor);
  loading = false;
  drawYears();
  if (!peopleChipsBuilt && !filters.q && !filters.type && !filters.person) buildPeopleChips();
  kick();
}

function showEmpty(kind, err) {
  const box = $("empty");
  clear(box);
  document.body.classList.toggle("is-empty", !!kind);
  if (!kind) { box.hidden = true; return; }
  box.hidden = false;
  const msg = {
    empty: ["THE CHAMBER IS EMPTY", "Nothing hangs on the wall yet. Record or add the first memory."],
    nomatch: ["0 MATCHES", "No panel matches this search or filter."],
    offline: ["NO SIGNAL", "The archive can't be reached right now."],
    error: ["SOMETHING WENT WRONG", err ? err.message : ""],
  }[kind];
  box.appendChild(el("div", "mono kicker", msg[0]));
  box.appendChild(el("p", "", msg[1]));
  const row = el("div", "row");
  if (kind === "empty" && caps && caps.can.record) row.appendChild(btn("● RECORD", "mono cta", () => doAction({ kind: "record" })));
  if (kind === "empty" && caps && caps.can.new) row.appendChild(btn("+ NEW", "mono cta ghost-cta", () => doAction({ kind: "new" })));
  if (kind === "nomatch") row.appendChild(btn("CLEAR FILTERS", "mono cta", () => setFilters({ q: "", type: "", person: "" })));
  if (kind === "offline" || kind === "error") row.appendChild(btn("RETRY", "mono cta", () => reload(currentId())));
  box.appendChild(row);
}

function currentId() { return entries[frontIdx] ? entries[frontIdx].id : prefs.lastId; }
function personName(id) { const p = peopleById.get(id); return p ? (p.short_name || p.name) : null; }

// ---------- panels ----------
const ring = $("ring");
const stage = $("stage");
const cards = new Map(); // slot k (unbounded) -> { node, id }

function buildPanel(e) {
  const node = el("article", "card");
  node.setAttribute("role", "button");
  node.setAttribute("aria-label", `${e.title || dateText(e.date)}, ${dateText(e.date)}`);
  for (const c of ["tl", "tr", "bl", "br"]) node.appendChild(el("span", "corner " + c));
  node.appendChild(el("span", "sheen"));

  const top = el("div", "c-top");
  top.appendChild(el("span", "mono c-code", plateCode(e)));
  top.appendChild(el("span", "mono c-type", typeWord(e.type)));
  node.appendChild(top);
  node.appendChild(el("div", "mono c-date", dateText(e.date, true)));
  node.appendChild(el("h2", "c-title", e.title || dateText(e.date)));

  const body = el("div", "c-body");
  const photo = e.media.find((m) => m.kind === "photo" && m.has_thumb);
  const vid = e.media.find((m) => m.kind === "video");
  const voice = e.media.find((m) => m.kind === "audio");
  const textBox = (txt) => { const t = el("div", "c-text"); t.textContent = txt || "No words with this one."; return t; };
  if (e.type === "video" || (vid && !photo)) {
    const v = el("div", "c-video");
    const thumb = vid && vid.has_thumb ? vid : null;
    if (thumb) {
      const img = el("img"); img.alt = ""; img.decoding = "async"; v.appendChild(img);
      mediaURL(thumb.id, "thumb", 400).then((u) => { img.src = u; }).catch(() => img.remove());
    }
    v.appendChild(el("div", "c-play", "▶"));
    const hud = el("div", "mono c-vhud");
    hud.appendChild(el("span", "", "REEL"));
    hud.appendChild(el("span", "", vid ? dur(vid.duration_sec) : ""));
    v.appendChild(hud);
    body.appendChild(v);
  } else if (photo) {
    const img = el("img", "c-photo"); img.alt = e.title || "photo"; img.decoding = "async";
    body.appendChild(img);
    mediaURL(photo.id, "thumb", 400).then((u) => { img.src = u; }).catch(() => { img.replaceWith(textBox(e.excerpt || "This photo can't be shown here.")); });
  } else if (e.type === "audio" || voice) {
    const box = el("div", "c-voice");
    const w = el("div", "wave");
    const h = hash(e.id);
    for (let i = 0; i < 22; i++) {
      const bar = el("i");
      const amp = Math.abs(Math.sin((i + 1) * 0.65 + (h % 97)) * Math.cos(i * 0.28));
      bar.style.setProperty("--h", (6 + Math.round(amp * 26)) + "px");
      bar.style.setProperty("--d", (i * 0.06).toFixed(2) + "s");
      w.appendChild(bar);
    }
    box.appendChild(w);
    if (e.excerpt) box.appendChild(el("p", "c-quote", "“" + e.excerpt + "”"));
    const t = voice && voice.transcript === "ready" ? " · TRANSCRIPT" : "";
    box.appendChild(el("span", "mono c-dur", (voice ? dur(voice.duration_sec) : "") + t));
    body.appendChild(box);
  } else {
    body.appendChild(textBox(e.excerpt));
  }
  node.appendChild(body);

  // The avatar is whose memory it is (author), else whoever filed it, in the person's own colour when set.
  const foot = el("div", "c-foot");
  const ownerName = e.owner ? e.owner.display_name : "Someone";
  const authorName = e.author ? personName(e.author) : null;
  const faceId = authorName ? e.author : e.owner && e.owner.person_id;
  const faceName = authorName || ownerName;
  const av = el("span", "avatar", initials(faceName));
  av.style.setProperty("--c", faceId ? colorOf(faceId) : swatch(e.owner ? e.owner.username : ownerName));
  av.title = authorName ? `${authorName}'s memory, filed by ${ownerName}` : `Filed by ${ownerName}`;
  foot.appendChild(av);
  const names = e.people.filter((id) => id !== e.author).map(personName).filter(Boolean);
  foot.appendChild(el("span", "c-owner", faceName + (names.length ? " · " + names.slice(0, 2).join(", ") + (names.length > 2 ? "…" : "") : "")));
  if (e.seal === "verified") foot.appendChild(el("span", "mono c-seal", "◆ SEALED"));
  else if (e.seal === "pending") foot.appendChild(el("span", "mono c-seal", "◇ SEALING"));
  node.appendChild(foot);
  return node;
}

function geometry() {
  const sw = stage.clientWidth || innerWidth, sh = stage.clientHeight || innerHeight * 0.7;
  const phone = sw < 640;
  const room = Math.max(160, sh - (phone ? 70 : 84));
  const W = Math.round(clamp(Math.min(sw * (phone ? 0.52 : 0.25), room * 0.7), 150, 310));
  const H = Math.round(clamp(W * 1.02, 170, room * 0.95));
  const n = entries.length;
  const slotsMax = phone ? 8 : sw < 1000 ? 12 : 14;
  const S = Math.max(1, Math.min(slotsMax, n));
  const R = Math.max((S * W * 1.12) / (2 * Math.PI), W * 0.8);
  return { sw, sh, W, H, S, R, phone };
}

let geo = null;
function layout() {
  const n = entries.length;
  if (!n) { for (const c of cards.values()) c.node.remove(); cards.clear(); return; }
  geo = geometry();
  const { W, H, S, R, phone } = geo;
  const root = document.documentElement.style;
  root.setProperty("--cw", W + "px");
  root.setProperty("--ch", H + "px");
  stage.style.perspective = Math.round(R * 1.3 + (phone ? 380 : 460)) + "px";
  ring.classList.toggle("narrow", W < 210);
  ring.style.top = phone ? "43%" : "39%";
  ring.style.transform = `translateZ(${(-R).toFixed(1)}px) rotateX(-3deg)`;

  const c = Math.round(pos);
  const lo = c - Math.floor((S - 1) / 2), hi = lo + S - 1;
  for (const [k, card] of cards) if (k < lo || k > hi || card.id !== entries[mod(k, n)].id) { card.node.remove(); cards.delete(k); }
  const step = 360 / S;
  for (let k = lo; k <= hi; k++) {
    let card = cards.get(k);
    if (!card) {
      const e = entries[mod(k, n)];
      const node = buildPanel(e);
      node.dataset.slot = String(k);
      ring.appendChild(node);
      card = { node, id: e.id };
      cards.set(k, card);
    }
    const a = (k - pos) * step;
    const cos = Math.cos((a * Math.PI) / 180);
    const face = (cos + 1) / 2;
    const s = card.node.style;
    s.transform = `rotateY(${a.toFixed(2)}deg) translateZ(${R.toFixed(1)}px)`;
    s.opacity = (S === 1 ? 1 : 0.18 + 0.82 * Math.pow(face, 1.6)).toFixed(3);
    s.visibility = cos < -0.05 ? "hidden" : "visible";
    card.node.classList.toggle("front", k === c);
  }
  const fi = mod(c, n);
  if (fi !== frontIdx) { frontIdx = fi; onFront(); }
  if (drawAtmoNow && reduceMotion) drawAtmoNow();
}

// ---------- motion ----------
// Left alone, the wall turns by itself: it glides one panel on, rests on it, and glides on again.
let raf = 0, dragging = false, restUntil = 0;
const REST_MS = 4200;
function idle(now) { return now - lastInteract > 7000; }
function spinning(now) {
  return prefs.spin && !reduceMotion && !detailOpen && !dragging && entries.length > 1 && idle(now) && !document.hidden;
}
function frame(now) {
  raf = 0;
  if (spinning(now) && pos === target) {
    if (!restUntil) restUntil = now + REST_MS;
    else if (now >= restUntil) { target = Math.round(pos) + 1; restUntil = 0; }
  } else if (!spinning(now)) restUntil = 0;
  if (!dragging) {
    const diff = target - pos;
    const auto = spinning(now);
    if (Math.abs(diff) < 0.002) pos = target;
    else pos += diff * (reduceMotion ? 1 : auto ? 0.035 : Math.min(0.2, 0.1 + Math.abs(diff) * 0.012));
  }
  layout();
  if (!dragging && pos !== target) kick();
  else if (spinning(now)) later(Math.max(16, restUntil ? restUntil - now : 16));
  else if (prefs.spin && !reduceMotion) later(1000);
}
let wake = 0;
function later(ms) { clearTimeout(wake); wake = setTimeout(kick, ms); }
function kick() { if (!raf) raf = requestAnimationFrame(frame); }
function touch() { lastInteract = performance.now(); }
function go(k) {
  if (!entries.length) return;
  touch();
  target = Math.round(k);
  kick();
}
// Nearest slot that shows entry i.
function slotFor(i) {
  const n = entries.length;
  const c = Math.round(target);
  let d = mod(i - mod(c, n), n);
  if (d > n / 2) d -= n;
  return c + d;
}

// ---------- the readout ----------
function paintHud() {
  const e = entries[frontIdx];
  const n = entries.length;
  $("count").textContent = n ? `${String(frontIdx + 1).padStart(2, "0")} / ${String(n).padStart(2, "0")}${loading ? "+" : ""}` : "—";
  $("hud-date").textContent = e ? dateText(e.date, true) + (e.place ? " · " + e.place : "") : "";
  const t = $("hud-title");
  t.textContent = e ? e.title || dateText(e.date) : "";
  if (e && !reduceMotion) { t.classList.remove("flash"); void t.offsetWidth; t.classList.add("flash"); }
  $("btn-open").disabled = !e;
  for (const b of $("years").children) b.classList.toggle("on", !!e && b.dataset.key === yearKey(yearOf(e.date)));
}
let frontTimer = 0;
function onFront() {
  clearTimeout(frontTimer);
  frontTimer = setTimeout(() => {
    paintHud();
    drawDial();
    const e = entries[frontIdx];
    // Only remember a panel the person chose, not one the wall drifted to.
    if (e && !idle(performance.now()) && prefs.lastId !== e.id) { prefs.lastId = e.id; savePrefs(); }
    const yb = $("years").querySelector(".on");
    if (yb && yb.scrollIntoView && !detailOpen) yb.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, 90);
}

// ---------- years strip ----------
let decades = false;
function yearKey(y) { return y === null ? "?" : decades ? String(Math.floor(y / 10) * 10) : String(y); }
function drawYears() {
  const box = $("years");
  clear(box);
  const years = [];
  for (const e of entries) { const y = yearOf(e.date); if (!years.includes(y)) years.push(y); }
  decades = years.length > 14;
  const seen = new Set();
  for (const e of entries) {
    const key = yearKey(yearOf(e.date));
    if (seen.has(key)) continue;
    seen.add(key);
    const idx = entries.indexOf(e);
    const b = btn(key === "?" ? "UNDATED" : decades ? key + "s" : key, "mono yr", () => go(slotFor(idx)));
    b.dataset.key = key;
    box.appendChild(b);
  }
  paintHud();
}

// ---------- people chips ----------
function buildPeopleChips() {
  const box = $("people");
  clear(box);
  const count = new Map();
  for (const e of entries) for (const id of e.people) count.set(id, (count.get(id) || 0) + 1);
  const top = [...peopleById.values()]
    .filter((p) => p.kind === "person" && count.get(p.id))
    .sort((a, b) => count.get(b.id) - count.get(a.id) || a.name.localeCompare(b.name))
    .slice(0, 6);
  if (!top.length) { box.hidden = true; box.previousElementSibling.hidden = true; return; }
  peopleChipsBuilt = true;
  box.hidden = false; box.previousElementSibling.hidden = false;
  box.appendChild(chip("EVERYONE", "", null));
  for (const p of top) {
    const label = (p.short_name || p.name).trim().split(/\s+/)[0].toUpperCase();
    box.appendChild(chip(label, p.id, colorOf(p.id)));
  }
  paintPeopleChips();
  function chip(label, id, color) {
    const b = btn("", "mono chip", () => setFilters({ person: id }));
    b.dataset.person = id;
    if (color) { const i = el("i"); i.style.setProperty("--c", color); b.appendChild(i); }
    b.appendChild(document.createTextNode(label));
    b.title = id ? (peopleById.get(id) || {}).name || "" : "Everyone";
    return b;
  }
}
function paintPeopleChips() {
  const box = $("people");
  let found = false;
  for (const b of box.children) { const onNow = b.dataset.person === filters.person; b.classList.toggle("on", onNow); found ||= onNow; }
  // A person picked from an open panel who isn't among the chips gets a chip of their own.
  if (!found && filters.person) {
    const b = btn("◎ " + (personName(filters.person) || "PERSON").toUpperCase() + " ✕", "mono chip on extra", () => setFilters({ person: "" }));
    b.dataset.person = filters.person;
    box.appendChild(b);
  }
  for (const b of [...box.querySelectorAll(".extra")]) if (b.dataset.person !== filters.person) b.remove();
}

// ---------- dial: this memory's year, as an orbit ----------
const SVGNS = "http://www.w3.org/2000/svg";
function sv(tag, attrs, cls) {
  const n = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, String(v));
  if (cls) n.setAttribute("class", cls);
  return n;
}
const RING_FOR = { text: 52, photo: 62, audio: 72, video: 82 };
let dialPoints = [];
function drawDial() {
  const svg = $("dial");
  if (!svg || getComputedStyle($("dial-dock")).display === "none") return;
  clear(svg);
  const e = entries[frontIdx];
  const y = e ? yearOf(e.date) : null;
  $("dial-year").textContent = y === null ? "—" : String(y);
  const cx = 110, cy = 110;
  for (const r of [52, 62, 72, 82, 96]) svg.appendChild(sv("circle", { cx, cy, r }, "ringline"));
  for (let i = 0; i < 48; i++) {
    const a = (i / 48) * 2 * Math.PI - Math.PI / 2;
    const major = i % 4 === 0;
    const r1 = 92, r2 = major ? 101 : 97;
    svg.appendChild(sv("line", { x1: cx + r1 * Math.cos(a), y1: cy + r1 * Math.sin(a), x2: cx + r2 * Math.cos(a), y2: cy + r2 * Math.sin(a) }, "tick" + (major ? " major" : "")));
    if (major) {
      const t = sv("text", { x: cx + 110 * Math.cos(a), y: cy + 110 * Math.sin(a) }, "mlabel");
      t.textContent = MONTHS[i / 4][0];
      svg.appendChild(t);
    }
  }
  dialPoints = [];
  if (y !== null) {
    entries.forEach((x, i) => {
      if (yearOf(x.date) !== y) return;
      const d = dayOfYear(x.date);
      if (d === null) return;
      const a = (d / 365) * 2 * Math.PI - Math.PI / 2;
      const r = RING_FOR[x.type] || 90;
      const dot = sv("circle", { cx: cx + r * Math.cos(a), cy: cy + r * Math.sin(a), r: i === frontIdx ? 4.2 : 2.8 }, "dot" + (i === frontIdx ? " cur" : ""));
      const tt = sv("title", {}); tt.textContent = (x.title || dateText(x.date)) + " · " + dateText(x.date);
      dot.appendChild(tt);
      dot.addEventListener("click", () => go(slotFor(i)));
      svg.appendChild(dot);
      dialPoints.push({ i, a: (d / 365) * 360 });
    });
  }
  const d = e ? dayOfYear(e.date) : null;
  const g = sv("g", {}, "needle");
  g.appendChild(sv("line", { x1: cx, y1: cy - 30, x2: cx, y2: cy - 96 }));
  g.appendChild(sv("circle", { cx, cy: cy - 96, r: 3.5 }, "needle-tip"));
  g.style.transform = `rotate(${d === null ? 0 : (d / 365) * 360}deg)`;
  svg.appendChild(g);
  const s = e ? parts(e.date.sort) : null;
  // The person's own label can be long; the dial shows the plain date and the HUD shows the label.
  const dialDay = !e || !s ? "—" : { exact: `${s.d} ${MONTHS[s.m]}`, month: MONTHS[s.m], season: season(s.m) }[e.date.precision] || "≈";
  $("dial-day").textContent = dialDay;
  $("dial-sub").textContent = dialPoints.length ? `${dialPoints.length} IN ${y}` : "";
}
// Drag around the dial to move to the nearest memory of that year.
$("dial").addEventListener("pointerdown", (ev) => {
  if (!dialPoints.length) return;
  const svg = $("dial");
  svg.setPointerCapture(ev.pointerId);
  let last = -1;
  const pick = (cx, cy) => {
    const r = svg.getBoundingClientRect();
    const ang = (Math.atan2(cy - (r.top + r.height / 2), cx - (r.left + r.width / 2)) * 180) / Math.PI + 90;
    const deg = mod(ang, 360);
    let best = dialPoints[0], bd = 1e9;
    for (const p of dialPoints) { const dd = Math.abs(mod(p.a - deg + 180, 360) - 180); if (dd < bd) { bd = dd; best = p; } }
    if (best.i !== last) { last = best.i; go(slotFor(best.i)); }
  };
  const move = (e) => pick(e.clientX, e.clientY);
  const up = () => { svg.removeEventListener("pointermove", move); svg.removeEventListener("pointerup", up); };
  svg.addEventListener("pointermove", move);
  svg.addEventListener("pointerup", up);
  if (ev.target.tagName !== "circle" || !ev.target.classList.contains("dot")) pick(ev.clientX, ev.clientY);
});

// ---------- input: drag, click, wheel, keys ----------
let drag = null;
stage.addEventListener("pointerdown", (ev) => {
  if (!entries.length || ev.button !== 0) return;
  touch();
  drag = { x: ev.clientX, start: pos, moved: false, lastX: ev.clientX, lastT: performance.now(), v: 0, id: ev.pointerId };
});
stage.addEventListener("pointermove", (ev) => {
  if (!drag) return;
  const dx = ev.clientX - drag.x;
  if (!drag.moved && Math.abs(dx) > 6) { drag.moved = true; dragging = true; stage.setPointerCapture(drag.id); }
  if (!drag.moved) return;
  touch();
  const now = performance.now();
  drag.v = (ev.clientX - drag.lastX) / Math.max(1, now - drag.lastT);
  drag.lastX = ev.clientX; drag.lastT = now;
  const pxPerPanel = geo ? (2 * Math.PI * geo.R) / geo.S * 0.55 : 160;
  pos = drag.start - dx / pxPerPanel;
  target = Math.round(pos);
  layout();
});
function endDrag(ev) {
  if (!drag) return;
  const d = drag; drag = null;
  if (d.moved) { dragging = false; go(pos - d.v * 3.2); return; }
  const card = ev.target.closest && ev.target.closest(".card");
  if (!card) return;
  const k = parseInt(card.dataset.slot, 10);
  if (k === Math.round(pos)) openDetail(entries[mod(k, entries.length)]);
  else go(k);
}
stage.addEventListener("pointerup", endDrag);
stage.addEventListener("pointercancel", () => { if (drag && drag.moved) { dragging = false; go(pos); } drag = null; });

let wheelAcc = 0, wheelTimer = 0;
stage.addEventListener("wheel", (ev) => {
  if (!entries.length) return;
  ev.preventDefault();
  wheelAcc += Math.abs(ev.deltaX) > Math.abs(ev.deltaY) ? ev.deltaX : ev.deltaY;
  while (Math.abs(wheelAcc) >= 70) { go(target + Math.sign(wheelAcc)); wheelAcc -= Math.sign(wheelAcc) * 70; }
  clearTimeout(wheelTimer); wheelTimer = setTimeout(() => { wheelAcc = 0; }, 160);
}, { passive: false });

document.addEventListener("keydown", (ev) => {
  if (detailOpen) {
    if (ev.key === "Escape") { closeDetail(); return; }
    if (ev.target instanceof HTMLInputElement || ev.target instanceof HTMLMediaElement) return;
    if (ev.key === "ArrowLeft") { ev.preventDefault(); stepDetail(-1); }
    else if (ev.key === "ArrowRight") { ev.preventDefault(); stepDetail(1); }
    return;
  }
  if (ev.target instanceof HTMLInputElement) { if (ev.key === "Escape") ev.target.blur(); return; }
  if (ev.target instanceof HTMLButtonElement && (ev.key === "Enter" || ev.key === " ")) return;
  const k = ev.key;
  if (k === "ArrowRight" || k === "ArrowDown") go(target + 1);
  else if (k === "ArrowLeft" || k === "ArrowUp") go(target - 1);
  else if (k === "PageDown") go(target + 10);
  else if (k === "PageUp") go(target - 10);
  else if (k === "Home") go(slotFor(0));
  else if (k === "End") go(slotFor(entries.length - 1));
  else if (k === "Enter" && entries[frontIdx]) openDetail(entries[frontIdx]);
  else if (k === "s" || k === "S") toggleSpin();
  else if (k === "/") $("q").focus();
  else return;
  ev.preventDefault();
});
$("prev").addEventListener("click", () => go(target - 1));
$("next").addEventListener("click", () => go(target + 1));
$("btn-open").addEventListener("click", () => { if (entries[frontIdx]) openDetail(entries[frontIdx]); });

// ---------- filters ----------
function setFilters(f) {
  filters = { ...filters, ...f };
  $("q").value = filters.q;
  for (const b of $("types").children) b.classList.toggle("on", b.dataset.type === filters.type);
  $("clear-filters").hidden = !(filters.q || filters.type || filters.person);
  paintPeopleChips();
  touch();
  reload(currentId());
}
$("clear-filters").addEventListener("click", () => setFilters({ q: "", type: "", person: "" }));
// No <form>: without allow-forms the submit event never fires (THEME_API section 3).
$("q").addEventListener("keydown", (ev) => { if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); } });
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
for (const b of $("types").children) b.addEventListener("click", () => setFilters({ type: b.dataset.type }));

// ---------- toggles and actions ----------
function toggleSpin() {
  prefs.spin = !prefs.spin;
  paintToggles(); savePrefs();
  lastInteract = performance.now() - 6000; // start turning about a second after switching on
  kick();
}
$("btn-spin").addEventListener("click", toggleSpin);

async function doAction(args) {
  touch();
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

// ---------- the inspector ----------
let detailURLs = [];
let detailToken = 0;
function panel(title) { const s = el("section", "panel"); s.appendChild(el("h3", "", title)); return s; }

function stepDetail(delta) {
  if (!entries.length) return;
  const nextIdx = mod(frontIdx + delta, entries.length);
  target = slotFor(nextIdx);
  pos = target;
  layout();
  openDetail(entries[nextIdx]);
}
$("d-prev").addEventListener("click", () => stepDetail(-1));
$("d-next").addEventListener("click", () => stepDetail(1));

async function openDetail(summary) {
  if (!summary) return;
  touch();
  const token = ++detailToken;
  detailOpen = true;
  const box = $("inspector"), body = $("d-body");
  $("d-plate").textContent = `${plateCode(summary)} · ${typeWord(summary.type)}`;
  $("d-prev").disabled = entries.length < 2;
  $("d-next").disabled = entries.length < 2;
  clear(body);
  head(body, summary);
  body.appendChild(el("p", "note", "Bringing the panel forward…"));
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

function head(body, e) {
  const h = el("h2", "d-title", e.title || dateText(e.date)); h.id = "d-title";
  body.appendChild(h);
  const meta = [dateText(e.date, true)];
  if (e.owner) meta.push("by " + e.owner.display_name);
  return meta;
}

const VIS_WORD = { private: "only the owner", family: "everyone in this archive", after_death: "released after death", public: "public" };
function renderDetail(ent) {
  const body = $("d-body");
  clear(body);
  const meta = head(body, ent);
  meta.push(VIS_WORD[ent.visibility] || ent.visibility);
  if (ent.location && ent.location.label) meta.push(ent.location.label);
  else if (ent.place) meta.push(ent.place);
  if (ent.filed_by_agent) meta.push("filed by your agent");
  body.appendChild(el("div", "d-meta", meta.join("  ·  ")));

  const grid = el("div", "d-grid");
  const main = el("div", "d-main"), side = el("div", "d-side");
  grid.appendChild(main); grid.appendChild(side);
  body.appendChild(grid);

  for (const m of ent.media) {
    if (m.kind === "photo") {
      const img = el("img", "d-photo"); img.alt = ent.caption || ent.title || "photo";
      main.appendChild(img);
      const p = m.has_thumb ? call("media", { mediaId: m.id, kind: "thumb", size: 1080 }) : call("media", { mediaId: m.id, kind: "original" });
      p.then((b) => { const u = URL.createObjectURL(b); detailURLs.push(u); img.src = u; })
        .catch(() => img.replaceWith(el("p", "note", "This photo can't be shown here.")));
    } else if (m.kind === "audio" || m.kind === "video") {
      const s = panel(m.kind === "audio" ? "Recording" + (m.duration_sec ? " · " + dur(m.duration_sec) : "") : "Reel");
      const player = el(m.kind); player.controls = true; player.preload = "metadata";
      s.appendChild(player);
      main.appendChild(s);
      call("media", { mediaId: m.id, kind: "proxy" })
        .catch(() => call("media", { mediaId: m.id, kind: "original" }))
        .then((b) => { const u = URL.createObjectURL(b); detailURLs.push(u); player.src = u; })
        .catch(() => player.replaceWith(el("p", "note", "This recording can't be played here.")));
      const t = m.transcript || {};
      const words = el("div"); s.appendChild(words);
      if (t.status === "ready") karaoke(player, m, words, t.text);
      else if (t.status === "pending") s.appendChild(el("p", "note", "The transcript is on its way."));
      else if (t.status === "failed") s.appendChild(el("p", "note", "No transcript could be made."));
      if (ent.can && ent.can.correct_transcript && t.status === "ready") {
        s.appendChild(btn("Correct the transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: m.id })));
      }
    } else if (m.kind === "file") {
      const s = panel("Attachment");
      s.appendChild(el("p", "note", "A file is attached. Open it in the reader."));
      main.appendChild(s);
    }
  }
  if (ent.body_html) {
    const s = panel("Memory");
    const rich = el("div", "d-rich");
    rich.innerHTML = ent.body_html; // Rich text v1 checked by the server (SCHEMA §11.8).
    s.appendChild(rich);
    main.appendChild(s);
  } else if (ent.text) {
    const s = panel("Memory");
    s.appendChild(el("p", "d-text", ent.text));
    main.appendChild(s);
  }
  if (ent.caption && ent.caption !== ent.text) main.appendChild(el("p", "d-text note", ent.caption));
  if (!main.children.length) main.appendChild(el("p", "note", "This memory has no words or media of its own."));

  // the world that day
  if (caps.features.world_context || (ent.world && ent.world.length)) {
    const s = panel("The world that day");
    const pins = new Set(ent.world_pins || []);
    const list = el("div", "world");
    const items = (ent.world || []).slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    if (!items.length) list.appendChild(el("p", "note", "Nothing was captured for this day."));
    for (const w of items) {
      const row = el("div", "w-item" + (pins.has(w.id) ? " pinned" : ""));
      row.appendChild(el("div", "w-top", [pins.has(w.id) ? "◆ pinned" : null, w.time, w.topic, w.source].filter(Boolean).join(" · ")));
      row.appendChild(el("div", "w-head", w.headline));
      if (w.summary) row.appendChild(el("div", "w-sum", w.summary + (w.ai_generated ? " (summary written by AI)" : "")));
      if (w.source_url) row.appendChild(btn("Read the source", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      list.appendChild(row);
    }
    s.appendChild(list);
    side.appendChild(s);
  }

  if (ent.people.length) {
    const s = panel("Who's in it");
    const chips = el("div", "d-chips");
    for (const id of ent.people) {
      const name = personName(id);
      if (!name) continue;
      const b = btn("", "mono chip", () => { closeDetail(true); setFilters({ person: id }); });
      const i = el("i"); i.style.setProperty("--c", colorOf(id)); b.appendChild(i);
      b.appendChild(document.createTextNode(name));
      b.title = "Show only memories with " + name;
      chips.appendChild(b);
    }
    if (chips.children.length) { s.appendChild(chips); side.appendChild(s); }
  }

  const srcs = (ent.sources || []).filter((x) => x.url);
  if (srcs.length) {
    const s = panel("Sources");
    for (const x of srcs) s.appendChild(btn(x.citation || x.url, "linkish", () => call("open_link", { url: x.url }).catch(() => {})));
    side.appendChild(s);
  }

  const sealSec = panel("Seal");
  const sl = ent.seal || {};
  const sealText = {
    verified: `◆ Sealed in Bitcoin block ${sl.btc_block ? sl.btc_block.toLocaleString() : "?"}` + (sl.verified_utc ? ` on ${sl.verified_utc.slice(0, 10)}` : ""),
    pending: "◇ Stamped, waiting for a Bitcoin block",
    failed: "✕ Sealing failed",
    none: "Not sealed",
  }[sl.status] || "Seal: " + sl.status;
  sealSec.appendChild(el("div", "seal" + (sl.status === "verified" ? " ok" : ""), sealText));
  if (ent.revisions && ent.revisions.length > 1) sealSec.appendChild(el("p", "note", `${ent.revisions.length} versions`));
  side.appendChild(sealSec);

  const row = el("div", "d-actions");
  if (ent.can && ent.can.edit) row.appendChild(btn("EDIT", "mono cta ghost-cta", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) row.appendChild(btn("SHARE", "mono cta ghost-cta", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date.sort && ent.date.precision === "exact") row.appendChild(btn("+ MEMORY FOR THIS DAY", "mono cta ghost-cta", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  row.appendChild(btn("OPEN IN READER", "mono pill", () => call("open_reader", { entryId: ent.id }).catch(() => {})));
  if (ent.can && ent.can.delete) row.appendChild(btn("DELETE", "mono cta danger", () => doAction({ kind: "delete", entryId: ent.id })));
  side.appendChild(row);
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
    const s = el("span", "todo", w.word);
    s.addEventListener("click", () => { player.currentTime = w.start; player.play().catch(() => {}); });
    line.appendChild(s);
    line.appendChild(document.createTextNode(" "));
    return s;
  });
  wrap.appendChild(line);
  const paint = () => {
    const t = player.currentTime;
    words.forEach((w, i) => { spans[i].className = t >= w.start && t < w.end ? "now" : t >= w.end ? "said" : "todo"; });
  };
  player.addEventListener("timeupdate", paint);
  player.addEventListener("seeked", paint);
}

function closeDetail(instant) {
  if (!detailOpen) return;
  detailOpen = false;
  detailToken++;
  touch();
  const box = $("inspector");
  for (const m of box.querySelectorAll("audio,video")) m.pause();
  const done = () => {
    box.hidden = true;
    box.classList.remove("closing", "opening");
    clear($("d-body"));
    detailURLs.forEach((u) => URL.revokeObjectURL(u));
    detailURLs = [];
    if (navigator.userActivation && navigator.userActivation.isActive) stage.focus();
    kick();
  };
  if (instant || reduceMotion) return done();
  box.classList.remove("opening"); box.classList.add("closing");
  setTimeout(done, 220);
}
$("d-close").addEventListener("click", () => closeDetail());
$("inspector").addEventListener("click", (ev) => { if (ev.target === $("inspector")) closeDetail(); });

// ---------- architectural rotunda, floor astrolabe & skylight dust ----------
let atmoColors = null;
let drawAtmoNow = null;
function startAtmosphere() {
  const cv = $("atmosphere"), ctx = cv.getContext("2d");
  if (!ctx) return;
  let motes = [], w = 0, h = 0;

  const readColors = () => {
    const cs = getComputedStyle(document.documentElement);
    atmoColors = {
      accent: cs.getPropertyValue("--accent").trim() || "#0e7490",
      muted: cs.getPropertyValue("--muted").trim() || "#4c616a",
      dark: document.documentElement.dataset.mode === "dark",
    };
  };

  const resize = () => {
    const dpr = Math.min(2, devicePixelRatio || 1);
    w = cv.clientWidth || innerWidth;
    h = cv.clientHeight || innerHeight;
    cv.width = Math.max(1, Math.round(w * dpr));
    cv.height = Math.max(1, Math.round(h * dpr));
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    motes = Array.from({ length: Math.round((w * h) / 18000) }, () => ({
      x: Math.random() * w, y: Math.random() * h, r: 0.6 + Math.random() * 1.7,
      vy: 3 + Math.random() * 8, ph: Math.random() * 6.283, a: 0.12 + Math.random() * 0.34,
    }));
  };

  const draw = () => {
    if (!atmoColors) readColors();
    const { accent, muted, dark } = atmoColors;
    const cx = w * 0.5;
    const hy = h * 0.69;
    ctx.clearRect(0, 0, w, h);

    // 1. Overhead skylight oculus rings (subtle architectural ceiling depth).
    ctx.strokeStyle = accent;
    ctx.lineWidth = 1;
    const oculusY = -h * 0.08;
    for (const [rx, ry, a] of [
      [Math.min(w * 0.24, 300), h * 0.16, dark ? 0.16 : 0.12],
      [Math.min(w * 0.42, 520), h * 0.25, dark ? 0.09 : 0.07],
    ]) {
      ctx.globalAlpha = a;
      ctx.beginPath();
      ctx.ellipse(cx, oculusY, rx, ry, 0, 0.12 * Math.PI, 0.88 * Math.PI);
      ctx.stroke();
    }

    // 2. Curved rotunda vault ribs flanking the chamber (gentle museum framing).
    const ribCount = w < 640 ? 4 : 8;
    ctx.strokeStyle = muted;
    ctx.globalAlpha = dark ? 0.11 : 0.08;
    for (let i = 0; i <= ribCount; i++) {
      const f = (i / ribCount) * 2 - 1; // -1..1
      if (Math.abs(f) < 0.12) continue;
      const topX = cx + f * Math.min(w * 0.22, 260);
      const midX = cx + f * w * 0.54;
      const botX = cx + f * w * 0.48;
      ctx.beginPath();
      ctx.moveTo(topX, 0);
      ctx.quadraticCurveTo(midX, h * 0.4, botX, h);
      ctx.stroke();
    }

    // 3. Etched floor astrolabe / compass rotating subtly with the panel ring.
    const floorRX = Math.min(w * 0.52, 620);
    const floorRY = floorRX * 0.22;
    const rot = -pos * 0.14;
    ctx.strokeStyle = accent;
    ctx.globalAlpha = dark ? 0.22 : 0.16;
    ctx.beginPath();
    ctx.ellipse(cx, hy, floorRX * 0.72, floorRY * 0.72, 0, 0, Math.PI * 2);
    ctx.stroke();

    const ticks = 48;
    ctx.beginPath();
    for (let i = 0; i < ticks; i++) {
      const a = rot + (i / ticks) * Math.PI * 2;
      const major = i % 4 === 0;
      const r0 = major ? 0.65 : 0.695;
      const r1 = 0.745;
      ctx.moveTo(cx + Math.cos(a) * floorRX * r0, hy + Math.sin(a) * floorRY * r0);
      ctx.lineTo(cx + Math.cos(a) * floorRX * r1, hy + Math.sin(a) * floorRY * r1);
    }
    ctx.stroke();

    ctx.globalAlpha = dark ? 0.1 : 0.08;
    ctx.beginPath();
    for (let i = 0; i < 6; i++) {
      const a = rot * 0.5 + (i / 6) * Math.PI;
      ctx.moveTo(cx - Math.cos(a) * floorRX * 0.96, hy - Math.sin(a) * floorRY * 0.96);
      ctx.lineTo(cx + Math.cos(a) * floorRX * 0.96, hy + Math.sin(a) * floorRY * 0.96);
    }
    ctx.stroke();

    // 4. Delicate dust motes drifting inside the skylight cone.
    ctx.fillStyle = accent;
    for (const m of motes) {
      const distCenter = Math.abs(m.x - cx) / Math.max(1, cx);
      const beamBoost = 1.25 - Math.min(0.85, distCenter * 0.9);
      ctx.globalAlpha = m.a * beamBoost * (reduceMotion ? 0.75 : (0.6 + 0.4 * Math.sin(m.ph)));
      ctx.beginPath();
      ctx.arc(m.x + (reduceMotion ? 0 : Math.sin(m.ph) * 6), m.y, m.r, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.globalAlpha = 1;
  };

  drawAtmoNow = draw;
  readColors();
  resize();
  draw();
  addEventListener("resize", () => { resize(); draw(); });

  if (reduceMotion) return;
  let last = 0;
  const step = (t) => {
    const dt = last ? Math.min(0.1, (t - last) / 1000) : 0;
    last = t;
    if (!document.hidden) {
      for (const m of motes) {
        m.y -= m.vy * dt;
        m.ph += dt * 0.55;
        if (m.y < -4) { m.y = h + 4; m.x = Math.random() * w; }
      }
      draw();
    }
    requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
}

addEventListener("resize", () => { kick(); drawDial(); });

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
  $("who").textContent = "ARCHIVE ROTUNDA · " + String(session.display_name || session.username || "").toUpperCase();
  $("btn-record").hidden = !caps.can.record;
  $("btn-new").hidden = !caps.can.new;
  const ops = new Set(caps.ops);
  try { if (ops.has("people")) peopleById = new Map((await call("people")).people.map((p) => [p.id, p])); } catch (_) {}
  try {
    if (ops.has("prefs.get")) {
      const v = (await call("prefs.get")).value;
      if (v && typeof v === "object") prefs = { ...prefs, ...v };
    }
  } catch (_) {}
  paintToggles();
  startAtmosphere();
  await reload(prefs.lastId);
}
init();
})();
