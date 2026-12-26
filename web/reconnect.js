(function () {
  'use strict';

  // Only for pages opened by IPv4 address (not localhost or a name).
  var host = location.hostname;
  if (!/^\d{1,3}(\.\d{1,3}){3}$/.test(host) || host.indexOf('127.') === 0) return;

  var port = location.port || '80';
  var KEY = 'tvp:server';
  var COMMON = ['192.168.0', '192.168.1', '192.168.43', '192.168.2', '192.168.100',
                '10.0.0', '10.0.1', '172.20.10'];
  var store = readStore();
  var myId = store.id || null;
  var fails = 0;
  var searching = false;

  function isIPv4(s) { return /^\d{1,3}(\.\d{1,3}){3}$/.test(s) && s.indexOf('127.') !== 0; }

  function readStore() {
    try {
      var s = JSON.parse(localStorage.getItem(KEY) || 'null');
      if (s && Array.isArray(s.hosts)) return s;
    } catch (e) { /* ignore */ }
    return { id: null, hosts: [] };
  }
  function writeStore() {
    try { localStorage.setItem(KEY, JSON.stringify(store)); } catch (e) { /* ignore */ }
  }

  // Keeps every address this server has ever had, newest first.
  function remember(list) {
    var out = [];
    list.concat(store.hosts).forEach(function (h) {
      if (isIPv4(h) && out.indexOf(h) < 0) out.push(h);
    });
    store.hosts = out.slice(0, 40);
    writeStore();
  }

  // A new address is a new browser origin, so the list travels in the link.
  var m = /[#&]tvp=([\d.,]+)/.exec(location.hash);
  if (m) {
    remember(m[1].split(','));
    try { history.replaceState(null, '', location.pathname + location.search); } catch (e) { /* ignore */ }
  }
  remember([host]);

  function ping(h, ms) {
    var ctl = new AbortController();
    var timer = setTimeout(function () { ctl.abort(); }, ms);
    var base = h ? 'http://' + h + ':' + port : '';
    return fetch(base + '/api/ping', { cache: 'no-store', signal: ctl.signal })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (j) { clearTimeout(timer); return j && j.app === 'tvplayer' ? j : null; })
      .catch(function () { clearTimeout(timer); return null; });
  }

  // Order: known addresses first, then this network, then other known and common networks.
  function candidates() {
    var list = [], seen = {}, nets = [];
    seen[host] = true;
    function add(h) { if (!seen[h]) { seen[h] = true; list.push(h); } }
    function addNet(h) {
      var n = h.split('.').slice(0, 3).join('.');
      if (nets.indexOf(n) < 0) nets.push(n);
    }
    store.hosts.forEach(add);
    addNet(host);
    store.hosts.forEach(addNet);
    COMMON.forEach(function (n) { if (nets.indexOf(n) < 0) nets.push(n); });

    var old = parseInt(host.split('.')[3], 10);
    nets.forEach(function (n, idx) {
      var nums = [];
      for (var i = 1; i <= 254; i++) nums.push(i);
      if (idx === 0) nums.sort(function (a, b) { return Math.abs(a - old) - Math.abs(b - old); });
      nums.forEach(function (i) { add(n + '.' + i); });
    });
    return list;
  }

  function scan() {
    var list = candidates(), pos = 0, found = null;
    function worker() {
      if (found || pos >= list.length) return Promise.resolve();
      var h = list[pos++];
      return ping(h, 1200).then(function (j) {
        if (j && j.id === myId && !found) found = h;
        return worker();
      });
    }
    var workers = [];
    for (var k = 0; k < 24; k++) workers.push(worker());
    return Promise.all(workers).then(function () { return found; });
  }

  function go(h) {
    remember([h]);
    location.replace('http://' + h + ':' + port + location.pathname + location.search +
      '#tvp=' + store.hosts.join(','));
  }

  function search() {
    if (searching) return;
    searching = true;
    (function round() {
      ping('', 2000).then(function (j) {
        if (j && j.id === myId) { location.reload(); return; }
        return scan().then(function (h) {
          if (h) go(h); else setTimeout(round, 3000);
        });
      });
    })();
  }

  function tick() {
    if (searching) return;
    ping('', 3000).then(function (j) {
      if (j) {
        if (store.id && store.id !== j.id) store.hosts = [];
        store.id = j.id;
        myId = j.id;
        remember([host].concat(j.ips || []));
        if (fails >= 2) { location.reload(); return; }
        fails = 0;
        return;
      }
      fails++;
      if (fails >= 2 && myId) search();
    });
  }

  setInterval(tick, 5000);
  document.addEventListener('visibilitychange', function () { if (!document.hidden) tick(); });
  window.addEventListener('online', tick);
  tick();
})();