// Memory map: draws every cluster of the card, colour-coded by what it holds,
// and replays read traces recorded in WASM (page reads + FAT lookups) on top.
"use strict";

const MemMap = (() => {
  const $ = (id) => document.getElementById(id);

  // Region codes — must match ps2mc.Region in ps2mc/layout.go.
  const R = { RESERVED: 0, SUPER: 1, IFC: 2, FAT: 3, DIR: 4, FILE: 5, FREE: 6, ORPHAN: 7, BACKUP: 8, BEYOND: 9 };
  const REGION = {
    [R.SUPER]:    { name: "Superblock", color: "#c98500", desc: "Page 0: magic, geometry, IFC list" },
    [R.IFC]:      { name: "Indirect FAT (IFC)", color: "#d95926", desc: "Lists which clusters hold the FAT" },
    [R.FAT]:      { name: "FAT", color: "#e66767", desc: "One uint32 per allocatable cluster: next cluster / EOF / free" },
    [R.DIR]:      { name: "Directory", color: "#3987e5", desc: "512-byte directory entries, 2 per cluster" },
    [R.FILE]:     { name: "File data", color: "#199e70", desc: "" },
    [R.ORPHAN]:   { name: "Allocated, unreferenced", color: "#8a6f9e", hatch: true, desc: "FAT marks it used but no directory entry points to it" },
    [R.FREE]:     { name: "Free", color: "#22262e", desc: "Allocatable, FAT entry is free" },
    [R.RESERVED]: { name: "Reserved / unused system", color: "#3a3f4a", desc: "Rest of erase block 0 and gaps before the allocatable area" },
    [R.BACKUP]:   { name: "Backup block", color: "#556072", hatch: true, desc: "Erase-block backup used while writing" },
    [R.BEYOND]:   { name: "Past allocatable end", color: "#2e323b", hatch: true, desc: "" },
  };
  // Per-file colours: fixed order, never cycled; files past the 4th fold into "other".
  const FILE_COLORS = ["#199e70", "#9085e9", "#d55181", "#008300"];
  const OTHER_FILE = "#4f7d73";
  const KIND_COLOR = { superblock: "#c98500", ifc: "#d95926", fat: "#e66767", dir: "#3987e5", file: "#199e70" };
  const KIND_LABEL = { superblock: "superblock", ifc: "IFC", fat: "FAT", dir: "directory", file: "file data" };

  const COLS = 128;        // clusters per row = 16 erase blocks of 8 clusters
  const BLOCK_GAP = 3;     // extra px between erase blocks

  const st = {
    info: null, layout: null, traces: [], trace: null, step: 0,
    playing: false, speed: 0, raf: 0, lastT: 0, acc: 0,
    pageHits: null, pageLast: null, selected: -1, hover: -1,
    cell: 7, rows: 0, cpb: 8, base: null, fileColor: [],
  };

  // ─── geometry ──────────────────────────────────────────────────────────────
  function geom() {
    const wrap = $("mapWrap");
    const w = Math.max(320, wrap.clientWidth);
    st.cpb = st.info.pagesPerBlock / st.info.pagesPerCluster;
    const gaps = (COLS / st.cpb - 1) * BLOCK_GAP;
    st.cell = Math.max(3, Math.floor((w - gaps) / COLS));
    st.rows = Math.ceil(st.info.clustersPerCard / COLS);
    st.width = COLS * st.cell + gaps;
    st.height = st.rows * st.cell;
  }
  const cx = (c) => (c % COLS) * st.cell + Math.floor((c % COLS) / st.cpb) * BLOCK_GAP;
  const cy = (c) => Math.floor(c / COLS) * st.cell;
  function clusterAt(x, y) {
    const row = Math.floor(y / st.cell);
    if (row < 0 || row >= st.rows) return -1;
    const blockW = st.cpb * st.cell + BLOCK_GAP;
    const blk = Math.floor(x / blockW), inX = x - blk * blockW;
    if (inX >= st.cpb * st.cell || blk >= COLS / st.cpb || x < 0) return -1;
    const c = row * COLS + blk * st.cpb + Math.floor(inX / st.cell);
    return c < st.info.clustersPerCard ? c : -1;
  }

  // ─── colours ───────────────────────────────────────────────────────────────
  function colorOf(c) {
    const r = st.layout.regions[c];
    if (r === R.FILE) return st.fileColor[st.layout.ownerOf[c]] || OTHER_FILE;
    return REGION[r].color;
  }

  function buildBase() {
    const dpr = window.devicePixelRatio || 1;
    const b = document.createElement("canvas");
    b.width = st.width * dpr; b.height = st.height * dpr;
    const g = b.getContext("2d");
    g.scale(dpr, dpr);
    const s = st.cell - 1;
    for (let c = 0; c < st.info.clustersPerCard; c++) {
      const x = cx(c), y = cy(c);
      g.fillStyle = colorOf(c);
      g.fillRect(x, y, s, s);
      if (REGION[st.layout.regions[c]].hatch && s >= 4) {
        g.strokeStyle = "rgba(0,0,0,.45)"; g.lineWidth = 1;
        g.beginPath(); g.moveTo(x, y + s); g.lineTo(x + s, y); g.stroke();
      }
    }
    st.base = b;
  }

  // ─── public: load a card ───────────────────────────────────────────────────
  function load(info, openTrace) {
    const res = ps2mc.layout();
    if (!res.ok) { console.warn("layout:", res.error); return; }
    st.info = info;
    st.layout = res;
    st.selected = -1;
    // Assign file colours in chain order of appearance on the card.
    let k = 0;
    st.fileColor = res.owners.map((o) => (o.isDir ? null : FILE_COLORS[k++] || OTHER_FILE));
    st.traces = [];
    $("memmap").hidden = false;
    geom();
    buildBase();
    sizeCanvas();
    renderLegend();
    renderOwners();
    addTrace("Card open: superblock → IFC → FAT → directories", openTrace, true);
    inspect(-1);
  }

  function sizeCanvas() {
    const dpr = window.devicePixelRatio || 1;
    const c = $("mapCanvas");
    c.width = st.width * dpr; c.height = st.height * dpr;
    c.style.width = st.width + "px"; c.style.height = st.height + "px";
    const tl = $("timeline");
    tl.style.width = st.width + "px";
  }

  // ─── legend + owner table ──────────────────────────────────────────────────
  function regionCounts() {
    const n = {};
    for (const r of st.layout.regions) n[r] = (n[r] || 0) + 1;
    return n;
  }

  function renderLegend() {
    const counts = regionCounts();
    const el = $("mapLegend");
    el.replaceChildren();
    for (const r of [R.SUPER, R.IFC, R.FAT, R.DIR, R.ORPHAN, R.FREE, R.RESERVED, R.BACKUP, R.BEYOND]) {
      if (!counts[r]) continue;
      el.append(legendItem(REGION[r].color, REGION[r].name, `${counts[r]} cl.`, REGION[r].desc, REGION[r].hatch));
    }
    st.layout.owners.forEach((o, i) => {
      if (o.isDir || !st.fileColor[i] || st.fileColor[i] === OTHER_FILE) return;
      const it = legendItem(st.fileColor[i], o.path.replace(/^\//, ""), `${o.chain.length} cl.`, "File data — click to select its chain");
      it.classList.add("clickable");
      it.addEventListener("click", () => select(i));
      el.append(it);
    });
    if (st.fileColor.includes(OTHER_FILE)) el.append(legendItem(OTHER_FILE, "Other files", "", ""));
  }

  function legendItem(color, name, extra, title, hatch) {
    const d = document.createElement("span");
    d.className = "lg";
    d.title = title || "";
    const sw = document.createElement("i");
    sw.style.background = color;
    if (hatch) sw.classList.add("hatch");
    const t = document.createElement("span");
    t.textContent = name;
    const m = document.createElement("span");
    m.className = "muted";
    m.textContent = extra;
    d.append(sw, t, m);
    return d;
  }

  function fragments(chain) {
    let f = chain.length ? 1 : 0;
    for (let i = 1; i < chain.length; i++) if (chain[i] !== chain[i - 1] + 1) f++;
    return f;
  }

  function renderOwners() {
    const body = $("ownerRows");
    body.replaceChildren();
    st.layout.owners.forEach((o, i) => {
      const tr = document.createElement("tr");
      tr.className = "clickable" + (i === st.selected ? " sel" : "");
      const sw = document.createElement("i");
      sw.className = "sw";
      sw.style.background = o.isDir ? REGION[R.DIR].color : st.fileColor[i];
      const name = document.createElement("td");
      name.append(sw, document.createTextNode((o.isDir ? "📁 " : "") + o.path));
      if (o.error) name.append(` ⚠ ${o.error}`);
      const ch = o.chain;
      const range = ch.length ? `${ch[0] - st.info.allocOffset} → ${ch[ch.length - 1] - st.info.allocOffset}` : "—";
      tr.append(name,
        cell(o.isDir ? `${o.length} entries` : fmtSize(o.length)),
        cell(String(ch.length)), cell(String(fragments(ch))), cell(range, "mono"));
      tr.addEventListener("click", () => select(i === st.selected ? -1 : i));
      body.append(tr);
    });
  }
  const cell = (t, cls) => { const td = document.createElement("td"); td.textContent = t; if (cls) td.className = cls; return td; };

  function select(i) {
    st.selected = i;
    renderOwners();
    if (i >= 0 && st.layout.owners[i].chain.length) inspect(st.layout.owners[i].chain[0]);
    draw();
  }

  // ─── traces ────────────────────────────────────────────────────────────────
  function addTrace(name, trace, play) {
    if (!trace || !trace.count) return;
    st.traces.push({ name, trace });
    const sel = $("traceSel");
    sel.replaceChildren(...st.traces.map((t, i) => {
      const o = document.createElement("option");
      o.value = i;
      o.textContent = `${t.name} (${t.trace.count} steps)`;
      return o;
    }));
    sel.value = st.traces.length - 1;
    useTrace(st.traces.length - 1, play);
  }

  function traceFile(path) {
    const res = ps2mc.traceFile(path);
    if (!res.ok) return alert(res.error);
    addTrace(`Read ${path}`, res.trace, true);
    $("memmap").scrollIntoView({ behavior: "smooth" });
  }

  function useTrace(i, play) {
    const t = st.traces[i] && st.traces[i].trace;
    if (!t) return;
    st.trace = t;
    const pages = st.info.clustersPerCard * st.info.pagesPerCluster;
    st.pageHits = new Uint32Array(pages);
    st.pageLast = new Int32Array(pages).fill(-1);
    st.step = 0;
    $("scrub").max = t.count;
    st.speed = Math.max(4, t.count / 10); // whole trace in ~10 s
    $("speed").value = "auto";
    drawTimeline();
    renderSummary();
    setStep(play ? 0 : t.count);
    setPlaying(!!play);
  }

  // Applies events [from, to) to the per-page hit counters.
  function apply(from, to) {
    const t = st.trace;
    for (let i = from; i < to; i++) {
      if (t.op[i] !== 0) continue;
      st.pageHits[t.page[i]]++;
      st.pageLast[t.page[i]] = i;
    }
  }

  function setStep(n) {
    n = Math.max(0, Math.min(st.trace.count, Math.floor(n)));
    if (n < st.step) { st.pageHits.fill(0); st.pageLast.fill(-1); apply(0, n); }
    else apply(st.step, n);
    st.step = n;
    $("scrub").value = n;
    describe();
    draw();
  }

  function setPlaying(p) {
    if (p && st.step >= st.trace.count) setStep(0);
    st.playing = p;
    $("playBtn").textContent = p ? "❚❚ Pause" : "▶ Play";
    cancelAnimationFrame(st.raf);
    if (p) { st.lastT = performance.now(); st.acc = 0; st.raf = requestAnimationFrame(tick); }
  }

  function tick(now) {
    st.acc += ((now - st.lastT) / 1000) * st.speed;
    st.lastT = now;
    const n = Math.floor(st.acc);
    if (n > 0) { st.acc -= n; setStep(st.step + n); }
    if (st.step >= st.trace.count) return setPlaying(false);
    st.raf = requestAnimationFrame(tick);
  }

  function kindAt(i) { return st.trace.kinds[st.trace.kind[i]]; }

  function drawTimeline() {
    const c = $("timeline"), t = st.trace;
    const w = st.width, dpr = window.devicePixelRatio || 1;
    c.width = w * dpr; c.height = 10 * dpr;
    const g = c.getContext("2d");
    g.scale(dpr, dpr);
    for (let x = 0; x < w; x++) {
      const i = Math.min(t.count - 1, Math.floor((x / w) * t.count));
      g.fillStyle = t.op[i] === 1 ? "#5b6170" : KIND_COLOR[kindAt(i)] || "#888";
      g.fillRect(x, 0, 1, 10);
    }
  }

  function renderSummary() {
    const t = st.trace, by = {};
    let lookups = 0;
    for (let i = 0; i < t.count; i++) {
      if (t.op[i] === 1) { lookups++; continue; }
      const k = kindAt(i);
      by[k] = (by[k] || 0) + 1;
    }
    const el = $("traceSummary");
    el.replaceChildren();
    for (const k of ["superblock", "ifc", "fat", "dir", "file"]) {
      if (!by[k]) continue;
      el.append(legendItem(KIND_COLOR[k], KIND_LABEL[k], `${by[k]} pages · ${fmtSize(by[k] * st.info.pageLen)}`, ""));
    }
    el.append(legendItem("#5b6170", "FAT lookups", `${lookups} (from RAM cache)`, "Following a chain consults the cached FAT, not the card"));
    if (t.truncated) el.append(" (trace truncated)");
  }

  // ─── description of the current step ──────────────────────────────────────
  const hex = (v, w = 8) => "0x" + (v >>> 0).toString(16).toUpperCase().padStart(w, "0");
  const ownerName = (c) => { const o = st.layout.ownerOf[c]; return o >= 0 ? st.layout.owners[o].path : null; };

  function describe() {
    const t = st.trace, i = st.step - 1;
    $("stepLabel").textContent = `Step ${st.step} / ${t.count}`;
    const el = $("stepText");
    if (i < 0) { el.textContent = "Press Play (or use ← →) to replay how the reader walks the card."; return; }
    const k = kindAt(i), c = t.cluster[i], a = t.alloc[i];
    if (t.op[i] === 1) {
      const v = t.value[i];
      const next = v === 0xFFFFFFFF ? "end of chain (EOF)"
        : v & 0x80000000 ? `next = alloc ${v & 0x7FFFFFFF} (abs cluster ${(v & 0x7FFFFFFF) + st.info.allocOffset})`
        : "free (broken chain!)";
      const fc = fatHome(a);
      el.textContent = `FAT lookup  FAT[${a}] = ${hex(v)} → ${next}.  Entry lives in FAT cluster ${fc.cluster} at byte ${fc.byte}; served from the in-memory FAT copy (no card read).`;
      return;
    }
    const stride = t.pageStride || st.info.pageLen;
    const off = t.page[i] * stride;
    const where = `page ${t.page[i]} (cluster ${c}${a >= 0 ? `, alloc ${a}` : ""}) @ file offset ${hex(off, 6)}–${hex(off + st.info.pageLen - 1, 6)}`;
    const spare = st.info.spareSize ? ` — skip ${st.info.spareSize} spare bytes after it` : "";
    const why = {
      superblock: "Superblock: magic, page/cluster/block sizes, alloc offset, IFC list.",
      ifc: "Indirect FAT cluster: array of FAT cluster numbers.",
      fat: `FAT cluster: entries for alloc ${fatRange(c)}.`,
      dir: `Directory${ownerName(c) ? ` ${ownerName(c)}` : ""}: 512-byte entries (name, mode, size, first cluster).`,
      file: `Data of ${ownerName(c) || t.paths[t.path[i]]}.`,
    }[k] || k;
    el.textContent = `Read ${where}${spare}.  ${why}`;
  }

  function fatRange(c) {
    const idx = Array.from(st.layout.fatClusters).indexOf(c);
    if (idx < 0) return "?";
    const epc = st.info.clusterSize / 4;
    return `${idx * epc}…${idx * epc + epc - 1}`;
  }

  // Where FAT entry `a` is stored (double indirection IFC → FAT).
  function fatHome(a) {
    const epc = st.info.clusterSize / 4;
    const ind = Math.floor(a / epc);
    return {
      dbl: Math.floor(ind / epc), ind, off: a % epc,
      ifc: st.layout.ifcClusters[Math.floor(ind / epc)],
      cluster: st.layout.fatClusters[ind], byte: (a % epc) * 4,
    };
  }

  // ─── drawing ───────────────────────────────────────────────────────────────
  function draw() {
    if (!st.base) return;
    const c = $("mapCanvas"), g = c.getContext("2d");
    const dpr = window.devicePixelRatio || 1;
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, st.width, st.height);
    g.drawImage(st.base, 0, 0, st.width, st.height);
    const s = st.cell - 1, half = s / 2;
    const t = st.trace;

    // Pages already read: bright overlay; the most recent ones glow more.
    if (t && st.step > 0) {
      const ppc = st.info.pagesPerCluster;
      const pw = s / ppc;
      for (let p = 0; p < st.pageHits.length; p++) {
        if (!st.pageHits[p]) continue;
        const cl = Math.floor(p / ppc), age = st.step - st.pageLast[p];
        const fresh = Math.max(0, 1 - age / 60);
        g.fillStyle = `rgba(255,255,255,${0.35 + 0.6 * fresh})`;
        g.fillRect(cx(cl) + (p % ppc) * pw, cy(cl), Math.max(1, pw), s);
      }
    }

    // Selected owner: dim everything else, draw its chain as a path.
    if (st.selected >= 0) {
      const chain = st.layout.owners[st.selected].chain;
      const own = new Set(chain);
      g.fillStyle = "rgba(10,12,16,.6)";
      for (let cl = 0; cl < st.info.clustersPerCard; cl++) if (!own.has(cl)) g.fillRect(cx(cl), cy(cl), s, s);
      g.strokeStyle = "rgba(255,255,255,.8)"; g.lineWidth = 1.5;
      g.beginPath();
      chain.forEach((cl, j) => (j ? g.lineTo : g.moveTo).call(g, cx(cl) + half, cy(cl) + half));
      g.stroke();
      if (chain.length) ring(g, chain[0], "#ffffff", 2);
    }

    // Current step.
    if (t && st.step > 0) {
      const i = st.step - 1, cl = t.cluster[i];
      if (t.op[i] === 1) {
        const a = t.alloc[i], v = t.value[i];
        const home = fatHome(a);
        ring(g, cl, "#ffffff", 2, true);
        if (home.cluster !== undefined) ring(g, home.cluster, KIND_COLOR.fat, 2);
        if (v !== 0xFFFFFFFF && v & 0x80000000) arrow(g, cl, (v & 0x7FFFFFFF) + st.info.allocOffset);
      } else {
        ring(g, cl, KIND_COLOR[kindAt(i)] || "#fff", 2);
      }
    }
    if (st.hover >= 0) ring(g, st.hover, "#ffffff", 1);
  }

  function ring(g, cl, color, w, dashed) {
    const s = st.cell - 1, pad = w + 1;
    g.save();
    g.strokeStyle = "#0d0f13"; g.lineWidth = w + 2;
    g.strokeRect(cx(cl) - pad, cy(cl) - pad, s + pad * 2, s + pad * 2);
    g.strokeStyle = color; g.lineWidth = w;
    if (dashed) g.setLineDash([3, 2]);
    g.strokeRect(cx(cl) - pad, cy(cl) - pad, s + pad * 2, s + pad * 2);
    g.restore();
  }

  function arrow(g, from, to) {
    const h = (st.cell - 1) / 2;
    const x1 = cx(from) + h, y1 = cy(from) + h, x2 = cx(to) + h, y2 = cy(to) + h;
    if (Math.hypot(x2 - x1, y2 - y1) < st.cell * 1.5) return; // adjacent: the ring says enough
    g.save();
    g.strokeStyle = "#ffffff"; g.fillStyle = "#ffffff"; g.lineWidth = 1.5;
    g.beginPath(); g.moveTo(x1, y1); g.lineTo(x2, y2); g.stroke();
    const ang = Math.atan2(y2 - y1, x2 - x1);
    g.beginPath(); g.moveTo(x2, y2);
    g.lineTo(x2 - 7 * Math.cos(ang - 0.4), y2 - 7 * Math.sin(ang - 0.4));
    g.lineTo(x2 - 7 * Math.cos(ang + 0.4), y2 - 7 * Math.sin(ang + 0.4));
    g.fill();
    g.restore();
  }

  // ─── tooltip + inspector ───────────────────────────────────────────────────
  function clusterFacts(c) {
    const i = st.info, a = c - i.allocOffset;
    const ppc = i.pagesPerCluster, stride = i.pageLen + i.spareSize;
    const p0 = c * ppc, off = p0 * stride;
    const r = st.layout.regions[c];
    const facts = [
      ["Cluster", `${c}${a >= 0 && a < st.layout.fat.length ? `  (alloc ${a})` : ""}`],
      ["Erase block", `${Math.floor(c / st.cpb)}  (cluster ${c % st.cpb} of ${st.cpb})`],
      ["Pages", `${p0}–${p0 + ppc - 1}`],
      ["File bytes", `${hex(off, 6)}–${hex(off + ppc * stride - 1, 6)}`],
      ["Region", r === R.FILE ? "File data" : REGION[r].name],
    ];
    const o = ownerName(c);
    if (o) {
      const ow = st.layout.owners[st.layout.ownerOf[c]];
      facts.push(["Owner", o], ["Chain pos", `${ow.chain.indexOf(c) + 1} of ${ow.chain.length}`]);
    }
    if (a >= 0 && a < st.layout.fat.length) {
      const v = st.layout.fat[a];
      facts.push(["FAT entry", `${hex(v)}  ${v === 0xFFFFFFFF ? "EOF" : v & 0x80000000 ? `→ ${v & 0x7FFFFFFF}` : "free"}`]);
    }
    if (st.pageHits && (st.pageHits[p0] || st.pageHits[p0 + 1])) {
      facts.push(["Reads so far", Array.from({ length: ppc }, (_, k) => st.pageHits[p0 + k]).join(" + ")]);
    }
    return facts;
  }

  function showTip(e, c) {
    const tip = $("mapTip");
    if (c < 0) { tip.hidden = true; return; }
    tip.replaceChildren(...clusterFacts(c).map(([k, v]) => {
      const d = document.createElement("div");
      const b = document.createElement("span"); b.className = "muted"; b.textContent = k + " ";
      d.append(b, v);
      return d;
    }));
    tip.hidden = false;
    const wrap = $("mapWrap").getBoundingClientRect();
    let x = e.clientX - wrap.left + 14, y = e.clientY - wrap.top + 14;
    if (x + tip.offsetWidth > wrap.width) x -= tip.offsetWidth + 28;
    tip.style.left = x + "px"; tip.style.top = y + "px";
  }

  // Inspector: how a cluster's address is resolved, and its raw pages.
  function inspect(c) {
    const el = $("inspector");
    if (c < 0) { el.hidden = true; return; }
    el.hidden = false;
    const i = st.info, a = c - i.allocOffset, ppc = i.pagesPerCluster, stride = i.pageLen + i.spareSize;
    const lines = [`Cluster ${c}` + (ownerName(c) ? ` — ${ownerName(c)}` : ` — ${REGION[st.layout.regions[c]].name}`), ""];
    lines.push("How the reader finds it");
    if (a >= 0 && a < st.layout.fat.length) {
      const h = fatHome(a);
      lines.push(
        `  absolute cluster = alloc ${a} + alloc_offset ${i.allocOffset} = ${c}`,
        `  first page       = ${c} × ${ppc} pages/cluster = ${c * ppc}`,
        `  file offset      = page ${c * ppc} × ${stride} bytes/page${i.spareSize ? ` (${i.pageLen} data + ${i.spareSize} spare)` : ""} = ${hex(c * ppc * stride, 6)}`,
        "",
        `  next cluster: FAT[${a}]`,
        `    superblock.ifc_list[${h.dbl}]            → IFC cluster ${h.ifc}`,
        `    IFC cluster ${h.ifc} entry[${h.ind}] (byte ${h.ind * 4})  → FAT cluster ${h.cluster}`,
        `    FAT cluster ${h.cluster} entry[${h.off}] (byte ${h.byte}) = ${hex(st.layout.fat[a])}`,
      );
    } else {
      lines.push(`  system area (below alloc_offset ${i.allocOffset} or past the allocatable end): addressed directly`,
        `  file offset = cluster ${c} × ${ppc} × ${stride} = ${hex(c * ppc * stride, 6)}`);
    }
    $("inspText").textContent = lines.join("\n");

    // Raw page bytes: data area then the spare/ECC area that the reader skips.
    const pre = $("inspHex");
    pre.replaceChildren();
    for (let k = 0; k < ppc; k++) {
      const res = ps2mc.rawPage(c * ppc + k);
      if (!res.ok) continue;
      const head = document.createElement("div");
      head.className = "muted";
      head.textContent = `page ${c * ppc + k} @ ${hex(res.offset, 6)} — ${res.data.length} data bytes` +
        (res.spare.length ? ` + ${res.spare.length} spare (ECC) bytes, skipped by the reader` : "");
      pre.append(head, hexLines(res.data, res.offset, "", 8));
      if (res.spare.length) pre.append(hexLines(res.spare, res.offset + res.data.length, "spare", 1));
    }
  }

  // Shows the first `maxLines` lines of data (and the last line).
  function hexLines(b, base, cls, maxLines) {
    const frag = document.createElement("div");
    if (cls) frag.className = cls;
    const out = [];
    const total = Math.ceil(b.length / 16);
    for (let l = 0; l < total; l++) {
      if (l === maxLines && total > maxLines + 1) { out.push(`          … ${(total - maxLines - 1) * 16} more bytes …`); l = total - 2; continue; }
      const ch = b.subarray(l * 16, l * 16 + 16);
      const h = Array.from(ch, (x) => x.toString(16).padStart(2, "0")).join(" ");
      const asc = Array.from(ch, (x) => (x >= 32 && x < 127 ? String.fromCharCode(x) : ".")).join("");
      out.push(`${(base + l * 16).toString(16).toUpperCase().padStart(8, "0")}  ${h.padEnd(47)}  |${asc}|`);
    }
    frag.textContent = out.join("\n");
    return frag;
  }

  const fmtSize = (n) => (n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KB` : `${(n / 1048576).toFixed(2)} MB`);

  // ─── wiring ────────────────────────────────────────────────────────────────
  function wire() {
    const c = $("mapCanvas");
    const pos = (e) => { const r = c.getBoundingClientRect(); return clusterAt(e.clientX - r.left, e.clientY - r.top); };
    c.addEventListener("mousemove", (e) => {
      const cl = pos(e);
      if (cl !== st.hover) { st.hover = cl; draw(); }
      showTip(e, cl);
    });
    c.addEventListener("mouseleave", () => { st.hover = -1; $("mapTip").hidden = true; draw(); });
    c.addEventListener("click", (e) => {
      const cl = pos(e);
      if (cl < 0) return;
      const o = st.layout.ownerOf[cl];
      st.selected = o >= 0 && o !== st.selected ? o : -1;
      renderOwners();
      inspect(cl);
      draw();
    });
    $("playBtn").addEventListener("click", () => setPlaying(!st.playing));
    $("stepBack").addEventListener("click", () => { setPlaying(false); setStep(st.step - 1); });
    $("stepFwd").addEventListener("click", () => { setPlaying(false); setStep(st.step + 1); });
    $("scrub").addEventListener("input", (e) => { setPlaying(false); setStep(+e.target.value); });
    $("traceSel").addEventListener("change", (e) => useTrace(+e.target.value, true));
    $("speed").addEventListener("change", (e) => {
      st.speed = e.target.value === "auto" ? Math.max(4, st.trace.count / 10) : +e.target.value;
    });
    $("timeline").addEventListener("click", (e) => {
      const r = e.target.getBoundingClientRect();
      setPlaying(false);
      setStep(((e.clientX - r.left) / r.width) * st.trace.count);
    });
    document.addEventListener("keydown", (e) => {
      if ($("memmap").hidden || /INPUT|SELECT|TEXTAREA|BUTTON/.test(document.activeElement.tagName)) return;
      if (e.key === "ArrowRight") { setPlaying(false); setStep(st.step + (e.shiftKey ? 100 : 1)); e.preventDefault(); }
      if (e.key === "ArrowLeft") { setPlaying(false); setStep(st.step - (e.shiftKey ? 100 : 1)); e.preventDefault(); }
    });
    let rt;
    window.addEventListener("resize", () => {
      clearTimeout(rt);
      rt = setTimeout(() => { if (!st.info) return; geom(); buildBase(); sizeCanvas(); if (st.trace) drawTimeline(); draw(); }, 150);
    });
  }
  wire();

  return { load, traceFile };
})();
