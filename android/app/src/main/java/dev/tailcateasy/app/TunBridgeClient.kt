package dev.tailcateasy.app

import android.net.LocalSocket
import android.net.LocalSocketAddress
import org.json.JSONObject
import java.io.BufferedReader
import java.io.FileDescriptor
import java.io.InputStreamReader

/**
 * Sends start/stop commands (and SCM_RIGHTS TUN file descriptors) to the Go
 * engine's Unix domain socket created by `--tun-sock`.
 */
object TunBridgeClient {

    private const val SOCKET_TIMEOUT_MS = 10_000

    fun startExitTun(
        sockPath: String,
        peer: String,
        mtu: Int,
        tunFd: FileDescriptor
    ): Result<String> {
        return runCatching {
            val payload = JSONObject()
                .put("action", "start")
                .put("peer", peer)
                .put("mtu", mtu)
                .toString()
                .toByteArray(Charsets.UTF_8)

            val resp = sendCommand(sockPath, payload, tunFd)
            if (!resp.optBoolean("ok", false)) {
                throw IllegalStateException(resp.optString("error", "TUN bridge rejected request"))
            }
            resp.optString("peer", peer).ifBlank { peer }
        }
    }

    fun stopExitTun(sockPath: String): Result<Unit> {
        return runCatching {
            val payload = JSONObject()
                .put("action", "stop")
                .toString()
                .toByteArray(Charsets.UTF_8)

            val resp = sendCommand(sockPath, payload, null)
            if (!resp.optBoolean("ok", false)) {
                throw IllegalStateException(resp.optString("error", "Failed to stop TUN bridge"))
            }
        }
    }

    private fun sendCommand(
        sockPath: String,
        payload: ByteArray,
        fdToSend: FileDescriptor?
    ): JSONObject {
        val socket = LocalSocket()
        try {
            socket.connect(LocalSocketAddress(sockPath, LocalSocketAddress.Namespace.FILESYSTEM))
            socket.soTimeout = SOCKET_TIMEOUT_MS

            if (fdToSend != null) {
                socket.setFileDescriptorsForSend(arrayOf(fdToSend))
            }
            val out = socket.outputStream
            out.write(payload)
            out.flush()

            val line = BufferedReader(InputStreamReader(socket.inputStream, Charsets.UTF_8))
                .readLine()
                ?: throw IllegalStateException("Empty response from TUN control socket")
            return JSONObject(line)
        } finally {
            runCatching { socket.close() }
        }
    }
}
