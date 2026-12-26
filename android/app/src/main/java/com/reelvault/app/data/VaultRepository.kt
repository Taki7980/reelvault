package com.reelvault.app.data

import android.content.ContentValues
import android.content.Context
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Engine
import mobile.Mobile
import mobile.ProgressListener
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.util.UUID

data class VaultProfileItem(
    val username: String,
    val path: String,
    val mediaCount: Int,
    val sizeBytes: Long,
    val avatarPath: String,
    val isZip: Boolean
)

data class VaultMediaItem(
    val path: String,
    val name: String,
    val section: String,
    val isVideo: Boolean,
    val sizeBytes: Long,
    val modifiedUnix: Long
)

data class SearchHit(
    val section: String,
    val username: String,
    val caption: String,
    val filePath: String
)

data class ActiveProgress(
    val target: String = "",
    val phase: String = "idle",
    val section: String = "",
    val sectionIndex: Int = 0,
    val sectionTotal: Int = 0,
    val doneItems: Long = 0,
    val totalItems: Long = 0,
    val downloaded: Long = 0,
    val skipped: Long = 0,
    val failed: Long = 0,
    val speedBps: Double = 0.0,
    val etaSeconds: Double = 0.0,
    val donePercent: Double = 0.0,
    val message: String = ""
) {
    val isActive: Boolean
        get() = phase == "lookup" || phase == "scanning" || phase == "download" || phase == "zip" || phase == "organize"
}

data class QueuedJob(
    val id: String = UUID.randomUUID().toString(),
    val target: String,
    val format: String,
    val layout: String,
    val mode: String,
    val sections: List<String>,
    val mediaFilter: String = "all",
    val maxCount: Int = 0,
    val dedupeReels: Boolean = true,
    val allowPrivate: Boolean,
    val proxyUrl: String = "",
    val fastUpdate: Boolean = false
)

data class VaultUiState(
    val prefs: AppPrefs = AppPrefs(),
    val session: SessionInfo = SessionInfo(),
    val profiles: List<VaultProfileItem> = emptyList(),
    val active: ActiveProgress = ActiveProgress(),
    val queue: List<QueuedJob> = emptyList(),
    val lastError: String? = null,
    val lastNotice: String? = null,
    val isLoadingVault: Boolean = false
)

/**
 * Application-scoped singleton wrapping the Go mobile engine.
 * Keeps SQLite/FTS5 in persistent filesDir (never cacheDir) and archives in
 * app-specific external files for zero-permission POSIX access.
 */
object VaultRepository {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    @Volatile
    private var initialized = false
    private lateinit var appContext: Context
    private lateinit var sessionStore: SessionStore
    private lateinit var engine: Engine

    val outputDir: File
        get() {
            val base = appContext.getExternalFilesDir(null) ?: appContext.filesDir
            return File(base, "ReelVault").apply { mkdirs() }
        }

    private val _state = MutableStateFlow(VaultUiState())
    val state: StateFlow<VaultUiState> = _state.asStateFlow()

    fun init(context: Context) {
        if (initialized) return
        synchronized(this) {
            if (initialized) return
            appContext = context.applicationContext
            sessionStore = SessionStore(appContext)
            // Persistent filesDir prevents Android cache cleanup from wiping the FTS5 index.
            val dataDir = File(appContext.filesDir, "reelvault_data").apply { mkdirs() }
            engine = Mobile.newEngine(dataDir.absolutePath)
            val prefs = sessionStore.loadPrefs()
            _state.update { it.copy(prefs = prefs) }
            initialized = true
            scope.launch {
                runCatching { Mobile.setNoMedia(outputDir.absolutePath, prefs.hideFromGallery) }
                refreshSession()
                refreshVault()
            }
        }
    }

    fun updatePrefs(transform: (AppPrefs) -> AppPrefs) {
        val updated = transform(_state.value.prefs)
        sessionStore.savePrefs(updated)
        _state.update { it.copy(prefs = updated) }
        scope.launch {
            runCatching { Mobile.setNoMedia(outputDir.absolutePath, updated.hideFromGallery) }
        }
    }

    fun saveCookiesAndVerify(netscape: String, onVerified: (Boolean, String) -> Unit = { _, _ -> }) {
        scope.launch {
            val info = runCatching {
                val raw = Mobile.checkSession(netscape)
                parseSession(raw)
            }.getOrElse {
                withContext(Dispatchers.Main) { onVerified(false, it.message ?: "Cookie check failed") }
                return@launch
            }
            if (info.authenticated) {
                sessionStore.saveCookiesNetscape(netscape)
                _state.update { it.copy(session = info, lastNotice = "Instagram session verified") }
                withContext(Dispatchers.Main) { onVerified(true, "Verified") }
            } else {
                withContext(Dispatchers.Main) { onVerified(false, "Session cookies incomplete") }
            }
        }
    }

    fun clearSession() {
        sessionStore.clearCookies()
        _state.update { it.copy(session = SessionInfo(), lastNotice = "Session cleared") }
    }

    suspend fun refreshSession() = withContext(Dispatchers.IO) {
        val cookies = sessionStore.loadCookiesNetscape()
        val info = runCatching { parseSession(Mobile.checkSession(cookies)) }
            .getOrDefault(SessionInfo())
        _state.update { it.copy(session = info) }
    }

    suspend fun refreshVault() = withContext(Dispatchers.IO) {
        _state.update { it.copy(isLoadingVault = true) }
        val items = runCatching {
            val raw = Mobile.listVault(outputDir.absolutePath)
            parseVaultProfiles(raw)
        }.getOrDefault(emptyList())
        _state.update { it.copy(profiles = items, isLoadingVault = false) }
    }

    suspend fun loadMedia(archiveDir: String): List<VaultMediaItem> = withContext(Dispatchers.IO) {
        runCatching {
            val raw = Mobile.listMedia(archiveDir)
            val arr = JSONArray(raw)
            buildList {
                for (i in 0 until arr.length()) {
                    val o = arr.getJSONObject(i)
                    add(
                        VaultMediaItem(
                            path = o.optString("path"),
                            name = o.optString("name"),
                            section = o.optString("section"),
                            isVideo = o.optBoolean("is_video"),
                            sizeBytes = o.optLong("size_bytes"),
                            modifiedUnix = o.optLong("modified_unix")
                        )
                    )
                }
            }.sortedByDescending { it.modifiedUnix }
        }.getOrDefault(emptyList())
    }

    suspend fun searchVault(query: String): List<SearchHit> = withContext(Dispatchers.IO) {
        if (query.isBlank()) return@withContext emptyList()
        runCatching {
            val raw = engine.searchVault(query, 40)
            val arr = JSONArray(raw)
            buildList {
                for (i in 0 until arr.length()) {
                    val o = arr.getJSONObject(i)
                    add(
                        SearchHit(
                            section = o.optString("section"),
                            username = o.optString("username"),
                            caption = o.optString("caption"),
                            filePath = o.optString("file_path")
                        )
                    )
                }
            }
        }.getOrDefault(emptyList())
    }

    fun enqueue(job: QueuedJob) {
        sessionStore.pushRecentTarget(job.target)
        _state.update {
            it.copy(
                prefs = sessionStore.loadPrefs(),
                queue = it.queue + job,
                lastError = null
            )
        }
    }

    fun removeFromQueue(jobId: String) {
        _state.update { s -> s.copy(queue = s.queue.filterNot { it.id == jobId }) }
    }

    fun popNextJob(): QueuedJob? {
        val current = _state.value.queue
        if (current.isEmpty()) return null
        val next = current.first()
        _state.update { it.copy(queue = it.queue.drop(1)) }
        return next
    }

    fun cancelActive() {
        engine.cancel()
        _state.update { it.copy(active = ActiveProgress(phase = "cancelled", message = "Cancelled")) }
    }

    suspend fun deleteArchive(item: VaultProfileItem) = withContext(Dispatchers.IO) {
        runCatching { Mobile.deleteArchive(item.path) }
            .onSuccess {
                _state.update { it.copy(lastNotice = "Deleted @${item.username}") }
                refreshVault()
            }
            .onFailure { err ->
                _state.update { it.copy(lastError = "Delete failed: ${err.message}") }
            }
    }

    fun clearBanner() {
        _state.update { it.copy(lastError = null, lastNotice = null) }
    }

    suspend fun runJobBlocking(job: QueuedJob) = withContext(Dispatchers.IO) {
        val cookies = sessionStore.loadCookiesNetscape()
        val sectionsArr = JSONArray().apply { job.sections.forEach(::put) }
        val cfg = JSONObject()
            .put("target", job.target)
            .put("output_dir", outputDir.absolutePath)
            .put("sections", sectionsArr)
            .put("format", job.format)
            .put("layout", job.layout)
            .put("mode", job.mode)
            .put("max_count", job.maxCount)
            .put("only_videos", job.mediaFilter == "videos")
            .put("only_photos", job.mediaFilter == "photos")
            .put("dedupe_reels", job.dedupeReels)
            .put("proxy_url", job.proxyUrl)
            .put("allow_private", job.allowPrivate)
            .put("fast_update", job.fastUpdate)
            .put("no_gallery", false)

        _state.update {
            it.copy(
                active = ActiveProgress(
                    target = job.target,
                    phase = "lookup",
                    message = "Connecting to ${job.target}..."
                ),
                lastError = null
            )
        }

        val listener = ProgressListener { eventJson ->
            runCatching {
                val o = JSONObject(eventJson)
                _state.update {
                    it.copy(
                        active = ActiveProgress(
                            target = job.target,
                            phase = o.optString("phase", "scanning"),
                            section = o.optString("section"),
                            sectionIndex = o.optInt("section_index"),
                            sectionTotal = o.optInt("section_total"),
                            doneItems = o.optLong("done_items"),
                            totalItems = o.optLong("total_items"),
                            downloaded = o.optLong("downloaded"),
                            skipped = o.optLong("skipped"),
                            failed = o.optLong("failed"),
                            speedBps = o.optDouble("speed_bps", 0.0),
                            etaSeconds = o.optDouble("eta_seconds", 0.0),
                            donePercent = o.optDouble("done_percent", 0.0),
                            message = o.optString("message")
                        )
                    )
                }
            }
        }

        val result = runCatching { engine.sync(cfg.toString(), cookies, listener) }
        result.onSuccess { raw ->
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            val downloaded = obj?.optLong("downloaded") ?: 0L
            val zipPath = obj?.optString("zip_path").orEmpty()
            val notice = if (zipPath.isNotBlank()) {
                "Saved $downloaded items to ZIP"
            } else {
                "Saved $downloaded items"
            }
            _state.update {
                it.copy(
                    active = ActiveProgress(phase = "done", target = job.target, message = notice),
                    lastNotice = notice
                )
            }
            refreshVault()
        }.onFailure { err ->
            val msg = err.message ?: "Archive stopped"
            _state.update {
                it.copy(
                    active = ActiveProgress(phase = "error", target = job.target, message = msg),
                    lastError = msg
                )
            }
            refreshVault()
        }
    }

    suspend fun exportZipToDownloads(file: File): Boolean = withContext(Dispatchers.IO) {
        if (!file.exists()) return@withContext false
        runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val values = ContentValues().apply {
                    put(MediaStore.Downloads.DISPLAY_NAME, file.name)
                    put(MediaStore.Downloads.MIME_TYPE, "application/zip")
                    put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/ReelVault")
                }
                val uri = appContext.contentResolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                    ?: return@withContext false
                appContext.contentResolver.openOutputStream(uri)?.use { out ->
                    file.inputStream().use { input -> input.copyTo(out) }
                } ?: return@withContext false
            } else {
                val destDir = File(
                    Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS),
                    "ReelVault"
                ).apply { mkdirs() }
                file.copyTo(File(destDir, file.name), overwrite = true)
            }
            _state.update { it.copy(lastNotice = "Exported ${file.name} to Downloads/ReelVault") }
            true
        }.getOrElse {
            _state.update { s -> s.copy(lastError = "Export failed: ${it.message}") }
            false
        }
    }

    private fun parseSession(raw: String): SessionInfo {
        val o = JSONObject(raw)
        return SessionInfo(
            authenticated = o.optBoolean("authenticated"),
            userId = o.optString("user_id"),
            expiresAt = o.optString("expires_at"),
            cookieCount = o.optInt("cookie_count")
        )
    }

    private fun parseVaultProfiles(raw: String): List<VaultProfileItem> {
        val arr = JSONArray(raw)
        return buildList {
            for (i in 0 until arr.length()) {
                val o = arr.getJSONObject(i)
                add(
                    VaultProfileItem(
                        username = o.optString("username"),
                        path = o.optString("path"),
                        mediaCount = o.optInt("media_count"),
                        sizeBytes = o.optLong("size_bytes"),
                        avatarPath = o.optString("avatar_path"),
                        isZip = o.optBoolean("is_zip")
                    )
                )
            }
        }
    }
}
