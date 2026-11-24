// leftoff memory graph: one project at a time, as a 3D orb you can turn.
// The project is the core in the middle; its memories (notes) sit on a
// sphere around it, oldest at the top; the files they name sit on an outer
// shell. Signals travel from the core to a memory, then on to its files.
// Drawn on a plain 2D canvas with our own 3D projection, so it works in every
// browser (WebGL is missing in many VMs and remote desktops). Loaded only
// when the graph page opens. Text from the API is inserted as text, never
// as HTML.

// the orb (graph units; the camera scales them to the screen)
const SHELL = 200;           // radius of the sphere the memories sit on
const SHELL_PER_NOTE = 13;   // grows with the square root of the memories, so they keep apart
const FILE_SHELL = 1.42;     // files sit on an outer shell, this many times the memory shell
const FILE_SPREAD = 0.12;    // how far a file may sit from its memories' direction
const CAMERA = 3.2;          // camera distance in outer-shell radii; smaller means stronger perspective
const FIT = 0.4;             // the outer shell's radius as a share of the view's smaller side
// sizes in screen pixels at zoom 1, before perspective
const CORE_R = 20, NOTE_R = 4.6, FILE_R = 2.8; // the core is a hexagon of this radius
const MOTION_KEY = "leftoff-graph-motion"; // remembers the Animation switch in this browser
const DOTS_FULL_UPTO = 150;  // with more memories than this, dots shrink so the sphere stays see-through
const DOT_MIN_SHARE = 0.45;  // ...but never below this share of their size
const ZOOM_MIN = 0.4, ZOOM_MAX = 6, ZOOM_STEP = 1.4, WHEEL_ZOOM = 0.0012;
const SPIN = 0.06;           // radians a second the orb turns on its own
const DRAG_TURN = 0.006;     // radians per pixel dragged
const GLIDE = 0.93;          // how much of a drag's speed is kept each frame after letting go
const PITCH_LIMIT = 1.3;     // radians the orb may tip up or down
const START_YAW = 0.6, START_PITCH = -0.25; // the view the orb opens with (and Fit returns to)
const CENTRE_ZOOM = 1.3;     // zoom at least this far when centring on a memory
const STILL_BELOW = 0.0002;  // a turn speed (radians a frame) below this counts as stopped
const FOG_NEAR = 1, FOG_FAR = 0.28; // brightness of the nearest and the farthest dots
const ZOOM_SIZE_MIN = 0.8, ZOOM_SIZE_MAX = 2.2; // how far zooming may shrink or grow the dots
const LABEL_GAP_X = 90, LABEL_GAP_Y = 14; // pixels two front labels must keep apart
const TURN_MS = 700;         // turning a selected memory to the front
const FRONT_ANGLE = 0.5;     // ...and this far (radians) to the left, clear of the core and the side panel
const DRAG_TOLERANCE = 4;    // pixels a press may move and still count as a click
const HIT_SLOP = 5;          // extra pixels around a dot that still hit it
const DIM = 0.15;            // how faint the rest gets during a highlight
const LABEL_RUNES = 44;      // longest label before it's shortened
const FRONT_LABELS = 14;     // names shown for the nearest memories once zoomed in
const LABEL_ZOOM = 1.6;      // zoom at which those names show
// motion
const INTRO_MS = 1600;       // memories fly out from the core, one after another
const FLY_MS = 700;          // each memory's own flight
const SIGNAL_EVERY_MS = 750; // a new signal leaves the core this often
const SIGNAL_MS = 2200;      // core to memory
const BRANCH_MS = 1500;      // memory on to each of its files
const SIGNALS_MAX = 5;       // signals from the core in flight at once
const PATH_SIGNALS_MAX = 2;  // ...while a memory or file is picked (they all run along its links)
const BRANCHES_MAX = 4;      // files a signal continues to
const TRAIL = 0.38;          // share of the link that glows behind a signal
const AFTERGLOW_MS = 900;    // a link stays lit this long after a signal lands
const ARRIVE_MS = 700;       // the flash where a signal lands
const RECENT_BIAS = 2.2;     // newer memories receive signals more often
const LINKS_CLEAR_UPTO = 120; // with more memories than this, links fade so the orb doesn't turn into a hairball
const TIME_SPANS = [[7, "7 days"], [30, "30 days"], [0, "All time"]];

const shorten = (s, n) => ([...s].length > n ? [...s].slice(0, n - 1).join("") + "…" : s);
const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();
const easeOut = (t) => 1 - Math.pow(1 - t, 3);
const easeInOut = (t) => (t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2);
const easeOutBack = (t) => 1 + 2.2 * Math.pow(t - 1, 3) + 1.2 * Math.pow(t - 1, 2);
const TAU = Math.PI * 2, TOP = -Math.PI / 2;

// colours are read from the theme so the graph follows light and dark
function palette() {
  return {
    note: (t) => css("--t-" + t) || css("--t-note"),
    file: css("--ink-3"), core: css("--brand"), coreDeep: css("--brand-deep"),
    edge: css("--ink-3"), edgeLit: css("--brand"), ring: css("--ink"), arc: css("--line-2"),
    label: css("--ink-2"), labelLit: css("--ink"), faint: css("--ink-3"), halo: css("--bg"),
    font: getComputedStyle(document.body).fontFamily,
  };
}

// mount draws the graph page into main. ctx carries the app's helpers.
export async function mount(ctx, params) {
  const { h, icon, api, main, setTitle, typePill, empty, problem, projectHref, noteHref, baseName, ago, fullTime, plural, TYPE_LABEL } = ctx;
  setTitle("Graph");
  // stop everything when the page is left, even while it is still loading
  let graph = null, gone = false, selected = null, hovered = null, showFiles = true;
  const leave = () => { gone = true; graph?.destroy(); graph = null; window.removeEventListener("hashchange", leave); };
  window.addEventListener("hashchange", leave);
  const projects = await ctx.loadProjects(); // a failure reaches the router's error page
  if (gone) return;
  const asked = Number(params.get("days"));
  let project = params.get("project") || projects[0]?.key || "", days = TIME_SPANS.some(([d]) => d === asked) ? asked : 0;
  const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;
  // Animation on or off: the switch above the graph, remembered in this browser;
  // off by default when the system asks for reduced motion
  let signalsOn = !reduceMotion;
  try { const saved = localStorage.getItem(MOTION_KEY); if (saved === "on" || saved === "off") signalsOn = saved === "on"; } catch (_) { /* not remembered */ }

  if (!projects.length) {
    main.replaceChildren(h("div", { class: "page" }, h("section", { class: "panel" },
      empty("graph", "No projects yet", "Each project gets its own graph once an AI tool has worked in it."))));
    return;
  }

  // ---------- the project list: find a project, open its graph ----------
  const filter = h("input", { class: "input select-s", type: "search", placeholder: "Find a project", "aria-label": "Find a project" });
  const list = h("ul", { class: "gp-list" });
  const drawList = () => {
    const q = filter.value.trim().toLowerCase();
    const shown = projects.filter((p) => !q || p.name.toLowerCase().includes(q) || p.key.toLowerCase().includes(q));
    list.replaceChildren(...(shown.length ? shown.map((p) => h("li", {},
      h("button", { type: "button", class: "gp-item", "aria-current": p.key === project ? "true" : null, title: p.key, onclick: () => choose(p.key) },
        h("span", { class: "gp-name" }, p.name),
        h("span", { class: "gp-meta" }, plural(p.notes, "note", "notes"), h("span", {}, ago(p.last_at))))))
      : [h("li", { class: "gp-none" }, "No project matches")]));
  };
  filter.addEventListener("input", drawList);
  const pick = h("select", { class: "input select-s gp-select", "aria-label": "Project" },
    projects.map((p) => h("option", { value: p.key, selected: p.key === project }, p.name)));
  pick.addEventListener("change", () => choose(pick.value));
  function choose(key) {
    project = key; pick.value = key; sync(); drawList(); load();
  }

  // ---------- toolbar ----------
  const title = h("div", { class: "ph-txt" }, h("h2", {}), h("span", { class: "sub mono" }));
  const sync = () => history.replaceState(null, "", "#/graph?" + new URLSearchParams({ project, days: String(days) }));
  const spans = h("div", { class: "seg", role: "group", "aria-label": "Time" });
  const drawSpans = () => spans.replaceChildren(...TIME_SPANS.map(([d, label]) => h("button", { type: "button", "aria-pressed": String(d === days), onclick: () => { days = d; sync(); drawSpans(); load(); } }, label)));
  const filesBtn = h("button", { class: "chip kind-file", type: "button", "aria-pressed": "true" }, h("span", { class: "swatch", "aria-hidden": "true" }), "Files");
  filesBtn.addEventListener("click", () => { showFiles = !showFiles; filesBtn.setAttribute("aria-pressed", String(showFiles)); graph?.changed(); });
  const options = h("datalist", { id: "graph-items" });
  const find = h("input", { class: "input select-s find-in", type: "search", list: "graph-items", placeholder: "Find a memory or file", "aria-label": "Find a memory or file in this graph" });
  find.addEventListener("change", () => {
    const hit = graph?.nodes.find((n) => (n.kind !== "file" || showFiles) && (n.full === find.value || n.label === find.value));
    if (hit) select(hit, true);
  });
  const motionSw = h("button", { class: "switch", type: "button", role: "switch", "aria-checked": String(signalsOn), "aria-labelledby": "motion-label" });
  motionSw.addEventListener("click", () => {
    signalsOn = !signalsOn;
    motionSw.setAttribute("aria-checked", String(signalsOn));
    try { localStorage.setItem(MOTION_KEY, signalsOn ? "on" : "off"); } catch (_) { /* not remembered */ }
    graph?.setMotion();
  });
  const motionCtl = h("div", { class: "motion-ctl" }, motionSw, h("span", { id: "motion-label" }, "Animation"));
  const tools = h("div", { class: "graph-tools" },
    h("button", { class: "icon-btn", type: "button", "aria-label": "Zoom in", onclick: () => graph?.zoomBy(ZOOM_STEP) }, icon("plus")),
    h("button", { class: "icon-btn", type: "button", "aria-label": "Zoom out", onclick: () => graph?.zoomBy(1 / ZOOM_STEP) }, icon("minus")),
    h("button", { class: "icon-btn", type: "button", "aria-label": "Fit the graph", onclick: () => graph?.fit(true) }, icon("fit")));

  const stage = h("div", { class: "graph-stage" });
  const side = h("aside", { class: "graph-side", "aria-live": "polite" });
  const legend = h("div", { class: "graph-legend" });
  const notice = h("span", { class: "sub" });

  main.replaceChildren(h("div", { class: "page" },
    h("section", { class: "panel graph-panel", "aria-label": "Memory graph" },
      h("div", { class: "graph-layout" },
        h("nav", { class: "gp", "aria-label": "Projects" }, h("div", { class: "gp-head" }, h("span", { class: "label" }, "Projects"), filter), list),
        h("div", { class: "graph-main" },
          h("div", { class: "panel-head graph-head" }, pick, title, spans, filesBtn, find, options, h("div", { class: "end" }, notice, motionCtl)),
          h("div", { class: "graph-body" }, stage, legend, tools, side))))));
  drawSpans();
  drawList();

  // ---------- side panel: what is selected and what it connects to ----------
  function describe(n) {
    const near = n.kind === "core" ? [] : n.nbr.map((i) => graph.nodes[i]).filter((m) => m.kind !== "core").sort((x, y) => Date.parse(y.at) - Date.parse(x.at));
    const head = {
      note: () => [typePill(n.type), h("h3", {}, n.full),
        h("p", { class: "muted small" }, n.session ? `From the ${n.session.label.replace(", ", " session on ")}, saved ${ago(n.at)}` : `Saved by hand ${ago(n.at)}`),
        h("a", { class: "btn primary", href: noteHref(n.ref) }, "Open the memory")],
      file: () => [h("span", { class: "pill" }, "File"), h("h3", { class: "mono" }, n.full), h("p", { class: "muted small" }, `Named by ${plural(near.length, "memory", "memories")}, last ${ago(n.at)}`)],
      core: () => [h("span", { class: "pill brand" }, "Project"), h("h3", {}, n.full), h("p", { class: "muted small mono" }, n.project),
        h("p", { class: "muted small" }, `${plural(graph.counts.note, "memory", "memories")} from ${plural(graph.counts.session, "session", "sessions")}`),
        h("a", { class: "btn primary", href: projectHref(n.project) }, "Open the project")],
    }[n.kind]();
    side.replaceChildren(...[ // replaceChildren would print a null as "null", hence the filter
      h("div", { class: "side-head" }, h("button", { class: "icon-btn", type: "button", "aria-label": "Close", onclick: () => select(null) }, icon("x"))),
      ...head,
      near.length ? h("span", { class: "label" }, n.kind === "file" ? "Memories that name it" : "Files it names") : null,
      near.length ? h("ul", { class: "links" }, near.map((m) => h("li", {},
        h("button", { type: "button", class: "link", style: `--kc: ${m.colour}`, onclick: () => select(m, true) },
          h("span", { class: "swatch", "aria-hidden": "true" }), h("span", { class: "t" }, m.full),
          h("span", { class: "k" }, m.kind === "note" ? (TYPE_LABEL[m.type] || m.type).toLowerCase() : "file"))))) : null].filter(Boolean));
    side.classList.add("open");
  }
  function select(n, centre) {
    selected = n;
    graph?.wake();
    if (!n) { side.classList.remove("open"); side.replaceChildren(); return; }
    describe(n);
    if (centre) graph.centre(n);
  }
  function open(n) {
    if (n.kind === "note") location.hash = noteHref(n.ref);
    else if (n.kind === "core") location.hash = projectHref(n.project);
  }

  function drawLegend() {
    const types = {};
    graph.nodes.forEach((n) => { if (n.kind === "note") types[n.type] = (types[n.type] || 0) + 1; });
    legend.replaceChildren(...[...Object.entries(types).sort((a, b) => b[1] - a[1]).map(([t, c]) => h("span", { style: `--kc: var(--t-${t}, var(--t-note))` },
      h("span", { class: "swatch", "aria-hidden": "true" }), TYPE_LABEL[t] || t, h("b", {}, c))),
      graph.counts.file ? h("span", { class: "kind-file" }, h("span", { class: "swatch", "aria-hidden": "true" }), "Files", h("b", {}, graph.counts.file)) : null].filter(Boolean));
  }

  // ---------- data ----------
  let loads = 0; // only the newest load may draw
  async function load() {
    const mine = ++loads;
    graph?.destroy(); graph = null; selected = hovered = null; find.value = "";
    side.classList.remove("open"); side.replaceChildren(); legend.replaceChildren(); options.replaceChildren();
    const p = projects.find((x) => x.key === project);
    title.firstChild.textContent = p ? p.name : baseName(project);
    title.lastChild.textContent = project;
    setTitle(p ? p.name + " graph" : "Graph");
    stage.replaceChildren(h("div", { class: "graph-msg" }, "Loading the graph…"));
    let data;
    try { data = await api("/graph?" + new URLSearchParams({ project, days: String(days) })); }
    catch (e) { if (!gone && mine === loads) stage.replaceChildren(problem(e)); return; }
    if (gone || mine !== loads) return; // the page was left, or another project or span was picked, while this loaded
    notice.textContent = data.truncated ? "Showing the newest memories only" : "";
    if (!data.nodes.some((n) => n.kind === "note")) {
      stage.replaceChildren(empty("graph", "No memories here yet",
        days ? `Nothing was noted in the last ${days} days. Try All time.` : "Memories appear here as your agents work in this project."));
      return;
    }
    stage.replaceChildren();
    graph = createGraph(data, p);
    drawLegend();
  }

  // ---------- the 3D orb, drawn on a 2D canvas ----------
  function createGraph(data, info) {
    let col = palette();
    const day = (t) => new Date(t).toLocaleDateString(undefined, { month: "short", day: "numeric" });

    // the pieces, from the API's nodes and edges
    const byId = new Map(data.nodes.map((d) => [d.id, d]));
    const sessionOf = new Map(), filesOf = new Map();
    for (const e of data.edges) {
      for (const [a, b] of [[e.source, e.target], [e.target, e.source]]) {
        const A = byId.get(a), B = byId.get(b);
        if (A?.kind !== "note") continue;
        if (B?.kind === "session") sessionOf.set(a, B);
        if (B?.kind === "file") { if (!filesOf.has(a)) filesOf.set(a, []); filesOf.get(a).push(b); }
      }
    }
    const nodes = [];
    const add = (n) => { n.i = nodes.length; n.nbr = []; nodes.push(n); return n; };
    const core = add({ kind: "core", id: "core", full: info?.name || baseName(project), project, r: CORE_R, x: 0, y: 0, z: 0, at: data.nodes[0]?.at });
    core.label = core.full;

    // memories on a sphere, in time order from the top (oldest session) to
    // the bottom (newest), spread evenly with a golden-angle spiral
    const notesData = data.nodes.filter((n) => n.kind === "note").map((d) => {
      const s = sessionOf.get(d.id);
      return { d, s, session: Date.parse(s ? s.started || s.at : d.at), at: Date.parse(d.at) };
    }).sort((a, b) => a.session - b.session || a.at - b.at); // real times: their text doesn't sort (fractions of a second vary in length)
    const N = notesData.length;
    const shell = Math.max(SHELL, Math.sqrt(N) * SHELL_PER_NOTE);
    const golden = Math.PI * (3 - Math.sqrt(5));
    notesData.forEach(({ d, s }, i) => {
      const y = 1 - (2 * (i + 0.5)) / N, ring = Math.sqrt(1 - y * y), t = i * golden;
      const n = add({ ...d, full: d.label, label: shorten(d.label, LABEL_RUNES), r: NOTE_R, rank: i / Math.max(1, N - 1),
        session: s ? { label: `${s.tool}, ${day(s.started || s.at)}` } : null,
        x: Math.cos(t) * ring * shell, y: y * shell, z: Math.sin(t) * ring * shell });
      n.colour = col.note(n.type);
      core.nbr.push(n.i); n.nbr.push(core.i);
    });
    const notes = nodes.filter((n) => n.kind === "note");
    const ages = notes.map((n) => Date.parse(n.at));
    const oldest = Math.min(...ages), span = Math.max(1, Math.max(...ages) - oldest);
    notes.forEach((n, i) => { n.weight = 1 + RECENT_BIAS * ((ages[i] - oldest) / span); });
    const weightSum = notes.reduce((s, n) => s + n.weight, 0);

    // files on an outer shell, in the direction of the memories that name them
    const fileShell = shell * FILE_SHELL;
    const fileNodes = new Map();
    for (const n of notes) {
      for (const fid of filesOf.get(n.id) || []) {
        if (!fileNodes.has(fid)) { const d = byId.get(fid); fileNodes.set(fid, add({ ...d, full: d.label, label: shorten(d.label, LABEL_RUNES), r: FILE_R, sx: 0, sy: 0, sz: 0, at: d.at })); }
        const f = fileNodes.get(fid);
        f.sx += n.x; f.sy += n.y; f.sz += n.z;
        f.nbr.push(n.i); n.nbr.push(f.i);
      }
    }
    const files = [...fileNodes.values()];
    let seed = 7; const rnd = () => (seed = (seed * 16807) % 2147483647) / 2147483647 - 0.5; // same spread every time
    for (const f of files) {
      let x = f.sx + rnd() * FILE_SPREAD * shell, y = f.sy + rnd() * FILE_SPREAD * shell, z = f.sz + rnd() * FILE_SPREAD * shell;
      const len = Math.hypot(x, y, z) || 1;
      f.x = (x / len) * fileShell; f.y = (y / len) * fileShell; f.z = (z / len) * fileShell;
      f.colour = col.file;
      f.rank = Math.max(...f.nbr.map((i) => nodes[i].rank));
    }
    const counts = { note: notes.length, file: files.length, session: new Set(notesData.filter((x) => x.s).map((x) => x.s.id)).size };
    const links = [...notes.map((n) => [core, n]), ...files.flatMap((f) => f.nbr.map((i) => [nodes[i], f]))];
    options.replaceChildren(...[...new Set([...notes, ...files].map((n) => n.full))].map((l) => h("option", { value: l })));

    // ---------- canvas and camera ----------
    const canvas = h("canvas", { class: "graph-canvas", tabindex: "-1", role: "img",
      "aria-label": `3D graph of ${core.full}: ${plural(notes.length, "memory", "memories")} around the project. Use Find, or the list in the side panel, to move between them.` });
    stage.append(canvas);
    const c = canvas.getContext("2d");
    let W = 0, H = 0, dpr = 1, loop = 0;
    const view = { yaw: START_YAW, pitch: START_PITCH, zoom: 1 };
    let vYaw = 0, vPitch = 0, turning = null, lastFrame = 0;
    const visible = (n) => n.kind !== "file" || showFiles;

    function resize() {
      const r = stage.getBoundingClientRect();
      dpr = window.devicePixelRatio || 1;
      W = Math.max(1, r.width); H = Math.max(1, r.height);
      canvas.width = Math.round(W * dpr); canvas.height = Math.round(H * dpr);
      canvas.style.width = W + "px"; canvas.style.height = H + "px";
      wake();
    }
    // rotate a point by the view, then project it with perspective
    let cy = 1, sy = 0, cp = 1, sp = 0, scale = 1, reach = shell;
    function setup() {
      cy = Math.cos(view.yaw); sy = Math.sin(view.yaw); cp = Math.cos(view.pitch); sp = Math.sin(view.pitch);
      reach = showFiles && files.length ? fileShell : shell; // the outermost shell shown
      scale = ((Math.min(W, H) * FIT) / reach) * view.zoom;
    }
    function project(x, y, z, out) {
      const x1 = x * cy + z * sy, z1 = -x * sy + z * cy;
      const y2 = y * cp - z1 * sp, z2 = y * sp + z1 * cp;
      const f = (reach * CAMERA) / (reach * CAMERA + z2); // perspective: nearer is bigger
      out.sx = W / 2 + x1 * scale * f; out.sy = H / 2 + y2 * scale * f; out.depth = z2; out.f = f;
      return out;
    }
    const fog = (n) => FOG_FAR + (FOG_NEAR - FOG_FAR) * Math.max(0, Math.min(1, 1 - (n.depth + reach) / (2 * reach))); // near is bright, far is faint
    const density = Math.max(DOT_MIN_SHARE, Math.sqrt(Math.min(1, DOTS_FULL_UPTO / Math.max(1, notes.length))));
    const size = (n) => n.r * n.f * (n === core ? 1 : density) * Math.max(ZOOM_SIZE_MIN, Math.min(ZOOM_SIZE_MAX, Math.sqrt(view.zoom)));

    function text(s, x, y, { size: fs = 11.5, weight = 500, colour = col.label, align = "left", alpha = 1 } = {}) {
      c.globalAlpha = alpha;
      c.font = `${weight} ${fs}px ${col.font}`;
      c.textAlign = align; c.textBaseline = "middle"; c.lineJoin = "round";
      c.lineWidth = 3; c.strokeStyle = col.halo; c.strokeText(s, x, y);
      c.fillStyle = colour; c.fillText(s, x, y);
      c.globalAlpha = 1;
    }
    // the core: a lit hexagon carrying leftoff's bookmark mark
    const hexagon = (x, y, r) => { c.beginPath(); for (let k = 0; k < 6; k++) { const a = -Math.PI / 2 + (k * Math.PI) / 3; c[k ? "lineTo" : "moveTo"](x + Math.cos(a) * r, y + Math.sin(a) * r); } c.closePath(); };
    function drawCore() {
      const x = core.sx, y = core.sy, r = size(core);
      const glow = c.createRadialGradient(x, y, r * 0.5, x, y, r * 4);
      glow.addColorStop(0, col.core); glow.addColorStop(1, "transparent");
      c.globalAlpha = 0.32; c.fillStyle = glow; c.beginPath(); c.arc(x, y, r * 4, 0, TAU); c.fill(); c.globalAlpha = 1;
      hexagon(x, y, r + 4); c.strokeStyle = col.core; c.lineWidth = 1.2; c.globalAlpha = 0.55; c.stroke(); c.globalAlpha = 1; // a thin outer edge
      const face = c.createLinearGradient(x - r, y - r, x + r, y + r); // light from the top left
      face.addColorStop(0, col.core); face.addColorStop(1, col.coreDeep);
      hexagon(x, y, r); c.fillStyle = face; c.fill();
      c.save(); hexagon(x, y, r); c.clip(); // the upper facet catches the light
      c.fillStyle = "rgba(255, 255, 255, 0.14)"; c.fillRect(x - r, y - r, r * 2, r * 0.9); c.restore();
      hexagon(x, y, r * 0.76); c.strokeStyle = "rgba(255, 255, 255, 0.3)"; c.lineWidth = 1; c.stroke();
      const w = r * 0.46, hgt = r * 0.66, x0 = x - w / 2, y0 = y - hgt / 2; // the bookmark
      c.beginPath(); c.moveTo(x0, y0); c.lineTo(x0 + w, y0); c.lineTo(x0 + w, y0 + hgt); c.lineTo(x, y0 + hgt * 0.72); c.lineTo(x0, y0 + hgt); c.closePath();
      c.fillStyle = "rgba(255, 255, 255, 0.95)"; c.fill();
    }
    // the project's name stays readable on top of everything
    const coreName = () => text(core.label, core.sx, core.sy + size(core) + 16, { size: 13.5, weight: 600, colour: col.labelLit, align: "center" });

    // ---------- signals ----------
    const signals = [], glows = [], flashes = [];
    let lastSignal = 0;
    const pickNote = () => { let r = Math.random() * weightSum; for (const n of notes) { r -= n.weight; if (r <= 0) return n; } return notes[notes.length - 1]; };
    const along = (a, b, t, out) => project(a.x + (b.x - a.x) * t, a.y + (b.y - a.y) * t, a.z + (b.z - a.z) * t, out);
    function drawSignal(s, t) {
      const head = along(s.from, s.to, t, {}), tail = along(s.from, s.to, Math.max(0, t - TRAIL), {});
      if (s.from === core && Math.hypot(head.sx - core.sx, head.sy - core.sy) < size(core) + 3) return; // still inside the hexagon
      const g = c.createLinearGradient(tail.sx, tail.sy, head.sx, head.sy);
      g.addColorStop(0, "transparent"); g.addColorStop(1, s.colour);
      c.globalAlpha = 0.5 + 0.5 * fog(head);
      c.beginPath(); c.moveTo(tail.sx, tail.sy); c.lineTo(head.sx, head.sy); c.strokeStyle = g; c.lineWidth = 2.2; c.lineCap = "round"; c.stroke();
      const halo = c.createRadialGradient(head.sx, head.sy, 0, head.sx, head.sy, 9 * head.f);
      halo.addColorStop(0, s.colour); halo.addColorStop(1, "transparent");
      c.fillStyle = halo; c.beginPath(); c.arc(head.sx, head.sy, 9 * head.f, 0, TAU); c.fill();
      c.fillStyle = "#ffffff"; c.beginPath(); c.arc(head.sx, head.sy, 1.6 * head.f, 0, TAU); c.fill(); // the bright point of the signal
      c.globalAlpha = 1;
    }

    // ---------- one frame ----------
    const born = performance.now();
    const tmp = {};
    function frame(now) {
      loop = 0;
      const dt = Math.min(64, now - (lastFrame || now)); lastFrame = now;
      const focus = selected || hovered;
      const still = !signalsOn; // the Animation switch is off: nothing moves by itself
      const intro = still ? 1 : Math.min(1, (now - born) / INTRO_MS + 0.0001);
      const flying = !still && now - born < INTRO_MS + FLY_MS;
      const moving = signalsOn && !document.hidden;

      // the camera: a turn to a selected memory, a glide after a drag, or the slow spin
      if (turning) {
        const t = Math.min(1, (now - turning.t0) / TURN_MS), e = easeInOut(t);
        view.yaw = turning.yaw0 + (turning.yaw - turning.yaw0) * e; view.pitch = turning.pitch0 + (turning.pitch - turning.pitch0) * e;
        if (t >= 1) turning = null;
      } else if (!press) {
        if (!still && Math.abs(vYaw) + Math.abs(vPitch) > STILL_BELOW) { view.yaw += vYaw; view.pitch += vPitch; vYaw *= GLIDE; vPitch *= GLIDE; }
        else if (moving && !focus) view.yaw += SPIN * dt / 1000;
      }
      view.pitch = Math.max(-PITCH_LIMIT, Math.min(PITCH_LIMIT, view.pitch));
      setup();

      // where everything is this frame (during the intro, memories fly out from the core)
      for (const n of nodes) {
        let k = 1;
        if (flying && n !== core) { const delay = (n.rank || 0) * INTRO_MS * 0.8 + (n.kind === "file" ? FLY_MS * 0.5 : 0); k = easeOutBack(Math.max(0, Math.min(1, (now - born - delay) / FLY_MS))); }
        n.k = k;
        project(n.x * k, n.y * k, n.z * k, n);
      }
      c.setTransform(dpr, 0, 0, dpr, 0, 0);
      c.clearRect(0, 0, W, H);
      const lit = new Set(focus && focus !== core ? [focus, ...focus.nbr.map((i) => nodes[i])] : []);
      const dimmed = lit.size > 0;
      // With a memory or file picked, signals run only along its own links:
      // core → that memory → its files, or core → each memory naming that
      // file → the file. Everything else stops at once.
      const path = dimmed ? focus : null;
      const onPath = (from, to) => !path || (path.kind === "note"
        ? (from === core && to === path) || from === path
        : (from === core && path.nbr.includes(to.i)) || to === path);
      if (path) {
        for (const list of [signals, glows]) for (let i = list.length - 1; i >= 0; i--) if (!onPath(list[i].from, list[i].to)) list.splice(i, 1);
        for (let i = flashes.length - 1; i >= 0; i--) if (!lit.has(flashes[i].n)) flashes.splice(i, 1);
      }

      // links, far ones fainter (a few batches by depth keep this fast)
      const buckets = [[], [], [], []];
      for (const [a, b] of links) {
        if (!visible(a) || !visible(b) || b.k <= 0.01) continue;
        if (dimmed && lit.has(a) && lit.has(b) && (a === focus || b === focus)) continue; // drawn lit below
        const d = (fog(a) + fog(b)) / 2;
        buckets[Math.min(3, Math.floor(d * 4))].push(a, b);
      }
      c.strokeStyle = col.edge; c.lineWidth = 0.8;
      const crowd = Math.sqrt(Math.min(1, LINKS_CLEAR_UPTO / Math.max(1, notes.length)));
      buckets.forEach((list, q) => {
        if (!list.length) return;
        c.globalAlpha = (0.08 + q * 0.07) * crowd * (dimmed ? DIM * 2 : 1);
        c.beginPath();
        for (let i = 0; i < list.length; i += 2) { c.moveTo(list[i].sx, list[i].sy); c.lineTo(list[i + 1].sx, list[i + 1].sy); }
        c.stroke();
      });
      c.globalAlpha = 1;
      // links glowing after a signal passed
      for (let i = glows.length - 1; i >= 0; i--) {
        const g = glows[i], t = (now - g.t0) / AFTERGLOW_MS;
        if (t >= 1) { glows.splice(i, 1); continue; }
        c.globalAlpha = (1 - t) * 0.55 * fog(g.to);
        c.strokeStyle = g.colour; c.lineWidth = 1.4;
        c.beginPath(); c.moveTo(g.from.sx, g.from.sy); c.lineTo(g.to.sx, g.to.sy); c.stroke();
      }
      c.globalAlpha = 1;
      if (dimmed) {
        c.strokeStyle = col.edgeLit; c.lineWidth = 1.6;
        c.beginPath();
        for (const m of lit) if (m !== focus && visible(m)) { c.moveTo(focus.sx, focus.sy); c.lineTo(m.sx, m.sy); }
        if (focus.kind === "file") for (const m of lit) if (m.kind === "note") { c.moveTo(core.sx, core.sy); c.lineTo(m.sx, m.sy); } // the way in from the core
        c.stroke();
      }

      // orbit rings and dots, far to near, the core in between
      const order = nodes.filter((n) => n !== core && visible(n) && n.k > 0.01).sort((a, b) => b.depth - a.depth);
      let coreDone = false;
      for (const n of order) {
        if (!coreDone && n.depth < 0) { drawCore(); coreDone = true; }
        c.globalAlpha = (dimmed && !lit.has(n) ? DIM : fog(n)) * Math.min(1, n.k * 1.5);
        c.beginPath(); c.arc(n.sx, n.sy, size(n), 0, TAU); c.fillStyle = n.colour; c.fill();
      }
      c.globalAlpha = 1;
      if (!coreDone) drawCore();

      // signals: core to a memory, then on to every file it names
      const targets = !path ? null : path.kind === "note" ? [path] : path.nbr.map((j) => nodes[j]).filter((m) => m.kind === "note");
      if (moving && intro >= 1 && !flying && now - lastSignal > SIGNAL_EVERY_MS && signals.filter((s) => s.from === core).length < (path ? PATH_SIGNALS_MAX : SIGNALS_MAX)) {
        lastSignal = now;
        const n = targets ? targets[Math.floor(Math.random() * targets.length)] : pickNote();
        signals.push({ from: core, to: n, t0: now, ms: SIGNAL_MS, colour: n.colour });
      }
      for (let i = signals.length - 1; i >= 0; i--) {
        const s = signals[i], t = (now - s.t0) / s.ms;
        if (t >= 1) {
          signals.splice(i, 1);
          flashes.push({ n: s.to, t0: now });
          glows.push({ from: s.from, to: s.to, t0: now, colour: s.colour });
          if (s.to.kind === "note" && showFiles) {
            const on = path?.kind === "file" ? [path] : s.to.nbr.map((j) => nodes[j]).filter((m) => m.kind === "file").slice(0, BRANCHES_MAX);
            on.forEach((f) => signals.push({ from: s.to, to: f, t0: now, ms: BRANCH_MS, colour: s.colour }));
          }
          continue;
        }
        if (visible(s.to)) drawSignal(s, easeInOut(t));
      }
      for (let i = flashes.length - 1; i >= 0; i--) {
        const a = flashes[i], t = (now - a.t0) / ARRIVE_MS;
        if (t >= 1) { flashes.splice(i, 1); continue; }
        const r = size(a.n);
        c.globalAlpha = (1 - t) * fog(a.n); c.strokeStyle = a.n.colour; c.lineWidth = 1.6;
        c.beginPath(); c.arc(a.n.sx, a.n.sy, r + 2 + 12 * easeOut(t), 0, TAU); c.stroke();
      }
      c.globalAlpha = 1;

      // names: the project's, the highlighted ones, and the nearest memories once zoomed in
      coreName();
      if (dimmed) {
        c.strokeStyle = col.ring; c.lineWidth = 1.5; c.beginPath(); c.arc(focus.sx, focus.sy, size(focus) + 4, 0, TAU); c.stroke();
        for (const m of lit) if (m !== core && visible(m)) {
          const right = m.sx >= core.sx;
          text(m.label, m.sx + (right ? size(m) + 6 : -size(m) - 6), m.sy, { colour: col.labelLit, weight: m === focus ? 600 : 500, align: right ? "left" : "right" });
        }
      } else if (view.zoom >= LABEL_ZOOM) {
        const taken = [];
        for (const n of order.slice().reverse()) {
          if (taken.length >= FRONT_LABELS) break;
          if (n.kind !== "note" || n.depth > 0) continue;
          if (taken.some(([x, y]) => Math.abs(x - n.sx) < LABEL_GAP_X && Math.abs(y - n.sy) < LABEL_GAP_Y)) continue;
          taken.push([n.sx, n.sy]);
          const right = n.sx >= core.sx;
          text(n.label, n.sx + (right ? size(n) + 6 : -size(n) - 6), n.sy, { align: right ? "left" : "right", alpha: fog(n) });
        }
      }

      const busy = flying || turning || press || (!still && Math.abs(vYaw) + Math.abs(vPitch) > STILL_BELOW) || moving || signals.length || flashes.length || glows.length;
      if (busy) loop = requestAnimationFrame(frame);
    }
    function wake() { if (!loop) loop = requestAnimationFrame(frame); }

    // Turning a node to the front: after the yaw turn a point at azimuth φ sits
    // at angle φ + yaw, so φ + yaw = π + FRONT_ANGLE puts it in front, a little
    // left; the pitch then levels it (y·cos p = z₁·sin p).
    function faceFront(n) {
      const yaw = Math.PI + FRONT_ANGLE - Math.atan2(n.x, n.z);
      const z1 = -Math.hypot(n.x, n.z) * Math.cos(FRONT_ANGLE);
      const pitch = Math.max(-PITCH_LIMIT, Math.min(PITCH_LIMIT, Math.atan(n.y / (z1 || -1e-6))));
      let to = yaw; while (to - view.yaw > Math.PI) to -= TAU; while (to - view.yaw < -Math.PI) to += TAU;
      vYaw = vPitch = 0;
      if (!signalsOn) { view.yaw = to; view.pitch = pitch; wake(); return; } // no turning when animation is off
      turning = { yaw0: view.yaw, pitch0: view.pitch, yaw: to, pitch, t0: performance.now() };
      wake();
    }
    function hit(px, py) {
      let best = null, bestD = Infinity;
      for (const n of nodes) {
        if (!visible(n) || n.sx === undefined) continue;
        const d = Math.hypot(n.sx - px, n.sy - py);
        if (d <= size(n) + HIT_SLOP && (d < bestD || (best && n.depth < best.depth && d <= size(n)))) { best = n; bestD = d; }
      }
      return best;
    }

    // ---------- pointer, wheel and touch: turn, zoom, pinch, hover, click ----------
    const pointers = new Map();
    let press = null;
    const local = (e) => { const r = canvas.getBoundingClientRect(); return [e.clientX - r.left, e.clientY - r.top]; };
    canvas.addEventListener("pointerdown", (e) => {
      canvas.setPointerCapture(e.pointerId);
      const [x, y] = local(e);
      pointers.set(e.pointerId, [x, y]);
      turning = null; vYaw = vPitch = 0;
      if (pointers.size === 2) { const [a, b] = [...pointers.values()]; press = { pinch: Math.max(1, Math.hypot(a[0] - b[0], a[1] - b[1])), moved: true }; return; }
      press = { x, y, lx: x, ly: y, node: hit(x, y), moved: false };
      wake();
    });
    canvas.addEventListener("pointermove", (e) => {
      const [x, y] = local(e);
      if (pointers.has(e.pointerId)) pointers.set(e.pointerId, [x, y]);
      if (press?.pinch && pointers.size === 2) { // pinch: zoom by the change in finger distance
        const [a, b] = [...pointers.values()], d = Math.max(1, Math.hypot(a[0] - b[0], a[1] - b[1]));
        view.zoom = Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, view.zoom * (d / press.pinch)));
        press.pinch = d; wake();
        return;
      }
      if (press && !press.pinch) {
        if (!press.moved && Math.hypot(x - press.x, y - press.y) < DRAG_TOLERANCE) return;
        press.moved = true;
        vYaw = (x - press.lx) * DRAG_TURN; vPitch = -(y - press.ly) * DRAG_TURN;
        view.yaw += vYaw; view.pitch += vPitch;
        press.lx = x; press.ly = y;
        wake();
        return;
      }
      const n = hit(x, y);
      canvas.style.cursor = n ? "pointer" : "grab";
      if (n !== hovered) { hovered = n; wake(); }
    });
    canvas.addEventListener("pointerup", (e) => {
      pointers.delete(e.pointerId);
      if (!press) return;
      const p = press;
      if (pointers.size === 1) { const [[x, y]] = [...pointers.values()]; press = { x, y, lx: x, ly: y, node: null, moved: true }; return; } // a pinch ended; the other finger turns on
      press = pointers.size ? press : null;
      if (!pointers.size && !p.moved) { vYaw = vPitch = 0; select(p.node, !!p.node); }
      if (!signalsOn) vYaw = vPitch = 0; // no glide when animation is off
      wake();
    });
    canvas.addEventListener("pointercancel", (e) => { pointers.delete(e.pointerId); press = null; });
    canvas.addEventListener("pointerleave", () => { if (hovered && !press) { hovered = null; wake(); } });
    canvas.addEventListener("dblclick", (e) => { const n = hit(...local(e)); if (n) open(n); });
    canvas.addEventListener("wheel", (e) => { e.preventDefault(); view.zoom = Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, view.zoom * Math.exp(-e.deltaY * WHEEL_ZOOM))); wake(); }, { passive: false });

    const observer = new ResizeObserver(() => resize());
    observer.observe(stage);
    const onTheme = new MutationObserver(() => { col = palette(); for (const n of notes) n.colour = col.note(n.type); for (const f of files) f.colour = col.file; wake(); });
    onTheme.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    const onVisible = () => wake();
    document.addEventListener("visibilitychange", onVisible);
    resize();

    return {
      nodes, counts, wake,
      setMotion() { if (!signalsOn) { signals.length = glows.length = flashes.length = 0; turning = null; vYaw = vPitch = 0; } wake(); },
      changed: () => { if (selected && !visible(selected)) select(null); wake(); },
      fit: () => { view.zoom = 1; vYaw = vPitch = 0; if (!signalsOn) { view.pitch = START_PITCH; wake(); return; } turning = { yaw0: view.yaw, pitch0: view.pitch, yaw: view.yaw, pitch: START_PITCH, t0: performance.now() }; wake(); },
      zoomBy: (f) => { view.zoom = Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, view.zoom * f)); wake(); },
      centre: (n) => { if (n !== core) { faceFront(n); view.zoom = Math.max(view.zoom, CENTRE_ZOOM); } },
      destroy() {
        observer.disconnect(); onTheme.disconnect(); document.removeEventListener("visibilitychange", onVisible);
        cancelAnimationFrame(loop); canvas.remove();
      },
    };
  }

  await load();
}
