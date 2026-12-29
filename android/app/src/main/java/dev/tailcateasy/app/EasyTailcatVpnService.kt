package dev.tailcateasy.app

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import android.util.Log
import java.util.concurrent.Executors

/**
 * On-demand Android [VpnService] activated ONLY when the user toggles a paired
 * Client Exit Node to route whole-device traffic through a remote peer.
 *
 * The TUN interface FD is passed via Unix socket (`SCM_RIGHTS`) to the Go
 * engine (`EasyTailcatService`), which bridges L3 packets through gVisor
 * netstack over WireGuard/DERP.
 */
class EasyTailcatVpnService : VpnService() {

    companion object {
        // A replacement service must wait for the previous instance's teardown.
        private val vpnExecutor = Executors.newSingleThreadExecutor { r ->
            Thread(r, "easy-tailcat-vpn").apply { isDaemon = true }
        }
        // Accessed exclusively on vpnExecutor to prevent a late Binder-thread
        // onRevoke() from an older instance tearing down a newer instance's TUN.
        private var activeOwner: EasyTailcatVpnService? = null

        private const val TAG = "EasyTailcatVpnService"
        private const val TUN_MTU = 1280
        private const val TUN_ADDRESS = "100.64.250.2"
        private const val TUN_PREFIX = 30
        private const val TUN_ADDRESS_V6 = "fd7a:115c:a1e0:ee::2"
        private const val TUN_PREFIX_V6 = 126

        const val ACTION_START = "dev.tailcateasy.app.action.START_EXIT_VPN"
        const val ACTION_STOP = "dev.tailcateasy.app.action.STOP_EXIT_VPN"
        const val EXTRA_PEER = "peer"

        fun start(context: Context, peer: String) {
            val intent = Intent(context, EasyTailcatVpnService::class.java)
                .setAction(ACTION_START)
                .putExtra(EXTRA_PEER, peer)
            context.startService(intent)
        }

        fun stop(context: Context) {
            val intent = Intent(context, EasyTailcatVpnService::class.java)
            runCatching { context.stopService(intent) }
        }
    }

    @Volatile private var destroyed = false
    @Volatile private var revoked = false
    @Volatile private var latestStartId = 0
    private var tunPfd: ParcelFileDescriptor? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (destroyed) {
            stopSelfResult(startId)
            return START_NOT_STICKY
        }
        revoked = false
        latestStartId = startId
        val peer = if (intent?.action == ACTION_START) {
            intent.getStringExtra(EXTRA_PEER)?.trim().orEmpty()
        } else {
            ""
        }
        vpnExecutor.execute {
            if (!current(startId)) return@execute
            teardownLocked(forceStopGo = peer.isEmpty())
            if (!current(startId)) return@execute
            if (peer.isEmpty()) {
                stopSelfResult(startId)
            } else {
                startExitVpnLocked(peer, startId)
            }
        }
        return START_NOT_STICKY
    }

    private fun current(id: Int) = !destroyed && !revoked && latestStartId == id

    override fun onRevoke() {
        Log.i(TAG, "VPN permission revoked by system")
        revoked = true
        vpnExecutor.execute { teardownLocked(forceStopGo = false) }
        super.onRevoke()
    }

    override fun onDestroy() {
        destroyed = true
        // Never block the main thread or discard cleanup behind a slow socket call.
        vpnExecutor.execute { teardownLocked(forceStopGo = false) }
        super.onDestroy()
    }

    private fun startExitVpnLocked(peer: String, startId: Int) {
        val sockPath = EngineState.tunSockPath
        if (sockPath.isNullOrBlank()) {
            reportFailure("Engine is not ready yet")
            stopSelfResult(startId)
            return
        }

        val configurePending = PendingIntent.getActivity(
            this,
            2,
            Intent(this, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            },
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )

        val builder = Builder()
            .setSession("Easy Tailcat · $peer")
            .setMtu(TUN_MTU)
            .addAddress(TUN_ADDRESS, TUN_PREFIX)
            .addAddress(TUN_ADDRESS_V6, TUN_PREFIX_V6)
            .addRoute("0.0.0.0", 0)
            .addRoute("::", 0)
            .addDnsServer("1.1.1.1")
            .addDnsServer("8.8.8.8")
            .addDnsServer("2606:4700:4700::1111")
            .addDnsServer("2001:4860:4860::8888")
            .setConfigureIntent(configurePending)

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            builder.setMetered(false)
        }

        // Critical: exclude our own package so WireGuard/DERP sockets bypass
        // the TUN interface instead of looping back into it.
        runCatching { builder.addDisallowedApplication(packageName) }
            .onFailure { Log.w(TAG, "addDisallowedApplication failed: ${it.message}") }

        val pfd = try {
            builder.establish()
        } catch (t: Throwable) {
            if (current(startId)) {
                reportFailure(t.message ?: "VpnService.Builder.establish() failed")
            }
            stopSelfResult(startId)
            return
        }

        if (pfd == null) {
            if (current(startId)) {
                reportFailure(getString(R.string.vpn_permission_denied))
            }
            stopSelfResult(startId)
            return
        }

        if (!current(startId)) {
            runCatching { pfd.close() }
            return
        }
        val res = TunBridgeClient.startExitTun(sockPath, peer, TUN_MTU, pfd.fileDescriptor)
        if (res.isFailure) {
            runCatching { pfd.close() }
            if (current(startId)) {
                val err = res.exceptionOrNull()?.message ?: "TUN bridge failed"
                reportFailure(err)
            }
            stopSelfResult(startId)
            return
        }

        tunPfd = pfd
        activeOwner = this
        if (!current(startId)) {
            teardownLocked(forceStopGo = false)
            return
        }
        val activePeer = res.getOrDefault(peer)
        EngineState.setActiveVpnPeer(activePeer)
        EasyTailcatService.refreshNotification(this)
        Log.i(TAG, "Exit VPN established via $activePeer")
    }

    private fun teardownLocked(forceStopGo: Boolean = false) {
        val pfd = tunPfd
        tunPfd = null
        runCatching { pfd?.close() }
        val owned = activeOwner === this
        if (owned) {
            activeOwner = null
        }
        if (!owned && !forceStopGo) {
            return
        }
        val sockPath = EngineState.tunSockPath
        if (!sockPath.isNullOrBlank()) {
            TunBridgeClient.stopExitTun(sockPath)
        }
        if (EngineState.activeVpnPeer != null) {
            EngineState.setActiveVpnPeer(null)
            EasyTailcatService.refreshNotification(this)
        }
    }

    private fun reportFailure(reason: String) {
        Log.e(TAG, "Exit VPN failed: $reason")
        EngineState.setActiveVpnPeer(null)
        EasyTailcatService.refreshNotification(this)
        EngineState.notifyToast(getString(R.string.vpn_start_failed, reason), isError = true)
    }
}
