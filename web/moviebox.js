(() => {
"use strict";

const API = "/api/mb";
const $ = s => document.querySelector(s);
const qs = o => new URLSearchParams(o).toString();

/* ---------- phone Back button: close the top layer instead of leaving MovieBox ---------- */
const NAV = { entries: 0 };
function navPush() {
  try { history.pushState({ mb: 1 }, ""); NAV.entries++; } catch (e) { /* optional */ }
}
function closeTop() {
  const pe = $("#person");
  const cf = document.querySelector(".cfm .cfmno");
  if (cf) { cf.click(); return true; }
  if ($("#tray").classList.contains("open")) { closeTray(); return true; }
  if (pe.classList.contains("open") && !pe.classList.contains("under")) { closePerson(); return true; }
  if ($("#modal").classList.contains("open")) { closeModal(); return true; }
  if (view === "saved") { setView("discover"); return true; }
  return false;
}
window.addEventListener("popstate", () => {
  if (NAV.entries > 0) NAV.entries--;
  if (closeTop()) return;
  history.back(); // nothing left to close: skip leftover entries, then leave to the library
});

async function getJSON(u, opt) {
  const r = await fetch(u, opt);
  let d = null;
  try { d = await r.json(); } catch (e) { /* not JSON */ }
  if (!r.ok) throw new Error((d && d.error) || ("HTTP " + r.status));
  return d;
}
function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text != null) n.textContent = text;
  return n;
}
function setStatus(msg, err) {
  const s = $("#status");
  s.className = err ? "err" : "";
  s.textContent = msg || "";
}
let toastTimer = 0;
function toast(msg, kind) {
  const t = $("#toast");
  t.textContent = msg;
  t.className = "toast show " + (kind || "");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.remove("show"), 4200);
}
const genresOf = it => (it.genre || "").split(",").map(s => s.trim()).filter(Boolean);
const fmtSize = b => b >= 1073741824 ? (b / 1073741824).toFixed(2) + " GB" : Math.max(1, Math.round(b / 1048576)).toLocaleString() + " MB";
const sizeText = mb => mb >= 1024 ? (mb / 1024).toFixed(2) + " GB" : Math.round(mb).toLocaleString() + " MB";
const pad = n => String(n).padStart(2, "0");
const keyOf = (id, se, ep) => id + "-" + (se || 0) + "-" + (ep || 0);
const labelOf = x => x.series ? x.title + " S" + pad(x.se) + "E" + pad(x.ep) : x.title;
const pctOf = j => j.total > 0 ? Math.min(100, Math.floor(100 * j.done / j.total)) : 0;

/* ---------- skeletons ---------- */
function skCards(n) {
  const f = document.createDocumentFragment();
  for (let i = 0; i < n; i++) {
    const c = el("div", "card skc"), m = el("div", "meta");
    m.append(el("div", "sk line"), el("div", "sk line short"));
    c.append(el("div", "poster sk"), m);
    f.append(c);
  }
  return f;
}
function skRow() {
  const r = el("div", "row");
  r.append(skCards(8));
  return [el("div", "sk title"), r];
}
function skJobs(n) {
  const f = document.createDocumentFragment();
  for (let i = 0; i < n; i++) {
    const r = el("div", "skrow"), c = el("div", "col");
    c.append(el("div", "sk line"), el("div", "sk line short"));
    r.append(el("div", "sk th"), c);
    f.append(r);
  }
  return f;
}

/* ================= downloads (saved to the TV library) ================= */
const D = { active: [], done: [], keys: new Set(), byId: new Map(), jobs: new Map(), ready: false, timer: 0 };

function indexDownloads() {
  D.keys = new Set(D.done.map(x => x.key));
  D.byId = new Map();
  D.done.forEach(x => D.byId.set(x.id, (D.byId.get(x.id) || 0) + 1));
  D.jobs = new Map(D.active.map(j => [j.key, j]));
}

async function pollDownloads() {
  clearTimeout(D.timer);
  try {
    const d = await getJSON(API + "/downloads");
    const before = D.active.filter(j => j.state !== "error").map(j => j.key);
    D.active = d.active || [];
    D.done = d.done || [];
    D.ready = true;
    indexDownloads();
    before.forEach(k => {
      const x = D.done.find(y => y.key === k);
      if (x) {
        toast("Downloaded: " + labelOf(x) + (x.sub ? " · subtitles added" : ""), "ok");
        if (S.pendingPlay === k) { S.pendingPlay = ""; openInLibrary(x.videoId); }
      }
    });
  } catch (e) {
    D.ready = true;
  }
  onDownloadsChanged();
  if (D.active.some(j => j.state !== "error" && j.state !== "paused")) D.timer = setTimeout(pollDownloads, 1200);
  else if ($("#tray").classList.contains("open")) D.timer = setTimeout(pollDownloads, 5000);
}

function onDownloadsChanged() {
  const busy = D.active.filter(j => j.state !== "error").length;
  const c = $("#dlCount");
  c.hidden = !(busy || D.active.length);
  c.textContent = D.active.length;
  const sc = $("#savedCount");
  sc.hidden = !D.done.length;
  sc.textContent = D.done.length;
  paintBadges();
  paintModalDl();
  if ($("#tray").classList.contains("open")) renderTray();
  if (view === "saved") renderSaved();
  if ($("#modal").classList.contains("open")) {
    if (S.mode === "online") { renderEps(); updateSaveUI(); }
  }
}

function paintBadges() {
  document.querySelectorAll(".card[data-id]").forEach(c => {
    const id = c.dataset.id, series = c.dataset.series === "1";
    const p = c.querySelector(".poster");
    if (!p) return;
    const jobs = D.active.filter(j => j.id === id && j.state !== "error");
    const n = D.byId.get(id) || 0;
    let tag = p.querySelector(".tag"), bar = p.querySelector(".pbar");
    let text = "", cls = "";
    if (jobs.length) {
      cls = "tag busy";
      text = series ? "\u2B07 " + jobs.length + " saving" : jobs[0].state === "subtitles" ? "Subtitles…" : "\u2B07 " + pctOf(jobs[0]) + "%";
    } else if (n) {
      cls = "tag ok";
      text = series ? "\u2713 " + n + (n === 1 ? " episode" : " episodes") : "\u2713 In library";
    }
    if (!text) { if (tag) tag.remove(); if (bar) bar.remove(); return; }
    if (!tag) { tag = el("span"); p.appendChild(tag); }
    tag.className = cls;
    tag.textContent = text;
    if (jobs.length && !series) {
      if (!bar) { bar = el("div", "pbar"); bar.appendChild(el("i")); p.appendChild(bar); }
      bar.firstChild.style.width = pctOf(jobs[0]) + "%";
    } else if (bar) bar.remove();
  });
}

async function startSave(req) {
  try {
    const r = await getJSON(API + "/downloads", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(req),
    });
    if (r.state === "done") toast("Already downloaded", "ok");
    pollDownloads();
    return true;
  } catch (e) {
    toast(e.message, "bad");
    return false;
  }
}
function reqFor(it, se, ep, res) {
  const bili = !!(S.kind === "bili" && S.it && S.it.id === it.id);
  const goo = !!(S.it && S.it.id === it.id && (S.it.goo || S.kind === "goo"));
  const gooCode = goo ? ((S.gooCodes && S.gooCodes[(se || 0) + ":" + (ep || 0)]) || (it.series ? "" : $("#dlQuality").value)) : "";
  return { id: it.id, path: it.path, title: it.title, year: it.year || "", series: !!it.series,
           se: se || 0, ep: ep || 0, res: bili ? Number($("#biliRes").value) || 0 : Number(res) || 0, bili: bili ? $("#dlQuality").value : "",
           goo: gooCode,
           cover: it.cover || "", still: it.still || "" };
}

const TRAY = { open: new Set() }; // series ids that are expanded in the panel

function renderTray() {
  const body = $("#trayBody");
  const keepTop = body.scrollTop; // the panel refreshes while downloading; stay where you were
  body.replaceChildren();
  if (!D.ready) { body.append(skJobs(3)); return; }
  if (D.active.length) {
    body.append(el("div", "tsec", "In progress (" + D.active.length + ")"));
    D.active.forEach(j => body.append(jobRow(j)));
  }
  if (D.done.length) {
    const ids = [...new Set(D.done.map(x => x.id))];
    const groups = ids.map(groupOf).filter(Boolean).sort((a, b) => b.at - a.at);
    const movies = groups.filter(g => !g.series);
    const shows = groups.filter(g => g.series);
    if (movies.length) {
      body.append(el("div", "tsec", "Movies (" + movies.length + ")"));
      movies.forEach(g => body.append(doneRow(g.items[0])));
    }
    if (shows.length) {
      body.append(el("div", "tsec", "Series (" + shows.length + ")"));
      shows.forEach(g => trayShow(body, g));
    }
  }
  if (!D.active.length && !D.done.length) {
    const e = el("div", "empty");
    e.append(el("h2", "", "Nothing downloaded yet"), el("div", "", "Open a title and press Download."));
    body.append(e);
  }
  body.scrollTop = keepTop;
}
// One row per series; tap it to open or close the list of its episodes (in season/episode order).
function trayShow(body, g) {
  const open = TRAY.open.has(g.id);
  const r = el("div", "job playable grp"), col = el("div", "col");
  const total = g.items.reduce((a, x) => a + (x.size || 0), 0);
  col.append(el("div", "jt", g.title),
    el("div", "js", g.items.length + (g.items.length === 1 ? " episode" : " episodes") + " \u00b7 " + fmtSize(total)));
  const arrow = el("button", "x", open ? "\u25B2" : "\u25BC");
  arrow.type = "button";
  arrow.title = open ? "Hide episodes" : "Show episodes";
  arrow.setAttribute("aria-label", arrow.title);
  r.append(thumbOf(g), col, arrow);
  r.addEventListener("click", () => {
    if (open) TRAY.open.delete(g.id); else TRAY.open.add(g.id);
    renderTray();
  });
  body.append(r);
  if (open) {
    const sub = el("div", "grpbody");
    g.items.forEach(x => sub.append(doneRow(x)));
    body.append(sub);
  }
}
function thumbOf(x) {
  const src = x.still || x.cover;
  if (!src) return el("div", "ph");
  const i = el("img"); i.src = src; i.alt = ""; i.loading = "lazy";
  return i;
}
function jobRow(j) {
  const r = el("div", "job"), col = el("div", "col");
  const st = el("div", "js");
  const bar = el("div", "bar"), fill = el("i");
  bar.appendChild(fill);
  if (j.state === "error") { st.className = "js err"; st.textContent = j.error || "Download failed."; bar.hidden = true; }
  else if (j.state === "queued") { st.textContent = "Waiting for a free slot…"; bar.classList.add("indet"); }
  else if (j.state === "subtitles") { st.textContent = "Adding subtitles…"; fill.style.width = "100%"; }
  else if (j.state === "paused") {
    const p = pctOf(j);
    st.textContent = "Paused" + (j.total > 0 ? " at " + p + "% · " + fmtSize(j.done) + " of " + fmtSize(j.total) : "");
    fill.style.width = p + "%";
  }
  else if (j.state === "waiting") {
    const p = pctOf(j);
    st.textContent = "No connection, retrying… " + (j.total > 0 ? p + "% saved so far" : "");
    fill.style.width = p + "%";
  }
  else {
    const p = pctOf(j);
    st.textContent = (j.total > 0 ? p + "% · " + fmtSize(j.done) + " of " + fmtSize(j.total) : fmtSize(j.done)) +
      (j.speed > 0 ? " · " + fmtSize(j.speed) + "/s" : "") + (j.quality ? " · " + j.quality + "p" : "");
    if (j.total > 0) fill.style.width = p + "%"; else bar.classList.add("indet");
  }
  col.append(el("div", "jt", labelOf(j)), st, bar);
  r.append(thumbOf(j), col);
  if (j.state === "error") {
    const rb = el("button", "x retry", "Retry");
    rb.type = "button";
    rb.addEventListener("click", () => startSave({ id: j.id, path: j.path, title: j.title, year: j.year, series: j.series,
      se: j.se, ep: j.ep, res: j.res, cover: j.cover, still: j.still, bili: j.bili || "", goo: j.goo || "" }));
    r.append(rb);
  }
  if (j.final && j.done > 0 && j.state !== "subtitles") {
    const wb = el("button", "x watch", "Watch");
    wb.type = "button";
    wb.title = "Play what is downloaded so far";
    wb.setAttribute("aria-label", "Watch " + labelOf(j) + " while it downloads");
    wb.addEventListener("click", e => { e.stopPropagation(); playPartial(j); });
    r.append(wb);
  }
  if (["paused", "queued", "downloading", "waiting"].includes(j.state)) {
    const isPaused = j.state === "paused";
    const pb = el("button", "x", isPaused ? "\u25B6" : "\u23F8");
    pb.type = "button"; pb.title = isPaused ? "Resume" : "Pause"; pb.setAttribute("aria-label", pb.title);
    pb.addEventListener("click", async () => {
      try {
        await getJSON(API + "/downloads/" + encodeURIComponent(j.key) + (isPaused ? "/resume" : "/pause"), { method: "POST" });
      } catch (e) { toast(e.message, "bad"); }
      pollDownloads();
    });
    r.append(pb);
  }
  const x = el("button", "x", "\u2715");
  x.type = "button"; x.title = j.state === "error" ? "Dismiss" : "Cancel"; x.setAttribute("aria-label", x.title);
  x.addEventListener("click", async () => {
    try { await getJSON(API + "/downloads/" + encodeURIComponent(j.key), { method: "DELETE" }); } catch (e) { /* ignore */ }
    pollDownloads();
  });
  r.append(x);
  return r;
}
// Plays the part of a download that is already on this device. It only reads the file,
// so the download keeps going untouched, and it works offline.
async function playPartial(j) {
  const u = API + "/partial?" + qs({ key: j.key, title: labelOf(j) });
  try {
    const r = await fetch(u, { headers: { Range: "bytes=0-0" } });
    if (!r.ok) {
      let m = "";
      try { m = (await r.json()).error || ""; } catch (e) { /* not JSON */ }
      toast(m || "This download can't be played yet.", "bad");
      return;
    }
  } catch (e) { toast("Could not reach the server.", "bad"); return; }
  const wrap = el("div", "pplay");
  wrap.style.cssText = "position:fixed;inset:0;z-index:1000;background:#000;display:flex;flex-direction:column";
  const bar = el("div", "", "");
  bar.style.cssText = "display:flex;align-items:center;gap:10px;padding:calc(env(safe-area-inset-top) + 8px) 12px 8px;color:#fff;font-size:.9rem";
  const t = el("span", "", labelOf(j) + " \u00b7 still downloading");
  t.style.cssText = "flex:1;min-width:0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis";
  const close = el("button", "ghost", "Close");
  close.type = "button";
  const v = document.createElement("video");
  v.controls = true; v.autoplay = true; v.setAttribute("playsinline", "");
  v.style.cssText = "flex:1;min-height:0;width:100%;background:#000";
  close.addEventListener("click", () => { v.pause(); v.removeAttribute("src"); v.load(); wrap.remove(); });
  v.addEventListener("error", () => { t.textContent = "Can't play this part yet. Wait for a bit more to download."; });
  bar.append(t, close);
  wrap.append(bar, v);
  document.body.append(wrap);
  v.src = u;
  if (!v.getAttribute("src")) wrap.remove(); // the Android app took it over with its own player
}
function doneRow(x) {
  const r = el("div", "job playable"), col = el("div", "col");
  col.append(el("div", "jt", labelOf(x)),
    el("div", "js", [x.quality ? x.quality + "p" : "", fmtSize(x.size), x.sub ? "subtitles ✓" : "no subtitles yet"].filter(Boolean).join(" · ")));
  const rd = el("button", "x", "\u21BB");
  rd.type = "button";
  rd.title = "Download again";
  rd.setAttribute("aria-label", "Download " + labelOf(x) + " again");
  rd.addEventListener("click", async e => {
    e.stopPropagation();
    const ok = await confirmDelete("Download " + labelOf(x) + " again?",
      "The current copy (" + fmtSize(x.size) + ") is removed and downloaded again from the start.");
    if (!ok) return;
    try {
      await getJSON(API + "/downloaded/" + encodeURIComponent(x.key), { method: "DELETE" });
    } catch (err) { toast(err.message, "bad"); return; }
    await startSave({ id: x.id, path: x.path, title: x.title, year: x.year, series: x.series,
      se: x.se, ep: x.ep, res: x.res, cover: x.cover, still: x.still, bili: x.bili || "", goo: x.goo || "" });
  });
  r.append(thumbOf(x), col);
  if (x.path) r.append(rd); // old items rebuilt from file names have no MovieBox link
  r.addEventListener("click", () => { closeTray(); openLocal(groupOf(x.id), x.key); });
  return r;
}
function openTray() {
  if (!$("#tray").classList.contains("open")) navPush();
  $("#tray").classList.add("open");
  $("#tray").setAttribute("aria-hidden", "false");
  renderTray();
  pollDownloads();
}
function closeTray() {
  $("#tray").classList.remove("open");
  $("#tray").setAttribute("aria-hidden", "true");
}
$("#dlToggle").addEventListener("click", () => $("#tray").classList.contains("open") ? closeTray() : openTray());
$("#trayClose").addEventListener("click", closeTray);

/* ================= cards ================= */
function makeCard(it) {
  const b = el("button", "card");
  b.type = "button";
  b.dataset.id = it.id;
  b.dataset.series = it.series ? "1" : "0";
  const p = el("div", "poster");
  const noimg = () => {
    if (p.querySelector(".noimg")) return;
    const n = el("div", "noimg");
    n.append(el("span", "ni", "\uD83C\uDFAC"), el("span", "nt", it.title));
    p.appendChild(n);
  };
  if (it.cover) {
    const im = el("img");
    p.classList.add("ld"); // shimmer skeleton stays until the cover has really loaded
    im.decoding = "async";
    im.alt = it.title;
    im.loading = CARDS.size < 18 ? "eager" : "lazy";
    let tries = 0;
    im.onload = () => { p.classList.remove("ld"); const n = p.querySelector(".noimg"); if (n) n.remove(); };
    im.onerror = () => {
      if (tries < 2) { // retry quietly before giving up
        tries++;
        setTimeout(() => { im.src = it.cover + (it.cover.includes("?") ? "&" : "?") + "r=" + tries; }, 700 * tries);
        return;
      }
      p.classList.remove("ld"); im.remove(); noimg();
    };
    im.src = it.cover;
    p.appendChild(im);
  } else noimg();
  p.appendChild(el("span", "badge" + (it.series ? " s" : ""), it.series ? "Series" : "Movie"));
  if (it.imdb && it.imdb !== "0") p.appendChild(el("span", "rate", "\u2605 " + it.imdb));
  const m = el("div", "meta");
  m.append(el("div", "t", it.title), el("div", "y", [it.year, genresOf(it)[0]].filter(Boolean).join(" · ")));
  b.append(p, m);
  CARDS.set(it.id, it);
  if (!it.series && !it.goo) {
    // Only movies can be ticked on the home page. TV shows are opened to choose episodes.
    const pk = el("span", "pk");
    pk.setAttribute("role", "checkbox");
    pk.title = "Select";
    pk.addEventListener("click", e => { e.stopPropagation(); togglePick(it); });
    p.appendChild(pk);
  }
  b.addEventListener("click", () => {
    if (!it.series && !it.goo && (PICK.on || PICK.map.size)) { togglePick(it); return; }
    openItem(it);
  });
  if (PICK.map.has(it.id)) b.classList.add("picked");
  const av = AV.get(it.id);
  if (av && av.state === "none") p.appendChild(el("span", "vipmark", "VIP only"));
  schedBadges(); // paint the ⬇ / ✓ badge on this card right away
  return b;
}
let badgeTimer = 0;
function schedBadges() {
  if (badgeTimer) return;
  badgeTimer = setTimeout(() => { badgeTimer = 0; paintBadges(); }, 0);
}
function chip(label, on, fn) {
  const c = el("button", "chip" + (on ? " on" : ""), label);
  c.type = "button";
  c.addEventListener("click", fn);
  return c;
}

/* ================= views ================= */
let view = "discover";
function setView(v) {
  if (v === "saved" && view !== "saved") navPush();
  view = v;
  document.querySelectorAll(".views button").forEach(b => b.classList.toggle("on", b.dataset.view === v));
  $("#discover").hidden = v !== "discover";
  $("#saved").hidden = v !== "saved";
  if (v === "saved") { setStatus(""); renderSaved(); pollDownloads(); }
  else maybeMore();
}
document.querySelectorAll(".views button").forEach(b => b.addEventListener("click", () => setView(b.dataset.view)));

function groupOf(id) {
  const items = D.done.filter(x => x.id === id).sort((a, b) => (a.se - b.se) || (a.ep - b.ep));
  if (!items.length) return null;
  const f = items[0];
  return { id, title: f.title, year: f.year, series: f.series, cover: f.cover, still: f.still, path: f.path, items,
           at: Math.max(...items.map(i => i.at)) };
}
function renderSaved() {
  const box = $("#saved");
  box.replaceChildren();
  if (!D.ready) {
    const g = el("div", "grid");
    g.append(skCards(8));
    box.append(el("div", "sk title"), g);
    return;
  }
  const ids = [...new Set(D.done.map(x => x.id))];
  const groups = ids.map(groupOf).filter(Boolean).sort((a, b) => b.at - a.at);
  if (!groups.length) {
    const e = el("div", "empty");
    e.append(el("h2", "", "Nothing downloaded yet"),
      el("div", "", "Open any title and press Download. It appears here and in the TV Player library, with subtitles."));
    box.append(e);
    return;
  }
  [["Movies", groups.filter(g => !g.series)], ["Series", groups.filter(g => g.series)]].forEach(([title, list]) => {
    if (!list.length) return;
    const g = el("div", "grid");
    list.forEach(grp => g.appendChild(savedCard(grp)));
    box.append(el("h2", "sec", title), g);
  });
}
function savedCard(g) {
  const b = el("button", "card");
  b.type = "button";
  const p = el("div", "poster");
  {
    // poster first, then the wide picture, then the picture saved in your library
    const local = g.items[0].videoId ? "/api/video/" + g.items[0].videoId + "/thumb" : "";
    const srcs = [g.cover, g.still, local].filter(Boolean);
    let n = 0;
    if (srcs.length) {
      p.classList.add("ld");
      const im = el("img"); im.loading = "lazy"; im.alt = "";
      im.onload = () => p.classList.remove("ld");
      im.onerror = () => {
        if (++n < srcs.length) { im.src = srcs[n]; return; }
        p.classList.remove("ld"); im.remove(); p.appendChild(el("div", "noimg", "\uD83C\uDFAC"));
      };
      im.src = srcs[0];
      p.appendChild(im);
    } else p.appendChild(el("div", "noimg", "\uD83C\uDFAC"));
  }
  p.appendChild(el("span", "badge" + (g.series ? " s" : ""), g.series ? "Series" : "Movie"));
  const n = g.items.length;
  p.appendChild(el("span", "tag ok", g.series ? "\u2713 " + n + (n === 1 ? " episode" : " episodes") : "\u2713 " + fmtSize(g.items[0].size)));
  const m = el("div", "meta");
  m.append(el("div", "t", g.title), el("div", "y", g.year || ""));
  p.appendChild(makeDel(g.items.map(x => x.key), g.series ? "all episodes" : "this movie"));
  b.append(p, m);
  b.addEventListener("click", () => openLocal(g));
  return b;
}

/* ---------- delete downloaded copies: first tap asks "Sure?", second tap deletes ---------- */
function confirmDelete(title, detail) {
  return new Promise(res => {
    navPush(); // the phone Back button answers "Cancel"
    const ov = el("div", "cfm"), box = el("div", "cfmbox"), row = el("div", "cfmrow");
    const no = el("button", "cfmno", "Cancel"), yes = el("button", "cfmyes", "Delete");
    no.type = "button"; yes.type = "button";
    const done = v => { ov.remove(); res(v); };
    no.addEventListener("click", () => done(false));
    yes.addEventListener("click", () => done(true));
    ov.addEventListener("click", e => { if (e.target === ov) done(false); });
    row.append(no, yes);
    box.append(el("h3", "", title), el("p", "", detail), row);
    ov.append(box);
    document.body.append(ov);
  });
}
function makeDel(keys, what) {
  const x = el("span", "delx", "\u2715");
  x.setAttribute("role", "button");
  x.setAttribute("aria-label", "Delete " + what);
  x.title = "Delete " + what;
  x.addEventListener("click", async e => {
    e.stopPropagation(); e.preventDefault();
    const items = D.done.filter(d => keys.includes(d.key));
    if (!items.length) return;
    const name = keys.length > 1 ? items[0].title : labelOf(items[0]);
    const total = items.reduce((a, d) => a + (d.size || 0), 0);
    const count = items.length > 1 ? items.length + " files \u00b7 " : "";
    const ok = await confirmDelete("Delete " + name + "?",
      count + fmtSize(total) + ". The video and its subtitles are removed from your phone. This cannot be undone.");
    if (ok) await deleteKeys(keys);
  });
  return x;
}
async function deleteKeys(keys) {
  let ok = 0;
  for (const k of keys) {
    try { await getJSON(API + "/downloaded/" + encodeURIComponent(k), { method: "DELETE" }); ok++; }
    catch (e) { toast(e.message, "bad"); break; }
  }
  await pollDownloads();
  if (ok) toast(ok === 1 ? "Deleted" : "Deleted " + ok + " files", "ok");
  if (S.mode === "local" && $("#modal").classList.contains("open") && S.group) {
    const g = groupOf(S.group.id);
    if (g && g.series) openLocal(g); else closeModal();
  }
}

/* ================= home / endless browse ================= */
const H = { gen: 0, tab: "", tabs: [], items: [], page: 1, hasMore: true, loading: false,
            genre: "", type: "", sort: "trending", mode: "home", chain: 0 };

async function initHome() {
  paintHomeSkeleton();
  try { H.tabs = await getJSON(API + "/tabs"); } catch (e) { H.tabs = []; }
  H.tab = H.tabs.length ? H.tabs[0].id : "";
  renderTabs();
  loadHome();
}
function renderTabs() {
  $("#tabs").replaceChildren(); // the All / Movies / TV Shows bar replaces these chips
}
function paintHomeSkeleton() {
  const b = el("div", "slide sk");
  $("#banner").replaceChildren(b);
  const rows = $("#rows");
  rows.replaceChildren();
  for (let i = 0; i < 2; i++) rows.append(...skRow());
  renderFilters();
  syncHome();
  const g = $("#browse");
  g.replaceChildren(skCards(12));
  $("#more").textContent = "";
}
async function loadHome() {
  const gen = ++H.gen;
  Object.assign(H, { items: [], page: 1, hasMore: true, loading: false, genre: "", type: "", chain: 0 });
  paintHomeSkeleton();
  try {
    const d = await getJSON(API + "/home?" + qs({ tab: H.tab }));
    if (gen !== H.gen) return;
    renderBanner(d.banner || []);
    $("#rows").replaceChildren();
    (d.sections || []).forEach(s => addRow(s.title, s.items));
    setStatus("");
  } catch (err) {
    if (gen !== H.gen) return;
    $("#banner").replaceChildren();
    $("#rows").replaceChildren();
    setStatus("Could not load the home page: " + err.message, true);
  }
  loadMore();
}
function renderBanner(list) {
  const box = $("#banner");
  box.replaceChildren();
  list.forEach(it => {
    const s = el("button", "slide");
    s.type = "button";
    const img = it.still || it.cover;
    if (img) s.style.backgroundImage = "url('" + img + "')";
    const t = el("div", "st"), b = el("b", "", it.title);
    const m = el("span", "", [it.year, genresOf(it).slice(0, 3).join(", "), it.imdb && it.imdb !== "0" ? "\u2605 " + it.imdb : ""].filter(Boolean).join(" · "));
    t.append(b, m); s.appendChild(t);
    s.addEventListener("click", () => openItem(it));
    box.appendChild(s);
  });
}
function addRow(title, items) {
  if (!items || !items.length) return;
  const row = el("div", "row");
  items.forEach(it => row.appendChild(makeCard(it)));
  $("#rows").append(el("h2", "sec", title || "Browse"), row);
}
// label shown on the chip, and the genre words from the server that it matches (lowercase)
const GENRES = [
  ["All", []],
  ["Action", ["action"]],
  ["Romance", ["romance"]],
  ["Drama", ["drama"]],
  ["Cartoons", ["animation", "cartoon", "anime"]],
  ["Comedy", ["comedy"]],
  ["Horror", ["horror"]],
  ["Sci-Fi", ["sci-fi", "science fiction", "sci-fi & fantasy"]],
  ["Thriller", ["thriller"]],
  ["Crime", ["crime"]],
  ["Adventure", ["adventure"]],
  ["Fantasy", ["fantasy"]],
  ["Family", ["family"]],
  ["Mystery", ["mystery"]],
  ["Documentary", ["documentary"]],
];
function filtered() {
  const gm = H.genre ? (GENRES.find(g => g[0] === H.genre) || [H.genre, [H.genre.toLowerCase()]])[1] : null;
  let a = H.items.filter(x =>
    (!H.type || (H.type === "series") === !!x.series) &&
    (!gm || genresOf(x).some(g => gm.includes(g.toLowerCase()))));
  if (H.sort === "new") a = a.slice().sort((x, y) => (y.year || "").localeCompare(x.year || ""));
  else if (H.sort === "rated") a = a.slice().sort((x, y) => (parseFloat(y.imdb) || 0) - (parseFloat(x.imdb) || 0));
  return a;
}
// With a filter on, hide the banner and rows so the matching grid starts right under the bar.
function syncHome() {
  const f = !!(H.genre || H.type);
  ["#banner", "#rows"].forEach(s => { const n = $(s); if (n) n.hidden = f; });
  const t = $("#secTitle");
  if (t) t.textContent = f
    ? [H.genre, H.type === "movie" ? "Movies" : H.type === "series" ? "TV Shows" : ""].filter(Boolean).join(" · ")
    : "Discover";
}
function applyFilters() {
  window.scrollTo({ top: 0 });
  // Back to All + All: reload the normal home page with its banner and rows.
  if (!H.type && !H.genre) { loadHome(); return; }
  H.gen++; // cancels any request still in flight
  Object.assign(H, { items: [], page: 1, hasMore: true, loading: false, chain: 0 });
  renderFilters();
  syncHome();
  renderBrowse();
  loadMore();
}
function renderFilters() {
  const box = $("#filters");
  const old = box.querySelector(".gbar");
  const keep = old ? old.scrollLeft : 0; // keep the chip row where the user scrolled it

  const row = el("div", "frow"), seg = el("div", "seg");
  [["", "All"], ["movie", "Movies"], ["series", "TV Shows"]].forEach(([v, l]) => {
    const b = el("button", H.type === v ? "on" : "", l);
    b.type = "button";
    b.addEventListener("click", () => { H.type = v; applyFilters(); });
    seg.appendChild(b);
  });
  const sel = el("select");
  [["trending", "Trending"], ["new", "Newest"], ["rated", "Top rated"]].forEach(([v, l]) => sel.appendChild(new Option(l, v)));
  sel.value = H.sort;
  sel.addEventListener("change", () => { H.sort = sel.value; renderBrowse(); });
  row.append(seg, sel);

  const gb = el("div", "gbar");
  GENRES.forEach(([label]) => {
    const on = label === "All" ? !H.genre : H.genre === label;
    gb.appendChild(chip(label, on, () => { H.genre = label === "All" ? "" : label; applyFilters(); }));
  });

  box.replaceChildren(row, gb);
  gb.scrollLeft = keep;
}
function renderBrowse() {
  const box = $("#browse");
  const list = filtered();
  box.querySelectorAll(".skc").forEach(n => n.remove());
  const cards = [...box.querySelectorAll(".card[data-id]")];
  // Same cards in the same order: keep them (no flicker) and only add the new ones.
  const same = cards.length <= list.length && cards.every((c, i) => c.dataset.id === list[i].id);
  if (!same) box.replaceChildren();
  list.slice(same ? cards.length : 0).forEach(it => box.appendChild(makeCard(it)));
  if (H.loading) box.appendChild(skCards(list.length ? 6 : 12));
  $("#more").textContent = H.loading ? "" : H.hasMore ? "Scroll for more…"
    : (list.length ? "That's everything." : (H.items.length ? "Nothing matches these filters." : ""));
  paintBadges();
}
async function loadMore() {
  if (H.loading || !H.hasMore || H.mode !== "home") return;
  H.loading = true;
  const gen = H.gen;
  renderBrowse();
  try {
    const aliases = (GENRES.find(g => g[0] === H.genre) || ["", []])[1].join(",");
    const d = await getJSON(API + "/browse?" + qs({ tab: H.tab, page: H.page, type: H.type || "all", genre: aliases }));
    if (gen !== H.gen) return;
    const seen = new Set(H.items.map(x => x.id));
    d.items.forEach(x => { if (!seen.has(x.id)) { seen.add(x.id); H.items.push(x); } });
    H.page = d.next;
    H.hasMore = !!d.hasMore && H.page <= 2000; // trust the server; an empty page no longer ends the list
    H.loading = false;
    renderBrowse();
    if (++H.chain < 6) maybeMore();
  } catch (err) {
    if (gen !== H.gen) return;
    H.loading = false;
    renderBrowse();
    $("#more").textContent = "Couldn't load more: " + err.message + " (scroll to retry)";
  }
}
function maybeMore() {
  if (view !== "discover" || H.mode !== "home" || !H.hasMore || H.loading) return;
  if ($("#more").getBoundingClientRect().top < window.innerHeight + 800) loadMore();
}
let scrollTick = 0;
window.addEventListener("scroll", () => {
  if (scrollTick) return; // at most once per frame, no layout work on every scroll event
  scrollTick = requestAnimationFrame(() => { scrollTick = 0; H.chain = 0; maybeMore(); });
}, { passive: true });
// Also fires when the bottom of the list comes into view without any scrolling (big screens, short results).
new IntersectionObserver(() => { H.chain = 0; maybeMore(); }, { rootMargin: "800px" }).observe($("#more"));
function showHome() {
  H.mode = "home";
  $("#results").hidden = true;
  $("#results").replaceChildren();
  $("#homeWrap").hidden = false;
  setStatus("");
  setView("discover");
  maybeMore();
}
$("#logo").addEventListener("click", () => { $("#q").value = ""; showHome(); });

/* ---------- search ---------- */
$("#searchForm").addEventListener("submit", async e => {
  e.preventDefault();
  const q = $("#q").value.trim();
  if (!q) { showHome(); return; }
  setView("discover");
  H.mode = "search";
  window.scrollTo(0, 0);
  $("#homeWrap").hidden = true;
  const box = $("#results");
  box.hidden = false;
  box.replaceChildren(skCards(12));
  setStatus("Searching for “" + q + "”…");
  let results = [], failed = null;
  try {
    results = await getJSON(API + "/search?" + qs({ q }));
  } catch (err) { failed = err; }
  if (H.mode !== "search") return;
  box.replaceChildren();
  results.forEach(it => box.appendChild(makeCard(it)));
  paintBadges();

  // "Looks alike" = same title as typed, or the typed title plus at most one extra word.
  const norm = t => String(t || "").toLowerCase().replace(/[^a-z0-9]+/g, " ").trim();
  const nq = norm(q), nqLen = nq.split(" ").length;
  const alike = t => {
    const n = norm(t).replace(/ s\d+( s\d+)?$/, ""); // "Show S1-S4" counts as "Show"
    if (n === nq) return true;
    return (" " + n + " ").includes(" " + nq + " ") && n.split(" ").length - nqLen <= 1;
  };
  const haveClose = results.some(x => alike(x.title));
  const useGoo = GOO.on || !haveClose; // button on = always, otherwise only when MovieBox has no close match

  if (!useGoo) {
    setStatus(results.length + " results for “" + q + "”");
    return;
  }
  setStatus(results.length ? results.length + " results for “" + q + "”. Checking Goojara…" : "Checking Goojara…");
  const goo = await getJSON(API + "/goo/find?" + qs({ q })).then(d => d.items || []).catch(() => []);
  if (H.mode !== "search" || $("#q").value.trim() !== q) return;
  const have = new Set(results.map(x => norm(x.title) + "|" + (x.series ? 1 : 0)));
  const extra = goo.filter(x => alike(x.title) && !have.has(norm(x.title) + "|" + (x.series ? 1 : 0)));
  const top = document.createDocumentFragment();
  extra.forEach(it => top.appendChild(makeCard(it)));
  box.prepend(top);
  paintBadges();
  const total = results.length + extra.length;
  if (!total) setStatus(failed ? "Search failed: " + failed.message : "No results for “" + q + "”.", !!failed);
  else setStatus(total + " results for “" + q + "”" + (extra.length ? " (" + extra.length + " from Goojara)" : ""));
});

/* ================= title sheet ================= */
const S = { mode: "online", it: null, se: 0, ep: 0, src: null, token: 0, dtoken: 0, etoken: 0, autoplay: false,
            detail: null, eps: [], avail: {}, group: null, cur: null };
const video = $("#video");

function showControls(state) { // "none" | "loading" | "ready"
  $("#controls").hidden = state !== "ready";
  $("#ctlSk").hidden = state !== "loading";
}
function setLink(a, href) {
  if (href) { a.href = href; a.classList.remove("disabled"); }
  else { a.removeAttribute("href"); a.classList.add("disabled"); }
}
function setNote(msg, cls) {
  const n = $("#note");
  n.className = "note" + (cls ? " " + cls : "");
  n.textContent = msg || "";
}
function clearSources() {
  S.kind = "";
  $("#playBtn").disabled = true;
  setLink($("#dlBtn"), null); setLink($("#subDl"), null);
  ["#quality", "#dlQuality", "#subSel"].forEach(s => $(s).replaceChildren());
  $("#dlLab").textContent = "Download quality";
  $("#biliRes").replaceChildren();
  $("#biliResLab").hidden = true;
  $("#altSel").replaceChildren();
  $("#altLab").hidden = true;
  showControls("none");
  setNote("");
  updateSaveUI();
}
function openModalShell(mode) {
  S.mode = mode;
  S.token++; S.dtoken++; S.etoken++; S.autoplay = false;
  $("#onlineOnly").hidden = mode !== "online";
  $("#castBox").hidden = true;
  $("#castRow").replaceChildren();
  if ($("#person").classList.contains("open")) pLayer(false); // a title opened from a person page shows on top
  $("#localOnly").hidden = mode !== "local";
  $("#saveBtn").hidden = mode !== "online";
  $("#dlBtn").hidden = mode !== "online";
  $("#subDl").hidden = mode !== "online";
  $("#openTv").hidden = mode !== "local";
  $("#epNav").hidden = true;
  resetPlayer();
  if (!$("#modal").classList.contains("open")) navPush();
  $("#modal").classList.add("open");
  $("#modal").setAttribute("aria-hidden", "false");
  document.body.style.overflow = "hidden";
  $("#modal").scrollTop = 0;
}
function paintHead(it, sub) {
  $("#mTitle").textContent = it.title;
  $("#mSub").textContent = sub;
  const hero = $("#hero");
  hero.style.backgroundImage = it.still ? "url('" + it.still + "')" : (it.cover ? "url('" + it.cover + "')" : "");
  const po = $("#mPoster");
  if (it.cover) { po.src = it.cover; po.hidden = false; } else po.hidden = true;
}
function subLine(it, extra) {
  return [it.year, it.series ? "Series" : "Movie", it.imdb && it.imdb !== "0" ? "IMDb " + it.imdb : "", ...(extra || [])].filter(Boolean).join(" · ");
}

function openItem(it) {
  ALT.direct = false;
  $("#saveSeries").hidden = false;
  if (it.goo) { openGoo(it); return; }
  Object.assign(S, { it, se: 0, ep: 0, src: null, detail: null, eps: [], avail: {}, group: null, cur: null });
  openModalShell("online");
  paintHead(it, subLine(it, [genresOf(it).join(", ")]));
  $("#mDesc").textContent = it.desc || "";
  $("#mDescSk").hidden = !!it.desc;
  $("#seasonBox").hidden = !it.series;
  $("#epBox").hidden = true;
  $("#seasons").replaceChildren();
  $("#eps").replaceChildren();
  $("#saveSeason").hidden = true;
  if (it.series) {
    const bar = $("#seasons");
    for (let i = 0; i < 4; i++) bar.appendChild(el("div", "sk chipsk"));
  }
  clearSources();
  if (!it.series) { showControls("loading"); loadSources(); }
  loadDetail();
}

async function loadDetail() {
  const it = S.it, my = ++S.dtoken;
  try {
    const d = await getJSON(API + "/detail?" + qs({ path: it.path }));
    if (my !== S.dtoken) return;
    S.detail = d;
    $("#mDescSk").hidden = true;
    const text = [d.desc, d.cast && d.cast.length ? "Cast: " + d.cast.join(", ") : ""].filter(Boolean).join("\n\n");
    if (text) $("#mDesc").textContent = text;
    const dur = d.duration ? Math.floor(d.duration / 3600) + "h " + Math.round((d.duration % 3600) / 60) + "m" : "";
    $("#mSub").textContent = subLine(it, [genresOf(d).join(", ") || genresOf(it).join(", "), d.country, it.series ? "" : dur]);
    if (it.series) fillSeasons(d.seasons || []);
    renderCast(d.stars || []);
  } catch (err) {
    if (my !== S.dtoken) return;
    $("#mDescSk").hidden = true;
    if (it.series) { $("#seasons").replaceChildren(); setNote("Could not load the season list: " + err.message, "err"); }
  }
}

function closeModal() {
  resetPlayer();
  S.token++; S.dtoken++; S.etoken++;
  $("#modal").classList.remove("open");
  $("#modal").setAttribute("aria-hidden", "true");
  if ($("#person").classList.contains("open")) { pLayer(true); document.body.style.overflow = "hidden"; }
  else document.body.style.overflow = "";
}
$("#closeBtn").addEventListener("click", closeModal);
$("#modal").addEventListener("click", e => { if (e.target.id === "modal") closeModal(); });
document.addEventListener("keydown", e => {
  if (e.key !== "Escape") return;
  const pe = $("#person");
  if (pe.classList.contains("open") && !pe.classList.contains("under")) closePerson();
  else if ($("#modal").classList.contains("open")) closeModal();
  else if ($("#tray").classList.contains("open")) closeTray();
});

function resetPlayer() {
  video.pause();
  video.removeAttribute("src");
  video.querySelectorAll("track").forEach(t => t.remove());
  video.load();
  $("#player").classList.remove("on");
  $("#vmsg").classList.remove("on");
}
function baseParams() { return { id: S.it.id, path: S.it.path, se: S.se, ep: S.ep }; }
const curKey = () => keyOf(S.it.id, S.se, S.ep);

async function loadBiliSubs(my) {
  const sub = $("#subSel");
  sub.replaceChildren();
  sub.appendChild(new Option("None", ""));
  try {
    const i = await getJSON(API + "/bili/info?" + qs({ aid: $("#quality").value }));
    if (my !== S.token || S.kind !== "bili") return;
    (i.captions || []).forEach(c => sub.appendChild(new Option(c.name, c.lan)));
    const en = (i.captions || []).find(c => /^en/i.test(c.lan));
    sub.value = en ? en.lan : "";
    const rs = $("#biliRes"), keep = rs.value;
    rs.replaceChildren();
    (i.qualities || []).forEach(h => rs.appendChild(new Option(h + "p", h)));
    if (rs.options.length) rs.value = [...rs.options].some(o => o.value === keep) ? keep : rs.options[0].value;
    $("#biliResLab").hidden = rs.options.length < 2;
  } catch (e) { sub.value = ""; }
  updateLinks();
}
// Only called when MovieBox has nothing. Checks Bilibili and Goojara together.
// Returns true if it handled the screen.
const ALT = { by: { bili: [], goo: [] }, both: false };
const altName = k => k === "bili" ? "Bilibili" : "Goojara";
async function tryBili(my, why) {
  if (!S.it || S.it.series) return false;
  setNote(why + " Checking Bilibili and Goojara…");
  const q = qs({ title: S.it.title, year: S.it.year || "" });
  const [b, g] = await Promise.all([
    getJSON(API + "/bili/search?" + q).then(d => d.items || []).catch(() => []),
    getJSON(API + "/goo/search?" + q).then(d => d.items || []).catch(() => []),
  ]);
  if (my !== S.token) return true; // you moved on to something else
  ALT.by = { bili: b, goo: g };
  const found = ["bili", "goo"].filter(k => ALT.by[k].length);
  if (!found.length) return false;
  ALT.both = found.length > 1;
  const sel = $("#altSel");
  sel.replaceChildren();
  found.forEach(k => {
    const n = ALT.by[k].length;
    sel.appendChild(new Option(altName(k) + " · " + n + (n === 1 ? " version" : " versions"), k));
  });
  sel.value = found[0];
  $("#altLab").hidden = !ALT.both;
  S.src = { available: true, qualities: [], captions: [] };
  showControls("ready");
  $("#playBtn").disabled = false;
  useAlt(found[0], my);
  return true;
}
// Fills the version lists from the chosen source.
function useAlt(kind, my) {
  if (!S.it) return;
  resetPlayer();
  S.kind = kind;
  const items = ALT.by[kind] || [];
  const val = x => kind === "bili" ? x.aid : x.id;
  ["#quality", "#dlQuality"].forEach(id => {
    const q = $(id);
    q.replaceChildren();
    items.forEach((x, i) => {
      const label = kind === "bili"
        ? x.title + " · " + x.duration + " · " + x.author
        : x.title + (x.year ? " (" + x.year + ")" : "");
      const o = el("option", "", (i === 0 ? "★ Best match · " : "") + label);
      o.value = val(x);
      q.appendChild(o);
    });
    if (items.length) q.value = val(items[0]);
    q.style.maxWidth = "100%";
  });
  $("#dlLab").textContent = altName(kind) + " version";
  $("#biliResLab").hidden = true;
  const sub = $("#subSel");
  sub.replaceChildren();
  sub.appendChild(new Option("None", ""));
  if (kind === "goo") {
    sub.appendChild(new Option("English (auto-find)", "en"));
    sub.value = "en";
  }
  setLink($("#subDl"), null);
  ALT.note = ALT.direct ? "From Goojara. You can play or download it." : "Not available on MovieBox for this account. " + (ALT.both
    ? "Found on Bilibili and Goojara: choose a source above, then a version."
    : "Found on " + altName(kind) + ": you can play or download it.");
  setNote(ALT.note, "ok");
  updateSaveUI();
  if (kind === "bili") loadBiliSubs(my); else loadGooInfo(my);
}
// Goojara has no subtitles of its own: this checks the file is reachable, shows its size,
// and asks the server to find English subtitles (SubtitleCat, then OpenSubtitles).
async function loadGooInfo(my) {
  const alive = () => my === S.token && S.kind === "goo";
  let bad = false, sizeNote = "";
  // Start the subtitle search right away, in parallel with the size check.
  let subReq = null;
  if ($("#subSel").value) {
    subReq = fetch(subURL()).then(r => { if (!r.ok) throw new Error("none"); });
    subReq.catch(() => {});
  }
  try {
    const i = await getJSON(API + "/goo/info?" + qs({ id: $("#quality").value }));
    if (!alive()) return;
    sizeNote = i.sizeMB ? " Size " + sizeText(i.sizeMB) + "." : "";
    setNote(ALT.note + sizeNote + (subReq ? " Looking for subtitles…" : ""), "ok");
  } catch (e) {
    if (!alive()) return;
    bad = true;
    setNote("This Goojara version is not reachable right now: " + e.message, "err");
  }
  updateLinks();
  if (subReq) {
    try {
      await subReq;
      if (!alive()) return;
      if (!bad) setNote(ALT.note + sizeNote + " English subtitles found.", "ok");
    } catch (e) {
      if (!alive()) return;
      $("#subSel").value = "";
      updateLinks();
      if (!bad) setNote(ALT.note + sizeNote + " No subtitles found online for this one.", "ok");
    }
  }
  prefetchGooNext(my);
}
// A little after this episode is ready, resolve the next one's link and subtitles quietly,
// so pressing Next starts at once.
function prefetchGooNext(my) {
  if (!S.it || !S.it.series || !S.ep) return;
  const i = S.eps.indexOf(S.ep), n = S.eps[i + 1];
  const code = (S.gooCodes || {})[S.se + ":" + n];
  if (i < 0 || !code) return;
  setTimeout(() => {
    if (my !== S.token || S.kind !== "goo") return;
    fetch(API + "/goo/info?" + qs({ id: code })).catch(() => {});
    fetch(API + "/goo/sub?" + qs({ id: code, title: S.it.title, year: S.it.year || "", se: S.se, ep: n, lan: "en" })).catch(() => {});
  }, 12000);
}
$("#altSel").addEventListener("change", () => { if (S.it) useAlt($("#altSel").value, S.token); });
async function loadSources() {
  const my = ++S.token;
  clearSources();
  showControls("loading");
  setNote("Looking for sources…");
  const fallback = async msg => {
    if (await tryBili(my, msg)) return;
    if (my !== S.token) return;
    showControls("none");
    setNote(msg, "err");
    updateSaveUI();
  };
  try {
    const d = await getJSON(API + "/sources?" + qs(baseParams()));
    if (my !== S.token) return;
    S.src = d;
    if (!d.available) {
      await fallback(S.it.series ? "This episode is not available on this account." : "Nothing available for this title on this account.");
      return;
    }
    const ok = d.qualities.filter(x => !x.locked).sort((a, b) => a.res - b.res); // smallest first, VIP-locked ones skipped
    if (!ok.length) {
      await fallback("This title is VIP only on this account.");
      return;
    }
    // `ok` is sorted smallest first.
    // nearest(): the exact quality, else the closest one below it, else the smallest.
    // Playing: 1080p, or the highest below it (so 240/480/720 plays 720p).
    // Downloading: the quality you used last time; the first time, 480p.
    // Every available quality (2160p included) stays in both dropdowns.
    const lastDl = (() => { try { return Number(localStorage.getItem("mbDlRes")) || 0; } catch (e) { return 0; } })();
    const nearest = want => ok.find(x => x.res === want) || ok.filter(x => x.res < want).pop() || ok[0];
    const playRes = nearest(1080).res;
    const dlRes = nearest(lastDl || 480).res;
    ["#quality", "#dlQuality"].forEach(id => {
      const q = $(id);
      ok.forEach(x => {
        const o = el("option", "", x.res + "p" + (x.format ? " · " + x.format.toUpperCase() : "") + (x.sizeMB ? " · " + sizeText(x.sizeMB) : ""));
        o.value = x.res;
        q.appendChild(o);
      });
      q.value = id === "#quality" ? playRes : dlRes;
    });
    const sub = $("#subSel");
    sub.appendChild(new Option("None", ""));
    d.captions.forEach(c => sub.appendChild(new Option(c.name, c.lan)));
    const en = d.captions.find(c => c.lan === "en") || d.captions.find(c => /^en/i.test(c.lan || c.name || ""));
    sub.value = en ? en.lan : "";
    showControls("ready");
    setNote(D.keys.has(curKey()) ? "This one is already downloaded." : "", D.keys.has(curKey()) ? "ok" : "");
    $("#playBtn").disabled = false;
    updateLinks();
    updateSaveUI();
    if (S.autoplay) { S.autoplay = false; play(); }
  } catch (err) {
    if (my !== S.token) return;
    await fallback("Could not load sources: " + err.message);
  }
}
function streamURL(extra, sel) {
  if (S.kind === "bili") return API + "/bili/stream?" + qs({ aid: $(sel || "#quality").value, h: $("#biliRes").value, title: S.it.title, ...extra });
  if (S.kind === "goo") return API + "/goo/stream?" + qs({ id: $(sel || "#quality").value, title: S.it.title, year: S.it.year || "", se: S.se || 0, ep: S.ep || 0, ...extra });
  const p = { ...baseParams(), res: $(sel || "#quality").value, title: S.it.title, series: S.it.series ? 1 : 0, ...extra };
  return API + "/stream?" + qs(p);
}
function subURL(extra) {
  if (S.kind === "bili") return API + "/bili/sub?" + qs({ aid: $("#quality").value, lan: $("#subSel").value, title: S.it.title, ...extra });
  if (S.kind === "goo") return API + "/goo/sub?" + qs({ id: $("#quality").value, title: S.it.title, year: S.it.year || "", se: S.se || 0, ep: S.ep || 0, lan: $("#subSel").value, ...extra });
  return API + "/sub?" + qs({ ...baseParams(), lan: $("#subSel").value, title: S.it.title, ...extra });
}
// Picking another Bilibili/Goojara version keeps both dropdowns in step and reloads its info.
["#quality", "#dlQuality"].forEach(id => $(id).addEventListener("change", () => {
  if (S.kind !== "bili" && S.kind !== "goo") return;
  const v = $(id).value;
  $("#quality").value = v;
  $("#dlQuality").value = v;
  if (S.kind === "bili") loadBiliSubs(S.token); else loadGooInfo(S.token);
}));
function updateLinks() {
  if (!S.src || !S.src.available) return;
  const dq = $("#dlQuality").value;
  $("#dlBtn").textContent = (S.kind === "bili" || S.kind === "goo") ? "File" : "File" + (dq ? " " + dq + "p" : "");
  setLink($("#dlBtn"), streamURL({ dl: 1 }, "#dlQuality"));
  setLink($("#subDl"), $("#subSel").value ? subURL({ raw: 1 }) : null);
}
$("#dlQuality").addEventListener("change", updateLinks);
// Remember the last MovieBox download quality you picked (Bilibili/Goojara use this box for other things).
$("#dlQuality").addEventListener("change", () => {
  if (S.kind === "bili" || S.kind === "goo") return;
  const v = Number($("#dlQuality").value);
  if (v > 0) { try { localStorage.setItem("mbDlRes", String(v)); } catch (e) { /* optional */ } }
});
$("#biliRes").addEventListener("change", () => {
  updateLinks();
  if ($("#player").classList.contains("on") && video.getAttribute("src")) { const t = video.currentTime; play(t); }
});

/* ---------- save button ---------- */
function updateSaveUI() {
  if (S.mode !== "online" || !S.it) return;
  const b = $("#saveBtn"), lbl = $("#saveLbl"), fill = $("#saveFill");
  b.classList.remove("done", "err");
  fill.style.width = "0";
  const needEp = S.it.series && !(S.se && S.ep);
  if (needEp) { b.disabled = true; lbl.textContent = "Download"; return; }
  const key = curKey(), job = D.jobs.get(key);
  if (D.keys.has(key)) {
    b.disabled = true; b.classList.add("done"); lbl.textContent = "\u2713 Downloaded";
  } else if (job && job.state === "error") {
    b.disabled = false; b.classList.add("err"); lbl.textContent = "Retry download";
    setNote(job.error || "The download failed.", "err");
  } else if (job) {
    b.disabled = true;
    const p = pctOf(job);
    fill.style.width = (job.state === "subtitles" ? 100 : p) + "%";
    lbl.textContent = job.state === "queued" ? "Queued…" : job.state === "subtitles" ? "Adding subtitles…" : job.state === "paused" ? "Paused " + p + "%" : job.state === "waiting" ? "Waiting for connection…" : "Downloading… " + p + "%";
  } else {
    b.disabled = !(S.src && S.src.available);
    const mb = epSizeMB();
    lbl.textContent = mb ? "Download \u00b7 " + sizeText(mb) : "Download";
  }
}
$("#saveBtn").addEventListener("click", async () => {
  if (!S.it) return;
  if (S.it.series && !(S.se && S.ep)) return;
  const key = curKey(), job = D.jobs.get(key);
  if (job && job.state === "error") {
    try { await getJSON(API + "/downloads/" + encodeURIComponent(key), { method: "DELETE" }); } catch (e) { /* ignore */ }
  }
  setNote("");
  if (await startSave(reqFor(S.it, S.se, S.ep, $("#dlQuality").value))) toast("Saving " + labelOf({ title: S.it.title, series: S.it.series, se: S.se, ep: S.ep }) + "…");
});
$("#saveSeason").addEventListener("click", async () => {
  if (!S.it || !S.se) return;
  const res = $("#dlQuality").value;
  const todo = S.eps.filter(n => {
    const a = S.avail[n];
    return (!a || !a.checked || a.available) && !D.keys.has(keyOf(S.it.id, S.se, n)) && !D.jobs.has(keyOf(S.it.id, S.se, n));
  });
  if (!todo.length) { toast("Everything available in this season is already saved or queued."); return; }
  toast("Queuing " + todo.length + (todo.length === 1 ? " episode" : " episodes") + "…");
  for (const n of todo) { if (!(await startSave(reqFor(S.it, S.se, n, res)))) break; }
});

/* ---------- playing ---------- */
function attachTrack(src, label, lang) {
  video.querySelectorAll("track").forEach(t => t.remove());
  if (!src) return;
  const t = document.createElement("track");
  t.kind = "subtitles"; t.label = label || "Subtitles"; t.srclang = lang || "en"; t.src = src; t.default = true;
  video.appendChild(t);
  t.addEventListener("load", () => { if (t.track) t.track.mode = "showing"; });
  if (t.track) t.track.mode = "showing";
}
function applySubtitle() {
  const lan = $("#subSel").value;
  attachTrack(lan ? subURL() : "", lan ? $("#subSel").selectedOptions[0].textContent : "", lan);
}
function startVideo(src, resumeAt) {
  const pl = $("#player");
  pl.classList.add("on");
  $("#vmsg").classList.remove("on");
  video.src = src;
  video.addEventListener("loadedmetadata", function f() {
    video.removeEventListener("loadedmetadata", f);
    if (resumeAt) video.currentTime = resumeAt;
  });
  video.play().catch(() => {});
  pl.scrollIntoView({ behavior: "smooth", block: "nearest" });
}
function play(resumeAt) {
  if (S.mode === "local") return playLocal(S.cur);
  if (!S.src || !S.src.available) return;
  const saved = D.done.find(x => x.key === curKey());
  if (saved) { openInLibrary(saved.videoId); return; } // a saved copy always plays in the library player
 
  startVideo(streamURL(), resumeAt);
  applySubtitle();
}
const convTried = new Set();
video.addEventListener("error", async () => {
  const src = video.getAttribute("src") || "";
  if (!src) return;
  const m = $("#vmsg");
  const mm = /^\/api\/video\/([0-9a-f]+)\/stream/.exec(src);
  if (mm && !convTried.has(mm[1])) {
    // A saved copy the browser cannot decode: ask the server for an H.264/AAC copy, then reload it.
    const vid = mm[1], at = video.currentTime || 0;
    convTried.add(vid);
    m.textContent = "Converting this file for your browser. First time only, it can take several minutes…";
    m.classList.add("on");
    try {
      await getJSON("/api/video/" + vid + "/convert", { method: "POST" });
    } catch (e) {
      m.textContent = "Conversion failed: " + e.message + ". Open it in the TV Player or VLC instead.";
      return;
    }
    if (video.getAttribute("src") !== src) return; // you moved on to something else
    m.classList.remove("on");
    video.addEventListener("loadedmetadata", function f() {
      video.removeEventListener("loadedmetadata", f);
      if (at > 5) video.currentTime = at;
    });
    video.src = "/api/video/" + vid + "/stream?c=" + Date.now();
    video.play().catch(() => {});
    return;
  }
   m.textContent = "This file can't be played in the browser (unsupported codec or link problem). Open it in the TV Player or VLC instead.";
  m.classList.add("on");
  try {
    const r = await fetch(src, { headers: { Range: "bytes=0-0" }, cache: "no-store" });
    if (!r.ok) {
      let t = (await r.text()).trim();
      try { t = JSON.parse(t).error || t; } catch (e) { /* plain text */ }
      m.textContent = "Playback failed: " + t.slice(0, 200);
    }
  } catch (e) { /* keep the generic message */ }
});
video.addEventListener("ended", () => {
  if (S.mode === "local") { stepLocal(1, true); return; }
  if (S.it && S.it.series) { S.autoplay = true; step(1); }
});
$("#playBtn").addEventListener("click", () => play());

/* ---------- fullscreen + rotate: only when the person taps the button (phone) ---------- */
(function () {
  if (!matchMedia("(pointer: coarse)").matches) return;
  video.setAttribute("controlsList", "nofullscreen noremoteplayback"); // hides the built-in fullscreen button
  video.disablePictureInPicture = true;
  const box = $("#player");
  const b = el("button", "fsbtn");
  b.type = "button";
  b.setAttribute("aria-label", "Fullscreen and rotate");
  b.innerHTML = '<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/></svg>';
  box.appendChild(b);
  b.addEventListener("click", async e => {
    e.stopPropagation();
    try {
      if (document.fullscreenElement) { await document.exitFullscreen(); return; }
      await box.requestFullscreen();
      if (screen.orientation && screen.orientation.lock) await screen.orientation.lock("landscape").catch(() => {});
    } catch (err) { toast("Fullscreen is not available here.", "bad"); }
  });
  document.addEventListener("fullscreenchange", () => {
    const on = !!document.fullscreenElement;
    b.classList.toggle("on", on);
    if (!on && screen.orientation && screen.orientation.unlock) { try { screen.orientation.unlock(); } catch (e) { /* optional */ } }
  });
})();
$("#quality").addEventListener("change", () => {
  updateLinks();
  if ($("#player").classList.contains("on") && video.getAttribute("src")) { const t = video.currentTime; play(t); }
});
$("#subSel").addEventListener("change", () => { updateLinks(); if (video.getAttribute("src")) applySubtitle(); });

/* ---------- seasons / episodes ---------- */
function fillSeasons(list) {
  const bar = $("#seasons");
  bar.replaceChildren();
  if (!list.length) { setNote("The server did not return a season list for this series.", "err"); return; }
  list.forEach(s => {
    const c = chip("Season " + s.se, false, () => onSeason(s.se));
    c.dataset.se = s.se;
    c.title = s.eps.length + (s.eps.length === 1 ? " episode" : " episodes");
    bar.appendChild(c);
  });
  setNote("Pick a season to see its episodes.");
}
function renderEps() {
  const box = $("#eps");
  if (!S.it || !S.it.series) return;
  box.replaceChildren();
  S.eps.forEach(n => {
    const a = S.avail[n], key = keyOf(S.it.id, S.se, n), job = D.jobs.get(key);
    const unavailable = a && a.checked && !a.available;
    let cls = "ep";
    if (unavailable) cls += " off";
    if (!a) cls += " chk";
    if (epPicked(n)) cls += " sel";
    else if (S.ep === n) cls += " on";
    if (D.keys.has(key)) cls += " saved";
    else if (job && job.state !== "error") cls += " busy";
    const b = el("button", cls, String(n));
    b.type = "button";
    b.title = "Episode " + n + (unavailable ? " (not available)" : D.keys.has(key) ? " (in your library)" : "");
    b.addEventListener("click", () => selectEpisode(n));
    if (!unavailable && !D.keys.has(key)) {
      const cb = el("span", "epk");
      cb.setAttribute("role", "checkbox");
      cb.title = "Select this episode";
      cb.addEventListener("click", e => { e.stopPropagation(); toggleEp(n); });
      b.appendChild(cb);
    }
    box.appendChild(b);
  });
  const checked = S.eps.length && S.eps.every(n => S.avail[n]);
  $("#saveSeason").hidden = !checked;
  paintSeriesTools();
}
async function onSeason(se) {
  if (S.it && S.it.goo) { gooSeason(se); return; }
  resetPlayer(); S.token++; S.etoken++; S.autoplay = false;
  S.se = se; S.ep = 0; S.src = null; S.avail = {};
  clearSources();
  $("#epNav").hidden = true;
  $("#seasons").querySelectorAll(".chip").forEach(c => c.classList.toggle("on", Number(c.dataset.se) === se));
  const sd = S.detail && S.detail.seasons.find(s => s.se === se);
  if (!sd) { $("#epBox").hidden = true; return; }
  S.eps = sd.eps;
  $("#epBox").hidden = false;
  renderEps();
  setNote("Checking which episodes are available…");
  const my = S.etoken;
  try {
    const r = await getJSON(API + "/episodes?" + qs({ id: S.it.id, path: S.it.path, se, eps: S.eps.join(",") }));
    if (my !== S.etoken) return;
    r.forEach(x => { S.avail[x.ep] = x; });
    renderEps();
    const ok = r.filter(x => x.available).length;
    setNote(ok ? ok + " of " + r.length + " episodes available. Pick one to play or save." : "None of the episodes in this season are available on this account.", ok ? "" : "err");
  } catch (err) {
    if (my !== S.etoken) return;
    setNote("Could not check episodes: " + err.message, "err");
  }
}
function selectEpisode(n) {
  if (EP.pick) { toggleEp(n); return; } // "Select episodes" mode: tapping a tile selects it
  if (S.it && S.it.goo) { selectGooEp(n); return; }
  if ($("#player").classList.contains("on")) S.autoplay = true;
  S.ep = n;
  $("#epNav").hidden = false;
  resetPlayer();
  renderEps();
  loadSources();
}
function step(d) {
  if (!S.it || !S.it.series || !S.ep) { S.autoplay = false; return false; }
  const ok = S.eps.filter(n => { const a = S.avail[n]; return !a || !a.checked || a.available; });
  const i = ok.indexOf(S.ep), n = ok[i + d];
  if (i < 0 || n === undefined) {
    S.autoplay = false;
    setNote(d > 0 ? "That was the last available episode in this season." : "This is the first available episode in this season.");
    return false;
  }
  selectEpisode(n);
  return true;
}
$("#prevEp").addEventListener("click", () => d_step(-1));
$("#nextEp").addEventListener("click", () => d_step(1));
function d_step(d) { if (S.mode === "local") stepLocal(d, false); else step(d); }

/* ---------- a saved copy (plays from the TV Player's own library) ---------- */
function openLocal(g, startKey) {
  if (!g) return;
  Object.assign(S, { it: null, group: g, cur: null });
  openModalShell("local");
  paintHead(g, [g.year, g.series ? "Series" : "Movie", g.items.length + (g.items.length === 1 ? " saved" : " saved"),
    g.items[0].sub ? "subtitles ✓" : ""].filter(Boolean).join(" · "));
  $("#mDesc").textContent = "";
  $("#mDescSk").hidden = true;
  const box = $("#localEps");
  box.replaceChildren();
  g.items.forEach(x => {
    const b = el("button", "ep" + (g.series ? "" : " wide"), g.series ? "S" + pad(x.se) + "E" + pad(x.ep) : "Your copy · " + (x.quality ? x.quality + "p" : fmtSize(x.size)));
    b.type = "button"; b.dataset.key = x.key;
    b.addEventListener("click", () => playLocal(x));
    b.appendChild(makeDel([x.key], g.series ? "this episode" : "this copy"));
    box.appendChild(b);
  });
  $("#epNav").hidden = !g.series || g.items.length < 2;
  S.cur = g.items.find(x => x.key === startKey) || g.items[0];
  markLocal();
  $("#playBtn").disabled = false;
  setNote("");
  if (!g.series || startKey) playLocal(S.cur);
}
function markLocal() {
  document.querySelectorAll("#localEps .ep").forEach(b => b.classList.toggle("on", S.cur && b.dataset.key === S.cur.key));
}
function openInLibrary(videoId) {
  resetPlayer();
  location.href = "/?play=" + encodeURIComponent(videoId);
}
function playLocal(x) {
  if (!x) return;
  S.cur = x;
  markLocal();
  openInLibrary(x.videoId);
}
function stepLocal(d, auto) {
  if (!S.group || !S.cur) return;
  const i = S.group.items.findIndex(x => x.key === S.cur.key), n = S.group.items[i + d];
  if (!n) { if (auto) setNote("That was the last saved episode."); return; }
  playLocal(n);
}

/* ---------- token dialog ---------- */
$("#tokBtn").addEventListener("click", async () => {
  try {
    const s = await getJSON(API + "/status");
    $("#tokInfo").textContent = s.hasToken
      ? "A guest token is active (expires " + new Date(s.expires * 1000).toLocaleString() + "). You can paste a different one below."
      : "No valid token yet. The server tries to fetch one automatically; if that keeps failing, paste the mb_token cookie from the website.";
  } catch (e) { /* keep the default text */ }
  $("#tokDlg").showModal();
});
$("#tokCancel").addEventListener("click", () => $("#tokDlg").close());
$("#tokSave").addEventListener("click", async () => {
  try {
    await getJSON(API + "/token", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token: $("#tokText").value }) });
    $("#tokDlg").close();
    $("#tokText").value = "";
    toast("Token saved.", "ok");
  } catch (err) { $("#tokInfo").textContent = "Error: " + err.message; }
});

/* ---------- select several titles and save them all ---------- */
const CARDS = new Map();
const PICK = { on: false, map: new Map(), busy: false, res: "0" };
const EP = { pick: false, id: "", set: new Set() }; // set holds "season:episode" keys

const AV = new Map(); // movie id -> { state: "loading" | "ok" | "none" | "err", res: [available qualities] }
function vipMark(id) {
  document.querySelectorAll('.card[data-id="' + CSS.escape(id) + '"] .poster').forEach(p => {
    if (!p.querySelector(".vipmark")) p.appendChild(el("span", "vipmark", "VIP only"));
  });
}
function markCards() {
  document.querySelectorAll(".card[data-id]").forEach(c => c.classList.toggle("picked", PICK.map.has(c.dataset.id)));
  AV.forEach((a, id) => { if (a.state === "none") vipMark(id); });
}
// Looks up which qualities a movie really has. VIP-only movies are removed from the selection.
async function checkMovie(it) {
  if (AV.has(it.id)) return;
  AV.set(it.id, { state: "loading", res: [] });
  try {
    const d = await getJSON(API + "/sources?" + qs({ id: it.id, path: it.path, se: 0, ep: 0 }));
    const res = (d.qualities || []).filter(x => !x.locked).map(x => x.res);
    if (!d.available || !res.length) {
      AV.set(it.id, { state: "none", res: [] });
      PICK.map.delete(it.id);
      markCards();
      toast(it.title + " is VIP only on this account, so it can't be saved.", "bad");
    } else {
      AV.set(it.id, { state: "ok", res, q: (d.qualities || []).filter(x => !x.locked) });
    }
  } catch (e) {
    AV.set(it.id, { state: "err", res: [] }); // unknown: still allowed, the server picks the best it can
  }
  paintPickBar();
}
function togglePick(it) {
  const a = AV.get(it.id);
  if (a && a.state === "none") { toast(it.title + " is VIP only on this account.", "bad"); return; }
  if (PICK.map.has(it.id)) PICK.map.delete(it.id); else PICK.map.set(it.id, it);
  markCards();
  paintPickBar();
}
function setPickMode(on) {
  PICK.on = on;
  if (!on) { PICK.map.clear(); markCards(); }
  document.body.classList.toggle("picking", on);
  const t = $("#pickToggle");
  if (t) t.textContent = on ? "Done" : "Select";
  paintPickBar();
}
function selectAllShown() {
  const scope = $("#person").classList.contains("open") && !$("#person").classList.contains("under")
    ? "#pGrid .card[data-id]"
    : "#rows .card[data-id], #browse .card[data-id], #results .card[data-id]";
  document.querySelectorAll(scope).forEach(c => {
    const it = CARDS.get(c.dataset.id);
    if (it && !it.series) PICK.map.set(it.id, it); // movies only
  });
  markCards();
  paintPickBar();
}
function paintPickBar() {
  let bar = $("#pickBar");
  if (!bar) { bar = el("div", "pickbar"); bar.id = "pickBar"; document.body.appendChild(bar); }
  const show = PICK.on || PICK.map.size > 0;
  bar.hidden = !show;
  bar.replaceChildren();
  if (!show) return;
  const all = [...PICK.map.values()];
  all.forEach(it => checkMovie(it)); // starts a lookup for any movie not checked yet
  const n = all.length;
  const loading = all.filter(x => { const a = AV.get(x.id); return !a || a.state === "loading"; }).length;
  const wantRes = Number(PICK.res) || 0;
  let totalMB = 0;
  all.forEach(x => { const a = AV.get(x.id); if (a && a.state === "ok") totalMB += sizeAt(a.q, wantRes); });
  const info = el("span", "", !n
    ? "Tick the box on each movie. For TV shows, open the show and pick episodes."
    : n + (n === 1 ? " movie" : " movies") + " selected" + (loading ? " · checking " + loading + "…" : "") +
      (totalMB ? " · \u2248 " + sizeText(totalMB) : ""));
  const sa = el("button", "ghost", "Select all shown");
  sa.type = "button";
  sa.addEventListener("click", selectAllShown);

  // Only the qualities that really exist, with how many of the selected movies have each one.
  const count = {};
  all.forEach(x => {
    const a = AV.get(x.id);
    if (a && a.state === "ok") a.res.forEach(r => { count[r] = (count[r] || 0) + 1; });
  });
  const q = el("select");
  q.appendChild(new Option("Best available", "0"));
  Object.keys(count).map(Number).sort((a, b) => a - b)
    .forEach(r => q.appendChild(new Option(r + "p · " + count[r] + " of " + n, String(r))));
  if (![...q.options].some(o => o.value === PICK.res)) PICK.res = "0";
  q.value = PICK.res;
  q.addEventListener("change", () => { PICK.res = q.value; paintPickBar(); });

  const go = el("button", "", PICK.busy ? "Queuing…" : loading ? "Checking…" : "Save selected");
  go.type = "button"; go.disabled = PICK.busy || !n || loading > 0;
  go.addEventListener("click", saveSelected);
  const clr = el("button", "ghost", "Clear");
  clr.type = "button"; clr.disabled = PICK.busy || !n;
  clr.addEventListener("click", () => { PICK.map.clear(); markCards(); paintPickBar(); });
  bar.append(info, sa, q, go, clr);
}

// Queues every available episode of every season. Returns how many were queued.
async function saveWholeSeries(it, res) {
  const d = await getJSON(API + "/detail?" + qs({ path: it.path }));
  let n = 0;
  for (const s of d.seasons || []) {
    const r = await getJSON(API + "/episodes?" + qs({ id: it.id, path: it.path, se: s.se, eps: s.eps.join(",") }));
    for (const x of r) {
      if (x.checked && !x.available) continue;
      const k = keyOf(it.id, s.se, x.ep);
      if (D.keys.has(k) || D.jobs.has(k)) continue;
      if (!(await startSave(reqFor(it, s.se, x.ep, res)))) return n;
      n++;
    }
  }
  return n;
}

async function saveSelected() {
  if (PICK.busy || !PICK.map.size) return;
  PICK.busy = true;
  paintPickBar();
  const res = Number(PICK.res) || 0;
  let queued = 0;
  try {
    for (const it of [...PICK.map.values()]) {
      if (it.series) continue; // TV shows are only downloaded from inside the show
      const k = keyOf(it.id, 0, 0);
      if (D.keys.has(k) || D.jobs.has(k)) continue;
      if (!(await startSave(reqFor(it, 0, 0, res)))) break;
      queued++;
    }
  } catch (e) {
    toast(e.message, "bad");
  }
  PICK.busy = false;
  if (queued) {
    toast("Queued " + queued + (queued === 1 ? " download" : " downloads") + ". Five run at a time, the rest wait.", "ok");
    PICK.map.clear();
    markCards();
    openTray();
  } else {
    toast("Nothing new to queue.");
  }
  paintPickBar();
}

/* ---------- series sheet: choose exactly which episodes ---------- */
const epKeyS = n => S.se + ":" + n;
function epPicked(n) {
  return !!S.it && EP.id === S.it.id && EP.set.has(epKeyS(n));
}
function epCount() {
  return S.it && EP.id === S.it.id ? EP.set.size : 0;
}
function epReset() {
  if (S.it && EP.id !== S.it.id) { EP.id = S.it.id; EP.set = new Set(); EP.pick = false; }
}
function toggleEp(n) {
  const a = S.avail[n];
  if (a && a.checked && !a.available) return;
  epReset();
  const k = epKeyS(n);
  if (EP.set.has(k)) EP.set.delete(k); else EP.set.add(k);
  renderEps();
}
function selectAllEps() {
  epReset();
  S.eps.forEach(n => {
    const a = S.avail[n];
    if (a && a.checked && !a.available) return;
    if (D.keys.has(keyOf(S.it.id, S.se, n))) return;
    EP.set.add(epKeyS(n));
  });
  renderEps();
}
function clearEps() {
  EP.set = new Set();
  renderEps();
}
// Size of one file at the quality chosen in the list (MovieBox only; Goojara reports no sizes).
function epSizeMB() {
  const q = (S.src && S.src.qualities ? S.src.qualities : []).filter(x => !x.locked);
  if (!q.length) return 0;
  const want = Number($("#dlQuality").value);
  const m = q.find(x => x.res === want) || q.slice().sort((a, b) => b.res - a.res)[0];
  return m && m.sizeMB ? m.sizeMB : 0;
}
// Same rule the server uses: exact quality, else the best lower one, else the lowest. want 0 = best.
function sizeAt(q, want) {
  if (!q || !q.length) return 0;
  const s = q.slice().sort((a, b) => a.res - b.res);
  const m = want <= 0 ? s[s.length - 1] : (s.find(x => x.res === want) || s.filter(x => x.res < want).pop() || s[0]);
  return m && m.sizeMB ? m.sizeMB : 0;
}
// Real size of every selected episode: looked up 3 at a time, then remembered.
const SZ = new Map(); // "id:se:ep" -> { state: "loading" | "ok" | "err", q: [{ res, sizeMB }] }
const szQueue = [];
let szActive = 0;
function szPump() {
  while (szActive < 3 && szQueue.length) {
    const j = szQueue.shift();
    szActive++;
    getJSON(API + "/sources?" + qs({ id: j.id, path: j.path, se: j.se, ep: j.ep }))
      .then(d => SZ.set(j.key, { state: "ok", q: (d.qualities || []).filter(x => !x.locked) }))
      .catch(() => SZ.set(j.key, { state: "err", q: [] }))
      .finally(() => { szActive--; szPump(); paintSeriesTools(); });
  }
}
function selectedSize() {
  const want = Number($("#dlQuality").value) || 0;
  let mb = 0, pending = 0, known = 0, miss = 0;
  [...EP.set].forEach(k => {
    const [se, ep] = k.split(":").map(Number);
    const key = S.it.id + ":" + se + ":" + ep;
    const e = SZ.get(key);
    if (!e) {
      SZ.set(key, { state: "loading", q: [] });
      szQueue.push({ key, id: S.it.id, path: S.it.path, se, ep });
      pending++;
      return;
    }
    if (e.state === "loading") { pending++; return; }
    const v = sizeAt(e.q, want);
    if (v) { mb += v; known++; } else miss++;
  });
  if (known && miss) mb += (mb / known) * miss; // an episode with no size: use the average of the others
  szPump();
  return { mb, pending };
}
// [1,2,3,5] -> "E1–E3, E5"
function epRanges(list) {
  const out = [];
  for (let i = 0; i < list.length; i++) {
    let j = i;
    while (j + 1 < list.length && list[j + 1] === list[j] + 1) j++;
    out.push(j > i ? "E" + list[i] + "\u2013E" + list[j] : "E" + list[i]);
    i = j;
  }
  return out.join(", ");
}
function paintSeriesTools() {
  const n = epCount();
  const pick = $("#pickEps"), go = $("#savePicked"), clr = $("#clrEps");
  if (!pick || !go || !clr) return;
  pick.classList.toggle("on", EP.pick);
  pick.textContent = EP.pick ? "Done selecting" : "Select episodes";
  clr.hidden = !n;
  go.hidden = !n;

  let box = $("#pickSum");
  if (!box) { box = el("div", "picksum"); box.id = "pickSum"; $("#serTools").after(box); }
  box.replaceChildren();
  box.hidden = !n;
  if (!n) { go.textContent = "Download 0 selected"; return; }

  const by = {};
  [...EP.set].forEach(k => { const [se, ep] = k.split(":").map(Number); (by[se] = by[se] || []).push(ep); });
  const sz = selectedSize();
  const total = sz.mb
    ? (sz.pending ? "checking " + sz.pending + " more… " : "") + "\u2248 " + sizeText(sz.mb)
    : (sz.pending ? "checking sizes…" : "");
  go.textContent = "Download " + n + " selected" + (total ? " \u00b7 " + total : "");

  const top = el("div", "ps-top");
  top.append(el("b", "", n + (n === 1 ? " episode" : " episodes") + " selected"), el("span", "", total));
  const rows = el("div", "ps-rows");
  Object.keys(by).map(Number).sort((a, b) => a - b).forEach(se => {
    const eps = by[se].sort((a, b) => a - b);
    const r = el("div");
    r.append(el("b", "", "Season " + se), el("span", "", epRanges(eps) + " (" + eps.length + ")"));
    rows.append(r);
  });
  box.append(top, rows);
  if (sz.mb) {
    const q = Number($("#dlQuality").value);
    box.append(el("div", "ps-note", "Real sizes" + (q ? " at " + q + "p" : "") + " for each selected episode" +
      (sz.pending ? ", still checking " + sz.pending : "") + ". Episodes already downloaded are skipped."));
  }
}
(function buildTools() {
  const pickBtn = el("button", "ghost pill", "Select");
  pickBtn.type = "button"; pickBtn.id = "pickToggle";
  pickBtn.addEventListener("click", () => setPickMode(!PICK.on));
  $("#dlToggle").before(pickBtn);

  const mk = (id, text, cls) => {
    const b = el("button", cls || "chip", text);
    b.type = "button"; b.id = id;
    return b;
  };
  const box = el("div", "sertools"); box.id = "serTools";
  const pick = mk("pickEps", "Select episodes");
  const all = mk("selAllEps", "Select all");
  const clr = mk("clrEps", "Clear"); clr.hidden = true;
  const go = mk("savePicked", "Download 0 selected", "dlsel"); go.hidden = true;
  const whole = mk("saveSeries", "Save whole series");
  box.append(pick, all, clr, go, whole);
  $("#eps").before(box);

  pick.addEventListener("click", () => { EP.pick = !EP.pick; renderEps(); });
  all.addEventListener("click", selectAllEps);
  clr.addEventListener("click", clearEps);
  whole.addEventListener("click", async () => {
    if (!S.it) return;
    whole.disabled = true;
    setNote("Checking every season…");
    try {
      const n = await saveWholeSeries(S.it, $("#dlQuality").value);
      toast(n ? "Queued " + n + " episodes" : "Nothing new to queue.", n ? "ok" : "");
      setNote("");
    } catch (e) { toast(e.message, "bad"); setNote(""); }
    whole.disabled = false;
  });
  go.addEventListener("click", async () => {
    if (!S.it || EP.id !== S.it.id) return;
    const res = $("#dlQuality").value;
    const list = [...EP.set].map(k => k.split(":").map(Number)).sort((a, b) => (a[0] - b[0]) || (a[1] - b[1]));
    go.disabled = true;
    let n = 0;
    for (const [se, ep] of list) {
      const k = keyOf(S.it.id, se, ep);
      if (D.keys.has(k) || D.jobs.has(k)) continue;
      if (!(await startSave(reqFor(S.it, se, ep, res)))) break;
      n++;
    }
    go.disabled = false;
    toast(n ? "Queued " + n + (n === 1 ? " episode" : " episodes") : "Nothing new to queue.", n ? "ok" : "");
    EP.set = new Set(); EP.pick = false;
    renderEps();
  });
})();
/* ================= cast strip + cast/crew page ================= */
const kindLabel = k => k === "director" ? "Director" : k === "writer" ? "Writer" : "Actor";
const initials = n => n.split(/\s+/).filter(Boolean).slice(0, 2).map(w => w[0]).join("").toUpperCase();

function avatarEl(cls, st) {
  const a = el("div", cls);
  const ini = el("span", "ini", initials(st.name));
  a.appendChild(ini);
  if (st.avatar) {
    const im = el("img");
    im.alt = ""; im.loading = "lazy"; im.decoding = "async";
    im.onload = () => ini.remove();
    im.onerror = () => im.remove();
    im.src = st.avatar;
    a.appendChild(im);
  }
  return a;
}
function castCard(st) {
  const b = el("button", "cast");
  b.type = "button";
  b.title = st.name + (st.role ? " · " + st.role : "");
  b.append(avatarEl("cav", st), el("div", "cn", st.name), el("div", "cr", st.role || kindLabel(st.kind)));
  b.addEventListener("click", () => openPerson(st));
  return b;
}
function renderCast(list) {
  const box = $("#castBox"), row = $("#castRow"), tg = $("#castToggle");
  row.replaceChildren();
  row.classList.remove("open");
  if (!list.length) { box.hidden = true; return; }
  list.forEach(st => row.appendChild(castCard(st)));
  $("#castCount").textContent = "(" + list.length + ")";
  tg.textContent = "Show all";
  tg.hidden = list.length < 5;
  box.hidden = false;
}
$("#castToggle").addEventListener("click", () => {
  const open = $("#castRow").classList.toggle("open");
  $("#castToggle").textContent = open ? "Show less" : "Show all";
});

const P = { id: "", gen: 0, items: [], seen: new Set(), page: 1, hasMore: true, loading: false, type: "", chain: 0 };

// top = true: the person page is above the title sheet; false: the title sheet is above it.
function pLayer(top) {
  $("#person").classList.toggle("under", !top);
  document.body.classList.toggle("ptop", top);
}
function openPerson(st) {
  Object.assign(P, { id: st.id, gen: P.gen + 1, items: [], seen: new Set(), page: 1, hasMore: true, loading: false, type: "", chain: 0 });
  $("#pName").textContent = st.name;
  $("#pSub").textContent = [kindLabel(st.kind), st.kind === "actor" && st.role && S.it ? "as " + st.role + " in " + S.it.title : ""]
    .filter(Boolean).join(" · ");
  $("#pCount").textContent = "";
  $("#pPh").replaceWith(Object.assign(avatarEl("pph", st), { id: "pPh" }));
  const ps = $("#person");
  if (!ps.classList.contains("open")) navPush();
  ps.classList.add("open");
  ps.setAttribute("aria-hidden", "false");
  pLayer(true);
  ps.scrollTop = 0;
  document.body.style.overflow = "hidden";
  renderPFilters();
  renderPGrid();
  loadPMore();
}
function closePerson() {
  P.gen++; P.loading = false;
  const ps = $("#person");
  ps.classList.remove("open", "under");
  ps.setAttribute("aria-hidden", "true");
  document.body.classList.remove("ptop");
  if (!$("#modal").classList.contains("open")) document.body.style.overflow = "";
}
$("#pBack").addEventListener("click", closePerson);
$("#person").addEventListener("click", e => { if (e.target.id === "person") closePerson(); });

function renderPFilters() {
  const box = $("#pFilters");
  box.replaceChildren();
  const seg = el("div", "seg");
  [["", "All"], ["movie", "Movies"], ["series", "TV Shows"]].forEach(([v, l]) => {
    const b = el("button", P.type === v ? "on" : "", l);
    b.type = "button";
    b.addEventListener("click", () => { P.type = v; renderPFilters(); renderPGrid(); pMaybeMore(); });
    seg.appendChild(b);
  });
  box.appendChild(seg);
}
function renderPGrid() {
  const box = $("#pGrid");
  const list = P.items.filter(x => !P.type || (P.type === "series") === !!x.series);
  box.querySelectorAll(".skc").forEach(n => n.remove());
  const cards = [...box.querySelectorAll(".card[data-id]")];
  const same = cards.length <= list.length && cards.every((c, i) => c.dataset.id === list[i].id);
  if (!same) box.replaceChildren();
  list.slice(same ? cards.length : 0).forEach(it => box.appendChild(makeCard(it)));
  if (P.loading) box.appendChild(skCards(list.length ? 4 : 8));
  $("#pMore").textContent = P.loading ? "" : P.hasMore ? "Scroll for more…"
    : (list.length ? "That's everything." : (P.items.length ? "Nothing in this filter." : "No titles found."));
  $("#pCount").textContent = P.items.length ? P.items.length + (P.hasMore ? "+" : "") + " titles" : "";
  paintBadges();
}
async function loadPMore() {
  if (P.loading || !P.hasMore || !P.id) return;
  P.loading = true;
  const gen = P.gen;
  renderPGrid();
  try {
    const d = await getJSON(API + "/staff?" + qs({ id: P.id, page: P.page }));
    if (gen !== P.gen) return;
    d.items.forEach(x => { if (!P.seen.has(x.id)) { P.seen.add(x.id); P.items.push(x); } });
    P.page = d.next;
    P.hasMore = !!d.hasMore && P.page <= 60;
    P.loading = false;
    renderPGrid();
    if (++P.chain < 4) pMaybeMore();
  } catch (err) {
    if (gen !== P.gen) return;
    P.loading = false;
    renderPGrid();
    $("#pMore").textContent = "Couldn't load: " + err.message + " (scroll to retry)";
  }
}
function pMaybeMore() {
  if (!$("#person").classList.contains("open") || !P.hasMore || P.loading) return;
  if ($("#pMore").getBoundingClientRect().top < window.innerHeight + 600) loadPMore();
}
$("#person").addEventListener("scroll", () => { P.chain = 0; pMaybeMore(); }, { passive: true });
new IntersectionObserver(() => { P.chain = 0; pMaybeMore(); }, { rootMargin: "600px" }).observe($("#pMore"));

/* ================= Goojara titles found by search ================= */
function openGoo(it) {
  Object.assign(S, { it, se: 0, ep: 0, src: null, detail: null, eps: [], avail: {}, group: null, cur: null, gooCodes: {}, gooTitles: {} });
  openModalShell("online");
  paintHead(it, subLine(it, ["Goojara"]));
  $("#mDesc").textContent = "";
  $("#mDescSk").hidden = !it.series;
  $("#seasonBox").hidden = !it.series;
  $("#epBox").hidden = true;
  $("#seasons").replaceChildren();
  $("#eps").replaceChildren();
  $("#saveSeason").hidden = true;
  $("#saveSeries").hidden = true;
  clearSources();
  ALT.direct = true;
  ALT.both = false;
  if (it.series) { loadGooSeries(); return; }
  ALT.by = { bili: [], goo: [{ id: it.id, title: it.title, year: it.year }] };
  S.src = { available: true, qualities: [], captions: [] };
  showControls("ready");
  $("#playBtn").disabled = false;
  useAlt("goo", S.token);
}
async function loadGooSeries() {
  const it = S.it, my = ++S.dtoken;
  const bar = $("#seasons");
  for (let i = 0; i < 4; i++) bar.appendChild(el("div", "sk chipsk"));
  try {
    const d = await getJSON(API + "/goo/series?" + qs({ id: it.id }));
    if (my !== S.dtoken) return;
    $("#mDescSk").hidden = true;
    if (d.desc) $("#mDesc").textContent = d.desc;
    bar.replaceChildren();
    S.detail = { seasons: d.seasons.map(n => ({ se: n, eps: [] })) };
    d.seasons.forEach(n => {
      const c = chip("Season " + n, false, () => onSeason(n));
      c.dataset.se = n;
      bar.appendChild(c);
    });
    setNote("Pick a season to see its episodes.");
  } catch (err) {
    if (my !== S.dtoken) return;
    $("#mDescSk").hidden = true;
    bar.replaceChildren();
    setNote("Could not load the seasons: " + err.message, "err");
  }
}
async function gooSeason(se) {
  resetPlayer(); S.token++; S.etoken++; S.autoplay = false;
  S.se = se; S.ep = 0; S.src = null; S.avail = {}; S.eps = [];
  clearSources();
  $("#epNav").hidden = true;
  $("#seasons").querySelectorAll(".chip").forEach(c => c.classList.toggle("on", Number(c.dataset.se) === se));
  $("#epBox").hidden = false;
  $("#eps").replaceChildren(skCards(0));
  setNote("Loading episodes…");
  const my = S.etoken;
  try {
    const d = await getJSON(API + "/goo/season?" + qs({ id: S.it.id, s: se }));
    if (my !== S.etoken || S.se !== se) return;
    S.gooCodes = S.gooCodes || {};
    S.gooTitles = S.gooTitles || {};
    const eps = [];
    (d.episodes || []).forEach(e => {
      const n = parseInt(e.num, 10);
      if (!n) return;
      eps.push(n);
      S.gooCodes[se + ":" + n] = e.id;
      S.gooTitles[se + ":" + n] = e.title;
      S.avail[n] = { ep: n, available: true, checked: true };
    });
    S.eps = eps.sort((a, b) => a - b);
    renderEps();
    setNote(S.eps.length ? S.eps.length + " episodes. Pick one to play or save." : "No episodes found for this season.", S.eps.length ? "" : "err");
  } catch (err) {
    if (my !== S.etoken) return;
    $("#eps").replaceChildren();
    setNote("Could not load the episodes: " + err.message, "err");
  }
}
function selectGooEp(n) {
  const auto = S.autoplay || $("#player").classList.contains("on");
  S.autoplay = false;
  S.ep = n;
  $("#epNav").hidden = false;
  resetPlayer();
  renderEps();
  const key = S.se + ":" + n;
  const code = (S.gooCodes || {})[key];
  if (!code) return;
  ALT.direct = true;
  ALT.both = false;
  ALT.by = { bili: [], goo: [{ id: code, title: S.it.title + " S" + pad(S.se) + "E" + pad(n) + ((S.gooTitles || {})[key] ? " · " + S.gooTitles[key] : ""), year: "" }] };
  S.src = { available: true, qualities: [], captions: [] };
  S.token++;
  showControls("ready");
  $("#playBtn").disabled = false;
  useAlt("goo", S.token);
  updateSaveUI();
  if (auto) play();
}

/* ---------- Goojara button ---------- */
const GOO = { on: false };
(function () {
  const b = $("#gooToggle");
  try { GOO.on = localStorage.getItem("mb:goo") === "1"; } catch (e) { /* optional */ }
  const paint = () => {
    b.classList.toggle("on", GOO.on);
    b.title = GOO.on ? "Goojara is included in every search" : "Goojara is only used when MovieBox has no close match";
  };
  paint();
  b.addEventListener("click", () => {
    GOO.on = !GOO.on;
    try { localStorage.setItem("mb:goo", GOO.on ? "1" : "0"); } catch (e) { /* optional */ }
    paint();
    toast(GOO.on ? "Goojara will be included in searches" : "Goojara only when MovieBox has no close match");
    if (H.mode === "search" && $("#q").value.trim()) $("#searchForm").requestSubmit();
  });
})();

/* ---------- downloads arrow inside the title sheet ---------- */
function paintModalDl() {
  const a = $("#mDlBusy"), d = $("#mDlDone"), b = $("#mDl");
  if (!a || !d || !b) return;
  const busy = D.active.length, done = D.done.length;
  a.hidden = !busy; a.textContent = busy;
  d.hidden = !done; d.textContent = "\u2713 " + done;
  b.classList.toggle("active", D.active.some(j => j.state === "downloading"));
}
$("#mDl").addEventListener("click", () => $("#tray").classList.contains("open") ? closeTray() : openTray());
// Picking another quality updates the sizes shown.
$("#dlQuality").addEventListener("change", () => { updateSaveUI(); paintSeriesTools(); });

/* ---------- go ---------- */
initHome();
pollDownloads();
})();