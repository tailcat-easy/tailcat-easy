package dev.tailcateasy.app

import android.Manifest
import android.annotation.SuppressLint
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.Color
import android.net.Uri
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.PowerManager
import android.os.SystemClock
import android.provider.Settings
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.JsResult
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors

/**
 * Full-screen dark WebView host rendering the exact Easy Tailcat UI served by
 * the local loopback Go engine, bridged to native Android clipboard, Exit VPN
 * consent, and background service lifecycle.
 */
class MainActivity : AppCompatActivity(), EngineState.Listener {

    companion object {
        /** Max grace period when returning from an in-app Android Settings / permission screen. */
        private const val SUPPRESS_LOCK_GRACE_MS = 30_000L
    }

    private lateinit var rootLayout: FrameLayout
    private lateinit var webView: WebView
    private lateinit var splashOverlay: LinearLayout
    private lateinit var splashSpinner: ProgressBar
    private lateinit var splashMessage: TextView
    private lateinit var retryButton: Button

    /** Exact GUI origin URL started by the engine; only this origin is allowed in the WebView. */
    @Volatile
    private var loadedUrl: String? = null
    @Volatile
    private var loadingBaseUrl: String? = null
    @Volatile
    private var loadingToken: String? = null
    @Volatile
    private var currentPageUrl: String? = null
    @Volatile
    private var nativeAppLockLocked: Boolean = false
    private var pageLoaded: Boolean = false
    private var pendingVpnPeer: String? = null
    private var suppressNextLock: Boolean = false
    private var suppressedStopAtMs: Long = 0L
    private var storagePermRequestedOnce: Boolean = false

    private val lockExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "easy-tailcat-applock").apply { isDaemon = true }
    }

    private val notificationPermLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { /* Service runs regardless; permission simply allows the status notification */ }

    private val storagePermLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) { _ ->
        refreshWebUi()
    }

    private val vpnConsentLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { result ->
        val peer = pendingVpnPeer
        pendingVpnPeer = null
        if (result.resultCode == RESULT_OK && !peer.isNullOrBlank()) {
            EasyTailcatVpnService.start(this, peer)
        } else {
            showToastInUi(getString(R.string.vpn_permission_denied), isError = true)
            refreshWebUi()
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        configureSystemBars()
        buildViews()
        setContentView(rootLayout)
        configureBackHandler()

        requestNotificationPermissionIfNeeded()
        EasyTailcatService.start(this)
    }

    override fun onStart() {
        super.onStart()
        EngineState.addListener(this)
        syncFromEngineState()
        syncAppLockSecureFlagFromEngine()
    }

    override fun onResume() {
        super.onResume()
        val suppressedAt = suppressedStopAtMs
        suppressedStopAtMs = 0L
        suppressNextLock = false
        if (suppressedAt > 0L && (SystemClock.elapsedRealtime() - suppressedAt) > SUPPRESS_LOCK_GRACE_MS) {
            lockSessionNatively()
            lockWebUi()
        }
        if (!EngineState.engineRunning) {
            EasyTailcatService.start(this)
        }
        refreshWebUi()
    }

    override fun onStop() {
        if (!isChangingConfigurations) {
            if (suppressNextLock) {
                suppressedStopAtMs = SystemClock.elapsedRealtime()
            } else {
                // Lock synchronously at the Go engine level so WebView JS suspension
                // on backgrounding cannot leave the session unlocked.
                lockSessionNatively()
                lockWebUi()
            }
        }
        EngineState.removeListener(this)
        super.onStop()
    }

    override fun onDestroy() {
        lockExecutor.shutdownNow()
        webView.removeJavascriptInterface("EasyTailcatAndroid")
        webView.destroy()
        super.onDestroy()
    }

    override fun onEngineStateChanged() {
        syncFromEngineState()
        syncAppLockSecureFlagFromEngine()
        if (pageLoaded) {
            refreshWebUi()
        }
    }

    override fun onEngineToast(message: String, isError: Boolean) {
        showToastInUi(message, isError)
    }

    private fun configureSystemBars() {
        val darkBg = Color.parseColor("#111111")
        window.statusBarColor = darkBg
        window.navigationBarColor = darkBg
        WindowCompat.getInsetsController(window, window.decorView).apply {
            isAppearanceLightStatusBars = false
            isAppearanceLightNavigationBars = false
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun buildViews() {
        val darkBg = Color.parseColor("#111111")

        rootLayout = FrameLayout(this).apply {
            setBackgroundColor(darkBg)
            layoutParams = ViewGroup.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT
            )
        }

        // Apply system bar + keyboard insets cleanly (especially for Android 15 edge-to-edge)
        ViewCompat.setOnApplyWindowInsetsListener(rootLayout) { view, insets ->
            val bars = insets.getInsets(
                WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.ime()
            )
            view.setPadding(bars.left, bars.top, bars.right, bars.bottom)
            insets
        }

        webView = WebView(this).apply {
            setBackgroundColor(darkBg)
            overScrollMode = View.OVER_SCROLL_NEVER
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
            settings.apply {
                javaScriptEnabled = true
                domStorageEnabled = true
                databaseEnabled = true
                allowFileAccess = false
                allowContentAccess = false
                setSupportZoom(false)
                builtInZoomControls = false
                displayZoomControls = false
                mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            }
            val wv = this
            CookieManager.getInstance().apply {
                setAcceptCookie(true)
                setAcceptThirdPartyCookies(wv, false)
            }
            addJavascriptInterface(AndroidBridge(), "EasyTailcatAndroid")

            webViewClient = object : WebViewClient() {
                override fun shouldOverrideUrlLoading(
                    view: WebView?,
                    request: WebResourceRequest?
                ): Boolean {
                    val uri = request?.url ?: return true
                    // Only the exact GUI origin (scheme + host + port) started by
                    // the engine may load inside this WebView, since it exposes
                    // the EasyTailcatAndroid JS bridge. Other loopback ports are
                    // arbitrary local services and must not get the bridge.
                    if (isAllowedAppUri(uri)) {
                        return false
                    }
                    val scheme = uri.scheme?.lowercase()
                    if ((scheme == "http" || scheme == "https") && !isLoopbackHost(uri.host)) {
                        runCatching { startActivity(Intent(Intent.ACTION_VIEW, uri)) }
                    }
                    return true
                }

                override fun onPageStarted(view: WebView?, url: String?, favicon: Bitmap?) {
                    // shouldOverrideUrlLoading is not invoked for every main-frame
                    // navigation (e.g. form POSTs), so enforce the origin here too.
                    if (url != null && !isAllowedAppUri(Uri.parse(url))) {
                        currentPageUrl = null
                        view?.stopLoading()
                        val home = loadedUrl
                        if (home != null) {
                            view?.loadUrl(home)
                        }
                        return
                    }
                    currentPageUrl = url
                    super.onPageStarted(view, url, favicon)
                }

                override fun onPageFinished(view: WebView?, url: String?) {
                    super.onPageFinished(view, url)
                    if (url != null && !isAllowedAppUri(Uri.parse(url))) {
                        currentPageUrl = null
                        return
                    }
                    currentPageUrl = url
                    pageLoaded = true
                    splashOverlay.visibility = View.GONE
                }
            }

            webChromeClient = object : WebChromeClient() {
                override fun onJsConfirm(
                    view: WebView?,
                    url: String?,
                    message: String?,
                    result: JsResult?
                ): Boolean {
                    if (isFinishing || isDestroyed) {
                        result?.cancel()
                        return true
                    }
                    AlertDialog.Builder(this@MainActivity)
                        .setTitle(R.string.app_name)
                        .setMessage(message.orEmpty())
                        .setPositiveButton(R.string.dialog_ok) { _, _ -> result?.confirm() }
                        .setNegativeButton(R.string.dialog_cancel) { _, _ -> result?.cancel() }
                        .setOnCancelListener { result?.cancel() }
                        .show()
                    return true
                }

                override fun onJsAlert(
                    view: WebView?,
                    url: String?,
                    message: String?,
                    result: JsResult?
                ): Boolean {
                    if (isFinishing || isDestroyed) {
                        result?.cancel()
                        return true
                    }
                    AlertDialog.Builder(this@MainActivity)
                        .setTitle(R.string.app_name)
                        .setMessage(message.orEmpty())
                        .setPositiveButton(R.string.dialog_ok) { _, _ -> result?.confirm() }
                        .setOnCancelListener { result?.cancel() }
                        .show()
                    return true
                }
            }
        }

        val dp = resources.displayMetrics.density
        splashSpinner = ProgressBar(this).apply {
            isIndeterminate = true
        }
        splashMessage = TextView(this).apply {
            text = getString(R.string.loading_engine)
            setTextColor(Color.parseColor("#A3A3A3"))
            textSize = 14f
            gravity = Gravity.CENTER
            setPadding((24 * dp).toInt(), (14 * dp).toInt(), (24 * dp).toInt(), 0)
        }
        retryButton = Button(this).apply {
            text = getString(R.string.error_retry)
            visibility = View.GONE
            setOnClickListener {
                splashSpinner.visibility = View.VISIBLE
                retryButton.visibility = View.GONE
                splashMessage.text = getString(R.string.loading_engine)
                EasyTailcatService.start(this@MainActivity)
            }
        }

        splashOverlay = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setBackgroundColor(darkBg)
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
            addView(splashSpinner)
            addView(splashMessage)
            addView(retryButton)
        }

        rootLayout.addView(webView)
        rootLayout.addView(splashOverlay)
    }

    private fun configureBackHandler() {
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (!pageLoaded) {
                    moveTaskToBack(true)
                    return
                }
                webView.evaluateJavascript(
                    "(window.__easyTailcatHandleBack && window.__easyTailcatHandleBack()) || false"
                ) { raw ->
                    if (raw?.trim() != "true") {
                        moveTaskToBack(true)
                    }
                }
            }
        })
    }

    private fun requestNotificationPermissionIfNeeded() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
        val granted = ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.POST_NOTIFICATIONS
        ) == PackageManager.PERMISSION_GRANTED
        if (!granted) {
            suppressNextLock = true
            notificationPermLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    private fun syncFromEngineState() {
        val err = EngineState.lastError
        val base = EngineState.baseUrl?.trimEnd('/')
        val token = EngineState.apiToken

        if (!err.isNullOrBlank() && base.isNullOrBlank()) {
            splashOverlay.visibility = View.VISIBLE
            splashSpinner.visibility = View.GONE
            splashMessage.text = err
            retryButton.visibility = View.VISIBLE
            return
        }

        if (!base.isNullOrBlank() && !token.isNullOrBlank() &&
            (base != loadingBaseUrl || token != loadingToken)
        ) {
            loadingBaseUrl = base
            loadingToken = token
            loadedUrl = "$base/"
            pageLoaded = false
            fetchFreshEntryAndLoad(base, token)
        }
    }

    private fun fetchFreshEntryAndLoad(base: String, token: String) {
        val submitted = runCatching {
            lockExecutor.execute {
                val entryUrl = runCatching {
                    val conn = (URL("$base/api/auth/entry").openConnection() as HttpURLConnection).apply {
                        requestMethod = "POST"
                        connectTimeout = 2_000
                        readTimeout = 2_000
                        doOutput = true
                        setRequestProperty("X-EasyTailcat-Token", token)
                        setRequestProperty("Content-Type", "application/json")
                    }
                    try {
                        conn.outputStream.use { it.write("{}".toByteArray()) }
                        if (conn.responseCode == 200) {
                            val body = conn.inputStream.bufferedReader().use { it.readText() }
                            JSONObject(body).optString("entry_url", "")
                        } else {
                            ""
                        }
                    } finally {
                        conn.disconnect()
                    }
                }.getOrDefault("")

                runOnUiThread {
                    if (isFinishing || isDestroyed || loadingBaseUrl != base || loadingToken != token) {
                        return@runOnUiThread
                    }
                    if (entryUrl.isNotBlank() && isAllowedAppUri(Uri.parse(entryUrl))) {
                        webView.loadUrl(entryUrl)
                    } else {
                        loadingBaseUrl = null
                        loadingToken = null
                        val curBase = EngineState.baseUrl?.trimEnd('/')
                        val curToken = EngineState.apiToken
                        if (!curBase.isNullOrBlank() && !curToken.isNullOrBlank() &&
                            (curBase != base || curToken != token)
                        ) {
                            syncFromEngineState()
                        }
                    }
                }
            }
            true
        }.getOrDefault(false)
        if (!submitted) {
            loadingBaseUrl = null
            loadingToken = null
        }
    }

    private fun effectivePort(uri: Uri): Int {
        if (uri.port != -1) return uri.port
        return when (uri.scheme?.lowercase()) {
            "http" -> 80
            "https" -> 443
            else -> -1
        }
    }

    private fun isLoopbackHost(host: String?): Boolean {
        val h = host?.lowercase()?.trim('[', ']') ?: return false
        return h == "localhost" || h == "::1" || h.startsWith("127.")
    }

    /**
     * True only if [uri] has exactly the same scheme, host, and port as the GUI
     * URL the engine reported (EngineState.readyUrl, loaded into [loadedUrl]).
     */
    private fun isAllowedAppUri(uri: Uri?): Boolean {
        if (uri == null) return false
        val allowed = loadedUrl?.let { Uri.parse(it) } ?: return false
        val scheme = uri.scheme?.lowercase() ?: return false
        if (scheme != "http" && scheme != "https") return false
        if (scheme != allowed.scheme?.lowercase()) return false
        val host = uri.host?.lowercase() ?: return false
        if (host != allowed.host?.lowercase()) return false
        return effectivePort(uri) == effectivePort(allowed)
    }

    /** Must be called on the UI thread. */
    private fun bridgeCallAllowed(): Boolean {
        val current = webView.url ?: return false
        return isAllowedAppUri(Uri.parse(current))
    }

    private fun refreshWebUi() {
        if (!pageLoaded) return
        webView.evaluateJavascript(
            "window.__easyTailcatRefresh && window.__easyTailcatRefresh()",
            null
        )
    }

    private fun lockWebUi() {
        if (!pageLoaded) return
        webView.evaluateJavascript(
            "window.__easyTailcatLock && window.__easyTailcatLock()",
            null
        )
    }

    private fun applySecureWindowFlag(enabled: Boolean) {
        runOnUiThread {
            if (isFinishing || isDestroyed) return@runOnUiThread
            if (enabled) {
                window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
            } else {
                window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
            }
        }
    }

    private fun syncAppLockSecureFlagFromEngine() {
        val base = EngineState.baseUrl?.trimEnd('/') ?: return
        val token = EngineState.apiToken ?: return
        runCatching {
            lockExecutor.execute {
                val status = runCatching {
                    val conn = (URL("$base/api/lock/status").openConnection() as HttpURLConnection).apply {
                        requestMethod = "GET"
                        connectTimeout = 1_500
                        readTimeout = 1_500
                        setRequestProperty("X-EasyTailcat-Token", token)
                    }
                    try {
                        if (conn.responseCode == 200) {
                            val body = conn.inputStream.bufferedReader().use { it.readText() }
                            val obj = JSONObject(body)
                            Pair(
                                obj.optBoolean("enabled", false),
                                obj.optBoolean("locked", false)
                            )
                        } else {
                            null
                        }
                    } finally {
                        conn.disconnect()
                    }
                }.getOrNull()
                if (status != null) {
                    val (enabled, locked) = status
                    nativeAppLockLocked = locked
                    applySecureWindowFlag(enabled || locked)
                }
            }
        }
    }

    private fun lockSessionNatively() {
        val base = EngineState.baseUrl?.trimEnd('/') ?: return
        val token = EngineState.apiToken ?: return
        runCatching {
            lockExecutor.execute {
                val locked = runCatching {
                    val conn = (URL("$base/api/lock").openConnection() as HttpURLConnection).apply {
                        requestMethod = "POST"
                        connectTimeout = 1_500
                        readTimeout = 1_500
                        doOutput = true
                        setRequestProperty("X-EasyTailcat-Token", token)
                        setRequestProperty("Content-Type", "application/json")
                    }
                    try {
                        conn.outputStream.use { it.write("{}".toByteArray()) }
                        if (conn.responseCode == 200) {
                            val body = conn.inputStream.bufferedReader().use { it.readText() }
                            JSONObject(body).optBoolean("locked", false)
                        } else {
                            null
                        }
                    } finally {
                        conn.disconnect()
                    }
                }.getOrNull()
                if (locked == true) {
                    nativeAppLockLocked = true
                    applySecureWindowFlag(true)
                }
            }
        }
    }

    private fun showToastInUi(message: String, isError: Boolean) {
        if (pageLoaded) {
            val quoted = JSONObject.quote(message)
            webView.evaluateJavascript(
                "window.__easyTailcatToast && window.__easyTailcatToast($quoted, $isError)",
                null
            )
        } else {
            Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
        }
    }

    private fun startExitVpnFlow(peer: String) {
        val cleanPeer = peer.trim()
        if (cleanPeer.isEmpty()) return

        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent != null) {
            pendingVpnPeer = cleanPeer
            suppressNextLock = true
            vpnConsentLauncher.launch(prepareIntent)
        } else {
            EasyTailcatVpnService.start(this, cleanPeer)
        }
    }

    inner class AndroidBridge {

        @JavascriptInterface
        fun startExitVpn(peer: String) {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                startExitVpnFlow(peer)
            }
        }

        @JavascriptInterface
        fun stopExitVpn() {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                EasyTailcatVpnService.stop(this@MainActivity)
            }
        }

        @JavascriptInterface
        fun copyText(text: String) {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    ?: return@runOnUiThread
                cm.setPrimaryClip(ClipData.newPlainText("Easy Tailcat", text))
            }
        }

        @JavascriptInterface
        fun isIgnoringBatteryOptimizations(): Boolean {
            val current = currentPageUrl ?: return false
            if (!isAllowedAppUri(Uri.parse(current))) return false
            val pm = getSystemService(PowerManager::class.java) ?: return false
            return pm.isIgnoringBatteryOptimizations(packageName)
        }

        @JavascriptInterface
        fun requestIgnoreBatteryOptimizations() {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                val pm = getSystemService(PowerManager::class.java)
                val alreadyIgnored = pm?.isIgnoringBatteryOptimizations(packageName) == true
                val primary = if (alreadyIgnored) {
                    Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
                } else {
                    @Suppress("BatteryLife")
                    Intent(
                        Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                        Uri.parse("package:$packageName")
                    )
                }
                val fallback = Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
                suppressNextLock = true
                runCatching { startActivity(primary) }
                    .onFailure {
                        runCatching { startActivity(fallback) }
                            .onFailure { suppressNextLock = false }
                    }
            }
        }

        @JavascriptInterface
        fun hasStoragePermission(): Boolean {
            val current = currentPageUrl ?: return false
            if (!isAllowedAppUri(Uri.parse(current))) return false
            return isStoragePermissionGranted()
        }

        @JavascriptInterface
        fun requestStoragePermission() {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                requestStoragePermissionFlow()
            }
        }

        @JavascriptInterface
        fun syncBackgroundSettings() {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                EasyTailcatService.syncBackgroundSettings(this@MainActivity)
            }
        }

        @JavascriptInterface
        fun setAppLockEnabled(enabled: Boolean) {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                if (enabled) {
                    applySecureWindowFlag(true)
                } else if (nativeAppLockLocked) {
                    // Never clear FLAG_SECURE blindly while natively locked; verify
                    // authoritative lock status directly from the Go engine.
                    syncAppLockSecureFlagFromEngine()
                } else {
                    applySecureWindowFlag(false)
                }
            }
        }

        @JavascriptInterface
        fun quitApp() {
            runOnUiThread {
                if (!bridgeCallAllowed()) return@runOnUiThread
                EasyTailcatVpnService.stop(this@MainActivity)
                EasyTailcatService.stop(this@MainActivity)
                finishAndRemoveTask()
            }
        }
    }

    private fun isStoragePermissionGranted(): Boolean {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            Environment.isExternalStorageManager()
        } else {
            val read = ContextCompat.checkSelfPermission(
                this,
                Manifest.permission.READ_EXTERNAL_STORAGE
            ) == PackageManager.PERMISSION_GRANTED
            val write = ContextCompat.checkSelfPermission(
                this,
                Manifest.permission.WRITE_EXTERNAL_STORAGE
            ) == PackageManager.PERMISSION_GRANTED
            read && write
        }
    }

    private fun openAppDetailsSettings() {
        val intent = Intent(
            Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
            Uri.parse("package:$packageName")
        )
        suppressNextLock = true
        runCatching { startActivity(intent) }
            .onFailure { suppressNextLock = false }
    }

    private fun requestStoragePermissionFlow() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val primary = Intent(
                Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                Uri.parse("package:$packageName")
            )
            val fallback = Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION)
            suppressNextLock = true
            runCatching { startActivity(primary) }
                .onFailure {
                    runCatching { startActivity(fallback) }
                        .onFailure { suppressNextLock = false }
                }
            return
        }

        if (isStoragePermissionGranted()) {
            openAppDetailsSettings()
            return
        }

        val showRationale = ActivityCompat.shouldShowRequestPermissionRationale(
            this,
            Manifest.permission.WRITE_EXTERNAL_STORAGE
        ) || ActivityCompat.shouldShowRequestPermissionRationale(
            this,
            Manifest.permission.READ_EXTERNAL_STORAGE
        )
        if (storagePermRequestedOnce && !showRationale) {
            openAppDetailsSettings()
            return
        }

        storagePermRequestedOnce = true
        suppressNextLock = true
        storagePermLauncher.launch(
            arrayOf(
                Manifest.permission.READ_EXTERNAL_STORAGE,
                Manifest.permission.WRITE_EXTERNAL_STORAGE
            )
        )
    }
}
