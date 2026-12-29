package dev.tailcateasy.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.Uri
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Persistent ForegroundService hosting the pure-Go Easy Tailcat engine
 * (`libtailcat_easy.so`). Because this runs as a `specialUse` foreground
 * service rather than a `VpnService`, Android's VPN slot stays completely free
 * when using Server mode, Exit Node provider, or Port Forwarding.
 */
class EasyTailcatService : Service() {

    companion object {
        private const val TAG = "EasyTailcatService"
        private const val CHANNEL_ID = "easy_tailcat_engine_quiet"
        private const val NOTIFICATION_ID = 1001

        const val ACTION_START = "dev.tailcateasy.app.action.START_ENGINE"
        const val ACTION_STOP = "dev.tailcateasy.app.action.STOP_ENGINE"
        const val ACTION_REFRESH_NOTIFICATION = "dev.tailcateasy.app.action.REFRESH_NOTIF"
        const val ACTION_SYNC_BACKGROUND_SETTINGS = "dev.tailcateasy.app.action.SYNC_BG"

        fun start(context: Context) {
            val intent = Intent(context, EasyTailcatService::class.java).setAction(ACTION_START)
            ContextCompat.startForegroundService(context, intent)
        }

        fun stop(context: Context) {
            val intent = Intent(context, EasyTailcatService::class.java).setAction(ACTION_STOP)
            runCatching { context.startService(intent) }
        }

        fun refreshNotification(context: Context) {
            if (!EngineState.engineRunning) return
            val intent = Intent(context, EasyTailcatService::class.java)
                .setAction(ACTION_REFRESH_NOTIFICATION)
            runCatching { context.startService(intent) }
        }

        fun syncBackgroundSettings(context: Context) {
            if (!EngineState.engineRunning) return
            val intent = Intent(context, EasyTailcatService::class.java)
                .setAction(ACTION_SYNC_BACKGROUND_SETTINGS)
            runCatching { context.startService(intent) }
        }
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private val worker = Executors.newSingleThreadExecutor { r ->
        Thread(r, "easy-tailcat-svc").apply { isDaemon = true }
    }
    private val dnsExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "easy-tailcat-dns").apply { isDaemon = true }
    }

    private val stopping = AtomicBoolean(false)
    private val lifecycleGen = AtomicLong(0)
    private val processLock = Any()
    private val wakeLockMutex = Any()

    @Volatile
    private var latestStartId: Int = 0

    @Volatile
    private var engineProcess: Process? = null

    @Volatile
    private var consecutiveFastFailures = 0

    @Volatile
    private var lastNetworkHandle: Long = -1L

    @Volatile
    private var networkWasLost: Boolean = false

    private var wakeLock: PowerManager.WakeLock? = null
    private var wifiLock: WifiManager.WifiLock? = null
    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    private fun submitWorker(allowWhileStopping: Boolean = false, task: () -> Unit): Boolean {
        if ((!allowWhileStopping && stopping.get()) || worker.isShutdown) {
            return false
        }
        return try {
            worker.execute(task)
            true
        } catch (_: RejectedExecutionException) {
            false
        }
    }

    private fun submitDns(task: () -> Unit) {
        if (stopping.get() || dnsExecutor.isShutdown) {
            return
        }
        try {
            dnsExecutor.execute(task)
        } catch (_: RejectedExecutionException) {
            // Service is tearing down; ignore late network callback.
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureNotificationChannel()
        registerNetworkDnsMonitor()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        latestStartId = startId
        when (intent?.action) {
            ACTION_STOP -> {
                val gen = lifecycleGen.incrementAndGet()
                shutdownAndStop(gen, startId)
                return START_NOT_STICKY
            }
            ACTION_REFRESH_NOTIFICATION -> {
                if (stopping.get()) return START_NOT_STICKY
                updateNotification()
                return START_STICKY
            }
            ACTION_SYNC_BACKGROUND_SETTINGS -> {
                if (stopping.get()) return START_NOT_STICKY
                submitWorker { syncWakeLocks() }
                return START_STICKY
            }
            else -> {
                val gen = lifecycleGen.incrementAndGet()
                stopping.set(false)
                if (!promoteToForeground()) {
                    if (lifecycleGen.get() == gen) {
                        stopSelfResult(startId)
                    }
                    return START_NOT_STICKY
                }
                submitWorker {
                    if (stopping.get() || lifecycleGen.get() != gen) return@submitWorker
                    syncWakeLocks()
                    ensureEngineRunning()
                }
                return START_STICKY
            }
        }
    }

    override fun onDestroy() {
        stopping.set(true)
        lifecycleGen.incrementAndGet()
        EasyTailcatVpnService.stop(this)
        unregisterNetworkDnsMonitor()
        releaseWakeLocks()
        val proc = detachEngineProcess()
        EngineState.clear()
        worker.shutdownNow()
        dnsExecutor.shutdownNow()
        if (proc != null) {
            // Signal SIGTERM immediately without blocking the main thread, then reap off-thread.
            runCatching { proc.destroy() }
            Thread({
                waitForProcessExitOrForceKill(proc)
            }, "easy-tailcat-shutdown").apply { isDaemon = true }.start()
        }
        super.onDestroy()
    }

    private fun promoteToForeground(): Boolean {
        return runCatching {
            val notification = buildNotification()
            val fgType = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE
            } else {
                0
            }
            ServiceCompat.startForeground(this, NOTIFICATION_ID, notification, fgType)
            true
        }.onFailure { err ->
            Log.e(TAG, "startForeground failed: ${err.message}", err)
        }.getOrDefault(false)
    }

    private fun updateNotification() {
        val nm = getSystemService(NotificationManager::class.java) ?: return
        nm.notify(NOTIFICATION_ID, buildNotification())
    }

    private fun ensureNotificationChannel() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val nm = getSystemService(NotificationManager::class.java) ?: return
        val channel = NotificationChannel(
            CHANNEL_ID,
            getString(R.string.notif_channel_name),
            NotificationManager.IMPORTANCE_MIN
        ).apply {
            description = getString(R.string.notif_channel_desc)
            setShowBadge(false)
            enableLights(false)
            enableVibration(false)
            setSound(null, null)
        }
        nm.createNotificationChannel(channel)
    }

    private fun buildNotification(): Notification {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val openPending = PendingIntent.getActivity(
            this,
            0,
            openIntent,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )

        val stopIntent = Intent(this, EasyTailcatService::class.java).setAction(ACTION_STOP)
        val stopPending = PendingIntent.getService(
            this,
            1,
            stopIntent,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )

        val exitPeer = EngineState.activeVpnPeer
        val body = if (!exitPeer.isNullOrBlank()) {
            getString(R.string.notif_body_exit_vpn, exitPeer)
        } else {
            getString(R.string.notif_body_running)
        }

        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_tailcat)
            .setContentTitle(getString(R.string.notif_title))
            .setContentText(body)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setPriority(NotificationCompat.PRIORITY_MIN)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setContentIntent(openPending)
            .addAction(0, getString(R.string.notif_action_open), openPending)
            .addAction(0, getString(R.string.notif_action_stop), stopPending)
            .build()
    }

    private fun ensureEngineRunning() {
        synchronized(processLock) {
            val current = engineProcess
            if (current != null && isProcessAlive(current)) {
                return
            }
            if (stopping.get()) return
            launchEngineLocked()
        }
    }

    private fun launchEngineLocked() {
        val engineBin = File(applicationInfo.nativeLibraryDir, "libtailcat_easy.so")
        if (!engineBin.exists()) {
            val msg = "Engine binary missing: ${engineBin.absolutePath}"
            Log.e(TAG, msg)
            EngineState.setError(msg)
            return
        }

        val configDir = File(filesDir, "tailcat-easy").apply { mkdirs() }
        val tunSockFile = File(configDir, "tun-control.sock")
        if (tunSockFile.exists()) {
            tunSockFile.delete()
        }

        val deviceName = buildDeviceName()
        val initialDns = collectUnderlyingDnsServers()

        EngineState.markStarting(tunSockFile.absolutePath)

        val cmd = listOf(
            engineBin.absolutePath,
            "--android",
            "--no-open",
            "--config-dir", configDir.absolutePath,
            "--tun-sock", tunSockFile.absolutePath,
            "--listen", "127.0.0.1:0"
        )

        val pb = ProcessBuilder(cmd).directory(configDir)
        pb.environment().apply {
            put("HOME", filesDir.absolutePath)
            put("TMPDIR", cacheDir.absolutePath)
            put("EASY_TAILCAT_ANDROID", "1")
            put("EASY_TAILCAT_PLATFORM", "android")
            put("EASY_TAILCAT_DEVICE_NAME", deviceName)
            if (initialDns.isNotEmpty()) {
                put("EASY_TAILCAT_DNS", initialDns.joinToString(","))
            }
        }

        val startTimeMs = System.currentTimeMillis()
        val proc = try {
            pb.start()
        } catch (t: Throwable) {
            val msg = "Failed to launch engine: ${t.message ?: t.javaClass.simpleName}"
            Log.e(TAG, msg, t)
            EngineState.setError(msg)
            return
        }
        engineProcess = proc

        // Read stdout (ready URL + API token + engine logs)
        Thread({
            try {
                BufferedReader(InputStreamReader(proc.inputStream, Charsets.UTF_8)).use { reader ->
                    var line: String?
                    while (reader.readLine().also { line = it } != null) {
                        handleStdoutLine(line!!)
                    }
                }
            } catch (t: Throwable) {
                if (!stopping.get()) {
                    Log.w(TAG, "stdout reader ended: ${t.message}")
                }
            }
        }, "easy-tailcat-stdout").apply { isDaemon = true }.start()

        // Read stderr
        Thread({
            try {
                BufferedReader(InputStreamReader(proc.errorStream, Charsets.UTF_8)).use { reader ->
                    var line: String?
                    while (reader.readLine().also { line = it } != null) {
                        Log.w(TAG, "[engine] $line")
                    }
                }
            } catch (_: Throwable) {
                // Ignore stream close on shutdown
            }
        }, "easy-tailcat-stderr").apply { isDaemon = true }.start()

        // Watchdog thread for unexpected crashes
        Thread({
            val exitCode = try {
                proc.waitFor()
            } catch (_: InterruptedException) {
                return@Thread
            }
            Log.i(TAG, "Engine exited with code=$exitCode (stopping=${stopping.get()})")
            synchronized(processLock) {
                if (engineProcess === proc) {
                    engineProcess = null
                }
            }
            EasyTailcatVpnService.stop(this)
            if (stopping.get()) {
                return@Thread
            }

            val runtimeMs = System.currentTimeMillis() - startTimeMs
            if (runtimeMs < 5_000) {
                consecutiveFastFailures++
            } else {
                consecutiveFastFailures = 0
            }

            if (consecutiveFastFailures <= 3) {
                Log.w(TAG, "Restarting engine after unexpected exit (attempt $consecutiveFastFailures)")
                try {
                    Thread.sleep(1_500L * consecutiveFastFailures)
                } catch (_: InterruptedException) {
                    return@Thread
                }
                if (!stopping.get()) {
                    submitWorker { ensureEngineRunning() }
                }
            } else {
                EngineState.clear()
                EngineState.setError("Engine stopped unexpectedly (exit code $exitCode)")
            }
        }, "easy-tailcat-watchdog").apply { isDaemon = true }.start()
    }

    private fun handleStdoutLine(rawLine: String) {
        val line = rawLine.trim()
        when {
            line.startsWith("EASY_TAILCAT_READY_URL=") -> {
                val readyUrl = line.removePrefix("EASY_TAILCAT_READY_URL=").trim()
                val uri = Uri.parse(readyUrl)
                val base = "${uri.scheme}://${uri.authority}"
                Log.i(TAG, "Engine ready at $base")
                consecutiveFastFailures = 0
                EngineState.setReadyUrl(readyUrl, base)
                pushDnsToEngineAsync()
            }
            line.startsWith("EASY_TAILCAT_TOKEN=") -> {
                val token = line.removePrefix("EASY_TAILCAT_TOKEN=").trim()
                EngineState.setApiToken(token)
                pushDnsToEngineAsync()
            }
            line.isNotEmpty() -> {
                Log.i(TAG, "[engine] $line")
            }
        }
    }

    private fun shutdownAndStop(gen: Long, startId: Int) {
        stopping.set(true)
        EasyTailcatVpnService.stop(this)
        val finishOnMain = Runnable {
            if (!stopping.get() || lifecycleGen.get() != gen) {
                return@Runnable
            }
            val stopId = if (latestStartId >= startId) latestStartId else startId
            EngineState.clear()
            ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
            stopSelfResult(stopId)
        }
        val scheduled = submitWorker(allowWhileStopping = true) {
            releaseWakeLocks()
            stopEngineProcessSync()
            mainHandler.post(finishOnMain)
        }
        if (!scheduled) {
            releaseWakeLocks()
            val proc = detachEngineProcess()
            if (proc != null) {
                runCatching { proc.destroy() }
                Thread({
                    waitForProcessExitOrForceKill(proc)
                }, "easy-tailcat-shutdown").apply { isDaemon = true }.start()
            }
            finishOnMain.run()
        }
    }

    private fun isKeepAwakeEnabled(): Boolean {
        val stateFile = File(File(filesDir, "tailcat-easy"), "state.json")
        if (!stateFile.isFile) return false
        return runCatching {
            val root = JSONObject(stateFile.readText(Charsets.UTF_8))
            root.optJSONObject("settings")?.optBoolean("keep_awake", false) == true
        }.getOrDefault(false)
    }

    private fun syncWakeLocks() {
        val want = !stopping.get() && isKeepAwakeEnabled()
        synchronized(wakeLockMutex) {
            if (!want) {
                releaseWakeLocksLocked()
                return
            }
            if (wakeLock == null) {
                runCatching {
                    val pm = getSystemService(PowerManager::class.java)
                    val wl = pm?.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "EasyTailcat:Engine")
                    wl?.setReferenceCounted(false)
                    wl?.acquire()
                    wakeLock = wl
                    Log.i(TAG, "Acquired PARTIAL_WAKE_LOCK")
                }.onFailure { err ->
                    Log.w(TAG, "Failed to acquire WakeLock: ${err.message}")
                }
            }
            if (wifiLock == null) {
                runCatching {
                    val wm = applicationContext.getSystemService(WifiManager::class.java)
                    val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                        WifiManager.WIFI_MODE_FULL_LOW_LATENCY
                    } else {
                        @Suppress("DEPRECATION")
                        WifiManager.WIFI_MODE_FULL_HIGH_PERF
                    }
                    val lock = wm?.createWifiLock(mode, "EasyTailcat:Wifi")
                    lock?.setReferenceCounted(false)
                    lock?.acquire()
                    wifiLock = lock
                }.onFailure { err ->
                    Log.w(TAG, "Failed to acquire WifiLock: ${err.message}")
                }
            }
        }
    }

    private fun releaseWakeLocks() {
        synchronized(wakeLockMutex) {
            releaseWakeLocksLocked()
        }
    }

    private fun releaseWakeLocksLocked() {
        wakeLock?.let { wl ->
            runCatching {
                if (wl.isHeld) wl.release()
            }
            wakeLock = null
            Log.i(TAG, "Released PARTIAL_WAKE_LOCK")
        }
        wifiLock?.let { lock ->
            runCatching {
                if (lock.isHeld) lock.release()
            }
            wifiLock = null
        }
    }

    private fun detachEngineProcess(): Process? {
        return synchronized(processLock) {
            val p = engineProcess
            engineProcess = null
            p
        }
    }

    private fun waitForProcessExitOrForceKill(proc: Process) {
        val deadline = System.currentTimeMillis() + 1_500L
        while (System.currentTimeMillis() < deadline && isProcessAlive(proc)) {
            try {
                Thread.sleep(50)
            } catch (_: InterruptedException) {
                break
            }
        }
        if (isProcessAlive(proc)) {
            runCatching { proc.destroyForcibly() }
        }
    }

    private fun stopEngineProcessSync() {
        val base = EngineState.baseUrl
        val token = EngineState.apiToken
        if (!base.isNullOrBlank() && !token.isNullOrBlank()) {
            runCatching {
                val conn = (URL("$base/api/app/quit").openConnection() as HttpURLConnection).apply {
                    requestMethod = "POST"
                    connectTimeout = 800
                    readTimeout = 800
                    setRequestProperty("X-EasyTailcat-Token", token)
                    doOutput = true
                }
                conn.outputStream.use { it.write("{}".toByteArray()) }
                conn.responseCode
                conn.disconnect()
            }
        }

        val proc = detachEngineProcess() ?: return

        runCatching { proc.destroy() }
        waitForProcessExitOrForceKill(proc)
    }

    private fun isProcessAlive(proc: Process): Boolean {
        return try {
            proc.exitValue()
            false
        } catch (_: IllegalThreadStateException) {
            true
        }
    }

    private fun buildDeviceName(): String {
        val model = Build.MODEL?.trim().orEmpty()
        val manufacturer = Build.MANUFACTURER?.trim().orEmpty()
        val combined = when {
            model.isBlank() -> "Android"
            manufacturer.isNotBlank() && !model.startsWith(manufacturer, ignoreCase = true) ->
                "$manufacturer $model"
            else -> model
        }
        return combined.take(40)
    }

    private fun registerNetworkDnsMonitor() {
        val cm = getSystemService(ConnectivityManager::class.java) ?: return
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                pushDnsToEngineAsync(checkNetworkChange = true)
            }

            override fun onLost(network: Network) {
                if (network.networkHandle == lastNetworkHandle) {
                    networkWasLost = true
                }
            }

            override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
                pushDnsToEngineAsync(checkNetworkChange = false)
            }

            override fun onCapabilitiesChanged(
                network: Network,
                networkCapabilities: NetworkCapabilities
            ) {
                pushDnsToEngineAsync(checkNetworkChange = false)
            }
        }
        networkCallback = cb
        runCatching { cm.registerDefaultNetworkCallback(cb) }
            .onFailure { Log.w(TAG, "registerDefaultNetworkCallback failed: ${it.message}") }
    }

    private fun unregisterNetworkDnsMonitor() {
        val cm = getSystemService(ConnectivityManager::class.java) ?: return
        val cb = networkCallback ?: return
        networkCallback = null
        runCatching { cm.unregisterNetworkCallback(cb) }
    }

    private fun collectUnderlyingDnsServers(): List<String> = collectUnderlyingNetworkInfo().second

    private fun collectUnderlyingNetworkInfo(): Pair<Long, List<String>> {
        val cm = getSystemService(ConnectivityManager::class.java) ?: return -1L to emptyList()
        val candidates = ArrayList<Network>()
        cm.activeNetwork?.let { candidates.add(it) }
        @Suppress("DEPRECATION")
        cm.allNetworks.forEach { net ->
            if (!candidates.contains(net)) candidates.add(net)
        }

        var activeHandle = -1L
        val servers = LinkedHashSet<String>()
        for (net in candidates) {
            val caps = cm.getNetworkCapabilities(net) ?: continue
            // Never feed our own VPN TUN DNS back into the Go bootstrap resolver.
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) continue
            if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) continue

            if (activeHandle == -1L) {
                activeHandle = net.networkHandle
            }
            val lp = cm.getLinkProperties(net) ?: continue
            for (addr in lp.dnsServers) {
                val host = addr.hostAddress?.substringBefore('%')?.trim()
                if (!host.isNullOrBlank()) {
                    servers.add(host)
                }
            }
            if (servers.isNotEmpty()) break
        }
        return activeHandle to servers.toList()
    }

    private fun pushDnsToEngineAsync(checkNetworkChange: Boolean = false) {
        submitDns {
            val base = EngineState.baseUrl ?: return@submitDns
            val token = EngineState.apiToken ?: return@submitDns
            val (handle, servers) = collectUnderlyingNetworkInfo()

            var networkChanged = false
            if (handle != -1L) {
                if (lastNetworkHandle == -1L) {
                    lastNetworkHandle = handle
                    networkWasLost = false
                } else if (checkNetworkChange && (handle != lastNetworkHandle || networkWasLost)) {
                    lastNetworkHandle = handle
                    networkWasLost = false
                    networkChanged = true
                }
            }

            if (servers.isEmpty() && !networkChanged) return@submitDns

            runCatching {
                val payload = JSONObject()
                    .put("servers", JSONArray(servers))
                    .put("network_changed", networkChanged)
                    .toString()
                val conn = (URL("$base/api/android/dns").openConnection() as HttpURLConnection).apply {
                    requestMethod = "POST"
                    connectTimeout = 2_000
                    readTimeout = 2_000
                    setRequestProperty("Content-Type", "application/json")
                    setRequestProperty("X-EasyTailcat-Token", token)
                    doOutput = true
                }
                conn.outputStream.use { it.write(payload.toByteArray(Charsets.UTF_8)) }
                val code = conn.responseCode
                conn.disconnect()
                if (code in 200..299) {
                    Log.d(TAG, "Updated engine DNS servers: $servers (networkChanged=$networkChanged)")
                }
            }.onFailure {
                Log.w(TAG, "Failed to update engine DNS: ${it.message}")
            }
        }
    }
}
