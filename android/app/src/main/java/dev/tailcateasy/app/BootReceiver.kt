package dev.tailcateasy.app

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import org.json.JSONObject
import java.io.File

/**
 * Starts [EasyTailcatService] in the background after device reboot (or app
 * update) when the user has enabled "Launch at Startup" in Settings
 * (`settings.auto_start_on_boot` in `tailcat-easy/state.json`).
 */
class BootReceiver : BroadcastReceiver() {

    companion object {
        private const val TAG = "EasyTailcatBoot"

        private val SUPPORTED_ACTIONS = setOf(
            Intent.ACTION_BOOT_COMPLETED,
            Intent.ACTION_MY_PACKAGE_REPLACED,
        )

        internal fun isSupportedAction(action: String?): Boolean =
            action != null && action in SUPPORTED_ACTIONS

        internal fun isBootAutostartEnabledInFile(stateFile: File): Boolean {
            if (!stateFile.isFile) return false
            return runCatching {
                val root = JSONObject(stateFile.readText(Charsets.UTF_8))
                root.optJSONObject("settings")?.optBoolean("auto_start_on_boot", false) == true
            }.onFailure { err ->
                Log.w(TAG, "Failed to read state.json for boot autostart: ${err.message}")
            }.getOrDefault(false)
        }

        fun isBootAutostartEnabled(context: Context): Boolean {
            val stateFile = File(File(context.filesDir, "tailcat-easy"), "state.json")
            return isBootAutostartEnabledInFile(stateFile)
        }
    }

    override fun onReceive(context: Context, intent: Intent?) {
        val action = intent?.action ?: return
        if (!isSupportedAction(action)) return

        if (!isBootAutostartEnabled(context)) {
            Log.i(TAG, "Ignoring $action: boot autostart is disabled")
            return
        }

        if (EngineState.engineRunning) {
            Log.i(TAG, "Ignoring $action: engine already running")
            return
        }

        Log.i(TAG, "Starting EasyTailcatService on $action")
        runCatching {
            EasyTailcatService.start(context.applicationContext)
        }.onFailure { err ->
            Log.e(TAG, "Failed to start EasyTailcatService on $action: ${err.message}", err)
        }
    }
}
