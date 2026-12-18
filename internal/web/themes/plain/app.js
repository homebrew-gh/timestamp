// The built-in "plain" theme: a bare-minimum interface that exercises every
// Theme API v1 op (docs/THEME_API.md). It is also the reference an agent can
// copy when it builds a theme of its own.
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

  // ---- Small DOM helpers ----
  const $ = (id) => document.getElementById(id);
  function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }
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
  function dateText(d) {
    if (!d) return "Undated";
    return d.label || d.sort || "Undated";
  }
  const objectURLs = [];
  function blobURL(blob) {
    const u = URL.createObjectURL(blob);
    objectURLs.push(u);
    return u;
  }
  function releaseURLs() { while (objectURLs.length) URL.revokeObjectURL(objectURLs.pop()); }

  // ---- State ----
  let caps = null;
  let people = [];
  let compact = false;
  let selectedEntryId = "";
  let timelineToken = 0;

  function personName(id) {
    const p = people.find((x) => x.id === id);
    return p ? (p.short_name || p.name) : "someone";
  }

  // ---- Settings (prefs) ----
  async function loadPrefs() {
    try {
      const prefs = await call("prefs.get");
      compact = !!(prefs && prefs.value && prefs.value.compact);
    } catch (_) {}
    $("btn-compact").textContent = "Compact: " + (compact ? "On" : "Off");
  }

  async function toggleCompact() {
    compact = !compact;
    $("btn-compact").textContent = "Compact: " + (compact ? "On" : "Off");
    try { await call("prefs.set", { value: { compact } }); } catch (_) {}
    await loadTimeline();
  }

  // ---- Timeline with search and filters ----
  function timelineArgs() {
    const args = { scope: $("scope-select").value, order: $("order-select").value, limit: 50 };
    const q = $("search").value.trim();
    if (q) args.q = q;
    if ($("person-select").value) args.people = [$("person-select").value];
    if ($("type-select").value) args.types = [$("type-select").value];
    return args;
  }

  async function loadTimeline() {
    const token = ++timelineToken;
    clear($("timeline-list"));
    await loadTimelinePage(token, "");
  }

  function entryCard(item) {
    const card = el("div", "card entry-item" + (item.id === selectedEntryId ? " selected" : ""));
    card.appendChild(el("strong", "", item.title || dateText(item.date)));
    const bits = [dateText(item.date), item.visibility, "seal: " + item.seal];
    if (item.media.length) bits.push(item.media.map((m) => m.kind).join(", "));
    if (item.filed_by_agent) bits.push("filed by your agent");
    card.appendChild(el("div", "muted", bits.join(" · ")));
    if (!compact && item.excerpt) card.appendChild(el("p", "", item.excerpt));
    if (!compact && item.people.length) card.appendChild(el("div", "muted", "With " + item.people.map(personName).join(", ")));
    card.addEventListener("click", () => loadEntry(item.id));
    return card;
  }

  async function loadTimelinePage(token, cursor) {
    const list = $("timeline-list");
    const args = timelineArgs();
    if (cursor) args.cursor = cursor;
    try {
      const data = await call("timeline", args);
      if (token !== timelineToken) return; // a newer reload started meanwhile
      if (data.entries.length === 0 && !cursor) {
        list.appendChild(el("div", "card muted", "No entries match."));
        return;
      }
      for (const item of data.entries) list.appendChild(entryCard(item));
      if (data.next_cursor) {
        const more = button("Load more", () => {
          more.remove();
          loadTimelinePage(token, data.next_cursor);
        });
        list.appendChild(more);
      }
    } catch (err) {
      if (token === timelineToken) list.appendChild(el("div", "card", "Error loading timeline: " + err.message));
    }
  }

  // ---- Calendar (a year of counts) ----
  async function loadCalendar() {
    const box = $("calendar");
    clear(box);
    const year = parseInt($("year-input").value, 10);
    if (!year) return;
    try {
      const cal = await call("calendar", { year });
      if (cal.days.length === 0) {
        box.appendChild(el("div", "muted", "No entries in " + year + "."));
        return;
      }
      for (const d of cal.days) {
        box.appendChild(button(d.date + " (" + d.count + ")", () => loadDay(d.date), "day-chip"));
      }
    } catch (err) {
      box.textContent = "Calendar error: " + err.message;
    }
  }

  // ---- One day: the world and the entries on it ----
  async function loadDay(date) {
    const box = $("world-day");
    clear(box);
    if (!date) return;
    try {
      const day = await call("day", { date });
      box.appendChild(el("h3", "", date));
      if (caps && caps.can.new) {
        box.appendChild(button("Add a memory for this day", async () => {
          const out = await call("action", { kind: "new", prefill: { date } });
          if (out.done) await loadDay(date);
        }));
      }
      if (day.world.length === 0) box.appendChild(el("div", "muted", "No saved world context for this day."));
      for (const wi of day.world) {
        const row = el("div", "world-item");
        row.appendChild(el("strong", "", wi.headline));
        row.appendChild(el("span", "muted", " · " + wi.topic + " · " + wi.source));
        if (wi.summary) row.appendChild(el("div", "muted", wi.summary));
        if (wi.source_url) row.appendChild(button("Open source", () => call("open_link", { url: wi.source_url }).catch(() => {})));
        box.appendChild(row);
      }
      if (day.entries.length) {
        box.appendChild(el("h4", "", "Entries that day"));
        for (const item of day.entries) box.appendChild(entryCard(item));
      }
    } catch (err) {
      box.textContent = "Day error: " + err.message;
    }
  }

  // ---- One entry ----
  async function loadEntry(id) {
    selectedEntryId = id;
    releaseURLs();
    const detail = $("entry-detail");
    clear(detail);
    let ent;
    try {
      ent = await call("entry", { id });
    } catch (err) {
      detail.appendChild(el("div", "", err.code === "not_found" ? "This entry isn't available." : "Error: " + err.message));
      return;
    }
    detail.appendChild(el("h3", "", ent.title || dateText(ent.date)));
    detail.appendChild(el("div", "muted", [dateText(ent.date), ent.visibility, "by " + ent.owner.display_name, "v" + ent.revisions.length].join(" · ")));
    if (ent.filed_by_agent) detail.appendChild(el("div", "muted", "Filed by your agent"));
    const seal = await call("seal", { entryId: id }).catch(() => ent.seal);
    detail.appendChild(el("div", "muted", "Seal: " + seal.status + (seal.btc_block ? " (Bitcoin block " + seal.btc_block + ")" : "")));
    if (ent.people.length) detail.appendChild(el("div", "muted", "With " + ent.people.map(personName).join(", ")));
    if (ent.body_html) {
      // body_html is rich text v1, checked by the server (SCHEMA §11.8): no
      // scripts, styles or handlers, so it may be set as HTML.
      const rich = el("div", "rich");
      rich.innerHTML = ent.body_html;
      detail.appendChild(rich);
    } else if (ent.text) {
      detail.appendChild(el("p", "plain-text", ent.text));
    }
    if (ent.caption) detail.appendChild(el("p", "muted", ent.caption));
    for (const src of ent.sources) {
      if (src.url) detail.appendChild(button("Source: " + (src.citation || src.url), () => call("open_link", { url: src.url }).catch(() => {})));
    }

    const actRow = el("div", "actions");
    const acts = [["edit", "Edit"], ["share", "Share"], ["delete", "Delete"]];
    for (const [kind, label] of acts) {
      if (!ent.can[kind]) continue;
      actRow.appendChild(button(label, async () => {
        const out = await call("action", { kind, entryId: id });
        if (out.done) {
          if (kind === "delete") selectedEntryId = "";
          await loadTimeline();
          if (selectedEntryId) await loadEntry(out.entryId || selectedEntryId);
          else clear(detail);
        }
      }, kind === "delete" ? "danger" : ""));
    }
    actRow.appendChild(button("Open in Reader", () => call("open_reader", { entryId: id })));
    detail.appendChild(actRow);

    for (const m of ent.media) {
      const mCard = el("div", "card");
      mCard.appendChild(el("div", "muted", m.kind + (m.duration_sec ? " · " + Math.round(m.duration_sec) + " s" : "")));
      if (m.kind === "photo") {
        call("media", { mediaId: m.id, kind: m.has_thumb ? "thumb" : "original", size: 400 }).then((blob) => {
          const img = el("img", "thumb");
          img.alt = ent.title || "photo";
          img.src = blobURL(blob);
          mCard.appendChild(img);
        }).catch(() => {});
      } else if (m.kind === "audio" || m.kind === "video") {
        call("media", { mediaId: m.id, kind: "proxy" })
          .catch(() => call("media", { mediaId: m.id, kind: "original" }))
          .then((blob) => {
            const player = el(m.kind);
            player.controls = true;
            player.src = blobURL(blob);
            mCard.insertBefore(player, mCard.children[1] || null);
            if (m.transcript.status === "ready") highlightWords(player, m, mCard);
          }).catch(() => {});
      }
      if (m.transcript.text) {
        mCard.appendChild(el("div", "muted", "Transcript (" + (m.transcript.origin || "unknown") + ")"));
        mCard.appendChild(el("pre", "transcript", m.transcript.text));
      }
      if (ent.can.correct_transcript && (m.kind === "audio" || m.kind === "video")) {
        mCard.appendChild(button("Correct Transcript", async () => {
          const out = await call("action", { kind: "correct_transcript", entryId: id, mediaId: m.id });
          if (out.done) await loadEntry(id);
        }));
      }
      detail.appendChild(mCard);
    }

    await loadDay(ent.date.sort);
  }

  // Word highlighting during playback, from the media's word timings.
  async function highlightWords(player, m, card) {
    let words;
    try { words = await call("media", { mediaId: m.id, kind: "words" }); } catch (_) { return; }
    if (!Array.isArray(words) || words.length === 0) return;
    const line = el("p", "words");
    const spans = words.map((w) => {
      const s = el("span", "", w.word + " ");
      s.addEventListener("click", () => { player.currentTime = w.start; player.play(); });
      line.appendChild(s);
      return s;
    });
    card.appendChild(line);
    player.addEventListener("timeupdate", () => {
      const t = player.currentTime;
      words.forEach((w, i) => spans[i].classList.toggle("now", t >= w.start && t < w.end));
    });
  }

  // ---- Style tokens: follow the person's light or dark choice ----
  const tokenVars = {
    "color.bg": "--bg", "color.surface": "--surface", "color.text": "--text", "color.muted": "--muted",
    "color.accent": "--accent", "color.on_accent": "--on-accent", "color.danger": "--danger",
  };
  function applyTokens(mode, tokens) {
    const root = document.documentElement.style;
    for (const [k, v] of Object.entries(tokenVars)) {
      if (typeof tokens[k] === "string") root.setProperty(v, tokens[k]);
    }
    root.setProperty("color-scheme", mode === "dark" ? "dark" : "light");
  }
  on("tokens", (msg) => applyTokens(msg.mode, msg.tokens || {}));

  // ---- Start-up ----
  async function init() {
    try {
      caps = await call("capabilities");
      const sess = await call("session");
      applyTokens(sess.theme.mode, sess.theme.tokens);
      $("archive-title").textContent = (sess.archives.find((a) => a.slug === sess.current_archive) || {}).title || "TimeStamp";
      $("session-info").textContent = " · " + sess.display_name;
      $("btn-record").hidden = !caps.can.record;
      $("btn-new").hidden = !caps.can.new;
      people = (await call("people")).people;
      const sel = $("person-select");
      for (const p of people) sel.appendChild(Object.assign(el("option", "", p.name), { value: p.id }));
      $("year-input").value = String(new Date().getFullYear());
      await loadPrefs();
      await loadTimeline();
      await loadCalendar();
    } catch (err) {
      $("timeline-list").textContent = "Could not start: " + err.message;
    }
  }

  on("changed", async () => {
    await loadTimeline();
    await loadCalendar();
    if (selectedEntryId) await loadEntry(selectedEntryId);
  });

  for (const id of ["scope-select", "order-select", "person-select", "type-select"]) $(id).addEventListener("change", loadTimeline);
  $("search").addEventListener("keydown", (ev) => { if (ev.key === "Enter") loadTimeline(); });
  $("year-input").addEventListener("change", loadCalendar);
  $("btn-compact").addEventListener("click", toggleCompact);
  $("btn-record").addEventListener("click", () => call("action", { kind: "record" }));
  $("btn-new").addEventListener("click", () => call("action", { kind: "new" }));
  $("btn-reader").addEventListener("click", () => call("open_reader", {}));

  init();
})();
