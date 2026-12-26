package com.reelvault.app.ui

import android.annotation.SuppressLint
import android.graphics.Bitmap
import android.graphics.Color
import android.net.http.SslError
import android.os.Build
import android.os.Message
import android.webkit.ConsoleMessage
import android.webkit.CookieManager
import android.webkit.RenderProcessGoneDetail
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebStorage
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentPaste
import androidx.compose.material.icons.rounded.DesktopWindows
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Smartphone
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import kotlinx.coroutines.delay
import org.json.JSONObject

private const val IG_LOGIN_URL = "https://www.instagram.com/accounts/login/"
private const val IG_LOGIN_DESKTOP_URL = "https://www.instagram.com/accounts/login/?force_authentication=1"
private const val DEFAULT_STATUS = "Sign in directly on Instagram. Password never leaves the WebView."

/**
 * Embedded WebView for manual Instagram authentication (including 2FA and checkpoints).
 * Keeps User-Agent aligned with the device's real Chromium version (only removing "; wv"),
 * disables forced darkening, surfaces JS/HTTP/renderer errors, detects blank SPA shells,
 * and offers Desktop mode plus manual cookie paste as reliable fallbacks.
 */
@SuppressLint("SetJavaScriptEnabled")
@Composable
fun InstagramLoginDialog(
    onCookiesCaptured: (String, (Boolean, String) -> Unit) -> Unit,
    onDismiss: () -> Unit
) {
    var statusText by remember { mutableStateOf(DEFAULT_STATUS) }
    var isErrorStatus by remember { mutableStateOf(false) }
    var loading by remember { mutableStateOf(true) }
    var progress by remember { mutableFloatStateOf(0.08f) }
    var captured by remember { mutableStateOf(false) }
    var disposed by remember { mutableStateOf(false) }
    var desktopMode by remember { mutableStateOf(false) }
    var blankDetected by remember { mutableStateOf(false) }
    var rendererCrashed by remember { mutableStateOf(false) }
    var lastConsoleError by remember { mutableStateOf("") }
    var loadGeneration by remember { mutableIntStateOf(0) }
    var webViewRef by remember { mutableStateOf<WebView?>(null) }
    var defaultUa by remember { mutableStateOf("") }

    var showPasteDialog by remember { mutableStateOf(false) }
    var pasteInput by remember { mutableStateOf("") }
    var pasteError by remember { mutableStateOf<String?>(null) }

    fun submitNetscape(netscape: String, onResult: ((Boolean, String) -> Unit)? = null) {
        if (captured || disposed) return
        captured = true
        isErrorStatus = false
        statusText = "Verifying session..."
        onCookiesCaptured(netscape) { ok, msg ->
            if (disposed) return@onCookiesCaptured
            if (ok) {
                onResult?.invoke(true, msg)
                onDismiss()
            } else {
                captured = false
                isErrorStatus = true
                statusText = msg
                onResult?.invoke(false, msg)
            }
        }
    }

    fun tryCaptureCookies(flushFirst: Boolean = false) {
        if (captured || disposed) return
        val combined = runCatching {
            val cm = CookieManager.getInstance()
            if (flushFirst) cm.flush()
            listOf(
                cm.getCookie("https://www.instagram.com").orEmpty(),
                cm.getCookie("https://instagram.com").orEmpty()
            ).filter { it.isNotBlank() }.joinToString("; ")
        }.getOrElse { err ->
            isErrorStatus = true
            statusText = "WebView cookie error: ${err.message ?: "unavailable"}"
            return
        }
        val netscape = cookieHeaderToNetscape(combined) ?: return
        runCatching { CookieManager.getInstance().flush() }
        submitNetscape(netscape)
    }

    fun reloadLogin(useDesktop: Boolean = desktopMode, clearSiteData: Boolean = false) {
        val wv = webViewRef ?: return
        if (disposed) return
        desktopMode = useDesktop
        blankDetected = false
        rendererCrashed = false
        isErrorStatus = false
        lastConsoleError = ""
        loading = true
        progress = 0.08f
        loadGeneration++
        statusText = if (useDesktop) {
            "Loading Instagram desktop login..."
        } else {
            DEFAULT_STATUS
        }
        val targetUrl = if (useDesktop) IG_LOGIN_DESKTOP_URL else IG_LOGIN_URL
        val load = {
            if (!disposed) {
                if (defaultUa.isNotBlank()) {
                    wv.settings.userAgentString = buildAuthUserAgent(defaultUa, useDesktop)
                }
                wv.stopLoading()
                wv.loadUrl(targetUrl)
            }
        }
        if (clearSiteData) {
            runCatching {
                wv.clearCache(true)
                wv.clearHistory()
                WebStorage.getInstance().deleteAllData()
                var started = false
                val cm = CookieManager.getInstance()
                val triggerLoad = {
                    if (!started) {
                        started = true
                        load()
                    }
                }
                cm.removeAllCookies {
                    cm.flush()
                    wv.post { triggerLoad() }
                }
                wv.postDelayed({ triggerLoad() }, 350L)
            }.onFailure { load() }
        } else {
            load()
        }
    }

    // Instagram is a React SPA: login transitions via history.pushState and may not trigger onPageFinished.
    LaunchedEffect(Unit) {
        while (!captured && !disposed) {
            delay(1200L)
            tryCaptureCookies(flushFirst = false)
        }
    }

    // Watchdog: detect blank SPA screens after page load finishes and offer clear recovery actions.
    LaunchedEffect(loadGeneration, loading, captured, rendererCrashed) {
        if (loading || captured || disposed || rendererCrashed) return@LaunchedEffect
        val gen = loadGeneration
        delay(4500L)
        if (gen != loadGeneration || loading || captured || disposed || rendererCrashed) return@LaunchedEffect
        val wv = webViewRef ?: return@LaunchedEffect
        val probe = """
            (function(){
              try {
                var inputs = document.querySelectorAll('input').length;
                var buttons = document.querySelectorAll('button, [role="button"]').length;
                var textLen = (document.body && document.body.innerText) ? document.body.innerText.trim().length : 0;
                return JSON.stringify({inputs: inputs, buttons: buttons, textLen: textLen});
              } catch(e) { return '{}'; }
            })();
        """.trimIndent()
        runCatching {
            wv.evaluateJavascript(probe) { raw ->
                if (disposed || captured || gen != loadGeneration) return@evaluateJavascript
                val unquoted = parseJsJsonString(raw)
                val obj = runCatching { JSONObject(unquoted) }.getOrNull() ?: return@evaluateJavascript
                val inputs = obj.optInt("inputs", 0)
                val buttons = obj.optInt("buttons", 0)
                val textLen = obj.optInt("textLen", 0)
                if (inputs == 0 && buttons == 0 && textLen < 12) {
                    blankDetected = true
                    isErrorStatus = true
                    statusText = if (lastConsoleError.isNotBlank()) {
                        "Instagram rendered blank ($lastConsoleError). Try Desktop or Paste Cookies."
                    } else {
                        "Instagram rendered a blank page on this WebView. Try Desktop, Clear & Retry, or Paste Cookies."
                    }
                }
            }
        }
    }

    DisposableEffect(Unit) {
        onDispose {
            disposed = true
            // Wipe WebView cookies/storage/cache once sign-in closes so tokens live only in Keystore.
            runCatching {
                CookieManager.getInstance().removeAllCookies(null)
                CookieManager.getInstance().flush()
                WebStorage.getInstance().deleteAllData()
            }
            webViewRef?.apply {
                stopLoading()
                clearHistory()
                clearCache(true)
                destroy()
            }
            webViewRef = null
        }
    }

    Dialog(
        onDismissRequest = onDismiss,
        properties = DialogProperties(usePlatformDefaultWidth = false)
    ) {
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .background(VaultTokens.Void)
                .statusBarsPadding()
                .navigationBarsPadding()
                .imePadding(),
            color = VaultTokens.Void
        ) {
            Column(modifier = Modifier.fillMaxSize()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(VaultTokens.Surface)
                        .padding(start = 16.dp, end = 6.dp, top = 10.dp, bottom = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        modifier = Modifier.weight(1f)
                    ) {
                        Icon(Icons.Rounded.Lock, contentDescription = null, tint = VaultTokens.Ok, modifier = Modifier.size(18.dp))
                        Column {
                            Text(
                                "Instagram Sign In",
                                color = VaultTokens.InkPrimary,
                                fontWeight = FontWeight.SemiBold,
                                fontSize = 15.sp,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis
                            )
                            Text(
                                if (desktopMode) "Desktop view · Keystore only" else "Encrypted on device only",
                                color = VaultTokens.InkSecondary,
                                fontSize = 11.sp,
                                maxLines = 1
                            )
                        }
                    }
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        IconButton(onClick = { reloadLogin(useDesktop = !desktopMode, clearSiteData = false) }) {
                            Icon(
                                if (desktopMode) Icons.Rounded.Smartphone else Icons.Rounded.DesktopWindows,
                                contentDescription = if (desktopMode) "Switch to mobile view" else "Switch to desktop view",
                                tint = if (desktopMode) VaultTokens.AccentSoft else VaultTokens.InkSecondary,
                                modifier = Modifier.size(20.dp)
                            )
                        }
                        IconButton(onClick = {
                            pasteError = null
                            showPasteDialog = true
                        }) {
                            Icon(
                                Icons.Rounded.ContentPaste,
                                contentDescription = "Paste cookies",
                                tint = VaultTokens.InkSecondary,
                                modifier = Modifier.size(19.dp)
                            )
                        }
                        IconButton(onClick = { reloadLogin(useDesktop = desktopMode, clearSiteData = false) }) {
                            Icon(
                                Icons.Rounded.Refresh,
                                contentDescription = "Reload",
                                tint = VaultTokens.InkSecondary,
                                modifier = Modifier.size(20.dp)
                            )
                        }
                        IconButton(onClick = onDismiss) {
                            Icon(Icons.Rounded.Close, contentDescription = "Close", tint = VaultTokens.InkSecondary)
                        }
                    }
                }

                if (loading) {
                    LinearProgressIndicator(
                        progress = { progress.coerceIn(0.05f, 1f) },
                        modifier = Modifier.fillMaxWidth(),
                        color = VaultTokens.Accent,
                        trackColor = VaultTokens.Elevated
                    )
                }

                Text(
                    text = statusText,
                    color = if (isErrorStatus) VaultTokens.Warn else VaultTokens.InkSecondary,
                    fontSize = 12.sp,
                    lineHeight = 16.sp,
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(VaultTokens.Elevated, RoundedCornerShape(0.dp))
                        .padding(horizontal = 16.dp, vertical = 8.dp)
                )

                if (blankDetected || rendererCrashed) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .background(VaultTokens.Surface)
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        OutlinedButton(
                            onClick = { reloadLogin(useDesktop = true, clearSiteData = true) },
                            border = BorderStroke(1.dp, VaultTokens.Hairline),
                            shape = RoundedCornerShape(10.dp),
                            contentPadding = PaddingValues(horizontal = 10.dp, vertical = 6.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Text("Desktop", color = VaultTokens.InkPrimary, fontSize = 12.sp, maxLines = 1)
                        }
                        OutlinedButton(
                            onClick = { reloadLogin(useDesktop = desktopMode, clearSiteData = true) },
                            border = BorderStroke(1.dp, VaultTokens.Hairline),
                            shape = RoundedCornerShape(10.dp),
                            contentPadding = PaddingValues(horizontal = 10.dp, vertical = 6.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Text("Clear & Retry", color = VaultTokens.InkPrimary, fontSize = 12.sp, maxLines = 1)
                        }
                        Button(
                            onClick = {
                                pasteError = null
                                showPasteDialog = true
                            },
                            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent),
                            shape = RoundedCornerShape(10.dp),
                            contentPadding = PaddingValues(horizontal = 10.dp, vertical = 6.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Text("Paste Cookies", color = VaultTokens.InkPrimary, fontSize = 12.sp, maxLines = 1)
                        }
                    }
                }

                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    if (rendererCrashed) {
                        Column(
                            modifier = Modifier
                                .fillMaxSize()
                                .background(VaultTokens.Void)
                                .padding(24.dp),
                            verticalArrangement = Arrangement.Center,
                            horizontalAlignment = Alignment.CenterHorizontally
                        ) {
                            Text(
                                "WebView stopped unexpectedly",
                                color = VaultTokens.InkPrimary,
                                fontWeight = FontWeight.SemiBold,
                                fontSize = 16.sp
                            )
                            Spacer(Modifier.height(6.dp))
                            Text(
                                "Close and reopen Sign In, or paste session cookies from your browser.",
                                color = VaultTokens.InkSecondary,
                                fontSize = 13.sp
                            )
                            Spacer(Modifier.height(14.dp))
                            Button(
                                onClick = {
                                    pasteError = null
                                    showPasteDialog = true
                                },
                                colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent)
                            ) {
                                Text("Paste Session Cookies")
                            }
                        }
                    } else {
                        AndroidView(
                            modifier = Modifier.fillMaxSize(),
                            factory = { context ->
                                WebView(context).apply {
                                    webViewRef = this
                                    setBackgroundColor(Color.parseColor("#06070A"))
                                    val systemUa = runCatching { WebSettings.getDefaultUserAgent(context) }
                                        .getOrDefault(settings.userAgentString.orEmpty())
                                    defaultUa = systemUa

                                    settings.javaScriptEnabled = true
                                    settings.domStorageEnabled = true
                                    @Suppress("DEPRECATION")
                                    settings.databaseEnabled = true
                                    settings.useWideViewPort = true
                                    settings.loadWithOverviewMode = true
                                    settings.cacheMode = WebSettings.LOAD_DEFAULT
                                    settings.mediaPlaybackRequiresUserGesture = true
                                    settings.javaScriptCanOpenWindowsAutomatically = true
                                    settings.setSupportMultipleWindows(true)
                                    settings.allowFileAccess = false
                                    settings.allowContentAccess = false
                                    @Suppress("DEPRECATION")
                                    settings.allowFileAccessFromFileURLs = false
                                    @Suppress("DEPRECATION")
                                    settings.allowUniversalAccessFromFileURLs = false
                                    settings.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
                                    settings.safeBrowsingEnabled = true
                                    // Prevent MIUI/Android forced dark transforms from hiding form controls.
                                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                                        settings.isAlgorithmicDarkeningAllowed = false
                                    } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                                        @Suppress("DEPRECATION")
                                        settings.forceDark = WebSettings.FORCE_DARK_OFF
                                    }
                                    settings.userAgentString = buildAuthUserAgent(systemUa, desktop = false)

                                    val cm = CookieManager.getInstance()
                                    cm.setAcceptCookie(true)
                                    // Required for Meta Accounts Center cross-domain login/2FA cookies; wiped on dispose.
                                    cm.setAcceptThirdPartyCookies(this, true)

                                    webChromeClient = object : WebChromeClient() {
                                        override fun onProgressChanged(view: WebView?, newProgress: Int) {
                                            progress = (newProgress / 100f).coerceIn(0.05f, 1f)
                                            loading = newProgress < 100
                                        }

                                        override fun onConsoleMessage(consoleMessage: ConsoleMessage?): Boolean {
                                            if (consoleMessage?.messageLevel() == ConsoleMessage.MessageLevel.ERROR) {
                                                val msg = consoleMessage.message()?.trim().orEmpty()
                                                if (msg.isNotBlank() && lastConsoleError.isBlank()) {
                                                    lastConsoleError = msg.take(80)
                                                }
                                            }
                                            return false
                                        }

                                        override fun onCreateWindow(
                                            view: WebView?,
                                            isDialog: Boolean,
                                            isUserGesture: Boolean,
                                            resultMsg: Message?
                                        ): Boolean {
                                            val hostView = view ?: return false
                                            if (disposed || resultMsg == null) return false
                                            val transport = resultMsg.obj as? WebView.WebViewTransport ?: return false
                                            val popup = WebView(hostView.context)
                                            popup.webViewClient = object : WebViewClient() {
                                                override fun shouldOverrideUrlLoading(
                                                    pView: WebView?,
                                                    req: WebResourceRequest?
                                                ): Boolean {
                                                    val uri = req?.url
                                                    if (uri != null && isAllowedAuthUrl(uri.scheme, uri.host)) {
                                                        hostView.loadUrl(uri.toString())
                                                    }
                                                    pView?.post { runCatching { pView.destroy() } }
                                                    return true
                                                }
                                            }
                                            transport.webView = popup
                                            resultMsg.sendToTarget()
                                            return true
                                        }
                                    }

                                    webViewClient = object : WebViewClient() {
                                        override fun shouldOverrideUrlLoading(
                                            view: WebView?,
                                            request: WebResourceRequest?
                                        ): Boolean {
                                            val uri = request?.url ?: return true
                                            if (!request.isForMainFrame && uri.toString() == "about:blank") {
                                                return false
                                            }
                                            val allowed = isAllowedAuthUrl(uri.scheme, uri.host)
                                            if (!allowed && request.isForMainFrame) {
                                                val host = uri.host.orEmpty()
                                                if (uri.scheme.equals("https", ignoreCase = true) && host.isNotBlank()) {
                                                    isErrorStatus = true
                                                    statusText = "Blocked external redirect to $host"
                                                }
                                            }
                                            return !allowed
                                        }

                                        override fun onPageStarted(view: WebView?, url: String?, favicon: Bitmap?) {
                                            loading = true
                                            blankDetected = false
                                        }

                                        override fun doUpdateVisitedHistory(view: WebView?, url: String?, isReload: Boolean) {
                                            super.doUpdateVisitedHistory(view, url, isReload)
                                            tryCaptureCookies(flushFirst = false)
                                        }

                                        override fun onReceivedError(
                                            view: WebView?,
                                            request: WebResourceRequest?,
                                            error: WebResourceError?
                                        ) {
                                            if (request?.isForMainFrame == true) {
                                                loading = false
                                                blankDetected = true
                                                isErrorStatus = true
                                                statusText = "Could not load Instagram (${error?.description ?: "network error"})"
                                            }
                                        }

                                        override fun onReceivedHttpError(
                                            view: WebView?,
                                            request: WebResourceRequest?,
                                            errorResponse: WebResourceResponse?
                                        ) {
                                            if (request?.isForMainFrame == true && (errorResponse?.statusCode ?: 0) >= 400) {
                                                loading = false
                                                blankDetected = true
                                                isErrorStatus = true
                                                statusText = "Instagram returned HTTP ${errorResponse?.statusCode}. Try Desktop or Paste Cookies."
                                            }
                                        }

                                        override fun onReceivedSslError(
                                            view: WebView?,
                                            handler: SslErrorHandler?,
                                            error: SslError?
                                        ) {
                                            // Never bypass TLS errors on login traffic.
                                            handler?.cancel()
                                            loading = false
                                            isErrorStatus = true
                                            statusText = "Blocked insecure TLS connection. Check device date/time or network."
                                        }

                                        override fun onRenderProcessGone(
                                            view: WebView?,
                                            detail: RenderProcessGoneDetail?
                                        ): Boolean {
                                            loading = false
                                            rendererCrashed = true
                                            isErrorStatus = true
                                            statusText = "WebView renderer stopped. Use Paste Cookies or reopen Sign In."
                                            webViewRef = null
                                            runCatching { view?.destroy() }
                                            return true
                                        }

                                        override fun onPageFinished(view: WebView?, url: String?) {
                                            loading = false
                                            progress = 1f
                                            loadGeneration++
                                            tryCaptureCookies(flushFirst = true)
                                        }
                                    }

                                    // Wait briefly for any prior async cookie wipe on dispose before loading fresh.
                                    var loaded = false
                                    val startLoad = {
                                        if (!loaded && !disposed) {
                                            loaded = true
                                            loadUrl(IG_LOGIN_URL)
                                        }
                                    }
                                    runCatching {
                                        cm.removeAllCookies {
                                            post { startLoad() }
                                        }
                                        postDelayed({ startLoad() }, 350L)
                                    }.onFailure { startLoad() }
                                }
                            }
                        )
                    }
                }
            }
        }
    }

    if (showPasteDialog) {
        AlertDialog(
            onDismissRequest = { showPasteDialog = false },
            containerColor = VaultTokens.Surface,
            title = { Text("Paste Instagram Cookies", color = VaultTokens.InkPrimary) },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text(
                        "Paste either Netscape cookies.txt or a cookie header containing sessionid and ds_user_id.",
                        color = VaultTokens.InkSecondary,
                        fontSize = 12.sp
                    )
                    OutlinedTextField(
                        value = pasteInput,
                        onValueChange = {
                            pasteInput = it
                            pasteError = null
                        },
                        placeholder = {
                            Text(
                                "sessionid=...; ds_user_id=...",
                                color = VaultTokens.InkTertiary,
                                fontSize = 12.sp
                            )
                        },
                        minLines = 3,
                        maxLines = 6,
                        isError = pasteError != null,
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedBorderColor = VaultTokens.Accent,
                            unfocusedBorderColor = VaultTokens.Hairline,
                            focusedTextColor = VaultTokens.InkPrimary,
                            unfocusedTextColor = VaultTokens.InkPrimary,
                            focusedContainerColor = VaultTokens.Elevated,
                            unfocusedContainerColor = VaultTokens.Elevated
                        ),
                        modifier = Modifier.fillMaxWidth()
                    )
                    if (pasteError != null) {
                        Text(pasteError.orEmpty(), color = VaultTokens.Error, fontSize = 11.sp)
                    }
                }
            },
            confirmButton = {
                Button(
                    onClick = {
                        val netscape = parseManualCookies(pasteInput)
                        if (netscape == null) {
                            pasteError = "Missing valid sessionid or numeric ds_user_id."
                            return@Button
                        }
                        submitNetscape(netscape) { ok, msg ->
                            if (ok) {
                                showPasteDialog = false
                                pasteInput = ""
                            } else {
                                pasteError = msg
                            }
                        }
                    },
                    colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent)
                ) {
                    Text("Verify & Save")
                }
            },
            dismissButton = {
                TextButton(onClick = { showPasteDialog = false }) {
                    Text("Cancel", color = VaultTokens.InkSecondary)
                }
            }
        )
    }
}

/**
 * Derives a clean browser UA from the device's real System WebView UA so Sec-CH-UA
 * client hints stay aligned with the actual Chromium engine version.
 */
private fun buildAuthUserAgent(defaultUa: String, desktop: Boolean): String {
    if (desktop) {
        val chromeVer = Regex("""Chrome/(\d+\.\d+\.\d+\.\d+)""").find(defaultUa)?.groupValues?.get(1)
            ?: "131.0.0.0"
        return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/$chromeVer Safari/537.36"
    }
    return defaultUa
        .replace("; wv)", ")")
        .replace("; wv ", " ")
        .replace("Version/4.0 ", "")
        .trim()
}

private fun parseJsJsonString(raw: String?): String {
    if (raw.isNullOrBlank() || raw == "null") return ""
    return runCatching {
        if (raw.startsWith("\"") && raw.endsWith("\"")) {
            JSONObject("{\"v\":$raw}").getString("v")
        } else {
            raw
        }
    }.getOrDefault("")
}

private fun isAllowedAuthUrl(scheme: String?, host: String?): Boolean {
    if (!scheme.equals("https", ignoreCase = true) || host.isNullOrBlank()) return false
    val h = host.lowercase()
    return h == "instagram.com" || h.endsWith(".instagram.com") ||
        h == "facebook.com" || h.endsWith(".facebook.com") ||
        h == "fbsbx.com" || h.endsWith(".fbsbx.com") ||
        h == "meta.com" || h.endsWith(".meta.com") ||
        h == "cdninstagram.com" || h.endsWith(".cdninstagram.com") ||
        h == "fbcdn.net" || h.endsWith(".fbcdn.net") ||
        h == "recaptcha.net" || h.endsWith(".recaptcha.net") ||
        h == "gstatic.com" || h.endsWith(".gstatic.com") ||
        h == "google.com" || h.endsWith(".google.com")
}

private fun sanitizeCookieToken(raw: String): String =
    raw.replace("\r", "").replace("\n", "").replace("\t", "").trim()

/**
 * Accepts either Netscape cookies.txt text or a raw Cookie header string
 * containing sessionid and numeric ds_user_id.
 */
private fun parseManualCookies(rawInput: String): String? {
    val trimmed = rawInput.trim()
    if (trimmed.isEmpty()) return null
    val looksNetscape = trimmed.lines().any { !it.trim().startsWith("#") && it.contains('\t') }
    if (looksNetscape) {
        val pairs = mutableMapOf<String, String>()
        val cleanLines = mutableListOf("# Netscape HTTP Cookie File")
        trimmed.lines().forEach { line ->
            val l = line.trim()
            if (l.isEmpty() || l.startsWith("#")) return@forEach
            val parts = l.split('\t')
            if (parts.size < 7) return@forEach
            val domain = sanitizeCookieToken(parts[0])
            val name = sanitizeCookieToken(parts[5])
            val value = sanitizeCookieToken(parts[6])
            if (domain.isEmpty() || name.isEmpty() || value.isEmpty()) return@forEach
            if (!domain.contains("instagram.com", ignoreCase = true)) return@forEach
            pairs[name] = value
            cleanLines.add(
                listOf(
                    domain,
                    sanitizeCookieToken(parts[1]).ifEmpty { "TRUE" },
                    sanitizeCookieToken(parts[2]).ifEmpty { "/" },
                    sanitizeCookieToken(parts[3]).ifEmpty { "TRUE" },
                    sanitizeCookieToken(parts[4]).ifEmpty {
                        ((System.currentTimeMillis() / 1000L) + (90L * 24L * 3600L)).toString()
                    },
                    name,
                    value
                ).joinToString("\t")
            )
        }
        val sessionId = pairs["sessionid"].orEmpty()
        val userId = pairs["ds_user_id"].orEmpty()
        if (sessionId.isBlank() || userId.isBlank() || !userId.all(Char::isDigit)) return null
        return cleanLines.joinToString("\n", postfix = "\n")
    }
    val header = trimmed.removePrefix("Cookie:").removePrefix("cookie:").trim()
    return cookieHeaderToNetscape(header)
}

/**
 * Converts a CookieManager header string into Netscape cookies.txt format only when
 * sessionid and ds_user_id are both present. Returns null otherwise.
 */
private fun cookieHeaderToNetscape(cookieHeader: String): String? {
    if (cookieHeader.isBlank()) return null
    val pairs = cookieHeader.split(";")
        .map { it.trim() }
        .mapNotNull { entry ->
            val idx = entry.indexOf('=')
            if (idx <= 0) null
            else sanitizeCookieToken(entry.substring(0, idx)) to sanitizeCookieToken(entry.substring(idx + 1))
        }
        .filter { it.first.isNotEmpty() && it.second.isNotEmpty() }
        .toMap()

    val sessionId = pairs["sessionid"].orEmpty()
    val userId = pairs["ds_user_id"].orEmpty()
    if (sessionId.isBlank() || userId.isBlank() || !userId.all(Char::isDigit)) return null

    val expiry = (System.currentTimeMillis() / 1000L) + (90L * 24L * 3600L)
    val sb = StringBuilder("# Netscape HTTP Cookie File\n")
    pairs.forEach { (name, value) ->
        sb.append(".instagram.com\tTRUE\t/\tTRUE\t")
            .append(expiry)
            .append('\t')
            .append(name)
            .append('\t')
            .append(value)
            .append('\n')
    }
    return sb.toString()
}
