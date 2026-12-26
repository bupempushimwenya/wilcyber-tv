(() => {
'use strict';
const $ = s => document.querySelector(s);
const enc = encodeURIComponent;
const JSON_H = { 'Content-Type': 'application/json' };
const ls = (k, d) => { try { return localStorage.getItem(k) || d; } catch { return d; } };
const lset = (k, v) => { try { localStorage.setItem(k, v); } catch {} };
const S = { path: '', parent: '', entries: [], places: [], sel: new Set(), view: ls('fv', 'grid'),
  sort: 'name', asc: true, hidden: false, filter: '', kind: 'all', deep: false, results: null,
  limit: 600, last: -1, shown: [] };
const ICON = { folder: '📁', video: '🎬', audio: '🎵', image: '🖼️', archive: '🗜️', doc: '📄', other: '📄' };
const CAN_SAVE = !!window.showSaveFilePicker, CAN_DIR = !!window.showDirectoryPicker;
const sleep = ms => new Promise(r => setTimeout(r, ms));

function el(tag, props = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === 'class') e.className = v;
    else if (k === 'text') e.textContent = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v);
  }
  kids.flat().forEach(c => c != null && e.append(c));
  return e;
}
function fmtSize(n) {
  if (n < 1024) return n + ' B';
  const u = ['KB', 'MB', 'GB', 'TB']; let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < 3);
  return n.toFixed(n < 10 ? 1 : 0) + ' ' + u[i];
}
const fmtDate = s => new Date(s * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
const parentOf = p => p.slice(0, p.lastIndexOf('/')) || '/';
function toast(msg, ok) { const t = el('div', { class: 'toast' + (ok ? ' ok' : ''), text: msg }); document.body.append(t); setTimeout(() => t.remove(), 5000); }
async function api(url, opts) {
  const r = await fetch(url, opts); let j = null;
  try { j = await r.json(); } catch {}
  if (!r.ok) throw new Error((j && j.error) || 'Error ' + r.status);
  return j;
}
const dl = e => '/api/files/download?path=' + enc(e.path);
const zipUrl = (items, name) => '/api/files/zip?name=' + enc(name) + items.map(e => '&p=' + enc(e.path)).join('');
function plain(url) { const a = el('a', { href: url, download: '' }); document.body.append(a); a.click(); a.remove(); }

$('#tip').textContent = CAN_SAVE
  ? 'Tip: "Save as…" lets you pick the destination for each download.'
  : 'Tip: to choose where downloads are saved, turn on "Ask where to save each file" in your browser settings (the Save-as picker needs HTTPS).';

/* ================= listing ================= */
async function load(path) {
  try {
    const j = await api('/api/files/list?path=' + enc(path || '') + (S.hidden ? '&hidden=1' : ''));
    Object.assign(S, { path: j.path, parent: j.parent, entries: j.entries, places: j.places, last: -1, results: null, limit: 600 });
    $('#sinfo').textContent = '';
    S.sel.clear(); lset('fp', j.path); render();
    if (S.deep) runSearch();
  } catch (e) { toast(e.message); if (path && !S.path) load(''); }
}
function visible() {
  const f = S.filter.toLowerCase().trim(), m = S.asc ? 1 : -1;
  let arr = S.results || S.entries;
  if (S.kind !== 'all') arr = arr.filter(e => e.kind === S.kind);
  if (!S.results && f) arr = arr.filter(e => e.name.toLowerCase().includes(f));
  return arr.slice().sort((x, y) => {
    if (x.dir !== y.dir) return x.dir ? -1 : 1;
    let r;
    if (S.sort === 'size') r = x.size - y.size;
    else if (S.sort === 'date') r = x.mod - y.mod;
    else r = x.name.localeCompare(y.name, undefined, { numeric: true, sensitivity: 'base' });
    return r * m;
  });
}

/* ================= search ================= */
let sTimer = 0, sTok = 0;
function schedSearch() { clearTimeout(sTimer); sTimer = setTimeout(runSearch, 350); }
async function runSearch() {
  const q = S.filter.trim(), tok = ++sTok;
  if (!S.deep || (q.length < 2 && S.kind === 'all')) {
    if (S.results) { S.results = null; $('#sinfo').textContent = ''; render(); }
    return;
  }
  $('#sinfo').textContent = 'Searching…';
  try {
    const j = await api('/api/files/search?path=' + enc(S.path) + '&q=' + enc(q) + '&kind=' + S.kind);
    if (tok !== sTok) return;
    S.results = j.entries; S.sel.clear(); S.limit = 600;
    $('#sinfo').textContent = j.entries.length + ' found' + (j.truncated ? ' (stopped early, narrow your search)' : '');
    render();
  } catch (e) { if (tok === sTok) { $('#sinfo').textContent = ''; toast(e.message); } }
}

/* ================= rendering ================= */
function iconFor(n) { return n === 'Computer' ? '💻' : n === 'Home' ? '🏠' : n === 'Uploads' ? '📥' : n.startsWith('Phone') ? '📱' : '💽'; }
function thumbUrl(e) { return e.vid ? '/api/video/' + e.vid + '/thumb' : '/api/files/thumb?path=' + enc(e.path); }
function thumb(e) {
  const box = el('div', { class: 'thumb' });
  const icon = el('span', { class: 'ico', text: ICON[e.kind] || ICON.other });
  box.append(icon);
  if (e.kind === 'video' || e.kind === 'image') {
    const img = el('img', { loading: 'lazy', alt: '' }); let tries = 0;
    const base = thumbUrl(e);
    img.onload = () => icon.remove();
    img.onerror = () => {
      if (tries++ < 3) setTimeout(() => { img.src = base + (base.includes('?') ? '&' : '?') + 'r=' + tries + '_' + Date.now(); }, 2000 + tries * 3000);
      else img.remove();
    };
    img.src = base; box.append(img);
  }
  if (e.vid) box.append(el('span', { class: 'badge', text: '▶' }));
  if (e.dur > 0 && e.pos > 5) { const d = el('div'); d.style.width = Math.min(100, e.pos / e.dur * 100) + '%'; box.append(el('div', { class: 'rp' }, d)); }
  return box;
}
function render() {
  const pl = $('#places'); pl.replaceChildren();
  let best = null;
  S.places.forEach(p => {
    if (S.path === p.path || S.path.startsWith(p.path === '/' ? '/' : p.path + '/')) if (!best || p.path.length > best.path.length) best = p;
  });
  S.places.forEach(p => pl.append(el('button', { class: p === best ? 'on' : '',
    text: iconFor(p.name) + ' ' + p.name.replace(/^Drive: /, ''), onclick: () => load(p.path) })));

  const cr = $('#crumbs'); cr.replaceChildren();
  let acc = '';
  cr.append(el('button', { text: '/', onclick: () => load('/') }));
  S.path.split('/').filter(Boolean).forEach(part => {
    acc += '/' + part; const target = acc;
    cr.append(el('span', { text: '›' }), el('button', { text: part, onclick: () => load(target) }));
  });
  if (S.results) cr.append(el('span', { text: '›' }), el('b', { text: 'Search results' }),
    el('button', { text: '✕ clear', onclick: () => { $('#q').value = ''; S.filter = ''; $('#deep').checked = false; S.deep = false; S.results = null; $('#sinfo').textContent = ''; render(); } }));
  $('#dest').textContent = '⬆ Uploads go to: ' + S.path;

  const items = visible(); S.shown = items;
  const ban = $('#banner'); ban.replaceChildren(); ban.hidden = true;
  const vids = items.filter(x => x.kind === 'video'), aud = items.filter(x => x.kind === 'audio');
  if (vids.length || aud.length) {
    ban.hidden = false;
    const parts = [];
    if (vids.length) parts.push(vids.length + ' video' + (vids.length > 1 ? 's' : ''));
    if (aud.length) parts.push(aud.length + ' music file' + (aud.length > 1 ? 's' : ''));
    ban.append(el('span', { text: '🎬 ' + parts.join(' · ') + ' here' }));
    if (vids.length) ban.append(el('button', { class: 'btn pri', text: '▶ Play all videos', onclick: () => playVideo(vids[0], vids) }));
    if (aud.length) ban.append(el('button', { class: 'btn', text: '🎵 Play music', onclick: () => playAudio(aud[0], aud) }));
    if (vids.some(x => !x.vid) && !S.results) ban.append(el('button', { class: 'btn', text: '➕ Add folder to video library', onclick: () => addToLibrary(S.path) }));
    ban.append(el('a', { class: 'btn', href: '/', text: 'Open video library →' }));
  }

  const list = $('#list'); list.replaceChildren();
  list.className = S.view === 'grid' ? 'grid' : 'rows';
  if (S.parent && !S.results) list.append(el('div', { class: 'item', onclick: () => load(S.parent) },
    el('div', { class: 'thumb' }, el('span', { class: 'ico', text: '⬆️' })), el('div', { class: 'nm' }, el('div', { class: 'name', text: '.. up one folder' }))));
  const slice = items.slice(0, S.limit);
  slice.forEach((e, i) => {
    const cb = el('input', { type: 'checkbox', class: 'cb' });
    cb.checked = S.sel.has(e.path);
    cb.addEventListener('click', ev => { ev.stopPropagation(); pick(slice, i, cb.checked, ev.shiftKey); });
    const row = el('div', { class: 'item' + (cb.checked ? ' sel' : ''), 'data-path': e.path },
      cb, thumb(e),
      el('div', { class: 'nm' }, el('div', { class: 'name', text: e.name, title: e.path }), S.results ? el('div', { class: 'meta', text: parentOf(e.path) }) : null),
      el('div', { class: 'meta sz', text: e.dir ? 'Folder' : fmtSize(e.size) }),
      el('div', { class: 'meta date', text: fmtDate(e.mod) }));
    row.addEventListener('click', ev => {
      if (ev.ctrlKey || ev.metaKey || S.sel.size) { cb.checked = !cb.checked; pick(slice, i, cb.checked, ev.shiftKey); }
      else openItem(e);
    });
    list.append(row);
  });
  if (items.length > S.limit) list.append(el('div', { class: 'more' }, el('button', { class: 'btn', text: 'Show all ' + items.length + ' items', onclick: () => { S.limit = 1e9; render(); } })));
  if (!items.length) list.append(el('div', { class: 'empty', text: S.results ? 'Nothing found.' : 'Nothing here.' }));
  bar();
}
function pick(items, i, on, shift) {
  if (shift && S.last >= 0 && S.last < items.length) {
    const [a, b] = [Math.min(S.last, i), Math.max(S.last, i)];
    for (let k = a; k <= b; k++) on ? S.sel.add(items[k].path) : S.sel.delete(items[k].path);
  } else on ? S.sel.add(items[i].path) : S.sel.delete(items[i].path);
  S.last = i; refreshSel();
}
function refreshSel() {
  document.querySelectorAll('.item[data-path]').forEach(r => {
    const on = S.sel.has(r.dataset.path);
    r.classList.toggle('sel', on); r.querySelector('.cb').checked = on;
  });
  bar();
}
const chosen = () => (S.results || S.entries).filter(e => S.sel.has(e.path));
function bar() {
  const b = $('#bar'), c = chosen();
  b.hidden = !c.length; if (!c.length) return;
  const total = c.reduce((s, e) => s + (e.dir ? 0 : e.size), 0);
  const files = c.filter(e => !e.dir), media = c.filter(e => e.kind === 'video' || e.kind === 'audio');
  b.replaceChildren(el('b', { text: c.length + ' selected' }),
    el('span', { class: 'meta', text: total ? fmtSize(total) + (c.some(e => e.dir) ? ' + folders' : '') : '' }),
    el('button', { class: 'btn pri', text: '⬇ Download', onclick: downloadSelected }),
    c.length > 1 && files.length === c.length && c.length <= 30 ? el('button', { class: 'btn', text: 'Each file separately', onclick: eachSeparately }) : null,
    CAN_SAVE ? el('button', { class: 'btn', text: '💾 Save as…', onclick: saveAs }) : null,
    CAN_DIR ? el('button', { class: 'btn', text: '📁 Save to folder…', onclick: saveToFolder }) : null,
    media.length ? el('button', { class: 'btn', text: '▶ Play', onclick: () => { const q = media; q[0].kind === 'video' ? playVideo(q[0], q.filter(x => x.kind === 'video')) : playAudio(q[0], q.filter(x => x.kind === 'audio')); } }) : null,
    el('button', { class: 'btn', text: 'Clear', onclick: () => { S.sel.clear(); refreshSel(); } }));
}

/* ================= modal ================= */
let onClose = null, keyH = null;
function showModal(node, o = {}) {
  closeModal();
  const m = $('#modal'); m.replaceChildren(node); m.hidden = false;
  onClose = o.onClose || null; keyH = o.keys || null;
}
function closeModal() {
  const m = $('#modal');
  if (onClose) { try { onClose(); } catch {} onClose = null; }
  keyH = null;
  m.querySelectorAll('video,audio').forEach(v => { try { v.pause(); } catch {} });
  m.replaceChildren(); m.hidden = true;
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
}

function openItem(e) {
  if (e.dir) return load(e.path);
  if (e.kind === 'video') return playVideo(e, S.shown.filter(x => x.kind === 'video'));
  if (e.kind === 'audio') return playAudio(e, S.shown.filter(x => x.kind === 'audio'));
  if (e.kind === 'image') return showImage(e, S.shown.filter(x => x.kind === 'image'));
  plain(dl(e));
}

/* ================= images / audio ================= */
function showImage(e, list) {
  let i = Math.max(0, list.findIndex(x => x.path === e.path));
  const img = el('img', { alt: '' }), cap = el('div', { class: 'icap' });
  const go = d => { i = (i + d + list.length) % list.length; img.src = dl(list[i]) + '&inline=1'; cap.textContent = list[i].name + '  (' + (i + 1) + '/' + list.length + ')'; };
  const box = el('div', { class: 'viewer' }, el('button', { class: 'vx', text: '✕', onclick: closeModal }),
    list.length > 1 ? el('button', { class: 'vn l', text: '‹', onclick: () => go(-1) }) : null, img,
    list.length > 1 ? el('button', { class: 'vn r', text: '›', onclick: () => go(1) }) : null, cap);
  showModal(box, { keys: ev => { if (ev.key === 'ArrowLeft') go(-1); if (ev.key === 'ArrowRight') go(1); } });
  go(0);
}
function playAudio(e, list) {
  let i = Math.max(0, list.findIndex(x => x.path === e.path));
  const au = el('audio', { controls: '', autoplay: '' }), title = el('div', { class: 'atitle' });
  const q = el('div', { class: 'aq' });
  const go = d => {
    i = (i + d + list.length) % list.length;
    au.src = dl(list[i]) + '&inline=1'; title.textContent = '🎵 ' + list[i].name;
    [...q.children].forEach((b, k) => b.classList.toggle('on', k === i));
    au.play().catch(() => {});
  };
  list.forEach((x, k) => q.append(el('button', { text: x.name, onclick: () => { i = k - 0; go(0); } })));
  au.onended = () => go(1);
  const box = el('div', { class: 'abox' }, title, au,
    el('div', { class: 'toolbar' }, el('button', { class: 'btn', text: '⏮ Previous', onclick: () => go(-1) }),
      el('button', { class: 'btn', text: 'Next ⏭', onclick: () => go(1) }), el('button', { class: 'btn', text: 'Close', onclick: closeModal })), q);
  showModal(box, { keys: ev => { if (ev.key === 'n') go(1); if (ev.key === 'p') go(-1); } });
  go(0);
}

/* ================= video player (uses the library: resume, subtitles, convert) ================= */
async function addToLibrary(dir) {
  try {
    const s = await api('/api/settings');
    if (!s.videoDirs.includes(dir)) s.videoDirs.push(dir);
    await api('/api/settings', { method: 'PUT', headers: JSON_H, body: JSON.stringify(s) });
    toast('Folder added. Scanning the library…', true);
    setTimeout(() => load(S.path), 3000); setTimeout(() => load(S.path), 10000);
  } catch (e) { toast(e.message); }
}
function topbar(t) { return el('div', { class: 'ptop' }, el('button', { class: 'btn', text: '✕ Close', onclick: closeModal }), el('b', { text: t })); }
function basicVideo(e) {
  const v = el('video', { src: dl(e) + '&inline=1', controls: '', autoplay: '', playsinline: '' });
  const note = el('div', { class: 'pnote' }, el('span', { text: 'Not in your video library, so subtitles, resume and auto-next are off.' }),
    el('button', { class: 'btn', text: '➕ Add its folder to the library', onclick: () => { closeModal(); addToLibrary(parentOf(e.path)); } }),
    el('a', { class: 'btn', href: dl(e), download: '', text: '⬇ Download' }));
  v.onerror = () => note.prepend(el('b', { text: '⚠ Your browser cannot play this format. Add it to the library to convert it, or download it.' }));
  showModal(el('div', { class: 'pl' }, topbar(e.name), el('div', { class: 'stage' }, v), note));
}
async function playVideo(e, queue) {
  queue = queue || [e];
  if (!e.vid) return basicVideo(e);
  let info;
  try { info = await api('/api/files/play?path=' + enc(e.path)); } catch { return basicVideo(e); }
  libPlayer(e, info, queue);
}
function libPlayer(e, info, queue) {
  const id = info.id, base = '/api/video/' + id;
  const pf = info.prefs || {};
  const st = { cues: [], off: pf.offset || 0, scale: pf.scale || 1, on: pf.on !== false, size: info.subtitleSize || 5, lastSave: 0 };
  let resumeAt = info.progress && info.progress.t > 5 && info.progress.t < info.progress.d - 15 ? info.progress.t : 0;
  let raf = 0, pt = 0;

  const v = el('video', { src: base + '/stream', controls: '', autoplay: '', playsinline: '' });
  const cap = el('div', { class: 'cap' });
  const msg = el('div', { class: 'pmsg' }); msg.hidden = true;
  const stage = el('div', { class: 'stage' }, v, cap, msg);
  const applySize = () => { cap.style.fontSize = Math.round(12 + st.size * 2.4) + 'px'; };
  applySize();

  function showMsg(text, btns = []) {
    msg.replaceChildren(el('div', { text }), ...btns.map(([t, f]) => el('button', { class: 'btn pri', text: t, onclick: f })));
    msg.hidden = false;
  }
  /* captions */
  function showCap() {
    if (!st.on || !st.cues.length) { if (cap.textContent) cap.textContent = ''; return; }
    const t = v.currentTime, cs = st.cues;
    let lo = 0, hi = cs.length - 1, k = -1;
    while (lo <= hi) { const m = (lo + hi) >> 1; if (cs[m].s * st.scale + st.off <= t) { k = m; lo = m + 1; } else hi = m - 1; }
    const out = [];
    for (let j = k; j >= 0 && j > k - 4; j--) if (cs[j].e * st.scale + st.off >= t) out.unshift(cs[j].t);
    const txt = out.join('\n');
    if (cap.textContent !== txt) cap.textContent = txt;
  }
  const tick = () => { showCap(); raf = requestAnimationFrame(tick); };
  tick();
  const savePrefs = () => {
    clearTimeout(pt);
    pt = setTimeout(() => fetch(base + '/subprefs', { method: 'PUT', headers: JSON_H,
      body: JSON.stringify({ offset: st.off, scale: st.scale, on: st.on }) }).catch(() => {}), 600);
  };
  function saveProg(force) {
    const d = v.duration, t = v.currentTime;
    if (!(d > 0) || !isFinite(d) || !(t >= 0)) return;
    const now = Date.now();
    if (!force && now - st.lastSave < 5000) return;
    st.lastSave = now;
    fetch(base + '/progress', { method: 'PUT', headers: JSON_H, body: JSON.stringify({ t, d }), keepalive: true }).catch(() => {});
  }

  /* subtitles */
  const subBtn = el('button', { class: 'btn', onclick: () => { sp.hidden = !sp.hidden; mm.hidden = true; if (!sp.hidden) fillSubs(); } });
  const curSub = el('div', { class: 'meta' });
  const labelSub = () => {
    subBtn.textContent = '💬 ' + (st.on && info.sub ? (info.sub.lang || 'on') : 'off');
    subBtn.classList.toggle('on', st.on && !!info.sub);
    curSub.textContent = 'Using: ' + (info.sub ? info.sub.rel + (info.sub.guess ? '  (best guess)' : '') : 'no subtitle');
  };
  async function loadCues() {
    try { const j = await api(base + '/subtitle'); st.cues = j.cues || []; info.sub = j.sub; } catch { st.cues = []; info.sub = null; }
    labelSub(); showCap();
  }
  async function chooseSub(val) {
    try { await api(base + '/subtitle', { method: 'PUT', headers: JSON_H, body: JSON.stringify({ sub: val }) }); await loadCues(); }
    catch (err) { toast(err.message); }
  }
  async function uploadSub(file) {
    const fd = new FormData(); fd.append('file', file);
    try {
      const r = await fetch(base + '/subtitle/upload', { method: 'POST', body: fd });
      const j = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(j.error || 'Upload failed');
      toast('Subtitle added', true); await loadCues();
    } catch (err) { toast(err.message); }
  }
  const sp = el('div', { class: 'spanel' }); sp.hidden = true;
  const sQ = el('input', { placeholder: 'Search subtitle files…' });
  sQ.value = ((info.label || info.name).replace(/\.[^.]+$/, '').split(/[\s._-]+/)[0]) || '';
  const sList = el('div', { class: 'slist' });
  let allSubs = null;
  async function fillSubs() {
    if (!allSubs) { try { allSubs = await api('/api/subtitles'); } catch { allSubs = []; } }
    const f = sQ.value.toLowerCase();
    const rows = allSubs.filter(s => !f || (s.rel || s.name).toLowerCase().includes(f)).slice(0, 80);
    sList.replaceChildren(...rows.map(s => el('button', { class: 'srow', text: (s.lang ? '[' + s.lang + '] ' : '') + s.rel, onclick: () => chooseSub(s.id) })));
    if (!rows.length) sList.textContent = 'No subtitle files match.';
  }
  sQ.oninput = fillSubs;
  const sFile = el('input', { type: 'file', accept: '.srt,.vtt,.ass,.ssa' }); sFile.hidden = true;
  sFile.onchange = () => { if (sFile.files[0]) uploadSub(sFile.files[0]); sFile.value = ''; };
  sp.append(curSub, el('div', { class: 'toolbar' },
    el('button', { class: 'btn', text: 'Automatic', onclick: () => chooseSub('auto') }),
    el('button', { class: 'btn', text: 'Turn off', onclick: () => chooseSub('none') }),
    el('button', { class: 'btn', text: '⬆ Upload subtitle…', onclick: () => sFile.click() })), sQ, sList, sFile);

  /* delay / size */
  const dly = el('span', { class: 'dly' });
  const updDly = () => { dly.textContent = (st.off >= 0 ? '+' : '') + st.off.toFixed(1) + 's'; };
  const setOff = d => { st.off = Math.max(-3600, Math.min(3600, Math.round((st.off + d) * 10) / 10)); updDly(); savePrefs(); showCap(); };
  const setSize = d => { st.size = Math.max(1, Math.min(14, st.size + d)); applySize(); };
  updDly();

  /* navigation */
  const qi = queue.findIndex(x => x.path === e.path);
  const nb = d => {
    const n = d > 0 ? info.next : info.prev;
    if (n) return { path: n.path, vid: n.id, kind: 'video', name: n.label, dir: false };
    return qi >= 0 ? queue[qi + d] || null : null;
  };
  const go = d => { const n = nb(d); if (n) { saveProg(true); playVideo(n, queue); } else toast(d > 0 ? 'No next video.' : 'No previous video.', true); };

  /* errors -> convert */
  async function convert() {
    const t = v.currentTime || 0;
    showMsg('Converting for this browser… long videos can take a while. Keep this open.');
    try {
      await api(base + '/convert', { method: 'POST' });
      resumeAt = t; msg.hidden = true; v.src = base + '/stream?c=' + Date.now(); v.play().catch(() => {});
    } catch (err) { showMsg('Conversion failed: ' + err.message, [['Try again', convert]]); }
  }
  v.addEventListener('error', () => showMsg('This browser cannot play this file as it is.', [['Convert for this browser', convert]]));
  v.addEventListener('loadedmetadata', () => {
    if (resumeAt > 0) { v.currentTime = resumeAt; toast('Resumed at ' + fmtClock(resumeAt), true); resumeAt = 0; }
  });
  v.addEventListener('timeupdate', () => saveProg(false));
  v.addEventListener('pause', () => saveProg(true));
  v.addEventListener('ended', () => { saveProg(true); if (nb(1)) go(1); });

  const fs = () => (document.fullscreenElement ? document.exitFullscreen() : stage.requestFullscreen && stage.requestFullscreen()).catch?.(() => {});
  const speed = el('select', { title: 'Speed' }, ...[0.5, 0.75, 1, 1.25, 1.5, 2].map(x => el('option', { value: x, text: x + '×' })));
  speed.value = '1'; speed.onchange = () => { v.playbackRate = +speed.value; };

  /* more menu */
  const mm = el('div', { class: 'more-menu' }); mm.hidden = true;
  const streamUrl = location.origin + base + '/stream';
  mm.append(
    el('button', { text: '🔗 Copy stream link', onclick: () => { navigator.clipboard ? navigator.clipboard.writeText(streamUrl).then(() => toast('Link copied', true)) : prompt('Copy this link:', streamUrl); mm.hidden = true; } }),
    el('a', { href: '/api/playlist.m3u?from=' + id, download: 'playlist.m3u', text: '📺 Playlist for VLC / mpv' }),
    el('a', { href: base + '/subtitle.srt', download: '', text: '💬 Subtitle (.srt) with your delay' }),
    el('a', { href: dl(e), download: '', text: '⬇ Download this video' }),
    el('a', { href: '/', text: '🎬 Open video library' }),
    el('button', { text: '🔄 Convert for this browser', onclick: () => { mm.hidden = true; convert(); } }));

  const ctl = el('div', { class: 'pctl' },
    el('button', { class: 'btn', text: '⏮', title: 'Previous (p)', onclick: () => go(-1) }),
    el('button', { class: 'btn', text: '⏭', title: 'Next (n)', onclick: () => go(1) }),
    speed, subBtn,
    el('button', { class: 'btn', text: '−', title: 'Subtitles earlier (z)', onclick: () => setOff(-0.5) }), dly,
    el('button', { class: 'btn', text: '+', title: 'Subtitles later (x)', onclick: () => setOff(0.5) }),
    el('button', { class: 'btn', text: 'A−', onclick: () => setSize(-1) }),
    el('button', { class: 'btn', text: 'A+', onclick: () => setSize(1) }),
    document.pictureInPictureEnabled ? el('button', { class: 'btn', text: '⧉ PiP', onclick: () => (document.pictureInPictureElement ? document.exitPictureInPicture() : v.requestPictureInPicture()).catch(() => {}) }) : null,
    el('button', { class: 'btn', text: '⛶', title: 'Fullscreen (f)', onclick: fs }),
    el('button', { class: 'btn', text: '⋯ More', onclick: () => { mm.hidden = !mm.hidden; sp.hidden = true; } }));

  const box = el('div', { class: 'pl' }, topbar(info.label || info.name), stage, ctl, sp, mm);
  showModal(box, {
    onClose: () => { saveProg(true); cancelAnimationFrame(raf); clearTimeout(pt); },
    keys: ev => {
      const k = ev.key;
      if (k === ' ' || k === 'k') { ev.preventDefault(); ev.stopPropagation(); v.paused ? v.play() : v.pause(); }
      else if (k === 'ArrowLeft') { ev.preventDefault(); v.currentTime = Math.max(0, v.currentTime - 10); }
      else if (k === 'ArrowRight') { ev.preventDefault(); v.currentTime += 10; }
      else if (k === 'f') fs();
      else if (k === 'm') v.muted = !v.muted;
      else if (k === 'c') { st.on = !st.on; labelSub(); savePrefs(); showCap(); }
      else if (k === 'n') go(1);
      else if (k === 'p') go(-1);
      else if (k === 'z') setOff(-0.1);
      else if (k === 'x') setOff(0.1);
    },
  });
  v.play().catch(() => {});
  loadCues();
}
function fmtClock(s) {
  s = Math.floor(s); const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, x = s % 60;
  return (h ? h + ':' + String(m).padStart(2, '0') : m) + ':' + String(x).padStart(2, '0');
}

/* ================= transfers ================= */
function transfer(label) {
  const bar = el('div'), st = el('span', { class: 'meta', text: 'Starting…' });
  const box = el('div', { class: 'tr' },
    el('div', { class: 'l' }, el('b', { text: label }), el('i', { text: '✕', onclick: () => box.remove() })),
    el('div', { class: 'pg' }, bar), st);
  $('#transfers').prepend(box);
  return {
    set(p, text) { bar.className = p < 0 ? 'ind' : ''; if (p >= 0) bar.style.width = Math.round(p * 100) + '%'; st.textContent = text; },
    done(text) { bar.className = ''; bar.style.width = '100%'; st.textContent = '✔ ' + text; setTimeout(() => box.remove(), 6000); },
    fail(text) { bar.className = ''; box.classList.add('err'); st.textContent = '✖ ' + text; },
  };
}

/* ================= downloads ================= */
function downloadSelected() {
  const c = chosen(); if (!c.length) return;
  if (c.length === 1 && !c[0].dir) return plain(dl(c[0]));
  plain(zipUrl(c, (c.length === 1 ? c[0].name : 'files') + '.zip'));
}
async function eachSeparately() {
  for (const e of chosen().filter(x => !x.dir)) { plain(dl(e)); await sleep(450); }
}
async function pipe(url, handle, label) {
  const t = transfer('⬇ ' + label);
  try {
    const r = await fetch(url);
    if (!r.ok || !r.body) throw new Error('Server error ' + r.status);
    const total = +r.headers.get('Content-Length') || 0, t0 = Date.now(); let got = 0;
    const meter = new TransformStream({ transform(chunk, ctl) {
      got += chunk.length; ctl.enqueue(chunk);
      t.set(total ? got / total : -1, fmtSize(got) + ' · ' + fmtSize(got / ((Date.now() - t0) / 1000 || 1)) + '/s');
    } });
    await r.body.pipeThrough(meter).pipeTo(await handle.createWritable());
    t.done('Saved · ' + fmtSize(got));
  } catch (e) { t.fail(e.message); }
}
async function saveAs() {
  const c = chosen(); if (!c.length) return;
  const single = c.length === 1 && !c[0].dir;
  const name = single ? c[0].name : (c.length === 1 ? c[0].name : 'files') + '.zip';
  try { const h = await showSaveFilePicker({ suggestedName: name }); await pipe(single ? dl(c[0]) : zipUrl(c, name), h, name); }
  catch (e) { if (e.name !== 'AbortError') toast(e.message); }
}
async function saveToFolder() {
  try {
    const dir = await showDirectoryPicker({ mode: 'readwrite' });
    for (const e of chosen()) {
      const name = e.dir ? e.name + '.zip' : e.name;
      const h = await dir.getFileHandle(name, { create: true });
      await pipe(e.dir ? zipUrl([e], name) : dl(e), h, name);
    }
  } catch (e) { if (e.name !== 'AbortError') toast(e.message); }
}

/* ================= uploads ================= */
const upQ = []; let upActive = 0;
const okDest = new Map();
function precheck(dest) {
  if (!okDest.has(dest)) okDest.set(dest, api('/api/files/check?path=' + enc(dest)).catch(e => ({ ok: false, error: e.message })));
  return okDest.get(dest);
}
function queueUpload(file, rel) {
  upQ.push({ file, rel, dest: S.path, t: transfer('⬆ ' + (rel ? rel + '/' : '') + file.name) });
  pump();
}
function pump() {
  while (upActive < 4 && upQ.length) {
    const j = upQ.shift(); upActive++;
    send(j).finally(() => { upActive--; pump(); if (!upActive && !upQ.length) { okDest.clear(); load(S.path); } });
  }
}
async function send(j) {
  const chk = await precheck(j.dest);
  if (!chk.ok) {
    j.t.fail(chk.error || 'Cannot write to this folder');
    if (!chk.shown) { chk.shown = true; toast(chk.error || 'Cannot write to this folder'); }
    return;
  }
  for (let a = 0; a < 2; a++) {
    const r = await xhrSend(j);
    if (r !== 'net') return;
    j.t.set(-1, 'Connection dropped, retrying…'); await sleep(1500);
  }
  j.t.fail('Network error. Check the connection to the server.');
}
function xhrSend(j) {
  return new Promise(res => {
    const x = new XMLHttpRequest(), t0 = Date.now();
    x.open('POST', '/api/files/upload?path=' + enc(j.dest) + '&name=' + enc(j.file.name) + (j.rel ? '&rel=' + enc(j.rel) : ''));
    x.upload.onprogress = ev => {
      if (!ev.lengthComputable) return;
      const p = ev.loaded / ev.total;
      j.t.set(p, Math.round(p * 100) + '% · ' + fmtSize(ev.loaded / ((Date.now() - t0) / 1000 || 1)) + '/s');
    };
    x.onload = () => {
      if (x.status === 200) { j.t.done('Uploaded · ' + fmtSize(j.file.size)); res('ok'); }
      else { let m = 'Failed (' + x.status + ')'; try { m = JSON.parse(x.responseText).error; } catch {} j.t.fail(m); res('fail'); }
    };
    x.onerror = () => res('net');
    x.send(j.file);
  });
}
function walk(en, rel) {
  return new Promise(res => {
    if (en.isFile) { en.file(f => { queueUpload(f, rel); res(); }, () => res()); return; }
    const rd = en.createReader(), sub = rel ? rel + '/' + en.name : en.name, all = [];
    const read = () => rd.readEntries(async b => {
      if (!b.length) { for (const c of all) await walk(c, sub); res(); } else { all.push(...b); read(); }
    }, () => res());
    read();
  });
}
window.addEventListener('dragover', e => {
  if ([...(e.dataTransfer.types || [])].includes('Files')) { e.preventDefault(); $('#drop').hidden = false; }
});
window.addEventListener('dragleave', e => { if (!e.relatedTarget) $('#drop').hidden = true; });
window.addEventListener('drop', async e => {
  e.preventDefault(); $('#drop').hidden = true;
  const ents = [...(e.dataTransfer.items || [])].map(i => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
  if (ents.length) for (const en of ents) await walk(en, '');
  else [...e.dataTransfer.files].forEach(f => queueUpload(f, ''));
});

/* ================= toolbar ================= */
$('#bUp').onclick = () => $('#fileIn').click();
$('#bUpDir').onclick = () => $('#dirIn').click();
$('#fileIn').onchange = e => { [...e.target.files].forEach(f => queueUpload(f, '')); e.target.value = ''; };
$('#dirIn').onchange = e => {
  [...e.target.files].forEach(f => {
    const p = f.webkitRelativePath || f.name, i = p.lastIndexOf('/');
    queueUpload(f, i > 0 ? p.slice(0, i) : '');
  });
  e.target.value = '';
};
$('#bNew').onclick = async () => {
  const name = prompt('New folder name:'); if (!name) return;
  try { await api('/api/files/mkdir', { method: 'POST', headers: JSON_H, body: JSON.stringify({ path: S.path, name }) }); load(S.path); }
  catch (e) { toast(e.message); }
};
$('#q').oninput = e => { S.filter = e.target.value; S.sel.clear(); if (S.deep) schedSearch(); else render(); };
$('#q').onkeydown = e => { if (e.key === 'Enter' && S.deep) { clearTimeout(sTimer); runSearch(); } };
$('#deep').onchange = e => { S.deep = e.target.checked; S.sel.clear(); if (S.deep) runSearch(); else { S.results = null; $('#sinfo').textContent = ''; render(); } };
document.querySelectorAll('#chips button').forEach(b => b.onclick = () => {
  S.kind = b.dataset.kind; S.sel.clear();
  document.querySelectorAll('#chips button').forEach(x => x.classList.toggle('on', x === b));
  if (S.deep) runSearch(); else render();
});
$('#sort').onchange = e => { S.sort = e.target.value; render(); };
$('#bAsc').onclick = () => { S.asc = !S.asc; $('#bAsc').textContent = S.asc ? '↑' : '↓'; render(); };
$('#bView').onclick = () => { S.view = S.view === 'grid' ? 'rows' : 'grid'; lset('fv', S.view); render(); };
$('#bHid').onclick = () => { S.hidden = !S.hidden; $('#bHid').classList.toggle('pri', S.hidden); load(S.path); };
$('#bAll').onclick = () => {
  const v = S.shown, all = v.length && v.every(e => S.sel.has(e.path));
  v.forEach(e => all ? S.sel.delete(e.path) : S.sel.add(e.path)); refreshSel();
};
document.addEventListener('keydown', e => {
  const typing = /INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName);
  if (!$('#modal').hidden) {
    if (e.key === 'Escape') { if (typing) document.activeElement.blur(); else closeModal(); return; }
    if (keyH && !typing) keyH(e);
    return;
  }
  if (e.key === 'Escape') { if (typing) document.activeElement.blur(); else { S.sel.clear(); refreshSel(); } return; }
  if ((e.ctrlKey || e.metaKey) && e.key === 'a' && !typing) { e.preventDefault(); $('#bAll').click(); }
  if (e.key === '/' && !typing) { e.preventDefault(); $('#q').focus(); }
}, true);

load(ls('fp', ''));
})();