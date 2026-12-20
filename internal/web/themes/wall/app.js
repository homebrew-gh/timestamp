// The built-in "wall": a theme-matched feed and data navigator that any theme
// can switch to from the shell's Wall button (SCHEMA §11.2, "The wall"). It
// uses only Theme API v1 ops (docs/THEME_API.md) and the style tokens it is
// sent, so it always matches the active theme. Copy it to make a wall of your own.
(function () {
  // ---- Talking to the shell (docs/THEME_API.md §4) ----
  let nextId = 1;
  const pending = new Map();
  const listeners = {};

  function call(op, args) {
    return new Promise((resolve, reject) => {
      const id = String(nextId++);
      pending.set(id, { resolve, reject });
      parent.postMessage({ v: 1, id, op, args: args || {} }, "*");
    });
  }

  function on(event, fn) { (listeners[event] = listeners[event] || []).push(fn); }

  window.addEventListener("message", (ev) => {
    const msg = ev.data;
    if (ev.source !== parent || !msg || msg.v !== 1) return;
    if (msg.event) {
      (listeners[msg.event] || []).forEach((fn) => fn(msg));
      return;
    }
    const p = pending.get(String(msg.id));
    if (!p) return;
    pending.delete(String(msg.id));
    if (msg.ok) p.resolve(msg.result);
    else {
      const e = (msg.error && typeof msg.error === "object") ? msg.error : { code: "unavailable", message: String(msg.error) };
      p.reject(Object.assign(new Error(e.message), { code: e.code }));
    }
  });

  // ---- Helpers ----
  const $ = (id) => document.getElementById(id);
  function el(tag, cls, text) {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }
  function button(text, onClick, cls) {
    const b = el("button", cls || "", text);
    b.type = "button";
    b.addEventListener("click", onClick);
    return b;
  }
  function initials(name) {
    const parts = String(name || "?").trim().split(/\s+/).filter(Boolean);
    return ((parts[0] || "?")[0] + (parts.length > 1 ? parts[parts.length - 1][0] : "")).toUpperCase();
  }
  const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  function dateText(d) {
    if (!d) return "Undated";
    if (d.label) return d.label;
    const m = /^(-?\d{1,4})-(\d{2})-(\d{2})$/.exec(d.sort || "");
    if (!m) return d.sort || "Undated";
    if (d.precision === "year") return m[1];
    if (d.precision === "month") return MONTHS[+m[2] - 1] + " " + m[1];
    return (+m[3]) + " " + MONTHS[+m[2] - 1] + " " + m[1];
  }
  function dayTitle(date) {
    const m = /^(-?\d{1,4})-(\d{2})-(\d{2})$/.exec(date || "");
    if (!m) return date || "Undated";
    return (+m[3]) + " " + MONTHS[+m[2] - 1] + " " + m[1];
  }
  function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }
  const VIS = { private: "Only me", family: "Everyone here", after_death: "Later", public: "Public" };
  const TYPE_LABEL = { text: "Text", audio: "Voice", photo: "Photo", video: "Video" };
  const TYPE_ORDER = ["text", "audio", "photo", "video"];

  // Object URLs for media, released when the feed reloads.
  const objectURLs = [];
  function blobURL(blob) {
    const u = URL.createObjectURL(blob);
    objectURLs.push(u);
    return u;
  }

  // ---- State ----
  let caps = { can: {}, ops: [] };
  let opSet = new Set();
  let people = new Map();
  let scope = "all";
  let order = "newest";
  let filterType = "";
  let filterPerson = "";
  let filterYear = null; // integer year (0..9999) or null
  let feedToken = 0;
  let summaryToken = 0;
  let nextCursor = null;
  let loading = false;
  let byDay = false; // group by day (SCHEMA §11.11): the person's setting from the shell

  function personOf(id) { return people.get(id) || null; }
  function personName(id) {
    const p = personOf(id);
    return p ? (p.short_name || p.name) : null;
  }
  function yearRange(y) {
    if (y === null || y < 0 || y > 9999) return null;
    const ys = String(y).padStart(4, "0");
    return { from: ys + "-01-01", to: ys + "-12-31" };
  }

  // ---- Style tokens ----
  const tokenVars = {
    "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text", "color.muted": "--muted",
    "color.accent": "--accent", "color.on_accent": "--on-accent", "color.danger": "--danger",
    "font.body": "--font-body", "font.heading": "--font-heading",
  };
  function applyTokens(mode, tokens) {
    const root = document.documentElement.style;
    for (const [k, v] of Object.entries(tokenVars)) {
      if (typeof tokens[k] === "string" && tokens[k]) root.setProperty(v, tokens[k]);
    }
    if (typeof tokens.radius === "number") root.setProperty("--radius", tokens.radius + "px");
    if (typeof tokens.space === "number") root.setProperty("--space", tokens.space + "px");
    const m = mode === "dark" ? "dark" : "light";
    root.setProperty("color-scheme", m);
    document.documentElement.dataset.mode = m;
  }
  on("tokens", (msg) => applyTokens(msg.mode, msg.tokens || {}));

  // ---- Preferences ----
  function savePrefs() {
    call("prefs.set", { value: { scope, order } }).catch(() => {});
  }

  // ---- Filters & navigator ----
  function hasExtraFilters() {
    return Boolean($("search").value.trim() || filterType || filterPerson || filterYear !== null);
  }
  function extraFilterCount() {
    let n = 0;
    if (filterType) n++;
    if (filterPerson) n++;
    if (filterYear !== null) n++;
    return n;
  }
  function feedArgs(withExtras) {
    const args = { scope, order, limit: 20 };
    const q = $("search").value.trim();
    if (q) args.q = q;
    if (withExtras !== false) {
      if (filterType) args.types = [filterType];
      if (filterPerson) args.people = [filterPerson];
      const yr = yearRange(filterYear);
      if (yr) { args.from = yr.from; args.to = yr.to; }
    }
    return args;
  }

  function renderActiveFilters() {
    const bar = $("active-filters");
    bar.replaceChildren();
    const q = $("search").value.trim();
    $("btn-search-clear").hidden = !q;

    const badge = $("nav-badge");
    const fc = extraFilterCount();
    badge.hidden = fc === 0;
    badge.textContent = String(fc);

    const pills = [];
    if (q) pills.push(["“" + q + "”", () => { $("search").value = ""; reload(); }]);
    if (filterType) pills.push([TYPE_LABEL[filterType] || filterType, () => { filterType = ""; reload(); }]);
    if (filterPerson) pills.push([personName(filterPerson) || "Person", () => { filterPerson = ""; reload(); }]);
    if (filterYear !== null) pills.push([String(filterYear), () => { filterYear = null; reload(); }]);

    if (!pills.length) {
      bar.hidden = true;
      return;
    }
    bar.hidden = false;
    for (const [label, clearFn] of pills) {
      const p = el("span", "active-pill", label);
      const x = button("✕", clearFn);
      x.setAttribute("aria-label", "Remove filter " + label);
      p.appendChild(x);
      bar.appendChild(p);
    }
    if (pills.length > 1) {
      bar.appendChild(button("Clear all", () => {
        $("search").value = "";
        filterType = "";
        filterPerson = "";
        filterYear = null;
        reload();
      }, "clear-all"));
    }
  }

  function selectTab(next, save) {
    scope = next;
    for (const b of document.querySelectorAll(".tabs button")) {
      b.setAttribute("aria-selected", String(b.dataset.scope === scope));
    }
    if (save) savePrefs();
  }
  function selectOrder(next, save) {
    order = next === "oldest" ? "oldest" : "newest";
    for (const b of document.querySelectorAll(".order-toggle button")) {
      b.setAttribute("aria-pressed", String(b.dataset.order === order));
    }
    if (save) savePrefs();
  }

  function closeMobileNav() {
    const nav = $("wall-nav");
    if (nav.classList.contains("open")) {
      nav.classList.remove("open");
      $("btn-nav-toggle").setAttribute("aria-expanded", "false");
    }
  }

  function renderSummaryRails(baseSum, filteredSum) {
    const total = baseSum ? (baseSum.total || 0) : 0;
    const shown = filteredSum ? (filteredSum.total || 0) : total;
    $("summary-count").textContent = (filteredSum && shown !== total)
      ? `${shown} of ${plural(total, "memory", "memories")}`
      : plural(total, "memory", "memories");

    // Types rail.
    const typesBox = $("nav-types");
    typesBox.replaceChildren();
    const typeCounts = new Map((baseSum.types || []).map((t) => [t.type, t.count]));
    const typeKeys = [...new Set([...TYPE_ORDER, ...typeCounts.keys()])].filter((k) => (typeCounts.get(k) || 0) > 0);
    if (typeKeys.length) {
      $("sec-types").hidden = false;
      const allBtn = button("", () => { filterType = ""; closeMobileNav(); reload(); }, "nav-item");
      allBtn.setAttribute("aria-pressed", String(!filterType));
      allBtn.appendChild(el("span", "nav-name", "All types"));
      allBtn.appendChild(el("span", "nav-cnt", String(total)));
      typesBox.appendChild(allBtn);
      for (const k of typeKeys) {
        const b = button("", () => { filterType = filterType === k ? "" : k; closeMobileNav(); reload(); }, "nav-item");
        b.setAttribute("aria-pressed", String(filterType === k));
        b.appendChild(el("span", "nav-name", TYPE_LABEL[k] || k));
        b.appendChild(el("span", "nav-cnt", String(typeCounts.get(k) || 0)));
        typesBox.appendChild(b);
      }
    } else {
      $("sec-types").hidden = true;
    }

    // People rail (top 12).
    const peopleBox = $("nav-people");
    peopleBox.replaceChildren();
    const pRows = (baseSum.people || [])
      .filter((p) => p.count > 0 && personName(p.id))
      .slice()
      .sort((a, b) => b.count - a.count)
      .slice(0, 12);
    if (pRows.length) {
      $("sec-people").hidden = false;
      for (const row of pRows) {
        const p = personOf(row.id);
        const b = button("", () => { filterPerson = filterPerson === row.id ? "" : row.id; closeMobileNav(); reload(); }, "nav-item");
        b.setAttribute("aria-pressed", String(filterPerson === row.id));
        const dot = el("span", "dot");
        if (p && p.color) dot.style.background = p.color;
        b.appendChild(dot);
        b.appendChild(el("span", "nav-name", personName(row.id)));
        b.appendChild(el("span", "nav-cnt", String(row.count)));
        peopleBox.appendChild(b);
      }
    } else {
      $("sec-people").hidden = true;
    }

    // Years rail with proportional count bars.
    const yearsBox = $("nav-years");
    yearsBox.replaceChildren();
    const years = (baseSum.years || []).filter((y) => y.count > 0 && y.year >= 0 && y.year <= 9999).slice();
    years.sort((a, b) => order === "oldest" ? a.year - b.year : b.year - a.year);
    if (years.length) {
      $("sec-years").hidden = false;
      const maxC = Math.max(1, ...years.map((y) => y.count));
      for (const y of years) {
        const b = button("", () => { filterYear = filterYear === y.year ? null : y.year; closeMobileNav(); reload(); }, "year-row");
        b.setAttribute("aria-pressed", String(filterYear === y.year));
        b.appendChild(el("span", "", String(y.year)));
        const track = el("span", "year-bar-track");
        const fill = el("span", "year-bar-fill");
        fill.style.width = Math.max(8, Math.round((y.count / maxC) * 100)) + "%";
        track.appendChild(fill);
        b.appendChild(track);
        b.appendChild(el("span", "year-cnt", String(y.count)));
        yearsBox.appendChild(b);
      }
    } else {
      $("sec-years").hidden = true;
    }
  }

  async function refreshSummary() {
    if (!opSet.has("summary")) return;
    const tok = ++summaryToken;
    const baseArgs = feedArgs(false);
    delete baseArgs.limit;
    const filtArgs = feedArgs(true);
    delete filtArgs.limit;
    delete baseArgs.order;
    delete filtArgs.order;
    const needFiltered = Boolean(filterType || filterPerson || filterYear !== null);
    try {
      const [baseSum, filteredSum] = await Promise.all([
        call("summary", baseArgs),
        needFiltered ? call("summary", filtArgs) : Promise.resolve(null),
      ]);
      if (tok !== summaryToken) return;
      renderSummaryRails(baseSum, filteredSum);
    } catch (_) {}
  }

  // ---- One post ----
  function makeAvatar(owner, cls) {
    const av = el("div", cls || "avatar", initials(owner && owner.display_name));
    const linked = owner && owner.person_id ? personOf(owner.person_id) : null;
    if (linked && linked.color) {
      av.style.background = linked.color;
      av.style.color = "#fff";
    }
    return av;
  }

  function postFor(item) {
    const post = el("article", "post");
    post.dataset.entryId = item.id;

    const head = el("div", "post-head");
    head.appendChild(makeAvatar(item.owner, "avatar"));
    const who = el("div", "post-who");
    who.appendChild(el("strong", "", (item.owner && item.owner.display_name) || "Someone"));
    const meta = [dateText(item.date), VIS[item.visibility] || item.visibility];
    if (item.place) meta.push(item.place);
    if (item.filed_by_agent) meta.push("filed by your agent");
    who.appendChild(el("span", "post-meta", meta.join(" · ")));
    head.appendChild(who);

    const badges = el("div", "post-badges");
    if (item.type) badges.appendChild(el("span", "badge", TYPE_LABEL[item.type] || String(item.type)));
    if (item.seal === "verified") badges.appendChild(el("span", "badge seal-ok", "◆ Sealed"));
    else if (item.seal === "pending") badges.appendChild(el("span", "badge", "◇ Sealing"));
    head.appendChild(badges);
    post.appendChild(head);

    if (item.title) post.appendChild(el("h2", "post-title", item.title));
    const text = el("p", "post-text", item.excerpt || "");
    if (!item.excerpt) text.hidden = true;
    post.appendChild(text);

    const photos = item.media.filter((m) => m.kind === "photo");
    if (photos.length) {
      const grid = el("div", "media-grid");
      for (const m of photos.slice(0, 4)) {
        if (!m.has_thumb) {
          const tile = button("Show photo", () => {
            tile.disabled = true;
            call("media", { mediaId: m.id, kind: "original" }).then((blob) => {
              const img = el("img", photos.length === 1 ? "solo" : "");
              img.alt = item.title || "Photo";
              img.src = blobURL(blob);
              tile.replaceWith(img);
            }).catch(() => { tile.textContent = "Photo not available here"; });
          }, "photo-tile");
          grid.appendChild(tile);
          continue;
        }
        const img = el("img", photos.length === 1 ? "solo" : "");
        img.alt = item.title || "Photo";
        img.dataset.mediaId = m.id;
        grid.appendChild(img);
        lazyImages.observe(img);
      }
      post.appendChild(grid);
    }

    const chipPeople = (item.people || []).filter((id) => personName(id));
    if (chipPeople.length || (item.tags && item.tags.length)) {
      const chips = el("div", "chips");
      for (const id of chipPeople) {
        const p = personOf(id);
        const cb = button("", () => {
          filterPerson = filterPerson === id ? "" : id;
          reload();
        }, "chip chip-person");
        const dot = el("span", "dot");
        if (p && p.color) dot.style.background = p.color;
        cb.appendChild(dot);
        cb.appendChild(document.createTextNode(personName(id)));
        chips.appendChild(cb);
      }
      for (const t of item.tags || []) chips.appendChild(el("span", "chip", "#" + t));
      post.appendChild(chips);
    }

    const actions = el("div", "post-actions");
    const playable = item.media.find((m) => m.kind === "audio" || m.kind === "video");
    const mountPlayer = (autoPlay) => {
      const existing = post.querySelector("audio, video");
      if (existing) return Promise.resolve(existing);
      const player = el(playable.kind);
      player.controls = true;
      player.preload = "metadata";
      actions.before(player);
      return call("media", { mediaId: playable.id, kind: "proxy" })
        .catch(() => call("media", { mediaId: playable.id, kind: "original" }))
        .then((blob) => {
          player.src = blobURL(blob);
          if (autoPlay) player.play().catch(() => {});
          return player;
        })
        .catch(() => {
          player.remove();
          throw new Error("media unavailable");
        });
    };
    if (playable) {
      const play = button(playable.kind === "video" ? "▶ Watch" : "▶ Listen", () => {
        play.disabled = true;
        mountPlayer(true).then(() => play.remove()).catch(() => {
          play.disabled = false;
          play.textContent = "Couldn't load it";
        });
      });
      actions.appendChild(play);
    }
    const more = button("Read more", () => expand(item, post, more, playable ? mountPlayer : null));
    actions.appendChild(more);
    post.appendChild(actions);
    return post;
  }

  async function renderKaraoke(player, m, actionsEl, fallbackText) {
    let words = null;
    try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) {}
    if (!Array.isArray(words) || !words.length) {
      if (fallbackText) actionsEl.before(el("div", "transcript", fallbackText));
      return;
    }
    const line = el("p", "words");
    const spans = words.map((w) => {
      const s = el("span", "todo", w.word + " ");
      s.addEventListener("click", () => {
        if (!player) return;
        player.currentTime = w.start;
        player.play().catch(() => {});
      });
      line.appendChild(s);
      return s;
    });
    actionsEl.before(line);
    if (!player) return;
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

  // The whole entry: full text, transcripts (with karaoke word timings), world context and actions.
  async function expand(item, post, moreBtn, mountPlayer) {
    moreBtn.disabled = true;
    let ent;
    try {
      ent = await call("entry", { id: item.id });
    } catch (err) {
      moreBtn.textContent = err.code === "not_found" ? "No longer available" : "Couldn't open it";
      return;
    }
    moreBtn.remove();
    const text = post.querySelector(".post-text");
    if (ent.body_html) {
      // Rich text v1, checked by the server (SCHEMA §11.8): safe as HTML.
      const rich = el("div", "post-rich");
      rich.innerHTML = ent.body_html;
      text.replaceWith(rich);
      if (ent.caption) rich.after(el("p", "post-text", ent.caption));
    } else {
      const full = [ent.text, ent.caption].filter(Boolean).join("\n\n");
      if (full) { text.textContent = full; text.hidden = false; }
    }
    const actions = post.querySelector(".post-actions");
    const playableBtn = [...actions.querySelectorAll("button")].find((b) => b.textContent.startsWith("▶"));
    for (const m of ent.media || []) {
      if (m.transcript && m.transcript.status === "ready") {
        let player = post.querySelector("audio, video");
        if (!player && mountPlayer && (m.kind === "audio" || m.kind === "video")) {
          try {
            player = await mountPlayer(false);
            if (playableBtn) playableBtn.remove();
          } catch (_) {}
        }
        await renderKaraoke(player, m, actions, m.transcript.text);
      } else if (m.transcript && m.transcript.text) {
        actions.before(el("div", "transcript", m.transcript.text));
      }
      if (ent.can && ent.can.correct_transcript && m.transcript && m.transcript.status === "ready") {
        actions.appendChild(button("Correct transcript", async () => {
          const out = await call("action", { kind: "correct_transcript", entryId: item.id, mediaId: m.id }).catch(() => ({ done: false }));
          if (out.done) reload();
        }));
      }
    }

    if (ent.world && ent.world.length) {
      const pins = new Set(ent.world_pins || []);
      const box = el("div", "detail-world");
      box.appendChild(el("h3", "", "The world that day"));
      const sorted = ent.world.slice().sort((a, b) => (pins.has(b.id) ? 1 : 0) - (pins.has(a.id) ? 1 : 0));
      for (const w of sorted.slice(0, 6)) {
        const row = el("div", "world-row");
        const title = el("strong", "", (pins.has(w.id) ? "◆ " : "") + w.headline);
        row.appendChild(title);
        const wm = el("div", "world-meta");
        const desc = [w.topic, w.source, w.summary].filter(Boolean).join(" · ");
        wm.appendChild(document.createTextNode(desc + (w.source_url ? " " : "")));
        if (w.source_url) {
          wm.appendChild(button("source", () => call("open_link", { url: w.source_url }).catch(() => {}), "link"));
        }
        row.appendChild(wm);
        box.appendChild(row);
      }
      actions.before(box);
    }

    for (const src of ent.sources || []) {
      if (src.url) actions.appendChild(button("Source", () => call("open_link", { url: src.url }).catch(() => {})));
    }
    for (const [kind, label] of [["edit", "Edit"], ["share", "Share"], ["delete", "Delete"]]) {
      if (!ent.can || !ent.can[kind]) continue;
      actions.appendChild(button(label, async () => {
        const out = await call("action", { kind, entryId: item.id }).catch(() => ({ done: false }));
        if (out.done) reload();
      }, kind === "delete" ? "danger" : ""));
    }
    actions.appendChild(button("Open in Reader", () => call("open_reader", { entryId: item.id })));
  }

  // Photos load as they scroll into view.
  const lazyImages = new IntersectionObserver((seen) => {
    for (const s of seen) {
      if (!s.isIntersecting) continue;
      const img = s.target;
      lazyImages.unobserve(img);
      call("media", { mediaId: img.dataset.mediaId, kind: "thumb", size: img.dataset.size === "400" ? 400 : 1080 })
        .then((blob) => { img.src = blobURL(blob); })
        .catch(() => { img.remove(); });
    }
  }, { rootMargin: "400px" });

  // ---- Day cards (group by day, SCHEMA §11.11) ----
  const DAY_PREVIEW = 3;
  const DAY_HEADLINES = 3;

  function worldFor(items) {
    const box = el("div", "day-world");
    const weather = items.filter((w) => String(w.topic).toLowerCase() === "weather");
    const news = items.filter((w) => String(w.topic).toLowerCase() !== "weather");
    for (const w of weather) {
      box.appendChild(el("p", "day-weather", "☀ " + (w.summary ? w.headline + ": " + w.summary : w.headline)));
    }
    if (news.length) {
      const list = el("ul", "day-headlines");
      news.forEach((w, i) => {
        const li = el("li", "");
        if (i >= DAY_HEADLINES) li.hidden = true;
        if (w.source_url) {
          li.appendChild(button(w.headline, () => call("open_link", { url: w.source_url }).catch(() => {}), "link"));
        } else {
          li.appendChild(el("span", "", w.headline));
        }
        if (w.source) li.appendChild(el("span", "muted", " · " + w.source + (w.edition ? " " + w.edition : "")));
        list.appendChild(li);
      });
      box.appendChild(list);
      if (news.length > DAY_HEADLINES) {
        const more = button("+" + plural(news.length - DAY_HEADLINES, "more headline", "more headlines"), () => {
          for (const li of list.children) li.hidden = false;
          more.remove();
        }, "small");
        box.appendChild(more);
      }
    }
    return box;
  }

  function rowFor(item) {
    const row = button("", () => row.replaceWith(postFor(item)), "day-row");
    row.dataset.entryId = item.id;
    row.appendChild(makeAvatar(item.owner, "avatar small"));
    const words = el("span", "day-row-text");
    words.appendChild(el("strong", "", (item.owner && item.owner.display_name) || "Someone"));
    const kind = item.media.some((m) => m.kind === "video") ? "🎬 " : item.media.some((m) => m.kind === "audio") ? "🎙 " : "";
    const line = [item.title, item.excerpt].filter(Boolean).join(" — ");
    words.appendChild(el("span", "", " " + kind + (line || "(untitled)")));
    row.appendChild(words);
    return row;
  }

  function photoStrip(day, open) {
    const strip = el("div", "day-strip");
    for (const ph of day.photos || []) {
      const img = el("img", "");
      img.alt = "Photo";
      img.dataset.mediaId = ph.media_id;
      img.dataset.size = "400";
      const b = button("", open, "day-thumb");
      b.setAttribute("aria-label", "Open this day's photos");
      b.appendChild(img);
      strip.appendChild(b);
      lazyImages.observe(img);
    }
    return strip;
  }

  function dayCardFor(day) {
    const card = el("section", "post day-card");
    card.dataset.date = day.date;
    const head = el("div", "day-head");
    head.appendChild(el("h2", "day-title", dayTitle(day.date)));
    head.appendChild(el("span", "muted", plural(day.count, "post", "posts")));
    card.appendChild(head);
    if (day.world.length) card.appendChild(worldFor(day.world));

    const body = el("div", "day-body");
    card.appendChild(body);
    const showPreview = () => {
      body.replaceChildren();
      if (day.count === 1 && day.entries.length === 1) {
        body.appendChild(postFor(day.entries[0]));
        return;
      }
      const strip = photoStrip(day, () => openDay(day, body, showPreview));
      if (strip.children.length) body.appendChild(strip);
      for (const item of day.entries) body.appendChild(rowFor(item));
      const rest = day.count - day.entries.length;
      if (rest > 0) body.appendChild(button("+" + rest + " more", () => openDay(day, body, showPreview), "day-more"));
    };
    showPreview();
    return card;
  }

  async function openDay(day, body, showPreview) {
    const token = feedToken;
    const btn = body.querySelector(".day-more");
    if (btn) { btn.disabled = true; btn.textContent = "Loading…"; }
    const items = [];
    try {
      let cursor = null;
      do {
        const args = Object.assign(feedArgs(true), { from: day.date, to: day.date, limit: 200 });
        if (cursor) args.cursor = cursor;
        const page = await call("timeline", args);
        items.push(...page.entries);
        cursor = page.next_cursor;
      } while (cursor && token === feedToken);
    } catch (_) {
      if (btn) { btn.disabled = false; btn.textContent = "Couldn't open the day"; }
      return;
    }
    if (token !== feedToken) return;
    body.replaceChildren();
    for (const item of items) body.appendChild(postFor(item));
    body.appendChild(button("Show less", () => {
      showPreview();
      body.closest(".day-card").scrollIntoView({ block: "nearest" });
    }, "day-more"));
  }

  // ---- The feed ----
  function reload() {
    feedToken++;
    nextCursor = null;
    loading = false;
    $("feed").replaceChildren();
    while (objectURLs.length) URL.revokeObjectURL(objectURLs.pop());
    renderActiveFilters();
    refreshSummary();
    loadPage(feedToken, "");
  }

  async function loadPage(token, cursor) {
    if (loading) return;
    loading = true;
    const end = $("feed-end");
    end.textContent = "Loading…";
    const args = feedArgs(true);
    if (byDay) Object.assign(args, { limit: 10, preview: DAY_PREVIEW });
    if (cursor) args.cursor = cursor;
    try {
      const data = await call(byDay ? "days" : "timeline", args);
      if (token !== feedToken) return;
      const feed = $("feed");
      const got = byDay ? data.days : data.entries;
      if (!cursor && got.length === 0) {
        const msg = hasExtraFilters() ? "Nothing matches those filters." : "Nothing here yet.";
        feed.appendChild(el("div", "post empty muted", msg));
      }
      for (const item of got) feed.appendChild(byDay ? dayCardFor(item) : postFor(item));
      nextCursor = data.next_cursor || null;
      end.replaceChildren();
      if (nextCursor) {
        end.appendChild(button("Show more", () => loadPage(feedToken, nextCursor)));
      } else if (feed.children.length > 0 && got.length > 0) {
        end.textContent = "End of feed.";
      }
    } catch (err) {
      if (token === feedToken) end.textContent = "Couldn't load the feed: " + err.message;
    } finally {
      if (token === feedToken) loading = false;
    }
  }

  new IntersectionObserver((seen) => {
    if (seen.some((s) => s.isIntersecting) && nextCursor && !loading) loadPage(feedToken, nextCursor);
  }, { rootMargin: "600px" }).observe($("feed-end"));

  // ---- Controls & shortcuts ----
  for (const b of document.querySelectorAll(".tabs button")) {
    b.addEventListener("click", () => {
      if (b.dataset.scope !== scope) {
        selectTab(b.dataset.scope, true);
        reload();
      }
    });
  }
  for (const b of document.querySelectorAll(".order-toggle button")) {
    b.addEventListener("click", () => {
      if (b.dataset.order !== order) {
        selectOrder(b.dataset.order, true);
        reload();
      }
    });
  }
  $("btn-nav-toggle").addEventListener("click", () => {
    const open = $("wall-nav").classList.toggle("open");
    $("btn-nav-toggle").setAttribute("aria-expanded", String(open));
  });
  $("btn-search-clear").addEventListener("click", () => {
    $("search").value = "";
    reload();
  });
  // No <form> in a theme (docs/THEME_API.md §3): Enter on the input searches.
  $("search").addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") reload();
    else if (ev.key === "Escape") $("search").blur();
  });
  $("search").addEventListener("search", () => { if (!$("search").value) reload(); });
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "/" && !(ev.target instanceof HTMLInputElement || ev.target instanceof HTMLTextAreaElement)) {
      ev.preventDefault();
      $("search").focus();
    }
  });

  $("btn-new").addEventListener("click", () => call("action", { kind: "new" }).catch(() => {}));
  $("btn-record").addEventListener("click", () => call("action", { kind: "record" }).catch(() => {}));
  on("changed", reload);
  on("view", (msg) => {
    const next = msg.group_by_day === true;
    if (next !== byDay) { byDay = next; reload(); }
  });

  // ---- Start-up ----
  async function init() {
    try {
      caps = await call("capabilities");
      opSet = new Set(caps.ops || []);
      const sess = await call("session");
      applyTokens(sess.theme.mode, sess.theme.tokens);
      byDay = sess.theme.group_by_day === true;
      const arch = sess.archives.find((a) => a.slug === sess.current_archive);
      $("archive-title").textContent = (arch && arch.title) || "TimeStamp";
      $("me-avatar").textContent = initials(sess.display_name);
      $("composer").hidden = !(caps.can.new || caps.can.record);
      $("btn-new").hidden = !caps.can.new;
      $("btn-record").hidden = !caps.can.record;
      try {
        for (const p of (await call("people")).people) people.set(p.id, p);
      } catch (_) {}
      try {
        const prefs = await call("prefs.get");
        const v = prefs && prefs.value;
        if (v && typeof v === "object") {
          if (v.scope === "all" || v.scope === "family" || v.scope === "mine") selectTab(v.scope, false);
          if (v.order === "newest" || v.order === "oldest") selectOrder(v.order, false);
        }
      } catch (_) {}
      reload();
    } catch (err) {
      $("feed-end").textContent = "Could not start: " + err.message;
    }
  }
  init();
})();
