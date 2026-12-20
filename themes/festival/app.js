// Festival v0.2.0: a vertical altitude-flight hot-air balloon festival for TimeStamp.
// Lift off from the sunlit Launch Meadow (most recent) and ascend through cumulus clouds,
// golden stratosphere, and starry Night Glow as you travel back through time.
// Built strictly on docs/THEME_API.md v1.
(function () {
"use strict";

// ---------- Theme API v1 bridge ----------
const pending = new Map(); let nextMsgId = 1;
function call(op, args = {}) {
  return new Promise((resolve, reject) => {
    const id = String(nextMsgId++);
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

// ---------- Helpers ----------
const $ = (id) => document.getElementById(id);
const SVG_NS = "http://www.w3.org/2000/svg";
function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined && text !== null) n.textContent = String(text);
  return n;
}
function svgEl(tag, attrs) {
  const n = document.createElementNS(SVG_NS, tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v !== undefined && v !== null) n.setAttribute(k, String(v));
    }
  }
  return n;
}
function btn(text, cls, onClick) {
  const b = el("button", cls, text);
  b.type = "button";
  b.addEventListener("click", onClick);
  return b;
}
function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
function clamp(v, lo, hi) { return v < lo ? lo : v > hi ? hi : v; }
function lerp(a, b, t) { return a + (b - a) * t; }
function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }
function formatFeet(px) {
  const ft = Math.round((Math.max(0, px) * 8) / 100) * 100;
  return ft.toLocaleString() + " FT";
}

function lerpColor(a, b, t) {
  return [
    Math.round(lerp(a[0], b[0], t)),
    Math.round(lerp(a[1], b[1], t)),
    Math.round(lerp(a[2], b[2], t)),
    a.length > 3 || b.length > 3 ? lerp(a[3] ?? 1, b[3] ?? 1, t) : 1,
  ];
}
function rgbaStr(c, alphaOverride) {
  const a = alphaOverride !== undefined ? alphaOverride : (c[3] ?? 1);
  return `rgba(${c[0]},${c[1]},${c[2]},${a.toFixed(3)})`;
}
function sampleStops(stops, t) {
  const ct = clamp(t, 0, 1);
  for (let i = 0; i < stops.length - 1; i++) {
    const a = stops[i], b = stops[i + 1];
    if (ct >= a.t && ct <= b.t) {
      const local = (ct - a.t) / Math.max(0.0001, b.t - a.t);
      return { a, b, u: local };
    }
  }
  return { a: stops[stops.length - 1], b: stops[stops.length - 1], u: 0 };
}

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
const TYPE_SHORT = { text: "NOTE", audio: "VOICE", photo: "PHOTO", video: "FILM" };
const VIS_WORD = { private: "Private", family: "Shared with archive", after_death: "After death", public: "Public" };
const SKIES = ["auto", "morning", "golden", "nightglow"];
const SKY_LABEL = { auto: "↕ Auto Sky", morning: "☀ Morning", golden: "◐ Golden", nightglow: "★ Night Glow" };

// 4 continuous atmospheric keyframes as you climb from 0 ft Meadow -> 20,000+ ft Starlight Night Glow
const ATMOSPHERE_STOPS = [
  { // 0.00 — Sunlit Morning Meadow
    t: 0.0,
    sky: [[29, 99, 184], [75, 155, 228], [154, 209, 247], [223, 242, 253], [255, 242, 218]],
    cloudTop: [255, 255, 253, 0.74], cloudMid: [236, 245, 255, 0.44], cloudSh: [138, 180, 220, 0.28],
    farTop: [126, 168, 212], farBot: [189, 220, 244], farHi: [248, 252, 255, 0.52],
    midTop: [78, 137, 127], midBot: [109, 166, 142], midHi: [224, 246, 216, 0.42],
    fgTop: [63, 130, 78], fgBot: [38, 87, 52], fgHi: [196, 238, 142, 0.48],
    sunAlpha: 1.0, beamAlpha: 0.08, goldenAlpha: 0.0, starAlpha: 0.0, moonAlpha: 0.0,
  },
  { // 0.35 — High Cumulus Azure
    t: 0.35,
    sky: [[18, 66, 146], [42, 114, 202], [110, 176, 234], [194, 226, 250], [238, 238, 248]],
    cloudTop: [255, 254, 250, 0.72], cloudMid: [224, 238, 254, 0.42], cloudSh: [116, 152, 198, 0.30],
    farTop: [96, 136, 186], farBot: [162, 198, 230], farHi: [236, 246, 255, 0.42],
    midTop: [68, 116, 118], midBot: [94, 142, 132], midHi: [212, 234, 212, 0.36],
    fgTop: [54, 108, 72], fgBot: [32, 72, 46], fgHi: [176, 218, 136, 0.38],
    sunAlpha: 0.85, beamAlpha: 0.06, goldenAlpha: 0.25, starAlpha: 0.04, moonAlpha: 0.0,
  },
  { // 0.68 — Golden Stratosphere
    t: 0.68,
    sky: [[36, 59, 107], [104, 74, 124], [207, 106, 91], [243, 158, 84], [255, 213, 136]],
    cloudTop: [255, 222, 164, 0.64], cloudMid: [226, 138, 108, 0.38], cloudSh: [116, 66, 92, 0.30],
    farTop: [126, 81, 112], farBot: [201, 133, 107], farHi: [255, 204, 142, 0.42],
    midTop: [95, 62, 68], midBot: [126, 75, 66], midHi: [255, 188, 108, 0.40],
    fgTop: [59, 58, 43], fgBot: [30, 26, 22], fgHi: [248, 184, 96, 0.48],
    sunAlpha: 0.08, beamAlpha: 0.11, goldenAlpha: 1.0, starAlpha: 0.32, moonAlpha: 0.28,
  },
  { // 1.00 — Starlight Night Glow
    t: 1.0,
    sky: [[5, 11, 24], [13, 27, 54], [24, 45, 82], [43, 47, 77], [65, 45, 54]],
    cloudTop: [92, 118, 162, 0.18], cloudMid: [38, 54, 88, 0.20], cloudSh: [12, 18, 36, 0.24],
    farTop: [22, 37, 68], farBot: [27, 40, 70], farHi: [132, 168, 218, 0.16],
    midTop: [15, 28, 52], midBot: [21, 35, 60], midHi: [180, 150, 110, 0.12],
    fgTop: [10, 21, 38], fgBot: [5, 11, 22], fgHi: [245, 176, 84, 0.22],
    sunAlpha: 0.0, beamAlpha: 0.0, goldenAlpha: 0.0, starAlpha: 1.0, moonAlpha: 1.0,
  },
];

// Realistic vivid ripstop-nylon festival palettes
const PALETTES = [
  { name: "vermilion", c1: "#d63822", c2: "#f6b42c", c3: "#fff5dc", trim: "#7c1f16", glow: "rgba(255, 168, 76, 0.55)" },
  { name: "cobalt",    c1: "#185fb8", c2: "#f4b938", c3: "#e8f4ff", trim: "#0f376e", glow: "rgba(255, 198, 92, 0.50)" },
  { name: "emerald",   c1: "#148758", c2: "#f47b2a", c3: "#fef7e3", trim: "#0d5235", glow: "rgba(255, 180, 82, 0.50)" },
  { name: "magenta",   c1: "#be2867", c2: "#24a8a2", c3: "#fff2f6", trim: "#6e163d", glow: "rgba(255, 152, 118, 0.52)" },
  { name: "indigo",    c1: "#4e3ca8", c2: "#f6cf3e", c3: "#f4f1ff", trim: "#2c1e6e", glow: "rgba(255, 196, 98, 0.50)" },
  { name: "coral",     c1: "#e65b3c", c2: "#1e96b8", c3: "#fff7ec", trim: "#8c2c1c", glow: "rgba(255, 166, 86, 0.54)" },
  { name: "crimson",   c1: "#b91e33", c2: "#209986", c3: "#fef3e4", trim: "#660e1c", glow: "rgba(255, 156, 78, 0.52)" },
  { name: "saffron",   c1: "#e28c16", c2: "#2a4a8f", c3: "#fff8df", trim: "#804908", glow: "rgba(255, 200, 82, 0.56)" },
];

function hashStr(s) {
  let h = 2166136261 >>> 0;
  const str = String(s || "");
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return h >>> 0;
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
function shortDate(fd) {
  if (!fd) return "Undated";
  const s = parts(fd.sort || fd.start);
  if (!s) return fd.label || "Undated";
  switch (fd.precision) {
    case "exact": return `${MONTHS[s.m].slice(0, 3)} ${s.d}, ${s.y}`;
    case "month": return `${MONTHS[s.m].slice(0, 3)} ${s.y}`;
    case "season": return `${season(s.m)} ${s.y}`;
    case "year": return String(s.y);
    case "approx": return `c. ${s.y}`;
    default: return fd.label || String(s.y);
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
  return entry.media.find((m) => m.kind === "photo" && m.has_thumb === true) || null;
}
function anyPhoto(entry) {
  if (!entry || !Array.isArray(entry.media)) return null;
  return entry.media.find((m) => m.kind === "photo") || null;
}
function validCssHex(c) {
  return typeof c === "string" && /^#[0-9a-fA-F]{6}$/.test(c.trim()) ? c.trim() : null;
}

// ---------- State ----------
let caps = { can: {}, ops: [], features: {}, limits: {} };
let opSet = new Set();
let session = null;
let archTitle = "Festival";
let peopleById = new Map();
let filters = { q: "", type: "", person: "", year: null };
let prefs = { order: "newest", sky: "auto" };
let skyPinnedByUser = false;
let peopleOpen = false;
let summaryAll = null;
let entries = [];
let rigs = []; // { entry, el, artEl, xFrac, worldAlt, bw, phase, speed, amp, driftAmp, tiltAmp, depth, pal, code }
let bands = []; // { el, worldAlt, year }
let nextCursor = null;
let feedError = null;
let feedToken = 0;
let logToken = 0;
let openLogId = null;
let logZoomed = false;
let fleetURLs = [];
let logURLs = [];
let svgSeq = 1;
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

// Vertical Altitude Flight Camera State
let viewW = 1280;
let viewH = 720;
let stageW = 1140;
let stageH = 620;
let maxAltPx = 0;
let camAlt = 0;
let targetAlt = 0;
let velAlt = 0;
let throttleDir = 0; // +1 climb, -1 descend, 0 idle
let isDragging = false;
let dragMoved = false;
let dragStartY = 0;
let dragLastY = 0;
let dragLastT = 0;
let dragPointerId = null;
let scrubDragging = false;
let hintDismissed = false;
let rafId = 0;
let lastFrameT = 0;
let animTime = 0;
let skyDirty = true;
let activeYearLabel = "";
let currentSkyTheme = "morning";
let lastEnvT = -1;

// Scenery seeded objects
const stars = [];
const clouds = [];
const distantBalloons = [];
const ridgeSeeds = [];

function initScenery() {
  stars.length = 0;
  for (let i = 0; i < 130; i++) {
    const h = hashStr("star-" + i);
    stars.push({
      x: ((h & 0xffff) / 65535),
      y: (((h >>> 16) & 0xffff) / 65535) * 0.88,
      r: 0.6 + ((h % 100) / 100) * 1.65,
      phase: (h % 628) / 100,
      speed: 0.6 + ((h % 70) / 100),
    });
  }
  clouds.length = 0;
  const layerCounts = [6, 7, 5];
  for (let layer = 0; layer < 3; layer++) {
    for (let i = 0; i < layerCounts[layer]; i++) {
      const h = hashStr(`cloud-${layer}-${i}`);
      const puffs = [];
      const puffCount = 5 + (h % 4);
      for (let p = 0; p < puffCount; p++) {
        const ph = hashStr(`puff-${layer}-${i}-${p}`);
        const t = (p / Math.max(1, puffCount - 1)) - 0.5;
        puffs.push({
          ox: t * (0.95 + (ph % 20) / 100),
          oy: (Math.abs(t) * 0.28) - ((ph % 18) / 100),
          r: 0.22 + (1 - Math.abs(t) * 1.4) * 0.2 + ((ph % 12) / 100),
        });
      }
      clouds.push({
        layer,
        x: ((i + 0.12 + ((h % 60) / 100)) / layerCounts[layer]) * 1.35,
        yNorm: ((i + ((h >>> 8) % 65) / 100) / layerCounts[layer]),
        w: (layer === 0 ? 230 : layer === 1 ? 190 : 145) + (h % 110),
        h: (layer === 0 ? 66 : layer === 1 ? 54 : 42) + (h % 26),
        drift: (layer === 0 ? 4.2 : layer === 1 ? 7.2 : 11.5) + (h % 5),
        vParallax: layer === 0 ? 0.16 : layer === 1 ? 0.34 : 0.56,
        puffs,
      });
    }
  }
  distantBalloons.length = 0;
  for (let i = 0; i < 18; i++) {
    const h = hashStr("far-balloon-" + i);
    const pal = PALETTES[h % PALETTES.length];
    distantBalloons.push({
      x: (i + ((h % 70) / 100)) / 18,
      yBase: 0.18 + (((h >>> 8) % 100) / 100) * 1.6,
      size: 6 + (h % 11),
      phase: (h % 628) / 100,
      speed: 0.4 + ((h % 45) / 100),
      c1: pal.c1,
      c2: pal.c2,
    });
  }
  ridgeSeeds.length = 0;
  for (let i = 0; i < 24; i++) {
    const h = hashStr("tent-" + i);
    ridgeSeeds.push({
      x: (i + ((h % 80) / 100)) / 24,
      c: PALETTES[h % PALETTES.length].c1,
      c2: PALETTES[h % PALETTES.length].c2,
      isTent: (h % 3) !== 0,
      w: 8 + (h % 7),
    });
  }
}

// ---------- Tokens & Atmosphere ----------
function applyTokens(mode, tokens) {
  const r = document.documentElement;
  r.dataset.mode = mode === "dark" ? "dark" : "light";
  const map = {
    "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text",
    "color.muted": "--muted", "color.accent": "--accent", "color.on_accent": "--on-accent",
    "color.danger": "--danger", "font.body": "--font-body", "font.heading": "--font-heading",
  };
  for (const [k, v] of Object.entries(tokens || {})) {
    if (map[k]) r.style.setProperty(map[k], String(v));
  }
  if (tokens && typeof tokens.radius === "number") r.style.setProperty("--radius", tokens.radius + "px");
  if (tokens && typeof tokens.space === "number") r.style.setProperty("--space", tokens.space + "px");
}

function getAtmosphereT() {
  if (prefs.sky === "morning") return 0.0;
  if (prefs.sky === "golden") return 0.68;
  if (prefs.sky === "nightglow") return 1.0;
  return maxAltPx > 0 ? clamp(camAlt / maxAltPx, 0, 1) : 0.0;
}

function syncAtmosphereCSS(envT) {
  const theme = envT < 0.48 ? "morning" : envT < 0.78 ? "golden" : "nightglow";
  if (theme !== currentSkyTheme) {
    currentSkyTheme = theme;
    document.documentElement.dataset.sky = theme;
  }
  if (Math.abs(envT - lastEnvT) > 0.004) {
    lastEnvT = envT;
    const ambient = 0.08 + Math.pow(clamp(envT, 0, 1), 1.45) * 0.84;
    document.documentElement.style.setProperty("--burner-ambient", ambient.toFixed(3));
  }
}

function applySky(sky) {
  const safe = SKIES.includes(sky) ? sky : "auto";
  prefs.sky = safe;
  $("btn-sky").textContent = SKY_LABEL[safe];
  lastEnvT = -1;
  syncAtmosphereCSS(getAtmosphereT());
  skyDirty = true;
  renderSky();
}

function savePrefs() {
  if (!opSet.has("prefs.set")) return;
  call("prefs.set", { value: { order: prefs.order, sky: prefs.sky } }).catch(() => {});
}

on("tokens", (m) => {
  applyTokens(m.mode, m.tokens || {});
  if (!skyPinnedByUser) {
    applySky(m.mode === "dark" ? "nightglow" : "auto");
  }
});

function trackURL(blob, bucket) {
  const u = URL.createObjectURL(blob);
  bucket.push(u);
  return u;
}
function revokeAll(bucket) {
  for (const u of bucket) { try { URL.revokeObjectURL(u); } catch (_) {} }
  bucket.length = 0;
}

// ---------- HiDPI Vertical Parallax Sky Engine ----------
const canvas = $("sky-canvas");
const ctx = canvas.getContext("2d");

function resizeCanvas() {
  const rect = $("festival-app").getBoundingClientRect();
  viewW = Math.max(320, Math.round(rect.width || innerWidth));
  viewH = Math.max(320, Math.round(rect.height || innerHeight));
  const dpr = Math.min(2, window.devicePixelRatio || 1);
  if (canvas.width !== Math.round(viewW * dpr) || canvas.height !== Math.round(viewH * dpr)) {
    canvas.width = Math.round(viewW * dpr);
    canvas.height = Math.round(viewH * dpr);
  }
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

  const stageRect = $("sky-stage").getBoundingClientRect();
  stageW = Math.max(260, Math.round(stageRect.width || viewW));
  stageH = Math.max(220, Math.round(stageRect.height || (viewH - 120)));
  skyDirty = true;
}

function drawRidge(baseY, amp, freq, phase, colorTop, colorBot, highlightColor, fillBottom, sharpness) {
  if (baseY - amp > viewH + 24) return [];
  const step = 14;
  ctx.beginPath();
  ctx.moveTo(-step, Math.max(fillBottom, viewH + 20));
  const pts = [];
  for (let x = -step; x <= viewW + step; x += step) {
    const n1 = Math.sin(x * freq + phase);
    const n2 = Math.sin(x * freq * 2.17 + phase * 1.63);
    const n3 = Math.cos(x * freq * 4.31 - phase * 0.72);
    const n4 = Math.sin(x * freq * 7.8 + phase * 2.4);
    const raw = (n1 * 0.56 + n2 * 0.27 + n3 * 0.13 + n4 * 0.05);
    const shaped = sharpness
      ? Math.pow(Math.max(0, 1 - Math.abs(raw)), 1.6) * -1 + 1
      : (raw * 0.5 + 0.5);
    const y = baseY - shaped * amp;
    pts.push({ x, y });
    ctx.lineTo(x, y);
  }
  ctx.lineTo(viewW + step, Math.max(fillBottom, viewH + 20));
  ctx.closePath();
  const rg = ctx.createLinearGradient(0, baseY - amp, 0, Math.max(fillBottom, baseY + 60));
  rg.addColorStop(0, colorTop);
  rg.addColorStop(1, colorBot);
  ctx.fillStyle = rg;
  ctx.fill();

  if (highlightColor) {
    ctx.beginPath();
    for (let i = 0; i < pts.length; i++) {
      if (i === 0) ctx.moveTo(pts[i].x, pts[i].y);
      else ctx.lineTo(pts[i].x, pts[i].y);
    }
    ctx.lineWidth = 1.4;
    ctx.strokeStyle = highlightColor;
    ctx.stroke();
  }
  return pts;
}

function drawSoftPuff(x, y, rx, ry, innerColor, outerColor) {
  ctx.save();
  ctx.translate(x, y);
  ctx.scale(1, ry / Math.max(1, rx));
  const g = ctx.createRadialGradient(-rx * 0.14, -rx * 0.18, rx * 0.08, 0, 0, rx);
  g.addColorStop(0, innerColor);
  g.addColorStop(0.58, innerColor);
  g.addColorStop(1, outerColor);
  ctx.fillStyle = g;
  ctx.beginPath();
  ctx.arc(0, 0, rx, 0, Math.PI * 2);
  ctx.fill();
  ctx.restore();
}

function drawCloud(cx, cy, w, h, puffs, topColor, midColor, shadowColor, clearColor) {
  ctx.save();
  ctx.translate(cx, cy);
  for (const p of puffs) {
    drawSoftPuff(p.ox * w * 0.46, p.oy * h + h * 0.16, p.r * w * 0.62, p.r * h * 0.96, shadowColor, clearColor);
  }
  for (const p of puffs) {
    drawSoftPuff(p.ox * w * 0.46, p.oy * h + h * 0.02, p.r * w * 0.56, p.r * h * 0.90, midColor, clearColor);
  }
  for (const p of puffs) {
    const rx = p.r * w * 0.44;
    drawSoftPuff(p.ox * w * 0.46 - rx * 0.15, p.oy * h - h * 0.12, rx, p.r * h * 0.72, topColor, clearColor);
  }
  ctx.restore();
}

function renderSky() {
  const envT = getAtmosphereT();
  syncAtmosphereCSS(envT);
  const { a, b, u } = sampleStops(ATMOSPHERE_STOPS, envT);
  const w = viewW;
  const h = viewH;
  const t = animTime;

  // 1. Continuously morphing 5-stop atmospheric gradient
  const grad = ctx.createLinearGradient(0, 0, 0, h);
  const stopPos = [0.0, 0.28, 0.58, 0.80, 1.0];
  for (let i = 0; i < 5; i++) {
    grad.addColorStop(stopPos[i], rgbaStr(lerpColor(a.sky[i], b.sky[i], u), 1));
  }
  ctx.fillStyle = grad;
  ctx.fillRect(0, 0, w, h);

  // 2. Celestial bodies blended smoothly by altitude
  const sunAlpha = lerp(a.sunAlpha, b.sunAlpha, u);
  if (sunAlpha > 0.02) {
    const sx = w * 0.18;
    const sy = h * 0.19 + camAlt * 0.03;
    ctx.save();
    ctx.globalAlpha = sunAlpha;
    const corona = ctx.createRadialGradient(sx, sy, 8, sx, sy, h * 0.44);
    corona.addColorStop(0, "rgba(255, 252, 232, 0.96)");
    corona.addColorStop(0.10, "rgba(255, 240, 190, 0.52)");
    corona.addColorStop(0.32, "rgba(255, 224, 165, 0.16)");
    corona.addColorStop(1, "rgba(255, 224, 165, 0)");
    ctx.fillStyle = corona;
    ctx.beginPath();
    ctx.arc(sx, sy, h * 0.44, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
  }

  const goldenAlpha = lerp(a.goldenAlpha, b.goldenAlpha, u);
  if (goldenAlpha > 0.02) {
    const sx = w * 0.68;
    const sy = h * 0.72 + camAlt * 0.02;
    ctx.save();
    ctx.globalAlpha = goldenAlpha;
    const corona = ctx.createRadialGradient(sx, sy, 14, sx, sy, h * 0.56);
    corona.addColorStop(0, "rgba(255, 248, 212, 0.95)");
    corona.addColorStop(0.14, "rgba(255, 200, 112, 0.58)");
    corona.addColorStop(0.45, "rgba(244, 128, 72, 0.18)");
    corona.addColorStop(1, "rgba(244, 128, 72, 0)");
    ctx.fillStyle = corona;
    ctx.beginPath();
    ctx.arc(sx, sy, h * 0.56, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
  }

  const beamAlpha = lerp(a.beamAlpha, b.beamAlpha, u);
  if (beamAlpha > 0.008) {
    ctx.save();
    ctx.globalAlpha = beamAlpha;
    const isGold = goldenAlpha > sunAlpha;
    const beamX = isGold ? w * 0.68 : w * 0.18;
    const beamY = isGold ? h * 0.72 : h * 0.19;
    ctx.fillStyle = isGold ? "#ffd27a" : "#fff8dc";
    const angles = isGold ? [-0.45, -0.82, -1.18, -1.55] : [0.22, 0.52, 0.85, 1.18];
    for (const ang of angles) {
      ctx.beginPath();
      ctx.moveTo(beamX, beamY);
      ctx.lineTo(beamX + Math.cos(ang - 0.06) * w * 1.1, beamY + Math.sin(ang - 0.06) * h * 1.3);
      ctx.lineTo(beamX + Math.cos(ang + 0.06) * w * 1.1, beamY + Math.sin(ang + 0.06) * h * 1.3);
      ctx.closePath();
      ctx.fill();
    }
    ctx.restore();
  }

  const starAlpha = lerp(a.starAlpha, b.starAlpha, u);
  if (starAlpha > 0.02) {
    for (const s of stars) {
      const tw = 0.45 + 0.55 * Math.sin(t * s.speed + s.phase);
      const sx = s.x * w;
      const sy = ((s.y * (h + 140) + camAlt * 0.04) % (h + 140)) - 40;
      ctx.globalAlpha = starAlpha * tw * 0.92;
      ctx.fillStyle = "#fff8e6";
      ctx.beginPath();
      ctx.arc(sx, sy, s.r, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.globalAlpha = 1;
  }

  const moonAlpha = lerp(a.moonAlpha, b.moonAlpha, u);
  if (moonAlpha > 0.02) {
    const mx = w * 0.76;
    const my = h * 0.22;
    ctx.save();
    ctx.globalAlpha = moonAlpha;
    const mg = ctx.createRadialGradient(mx, my, 4, mx, my, 88);
    mg.addColorStop(0, "rgba(255, 244, 212, 0.48)");
    mg.addColorStop(1, "rgba(255, 244, 212, 0)");
    ctx.fillStyle = mg;
    ctx.beginPath();
    ctx.arc(mx, my, 88, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = "#fff5d8";
    ctx.beginPath();
    ctx.arc(mx, my, 19, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = rgbaStr(lerpColor(a.sky[1], b.sky[1], u), 1);
    ctx.beginPath();
    ctx.arc(mx + 8, my - 5, 17, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();
  }

  // 3. Clouds parallaxing VERTICALLY past you as you climb through the cloud deck!
  const cTop = rgbaStr(lerpColor(a.cloudTop, b.cloudTop, u));
  const cMid = rgbaStr(lerpColor(a.cloudMid, b.cloudMid, u));
  const cSh = rgbaStr(lerpColor(a.cloudSh, b.cloudSh, u));
  const cClear = "rgba(255,255,255,0)";
  const vSpan = h + 320;
  for (const c of clouds) {
    const hSpan = w + 560;
    const cx = (((c.x * hSpan + t * c.drift) % hSpan) + hSpan) % hSpan - 280;
    const cy = (((c.yNorm * vSpan + camAlt * c.vParallax) % vSpan) + vSpan) % vSpan - 160;
    drawCloud(cx, cy, c.w, c.h, c.puffs, cTop, cMid, cSh, cClear);
  }

  // 4. Far alpine mountain peaks sinking downward smoothly as you climb
  const farShift = camAlt * 0.14;
  drawRidge(
    h * 0.80 + farShift, 108, 0.0024, 0.9,
    rgbaStr(lerpColor(a.farTop, b.farTop, u), 1),
    rgbaStr(lerpColor(a.farBot, b.farBot, u), 1),
    rgbaStr(lerpColor(a.farHi, b.farHi, u)),
    h, true
  );

  // 5. Distant miniature festival balloons across altitude strata
  const dbAlpha = lerp(0.56, 0.86, envT);
  const glowStrength = clamp((envT - 0.35) / 0.65, 0, 1);
  for (const db of distantBalloons) {
    const bx = db.x * (w - 40) + 20 + Math.sin(t * 0.35 + db.phase) * 14;
    const by = (((db.yBase * (h + 260) + camAlt * 0.24 - Math.sin(t * db.speed + db.phase) * 6) % (h + 260)) + (h + 260)) % (h + 260) - 100;
    const r = db.size;
    ctx.save();
    ctx.globalAlpha = dbAlpha;
    if (glowStrength > 0.05) {
      const gg = ctx.createRadialGradient(bx, by + r * 0.15, 1, bx, by + r * 0.15, r * 3.0);
      gg.addColorStop(0, `rgba(255, 194, 92, ${(0.76 * glowStrength).toFixed(2)})`);
      gg.addColorStop(1, "rgba(255, 160, 60, 0)");
      ctx.fillStyle = gg;
      ctx.beginPath();
      ctx.arc(bx, by + r * 0.15, r * 3.0, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.fillStyle = db.c1;
    ctx.beginPath();
    ctx.arc(bx, by, r, Math.PI * 0.85, Math.PI * 2.15);
    ctx.lineTo(bx + r * 0.28, by + r * 1.15);
    ctx.lineTo(bx - r * 0.28, by + r * 1.15);
    ctx.closePath();
    ctx.fill();
    ctx.fillStyle = db.c2;
    ctx.beginPath();
    ctx.ellipse(bx, by, r * 0.36, r * 0.96, 0, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = "rgba(80, 56, 36, 0.7)";
    ctx.fillRect(bx - r * 0.18, by + r * 1.28, r * 0.36, r * 0.26);
    ctx.restore();
  }

  // 6. Midground foothills sinking faster
  const midShift = camAlt * 0.30;
  drawRidge(
    h * 0.86 + midShift, 64, 0.0032, 2.3,
    rgbaStr(lerpColor(a.midTop, b.midTop, u), 1),
    rgbaStr(lerpColor(a.midBot, b.midBot, u), 1),
    rgbaStr(lerpColor(a.midHi, b.midHi, u)),
    h, true
  );

  // 7. Foreground Launch Meadow & festival tents dropping away beneath you on liftoff
  const fgShift = camAlt * 0.56;
  const fgBase = h * 0.925 + fgShift;
  const fgPts = drawRidge(
    fgBase, 28, 0.0041, 4.1,
    rgbaStr(lerpColor(a.fgTop, b.fgTop, u), 1),
    rgbaStr(lerpColor(a.fgBot, b.fgBot, u), 1),
    rgbaStr(lerpColor(a.fgHi, b.fgHi, u)),
    h, false
  );

  if (fgPts.length) {
    for (const item of ridgeSeeds) {
      const tx = item.x * w;
      const idx = clamp(Math.round((tx + 14) / 14), 0, fgPts.length - 1);
      const ty = fgPts[idx] ? fgPts[idx].y + 4 : fgBase;
      if (ty > h + 24) continue;
      if (item.isTent) {
        ctx.save();
        if (glowStrength > 0.15) {
          const lg = ctx.createRadialGradient(tx, ty - 2, 1, tx, ty - 2, 18);
          lg.addColorStop(0, `rgba(255, 198, 102, ${(0.5 * glowStrength).toFixed(2)})`);
          lg.addColorStop(1, "rgba(255, 160, 60, 0)");
          ctx.fillStyle = lg;
          ctx.beginPath();
          ctx.arc(tx, ty - 2, 18, 0, Math.PI * 2);
          ctx.fill();
        }
        ctx.fillStyle = glowStrength > 0.55 ? "#d9a452" : item.c;
        ctx.beginPath();
        ctx.moveTo(tx - item.w * 0.55, ty + 2);
        ctx.lineTo(tx, ty - item.w * 0.55);
        ctx.lineTo(tx + item.w * 0.55, ty + 2);
        ctx.closePath();
        ctx.fill();
        ctx.restore();
      } else {
        ctx.strokeStyle = glowStrength > 0.55 ? "rgba(255,220,160,0.45)" : "rgba(255,255,255,0.65)";
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(tx, ty + 2);
        ctx.lineTo(tx, ty - 11);
        ctx.stroke();
        ctx.fillStyle = item.c2;
        ctx.beginPath();
        ctx.moveTo(tx, ty - 11);
        ctx.lineTo(tx + 7, ty - 8);
        ctx.lineTo(tx, ty - 5);
        ctx.closePath();
        ctx.fill();
      }
    }
  }

  skyDirty = false;
}

// ---------- Volumetric Hot-Air Balloon SVG Builder ----------
const ENVELOPE_PATH = "M90 10 C42 10 12 46 12 91 C12 132 45 158 68 181 L112 181 C135 158 168 132 168 91 C168 46 138 10 90 10 Z";

function pickPalette(entry, idx) {
  const h = hashStr(entry.id || entry.title || String(idx));
  const base = PALETTES[idx % PALETTES.length];
  let personDot = base.c1;
  if (Array.isArray(entry.people) && entry.people.length) {
    const p = peopleById.get(entry.people[0]);
    const hex = p && validCssHex(p.color);
    if (hex) personDot = hex;
  }
  return {
    c1: base.c1,
    c2: base.c2,
    c3: base.c3,
    trim: base.trim,
    glow: base.glow,
    dot: personDot,
    pattern: (h + idx) % 4,
  };
}

function buildBalloonSVG(pal, compact) {
  const uid = "fb" + (svgSeq++);
  const svg = svgEl("svg", {
    class: "balloon-svg",
    viewBox: "0 0 180 238",
    width: compact ? 24 : 160,
    height: compact ? 32 : 212,
    "aria-hidden": "true",
  });

  const defs = svgEl("defs");
  const clip = svgEl("clipPath", { id: uid + "-clip" });
  clip.appendChild(svgEl("path", { d: ENVELOPE_PATH }));
  defs.appendChild(clip);

  const shade = svgEl("radialGradient", { id: uid + "-shade", cx: "32%", cy: "30%", r: "78%" });
  shade.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#ffffff", "stop-opacity": "0.34" }));
  shade.appendChild(svgEl("stop", { offset: "40%", "stop-color": "#ffffff", "stop-opacity": "0.06" }));
  shade.appendChild(svgEl("stop", { offset: "72%", "stop-color": "#122038", "stop-opacity": "0.22" }));
  shade.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#0b1424", "stop-opacity": "0.52" }));
  defs.appendChild(shade);

  const glow = svgEl("radialGradient", { id: uid + "-glow", cx: "50%", cy: "90%", r: "85%" });
  glow.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#fff2b6", "stop-opacity": "0.95" }));
  glow.appendChild(svgEl("stop", { offset: "38%", "stop-color": "#ffb13d", "stop-opacity": "0.68" }));
  glow.appendChild(svgEl("stop", { offset: "76%", "stop-color": "#ff6a22", "stop-opacity": "0.24" }));
  glow.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#ff4a12", "stop-opacity": "0" }));
  defs.appendChild(glow);

  const wicker = svgEl("linearGradient", { id: uid + "-wicker", x1: "0", y1: "0", x2: "1", y2: "0" });
  wicker.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#c99252" }));
  wicker.appendChild(svgEl("stop", { offset: "45%", "stop-color": "#a87139" }));
  wicker.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#6b431d" }));
  defs.appendChild(wicker);

  const flameG = svgEl("linearGradient", { id: uid + "-flame", x1: "0", y1: "1", x2: "0", y2: "0" });
  flameG.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#5ad2ff" }));
  flameG.appendChild(svgEl("stop", { offset: "24%", "stop-color": "#fff5be" }));
  flameG.appendChild(svgEl("stop", { offset: "68%", "stop-color": "#ffae2b" }));
  flameG.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#ff4a14", "stop-opacity": "0.1" }));
  defs.appendChild(flameG);

  svg.appendChild(defs);

  const env = svgEl("g", { "clip-path": `url(#${uid}-clip)` });
  env.appendChild(svgEl("rect", { x: 0, y: 0, width: 180, height: 190, fill: pal.c1 }));
  env.appendChild(svgEl("path", { d: "M90 10 C60 22 40 56 40 94 C40 132 62 158 78 182 L102 182 C118 158 140 132 140 94 C140 56 120 22 90 10 Z", fill: pal.c2 }));
  env.appendChild(svgEl("path", { d: "M90 10 C75 26 67 58 67 94 C67 132 76 158 84 182 L96 182 C104 158 113 132 113 94 C113 58 105 26 90 10 Z", fill: pal.c3 }));

  if (!compact) {
    if (pal.pattern === 1) {
      env.appendChild(svgEl("path", { d: "M8 78 Q90 96 172 78 L172 106 Q90 124 8 106 Z", fill: pal.trim, opacity: "0.92" }));
      env.appendChild(svgEl("path", { d: "M10 89 L28 79 L46 92 L64 81 L82 94 L100 81 L118 94 L136 81 L154 92 L172 80", fill: "none", stroke: pal.c3, "stroke-width": 4.5, "stroke-linejoin": "round" }));
    } else if (pal.pattern === 2) {
      env.appendChild(svgEl("path", { d: "M8 52 Q90 66 172 52 L172 68 Q90 82 8 68 Z", fill: pal.c3, opacity: "0.92" }));
      env.appendChild(svgEl("path", { d: "M8 108 Q90 126 172 108 L172 128 Q90 144 8 128 Z", fill: pal.trim, opacity: "0.86" }));
    } else if (pal.pattern === 3) {
      env.appendChild(svgEl("path", { d: "M8 38 Q90 54 172 38 L172 56 Q90 72 8 56 Z", fill: pal.trim, opacity: "0.84" }));
      for (const dx of [36, 63, 90, 117, 144]) {
        env.appendChild(svgEl("polygon", { points: `${dx},82 ${dx + 9},95 ${dx},108 ${dx - 9},95`, fill: pal.c3, stroke: pal.trim, "stroke-width": 1.5 }));
      }
    } else {
      env.appendChild(svgEl("path", { d: "M8 86 Q90 100 172 86 L172 95 Q90 109 8 95 Z", fill: pal.trim, opacity: "0.9" }));
      env.appendChild(svgEl("path", { d: "M8 99 Q90 113 172 99 L172 104 Q90 118 8 104 Z", fill: pal.c3, opacity: "0.85" }));
    }

    const seamPaths = [
      "M90 10 C75 26 67 58 67 94 C67 132 76 158 84 182",
      "M90 10 C105 26 113 58 113 94 C113 132 104 158 96 182",
      "M90 10 C60 22 40 56 40 94 C40 132 62 158 78 182",
      "M90 10 C120 22 140 56 140 94 C140 132 118 158 102 182",
      "M90 10 L90 182",
    ];
    for (const d of seamPaths) {
      env.appendChild(svgEl("path", { d, fill: "none", stroke: "rgba(18, 28, 42, 0.2)", "stroke-width": 1 }));
    }
    for (const ry of [44, 72, 102, 132, 158]) {
      env.appendChild(svgEl("path", {
        d: `M10 ${ry} Q90 ${ry + 12} 170 ${ry}`,
        fill: "none",
        stroke: "rgba(255, 255, 255, 0.16)",
        "stroke-width": 0.9,
      }));
    }
  }

  env.appendChild(svgEl("rect", { class: "burner-glow", x: 0, y: 0, width: 180, height: 190, fill: `url(#${uid}-glow)` }));
  env.appendChild(svgEl("rect", { x: 0, y: 0, width: 180, height: 190, fill: `url(#${uid}-shade)` }));
  env.appendChild(svgEl("path", {
    d: "M58 26 C38 40 28 62 28 84 C36 62 49 42 70 28 Z",
    fill: "#ffffff",
    opacity: "0.26",
  }));
  svg.appendChild(env);

  svg.appendChild(svgEl("path", { d: ENVELOPE_PATH, fill: "none", stroke: "rgba(20, 32, 48, 0.28)", "stroke-width": 1.1 }));
  svg.appendChild(svgEl("rect", { x: 67, y: 178, width: 46, height: 7, rx: 2, fill: pal.trim }));
  svg.appendChild(svgEl("ellipse", { cx: 90, cy: 185.5, rx: 19, ry: 3.5, fill: "#281814" }));
  if (!compact) {
    svg.appendChild(svgEl("path", {
      class: "burner-flame",
      d: "M82 197 Q85 182 90 173 Q95 182 98 197 Z",
      fill: `url(#${uid}-flame)`,
    }));
  }

  const ropeAttrs = { stroke: "#5c4128", "stroke-width": compact ? 1.8 : 1.35, "stroke-linecap": "round" };
  svg.appendChild(svgEl("line", { x1: 71, y1: 185, x2: 76, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 83, y1: 185, x2: 83, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 97, y1: 185, x2: 97, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 109, y1: 185, x2: 104, y2: 204, ...ropeAttrs }));
  if (!compact) {
    svg.appendChild(svgEl("rect", { x: 77, y: 196, width: 26, height: 3, rx: 1, fill: "#4a4e54" }));
  }

  svg.appendChild(svgEl("rect", { x: 72, y: 204, width: 36, height: 26, rx: 4, fill: `url(#${uid}-wicker)`, stroke: "#4f3116", "stroke-width": 1.2 }));
  svg.appendChild(svgEl("rect", { x: 70, y: 202, width: 40, height: 5, rx: 2, fill: "#6e441f", stroke: "#452910", "stroke-width": 1 }));
  if (!compact) {
    for (const vy of [212, 219, 225]) {
      svg.appendChild(svgEl("line", { x1: 73, y1: vy, x2: 107, y2: vy, stroke: "rgba(68, 38, 14, 0.42)", "stroke-width": 1 }));
    }
    for (const vx of [80, 88, 96, 102]) {
      svg.appendChild(svgEl("line", { x1: vx, y1: 207, x2: vx, y2: 229, stroke: "rgba(255, 222, 178, 0.16)", "stroke-width": 1 }));
    }
    svg.appendChild(svgEl("circle", { cx: 71, cy: 215, r: 2.6, fill: "#c8a97e", stroke: "#5c4128", "stroke-width": 0.7 }));
    svg.appendChild(svgEl("circle", { cx: 109, cy: 215, r: 2.6, fill: "#c8a97e", stroke: "#5c4128", "stroke-width": 0.7 }));
  }

  return svg;
}

// ---------- Data Loading & Filtering ----------
function buildFilterParams(cursor) {
  const args = { limit: 60, order: prefs.order };
  if (filters.q) args.q = filters.q;
  if (filters.type) args.type = filters.type;
  if (filters.person) args.person = filters.person;
  if (filters.year !== null) {
    const ys = dayYearStr(filters.year);
    args.from = `${ys}-01-01`;
    args.to = `${ys}-12-31`;
  }
  if (cursor) args.cursor = cursor;
  return args;
}

async function reloadFeed(append) {
  const tok = ++feedToken;
  feedError = null;
  if (!append) nextCursor = null;
  try {
    const jobs = [call("timeline", buildFilterParams(append ? nextCursor : null))];
    if (!append && opSet.has("summary")) {
      jobs.push(call("summary").catch(() => null));
    }
    const [res, sum] = await Promise.all(jobs);
    if (tok !== feedToken) return;
    if (sum) summaryAll = sum;
    const incoming = Array.isArray(res.entries) ? res.entries : [];
    entries = append ? entries.concat(incoming) : incoming;
    nextCursor = res.next_cursor || null;
  } catch (err) {
    if (tok !== feedToken) return;
    feedError = err;
  }
  updateChrome();
  renderYearCompass();
  renderFleet(tok, !append);
}

function setFilters(patch) {
  Object.assign(filters, patch);
  reloadFeed(false);
}

function clearAllFilters() {
  filters = { q: "", type: "", person: "", year: null };
  $("q").value = "";
  reloadFeed(false);
}

function updateChrome() {
  $("archive-title").textContent = archTitle;
  const total = summaryAll && typeof summaryAll.total === "number" ? summaryAll.total : entries.length;
  const hasFilters = !!(filters.q || filters.type || filters.person || filters.year !== null);
  const loadedText = nextCursor ? `${entries.length} of ${total} aloft` : plural(total, "balloon", "balloons");
  $("balloon-count").textContent = hasFilters
    ? plural(entries.length, "balloon", "balloons")
    : loadedText;

  for (const b of $("type-tabs").querySelectorAll("button[data-type]")) {
    b.classList.toggle("on", b.dataset.type === filters.type);
  }
  $("q").value = filters.q;
  $("q-clear").hidden = !filters.q;
  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest ↓" : "Newest ↓";
  $("btn-load-more").hidden = !nextCursor;

  renderPeopleBar();
  renderActiveFilters();
}

function renderPeopleBar() {
  const bar = $("people-bar");
  const toggle = $("btn-people");
  toggle.setAttribute("aria-expanded", String(peopleOpen));
  toggle.hidden = peopleById.size === 0;
  if (!peopleOpen || peopleById.size === 0) { bar.hidden = true; return; }
  clear(bar);
  bar.hidden = false;
  bar.appendChild(btn("Everyone", "person-chip" + (!filters.person ? " on" : ""), () => { peopleOpen = false; setFilters({ person: "" }); }));
  for (const p of peopleById.values()) {
    const b = btn("", "person-chip" + (filters.person === p.id ? " on" : ""), () => { peopleOpen = false; setFilters({ person: filters.person === p.id ? "" : p.id }); });
    const dot = el("span", "person-dot");
    const hex = validCssHex(p.color);
    if (hex) dot.style.background = hex;
    b.appendChild(dot);
    b.appendChild(el("span", "", p.name));
    bar.appendChild(b);
  }
}

function renderActiveFilters() {
  const box = $("active-filters");
  clear(box);
  const pills = [];
  if (filters.q) pills.push({ label: `Search: “${filters.q}”`, clear: () => setFilters({ q: "" }) });
  if (filters.person) {
    const p = peopleById.get(filters.person);
    pills.push({ label: `Person: ${p ? p.name : filters.person}`, clear: () => setFilters({ person: "" }) });
  }
  if (filters.year !== null) pills.push({ label: `Year: ${filters.year}`, clear: () => setFilters({ year: null }) });
  if (!pills.length) { box.hidden = true; return; }
  box.hidden = false;
  for (const pill of pills) {
    const wrap = el("span", "filter-pill");
    wrap.appendChild(el("span", "", pill.label));
    wrap.appendChild(btn("✕", "", pill.clear));
    box.appendChild(wrap);
  }
  box.appendChild(btn("Clear all", "hud-btn", clearAllFilters));
}

function renderYearCompass() {
  const rail = $("year-compass");
  clear(rail);
  let yearRows = [];
  if (summaryAll && Array.isArray(summaryAll.years) && summaryAll.years.length) {
    yearRows = summaryAll.years.map((r) => ({ year: Number(r.year), count: Number(r.count || 1) }));
  } else {
    const map = new Map();
    for (const e of entries) {
      const y = yearOf(e.date);
      if (y === null) continue;
      map.set(y, (map.get(y) || 0) + 1);
    }
    yearRows = Array.from(map.entries()).map(([year, count]) => ({ year, count }));
  }
  // Oldest / highest altitude at TOP, newest / meadow at BOTTOM (matches vertical climb!)
  yearRows.sort((a, b) => (prefs.order === "oldest" ? b.year - a.year : a.year - b.year));
  if (!yearRows.length) return;
  const maxC = Math.max(1, ...yearRows.map((r) => r.count));
  const limitRows = yearRows.length > 22
    ? yearRows.filter((_, i) => i % Math.ceil(yearRows.length / 18) === 0 || i === yearRows.length - 1)
    : yearRows;
  for (const r of limitRows) {
    const b = btn("", "year-tick" + (filters.year === r.year ? " on" : ""), () => jumpToYear(r.year));
    const bar = el("span", "year-tick-bar");
    bar.style.setProperty("--bar-w", Math.round(4 + (r.count / maxC) * 9) + "px");
    b.appendChild(bar);
    b.appendChild(el("span", "", String(r.year)));
    b.dataset.year = String(r.year);
    b.title = `${r.year} (${plural(r.count, "memory", "memories")})`;
    rail.appendChild(b);
  }
}

function jumpToYear(year) {
  const hit = rigs.find((r) => yearOf(r.entry.date) === year);
  if (hit && filters.year === null) {
    dismissHint();
    targetAlt = clamp(hit.worldAlt - stageH * 0.52, 0, maxAltPx);
    velAlt = 0;
    kickLoop();
  } else {
    setFilters({ year: filters.year === year ? null : year });
  }
}

// ---------- Vertical Open-Sky 2D Balloon Layout ----------
function renderFleet(tok, resetCamera) {
  revokeAll(fleetURLs);
  const fleet = $("balloon-fleet");
  const bandsBox = $("era-bands");
  const emptyBox = $("sky-empty");
  clear(fleet);
  clear(bandsBox);
  rigs = [];
  bands = [];

  if (feedError) {
    emptyBox.hidden = false;
    clear(emptyBox);
    emptyBox.appendChild(el("h2", "", "Sky temporarily unreachable"));
    emptyBox.appendChild(el("p", "", feedError.message || "Could not load memories."));
    emptyBox.appendChild(btn("Try again", "hud-accent-btn", () => reloadFeed(false)));
    maxAltPx = 0;
    updateAltimeterControls();
    return;
  }

  if (!entries.length) {
    emptyBox.hidden = false;
    clear(emptyBox);
    const mini = el("div", "");
    mini.style.display = "inline-block";
    const s = buildBalloonSVG(PALETTES[0], false);
    s.setAttribute("width", "76");
    s.setAttribute("height", "100");
    mini.appendChild(s);
    emptyBox.appendChild(mini);

    const hasFilters = !!(filters.q || filters.type || filters.person || filters.year !== null);
    emptyBox.appendChild(el("h2", "", hasFilters ? "No balloons match this view" : "The morning sky is clear"));
    emptyBox.appendChild(el("p", "", hasFilters
      ? "Try clearing a filter or searching for another word to spot more balloons."
      : "Launch your first memory from the meadow and climb upward through time."));
    const acts = el("div", "empty-actions");
    if (hasFilters) acts.appendChild(btn("Clear filters", "hud-btn", clearAllFilters));
    if (caps.can.new) acts.appendChild(btn("+ Launch First Balloon", "hud-accent-btn", () => doAction({ kind: "new" })));
    emptyBox.appendChild(acts);

    maxAltPx = 0;
    camAlt = 0;
    targetAlt = 0;
    velAlt = 0;
    $("surf-hint").hidden = true;
    $("load-ceiling").hidden = true;
    $("altimeter-rail").hidden = true;
    $("alt-feet").textContent = "0 FT";
    $("alt-year").textContent = "Clear Sky";
    updateFleetTransform();
    updateAltimeterControls();
    renderSky();
    return;
  }

  emptyBox.hidden = true;

  const compact = stageW <= 540;
  const count = entries.length;
  const altStep = compact ? 200 : 156;
  const groundOffset = compact ? 236 : 292; // keeps newest balloon hovering right above Launch Meadow
  const xCols = compact
    ? [0.28, 0.72]
    : [0.18, 0.76, 0.47, 0.82, 0.24, 0.58, 0.14, 0.70];

  const topMargin = compact ? 248 : 272;
  const lastYearSeen = new Set();
  let highestAlt = groundOffset;

  for (let i = 0; i < count; i++) {
    const e = entries[i];
    const h = hashStr(e.id || String(i));
    const pal = pickPalette(e, i);
    const hasRich = !!(displayablePhoto(e) || e.type === "video" || e.type === "audio");
    const depth = hasRich ? 1 : (h % 3 === 0 ? 0.86 : 0.94);

    const baseWidth = compact
      ? (count === 1 ? 156 : (hasRich ? 114 : 98))
      : (count === 1 ? 192 : (hasRich ? 148 : 126));
    const bw = Math.round(baseWidth * depth);

    const jitterAlt = count === 1 ? 0 : ((h % 34) - 17);
    const worldAlt = count === 1
      ? Math.round(stageH * 0.62)
      : groundOffset + i * altStep + jitterAlt;
    if (worldAlt > highestAlt) highestAlt = worldAlt;

    const baseCol = count === 1 ? 0.5 : xCols[i % xCols.length];
    const jitterX = count === 1 ? 0 : (((h >>> 7) % 100) / 100 - 0.5) * (compact ? 0.05 : 0.07);
    const xFrac = clamp(baseCol + jitterX, compact ? 0.22 : 0.11, compact ? 0.78 : 0.88);

    const rigBtn = el("button", "balloon-rig");
    rigBtn.type = "button";
    rigBtn.dataset.entryId = e.id;
    rigBtn.style.setProperty("--bw", bw + "px");
    rigBtn.style.setProperty("--tag-max", (compact ? 144 : 182) + "px");
    rigBtn.style.setProperty("--glow-tint", pal.glow);
    rigBtn.style.zIndex = String(10 + Math.round(depth * 10));
    rigBtn.setAttribute("aria-label", `${e.title || dateText(e.date)} — ${shortDate(e.date)}`);

    const lift = el("div", "balloon-lift");
    const art = el("div", "balloon-art");
    const svg = buildBalloonSVG(pal, false);
    const flame = svg.querySelector(".burner-flame");
    if (flame) flame.style.animationDelay = `-${(h % 24) / 10}s`;
    art.appendChild(svg);

    // Strictly guard photo thumbnails on has_thumb === true (prevents 404 on external odd photos!)
    const ph = displayablePhoto(e);
    if (ph) {
      const badge = el("div", "balloon-photo-badge");
      const img = el("img");
      img.alt = "";
      img.loading = "lazy";
      badge.appendChild(img);
      art.appendChild(badge);
      call("media", { mediaId: ph.id, kind: "thumb", size: 400 })
        .then((blob) => { if (tok === feedToken) img.src = trackURL(blob, fleetURLs); })
        .catch(() => { if (tok === feedToken) badge.remove(); });
    } else {
      const extPhoto = anyPhoto(e);
      const label = extPhoto ? "EXT" : (TYPE_SHORT[e.type] || "NOTE");
      art.appendChild(el("span", "balloon-kind-badge", label));
    }

    lift.appendChild(art);

    const tag = el("div", "flight-tag");
    const meta = el("div", "flight-tag-meta");
    const dot = el("span", "flight-tag-dot");
    dot.style.background = pal.dot || pal.c1;
    meta.appendChild(dot);
    meta.appendChild(el("span", "", shortDate(e.date)));
    if (e.seal && e.seal.status === "verified") meta.appendChild(el("span", "", "◆"));
    tag.appendChild(meta);
    tag.appendChild(el("div", "flight-tag-title", e.title || dateText(e.date)));
    lift.appendChild(tag);

    rigBtn.appendChild(lift);

    const code = "FLIGHT " + String(i + 1).padStart(2, "0");
    rigBtn.addEventListener("click", () => {
      if (dragMoved) return;
      openFlightLog(e.id, code, pal, rigBtn);
    });

    fleet.appendChild(rigBtn);

    // Horizontal altitude-stratum band when a new year begins (skip redundant 0 FT meadow band)
    const yr = yearOf(e.date);
    if (yr !== null && !lastYearSeen.has(yr) && count > 1) {
      lastYearSeen.add(yr);
      if (i > 0) {
        const bandAlt = Math.max(24, worldAlt - 56);
        const band = el("div", "era-band");
        band.appendChild(el("span", "era-band-label", `${yr} · ${formatFeet(Math.max(0, bandAlt - groundOffset + 56))}`));
        bandsBox.appendChild(band);
        bands.push({ el: band, worldAlt: bandAlt, year: yr });
      }
    }

    rigs.push({
      entry: e,
      el: rigBtn,
      artEl: art,
      xFrac,
      worldAlt,
      bw,
      phase: (h % 628) / 100,
      speed: 0.56 + ((h % 55) / 100),
      amp: 5.0 + (h % 6),
      driftAmp: compact ? 3.5 : 8.5,
      tiltAmp: 1.3 + ((h % 14) / 10),
      depth,
      pal,
      code,
    });
  }

  maxAltPx = count === 1 ? 0 : Math.max(0, highestAlt + topMargin - stageH);

  // Hide vertical altimeter on single-balloon or empty skies with nothing to climb
  $("altimeter-rail").hidden = maxAltPx <= 2 && !nextCursor;

  if (resetCamera) {
    camAlt = 0;
    targetAlt = 0;
    velAlt = 0;
  } else {
    camAlt = clamp(camAlt, 0, maxAltPx);
    targetAlt = clamp(targetAlt, 0, maxAltPx);
  }

  $("surf-hint").hidden = maxAltPx <= 16;
  lastEnvT = -1;
  syncAtmosphereCSS(getAtmosphereT());
  updateFleetTransform();
  updateAltimeterControls();
  renderSky();
  kickLoop();
}

function updateFleetTransform() {
  const t = animTime;
  let centerRig = null;
  let bestDist = Infinity;
  const centerAlt = camAlt + stageH * 0.48;

  for (const r of rigs) {
    const dist = Math.abs(r.worldAlt - centerAlt);
    if (dist < bestDist) { bestDist = dist; centerRig = r; }

    // Position balloon vertically relative to current altitude (0 = bottom meadow)
    const screenY = stageH - (r.worldAlt - camAlt);
    if (screenY < -310 || screenY > stageH + 260) {
      r.el.style.visibility = "hidden";
      continue;
    }
    r.el.style.visibility = "visible";

    const bob = reduceMotion ? 0 : Math.sin(t * r.speed + r.phase) * r.amp;
    const drift = reduceMotion ? 0 : Math.sin(t * 0.38 + r.phase) * r.driftAmp;
    const sway = reduceMotion ? 0 : Math.sin(t * r.speed * 0.62 + r.phase + 1.1) * r.tiltAmp;

    const offsetW = r.el.offsetWidth ? r.el.offsetWidth * 0.5 : r.bw * 0.5;
    const px = clamp(r.xFrac * stageW + drift - offsetW, 4, Math.max(4, stageW - offsetW * 2 - 4));
    r.el.style.transform = `translate3d(${px.toFixed(1)}px, ${(screenY + bob).toFixed(1)}px, 0)`;
    if (r.artEl) r.artEl.style.transform = `rotate(${sway.toFixed(2)}deg)`;
  }

  for (const b of bands) {
    const by = stageH - (b.worldAlt - camAlt);
    if (by < -60 || by > stageH + 60) {
      b.el.style.visibility = "hidden";
    } else {
      b.el.style.visibility = "visible";
      b.el.style.transform = `translate3d(0, ${by.toFixed(1)}px, 0)`;
    }
  }

  // Live Altimeter readout
  $("alt-feet").textContent = formatFeet(camAlt);
  if (centerRig) {
    const yr = yearOf(centerRig.entry.date);
    const label = camAlt < 40 && maxAltPx > 0
      ? (yr !== null ? `${yr} · Meadow` : "Meadow")
      : (yr !== null ? String(yr) : shortDate(centerRig.entry.date));
    if (label !== activeYearLabel) {
      activeYearLabel = label;
      $("alt-year").textContent = label;
      for (const btnEl of $("year-compass").children) {
        btnEl.classList.toggle("on", btnEl.dataset.year === String(yr));
      }
    }
  }

  // Altimeter needle position (0% bottom meadow -> 100% top stratosphere)
  const frac = maxAltPx > 0 ? clamp(camAlt / maxAltPx, 0, 1) : 0;
  $("alt-needle").style.bottom = (frac * 100).toFixed(2) + "%";
  $("alt-track").setAttribute("aria-valuenow", String(Math.round(frac * 100)));

  // Show upper-sky Load Earlier button when near top ceiling
  $("load-ceiling").hidden = !(nextCursor && (maxAltPx <= 20 || camAlt >= maxAltPx - 180));

  updateAltimeterControls();
}

function updateAltimeterControls() {
  const canMove = maxAltPx > 8;
  $("btn-climb").disabled = !canMove || camAlt >= maxAltPx - 2;
  $("btn-descend").disabled = !canMove || camAlt <= 2;
}

function dismissHint() {
  if (hintDismissed) return;
  hintDismissed = true;
  $("surf-hint").classList.add("gone");
}

function nudgeHint() {
  const h = $("surf-hint");
  if (h.hidden) return;
  h.classList.remove("gone", "nudge");
  void h.offsetWidth;
  h.classList.add("nudge");
}

// ---------- Unified 60fps Flight Physics Loop ----------
function tick(now) {
  if (!lastFrameT) lastFrameT = now;
  const dt = Math.min(0.05, (now - lastFrameT) / 1000);
  lastFrameT = now;

  if (!reduceMotion) animTime += dt;

  const prevAlt = camAlt;
  if (throttleDir !== 0 && maxAltPx > 0) {
    dismissHint();
    targetAlt = clamp(targetAlt + throttleDir * 760 * dt, 0, maxAltPx);
    velAlt = 0;
  }

  if (!isDragging) {
    if (Math.abs(velAlt) > 2) {
      targetAlt = clamp(targetAlt + velAlt * dt, 0, maxAltPx);
      velAlt *= Math.pow(0.08, dt);
      if (targetAlt <= 0 || targetAlt >= maxAltPx) velAlt *= 0.35;
    } else {
      velAlt = 0;
    }
    const lerpK = 1 - Math.exp(-9.5 * dt);
    camAlt += (targetAlt - camAlt) * lerpK;
    if (Math.abs(targetAlt - camAlt) < 0.25) camAlt = targetAlt;
  } else {
    camAlt = clamp(targetAlt, 0, maxAltPx);
  }

  const altMoved = Math.abs(camAlt - prevAlt) > 0.05;
  if (skyDirty || altMoved || !reduceMotion) renderSky();
  if (altMoved || !reduceMotion) updateFleetTransform();

  const stillMoving = throttleDir !== 0 || Math.abs(targetAlt - camAlt) > 0.25 || Math.abs(velAlt) > 2 || isDragging;
  if (!reduceMotion || stillMoving) {
    rafId = requestAnimationFrame(tick);
  } else {
    rafId = 0;
    lastFrameT = 0;
  }
}

function kickLoop() {
  if (!rafId) {
    lastFrameT = 0;
    rafId = requestAnimationFrame(tick);
  }
}

// ---------- Vertical Flight Inputs ----------
const stage = $("sky-stage");

// Scroll UP / two-finger pull climbs UP through time!
stage.addEventListener("wheel", (ev) => {
  if (openLogId || maxAltPx <= 2 || ev.ctrlKey) return;
  const dy = ev.deltaY;
  if (Math.abs(dy) < 0.5) return;
  ev.preventDefault();
  const unit = ev.deltaMode === 1 ? 30 : ev.deltaMode === 2 ? stageH * 0.6 : 1;
  const climbDelta = -dy * unit * 1.15;
  if (climbDelta < 0 && camAlt <= 2) {
    nudgeHint();
    return;
  }
  dismissHint();
  targetAlt = clamp(targetAlt + climbDelta, 0, maxAltPx);
  velAlt = climbDelta * 3.4;
  kickLoop();
}, { passive: false });

// Drag sky down to pull higher altitudes down into view (natural physical sky panning)
stage.addEventListener("pointerdown", (ev) => {
  if (openLogId || ev.button !== 0 || maxAltPx <= 2) return;
  if (ev.target.closest(".load-ceiling-btn, .sky-empty")) return;
  isDragging = true;
  dragMoved = false;
  dragPointerId = ev.pointerId;
  dragStartY = ev.clientY;
  dragLastY = ev.clientY;
  dragLastT = performance.now();
  velAlt = 0;
});

addEventListener("pointermove", (ev) => {
  if (scrubDragging) {
    updateAltimeterFromClientY(ev.clientY);
    return;
  }
  if (!isDragging || ev.pointerId !== dragPointerId) return;
  const dy = ev.clientY - dragLastY;
  const totalDy = ev.clientY - dragStartY;
  if (!dragMoved && Math.abs(totalDy) > 7) {
    dragMoved = true;
    dismissHint();
    stage.classList.add("dragging");
  }
  if (dragMoved) {
    const now = performance.now();
    const dt = Math.max(0.008, (now - dragLastT) / 1000);
    targetAlt = clamp(targetAlt + dy * 1.15, 0, maxAltPx);
    velAlt = clamp((dy * 1.15) / dt, -2600, 2600);
    dragLastT = now;
    kickLoop();
  }
  dragLastY = ev.clientY;
});

function endDrag(ev) {
  if (scrubDragging) scrubDragging = false;
  if (!isDragging || (ev && ev.pointerId !== dragPointerId)) return;
  isDragging = false;
  dragPointerId = null;
  stage.classList.remove("dragging");
  if (dragMoved) {
    setTimeout(() => { dragMoved = false; }, 30);
    kickLoop();
  }
}
addEventListener("pointerup", endDrag);
addEventListener("pointercancel", endDrag);

// Hold-to-fly Burner & Vent buttons
function bindThrottle(buttonEl, dir) {
  const start = (ev) => {
    if (buttonEl.disabled) return;
    ev.preventDefault();
    throttleDir = dir;
    buttonEl.classList.add("firing");
    kickLoop();
  };
  const stop = () => {
    if (throttleDir === dir) throttleDir = 0;
    buttonEl.classList.remove("firing");
  };
  buttonEl.addEventListener("pointerdown", start);
  buttonEl.addEventListener("pointerup", stop);
  buttonEl.addEventListener("pointerleave", stop);
  buttonEl.addEventListener("pointercancel", stop);
  buttonEl.addEventListener("click", (ev) => {
    if (buttonEl.disabled) return;
    // Quick tap nudges altitude smoothly by ~45% viewport height
    ev.preventDefault();
    climbBy(dir * stageH * 0.45);
  });
}
bindThrottle($("btn-climb"), 1);
bindThrottle($("btn-descend"), -1);

// Vertical Altimeter Track Drag
const altTrack = $("alt-track");
function updateAltimeterFromClientY(clientY) {
  const rect = altTrack.getBoundingClientRect();
  if (!rect.height || maxAltPx <= 0) return;
  const frac = clamp(1 - (clientY - rect.top) / rect.height, 0, 1);
  dismissHint();
  targetAlt = frac * maxAltPx;
  velAlt = 0;
  kickLoop();
}
altTrack.addEventListener("pointerdown", (ev) => {
  ev.preventDefault();
  scrubDragging = true;
  updateAltimeterFromClientY(ev.clientY);
});
altTrack.addEventListener("keydown", (ev) => {
  if (ev.key === "ArrowUp") { ev.preventDefault(); climbBy(stageH * 0.4); }
  else if (ev.key === "ArrowDown") { ev.preventDefault(); climbBy(-stageH * 0.4); }
});

function climbBy(delta) {
  if (maxAltPx <= 2) return;
  dismissHint();
  targetAlt = clamp(targetAlt + delta, 0, maxAltPx);
  velAlt = 0;
  kickLoop();
}

// ---------- Flight Log / Gondola Memory Inspector ----------
function closeFlightLog() {
  openLogId = null;
  logZoomed = false;
  ++logToken;
  revokeAll(logURLs);
  $("flight-overlay").hidden = true;
  $("festival-app").classList.remove("inspecting");
  for (const r of rigs) r.el.classList.remove("ascending");
}

function centerBalloonOn(entryId) {
  const rig = rigs.find((r) => r.entry.id === entryId);
  if (!rig) return;
  targetAlt = clamp(rig.worldAlt - stageH * 0.56, 0, maxAltPx);
  velAlt = 0;
  kickLoop();
}

async function openFlightLog(entryId, codeOverride, palOverride, sourceEl) {
  const rig = rigs.find((r) => r.entry.id === entryId);
  const idx = rigs.findIndex((r) => r.entry.id === entryId);
  const pal = palOverride || (rig ? rig.pal : PALETTES[0]);
  const code = codeOverride || (rig ? rig.code : `FLIGHT ${String(idx + 1).padStart(2, "0")}`);

  if (sourceEl && !reduceMotion && !openLogId) {
    sourceEl.classList.add("ascending");
  }

  openLogId = entryId;
  logZoomed = false;
  const tok = ++logToken;
  revokeAll(logURLs);

  $("flight-awning").style.background = `repeating-linear-gradient(90deg, ${pal.c1} 0 32px, ${pal.c2} 32px 64px, ${pal.c3} 64px 96px)`;
  const miniBox = $("flight-mini-balloon");
  clear(miniBox);
  miniBox.appendChild(buildBalloonSVG(pal, true));
  $("flight-code").textContent = code;
  $("flight-date-top").textContent = rig ? dateText(rig.entry.date) : "";
  $("flight-zoom").hidden = true;
  $("flight-prev").disabled = idx <= 0;
  $("flight-next").disabled = idx < 0 || idx >= rigs.length - 1;

  const mediaStage = $("flight-stage");
  const rail = $("flight-rail");
  clear(mediaStage);
  clear(rail);
  mediaStage.appendChild(el("p", "muted-note", "Preparing flight log…"));

  $("flight-overlay").hidden = false;
  $("festival-app").classList.add("inspecting");
  centerBalloonOn(entryId);

  let ent;
  try {
    ent = await call("entry", { id: entryId });
  } catch (err) {
    if (tok !== logToken) return;
    clear(mediaStage);
    mediaStage.appendChild(el("p", "muted-note", err.code === "not_found" ? "This balloon is no longer in the sky." : "Could not open flight log: " + err.message));
    return;
  }
  if (tok !== logToken) return;

  $("flight-date-top").textContent = dateText(ent.date);
  clear(mediaStage);

  const primaryPhoto = (ent.media || []).find((m) => m.kind === "photo");
  const primaryVideo = (ent.media || []).find((m) => m.kind === "video");
  const primaryAudio = (ent.media || []).find((m) => m.kind === "audio");

  if (primaryPhoto) {
    const mount = el("div", "photo-mount");
    const img = el("img");
    img.alt = ent.caption || ent.title || "Photograph";
    const toggleZoom = () => {
      logZoomed = !logZoomed;
      mount.classList.toggle("zoomed", logZoomed);
      $("flight-zoom").textContent = logZoomed ? "⌕ 1× Fit" : "⌕ Zoom";
    };
    img.addEventListener("click", toggleZoom);
    $("flight-zoom").hidden = false;
    $("flight-zoom").textContent = "⌕ Zoom";
    $("flight-zoom").onclick = toggleZoom;
    mount.appendChild(img);
    mediaStage.appendChild(mount);

    const p = primaryPhoto.has_thumb
      ? call("media", { mediaId: primaryPhoto.id, kind: "thumb", size: 1080 })
      : call("media", { mediaId: primaryPhoto.id, kind: "original" });
    p.then((b) => { if (tok === logToken) img.src = trackURL(b, logURLs); })
      .catch(() => {
        if (tok !== logToken) return;
        $("flight-zoom").hidden = true;
        const note = el("div", "external-photo-note");
        note.appendChild(el("h3", "", "Photograph kept externally"));
        note.appendChild(el("p", "", "This photograph is linked outside this archive's local cache. Open it in Reader to inspect its source details."));
        mount.replaceWith(note);
      });
  } else if (primaryVideo) {
    const deck = el("div", "av-deck");
    const head = el("div", "av-deck-head");
    head.appendChild(el("span", "av-deck-label", `Aerial Film Reel · ${code}`));
    head.appendChild(el("span", "muted-note", primaryVideo.duration_sec ? dur(primaryVideo.duration_sec) : "VIDEO"));
    deck.appendChild(head);
    const player = el("video");
    player.controls = true;
    player.preload = "metadata";
    deck.appendChild(player);
    call("media", { mediaId: primaryVideo.id, kind: "proxy" })
      .catch(() => call("media", { mediaId: primaryVideo.id, kind: "original" }))
      .then((b) => { if (tok === logToken) player.src = trackURL(b, logURLs); })
      .catch(() => { if (tok === logToken) player.replaceWith(el("p", "muted-note", "This film clip could not be played here.")); });
    const tr = primaryVideo.transcript || {};
    if (tr.status === "ready") karaoke(player, primaryVideo, deck, tr.text, tok);
    else if (tr.status === "pending") deck.appendChild(el("p", "muted-note", "Transcript pending."));
    else if (tr.status === "failed") deck.appendChild(el("p", "muted-note", "No transcript available."));
    if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
      deck.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: primaryVideo.id })));
    }
    mediaStage.appendChild(deck);
  } else if (primaryAudio) {
    const deck = el("div", "av-deck");
    const head = el("div", "av-deck-head");
    head.appendChild(el("span", "av-deck-label", `Flight Radio Voice Note · ${code}`));
    head.appendChild(el("span", "muted-note", primaryAudio.duration_sec ? dur(primaryAudio.duration_sec) : "AUDIO"));
    deck.appendChild(head);
    const player = el("audio");
    player.controls = true;
    player.preload = "metadata";
    deck.appendChild(player);
    call("media", { mediaId: primaryAudio.id, kind: "proxy" })
      .catch(() => call("media", { mediaId: primaryAudio.id, kind: "original" }))
      .then((b) => { if (tok === logToken) player.src = trackURL(b, logURLs); })
      .catch(() => { if (tok === logToken) player.replaceWith(el("p", "muted-note", "This voice note could not be played here.")); });
    const tr = primaryAudio.transcript || {};
    if (tr.status === "ready") karaoke(player, primaryAudio, deck, tr.text, tok);
    else if (tr.status === "pending") deck.appendChild(el("p", "muted-note", "Transcript pending."));
    else if (tr.status === "failed") deck.appendChild(el("p", "muted-note", "No transcript available."));
    if (ent.can && ent.can.correct_transcript && tr.status === "ready") {
      deck.appendChild(btn("Correct transcript", "linkish", () => doAction({ kind: "correct_transcript", entryId: ent.id, mediaId: primaryAudio.id })));
    }
    mediaStage.appendChild(deck);
  } else {
    const sheet = el("article", "prose-sheet");
    sheet.appendChild(el("h2", "", ent.title || dateText(ent.date)));
    if (ent.body_html) {
      const rich = el("div", "prose-body");
      rich.innerHTML = ent.body_html; // Safe rich text v1 (SCHEMA §11.8)
      wireSafeLinks(rich);
      sheet.appendChild(rich);
    } else if (ent.text) {
      sheet.appendChild(el("p", "prose-body", ent.text));
    } else {
      sheet.appendChild(el("p", "muted-note", "No written notes attached to this flight."));
    }
    mediaStage.appendChild(sheet);
  }

  // Right Logbook Rail
  const headWrap = el("div");
  headWrap.appendChild(el("h2", "rail-title", ent.title || dateText(ent.date)));
  const subParts = [dateText(ent.date)];
  if (ent.owner && ent.owner.display_name) subParts.push(`by ${ent.owner.display_name}`);
  if (ent.place) subParts.push(ent.place);
  headWrap.appendChild(el("p", "rail-sub", subParts.join(" · ")));
  rail.appendChild(headWrap);

  if ((primaryPhoto || primaryAudio || primaryVideo) && (ent.body_html || ent.caption || ent.text)) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Flight Notes"));
    if (ent.body_html) {
      const rich = el("div", "rail-body");
      rich.innerHTML = ent.body_html;
      wireSafeLinks(rich);
      sec.appendChild(rich);
    } else {
      sec.appendChild(el("p", "rail-body", ent.caption || ent.text));
    }
    rail.appendChild(sec);
  }

  if (Array.isArray(ent.tags) && ent.tags.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Tags"));
    const chips = el("div", "chips");
    for (const tag of ent.tags) chips.appendChild(el("span", "tag-chip", "#" + tag));
    sec.appendChild(chips);
    rail.appendChild(sec);
  }

  if (Array.isArray(ent.world) && ent.world.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "The World That Day"));
    const card = el("div", "world-card");
    const pins = new Set(ent.world_pins || []);
    const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
    sorted.slice(0, 6).forEach((w, wi) => {
      const row = el("div", wi > 0 ? "world-item" : "");
      const kicker = [pins.has(w.id) ? "◆ Pinned" : null, w.topic, w.source].filter(Boolean).join(" · ");
      if (kicker) row.appendChild(el("span", "muted-note", kicker));
      row.appendChild(el("strong", "", w.headline));
      if (w.summary) row.appendChild(el("div", "", w.summary));
      if (w.source_url) row.appendChild(btn("Source ↗", "linkish", () => call("open_link", { url: w.source_url }).catch(() => {})));
      card.appendChild(row);
    });
    sec.appendChild(card);
    rail.appendChild(sec);
  }

  const tagged = (ent.people || []).filter((id) => peopleById.has(id));
  if (tagged.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Mentioned"));
    const chips = el("div", "chips");
    for (const id of tagged) {
      const p = peopleById.get(id);
      const b = btn("", "person-chip", () => { closeFlightLog(); setFilters({ person: id }); });
      const dot = el("span", "person-dot");
      const hex = validCssHex(p.color);
      if (hex) dot.style.background = hex;
      b.appendChild(dot);
      b.appendChild(el("span", "", p.name));
      chips.appendChild(b);
    }
    sec.appendChild(chips);
    rail.appendChild(sec);
  }

  const srcs = (ent.sources || []).filter((s) => s.url);
  if (srcs.length) {
    const sec = el("div", "rail-sec");
    sec.appendChild(el("h3", "", "Sources"));
    for (const s of srcs) {
      sec.appendChild(btn(s.citation || s.url, "linkish", () => call("open_link", { url: s.url }).catch(() => {})));
    }
    rail.appendChild(sec);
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
  rail.appendChild(sealSec);

  const actSec = el("div", "rail-sec");
  actSec.appendChild(el("h3", "", "Actions"));
  const acts = el("div", "rail-actions");
  if (ent.can && ent.can.edit) acts.appendChild(btn("Edit", "flight-btn", () => doAction({ kind: "edit", entryId: ent.id })));
  if (ent.can && ent.can.share) acts.appendChild(btn("Share", "flight-btn", () => doAction({ kind: "share", entryId: ent.id })));
  if (caps.can.new && ent.date && ent.date.sort && ent.date.precision === "exact") {
    acts.appendChild(btn("+ Same Day", "flight-btn", () => doAction({ kind: "new", prefill: { date: ent.date.sort } })));
  }
  if (ent.can && ent.can.delete) acts.appendChild(btn("Delete", "flight-btn danger", () => doAction({ kind: "delete", entryId: ent.id })));
  actSec.appendChild(acts);
  rail.appendChild(actSec);
}

function wireSafeLinks(container) {
  for (const a of container.querySelectorAll("a[href]")) {
    const href = a.getAttribute("href");
    a.addEventListener("click", (ev) => {
      ev.preventDefault();
      if (href) call("open_link", { url: href }).catch(() => {});
    });
  }
}

async function karaoke(player, m, wrap, fallbackText, tok) {
  let words = null;
  try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
  if (tok !== logToken) return;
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

async function doAction(args) {
  try {
    const out = await call("action", args);
    if (out && out.done) {
      if (args.kind === "delete" && openLogId === args.entryId) closeFlightLog();
      await reloadFeed(false);
      if (openLogId) openFlightLog(openLogId);
    }
  } catch (err) {
    if (err.code !== "forbidden") console.warn("action failed", err);
  }
}

// ---------- Wire Events ----------
for (const b of $("type-tabs").querySelectorAll("button[data-type]")) {
  b.addEventListener("click", () => setFilters({ type: b.dataset.type }));
}
$("btn-sky").addEventListener("click", () => {
  skyPinnedByUser = true;
  const i = SKIES.indexOf(prefs.sky);
  applySky(SKIES[(i + 1) % SKIES.length]);
  savePrefs();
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
$("load-ceiling").addEventListener("click", () => reloadFeed(true));

$("q").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter") { ev.preventDefault(); setFilters({ q: $("q").value.trim() }); $("q").blur(); }
  else if (ev.key === "Escape") $("q").blur();
});
$("q").addEventListener("search", () => { if (!$("q").value && filters.q) setFilters({ q: "" }); });
$("q-clear").addEventListener("click", () => setFilters({ q: "" }));

$("flight-close").addEventListener("click", closeFlightLog);
$("flight-overlay").addEventListener("click", (ev) => {
  if (ev.target === $("flight-overlay")) closeFlightLog();
});
$("flight-reader").addEventListener("click", () => {
  if (openLogId) call("open_reader", { entryId: openLogId }).catch(() => {});
});
$("flight-prev").addEventListener("click", () => {
  const idx = rigs.findIndex((r) => r.entry.id === openLogId);
  if (idx > 0) openFlightLog(rigs[idx - 1].entry.id);
});
$("flight-next").addEventListener("click", () => {
  const idx = rigs.findIndex((r) => r.entry.id === openLogId);
  if (idx >= 0 && idx < rigs.length - 1) openFlightLog(rigs[idx + 1].entry.id);
});

let logWheelAcc = 0;
let logWheelAt = 0;
let logWheelLock = 0;
$("flight-stage").addEventListener("wheel", (ev) => {
  if (!openLogId || logZoomed || ev.ctrlKey) return;
  const ax = Math.abs(ev.deltaX);
  const ay = Math.abs(ev.deltaY);
  if (ax <= ay * 1.25 || ax < 2) return;
  ev.preventDefault();
  const now = performance.now();
  if (now < logWheelLock) return;
  if (now - logWheelAt > 180) logWheelAcc = 0;
  logWheelAt = now;
  logWheelAcc += ev.deltaX;
  if (Math.abs(logWheelAcc) >= 42) {
    const dir = logWheelAcc > 0 ? 1 : -1;
    logWheelAcc = 0;
    logWheelLock = now + 480;
    const idx = rigs.findIndex((r) => r.entry.id === openLogId);
    const ni = idx + dir;
    if (ni >= 0 && ni < rigs.length) openFlightLog(rigs[ni].entry.id);
  }
}, { passive: false });

document.addEventListener("keydown", (ev) => {
  if (ev.target instanceof HTMLInputElement || ev.target instanceof HTMLTextAreaElement || ev.target instanceof HTMLMediaElement) return;
  if (ev.key === "/") {
    ev.preventDefault();
    $("q").focus();
  } else if (ev.key === "Escape") {
    if (openLogId) { ev.preventDefault(); closeFlightLog(); }
    else if (peopleOpen) { ev.preventDefault(); peopleOpen = false; renderPeopleBar(); }
  } else if (openLogId) {
    const idx = rigs.findIndex((r) => r.entry.id === openLogId);
    if (ev.key === "ArrowLeft" && idx > 0) { ev.preventDefault(); openFlightLog(rigs[idx - 1].entry.id); }
    else if (ev.key === "ArrowRight" && idx >= 0 && idx < rigs.length - 1) { ev.preventDefault(); openFlightLog(rigs[idx + 1].entry.id); }
    else if ((ev.key === "z" || ev.key === "Z") && !$("flight-zoom").hidden) { ev.preventDefault(); $("flight-zoom").click(); }
  } else {
    if (ev.key === "ArrowUp" || ev.key === "PageUp") { ev.preventDefault(); climbBy(stageH * 0.45); }
    else if (ev.key === "ArrowDown" || ev.key === "PageDown") { ev.preventDefault(); climbBy(-stageH * 0.45); }
    else if (ev.key === "Home") { ev.preventDefault(); targetAlt = 0; velAlt = 0; kickLoop(); }
    else if (ev.key === "End") { ev.preventDefault(); targetAlt = maxAltPx; velAlt = 0; kickLoop(); }
  }
});

addEventListener("resize", () => {
  resizeCanvas();
  renderFleet(feedToken, false);
  renderSky();
});

on("changed", (m) => {
  if (session && m.archive && m.archive !== session.current_archive) return;
  reloadFeed(false);
  if (openLogId) openFlightLog(openLogId);
});

// ---------- Boot ----------
async function init() {
  initScenery();
  resizeCanvas();
  renderSky();

  try {
    caps = await call("capabilities");
    opSet = new Set(caps.ops || []);
    session = await call("session");
  } catch (err) {
    feedError = err;
    renderFleet(++feedToken, true);
    updateChrome();
    return;
  }

  const mode = session.theme && session.theme.mode === "dark" ? "dark" : "light";
  applyTokens(mode, (session.theme && session.theme.tokens) || {});
  const arch = (session.archives || []).find((a) => a.slug === session.current_archive);
  archTitle = arch ? arch.title : "Festival";
  $("btn-record").hidden = !caps.can.record;
  $("btn-new").hidden = !caps.can.new;

  try {
    if (opSet.has("people")) {
      const res = await call("people");
      peopleById = new Map((res.people || []).map((p) => [p.id, p]));
    }
  } catch (_) {}

  let savedSky = null;
  try {
    if (opSet.has("prefs.get")) {
      const v = (await call("prefs.get")).value;
      if (v && typeof v === "object") {
        if (v.order === "oldest" || v.order === "newest") prefs.order = v.order;
        if (SKIES.includes(v.sky)) savedSky = v.sky;
      }
    }
  } catch (_) {}

  if (savedSky) {
    skyPinnedByUser = true;
    applySky(savedSky);
  } else {
    applySky(mode === "dark" ? "nightglow" : "auto");
  }

  resizeCanvas();
  await reloadFeed(false);
  if (!reduceMotion) kickLoop();
}
init();
})();
