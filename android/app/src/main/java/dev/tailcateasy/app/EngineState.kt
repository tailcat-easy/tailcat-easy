package dev.tailcateasy.app

import android.os.Handler
import android.os.Looper
import java.util.concurrent.CopyOnWriteArraySet

/**
 * Shared in-process state bridging [EasyTailcatService], [EasyTailcatVpnService],
 * and [MainActivity].
 */
object EngineState {

    interface Listener {
        fun onEngineStateChanged()
        fun onEngineToast(message: String, isError: Boolean) {}
    }

    private val mainHandler by lazy { Handler(Looper.getMainLooper()) }
    internal var dispatcher: (Runnable) -> Unit = { mainHandler.post(it) }
    private val listeners = CopyOnWriteArraySet<Listener>()

    @Volatile
    var engineRunning: Boolean = false
        private set

    @Volatile
    var readyUrl: String? = null
        private set

    @Volatile
    var baseUrl: String? = null
        private set

    @Volatile
    var apiToken: String? = null
        private set

    @Volatile
    var tunSockPath: String? = null
        private set

    @Volatile
    var activeVpnPeer: String? = null
        private set

    @Volatile
    var lastError: String? = null
        private set

    fun addListener(listener: Listener) {
        listeners.add(listener)
    }

    fun removeListener(listener: Listener) {
        listeners.remove(listener)
    }

    fun markStarting(sockPath: String) {
        engineRunning = true
        readyUrl = null
        baseUrl = null
        apiToken = null
        activeVpnPeer = null
        tunSockPath = sockPath
        lastError = null
        notifyChanged()
    }

    fun setReadyUrl(url: String, base: String) {
        readyUrl = url
        baseUrl = base
        lastError = null
        notifyChanged()
    }

    fun setApiToken(token: String) {
        apiToken = token
        notifyChanged()
    }

    fun setActiveVpnPeer(peer: String?) {
        activeVpnPeer = peer?.trim()?.takeIf { it.isNotEmpty() }
        notifyChanged()
    }

    fun setError(message: String) {
        lastError = message
        notifyChanged()
    }

    fun clear() {
        engineRunning = false
        readyUrl = null
        baseUrl = null
        apiToken = null
        activeVpnPeer = null
        notifyChanged()
    }

    fun notifyChanged() {
        dispatcher(Runnable {
            for (listener in listeners) {
                listener.onEngineStateChanged()
            }
        })
    }

    fun notifyToast(message: String, isError: Boolean = false) {
        dispatcher(Runnable {
            for (listener in listeners) {
                listener.onEngineToast(message, isError)
            }
        })
    }
}
