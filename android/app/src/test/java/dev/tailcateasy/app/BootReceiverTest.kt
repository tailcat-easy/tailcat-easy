package dev.tailcateasy.app

import android.content.Intent
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

class BootReceiverTest {

    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun supportedActionsAcceptOnlySystemBootAndPackageReplaced() {
        assertTrue(BootReceiver.isSupportedAction(Intent.ACTION_BOOT_COMPLETED))
        assertTrue(BootReceiver.isSupportedAction(Intent.ACTION_MY_PACKAGE_REPLACED))
        assertFalse(BootReceiver.isSupportedAction(null))
        assertFalse(BootReceiver.isSupportedAction(""))
        assertFalse(BootReceiver.isSupportedAction("android.intent.action.QUICKBOOT_POWERON"))
        assertFalse(BootReceiver.isSupportedAction("com.example.CUSTOM_BROADCAST"))
    }

    @Test
    fun bootAutostartParsesStateFileSafely() {
        val missing = File(tempFolder.root, "missing.json")
        assertFalse(BootReceiver.isBootAutostartEnabledInFile(missing))

        val malformed = tempFolder.newFile("malformed.json")
        malformed.writeText("{not valid json")
        assertFalse(BootReceiver.isBootAutostartEnabledInFile(malformed))

        val disabled = tempFolder.newFile("disabled.json")
        disabled.writeText("""{"settings":{"auto_start_on_boot":false}}""")
        assertFalse(BootReceiver.isBootAutostartEnabledInFile(disabled))

        val missingKey = tempFolder.newFile("missing_key.json")
        missingKey.writeText("""{"settings":{}}""")
        assertFalse(BootReceiver.isBootAutostartEnabledInFile(missingKey))

        val enabled = tempFolder.newFile("enabled.json")
        enabled.writeText("""{"settings":{"auto_start_on_boot":true}}""")
        assertTrue(BootReceiver.isBootAutostartEnabledInFile(enabled))
    }
}
