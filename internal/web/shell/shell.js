(function () {
  const loginScreen = document.getElementById("login-screen");
  const userPrimary = document.getElementById("user-primary");
  const userControls = document.getElementById("user-controls");
  const logoutBtn = document.getElementById("btn-logout");
  const archiveSelect = document.getElementById("archive-select");
  const readerLink = document.getElementById("fallback-reader-link");
  const themeFrame = document.getElementById("theme-frame");
  const modeSelect = document.getElementById("mode-select");
  const modal = document.getElementById("action-modal");
  const actionTitle = document.getElementById("action-title");
  const actionFields = document.getElementById("action-fields");
  const actionError = document.getElementById("action-error");
  const actionForm = document.getElementById("action-form");
  const actionCancel = document.getElementById("action-cancel");

  let currentUser = null;
  let archives = [];
  let currentArchive = "";
  let currentTheme = null;
  let modalSubmitFn = null;
  let activeRecorder = null;
  let activeStream = null;
  let recordKind = "audio";
  let modalGen = 0; // bumped per action screen, so a late recorder stop can't leak into the next one
  let recordedBlob = null;

  async function api(method, path, body, extraHeaders) {
    const opts = { method, credentials: "same-origin", headers: Object.assign({}, extraHeaders || {}) };
    if (body !== undefined && body !== null) {
      if (body instanceof Uint8Array || body instanceof Blob || body instanceof ArrayBuffer) {
        opts.body = body;
      } else {
        opts.headers["Content-Type"] = "application/json";
        opts.body = JSON.stringify(body);
      }
    }
    const resp = await fetch(path, opts);
    if (!resp.ok) {
      let msg = "HTTP " + resp.status;
      try {
        const j = await resp.json();
        if (j && j.error) msg = j.error;
      } catch (_) {}
      const err = new Error(msg);
      err.status = resp.status;
      throw err;
    }
    if (resp.status === 204) return null;
    const ct = resp.headers.get("Content-Type") || "";
    if (ct.includes("application/json")) return resp.json();
    return resp.blob();
  }

  function applyTokens(tokens) {
    if (!tokens) return;
    const map = {
      "color.bg": "--ts-bg",
      "color.surface": "--ts-surface",
      "color.text": "--ts-text",
      "color.muted": "--ts-muted",
      "color.accent": "--ts-accent",
      "color.on_accent": "--ts-on-accent",
      "color.danger": "--ts-danger",
      "font.body": "--ts-font-body",
      "font.heading": "--ts-font-heading",
    };
    const root = document.documentElement.style;
    for (const [k, cssVar] of Object.entries(map)) {
      if (typeof tokens[k] === "string" && tokens[k]) root.setProperty(cssVar, tokens[k]);
    }
    if (typeof tokens.radius === "number") root.setProperty("--ts-radius", tokens.radius + "px");
    if (typeof tokens.space === "number") root.setProperty("--ts-space", tokens.space + "px");
    const mode = tokens.mode === "dark" ? "dark" : "light";
    root.setProperty("color-scheme", mode);
    document.documentElement.dataset.mode = mode;
  }

  // Light and dark (SCHEMA §11.2): the set shown is the person's setting when
  // the theme offers it, the device's for "system", else the theme's only mode.
  const darkQuery = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
  let shown = null; // { mode, tokens }

  function pickShown() {
    const modes = (currentTheme && currentTheme.modes) || {};
    const pref = (currentTheme && currentTheme.mode_pref) || "system";
    const want = pref === "system" ? (darkQuery && darkQuery.matches ? "dark" : "light") : pref;
    if (modes[want]) return { mode: want, tokens: modes[want] };
    const base = (currentTheme && currentTheme.tokens) || {};
    return { mode: base.mode === "dark" ? "dark" : "light", tokens: base };
  }

  // applyShown restyles the shell and, when tell is set and the set changed,
  // sends the theme the tokens event.
  function applyShown(tell) {
    if (!currentTheme) return;
    const next = pickShown();
    const changed = !shown || shown.mode !== next.mode || JSON.stringify(shown.tokens) !== JSON.stringify(next.tokens);
    shown = next;
    applyTokens(next.tokens);
    showModeMenu(next.mode);
    if (tell && changed && themeFrame.contentWindow) {
      themeFrame.contentWindow.postMessage({ v: 1, event: "tokens", mode: next.mode, tokens: next.tokens }, "*");
    }
  }
  // The mode menu shows what is on screen: the person's setting when the
  // theme offers it (or "system"), else the mode shown. Modes the theme
  // doesn't offer can't be picked (docs/THEME_API_PROPOSALS.md finding 19).
  function showModeMenu(shownMode) {
    if (!modeSelect || !currentTheme) return;
    const modes = currentTheme.modes || {};
    const pref = currentTheme.mode_pref || "system";
    for (const opt of modeSelect.options) {
      opt.disabled = opt.value !== "system" && !modes[opt.value];
    }
    modeSelect.value = pref === "system" || modes[pref] ? pref : shownMode;
  }

  if (darkQuery && darkQuery.addEventListener) darkQuery.addEventListener("change", () => applyShown(true));

  // Theme API v1 (docs/THEME_API.md): tell the theme its archive changed.
  function sendChanged() {
    if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed", archive: currentArchive }, "*");
  }

  // Live updates (SCHEMA §12.2, "The shell follows the feed"): changes made
  // on other devices or by other people reach the page as one data-free
  // changed event, held while the action screen is open.
  const SYNC_EVERY_MS = 20000;
  let syncArchive = "";
  let syncCursor = null;
  let syncQueue = Promise.resolve();
  let changedHeld = false;
  function changesPath(slug, query) {
    return "/api/v1/archives/" + encodeURIComponent(slug) + "/changes?" + query;
  }
  async function syncStep(quiet) {
    const slug = currentArchive;
    if (!slug || !currentUser) return;
    if (syncArchive !== slug) {
      syncArchive = slug;
      syncCursor = null;
    }
    let saw = false;
    try {
      if (syncCursor) {
        for (let pages = 0; pages < 20; pages++) {
          const res = await api("GET", changesPath(slug, "limit=1000&cursor=" + encodeURIComponent(syncCursor)));
          if (syncArchive !== slug) return;
          syncCursor = res.next_cursor;
          if ((res.changed && res.changed.length) || (res.removed && res.removed.length)) saw = true;
          if (!res.more) break;
        }
      }
    } catch (err) {
      if (err.status !== 410) return; // offline or signed out: try again later
      syncCursor = null;
      saw = true;
    }
    if (!syncCursor) {
      try {
        const res = await api("GET", changesPath(slug, "start=now"));
        if (syncArchive === slug) syncCursor = res.next_cursor;
      } catch (_) {
        return;
      }
    }
    if (saw && !quiet && currentArchive === slug) liveChanged();
  }
  // Steps run one at a time, so a cursor is never used twice.
  function syncNow(quiet) {
    syncQueue = syncQueue.then(() => syncStep(quiet), () => syncStep(quiet));
    return syncQueue;
  }
  function liveChanged() {
    if (modal.open) {
      changedHeld = true;
      return;
    }
    changedHeld = false;
    sendChanged();
  }
  modal.addEventListener("close", () => { if (changedHeld) liveChanged(); });
  setInterval(() => { if (document.visibilityState === "visible") syncNow(false); }, SYNC_EVERY_MS);
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") syncNow(false); });
  window.addEventListener("focus", () => syncNow(false));

  // The person's own action: catch the cursor up past it first, so the feed
  // doesn't send the same change again, then tell the page once.
  function notifyChanged() {
    changedHeld = false;
    syncNow(true).then(sendChanged, sendChanged);
  }

  function setReaderHref(slug) {
    readerLink.href = "/read/" + encodeURIComponent(slug || "family") + "/";
  }

  async function loadThemeForArchive(slug) {
    currentArchive = slug;
    syncNow(true);
    setReaderHref(slug);
    refreshApprovals();
    currentTheme = await api("GET", "/api/v1/archives/" + encodeURIComponent(slug) + "/theme");
    shown = null;
    applyShown(false);
    themeFrame.classList.remove("hidden");
    showView();
  }

  // The wall (SCHEMA §11.2, "The wall"): the frame shows the theme or its
  // wall, which wears the same tokens. The Wall button switches and saves it.
  const wallBtn = document.getElementById("btn-wall");
  function wallShowing() {
    return !!(currentTheme && currentTheme.view === "wall" && currentTheme.wall && currentTheme.wall.url);
  }
  function showView() {
    const url = wallShowing() ? currentTheme.wall.url : currentTheme.url;
    wallBtn.setAttribute("aria-pressed", String(wallShowing()));
    if (themeFrame.getAttribute("src") !== url) themeFrame.src = url;
    showDaysButton();
  }

  // Group by day (SCHEMA §11.11): the Days button shows only when the page in
  // the frame honours the setting; pressing it saves the setting and tells
  // the page with the view event.
  const daysBtn = document.getElementById("btn-days");
  function groupByDay() {
    return !!(currentTheme && currentTheme.group_by_day === true);
  }
  function showDaysButton() {
    const pages = (currentTheme && currentTheme.group_by_day_pages) || {};
    const honoured = wallShowing() ? pages.wall === true : pages.theme === true;
    daysBtn.classList.toggle("hidden", !honoured);
    daysBtn.setAttribute("aria-pressed", String(groupByDay()));
  }
  daysBtn.addEventListener("click", async () => {
    if (!currentArchive || !currentTheme) return;
    const next = !groupByDay();
    const path = "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences";
    currentTheme.group_by_day = next;
    showDaysButton();
    if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "view", group_by_day: next }, "*");
    try {
      const prefs = (await api("GET", path)) || {};
      prefs.group_by_day = next;
      await api("PUT", path, prefs);
    } catch (_) {} // still switched for this visit
  });
  // Theme preferences key: the built-in wall keeps its own; a theme's wall
  // shares the theme's.
  function prefsKey() {
    return wallShowing() && currentTheme.wall.source === "builtin" ? "wall" : currentTheme.id;
  }
  wallBtn.addEventListener("click", async () => {
    if (!currentArchive || !currentTheme) return;
    const next = wallShowing() ? "theme" : "wall";
    const path = "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences";
    currentTheme.view = next;
    showView();
    try {
      const prefs = (await api("GET", path)) || {};
      prefs.view = next;
      await api("PUT", path, prefs);
    } catch (_) {} // still switched for this visit
  });

  async function refreshSession() {
    try {
      const me = await api("GET", "/api/v1/me/profile");
      currentUser = me.user || me;
      const archRes = await api("GET", "/api/v1/archives");
      archives = archRes.archives || [];
      loginScreen.classList.add("hidden");
      userPrimary.classList.remove("hidden");
      userControls.classList.remove("hidden");
      logoutBtn.classList.remove("hidden");
      document.getElementById("user-name").textContent = currentUser.display_name || currentUser.username || "";
      menuBtn.classList.add("signed-in");
      archiveSelect.innerHTML = "";
      for (const a of archives) {
        const opt = document.createElement("option");
        opt.value = a.slug;
        opt.textContent = a.title + " (" + a.slug + ")";
        archiveSelect.appendChild(opt);
      }
      if (archives.length > 0) {
        archiveSelect.classList.remove("hidden");
        const slug = archives.some((a) => a.slug === currentArchive) ? currentArchive : archives[0].slug;
        archiveSelect.value = slug;
        await loadThemeForArchive(slug);
      }
    } catch (_) {
      currentUser = null;
      userPrimary.classList.add("hidden");
      userControls.classList.add("hidden");
      logoutBtn.classList.add("hidden");
      document.getElementById("user-name").textContent = "";
      menuBtn.classList.remove("signed-in");
      archiveSelect.classList.add("hidden");
      themeFrame.classList.add("hidden");
      themeFrame.removeAttribute("src");
      loginScreen.classList.remove("hidden");
    }
  }

  async function tusUpload(slug, blob, filename) {
    const createResp = await fetch("/api/v1/archives/" + encodeURIComponent(slug) + "/uploads", {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Tus-Resumable": "1.0.0",
        "Upload-Length": String(blob.size),
        // tus metadata is base64 of the UTF-8 bytes; btoa alone fails on non-Latin-1 names.
        "Upload-Metadata": "filename " + btoa(String.fromCharCode(...new TextEncoder().encode(filename || "recording.webm"))),
      },
    });
    if (!createResp.ok) throw new Error(createResp.status === 413 ? "That file is too large to upload." : "upload create failed");
    const loc = createResp.headers.get("Location");
    // At most 16 MiB per PATCH, so recordings and files over the server's
    // 64 MiB per-request cap still upload (SCHEMA §10.3, §11.7).
    const CHUNK = 16 * 1024 * 1024;
    let offset = 0;
    do {
      const piece = blob.slice(offset, Math.min(offset + CHUNK, blob.size));
      const patchResp = await fetch(loc, {
        method: "PATCH",
        credentials: "same-origin",
        headers: {
          "Tus-Resumable": "1.0.0",
          "Upload-Offset": String(offset),
          "Content-Type": "application/offset+octet-stream",
        },
        body: piece,
      });
      if (!patchResp.ok) throw new Error("upload patch failed");
      const next = parseInt(patchResp.headers.get("Upload-Offset") || "", 10);
      offset = Number.isFinite(next) && next > offset ? next : offset + piece.size;
    } while (offset < blob.size);
    return loc.split("/").pop();
  }

  // The entry type for an attached file (SCHEMA §11.7): by its MIME type,
  // else its extension.
  function fileEntryType(file) {
    const mime = (file && file.type) || "";
    const ext = ((file && file.name) || "").split(".").pop().toLowerCase();
    if (mime.startsWith("image/") || ["jpg", "jpeg", "png", "webp", "heic"].includes(ext)) return "photo";
    if (mime.startsWith("video/") || ["mp4", "mov", "webm"].includes(ext)) return "video";
    if (mime.startsWith("audio/") || ["m4a", "mp3", "wav", "ogg", "opus", "flac"].includes(ext)) return "audio";
    return "text";
  }

  // Stop any recording and release the camera and microphone.
  function stopMedia() {
    if (activeRecorder && activeRecorder.state !== "inactive") {
      try { activeRecorder.stop(); } catch (_) {}
    }
    if (activeStream) {
      activeStream.getTracks().forEach((t) => t.stop());
      activeStream = null;
    }
  }
  modal.addEventListener("close", stopMedia);

  function addField(labelText, inputEl) {
    const wrap = document.createElement("div");
    wrap.className = "field";
    const lbl = document.createElement("label");
    lbl.textContent = labelText;
    wrap.appendChild(lbl);
    wrap.appendChild(inputEl);
    actionFields.appendChild(wrap);
    return inputEl;
  }

  // Hide from AI agents (SCHEMA §12.5): the owner's own switch, under visibility.
  function addAgentHiddenField(checked) {
    const wrap = document.createElement("div");
    wrap.className = "field field-check";
    const lbl = document.createElement("label");
    const box = Object.assign(document.createElement("input"), { type: "checkbox", id: "agent-hidden", checked: !!checked });
    lbl.appendChild(box);
    lbl.appendChild(document.createTextNode(" Hide from AI agents"));
    const note = Object.assign(document.createElement("p"), { className: "field-note", textContent: "No agent or connected app can read or find this entry. People who can see it still do." });
    wrap.appendChild(lbl);
    wrap.appendChild(note);
    actionFields.appendChild(wrap);
    return box;
  }

  function openModal(title, buildFn, submitFn) {
    actionTitle.textContent = title;
    actionError.textContent = "";
    actionFields.innerHTML = "";
    recordedBlob = null;
    stopMedia();
    modalGen++;
    buildFn();
    modalSubmitFn = submitFn;
    modal.showModal();
  }

  // A FuzzyDate from a theme, checked (docs/THEME_API.md §6, FuzzyDate).
  const FUZZY_PRECISIONS = ["exact", "month", "season", "year", "range", "approx"];
  function checkFuzzyDate(d) {
    const ok = d && typeof d === "object" && !Array.isArray(d) &&
      DAY.test(d.sort) && DAY.test(d.start) && DAY.test(d.end) &&
      d.start <= d.sort && d.sort <= d.end && FUZZY_PRECISIONS.includes(d.precision) &&
      (d.label === undefined || d.label === null || (typeof d.label === "string" && d.label.length <= 200));
    if (!ok) throw new ThemeError("invalid_args", "prefill.date must be YYYY-MM-DD or a FuzzyDate with sort, start <= sort <= end, and a precision");
  }
  function fuzzyAbout(d) {
    const about = { date_sort: d.sort, date_start: d.start, date_end: d.end, precision: d.precision };
    if (d.label) about.display_label = d.label;
    return about;
  }

  // The entry's day is the person's own, in their browser's time zone, and
  // the entry says which zone that is (PHASE4_PROPOSALS.md P4-1). Without one
  // the server uses its home zone.
  function entryTimes(about) {
    let zone = "";
    try { zone = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (_) {}
    if (!zone) return { date_about: about };
    return { recorded_timezone: zone, date_about: Object.assign({}, about, { timezone: zone }) };
  }

  function runActionModal(args) {
    const kind = args && args.kind;
    return new Promise((resolve) => {
      actionCancel.onclick = () => { modal.close(); resolve({ done: false }); };
      if (kind === "new" || kind === "record") {
        // Fields are built inside openModal's build step: openModal clears the
        // form first, so anything added before it would be wiped.
        let titleIn, bodyEditor, visIn, agentIn, dateIn, fuzzyDate, fuzzyShown;
        let fileIn = null;
        const build = () => {
        const prefill = (args && args.prefill) || {};
        titleIn = addField("Title", Object.assign(document.createElement("input"), { required: true, value: typeof prefill.title === "string" ? prefill.title : "" }));
        bodyEditor = window.TimeStampEditor.create({ label: kind === "record" ? "Notes" : "Text" });
        addField(kind === "record" ? "Notes" : "Text", bodyEditor.element);
        visIn = addField("Visibility", document.createElement("select"));
        for (const v of ["private", "family", "public"]) {
          visIn.appendChild(Object.assign(document.createElement("option"), { value: v, textContent: v }));
        }
        agentIn = addAgentHiddenField(false);
        // prefill.date is a YYYY-MM-DD day or a FuzzyDate (finding 23). A
        // fuzzy one shows as its label (or its span) and is saved as it
        // came, unless the person types a day over it.
        fuzzyShown = "";
        fuzzyDate = prefill.date && typeof prefill.date === "object" ? prefill.date : null;
        if (fuzzyDate) fuzzyShown = fuzzyDate.label || (fuzzyDate.start === fuzzyDate.end ? fuzzyDate.start : fuzzyDate.start + " to " + fuzzyDate.end);
        dateIn = addField(fuzzyDate ? "Date (as given, or type YYYY-MM-DD)" : "Date (YYYY-MM-DD)", Object.assign(document.createElement("input"), {
          value: fuzzyDate ? fuzzyShown
            : DAY.test(prefill.date || "") ? prefill.date
            : new Date(Date.now() - new Date().getTimezoneOffset() * 60000).toISOString().slice(0, 10), // local date, not UTC
        }));
        if (kind === "record") {
          // Voice or video (SCHEMA §11.7). Video asks for camera and
          // microphone together and shows a live preview while recording.
          recordKind = "audio";
          const modeWrap = document.createElement("div");
          modeWrap.className = "record-mode";
          modeWrap.setAttribute("role", "radiogroup");
          modeWrap.setAttribute("aria-label", "Record");
          const recBtn = document.createElement("button");
          recBtn.type = "button";
          const status = document.createElement("span");
          status.setAttribute("aria-live", "polite");
          status.textContent = " Idle";
          let chunks = [];
          const audioBack = Object.assign(document.createElement("audio"), { controls: true, className: "hidden" });
          const videoBack = Object.assign(document.createElement("video"), { controls: true, playsInline: true, className: "hidden record-video" });
          const preview = Object.assign(document.createElement("video"), { muted: true, autoplay: true, playsInline: true, className: "hidden record-video" });
          const label = () => { recBtn.textContent = recordKind === "video" ? "Start Video Recording" : "Start Microphone Recording"; };
          for (const [value, text] of [["audio", "Voice"], ["video", "Video"]]) {
            const lbl = document.createElement("label");
            const radio = Object.assign(document.createElement("input"), { type: "radio", name: "record-kind", value, checked: value === "audio" });
            radio.onchange = () => {
              if (activeRecorder && activeRecorder.state !== "inactive") { radio.checked = false; return; }
              recordKind = value;
              recordedBlob = null;
              audioBack.classList.add("hidden");
              videoBack.classList.add("hidden");
              status.textContent = " Idle";
              label();
            };
            lbl.appendChild(radio);
            lbl.appendChild(document.createTextNode(" " + text));
            modeWrap.appendChild(lbl);
          }
          label();
          recBtn.onclick = async () => {
            if (!activeRecorder || activeRecorder.state === "inactive") {
              const video = recordKind === "video";
              let stream;
              try {
                stream = await navigator.mediaDevices.getUserMedia(video
                  ? { audio: true, video: { width: { ideal: 1280 }, height: { ideal: 720 }, facingMode: "user" } }
                  : { audio: true });
              } catch (err) {
                status.textContent = (video ? " Camera or microphone unavailable: " : " Microphone unavailable: ") + (err.message || err.name || "permission denied");
                return;
              }
              activeStream = stream;
              const recOpts = {};
              if (video) {
                const types = ["video/webm;codecs=vp9,opus", "video/webm;codecs=vp8,opus", "video/webm", "video/mp4"];
                const type = types.find((t) => window.MediaRecorder.isTypeSupported && MediaRecorder.isTypeSupported(t));
                if (type) recOpts.mimeType = type;
                recOpts.videoBitsPerSecond = 2500000;
                preview.srcObject = stream;
                preview.classList.remove("hidden");
                videoBack.classList.add("hidden");
              }
              try {
                activeRecorder = new MediaRecorder(stream, recOpts);
              } catch (_) {
                activeRecorder = new MediaRecorder(stream);
              }
              chunks = [];
              recordedBlob = null;
              const gen = modalGen;
              activeRecorder.ondataavailable = (ev) => { if (ev.data.size > 0) chunks.push(ev.data); };
              activeRecorder.onstop = () => {
                const type = (activeRecorder && activeRecorder.mimeType) || (video ? "video/webm" : "audio/webm");
                stopMedia();
                preview.srcObject = null;
                preview.classList.add("hidden");
                if (!modal.open || gen !== modalGen) return;
                recordedBlob = new Blob(chunks, { type });
                const kb = Math.round(recordedBlob.size / 1024);
                status.textContent = " Recorded " + (kb > 4096 ? (kb / 1024).toFixed(1) + " MB" : kb + " KB") + (video ? ". Watch it back, then Save." : ". Listen back, then Save.");
                recBtn.textContent = video ? "Record Again" : "Re-record";
                const back = video ? videoBack : audioBack;
                back.src = URL.createObjectURL(recordedBlob);
                back.classList.remove("hidden");
              };
              activeRecorder.start(1000);
              recBtn.textContent = "Stop Recording";
              status.textContent = " Recording...";
            } else {
              activeRecorder.stop();
            }
          };
          addField("Record", modeWrap);
          actionFields.appendChild(recBtn);
          actionFields.appendChild(status);
          actionFields.appendChild(preview);
          actionFields.appendChild(audioBack);
          actionFields.appendChild(videoBack);
        } else {
          fileIn = addField("Attachment (optional)", Object.assign(document.createElement("input"), { type: "file" }));
        }
        };
        openModal(kind === "record" ? "Record Memory" : "New Entry", build, async () => {
          if (kind === "record" && !recordedBlob) throw new Error("Record something first (or use New for a text entry).");
          const media = [];
          let type = "text";
          let provenance;
          if (kind === "record" && recordedBlob) {
            // Browsers record in different containers: Chrome webm, Firefox ogg,
            // Safari mp4. The server checks the bytes against the extension.
            // Decide from the file's own first bytes, not the browser's label.
            const head = new Uint8Array(await recordedBlob.slice(0, 12).arrayBuffer());
            const ascii = (from, to) => String.fromCharCode(...head.slice(from, to));
            let ext = "webm";
            if (ascii(0, 4) === "OggS") ext = "ogg";
            else if (ascii(4, 8) === "ftyp") ext = recordKind === "video" ? "mp4" : "m4a";
            const up = await tusUpload(currentArchive, recordedBlob, "recording." + ext);
            media.push({ upload_id: up, role: "primary" });
            type = recordKind === "video" ? "video" : "audio";
            provenance = "recorded";
          } else if (fileIn && fileIn.files && fileIn.files[0]) {
            const file = fileIn.files[0];
            const up = await tusUpload(currentArchive, file, file.name);
            media.push({ upload_id: up, role: "primary" });
            type = fileEntryType(file);
          }
          const written = bodyEditor.value();
          const created = await api("POST", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries", {
            type,
            provenance,
            visibility: visIn.value,
            hidden_from_agents: agentIn.checked,
            title: titleIn.value,
            body: written.body || null,
            body_format: written.body ? written.body_format : null,
            times: entryTimes(fuzzyDate && dateIn.value === fuzzyShown ? fuzzyAbout(fuzzyDate) : { date_sort: dateIn.value }),
            entity_ids: Array.isArray(args.prefill && args.prefill.people) ? args.prefill.people.filter((x) => typeof x === "string") : [],
            media,
          });
          modal.close();
          notifyChanged();
          resolve({ done: true, entryId: created.id });
        });
        return;
      }
      if (kind === "edit") {
        let titleIn, bodyEditor, agentIn;
        api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId)).then((detail) => {
          const ent = detail.entry || detail;
          openModal("Edit Entry", () => {
            titleIn = addField("Title", Object.assign(document.createElement("input"), { value: ent.title || "" }));
            // A stored rich body is parsed in an inert document and only its
            // allowed elements are copied in (SCHEMA §11.8).
            bodyEditor = window.TimeStampEditor.create({ label: "Text", body: ent.body || "", format: ent.body_format });
            addField("Text", bodyEditor.element);
            agentIn = addAgentHiddenField(ent.hidden_from_agents === true);
          }, async () => {
            const written = bodyEditor.value();
            await api("PATCH", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId), {
              expected_revision: ent.revision.version,
              hidden_from_agents: agentIn.checked,
              title: titleIn.value,
              body: written.body,
              body_format: written.body ? written.body_format : null,
            });
            modal.close();
            notifyChanged();
            resolve({ done: true, entryId: args.entryId });
          });
        }).catch(() => resolve({ done: false }));
        return;
      }
      if (kind === "share") {
        let visIn;
        api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId)).then((detail) => {
          const ent = detail.entry || detail;
          openModal("Share Entry", () => {
            visIn = addField("Target Visibility", document.createElement("select"));
            for (const v of ["family", "public"]) visIn.appendChild(Object.assign(document.createElement("option"), { value: v, textContent: v }));
          }, async () => {
            const shared = await api("POST", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId) + "/share", {
              expected_revision: ent.revision.version,
              visibility: visIn.value,
            });
            modal.close();
            notifyChanged();
            resolve({ done: true, entryId: shared.id });
          });
        }).catch(() => resolve({ done: false }));
        return;
      }
      if (kind === "delete") {
        openModal("Delete Entry", () => {
          const p = document.createElement("p");
          p.textContent = "Move this entry to trash?";
          actionFields.appendChild(p);
        }, async () => {
          await api("DELETE", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId));
          modal.close();
          notifyChanged();
          resolve({ done: true, entryId: args.entryId });
        });
        return;
      }
      if (kind === "correct_transcript") {
        let corrIn;
        api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId)).then((detail) => {
          const ent = detail.entry || detail;
          const st = detail.state || {};
          const existing = (ent.transcript_corrections && ent.transcript_corrections[args.mediaId]) ||
            (st.media && st.media[args.mediaId] && st.media[args.mediaId].transcript && st.media[args.mediaId].transcript.text) || "";
          openModal("Correct Transcript", () => {
            corrIn = addField("Transcript Text", Object.assign(document.createElement("textarea"), { value: existing }));
          }, async () => {
            await api("PATCH", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId), {
              expected_revision: ent.revision.version,
              transcript_corrections: { [args.mediaId]: corrIn.value },
            });
            modal.close();
            notifyChanged();
            resolve({ done: true, entryId: args.entryId });
          });
        }).catch(() => resolve({ done: false }));
        return;
      }
      resolve({ done: false });
    });
  }

  actionForm.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    actionError.textContent = "";
    if (!modalSubmitFn) return;
    try {
      await modalSubmitFn();
    } catch (err) {
      actionError.textContent = err.message || "Error";
    }
  });

  // ---- Theme API v1 (docs/THEME_API.md, SCHEMA §11.2 and §11.5) ----
  const THEME_OPS = ["capabilities", "session", "timeline", "summary", "entry", "day", "days", "calendar", "people", "media", "seal",
    "prefs.get", "prefs.set", "action", "open_reader", "open_link"];
  const THEME_EVENTS = ["changed", "tokens", "view"];
  // Links a theme may open: only ones the shell itself handed out.
  const linksGiven = new Set();

  function rememberLinks(obj) {
    if (!obj || typeof obj !== "object") return;
    for (const w of obj.world || []) if (w && typeof w.source_url === "string") linksGiven.add(w.source_url);
    for (const src of obj.sources || []) if (src && typeof src.url === "string") linksGiven.add(src.url);
  }

  class ThemeError extends Error {
    constructor(code, message) { super(message); this.code = code; }
  }

  function themeErrorFrom(err) {
    if (err instanceof ThemeError) return { code: err.code, message: err.message };
    const status = err && err.status;
    const message = (err && err.message) || "error";
    if (status === 404) return { code: "not_found", message: "not found" };
    if (status === 403) return { code: "forbidden", message };
    if (status === 400) return { code: "invalid_args", message };
    if (status === 413) return { code: "too_large", message };
    return { code: "unavailable", message };
  }

  function archiveArg(args) {
    const slug = args.archive === undefined ? currentArchive : args.archive;
    if (typeof slug !== "string" || !archives.some((a) => a.slug === slug)) throw new ThemeError("not_found", "not found");
    return "/api/v1/archives/" + encodeURIComponent(slug);
  }

  function needString(args, key) {
    if (typeof args[key] !== "string" || args[key] === "") throw new ThemeError("invalid_args", key + " is required");
    return args[key];
  }

  const DAY = /^\d{4}-\d{2}-\d{2}$/;

  // The filters timeline, days and summary share; paging adds order, limit
  // and cursor (and days adds preview). summary takes no other arguments
  // (the schema's args are closed).
  function filterQuery(args, paging, perDay) {
    const strings = ["scope", "from", "to", "q"].concat(paging ? ["order", "cursor"] : []);
    const lists = ["people", "owners", "types"];
    if (!paging) {
      const known = new Set(["archive", ...strings, ...lists]);
      const extra = Object.keys(args).find((k) => !known.has(k));
      if (extra) throw new ThemeError("invalid_args", "summary doesn't take " + extra);
    }
    const qs = new URLSearchParams();
    for (const k of strings) {
      if (args[k] === undefined) continue;
      if (typeof args[k] !== "string") throw new ThemeError("invalid_args", k + " must be a string");
      qs.set(k, args[k]);
    }
    for (const k of lists) {
      if (args[k] === undefined) continue;
      if (!Array.isArray(args[k]) || args[k].length > 50 || args[k].some((x) => typeof x !== "string" || x === "" || x.includes(","))) {
        throw new ThemeError("invalid_args", k + " must be an array of up to 50 strings");
      }
      if (args[k].length > 0) qs.set(k, args[k].join(","));
    }
    if (paging && args.limit !== undefined) {
      if (!Number.isInteger(args.limit)) throw new ThemeError("invalid_args", "limit must be a whole number");
      qs.set("limit", String(args.limit));
    }
    if (perDay && args.preview !== undefined) {
      if (!Number.isInteger(args.preview)) throw new ThemeError("invalid_args", "preview must be a whole number");
      qs.set("preview", String(args.preview));
    }
    return qs.toString();
  }

  async function runThemeOp(op, args) {
    switch (op) {
      case "capabilities": {
        const caps = await api("GET", archiveArg({}) + "/view/capabilities");
        return Object.assign({}, caps, { api: 1, ops: THEME_OPS.slice(), events: THEME_EVENTS.slice() });
      }
      case "session":
        return {
          username: currentUser.username,
          display_name: currentUser.display_name || currentUser.username,
          archives: archives.map((a) => ({ slug: a.slug, title: a.title, kind: a.kind, role: a.role })),
          current_archive: currentArchive,
          theme: {
            id: currentTheme.id,
            source: currentTheme.source,
            mode: shown ? shown.mode : "light",
            tokens: shown ? shown.tokens : (currentTheme.tokens || {}),
            modes: Object.keys(currentTheme.modes || {}).sort(),
            palette: currentTheme.palette ? { id: currentTheme.palette.id, name: currentTheme.palette.name } : null,
            view: wallShowing() ? "wall" : "theme",
            group_by_day: groupByDay(),
          },
        };
      case "timeline":
        return api("GET", archiveArg(args) + "/view/entries?" + filterQuery(args, true));
      case "days": { // SCHEMA §11.11: timeline's filters, grouped by day
        const days = await api("GET", archiveArg(args) + "/view/days?" + filterQuery(args, true, true));
        for (const d of days.days || []) rememberLinks(d);
        return days;
      }
      case "summary": // SCHEMA §11.6: timeline's filters, without paging or order
        return api("GET", archiveArg(args) + "/view/summary?" + filterQuery(args, false));
      case "entry":
      case "seal": {
        const id = needString(args, op === "seal" ? "entryId" : "id");
        const entry = await api("GET", archiveArg(args) + "/view/entries/" + encodeURIComponent(id));
        if (op === "seal") return entry.seal;
        rememberLinks(entry);
        return entry;
      }
      case "day": {
        const date = needString(args, "date");
        if (!DAY.test(date)) throw new ThemeError("invalid_args", "date must be YYYY-MM-DD");
        const day = await api("GET", archiveArg(args) + "/view/days/" + date);
        rememberLinks(day);
        return day;
      }
      case "calendar": {
        if (!Number.isInteger(args.year)) throw new ThemeError("invalid_args", "year must be a whole number");
        return api("GET", archiveArg(args) + "/view/calendar/" + args.year);
      }
      case "people":
        return api("GET", archiveArg(args) + "/view/people");
      case "media": {
        const id = needString(args, "mediaId");
        const kinds = { proxy: "proxy", thumb: "thumb", original: "original", words: "words.json", vtt: "captions.vtt" };
        if (!kinds[args.kind]) throw new ThemeError("invalid_args", "kind must be proxy, thumb, original, words or vtt");
        let url = "/api/v1/media/" + encodeURIComponent(id) + "/" + kinds[args.kind];
        if (args.kind === "thumb") {
          if (args.size !== undefined && args.size !== 400 && args.size !== 1080) throw new ThemeError("invalid_args", "size must be 400 or 1080");
          url += "?w=" + (args.size || 400);
        }
        const resp = await fetch(url, { credentials: "same-origin" });
        if (!resp.ok) throw Object.assign(new Error("media"), { status: resp.status });
        if (args.kind === "words") return resp.json();
        return resp.blob();
      }
      case "prefs.get": {
        const allPrefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
        const themesMap = (allPrefs && allPrefs.themes) || {};
        return { value: themesMap[prefsKey()] || {} };
      }
      case "prefs.set": {
        if (!("value" in args)) throw new ThemeError("invalid_args", "value is required");
        if (JSON.stringify(args.value).length > 65536) throw new ThemeError("too_large", "theme preferences exceed 64 KiB");
        const allPrefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
        if (!allPrefs.themes || typeof allPrefs.themes !== "object") allPrefs.themes = {};
        allPrefs.themes[prefsKey()] = args.value;
        await api("PUT", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences", allPrefs);
        return { ok: true };
      }
      case "action": {
        const kinds = ["record", "new", "edit", "share", "delete", "correct_transcript"];
        if (!kinds.includes(args.kind)) throw new ThemeError("invalid_args", "unknown action kind");
        if (["edit", "share", "delete", "correct_transcript"].includes(args.kind)) needString(args, "entryId");
        if (args.kind === "correct_transcript") needString(args, "mediaId");
        const pre = args.prefill;
        if (pre && typeof pre === "object" && pre.date && typeof pre.date === "object") checkFuzzyDate(pre.date);
        return runActionModal(args);
      }
      case "open_reader": {
        let href = "/read/" + encodeURIComponent(currentArchive) + "/";
        if (args.entryId) href += encodeURIComponent(args.entryId);
        window.location.assign(href);
        return { ok: true };
      }
      case "open_link": {
        const url = needString(args, "url");
        if (!linksGiven.has(url) || !/^https?:\/\//i.test(url)) throw new ThemeError("forbidden", "only links TimeStamp gave the theme can be opened");
        window.open(url, "_blank", "noopener,noreferrer");
        return { ok: true };
      }
    }
    throw new ThemeError("unknown_op", "unknown op: " + op);
  }

  window.addEventListener("message", async (ev) => {
    if (ev.source !== themeFrame.contentWindow) return;
    const msg = ev.data;
    if (!msg || msg.v !== 1 || typeof msg.op !== "string") return;
    const reply = (ok, val) => {
      themeFrame.contentWindow.postMessage({ v: 1, id: msg.id, ok, [ok ? "result" : "error"]: val }, "*");
    };
    try {
      const args = msg.args && typeof msg.args === "object" ? msg.args : {};
      const result = await runThemeOp(msg.op, args);
      window.__tsThemeCalls = (window.__tsThemeCalls || 0) + 1; // read by `timestamp theme check`
      (window.__tsThemeOps = window.__tsThemeOps || {})[msg.op] = (window.__tsThemeOps[msg.op] || 0) + 1; // read by the shell's browser tests
      reply(true, result);
    } catch (err) {
      const e = themeErrorFrom(err);
      // Errors that mean the theme itself is wrong; `timestamp theme check` reports these.
      if (e.code === "invalid_args" || e.code === "unknown_op" || e.code === "too_large") {
        console.warn("[theme-api] misuse: " + msg.op + " -> " + e.code + ": " + e.message);
      }
      reply(false, e);
    }
  });

  document.getElementById("login-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const errEl = document.getElementById("login-error");
    errEl.textContent = "";
    try {
      await api("POST", "/api/v1/auth/login", {
        identifier: document.getElementById("login-ident").value,
        password: document.getElementById("login-pass").value,
      });
      await refreshSession();
    } catch (err) {
      errEl.textContent = err.message || "Sign-in failed";
    }
  });

  document.getElementById("btn-nostr").addEventListener("click", async () => {
    const errEl = document.getElementById("login-error");
    errEl.textContent = "";
    try {
      if (!window.nostr || typeof window.nostr.signEvent !== "function") {
        throw new Error("No Nostr browser signer found");
      }
      const ch = await api("POST", "/api/v1/auth/nostr/challenge", { purpose: "sign_in" });
      const ev = await window.nostr.signEvent({
        kind: 27235,
        created_at: Math.floor(Date.now() / 1000),
        tags: [["u", window.location.origin + "/api/v1/auth/nostr/verify"], ["method", "POST"], ["challenge", ch.challenge]],
        content: "",
      });
      await api("POST", "/api/v1/auth/nostr/verify", ev);
      await refreshSession();
    } catch (err) {
      errEl.textContent = err.message || "Nostr sign-in failed";
    }
  });

  document.getElementById("btn-logout").addEventListener("click", async () => {
    await api("POST", "/api/v1/auth/logout", {}).catch(() => {});
    await refreshSession();
  });

  archiveSelect.addEventListener("change", () => {
    loadThemeForArchive(archiveSelect.value);
  });

  document.getElementById("btn-shell-settings").addEventListener("click", async () => {
    const mine = await api("GET", "/api/v1/me/themes").catch(() => ({ themes: [], builtins: [] }));
    const list = (mine && mine.themes) || [];
    const builtins = (mine && Array.isArray(mine.builtins) && mine.builtins.length) ? mine.builtins : [{ id: "plain", name: "Plain" }];
    const pals = await api("GET", "/api/v1/me/palettes").catch(() => ({ palettes: [] }));
    const palList = (pals && pals.palettes) || [];
    let sel, idIn, zipIn, palSel, palIn;
    openModal("Themes", () => {
      sel = addField("Active Theme", document.createElement("select"));
      const builtinIDs = new Set();
      for (const b of builtins) {
        builtinIDs.add(b.id);
        sel.appendChild(Object.assign(document.createElement("option"), { value: b.id, textContent: b.name + " (built-in)" }));
      }
      for (const th of list) {
        if (builtinIDs.has(th.id)) continue;
        sel.appendChild(Object.assign(document.createElement("option"), { value: th.id, textContent: th.name + " (" + th.id + ")" }));
      }
      if (currentTheme && currentTheme.id) sel.value = currentTheme.id;
      idIn = addField("Upload Personal Theme ID", Object.assign(document.createElement("input"), { placeholder: "my-theme" }));
      zipIn = addField("Theme Zip", Object.assign(document.createElement("input"), { type: "file", accept: ".zip" }));
      // Palettes (SCHEMA §11.2): colours only, laid over whichever theme is active.
      palSel = addField("Colours", document.createElement("select"));
      palSel.appendChild(Object.assign(document.createElement("option"), { value: "", textContent: "The theme's own colours" }));
      for (const pa of palList) {
        const label = pa.name + (pa.source === "builtin" ? " (built-in)" : "") + (pa.modes.length < 2 ? " (" + pa.modes[0] + " only)" : "");
        palSel.appendChild(Object.assign(document.createElement("option"), { value: pa.id, textContent: label }));
      }
      palSel.value = (currentTheme && currentTheme.palette && currentTheme.palette.id) || "";
      palIn = addField("Upload Palette (.json)", Object.assign(document.createElement("input"), { type: "file", accept: ".json,application/json" }));
    }, async () => {
      if (zipIn.files && zipIn.files[0] && idIn.value.trim()) {
        await api("PUT", "/api/v1/me/themes/" + encodeURIComponent(idIn.value.trim()), zipIn.files[0], { "Content-Type": "application/zip" });
        sel.value = idIn.value.trim();
      }
      if (palIn.files && palIn.files[0]) {
        const pal = JSON.parse(await palIn.files[0].text());
        await api("PUT", "/api/v1/me/palettes/" + encodeURIComponent(String(pal.id || "")), pal);
        palSel.value = pal.id;
      }
      const prefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
      prefs.theme = sel.value;
      prefs.palette = palSel.value;
      await api("PUT", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences", prefs);
      modal.close();
      await loadThemeForArchive(currentArchive);
    });
    actionCancel.onclick = () => modal.close();
  });

  // Agent keys (SCHEMA §11.4, §11.9): mint, show once, list, edit access and revoke mcp keys.
  function el(tag, props, text) {
    const e = Object.assign(document.createElement(tag), props || {});
    if (text !== undefined) e.textContent = text;
    return e;
  }

  function checkboxGroup(label, options) {
    const box = el("div", { className: "check-group" });
    const inputs = [];
    for (const o of options) {
      const cb = el("input", { type: "checkbox", value: o.value, checked: !!o.checked });
      const lb = el("label", { className: "check-row" });
      lb.appendChild(cb);
      lb.appendChild(document.createTextNode(" " + o.text));
      box.appendChild(lb);
      inputs.push(cb);
    }
    addField(label, box);
    return () => inputs.filter((i) => i.checked).map((i) => i.value);
  }

  // The choices a key's access is made of, filled in from `k` when editing.
  function agentKeyAccessFields(k) {
    const has = (list, v) => !!k && (list || []).includes(v);
    const getScopes = checkboxGroup("It may", [
      { value: "read", text: "read what it can see", checked: has(k && k.scopes, "read") },
      { value: "draft", text: "propose drafts for you to approve", checked: has(k && k.scopes, "draft") },
      { value: "capture", text: "file new entries directly (tagged as filed by it)", checked: has(k && k.scopes, "capture") },
    ]);
    const archOpts = archives.map((a) => ({ value: a.id, text: a.title || a.slug,
      checked: k ? has(k.archive_ids, a.id) : a.slug === currentArchive }));
    if (k && has(k.archive_ids, "*")) archOpts.unshift({ value: "*", text: "all my archives, now and later", checked: true });
    const getArchives = checkboxGroup("Archives", archOpts);
    const getVis = checkboxGroup("Visibilities", [
      { value: "private", text: "private", checked: has(k && k.allowed_visibilities, "private") },
      { value: "family", text: "family", checked: k ? has(k.allowed_visibilities, "family") : true },
      { value: "public", text: "public", checked: has(k && k.allowed_visibilities, "public") },
    ]);
    return { getScopes, getArchives, getVis };
  }

  // Edit access (SCHEMA §11.9): same key, same secret; applies on its next request.
  function editAgentKey(k) {
    let nameIn, f;
    openModal("Edit access: " + (k.label || k.id), () => {
      nameIn = addField("Name (shown on what it files)", el("input", { value: k.label || "" }));
      f = agentKeyAccessFields(k);
    }, async () => {
      const label = nameIn.value.trim();
      const scopes = f.getScopes(), archiveIds = f.getArchives(), vis = f.getVis();
      if (!label || scopes.length === 0 || archiveIds.length === 0 || vis.length === 0) {
        throw new Error("Give the key a name and at least one permission, archive and visibility.");
      }
      await api("PATCH", "/api/v1/auth/tokens/" + encodeURIComponent(k.id), {
        label, scopes, archive_ids: archiveIds, allowed_visibilities: vis,
      });
      modal.close();
      document.getElementById("btn-agent-keys").click();
    });
    actionCancel.onclick = () => modal.close();
  }

  document.getElementById("btn-agent-keys").addEventListener("click", async () => {
    const listed = await api("GET", "/api/v1/auth/tokens").catch(() => ({ tokens: [] }));
    const keys = ((listed && listed.tokens) || []).filter((k) => k.kind === "mcp");
    let nameIn, getScopes, getArchives, getVis;
    openModal("Agent keys", () => {
      const list = el("ul", { className: "key-list" });
      if (keys.length === 0) list.appendChild(el("li", {}, "No agent keys yet."));
      for (const k of keys) {
        const li = el("li", {}, (k.label || k.id) + " · " + (k.scopes || []).join(", ") + " · " + (k.allowed_visibilities || []).join(", ") + " ");
        const ed = el("button", { type: "button" }, "Edit access");
        ed.onclick = () => editAgentKey(k);
        li.appendChild(ed);
        const rv = el("button", { type: "button" }, "Revoke");
        rv.onclick = async () => {
          if (!confirm("Revoke the key \"" + (k.label || k.id) + "\"? The agent loses access immediately.")) return;
          await api("DELETE", "/api/v1/auth/tokens/" + encodeURIComponent(k.id));
          li.remove();
        };
        li.appendChild(rv);
        list.appendChild(li);
      }
      addField("Your agent keys", list);
      nameIn = addField("New key name (shown on what it files)", el("input", { placeholder: "Hermes" }));
      ({ getScopes, getArchives, getVis } = agentKeyAccessFields(null));
    }, async () => {
      const label = nameIn.value.trim();
      const scopes = getScopes();
      if (!label || scopes.length === 0) throw new Error("Give the key a name and at least one permission.");
      const res = await api("POST", "/api/v1/auth/tokens", {
        kind: "mcp", label, scopes, archive_ids: getArchives(), allowed_visibilities: getVis(),
      });
      const origin = window.location.origin;
      openModal("Key for " + label, () => {
        addField("Copy it now: it is shown only once", el("input", { value: res.token, readOnly: true }));
        addField("Agent on another machine (MCP over HTTP)", el("textarea", { readOnly: true, rows: 3,
          value: "URL: " + origin + "/mcp\nHeader: Authorization: Bearer " + res.token }));
        addField("Agent on this machine (stdio)", el("textarea", { readOnly: true, rows: 3,
          value: "TIMESTAMP_TOKEN=" + res.token + " timestamp mcp --server " + origin }));
      }, async () => { modal.close(); });
      actionCancel.onclick = () => modal.close();
    });
    actionCancel.onclick = () => modal.close();
  });

  // ---- The approval list (SCHEMA §12.1) ----
  // Proposals from agents and importers wait here, outside any theme, until
  // the person approves or discards them.
  const approvalsBtn = document.getElementById("btn-approvals");
  function draftsPath(suffix) {
    return "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/drafts" + (suffix || "");
  }
  async function loadProposals() {
    if (!currentArchive) return [];
    const res = await api("GET", draftsPath("?drafted_by=any"));
    return (res && res.drafts) || [];
  }
  async function refreshApprovals() {
    let n = 0;
    try { n = (await loadProposals()).length; } catch (_) { n = 0; }
    approvalsBtn.textContent = "Approvals (" + n + ")";
    approvalsBtn.classList.toggle("hidden", n === 0);
  }
  window.addEventListener("focus", () => { if (currentArchive) refreshApprovals(); });

  function proposer(by) {
    const i = (by || "").indexOf(":");
    if (i < 0) return "Someone";
    const kind = by.slice(0, i), name = by.slice(i + 1);
    return name + (kind === "importer" ? ", an importer" : ", an agent");
  }
  function plainText(s) {
    // An inert document: nothing in an agent's text loads or runs.
    const doc = new DOMParser().parseFromString(String(s || ""), "text/html");
    return ((doc.body && doc.body.textContent) || "").replace(/\s+/g, " ").trim();
  }
  function aboutDay(c) {
    const a = c && c.times && c.times.date_about;
    return a ? (a.display_label || a.date_sort || "") : "";
  }
  // The refs a proposal names, so their titles come from the person's own
  // cards (SCHEMA §12.4); a ref without a card shows as the ref.
  function proposalRefs(d) {
    const c = d.content || {};
    if (d.record_type === "link") return [c.from_ref, c.to_ref].filter((r) => typeof r === "string" && r);
    if (d.target_id && d.record_type === "entity") return ["timestamp:entity:" + d.target_id];
    if (d.target_id && d.record_type === "shared_event") return ["timestamp:event:" + d.target_id];
    return [];
  }
  async function loadCardTitles(proposals) {
    const refs = [...new Set(proposals.flatMap(proposalRefs))].slice(0, 100);
    if (!refs.length) return {};
    try {
      const res = await api("POST", "/api/v1/cards", { refs });
      const out = {};
      for (const c of (res && res.cards) || []) out[c.ref] = plainText(c.title);
      return out;
    } catch (_) { return {}; }
  }
  function describeProposal(d, titles) {
    const c = d.content || {};
    const join = (parts) => parts.filter(Boolean).join(" · ");
    const named = (ref) => (titles && titles[ref]) || String(ref || "");
    if (d.record_type === "link") {
      const rel = plainText(c.relation) || "related";
      return (c.remove ? "Remove link: " : "Link: ") + named(c.from_ref) + " → " + named(c.to_ref) + " (" + rel + ")";
    }
    if ((d.record_type === "entity" || d.record_type === "shared_event") && d.target_id) {
      const ref = proposalRefs(d)[0];
      const fields = Object.keys(c);
      return "Change to " + named(ref) + ": " + (fields.length ? fields.join(", ") : "nothing") +
        (c.name ? " · name “" + c.name + "”" : "") + (c.title ? " · title “" + c.title + "”" : "");
    }
    if (d.record_type === "entry" && !d.target_id) {
      const words = plainText(c.body || c.caption);
      return join(["New entry: " + (c.title || "(untitled)"), aboutDay(c), words.length > 160 ? words.slice(0, 160) + "…" : words]);
    }
    if (d.record_type === "entry") {
      const fields = Object.keys(c).filter((k) => k !== "expected_revision");
      return "Change to an entry: " + (fields.length ? fields.join(", ") : "nothing") + (c.title ? " · title “" + c.title + "”" : "");
    }
    if (d.record_type === "entity") {
      const born = c.birth && (c.birth.display_label || c.birth.date_sort);
      return join(["New " + (c.kind || "person") + ": " + (c.name || "(no name)"), born ? "born " + born : ""]);
    }
    if (d.record_type === "shared_event") {
      return join(["New event: " + (c.title || "(untitled)"), c.date_sort || ""]);
    }
    return "A " + d.record_type + " proposal";
  }

  approvalsBtn.addEventListener("click", async () => {
    const proposals = await loadProposals().catch(() => []);
    const titles = await loadCardTitles(proposals);
    openModal("Approvals", () => {
      const list = el("ul", { className: "approval-list" });
      const emptyNote = () => { if (!list.querySelector(".approval-card")) list.appendChild(el("li", {}, "Nothing waiting.")); };
      for (const d of proposals) {
        const li = el("li", { className: "approval-card" });
        li.appendChild(el("div", { className: "approval-who" }, proposer(d.drafted_by) + " proposed:"));
        li.appendChild(el("div", { className: "approval-what" }, describeProposal(d, titles)));
        li.appendChild(el("div", { className: "approval-why" }, "Reason: " + ((d.note || "").trim() || "No reason given")));
        const err = el("div", { className: "error-msg" });
        const row = el("div", { className: "approval-actions" });
        const act = (label, run) => {
          const b = el("button", { type: "button" }, label);
          b.onclick = async () => {
            err.textContent = "";
            for (const x of row.querySelectorAll("button")) x.disabled = true;
            try {
              await run();
              li.remove();
              emptyNote();
              notifyChanged();
            } catch (e) {
              err.textContent = e.message || String(e);
            } finally {
              for (const x of row.querySelectorAll("button")) x.disabled = false;
              refreshApprovals();
            }
          };
          return b;
        };
        const approve = act("Approve", () => api("POST", draftsPath("/" + encodeURIComponent(d.id) + "/done")));
        approve.className = "primary";
        row.appendChild(approve);
        row.appendChild(act("Discard", () => api("DELETE", draftsPath("/" + encodeURIComponent(d.id)))));
        li.appendChild(row);
        li.appendChild(err);
        list.appendChild(li);
      }
      emptyNote();
      addField("Proposed by your agents and importers", list);
    }, async () => { modal.close(); });
    actionCancel.onclick = () => modal.close();
  });

  // Show/hide toggle on every password field, so long passwords can be checked.
  function addRevealToggles(root) {
    for (const inp of root.querySelectorAll('input[type="password"]:not([data-reveal])')) {
      inp.dataset.reveal = "1";
      const wrap = el("span", { className: "pw-wrap" });
      inp.parentNode.insertBefore(wrap, inp);
      wrap.appendChild(inp);
      const btn = el("button", { type: "button", className: "pw-toggle", title: "Show password" }, "👁");
      btn.setAttribute("aria-label", "Show password");
      btn.setAttribute("aria-pressed", "false");
      btn.onclick = () => {
        const show = inp.type === "password";
        inp.type = show ? "text" : "password";
        btn.setAttribute("aria-pressed", String(show));
        btn.setAttribute("aria-label", show ? "Hide password" : "Show password");
        btn.title = show ? "Hide password" : "Show password";
        btn.textContent = show ? "🙈" : "👁";
        inp.focus();
      };
      wrap.appendChild(btn);
    }
  }
  addRevealToggles(document);
  // Hide it again after sign-in attempts, so it isn't left showing.
  document.getElementById("login-form").addEventListener("submit", () => {
    const pw = document.getElementById("login-pass");
    if (pw.type === "text") pw.nextSibling.click();
  }, true);

  if (modeSelect) {
    modeSelect.addEventListener("change", async () => {
      if (!currentArchive || !currentTheme) return;
      const value = modeSelect.value;
      const path = "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences";
      try {
        const prefs = (await api("GET", path)) || {};
        prefs.mode = value;
        await api("PUT", path, prefs);
        currentTheme.mode_pref = value;
        applyShown(true);
      } catch (_) {
        showModeMenu(shown ? shown.mode : "light");
      }
    });
  }

  // Top bar menu: on desktop it holds secondary controls in a floating popover;
  // on phones (below 600 px) it holds every control behind the same button so
  // the bar stays one row and opens over the theme (finding 15).
  const menuBtn = document.getElementById("btn-menu");
  const topbarDrawer = document.getElementById("topbar-drawer");
  const topbarMenu = document.getElementById("topbar-menu");
  function setMenuOpen(open) {
    topbarDrawer.classList.toggle("open", open);
    topbarMenu.classList.toggle("open", open);
    menuBtn.setAttribute("aria-expanded", String(open));
  }
  menuBtn.addEventListener("click", () => setMenuOpen(!topbarMenu.classList.contains("open")));
  // Choosing something closes it; so do Escape and a tap outside it.
  topbarDrawer.addEventListener("click", (ev) => {
    if (ev.target.closest("button, a")) setMenuOpen(false);
  });
  topbarDrawer.addEventListener("change", () => setMenuOpen(false));
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && topbarMenu.classList.contains("open")) {
      setMenuOpen(false);
      menuBtn.focus();
    }
  });
  document.addEventListener("click", (ev) => {
    if (topbarMenu.classList.contains("open") && !ev.target.closest(".topbar")) setMenuOpen(false);
  });
  window.addEventListener("blur", () => setMenuOpen(false)); // a tap in the theme frame

  refreshSession();
})();
