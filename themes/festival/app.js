// Festival: a sunlit panoramic hot-air balloon festival theme for TimeStamp.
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
function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
const TYPE_SHORT = { text: "NOTE", audio: "VOICE", photo: "PHOTO", video: "FILM" };
const VIS_WORD = { private: "Private", family: "Shared with archive", after_death: "After death", public: "Public" };
const SKIES = ["morning", "golden", "nightglow"];
const SKY_LABEL = { morning: "☀ Morning", golden: "◐ Golden", nightglow: "★ Night Glow" };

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
let prefs = { order: "newest", sky: "morning" };
let skyPinnedByUser = false;
let peopleOpen = false;
let summaryAll = null;
let entries = [];
let rigs = []; // { entry, el, worldX, baseY, width, phase, speed, amp, tiltAmp, depth, palette, code }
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

// Camera / panoramic sky physics state
let viewW = 1280;
let viewH = 720;
let stageW = 1280;
let stageH = 540;
let worldW = 1280;
let maxScrollX = 0;
let camX = 0;
let targetX = 0;
let velX = 0;
let isDragging = false;
let dragMoved = false;
let dragStartX = 0;
let dragLastX = 0;
let dragLastT = 0;
let dragPointerId = null;
let hintDismissed = false;
let scrubDragging = false;
let rafId = 0;
let lastFrameT = 0;
let animTime = 0;
let skyDirty = true;
let activeYearLabel = "";

// Scenery seeded objects
const stars = [];
const clouds = [];
const distantBalloons = [];
const ridgeSeeds = [];

function initScenery() {
  stars.length = 0;
  for (let i = 0; i < 110; i++) {
    const h = hashStr("star-" + i);
    stars.push({
      x: ((h & 0xffff) / 65535),
      y: (((h >>> 16) & 0xffff) / 65535) * 0.68,
      r: 0.6 + ((h % 100) / 100) * 1.6,
      phase: (h % 628) / 100,
      speed: 0.6 + ((h % 70) / 100),
    });
  }
  clouds.length = 0;
  const layerCounts = [5, 6, 4];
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
        x: ((i + 0.15 + ((h % 60) / 100)) / layerCounts[layer]) * 1.35,
        y: (layer === 0 ? 0.16 : layer === 1 ? 0.28 : 0.40) + (((h >>> 8) % 100) / 100) * 0.18,
        w: (layer === 0 ? 220 : layer === 1 ? 185 : 140) + (h % 110),
        h: (layer === 0 ? 64 : layer === 1 ? 52 : 42) + (h % 26),
        drift: (layer === 0 ? 4.2 : layer === 1 ? 7.5 : 12) + (h % 5),
        parallax: layer === 0 ? 0.04 : layer === 1 ? 0.08 : 0.13,
        puffs,
      });
    }
  }
  distantBalloons.length = 0;
  for (let i = 0; i < 14; i++) {
    const h = hashStr("far-balloon-" + i);
    const pal = PALETTES[h % PALETTES.length];
    distantBalloons.push({
      x: (i + ((h % 70) / 100)) / 14 * 1.5,
      y: 0.44 + (((h >>> 8) % 100) / 100) * 0.23,
      size: 6 + (h % 10),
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

function applySky(sky) {
  const safe = SKIES.includes(sky) ? sky : "morning";
  prefs.sky = safe;
  document.documentElement.dataset.sky = safe;
  $("btn-sky").textContent = SKY_LABEL[safe];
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
    applySky(m.mode === "dark" ? "nightglow" : "morning");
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

// ---------- HiDPI Canvas Sky Engine ----------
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
  stageW = Math.max(300, Math.round(stageRect.width || viewW));
  stageH = Math.max(240, Math.round(stageRect.height || (viewH - 130)));
  skyDirty = true;
}

function drawRidge(baseY, amp, freq, phase, colorTop, colorBot, highlightColor, parallax, fillBottom, sharpness) {
  const shift = camX * parallax;
  const step = 14;
  ctx.beginPath();
  ctx.moveTo(-step, fillBottom);
  const pts = [];
  for (let x = -step; x <= viewW + step; x += step) {
    const wx = x + shift;
    const n1 = Math.sin(wx * freq + phase);
    const n2 = Math.sin(wx * freq * 2.17 + phase * 1.63);
    const n3 = Math.cos(wx * freq * 4.31 - phase * 0.72);
    const n4 = Math.sin(wx * freq * 7.8 + phase * 2.4);
    const raw = (n1 * 0.56 + n2 * 0.27 + n3 * 0.13 + n4 * 0.05);
    const shaped = sharpness
      ? Math.pow(Math.max(0, 1 - Math.abs(raw)), 1.6) * -1 + 1
      : (raw * 0.5 + 0.5);
    const y = baseY - shaped * amp;
    pts.push({ x, y });
    ctx.lineTo(x, y);
  }
  ctx.lineTo(viewW + step, fillBottom);
  ctx.closePath();
  const rg = ctx.createLinearGradient(0, baseY - amp, 0, fillBottom);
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
  // Soft atmospheric underside belly (no crisp oval seams!)
  for (const p of puffs) {
    const rx = p.r * w * 0.62;
    const ry = p.r * h * 0.96;
    drawSoftPuff(p.ox * w * 0.46, p.oy * h + h * 0.16, rx, ry, shadowColor, clearColor);
  }
  // Billowing vapor body
  for (const p of puffs) {
    const rx = p.r * w * 0.56;
    const ry = p.r * h * 0.90;
    drawSoftPuff(p.ox * w * 0.46, p.oy * h + h * 0.02, rx, ry, midColor, clearColor);
  }
  // Warm sunlit upper crowns
  for (const p of puffs) {
    const rx = p.r * w * 0.44;
    const ry = p.r * h * 0.72;
    drawSoftPuff(p.ox * w * 0.46 - rx * 0.15, p.oy * h - h * 0.12, rx, ry, topColor, clearColor);
  }
  ctx.restore();
}

function renderSky() {
  const sky = prefs.sky;
  const w = viewW;
  const h = viewH;
  const t = animTime;

  // 1. Multi-stop realistic atmospheric gradient
  const grad = ctx.createLinearGradient(0, 0, 0, h);
  if (sky === "morning") {
    grad.addColorStop(0.0, "#1d63b8");
    grad.addColorStop(0.28, "#4b9be4");
    grad.addColorStop(0.60, "#9ad1f7");
    grad.addColorStop(0.80, "#dff2fd");
    grad.addColorStop(1.0, "#fff2da");
  } else if (sky === "golden") {
    grad.addColorStop(0.0, "#243b6b");
    grad.addColorStop(0.25, "#684a7c");
    grad.addColorStop(0.50, "#cf6a5b");
    grad.addColorStop(0.72, "#f39e54");
    grad.addColorStop(0.88, "#ffd588");
    grad.addColorStop(1.0, "#ffebd0");
  } else {
    grad.addColorStop(0.0, "#050b18");
    grad.addColorStop(0.35, "#0d1b36");
    grad.addColorStop(0.68, "#182d52");
    grad.addColorStop(0.85, "#2b2f4d");
    grad.addColorStop(1.0, "#412d36");
  }
  ctx.fillStyle = grad;
  ctx.fillRect(0, 0, w, h);

  // 2. Celestial body: Sun corona or Stars + Crescent Moon
  if (sky === "morning") {
    const sx = w * 0.19 - (camX * 0.015) % (w * 0.4);
    const sy = h * 0.17;
    const corona = ctx.createRadialGradient(sx, sy, 8, sx, sy, h * 0.44);
    corona.addColorStop(0, "rgba(255, 252, 232, 0.96)");
    corona.addColorStop(0.10, "rgba(255, 240, 190, 0.52)");
    corona.addColorStop(0.32, "rgba(255, 224, 165, 0.16)");
    corona.addColorStop(1, "rgba(255, 224, 165, 0)");
    ctx.fillStyle = corona;
    ctx.beginPath();
    ctx.arc(sx, sy, h * 0.44, 0, Math.PI * 2);
    ctx.fill();
  } else if (sky === "golden") {
    const sx = w * 0.72 - (camX * 0.012) % (w * 0.3);
    const sy = h * 0.68;
    const corona = ctx.createRadialGradient(sx, sy, 14, sx, sy, h * 0.56);
    corona.addColorStop(0, "rgba(255, 248, 212, 0.95)");
    corona.addColorStop(0.14, "rgba(255, 200, 112, 0.58)");
    corona.addColorStop(0.45, "rgba(244, 128, 72, 0.18)");
    corona.addColorStop(1, "rgba(244, 128, 72, 0)");
    ctx.fillStyle = corona;
    ctx.beginPath();
    ctx.arc(sx, sy, h * 0.56, 0, Math.PI * 2);
    ctx.fill();
  } else {
    // Twinkling stars
    for (const s of stars) {
      const tw = 0.45 + 0.55 * Math.sin(t * s.speed + s.phase);
      const sx = ((s.x * w * 1.4 - camX * 0.02) % (w + 40) + (w + 40)) % (w + 40) - 20;
      const sy = s.y * h;
      ctx.globalAlpha = tw * 0.9;
      ctx.fillStyle = "#fff8e6";
      ctx.beginPath();
      ctx.arc(sx, sy, s.r, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.globalAlpha = 1;
    // Soft crescent moon
    const mx = w * 0.80 - (camX * 0.01) % 60;
    const my = h * 0.18;
    const mg = ctx.createRadialGradient(mx, my, 4, mx, my, 84);
    mg.addColorStop(0, "rgba(255, 244, 212, 0.45)");
    mg.addColorStop(1, "rgba(255, 244, 212, 0)");
    ctx.fillStyle = mg;
    ctx.beginPath();
    ctx.arc(mx, my, 84, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = "#fff5d8";
    ctx.beginPath();
    ctx.arc(mx, my, 18, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = "#0b1730";
    ctx.beginPath();
    ctx.arc(mx + 7, my - 5, 16, 0, Math.PI * 2);
    ctx.fill();
  }

  // 2b. Subtle sunbeam glow shafts in Morning & Golden hour
  if (sky === "morning" || sky === "golden") {
    ctx.save();
    ctx.globalAlpha = sky === "morning" ? 0.08 : 0.11;
    const beamX = sky === "morning" ? w * 0.19 : w * 0.72;
    const beamY = sky === "morning" ? h * 0.17 : h * 0.68;
    const beamColor = sky === "morning" ? "#fff8dc" : "#ffd27a";
    ctx.fillStyle = beamColor;
    const angles = sky === "morning" ? [0.22, 0.52, 0.85, 1.18] : [-0.45, -0.82, -1.18, -1.55];
    for (const a of angles) {
      ctx.beginPath();
      ctx.moveTo(beamX, beamY);
      ctx.lineTo(beamX + Math.cos(a - 0.06) * w * 1.1, beamY + Math.sin(a - 0.06) * h * 1.3);
      ctx.lineTo(beamX + Math.cos(a + 0.06) * w * 1.1, beamY + Math.sin(a + 0.06) * h * 1.3);
      ctx.closePath();
      ctx.fill();
    }
    ctx.restore();
  }

  // 3. Far & mid painterly cumulus clouds
  const cloudPalette = sky === "morning"
    ? { top: "rgba(255,255,253,0.72)", mid: "rgba(236,245,255,0.44)", sh: "rgba(138,180,220,0.28)", clear: "rgba(255,255,255,0)" }
    : sky === "golden"
      ? { top: "rgba(255,222,164,0.62)", mid: "rgba(226,138,108,0.38)", sh: "rgba(116,66,92,0.30)", clear: "rgba(255,180,120,0)" }
      : { top: "rgba(92,118,162,0.16)", mid: "rgba(38,54,88,0.18)", sh: "rgba(12,18,36,0.22)", clear: "rgba(18,28,50,0)" };

  for (const c of clouds) {
    const span = w + 560;
    const rawX = c.x * span + t * c.drift - camX * c.parallax;
    const cx = ((rawX % span) + span) % span - 280;
    const cy = c.y * h;
    drawCloud(cx, cy, c.w, c.h, c.puffs, cloudPalette.top, cloudPalette.mid, cloudPalette.sh, cloudPalette.clear);
  }

  // 4. Far alpine mountain peaks with atmospheric haze gradient
  const farTop = sky === "morning" ? "#7ea8d4" : sky === "golden" ? "#7e5170" : "#162544";
  const farBot = sky === "morning" ? "#bddcf4" : sky === "golden" ? "#c9856b" : "#1b2846";
  const farHi = sky === "morning" ? "rgba(248,252,255,0.52)" : sky === "golden" ? "rgba(255,204,142,0.42)" : "rgba(132,168,218,0.16)";
  drawRidge(h * 0.80, 108, 0.0024, 0.9, farTop, farBot, farHi, 0.06, h, true);

  // 5. Distant miniature festival balloons floating above far ridge (atmospheric depth)
  const dbAlpha = sky === "morning" ? 0.58 : sky === "golden" ? 0.74 : 0.88;
  for (const b of distantBalloons) {
    const span = w * 1.45 + 120;
    const bx = (((b.x * span - camX * 0.10 + t * 2.5) % span) + span) % span - 60;
    const by = b.y * h + Math.sin(t * b.speed + b.phase) * 5;
    const r = b.size;
    ctx.save();
    ctx.globalAlpha = dbAlpha;
    if (sky === "nightglow") {
      const gg = ctx.createRadialGradient(bx, by + r * 0.15, 1, bx, by + r * 0.15, r * 2.8);
      gg.addColorStop(0, "rgba(255, 194, 92, 0.72)");
      gg.addColorStop(1, "rgba(255, 160, 60, 0)");
      ctx.fillStyle = gg;
      ctx.beginPath();
      ctx.arc(bx, by + r * 0.15, r * 2.8, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.fillStyle = b.c1;
    ctx.beginPath();
    ctx.arc(bx, by, r, Math.PI * 0.85, Math.PI * 2.15);
    ctx.lineTo(bx + r * 0.28, by + r * 1.15);
    ctx.lineTo(bx - r * 0.28, by + r * 1.15);
    ctx.closePath();
    ctx.fill();
    ctx.fillStyle = b.c2;
    ctx.beginPath();
    ctx.ellipse(bx, by, r * 0.36, r * 0.96, 0, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = "rgba(80, 56, 36, 0.7)";
    ctx.fillRect(bx - r * 0.18, by + r * 1.28, r * 0.36, r * 0.26);
    ctx.restore();
  }

  // 6. Midground sunlit foothills
  const midTop = sky === "morning" ? "#4e897f" : sky === "golden" ? "#5f3e44" : "#0f1c34";
  const midBot = sky === "morning" ? "#6da68e" : sky === "golden" ? "#7e4b42" : "#15233c";
  const midHi = sky === "morning" ? "rgba(224,246,216,0.42)" : sky === "golden" ? "rgba(255,188,108,0.40)" : "rgba(180,150,110,0.12)";
  drawRidge(h * 0.855, 62, 0.0032, 2.3, midTop, midBot, midHi, 0.14, h, true);

  // 7. Foreground festival meadow & tiny launch tents
  const fgTop = sky === "morning" ? "#3f824e" : sky === "golden" ? "#3b3a2b" : "#0a1526";
  const fgBot = sky === "morning" ? "#265734" : sky === "golden" ? "#1e1a16" : "#050b16";
  const fgHi = sky === "morning" ? "rgba(196,238,142,0.48)" : sky === "golden" ? "rgba(248,184,96,0.48)" : "rgba(245,176,84,0.22)";
  const fgPts = drawRidge(h * 0.915, 28, 0.0041, 4.1, fgTop, fgBot, fgHi, 0.24, h, false);

  // Soft meadow gradient veil toward bottom dock
  const meadowGrad = ctx.createLinearGradient(0, h * 0.86, 0, h);
  if (sky === "morning") {
    meadowGrad.addColorStop(0, "rgba(44, 102, 62, 0)");
    meadowGrad.addColorStop(1, "rgba(28, 68, 44, 0.62)");
  } else if (sky === "golden") {
    meadowGrad.addColorStop(0, "rgba(38, 28, 22, 0)");
    meadowGrad.addColorStop(1, "rgba(24, 14, 12, 0.68)");
  } else {
    meadowGrad.addColorStop(0, "rgba(6, 12, 24, 0)");
    meadowGrad.addColorStop(1, "rgba(3, 7, 16, 0.78)");
  }
  ctx.fillStyle = meadowGrad;
  ctx.fillRect(0, h * 0.86, w, h * 0.14);

  // Tiny festival launch tents & warm lantern lights along foreground ridge
  for (const item of ridgeSeeds) {
    const span = w * 1.4;
    const tx = (((item.x * span - camX * 0.24) % span) + span) % span;
    const idx = clamp(Math.round((tx + 18) / 18), 0, fgPts.length - 1);
    const ty = fgPts[idx] ? fgPts[idx].y + 4 : h * 0.91;
    if (item.isTent) {
      ctx.save();
      if (sky === "nightglow") {
        const lg = ctx.createRadialGradient(tx, ty - 2, 1, tx, ty - 2, 18);
        lg.addColorStop(0, "rgba(255, 198, 102, 0.45)");
        lg.addColorStop(1, "rgba(255, 160, 60, 0)");
        ctx.fillStyle = lg;
        ctx.beginPath();
        ctx.arc(tx, ty - 2, 18, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.fillStyle = sky === "nightglow" ? "#d9a452" : item.c;
      ctx.beginPath();
      ctx.moveTo(tx - item.w * 0.55, ty + 2);
      ctx.lineTo(tx, ty - item.w * 0.55);
      ctx.lineTo(tx + item.w * 0.55, ty + 2);
      ctx.closePath();
      ctx.fill();
      ctx.restore();
    } else {
      // Pennant bunting pole
      ctx.strokeStyle = sky === "nightglow" ? "rgba(255,220,160,0.4)" : "rgba(255,255,255,0.6)";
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

  skyDirty = false;
}

// ---------- Volumetric Hot-Air Balloon SVG Builder ----------
const ENVELOPE_PATH = "M90 10 C42 10 12 46 12 91 C12 132 45 158 68 181 L112 181 C135 158 168 132 168 91 C168 46 138 10 90 10 Z";

function pickPalette(entry, idx) {
  const h = hashStr(entry.id || entry.title || String(idx));
  // Cycle cleanly across adjacent indices so neighboring balloons never repeat colors!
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

  // Envelope clip path
  const clip = svgEl("clipPath", { id: uid + "-clip" });
  clip.appendChild(svgEl("path", { d: ENVELOPE_PATH }));
  defs.appendChild(clip);

  // 3D sunlit spherical shading overlay
  const shade = svgEl("radialGradient", { id: uid + "-shade", cx: "32%", cy: "30%", r: "78%" });
  shade.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#ffffff", "stop-opacity": "0.34" }));
  shade.appendChild(svgEl("stop", { offset: "40%", "stop-color": "#ffffff", "stop-opacity": "0.06" }));
  shade.appendChild(svgEl("stop", { offset: "72%", "stop-color": "#122038", "stop-opacity": "0.22" }));
  shade.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#0b1424", "stop-opacity": "0.52" }));
  defs.appendChild(shade);

  // Internal burner glow from the throat
  const glow = svgEl("radialGradient", { id: uid + "-glow", cx: "50%", cy: "90%", r: "85%" });
  glow.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#fff2b6", "stop-opacity": "0.95" }));
  glow.appendChild(svgEl("stop", { offset: "38%", "stop-color": "#ffb13d", "stop-opacity": "0.68" }));
  glow.appendChild(svgEl("stop", { offset: "76%", "stop-color": "#ff6a22", "stop-opacity": "0.24" }));
  glow.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#ff4a12", "stop-opacity": "0" }));
  defs.appendChild(glow);

  // Wicker basket gradient
  const wicker = svgEl("linearGradient", { id: uid + "-wicker", x1: "0", y1: "0", x2: "1", y2: "0" });
  wicker.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#c99252" }));
  wicker.appendChild(svgEl("stop", { offset: "45%", "stop-color": "#a87139" }));
  wicker.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#6b431d" }));
  defs.appendChild(wicker);

  // Flame gradient
  const flameG = svgEl("linearGradient", { id: uid + "-flame", x1: "0", y1: "1", x2: "0", y2: "0" });
  flameG.appendChild(svgEl("stop", { offset: "0%", "stop-color": "#5ad2ff" }));
  flameG.appendChild(svgEl("stop", { offset: "24%", "stop-color": "#fff5be" }));
  flameG.appendChild(svgEl("stop", { offset: "68%", "stop-color": "#ffae2b" }));
  flameG.appendChild(svgEl("stop", { offset: "100%", "stop-color": "#ff4a14", "stop-opacity": "0.1" }));
  defs.appendChild(flameG);

  svg.appendChild(defs);

  // Clipped Envelope Gores & Patterns
  const env = svgEl("g", { "clip-path": `url(#${uid}-clip)` });
  env.appendChild(svgEl("rect", { x: 0, y: 0, width: 180, height: 190, fill: pal.c1 }));

  // Vertical curved fabric gores (realistic 3D panel illusion)
  env.appendChild(svgEl("path", { d: "M90 10 C60 22 40 56 40 94 C40 132 62 158 78 182 L102 182 C118 158 140 132 140 94 C140 56 120 22 90 10 Z", fill: pal.c2 }));
  env.appendChild(svgEl("path", { d: "M90 10 C75 26 67 58 67 94 C67 132 76 158 84 182 L96 182 C104 158 113 132 113 94 C113 58 105 26 90 10 Z", fill: pal.c3 }));

  if (!compact) {
    if (pal.pattern === 1) {
      // Equatorial festival chevron sash
      env.appendChild(svgEl("path", { d: "M8 78 Q90 96 172 78 L172 106 Q90 124 8 106 Z", fill: pal.trim, opacity: "0.92" }));
      env.appendChild(svgEl("path", { d: "M10 89 L28 79 L46 92 L64 81 L82 94 L100 81 L118 94 L136 81 L154 92 L172 80", fill: "none", stroke: pal.c3, "stroke-width": 4.5, "stroke-linejoin": "round" }));
    } else if (pal.pattern === 2) {
      // Curved horizontal bands
      env.appendChild(svgEl("path", { d: "M8 52 Q90 66 172 52 L172 68 Q90 82 8 68 Z", fill: pal.c3, opacity: "0.92" }));
      env.appendChild(svgEl("path", { d: "M8 108 Q90 126 172 108 L172 128 Q90 144 8 128 Z", fill: pal.trim, opacity: "0.86" }));
    } else if (pal.pattern === 3) {
      // Crown band & diamond accents
      env.appendChild(svgEl("path", { d: "M8 38 Q90 54 172 38 L172 56 Q90 72 8 56 Z", fill: pal.trim, opacity: "0.84" }));
      for (const dx of [36, 63, 90, 117, 144]) {
        env.appendChild(svgEl("polygon", { points: `${dx},82 ${dx + 9},95 ${dx},108 ${dx - 9},95`, fill: pal.c3, stroke: pal.trim, "stroke-width": 1.5 }));
      }
    } else {
      // Classic racing stripe waist
      env.appendChild(svgEl("path", { d: "M8 86 Q90 100 172 86 L172 95 Q90 109 8 95 Z", fill: pal.trim, opacity: "0.9" }));
      env.appendChild(svgEl("path", { d: "M8 99 Q90 113 172 99 L172 104 Q90 118 8 104 Z", fill: pal.c3, opacity: "0.85" }));
    }

    // Subtle gore seam lines for ripstop-nylon structure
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
    // Horizontal stitched ripstop ribs
    for (const ry of [44, 72, 102, 132, 158]) {
      env.appendChild(svgEl("path", {
        d: `M10 ${ry} Q90 ${ry + 12} 170 ${ry}`,
        fill: "none",
        stroke: "rgba(255, 255, 255, 0.16)",
        "stroke-width": 0.9,
      }));
    }
  }

  // Internal burner glow overlay (intensifies on hover & Night Glow)
  env.appendChild(svgEl("rect", { class: "burner-glow", x: 0, y: 0, width: 180, height: 190, fill: `url(#${uid}-glow)` }));

  // 3D sunlit spherical terminator shading
  env.appendChild(svgEl("rect", { x: 0, y: 0, width: 180, height: 190, fill: `url(#${uid}-shade)` }));

  // Specular sunlit highlight crescent upper-left
  env.appendChild(svgEl("path", {
    d: "M58 26 C38 40 28 62 28 84 C36 62 49 42 70 28 Z",
    fill: "#ffffff",
    opacity: "0.26",
  }));
  svg.appendChild(env);

  // Outer silhouette crispness + skirt collar
  svg.appendChild(svgEl("path", { d: ENVELOPE_PATH, fill: "none", stroke: "rgba(20, 32, 48, 0.28)", "stroke-width": 1.1 }));
  svg.appendChild(svgEl("rect", { x: 67, y: 178, width: 46, height: 7, rx: 2, fill: pal.trim }));

  // Throat shadow & animated propane burner flame
  svg.appendChild(svgEl("ellipse", { cx: 90, cy: 185.5, rx: 19, ry: 3.5, fill: "#281814" }));
  if (!compact) {
    svg.appendChild(svgEl("path", {
      class: "burner-flame",
      d: "M82 197 Q85 182 90 173 Q95 182 98 197 Z",
      fill: `url(#${uid}-flame)`,
    }));
  }

  // 4 suspension ropes converging to the wicker gondola
  const ropeAttrs = { stroke: "#5c4128", "stroke-width": compact ? 1.8 : 1.35, "stroke-linecap": "round" };
  svg.appendChild(svgEl("line", { x1: 71, y1: 185, x2: 76, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 83, y1: 185, x2: 83, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 97, y1: 185, x2: 97, y2: 204, ...ropeAttrs }));
  svg.appendChild(svgEl("line", { x1: 109, y1: 185, x2: 104, y2: 204, ...ropeAttrs }));

  // Burner steel frame bar
  if (!compact) {
    svg.appendChild(svgEl("rect", { x: 77, y: 196, width: 26, height: 3, rx: 1, fill: "#4a4e54" }));
  }

  // Woven wicker gondola basket
  svg.appendChild(svgEl("rect", { x: 72, y: 204, width: 36, height: 26, rx: 4, fill: `url(#${uid}-wicker)`, stroke: "#4f3116", "stroke-width": 1.2 }));
  svg.appendChild(svgEl("rect", { x: 70, y: 202, width: 40, height: 5, rx: 2, fill: "#6e441f", stroke: "#452910", "stroke-width": 1 }));
  if (!compact) {
    for (const vy of [212, 219, 225]) {
      svg.appendChild(svgEl("line", { x1: 73, y1: vy, x2: 107, y2: vy, stroke: "rgba(68, 38, 14, 0.42)", "stroke-width": 1 }));
    }
    for (const vx of [80, 88, 96, 102]) {
      svg.appendChild(svgEl("line", { x1: vx, y1: 207, x2: vx, y2: 229, stroke: "rgba(255, 222, 178, 0.16)", "stroke-width": 1 }));
    }
    // Tiny leather sandbags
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
  if (!append) {
    nextCursor = null;
  }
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
  $("btn-order").textContent = prefs.order === "oldest" ? "Oldest ▾" : "Newest ▾";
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
  const allBtn = btn("Everyone", "person-chip" + (!filters.person ? " on" : ""), () => { peopleOpen = false; setFilters({ person: "" }); });
  bar.appendChild(allBtn);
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
  yearRows.sort((a, b) => (prefs.order === "oldest" ? a.year - b.year : b.year - a.year));
  if (!yearRows.length) return;
  const maxC = Math.max(1, ...yearRows.map((r) => r.count));
  const limitRows = yearRows.length > 36 ? yearRows.filter((_, i) => i % Math.ceil(yearRows.length / 28) === 0 || i === yearRows.length - 1) : yearRows;
  for (const r of limitRows) {
    const b = btn("", "year-tick" + (filters.year === r.year ? " on" : ""), () => jumpToYear(r.year));
    const bar = el("span", "year-tick-bar");
    bar.style.setProperty("--bar-h", Math.round(5 + (r.count / maxC) * 11) + "px");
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
    targetX = clamp(hit.worldX - stageW * 0.5, 0, maxScrollX);
    velX = 0;
    kickLoop();
  } else {
    setFilters({ year: filters.year === year ? null : year });
  }
}

// ---------- Panoramic Balloon Fleet Layout ----------
function renderFleet(tok, resetCamera) {
  revokeAll(fleetURLs);
  const fleet = $("balloon-fleet");
  const eraBox = $("era-markers");
  const emptyBox = $("sky-empty");
  clear(fleet);
  clear(eraBox);
  rigs = [];

  if (feedError) {
    emptyBox.hidden = false;
    clear(emptyBox);
    emptyBox.appendChild(el("h2", "", "Sky temporarily unreachable"));
    emptyBox.appendChild(el("p", "", feedError.message || "Could not load memories."));
    emptyBox.appendChild(btn("Try again", "hud-accent-btn", () => reloadFeed(false)));
    updateGlideControls();
    return;
  }

  if (!entries.length) {
    emptyBox.hidden = false;
    clear(emptyBox);
    const mini = el("div", "");
    mini.style.display = "inline-block";
    mini.appendChild(buildBalloonSVG(PALETTES[0], false).cloneNode(true));
    mini.firstChild.setAttribute("width", "76");
    mini.firstChild.setAttribute("height", "100");
    emptyBox.appendChild(mini);

    const hasFilters = !!(filters.q || filters.type || filters.person || filters.year !== null);
    emptyBox.appendChild(el("h2", "", hasFilters ? "No balloons match this view" : "The morning sky is clear"));
    emptyBox.appendChild(el("p", "", hasFilters
      ? "Try clearing a filter or searching for another word to spot more balloons."
      : "Launch your first memory into the festival sky and watch your timeline fill with color."));
    const acts = el("div", "empty-actions");
    if (hasFilters) acts.appendChild(btn("Clear filters", "hud-btn", clearAllFilters));
    if (caps.can.new) acts.appendChild(btn("+ Launch First Balloon", "hud-accent-btn", () => doAction({ kind: "new" })));
    emptyBox.appendChild(acts);

    worldW = stageW;
    maxScrollX = 0;
    camX = 0;
    targetX = 0;
    velX = 0;
    $("surf-hint").hidden = true;
    $("sky-scrubber").hidden = true;
    updateFleetTransform();
    updateGlideControls();
    $("horizon-era").textContent = "Clear Sky";
    return;
  }

  emptyBox.hidden = true;

  // Responsive spacing so balloons never collide harshly across desktop or 360px phone
  const compact = stageW <= 560;
  const count = entries.length;
  const slotStep = compact ? 168 : 206;
  const padSide = count === 1 ? Math.round(stageW * 0.5) : (compact ? 112 : 165);
  worldW = count === 1 ? stageW : Math.max(stageW, padSide * 2 + (count - 1) * slotStep);
  maxScrollX = Math.max(0, worldW - stageW);

  const usableTop = compact ? 42 : 52;
  const usableBottom = Math.max(usableTop + 180, stageH - (compact ? 58 : 74));
  const laneCount = usableBottom - usableTop > 360 ? 3 : 2;
  const lastYearSeen = new Set();

  for (let i = 0; i < count; i++) {
    const e = entries[i];
    const h = hashStr(e.id || String(i));
    const pal = pickPalette(e, i);
    const hasRich = !!(displayablePhoto(e) || (e.type === "video") || (e.type === "audio"));
    const depth = hasRich ? 1 : (h % 3 === 0 ? 0.86 : 0.94);

    // Subtle organic sizing driven by story richness and depth
    const baseWidth = compact
      ? (count === 1 ? 156 : (hasRich ? 118 : 102))
      : (count === 1 ? 188 : (hasRich ? 152 : 128));
    const bw = Math.round(baseWidth * depth);

    const worldX = count === 1
      ? Math.round(stageW * 0.5)
      : padSide + i * slotStep + ((h % 29) - 14);

    // Staggered vertical altitude wave to keep sky airy, layered & non-overlapping
    const laneIdx = count === 1 ? 0 : (i % laneCount);
    const laneSpan = Math.max(36, usableBottom - usableTop - (bw * 1.32 + 54));
    const baseRatio = count === 1
      ? 0.34
      : laneCount === 3
        ? [0.08, 0.54, 0.28][laneIdx]
        : [0.12, 0.56][laneIdx];
    const jitter = ((h >>> 6) % 24) - 12;
    const baseY = clamp(usableTop + Math.round(laneSpan * baseRatio) + jitter, usableTop, Math.max(usableTop, usableBottom - bw * 1.36 - 48));

    const rigBtn = el("button", "balloon-rig");
    rigBtn.type = "button";
    rigBtn.dataset.entryId = e.id;
    rigBtn.style.setProperty("--bw", bw + "px");
    rigBtn.style.setProperty("--tag-max", (compact ? 148 : 186) + "px");
    rigBtn.style.setProperty("--glow-tint", pal.glow);
    rigBtn.style.zIndex = String(10 + Math.round(depth * 10) + (laneIdx === 1 ? 3 : 0));
    rigBtn.setAttribute("aria-label", `${e.title || dateText(e.date)} — ${shortDate(e.date)}`);

    const lift = el("div", "balloon-lift");
    const art = el("div", "balloon-art");
    const svg = buildBalloonSVG(pal, false);
    const flame = svg.querySelector(".burner-flame");
    if (flame) flame.style.animationDelay = `-${(h % 24) / 10}s`;
    art.appendChild(svg);

    // Photo medallion strictly guarded by has_thumb === true (prevents 404 on external odd photos!)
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

    // Floating readable flight tag below basket
    const tag = el("div", "flight-tag");
    const meta = el("div", "flight-tag-meta");
    const dot = el("span", "flight-tag-dot");
    dot.style.background = pal.dot || pal.c1;
    meta.appendChild(dot);
    meta.appendChild(el("span", "", shortDate(e.date)));
    if (e.seal && e.seal.status === "verified") {
      meta.appendChild(el("span", "", "◆"));
    }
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

    // Floating chronological era marker above first balloon of each year
    const yr = yearOf(e.date);
    if (yr !== null && !lastYearSeen.has(yr) && count > 1) {
      lastYearSeen.add(yr);
      const em = el("div", "era-marker");
      em.style.left = worldX + "px";
      em.appendChild(el("span", "era-marker-label", String(yr)));
      em.appendChild(el("span", "era-marker-stem"));
      eraBox.appendChild(em);
    }

    rigs.push({
      entry: e,
      el: rigBtn,
      artEl: art,
      worldX,
      baseY,
      bw,
      phase: (h % 628) / 100,
      speed: 0.58 + ((h % 55) / 100),
      amp: 5.5 + (h % 6),
      tiltAmp: 1.4 + ((h % 14) / 10),
      depth,
      pal,
      code,
    });
  }

  if (resetCamera) {
    camX = 0;
    targetX = 0;
    velX = 0;
  } else {
    camX = clamp(camX, 0, maxScrollX);
    targetX = clamp(targetX, 0, maxScrollX);
  }

  $("surf-hint").hidden = maxScrollX <= 4;
  $("sky-scrubber").hidden = maxScrollX <= 4;
  updateFleetTransform();
  updateGlideControls();
  kickLoop();
}

function updateFleetTransform() {
  const rounded = -Math.round(camX * 10) / 10;
  $("balloon-fleet").style.transform = `translate3d(${rounded}px, 0, 0)`;
  $("era-markers").style.transform = `translate3d(${rounded}px, 0, 0)`;

  const t = animTime;
  const minVis = camX - 280;
  const maxVis = camX + stageW + 280;

  let centerRig = null;
  let bestDist = Infinity;
  const camCenter = camX + stageW * 0.5;

  for (const r of rigs) {
    const dist = Math.abs(r.worldX - camCenter);
    if (dist < bestDist) { bestDist = dist; centerRig = r; }

    if (r.worldX < minVis || r.worldX > maxVis) {
      r.el.style.visibility = "hidden";
      continue;
    }
    r.el.style.visibility = "visible";
    const bob = reduceMotion ? 0 : Math.sin(t * r.speed + r.phase) * r.amp;
    const sway = reduceMotion ? 0 : Math.sin(t * r.speed * 0.62 + r.phase + 1.1) * r.tiltAmp;
    const offset = r.el.offsetWidth ? r.el.offsetWidth * 0.5 : r.bw * 0.5;
    // Keep flight tag crisp & level while the balloon envelope sways gently!
    r.el.style.transform = `translate3d(${(r.worldX - offset).toFixed(1)}px, ${(r.baseY + bob).toFixed(1)}px, 0)`;
    if (r.artEl) r.artEl.style.transform = `rotate(${sway.toFixed(2)}deg)`;
  }

  // Update horizon compass era label & active year tick
  if (centerRig) {
    const yr = yearOf(centerRig.entry.date);
    const label = yr !== null ? String(yr) : shortDate(centerRig.entry.date);
    if (label !== activeYearLabel) {
      activeYearLabel = label;
      $("horizon-era").textContent = label + (rigs.length > 1 ? ` · ${rigs.length} aloft` : "");
      for (const b of $("year-compass").children) {
        b.classList.toggle("on", b.dataset.year === String(yr));
      }
    }
  }

  // Update scrubber thumb
  const thumb = $("sky-thumb");
  if (maxScrollX <= 2) {
    thumb.style.width = "100%";
    thumb.style.left = "0%";
    $("sky-scrubber").setAttribute("aria-valuenow", "0");
  } else {
    const ratio = clamp(stageW / worldW, 0.08, 0.65);
    const frac = clamp(camX / maxScrollX, 0, 1);
    const leftPct = frac * (1 - ratio) * 100;
    thumb.style.width = (ratio * 100).toFixed(2) + "%";
    thumb.style.left = leftPct.toFixed(2) + "%";
    $("sky-scrubber").setAttribute("aria-valuenow", String(Math.round(frac * 100)));
  }

  updateGlideControls();
}

function updateGlideControls() {
  const show = maxScrollX > 8;
  $("glide-left").hidden = !show;
  $("glide-right").hidden = !show;
  $("glide-left").disabled = camX <= 2;
  $("glide-right").disabled = camX >= maxScrollX - 2;
}

function dismissHint() {
  if (hintDismissed) return;
  hintDismissed = true;
  $("surf-hint").classList.add("gone");
}

// ---------- Unified 60fps Animation & Physics Loop ----------
function tick(now) {
  if (!lastFrameT) lastFrameT = now;
  const dt = Math.min(0.05, (now - lastFrameT) / 1000);
  lastFrameT = now;

  if (!reduceMotion) animTime += dt;

  // Inertial camera glide
  const prevCam = camX;
  if (!isDragging) {
    if (Math.abs(velX) > 2) {
      targetX = clamp(targetX + velX * dt, 0, maxScrollX);
      velX *= Math.pow(0.08, dt);
      if (targetX <= 0 || targetX >= maxScrollX) velX *= 0.4;
    } else {
      velX = 0;
    }
    const lerp = 1 - Math.exp(-9.5 * dt);
    camX += (targetX - camX) * lerp;
    if (Math.abs(targetX - camX) < 0.25) camX = targetX;
  } else {
    camX = clamp(targetX, 0, maxScrollX);
  }
  const camMoved = Math.abs(camX - prevCam) > 0.05;

  if (skyDirty || camMoved || !reduceMotion) {
    renderSky();
  }
  if (camMoved || !reduceMotion) {
    updateFleetTransform();
  }

  const stillMoving = Math.abs(targetX - camX) > 0.25 || Math.abs(velX) > 2 || isDragging;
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

// ---------- Sky Surfing Inputs ----------
const stage = $("sky-stage");

// Two-finger trackpad scroll (maps both deltaX & deltaY smoothly into horizontal sky glide!)
stage.addEventListener("wheel", (ev) => {
  if (openLogId || maxScrollX <= 2 || ev.ctrlKey) return;
  const delta = Math.abs(ev.deltaX) >= Math.abs(ev.deltaY) ? ev.deltaX : ev.deltaY;
  if (Math.abs(delta) < 0.5) return;
  ev.preventDefault();
  dismissHint();
  const unit = ev.deltaMode === 1 ? 30 : ev.deltaMode === 2 ? stageW * 0.6 : 1;
  targetX = clamp(targetX + delta * unit * 1.15, 0, maxScrollX);
  velX = delta * unit * 3.8;
  kickLoop();
}, { passive: false });

// Click-and-drag & touch-drag sky panning with momentum coast
stage.addEventListener("pointerdown", (ev) => {
  if (openLogId || ev.button !== 0 || maxScrollX <= 2) return;
  if (ev.target.closest(".glide-arrow, .sky-empty")) return;
  isDragging = true;
  dragMoved = false;
  dragPointerId = ev.pointerId;
  dragStartX = ev.clientX;
  dragLastX = ev.clientX;
  dragLastT = performance.now();
  velX = 0;
});

addEventListener("pointermove", (ev) => {
  if (scrubDragging) {
    updateScrubFromClientX(ev.clientX);
    return;
  }
  if (!isDragging || ev.pointerId !== dragPointerId) return;
  const dx = ev.clientX - dragLastX;
  const totalDx = ev.clientX - dragStartX;
  if (!dragMoved && Math.abs(totalDx) > 7) {
    dragMoved = true;
    dismissHint();
    stage.classList.add("dragging");
  }
  if (dragMoved) {
    const now = performance.now();
    const dt = Math.max(0.008, (now - dragLastT) / 1000);
    targetX = clamp(targetX - dx * 1.08, 0, maxScrollX);
    velX = clamp((-dx * 1.08) / dt, -2600, 2600);
    dragLastT = now;
    kickLoop();
  }
  dragLastX = ev.clientX;
});

function endDrag(ev) {
  if (scrubDragging) {
    scrubDragging = false;
  }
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

// Scrubber bar drag/click
const scrubber = $("sky-scrubber");
function updateScrubFromClientX(clientX) {
  const rect = scrubber.getBoundingClientRect();
  if (!rect.width || maxScrollX <= 0) return;
  const frac = clamp((clientX - rect.left) / rect.width, 0, 1);
  dismissHint();
  targetX = frac * maxScrollX;
  velX = 0;
  kickLoop();
}
scrubber.addEventListener("pointerdown", (ev) => {
  ev.preventDefault();
  scrubDragging = true;
  updateScrubFromClientX(ev.clientX);
});
scrubber.addEventListener("keydown", (ev) => {
  if (ev.key === "ArrowLeft") { ev.preventDefault(); glideBy(-stageW * 0.4); }
  else if (ev.key === "ArrowRight") { ev.preventDefault(); glideBy(stageW * 0.4); }
});

function glideBy(delta) {
  dismissHint();
  targetX = clamp(targetX + delta, 0, maxScrollX);
  velX = 0;
  kickLoop();
}
$("glide-left").addEventListener("click", () => glideBy(-stageW * 0.7));
$("glide-right").addEventListener("click", () => glideBy(stageW * 0.7));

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
  targetX = clamp(rig.worldX - stageW * 0.5, 0, maxScrollX);
  velX = 0;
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

  // Paint awning stripe header to match THIS exact balloon's ripstop palette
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

// Two-finger trackpad swipe inside Flight Log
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
    if (ev.key === "ArrowLeft") { ev.preventDefault(); glideBy(-stageW * 0.45); }
    else if (ev.key === "ArrowRight") { ev.preventDefault(); glideBy(stageW * 0.45); }
    else if (ev.key === "Home") { ev.preventDefault(); targetX = 0; velX = 0; kickLoop(); }
    else if (ev.key === "End") { ev.preventDefault(); targetX = maxScrollX; velX = 0; kickLoop(); }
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

  // Default atmosphere matches host mode cleanly (dark -> Night Glow, light -> Morning)
  if (savedSky) {
    skyPinnedByUser = true;
    applySky(savedSky);
  } else {
    applySky(mode === "dark" ? "nightglow" : "morning");
  }

  resizeCanvas();
  await reloadFeed(false);
  if (!reduceMotion) kickLoop();
}
init();
})();
