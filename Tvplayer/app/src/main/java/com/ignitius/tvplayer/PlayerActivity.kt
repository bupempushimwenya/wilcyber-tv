package com.ignitius.tvplayer

import android.app.AlertDialog
import android.content.Intent
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Path
import android.graphics.drawable.GradientDrawable
import androidx.core.graphics.PathParser
import android.net.Uri
import android.os.*
import android.text.TextUtils
import android.view.*
import android.widget.*
import androidx.activity.ComponentActivity
import androidx.activity.addCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import org.json.JSONObject
import org.videolan.libvlc.LibVLC
import android.media.AudioManager
import org.videolan.libvlc.Media
import org.videolan.libvlc.interfaces.IMedia
import org.videolan.libvlc.MediaPlayer
import org.videolan.libvlc.util.VLCVideoLayout
import java.io.File
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.Executors

class PlayerActivity : ComponentActivity() {

    private data class Lib(val id: String, val kind: String, val group: String, val title: String)

    private val base = "http://127.0.0.1:8032"
    private val io = Executors.newCachedThreadPool()
    private val ui = Handler(Looper.getMainLooper())

    private lateinit var vlc: LibVLC
    private lateinit var mp: MediaPlayer
    private lateinit var root: LinearLayout
    private lateinit var stage: FrameLayout
    private lateinit var panel: LinearLayout
    private lateinit var chipRow: LinearLayout
    private lateinit var topTools: LinearLayout
    private lateinit var centerRow: LinearLayout
    private lateinit var video: VLCVideoLayout
    private lateinit var topBar: LinearLayout
    private lateinit var bottomBar: LinearLayout
    private lateinit var titleView: TextView
    private var panelTitle: TextView? = null
    private lateinit var timeView: TextView
    private lateinit var durView: TextView
    private lateinit var seek: SeekBar
    private lateinit var playBtn: Ic
    private lateinit var lockBtn: Ic
    private lateinit var fsBtn: Ic
    private lateinit var ccChip: View
    private lateinit var audChip: View
    private lateinit var speedBtn: View
    private lateinit var fitBtn: View
    private lateinit var cPrev: Ic
    private lateinit var cNext: Ic
    private lateinit var navRow: LinearLayout
    private lateinit var epTitle: TextView
    private lateinit var epHolder: LinearLayout
    private lateinit var epScroll: ScrollView
    private data class OEp(val label: String, val off: Boolean)
    private var oEps = listOf<OEp>()   // MovieBox episodes of the open season
    private var oCur = -1
    private var boxH = 0               // small-screen video height that matches the video's own shape
    private var natH = 0               // the height the picture would have at full width
    private var insetTop = 0           // status bar / notch height
    private var insetBottom = 0        // navigation bar height

    // Small screen: start below the status bar (plus a gap). Fullscreen: use the whole screen.
    private fun statusBarH(): Int {
        val id = resources.getIdentifier("status_bar_height", "dimen", "android")
        return if (id > 0) resources.getDimensionPixelSize(id) else dp(28)
    }

    private fun padRoot() {
        if (fullscreen) root.setPadding(0, 0, 0, 0)
        else root.setPadding(0, maxOf(insetTop, statusBarH()), 0, insetBottom)   // video starts right under the status bar
    }
    private lateinit var hint: TextView
    private lateinit var unlockBtn: View
    private var fullscreen = false

    // Material icon paths (24x24)
    private val I_BACK = "M20 11H7.83l5.59-5.59L12 4l-8 8 8 8 1.41-1.41L7.83 13H20v-2z"
    private val I_PLAY = "M8 5v14l11-7z"
    private val I_PAUSE = "M6 19h4V5H6v14zm8-14v14h4V5h-4z"
    private val I_PREV = "M6 6h2v12H6zm3.5 6l8.5 6V6z"
    private val I_NEXT = "M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z"
    private val I_REPLAY = "M12 5V1L7 6l5 5V7c3.31 0 6 2.69 6 6s-2.69 6-6 6-6-2.69-6-6H4c0 4.42 3.58 8 8 8s8-3.58 8-8-3.58-8-8-8z"
    private val I_FWD = "M12 5V1l5 5-5 5V7c-3.31 0-6 2.69-6 6s2.69 6 6 6 6-2.69 6-6h2c0 4.42-3.58 8-8 8s-8-3.58-8-8 3.58-8 8-8z"
    private val I_LOCK = "M18 8h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm-6 9c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2zm3.1-9H8.9V6c0-1.71 1.39-3.1 3.1-3.1 1.71 0 3.1 1.39 3.1 3.1v2z"
    private val I_UNLOCK = "M12 17c1.1 0 2-.9 2-2s-.9-2-2-2-2 .9-2 2 .9 2 2 2zm6-9h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6h1.9c0-1.71 1.39-3.1 3.1-3.1 1.71 0 3.1 1.39 3.1 3.1v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm0 12H6V10h12v10z"
    private val I_FS = "M7 14H5v5h5v-2H7v-3zm-2-4h2V7h3V5H5v5zm12 7h-3v2h5v-5h-2v3zM14 5v2h3v3h2V5h-5z"
    private val I_FS_EXIT = "M5 16h3v3h2v-5H5v2zm3-8H5v2h5V5H8v3zm6 11h2v-3h3v-2h-5v5zm2-11V5h-2v5h5V8h-3z"
    private val I_CC = "M19 4H5c-1.11 0-2 .9-2 2v12c0 1.1.89 2 2 2h14c1.1 0 2-.9 2-2V6c0-1.1-.9-2-2-2zm-8 7H9.5v-.5h-2v3h2V13H11v1c0 .55-.45 1-1 1H7c-.55 0-1-.45-1-1v-4c0-.55.45-1 1-1h3c.55 0 1 .45 1 1v1zm7 0h-1.5v-.5h-2v3h2V13H18v1c0 .55-.45 1-1 1h-3c-.55 0-1-.45-1-1v-4c0-.55.45-1 1-1h3c.55 0 1 .45 1 1v1z"
    private val I_AUDIO = "M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"
    private val I_SPEED = "M20.38 8.57l-1.23 1.85a8 8 0 0 1-.22 7.58H5.07A8 8 0 0 1 15.58 6.85l1.85-1.23A10 10 0 0 0 3.35 19a2 2 0 0 0 1.72 1h13.85a2 2 0 0 0 1.74-1 10 10 0 0 0-.27-10.44zm-9.79 6.84a2 2 0 0 0 2.83 0l5.66-8.49-8.49 5.66a2 2 0 0 0 0 2.83z"
    private val I_FIT = "M19 12h-2v3h-3v2h5v-5zM7 9h3V7H5v5h2V9zm14-6H3c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h18c1.1 0 2-.9 2-2V5c0-1.1-.9-2-2-2zm0 16.01H3V4.99h18v14.02z"
    private var pfd: ParcelFileDescriptor? = null

    private var srv: String? = null          // how the server identifies this file
    private var libId: String? = null
    private var list = listOf<Lib>()
    private var idx = -1
    private var title = ""
    private var subOffset = 0.0              // delay already baked into the .srt the server sends
    private var subScale = 1.0
    private var subAdj = 0.0                 // delay changed during this session (applied in VLC)
    private var subsOn = true
    private var subsTouched = false
    private var started = false
    private var resumed = false
    private var resumeAt = 0L
    private var locked = false
    private var dragging = false
    private var gone = false
    private var gen = 0
    private var lastSave = 0L
    private var speedI = 2
    private var fitI = 0
    private var volAcc = 0f
    private val pendingSubs = mutableListOf<String>()
    private val speeds = floatArrayOf(0.5f, 0.75f, 1f, 1.25f, 1.5f, 2f)
    private val fits = arrayOf(
        MediaPlayer.ScaleType.SURFACE_BEST_FIT to "Fit",
        MediaPlayer.ScaleType.SURFACE_FIT_SCREEN to "Crop",
        MediaPlayer.ScaleType.SURFACE_FILL to "Stretch",
        MediaPlayer.ScaleType.SURFACE_16_9 to "16:9",
        MediaPlayer.ScaleType.SURFACE_4_3 to "4:3",
        MediaPlayer.ScaleType.SURFACE_ORIGINAL to "100%")

    private val hideHud = Runnable { if (!locked && mp.isPlaying) setHud(false) }
    private val hideHint = Runnable { hint.visibility = View.GONE }
    private val hideUnlock = Runnable { unlockBtn.visibility = View.GONE }

    private val pickSub = registerForActivityResult(ActivityResultContracts.OpenDocument()) { u ->
        if (u != null) loadSubFile(u)
    }

    // ---------- small helpers ----------
    private fun dp(v: Int) = (v * resources.displayMetrics.density).toInt()
    private fun enc(s: String) = URLEncoder.encode(s, "UTF-8")
    private fun fmt(ms: Long): String {
        val s = (if (ms < 0) 0 else ms) / 1000
        return if (s >= 3600) "%d:%02d:%02d".format(s / 3600, s / 60 % 60, s % 60) else "%d:%02d".format(s / 60, s % 60)
    }
    private fun label(l: Lib) = if (l.kind == "episode") l.group + " " + l.title else l.title
    private fun sha(k: String) = MessageDigest.getInstance("SHA-1").digest(k.toByteArray())
        .take(8).joinToString("") { "%02x".format(it) }

    private fun http(method: String, path: String, body: String? = null): Pair<Int, String> {
        val c = URL(if (path.startsWith("http")) path else base + path).openConnection() as HttpURLConnection
        return try {
            c.requestMethod = method; c.connectTimeout = 4000; c.readTimeout = 8000
            if (body != null) {
                c.doOutput = true
                c.setRequestProperty("Content-Type", "application/json")
                c.outputStream.use { it.write(body.toByteArray()) }
            }
            val code = c.responseCode
            val txt = (if (code < 400) c.inputStream else c.errorStream)?.bufferedReader()?.use { it.readText() } ?: ""
            Pair(code, txt)
        } catch (e: Exception) { Pair(0, "") } finally { c.disconnect() }
    }

    private fun tv(t: String, size: Float) = TextView(this).apply { text = t; setTextColor(Color.WHITE); textSize = size }
    private fun btn(t: String, size: Float = 16f, f: () -> Unit) = tv(t, size).apply {
        gravity = Gravity.CENTER
        setPadding(dp(12), dp(8), dp(12), dp(8))
        setOnClickListener { f() }
    }

    // ---------- UI ----------
    // A round-less icon drawn from an SVG path (and an optional small label such as "10").
    private inner class Ic(private var d: String, private val txt: String? = null) : View(this@PlayerActivity) {
        private var path: Path = PathParser.createPathFromPathData(d)
        private val p = Paint(Paint.ANTI_ALIAS_FLAG).apply { color = Color.WHITE }
        private val tp = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            color = Color.WHITE; textAlign = Paint.Align.CENTER; isFakeBoldText = true
        }
        var fill = 0.56f
        fun set(nd: String) { d = nd; path = PathParser.createPathFromPathData(nd); invalidate() }
        override fun onDraw(c: Canvas) {
            val s = minOf(width, height) * fill / 24f
            c.save()
            c.translate((width - 24 * s) / 2f, (height - 24 * s) / 2f)
            c.scale(s, s)
            c.drawPath(path, p)
            c.restore()
            if (txt != null) {
                tp.textSize = 24 * s * 0.3f
                c.drawText(txt, width / 2f, height / 2f + s + tp.textSize * 0.35f, tp)
            }
        }
    }

    private fun buildUi() {
        val M = ViewGroup.LayoutParams.MATCH_PARENT
        val W = ViewGroup.LayoutParams.WRAP_CONTENT

        fun ib(d: String, txt: String? = null, round: Boolean = false, f: () -> Unit): Ic = Ic(d, txt).apply {
            if (round) background = GradientDrawable().apply { shape = GradientDrawable.OVAL; setColor(0x66000000) }
            setOnClickListener { f(); if (!locked) setHud(true) }
        }
        fun lp(s: Int, m: Int = 0) = LinearLayout.LayoutParams(dp(s), dp(s)).apply { setMargins(dp(m), 0, dp(m), 0) }
        fun mlp() = LinearLayout.LayoutParams(W, W).apply { setMargins(0, 0, dp(8), 0) }
        fun chip(t: String, f: () -> Unit) = TextView(this).apply {
            text = t; setTextColor(Color.WHITE); textSize = 13f; gravity = Gravity.CENTER
            setPadding(dp(14), dp(9), dp(14), dp(9))
            background = GradientDrawable().apply { cornerRadius = dp(18).toFloat(); setColor(0xFF2B2B2B.toInt()) }
            setOnClickListener { f(); if (!locked) setHud(true) }
        }

        root = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        stage = FrameLayout(this).apply { setBackgroundColor(Color.BLACK) }
        // VLC swaps width and height when the video box is wider than tall while the phone is in portrait.
        // It reads the orientation from the Context the layout is built with, so build the layout with a
        // landscape-configured context: no swap, the picture fills the full box width.
        val landCfg = android.content.res.Configuration(resources.configuration).apply {
            orientation = android.content.res.Configuration.ORIENTATION_LANDSCAPE
        }
        val landCtx = ContextThemeWrapper(this, 0).also { it.applyOverrideConfiguration(landCfg) }
        video = VLCVideoLayout(landCtx)
        stage.addView(video, FrameLayout.LayoutParams(M, M))

        // ----- top bar: real back arrow, title, tools, lock -----
        titleView = object : TextView(this@PlayerActivity) {
            override fun setText(t: CharSequence?, type: TextView.BufferType?) {
                super.setText(t, type)
                panelTitle?.text = t
            }
        }.apply { setTextColor(Color.WHITE); textSize = 15f; maxLines = 1; ellipsize = TextUtils.TruncateAt.END }
        topTools = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL; gravity = Gravity.CENTER_VERTICAL }
        lockBtn = ib(I_UNLOCK) { lock(true) }
        topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = GradientDrawable(GradientDrawable.Orientation.TOP_BOTTOM, intArrayOf(0xCC000000.toInt(), 0))
            addView(ib(I_BACK) { backAction() }, lp(44))
            addView(titleView, LinearLayout.LayoutParams(0, W, 1f).apply { setMargins(dp(6), 0, dp(6), 0) })
            addView(topTools, LinearLayout.LayoutParams(W, W))
            addView(lockBtn, lp(44))
        }
        stage.addView(topBar, FrameLayout.LayoutParams(M, W, Gravity.TOP))

        // ----- centre controls -----
        playBtn = ib(I_PLAY, null, true) { if (mp.isPlaying) mp.pause() else mp.play() }.apply { fill = 0.6f }
        cPrev = ib(I_PREV, null, true) { prevItem() }
        cNext = ib(I_NEXT, null, true) { nextItem() }
        cPrev.visibility = View.GONE   // shown only for series
        cNext.visibility = View.GONE
        centerRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL; gravity = Gravity.CENTER
            addView(cPrev, lp(46, 5))
            addView(ib(I_REPLAY, "10", true) { skip(-10_000) }, lp(50, 5))
            addView(playBtn, lp(64, 5))
            addView(ib(I_FWD, "10", true) { skip(10_000) }, lp(50, 5))
            addView(cNext, lp(46, 5))
        }
        stage.addView(centerRow, FrameLayout.LayoutParams(W, W, Gravity.CENTER))

        // ----- bottom bar: time, seek, duration, fullscreen -----
        timeView = tv("0:00", 12f)
        durView = tv("0:00", 12f)
        seek = SeekBar(this).apply {
            max = 1000
            val blue = android.content.res.ColorStateList.valueOf(0xFF00A4DC.toInt())
            progressTintList = blue
            thumbTintList = blue
            setOnSeekBarChangeListener(object : SeekBar.OnSeekBarChangeListener {
                override fun onProgressChanged(s: SeekBar?, p: Int, fromUser: Boolean) {
                    if (fromUser) timeView.text = fmt(mp.length * p / 1000)
                }
                override fun onStartTrackingTouch(s: SeekBar?) { dragging = true }
                override fun onStopTrackingTouch(s: SeekBar?) {
                    dragging = false
                    val len = mp.length
                    if (len > 0) mp.setTime(len * (s?.progress ?: 0) / 1000)
                }
            })
        }
        fsBtn = ib(I_FS) { setFull(!fullscreen) }
        bottomBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL; gravity = Gravity.CENTER_VERTICAL
            background = GradientDrawable(GradientDrawable.Orientation.BOTTOM_TOP, intArrayOf(0xCC000000.toInt(), 0))
            addView(timeView)
            addView(seek, LinearLayout.LayoutParams(0, W, 1f))
            addView(durView)
            addView(fsBtn, lp(44))
        }
        stage.addView(bottomBar, FrameLayout.LayoutParams(M, W, Gravity.BOTTOM))

        hint = tv("", 18f).apply {
            background = GradientDrawable().apply { cornerRadius = dp(10).toFloat(); setColor(0xCC000000.toInt()) }
            setPadding(dp(16), dp(8), dp(16), dp(8))
            visibility = View.GONE
        }
        stage.addView(hint, FrameLayout.LayoutParams(W, W, Gravity.CENTER))

        // big closed-lock button shown when the screen is locked and you tap it
        unlockBtn = Ic(I_LOCK).apply {
            fill = 0.5f
            background = GradientDrawable().apply { shape = GradientDrawable.OVAL; setColor(0xCC00A4DC.toInt()) }
            visibility = View.GONE
            setOnClickListener { lock(false) }
        }
        stage.addView(unlockBtn, FrameLayout.LayoutParams(dp(76), dp(76), Gravity.CENTER))

        // ----- panel under the small video -----
        val pt = tv("", 19f).apply { paint.isFakeBoldText = true; maxLines = 3; ellipsize = TextUtils.TruncateAt.END }
        panelTitle = pt
        fun tool(d: String, f: () -> Unit): Ic = Ic(d).apply {
            fill = 0.52f
            background = GradientDrawable().apply { shape = GradientDrawable.OVAL; setColor(0xFF2B2B2B.toInt()) }
            setOnClickListener { f(); if (!locked) setHud(true) }
        }
        ccChip = tool(I_CC) { subMenu() }
        audChip = tool(I_AUDIO) { audioMenu() }
        speedBtn = tool(I_SPEED) { cycleSpeed() }
        fitBtn = View(this)   // fit modes removed: the picture always fits
        chipRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        val scroll = HorizontalScrollView(this).apply { isHorizontalScrollBarEnabled = false; addView(chipRow) }
        navRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            visibility = View.GONE
            addView(chip("Previous") { prevItem() }, mlp())
            addView(chip("Next episode") { nextItem() }, mlp())
        }
        epTitle = tv("Episodes", 15f).apply {
            paint.isFakeBoldText = true; setTextColor(0xFFB0B0B0.toInt()); visibility = View.GONE
        }
        epHolder = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        epScroll = ScrollView(this).apply { visibility = View.GONE; addView(epHolder) }
        panel = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(0xFF101010.toInt())
            setPadding(dp(16), dp(14), dp(16), dp(10))
            addView(pt, LinearLayout.LayoutParams(M, W))
            addView(scroll, LinearLayout.LayoutParams(M, W).apply { topMargin = dp(12) })
            addView(navRow, LinearLayout.LayoutParams(W, W).apply { topMargin = dp(14) })
            addView(epTitle, LinearLayout.LayoutParams(M, W).apply { topMargin = dp(16); bottomMargin = dp(8) })
            addView(epScroll, LinearLayout.LayoutParams(M, 0, 1f))
        }

        root.addView(stage, LinearLayout.LayoutParams(M, dp(220)))
        root.addView(panel, LinearLayout.LayoutParams(M, 0, 1f))

        val gd = GestureDetector(this, object : GestureDetector.SimpleOnGestureListener() {
            override fun onDown(e: MotionEvent): Boolean = true
            override fun onSingleTapConfirmed(e: MotionEvent): Boolean {
                if (locked) flashUnlock() else setHud(topBar.visibility != View.VISIBLE)
                return true
            }
            override fun onDoubleTap(e: MotionEvent): Boolean {
                if (!locked) skip(if (e.x < stage.width / 2) -10_000 else 10_000)
                return true
            }
            override fun onScroll(e1: MotionEvent?, e2: MotionEvent, dx: Float, dy: Float): Boolean {
                if (locked || e1 == null || Math.abs(dy) < Math.abs(dx)) return false
                if (e1.x < stage.width / 2) brightness(dy / stage.height) else volume(dy / stage.height)
                return true
            }
        })
        stage.setOnTouchListener { _, ev -> gd.onTouchEvent(ev); true }
        setContentView(root)
        androidx.core.view.ViewCompat.setOnApplyWindowInsetsListener(root) { _, ins ->
            val b = ins.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            insetTop = b.top
            insetBottom = b.bottom
            padRoot()
            ins
        }
        applyMode()
        setHud(true)
    }

    private fun setHud(show: Boolean) {
        ui.removeCallbacks(hideHud)
        val v = if (show) View.VISIBLE else View.GONE
        topBar.visibility = v; bottomBar.visibility = v; centerRow.visibility = v
        if (show) ui.postDelayed(hideHud, 3500)
    }

    private fun flash(msg: String) {
        hint.text = msg; hint.visibility = View.VISIBLE
        ui.removeCallbacks(hideHint); ui.postDelayed(hideHint, 1200)
    }

    private fun lock(on: Boolean) {
        locked = on
        unlockBtn.visibility = View.GONE
        lockBtn.set(if (on) I_LOCK else I_UNLOCK)
        panel.visibility = if (fullscreen) View.GONE else if (on) View.INVISIBLE else View.VISIBLE
        setHud(!on)
        if (on) flash("Screen locked")
    }

    private fun flashUnlock() {
        unlockBtn.visibility = View.VISIBLE
        ui.removeCallbacks(hideUnlock); ui.postDelayed(hideUnlock, 2500)
    }

    private fun immersive() {
        val c = WindowInsetsControllerCompat(window, window.decorView)
        if (fullscreen) {
            c.hide(WindowInsetsCompat.Type.systemBars())
            c.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
        } else {
            c.show(WindowInsetsCompat.Type.systemBars())
        }
    }

    private fun brightness(d: Float) {
        val lp = window.attributes
        val cur = if (lp.screenBrightness < 0) 0.5f else lp.screenBrightness
        lp.screenBrightness = (cur + d).coerceIn(0.02f, 1f)
        window.attributes = lp
        flash("Brightness " + (lp.screenBrightness * 100).toInt() + "%")
    }

    private fun volume(d: Float) {
        val am = getSystemService(AudioManager::class.java)
        val max = am.getStreamMaxVolume(AudioManager.STREAM_MUSIC)
        volAcc += d * max * 1.5f
        val step = volAcc.toInt()
        if (step != 0) {
            volAcc -= step
            am.setStreamVolume(AudioManager.STREAM_MUSIC,
                (am.getStreamVolume(AudioManager.STREAM_MUSIC) + step).coerceIn(0, max), 0)
        }
        flash("Volume " + am.getStreamVolume(AudioManager.STREAM_MUSIC) * 100 / max + "%")
    }

    private fun skip(ms: Long) {
        val len = mp.length
        if (len <= 0) return
        mp.setTime((mp.time + ms).coerceIn(0L, maxOf(0L, len - 1000)))
        flash(if (ms > 0) "+" + ms / 1000 + " s" else "" + ms / 1000 + " s")
    }

    private fun cycleSpeed() {
        speedI = (speedI + 1) % speeds.size
        mp.setRate(speeds[speedI])
        flash("Speed " + speeds[speedI].toString().removeSuffix(".0") + "x")
    }

    private fun cycleFit() {
        fitI = (fitI + 1) % fits.size
        applyScale()
        flash(fits[fitI].second)
    }

    private fun setFull(on: Boolean) {
        fullscreen = on
        applyMode()
        setHud(true)
    }

    // Back arrow / Back key: fullscreen -> small screen, small screen -> leave the player.
    private fun backAction() {
        if (locked) flashUnlock() else if (fullscreen) setFull(false) else finish()
    }

    // Small mode: portrait, video on top sized to its own shape, panel below. Fullscreen: landscape, video fills the screen.
    @Suppress("DEPRECATION")
    private fun applyMode() {
        val M = ViewGroup.LayoutParams.MATCH_PARENT
        val short = minOf(resources.displayMetrics.widthPixels, resources.displayMetrics.heightPixels)
        stage.layoutParams = LinearLayout.LayoutParams(M, if (fullscreen) M else if (boxH > 0) boxH else short * 9 / 16)
        panel.visibility = if (fullscreen) View.GONE else if (locked) View.INVISIBLE else View.VISIBLE
        // small screen: the bars around the black video box use the same gray as the panel below it
        val bg = if (fullscreen) Color.BLACK else 0xFF101010.toInt()
        root.setBackgroundColor(bg)
        padRoot()
        WindowCompat.setDecorFitsSystemWindows(window, !fullscreen)
        window.statusBarColor = bg
        window.navigationBarColor = bg
        val px = dp(if (fullscreen) 28 else 8)
        topBar.setPadding(px, dp(if (fullscreen) 6 else 10), px, dp(18))
        // small screen: the full title is shown under the video, so the bar keeps only back and lock
        titleView.visibility = if (fullscreen) View.VISIBLE else View.INVISIBLE
        bottomBar.setPadding(px, dp(18), px, dp(6))
        // the same four icons live in the panel (small) or in the top bar (fullscreen)
        val dock: LinearLayout = if (fullscreen) topTools else chipRow
        for (v in listOf<View>(ccChip, audChip, speedBtn)) {
            (v.parent as? ViewGroup)?.removeView(v)
            dock.addView(v, LinearLayout.LayoutParams(dp(40), dp(40)).apply { setMargins(dp(4), 0, dp(4), 0) })
        }
        fsBtn.set(if (fullscreen) I_FS_EXIT else I_FS)
        requestedOrientation = if (fullscreen) android.content.pm.ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
        else android.content.pm.ActivityInfo.SCREEN_ORIENTATION_PORTRAIT
        immersive()
        // after any size change, tell VLC to re-fit the picture to the new box
        if (::mp.isInitialized) video.post { applyScale() }
    }

    // Small box: fill it completely (crop-to-fill, which is lossless because the box matches the video's shape).
    // Fullscreen, or when you picked another fit mode: use that mode.
    private fun applyScale() {
        if (!::mp.isInitialized) return
        mp.setVideoScale(MediaPlayer.ScaleType.SURFACE_BEST_FIT)   // always the whole picture, nothing cropped or stretched
    }

    // Make the small box match the video's own shape so the picture fills it with no black bars.
    // The small box is always full width and 16:9 (set in applyMode), like the MovieBox app. Nothing to adjust per video.
    private fun fitBox() { }

    // ---------- menus ----------
    private fun showMenu(titleText: String, names: List<String>, acts: List<() -> Unit>) {
        AlertDialog.Builder(this).setTitle(titleText)
            .setItems(names.toTypedArray()) { _, w -> acts[w]() }
            .setOnDismissListener { immersive() }.show()
    }

    private fun subMenu() {
        val names = ArrayList<String>()
        val acts = ArrayList<() -> Unit>()
        val cur = mp.spuTrack
        mp.spuTracks?.forEach { t ->
            val id = t.id
            names.add((if (id == cur) "✓ " else "") + (if (id == -1) "Subtitles off" else t.name))
            acts.add { mp.setSpuTrack(id); subsOn = id != -1; subsTouched = true }
        }
        names.add("Delay −0.5 s   (now " + "%+.1f".format(Locale.US, subOffset + subAdj) + " s)"); acts.add { shiftSub(-0.5) }
        names.add("Delay +0.5 s"); acts.add { shiftSub(0.5) }
        names.add("Find / reload subtitles"); acts.add { retrySubs() }
        names.add("Load subtitle file…"); acts.add { pickSub.launch(arrayOf("*/*")) }
        showMenu("Subtitles", names, acts)
    }

    private fun audioMenu() {
        val names = ArrayList<String>()
        val acts = ArrayList<() -> Unit>()
        val cur = mp.audioTrack
        mp.audioTracks?.forEach { t ->
            val id = t.id
            names.add((if (id == cur) "✓ " else "") + t.name)
            acts.add { mp.setAudioTrack(id) }
        }
        if (names.isEmpty()) { flash("No audio tracks"); return }
        showMenu("Audio", names, acts)
    }

    private fun shiftSub(d: Double) {
        subAdj += d
        subsTouched = true
        mp.setSpuDelay((subAdj * 1_000_000).toLong())
        flash("Subtitle delay " + "%+.1f".format(Locale.US, subOffset + subAdj) + " s")
    }

    private fun retrySubs() {
        subsOn = true; subsTouched = true
        val g = gen
        val k = srv ?: run { flash("Nothing to search for"); return }
        flash("Searching subtitles…")
        io.execute { persistSubSync(); findSubs(g, k) }
    }

    private fun loadSubFile(u: Uri) {
        io.execute {
            try {
                val name = (u.lastPathSegment ?: "sub.srt").substringAfterLast('/')
                val ext = name.substringAfterLast('.', "srt").lowercase().take(4)
                val f = File(cacheDir, "extsub-" + System.currentTimeMillis() + "." + ext)
                contentResolver.openInputStream(u)?.use { i -> f.outputStream().use { o -> i.copyTo(o) } }
                ui.post { mp.addSlave(IMedia.Slave.Type.Subtitle, Uri.fromFile(f), true); flash("Subtitle loaded") }
            } catch (e: Exception) { ui.post { flash("Could not load that file") } }
        }
    }

    // ---------- playlist ----------
    private fun neighbor(d: Int): Lib? {
        val c = list.getOrNull(idx) ?: return null
        if (c.kind != "episode") return null
        val n = list.getOrNull(idx + d) ?: return null
        return if (n.kind == "episode" && n.group == c.group) n else null
    }

    // MovieBox: index of the next/previous available episode tile, or -1
    private fun stepOnline(d: Int): Int {
        if (oCur < 0) return -1
        var i = oCur + d
        while (i in oEps.indices) { if (!oEps[i].off) return i; i += d }
        return -1
    }

    private fun playLib(l: Lib) {
        handle(Intent().putExtra("url", "/api/video/" + l.id + "/stream").putExtra("title", label(l)))
    }

    private fun prevItem() {
        val n = neighbor(-1)
        if (n != null) { playLib(n); return }
        val p = stepOnline(-1)
        if (p >= 0) { flash("Loading episode…"); Link.pick?.invoke(p) } else mp.setTime(0)
    }

    private fun nextItem() {
        val n = neighbor(1)
        if (n != null) { playLib(n); return }
        val p = stepOnline(1)
        if (p >= 0) { flash("Loading episode…"); Link.pick?.invoke(p) } else flash("No next episode")
    }

    // One row of the episode list under the small video.
    private fun epRow(name: String, tag: String, f: () -> Unit): View = LinearLayout(this).apply {
        orientation = LinearLayout.HORIZONTAL
        gravity = Gravity.CENTER_VERTICAL
        setPadding(dp(14), dp(12), dp(14), dp(12))
        background = GradientDrawable().apply {
            cornerRadius = dp(10).toFloat()
            setColor(if (tag == "Playing") 0xFF14323F.toInt() else 0xFF1C1C1C.toInt())
        }
        addView(tv(name, 15f).apply {
            maxLines = 1; ellipsize = TextUtils.TruncateAt.END
            if (tag == "Playing") setTextColor(0xFF00A4DC.toInt())
        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        if (tag.isNotEmpty()) addView(tv(tag, 12f).apply { setTextColor(0xFF9AA0A6.toInt()) })
        layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            .apply { bottomMargin = dp(6) }
        setOnClickListener { if (tag != "Playing") f() }
    }

    // Series only: previous/next buttons and the list of other episodes. Movies show none of it.
    private fun refreshPanel() {
        epHolder.removeAllViews()
        val cur = list.getOrNull(idx)
        val libSeries = cur != null && cur.kind == "episode"
        val online = oEps.size > 1 && oCur >= 0
        val vis = if (libSeries || online) View.VISIBLE else View.GONE
        navRow.visibility = vis; epTitle.visibility = vis; epScroll.visibility = vis
        cPrev.visibility = vis; cNext.visibility = vis
        if (libSeries && cur != null) {
            epTitle.text = cur.group + " · Episodes"
            list.forEachIndexed { i, l ->
                if (l.kind == "episode" && l.group == cur.group) {
                    epHolder.addView(epRow(l.title.ifBlank { label(l) },
                        if (i == idx) "Playing" else if (i == idx + 1) "Up next" else "") { playLib(l) })
                }
            }
        } else if (online) {
            epTitle.text = "Episodes"
            val up = stepOnline(1)
            oEps.forEachIndexed { i, e ->
                if (!e.off) epHolder.addView(epRow("Episode " + e.label,
                    if (i == oCur) "Playing" else if (i == up) "Up next" else "") { flash("Loading episode…"); Link.pick?.invoke(i) })
            }
        }
    }

    // ---------- lifecycle ----------
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        requestedOrientation = android.content.pm.ActivityInfo.SCREEN_ORIENTATION_PORTRAIT
        buildUi()
        vlc = LibVLC(this, arrayListOf("--audio-time-stretch"))
        mp = MediaPlayer(vlc)
        mp.attachViews(video, null, true, false)
        // VLC must always know the real size of the box, or it draws the picture small inside it
        video.addOnLayoutChangeListener { _, l, t, r, b, ol, ot, orr, ob ->
            val w = r - l
            val h = b - t
            if (w > 0 && h > 0 && (w != orr - ol || h != ob - ot)) {
                video.post {
                    if (!gone) {
                        mp.vlcVout.setWindowSize(w, h)
                        applyScale()
                    }
                }
            }
        }
        mp.setEventListener(object : MediaPlayer.EventListener {
            override fun onEvent(event: MediaPlayer.Event) { if (!gone) onVlc(event) }
        })
        onBackPressedDispatcher.addCallback(this) { backAction() }
        immersive()
        handle(intent)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) immersive()
    }

    private var detached = false
    private var leaveAt = 0L

    override fun onStop() {
        super.onStop()
        if (gone) return
        saveProgress(false); persistSub()
        if (started) {
            leaveAt = mp.time
            mp.stop()
            mp.detachViews()      // the old surface is dead once the app is in the background
            detached = true
        } else {
            mp.pause()
        }
    }

    override fun onStart() {
        super.onStart()
        if (!detached || gone) return
        detached = false
        mp.attachViews(video, null, true, false)   // fresh surface for the picture
        video.post {
            if (gone) return@post
            val u = curUri ?: return@post
            mp.vlcVout.setWindowSize(video.width, video.height)
            started = false; resumed = false
            resumeAt = if (leaveAt > 5000) leaveAt else 0L
            pendingSubs.clear(); pendingSubs.addAll(subUrls)
            open(u, true)
        }
    }

    override fun onDestroy() {
        gone = true
        saveProgress(false)
        persistSub()
        ui.removeCallbacksAndMessages(null)
        mp.setEventListener(null)
        mp.stop(); mp.detachViews(); mp.release(); vlc.release()
        pfd?.close()
        io.shutdown()
        super.onDestroy()
    }

    // ---------- start a file ----------
    private fun handle(i: Intent) {
        gen++
        started = false; resumed = false; resumeAt = 0; subAdj = 0.0
        subsTouched = false; subsOn = true; subOffset = 0.0; subScale = 1.0
        pendingSubs.clear()
        mp.setSpuDelay(0)
        pfd?.close(); pfd = null

        oEps = emptyList(); oCur = -1
        val ej = i.getStringExtra("eps") ?: ""
        if (ej.isNotEmpty()) {
            try {
                val o = JSONObject(ej)
                val a = o.getJSONArray("items")
                oEps = (0 until a.length()).map { n -> val x = a.getJSONObject(n); OEp(x.optString("n"), x.optBoolean("off")) }
                oCur = o.optInt("cur", -1)
            } catch (e: Exception) { oEps = emptyList(); oCur = -1 }
        }
        val extra = i.getStringExtra("url")
        val data = i.data
        val uri: Uri
        var sub = ""
        var key: String? = null
        if (extra != null && extra.startsWith("/")) {
            uri = Uri.parse(base + extra)
            title = i.getStringExtra("title") ?: ""
            sub = i.getStringExtra("sub") ?: ""
            val m = Regex("^/api/video/([0-9a-f]+)/stream").find(uri.path ?: "")
            key = if (m != null) "/api/video/" + m.groupValues[1] + "/stream"
            else if (uri.path == "/api/files/download") uri.getQueryParameter("path") else null
        } else if (data != null) {
            uri = data
            title = data.lastPathSegment?.substringAfterLast('/') ?: ""
            if (data.scheme == "file") key = data.path
        } else { finish(); return }

        srv = key; libId = null; list = emptyList(); idx = -1
        titleView.text = title
        refreshPanel()
        open(uri)
        val g = gen
        io.execute { prepare(g, sub) }
    }

    private var curUri: Uri? = null
    private val subUrls = mutableListOf<String>()   // subtitles added this session, re-added after returning

    private fun open(uri: Uri, reopen: Boolean = false) {
        curUri = uri
        if (!reopen) subUrls.clear() else { pfd?.close(); pfd = null }
        val media = if (uri.scheme == "content") {
            pfd = contentResolver.openFileDescriptor(uri, "r")
            Media(vlc, pfd!!.fileDescriptor)
        } else Media(vlc, uri)
        media.setHWDecoderEnabled(true, false)
        media.addOption(":network-caching=1200")
        mp.media = media
        media.release()
        mp.play()
    }

    private fun prepare(g: Int, sub: String) {
        loadLibrary()
        if (g != gen) return
        val k = srv
        if (k != null) {
            val j = try { JSONObject(http("GET", "/api/resume-for?path=" + enc(k)).second) } catch (e: Exception) { null }
            if (j != null && j.optBoolean("found")) {
                val t = j.optDouble("t", 0.0); val d = j.optDouble("d", 0.0)
                if (t > 5 && t < d - 20) { resumeAt = (t * 1000).toLong(); ui.post { applyResume() } }
            }
        }
        ui.post { if (g == gen) { titleView.text = title; refreshPanel() } }
        if (sub.startsWith("/")) { ui.post { if (g == gen) addSub(base + sub + "&f=.vtt") }; return }
        if (k != null && subsOn) findSubs(g, k)
    }

    private fun loadLibrary() {
        val k = srv ?: return
        val arr = try { JSONObject(http("GET", "/api/library").second).getJSONArray("videos") } catch (e: Exception) { return }
        val want = Regex("^/api/video/([0-9a-f]+)/stream").find(k)?.groupValues?.get(1) ?: sha(k)
        val out = ArrayList<Lib>(arr.length())
        var found = -1
        for (n in 0 until arr.length()) {
            val o = arr.getJSONObject(n)
            val l = Lib(o.getString("id"), o.optString("kind"), o.optString("group"), o.optString("title"))
            if (l.id == want) {
                found = n
                val p = o.optJSONObject("subPrefs")
                if (p != null) {
                    subOffset = p.optDouble("offset", 0.0)
                    subScale = p.optDouble("scale", 1.0)
                    subsOn = p.optBoolean("on", true)
                }
            }
            out.add(l)
        }
        if (found >= 0) {
            list = out; idx = found
            libId = out[found].id
            srv = "/api/video/" + out[found].id + "/stream"
            title = label(out[found])
        }
    }

    // ---------- subtitles from the server ----------
    private fun findSubs(g: Int, k: String) {
        http("GET", "/api/subtitle-options-for?path=" + enc(k))   // makes the server start a download if it has none
        val id = libId
        val url = if (id != null) "/api/video/$id/subtitle.srt" else "/api/subtitle-for?path=" + enc(k) + "&f=.srt"
        repeat(30) {
            if (g != gen || gone) return
            if (http("GET", url).first == 200) { ui.post { if (g == gen) addSub(base + url) }; return }
            Thread.sleep(4000)
        }
    }

    private fun addSub(url: String) {
        if (!subUrls.contains(url)) subUrls.add(url)
        if (!started) { pendingSubs.add(url); return }
        mp.addSlave(IMedia.Slave.Type.Subtitle, Uri.parse(url), true)
    }

    // ---------- events, resume, progress ----------
    private fun onVlc(e: MediaPlayer.Event) {
        when (e.type) {
            MediaPlayer.Event.Playing -> {
                playBtn.set(I_PAUSE)
                if (!started) {
                    started = true
                    pendingSubs.forEach { mp.addSlave(IMedia.Slave.Type.Subtitle, Uri.parse(it), true) }
                    pendingSubs.clear()
                }
                applyResume()
            }
            MediaPlayer.Event.Paused -> { playBtn.set(I_PLAY); setHud(true); saveProgress(false) }
            MediaPlayer.Event.LengthChanged -> applyResume()
            MediaPlayer.Event.TimeChanged -> tick()
            MediaPlayer.Event.Vout -> fitBox()
            MediaPlayer.Event.EndReached -> onEnd()
            MediaPlayer.Event.EncounteredError -> { flash("This file could not be played"); setHud(true) }
        }
    }

    private fun applyResume() {
        if (resumed || resumeAt <= 0 || !started || mp.length <= 0) return
        resumed = true
        mp.setTime(resumeAt)
        flash("Resumed at " + fmt(resumeAt))
    }

    private fun tick() {
        fitBox()
        applyResume()
        val len = mp.length
        val t = mp.time
        if (len > 0 && !dragging) seek.progress = (t * 1000 / len).toInt()
        timeView.text = fmt(t); durView.text = fmt(len)
        val now = SystemClock.elapsedRealtime()
        if (now - lastSave > 5000) { lastSave = now; saveProgress(false) }
    }

    private fun saveProgress(end: Boolean) {
        val k = srv ?: return
        if (!started || (resumeAt > 0 && !resumed)) return   // never overwrite the saved spot with 0
        val len = mp.length
        if (len <= 0) return
        val t = if (end) len else mp.time
        if (t < 0) return
        val q = String.format(Locale.US, "/api/progress-for?path=%s&t=%.1f&d=%.1f", enc(k), t / 1000.0, len / 1000.0)
        io.execute { http("GET", q) }
    }

    private fun onEnd() {
        saveProgress(true)
        val n = neighbor(1)
        if (n != null) { playLib(n); return }
        val p = stepOnline(1)
        if (p >= 0) { flash("Loading next episode…"); Link.pick?.invoke(p) } else finish()
    }

    private fun persistSubSync() {
        val id = libId ?: return
        if (!subsTouched) return
        val body = JSONObject().put("offset", subOffset + subAdj).put("scale", subScale).put("on", subsOn).toString()
        http("PUT", "/api/video/$id/subprefs", body)
    }

    private fun persistSub() {
        if (libId == null || !subsTouched) return
        io.execute { persistSubSync() }
    }
}