(function () {
  const loginScreen = document.getElementById("login-screen");
  const userControls = document.getElementById("user-controls");
  const archiveSelect = document.getElementById("archive-select");
  const readerLink = document.getElementById("fallback-reader-link");
  const themeFrame = document.getElementById("theme-frame");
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
      throw new Error(msg);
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
    };
    const root = document.documentElement.style;
    for (const [k, cssVar] of Object.entries(map)) {
      if (typeof tokens[k] === "string" && tokens[k]) root.setProperty(cssVar, tokens[k]);
    }
    if (typeof tokens.radius === "number") root.setProperty("--ts-radius", tokens.radius + "px");
    if (typeof tokens.space === "number") root.setProperty("--ts-space", tokens.space + "px");
  }

  function setReaderHref(slug) {
    readerLink.href = "/read/" + encodeURIComponent(slug || "family") + "/";
  }

  async function loadThemeForArchive(slug) {
    currentArchive = slug;
    setReaderHref(slug);
    currentTheme = await api("GET", "/api/v1/archives/" + encodeURIComponent(slug) + "/theme");
    applyTokens(currentTheme.tokens);
    themeFrame.classList.remove("hidden");
    themeFrame.src = currentTheme.url;
  }

  async function refreshSession() {
    try {
      const me = await api("GET", "/api/v1/me/profile");
      currentUser = me.user || me;
      const archRes = await api("GET", "/api/v1/archives");
      archives = archRes.archives || [];
      loginScreen.classList.add("hidden");
      userControls.classList.remove("hidden");
      document.getElementById("user-name").textContent = currentUser.display_name || currentUser.username || "";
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
      userControls.classList.add("hidden");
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
        "Upload-Metadata": "filename " + btoa(filename || "recording.webm"),
      },
    });
    if (!createResp.ok) throw new Error("upload create failed");
    const loc = createResp.headers.get("Location");
    const patchResp = await fetch(loc, {
      method: "PATCH",
      credentials: "same-origin",
      headers: {
        "Tus-Resumable": "1.0.0",
        "Upload-Offset": "0",
        "Content-Type": "application/offset+octet-stream",
      },
      body: blob,
    });
    if (!patchResp.ok) throw new Error("upload patch failed");
    return loc.split("/").pop();
  }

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

  function openModal(title, buildFn, submitFn) {
    actionTitle.textContent = title;
    actionError.textContent = "";
    actionFields.innerHTML = "";
    recordedBlob = null;
    if (activeRecorder && activeRecorder.state !== "inactive") {
      try { activeRecorder.stop(); } catch (_) {}
    }
    buildFn();
    modalSubmitFn = submitFn;
    modal.showModal();
  }

  function runActionModal(args) {
    const kind = args && args.kind;
    return new Promise((resolve) => {
      actionCancel.onclick = () => { modal.close(); resolve({ done: false }); };
      if (kind === "new" || kind === "record") {
        // Fields are built inside openModal's build step: openModal clears the
        // form first, so anything added before it would be wiped.
        let titleIn, bodyIn, visIn, dateIn;
        let fileIn = null;
        const build = () => {
        titleIn = addField("Title", Object.assign(document.createElement("input"), { required: true }));
        bodyIn = addField("Notes", document.createElement("textarea"));
        visIn = addField("Visibility", document.createElement("select"));
        for (const v of ["private", "family", "public"]) {
          visIn.appendChild(Object.assign(document.createElement("option"), { value: v, textContent: v }));
        }
        dateIn = addField("Date (YYYY-MM-DD)", Object.assign(document.createElement("input"), {
          value: new Date(Date.now() - new Date().getTimezoneOffset() * 60000).toISOString().slice(0, 10), // local date, not UTC
        }));
        if (kind === "record") {
          const recBtn = document.createElement("button");
          recBtn.type = "button";
          recBtn.textContent = "Start Microphone Recording";
          const status = document.createElement("span");
          status.textContent = " Idle";
          let chunks = [];
          const playback = Object.assign(document.createElement("audio"), { controls: true, className: "hidden" });
          recBtn.onclick = async () => {
            if (!activeRecorder || activeRecorder.state === "inactive") {
              let stream;
              try {
                stream = await navigator.mediaDevices.getUserMedia({ audio: true });
              } catch (err) {
                status.textContent = " Microphone unavailable: " + (err.message || err.name || "permission denied");
                return;
              }
              activeRecorder = new MediaRecorder(stream);
              chunks = [];
              activeRecorder.ondataavailable = (ev) => { if (ev.data.size > 0) chunks.push(ev.data); };
              activeRecorder.onstop = () => {
                const type = (activeRecorder && activeRecorder.mimeType) || "audio/webm";
                recordedBlob = new Blob(chunks, { type });
                status.textContent = " Recorded " + Math.round(recordedBlob.size / 1024) + " KB. Listen back, then Save.";
                recBtn.textContent = "Re-record";
                playback.src = URL.createObjectURL(recordedBlob);
                playback.classList.remove("hidden");
                stream.getTracks().forEach((t) => t.stop());
              };
              activeRecorder.start();
              recBtn.textContent = "Stop Recording";
              status.textContent = " Recording...";
            } else {
              activeRecorder.stop();
            }
          };
          addField("Voice Recording", recBtn);
          actionFields.appendChild(status);
          actionFields.appendChild(playback);
        } else {
          fileIn = addField("Attachment (optional)", Object.assign(document.createElement("input"), { type: "file" }));
        }
        };
        openModal(kind === "record" ? "Record Memory" : "New Entry", build, async () => {
          if (kind === "record" && !recordedBlob) throw new Error("Record something first (or use New for a text entry).");
          const media = [];
          if (recordedBlob) {
            // Browsers record in different containers: Chrome webm, Firefox ogg,
            // Safari mp4. The server checks the bytes against the extension.
            // Decide from the file's own first bytes, not the browser's label.
            const head = new Uint8Array(await recordedBlob.slice(0, 12).arrayBuffer());
            const ascii = (from, to) => String.fromCharCode(...head.slice(from, to));
            let ext = "webm";
            if (ascii(0, 4) === "OggS") ext = "ogg";
            else if (ascii(4, 8) === "ftyp") ext = "m4a";
            const up = await tusUpload(currentArchive, recordedBlob, "recording." + ext);
            media.push({ upload_id: up, role: "primary" });
          } else if (fileIn && fileIn.files && fileIn.files[0]) {
            const up = await tusUpload(currentArchive, fileIn.files[0], fileIn.files[0].name);
            media.push({ upload_id: up, role: "primary" });
          }
          const created = await api("POST", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries", {
            type: media.length > 0 ? "audio" : "text",
            visibility: visIn.value,
            title: titleIn.value,
            body: bodyIn.value || null,
            times: { date_about: { date_sort: dateIn.value } },
            media,
          });
          modal.close();
          if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed" }, "*");
          resolve({ done: true, entryId: created.id });
        });
        return;
      }
      if (kind === "edit") {
        let titleIn, bodyIn;
        api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId)).then((detail) => {
          const ent = detail.entry || detail;
          openModal("Edit Entry", () => {
            titleIn = addField("Title", Object.assign(document.createElement("input"), { value: ent.title || "" }));
            bodyIn = addField("Body", Object.assign(document.createElement("textarea"), { value: ent.body || "" }));
          }, async () => {
            await api("PATCH", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId), {
              expected_revision: ent.revision.version,
              title: titleIn.value,
              body: bodyIn.value,
            });
            modal.close();
            if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed" }, "*");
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
            if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed" }, "*");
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
          if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed" }, "*");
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
            if (themeFrame.contentWindow) themeFrame.contentWindow.postMessage({ v: 1, event: "changed" }, "*");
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

  window.addEventListener("message", async (ev) => {
    if (ev.source !== themeFrame.contentWindow) return;
    const msg = ev.data;
    if (!msg || msg.v !== 1 || !msg.op) return;
    const reply = (ok, val) => {
      themeFrame.contentWindow.postMessage({ v: 1, id: msg.id, ok, [ok ? "result" : "error"]: val }, "*");
    };
    try {
      const args = msg.args || {};
      switch (msg.op) {
        case "session": {
          const entRes = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entities");
          reply(true, {
            display_name: currentUser.display_name || currentUser.username,
            archives,
            current_archive: currentArchive,
            entities: entRes.entities || [],
            theme: currentTheme,
          });
          break;
        }
        case "timeline": {
          const arch = args.archive || currentArchive;
          const qs = new URLSearchParams();
          if (args.scope) qs.set("scope", args.scope);
          if (args.from) qs.set("from", args.from);
          if (args.to) qs.set("to", args.to);
          if (args.cursor) qs.set("cursor", args.cursor);
          if (args.limit) qs.set("limit", String(args.limit));
          const data = await api("GET", "/api/v1/archives/" + encodeURIComponent(arch) + "/entries?" + qs.toString());
          reply(true, data);
          break;
        }
        case "entry": {
          const data = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.id));
          reply(true, data);
          break;
        }
        case "day": {
          const worldData = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/world/" + encodeURIComponent(args.date));
          const entriesData = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries?from=" + encodeURIComponent(args.date) + "&to=" + encodeURIComponent(args.date));
          reply(true, { items: worldData.items || [], entries: entriesData.entries || [] });
          break;
        }
        case "media": {
          const kindMap = { proxy: "proxy", thumb: "thumb", original: "original", words: "words.json", vtt: "captions.vtt" };
          const pathEnd = kindMap[args.kind] || "original";
          const resp = await fetch("/api/v1/media/" + encodeURIComponent(args.mediaId) + "/" + pathEnd, { credentials: "same-origin" });
          if (!resp.ok) throw new Error("media not found");
          const blob = await resp.blob();
          reply(true, blob);
          break;
        }
        case "seal": {
          const detail = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/entries/" + encodeURIComponent(args.entryId));
          const ots = (detail.state && detail.state.ots) || { status: "none" };
          reply(true, { status: ots.status || "none", btc_block: ots.btc_block || null, verified_utc: ots.verified_utc || null });
          break;
        }
        case "prefs.get": {
          const allPrefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
          const themesMap = (allPrefs && allPrefs.themes) || {};
          reply(true, { value: themesMap[currentTheme.id] || {} });
          break;
        }
        case "prefs.set": {
          const valStr = JSON.stringify(args.value === undefined ? {} : args.value);
          if (valStr.length > 65536) throw new Error("theme preferences exceed 64 KiB");
          const allPrefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
          if (!allPrefs.themes || typeof allPrefs.themes !== "object") allPrefs.themes = {};
          allPrefs.themes[currentTheme.id] = args.value === undefined ? {} : args.value;
          await api("PUT", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences", allPrefs);
          reply(true, { ok: true });
          break;
        }
        case "action": {
          const out = await runActionModal(args);
          reply(true, out);
          break;
        }
        case "open_reader": {
          let href = "/read/" + encodeURIComponent(currentArchive) + "/";
          if (args.entryId) href += encodeURIComponent(args.entryId);
          window.location.assign(href);
          reply(true, { ok: true });
          break;
        }
        default:
          reply(false, "unknown op: " + msg.op);
      }
    } catch (err) {
      reply(false, err.message || "error");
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
    const mine = await api("GET", "/api/v1/me/themes").catch(() => ({ themes: [] }));
    const list = (mine && mine.themes) || [];
    let sel, idIn, zipIn;
    openModal("Themes", () => {
      sel = addField("Active Theme", document.createElement("select"));
      sel.appendChild(Object.assign(document.createElement("option"), { value: "plain", textContent: "Plain (built-in)" }));
      for (const th of list) {
        sel.appendChild(Object.assign(document.createElement("option"), { value: th.id, textContent: th.name + " (" + th.id + ")" }));
      }
      if (currentTheme && currentTheme.id) sel.value = currentTheme.id;
      idIn = addField("Upload Personal Theme ID", Object.assign(document.createElement("input"), { placeholder: "my-theme" }));
      zipIn = addField("Theme Zip", Object.assign(document.createElement("input"), { type: "file", accept: ".zip" }));
    }, async () => {
      if (zipIn.files && zipIn.files[0] && idIn.value.trim()) {
        await api("PUT", "/api/v1/me/themes/" + encodeURIComponent(idIn.value.trim()), zipIn.files[0], { "Content-Type": "application/zip" });
        sel.value = idIn.value.trim();
      }
      const prefs = await api("GET", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences");
      prefs.theme = sel.value;
      await api("PUT", "/api/v1/archives/" + encodeURIComponent(currentArchive) + "/preferences", prefs);
      modal.close();
      await loadThemeForArchive(currentArchive);
    });
    actionCancel.onclick = () => modal.close();
  });

  // Agent keys (SCHEMA §11.4): mint, show once, list and revoke mcp keys.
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

  document.getElementById("btn-agent-keys").addEventListener("click", async () => {
    const listed = await api("GET", "/api/v1/auth/tokens").catch(() => ({ tokens: [] }));
    const keys = ((listed && listed.tokens) || []).filter((k) => k.kind === "mcp");
    let nameIn, getScopes, getArchives, getVis;
    openModal("Agent keys", () => {
      const list = el("ul", { className: "key-list" });
      if (keys.length === 0) list.appendChild(el("li", {}, "No agent keys yet."));
      for (const k of keys) {
        const li = el("li", {}, (k.label || k.id) + " · " + (k.scopes || []).join(", ") + " · " + (k.allowed_visibilities || []).join(", ") + " ");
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
      getScopes = checkboxGroup("It may", [
        { value: "read", text: "read what it can see" },
        { value: "draft", text: "propose drafts for you to approve" },
        { value: "capture", text: "file new entries directly (tagged as filed by it)" },
      ]);
      getArchives = checkboxGroup("Archives", archives.map((a) => ({ value: a.id, text: a.title || a.slug, checked: a.slug === currentArchive })));
      getVis = checkboxGroup("Visibilities", [
        { value: "private", text: "private" },
        { value: "family", text: "family", checked: true },
        { value: "public", text: "public" },
      ]);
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

  refreshSession();
})();
