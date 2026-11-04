// Browser front-end for the ps2mc WASM module. All parsing happens locally.
"use strict";

const $ = (id) => document.getElementById(id);
const MAX_DUMP = 64 * 1024; // hex view limit (full file is still downloadable)

let tree = [];
let cardName = "";
const expanded = new Set();
const iconCache = new Map(); // path -> decoded icon | null

// ─── WASM bootstrap ─────────────────────────────────────────────────────────
window.onPs2mcReady = () => {
  $("dropText").textContent = "Drop a .ps2 memory card image here, or click to choose a file";
};

(async () => {
  const go = new Go();
  try {
    const resp = fetch("ps2mc.wasm");
    const { instance } = WebAssembly.instantiateStreaming
      ? await WebAssembly.instantiateStreaming(resp, go.importObject).catch(async () =>
          WebAssembly.instantiate(await (await fetch("ps2mc.wasm")).arrayBuffer(), go.importObject))
      : await WebAssembly.instantiate(await (await resp).arrayBuffer(), go.importObject);
    go.run(instance);
  } catch (e) {
    showError("Failed to load WASM module: " + e);
  }
})();

// ─── file handling ──────────────────────────────────────────────────────────
$("file").addEventListener("change", (e) => e.target.files[0] && loadFile(e.target.files[0]));
const drop = $("drop");
drop.addEventListener("dragover", (e) => { e.preventDefault(); drop.classList.add("over"); });
drop.addEventListener("dragleave", () => drop.classList.remove("over"));
drop.addEventListener("drop", (e) => {
  e.preventDefault();
  drop.classList.remove("over");
  const f = e.dataTransfer.files[0];
  if (f) loadFile(f);
});

async function loadFile(file) {
  hideError();
  if (!window.ps2mc) return showError("WASM module not ready yet.");
  const bytes = new Uint8Array(await file.arrayBuffer());
  const res = ps2mc.open(bytes);
  if (!res.ok) {
    $("card").hidden = true;
    return showError(`Could not open ${file.name}: ${res.error}`);
  }
  cardName = file.name.replace(/\.[^.]+$/, "");
  tree = res.tree;
  expanded.clear();
  iconCache.clear();
  closeViewer();
  $("cardName").textContent = `${file.name} — ${tree.filter((e) => e.isDir).length} save(s)`;
  $("info").textContent = formatInfo(res.info);
  $("card").hidden = false;
  $("dump").hidden = true;
  render();
  MemMap.load(res.info, res.trace);
  // Show the first save's icon by default.
  const first = tree.find((n) => n.isDir && n.iconPath && !n.hidden) || tree.find((n) => n.iconPath);
  if (first) openViewer(first.iconPath, first, false);
}

// ─── rendering ──────────────────────────────────────────────────────────────
$("showHidden").addEventListener("change", render);
$("toggleInfo").addEventListener("click", () => ($("info").hidden = !$("info").hidden));
$("zipAll").addEventListener("click", () => downloadZip("", `${cardName || "memcard"}.zip`));
$("closeDump").addEventListener("click", () => ($("dump").hidden = true));

function render() {
  const showHidden = $("showHidden").checked;
  const body = $("tree");
  body.replaceChildren();
  const addRows = (nodes, depth) => {
    for (const n of nodes) {
      if (n.hidden && !showHidden) continue;
      body.appendChild(row(n, depth));
      if (n.isDir && expanded.has(n.path) && n.children) addRows(n.children, depth + 1);
    }
  };
  addRows(tree, 0);
}

function row(n, depth) {
  const tr = document.createElement("tr");
  if (n.isDir) tr.className = "dir";
  if (depth > 0) tr.classList.add("child");
  if (n.hidden) tr.classList.add("hidden-entry");

  const name = document.createElement("td");
  name.className = "name";
  name.style.paddingLeft = 8 + depth * 20 + "px";
  name.textContent = n.isDir ? `${expanded.has(n.path) ? "▾" : "▸"} ${n.name}/` : n.name;
  if (n.error) name.textContent += `  [error: ${n.error}]`;

  const title = saveTitle(n);
  if (title) {
    const t = document.createElement("div");
    t.className = "muted";
    t.textContent = title.replace(/\n/g, " ");
    name.append(t);
  }

  const thumb = document.createElement("td");
  thumb.className = "thumb";
  const iconPath = n.isDir ? n.iconPath : isIconFile(n.name) ? n.path : null;
  if (iconPath) {
    const c = document.createElement("canvas");
    c.width = c.height = 96;
    const icon = getIcon(iconPath);
    if (icon) IconRenderer.drawTo(c, icon, -0.5, 0);
    c.title = "Show icon";
    c.addEventListener("click", (e) => { e.stopPropagation(); openViewer(iconPath, n.isDir ? n : parentOf(n)); });
    thumb.append(c);
  }

  const size = n.isDir ? `${n.children ? n.children.length : 0} items` : fmtSize(n.length);
  tr.append(thumb, cell(n.mode, "mono"), name, cell(size), cell(fmtDate(n.modified)));

  const act = document.createElement("td");
  const wrap = document.createElement("span");
  wrap.className = "actions";
  if (n.isDir) {
    wrap.append(btn("Trace", () => MemMap.traceFile(n.path)), btn("ZIP", () => downloadZip(n.path, `${n.name}.zip`)));
    name.addEventListener("click", () => {
      expanded.has(n.path) ? expanded.delete(n.path) : expanded.add(n.path);
      render();
    });
  } else {
    if (isIconFile(n.name)) wrap.append(btn("Icon", () => openViewer(n.path, parentOf(n))));
    wrap.append(btn("Trace", () => MemMap.traceFile(n.path)), btn("Hex", () => viewFile(n)), btn("Download", () => downloadFile(n)));
  }
  act.append(wrap);
  tr.append(act);
  return tr;
}

const cell = (text, cls) => {
  const td = document.createElement("td");
  td.textContent = text;
  if (cls) td.className = cls;
  return td;
};
const btn = (label, fn) => {
  const b = document.createElement("button");
  b.textContent = label;
  b.addEventListener("click", (e) => { e.stopPropagation(); fn(); });
  return b;
};

// ─── actions ────────────────────────────────────────────────────────────────
function readFile(n) {
  const res = ps2mc.readFile(n.path);
  if (!res.ok) { showError(`${n.path}: ${res.error}`); return null; }
  return res.data;
}

function downloadFile(n) {
  const data = readFile(n);
  if (data) saveBlob(data, n.name);
}

function downloadZip(path, filename) {
  hideError();
  const res = ps2mc.extractZip(path);
  if (!res.ok) return showError(res.error);
  if (res.warnings && res.warnings.length) showError("Some files were skipped:\n" + res.warnings.join("\n"));
  saveBlob(res.data, filename, "application/zip");
}

function viewFile(n) {
  const data = readFile(n);
  if (!data) return;
  $("dumpTitle").textContent = `${n.path} (${data.length} bytes)` +
    (data.length > MAX_DUMP ? ` — showing first ${MAX_DUMP} bytes` : "");
  $("dumpBody").textContent = hexDump(data.subarray(0, MAX_DUMP));
  $("dump").hidden = false;
  $("dump").scrollIntoView({ behavior: "smooth" });
}

function saveBlob(data, filename, type = "application/octet-stream") {
  const url = URL.createObjectURL(new Blob([data], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

// ─── icons ──────────────────────────────────────────────────────────────────
const isIconFile = (name) => /\.(ico|icn)$/i.test(name);

function parentOf(n) {
  const dir = n.path.split("/").slice(0, -1).join("/");
  const find = (nodes) => {
    for (const x of nodes) {
      if (x.path === dir) return x;
      if (x.children) { const r = find(x.children); if (r) return r; }
    }
    return null;
  };
  return find(tree);
}

function getIcon(path) {
  if (!iconCache.has(path)) {
    const res = ps2mc.readIcon(path);
    if (!res.ok) console.warn(`icon ${path}: ${res.error}`);
    iconCache.set(path, res.ok ? res.icon : null);
  }
  return iconCache.get(path);
}

// Decodes the Shift-JIS title from icon.sys, inserting the line break.
function saveTitle(n) {
  const sys = n && n.iconSys;
  if (!sys || !sys.title || !sys.title.length) return "";
  if (sys._title !== undefined) return sys._title;
  let dec;
  try { dec = new TextDecoder("shift_jis"); } catch { dec = new TextDecoder("latin1"); }
  const b = sys.title, cut = Math.min(Math.max(sys.titleBreak, 0), b.length);
  const fix = (s) => s.normalize("NFKC").replace(/\s+/g, " ").trim();
  const parts = [fix(dec.decode(b.subarray(0, cut))), fix(dec.decode(b.subarray(cut)))].filter(Boolean);
  return (sys._title = parts.join("\n"));
}

// Background gradient from icon.sys corner colors (TL, TR, BL, BR).
function bgGradient(ctx, w, h, sys) {
  const cols = sys && sys.bgColors;
  if (!cols || cols.every((c) => c[0] + c[1] + c[2] === 0)) {
    ctx.fillStyle = "#0d0f13";
    return ctx.fillRect(0, 0, w, h);
  }
  const css = (c) => `rgb(${c.slice(0, 3).map((v) => Math.min(255, v)).join(",")})`;
  const g = ctx.createLinearGradient(0, 0, w, h);
  g.addColorStop(0, css(cols[0]));
  g.addColorStop(0.5, css(cols[1].map((v, i) => (v + cols[2][i]) / 2)));
  g.addColorStop(1, css(cols[3]));
  ctx.fillStyle = g;
  ctx.fillRect(0, 0, w, h);
}

const viewer = { icon: null, save: null, yaw: -0.5, pitch: -0.25, raf: 0, drag: null, t0: 0 };

function openViewer(path, save, scroll = true) {
  const icon = getIcon(path);
  if (!icon) return showError(`Could not decode icon ${path}`);
  Object.assign(viewer, { icon, save, yaw: -0.5, pitch: -0.25, t0: performance.now() });
  const title = saveTitle(save);
  $("viewerTitle").textContent = path;
  $("saveTitle").textContent = title || (save ? save.name : "");
  IconRenderer.drawTexture($("texCanvas"), icon);
  $("iconMeta").textContent = [
    `Vertices  : ${icon.vertexCount} (${icon.vertexCount / 3} triangles)`,
    `Shapes    : ${icon.shapes.length}${icon.shapes.length > 1 ? " (animated)" : ""}`,
    `Tex type  : 0x${icon.texType.toString(16)}${icon.texType & 8 ? " (RLE compressed)" : ""}`,
    `Texture   : ${icon.texture ? "yes" : "none (vertex colors)"}`,
  ].join("\n");
  $("viewer").hidden = false;
  if (scroll) $("viewer").scrollIntoView({ behavior: "smooth" });
  cancelAnimationFrame(viewer.raf);
  let last = performance.now();
  const frame = (now) => {
    if ($("spin").checked && !viewer.drag) viewer.yaw += (now - last) / 1000 * 0.8;
    last = now;
    const c = $("iconCanvas"), ctx = c.getContext("2d");
    bgGradient(ctx, c.width, c.height, save && save.iconSys);
    const src = IconRenderer.render(viewer.icon, viewer.yaw, (now - viewer.t0) / 1000, viewer.pitch);
    if (src) ctx.drawImage(src, 0, 0, c.width, c.height);
    viewer.raf = requestAnimationFrame(frame);
  };
  viewer.raf = requestAnimationFrame(frame);
}

function closeViewer() {
  cancelAnimationFrame(viewer.raf);
  viewer.icon = null;
  $("viewer").hidden = true;
}

$("closeViewer").addEventListener("click", closeViewer);
{
  const c = $("iconCanvas");
  c.addEventListener("pointerdown", (e) => { viewer.drag = { x: e.clientX, y: e.clientY }; c.setPointerCapture(e.pointerId); });
  c.addEventListener("pointermove", (e) => {
    if (!viewer.drag) return;
    viewer.yaw += (e.clientX - viewer.drag.x) * 0.01;
    viewer.pitch = Math.max(-1.4, Math.min(1.4, viewer.pitch - (e.clientY - viewer.drag.y) * 0.01));
    viewer.drag = { x: e.clientX, y: e.clientY };
  });
  const end = () => (viewer.drag = null);
  c.addEventListener("pointerup", end);
  c.addEventListener("pointercancel", end);
}

// ─── formatting ─────────────────────────────────────────────────────────────
function hexDump(b) {
  const lines = [];
  for (let i = 0; i < b.length; i += 16) {
    const chunk = b.subarray(i, i + 16);
    let hex = "", ascii = "";
    for (let j = 0; j < 16; j++) {
      if (j === 8) hex += " ";
      if (j < chunk.length) {
        hex += chunk[j].toString(16).padStart(2, "0") + " ";
        ascii += chunk[j] >= 32 && chunk[j] < 127 ? String.fromCharCode(chunk[j]) : ".";
      } else {
        hex += "   ";
        ascii += " ";
      }
    }
    lines.push(`${i.toString(16).toUpperCase().padStart(8, "0")}  ${hex} |${ascii}|`);
  }
  return lines.join("\n");
}

function formatInfo(i) {
  const alloc = i.allocEnd; // allocEnd counts clusters from allocOffset
  return [
    `Magic           : ${i.magic}`,
    `Version         : ${i.version}`,
    `Page size       : ${i.pageLen} bytes`,
    `Pages/cluster   : ${i.pagesPerCluster}  →  cluster = ${i.clusterSize} bytes`,
    `Pages/block     : ${i.pagesPerBlock}`,
    `Total clusters  : ${i.clustersPerCard}`,
    `Alloc offset    : ${i.allocOffset}`,
    `Alloc end       : ${i.allocEnd}`,
    `Allocatable     : ${alloc} clusters (${((alloc * i.clusterSize) / 1024).toFixed(1)} KB)`,
    `Root dir cluster: ${i.rootDirCluster}`,
    `Backup blocks   : ${i.backupBlock1}, ${i.backupBlock2}`,
    `Card type       : ${i.cardType}`,
    `Card flags      : 0x${i.cardFlags.toString(16).toUpperCase().padStart(2, "0")}`,
    `IFC list        : ${i.ifcList.join(", ")}`,
    `Image format    : ${i.spareSize ? `raw with spare area (${i.pageLen}+${i.spareSize} bytes/page)` : `stripped (${i.pageLen} bytes/page)`}`,
  ].join("\n");
}

const fmtSize = (n) => (n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KB` : `${(n / 1048576).toFixed(2)} MB`);
const fmtDate = (s) => (s ? new Date(s).toLocaleString() : "");

function showError(msg) { $("error").textContent = msg; $("error").hidden = false; }
function hideError() { $("error").hidden = true; }
