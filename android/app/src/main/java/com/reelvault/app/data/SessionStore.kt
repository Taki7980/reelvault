package com.reelvault.app.data

import android.content.Context
import android.content.SharedPreferences
import androidx.security.crypto.EncryptedSharedPreferences
import androidx.security.crypto.MasterKey
import org.json.JSONArray

data class AppPrefs(
    val format: String = "folder",      // "folder" or "zip"
    val layout: String = "clean",       // "clean", "organized", "flat"
    val mode: String = "balanced",      // "safe", "balanced", "fast"
    val mediaFilter: String = "all",    // "all", "photos", "videos"
    val maxCount: Int = 0,              // 0 = unlimited
    val includePosts: Boolean = true,
    val includeReels: Boolean = true,
    val includeReposts: Boolean = true,
    val includeStories: Boolean = false,
    val includeHighlights: Boolean = false,
    val includeTagged: Boolean = false,
    val dedupeReels: Boolean = true,
    val allowPrivate: Boolean = false,
    val hideFromGallery: Boolean = true,
    val proxyUrl: String = "",
    val cloudTreeUri: String = "",
    val autoUploadCloud: Boolean = false,
    val autoDeleteAfterCloud: Boolean = false,
    val recentTargets: List<String> = emptyList()
)

data class SessionInfo(
    val authenticated: Boolean = false,
    val userId: String = "",
    val expiresAt: String = "",
    val cookieCount: Int = 0
)

/**
 * Hardware-backed storage for Instagram Netscape cookies and non-secret app preferences.
 * Raw cookie values are never logged or written to plaintext files.
 */
class SessionStore(context: Context) {
    private val securePrefs: SharedPreferences? by lazy {
        createEncryptedPrefs(context.applicationContext)
    }

    private fun createEncryptedPrefs(appCtx: Context): SharedPreferences? {
        fun open(): SharedPreferences {
            val masterKey = MasterKey.Builder(appCtx)
                .setKeyScheme(MasterKey.KeyScheme.AES256_GCM)
                .build()
            return EncryptedSharedPreferences.create(
                appCtx,
                SECURE_PREFS_NAME,
                masterKey,
                EncryptedSharedPreferences.PrefKeyEncryptionScheme.AES256_SIV,
                EncryptedSharedPreferences.PrefValueEncryptionScheme.AES256_GCM
            )
        }
        return try {
            open()
        } catch (_: Exception) {
            // Recover from invalidated Android Keystore entries without falling back to plaintext storage.
            runCatching { appCtx.deleteSharedPreferences(SECURE_PREFS_NAME) }
            runCatching { open() }.getOrNull()
        }
    }

    private val appPrefs: SharedPreferences =
        context.applicationContext.getSharedPreferences("reelvault_prefs", Context.MODE_PRIVATE)

    fun saveCookiesNetscape(netscape: String): Boolean {
        val prefs = securePrefs ?: return false
        return runCatching {
            prefs.edit().putString(KEY_COOKIES, netscape).commit()
        }.getOrDefault(false)
    }

    fun loadCookiesNetscape(): String {
        val prefs = securePrefs ?: return ""
        return runCatching {
            prefs.getString(KEY_COOKIES, "") ?: ""
        }.getOrDefault("")
    }

    fun clearCookies() {
        val prefs = securePrefs ?: return
        runCatching {
            prefs.edit().remove(KEY_COOKIES).commit()
        }
    }

    fun isSecureStoreAvailable(): Boolean = securePrefs != null

    fun loadPrefs(): AppPrefs {
        val recentsJson = appPrefs.getString(KEY_RECENTS, "[]") ?: "[]"
        val recents = runCatching {
            val arr = JSONArray(recentsJson)
            buildList {
                for (i in 0 until arr.length()) {
                    arr.optString(i).takeIf { it.isNotBlank() }?.let(::add)
                }
            }
        }.getOrDefault(emptyList())

        val format = (appPrefs.getString(KEY_FORMAT, "folder") ?: "folder")
            .takeIf { it == "folder" || it == "zip" } ?: "folder"
        val layout = (appPrefs.getString(KEY_LAYOUT, "clean") ?: "clean")
            .takeIf { it == "clean" || it == "organized" || it == "flat" } ?: "clean"
        val mode = (appPrefs.getString(KEY_MODE, "balanced") ?: "balanced")
            .takeIf { it == "safe" || it == "balanced" || it == "fast" } ?: "balanced"
        val mediaFilter = (appPrefs.getString(KEY_MEDIA_FILTER, "all") ?: "all")
            .takeIf { it == "all" || it == "photos" || it == "videos" } ?: "all"

        return AppPrefs(
            format = format,
            layout = layout,
            mode = mode,
            mediaFilter = mediaFilter,
            maxCount = appPrefs.getInt(KEY_MAX_COUNT, 0).coerceAtLeast(0),
            includePosts = appPrefs.getBoolean(KEY_POSTS, true),
            includeReels = appPrefs.getBoolean(KEY_REELS, true),
            includeReposts = appPrefs.getBoolean(KEY_REPOSTS, true),
            includeStories = appPrefs.getBoolean(KEY_STORIES, false),
            includeHighlights = appPrefs.getBoolean(KEY_HIGHLIGHTS, false),
            includeTagged = appPrefs.getBoolean(KEY_TAGGED, false),
            // Legacy include_igtv preferences stored by older versions are ignored safely.
            dedupeReels = appPrefs.getBoolean(KEY_DEDUPE_REELS, true),
            allowPrivate = appPrefs.getBoolean(KEY_ALLOW_PRIVATE, false),
            hideFromGallery = appPrefs.getBoolean(KEY_HIDE_GALLERY, true),
            proxyUrl = appPrefs.getString(KEY_PROXY, "") ?: "",
            cloudTreeUri = appPrefs.getString(KEY_CLOUD_TREE, "") ?: "",
            autoUploadCloud = appPrefs.getBoolean(KEY_AUTO_CLOUD, false),
            autoDeleteAfterCloud = appPrefs.getBoolean(KEY_AUTO_DELETE_CLOUD, false),
            recentTargets = recents
        )
    }

    fun savePrefs(prefs: AppPrefs) {
        val arr = JSONArray()
        prefs.recentTargets.take(12).forEach { arr.put(it) }
        appPrefs.edit()
            .putString(KEY_FORMAT, prefs.format)
            .putString(KEY_LAYOUT, prefs.layout)
            .putString(KEY_MODE, prefs.mode)
            .putString(KEY_MEDIA_FILTER, prefs.mediaFilter)
            .putInt(KEY_MAX_COUNT, prefs.maxCount)
            .putBoolean(KEY_POSTS, prefs.includePosts)
            .putBoolean(KEY_REELS, prefs.includeReels)
            .putBoolean(KEY_REPOSTS, prefs.includeReposts)
            .putBoolean(KEY_STORIES, prefs.includeStories)
            .putBoolean(KEY_HIGHLIGHTS, prefs.includeHighlights)
            .putBoolean(KEY_TAGGED, prefs.includeTagged)
            .putBoolean(KEY_DEDUPE_REELS, prefs.dedupeReels)
            .putBoolean(KEY_ALLOW_PRIVATE, prefs.allowPrivate)
            .putBoolean(KEY_HIDE_GALLERY, prefs.hideFromGallery)
            .putString(KEY_PROXY, prefs.proxyUrl)
            .putString(KEY_CLOUD_TREE, prefs.cloudTreeUri)
            .putBoolean(KEY_AUTO_CLOUD, prefs.autoUploadCloud)
            .putBoolean(KEY_AUTO_DELETE_CLOUD, prefs.autoDeleteAfterCloud)
            .putString(KEY_RECENTS, arr.toString())
            .apply()
    }

    fun pushRecentTarget(raw: String) {
        val clean = raw.trim()
        if (clean.isEmpty()) return
        val current = loadPrefs()
        val updated = listOf(clean) + current.recentTargets.filterNot { it.equals(clean, ignoreCase = true) }
        savePrefs(current.copy(recentTargets = updated.take(12)))
    }

    fun saveQueueJson(json: String) {
        appPrefs.edit().putString(KEY_QUEUE, json).commit()
    }

    fun loadQueueJson(): String = appPrefs.getString(KEY_QUEUE, "[]") ?: "[]"

    fun saveFailedJson(json: String) {
        appPrefs.edit().putString(KEY_FAILED, json).commit()
    }

    fun loadFailedJson(): String = appPrefs.getString(KEY_FAILED, "[]") ?: "[]"

    companion object {
        private const val SECURE_PREFS_NAME = "reelvault_secure_session"
        private const val KEY_COOKIES = "ig_cookies_netscape"
        private const val KEY_FORMAT = "format"
        private const val KEY_LAYOUT = "layout"
        private const val KEY_MODE = "mode"
        private const val KEY_MEDIA_FILTER = "media_filter"
        private const val KEY_MAX_COUNT = "max_count"
        private const val KEY_POSTS = "include_posts"
        private const val KEY_REELS = "include_reels"
        private const val KEY_REPOSTS = "include_reposts"
        private const val KEY_STORIES = "include_stories"
        private const val KEY_HIGHLIGHTS = "include_highlights"
        private const val KEY_TAGGED = "include_tagged"
        private const val KEY_DEDUPE_REELS = "dedupe_reels"
        private const val KEY_ALLOW_PRIVATE = "allow_private"
        private const val KEY_HIDE_GALLERY = "hide_from_gallery"
        private const val KEY_PROXY = "proxy_url"
        private const val KEY_CLOUD_TREE = "cloud_tree_uri"
        private const val KEY_AUTO_CLOUD = "auto_upload_cloud"
        private const val KEY_AUTO_DELETE_CLOUD = "auto_delete_after_cloud"
        private const val KEY_RECENTS = "recent_targets"
        private const val KEY_QUEUE = "persisted_queue"
        private const val KEY_FAILED = "persisted_failed"
    }
}
