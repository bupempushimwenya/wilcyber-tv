package com.ignitius.tvplayer

import android.Manifest
import android.app.DownloadManager
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.provider.Settings
import android.webkit.*
import androidx.activity.ComponentActivity
import androidx.activity.addCallback
import androidx.activity.result.contract.ActivityResultContracts
import java.net.HttpURLConnection
import java.net.URL

private const val HOME = "http://127.0.0.1:8032/"

// Injected into every page: when the page tries to play a video, hand it to the native player.
private const val HOOK = """
(function(){
  if (window.__tvHook || !window.TVNative) return;
  window.__tvHook = true;
  function hidePlayer(){
    var p = document.getElementById('player');
    if (p) { p.classList.remove('on'); p.classList.add('hidden'); }
  }
  // MovieBox: the episode tiles of the open season, so the native player can list them.
  function epInfo(){
    var box = document.getElementById('epBox');
    if (!box || box.hidden) return '';
    var out = [], cur = -1;
    document.querySelectorAll('#eps .ep').forEach(function(b, i){
      var n = (b.firstChild && b.firstChild.nodeType === 3) ? b.firstChild.nodeValue : b.textContent;
      out.push({ n: String(n).trim(), off: b.classList.contains('off') });
      if (b.classList.contains('on')) cur = i;
    });
    return JSON.stringify({ cur: cur, items: out });
  }
  // Called by the native player when you tap an episode or Next/Previous.
  window.__tvEp = function(i){
    var bs = document.querySelectorAll('#eps .ep');
    if (!bs[i]) return;
    bs[i].click();
    var tries = 0;
    var t = setInterval(function(){
      tries++;
      var pb = document.getElementById('playBtn');
      if (pb && !pb.disabled && tries > 2) { clearInterval(t); pb.click(); }
      else if (tries > 80) clearInterval(t);
    }, 300);
  };
  function route(v){
    var u;
    try { u = new URL(String(v || ''), location.href); } catch (e) { return false; }
    if (u.origin !== location.origin) return false;
    var p = u.pathname;
    if (/^\/api\/video\/[0-9a-f]+\/stream${'$'}/.test(p) || p === '/api/files/download') {
      var el = document.getElementById('ttl');
      TVNative.play(p + u.search, '', (el && el.textContent) || '');
      return true;
    }
    if (p === '/api/mb/stream' && u.searchParams.get('dl') !== '1') {
      var sel = document.getElementById('subSel'), sub = '';
      if (sel && sel.value) {
        var q = new URLSearchParams();
        ['id','path','se','ep'].forEach(function(k){ q.set(k, u.searchParams.get(k) || ''); });
        q.set('lan', sel.value);
        sub = '/api/mb/sub?' + q.toString();
      }
      var ttl = u.searchParams.get('title') || '';
      var se = u.searchParams.get('se'), ep = u.searchParams.get('ep');
      if (u.searchParams.get('series') === '1' && se && ep && ep !== '0') ttl += ' \u00b7 S' + se + 'E' + ep;
      TVNative.eps(epInfo());
      TVNative.play(p + u.search, sub, ttl);
      return true;
    }
    if (p === '/api/mb/partial') {
      TVNative.eps('');
      TVNative.play(p + u.search, '', u.searchParams.get('title') || '');
      return true;
    }
    if (p === '/api/mb/bili/stream' && u.searchParams.get('dl') !== '1') {
      var bsel = document.getElementById('subSel'), bsub = '';
      if (bsel && bsel.value) {
        var bq = new URLSearchParams();
        bq.set('aid', u.searchParams.get('aid') || '');
        bq.set('lan', bsel.value);
        bsub = '/api/mb/bili/sub?' + bq.toString();
      }
      TVNative.eps(epInfo());
      TVNative.play(p + u.search, bsub, u.searchParams.get('title') || '');
      return true;
    }
    if (p === '/api/mb/goo/stream' && u.searchParams.get('dl') !== '1') {
      var gsel = document.getElementById('subSel'), gsub = '';
      var gse = u.searchParams.get('se') || '0', gep = u.searchParams.get('ep') || '0';
      if (gsel && gsel.value) {
        var gq = new URLSearchParams();
        ['id', 'title', 'year'].forEach(function(k){ gq.set(k, u.searchParams.get(k) || ''); });
        gq.set('se', gse);
        gq.set('ep', gep);
        gq.set('lan', gsel.value);
        gsub = '/api/mb/goo/sub?' + gq.toString();
      }
      var gttl = u.searchParams.get('title') || '';
      if (gse !== '0' && gep !== '0') gttl += ' \u00b7 S' + gse + 'E' + gep;
      TVNative.eps(epInfo());
      TVNative.play(p + u.search, gsub, gttl);
      return true;
    }
    return false;
  }
  var d = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'src');
  Object.defineProperty(HTMLMediaElement.prototype, 'src', {
    configurable: true, enumerable: d.enumerable, get: d.get,
    set: function(v){ if (route(v)) { hidePlayer(); return; } d.set.call(this, v); }
  });
  var sa = Element.prototype.setAttribute;
  Element.prototype.setAttribute = function(n, v){
    if (this instanceof HTMLMediaElement && String(n).toLowerCase() === 'src' && route(v)) { hidePlayer(); return; }
    return sa.call(this, n, v);
  };
})();
"""

// Lets the native player ask the page to switch MovieBox episodes.
object Link { @Volatile var pick: ((Int) -> Unit)? = null }

class MainActivity : ComponentActivity() {
    private lateinit var web: WebView
    private var booted = false
    private var returning = false
    private var askedAll = false
    private var askedNotif = false
    private var chooser: ValueCallback<Array<Uri>>? = null

    private val pick = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { r ->
        chooser?.onReceiveValue(WebChromeClient.FileChooserParams.parseResult(r.resultCode, r.data))
        chooser = null
    }

    inner class Bridge {
        @Volatile private var eps = ""

        @JavascriptInterface
        fun eps(json: String) { eps = json }

        @JavascriptInterface
        fun play(path: String, sub: String, title: String) {
            if (!path.startsWith("/api/")) return
            val e = eps
            eps = ""
            runOnUiThread {
                returning = true
                startActivity(Intent(this@MainActivity, PlayerActivity::class.java)
                    .putExtra("url", path).putExtra("sub", sub).putExtra("title", title)
                    .putExtra("eps", e))
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        web = WebView(this)
        setContentView(web)
        web.setBackgroundColor(0xFF101010.toInt())
        web.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            mediaPlaybackRequiresUserGesture = false
            allowFileAccess = false
        }
        web.addJavascriptInterface(Bridge(), "TVNative")
        Link.pick = { i -> runOnUiThread { web.evaluateJavascript("window.__tvEp && window.__tvEp($i)", null) } }
        web.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView?, request: WebResourceRequest?): Boolean {
                val u = request?.url ?: return true
                if (u.host == "127.0.0.1" || u.host == "localhost") return false
                try { startActivity(Intent(Intent.ACTION_VIEW, u)) } catch (e: Exception) { }
                return true
            }
            override fun onPageFinished(view: WebView?, url: String?) {
                view?.evaluateJavascript(HOOK, null)
            }
        }
        web.webChromeClient = object : WebChromeClient() {
            override fun onShowFileChooser(w: WebView?, cb: ValueCallback<Array<Uri>>?,
                                           p: WebChromeClient.FileChooserParams?): Boolean {
                chooser?.onReceiveValue(null)
                chooser = cb
                return try { pick.launch(p!!.createIntent()); true } catch (e: Exception) { chooser = null; false }
            }
        }
        web.setDownloadListener { url, _, cd, mime, _ ->
            val name = URLUtil.guessFileName(url, cd, mime)
            val req = DownloadManager.Request(Uri.parse(url)).setTitle(name)
                .setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED)
                .setDestinationInExternalPublicDir(Environment.DIRECTORY_DOWNLOADS, name)
            getSystemService(DownloadManager::class.java).enqueue(req)
        }
        splashLoading()
        onBackPressedDispatcher.addCallback(this) {
            if (web.canGoBack()) web.goBack() else finish()
        }
    }

    private fun splash(msg: String) {
        web.loadDataWithBaseURL(null,
            "<body style='background:#101010;color:#aaa;font:16px sans-serif;display:grid;place-items:center;height:100vh;margin:0;text-align:center'>$msg</body>",
            "text/html", "utf-8", null)
    }

    // App icon with a pulse and a spinning ring while the server starts.
    private fun splashLoading() {
        val html = """
<body style="margin:0;height:100vh;background:#101010;display:grid;place-items:center;overflow:hidden">
<style>
.w{position:relative;width:170px;height:170px;display:grid;place-items:center}
.w svg{width:110px;height:auto;animation:p 1.6s ease-in-out infinite}
.r{position:absolute;top:0;left:0;right:0;bottom:0;border-radius:50%;border:3px solid rgba(0,164,220,.18);border-top-color:#00a4dc;animation:s 1s linear infinite}
@keyframes s{to{transform:rotate(360deg)}}
@keyframes p{50%{transform:scale(.9);opacity:.75}}
</style>
<div class="w"><div class="r"></div>
<svg viewBox="96 120 240 190" xmlns="http://www.w3.org/2000/svg">
<rect x="123" y="141" width="186" height="122" rx="23" fill="none" stroke="#00a4dc" stroke-width="14"/>
<polygon points="194,172 194,232 250,202" fill="#fff"/>
<rect x="176" y="288" width="80" height="12" rx="6" fill="#00a4dc"/>
</svg></div></body>"""
        web.loadDataWithBaseURL(null, html, "text/html", "utf-8", null)
    }

    override fun onDestroy() {
        Link.pick = null
        super.onDestroy()
    }

    override fun onResume() {
        super.onResume()
        if (!ready()) return
        if (!booted) {
            booted = true
            startForegroundService(Intent(this, TvServerService::class.java))
            waitForServer()
        } else if (returning) {
            returning = false
            val path = web.url?.let { Uri.parse(it).path }
            if (path == "/") web.reload()   // refresh Continue Watching
        }
    }

    private fun ready(): Boolean {
        if (Build.VERSION.SDK_INT >= 30) {
            if (!Environment.isExternalStorageManager()) {
                if (!askedAll) {
                    askedAll = true
                    startActivity(Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                        Uri.parse("package:$packageName")))
                } else splash("Allow “All files access” for TV Player, then reopen the app.")
                return false
            }
        } else if (checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(Manifest.permission.READ_EXTERNAL_STORAGE,
                Manifest.permission.WRITE_EXTERNAL_STORAGE), 1)
            return false
        }
        if (Build.VERSION.SDK_INT >= 33 && !askedNotif &&
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            askedNotif = true
            requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 2)
        }
        return true
    }

    private fun ping(): Boolean = try {
        val c = URL(HOME + "healthz").openConnection() as HttpURLConnection
        c.connectTimeout = 300; c.readTimeout = 300
        val ok = c.responseCode == 200
        c.disconnect(); ok
    } catch (e: Exception) { false }

    private fun waitForServer() {
        Thread {
            repeat(400) {   // checks every 0.15 s, gives up after about 60 s like before
                if (ping()) { runOnUiThread { web.loadUrl(HOME) }; return@Thread }
                Thread.sleep(150)
            }
            runOnUiThread { splash("The server did not start. See server.log in the app's files folder.") }
        }.start()
    }
}