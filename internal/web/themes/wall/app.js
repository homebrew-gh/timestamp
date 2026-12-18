// The built-in "wall": a social-style feed, newest first, that any theme can
// switch to from the shell's Wall button (SCHEMA §11.2, "The wall"). It uses
// only Theme API v1 ops (docs/THEME_API.md) and the style tokens it is sent,
// so it always matches the active theme. Copy it to make a wall of your own.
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
  const VIS = { private: "Only me", family: "Everyone here", after_death: "Later", public: "Public" };

  // Object URLs for media, released when the feed reloads.
  const objectURLs = [];
  function blobURL(blob) {
    const u = URL.createObjectURL(blob);
    objectURLs.push(u);
    return u;
  }

  // ---- State ----
  let caps = { can: {} };
  let people = new Map();
  let scope = "all";
  let feedToken = 0;
  let nextCursor = null;
  let loading = false;
  let byDay = false; // group by day (SCHEMA §11.11): the person's setting from the shell

  function personName(id) {
    const p = people.get(id);
    return p ? (p.short_name || p.name) : null;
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
    root.setProperty("color-scheme", mode === "dark" ? "dark" : "light");
  }
  on("tokens", (msg) => applyTokens(msg.mode, msg.tokens || {}));

  // ---- One post ----
  function postFor(item) {
    const post = el("article", "post");
    post.dataset.entryId = item.id;

    const head = el("div", "post-head");
    head.appendChild(el("div", "avatar", initials(item.owner && item.owner.display_name)));
    const who = el("div", "post-who");
    who.appendChild(el("strong", "", (item.owner && item.owner.display_name) || "Someone"));
    const meta = [dateText(item.date), VIS[item.visibility] || item.visibility];
    if (item.place) meta.push(item.place);
    if (item.filed_by_agent) meta.push("filed by your agent");
    who.appendChild(el("span", "post-meta", meta.join(" · ")));
    head.appendChild(who);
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
          // No thumbnail (still being made, or the photo is kept elsewhere):
          // fetch the original only when asked, since it may not be here.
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

    const names = item.people.map(personName).filter(Boolean);
    if (names.length || item.tags.length) {
      const chips = el("div", "chips");
      for (const n of names) chips.appendChild(el("span", "chip", n));
      for (const t of item.tags) chips.appendChild(el("span", "chip", "#" + t));
      post.appendChild(chips);
    }

    const actions = el("div", "post-actions");
    const playable = item.media.find((m) => m.kind === "audio" || m.kind === "video");
    if (playable) {
      const play = button(playable.kind === "video" ? "▶ Watch" : "▶ Listen", () => {
        play.disabled = true;
        call("media", { mediaId: playable.id, kind: "proxy" })
          .catch(() => call("media", { mediaId: playable.id, kind: "original" }))
          .then((blob) => {
            const player = el(playable.kind);
            player.controls = true;
            player.src = blobURL(blob);
            actions.before(player);
            play.remove();
            player.play().catch(() => {});
          })
          .catch(() => { play.disabled = false; play.textContent = "Couldn't load it"; });
      });
      actions.appendChild(play);
    }
    const more = button("Read more", () => expand(item, post, more));
    actions.appendChild(more);
    post.appendChild(actions);
    return post;
  }

  // The whole entry: full text, transcripts and what the person may do.
  async function expand(item, post, moreBtn) {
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
    for (const m of ent.media) {
      if (m.transcript && m.transcript.text) {
        actions.before(el("div", "transcript", m.transcript.text));
      }
    }
    for (const src of ent.sources || []) {
      if (src.url) actions.appendChild(button("Source", () => call("open_link", { url: src.url }).catch(() => {})));
    }
    for (const [kind, label] of [["edit", "Edit"], ["share", "Share"], ["delete", "Delete"]]) {
      if (!ent.can[kind]) continue;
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
      call("media", { mediaId: img.dataset.mediaId, kind: "thumb", size: img.dataset.size === "400" ? 400 : 1080 }).then((blob) => { img.src = blobURL(blob); }).catch(() => { img.remove(); });
    }
  }, { rootMargin: "400px" });

  // ---- Day cards (group by day, SCHEMA §11.11) ----
  // One card per day: the day's world context once, a short preview of its
  // first entries with their photos as a strip, and "+N more" that opens the
  // whole day in place. Counts and entries are only what this person can see.
  const DAY_PREVIEW = 3;
  const DAY_HEADLINES = 3;

  function dayTitle(date) {
    const m = /^(-?\d{1,4})-(\d{2})-(\d{2})$/.exec(date || "");
    if (!m) return date || "Undated";
    return (+m[3]) + " " + MONTHS[+m[2] - 1] + " " + m[1];
  }
  function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }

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

  // A one-line preview of an entry; pressing it opens the full post in place.
  function rowFor(item) {
    const row = button("", () => row.replaceWith(postFor(item)), "day-row");
    row.dataset.entryId = item.id;
    row.appendChild(el("span", "avatar small", initials(item.owner && item.owner.display_name)));
    const words = el("span", "day-row-text");
    words.appendChild(el("strong", "", (item.owner && item.owner.display_name) || "Someone"));
    const kind = item.media.some((m) => m.kind === "video") ? "🎬 " : item.media.some((m) => m.kind === "audio") ? "🎙 " : "";
    const line = [item.title, item.excerpt].filter(Boolean).join(" — ");
    words.appendChild(el("span", "", " " + kind + (line || "(untitled)")));
    row.appendChild(words);
    return row;
  }

  // The day's photos (any of its entries, not only the preview); pressing one
  // opens the whole day.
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
        body.appendChild(postFor(day.entries[0])); // a quiet day is just its post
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

  // The whole day, with the feed's filters (timeline with from = to = date),
  // so it agrees with the card's count.
  async function openDay(day, body, showPreview) {
    const token = feedToken;
    const btn = body.querySelector(".day-more");
    if (btn) { btn.disabled = true; btn.textContent = "Loading…"; }
    const items = [];
    try {
      let cursor = null;
      do {
        const args = Object.assign(feedArgs(), { from: day.date, to: day.date, limit: 200 });
        if (cursor) args.cursor = cursor;
        const page = await call("timeline", args);
        items.push(...page.entries);
        cursor = page.next_cursor;
      } while (cursor && token === feedToken);
    } catch (err) {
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
  function feedArgs() {
    const args = { scope, order: "newest", limit: 20 };
    const q = $("search").value.trim();
    if (q) args.q = q;
    return args;
  }

  function reload() {
    feedToken++;
    nextCursor = null;
    loading = false;
    $("feed").replaceChildren();
    while (objectURLs.length) URL.revokeObjectURL(objectURLs.pop());
    loadPage(feedToken, "");
  }

  async function loadPage(token, cursor) {
    if (loading) return;
    loading = true;
    const end = $("feed-end");
    end.textContent = "Loading…";
    const args = feedArgs();
    if (byDay) Object.assign(args, { limit: 10, preview: DAY_PREVIEW });
    if (cursor) args.cursor = cursor;
    try {
      const data = await call(byDay ? "days" : "timeline", args);
      if (token !== feedToken) return;
      const feed = $("feed");
      const got = byDay ? data.days : data.entries;
      if (!cursor && got.length === 0) {
        feed.appendChild(el("div", "post empty muted", $("search").value.trim() ? "Nothing matches that search." : "Nothing here yet."));
      }
      for (const item of got) feed.appendChild(byDay ? dayCardFor(item) : postFor(item));
      nextCursor = data.next_cursor || null;
      end.replaceChildren();
      if (nextCursor) {
        end.appendChild(button("Show more", () => loadPage(feedToken, nextCursor)));
      } else if (feed.children.length > 0 && got.length > 0) {
        end.textContent = "You're all caught up.";
      }
    } catch (err) {
      if (token === feedToken) end.textContent = "Couldn't load the feed: " + err.message;
    } finally {
      if (token === feedToken) loading = false;
    }
  }

  // Load the next page before the reader reaches the bottom.
  new IntersectionObserver((seen) => {
    if (seen.some((s) => s.isIntersecting) && nextCursor && !loading) loadPage(feedToken, nextCursor);
  }, { rootMargin: "600px" }).observe($("feed-end"));

  // ---- Tabs and search ----
  function selectTab(next, save) {
    scope = next;
    for (const b of document.querySelectorAll(".tabs button")) b.setAttribute("aria-selected", String(b.dataset.scope === scope));
    if (save) call("prefs.set", { value: { scope } }).catch(() => {});
  }
  for (const b of document.querySelectorAll(".tabs button")) {
    b.addEventListener("click", () => { if (b.dataset.scope !== scope) { selectTab(b.dataset.scope, true); reload(); } });
  }
  // No <form> in a theme (docs/THEME_API.md §3): Enter on the input searches.
  $("search").addEventListener("keydown", (ev) => { if (ev.key === "Enter") reload(); });
  $("search").addEventListener("search", () => { if (!$("search").value) reload(); });

  $("btn-new").addEventListener("click", () => call("action", { kind: "new" }).catch(() => {}));
  $("btn-record").addEventListener("click", () => call("action", { kind: "record" }).catch(() => {}));
  on("changed", reload);
  // The person pressed Days in the shell's top bar.
  on("view", (msg) => {
    const next = msg.group_by_day === true;
    if (next !== byDay) { byDay = next; reload(); }
  });

  // ---- Start-up ----
  async function init() {
    try {
      caps = await call("capabilities");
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
        const saved = prefs && prefs.value && prefs.value.scope;
        if (saved === "all" || saved === "family" || saved === "mine") selectTab(saved, false);
      } catch (_) {}
      reload();
    } catch (err) {
      $("feed-end").textContent = "Could not start: " + err.message;
    }
  }
  init();
})();
