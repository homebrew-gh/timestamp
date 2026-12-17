(function () {
  let nextId = 1;
  const pending = new Map();
  let currentArchive = "";
  let selectedEntryId = "";
  let compact = false;

  function call(op, args) {
    return new Promise((resolve, reject) => {
      const id = String(nextId++);
      pending.set(id, { resolve, reject });
      parent.postMessage({ v: 1, id, op, args: args || {} }, "*");
    });
  }

  window.addEventListener("message", (ev) => {
    const msg = ev.data;
    if (!msg || msg.v !== 1) return;
    if (msg.event === "changed") {
      loadTimeline();
      if (selectedEntryId) loadEntry(selectedEntryId);
      return;
    }
    if (msg.id && pending.has(String(msg.id))) {
      const p = pending.get(String(msg.id));
      pending.delete(String(msg.id));
      if (msg.ok) p.resolve(msg.result);
      else p.reject(new Error(msg.error || "theme api error"));
    }
  });

  function clear(el) {
    while (el.firstChild) el.removeChild(el.firstChild);
  }

  function el(tag, cls, text) {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  async function loadPrefs() {
    try {
      const prefs = await call("prefs.get");
      compact = !!(prefs && prefs.value && prefs.value.compact);
      document.getElementById("btn-compact").textContent = "Compact: " + (compact ? "On" : "Off");
    } catch (_) {}
  }

  async function toggleCompact() {
    compact = !compact;
    document.getElementById("btn-compact").textContent = "Compact: " + (compact ? "On" : "Off");
    try {
      await call("prefs.set", { value: { compact } });
      await loadTimeline();
    } catch (_) {}
  }

  // Each call starts the list again from the newest entry; "Load more"
  // follows next_cursor (SCHEMA §8 paging) and appends the next page.
  let timelineToken = 0;
  async function loadTimeline() {
    const list = document.getElementById("timeline-list");
    const token = ++timelineToken;
    clear(list);
    await loadTimelinePage(list, token, "");
  }

  async function loadTimelinePage(list, token, cursor) {
    const scope = document.getElementById("scope-select").value || "all";
    const args = { archive: currentArchive, scope, limit: 50 };
    if (cursor) args.cursor = cursor;
    try {
      const data = await call("timeline", args);
      if (token !== timelineToken) return; // a newer reload started meanwhile
      const entries = (data && data.entries) || [];
      if (entries.length === 0 && !cursor) {
        list.appendChild(el("div", "card muted", "No visible entries yet."));
        return;
      }
      for (const item of entries) {
        const card = el("div", "card entry-item" + (item.id === selectedEntryId ? " selected" : ""));
        card.appendChild(el("strong", "", item.title || item.date_sort || item.id));
        card.appendChild(el("div", "muted", (item.date_sort || "") + " · " + item.visibility + " · seal: " + (item.ots_status || "none")));
        if (!compact && (item.body || item.caption)) {
          card.appendChild(el("p", "", (item.body || item.caption).slice(0, 160)));
        }
        card.addEventListener("click", () => loadEntry(item.id));
        list.appendChild(card);
      }
      if (data && data.next_cursor) {
        const more = el("button", "", "Load more");
        more.type = "button";
        more.addEventListener("click", () => {
          more.remove();
          loadTimelinePage(list, token, data.next_cursor);
        });
        list.appendChild(more);
      }
    } catch (err) {
      if (token !== timelineToken) return;
      list.appendChild(el("div", "card", "Error loading timeline: " + err.message));
    }
  }

  async function loadDay(dateStr) {
    const box = document.getElementById("world-day");
    clear(box);
    if (!dateStr) {
      box.textContent = "No date.";
      return;
    }
    try {
      const res = await call("day", { date: dateStr });
      const items = (res && res.items) || [];
      if (items.length === 0) {
        box.appendChild(el("div", "muted", "No saved world context for " + dateStr + "."));
        return;
      }
      for (const wi of items) {
        const row = el("div", "");
        row.appendChild(el("strong", "", wi.headline || wi.topic || "World item"));
        if (wi.summary) row.appendChild(el("div", "muted", wi.summary));
        box.appendChild(row);
      }
    } catch (err) {
      box.textContent = "World lookup error: " + err.message;
    }
  }

  async function loadEntry(id) {
    selectedEntryId = id;
    const detail = document.getElementById("entry-detail");
    clear(detail);
    try {
      const res = await call("entry", { id });
      const ent = (res && res.entry) || res;
      const state = (res && res.state) || {};
      detail.appendChild(el("h3", "", ent.title || ent.id));
      const dateSort = ent.times && ent.times.date_about && ent.times.date_about.date_sort;
      detail.appendChild(el("div", "muted", (dateSort || "") + " · " + ent.visibility + " · v" + (ent.revision ? ent.revision.version : 1)));
      if (ent.revision && ent.revision.drafted_by) {
        detail.appendChild(el("div", "muted", "Filed by: " + ent.revision.drafted_by));
      }

      try {
        const seal = await call("seal", { entryId: id });
        detail.appendChild(el("div", "muted", "Seal: " + (seal.status || "none") + (seal.btc_block ? " (BTC block " + seal.btc_block + ")" : "")));
      } catch (_) {}

      if (ent.body) detail.appendChild(el("p", "", ent.body));
      if (ent.caption) detail.appendChild(el("p", "muted", ent.caption));

      const actRow = el("div", "actions");
      for (const spec of [
        ["edit", "Edit"],
        ["share", "Share"],
        ["delete", "Delete"],
      ]) {
        const btn = el("button", spec[0] === "delete" ? "danger" : "", spec[1]);
        btn.type = "button";
        btn.addEventListener("click", async () => {
          const out = await call("action", { kind: spec[0], entryId: id });
          if (out && out.done) {
            if (spec[0] === "delete") selectedEntryId = "";
            await loadTimeline();
            if (selectedEntryId) await loadEntry(selectedEntryId);
          }
        });
        actRow.appendChild(btn);
      }
      const readerBtn = el("button", "", "Open in Reader");
      readerBtn.type = "button";
      readerBtn.addEventListener("click", () => call("open_reader", { entryId: id }));
      actRow.appendChild(readerBtn);
      detail.appendChild(actRow);

      const mediaList = ent.media || [];
      const stateMedia = state.media || {};
      for (const m of mediaList) {
        const mCard = el("div", "card");
        mCard.appendChild(el("div", "muted", (m.mime || m.role || "media") + " · " + m.id));
        const ms = stateMedia[m.id] || {};
        const mime = (m.mime || "").toLowerCase();
        if (mime.startsWith("image/")) {
          const kind = ms.thumb_400_relpath ? "thumb" : "original";
          call("media", { mediaId: m.id, kind }).then((blob) => {
            if (blob) {
              const img = document.createElement("img");
              img.className = "thumb";
              img.src = URL.createObjectURL(blob);
              mCard.appendChild(img);
            }
          }).catch(() => {});
        } else if (mime.startsWith("audio/") || mime.startsWith("video/")) {
          const kind = ms.proxy_relpath ? "proxy" : "original";
          call("media", { mediaId: m.id, kind }).then((blob) => {
            if (blob) {
              const player = document.createElement(mime.startsWith("video/") ? "video" : "audio");
              player.controls = true;
              player.src = URL.createObjectURL(blob);
              mCard.appendChild(player);
            }
          }).catch(() => {});
        }

        const corr = ent.transcript_corrections && ent.transcript_corrections[m.id];
        const trText = corr || (ms.transcript && ms.transcript.text);
        if (trText) {
          mCard.appendChild(el("pre", "transcript", trText));
        }
        const corrBtn = el("button", "", "Correct Transcript");
        corrBtn.type = "button";
        corrBtn.addEventListener("click", async () => {
          const out = await call("action", { kind: "correct_transcript", entryId: id, mediaId: m.id });
          if (out && out.done) await loadEntry(id);
        });
        mCard.appendChild(corrBtn);
        detail.appendChild(mCard);
      }

      if (dateSort) await loadDay(dateSort);
    } catch (err) {
      detail.appendChild(el("div", "", "Error: " + err.message));
    }
  }

  async function init() {
    try {
      const sess = await call("session");
      currentArchive = sess.current_archive || "";
      document.getElementById("archive-title").textContent = currentArchive || "TimeStamp";
      document.getElementById("session-info").textContent = " · " + (sess.display_name || "");
      await loadPrefs();
      await loadTimeline();
    } catch (err) {
      document.getElementById("timeline-list").textContent = "Failed to initialize session: " + err.message;
    }
  }

  document.getElementById("scope-select").addEventListener("change", loadTimeline);
  document.getElementById("btn-compact").addEventListener("click", toggleCompact);
  document.getElementById("btn-record").addEventListener("click", () => call("action", { kind: "record" }));
  document.getElementById("btn-new").addEventListener("click", () => call("action", { kind: "new" }));
  document.getElementById("btn-reader").addEventListener("click", () => call("open_reader", {}));

  init();
})();
