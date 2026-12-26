// Keeps the app shell so the page can open even when the server address is dead,
// and reconnect.js can then look for the server. No offline message is ever shown.
const CACHE = 'tvp-shell-v26';
const IMG_CACHE = 'tvp-img-v10';
const DATA_CACHE = 'tvp-data-v13';
const SHELL = ['/', '/style.css', '/app.js', '/reconnect.js', '/install.js', '/manifest.json',
  '/icon-192.png', '/settings', '/settings.css', '/settings.js',
  '/moviebox', '/moviebox.css', '/moviebox.js', '/live.js'];

self.addEventListener('install', e => {
  e.waitUntil(
    caches.open(CACHE)
      .then(c => Promise.all(SHELL.map(u => c.add(u).catch(() => {}))))
      .then(() => self.skipWaiting())
  );
  
});

self.addEventListener('activate', e => {
  e.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys.filter(k => k !== CACHE && k !== IMG_CACHE && k !== DATA_CACHE).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', e => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== location.origin || url.pathname === '/healthz') return;
  const p = url.pathname;
  // Covers and thumbnails: show the saved picture at once.
  if (p === '/api/mb/img' || p === '/api/files/thumb' || /^\/api\/video\/[0-9a-f]+\/thumb$/.test(p)) {
    e.respondWith(cacheFirst(req, IMG_CACHE, 1500));
    return;
  }
  // MovieBox home, browse lists, tabs, details and searches: show the saved copy, refresh it in the background.
  if (p === '/api/mb/home' || p === '/api/mb/browse' || p === '/api/mb/tabs' || p === '/api/mb/detail' || p === '/api/mb/search' || p === '/api/mb/staff') {
    e.respondWith(staleWhileRevalidate(req, DATA_CACHE, 400));
    return;
  }
  // Downloaded list: always fresh when online (progress must be live), saved copy only when offline.
  if (p === '/api/mb/downloads') {
    e.respondWith(networkThenCache(req, DATA_CACHE, 400));
    return;
  }
  if (p.startsWith('/api/')) return;
  e.respondWith(networkFirst(req));
});

let trimN = 0;
async function trim(cache, max) {
  if (++trimN % 60 !== 0) return; // listing up to 1500 cache keys on every image made scrolling stutter
  const keys = await cache.keys();
  for (let i = 0; i < keys.length - max; i++) await cache.delete(keys[i]);
}

async function cacheFirst(req, name, max) {
  const cache = await caches.open(name);
  const hit = await cache.match(req);
  if (hit) return hit;
  const res = await fetch(req);
  const cc = res.headers.get('Cache-Control') || '';
  if (res.ok && !/no-store/.test(cc)) {
    cache.put(req, res.clone());
    trim(cache, max);
  }
  return res;
}

async function staleWhileRevalidate(req, name, max) {
  const cache = await caches.open(name);
  const hit = await cache.match(req);
  const net = fetch(req).then(res => {
    if (res && res.ok) { cache.put(req, res.clone()); trim(cache, max); }
    return res;
  }).catch(() => null);
  if (hit) { net.catch(() => {}); return hit; }
  const res = await net;
  return res || Response.error();
}

async function networkThenCache(req, name, max) {
  const cache = await caches.open(name);
  try {
    const res = await fetch(req);
    if (res && res.ok) { cache.put(req, res.clone()); trim(cache, max); }
    return res;
  } catch (err) {
    const hit = await cache.match(req);
    return hit || Response.error();
  }
}

async function networkFirst(req) {
  const cache = await caches.open(CACHE);
  try {
    const res = await Promise.race([
      fetch(req),
      new Promise((_, reject) => setTimeout(reject, 2500)),
    ]);
    if (res && res.ok) cache.put(req, res.clone());
    return res;
  } catch (err) {
    const hit = (await cache.match(req, { ignoreSearch: true })) ||
      (req.mode === 'navigate' ? await cache.match('/') : null);
    return hit || Response.error();
  }
}