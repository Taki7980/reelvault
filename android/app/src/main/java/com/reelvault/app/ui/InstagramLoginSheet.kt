package com.reelvault.app.ui

import android.annotation.SuppressLint
import android.graphics.Bitmap
import android.net.http.SslError
import android.webkit.CookieManager
import android.webkit.SslErrorHandler
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import kotlinx.coroutines.delay
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties

private const val IG_LOGIN_URL = "https://www.instagram.com/accounts/login/"

/**
 * Embedded WebView for manual Instagram authentication (including 2FA and checkpoints).
 * Once sessionid + ds_user_id exist after leaving /accounts/login, cookies are flushed,
 * converted to Netscape format, verified by Go, and persisted in Android Keystore.
 */
@SuppressLint("SetJavaScriptEnabled")
@Composable
fun InstagramLoginDialog(
    onCookiesCaptured: (String, (Boolean, String) -> Unit) -> Unit,
    onDismiss: () -> Unit
) {
    var statusText by remember { mutableStateOf("Sign in directly on Instagram. Password never leaves the WebView.") }
    var loading by remember { mutableStateOf(true) }
    var captured by remember { mutableStateOf(false) }
    var disposed by remember { mutableStateOf(false) }
    var webViewRef by remember { mutableStateOf<WebView?>(null) }

    fun tryCaptureCookies() {
        if (captured || disposed) return
        val combined = runCatching {
            val cm = CookieManager.getInstance()
            cm.flush()
            listOf(
                cm.getCookie("https://www.instagram.com").orEmpty(),
                cm.getCookie("https://instagram.com").orEmpty()
            ).filter { it.isNotBlank() }.joinToString("; ")
        }.getOrElse { err ->
            statusText = "WebView cookie error: ${err.message ?: "unavailable"}"
            return
        }
        val netscape = cookieHeaderToNetscape(combined) ?: return
        captured = true
        statusText = "Verifying session..."
        onCookiesCaptured(netscape) { ok, msg ->
            if (disposed) return@onCookiesCaptured
            if (ok) {
                onDismiss()
            } else {
                captured = false
                statusText = msg
            }
        }
    }

    // Instagram is a React SPA: login transitions via history.pushState and may not trigger onPageFinished.
    LaunchedEffect(Unit) {
        while (!captured && !disposed) {
            delay(1200L)
            tryCaptureCookies()
        }
    }

    DisposableEffect(Unit) {
        onDispose {
            disposed = true
            // Wipe WebView cookies/cache once sign-in flow closes so tokens live only in Keystore.
            runCatching {
                CookieManager.getInstance().removeAllCookies(null)
                CookieManager.getInstance().flush()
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
            modifier = Modifier.fillMaxSize(),
            color = VaultTokens.Void
        ) {
            Column(modifier = Modifier.fillMaxSize()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(VaultTokens.Surface)
                        .padding(horizontal = 16.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        Icon(Icons.Rounded.Lock, contentDescription = null, tint = VaultTokens.Ok)
                        Column {
                            Text(
                                "Instagram Sign In",
                                color = VaultTokens.InkPrimary,
                                fontWeight = FontWeight.SemiBold,
                                fontSize = 16.sp
                            )
                            Text(
                                "Encrypted on device only",
                                color = VaultTokens.InkSecondary,
                                fontSize = 11.sp
                            )
                        }
                    }
                    IconButton(onClick = onDismiss) {
                        Icon(Icons.Rounded.Close, contentDescription = "Close", tint = VaultTokens.InkSecondary)
                    }
                }

                if (loading) {
                    LinearProgressIndicator(
                        modifier = Modifier.fillMaxWidth(),
                        color = VaultTokens.Accent,
                        trackColor = VaultTokens.Elevated
                    )
                }

                Text(
                    text = statusText,
                    color = VaultTokens.InkSecondary,
                    fontSize = 12.sp,
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(VaultTokens.Elevated, RoundedCornerShape(0.dp))
                        .padding(horizontal = 16.dp, vertical = 8.dp)
                )

                AndroidView(
                    modifier = Modifier
                        .weight(1f)
                        .fillMaxWidth(),
                    factory = { context ->
                        WebView(context).apply {
                            webViewRef = this
                            settings.javaScriptEnabled = true
                            settings.domStorageEnabled = true
                            settings.allowFileAccess = false
                            settings.allowContentAccess = false
                            @Suppress("DEPRECATION")
                            settings.allowFileAccessFromFileURLs = false
                            @Suppress("DEPRECATION")
                            settings.allowUniversalAccessFromFileURLs = false
                            settings.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
                            settings.safeBrowsingEnabled = true
                            settings.setSupportMultipleWindows(false)
                            settings.userAgentString =
                                "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"

                            val cm = CookieManager.getInstance()
                            cm.setAcceptCookie(true)
                            // Required for Meta Accounts Center cross-domain login/2FA cookies; wiped on dispose.
                            cm.setAcceptThirdPartyCookies(this, true)

                            webViewClient = object : WebViewClient() {
                                override fun shouldOverrideUrlLoading(
                                    view: WebView?,
                                    request: WebResourceRequest?
                                ): Boolean {
                                    val uri = request?.url ?: return true
                                    return !isAllowedAuthUrl(uri.scheme, uri.host)
                                }

                                override fun onPageStarted(view: WebView?, url: String?, favicon: Bitmap?) {
                                    loading = true
                                }

                                override fun doUpdateVisitedHistory(view: WebView?, url: String?, isReload: Boolean) {
                                    super.doUpdateVisitedHistory(view, url, isReload)
                                    tryCaptureCookies()
                                }

                                override fun onReceivedError(
                                    view: WebView?,
                                    request: WebResourceRequest?,
                                    error: WebResourceError?
                                ) {
                                    if (request?.isForMainFrame == true) {
                                        loading = false
                                        statusText = "Could not load Instagram (${error?.description ?: "network error"})"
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
                                    statusText = "Blocked insecure TLS connection. Check device date/time or network."
                                }

                                override fun onPageFinished(view: WebView?, url: String?) {
                                    loading = false
                                    tryCaptureCookies()
                                }
                            }
                            loadUrl(IG_LOGIN_URL)
                        }
                    }
                )
                Spacer(modifier = Modifier.height(12.dp))
            }
        }
    }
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
