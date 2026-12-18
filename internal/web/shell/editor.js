// The writing editor (SCHEMA.md §11.8). It edits in a contenteditable area
// and, on Save, walks the content and writes TimeStamp rich text v1 itself:
// the browser's own HTML is never sent. Stored bodies are loaded by parsing
// them in an inert document and copying only allowed elements, so nothing in
// a stored body can run in the shell.
(function () {
  "use strict";

  const SIZES = ["small", "large", "x-large"];
  const INLINE_TAGS = { STRONG: "strong", B: "strong", EM: "em", I: "em", U: "u", INS: "u", S: "s", STRIKE: "s", DEL: "s" };
  const BLOCK_TAGS = new Set(["P", "DIV", "H1", "H2", "H3", "H4", "H5", "H6", "UL", "OL", "LI", "BLOCKQUOTE", "HR",
    "PRE", "SECTION", "ARTICLE", "HEADER", "FOOTER", "MAIN", "ASIDE", "NAV", "TABLE", "TBODY", "THEAD", "TR", "TD", "TH",
    "FIGURE", "FIGCAPTION", "ADDRESS", "DL", "DT", "DD"]);
  const SKIP_TAGS = new Set(["SCRIPT", "STYLE", "TEMPLATE", "NOSCRIPT", "IFRAME", "OBJECT", "EMBED", "SVG", "MATH",
    "TEXTAREA", "SELECT", "BUTTON", "INPUT", "IMG", "VIDEO", "AUDIO", "CANVAS", "HEAD", "TITLE", "META", "LINK"]);
  const MAX_DEPTH = 32;
  // Scratch containers live in an inert document, so moving pasted or stored
  // nodes around never loads an image or runs a handler.
  const inert = document.implementation.createHTMLDocument("");
  const scratch = () => inert.createElement("div");

  function esc(s) {
    return s.replace(/\u0000/g, "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  }

  // A link target, or null: http(s) or mailto only, normalised by the URL
  // parser (which percent-encodes spaces, quotes and angle brackets).
  function safeHref(raw) {
    if (typeof raw !== "string" || raw.trim() === "") return null;
    let u;
    try { u = new URL(raw.trim()); } catch (_) { return null; }
    if (u.protocol !== "https:" && u.protocol !== "http:" && u.protocol !== "mailto:") return null;
    const href = u.href;
    if (/[\u0000- \u007f-\u009f<>"]/.test(href)) return null;
    const scheme = u.protocol === "mailto:" ? "mailto:" : u.protocol + "//";
    if (!href.startsWith(scheme) || href.length <= scheme.length) return null;
    return href;
  }

  function fontSizeName(el) {
    if (el.tagName === "SPAN" && SIZES.includes(el.getAttribute("data-size"))) return el.getAttribute("data-size");
    if (el.tagName === "FONT" && el.hasAttribute("size")) {
      const n = parseInt(el.getAttribute("size"), 10);
      if (n <= 2) return "small";
      if (n === 4) return "large";
      if (n >= 5) return "x-large";
    }
    return null;
  }

  // Inline content of a node's children. depth counts elements already open.
  function inline(node, depth, inLink) {
    let out = "";
    for (const c of node.childNodes) {
      if (c.nodeType === 3) { out += esc(c.nodeValue); continue; }
      if (c.nodeType !== 1 || SKIP_TAGS.has(c.tagName)) continue;
      const tag = c.tagName;
      if (tag === "BR") { out += "<br>"; continue; }
      if (tag === "HR") { out += "<br>"; continue; }
      if (BLOCK_TAGS.has(tag)) {
        // A block inside inline content (pasted, or a list item's stray
        // paragraph): keep its text on a line of its own.
        const inner = inline(c, depth, inLink);
        if (inner !== "") out += (out !== "" && !out.endsWith("<br>") ? "<br>" : "") + inner;
        continue;
      }
      let open = null, close = null;
      if (INLINE_TAGS[tag]) {
        open = "<" + INLINE_TAGS[tag] + ">"; close = "</" + INLINE_TAGS[tag] + ">";
      } else if (fontSizeName(c)) {
        open = '<span data-size="' + fontSizeName(c) + '">'; close = "</span>";
      } else if (tag === "A" && !inLink) {
        const href = safeHref(c.getAttribute("href"));
        if (href) { open = '<a href="' + href.replace(/&/g, "&amp;") + '">'; close = "</a>"; }
      }
      if (open && depth < MAX_DEPTH) {
        const inner = inline(c, depth + 1, inLink || tag === "A");
        if (inner !== "") out += open + inner + close;
      } else {
        out += inline(c, depth, inLink || tag === "A");
      }
    }
    return out;
  }

  function list(el, depth) {
    const tag = el.tagName === "OL" ? "ol" : "ul";
    let items = "";
    let loose = null; // non-<li> content becomes an item of its own
    const flushLoose = () => {
      if (loose) { items += "<li>" + inline(loose, depth + 2, false) + "</li>"; loose = null; }
    };
    for (const c of el.childNodes) {
      if (c.nodeType === 1 && c.tagName === "LI") {
        flushLoose();
        items += item(c, depth + 1);
      } else if (c.nodeType === 1 && (c.tagName === "UL" || c.tagName === "OL")) {
        flushLoose();
        // A list directly inside a list: its items join this one.
        const sub = list(c, depth);
        items += sub.slice(4, -5);
      } else if (c.nodeType === 3 && c.nodeValue.trim() === "") {
        continue;
      } else {
        if (!loose) loose = scratch();
        loose.appendChild(c.cloneNode(true));
      }
    }
    flushLoose();
    return "<" + tag + ">" + items + "</" + tag + ">";
  }

  function item(li, depth) {
    // Inline content first; every nested list merges into one sub-list,
    // which the grammar allows only at the end of the item.
    const inl = scratch();
    let subType = null, subItems = "";
    for (const c of li.childNodes) {
      if (c.nodeType === 1 && (c.tagName === "UL" || c.tagName === "OL") && depth + 2 < MAX_DEPTH) {
        const sub = list(c, depth + 1);
        subType = subType || sub.slice(1, 3);
        subItems += sub.slice(4, -5);
      } else {
        inl.appendChild(c.cloneNode(true));
      }
    }
    let out = "<li>" + inline(inl, depth + 1, false);
    if (subType) out += "<" + subType + ">" + subItems + "</" + subType + ">";
    return out + "</li>";
  }

  // blocks serialises a container's children as blocks. top allows
  // headings, quotes and lines; inside a quote only paragraphs and lists.
  function blocks(node, top, depth) {
    let out = "";
    let run = null; // consecutive inline nodes, wrapped into one <p>
    const flush = () => {
      if (run) {
        const inner = inline(run, depth + 1, false);
        if (inner !== "") out += "<p>" + inner + "</p>";
        run = null;
      }
    };
    for (const c of node.childNodes) {
      if (c.nodeType === 1 && SKIP_TAGS.has(c.tagName)) continue;
      if (c.nodeType === 1 && BLOCK_TAGS.has(c.tagName) && c.tagName !== "LI") {
        flush();
        const tag = c.tagName;
        if (tag === "UL" || tag === "OL") out += list(c, depth);
        else if (tag === "HR") out += top ? "<hr>" : "";
        else if (tag === "BLOCKQUOTE" && top) out += "<blockquote>" + blocks(c, false, depth + 1) + "</blockquote>";
        else if (top && (tag === "H1" || tag === "H2")) out += "<h2>" + inline(c, depth + 1, false) + "</h2>";
        else if (top && /^H[3-6]$/.test(tag)) out += "<h3>" + inline(c, depth + 1, false) + "</h3>";
        else if (tag === "P" || tag === "DIV" || /^H[1-6]$/.test(tag) || tag === "BLOCKQUOTE") {
          // A container that itself holds blocks (a pasted <div><p>…</p></div>)
          // is flattened; otherwise it is one paragraph.
          const holdsBlocks = Array.from(c.children).some((k) => BLOCK_TAGS.has(k.tagName));
          if (holdsBlocks) out += blocks(c, top, depth);
          else out += "<p>" + inline(c, depth + 1, false) + "</p>";
        } else {
          out += blocks(c, top, depth);
        }
        continue;
      }
      if (c.nodeType === 1 && c.tagName === "LI") {
        flush();
        out += "<ul>" + item(c, depth + 1) + "</ul>";
        continue;
      }
      if (c.nodeType === 3 && run === null && c.nodeValue.trim() === "") continue;
      if (!run) run = scratch();
      run.appendChild(c.cloneNode(true));
    }
    flush();
    return out;
  }

  // serialize returns {body, body_format}: plain text when the content is
  // only unformatted paragraphs, else rich text v1.
  function serialize(root) {
    const html = blocks(root, true, 0);
    const paras = html === "" ? [] : html.match(/<p>((?:(?!<\/?p>)[^<]|<br>)*)<\/p>/g);
    if (paras !== null && paras.join("") === html) {
      // One paragraph is one line; a browser's trailing <br> (and an empty
      // line's lone <br>) is not an extra line break.
      const text = paras.map((p) => p.slice(3, -4).replace(/<br>$/, "").replace(/<br>/g, "\n")
        .replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&")).join("\n");
      return { body: text.replace(/\n+$/, ""), body_format: null };
    }
    return { body: html, body_format: "html" };
  }

  // Copy allowed elements from a parsed (inert) tree into the live editor.
  function importNodes(src, dst) {
    for (const c of src.childNodes) {
      if (c.nodeType === 3) { dst.appendChild(document.createTextNode(c.nodeValue)); continue; }
      if (c.nodeType !== 1 || SKIP_TAGS.has(c.tagName)) continue;
      const tag = c.tagName.toLowerCase();
      let el = null;
      if (["p", "h2", "h3", "ul", "ol", "li", "blockquote", "hr", "br", "strong", "em", "u", "s"].includes(tag)) {
        el = document.createElement(tag);
      } else if (tag === "span" && SIZES.includes(c.getAttribute("data-size"))) {
        el = document.createElement("span");
        el.setAttribute("data-size", c.getAttribute("data-size"));
      } else if (tag === "a" && safeHref(c.getAttribute("href"))) {
        el = document.createElement("a");
        el.setAttribute("href", safeHref(c.getAttribute("href")));
      }
      if (el) {
        importNodes(c, el);
        dst.appendChild(el);
      } else {
        importNodes(c, dst);
      }
    }
  }

  function load(root, body, format) {
    root.textContent = "";
    if (format === "html" && typeof body === "string") {
      const doc = new DOMParser().parseFromString("<!doctype html><body>" + body, "text/html");
      importNodes(doc.body, root);
    } else {
      for (const line of String(body || "").split("\n")) {
        const p = document.createElement("p");
        if (line === "") p.appendChild(document.createElement("br"));
        else p.textContent = line;
        root.appendChild(p);
      }
    }
    if (!root.firstChild) {
      const p = document.createElement("p");
      p.appendChild(document.createElement("br"));
      root.appendChild(p);
    }
  }

  // Turn the <font size> the browser's fontSize command makes into the
  // stored form right away, so what you see is what is saved.
  function normaliseFonts(root) {
    for (const f of Array.from(root.querySelectorAll("font"))) {
      const size = fontSizeName(f);
      const parent = f.parentNode;
      if (size) {
        const span = document.createElement("span");
        span.setAttribute("data-size", size);
        while (f.firstChild) span.appendChild(f.firstChild);
        parent.replaceChild(span, f);
      } else {
        while (f.firstChild) parent.insertBefore(f.firstChild, f);
        parent.removeChild(f);
      }
    }
  }

  function create(opts) {
    const wrap = document.createElement("div");
    wrap.className = "rich-editor";
    const bar = document.createElement("div");
    bar.className = "rich-toolbar";
    bar.setAttribute("role", "toolbar");
    bar.setAttribute("aria-label", "Formatting");
    const area = document.createElement("div");
    area.className = "rich-area";
    area.contentEditable = "true";
    area.setAttribute("role", "textbox");
    area.setAttribute("aria-multiline", "true");
    area.setAttribute("aria-label", (opts && opts.label) || "Text");
    load(area, opts && opts.body, opts && opts.format);

    const cmd = (name, value) => {
      area.focus();
      try { document.execCommand("styleWithCSS", false, false); } catch (_) {}
      document.execCommand(name, false, value);
      normaliseFonts(area);
    };
    const select = (label, options, onPick) => {
      const s = document.createElement("select");
      s.setAttribute("aria-label", label);
      for (const [value, text] of options) s.appendChild(Object.assign(document.createElement("option"), { value, textContent: text }));
      s.addEventListener("mousedown", () => { saved = saveRange(); });
      s.onchange = () => { restoreRange(saved); onPick(s.value); s.selectedIndex = 0; };
      bar.appendChild(s);
      return s;
    };
    const button = (text, label, onClick) => {
      const b = document.createElement("button");
      b.type = "button";
      b.innerHTML = text; // fixed toolbar glyphs, never user content
      b.title = label;
      b.setAttribute("aria-label", label);
      b.addEventListener("mousedown", (ev) => ev.preventDefault()); // keep the selection
      b.onclick = onClick;
      bar.appendChild(b);
      return b;
    };
    let saved = null;
    const saveRange = () => {
      const sel = window.getSelection();
      return sel && sel.rangeCount && area.contains(sel.anchorNode) ? sel.getRangeAt(0).cloneRange() : null;
    };
    const restoreRange = (r) => {
      area.focus();
      if (!r) return;
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(r);
    };

    select("Paragraph style", [["", "Style"], ["p", "Paragraph"], ["h2", "Heading"], ["h3", "Subheading"], ["blockquote", "Quote"]],
      (v) => { if (v) cmd("formatBlock", "<" + v + ">"); });
    select("Text size", [["", "Size"], ["2", "Small"], ["3", "Normal"], ["4", "Large"], ["5", "Extra large"]],
      (v) => { if (v) cmd("fontSize", v); });
    button("<b>B</b>", "Bold (Ctrl+B)", () => cmd("bold"));
    button("<i>I</i>", "Italic (Ctrl+I)", () => cmd("italic"));
    button("<u>U</u>", "Underline (Ctrl+U)", () => cmd("underline"));
    button("<s>S</s>", "Strikethrough", () => cmd("strikeThrough"));
    button("&bull; List", "Bulleted list", () => cmd("insertUnorderedList"));
    button("1. List", "Numbered list", () => cmd("insertOrderedList"));
    button("Link", "Link", () => {
      const r = saveRange();
      const url = window.prompt("Link address (https://, http:// or mailto:)", "https://");
      if (url === null) return;
      const href = safeHref(url);
      if (!href) { window.alert("Links must start with https://, http:// or mailto:"); return; }
      restoreRange(r);
      cmd("createLink", href);
    });
    button("&mdash;", "Line", () => cmd("insertHorizontalRule"));
    button("Clear", "Clear formatting", () => { cmd("removeFormat"); cmd("unlink"); cmd("formatBlock", "<p>"); });

    area.addEventListener("focus", () => {
      try { document.execCommand("defaultParagraphSeparator", false, "p"); } catch (_) {}
    });
    area.addEventListener("keydown", (ev) => {
      if ((ev.ctrlKey || ev.metaKey) && !ev.altKey && ev.key.toLowerCase() === "k") {
        ev.preventDefault();
        bar.querySelector('[aria-label="Link"]').click();
      }
    });
    // Paste as plain text: formatting from other apps is not this editor's.
    area.addEventListener("paste", (ev) => {
      const text = ev.clipboardData && ev.clipboardData.getData("text/plain");
      if (typeof text !== "string") return;
      ev.preventDefault();
      document.execCommand("insertText", false, text);
    });

    wrap.appendChild(bar);
    wrap.appendChild(area);
    return { element: wrap, area, value: () => serialize(area) };
  }

  window.TimeStampEditor = { create, serialize, load, safeHref };
})();
