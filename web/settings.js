(() => {
"use strict";

const $ = s => document.querySelector(s);
const esc = s => String(s ?? "").replace(/[&<>"']/g, c =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

const state = { videoDirs: [], subtitleDirs: [] };
let pickKind = "video";
let pickPath = "/";

async function api(url, opts = {}) {
  const r = await fetch(url, { ...opts, headers: { "Content-Type": "application/json" } });
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || `HTTP ${r.status}`);
  return data;
}

function setStatus(msg, bad = false) {
  const el = $("#status");
  el.textContent = msg;
  el.classList.toggle("bad", bad);
}

function listFor(kind) {
  return kind === "video" ? state.videoDirs : state.subtitleDirs;
}

function renderDirs(kind) {
  const el = $(kind === "video" ? "#videoList" : "#subList");
  const list = listFor(kind);
  if (!list.length) {
    el.innerHTML = `<li class="empty">No folders yet.</li>`;
    return;
  }
  el.innerHTML = list.map((d, i) => `
    <li>
      <span>${esc(d)}</span>
      <button type="button" class="btn small" data-remove="${i}" data-kind="${kind}">Remove</button>
    </li>`).join("");
}

/* ---------- folder picker ---------- */

const LAST_KEY = "tvp:lastFolder";
const lastFolder = () => { try { return localStorage.getItem(LAST_KEY) || ""; } catch (e) { return ""; } };
const parentOf = p => p.replace(/\/[^/]*\/?$/, "") || "/";

// Android app: the phone's file manager picks the folder and calls this with the real path.
window.onNativeFolder = (kind, path) => {
  if (!path) return;
  const k = kind === "video" ? "video" : "sub";
  const list = listFor(k);
  if (!list.includes(path)) list.push(path);
  renderDirs(k);
  setStatus("Not saved yet. Press Save and rescan.");
};

function openPicker(kind) {
  if (window.TVBridge && typeof window.TVBridge.pickFolder === "function") {
    window.TVBridge.pickFolder(kind);
    return;
  }
  pickKind = kind;
  $("#pickTitle").textContent = kind === "video" ? "Choose a video folder" : "Choose a subtitle folder";
  $("#picker").hidden = false;
  browse(lastFolder() || listFor(kind)[0] || "");
}

function closePicker() {
  $("#picker").hidden = true;
}

function pickRows(rows) {
  $("#pickList").innerHTML = rows.length
    ? rows.map(d => `<li><button type="button" class="row" data-go="${esc(d.path)}">${esc(d.name)}</button></li>`).join("")
    : `<li class="hint" style="padding:12px 4px">No sub-folders here.</li>`;
}

async function browse(path) {
  const err = $("#pickError");
  err.hidden = true;
  const hidden = $("#showHidden").checked ? "&hidden=1" : "";
  try {
    const data = await api(`/api/fs?path=${encodeURIComponent(path)}${hidden}`);
    pickPath = data.path;
    $("#crumb").textContent = data.path;
    $("#pathInput").value = data.path;
    $("#pickUse").disabled = false;
    const up = data.path !== "/" ? [{ name: "..", path: data.parent || "/" }] : [];
    pickRows([...up, ...data.dirs]);
  } catch (e) {
    // Stay usable: show the error, keep a way up, and keep the box for typing another path.
    pickPath = "";
    $("#pickUse").disabled = true;
    $("#crumb").textContent = path || "";
    $("#pathInput").value = path || "";
    err.textContent = e.message;
    err.hidden = false;
    const rows = [];
    if (path && path !== "/") rows.push({ name: "..", path: parentOf(path) });
    rows.push({ name: "/ (top of the file system)", path: "/" });
    pickRows(rows);
  }
}

function useFolder() {
  if (!pickPath) return;
  const list = listFor(pickKind);
  if (!list.includes(pickPath)) list.push(pickPath);
  try { localStorage.setItem(LAST_KEY, parentOf(pickPath)); } catch (e) { /* optional */ }
  renderDirs(pickKind);
  closePicker();
  setStatus("Not saved yet. Press Save and rescan.");
}

/* ---------- load and save ---------- */

async function load() {
  try {
    const s = await api("/api/settings");
    state.videoDirs = s.videoDirs || [];
    state.subtitleDirs = s.subtitleDirs || [];
    $("#langs").value = (s.preferredLangs || []).join(", ");
    $("#size").value = s.subtitleSize;
    $("#rescan").value = s.rescanMinutes;
    $("#osKeys").value = (s.openSubtitlesKeys || []).join("\n");
    renderDirs("video");
    renderDirs("sub");
    setStatus("");
  } catch (e) {
    setStatus("Could not load settings: " + e.message, true);
  }
}


async function loadQuota() {
  const el = $("#osQuota");
  if (!el) return;
  try {
    const d = await api("/api/subtitle-quota");
    if (!d.keys.length) { el.textContent = ""; return; }
    el.innerHTML = d.keys.map(k =>
      `<div>${esc(k.key)}: ${k.remaining === null ? "not used yet" : k.remaining + " left today"}</div>`
    ).join("");
  } catch (e) { /* quiet */ }
}

async function save() {
  const btn = $("#save");
  btn.disabled = true;
  setStatus("Saving...");
  const body = {
    videoDirs: state.videoDirs,
    subtitleDirs: state.subtitleDirs,
    preferredLangs: $("#langs").value.split(",").map(s => s.trim()).filter(Boolean),
    subtitleSize: Number($("#size").value),
    rescanMinutes: Number($("#rescan").value),
    openSubtitlesKeys: $("#osKeys").value.split("\n").map(s => s.trim()).filter(Boolean),
  };
  try {
    await api("/api/settings", { method: "PUT", body: JSON.stringify(body) });
    setStatus("Saved. The library is rescanning in the background.");
  } catch (e) {
    setStatus(e.message, true);
  } finally {
    btn.disabled = false;
  }
}

/* ---------- events ---------- */

document.addEventListener("click", e => {
  const add = e.target.closest("[data-add]");
  if (add) { openPicker(add.dataset.add === "video" ? "video" : "sub"); return; }

  const rm = e.target.closest("[data-remove]");
  if (rm) {
    const kind = rm.dataset.kind;
    listFor(kind).splice(Number(rm.dataset.remove), 1);
    renderDirs(kind);
    setStatus("Not saved yet. Press Save and rescan.");
    return;
  }

  const go = e.target.closest("[data-go]");
  if (go) { browse(go.dataset.go); return; }
});

$("#pickClose").onclick = closePicker;
$("#pickUse").onclick = useFolder;
$("#pathGo").onclick = () => browse($("#pathInput").value.trim());
$("#pathInput").addEventListener("keydown", e => {
  if (e.key === "Enter") { e.preventDefault(); browse($("#pathInput").value.trim()); }
});
$("#showHidden").addEventListener("change", () => browse(pickPath || $("#pathInput").value.trim()));
$("#save").onclick = save;
document.addEventListener("keydown", e => {
  if (e.key === "Escape" && !$("#picker").hidden) closePicker();
});

load();
loadQuota();
})();
