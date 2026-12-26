package com.ignitius.tvplayer

import android.app.*
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import java.io.File
import java.net.Inet4Address
import java.net.NetworkInterface

fun lanIp(): String = try {
    NetworkInterface.getNetworkInterfaces().toList().flatMap { it.inetAddresses.toList() }
        .firstOrNull { !it.isLoopbackAddress && it is Inet4Address }?.hostAddress ?: "127.0.0.1"
} catch (e: Exception) { "127.0.0.1" }

class TvServerService : Service() {
    @Volatile private var proc: Process? = null
    @Volatile private var stopping = false
    private var worker: Thread? = null
    private var wake: PowerManager.WakeLock? = null
    private var wifi: WifiManager.WifiLock? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == "stop") { stopping = true; stopSelf(); return START_NOT_STICKY }

        val nm = getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel("server", "TV Player server", NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        val stop = PendingIntent.getService(this, 1,
            Intent(this, TvServerService::class.java).setAction("stop"), PendingIntent.FLAG_IMMUTABLE)
        val n = NotificationCompat.Builder(this, "server")
            .setSmallIcon(android.R.drawable.ic_media_play)
            .setContentTitle("TV Player server running")
            .setContentText("http://" + lanIp() + ":8032")
            .setContentIntent(open).setOngoing(true)
            .addAction(0, "Stop server", stop).build()
        if (Build.VERSION.SDK_INT >= 34) startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        else startForeground(1, n)

        if (wake == null) {
            wake = getSystemService(PowerManager::class.java)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "tvp:server").apply { setReferenceCounted(false); acquire() }
            @Suppress("DEPRECATION")
            wifi = applicationContext.getSystemService(WifiManager::class.java)
                .createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "tvp:wifi").apply { setReferenceCounted(false); acquire() }
        }
        if (worker?.isAlive != true) {
            worker = Thread { loop() }.also { it.isDaemon = true; it.start() }
        }
        return START_STICKY
    }

    private fun dns(): String = try {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        cm.getLinkProperties(cm.activeNetwork)?.dnsServers
            ?.filterIsInstance<Inet4Address>()?.joinToString(",") { it.hostAddress ?: "" } ?: ""
    } catch (e: Exception) { "" }

    private fun loop() {
        val bin = File(applicationInfo.nativeLibraryDir, "libtvserver.so")
        while (!stopping) {
            try {
                // Everything the server remembers lives in the Movies folder, so it survives an uninstall.
                val keep = File("/storage/emulated/0/Movies/TVPlayer/.tvplayer")
                val pb = ProcessBuilder(bin.absolutePath,
                    "-config", File(keep, "config.json").absolutePath,
                    "-state", File(keep, "state.json").absolutePath)
                val env = pb.environment()
                env["HOME"] = filesDir.absolutePath
                env["TMPDIR"] = cacheDir.absolutePath
                env["TVPLAYER_FILES_ROOT"] = "/storage"
                env["TVP_VIDEO_DIR"] = "/storage/emulated/0/Movies/TVPlayer"
                env["TVP_BIN_DIR"] = applicationInfo.nativeLibraryDir
                env["TVP_DNS"] = dns()
                pb.redirectErrorStream(true)
                pb.redirectOutput(File(filesDir, "server.log"))
                val p = pb.start()
                proc = p
                p.waitFor()
            } catch (e: Exception) { /* retry below */ }
            if (!stopping) Thread.sleep(2000)
        }
    }

    override fun onDestroy() {
        stopping = true
        proc?.destroy()
        wake?.release()
        wifi?.release()
        super.onDestroy()
    }
}