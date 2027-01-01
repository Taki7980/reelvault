package com.reelvault.app.data

import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.webkit.MimeTypeMap
import androidx.documentfile.provider.DocumentFile
import kotlinx.coroutines.CancellationException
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
    val pending: Long = 0,
    val speedBps: Double = 0.0,
    val etaSeconds: Double = 0.0,
    val donePercent: Double = 0.0,
    val waitUntilUnix: Long = 0L,
    val message: String = ""
) {
    val isActive: Boolean
        get() = phase == "lookup" || phase == "scanning" || phase == "download" || phase == "waiting" || phase == "zip" || phase == "organize" || phase == "upload"

    fun waitingSecondsRemaining(nowEpochSeconds: Long = System.currentTimeMillis() / 1000L): Long =
        (waitUntilUnix - nowEpochSeconds).coerceAtLeast(0L)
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
    val since: String = "",
    val until: String = "",
    val dedupeReels: Boolean = true,
    val allowPrivate: Boolean,
    val proxyUrl: String = "",
    val fastUpdate: Boolean = false
)

data class FailedJob(
    val job: QueuedJob,
    val reason: String
)

data class VaultUiState(
    val prefs: AppPrefs = AppPrefs(),
    val session: SessionInfo = SessionInfo(),
    val profiles: List<VaultProfileItem> = emptyList(),
    val active: ActiveProgress = ActiveProgress(),
    val queue: List<QueuedJob> = emptyList(),
    val failed: List<FailedJob> = emptyList(),
    val stopRequested: Boolean = false,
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
    private val queueLock = Any()
    private var engine: Engine? = null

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
            engine = runCatching { Mobile.newEngine(dataDir.absolutePath) }
                .onFailure { err ->
                    _state.update { it.copy(lastError = "Engine init failed: ${err.message}") }
                }
                .getOrNull()
            val prefs = sessionStore.loadPrefs()
            val savedQueue = decodeQueue(sessionStore.loadQueueJson())
            val savedFailed = decodeFailed(sessionStore.loadFailedJson())
            _state.update { it.copy(prefs = prefs, queue = savedQueue, failed = savedFailed) }
            initialized = true
            if (engine != null) {
                scope.launch {
                    runCatching { Mobile.setNoMedia(outputDir.absolutePath, prefs.hideFromGallery) }
                    refreshSession()
                    refreshVault()
                }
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
                val saved = sessionStore.saveCookiesNetscape(netscape)
                if (saved) {
                    _state.update { it.copy(session = info, lastNotice = "Instagram session verified") }
                    withContext(Dispatchers.Main) { onVerified(true, "Verified") }
                } else {
                    _state.update { it.copy(lastError = "Could not persist encrypted session on device") }
                    withContext(Dispatchers.Main) { onVerified(false, "Encrypted storage unavailable") }
                }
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
        val result = runCatching {
            val raw = Mobile.listVault(outputDir.absolutePath)
            parseVaultProfiles(raw)
        }.onFailure { if (it is CancellationException) throw it }
        result.onSuccess { items ->
            _state.update { it.copy(profiles = items, isLoadingVault = false) }
        }.onFailure { err ->
            _state.update { it.copy(isLoadingVault = false, lastError = "Could not read vault: ${err.message}") }
        }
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
        }.onFailure { err ->
            if (err is CancellationException) throw err
            _state.update { it.copy(lastError = "Could not load archive media: ${err.message}") }
        }.getOrDefault(emptyList())
    }

    suspend fun searchVault(query: String): List<SearchHit> = withContext(Dispatchers.IO) {
        val eng = engine ?: return@withContext emptyList()
        if (query.isBlank()) return@withContext emptyList()
        runCatching {
            val raw = eng.searchVault(query, 40)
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
        }.onFailure { err ->
            if (err is CancellationException) throw err
            _state.update { it.copy(lastError = "Search failed: ${err.message}") }
        }.getOrDefault(emptyList())
    }

    fun enqueue(job: QueuedJob) {
        synchronized(queueLock) {
            sessionStore.pushRecentTarget(job.target)
            _state.update {
                val next = it.queue + job
                persistQueue(next)
                it.copy(
                    prefs = sessionStore.loadPrefs(),
                    queue = next,
                    stopRequested = false,
                    lastError = null
                )
            }
        }
    }

    fun removeFromQueue(jobId: String) {
        synchronized(queueLock) {
            _state.update { s ->
                val next = s.queue.filterNot { it.id == jobId }
                persistQueue(next)
                s.copy(queue = next)
            }
        }
    }

    fun popNextJob(): QueuedJob? {
        synchronized(queueLock) {
            if (_state.value.stopRequested) return null
            val current = _state.value.queue
            if (current.isEmpty()) return null
            val next = current.first()
            val remaining = current.drop(1)
            persistQueue(remaining)
            _state.update { it.copy(queue = remaining) }
            return next
        }
    }

    fun skipActive() {
        engine?.cancel()
        _state.update { it.copy(active = ActiveProgress(phase = "cancelled", message = "Skipped")) }
    }

    fun cancelAll() {
        _state.update { it.copy(stopRequested = true) }
        engine?.cancel()
        _state.update { it.copy(active = ActiveProgress(phase = "cancelled", message = "Batch paused")) }
    }

    fun retryFailed() {
        synchronized(queueLock) {
            val toRetry = _state.value.failed.map { it.job }
            if (toRetry.isEmpty()) return
            persistFailed(emptyList())
            _state.update { s ->
                val next = s.queue + toRetry
                persistQueue(next)
                s.copy(queue = next, failed = emptyList(), stopRequested = false, lastError = null)
            }
        }
    }

    fun clearFailed() {
        synchronized(queueLock) {
            persistFailed(emptyList())
            _state.update { it.copy(failed = emptyList()) }
        }
    }

    fun reportError(message: String) {
        _state.update { it.copy(lastError = message) }
    }

    suspend fun lookupPreview(rawTarget: String): Result<String> = withContext(Dispatchers.IO) {
        val eng = engine ?: return@withContext Result.failure(IllegalStateException("Engine not initialized"))
        runCatching {
            val cookies = sessionStore.loadCookiesNetscape()
            val raw = eng.lookup(rawTarget.trim(), cookies, _state.value.prefs.mode, false, null)
            val o = JSONObject(raw)
            val prof = o.optJSONObject("profile")
            if (prof != null) {
                val handle = prof.optString("username", rawTarget)
                val priv = if (prof.optBoolean("is_private")) "Private" else "Public"
                val posts = prof.optLong("media_count", 0L)
                val followers = prof.optLong("follower_count", 0L)
                "@$handle · $priv · $posts posts · $followers followers"
            } else {
                "Media link ready to archive"
            }
        }.onFailure { if (it is CancellationException) throw it }
    }

    private fun isInsideOutputDir(path: String): Boolean = runCatching {
        val root = outputDir.canonicalPath + File.separator
        File(path).canonicalPath.startsWith(root)
    }.getOrDefault(false)

    suspend fun deleteArchive(item: VaultProfileItem) = withContext(Dispatchers.IO) {
        if (!isInsideOutputDir(item.path)) {
            _state.update { it.copy(lastError = "Refused delete outside vault directory") }
            return@withContext
        }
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
            .put("since", job.since)
            .put("until", job.until)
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
                            pending = o.optLong("pending"),
                            speedBps = o.optDouble("speed_bps", 0.0),
                            etaSeconds = o.optDouble("eta_seconds", 0.0),
                            donePercent = o.optDouble("done_percent", 0.0),
                            waitUntilUnix = o.optLong("wait_until_unix", 0L),
                            message = o.optString("message")
                        )
                    )
                }
            }
        }

        val eng = engine
        if (eng == null) {
            _state.update { it.copy(lastError = "Engine not initialized — restart the app") }
            return@withContext
        }
        val result = runCatching { eng.sync(cfg.toString(), cookies, listener) }
            .onFailure { if (it is CancellationException) throw it }
        result.onSuccess { raw ->
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            val downloaded = obj?.optLong("downloaded") ?: 0L
            val zipPath = obj?.optString("zip_path").orEmpty()
            val notice = if (zipPath.isNotBlank()) {
                "Saved $downloaded items to ZIP"
            } else {
                "Saved $downloaded items"
            }
            val currentPrefs = _state.value.prefs
            var finalNotice = notice
            var cloudFailed = false
            if (currentPrefs.autoUploadCloud && currentPrefs.cloudTreeUri.isNotBlank()) {
                val uploadPath = zipPath.ifBlank { obj?.optString("archive_dir").orEmpty() }
                if (uploadPath.isNotBlank()) {
                    _state.update {
                        it.copy(
                            active = ActiveProgress(
                                target = job.target,
                                phase = "upload",
                                message = "Uploading to selected folder…"
                            )
                        )
                    }
                    val uploaded = exportToCloudTree(currentPrefs.cloudTreeUri, File(uploadPath), job.target)
                    // Only remove local files after verified copy to the selected cloud folder.
                    if (uploaded && currentPrefs.autoDeleteAfterCloud) {
                        val deleted = isInsideOutputDir(uploadPath) &&
                            runCatching { Mobile.deleteArchive(uploadPath) }.isSuccess
                        finalNotice = if (deleted) "$notice · uploaded & cleared local copy" else "$notice · uploaded (local delete failed)"
                    } else if (!uploaded) {
                        cloudFailed = true
                    }
                }
            }
            if (!cloudFailed) {
                _state.update {
                    it.copy(
                        active = ActiveProgress(phase = "done", target = job.target, message = finalNotice),
                        lastNotice = finalNotice
                    )
                }
            } else {
                _state.update {
                    it.copy(lastNotice = "$notice · local copy kept (cloud upload failed)")
                }
            }
            refreshVault()
        }.onFailure { err ->
            val msg = err.message ?: "Archive stopped"
            val hitLimit = msg.contains("429") || msg.contains("rate", true) ||
                msg.contains("challenge", true) || msg.contains("checkpoint", true)
            synchronized(queueLock) {
                val updatedFailed = _state.value.failed + FailedJob(job, msg)
                persistFailed(updatedFailed)
                _state.update {
                    it.copy(
                        active = ActiveProgress(phase = "error", target = job.target, message = msg),
                        failed = updatedFailed,
                        stopRequested = it.stopRequested || hitLimit,
                        lastError = if (hitLimit) "Rate limit or challenge — queue paused: $msg" else msg
                    )
                }
            }
            refreshVault()
        }
    }

    suspend fun exportZipToDownloads(file: File): Boolean = withContext(Dispatchers.IO) {
        if (!file.exists()) {
            _state.update { it.copy(lastError = "ZIP file no longer exists on disk") }
            return@withContext false
        }
        var insertedUri: Uri? = null
        runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val values = ContentValues().apply {
                    put(MediaStore.Downloads.DISPLAY_NAME, file.name)
                    put(MediaStore.Downloads.MIME_TYPE, "application/zip")
                    put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/ReelVault")
                }
                val uri = appContext.contentResolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                    ?: error("Could not create MediaStore entry")
                insertedUri = uri
                val out = appContext.contentResolver.openOutputStream(uri)
                    ?: error("Could not open Downloads output stream")
                val copied = out.use { stream ->
                    file.inputStream().use { input -> input.copyTo(stream, bufferSize = 64 * 1024) }
                }
                if (copied != file.length()) {
                    error("Incomplete export ($copied/${file.length()} bytes)")
                }
            } else {
                val destDir = File(
                    Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS),
                    "ReelVault"
                ).apply { mkdirs() }
                file.copyTo(File(destDir, file.name), overwrite = true)
            }
            _state.update { it.copy(lastNotice = "Exported ${file.name} to Downloads/ReelVault") }
            true
        }.getOrElse { err ->
            if (err is CancellationException) {
                insertedUri?.let { runCatching { appContext.contentResolver.delete(it, null, null) } }
                throw err
            }
            // Remove orphan 0-byte or partial MediaStore entry on failure.
            insertedUri?.let { runCatching { appContext.contentResolver.delete(it, null, null) } }
            _state.update { s -> s.copy(lastError = "Export failed: ${err.message}") }
            false
        }
    }

    /**
     * Copies a ZIP file or archive directory into a user-selected Storage Access Framework
     * folder (including Google Drive, OneDrive, SD card, or any document provider).
     */
    suspend fun exportToCloudTree(
        treeUriStr: String,
        source: File,
        label: String = source.name
    ): Boolean = withContext(Dispatchers.IO) {
        if (!source.exists() || treeUriStr.isBlank()) return@withContext false
        runCatching {
            val root = DocumentFile.fromTreeUri(appContext, Uri.parse(treeUriStr))
                ?: error("Selected folder is no longer accessible")
            val files = if (source.isFile) listOf(source) else collectUploadFiles(source)
            val total = files.size.toLong()
            var done = 0L
            var lastEmitMs = 0L
            fun reportUpload(force: Boolean = false) {
                val now = System.currentTimeMillis()
                if (!force && done < total && now - lastEmitMs < 250L) return
                lastEmitMs = now
                val pct = if (total > 0) (done * 100.0) / total else 0.0
                _state.update {
                    it.copy(
                        active = ActiveProgress(
                            target = label,
                            phase = "upload",
                            section = "drive",
                            doneItems = done,
                            totalItems = total,
                            donePercent = pct,
                            message = "Uploading $done / $total files…"
                        )
                    )
                }
            }
            reportUpload(force = true)
            if (source.isFile) {
                copyFileToDocDir(source, root)
                done = 1L
                reportUpload(force = true)
            } else {
                val destSub = root.findFile(source.name)?.takeIf { it.isDirectory }
                    ?: root.createDirectory(source.name)
                    ?: error("Could not create folder ${source.name}")
                copyDirToDocDir(source, destSub) {
                    done++
                    reportUpload(force = done == total)
                }
            }
            _state.update {
                it.copy(
                    active = ActiveProgress(phase = "done", target = label, message = "Uploaded ${source.name}"),
                    lastNotice = "Uploaded ${source.name} to selected folder"
                )
            }
            true
        }.getOrElse { err ->
            _state.update { s ->
                s.copy(
                    active = ActiveProgress(phase = "error", target = label, message = err.message ?: "Upload failed"),
                    lastError = "Cloud upload failed: ${err.message}"
                )
            }
            false
        }
    }

    private fun collectUploadFiles(dir: File): List<File> {
        val out = ArrayList<File>()
        val children = dir.listFiles() ?: return out
        for (child in children) {
            if (child.name == ".meta") continue
            if (child.isDirectory) out.addAll(collectUploadFiles(child))
            else if (child.isFile) out.add(child)
        }
        return out
    }

    private fun copyDirToDocDir(srcDir: File, destDir: DocumentFile, onFileDone: () -> Unit) {
        val children = srcDir.listFiles() ?: return
        for (child in children) {
            if (child.name == ".meta") continue
            if (child.isDirectory) {
                val sub = destDir.findFile(child.name)?.takeIf { it.isDirectory }
                    ?: destDir.createDirectory(child.name)
                    ?: error("Could not create folder ${child.name}")
                copyDirToDocDir(child, sub, onFileDone)
            } else if (child.isFile) {
                copyFileToDocDir(child, destDir)
                onFileDone()
            }
        }
    }

    private fun copyFileToDocDir(srcFile: File, destDir: DocumentFile) {
        val existing = destDir.findFile(srcFile.name)
        if (existing != null) {
            // Skip only when remote size matches local size; otherwise replace partial copy.
            if (existing.isFile && existing.length() == srcFile.length()) return
            if (!existing.delete()) error("Could not replace partial file ${srcFile.name}")
        }
        val ext = srcFile.extension.lowercase()
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext)
            ?: if (ext == "zip") "application/zip" else "application/octet-stream"
        val doc = destDir.createFile(mime, srcFile.name)
            ?: error("Could not create ${srcFile.name}")
        val out = appContext.contentResolver.openOutputStream(doc.uri)
            ?: error("Could not open stream for ${srcFile.name}")
        // 64 KB buffer improves throughput for large MP4 reels over SAF streams.
        val copied = out.use { stream ->
            srcFile.inputStream().use { input -> input.copyTo(stream, bufferSize = 64 * 1024) }
        }
        if (copied != srcFile.length()) {
            runCatching { doc.delete() }
            error("Incomplete copy for ${srcFile.name} ($copied/${srcFile.length()} bytes)")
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

    private fun persistQueue(items: List<QueuedJob>) {
        val arr = JSONArray()
        items.forEach { arr.put(encodeJob(it)) }
        sessionStore.saveQueueJson(arr.toString())
    }

    private fun persistFailed(items: List<FailedJob>) {
        val arr = JSONArray()
        items.forEach { f ->
            arr.put(JSONObject().put("reason", f.reason).put("job", encodeJob(f.job)))
        }
        sessionStore.saveFailedJson(arr.toString())
    }

    private fun encodeJob(j: QueuedJob): JSONObject = JSONObject()
        .put("id", j.id)
        .put("target", j.target)
        .put("format", j.format)
        .put("layout", j.layout)
        .put("mode", j.mode)
        .put("sections", JSONArray().apply { j.sections.forEach(::put) })
        .put("mediaFilter", j.mediaFilter)
        .put("maxCount", j.maxCount)
        .put("since", j.since)
        .put("until", j.until)
        .put("dedupeReels", j.dedupeReels)
        .put("allowPrivate", j.allowPrivate)
        .put("proxyUrl", j.proxyUrl)
        .put("fastUpdate", j.fastUpdate)

    private fun decodeJob(o: JSONObject): QueuedJob {
        val secArr = o.optJSONArray("sections") ?: JSONArray()
        val secs = buildList {
            for (i in 0 until secArr.length()) secArr.optString(i).takeIf { it.isNotBlank() }?.let(::add)
        }.ifEmpty { listOf("profile", "posts", "reels") }
        return QueuedJob(
            id = o.optString("id", UUID.randomUUID().toString()),
            target = o.optString("target"),
            format = o.optString("format", "folder"),
            layout = o.optString("layout", "clean"),
            mode = o.optString("mode", "balanced"),
            sections = secs,
            mediaFilter = o.optString("mediaFilter", "all"),
            maxCount = o.optInt("maxCount", 0),
            since = o.optString("since"),
            until = o.optString("until"),
            dedupeReels = o.optBoolean("dedupeReels", true),
            allowPrivate = o.optBoolean("allowPrivate", false),
            proxyUrl = o.optString("proxyUrl"),
            fastUpdate = o.optBoolean("fastUpdate", false)
        )
    }

    private fun decodeQueue(raw: String): List<QueuedJob> = runCatching {
        val arr = JSONArray(raw)
        buildList {
            for (i in 0 until arr.length()) {
                val j = decodeJob(arr.getJSONObject(i))
                if (j.target.isNotBlank()) add(j)
            }
        }
    }.getOrDefault(emptyList())

    private fun decodeFailed(raw: String): List<FailedJob> = runCatching {
        val arr = JSONArray(raw)
        buildList {
            for (i in 0 until arr.length()) {
                val o = arr.getJSONObject(i)
                val jobObj = o.optJSONObject("job") ?: continue
                add(FailedJob(decodeJob(jobObj), o.optString("reason")))
            }
        }
    }.getOrDefault(emptyList())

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
