(() => {
"use strict";

const $ = s => document.querySelector(s);
const video = $("#v"), player = $("#player"), cap = $("#cap"), sheet = $("#sheet"), toastEl = $("#toast");
const seekEl = $("#seek"), gest = $("#gest");

const clamp = (x, a, b) => Math.min(b, Math.max(a, x));
const esc = s => String(s ?? "").replace(/[&<>"']/g, c =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const fmt = t => {
  t = isFinite(t) && t > 0 ? Math.floor(t) : 0;
  const h = Math.floor(t / 3600), m = Math.floor(t % 3600 / 60), s = t % 60;
  const p = n => String(n).padStart(2, "0");
  return h ? `${h}:${p(m)}:${p(s)}` : `${m}:${p(s)}`;
};
const mb = n => n >= 1073741824 ? (n / 1073741824).toFixed(1) + " GB" : (n / 1048576).toFixed(0) + " MB";
const round1 = n => Math.round(n * 10) / 10;

// Device-local UI preferences (speed, fit, subtitle size).
const ui = Object.assign({ speed: 1, fit: "contain", size: 5 }, JSON.parse(localStorage.getItem("tvp:ui") || "{}"));
const saveUI = () => localStorage.setItem("tvp:ui", JSON.stringify(ui));
const FITS = [["contain", "Fit"], ["cover", "Fill"], ["fill", "Stretch"]];
const SPEEDS = [0.75, 1, 1.25, 1.5, 2];

let lib = { videos: [], subtitleCount: 0 };
let allSubs = null;
let subOpts = [];      // the subtitles downloaded for the current video, best match first
let queue = [];
let cur = null;        // the video being played (an entry of lib.videos)
let raw = [];          // cues as the server sent them
let cues = [];         // cues adjusted by the user's offset and speed
let sp = { offset: 0, scale: 1, on: true };
let locked = false, hudTimer = 0, toastTimer = 0, unlockTimer = 0, prefsTimer = 0;
let capKey = "", capRAF = 0, wake = null, seeking = false, lastSave = 0;
let zoom = 1, panX = 0, panY = 0, pinch0 = 0, zoom0 = 1, pan0 = null;

const isOpen = () => !player.classList.contains("hidden");
const sheetOpen = () => !sheet.classList.contains("hidden");
const keyOf = v => v.kind === "movie" ? "Movies" : v.group;

async function api(url, opts = {}) {
  const r = await fetch(url, { ...opts, headers: { "Content-Type": "application/json", ...(opts.headers || {}) } });
  const isJSON = (r.headers.get("content-type") || "").includes("json");
  const data = isJSON ? await r.json() : null;
  if (!r.ok) throw new Error((data && data.error) || `HTTP ${r.status}`);
  return data;
}

function toast(msg) {
  toastEl.textContent = msg;
  toastEl.classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => toastEl.classList.remove("show"), 1400);
}

/* ---------------- library ---------------- */

let libRetry = 0;
let mbDl = [];         // finished MovieBox downloads, newest first
async function loadLibrary() {
  clearTimeout(libRetry);
  try {
    lib = await api("/api/library");
  } catch (e) {
    $("#stats").textContent = "";
    libRetry = setTimeout(loadLibrary, 5000); // keep trying quietly
    return;
  }
  try {
    mbDl = (await api("/api/mb/library")).items || [];
  } catch (e) {
    mbDl = [];
  }
  renderLibrary();
}

// A card for the Downloads row: a MovieBox video saved into the library.
function dlCard(d) {
  const v = lib.videos.find(x => x.id === d.videoId);
  const pr = v && v.progress ? v.progress : null;
  const p = pr && pr.d ? clamp(pr.t / pr.d * 100, 0, 100) : 0;
  const label = d.series ? `${d.title} S${String(d.se).padStart(2, "0")}E${String(d.ep).padStart(2, "0")}`
    : d.title + (d.year ? ` (${d.year})` : "");
  const info = [d.quality ? d.quality + "p" : "", mb(d.size), d.sub ? "CC" : ""].filter(Boolean).join(" · ");
  const left = pr && pr.d && p < 95 ? `<div class="left">${Math.max(1, Math.round((pr.d - pr.t) / 60))} min left</div>` : "";
  return `<button class="card rcard" data-id="${esc(d.videoId)}">
    <div class="thumb"><img src="/api/video/${encodeURIComponent(d.videoId)}/thumb" loading="lazy" decoding="async" alt="">
      <span class="tbadge">${d.series ? "Series" : "Movie"}</span>
      <div class="rbar"><div style="width:${p}%"></div></div></div>
    <div class="meta"><div class="ttl">${esc(label)}</div>
      <div class="sub">${esc(info)}</div>${left}</div>
  </button>`;
}

function renderLibrary() {
  const q = $("#q").value.trim().toLowerCase();
  const words = q.split(/\s+/).filter(Boolean);
  const pad = n => String(n || 0).padStart(2, "0");
  const vids = lib.videos.filter(v => {
    const hay = `${keyOf(v)} ${v.title} ${v.name} s${pad(v.season)}e${pad(v.episode)}`.toLowerCase();
    return words.every(w => hay.includes(w));
  });

  const done95 = v => v.progress && v.progress.d > 0 && v.progress.t >= v.progress.d * 0.95;
  const inProg = v => v.progress && v.progress.d > 0 && v.progress.t > 10 && !done95(v);
  const played = lib.videos.filter(v => v.progress && v.progress.at)
    .sort((a, b) => b.progress.at - a.progress.at);
  // Newest first. A series shows once: the episode you stopped in, or the next one if you finished it.
  const recents = [];
  if (!q) {
    const seenSeries = new Set();
    for (const v of played) {
      if (recents.length >= 20) break;
      if (v.kind !== "episode") { if (inProg(v)) recents.push(v); continue; }
      const k = keyOf(v);
      if (seenSeries.has(k)) continue;
      seenSeries.add(k);
      if (inProg(v)) { recents.push(v); continue; }
      const eps = lib.videos.filter(x => x.kind === "episode" && keyOf(x) === k)
        .sort((a, b) => (a.season - b.season) || (a.episode - b.episode));
      const next = eps[eps.findIndex(x => x.id === v.id) + 1];
      if (next && !(next.progress && next.progress.t > 10)) {
        recents.push(Object.assign({}, next, { upNext: true, lastAt: v.progress.at }));
      }
    }
  }

  const groups = new Map();
  for (const v of vids) {
    const k = keyOf(v);
    if (!groups.has(k)) groups.set(k, []);
    groups.get(k).push(v);
  }
  const keys = [...groups.keys()].sort((a, b) =>
    a === "Movies" ? -1 : b === "Movies" ? 1 : a.localeCompare(b));

  const withSub = lib.videos.filter(v => v.sub).length;
  $("#stats").textContent =
    `${lib.videos.length} videos · ${withSub} with subtitles · ${lib.subtitleCount} subtitle files`;
  $("#empty").classList.toggle("hidden", vids.length > 0);

  const seenW = new Set(recents.map(v => v.kind === "episode" ? keyOf(v) : v.id));
  const watched = [];
  if (!q) {
    for (const v of played) {
      if (watched.length >= 20) break;
      if (!done95(v)) continue;
      const k = v.kind === "episode" ? keyOf(v) : v.id;
      if (seenW.has(k)) continue;
      seenW.add(k);
      watched.push(v);
    }
  }
  const recentsHTML = (recents.length ? `
    <h2 class="sec">Continue Watching <span>${recents.length}</span></h2>
    <div class="rail">${recents.map(rCard).join("")}</div>` : "") + (watched.length ? `
    <h2 class="sec">Recently watched <span>${watched.length}</span></h2>
    <div class="rail">${watched.map(rCard).join("")}</div>` : "");

  // Keep the row's scroll position when the list redraws (it refreshes every few seconds).
  const oldRail = $("#list .rail");
  const keepX = oldRail ? oldRail.scrollLeft : 0;

  const dls = mbDl.filter(d => d.inLibrary && lib.videos.some(v => v.id === d.videoId) &&
    words.every(w => `${d.title} ${d.year} ${d.series ? "series" : "movie"}`.toLowerCase().includes(w)));
  const dlMovies = dls.filter(d => !d.series);
  const dlSeries = new Map(); // one card per series
  dls.filter(d => d.series).forEach(d => {
    if (!dlSeries.has(d.title)) dlSeries.set(d.title, []);
    dlSeries.get(d.title).push(d);
  });
  const dlHTML = (dlMovies.length ? `
    <h2 class="sec">Downloaded movies <span>${dlMovies.length}</span></h2>
    <div class="rail">${dlMovies.map(dlCard).join("")}</div>` : "") + (dlSeries.size ? `
    <h2 class="sec">Downloaded series <span>${dlSeries.size}</span></h2>
    <div class="rail">${[...dlSeries.values()].map(dlSeriesCard).join("")}</div>` : "");

  $("#list").innerHTML = recentsHTML + dlHTML + keys.map(k => `
    <h2 class="sec" data-sec="${esc(k)}">${esc(k)} <span>${groups.get(k).length}</span></h2>
    <div class="grid">${groups.get(k).map(card).join("")}</div>`).join("");

  const newRail = $("#list .rail");
  if (newRail && keepX) newRail.scrollLeft = keepX;
}

function card(v) {
  const p = v.progress && v.progress.d ? clamp(v.progress.t / v.progress.d * 100, 0, 100) : 0;
  const left = v.progress && v.progress.d ? Math.max(0, Math.round((v.progress.d - v.progress.t) / 60)) : 0;
  const leftLabel = p > 0 && p < 95 ? `<div class="left">${left} min left</div>` : "";
  const pill = v.subOff ? '<span class="pill off">CC off</span>'
    : !v.sub ? '<span class="pill off">no CC</span>'
    : v.sub.guess ? '<span class="pill guess" title="Best guess. Pick another in the player.">CC?</span>'
    : '<span class="pill">CC</span>';
  const badge = v.kind === "episode" ? `<span class="tbadge">${v.episode}</span>` : "";
  return `<button class="card" data-id="${esc(v.id)}">
    <div class="thumb"><img src="/api/video/${encodeURIComponent(v.id)}/thumb" loading="lazy" decoding="async" alt="">${badge}</div>
    <div class="meta"><div class="ttl">${esc(v.title)}</div>
      <div class="sub">${esc(v.name)} · ${mb(v.size)}</div>${leftLabel}</div>
    ${pill}<div class="bar" style="width:${p}%"></div>
  </button>`;
}

// "Today 9:41 PM", "Yesterday 8:05 PM", "Monday 7:30 PM", or "12 Oct".
function when(sec) {
  if (!sec) return "";
  const d = new Date(sec * 1000), now = new Date();
  const day = x => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  const diff = Math.round((day(now) - day(d)) / 86400000);
  const time = d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  if (diff <= 0) return `Today ${time}`;
  if (diff === 1) return `Yesterday ${time}`;
  if (diff < 7) return `${d.toLocaleDateString([], { weekday: "long" })} ${time}`;
  return d.toLocaleDateString([], {
    day: "numeric", month: "short",
    year: d.getFullYear() === now.getFullYear() ? undefined : "numeric",
  });
}

// A big card for the Continue Watching row.
function rCard(v) {
  const pr = v.progress;
  const top = v.kind === "episode" ? v.group : v.title;
  const second = v.kind === "episode" ? v.title : v.name;
  const img = `<img src="/api/video/${encodeURIComponent(v.id)}/thumb" loading="lazy" decoding="async" alt="">`;
  if (v.upNext) { // you finished the last episode: offer the next one
    return `<button class="card rcard" data-id="${esc(v.id)}">
    <div class="thumb">${img}<span class="tbadge">Up next</span></div>
    <div class="meta"><div class="ttl">${esc(top)}</div>
      <div class="sub">${esc(second)}</div>
      <div class="left">Next episode · last watched ${esc(when(v.lastAt))}</div></div>
  </button>`;
  }
  const p = pr && pr.d ? clamp(pr.t / pr.d * 100, 0, 100) : 0;
  const fin = p >= 95;
  const left = pr && pr.d ? Math.max(1, Math.round((pr.d - pr.t) / 60)) : 0;
  return `<button class="card rcard" data-id="${esc(v.id)}">
    <div class="thumb">${img}
      <span class="tbadge">${fin ? "Watched" : fmt(pr.t) + " / " + fmt(pr.d)}</span>
      <div class="rbar"><div style="width:${p}%"></div></div></div>
    <div class="meta"><div class="ttl">${esc(top)}</div>
      <div class="sub">${esc(second)}</div>
      <div class="left">${fin ? "Finished" : left + " min left"} · ${esc(when(pr.at))}</div></div>
  </button>`;
}

// One card for a whole downloaded series; tapping it jumps to the series' own list, episodes in order.
function dlSeriesCard(list) {
  list = list.slice().sort((a, b) => (a.se - b.se) || (a.ep - b.ep));
  const first = list[0];
  const total = list.reduce((s, d) => s + (d.size || 0), 0);
  const p2 = n => String(n || 0).padStart(2, "0");
  const last = list.map(d => lib.videos.find(x => x.id === d.videoId))
    .filter(v => v && v.progress && v.progress.at)
    .sort((a, b) => b.progress.at - a.progress.at)[0];
  const lastLine = last
    ? `<div class="left">Last: S${p2(last.season)}E${p2(last.episode)} · ${esc(when(last.progress.at))}</div>` : "";
  return `<button class="card rcard" data-series="${esc(first.title)}">
    <div class="thumb"><img src="/api/video/${encodeURIComponent(first.videoId)}/thumb" loading="lazy" decoding="async" alt="">
      <span class="tbadge">Series</span></div>
    <div class="meta"><div class="ttl">${esc(first.title)}</div>
      <div class="sub">${list.length} ${list.length === 1 ? "episode" : "episodes"} · ${mb(total)}</div>${lastLine}</div>
  </button>`;
}

// If a thumbnail cannot be made, remove the broken image and keep the plain play icon.
// (Image errors do not bubble, so this listens in the capture phase.)
$("#list").addEventListener("error", e => {
  if (e.target.tagName === "IMG") e.target.remove();
}, true);

/* ---------------- playback ---------------- */

async function openVideo(id) {
  const v = lib.videos.find(x => x.id === id);
  if (!v) return;
  queue = lib.videos.filter(x => keyOf(x) === keyOf(v));
  if (!isOpen()) {
    player.classList.remove("hidden");
    history.pushState({ tvPlayer: true }, "");
  }
  await play(v);
}

async function play(v) {
  saveProgress(true);
  cur = v;
  subOpts = [];
  findState = { q: defaultQuery(v), hits: null, notes: [], busy: false, getting: "" };
  $("#ttl").textContent = `${v.title} · ${v.name}`;
  sp = {
    offset: v.subPrefs ? v.subPrefs.offset : 0,
    scale: v.subPrefs ? v.subPrefs.scale : 1,
    on: v.subPrefs ? v.subPrefs.on : true,
  };
  video.onloadedmetadata = () => {
    const p = v.progress;
    $("#td").textContent = fmt(video.duration);
    if (p && p.t > 5 && p.t < video.duration - 20) {
      video.currentTime = Math.max(0, p.t - 3); // back up a few seconds so you catch the context
      toast(`Resuming at ${fmt(p.t)}`);
    }
    if (!video.videoWidth) convertAndReload(v, p ? p.t : 0); // no picture track the browser can decode
  };
  video.src = `/api/video/${encodeURIComponent(v.id)}/stream`;
  video.playbackRate = ui.speed;
  video.style.objectFit = ui.fit;
  $("#bSpd").textContent = ui.speed + "x";
  $("#bFit").textContent = (FITS.find(f => f[0] === ui.fit) || FITS[0])[1];
  $("#bCC").classList.toggle("on", sp.on);
  resetZoom();
  await loadCues(v);
  video.play().catch(() => {});
  showHUD();
  mediaSession();
  watchDecode(v);
  watchSubtitle(v, false);
}

// After a few seconds of playback, check that Chrome really decoded picture and sound.
function watchDecode(v) {
  setTimeout(() => {
    if (cur !== v || video.paused || converted.has(v.id)) return;
    const noPicture = video.videoWidth && video.webkitVideoDecodedByteCount === 0;
    const noSound = !video.muted && video.webkitAudioDecodedByteCount === 0;
    if (noPicture || noSound) convertAndReload(v, video.currentTime);
  }, 4000);
}

const converted = new Set();

// Asks the server for an H.264/AAC copy, then reloads the video from it at the same position.
async function convertAndReload(v, resumeAt) {
  if (converted.has(v.id)) return;
  converted.add(v.id);
  video.pause();
  toast("Converting for this browser. First time only, please wait...");
  clearTimeout(toastTimer);
  try {
    await api(`/api/video/${encodeURIComponent(v.id)}/convert`, { method: "POST" });
  } catch (e) {
    toast(e.message);
    return;
  }
  if (cur !== v) return;
  video.onloadedmetadata = () => {
    if (resumeAt > 5 && resumeAt < video.duration - 20) video.currentTime = resumeAt;
    $("#td").textContent = fmt(video.duration);
  };
  video.src = `/api/video/${encodeURIComponent(v.id)}/stream?c=${Date.now()}`;
  video.playbackRate = ui.speed;
  video.play().catch(() => {});
  toast("Ready");
}

async function loadCues(v) {
  cues = []; raw = []; capKey = ""; cap.innerHTML = "";
  let data = null;
  try {
    data = await api(`/api/video/${encodeURIComponent(v.id)}/subtitle`);
  } catch (e) {
    data = null;
  }
  if (cur !== v) return; // the user has moved on to another video
  raw = data ? data.cues : [];
  rebuild(false);
}

// rebuild applies the offset and speed to the cues and redraws the caption.
function rebuild(save) {
  cues = raw.map(c => ({ a: c.s * sp.scale + sp.offset, b: c.e * sp.scale + sp.offset, t: c.t }));
  if (cur) cur.subPrefs = { offset: sp.offset, scale: sp.scale, on: sp.on };
  capKey = "";
  renderCaptions();
  if (save) queuePrefsSave();
}

function renderCaptions() {
  const t = video.currentTime;
  if (!sp.on || !cues.length) {
    if (capKey) { cap.innerHTML = ""; capKey = ""; }
    return;
  }
  // Binary search for the last cue that has started, then look back a few cues.
  let lo = 0, hi = cues.length - 1, idx = -1;
  while (lo <= hi) {
    const m = (lo + hi) >> 1;
    if (cues[m].a <= t) { idx = m; lo = m + 1; } else hi = m - 1;
  }
  const hits = [];
  for (let i = idx; i >= 0 && i > idx - 6; i--) {
    if (t < cues[i].b) hits.unshift(cues[i].t);
  }
  const key = hits.join("\u0001");
  if (key === capKey) return;
  capKey = key;
  if (!hits.length) { cap.innerHTML = ""; return; }
  const size = (ui.size * 0.45 + 1.4).toFixed(2);
  cap.innerHTML = `<span style="font-size:${size}vmin">${hits.map(h => esc(h).replace(/\n/g, "<br>")).join("<br>")}</span>`;
}

function loopCaptions() {
  cancelAnimationFrame(capRAF);
  const step = () => {
    renderCaptions();
    if (!video.paused) capRAF = requestAnimationFrame(step);
  };
  step();
}

function queuePrefsSave() {
  if (!cur) return;
  clearTimeout(prefsTimer);
  const id = cur.id, body = JSON.stringify({ offset: sp.offset, scale: sp.scale, on: sp.on });
  prefsTimer = setTimeout(() => {
    api(`/api/video/${encodeURIComponent(id)}/subprefs`, { method: "PUT", body }).catch(() => {});
  }, 500);
}

function saveProgress(force = false) {
  if (!cur || !isFinite(video.duration) || video.duration <= 0) return;
  const now = Date.now();
  if (!force && now - lastSave < 4000) return;
  lastSave = now;
  const t = video.currentTime, d = video.duration;
  cur.progress = { t, d, at: Math.floor(now / 1000) };
  fetch(`/api/video/${encodeURIComponent(cur.id)}/progress`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ t, d }),
    keepalive: true,
  }).catch(() => {});
}

function seekBy(s) {
  if (!cur) return;
  video.currentTime = clamp(video.currentTime + s, 0, video.duration || 0);
  toast(`${s > 0 ? "+" : ""}${s}s`);
  renderCaptions();
}

function togglePlay() {
  if (video.paused) video.play().catch(() => {});
  else video.pause();
}

function go(delta) {
  if (!cur) return;
  const i = queue.findIndex(x => x.id === cur.id);
  const next = queue[i + delta];
  if (next) play(next);
  else toast(delta > 0 ? "Last one in this list" : "First one in this list");
}

function closePlayer() {
  saveProgress(true);
  video.pause();
  video.removeAttribute("src");
  video.load();
  player.classList.add("hidden");
  player.classList.remove("hud-on", "locked");
  sheet.classList.add("hidden");
  locked = false;
  $("#bLock").classList.remove("on");
  $("#bLock").innerHTML = ICON_UNLOCK;
  stopSubWatch();
  setSubStat("", "");
  cur = null; raw = []; cues = []; cap.innerHTML = ""; capKey = "";
  requestWake(false);
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
  screen.orientation?.unlock?.();
  landscape = false;
  paintRot();
  loadLibrary(); // refresh progress bars
}

/* ---------------- video events ---------------- */

video.addEventListener("play", () => {
  $("#bPlay").innerHTML = "&#10074;&#10074;";
  requestWake(true);
  loopCaptions();
  showHUD();
});
video.addEventListener("pause", () => {
  $("#bPlay").innerHTML = "&#9654;";
  requestWake(false);
  saveProgress(true);
  showHUD(true);
});
video.addEventListener("timeupdate", () => {
  if (!seeking && video.duration) {
    seekEl.value = video.currentTime / video.duration * 1000;
    $("#tc").textContent = fmt(video.currentTime);
  }
  if (video.paused) renderCaptions();
});
video.addEventListener("durationchange", () => { $("#td").textContent = fmt(video.duration); });
video.addEventListener("seeked", () => { renderCaptions(); saveProgress(true); });
video.addEventListener("ended", () => {
  const i = cur ? queue.findIndex(x => x.id === cur.id) : -1;
  if (cur && cur.kind === "episode" && i >= 0 && i < queue.length - 1) go(1);
  else showHUD(true);
});
video.addEventListener("error", () => {
  if (!cur) return;
  if (converted.has(cur.id)) toast("This file can't be played, even after conversion.");
  else convertAndReload(cur, video.currentTime || 0);
});
setInterval(() => { if (isOpen() && !video.paused) saveProgress(); }, 4000);
// Phones freeze the page when you lock the screen or switch apps, so save right then.
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "hidden" && isOpen()) saveProgress(true);
});
window.addEventListener("pagehide", () => { if (isOpen()) saveProgress(true); });

seekEl.addEventListener("input", () => {
  seeking = true;
  $("#tc").textContent = fmt(seekEl.value / 1000 * video.duration);
  showHUD(true);
});
seekEl.addEventListener("change", () => {
  video.currentTime = seekEl.value / 1000 * video.duration;
  seeking = false;
});

/* ---------------- HUD ---------------- */

function showHUD(keep = false) {
  if (locked || !isOpen()) return;
  player.classList.add("hud-on");
  clearTimeout(hudTimer);
  if (!keep && !video.paused && !sheetOpen()) {
    hudTimer = setTimeout(() => {
      if (!sheetOpen()) player.classList.remove("hud-on");
    }, 3500);
  }
}

function toggleHUD() {
  if (player.classList.contains("hud-on") && !sheetOpen()) {
    clearTimeout(hudTimer);
    player.classList.remove("hud-on");
  } else {
    showHUD(true);
  }
}

/* ---------------- gestures: tap, double-tap, pinch, pan ---------------- */

let lastTap = 0, tapTimer = 0;
gest.addEventListener("click", e => {
  if (locked) { showUnlock(); return; }
  const x = e.clientX / innerWidth;
  const now = Date.now();
  if (now - lastTap < 350) {
    clearTimeout(tapTimer);
    lastTap = 0;
    if (x < 0.35) seekBy(-10);
    else if (x > 0.65) seekBy(10);
    else togglePlay();
  } else {
    lastTap = now;
    tapTimer = setTimeout(toggleHUD, 280);
  }
});

const touchDist = t => Math.hypot(t[0].clientX - t[1].clientX, t[0].clientY - t[1].clientY);
function clampPan() {
  const mx = (zoom - 1) * innerWidth / 2, my = (zoom - 1) * innerHeight / 2;
  panX = clamp(panX, -mx, mx);
  panY = clamp(panY, -my, my);
}
function applyZoom() {
  video.style.transform = zoom === 1 ? "" : `translate(${panX}px,${panY}px) scale(${zoom})`;
}
function resetZoom() { zoom = 1; panX = 0; panY = 0; applyZoom(); }

gest.addEventListener("touchstart", e => {
  if (locked) return;
  if (e.touches.length === 2) {
    pinch0 = touchDist(e.touches);
    zoom0 = zoom;
    pan0 = null;
  } else if (e.touches.length === 1 && zoom > 1) {
    pan0 = { x: e.touches[0].clientX - panX, y: e.touches[0].clientY - panY };
  }
}, { passive: true });

gest.addEventListener("touchmove", e => {
  if (locked) return;
  if (e.touches.length === 2 && pinch0) {
    e.preventDefault();
    zoom = clamp(zoom0 * touchDist(e.touches) / pinch0, 1, 4);
    clampPan();
    applyZoom();
  } else if (e.touches.length === 1 && pan0) {
    e.preventDefault();
    panX = e.touches[0].clientX - pan0.x;
    panY = e.touches[0].clientY - pan0.y;
    clampPan();
    applyZoom();
  }
}, { passive: false });

gest.addEventListener("touchend", e => {
  if (e.touches.length === 0) { pinch0 = 0; pan0 = null; }
  if (zoom <= 1.01) resetZoom();
});

/* ---------------- lock, fullscreen, wake lock ---------------- */

const SVG_OPEN = '<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">';
const ICON_LOCK = SVG_OPEN + '<rect x="5" y="11" width="14" height="9" rx="2.5"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/></svg>';
const ICON_UNLOCK = SVG_OPEN + '<rect x="5" y="11" width="14" height="9" rx="2.5"/><path d="M8 11V8a4 4 0 0 1 7.4-2.1"/></svg>';
$("#bLock").innerHTML = ICON_UNLOCK;
$("#unlock").innerHTML = ICON_LOCK;

function setLock(on) {
  locked = on;
  player.classList.toggle("locked", on);
  $("#bLock").classList.toggle("on", on);
  $("#bLock").innerHTML = on ? ICON_LOCK : ICON_UNLOCK;
  $("#unlock").classList.add("hidden");
  if (on) {
    clearTimeout(hudTimer);
    player.classList.remove("hud-on");
    sheet.classList.add("hidden");
  } else {
    showHUD(true);
  }
}
function showUnlock() {
  const b = $("#unlock");
  b.classList.remove("hidden");
  clearTimeout(unlockTimer);
  unlockTimer = setTimeout(() => b.classList.add("hidden"), 2500);
}
$("#unlock").addEventListener("click", e => { e.stopPropagation(); setLock(false); });
$("#bLock").onclick = () => setLock(!locked);

function requestFS() {
  if (document.fullscreenElement || document.webkitFullscreenElement) return;
  const el = player;
  const req = el.requestFullscreen || el.webkitRequestFullscreen;
  if (!req) return;
  try {
    const p = req.call(el);
    if (p && p.catch) p.catch(() => {});
  } catch (e) { /* not allowed here, the button still works */ }
}

function toggleFS() {
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {});
  } else if (player.requestFullscreen) {
    player.requestFullscreen().catch(() => {});
  } else if (video.webkitEnterFullscreen) {
    video.webkitEnterFullscreen(); // iPhone Safari: native video fullscreen
  }
}
$("#bFS").onclick = toggleFS;

const STANDALONE = matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
let landscape = false;

function paintRot() {
  const b = $("#bRot");
  if (!b) return;
  b.classList.toggle("on", landscape);
  b.textContent = landscape ? "Portrait" : "Landscape";
}

async function toggleRotate() {
  if (!screen.orientation || !screen.orientation.lock) {
    toast("Turn your phone sideways to rotate.");
    return;
  }
  try {
    if (!landscape) {
      // Browsers only allow rotation lock in fullscreen. The installed app does not need it.
      if (!STANDALONE && !document.fullscreenElement && player.requestFullscreen) {
        await player.requestFullscreen();
      }
      await screen.orientation.lock("landscape");
      landscape = true;
    } else {
      screen.orientation.unlock();
      landscape = false;
    }
  } catch (e) {
    toast("This browser cannot rotate the screen here.");
  }
  paintRot();
}
$("#bRot").onclick = toggleRotate;

document.addEventListener("fullscreenchange", () => {
  const on = !!document.fullscreenElement;
  $("#bFS").innerHTML = on ? "&#x2750;" : "&#x26F6;";
  if (!on && landscape && !STANDALONE) {
    screen.orientation?.unlock?.();
    landscape = false;
    paintRot();
  }
});

async function requestWake(on) {
  try {
    if (on && "wakeLock" in navigator && !wake) {
      wake = await navigator.wakeLock.request("screen");
      wake.addEventListener("release", () => { wake = null; });
    } else if (!on && wake) {
      await wake.release();
      wake = null;
    }
  } catch (e) { /* optional feature */ }
}
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible" && isOpen() && !video.paused) requestWake(true);
});

function mediaSession() {
  if (!("mediaSession" in navigator) || !cur) return;
  try {
    navigator.mediaSession.metadata = new MediaMetadata({
      title: cur.title, artist: "TV Player", album: cur.group || "Movies",
    });
    const h = (action, fn) => navigator.mediaSession.setActionHandler(action, fn);
    h("play", () => video.play().catch(() => {}));
    h("pause", () => video.pause());
    h("seekbackward", () => seekBy(-10));
    h("seekforward", () => seekBy(10));
    h("previoustrack", () => go(-1));
    h("nexttrack", () => go(1));
  } catch (e) { /* optional feature */ }
}

/* ---------------- top and bottom buttons ---------------- */

$("#bBack").onclick = () => history.back();
$("#bPlay").onclick = togglePlay;
$("#bBk").onclick = () => seekBy(-10);
$("#bFw").onclick = () => seekBy(10);
$("#bPrev").onclick = () => go(-1);
$("#bNext").onclick = () => go(1);
$("#bSpd").onclick = () => {
  const i = SPEEDS.indexOf(video.playbackRate);
  const r = SPEEDS[(i + 1) % SPEEDS.length];
  video.playbackRate = r;
  ui.speed = r;
  saveUI();
  $("#bSpd").textContent = r + "x";
  showHUD(true);
};
$("#bFit").onclick = () => {
  const i = FITS.findIndex(f => f[0] === video.style.objectFit);
  const f = FITS[(i + 1) % FITS.length];
  video.style.objectFit = f[0];
  ui.fit = f[0];
  saveUI();
  $("#bFit").textContent = f[1];
  showHUD(true);
};
$("#bCC").onclick = () => {
  if (!cur) return;
  sp.on = !sp.on;
  $("#bCC").classList.toggle("on", sp.on);
  rebuild(true);
  toast(sp.on ? "Subtitles on" : "Subtitles off");
};
$("#bMenu").onclick = () => openSheet("subs");
// One tap flips between the downloaded subtitles when the current one is early or late.
$("#bAlt").onclick = async () => {
  if (!cur) return;
  await refreshSubList();
  if (subOpts.length < 2) { toast("No other downloaded subtitle for this video"); return; }
  const i = subOpts.findIndex(o => o.id === activeSubId());
  const next = subOpts[(i + 1) % subOpts.length];
  await pickSub(next.id);
  toast("Subtitle: " + next.source);
};
window.addEventListener("popstate", () => { if (isOpen()) closePlayer(); });

/* ---------------- settings sheet: subtitles and adjustments ---------------- */

async function openSheet(tab) {
  if (!cur) return;
  sheet.dataset.tab = tab;
  sheet.classList.remove("hidden");
  player.classList.add("hud-on");
  clearTimeout(hudTimer);
  if (tab === "subs") await refreshSubList();
  renderSheet();
  if (tab === "find" && !findState.hits && !findState.busy) runFind();
}

function closeSheet() {
  sheet.classList.add("hidden");
  showHUD(true);
}

async function refreshSubList() {
  try {
    allSubs = await api("/api/subtitles");
  } catch (e) {
    allSubs = allSubs || [];
  }
  try {
    subOpts = cur ? await api(`/api/video/${encodeURIComponent(cur.id)}/subtitle-options`) : [];
  } catch (e) {
    subOpts = [];
  }
}

function renderSheet() {
  const tab = sheet.dataset.tab;
  const tabs = `<div class="tabs">
    <button class="${tab === "subs" ? "on" : ""}" data-tab="subs">Subtitles</button>
    <button class="${tab === "find" ? "on" : ""}" data-tab="find">Find online</button>
    <button class="${tab === "adjust" ? "on" : ""}" data-tab="adjust">Adjust</button>
    <button data-close="1" style="margin-left:auto" aria-label="Close">&#10005;</button>
  </div>`;
  const body = tab === "adjust" ? adjustTab() : tab === "find" ? findTab() : subsTab();
  sheet.innerHTML = tabs + body;
}

function activeSubId() {
  const v = lib.videos.find(x => cur && x.id === cur.id);
  if (!v) return "";
  if (v.subOff) return "none";
  return v.sub ? v.sub.id : "";
}

function optsHTML() {
  if (!subOpts.length) {
    return `<p class="hint">No downloaded subtitles for this video yet. They are fetched automatically in the background.</p>`;
  }
  const active = activeSubId();
  return subOpts.map(o => `
    <button class="subrow ${o.id === active ? "cur" : ""}" data-pick="${esc(o.id)}">
      <span>${esc(o.source)} · ${o.default ? "best match" : "alternative"}</span>
      <small>${o.id === active ? "In use" : "Use this"}</small>
    </button>`).join("");
}

function subsTab() {
  const q = (sheet.dataset.q || "").toLowerCase();
  return `
    ${nowUsing()}
    <h4>Downloaded for this video</h4>
    <div id="subOpts">${optsHTML()}</div>
    <div class="chips" style="margin:10px 0 8px">
      <button class="chip" data-pick="auto">Automatic</button>
      <button class="chip" data-pick="none">Off</button>
      <button class="chip" data-upload="1">Upload file</button>
      <button class="chip" data-refetch="1">Search again</button>
      <input type="file" id="subFile" accept=".srt,.vtt,.ass,.ssa" hidden>
    </div>
    <h4>All subtitle files</h4>
    <input class="search" id="subQ" type="search" placeholder="Search subtitle files" value="${esc(sheet.dataset.q || "")}" aria-label="Search subtitles">
    <div id="subList">${subListHTML(q)}</div>
    <p class="hint">Can't find it? Upload the subtitle file, or add its folder in Settings.</p>`;
}

function subListHTML(q) {
  const active = activeSubId();
  const items = (allSubs || []).filter(s => !q || s.rel.toLowerCase().includes(q)).slice(0, 300);
  if (!items.length) return `<p class="hint">No subtitle files match.</p>`;
  return items.map(s => `
    <button class="subrow ${s.id === active ? "cur" : ""}" data-pick="${esc(s.id)}">
      <span>${esc(s.rel)}</span><small>${esc(s.lang || "")}</small>
    </button>`).join("");
}

function adjustTab() {
  const plus = [0.1, 0.5, 1].map(o => `<button class="chip" data-act="offset" data-val="${o}">+${o}</button>`).join("");
  const minus = [-1, -0.5, -0.1].map(o => `<button class="chip" data-act="offset" data-val="${o}">${o}</button>`).join("");
  return `
    <h4>Subtitle size</h4>
    <div class="chips">
      <button class="chip" data-act="size" data-val="-1">A-</button>
      <span class="val">${ui.size}</span>
      <button class="chip" data-act="size" data-val="1">A+</button>
    </div>
    <h4>Delay (seconds)</h4>
    <div class="chips">${minus}<span class="val">${sp.offset.toFixed(1)}</span>${plus}</div>
    <div class="chips" style="margin-top:8px">
      <button class="chip" data-act="sync">Sync to nearest line now</button>
      <button class="chip" data-act="reset">Reset</button>
    </div>
    <h4>Speed fix (frame-rate drift)</h4>
    <div class="chips">
      <button class="chip" data-act="scale" data-val="1">Normal</button>
      <button class="chip" data-act="scale" data-val="0.95904">23.976 to 25</button>
      <button class="chip" data-act="scale" data-val="1.04271">25 to 23.976</button>
      <button class="chip" data-act="scale" data-val="0.96">24 to 25</button>
      <button class="chip" data-act="scale" data-val="1.04167">25 to 24</button>
    </div>
    <div class="chips" style="margin-top:8px">
      <button class="chip" data-act="scaleStep" data-val="-0.001">-0.1%</button>
      <span class="val">${sp.scale.toFixed(5)}</span>
      <button class="chip" data-act="scaleStep" data-val="0.001">+0.1%</button>
    </div>`;
}

function adjust(act, val) {
  const n = parseFloat(val);
  if (act === "size") {
    ui.size = clamp(ui.size + n, 1, 14);
    saveUI();
  } else if (act === "offset") {
    sp.offset = round1(sp.offset + n);
  } else if (act === "scale") {
    sp.scale = n;
  } else if (act === "scaleStep") {
    sp.scale = Math.round((sp.scale + n) * 100000) / 100000;
  } else if (act === "reset") {
    sp = { offset: 0, scale: 1, on: sp.on };
  } else if (act === "sync") {
    syncNearest();
    return;
  }
  rebuild(true);
  renderSheet();
}

// Sets the delay so that the cue nearest to the current position starts right now.
function syncNearest() {
  if (!raw.length) { toast("No subtitle loaded"); return; }
  const t = video.currentTime;
  let best = raw[0], bd = Infinity;
  for (const c of raw) {
    const d = Math.abs(c.s * sp.scale - t);
    if (d < bd) { bd = d; best = c; }
  }
  sp.offset = round1(t - best.s * sp.scale);
  toast("Synced to nearest line");
  rebuild(true);
}

async function pickSub(val) {
  if (!cur) return;
  const id = cur.id;
  try {
    await api(`/api/video/${encodeURIComponent(id)}/subtitle`, { method: "PUT", body: JSON.stringify({ sub: val }) });
    await refreshCur(id);
    toast(val === "none" ? "Subtitles off" : "Subtitle changed");
    await loadCues(cur);
    renderSheet();
  } catch (e) {
    toast(e.message);
  }
}

async function uploadSub(file) {
  if (!file || !cur) return;
  const id = cur.id;
  const fd = new FormData();
  fd.append("file", file);
  try {
    toast("Uploading...");
    const r = await fetch(`/api/video/${encodeURIComponent(id)}/subtitle/upload`, { method: "POST", body: fd });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.error || "Upload failed");
    await refreshCur(id);
    toast("Subtitle added");
    await loadCues(cur);
    renderSheet();
  } catch (e) {
    toast(e.message);
  }
}

// Reloads the library and points cur and the queue at the fresh objects.
async function refreshCur(id) {
  lib = await api("/api/library");
  await refreshSubList();
  cur = lib.videos.find(v => v.id === id) || cur;
  if (cur) queue = lib.videos.filter(x => keyOf(x) === keyOf(cur));
}

let findState = { q: "", hits: null, notes: [], busy: false, getting: "" };
let statTimer = 0, flashTok = 0;

const defaultQuery = v => v.kind === "episode" ? v.group : v.title.replace(/\s*\(\d{4}\)\s*$/, "");

function subSource(sub) {
  const n = (sub && (sub.name || sub.rel)) || "";
  return /opensubtitles/i.test(n) ? "OpenSubtitles" : /subtitlecat/i.test(n) ? "SubtitleCat" : "your file";
}

function nowUsing() {
  const v = lib.videos.find(x => cur && x.id === cur.id);
  if (!v) return "";
  if (v.subOff) return `<div class="now off">Subtitles are off</div>`;
  if (!v.sub) return `<div class="now off">No subtitle yet. Try "Search again" or the Find online tab.</div>`;
  return `<div class="now">In use: <b>${esc(subSource(v.sub))}</b>${v.sub.guess ? " (best guess)" : ""}
    <small>${esc(v.sub.rel || v.sub.name || "")}</small></div>`;
}

function setSubStat(kind, text) {
  const el = $("#subStat");
  if (!kind) { el.className = "substat hidden"; el.textContent = ""; return; }
  el.className = "substat " + kind;
  el.textContent = text;
}

function stopSubWatch() {
  clearInterval(statTimer);
  statTimer = 0;
}

function flashSub() {
  if (!cur || !cur.sub) return;
  const tok = ++flashTok;
  setSubStat("ok", `Subtitle: ${subSource(cur.sub)}${cur.sub.guess ? " (guess)" : ""} · tap CC to change`);
  setTimeout(() => { if (tok === flashTok && !statTimer) setSubStat("", ""); }, 4500);
}

// Shows what the server is doing about a missing subtitle, and applies it as soon as it is ready.
function watchSubtitle(v, force) {
  stopSubWatch();
  const id = v.id;
  const have = v.sub && !v.sub.guess;
  if (!force && (v.subOff || have)) {
    if (v.subOff) setSubStat("", ""); else flashSub();
    return;
  }
  setSubStat("busy", force ? "Searching again…" : "Searching for subtitles…");
  const t0 = Date.now();
  statTimer = setInterval(async () => {
    if (!cur || cur.id !== id) { stopSubWatch(); return; }
    try {
      const s = await api(`/api/video/${encodeURIComponent(id)}/subtitle-status`);
      if (!cur || cur.id !== id || !statTimer) return;
      if (s.state === "found" && s.at >= t0 - 3000) {
        await refreshCur(id);
        if (cur && cur.id === id && cur.sub) {
          stopSubWatch();
          await loadCues(cur);
          flashSub();
          if (!sheet.classList.contains("hidden") && sheet.dataset.tab === "subs") {
            await refreshSubList();
            renderSheet();
          }
        }
      } else if ((s.state === "none" || s.state === "error") && (!force || s.at >= t0 - 3000)) {
        stopSubWatch();
        setSubStat("warn", (s.msg || "No subtitle found.") + " Tap to search by hand.");
      } else if (s.state === "idle" && s.tried && !force) {
        stopSubWatch();
        setSubStat("warn", "Already searched, nothing matched. Tap to search by hand.");
      } else if (Date.now() - t0 > 150000) {
        stopSubWatch();
        setSubStat("warn", "Still no subtitle. Tap to search by hand.");
      }
    } catch (e) { /* keep trying */ }
  }, 3000);
}

async function refetchSubs() {
  if (!cur) return;
  try {
    await api(`/api/video/${encodeURIComponent(cur.id)}/subtitle/refetch`, { method: "POST" });
    toast("Searching again…");
    closeSheet();
    watchSubtitle(cur, true);
  } catch (e) {
    toast(e.message);
  }
}

function findTab() {
  const f = findState;
  let body;
  if (f.busy) {
    body = `<div class="busyrow"><span class="spin"></span>Searching OpenSubtitles and SubtitleCat…</div>`;
  } else if (f.hits === null) {
    body = "";
  } else if (!f.hits.length) {
    body = `<p class="hint">Nothing found. Try a shorter title, for example only the movie name.</p>`;
  } else {
    body = f.hits.map(h => `
      <button class="hit" data-get="${esc(h.ref)}"${f.getting ? " disabled" : ""}>
        <span class="src ${h.source === "OpenSubtitles" ? "os" : "sc"}">${esc(h.source)}</span>
        <span class="hmain"><b>${esc(h.title)}</b><small>${esc(h.detail)}</small></span>
        <span class="hact">${f.getting === h.ref ? "Downloading…" : "Use"}</span>
      </button>`).join("");
  }
  const notes = (f.notes || []).map(n => `<p class="hint warnhint">${esc(n)}</p>`).join("");
  return `
    <div class="findbar">
      <input class="search" id="findQ" type="search" placeholder="Movie or show title" value="${esc(f.q)}" aria-label="Search subtitles online">
      <button class="chip on" data-find="1">Search</button>
    </div>
    ${notes}
    <div id="findList">${body}</div>
    <p class="hint">Pick one to download it and use it for this video. Switch back any time from the Subtitles tab.</p>`;
}

async function runFind() {
  if (!cur) return;
  const id = cur.id;
  findState.busy = true;
  findState.hits = null;
  findState.notes = [];
  renderSheet();
  try {
    const d = await api(`/api/video/${encodeURIComponent(id)}/subtitle-search?q=${encodeURIComponent(findState.q || "")}`);
    if (!cur || cur.id !== id) return;
    findState.hits = d.hits || [];
    findState.notes = d.notes || [];
    if (!findState.q) findState.q = d.query || "";
  } catch (e) {
    findState.hits = [];
    findState.notes = [e.message];
  }
  findState.busy = false;
  renderSheet();
}

async function getHit(ref) {
  if (!cur) return;
  const id = cur.id;
  findState.getting = ref;
  renderSheet();
  try {
    await api(`/api/video/${encodeURIComponent(id)}/subtitle/fetch`, { method: "POST", body: JSON.stringify({ ref }) });
    stopSubWatch();
    await refreshCur(id);
    await loadCues(cur);
    toast("Subtitle applied");
    flashSub();
    sheet.dataset.tab = "subs";
  } catch (e) {
    toast(e.message);
  }
  findState.getting = "";
  renderSheet();
}

sheet.addEventListener("keydown", e => {
  if (e.key === "Enter" && e.target.id === "findQ") { e.preventDefault(); runFind(); }
});
$("#subStat").addEventListener("click", () => { if (cur) openSheet("find"); });

sheet.addEventListener("click", e => {
  const t = e.target.closest("button");
  if (!t) return;
  if (t.dataset.close) { closeSheet(); return; }
  if (t.dataset.tab) {
    sheet.dataset.tab = t.dataset.tab;
    renderSheet();
    if (t.dataset.tab === "find" && !findState.hits && !findState.busy) runFind();
    return;
  }
  if (t.dataset.find) { runFind(); return; }
  if (t.dataset.get) { getHit(t.dataset.get); return; }
  if (t.dataset.refetch) { refetchSubs(); return; }
  if (t.dataset.upload) { $("#subFile").click(); return; }
  if (t.dataset.pick !== undefined) { pickSub(t.dataset.pick); return; }
  if (t.dataset.act) adjust(t.dataset.act, t.dataset.val);
});
sheet.addEventListener("input", e => {
  if (e.target.id === "findQ") { findState.q = e.target.value; return; }
  if (e.target.id === "subQ") {
    sheet.dataset.q = e.target.value;
    $("#subList").innerHTML = subListHTML(e.target.value.toLowerCase());
  }
});
sheet.addEventListener("change", e => {
  if (e.target.id === "subFile") uploadSub(e.target.files[0]);
});

/* ---------------- keyboard ---------------- */

document.addEventListener("keydown", e => {
  if (!isOpen() || (e.target.matches && e.target.matches("input[type=search], input[type=text]"))) return;
  switch (e.key) {
    case " ":
    case "k": e.preventDefault(); togglePlay(); break;
    case "ArrowRight": seekBy(10); break;
    case "ArrowLeft": seekBy(-10); break;
    case "ArrowUp":
      video.volume = clamp(video.volume + 0.1, 0, 1);
      toast(`Volume ${Math.round(video.volume * 100)}%`);
      break;
    case "ArrowDown":
      video.volume = clamp(video.volume - 0.1, 0, 1);
      toast(`Volume ${Math.round(video.volume * 100)}%`);
      break;
    case "m": video.muted = !video.muted; toast(video.muted ? "Muted" : "Sound on"); break;
    case "f": toggleFS(); break;
    case "c": $("#bCC").click(); break;
    case "n": go(1); break;
    case "p": go(-1); break;
    case "g":
    case "h":
      if (cur) {
        sp.offset = round1(sp.offset + (e.key === "g" ? -0.1 : 0.1));
        rebuild(true);
        toast(`Delay ${sp.offset.toFixed(1)}s`);
      }
      break;
    case "Escape":
      if (!document.fullscreenElement) history.back();
      break;
    default: return;
  }
  showHUD();
});

/* ---------------- start ---------------- */

// External player.
//  - Computer: the mpv:// handler, with the whole series as a playlist (as before).
//  - Android: hands the video to the mpv-android app, at your saved position.
//  - iPhone / iPad: hands the video to the VLC app (mpv does not exist on iOS).
const UA = navigator.userAgent;
const IS_ANDROID = /android/i.test(UA);
const IS_IOS = /iphone|ipad|ipod/i.test(UA) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
const EXT_NAME = IS_IOS ? "VLC" : "mpv";

function playExternal(id) {
  const stream = `${location.origin}/api/video/${encodeURIComponent(id)}/stream`;
  const playlist = `${location.origin}/api/playlist.m3u?from=${encodeURIComponent(id)}`;

  if (IS_ANDROID) {
    // Same playlist the computer uses: resume positions, titles and next episodes.
    const u = new URL(playlist);
    const store = encodeURIComponent("https://play.google.com/store/apps/details?id=is.xyz.mpv");
    toast("Opening in mpv...");
    window.location.href =
      `intent://${u.host}${u.pathname}${u.search}#Intent;scheme=http;type=video/*;` +
      `package=is.xyz.mpv;S.browser_fallback_url=${store};end`;
    return;
  }
  if (IS_IOS) {
    toast("Opening in VLC...");
    window.location.href = `vlc-x-callback://x-callback-url/stream?url=${encodeURIComponent(stream)}`;
    return;
  }
  const b64 = btoa(playlist).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  toast("Opening in mpv...");
  window.location.href = `mpv://play/${b64}`;
}

$("#list").addEventListener("click", e => {
  const b = e.target.closest(".card");
  if (!b) return;
  if (b.dataset.series) { // a series card: jump to that series' own list
    const h = [...document.querySelectorAll("#list h2[data-sec]")].find(x => x.dataset.sec === b.dataset.series);
    if (h) {
      h.scrollIntoView({ behavior: "smooth", block: "start" });
      h.classList.add("flash");
      setTimeout(() => h.classList.remove("flash"), 1600);
    }
    return;
  }
  // On a computer, Shift+click always uses the browser player.
  if (ui.mpv && !e.shiftKey) playExternal(b.dataset.id);
  else openVideo(b.dataset.id);
});

const mpvBtn = $("#mpvBtn");
mpvBtn.classList.remove("hidden");
const paintMpv = () => { mpvBtn.textContent = ui.mpv ? `${EXT_NAME}: on` : `${EXT_NAME}: off`; };
paintMpv();
mpvBtn.onclick = () => {
  ui.mpv = !ui.mpv;
  saveUI();
  paintMpv();
  toast(ui.mpv ? `Videos open in ${EXT_NAME}` : "Videos open in the browser");
};

// Press / to jump to search (when the player is closed).
document.addEventListener("keydown", e => {
  if (e.key !== "/" || isOpen()) return;
  if (e.target.matches && e.target.matches("input, textarea")) return;
  e.preventDefault();
  $("#q").focus();
});

$("#q").addEventListener("input", renderLibrary);
$("#rescan").onclick = async () => {
  $("#stats").textContent = "Scanning...";
  try { await api("/api/rescan", { method: "POST" }); } catch (e) { toast(e.message); }
  loadLibrary();
};

loadLibrary().then(() => {
  const want = new URLSearchParams(location.search).get("play");
  if (!want) return;
  history.replaceState(null, "", location.pathname);
  openVideo(want);
});
if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

// Keep the grid's progress bars and recents current without a manual refresh,
// including progress saved from mpv on another device.
setInterval(() => {
  if (document.visibilityState === "visible" && !isOpen()) loadLibrary();
}, 7000);
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible" && !isOpen()) loadLibrary();
});
})();
