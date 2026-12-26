(function () {
  "use strict";
  var last = null, busy = false;
  function check() {
    if (busy) return;
    busy = true;
    fetch("/api/library", { cache: "no-store" })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        var v = d.videos || [];
        var sig = v.length + ":" + v.reduce(function (a, x) { return a + (x.size || 0); }, 0);
        busy = false;
        if (last === null) { last = sig; return; }
        if (sig === last) return;
        var p = document.getElementById("player");
        if (p && !p.classList.contains("hidden")) return; // wait until playback is closed
        last = sig;
        location.reload();
      })
      .catch(function () { busy = false; });
  }
  check();
  setInterval(check, 5000);
  document.addEventListener("visibilitychange", function () { if (!document.hidden) check(); });
})();
