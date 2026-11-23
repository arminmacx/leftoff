// leftoff dashboard. Plain ES modules, no build step. Every piece of text
// that comes from the API is inserted as text, never as HTML.

const $ = (sel) => document.querySelector(sel);
const main = $("#main");

// Limits and timings (the server caps page size at 100).
const SEARCH_LIMIT = 50;        // results shown for a search
const PAGE_SIZE = 100;          // notes per page on a project page
const LATEST_NOTES = 8;         // latest notes on the home page
const RECENT_PROJECTS = 6;      // project cards on the home page
const SEARCH_DEBOUNCE_MS = 120; // wait after typing before searching
const TOAST_MS = 2600;
const TOAST_ERROR_MS = 6000;

// ---------- tiny DOM builder ----------
function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k === "style") el.style.cssText = v; // via CSSOM: allowed by the strict CSP, unlike style attributes
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "text") el.textContent = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat()) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

// rich turns `code` spans into <code> elements; everything stays text.
function rich(str, tag = "span", cls = "") {
  const parts = String(str).split("`");
  const kids = parts.map((p, i) => (i % 2 === 1 && i < parts.length - 1 ? h("code", {}, p) : p.replace(/`/g, "")));
  return h(tag, { class: ("rich " + cls).trim() }, kids);
}

// ---------- icons (24×24, stroke) ----------
const ICONS = {
  search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
  x: '<path d="M6 6l12 12M18 6 6 18"/>',
  folder: '<path d="M4 7a2 2 0 0 1 2-2h3l2 2h7a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2z"/>',
  back: '<path d="M15 6l-6 6 6 6"/>',
  copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 0 1 2-2h8"/>',
  check: '<path d="m5 12 5 5 9-10"/>',
  trash: '<path d="M4 7h16"/><path d="M9 7V5h6v2"/><path d="M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12"/>',
  edit: '<path d="M4 20h4L19 9l-4-4L4 16z"/><path d="m13 7 4 4"/>',
  file: '<path d="M7 3h7l5 5v13H7z"/><path d="M14 3v5h5"/>',
  shield: '<path d="M12 3 5 6v6c0 4.5 3 7.5 7 9 4-1.5 7-4.5 7-9V6z"/><path d="m9 12 2 2 4-4"/>',
  plug: '<path d="M9 3v5M15 3v5"/><path d="M6 8h12v3a6 6 0 0 1-12 0z"/><path d="M12 17v4"/>',
  alert: '<path d="M12 4 2.5 20h19z"/><path d="M12 10v4M12 17.5v.01"/>',
  database: '<ellipse cx="12" cy="6" rx="7" ry="3"/><path d="M5 6v12c0 1.7 3.1 3 7 3s7-1.3 7-3V6"/><path d="M5 12c0 1.7 3.1 3 7 3s7-1.3 7-3"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>',
  moon: '<path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5z"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  lock: '<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>',
  terminal: '<path d="m5 8 4 4-4 4"/><path d="M12 17h7"/>',
  share: '<circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="18" cy="18" r="2.5"/><path d="m8.2 10.8 7.6-3.6M8.2 13.2l7.6 3.6"/>',
  // note types
  progress: '<path d="M3 12h4l3-7 4 14 3-7h4"/>',
  change: '<path d="M4 20h4L19 9l-4-4L4 16z"/>',
  bugfix: '<rect x="7" y="8" width="10" height="12" rx="5"/><path d="M12 8v12M7 13H3M21 13h-4M8 5l2 3M16 5l-2 3M4 18l3-1.5M20 18l-3-1.5M4 8l3 2M20 8l-3 2"/>',
  decision: '<path d="M6 3v18"/><path d="M6 8c0 4 12 2 12 8v5"/><circle cx="18" cy="5" r="2"/>',
  gotcha: '<path d="M12 4 2.5 20h19z"/><path d="M12 10v4M12 17.5v.01"/>',
  discovery: '<path d="M9 18h6M10 21h4"/><path d="M12 3a6 6 0 0 0-3.5 10.9c.6.5 1 1.2 1 2.1h5c0-.9.4-1.6 1-2.1A6 6 0 0 0 12 3z"/>',
  todo: '<rect x="4" y="4" width="16" height="16" rx="3"/><path d="m8 12 3 3 5-6"/>',
  note: '<path d="M5 4h14v11l-5 5H5z"/><path d="M14 20v-5h5"/>',
};
function icon(name, label) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", "i");
  if (label) { svg.setAttribute("role", "img"); svg.setAttribute("aria-label", label); }
  else svg.setAttribute("aria-hidden", "true");
  svg.innerHTML = ICONS[name] || ""; // static strings only
  return svg;
}

// ---------- note types ----------
const TYPES = ["change", "bugfix", "decision", "gotcha", "discovery", "progress", "todo", "note"];
const TYPE_LABEL = { progress: "Progress", change: "Change", bugfix: "Bug fix", decision: "Decision", gotcha: "Gotcha", discovery: "Discovery", todo: "To-do", note: "Note" };
const typeColor = (t) => `--tc: var(--t-${TYPES.includes(t) ? t : "note"})`;
const typeBadge = (t, pill) => h("span", { class: "type" + (pill ? " pill" : ""), style: typeColor(t) }, icon(t), TYPE_LABEL[t] || t);
const typeDot = (t) => h("span", { class: "type-dot", style: typeColor(t), title: TYPE_LABEL[t] || t }, icon(t, TYPE_LABEL[t] || t));

const SOURCE_LABEL = {
  "rule:turn": "The agent's own end-of-turn summary",
  "rule:fail-then-pass": "A command failed, then passed after an edit",
  "rule:new-dependency": "A dependency was added",
  "rule:repeated-error": "The same error in several sessions",
  explicit: "Saved on request",
  harvest: "Collected from the session",
  polish: "Tidied by the server's model",
};

// ---------- formatting ----------
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
function ago(iso) {
  const s = (new Date(iso) - Date.now()) / 1000;
  const abs = Math.abs(s);
  if (abs < 45) return "just now";
  if (abs < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (abs < 86400) return rtf.format(Math.round(s / 3600), "hour");
  if (abs < 86400 * 30) return rtf.format(Math.round(s / 86400), "day");
  return new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}
const fullTime = (iso) => new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
function dayLabel(iso) {
  const d = new Date(iso), today = new Date();
  const y = new Date(); y.setDate(today.getDate() - 1);
  if (d.toDateString() === today.toDateString()) return "Today";
  if (d.toDateString() === y.toDateString()) return "Yesterday";
  return d.toLocaleDateString(undefined, { weekday: "long", month: "short", day: "numeric" });
}
const baseName = (p) => p.replace(/\/+$/, "").split("/").pop() || p;
function bytes(n) {
  if (n < 1024) return n + " B";
  if (n < 1024 * 1024) return (n / 1024).toFixed(0) + " KB";
  return (n / 1024 / 1024).toFixed(1) + " MB";
}
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;

// ---------- API ----------
async function api(path, opts = {}) {
  const init = { method: opts.method || "GET", signal: opts.signal, headers: {} };
  if (opts.body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(opts.body);
  }
  const res = await fetch("/api/v1" + path, init);
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

// ---------- feedback ----------
function toast(msg, isError) {
  const t = h("div", { class: "toast" + (isError ? " err" : "") }, icon(isError ? "alert" : "check"), msg);
  $("#toasts").append(t);
  setTimeout(() => t.remove(), isError ? TOAST_ERROR_MS : TOAST_MS);
}
function confirmDialog(title, text, okLabel) {
  const dlg = $("#confirm");
  $("#confirm-title").textContent = title;
  $("#confirm-text").textContent = text;
  $("#confirm-ok").textContent = okLabel;
  return new Promise((resolve) => {
    const done = (v) => { dlg.close(); cleanup(); resolve(v); };
    const ok = () => done(true), cancel = () => done(false), esc = (e) => { e.preventDefault(); done(false); };
    const cleanup = () => {
      $("#confirm-ok").removeEventListener("click", ok);
      $("#confirm-cancel").removeEventListener("click", cancel);
      dlg.removeEventListener("cancel", esc);
    };
    $("#confirm-ok").addEventListener("click", ok);
    $("#confirm-cancel").addEventListener("click", cancel);
    dlg.addEventListener("cancel", esc);
    dlg.showModal();
    $("#confirm-cancel").focus();
  });
}
async function copyText(text, what) {
  try { await navigator.clipboard.writeText(text); toast(what + " copied"); }
  catch (_) { toast("Couldn't copy. Select the text and copy it yourself.", true); }
}
function errorView(err) {
  return h("div", { class: "empty" },
    h("div", { class: "em-icon" }, icon("alert")),
    h("h2", {}, "Something went wrong"),
    h("p", {}, err.message || String(err)),
    h("button", { class: "btn", type: "button", onclick: () => render() }, "Try again"));
}
const skeleton = (n = 4) => h("div", { class: "stack" }, Array.from({ length: n }, () => h("div", { class: "skel" })));

// ---------- shared pieces ----------
const noteHref = (id) => `#/n/${id}`;
const projectHref = (key) => `#/p/${encodeURIComponent(key)}`;

function noteItem(n, { showProject = true } = {}) {
  const meta = [showProject ? baseName(n.project) : null, n.tool].filter(Boolean).join(" · ");
  return h("a", { class: "item", href: noteHref(n.id), role: "option", "aria-selected": "false", "data-id": n.id },
    typeDot(n.type),
    h("span", { class: "body" }, rich(n.title, "span", "title"), h("span", { class: "meta" }, `${TYPE_LABEL[n.type] || n.type} · ${meta}`)),
    h("time", { class: "when", datetime: n.created_at, title: fullTime(n.created_at) }, ago(n.created_at)));
}

function projectCard(p) {
  return h("a", { class: "project-card", href: projectHref(p.key) },
    h("span", { class: "name" }, icon("folder"), p.name, p.shared ? h("span", { class: "badge ok", title: "Memory is shared between tools" }, icon("share"), "shared") : null),
    h("span", { class: "path", title: p.key }, p.key),
    h("span", { class: "stats" },
      h("span", {}, h("b", {}, p.notes), p.notes === 1 ? " note" : " notes"),
      h("span", {}, h("b", {}, p.sessions), p.sessions === 1 ? " session" : " sessions"),
      h("span", { title: fullTime(p.last_at) }, ago(p.last_at))),
    p.tools.length ? h("span", { class: "row" }, p.tools.map((t) => h("span", { class: "badge" }, t))) : null);
}

function noProjectsYet() {
  return h("div", { class: "card empty" },
    h("div", { class: "em-icon" }, icon("plug")),
    h("h2", {}, "No memory yet"),
    h("p", {}, "Connect an AI tool and start working. Your first session becomes your first notes."),
    h("span", { class: "cmd" }, "leftoff connect claude-code",
      h("button", { class: "icon-btn", type: "button", "aria-label": "Copy command", onclick: () => copyText("leftoff connect claude-code", "Command") }, icon("copy"))));
}

// keyboard movement through a list of .item links
function listKeys(input, listEl) {
  input.addEventListener("keydown", (e) => {
    const items = [...listEl.querySelectorAll(".item")];
    if (!items.length) return;
    let i = items.findIndex((x) => x.getAttribute("aria-selected") === "true");
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      i = e.key === "ArrowDown" ? Math.min(items.length - 1, i + 1) : Math.max(0, i - 1);
      items.forEach((x, j) => x.setAttribute("aria-selected", j === i ? "true" : "false"));
      items[i].scrollIntoView({ block: "nearest" });
      input.setAttribute("aria-activedescendant", items[i].id || "");
    } else if (e.key === "Enter" && i >= 0) {
      e.preventDefault();
      location.hash = items[i].getAttribute("href");
    }
  });
}

// ---------- views ----------
async function searchView(params) {
  let q = params.get("q") || "";
  let type = params.get("type") || "";
  let ctrl = null, timer = null;

  const input = h("input", { type: "search", placeholder: "Search notes, files, errors…", value: q, "aria-label": "Search your memory", autocomplete: "off", spellcheck: "false", role: "combobox", "aria-controls": "results", "aria-expanded": "true" });
  const clear = h("button", { class: "icon-btn clear", type: "button", "aria-label": "Clear search", hidden: !q }, icon("x"));
  const chips = h("div", { class: "chips", role: "group", "aria-label": "Filter by type" });
  const results = h("div", { id: "results" });
  const home = h("div", { class: "stack" });

  const sync = () => {
    const p = new URLSearchParams();
    if (q) p.set("q", q);
    if (type) p.set("type", type);
    history.replaceState(null, "", "#/" + (p.toString() ? "?" + p : ""));
  };
  const drawChips = () => {
    chips.replaceChildren(...TYPES.map((t) => h("button", {
      class: "chip", type: "button", "aria-pressed": String(type === t), style: typeColor(t),
      onclick: () => { type = type === t ? "" : t; sync(); drawChips(); run(); },
    }, icon(t), TYPE_LABEL[t])));
  };

  async function run() {
    clear.hidden = !q;
    const active = q.trim() !== "" || type !== "";
    chips.hidden = !active;
    home.hidden = active;
    results.hidden = !active;
    if (!active) return;
    ctrl?.abort();
    ctrl = new AbortController();
    const p = new URLSearchParams({ limit: String(SEARCH_LIMIT) });
    if (q) p.set("q", q);
    if (type) p.set("type", type);
    try {
      const { results: hits } = await api("/search?" + p, { signal: ctrl.signal });
      if (!hits.length) {
        results.replaceChildren(h("div", { class: "card empty" },
          h("div", { class: "em-icon" }, icon("search")),
          h("h2", {}, q ? `Nothing matches “${q}”` : `No ${TYPE_LABEL[type] || type} notes yet`),
          h("p", {}, type && q ? "Try all types, or fewer words." : "Try fewer or different words — file names and error messages work too."),
          type ? h("button", { class: "btn", type: "button", onclick: () => { type = ""; sync(); drawChips(); run(); } }, "Search all types") : null));
        return;
      }
      const list = h("div", { class: "list", role: "listbox", "aria-label": "Results" }, hits.map((n) => noteItem(n)));
      results.replaceChildren(h("p", { class: "muted small", style: "margin-bottom: 8px" }, plural(hits.length, "note", "notes") + (hits.length === SEARCH_LIMIT ? ` (best ${SEARCH_LIMIT} — add words to narrow it down)` : "")), list);
    } catch (e) {
      if (e.name !== "AbortError") results.replaceChildren(errorView(e));
    }
  }

  input.addEventListener("input", () => {
    q = input.value;
    clearTimeout(timer);
    timer = setTimeout(() => { sync(); run(); }, SEARCH_DEBOUNCE_MS);
  });
  input.addEventListener("keydown", (e) => {
    if (e.key === "Escape") { input.value = q = ""; sync(); run(); }
  });
  clear.addEventListener("click", () => { input.value = q = ""; sync(); run(); input.focus(); });
  listKeys(input, results);
  drawChips();

  main.replaceChildren(h("div", { class: "stack fade-in" },
    h("section", { class: "hero" },
      h("h1", {}, "Find anything your AI worked on"),
      h("p", {}, "Every note leftoff kept, across your projects and tools."),
      h("div", { class: "search" }, icon("search"), input, clear, h("span", { class: "kbd", "aria-hidden": "true" }, "/")),
      chips),
    results, home));
  input.focus();
  run();

  // Default content: recent projects and latest notes.
  home.replaceChildren(skeleton(3));
  try {
    const [{ projects }, { results: latest }] = await Promise.all([api("/projects"), api("/search?limit=" + LATEST_NOTES)]);
    if (!projects.length) { home.replaceChildren(noProjectsYet()); return; }
    home.replaceChildren(
      h("section", {},
        h("div", { class: "section-title" }, h("h2", {}, "Recent projects"), h("a", { class: "muted small", href: "#/projects" }, "All projects")),
        h("div", { class: "grid" }, projects.slice(0, RECENT_PROJECTS).map(projectCard))),
      latest.length ? h("section", {},
        h("div", { class: "section-title" }, h("h2", {}, "Latest notes")),
        h("div", { class: "list" }, latest.map((n) => noteItem(n)))) : null);
  } catch (e) {
    home.replaceChildren(errorView(e));
  }
}

async function projectsView() {
  main.replaceChildren(skeleton());
  const { projects } = await api("/projects");
  main.replaceChildren(h("div", { class: "stack fade-in" },
    h("div", { class: "page-head" }, h("h1", {}, "Projects"),
      h("p", { class: "sub" }, projects.length ? `${plural(projects.length, "project", "projects")} with memory, most recent first.` : "")),
    projects.length ? h("div", { class: "grid" }, projects.map(projectCard)) : noProjectsYet()));
}

async function projectView(key) {
  main.replaceChildren(skeleton());
  const { project: p, previews } = await api("/project?key=" + encodeURIComponent(key));
  let type = "";

  // sharing
  const sw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(p.shared), "aria-labelledby": "share-label", "aria-describedby": "share-help" });
  sw.addEventListener("click", async () => {
    const next = sw.getAttribute("aria-checked") !== "true";
    sw.disabled = true;
    try {
      await api("/project", { method: "PATCH", body: { key: p.key, shared: next } });
      toast(next ? "Memory is now shared between tools" : "Each tool keeps its own memory again");
      render();
    } catch (e) { toast(e.message, true); sw.disabled = false; }
  });

  // what the AI sees next session
  let tab = 0;
  const pre = h("pre", { class: "preview", tabindex: "0", "aria-label": "Memory given at the next session start" });
  const tokens = h("span", { class: "tokens" });
  const tabs = h("div", { class: "tabs", role: "tablist", "aria-label": "Tool" });
  const showTab = () => {
    const v = previews[tab];
    pre.textContent = v.text || "Nothing yet. After a session with some work, this is what the next session starts with.";
    tokens.replaceChildren(v.text ? `≈ ${v.tokens} tokens` : "0 tokens");
    tokens.title = `${v.chars} characters (tokens estimated as characters ÷ 4)`;
    [...tabs.children].forEach((b, i) => b.setAttribute("aria-selected", String(i === tab)));
  };
  previews.forEach((v, i) => tabs.append(h("button", { type: "button", role: "tab", onclick: () => { tab = i; showTab(); } }, v.tool)));

  // notes
  const list = h("div");
  const chips = h("div", { class: "chips", role: "group", "aria-label": "Filter notes by type" });
  const drawChips = () => chips.replaceChildren(
    h("button", { class: "chip", type: "button", "aria-pressed": String(type === ""), onclick: () => { type = ""; drawChips(); loadNotes(); } }, "All", h("span", { class: "n" }, p.notes)),
    ...TYPES.filter((t) => p.type_counts[t]).map((t) => h("button", { class: "chip", type: "button", "aria-pressed": String(type === t), style: typeColor(t), onclick: () => { type = t; drawChips(); loadNotes(); } },
      icon(t), TYPE_LABEL[t], h("span", { class: "n" }, p.type_counts[t]))));
  // Notes by day, a page at a time.
  async function loadNotes() {
    const box = h("div", { class: "list" });
    const more = h("button", { class: "btn", type: "button", style: "margin-top: 12px" }, "Show older notes");
    let offset = 0, day = "";
    async function page() {
      more.disabled = true;
      const q = new URLSearchParams({ project: p.key, limit: String(PAGE_SIZE), offset: String(offset) });
      if (type) q.set("type", type);
      try {
        const { results } = await api("/search?" + q);
        if (!results.length && offset === 0) { list.replaceChildren(h("p", { class: "muted" }, "No notes here yet.")); return; }
        for (const n of results) {
          const d = dayLabel(n.created_at);
          if (d !== day) { day = d; box.append(h("div", { class: "day" }, d)); }
          box.append(noteItem(n, { showProject: false }));
        }
        offset += results.length;
        more.hidden = results.length < PAGE_SIZE;
        more.disabled = false;
      } catch (e) {
        list.replaceChildren(errorView(e));
      }
    }
    more.addEventListener("click", page);
    list.replaceChildren(box, more);
    await page();
  }

  main.replaceChildren(h("div", { class: "stack fade-in" },
    h("a", { class: "back", href: "#/projects" }, icon("back"), "Projects"),
    h("div", { class: "page-head" },
      h("h1", {}, p.name),
      h("p", { class: "sub mono small", title: p.key }, p.key),
      h("div", { class: "stats" },
        h("span", {}, h("b", {}, p.notes), " notes"),
        h("span", {}, h("b", {}, p.sessions), " sessions"),
        h("span", {}, "last active ", ago(p.last_at)),
        p.tools.map((t) => h("span", { class: "badge" }, t)))),
    h("section", { class: "card" },
      h("div", { class: "switch-row" },
        h("div", { class: "txt" }, h("strong", { id: "share-label" }, "Share memory between tools"),
          h("span", { id: "share-help" }, p.shared ? "Every tool sees this project's notes, tasks and key files." : "Off: each tool sees only its own work here. Other tools are only mentioned by name.")),
        sw)),
    previews.length ? h("section", { class: "card" },
      h("div", { class: "card-head" },
        h("div", {}, h("h2", {}, "What your AI gets next session"), h("p", {}, "Added to the start of the next session, nothing more.")),
        h("span", { class: "spacer" }), tokens,
        h("button", { class: "btn sm", type: "button", onclick: () => copyText(previews[tab].text, "Memory") }, icon("copy"), "Copy")),
      previews.length > 1 ? h("div", { style: "margin-bottom: 12px" }, tabs) : null,
      pre) : null,
    h("section", {},
      h("div", { class: "section-title" }, h("h2", {}, "Notes")),
      h("div", { style: "margin-bottom: 12px" }, chips),
      list),
    p.recent_sessions.length ? h("section", { class: "card" },
      h("div", { class: "card-head" }, h("h2", {}, "Recent sessions")),
      h("div", { class: "scroll-x" }, h("table", { class: "table" },
        h("thead", {}, h("tr", {}, h("th", {}, "Tool"), h("th", {}, "Started"), h("th", {}, "Last activity"), h("th", {}, "Prompts"))),
        h("tbody", {}, p.recent_sessions.map((s) => h("tr", {},
          h("td", { class: "mono" }, s.tool),
          h("td", { title: fullTime(s.started_at) }, ago(s.started_at)),
          h("td", { title: fullTime(s.last_at) }, ago(s.last_at), s.ended ? "" : h("span", { class: "muted" }, " · open")),
          h("td", {}, s.prompts))))))) : null));
  if (previews.length) showTab();
  drawChips();
  loadNotes();
}

async function noteView(id) {
  main.replaceChildren(skeleton(2));
  const n = await api("/notes/" + id);
  const view = h("div", { class: "stack fade-in" });

  const read = () => {
    view.replaceChildren(
      h("a", { class: "back", href: projectHref(n.project) }, icon("back"), baseName(n.project)),
      h("article", { class: "card stack" },
        h("div", { class: "row" }, typeBadge(n.type, true), h("span", { class: "spacer" }),
          h("button", { class: "btn sm", type: "button", onclick: edit }, icon("edit"), "Edit"),
          h("button", { class: "btn sm danger", type: "button", onclick: remove }, icon("trash"), "Delete")),
        rich(n.title, "h1", "note-title"),
        n.files.length ? h("div", { class: "files", "aria-label": "Files" }, n.files.map((f) => h("span", { class: "file", title: f }, icon("file"), f))) : null,
        n.body ? rich(n.body, "div", "note-body") : h("p", { class: "muted" }, "No details."),
        h("dl", { class: "meta-grid" },
          h("dt", {}, "Project"), h("dd", {}, h("a", { href: projectHref(n.project), class: "mono small" }, n.project)),
          h("dt", {}, "Tool"), h("dd", { class: "mono small" }, n.tool),
          h("dt", {}, "Saved"), h("dd", { title: fullTime(n.created_at) }, fullTime(n.created_at)),
          n.updated_at !== n.created_at ? [h("dt", {}, "Edited"), h("dd", {}, fullTime(n.updated_at))] : null,
          h("dt", {}, "Came from"), h("dd", {}, SOURCE_LABEL[n.source] || n.source),
          h("dt", {}, "ID"), h("dd", { class: "mono small" }, "#" + n.id))));
  };

  function edit() {
    const title = h("input", { class: "input", value: n.title, maxlength: "80", required: true, "aria-describedby": "title-hint" });
    const count = h("span", { class: "hint", id: "title-hint" });
    const err = h("span", { class: "err", role: "alert" });
    const upd = () => { count.textContent = `${[...title.value].length} / 80`; };
    title.addEventListener("input", upd); upd();
    const type = h("select", { class: "input" }, TYPES.map((t) => h("option", { value: t, selected: t === n.type }, TYPE_LABEL[t])));
    const body = h("textarea", { class: "input", rows: "8" });
    body.value = n.body;
    const files = h("textarea", { class: "input mono", rows: "3", "aria-describedby": "files-hint" });
    files.value = n.files.join("\n");
    const save = h("button", { class: "btn primary", type: "submit" }, icon("check"), "Save");
    const form = h("form", { class: "card stack", novalidate: true },
      h("h2", {}, "Edit note"),
      h("label", { class: "field" }, "Title", title, count, err),
      h("label", { class: "field" }, "Type", type),
      h("label", { class: "field" }, "Details", body),
      h("label", { class: "field" }, "Files", files, h("span", { class: "hint", id: "files-hint" }, "One path per line.")),
      h("div", { class: "row" }, save, h("button", { class: "btn ghost", type: "button", onclick: read }, "Cancel")));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!title.value.trim()) { err.textContent = "A title is required."; title.focus(); return; }
      err.textContent = "";
      save.disabled = true;
      try {
        const updated = await api("/notes/" + n.id, { method: "PATCH", body: {
          title: title.value.trim(), type: type.value, body: body.value,
          files: files.value.split("\n").map((s) => s.trim()).filter(Boolean),
        } });
        Object.assign(n, updated);
        toast("Note saved");
        read();
      } catch (ex) { err.textContent = ex.message; save.disabled = false; }
    });
    view.replaceChildren(h("a", { class: "back", href: noteHref(n.id), onclick: (e) => { e.preventDefault(); read(); } }, icon("back"), "Back to note"), form);
    title.focus();
  }

  async function remove() {
    if (!(await confirmDialog("Delete this note?", `“${n.title}” will be removed from your memory. This can't be undone, though snapshots keep older copies of the database.`, "Delete note"))) return;
    try {
      await api("/notes/" + n.id, { method: "DELETE" });
      toast("Note deleted");
      location.hash = projectHref(n.project);
    } catch (e) { toast(e.message, true); }
  }

  read();
  main.replaceChildren(view);
}

async function settingsView() {
  main.replaceChildren(skeleton());
  let [prefs, snaps, { tools }, health] = await Promise.all([api("/settings"), api("/snapshots"), api("/tools"), api("/health")]);
  const settingsWarning = prefs.warning;
  delete prefs.warning;

  async function savePrefs(next, msg) {
    try { prefs = await api("/settings", { method: "PUT", body: next }); toast(msg); return true; }
    catch (e) { toast(e.message, true); return false; }
  }

  // saved line
  const lineSw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(!prefs.hide_saved_line), "aria-labelledby": "line-label", "aria-describedby": "line-help" });
  lineSw.addEventListener("click", async () => {
    const show = lineSw.getAttribute("aria-checked") !== "true";
    if (await savePrefs({ ...prefs, hide_saved_line: !show }, show ? "The saved line will show again" : "The saved line is hidden")) lineSw.setAttribute("aria-checked", String(show));
  });

  // private folders
  const folders = h("div", { class: "list" });
  const drawFolders = () => {
    folders.hidden = !prefs.ignored_projects.length;
    folders.replaceChildren(...prefs.ignored_projects.map((f) => h("div", { class: "item", style: "cursor: default" },
      h("span", { class: "type-dot", style: "--tc: var(--muted)" }, icon("lock")),
      h("span", { class: "body" }, h("span", { class: "title mono small" }, f)),
      h("button", { class: "btn sm ghost", type: "button", "aria-label": `Stop ignoring ${f}`, onclick: async () => {
        if (await savePrefs({ ...prefs, ignored_projects: prefs.ignored_projects.filter((x) => x !== f) }, "Folder will be recorded again")) drawFolders();
      } }, icon("x"), "Remove"))));
  };
  const folderIn = h("input", { class: "input mono", placeholder: "/home/you/client-project", "aria-label": "Folder path", "aria-describedby": "folder-err" });
  const folderErr = h("span", { class: "err", id: "folder-err", role: "alert" });
  const folderForm = h("form", { class: "stack", style: "gap: 8px" },
    h("div", { class: "row", style: "flex-wrap: nowrap" }, folderIn, h("button", { class: "btn", type: "submit" }, icon("plus"), "Add")), folderErr);
  folderForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    const v = folderIn.value.trim();
    if (!v) { folderErr.textContent = "Enter the full path of a folder."; return; }
    if (!v.startsWith("/") && !/^[A-Za-z]:[\\/]/.test(v)) { folderErr.textContent = `“${v}” is not a full path. It should start with / (or a drive letter on Windows).`; return; }
    folderErr.textContent = "";
    try {
      prefs = await api("/settings", { method: "PUT", body: { ...prefs, ignored_projects: [...prefs.ignored_projects, v] } });
      folderIn.value = ""; toast("Folder added. Sessions there won't be recorded."); drawFolders();
    } catch (ex) { folderErr.textContent = ex.message; }
  });

  // data safety
  const snapBody = h("div");
  const checkOut = h("p", { class: "small", role: "status" });
  const drawSnaps = () => {
    const list = snaps.snapshots;
    snapBody.replaceChildren(
      h("p", { class: "small" }, list.length ? [`Last snapshot ${ago(list[0].time)} · `, plural(list.length, "snapshot", "snapshots"), " kept"] : "No snapshots yet."),
      list.length ? h("div", { class: "scroll-x", style: "margin-top: 12px" }, h("table", { class: "table" },
        h("thead", {}, h("tr", {}, h("th", {}, "Taken"), h("th", {}, "Size"))),
        h("tbody", {}, list.map((s) => h("tr", {}, h("td", { title: s.path }, fullTime(s.time)), h("td", {}, bytes(s.size))))))) : null);
  };
  const snapBtn = h("button", { class: "btn", type: "button" }, icon("database"), "Take a snapshot now");
  snapBtn.addEventListener("click", async () => {
    snapBtn.disabled = true;
    try { await api("/snapshots", { method: "POST", body: {} }); snaps = await api("/snapshots"); drawSnaps(); toast("Snapshot saved and verified"); }
    catch (e) { toast(e.message, true); }
    snapBtn.disabled = false;
  });
  const checkBtn = h("button", { class: "btn", type: "button" }, icon("shield"), "Check the database");
  checkBtn.addEventListener("click", async () => {
    checkBtn.disabled = true; checkOut.className = "small muted"; checkOut.textContent = "Checking…";
    try {
      const r = await api("/check", { method: "POST", body: {} });
      checkOut.className = "small " + (r.ok ? "ok-text" : "err-text");
      checkOut.textContent = r.ok ? "The database passed the full consistency check." : "Problem found: " + r.details;
    } catch (e) { checkOut.className = "small err-text"; checkOut.textContent = e.message; }
    checkBtn.disabled = false;
  });
  const rec = snaps.recovery;

  main.replaceChildren(h("div", { class: "stack fade-in" },
    h("div", { class: "page-head" }, h("h1", {}, "Settings"), h("p", { class: "sub" }, "Changes are saved as soon as you make them.")),
    settingsWarning ? h("div", { class: "notice" }, icon("alert"), h("div", {}, settingsWarning)) : null,
    h("section", { class: "card" },
      h("div", { class: "switch-row" },
        h("div", { class: "txt" }, h("strong", { id: "line-label" }, "Show a short line after each task"),
          h("span", { id: "line-help" }, "Claude Code shows “leftoff · saved: …” when a task produced a note.")),
        lineSw)),
    h("section", { class: "card" },
      h("div", { class: "card-head" }, h("div", {}, h("h2", {}, "Private folders"), h("p", {}, "Nothing from sessions in these folders, or inside them, is ever recorded."))),
      h("div", { class: "stack", style: "gap: 12px" }, folders, folderForm)),
    h("section", { class: "card" },
      h("div", { class: "card-head" }, h("div", {}, h("h2", {}, "Data safety"),
        h("p", {}, "Every saved note is on disk before leftoff confirms it. Verified snapshots are taken automatically; a damaged database repairs itself from the newest good one."))),
      rec.happened ? h("div", { class: "notice", style: "margin-bottom: 16px" }, icon("alert"),
        h("div", {}, h("strong", {}, "The database was repaired " + ago(rec.at) + ". "),
          rec.restored_from ? "It was restored from a snapshot; captured events since then were replayed. " : "No usable snapshot existed, so it started empty. ",
          "The damaged files are kept in ", h("span", { class: "mono small" }, rec.quarantined_to), ".")) : null,
      h("div", { class: "row", style: "margin-bottom: 12px" }, snapBtn, checkBtn), checkOut, snapBody),
    h("section", { class: "card" },
      h("div", { class: "card-head" }, h("div", {}, h("h2", {}, "Connected tools"), h("p", {}, "Tools that record sessions and get their memory back at the start of the next one."))),
      h("div", { class: "list" }, tools.map((t) => h("div", { class: "item", style: "cursor: default" },
        h("span", { class: "type-dot", style: "--tc: var(--text-2)" }, icon("terminal")),
        h("span", { class: "body" }, h("span", { class: "title" }, t.name), h("span", { class: "meta mono", title: t.where }, t.connected ? t.where : t.connect)),
        t.connected ? h("span", { class: "badge ok" }, icon("check"), "connected") : h("button", { class: "btn sm", type: "button", onclick: () => copyText(t.connect, "Command") }, icon("copy"), "Copy command"))))),
    h("p", { class: "muted small" }, `leftoff ${health.version} · started ${ago(new Date(Date.now() - health.uptime_seconds * 1000).toISOString())}`)));
  drawFolders();
  drawSnaps();
}

// ---------- router ----------
async function render() {
  const raw = location.hash.slice(1) || "/";
  const [path, query] = raw.split("?");
  const params = new URLSearchParams(query || "");
  const nav = path.startsWith("/projects") || path.startsWith("/p/") || path.startsWith("/n/") ? "projects" : path.startsWith("/settings") ? "settings" : "search";
  document.querySelectorAll("[data-nav]").forEach((a) => a.toggleAttribute("aria-current", false));
  document.querySelector(`[data-nav="${nav}"]`)?.setAttribute("aria-current", "page");
  try {
    if (path === "/" || path === "") { document.title = "leftoff"; await searchView(params); return; }
    if (path === "/projects") { document.title = "Projects · leftoff"; await projectsView(); }
    else if (path.startsWith("/p/")) { const k = decodeURIComponent(path.slice(3)); document.title = baseName(k) + " · leftoff"; await projectView(k); }
    else if (path.startsWith("/n/")) { document.title = "Note · leftoff"; await noteView(path.slice(3)); }
    else if (path === "/settings") { document.title = "Settings · leftoff"; await settingsView(); }
    else main.replaceChildren(h("div", { class: "empty" }, h("h2", {}, "Page not found"), h("a", { class: "btn", href: "#/" }, "Go to search")));
    main.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  } catch (e) {
    main.replaceChildren(errorView(e));
  }
}
window.addEventListener("hashchange", render);

// "/" focuses search from anywhere
document.addEventListener("keydown", (e) => {
  if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey) return;
  const tag = document.activeElement?.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
  e.preventDefault();
  const s = main.querySelector('input[type="search"]');
  if (s) s.focus(); else location.hash = "#/";
});

// theme toggle
const themeBtn = $("#theme");
function effectiveTheme() {
  return document.documentElement.dataset.theme || (matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark");
}
function drawTheme() {
  const t = effectiveTheme();
  themeBtn.replaceChildren(icon(t === "dark" ? "sun" : "moon"));
  themeBtn.setAttribute("aria-label", t === "dark" ? "Switch to light theme" : "Switch to dark theme");
}
themeBtn.addEventListener("click", () => {
  const next = effectiveTheme() === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem("leftoff-theme", next); } catch (_) { /* not saved; fine */ }
  drawTheme();
});
drawTheme();
render();
