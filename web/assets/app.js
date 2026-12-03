// leftoff dashboard. Plain ES modules, no build step. Every piece of text
// that comes from the API is inserted as text, never as HTML.

const $ = (sel) => document.querySelector(sel);
const main = $("#main");

// Limits and timings (the server caps page size at 100).
const SEARCH_LIMIT = 50;        // results shown for a search
const PAGE_SIZE = 100;          // log entries per page on a project
const SNAPSHOTS_SHOWN = 6;      // snapshots listed in settings
const SEARCH_DEBOUNCE_MS = 120; // wait after typing before searching
const TOAST_MS = 2600;
const TOAST_ERROR_MS = 6000;
const ACTIVITY_SHOWN = 5;       // newest notes in the overview's activity panel
const RECENT_MS = 86400000;     // a project active within this time gets a green dot
const SERVER_POLL_MS = 3000;    // server mode: how often the set-up page and a shown pairing code check for the new device
const KEEPALIVE_MS = 60000;     // tells the background helper the dashboard is open, so it doesn't quit while idle

// ---------- DOM builder ----------
function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k === "style") el.style.cssText = v; // CSSOM: allowed by the strict CSP
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

// rich turns `code` spans into <code> and drops markdown bold markers
// (agents write **like this**); everything stays text.
function rich(str, tag = "span", cls = "") {
  const parts = String(str).replace(/\*\*(?=\S)(.+?)\*\*/g, "$1").split("`");
  const kids = parts.map((p, i) => (i % 2 === 1 && i < parts.length - 1 ? h("code", {}, p) : p.replace(/`/g, "")));
  return h(tag, { class: ("rich " + cls).trim() }, kids);
}

// ---------- icons: one stroke family, drawn for leftoff ----------
const ICONS = {
  search: '<circle cx="11" cy="11" r="6.5"/><path d="m20 20-4-4"/>',
  x: '<path d="M6 6l12 12M18 6 6 18"/>',
  back: '<path d="M14.5 6 8.5 12l6 6"/>',
  trash: '<path d="M4.5 7h15M9.5 7V4.5h5V7M6.5 7l.8 12.5h9.4L17.5 7M10 11v5M14 11v5"/>',
  copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 0 1 2-2h8"/>',
  check: '<path d="m5 12.5 4.5 4.5L19 7"/>',
  file: '<path d="M7 3.5h7l4.5 4.5v12.5H7z"/><path d="M14 3.5V8h4.5"/>',
  alert: '<path d="M12 4 2.8 19.5h18.4z"/><path d="M12 10v4.2M12 17v.01"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2M12 19.5v2M4.6 4.6l1.4 1.4M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4 6 18M18 6l1.4-1.4"/>',
  moon: '<path d="M19.5 14.5A7.5 7.5 0 0 1 9.5 4.5a7.5 7.5 0 1 0 10 10z"/>',
  folder: '<path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.5h7a2 2 0 0 1 2 2v7.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z"/>',
  activity: '<path d="M3 12h4l2.5-6 5 12 2.5-6h4"/>',
  book: '<path d="M7 4h10v16l-5-4-5 4z"/>',
  clock: '<circle cx="12" cy="12" r="8"/><path d="M12 8v4.5l3 2"/>',
  list: '<path d="M9 6h11M9 12h11M9 18h11"/><circle cx="4.5" cy="6" r=".6"/><circle cx="4.5" cy="12" r=".6"/><circle cx="4.5" cy="18" r=".6"/>',
  shield: '<path d="M12 3.5 5 6v5.5c0 4.2 3 7.4 7 9 4-1.6 7-4.8 7-9V6z"/>',
  lock: '<rect x="5" y="10.5" width="14" height="9.5" rx="2"/><path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5"/>',
  eye: '<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="3"/>',
  eyeoff: '<path d="M4 4l16 16M9.9 5.8A9.6 9.6 0 0 1 12 5.5c6 0 9.5 6.5 9.5 6.5a17 17 0 0 1-3 3.8M6.6 7.4A16.5 16.5 0 0 0 2.5 12s3.5 6.5 9.5 6.5a9 9 0 0 0 4.3-1.1M10 10.1a3 3 0 0 0 4 4.2"/>',
  device: '<rect x="4" y="5" width="16" height="11" rx="1.5"/><path d="M2.5 19h19"/>',
  key: '<circle cx="8" cy="14" r="4"/><path d="M11 11.2 19.5 3M16 6.5l2.5 2.5M14 8.5l2 2"/>',
  plug: '<path d="M9 3.5v4M15 3.5v4M6.5 7.5h11v3a5.5 5.5 0 0 1-11 0z"/><path d="M12 16v4.5"/>',
  line: '<path d="M4 7h16M4 12h10M4 17h6"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  play: '<path d="M8 5.5v13l10-6.5z"/>',
  pause: '<path d="M9 5.5v13M15 5.5v13"/>',
  minus: '<path d="M5 12h14"/>',
  fit: '<path d="M4 9V5.5A1.5 1.5 0 0 1 5.5 4H9M15 4h3.5A1.5 1.5 0 0 1 20 5.5V9M20 15v3.5a1.5 1.5 0 0 1-1.5 1.5H15M9 20H5.5A1.5 1.5 0 0 1 4 18.5V15"/>',
  code: '<path d="m8.5 7-5 5 5 5M15.5 7l5 5-5 5M13.5 4.5l-3 15"/>',
  graph: '<circle cx="6" cy="7" r="2.2"/><circle cx="18" cy="6" r="2.2"/><circle cx="12" cy="17" r="2.6"/><path d="M8 8l2.8 7M16.4 7.6 13.3 14.8M8.2 7h7.6"/>',
  // note types
  change: '<path d="M4 20h4L19 9l-4-4L4 16z"/><path d="m13 7 4 4"/>',
  bugfix: '<path d="M8.5 9.5h7v5a3.5 3.5 0 0 1-7 0z"/><path d="M12 9.5v8.5M8.5 12.5H5M19 12.5h-3.5M9 6.5l1.5 2.5M15 6.5 13.5 9M5.5 17.5l3-1.2M18.5 17.5l-3-1.2"/>',
  decision: '<path d="M7 4v16"/><path d="M7 9c0 4 10 2 10 7v4"/><circle cx="17" cy="6" r="2"/>',
  gotcha: '<path d="M12 4 2.8 19.5h18.4z"/><path d="M12 10v4.2M12 17v.01"/>',
  discovery: '<path d="M9.5 18h5M10.5 21h3"/><path d="M12 3a6 6 0 0 0-3.4 10.9c.6.5.9 1.2.9 2.1h5c0-.9.3-1.6.9-2.1A6 6 0 0 0 12 3z"/>',
  commit: '<circle cx="12" cy="12" r="3.5"/><path d="M3 12h5.5M15.5 12H21"/>',
  progress: '<path d="M3 12h4l2.5-6 5 12 2.5-6h4"/>',
  todo: '<rect x="4.5" y="4.5" width="15" height="15" rx="3"/><path d="m8.5 12 2.5 2.5 4.5-5"/>',
  note: '<path d="M5.5 4.5h13v10l-5 5h-8z"/><path d="M13.5 19.5v-5h5"/>',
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
const TYPES = ["change", "commit", "bugfix", "decision", "gotcha", "discovery", "progress", "todo", "note"];
const TYPE_LABEL = { progress: "Progress", change: "Change", commit: "Commit", bugfix: "Bug fix", decision: "Decision", gotcha: "Gotcha", discovery: "Discovery", todo: "To-do", note: "Note" };
const TYPE_PLURAL = { progress: "Progress", change: "Changes", commit: "Commits", bugfix: "Bug fixes", decision: "Decisions", gotcha: "Gotchas", discovery: "Discoveries", todo: "To-dos", note: "Notes" };
const tc = (t) => `--tc: var(--t-${TYPES.includes(t) ? t : "note"})`;
const SOURCE_LABEL = {
  "rule:turn": "The agent's own summary at the end of a turn",
  "rule:fail-then-pass": "A command failed, then passed after an edit",
  "rule:new-dependency": "A dependency was added",
  "rule:repeated-error": "The same error in more than one session",
  "rule:commit": "A git commit made during the session",
  explicit: "Saved on request",
  harvest: "Collected from the session",
  polish: "Tidied by the server's model",
};

// ---------- formatting ----------
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
function ago(iso) {
  const s = (new Date(iso) - Date.now()) / 1000, abs = Math.abs(s);
  if (abs < 45) return "just now";
  if (abs < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (abs < 86400) return rtf.format(Math.round(s / 3600), "hour");
  if (abs < 86400 * 30) return rtf.format(Math.round(s / 86400), "day");
  return new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}
const fullTime = (iso) => new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
const clock = (iso) => new Date(iso).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
function dayTitle(iso) {
  const d = new Date(iso), now = new Date(), y = new Date(); y.setDate(now.getDate() - 1);
  if (d.toDateString() === now.toDateString()) return "Today";
  if (d.toDateString() === y.toDateString()) return "Yesterday";
  return d.toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long", year: d.getFullYear() === now.getFullYear() ? undefined : "numeric" });
}
const baseName = (p) => p.replace(/\/+$/, "").split("/").pop() || p;
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
function bytes(n) {
  if (n < 1024) return n + " B";
  if (n < 1048576) return Math.round(n / 1024) + " KB";
  return (n / 1048576).toFixed(1) + " MB";
}
function listText(items) {
  if (items.length <= 1) return items.join("");
  return items.slice(0, -1).join(", ") + " and " + items[items.length - 1];
}

// ---------- API ----------
async function api(path, opts = {}) {
  const init = { method: opts.method || "GET", signal: opts.signal, headers: {} };
  if (opts.body !== undefined) { init.headers["Content-Type"] = "application/json"; init.body = JSON.stringify(opts.body); }
  const res = await fetch("/api/v1" + path, init);
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    // The session ended (signed out elsewhere, expired, password changed):
    // reload, so no page still loading can draw over the sign-in form.
    if (res.status === 401 && server?.signed_in) { server.signed_in = false; location.reload(); }
    const err = new Error(data.error || res.statusText);
    err.status = res.status;
    throw err;
  }
  return data;
}

// ---------- server mode ----------
// server is null in local mode; in server mode it is GET /api/v1/server:
// whether the server is set up, whether this browser is signed in, and
// (before set-up) the pairing code.
let server;
async function loadServer() {
  const res = await fetch("/api/v1/server");
  const info = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(info.error || res.statusText);
  server = info.mode === "server" ? info : null;
  $("#brand-sub").textContent = server ? "Server" : "Local memory";
  $("#mode-pill").textContent = server ? "Server" : "Local";
}
const groups = (s, n) => s.match(new RegExp(`.{1,${n}}`, "g")).join(" ");
// countdown shows the time left until iso in el, every second while el is on the page.
function countdown(el, iso, text) {
  const tick = () => {
    if (!el.isConnected) return clearInterval(timer);
    const s = Math.max(0, Math.round((new Date(iso) - Date.now()) / 1000));
    el.textContent = text(`${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`, s);
  };
  const timer = setInterval(tick, 1000);
  tick();
}
// every runs fn every ms while el is on the page.
function every(el, ms, fn) {
  const timer = setInterval(() => { if (!el.isConnected) clearInterval(timer); else fn(); }, ms);
}
function codeBox(code, label) {
  return h("div", { class: "code-wrap" },
    h("code", { class: "code-box", "aria-label": label }, code),
    h("button", { class: "btn", type: "button", onclick: () => copyText(code, "Code") }, icon("copy"), "Copy the code"));
}
// passwordField is a labelled password input with a show/hide button and
// its own error line; autocomplete lets password managers fill it.
function passwordField(id, label, autocomplete, hint) {
  const input = h("input", { class: "input", id, type: "password", autocomplete, required: true, "aria-describedby": `${id}-err${hint ? ` ${id}-hint` : ""}` });
  const toggle = h("button", { class: "icon-btn pw-toggle", type: "button", "aria-label": "Show the password", "aria-pressed": "false" }, icon("eye"));
  toggle.addEventListener("click", () => {
    const show = input.type === "password";
    input.type = show ? "text" : "password";
    toggle.setAttribute("aria-pressed", String(show));
    toggle.setAttribute("aria-label", show ? "Hide the password" : "Show the password");
    toggle.replaceChildren(icon(show ? "eyeoff" : "eye"));
  });
  const err = h("span", { class: "err", id: `${id}-err`, role: "alert" });
  return { input, err, el: h("div", { class: "field" }, h("label", { for: id }, label),
    h("div", { class: "pw" }, input, toggle), hint ? h("span", { class: "hint", id: `${id}-hint` }, hint) : null, err) };
}
const NEW_PASSWORD_HINT = "At least 8 characters. Longer is safer: a few ordinary words in a row work well.";
function gateCard(...kids) {
  // The sidebar (hidden here) owns the logo's gradient IDs: the copy gets its own.
  const mark = $(".brand-mark").cloneNode(true);
  mark.innerHTML = mark.innerHTML.replace(/(id="|url\(#)lo-(face|clip)/g, "$1gate-$2");
  return h("div", { class: "gate-wrap" },
    h("div", { class: "gate-brand" }, mark, h("span", { class: "gate-name" }, h("b", {}, "leftoff"), h("span", {}, "server"))),
    h("section", { class: "panel auth" }, h("div", { class: "panel-body" }, kids)));
}

// setupView: nobody has claimed the server yet. Its first device does,
// with the code shown here (SPEC.md §3a).
function setupView() {
  setTitle("Set up this server");
  const box = h("div");
  const left = h("p", { class: "status", role: "status" });
  const draw = () => {
    box.replaceChildren(codeBox(server.pairing_code, "Pairing code"));
    countdown(left, server.expires_at, (t, s) => s ? `Works once. A new code appears here in ${t}.` : "Getting a new code…");
  };
  const card = gateCard(
    h("h2", { class: "auth-title" }, "Set up this server"),
    h("p", { class: "lead" }, "Nobody has set it up yet. Connect your first computer with this code; it becomes the first device and gets the admin login."),
    h("ol", { class: "steps" },
      h("li", {}, "Copy the pairing code."),
      h("li", {}, "On a computer with your AI tools, run the leftoff installer, choose ", h("b", {}, "Server"), " and paste the code."),
      h("li", {}, "The installer shows the admin password and a recovery code. Keep both, then sign in here.")),
    box, left,
    h("p", { class: "fp" }, "Server fingerprint ", h("code", {}, groups(server.fingerprint, 4))),
    h("p", { class: "status" }, "The installer checks this fingerprint. If someone else sets the server up first, your installer tells you."));
  main.replaceChildren(card);
  draw();
  every(card, SERVER_POLL_MS, async () => {
    try {
      const next = await (await fetch("/api/v1/server")).json();
      if (next.claimed) { server = next; toast("The server is set up. Sign in with the password the installer showed."); render(); }
      else if (next.pairing_code !== server.pairing_code) { server = next; draw(); }
    } catch (_) { /* try again next time */ }
  });
}

// signInView: the admin login, and the recovery code for a lost password.
function signInView() {
  setTitle("Sign in");
  const user = h("input", { class: "input", id: "user", value: "admin", autocomplete: "username", autocapitalize: "none", spellcheck: "false", required: true });
  const pw = passwordField("password", "Password", "current-password");
  const submit = h("button", { class: "btn primary wide", type: "submit" }, "Sign in");
  const form = h("form", { class: "auth-form", novalidate: true },
    h("div", { class: "field" }, h("label", { for: "user" }, "User name"), user), pw.el, submit);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!pw.input.value) { pw.err.textContent = "Enter the password."; pw.input.focus(); return; }
    pw.err.textContent = "";
    submit.disabled = true; submit.textContent = "Signing in…";
    try {
      await api("/login", { method: "POST", body: { user: user.value, password: pw.input.value } });
      server.signed_in = true;
      render();
    } catch (ex) {
      pw.err.textContent = ex.status === 401 ? "That user name and password don't match." : ex.message;
      pw.input.select();
      submit.disabled = false; submit.textContent = "Sign in";
    }
  });
  const card = gateCard(
    h("h2", { class: "auth-title" }, "Sign in"),
    h("p", { class: "lead" }, "leftoff server at ", h("bdi", {}, location.host)),
    form,
    h("button", { class: "link-btn", type: "button", onclick: () => recoverView() }, "Forgot the password?"));
  main.replaceChildren(card);
  pw.input.focus();
}

function recoverView() {
  setTitle("Reset the password");
  const code = h("input", { class: "input mono", id: "recovery", autocomplete: "off", autocapitalize: "characters", spellcheck: "false", required: true, "aria-describedby": "recovery-err" });
  const codeErr = h("span", { class: "err", id: "recovery-err", role: "alert" });
  const pw = passwordField("new-password", "New password", "new-password", NEW_PASSWORD_HINT);
  const submit = h("button", { class: "btn primary wide", type: "submit" }, "Set the new password");
  const form = h("form", { class: "auth-form", novalidate: true },
    h("div", { class: "field" }, h("label", { for: "recovery" }, "Recovery code"), code, codeErr), pw.el, submit);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    codeErr.textContent = pw.err.textContent = "";
    if (!code.value.trim()) { codeErr.textContent = "Enter the recovery code."; code.focus(); return; }
    submit.disabled = true;
    try {
      const r = await api("/recover", { method: "POST", body: { recovery_code: code.value, new_password: pw.input.value } });
      server.signed_in = true;
      main.replaceChildren(gateCard(
        h("h2", { class: "auth-title" }, "Password changed"),
        h("p", { class: "lead" }, "You're signed in. The old recovery code no longer works; this is the new one. Keep it somewhere safe."),
        codeBox(r.recovery_code, "New recovery code"),
        h("button", { class: "btn primary wide", type: "button", onclick: () => render() }, "I've saved it, continue")));
    } catch (ex) {
      if (ex.status === 400) { pw.err.textContent = ex.message; pw.input.focus(); }
      else { codeErr.textContent = ex.status === 401 ? "That recovery code isn't right." : ex.message; code.focus(); }
      submit.disabled = false;
    }
  });
  main.replaceChildren(gateCard(
    h("h2", { class: "auth-title" }, "Reset the password"),
    h("p", { class: "lead" }, "Use the recovery code the installer showed when the server was set up. Lost it too? Run ", h("code", {}, "leftoff server reset-admin"), " on the server machine, inside its Docker container."),
    form,
    h("button", { class: "link-btn", type: "button", onclick: () => signInView() }, "Back to sign in")));
  code.focus();
}

// accountSetting and devicesSetting are Settings sections in server mode.
function accountSetting(setting) {
  const current = passwordField("current-password", "Current password", "current-password");
  const next = passwordField("next-password", "New password", "new-password", NEW_PASSWORD_HINT);
  const save = h("button", { class: "btn", type: "submit" }, "Change the password");
  const signOut = h("button", { class: "btn quiet", type: "button" }, "Sign out");
  const form = h("form", { class: "auth-form", novalidate: true }, current.el, next.el, h("div", { class: "hstack" }, save, signOut));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    current.err.textContent = next.err.textContent = "";
    save.disabled = true;
    try {
      await api("/password", { method: "POST", body: { current: current.input.value, new: next.input.value } });
      current.input.value = next.input.value = "";
      toast("Password changed. Other browsers were signed out.");
    } catch (ex) {
      if (ex.status === 400) next.err.textContent = ex.message;
      else current.err.textContent = ex.status === 403 ? "The current password isn't right." : ex.message;
    }
    save.disabled = false;
  });
  signOut.addEventListener("click", async () => {
    try { await api("/logout", { method: "POST", body: {} }); server.signed_in = false; render(); }
    catch (ex) { toast(ex.message, true); }
  });
  return setting("key", "Your login", "Signed in as admin. Changing the password signs out every other browser.", form);
}

function devicesSetting(setting, list) {
  let devices = list;
  const rows = h("div", { class: "grid", style: "gap: 8px" });
  const pairing = h("div", { class: "pairing", hidden: true });
  const add = h("button", { class: "btn", type: "button" }, icon("plus"), "Add a device");
  const draw = () => rows.replaceChildren(...(devices.length ? devices.map((d) => h("div", { class: "tool-row" },
    h("div", {}, h("span", { class: "name" }, d.name),
      h("span", { class: "where" }, `paired ${ago(d.created_at)} · ${d.last_seen_at ? "last seen " + ago(d.last_seen_at) : "never connected"}`)),
    h("button", { class: "btn quiet danger", type: "button", onclick: () => remove(d) }, "Remove")))
    : [h("p", { class: "status" }, "No devices. Add one to connect a computer.")]));
  async function remove(d) {
    if (!(await confirmDialog(`Remove ${d.name}?`, "It stops sending and reading memory at once. Its notes stay. To use it again, pair it with a new code.", "Remove device"))) return;
    try { await api("/devices/" + d.id, { method: "DELETE" }); devices = devices.filter((x) => x.id !== d.id); draw(); toast(`${d.name} was removed`); }
    catch (ex) { toast(ex.message, true); }
  }
  add.addEventListener("click", async () => {
    add.disabled = true;
    try {
      const p = await api("/devices/pairing", { method: "POST", body: {} });
      const left = h("p", { class: "status", role: "status" });
      const known = new Set(devices.map((d) => d.id));
      pairing.replaceChildren(
        h("p", {}, "Paste this code into the leftoff installer on the new computer (choose ", h("b", {}, "Server"), ")."),
        codeBox(p.pairing_code, "Pairing code"), left,
        h("button", { class: "btn quiet", type: "button", onclick: () => { pairing.hidden = true; pairing.replaceChildren(); add.disabled = false; } }, "Done"));
      pairing.hidden = false;
      countdown(left, p.expires_at, (t, s) => s ? `Works once, for ${t}.` : "This code has expired. Make a new one.");
      every(left, SERVER_POLL_MS, async () => {
        const fresh = (await api("/devices").catch(() => null))?.devices;
        const added = fresh?.find((d) => !known.has(d.id));
        if (!added) return;
        devices = fresh; draw();
        pairing.hidden = true; pairing.replaceChildren(); add.disabled = false;
        toast(`${added.name} is paired`);
      });
    } catch (ex) { toast(ex.message, true); add.disabled = false; }
  });
  draw();
  return setting("device", "Devices", "Computers that send their notes here and read their memory back", rows, pairing, h("div", { class: "hstack" }, add));
}


// ---------- feedback ----------
function toast(msg, bad) {
  const t = h("div", { class: "toast" + (bad ? " bad" : "") }, icon(bad ? "alert" : "check"), msg);
  $("#toasts").append(t);
  setTimeout(() => t.remove(), bad ? TOAST_ERROR_MS : TOAST_MS);
}
// extra, if given, is shown under the text (the caller reads it afterwards).
function confirmDialog(title, text, okLabel, extra) {
  const dlg = $("#confirm"), ok = $("#confirm-ok"), cancel = $("#confirm-cancel");
  $("#confirm-title").textContent = title;
  $("#confirm-text").textContent = text;
  $("#confirm-extra").replaceChildren(...(extra ? [extra] : []));
  ok.textContent = okLabel;
  return new Promise((resolve) => {
    const done = (v) => { dlg.close(); ok.onclick = cancel.onclick = dlg.oncancel = null; resolve(v); };
    ok.onclick = () => done(true);
    cancel.onclick = () => done(false);
    dlg.oncancel = (e) => { e.preventDefault(); done(false); };
    dlg.showModal();
    cancel.focus();
  });
}
async function copyText(text, what) {
  try { await navigator.clipboard.writeText(text); toast(what + " copied"); }
  catch (_) { toast("Couldn't copy. Select the text and copy it instead.", true); }
}
const loading = () => h("div", { class: "loading", "aria-label": "Loading" }, Array.from({ length: 6 }, () => h("div")));
function problem(err) {
  return h("div", { class: "problem", role: "alert" },
    h("h2", {}, "This page didn't load"),
    h("p", {}, err.message || String(err)),
    h("button", { class: "btn", type: "button", onclick: () => render() }, "Try again"));
}

const noteHref = (id) => `#/n/${id}`;
const projectHref = (key) => `#/p/${encodeURIComponent(key)}`;

// ---------- frame: sidebar, top bar ----------
let projectsCache = null;
async function loadProjects(force) {
  if (!projectsCache || force) projectsCache = (await api("/projects")).projects;
  drawTicker();
  return projectsCache;
}
function shortAgo(iso) {
  const m = Math.max(0, (Date.now() - new Date(iso)) / 60000);
  if (m < 1) return "now";
  if (m < 60) return Math.round(m) + "m";
  if (m < 1440) return Math.round(m / 60) + "h";
  if (m < 43200) return Math.round(m / 1440) + "d";
  return new Date(iso).toLocaleDateString(undefined, { month: "short", day: "numeric" });
}
function drawRail(activeKey) {
  const list = $("#project-list");
  if (!projectsCache) return;
  list.replaceChildren(...(projectsCache.length
    ? projectsCache.map((p) => h("li", {}, h("a", { href: projectHref(p.key), "aria-current": p.key === activeKey ? "page" : null, title: p.key },
        h("span", { class: "dot" + (Date.now() - new Date(p.last_at) < RECENT_MS ? " recent" : ""), "aria-hidden": "true" }),
        h("span", { class: "pname" }, p.name), h("span", { class: "when" }, shortAgo(p.last_at)))))
    : [h("li", { class: "side-empty" }, "None yet")]));
}
const sum = (list, k) => list.reduce((n, x) => n + (x[k] || 0), 0);
function drawTicker() {
  if (!projectsCache) return;
  const stat = (label, value) => h("div", {}, h("dt", {}, label), h("dd", {}, value));
  $("#ticker").replaceChildren(
    stat("Projects", projectsCache.length),
    stat("Sessions", sum(projectsCache, "sessions")),
    stat("Notes", sum(projectsCache, "notes")));
}
async function drawLive() {
  const live = $("#live");
  try {
    const hl = await api("/health");
    live.className = "live"; live.textContent = "Running";
    live.title = `leftoff ${hl.version} is recording`;
    $("#ver").textContent = "v" + hl.version;
  } catch (_) {
    live.className = "live off"; live.textContent = "Not running";
    live.title = "The dashboard can't reach leftoff. Start it with: leftoff serve";
  }
}
function setTitle(text) {
  $("#page-title").textContent = text;
  document.title = text + " · leftoff";
}

// ---------- building blocks ----------
function panelHead(iconName, title, sub, ...end) {
  return h("div", { class: "panel-head" },
    iconName ? h("span", { class: "ph-icon" }, icon(iconName)) : null,
    h("div", { class: "ph-txt" }, h("h2", {}, title), sub ? h("span", { class: "sub" }, sub) : null),
    end.length ? h("div", { class: "end" }, end) : null);
}
const stat = (label, value, cls = "") => h("div", { class: "stat" }, h("span", { class: "label" }, label), h("span", { class: ("v " + cls).trim() }, value));
const typePill = (t) => h("span", { class: "pill type", style: tc(t) }, TYPE_LABEL[t] || t);
function empty(iconName, title, text, ...action) {
  return h("div", { class: "empty" }, h("span", { class: "e-icon" }, icon(iconName)), h("h2", {}, title), text ? h("p", {}, text) : null, action);
}

// one note in a feed
function entry(n, { where = "", flat = false } = {}) {
  return h("a", { class: "row", href: noteHref(n.id), role: "option", "aria-selected": "false", style: tc(n.type) },
    h("span", { class: "glyph" }, icon(n.type, TYPE_LABEL[n.type] || n.type)),
    h("span", { class: "what" },
      rich(n.title, "span", "t"),
      n.excerpt ? rich(n.excerpt, "span", "x") : null,
      where ? h("span", { class: "meta" }, typePill(n.type), where,
        n.match === "meaning" ? h("span", { class: "pill meaning", title: "Found by meaning: this note doesn't contain all the words you searched for" }, "by meaning") : null) : null),
    h("span", { class: "time", title: fullTime(n.created_at) }, flat ? shortAgo(n.created_at) : clock(n.created_at)));
}
// appendByDay adds entries under day headings, continuing the last day.
function appendByDay(log, notes, state) {
  for (const n of notes) {
    const d = dayTitle(n.created_at);
    if (d !== state.day) {
      state.day = d;
      state.head = h("span", { class: "n" });
      state.count = 0;
      log.append(h("div", { class: "day" }, h("h3", {}, d), state.head));
    }
    state.count++;
    state.head.textContent = plural(state.count, "entry", "entries");
    log.append(entry(n));
  }
}
function listKeys(input, box) {
  input.addEventListener("keydown", (e) => {
    const items = [...box.querySelectorAll(".row")];
    if (!items.length) return;
    let i = items.findIndex((x) => x.getAttribute("aria-selected") === "true");
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      i = e.key === "ArrowDown" ? Math.min(items.length - 1, i + 1) : Math.max(0, i - 1);
      items.forEach((x, j) => x.setAttribute("aria-selected", String(j === i)));
      items[i].scrollIntoView({ block: "nearest" });
    } else if (e.key === "Enter" && i >= 0) {
      e.preventDefault();
      location.hash = items[i].getAttribute("href");
    }
  });
}

function firstRun() {
  return h("section", { class: "panel" }, empty("book", "Nothing to pick up yet",
    "Connect an AI tool and do some work. When the session ends, this page shows where it stopped, and the next session starts from there.",
    h("div", { class: "command" }, h("code", {}, "leftoff connect claude-code"),
      h("button", { class: "icon-btn", type: "button", "aria-label": "Copy the command", onclick: () => copyText("leftoff connect claude-code", "Command") }, icon("copy")))));
}

// the share of each note kind in a project
function mix(counts) {
  const kinds = TYPES.filter((t) => counts[t]);
  const total = kinds.reduce((n, t) => n + counts[t], 0);
  if (!total) return null;
  return h("div", { class: "mix" },
    h("span", { class: "label" }, "What's in it"),
    h("div", { class: "mix-bar", role: "img", "aria-label": kinds.map((t) => `${counts[t]} ${TYPE_PLURAL[t].toLowerCase()}`).join(", ") },
      kinds.map((t) => h("span", { style: `${tc(t)}; flex: ${counts[t]}` }))),
    h("div", { class: "mix-key", "aria-hidden": "true" }, kinds.map((t) => h("span", { style: tc(t) }, TYPE_PLURAL[t], h("b", {}, counts[t])))));
}

// ---------- views ----------
async function homeView() {
  const projects = await loadProjects(true);
  drawRail();
  setTitle("Overview");
  if (!projects.length) { main.replaceChildren(h("div", { class: "page" }, firstRun())); return; }

  const top = projects[0];
  const [detail, { results: recent }] = await Promise.all([
    api("/project?key=" + encodeURIComponent(top.key)).catch(() => null),
    api("/search?limit=" + ACTIVITY_SHOWN)]);
  // Everything in the hero comes from one tool's next-session text: the tool
  // that worked last, so the question, answer, tasks and files belong together.
  const lastTool = detail?.project.recent_sessions[0]?.tool;
  const preview = detail?.previews?.find((v) => v.text && v.tool === lastTool) || detail?.previews?.find((v) => v.text);
  const lines = preview?.text.split("\n") || [];
  const field = (label) => lines.filter((l) => l.startsWith(label + ": ")).map((l) => l.slice(label.length + 2));
  const asked = field("Asked").pop(); // up to three, oldest first
  const stopped = field("Stopped at")[0] || top.stopped_at;
  const tasks = field("Open tasks")[0]?.split("; ") || [];
  const editedLine = field("Edited")[0]?.match(/^(.*?)(?: \(\+(\d+) more\))?$/);
  const edited = editedLine ? editedLine[1].split(", ") : [];
  const editedMore = editedLine?.[2];
  const openTasks = preview ? tasks.length : top.open_tasks;

  const hero = h("section", { class: "panel hero", "aria-labelledby": "hero-title" },
    h("div", { class: "panel-body" },
      h("div", { class: "hero-top" },
        h("span", { class: "label", id: "hero-title" }, "Where you left off"),
        h("span", { class: "when", title: fullTime(top.last_at) }, ago(top.last_at))),
      h("a", { class: "hero-project", href: projectHref(top.key) }, top.name),
      asked ? h("p", { class: "muted small" }, "You asked: ", rich(asked)) : null,
      stopped ? rich(stopped, "p", "hero-said") : h("p", { class: "muted" }, "No finished turn recorded yet."),
      tasks.length ? h("div", { class: "hero-tasks" }, h("span", { class: "label" }, "Still to do"),
        h("ul", {}, tasks.map((t) => h("li", {}, rich(t))))) : null,
      edited.length ? h("div", { class: "hero-tasks" }, h("span", { class: "label" }, "Files it changed"),
        h("div", { class: "files" }, edited.map((f) => h("span", { class: "file", title: f }, icon("file"), f)),
          editedMore ? h("span", { class: "muted small" }, `and ${editedMore} more`) : null)) : null,
      h("a", { class: "btn hero-open", href: projectHref(top.key) }, "Open ", top.name),
      h("div", { class: "stats" },
        stat("Open tasks", openTasks, openTasks ? "brand" : ""),
        stat("Notes", top.notes),
        preview ? stat("Resume cost", `≈${preview.tokens} tokens`, "up") : stat("Tools", listText(top.tools)))));

  const activity = h("section", { class: "panel", "aria-labelledby": "act-title" },
    panelHead("activity", "Latest notes", "Across every project, newest first",
      h("a", { class: "btn quiet", href: "#/search" }, "Search all")),
    recent.length
      ? h("div", { class: "feed" }, recent.map((n) => entry(n, { flat: true, where: `${baseName(n.project)} · ${n.tool}` })))
      : empty("activity", "No notes yet", "They appear here as your agents work."));
  activity.querySelector("h2").id = "act-title";

  const cards = h("div", { class: "grid cards" }, projects.map((p) => h("a", { class: "panel card", href: projectHref(p.key) },
    panelHead("folder", p.name, h("bdi", {}, p.key), p.shared ? h("span", { class: "pill ok" }, "Shared") : null),
    p.stopped_at ? rich(p.stopped_at, "p", "said") : h("p", { class: "said muted" }, "No finished turn recorded yet."),
    h("div", { class: "stats" },
      stat("Last", shortAgo(p.last_at)),
      stat("Notes", p.notes),
      stat("Sessions", p.sessions),
      stat("Tasks", p.open_tasks, p.open_tasks ? "brand" : "")))));

  main.replaceChildren(h("div", { class: "page" },
    h("div", { class: "grid two" }, hero, activity),
    h("div", { class: "section-title" }, h("h2", {}, "Projects"), h("span", { class: "muted" }, plural(projects.length, "project", "projects"))),
    cards));
}

async function searchView(params) {
  let q = params.get("q") || "", type = params.get("type") || "", ctrl = null, timer = null;
  if (!TYPES.includes(type)) type = ""; // an old or mistyped link searches everything
  await loadProjects().catch(() => null);
  drawRail();
  setTitle("Search");
  const input = h("input", { type: "search", value: q, placeholder: "Search notes, files, errors, decisions", "aria-label": "Search your memory", autocomplete: "off", spellcheck: "false", "aria-controls": "results" });
  const clear = h("button", { class: "icon-btn", type: "button", "aria-label": "Clear the search", hidden: !q }, icon("x"));
  const filters = h("div", { class: "chips", role: "group", "aria-label": "Only show" });
  const count = h("span", { class: "sub" });
  const out = h("div", { id: "results", role: "listbox", "aria-label": "Results" });

  const sync = () => {
    const p = new URLSearchParams();
    if (q) p.set("q", q);
    if (type) p.set("type", type);
    history.replaceState(null, "", "#/search" + (p.toString() ? "?" + p : ""));
  };
  const pick = (t) => { type = t; sync(); drawFilters(); run(); };
  const drawFilters = () => filters.replaceChildren(
    h("button", { class: "chip", type: "button", "aria-pressed": String(!type), onclick: () => pick("") }, "Everything"),
    ...TYPES.map((t) => h("button", { class: "chip", type: "button", "aria-pressed": String(type === t), style: tc(t), onclick: () => pick(type === t ? "" : t) },
      h("span", { class: "glyph" }, icon(t)), TYPE_PLURAL[t])));

  async function run() {
    clear.hidden = !q;
    ctrl?.abort();
    ctrl = new AbortController();
    const p = new URLSearchParams({ limit: String(SEARCH_LIMIT) });
    if (q) p.set("q", q);
    if (type) p.set("type", type);
    try {
      const { results } = await api("/search?" + p, { signal: ctrl.signal });
      if (!results.length) {
        count.textContent = "";
        out.replaceChildren(empty("search", q ? `Nothing matches “${q}”` : `No ${(TYPE_PLURAL[type] || "notes").toLowerCase()} yet`,
          q ? "Try fewer words. File names, error messages and package names work too." : "They appear here as your agents work.",
          type ? h("button", { class: "btn", type: "button", onclick: () => pick("") }, "Search everything") : null));
        return;
      }
      count.textContent = q || type ? plural(results.length, "match", "matches") + (results.length === SEARCH_LIMIT ? `; showing the best ${SEARCH_LIMIT}` : "") : "Newest first";
      out.replaceChildren(h("div", { class: "feed" }, results.map((n) => entry(n, { flat: true, where: `${baseName(n.project)} · ${n.tool}` }))));
    } catch (e) { if (e.name !== "AbortError") out.replaceChildren(h("div", { class: "panel-body" }, problem(e))); }
  }
  input.addEventListener("input", () => { q = input.value; clearTimeout(timer); timer = setTimeout(() => { sync(); run(); }, SEARCH_DEBOUNCE_MS); });
  input.addEventListener("keydown", (e) => { if (e.key === "Escape") { input.value = q = ""; sync(); run(); } });
  clear.addEventListener("click", () => { input.value = q = ""; sync(); run(); input.focus(); });
  listKeys(input, out);
  drawFilters();
  const results = h("section", { class: "panel", "aria-label": "Results" }, panelHead("list", "Results", null, count), out);
  main.replaceChildren(h("div", { class: "page" },
    h("label", { class: "searchbox" }, icon("search"), input, clear),
    filters, results));
  input.focus();
  run();
}

// readout turns the literal next-session text into labelled rows; the raw
// text stays one click away.
function readout(text) {
  const dl = h("dl", { class: "readout" });
  const rows = new Map();
  const add = (label, node) => { if (!rows.has(label)) rows.set(label, []); rows.get(label).push(node); };
  let inFiles = false;
  for (const line of text.split("\n")) {
    if (!line.trim()) { inFiles = false; continue; }
    if (line === "Key files in this project:") { inFiles = true; continue; }
    if (inFiles && line.startsWith("- ")) {
      const [path, desc] = line.slice(2).split(" — ");
      add("Key files", h("li", {}, path, desc ? h("span", {}, " — " + desc) : null));
      continue;
    }
    if (line.startsWith("leftoff memory")) continue; // header, shown above the readout
    if (line.startsWith("Details: ")) continue;       // an instruction for the agent
    const note = line.match(/^#(\d+) ([a-z]+): (.*)$/);
    if (note) {
      add("Notes", h("li", {}, h("a", { href: noteHref(note[1]) }, rich(note[3])), h("span", { class: "muted" }, ", " + (TYPE_LABEL[note[2]] || note[2]).toLowerCase())));
      continue;
    }
    const m = line.match(/^(Asked|Stopped at|Open tasks|Still failing|Edited|Uncommitted): (.*)$/);
    if (!m) { add("Other", h("li", {}, line)); continue; }
    const label = m[1];
    if (m[1] === "Open tasks") m[2].split("; ").forEach((t) => add(label, h("li", {}, t)));
    else add(label, h("li", {}, rich(m[2])));
  }
  for (const [label, items] of rows) {
    dl.append(h("dt", { class: "label" }, label), h("dd", {}, h("ul", { class: label === "Key files" ? "files" : "" }, items)));
  }
  return dl;
}

async function projectView(key, params = new URLSearchParams()) {
  // the code map answers only where code is read (not on a leftoff server); the memory page doesn't wait for it
  const hasCode = api("/code/status?project=" + encodeURIComponent(key)).then(() => true, () => false);
  const [{ project: p, previews }] = await Promise.all([api("/project?key=" + encodeURIComponent(key)), loadProjects().catch(() => null)]);
  drawRail(p.key);
  setTitle(p.name);
  const codeView = params.get("view") === "code" && await hasCode;
  // Memory | Code: the project's memory as before, or its code map; shown once the code map answers
  const viewSwitch = h("div", { class: "seg view-switch", role: "tablist", "aria-label": "Project view", hidden: !codeView },
    h("a", { role: "tab", href: projectHref(p.key), "aria-selected": String(!codeView) }, icon("book"), "Memory"),
    h("a", { role: "tab", href: projectHref(p.key) + "?view=code", "aria-selected": String(codeView) }, icon("code"), "Code"));
  if (!codeView) hasCode.then((ok) => { viewSwitch.hidden = !ok; });
  let type = "", tab = 0, raw = false;

  const sw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(p.shared), "aria-labelledby": "share-label", "aria-describedby": "share-help" });
  sw.addEventListener("click", async () => {
    const next = sw.getAttribute("aria-checked") !== "true";
    sw.disabled = true;
    try {
      await api("/project", { method: "PATCH", body: { key: p.key, shared: next } });
      toast(next ? "Memory is shared between tools" : "Each tool keeps its own memory");
      render();
    } catch (e) { toast(e.message, true); sw.disabled = false; }
  });

  async function removeProject() {
    const keep = h("input", { type: "checkbox", id: "keep-private" });
    const option = h("label", { class: "check", for: "keep-private" }, keep,
      h("span", {}, h("strong", {}, "Also keep this folder private"), h("span", { class: "muted" }, "Nothing new is recorded here. Without this, the next session in this folder starts a fresh memory.")));
    const what = [plural(p.notes, "note", "notes"), plural(p.sessions, "session", "sessions")].join(" and ");
    if (!(await confirmDialog(`Delete ${p.name}?`, `Its ${what} leave your memory for good. Older snapshots of the database still hold them.`, "Delete project", option))) return;
    try {
      await api("/project?key=" + encodeURIComponent(p.key) + (keep.checked ? "&private=1" : ""), { method: "DELETE" });
      projectsCache = null;
      toast(keep.checked ? "Project deleted; the folder is private" : "Project deleted");
      location.hash = "#/";
    } catch (e) { toast(e.message, true); }
  }

  const head = h("section", { class: "panel project-head", "aria-label": "Project" },
    h("div", { class: "panel-body" },
      h("div", { class: "top" },
        h("div", {}, h("span", { class: "path" }, p.key),
          h("div", { class: "tools" }, p.tools.map((t) => h("span", { class: "pill" }, t)))),
        h("div", { class: "hstack" },
          h("a", { class: "btn", href: "#/graph?project=" + encodeURIComponent(p.key) + "&days=0" }, icon("graph"), "Graph"),
          h("div", { class: "share" },
            h("div", { class: "txt" }, h("strong", { id: "share-label" }, "Share between tools"),
              h("span", { id: "share-help" }, p.shared ? "Every tool reads this project's memory" : "Each tool reads only its own")),
            sw),
          h("button", { class: "btn quiet danger", type: "button", onclick: removeProject }, icon("trash"), "Delete"))),
      h("div", { class: "stats" },
        stat("Last active", ago(p.last_at)),
        stat("Notes", p.notes),
        stat("Sessions", p.sessions),
        stat("Open tasks", p.open_tasks, p.open_tasks ? "brand" : "")),
      mix(p.type_counts)));

  if (codeView) {
    const codeBox = h("div", { class: "code-view-box" }, loading());
    main.replaceChildren(h("div", { class: "page" }, head, viewSwitch, codeBox));
    await (await import("./code.js")).mount(codeCtx, p.key, codeBox);
    return;
  }

  // what the next session is told
  const sheetBody = h("div", { class: "panel-body" });
  const tokens = h("span", { class: "tokens" });
  const since = h("span", { class: "sub" });
  const rawBtn = h("button", { class: "btn quiet", type: "button" });
  const tabs = h("div", { class: "seg", role: "tablist", "aria-label": "Which tool" });
  const drawSheet = () => {
    const v = previews[tab];
    [...tabs.children].forEach((b, i) => b.setAttribute("aria-selected", String(i === tab)));
    tokens.replaceChildren(...(v.text ? [h("b", {}, "≈" + v.tokens), h("span", {}, "tokens")] : [h("span", {}, "Nothing yet")]));
    tokens.title = `${v.chars} characters; tokens are estimated as characters ÷ 4`;
    const header = (v.text.split("\n").find((l) => l.startsWith("leftoff memory")) || "").match(/last session (.+?)(?: in (.+))?$/);
    since.textContent = header ? `From the session ${header[1]}${header[2] ? " in " + header[2] : ""}` : "Read when a new session starts";
    rawBtn.textContent = raw ? "Show as a summary" : "Show the exact text";
    sheetBody.replaceChildren(!v.text
      ? h("p", { class: "muted" }, "After a session with some work in it, this is what the next session starts with.")
      : raw ? h("pre", { class: "raw", tabindex: "0" }, v.text) : readout(v.text));
  };
  previews.forEach((v, i) => tabs.append(h("button", { type: "button", role: "tab", onclick: () => { tab = i; drawSheet(); } }, v.tool)));
  rawBtn.addEventListener("click", () => { raw = !raw; drawSheet(); });
  const sheetHead = panelHead("book", "What the next session is told", null, previews.length > 1 ? tabs : null, tokens);
  sheetHead.querySelector(".ph-txt").append(since);
  sheetHead.querySelector("h2").id = "next-title";

  // sessions
  const sessions = h("section", { class: "panel", "aria-labelledby": "sessions-title" },
    panelHead("clock", "Sessions", plural(p.sessions, "session", "sessions") + " in total"),
    p.recent_sessions.length
      ? h("ul", { class: "sessions" }, p.recent_sessions.map((s) => h("li", { class: "srow" },
          h("span", { class: "tool" }, s.tool, s.ended ? null : h("span", { class: "pill ok" }, "Open")),
          h("span", { class: "prompts" }, plural(s.prompts, "prompt", "prompts")),
          h("span", { class: "span", title: `${fullTime(s.started_at)} – ${fullTime(s.last_at)}` }, `started ${ago(s.started_at)}, last ${ago(s.last_at)}`))))
      : empty("clock", "No sessions yet", null));
  sessions.querySelector("h2").id = "sessions-title";

  // the log
  const log = h("div", { class: "feed" });
  const more = h("button", { class: "btn", type: "button" }, "Show older entries");
  const moreBox = h("div", { class: "feed-foot" }, more);
  const filters = h("div", { class: "chips", role: "group", "aria-label": "Only show" });
  const drawFilters = () => filters.replaceChildren(
    h("button", { class: "chip", type: "button", "aria-pressed": String(!type), onclick: () => { type = ""; drawFilters(); loadLog(); } }, "Everything", h("span", { class: "count" }, p.notes)),
    ...TYPES.filter((t) => p.type_counts[t]).map((t) => h("button", { class: "chip", type: "button", "aria-pressed": String(type === t), style: tc(t), onclick: () => { type = t; drawFilters(); loadLog(); } },
      h("span", { class: "glyph" }, icon(t)), TYPE_PLURAL[t], h("span", { class: "count" }, p.type_counts[t]))));
  let offset = 0, state = {}, gen = 0;
  async function page() {
    const mine = gen; // a newer loadLog() makes this request's results stale
    more.disabled = true;
    const q = new URLSearchParams({ project: p.key, limit: String(PAGE_SIZE), offset: String(offset) });
    if (type) q.set("type", type);
    try {
      const { results } = await api("/search?" + q);
      if (mine !== gen) return;
      if (!results.length && offset === 0) { log.replaceChildren(empty("list", "No entries yet", "Notes from this project's sessions show up here.")); moreBox.hidden = true; return; }
      appendByDay(log, results, state);
      offset += results.length;
      moreBox.hidden = results.length < PAGE_SIZE;
      more.disabled = false;
    } catch (e) { if (mine === gen) log.replaceChildren(h("div", { class: "panel-body" }, problem(e))); }
  }
  function loadLog() { gen++; offset = 0; state = {}; log.replaceChildren(); page(); }
  more.addEventListener("click", page);
  const logHead = panelHead("list", "Log", "Everything leftoff noted here, by day");
  logHead.querySelector("h2").id = "log-title";

  main.replaceChildren(h("div", { class: "page" },
    head,
    viewSwitch,
    h("div", { class: previews.length ? "grid split" : "grid" },
      previews.length ? h("section", { class: "panel", "aria-labelledby": "next-title" }, sheetHead, sheetBody,
        h("div", { class: "sheet-foot" }, rawBtn,
          h("button", { class: "btn quiet", type: "button", onclick: () => copyText(previews[tab].text, "Text") }, icon("copy"), "Copy the text"))) : null,
      sessions),
    h("section", { class: "panel", "aria-labelledby": "log-title" }, logHead,
      h("div", { class: "panel-body chips-row" }, filters), log, moreBox)));
  if (previews.length) drawSheet();
  drawFilters();
  loadLog();
}

async function noteView(id) {
  const n = await api("/notes/" + id);
  await loadProjects().catch(() => null);
  drawRail(n.project);
  setTitle("Note #" + n.id);
  const view = h("div", { class: "page" });

  const read = () => view.replaceChildren(
    h("a", { class: "back", href: projectHref(n.project) }, icon("back"), baseName(n.project)),
    h("article", { class: "panel note" }, h("div", { class: "panel-body" },
      h("div", { class: "note-top" },
        typePill(n.type),
        h("div", { class: "hstack" },
          h("button", { class: "btn quiet", type: "button", onclick: edit }, "Edit"),
          h("button", { class: "btn quiet danger", type: "button", onclick: remove }, "Delete"))),
      rich(n.title, "h2", "note-title"),
      n.body ? rich(n.body, "div", "note-body") : null,
      n.files.length ? h("div", { class: "files", "aria-label": "Files" }, n.files.map((f) => h("span", { class: "file", title: f }, icon("file"), f))) : null,
      h("dl", { class: "stats" },
        h("div", { class: "stat" }, h("dt", { class: "label" }, "Project"), h("dd", { class: "v" }, h("a", { href: projectHref(n.project) }, baseName(n.project)))),
        h("div", { class: "stat" }, h("dt", { class: "label" }, "Written by"), h("dd", { class: "v" }, n.tool)),
        h("div", { class: "stat" }, h("dt", { class: "label" }, "Saved"), h("dd", { class: "v" }, fullTime(n.created_at))),
        n.updated_at !== n.created_at ? h("div", { class: "stat" }, h("dt", { class: "label" }, "Edited"), h("dd", { class: "v" }, fullTime(n.updated_at))) : null,
        h("div", { class: "stat" }, h("dt", { class: "label" }, "Came from"), h("dd", { class: "v" }, SOURCE_LABEL[n.source] || n.source)),
        h("div", { class: "stat" }, h("dt", { class: "label" }, "Reference"), h("dd", { class: "v" }, h("code", {}, "#" + n.id)))))));

  function edit() {
    const title = h("input", { class: "input", value: n.title, maxlength: "80", "aria-describedby": "title-hint" });
    const count = h("span", { class: "hint", id: "title-hint" });
    const err = h("span", { class: "err", role: "alert" });
    const upd = () => { count.textContent = `${[...title.value].length} of 80 characters`; };
    title.addEventListener("input", upd); upd();
    const type = h("select", { class: "input" }, TYPES.map((t) => h("option", { value: t, selected: t === n.type }, TYPE_LABEL[t])));
    const body = h("textarea", { class: "input", rows: "9" }); body.value = n.body;
    const files = h("textarea", { class: "input mono", rows: "3", "aria-describedby": "files-hint" }); files.value = n.files.join("\n");
    const save = h("button", { class: "btn primary", type: "submit" }, "Save note");
    const form = h("form", { class: "form", novalidate: true },
      h("label", { class: "field" }, "Title", title, count, err),
      h("label", { class: "field" }, "Kind", type),
      h("label", { class: "field" }, "Details", body),
      h("label", { class: "field" }, "Files", files, h("span", { class: "hint", id: "files-hint" }, "One path per line")),
      h("div", { class: "form-actions" }, save, h("button", { class: "btn quiet", type: "button", onclick: read }, "Cancel")));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!title.value.trim()) { err.textContent = "Give the note a title."; title.focus(); return; }
      err.textContent = ""; save.disabled = true;
      try {
        Object.assign(n, await api("/notes/" + n.id, { method: "PATCH", body: {
          title: title.value.trim(), type: type.value, body: body.value,
          files: files.value.split("\n").map((s) => s.trim()).filter(Boolean) } }));
        toast("Note saved"); read();
      } catch (ex) { err.textContent = ex.message; save.disabled = false; }
    });
    view.replaceChildren(
      h("a", { class: "back", href: noteHref(n.id), onclick: (e) => { e.preventDefault(); read(); } }, icon("back"), "Back to the note"),
      h("section", { class: "panel" }, panelHead("change", "Edit note", "Changes apply to every tool that reads this note"), h("div", { class: "panel-body" }, form)));
    title.focus();
  }
  async function remove() {
    if (!(await confirmDialog("Delete this note?", `“${n.title}” leaves your memory for good. Older snapshots of the database still hold it.`, "Delete note"))) return;
    try { await api("/notes/" + n.id, { method: "DELETE" }); toast("Note deleted"); location.hash = projectHref(n.project); }
    catch (e) { toast(e.message, true); }
  }
  read();
  main.replaceChildren(view);
}

async function settingsView() {
  let [prefs, snaps, { tools }, health, meaning, devices] = await Promise.all([api("/settings"), api("/snapshots"), api("/tools"), api("/health"), api("/meaning").catch(() => null),
    server ? api("/devices") : null, loadProjects().catch(() => null)]);
  drawRail();
  setTitle("Settings");
  const warning = prefs.warning; delete prefs.warning;
  async function savePrefs(next, msg) {
    try { prefs = await api("/settings", { method: "PUT", body: next }); delete prefs.warning; toast(msg); return true; }
    catch (e) { toast(e.message, true); return false; }
  }
  const setting = (iconName, title, about, ...control) => h("section", { class: "panel setting" },
    panelHead(iconName, title, about), h("div", { class: "panel-body" }, control));

  const lineSw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(!prefs.hide_saved_line), "aria-labelledby": "line-label" });
  lineSw.addEventListener("click", async () => {
    const show = lineSw.getAttribute("aria-checked") !== "true";
    if (await savePrefs({ ...prefs, hide_saved_line: !show }, show ? "leftoff's lines are back" : "leftoff's lines are hidden")) lineSw.setAttribute("aria-checked", String(show));
  });

  const meaningSw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(!prefs.meaning_search_off), "aria-labelledby": "meaning-label" });
  const meaningState = h("p", { class: "status", role: "status" });
  const retryBtn = h("button", { class: "btn", type: "button", hidden: true }, "Try again");
  retryBtn.addEventListener("click", async () => {
    retryBtn.disabled = true;
    try {
      meaning = await api("/meaning/retry", { method: "POST", body: {} });
      toast(meaning.error ? "The model still doesn't load" : "Search by meaning works again", !!meaning.error);
    } catch (e) { toast(e.message, true); }
    retryBtn.disabled = false;
    drawMeaning();
  });
  const drawMeaning = () => {
    const failed = !prefs.meaning_search_off && meaning && meaning.error;
    meaningState.className = "status" + (failed ? " bad" : "");
    retryBtn.hidden = !failed;
    meaningState.textContent = prefs.meaning_search_off
      ? "Off: searches match your words only."
      : !meaning ? "On. The indexing status couldn't be read just now."
      : failed ? `Not working: the search model didn't load (${meaning.error}). Searches use your words only until it does. leftoff repairs the model's files and tries again by itself within a minute, or try now.`
      : `${meaning.indexed} of ${plural(meaning.total, "note", "notes")} indexed. The model is built into leftoff; nothing is downloaded or sent anywhere.`;
  };
  meaningSw.addEventListener("click", async () => {
    const on = meaningSw.getAttribute("aria-checked") !== "true";
    if (await savePrefs({ ...prefs, meaning_search_off: !on }, on ? "Search by meaning is on" : "Search by meaning is off")) {
      meaningSw.setAttribute("aria-checked", String(on));
      meaning = await api("/meaning").catch(() => null);
      drawMeaning();
    }
  });
  drawMeaning();

  const folders = h("div", { class: "grid", style: "gap: 8px" });
  const drawFolders = () => folders.replaceChildren(...(prefs.ignored_projects.length
    ? prefs.ignored_projects.map((f) => h("div", { class: "folder" },
        h("code", { title: f }, f),
        h("button", { class: "btn quiet", type: "button", "aria-label": `Stop keeping ${f} private`, onclick: async () => {
          if (await savePrefs({ ...prefs, ignored_projects: prefs.ignored_projects.filter((x) => x !== f) }, "Sessions there will be recorded again")) drawFolders();
        } }, "Remove")))
    : [h("p", { class: "status" }, "No private folders. Every project is recorded.")]));
  const folderIn = h("input", { class: "input mono", placeholder: "/home/you/client-project", "aria-label": "Folder to keep private", "aria-describedby": "folder-err" });
  const folderErr = h("span", { class: "field" }, h("span", { class: "err", id: "folder-err", role: "alert" }));
  const folderForm = h("form", { class: "folder-form" }, folderIn, h("button", { class: "btn", type: "submit" }, "Keep private"));
  folderForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    const v = folderIn.value.trim(), err = folderErr.firstChild;
    if (!v) { err.textContent = "Enter the full path of a folder."; return; }
    if (!v.startsWith("/") && !/^[A-Za-z]:[\\/]/.test(v)) { err.textContent = `“${v}” isn't a full path. Start it with / (or a drive letter on Windows).`; return; }
    err.textContent = "";
    try {
      prefs = await api("/settings", { method: "PUT", body: { ...prefs, ignored_projects: [...prefs.ignored_projects, v] } }); delete prefs.warning;
      folderIn.value = ""; toast("Folder kept private"); drawFolders();
    } catch (ex) { err.textContent = ex.message; }
  });

  const snapState = h("p", { class: "status" });
  const snapList = h("ul", { class: "snaps" });
  const drawSnaps = () => {
    const list = snaps.snapshots;
    snapState.textContent = list.length ? `Last snapshot ${ago(list[0].time)}. ${plural(list.length, "snapshot is", "snapshots are")} kept.` : "No snapshots yet.";
    snapList.replaceChildren(...list.slice(0, SNAPSHOTS_SHOWN).map((s) => h("li", { title: s.path }, h("span", {}, fullTime(s.time)), h("span", {}, bytes(s.size)))));
  };
  const snapBtn = h("button", { class: "btn", type: "button" }, "Take a snapshot");
  snapBtn.addEventListener("click", async () => {
    snapBtn.disabled = true;
    try { await api("/snapshots", { method: "POST", body: {} }); snaps = await api("/snapshots"); drawSnaps(); toast("Snapshot taken and checked"); }
    catch (e) { toast(e.message, true); }
    snapBtn.disabled = false;
  });
  const checkOut = h("p", { class: "status", role: "status" });
  const checkBtn = h("button", { class: "btn", type: "button" }, "Check the database");
  checkBtn.addEventListener("click", async () => {
    checkBtn.disabled = true; checkOut.className = "status"; checkOut.textContent = "Checking…";
    try {
      const r = await api("/check", { method: "POST", body: {} });
      checkOut.className = "status " + (r.ok ? "good" : "bad");
      checkOut.textContent = r.ok ? "The database passed the full consistency check." : "Problem found: " + r.details;
    } catch (e) { checkOut.className = "status bad"; checkOut.textContent = e.message; }
    checkBtn.disabled = false;
  });
  const rec = snaps.recovery;

  main.replaceChildren(h("div", { class: "page" },
    warning ? h("div", { class: "notice" }, icon("alert"), h("p", {}, warning)) : null,
    h("div", { class: "grid two-even" },
      server ? devicesSetting(setting, devices.devices) : null,
      server ? accountSetting(setting) : null,
      server ? null : setting("plug", "Connected tools", "Tools that record here and read their memory back",
        tools.map((t) => h("div", { class: "tool-row" },
          h("div", {}, h("span", { class: "name" }, t.name), h("span", { class: "where" }, t.connected ? t.where : "Not connected. Run " + t.connect)),
          t.connected ? h("span", { class: "pill ok" }, "Connected") : h("button", { class: "btn", type: "button", onclick: () => copyText(t.connect, "Command") }, "Copy the command")))),
      server ? null : setting("line", "leftoff's short lines", "Where you left off when a session starts, and what was saved after each task (Claude Code and Copilot)",
        h("div", { class: "hstack" }, lineSw, h("span", { id: "line-label" }, "Show them"))),
      setting("search", "Search by meaning", "Also finds notes that say the same thing in other words; weak matches are never shown",
        h("div", { class: "hstack" }, meaningSw, h("span", { id: "meaning-label" }, "Search by meaning")), meaningState, retryBtn),
      setting("lock", "Private folders", "Nothing from sessions in these folders, or inside them, is recorded or shown to an AI",
        folders, folderForm, folderErr),
      setting("shield", "Data safety", "Notes are on disk before leftoff confirms them; a damaged database restores itself",
        rec.happened ? h("div", { class: "notice" }, icon("alert"), h("p", {},
          `The database was repaired ${ago(rec.at)}. `,
          rec.restored_from ? "It came back from a snapshot and later events were replayed. " : "No usable snapshot existed, so it started empty. ",
          "The damaged files are kept in ", h("code", {}, rec.quarantined_to), ".")) : null,
        snapState, h("div", { class: "hstack" }, snapBtn, checkBtn), checkOut, snapList)),
    h("p", { class: "foot-note" }, `leftoff ${health.version} · running since ${fullTime(new Date(Date.now() - health.uptime_seconds * 1000).toISOString())} · changes are saved as you make them`)));
  drawFolders();
  drawSnaps();
}

// helpers the graph page (graph.js, loaded on demand) builds with
const codeCtx = { h, icon, api, empty, panelHead, ago, fullTime, plural, toast };
const graphCtx = { h, icon, api, main, setTitle, typePill, empty, problem, projectHref, noteHref, baseName, ago, fullTime, plural, TYPE_LABEL,
  loadProjects: async () => { const p = await loadProjects(); drawRail(); return p; } };

// ---------- router ----------
async function render() {
  const raw = location.hash.slice(1) || "/";
  const [path, query] = raw.split("?");
  const params = new URLSearchParams(query || "");
  const nav = { "/settings": "settings", "/search": "search", "/graph": "graph", "/": "home", "": "home" }[path] || "";
  document.querySelectorAll("[data-nav]").forEach((a) => a.removeAttribute("aria-current"));
  if (nav) document.querySelector(`[data-nav="${nav}"]`)?.setAttribute("aria-current", "page");
  $("#side").classList.remove("open");
  $("#menu").setAttribute("aria-expanded", "false");
  main.replaceChildren(loading());
  try {
    if (server === undefined) await loadServer();
  } catch (e) { main.replaceChildren(problem(e)); return; }
  const gate = server && (!server.claimed || !server.signed_in);
  document.body.classList.toggle("gate", !!gate);
  if (gate) {
    if (server.claimed) signInView(); else setupView();
    main.focus({ preventScroll: true });
    return;
  }
  projectsCache = null; // counts, the sidebar and the running badge stay current
  drawLive();
  try {
    if (path === "/" || path === "") await homeView();
    else if (path === "/search") { await searchView(params); return; }
    else if (path.startsWith("/p/")) await projectView(decodeURIComponent(path.slice(3)), params);
    else if (path.startsWith("/n/")) await noteView(path.slice(3));
    else if (path === "/settings") await settingsView();
    else if (path === "/graph") await (await import("./graph.js")).mount(graphCtx, params);
    else {
      setTitle("Not found");
      main.replaceChildren(h("div", { class: "page" }, h("section", { class: "panel" },
        empty("alert", "There's no page here", "The link may be old.", h("a", { class: "btn", href: "#/" }, "Go to the overview")))));
    }
    main.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  } catch (e) { main.replaceChildren(problem(e)); }
}
window.addEventListener("hashchange", render);

// "/" opens search from anywhere
document.addEventListener("keydown", (e) => {
  if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey) return;
  const tag = document.activeElement?.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
  e.preventDefault();
  const s = main.querySelector('input[type="search"]');
  if (s) s.focus(); else location.hash = "#/search";
});

// narrow screens: the sidebar folds into a menu
$("#menu").addEventListener("click", () => {
  const open = !$("#side").classList.contains("open");
  $("#side").classList.toggle("open", open);
  $("#menu").setAttribute("aria-expanded", String(open));
});

// theme: dark unless the light theme was chosen
const themeBtn = $("#theme");
const effectiveTheme = () => document.documentElement.dataset.theme === "light" ? "light" : "dark";
function drawTheme() {
  const t = effectiveTheme();
  themeBtn.replaceChildren(icon(t === "dark" ? "sun" : "moon"), t === "dark" ? "Light theme" : "Dark theme");
  themeBtn.setAttribute("aria-label", t === "dark" ? "Use the light theme" : "Use the dark theme");
}
themeBtn.addEventListener("click", () => {
  const next = effectiveTheme() === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem("leftoff-theme", next); } catch (_) { /* not remembered; fine */ }
  drawTheme();
});
drawTheme();
render();
setInterval(() => fetch("/api/v1/health", { cache: "no-store" }).catch(() => { /* next one tries again */ }), KEEPALIVE_MS);
