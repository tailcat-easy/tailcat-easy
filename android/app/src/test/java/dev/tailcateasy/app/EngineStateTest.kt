package dev.tailcateasy.app

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

class EngineStateTest {

    private val defaultDispatcher = EngineState.dispatcher
    private var changeCount = 0
    private val toasts = mutableListOf<Pair<String, Boolean>>()

    private val listener = object : EngineState.Listener {
        override fun onEngineStateChanged() {
            changeCount++
        }

        override fun onEngineToast(message: String, isError: Boolean) {
            toasts += message to isError
        }
    }

    @Before
    fun setUp() {
        EngineState.dispatcher = { it.run() }
        EngineState.clear()
        changeCount = 0
        toasts.clear()
        EngineState.addListener(listener)
    }

    @After
    fun tearDown() {
        EngineState.removeListener(listener)
        EngineState.clear()
        EngineState.dispatcher = defaultDispatcher
    }

    @Test
    fun lifecycleTransitionsNotifyListenersAndResetOnClear() {
        EngineState.markStarting("/tmp/tun.sock")
        assertTrue(EngineState.engineRunning)
        assertEquals("/tmp/tun.sock", EngineState.tunSockPath)
        assertNull(EngineState.lastError)

        EngineState.setReadyUrl("http://127.0.0.1:4242/api/auth/entry?nonce=abc", "http://127.0.0.1:4242")
        assertEquals("http://127.0.0.1:4242/api/auth/entry?nonce=abc", EngineState.readyUrl)
        assertEquals("http://127.0.0.1:4242", EngineState.baseUrl)

        EngineState.setApiToken("secret-token")
        assertEquals("secret-token", EngineState.apiToken)

        EngineState.setActiveVpnPeer("  home-pc  ")
        assertEquals("home-pc", EngineState.activeVpnPeer)

        EngineState.setActiveVpnPeer("   ")
        assertNull(EngineState.activeVpnPeer)

        EngineState.setError("network timeout")
        assertEquals("network timeout", EngineState.lastError)

        EngineState.notifyToast("Connected", isError = false)
        EngineState.notifyToast("Failed", isError = true)
        assertEquals(listOf("Connected" to false, "Failed" to true), toasts)

        EngineState.clear()
        assertFalse(EngineState.engineRunning)
        assertNull(EngineState.readyUrl)
        assertNull(EngineState.baseUrl)
        assertNull(EngineState.apiToken)
        assertNull(EngineState.activeVpnPeer)
        assertTrue("expected state change callbacks", changeCount >= 7)
    }

    @Test
    fun removedListenerStopsReceivingUpdates() {
        EngineState.removeListener(listener)
        val before = changeCount
        EngineState.setApiToken("ignored")
        EngineState.notifyToast("ignored", isError = true)
        assertEquals(before, changeCount)
        assertTrue(toasts.isEmpty())
    }

    @Test
    fun markStartingClearsStaleSessionFieldsOnRestart() {
        EngineState.markStarting("/tmp/tun-1.sock")
        EngineState.setReadyUrl("http://127.0.0.1:4242", "http://127.0.0.1:4242")
        EngineState.setApiToken("old-token")
        EngineState.setActiveVpnPeer("home-pc")
        EngineState.setError("crashed")

        EngineState.markStarting("/tmp/tun-2.sock")
        assertTrue(EngineState.engineRunning)
        assertEquals("/tmp/tun-2.sock", EngineState.tunSockPath)
        assertNull(EngineState.readyUrl)
        assertNull(EngineState.baseUrl)
        assertNull(EngineState.apiToken)
        assertNull(EngineState.activeVpnPeer)
        assertNull(EngineState.lastError)
    }
}
