(function () {
  'use strict';
  var ua = navigator.userAgent || '';
  if (/android|iphone|ipod/i.test(ua) || matchMedia('(pointer: coarse) and (max-width: 900px)').matches) {
    document.documentElement.classList.add('phone');
  }
  var inApk = /; wv\)/.test(ua); // Android WebView: the app is already installed
  var btn = document.getElementById('installBtn');
  if (!btn || inApk) return;
  if (matchMedia('(display-mode: standalone)').matches || navigator.standalone) return;

  var ev = null;
  var ios = /iphone|ipad|ipod/i.test(navigator.userAgent);

  function say(msg) {
    var t = document.getElementById('toast');
    if (!t) { alert(msg); return; }
    t.textContent = msg;
    t.classList.add('show');
    setTimeout(function () { t.classList.remove('show'); }, 6000);
  }

  btn.classList.remove('hidden');

  window.addEventListener('beforeinstallprompt', function (e) {
    e.preventDefault();
    ev = e;
  });
  window.addEventListener('appinstalled', function () {
    btn.classList.add('hidden');
    ev = null;
  });

  btn.addEventListener('click', function () {
    if (ev) {
      ev.prompt();
      ev.userChoice.then(function () { ev = null; });
    } else if (ios) {
      say('Tap the Share button, then Add to Home Screen.');
    } else {
      say('Open the browser menu and choose Install app or Add to Home screen.');
    }
  });
})();
