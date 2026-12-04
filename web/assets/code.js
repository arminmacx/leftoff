// leftoff code view: one project's code map. Find a function, method or
// type; see what calls it and what it calls, drawn as a 3D call stack:
// three glass layers, its callers on the top one, the chosen definition in
// the middle, what it calls on the bottom one. A call runs down the stack as
// light: it reaches the definition, which ripples its layer, and its own
// calls go on to the layer below. The names stand in two columns beside the
// stack (on a phone, in lists under it), each with a line to its block, so a
// long name never covers another. The stack sways; drag to turn it, click a
// block or a name to follow it there. Plain 2D canvas with our own 3D
// projection (no WebGL, missing in many VMs). Loaded only when the Code view
// opens. Text from the API is inserted as text, never as HTML.

const MOTION_KEY = "leftoff-graph-motion"; // the memory graph's Animation switch: one setting for both
const SIDE_MAX = 7;          // blocks on the callers' and the calls' layer; the rest are counted in one more name
const OUTSIDE_SHOWN = 16;    // library calls named under the board; the rest are "…"
const SEARCH_WAIT = 150;     // ms of typing before a search
const STATUS_EVERY = 2000;   // ms between checks while the first read runs
// the stack, in world units (the view scales them to fit)
const LAYER_GAP = 140;       // between two layers
const ARC_GAP = 84;          // between two blocks on a layer's arc (callers on the left half, calls on the right)
const ARC_MIN = 72;          // the smallest arc
const ARC_EDGE = 0.35;       // radians each arc stops short of the back and the front
const PLANE_PAD = 46;        // a layer reaches this far past its arc
const CORE_A = 32, CORE_B = 26; // the definition's block: half its width, half its height
const BLOCK_A = 19, BLOCK_B = 12; // the other blocks
const CAMERA = 4;            // camera distance in stack radii; smaller means stronger perspective
const FIT = 1;               // share of the board the stack may fill
// the board in CSS pixels
const BOARD_RATIO = 0.62, BOARD_MIN = 330, BOARD_MAX = 520; // its height beside the columns: a share of its width, within these
const COLS_FROM = 680;       // from this width the names stand in columns beside the stack; below it, in lists under it
const COL_MAX = 210, COL_SHARE = 0.25; // a column's width: at most this, and at most this share of the board
const COL_GAP = 14;          // between a column and the stack
const STACK_RATIO = 0.85, STACK_MIN = 260, STACK_MAX = 380; // the stack's height above the lists, on a narrow board
const ROW_H = 42, ROW_GAP = 6; // one name's row, and the space under it
const HEAD_H = 24;           // a column's or a list's heading
const LIST_GAP = 14;         // between the two lists
const EDGE = 12;             // the board's margin
const LEADER_STUB = 10;      // a name's line leaves its row straight for this many pixels
// turning
const START_YAW = 0, START_PITCH = 0.62;  // radians: the view it opens with
const PITCH_MIN = 0.25, PITCH_MAX = 1.15; // how far it may tip
const SWAY = 0.3, SWAY_S = 16; // it sways this many radians each way, once every this many seconds (not while the pointer is on it)
const DRAG_TURN = 0.006;     // radians per pixel dragged
const DRAG_TOLERANCE = 4;    // pixels a press may move and still count as a click
// motion: one round of calls through the stack, in seconds
const BEAM_S = 1.15;         // a call's light from one layer to the next
const STAGGER_S = 0.11;      // between the calls of one layer
const RUN_S = 0.3;           // the definition "runs" between taking a call and making its own
const FLASH_S = 0.45;        // a block glows this long when a call reaches it
const RIPPLE_S = 1.3;        // the ripple across the definition's layer
const REST_S = 0.7;          // quiet before the next round
const TRAIL = 0.22;          // share of a beam the light's tail covers
const GROW_MS = 650, GROW_STAGGER_MS = 45; // blocks rising when a definition opens
const MOVE_MS = 850;         // blocks flying to their new layers when a block is followed
const FOG_FAR = 0.38;        // brightness of the farthest blocks
const KINDS = [["all", "All"], ["function", "Functions"], ["method", "Methods"], ["types", "Types"], ["const", "Constants"]];
const TYPE_KINDS = ["struct", "interface", "type", "class", "enum", "trait"];
const VALUE_KINDS = ["const", "var"]; // the Constants chip (a Python constant is a module variable); their reads aren't recorded
const KIND_MARK = { function: "fn", method: "m", struct: "S", interface: "I", type: "T", class: "C", enum: "E", trait: "Tr", const: "c", var: "v" };

const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const easeInOut = (t) => (t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2);
const easeOutBack = (t) => 1 + 2.2 * Math.pow(t - 1, 3) + 1.2 * Math.pow(t - 1, 2);
const TAU = Math.PI * 2;
// a block's corners (as signs) and faces (corner indices, outward normal)
const CORNERS = [[-1, -1, -1], [1, -1, -1], [1, -1, 1], [-1, -1, 1], [-1, 1, -1], [1, 1, -1], [1, 1, 1], [-1, 1, 1]];
const FACES = [[[4, 5, 6, 7], [0, 1, 0]], [[0, 1, 2, 3], [0, -1, 0]], [[0, 1, 5, 4], [0, 0, -1]], [[1, 2, 6, 5], [1, 0, 0]], [[2, 3, 7, 6], [0, 0, 1]], [[3, 0, 4, 7], [-1, 0, 0]]];

export async function mount(ctx, project, box) {
  const { h, icon, api, empty, panelHead, ago, fullTime, plural } = ctx;
  const q = (path, extra = "") => `/code/${path}?project=${encodeURIComponent(project)}${extra}`;
  let gone = false; // the view was left: stop polling and drawing
  const alive = () => !gone && box.isConnected;
  const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;
  let motionOn = !reduceMotion;
  try { const saved = localStorage.getItem(MOTION_KEY); if (saved === "on" || saved === "off") motionOn = saved === "on"; } catch (_) { /* not remembered */ }

  // ----- before the map is ready -----
  // poll checks again later; a failed check (the helper restarting) is checked again too
  function poll() { setTimeout(() => { if (alive()) start().catch(poll); }, STATUS_EVERY); }
  async function status() {
    const st = await api(q("status"));
    if (st.private) {
      box.replaceChildren(h("section", { class: "panel" }, empty("lock", "This folder is private", "leftoff doesn't read its code.")));
      return null;
    }
    if (st.state !== "ready" && !st.files) {
      const what = st.state === "indexing" && st.total ? `Reading the code: ${st.done} of ${st.total} files.` : "It starts with the next AI session in this folder, in the background.";
      box.replaceChildren(h("section", { class: "panel" }, empty("code", "The code map isn't ready yet", what)));
      poll();
      return null;
    }
    return st;
  }

  // ----- the view -----
  const input = h("input", { type: "search", id: "code-q", placeholder: "Find a function, method or type", autocomplete: "off", "aria-label": "Find code" });
  const chips = h("div", { class: "chips", role: "group", "aria-label": "Only show" });
  const listHead = h("div", { class: "code-list-head" });
  const list = h("ul", { class: "code-list" });
  const progress = h("p", { class: "code-progress", role: "status" });
  const card = h("div", { class: "panel-body code-card" });
  const canvas = h("canvas", { class: "code-board", role: "img", "aria-label": "What calls the chosen definition and what it calls" });
  const boardBox = h("div", { class: "code-board-box" }, canvas);
  const motionSw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(motionOn), "aria-labelledby": "code-motion-label" });
  const legend = h("div", { class: "code-legend" },
    h("span", {}, h("i", { class: "sure" }), "Written in the code or worked out"),
    h("span", {}, h("i", { class: "maybe" }), "Maybe: through a value whose type isn't known"),
    h("span", { class: "code-motion" }, h("span", { id: "code-motion-label" }, "Animation"), motionSw));
  const extras = h("div", { class: "code-extras" });
  const callersBox = h("section", { class: "panel", "aria-labelledby": "code-callers" });
  const callsBox = h("section", { class: "panel", "aria-labelledby": "code-calls" });
  const changesBox = h("section", { class: "panel code-changes", "aria-labelledby": "code-changes" });
  let kind = "all", items = [], listKind = "top", current = null, searchTimer = 0;
  let loadSeq = 0, selectSeq = 0; // only the newest search and the newest choice are shown, whichever answers last

  motionSw.addEventListener("click", () => {
    motionOn = !motionOn;
    motionSw.setAttribute("aria-checked", String(motionOn));
    try { localStorage.setItem(MOTION_KEY, motionOn ? "on" : "off"); } catch (_) { /* not remembered */ }
    board.wake();
  });

  const kindOk = (k) => kind === "all" || k === kind || kind === "types" && TYPE_KINDS.includes(k) || kind === "const" && VALUE_KINDS.includes(k);
  const mark = (k) => h("span", { class: "code-kind k-" + (TYPE_KINDS.includes(k) ? "type" : k) }, KIND_MARK[k] || "?");
  const place = (s) => `${s.path}:${s.start}`;

  function drawChips() {
    chips.replaceChildren(...KINDS.map(([k, label]) => h("button", { type: "button", class: "chip", "aria-pressed": String(k === kind),
      onclick: () => { kind = k; drawChips(); load(input.value.trim()).catch((e) => ctx.toast?.(e.message, true)); } }, label)));
  }
  function drawList() {
    const shown = items.filter((s) => kindOk(s.kind));
    const called = shown.filter((s) => s.sure).length; // the server lists the called ones first, then the rest in file order
    const heading = called === shown.length ? "Most called first (sure calls; tests left out)"
      : called ? "Most called, then file order (tests left out)" : "In file order (tests left out)";
    listHead.replaceChildren(h("span", {}, listKind === "top" ? heading : plural(shown.length, "match", "matches")),
      h("span", {}, listKind === "top" ? "callers" : ""));
    list.replaceChildren(...(shown.length ? shown.map((s) => h("li", {},
      h("button", { type: "button", "aria-current": String(!!current && current.path === s.path && current.qname === s.qname), onclick: () => select(s) },
        mark(s.kind),
        h("span", { class: "code-name" }, h("span", { class: "nm" }, s.qname), h("span", { class: "at" }, place(s))),
        h("span", { class: "n", title: s.total > s.sure ? `${s.total} in all, ${s.total - s.sure} maybe` : "" }, s.sure ? String(s.sure) : ""))))
      : [h("li", { class: "muted code-none" }, listKind !== "top" ? "Nothing named like that." : kind === "all" ? "Nothing is called from elsewhere in the project yet." : "None of this kind in the project.")]));
  }
  async function load(text) {
    const seq = ++loadSeq;
    const r = await api(q("find", (text ? "&q=" + encodeURIComponent(text) : "") + (kind !== "all" ? "&kind=" + kind : "")));
    if (seq !== loadSeq || !alive()) return null;
    if (!r.items) { start(); return null; } // made private, or the code map is gone: say so
    items = r.items; listKind = r.list; drawList();
    return r;
  }

  // ----- one definition -----
  async function select(s, fromBoard) {
    const seq = ++selectSeq;
    let r;
    try { r = await api(q("symbol", `&path=${encodeURIComponent(s.path)}&qname=${encodeURIComponent(s.qname)}` + (s.start ? `&line=${s.start}` : ""))); }
    catch (e) { if (seq === selectSeq) ctx.toast?.(e.message, true); return; }
    if (seq !== selectSeq || !alive()) return;
    if (!r.symbol) { start(); return; } // made private, or the code map is gone: say so
    current = r.symbol;
    history.replaceState(null, "", `#/p/${encodeURIComponent(project)}?view=code&path=${encodeURIComponent(current.path)}&qname=${encodeURIComponent(current.qname)}&line=${current.start}`);
    drawList();
    if (!drawCard(r)) board.show(r, fromBoard);
  }

  function drawCard(r) {
    // a constant or variable that isn't called (a variable may hold a function): where it is and its value;
    // who reads it isn't recorded, so no stack and no call lists. drawCard reports whether it is one.
    const s = r.symbol, maybes = r.callers_maybe, value = VALUE_KINDS.includes(s.kind) && !r.callers_total && !r.calls.length;
    for (const el of [boardBox, legend, callersBox, callsBox]) el.hidden = value;
    card.replaceChildren(
      h("div", { class: "code-title" }, mark(s.kind), h("h2", {}, s.qname), h("span", { class: "code-loc" }, `${s.path}:${s.start}–${s.end}`)),
      h("pre", { class: "code-sig" }, s.signature || s.qname),
      s.doc ? h("p", { class: "code-doc" }, s.doc) : h("p", { class: "code-doc muted" }, "No description written above it."),
      value ? h("p", { class: "muted code-note" }, "The code map records calls, not reads, so it can't list where a constant or variable is used yet.") : "",
      value ? "" : h("div", { class: "stats" },
        stat(r.callers_total, "callers" + (maybes ? ` · ${maybes} maybe` : "")),
        stat(r.calls.length, "calls in the project"),
        stat(r.outside.length, "library calls"),
        stat(s.end - s.start + 1, "lines")),
      r.members.length ? h("div", { class: "code-members" }, h("span", { class: "muted" }, "Inside it:"),
        ...r.members.map((m) => h("button", { type: "button", class: "chip", onclick: () => select(m) }, m.qname.split(".").pop()))) : "");
    extras.replaceChildren(
      r.vague.length ? h("p", {}, "Through values of unknown type: ", ...r.vague.map((v) => h("code", {}, v))) : "",
      r.outside.length ? h("p", {}, "Library calls: ", ...r.outside.slice(0, OUTSIDE_SHOWN).map((v) => h("code", {}, v)), r.outside.length > OUTSIDE_SHOWN ? " …" : "") : "");
    callersBox.replaceChildren(panelHead("back", "Called by", plural(r.callers_total, "caller", "callers")),
      rows(r.callers.map((u) => [u.in ? link(u.in, { path: u.path, qname: u.in }) : h("span", {}, "top level"), u.certainty, `${u.path}:${u.line}`]),
        "Nothing in the project calls it."),
      r.callers_total > r.callers.length ? h("p", { class: "muted code-more" }, `… ${r.callers_total - r.callers.length} more`) : "");
    callersBox.querySelector("h2").id = "code-callers";
    callsBox.replaceChildren(panelHead("play", "Calls", plural(r.calls.length, "definition", "definitions") + " in the project"),
      rows(r.calls.map((u) => [link(u.target.qname, u.target), u.certainty, place(u.target)]), "It calls nothing else in the project."));
    callsBox.querySelector("h2").id = "code-calls";
    changesBox.replaceChildren(panelHead("clock", "Changes", "Recorded since leftoff read this code"),
      r.changes.length ? h("ul", { class: "code-rows" }, ...r.changes.map((c) => h("li", {},
        h("span", { class: "code-verb" }, c.change),
        h("span", { class: "at", title: fullTime(c.at) }, `${ago(c.at)} · ${c.tool || "outside an AI session"}`))))
        : h("p", { class: "muted code-none" }, "No change recorded yet. Changes made in AI sessions are credited to the session."));
    changesBox.querySelector("h2").id = "code-changes";
    return value;
  }
  function stat(n, label) { return h("div", { class: "stat" }, h("b", {}, String(n)), h("span", {}, label)); }
  function link(text, s) { return h("button", { type: "button", class: "code-link", onclick: () => select(s) }, text); }
  function rows(entries, none) {
    if (!entries.length) return h("p", { class: "muted code-none" }, none);
    return h("ul", { class: "code-rows" }, ...entries.map(([who, cert, where]) => h("li", {}, who,
      cert === "unclear" ? h("span", { class: "code-maybe" }, "maybe") : "", h("span", { class: "at" }, where))));
  }

  // ----- the board: a 3D call stack, its names in columns beside it -----
  const board = (() => {
    const g = canvas.getContext("2d");
    let W = 0, H = 0, SH = 0, dpr = 1, colors = {}, loop = 0, last = 0, wide = true;
    let baseYaw = START_YAW, yaw = START_YAW, pitch = START_PITCH, swayT = 0, scale = 1, D = 1, worldR = 1, plane = 100;
    let data = null, nodes = [], rowsUp = [], rowsDown = [], beams = [], from = new Map(), shownAt = 0, moving = false, cycle = 1, runAt = 0;
    let hover = null, inside = false, drag = null, hits = [];
    canvas.style.touchAction = "pan-y"; // a phone still scrolls the page; a sideways swipe turns the stack
    function readColors() {
      colors = { ink: css("--ink"), ink2: css("--ink-2"), ink3: css("--ink-3"), line: css("--line"), line2: css("--line-2"), brand: css("--brand"),
        raised: css("--raised"), bg: css("--bg"), mono: css("--mono") || "monospace", sans: css("--sans") || "sans-serif" };
    }
    const colW = () => Math.min(COL_MAX, W * COL_SHARE);
    function size() {
      dpr = window.devicePixelRatio || 1;
      W = Math.max(280, boardBox.getBoundingClientRect().width); wide = W >= COLS_FROM;
      measure(true);
    }
    // measure sets the board's height from its width and the names it lists
    function measure(force) {
      const listed = (rows) => HEAD_H + rows.length * ROW_H;
      let h;
      if (wide) SH = h = Math.round(Math.max(clamp(W * BOARD_RATIO, BOARD_MIN, BOARD_MAX), Math.max(listed(rowsUp), listed(rowsDown)) + 2 * EDGE));
      else { SH = Math.round(clamp(W * STACK_RATIO, STACK_MIN, STACK_MAX)); h = SH + listed(rowsUp) + LIST_GAP + listed(rowsDown) + EDGE; }
      if (force || h !== H) { H = h; canvas.style.height = H + "px"; canvas.width = Math.round(W * dpr); canvas.height = Math.round(H * dpr); }
      fitView();
    }
    // fitView scales the stack to its room, the same at every turn
    function fitView() {
      const across = plane * Math.SQRT2, tall = LAYER_GAP + CORE_B * 2;
      worldR = Math.hypot(across, tall); D = CAMERA * worldR;
      const persp = D / (D - worldR * 0.5); // the nearest corners come out this much
      const room = wide ? W - 2 * (EDGE + colW() + COL_GAP) : W - 2 * EDGE;
      scale = FIT / persp * Math.min(room / (across * 2), SH / (2 * (tall * Math.cos(START_PITCH) + across * Math.sin(START_PITCH))));
    }

    // ----- where everything is -----
    function build(r) {
      const callers = [], seen = new Set();
      for (const u of r.callers) { const k = u.in ? u.path + "|" + u.in : "top|" + u.path; if (!seen.has(k)) { seen.add(k); callers.push(u); } }
      const up = callers.slice(0, SIDE_MAX), down = r.calls.slice(0, SIDE_MAX);
      const moreUp = r.callers_from - up.length, moreDown = r.calls.length - down.length;
      const s = r.symbol;
      const core = { key: s.path + "|" + s.qname, label: s.qname, sub: `${s.kind} · ${s.path}:${s.start}`, layer: 0, core: true, x: 0, z: 0 };
      const U = up.map((u, i) => ({ key: u.in ? u.path + "|" + u.in : "top|" + u.path, label: u.in || "top level", sub: `${u.path}:${u.line}`,
        layer: 1, maybe: u.certainty === "unclear", target: u.in ? { path: u.path, qname: u.in } : null, badge: String.fromCharCode(65 + i) }));
      const Dn = down.map((u, i) => ({ key: u.target.path + "|" + u.target.qname, label: u.target.qname, sub: place(u.target),
        layer: -1, maybe: u.certainty === "unclear", target: u.target, badge: String(i + 1) }));
      const more = (n, layer) => (n > 0 ? [{ key: "more" + layer, label: `+ ${n} more`, sub: "in the list below", layer, more: true }] : []);
      rowsUp = [...U, ...more(moreUp, 1)]; rowsDown = [...Dn, ...more(moreDown, -1)];
      // callers on the left half of the top layer, calls on the right half of the bottom one,
      // the first of each at the back: so the lines from the columns don't cross
      const arc = (list, mid, dir) => {
        const n = list.length, span = Math.PI - 2 * ARC_EDGE, rad = Math.max(ARC_MIN, ARC_GAP * Math.max(0, n - 1) / span);
        list.forEach((k, i) => { const a = n < 2 ? mid : mid + dir * (span * i / (n - 1) - span / 2); k.x = rad * Math.cos(a); k.z = rad * Math.sin(a); });
        return n ? rad : 0;
      };
      plane = Math.max(arc(U, Math.PI, 1), arc(Dn, 0, -1), CORE_A * 2) + PLANE_PAD;
      // the round of calls: in from above one after another, the definition runs, its calls go out below
      const bs = [];
      U.forEach((k, i) => bs.push({ a: k, b: core, maybe: k.maybe, start: i * STAGGER_S, hot: k }));
      runAt = U.length ? BEAM_S + (U.length - 1) * STAGGER_S : 0;
      Dn.forEach((k, i) => bs.push({ a: core, b: k, maybe: k.maybe, start: runAt + RUN_S + i * STAGGER_S, hot: k }));
      cycle = Math.max(runAt + RIPPLE_S, runAt + RUN_S + Math.max(0, Dn.length - 1) * STAGGER_S + BEAM_S + FLASH_S) + REST_S;
      const list = [core, ...U, ...Dn];
      list.forEach((k, i) => { k.i = i; k.a = k.core ? CORE_A : BLOCK_A; k.b = k.core ? CORE_B : BLOCK_B; });
      return { list, beams: bs };
    }
    function show(r, fromBoard) {
      const before = new Map(nodes.map((k) => [k.key, place3(k, performance.now())]));
      data = r;
      ({ list: nodes, beams } = build(r));
      measure(false);
      moving = !!fromBoard && animated();
      from = moving ? before : new Map();
      hover = null; canvas.title = ""; shownAt = performance.now();
      wake();
    }
    function relayout() { wake(); }
    const animated = () => motionOn && !reduceMotion;

    // a block's world position and size now: flying to its layer, or rising
    function place3(k, now) {
      const t = now - shownAt, layerY = k.layer * LAYER_GAP;
      let x = k.x, z = k.z, y = layerY, grow = 1;
      const was = from.get(k.key);
      if (was && t < MOVE_MS) {
        const e = easeInOut(clamp(t / MOVE_MS, 0, 1));
        x = was.x + (x - was.x) * e; z = was.z + (z - was.z) * e; y = was.y + (y - was.y) * e;
      } else if (!was && animated()) {
        const wait = moving ? MOVE_MS * 0.55 : 0;
        grow = easeOutBack(clamp((t - wait - k.i * GROW_STAGGER_MS) / GROW_MS, 0, 1));
      }
      return { x, y, z, grow };
    }
    // view turns a world point to the camera: x right, y up, z away
    function view(x, y, z) {
      const cy = Math.cos(yaw), sy = Math.sin(yaw), cp = Math.cos(pitch), sp = Math.sin(pitch);
      const x1 = x * cy - z * sy, z1 = x * sy + z * cy;
      return [x1, y * cp + z1 * sp, z1 * cp - y * sp];
    }
    function screen(v) {
      const s = D / (D + v[2]) * scale;
      return [W / 2 + v[0] * s, SH / 2 - v[1] * s, v[2], s];
    }
    const project = (x, y, z) => screen(view(x, y, z));
    const fog = (z) => 1 - clamp(0.5 + z / (2 * worldR), 0, 1) * (1 - FOG_FAR);

    // ----- the stack -----
    function poly(pts) { g.beginPath(); pts.forEach(([x, y], i) => (i ? g.lineTo(x, y) : g.moveTo(x, y))); g.closePath(); }
    function layerPlane(y, core) {
      const P = plane, corners = [[-P, -P], [P, -P], [P, P], [-P, P]].map(([x, z]) => project(x, y, z));
      g.globalAlpha = core ? 0.4 : 0.22; poly(corners); g.fillStyle = colors.raised; g.fill();
      g.globalAlpha = core ? 0.9 : 0.55; g.strokeStyle = core ? colors.brand : colors.line2; g.lineWidth = 1; g.stroke();
      g.globalAlpha = core ? 0.22 : 0.14; g.strokeStyle = colors.line2; g.beginPath();
      for (let i = 1; i < 6; i++) { // a fine grid on the glass
        const f = -P + 2 * P * i / 6, a = project(f, y, -P), b = project(f, y, P), c = project(-P, y, f), d = project(P, y, f);
        g.moveTo(a[0], a[1]); g.lineTo(b[0], b[1]); g.moveTo(c[0], c[1]); g.lineTo(d[0], d[1]);
      }
      g.stroke(); g.globalAlpha = 1;
    }
    function ripple(tc) {
      const age = tc - runAt;
      if (!animated() || age < 0 || age > RIPPLE_S) return;
      const f = age / RIPPLE_S, rad = CORE_A * 1.6 + (plane * 0.95 - CORE_A * 1.6) * f, pts = [];
      for (let i = 0; i <= 48; i++) { const a = i / 48 * TAU; pts.push(project(rad * Math.cos(a), 0, rad * Math.sin(a))); }
      g.globalAlpha = 0.7 * (1 - f); g.strokeStyle = colors.brand; g.lineWidth = 1.5;
      poly(pts); g.stroke(); g.globalAlpha = 1;
    }
    // block draws one block; it returns where it landed on the screen
    function block(k, p, glow) {
      const a = k.a * p.grow, b = k.b * p.grow, cy = p.y + b, f = fog(view(p.x, cy, p.z)[2]), hot = k === hover;
      const pts = CORNERS.map(([sx, sy, sz]) => project(p.x + sx * a, cy + sy * b, p.z + sz * a));
      const c = view(p.x, cy, p.z);
      let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
      for (const [idx, n] of FACES) {
        const nv = view(n[0], n[1], n[2]), fc = [c[0] + nv[0] * (n[1] ? b : a), c[1] + nv[1] * (n[1] ? b : a), c[2] + nv[2] * (n[1] ? b : a) + D];
        if (nv[0] * fc[0] + nv[1] * fc[1] + nv[2] * fc[2] >= 0) continue; // faces away
        const face = idx.map((i) => pts[i]);
        for (const [x, y] of face) { x0 = Math.min(x0, x); y0 = Math.min(y0, y); x1 = Math.max(x1, x); y1 = Math.max(y1, y); }
        const shade = n[1] > 0 ? 1 : 0.45 + 0.35 * Math.max(0, -nv[2]); // lit from above and in front
        poly(face);
        g.globalAlpha = f; g.fillStyle = colors.raised; g.fill();
        g.globalAlpha = f * shade * (k.core ? 0.7 + 0.3 * glow : k.maybe ? 0.18 : 0.3 + 0.5 * glow + (hot ? 0.3 : 0));
        g.fillStyle = k.maybe && !k.core ? colors.ink3 : colors.brand;
        if (k.core && n[1] > 0) { g.shadowColor = colors.brand; g.shadowBlur = 14 + 16 * glow; }
        g.fill(); g.shadowBlur = 0;
        g.globalAlpha = f * (hot ? 1 : 0.85);
        g.strokeStyle = k.maybe && !hot ? colors.ink3 : colors.brand;
        g.lineWidth = hot ? 1.8 : 1; g.setLineDash(k.maybe ? [3, 3] : []); g.stroke(); g.setLineDash([]);
      }
      g.globalAlpha = 1;
      return { x0, y0, x1, y1, z: c[2], f };
    }
    // a beam leaves the bottom of one block for the top of the next: a curve in 3D
    function curve(bm, pa, pb) {
      const a = [pa.x, pa.y, pa.z], b = [pb.x, pb.y + bm.b.b * 2 * pb.grow, pb.z];
      const bend = LAYER_GAP * 0.5, c1 = [a[0], a[1] - bend, a[2]], c2 = [b[0], b[1] + bend, b[2]];
      return (t) => { const u = 1 - t, w0 = u * u * u, w1 = 3 * u * u * t, w2 = 3 * u * t * t, w3 = t * t * t;
        return project(w0 * a[0] + w1 * c1[0] + w2 * c2[0] + w3 * b[0], w0 * a[1] + w1 * c1[1] + w2 * c2[1] + w3 * b[1], w0 * a[2] + w1 * c1[2] + w2 * c2[2] + w3 * b[2]); };
    }
    function beam(bm, at, alpha, tc) {
      const pa = at.get(bm.a), pb = at.get(bm.b), path = curve(bm, pa, pb), hot = !!hover && bm.hot === hover;
      const pts = []; for (let i = 0; i <= 24; i++) pts.push(path(i / 24));
      g.globalAlpha = alpha * (hot ? 1 : hover ? 0.25 : bm.maybe ? 0.5 : 0.7) * fog(pts[12][2]);
      g.strokeStyle = bm.maybe ? colors.ink3 : colors.brand; g.lineWidth = hot ? 2.2 : 1.2;
      g.setLineDash(bm.maybe ? [4, 4] : []); g.beginPath();
      pts.forEach(([x, y], i) => (i ? g.lineTo(x, y) : g.moveTo(x, y))); g.stroke(); g.setLineDash([]);
      const u = (tc - bm.start) / BEAM_S;
      if (!animated() || alpha < 1 || u < 0 || u > 1) { g.globalAlpha = 1; return; }
      // the light and its tail
      const flicker = bm.maybe ? 0.35 + 0.4 * Math.abs(Math.sin(tc * 23 + bm.start * 7)) : 1;
      for (let i = 0; i < 8; i++) {
        const p0 = path(Math.max(0, u - TRAIL * (8 - i) / 8)), p1 = path(Math.max(0, u - TRAIL * (7 - i) / 8));
        g.globalAlpha = flicker * (i + 1) / 8 * 0.8; g.lineWidth = 1 + 2.2 * (i + 1) / 8;
        g.strokeStyle = bm.maybe ? colors.ink2 : colors.brand;
        g.beginPath(); g.moveTo(p0[0], p0[1]); g.lineTo(p1[0], p1[1]); g.stroke();
      }
      const hd = path(u);
      g.globalAlpha = flicker; g.fillStyle = bm.maybe ? colors.ink2 : colors.ink;
      g.shadowColor = colors.brand; g.shadowBlur = bm.maybe ? 0 : 12;
      g.beginPath(); g.arc(hd[0], hd[1], 2.6, 0, TAU); g.fill();
      g.shadowBlur = 0; g.globalAlpha = 1;
    }
    // glow: how brightly a block shines now, from the calls reaching it
    function glow(k, tc) {
      if (!animated()) return 0;
      if (k.core) return Math.max(0, 1 - Math.abs(tc - runAt - RUN_S / 2) / FLASH_S);
      const bm = beams.find((x) => x.b === k);
      const since = bm ? tc - bm.start - BEAM_S : -1;
      return since >= 0 && since < FLASH_S ? 1 - since / FLASH_S : 0;
    }

    // ----- the names -----
    function roundRect(x, y, w, h, r) { g.beginPath(); g.roundRect ? g.roundRect(x, y, w, h, r) : g.rect(x, y, w, h); }
    // fit shortens text to max pixels: a name keeps its start, a place its end.
    function fit(text, max, font, keepEnd) {
      g.font = font;
      if (g.measureText(text).width <= max) return text;
      let s = text;
      while (s.length > 2 && g.measureText(keepEnd ? "…" + s : s + "…").width > max) s = keepEnd ? s.slice(1) : s.slice(0, -1);
      return keepEnd ? "…" + s : s + "…";
    }
    function heading(text, x, y) {
      g.font = `600 10.5px ${colors.sans}`; g.fillStyle = colors.ink3; g.textBaseline = "middle";
      g.fillText(text.toUpperCase(), x, y); g.textBaseline = "alphabetic";
    }
    function badge(text, x, y, k) {
      g.beginPath(); g.arc(x, y, 8, 0, TAU); g.fillStyle = colors.bg; g.fill();
      g.strokeStyle = k.maybe ? colors.ink3 : colors.brand; g.lineWidth = 1; g.stroke();
      g.font = `600 10px ${colors.sans}`; g.fillStyle = colors.ink; g.textAlign = "center"; g.textBaseline = "middle";
      g.fillText(text, x, y + 0.5); g.textAlign = "start"; g.textBaseline = "alphabetic";
    }
    // row draws one name: the full name (shortened only past the row's width) and where it is
    function row(k, x, y, w, withBadge) {
      const h = ROW_H - ROW_GAP, hot = k === hover;
      roundRect(x, y, w, h, 7); g.fillStyle = colors.raised; g.fill();
      g.strokeStyle = hot ? colors.brand : colors.line2; g.lineWidth = hot ? 1.4 : 1;
      g.setLineDash(k.maybe || k.more ? [4, 3] : []); g.stroke(); g.setLineDash([]);
      let tx = x + 10;
      if (withBadge && !k.more) { badge(k.badge, x + 18, y + h / 2, k); tx = x + 34; }
      const max = x + w - tx - 8, small = `400 11px ${colors.mono}`;
      g.font = `500 12px ${colors.mono}`; g.fillStyle = k.more ? colors.ink2 : colors.ink;
      g.fillText(fit(k.label, max, g.font), tx, y + 15);
      g.font = small; g.fillStyle = colors.ink3;
      const tag = k.maybe ? "maybe · " : "", tw = g.measureText(tag).width;
      g.fillText(tag, tx, y + 29);
      g.fillText(fit(k.sub, max - tw, small, true), tx + tw, y + 29);
      hits.push({ x, y, w, h, k });
    }
    // leader joins a name's row to its block
    function leader(k, x, y, box, left) {
      const tx = left ? box.x0 - 2 : box.x1 + 2, ty = (box.y0 + box.y1) / 2, sx = x + (left ? LEADER_STUB : -LEADER_STUB), hot = k === hover;
      g.globalAlpha = hot ? 1 : hover ? 0.25 : 0.6; g.strokeStyle = hot ? colors.brand : colors.ink3; g.lineWidth = hot ? 1.4 : 1;
      g.beginPath(); g.moveTo(x, y); g.lineTo(sx, y); g.lineTo(tx, ty); g.stroke();
      g.fillStyle = g.strokeStyle; g.beginPath(); g.arc(tx, ty, 2.2, 0, TAU); g.fill(); g.globalAlpha = 1;
    }
    function column(rows, left, layerY, title, none, boxes) {
      const cw = colW(), x = left ? EDGE : W - EDGE - cw, total = HEAD_H + rows.length * ROW_H;
      const y0 = clamp(project(0, layerY, 0)[1] - total / 2, EDGE, H - total - EDGE);
      heading(rows.length ? title : none, x, y0 + HEAD_H / 2 - 2);
      rows.forEach((k, i) => { const box = boxes.get(k); if (box) leader(k, left ? x + cw : x, y0 + HEAD_H + i * ROW_H + (ROW_H - ROW_GAP) / 2, box, left); });
      rows.forEach((k, i) => row(k, x, y0 + HEAD_H + i * ROW_H, cw, false));
    }
    function lists() {
      g.globalAlpha = 1; g.strokeStyle = colors.line; g.lineWidth = 1;
      g.beginPath(); g.moveTo(0, SH + 0.5); g.lineTo(W, SH + 0.5); g.stroke();
      let y = SH + 4;
      for (const [rows, title, none] of [[rowsUp, "Called by", "No callers in the project"], [rowsDown, "Calls", "Calls nothing in the project"]]) {
        heading(rows.length ? title : none, EDGE, y + HEAD_H / 2);
        y += HEAD_H;
        for (const k of rows) { row(k, EDGE, y, W - 2 * EDGE, true); y += ROW_H; }
        y += LIST_GAP;
      }
    }
    function frame(now) {
      loop = 0;
      if (!alive()) return;
      const dt = last ? Math.min(0.05, (now - last) / 1000) : 0; last = now;
      if (animated() && !inside && !drag && !document.hidden) swayT += dt;
      yaw = baseYaw + (animated() ? SWAY * Math.sin(TAU * swayT / SWAY_S) : 0);
      g.setTransform(dpr, 0, 0, dpr, 0, 0);
      g.clearRect(0, 0, W, H);
      hits = [];
      if (!data) return;
      const tc = (now / 1000) % cycle, t = now - shownAt;
      // a soft light behind the definition
      const c0 = project(0, CORE_B, 0), halo = g.createRadialGradient(c0[0], c0[1], 0, c0[0], c0[1], Math.min(W, SH) * 0.5);
      halo.addColorStop(0, colors.brand); halo.addColorStop(1, "transparent");
      g.globalAlpha = 0.09; g.fillStyle = halo; g.fillRect(0, 0, W, SH); g.globalAlpha = 1;
      const at = new Map(nodes.map((k) => [k, place3(k, now)]));
      const beamAlpha = moving ? clamp((t - MOVE_MS * 0.7) / 300, 0, 1) : animated() ? clamp((t - GROW_MS * 0.6) / 300, 0, 1) : 1;
      const boxes = new Map();
      const blocks = (layer) => nodes.filter((k) => k.layer === layer)
        .map((k) => ({ k, z: view(at.get(k).x, 0, at.get(k).z)[2] })).sort((p, q) => q.z - p.z)
        .forEach(({ k }) => boxes.set(k, block(k, at.get(k), glow(k, tc))));
      // from the bottom layer up, so the glass above covers what lies under it; the light shines through
      layerPlane(-LAYER_GAP, false); blocks(-1);
      layerPlane(0, true); ripple(tc); blocks(0);
      layerPlane(LAYER_GAP, false); blocks(1);
      if (beamAlpha > 0) for (const bm of beams) beam(bm, at, beamAlpha, tc);
      for (const [k, b] of boxes) if (!k.core) hits.push({ x: b.x0, y: b.y0, w: b.x1 - b.x0, h: b.y1 - b.y0, k });
      if (!wide) for (const [k, b] of boxes) if (!k.core && b.x1 > b.x0) badge(k.badge, b.x1 + 2, b.y0 - 2, k);
      if (wide) {
        column(rowsUp, true, LAYER_GAP, "Called by", "No callers in the project", boxes);
        column(rowsDown, false, -LAYER_GAP, "Calls", "Calls nothing in the project", boxes);
      } else lists();
      g.font = `400 11px ${colors.sans}`; g.fillStyle = colors.ink3;
      const hint = matchMedia("(pointer: coarse)").matches ? "Swipe to turn · tap a name or block to open it" : "Drag to turn · click a name or block to open it";
      g.fillText(hint, W / 2 - g.measureText(hint).width / 2, SH - 8);
      const busy = animated() && !document.hidden || t < MOVE_MS + GROW_MS + SIDE_MAX * 2 * GROW_STAGGER_MS + 300 && animated() || drag?.moved;
      if (busy) loop = requestAnimationFrame(frame); else last = 0;
    }
    function wake() { if (!loop) loop = requestAnimationFrame(frame); }

    // ----- turning and picking -----
    function hit(e) {
      const r = canvas.getBoundingClientRect(), x = e.clientX - r.left, y = e.clientY - r.top;
      for (let i = hits.length - 1; i >= 0; i--) { const b = hits[i]; if (x >= b.x - 3 && x <= b.x + b.w + 3 && y >= b.y - 3 && y <= b.y + b.h + 3) return b.k; }
      return null;
    }
    canvas.addEventListener("pointerenter", (e) => { inside = e.pointerType === "mouse"; });
    canvas.addEventListener("pointerleave", () => { inside = false; if (hover) { hover = null; canvas.title = ""; wake(); } });
    canvas.addEventListener("pointerdown", (e) => { drag = { x: e.clientX, y: e.clientY, yaw: baseYaw, pitch, moved: false, id: e.pointerId }; });
    canvas.addEventListener("pointercancel", () => { drag = null; });
    canvas.addEventListener("pointermove", (e) => {
      if (drag) {
        const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
        if (!drag.moved && Math.hypot(dx, dy) > DRAG_TOLERANCE) { drag.moved = true; canvas.setPointerCapture?.(drag.id); canvas.style.cursor = "grabbing"; }
        if (drag.moved) {
          baseYaw = drag.yaw + dx * DRAG_TURN;
          if (e.pointerType === "mouse") pitch = clamp(drag.pitch + dy * DRAG_TURN, PITCH_MIN, PITCH_MAX);
          wake();
        }
        return;
      }
      const k = hit(e);
      if (k !== hover) {
        hover = k; canvas.style.cursor = k && (k.target || k.more) ? "pointer" : "grab";
        canvas.title = k ? `${k.label}\n${k.maybe ? "maybe · " : ""}${k.sub}` : ""; // the whole name, however long
        wake();
      }
    });
    canvas.addEventListener("pointerup", (e) => {
      const was = drag; drag = null; canvas.style.cursor = "";
      if (!was || was.moved) { wake(); return; }
      const k = hit(e);
      if (k?.target) select(k.target, true);
      else if (k?.more) (k.layer === 1 ? callersBox : callsBox).scrollIntoView({ behavior: reduceMotion ? "auto" : "smooth", block: "start" });
    });
    readColors();
    return { show, wake, size, relayout, readColors };
  })();

  // ----- start -----
  async function start() {
    const st = await status();
    if (!st || !alive()) return;
    if (st.state === "indexing") progress.textContent = `Still reading the code: ${st.done} of ${st.total} files; answers may be incomplete.`;
    box.replaceChildren(h("div", { class: "grid code-view" },
      h("section", { class: "panel code-find", "aria-labelledby": "code-find-title" },
        panelHead("search", "Find code", `${plural(st.files, "file", "files")} · ${plural(st.symbols, "definition", "definitions")}`),
        h("div", { class: "panel-body" }, h("label", { class: "code-search", for: "code-q" }, icon("search"), input), chips, listHead, list, progress)),
      h("div", { class: "code-main" },
        h("section", { class: "panel", "aria-live": "polite" }, card, boardBox, h("div", { class: "panel-body code-under" }, legend, extras)),
        h("div", { class: "grid code-cols" }, callersBox, callsBox, changesBox))));
    box.querySelector("#code-find-title") || box.querySelector(".code-find h2")?.setAttribute("id", "code-find-title");
    drawChips();
    board.size();
    if (!wired) wire();
    const r = await load("");
    if (!r || !alive()) return;
    const want = new URLSearchParams(location.hash.split("?")[1] || "");
    const first = want.get("qname") ? { path: want.get("path"), qname: want.get("qname"), start: Number(want.get("line")) || 0 } : r.items[0];
    if (first) select(first); else card.replaceChildren(h("p", { class: "muted" }, "Search for any function, method or type."));
  }
  // wire connects the view to the page once, however often start runs
  let wired = false;
  function wire() {
    wired = true;
    const ro = new ResizeObserver(() => { board.size(); board.relayout(); });
    ro.observe(boardBox);
    const theme = new MutationObserver(() => { board.readColors(); board.wake(); });
    theme.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    const onVisible = () => board.wake();
    const stop = new MutationObserver(() => {
      if (!box.isConnected) { gone = true; ro.disconnect(); theme.disconnect(); stop.disconnect(); document.removeEventListener("visibilitychange", onVisible); }
    });
    stop.observe(document.body, { childList: true, subtree: true });
    document.addEventListener("visibilitychange", onVisible);
    input.addEventListener("input", () => {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => load(input.value.trim()).catch((e) => ctx.toast?.(e.message, true)), SEARCH_WAIT);
    });
  }
  await start();
}
