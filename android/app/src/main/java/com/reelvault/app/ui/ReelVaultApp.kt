package com.reelvault.app.ui

import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.documentfile.provider.DocumentFile
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.FileProvider
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.animateContentSize
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.ArrowBack
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.CloudUpload
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.FolderZip
import androidx.compose.material.icons.rounded.GridView
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Queue
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Share
import androidx.compose.material.icons.rounded.Sync
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.decode.VideoFrameDecoder
import coil.disk.DiskCache
import coil.memory.MemoryCache
import com.reelvault.app.data.ActiveProgress
import com.reelvault.app.data.AppPrefs
import com.reelvault.app.data.FailedJob
import com.reelvault.app.data.QueuedJob
import com.reelvault.app.data.SearchHit
import com.reelvault.app.data.SyncRunSummary
import com.reelvault.app.data.VaultMediaItem
import com.reelvault.app.data.VaultProfileItem
import com.reelvault.app.data.VaultRepository
import com.reelvault.app.service.SyncService
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import java.io.File
import java.net.URI
import java.time.LocalDate
import java.util.Locale

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ReelVaultApp(sharedTarget: String?, onConsumeSharedTarget: () -> Unit) {
    val context = LocalContext.current
    val haptics = LocalHapticFeedback.current
    val scope = rememberCoroutineScope()
    val state by VaultRepository.state.collectAsState()

    val imageLoader = remember(context) {
        ImageLoader.Builder(context)
            .components { add(VideoFrameDecoder.Factory()) }
            .memoryCache {
                MemoryCache.Builder(context)
                    .maxSizePercent(0.25)
                    .build()
            }
            .diskCache {
                DiskCache.Builder()
                    .directory(File(context.cacheDir, "reelvault_thumbs"))
                    .maxSizeBytes(128L * 1024L * 1024L)
                    .build()
            }
            .crossfade(true)
            .build()
    }

    var tab by remember { mutableIntStateOf(0) } // 0 = Vault, 1 = Queue
    var selectedProfile by remember { mutableStateOf<VaultProfileItem?>(null) }
    var mediaItems by remember { mutableStateOf<List<VaultMediaItem>>(emptyList()) }
    var viewerMedia by remember { mutableStateOf<VaultMediaItem?>(null) }
    var pendingDelete by remember { mutableStateOf<VaultProfileItem?>(null) }

    var showCapture by remember { mutableStateOf(false) }
    var captureInput by remember { mutableStateOf("") }
    var showActiveSheet by remember { mutableStateOf(false) }
    var showSessionSheet by remember { mutableStateOf(false) }
    var showLoginDialog by remember { mutableStateOf(false) }
    var finishCheckMode by remember { mutableStateOf(false) }
    var finishCheckUrl by remember { mutableStateOf<String?>(null) }

    fun openFinishCheck(actionUrl: String? = null) {
        finishCheckMode = true
        finishCheckUrl = actionUrl
        showSessionSheet = false
        showCapture = false
        showLoginDialog = true
    }

    var searchExpanded by remember { mutableStateOf(false) }
    var searchQuery by remember { mutableStateOf("") }
    var searchHits by remember { mutableStateOf<List<SearchHit>>(emptyList()) }

    LaunchedEffect(sharedTarget) {
        if (!sharedTarget.isNullOrBlank()) {
            captureInput = sharedTarget
            showCapture = true
            onConsumeSharedTarget()
        }
    }

    LaunchedEffect(searchQuery) {
        if (searchQuery.isBlank()) {
            searchHits = emptyList()
        } else {
            delay(150)
            searchHits = VaultRepository.searchVault(searchQuery)
        }
    }

    val selectedStats = selectedProfile?.let { sel ->
        state.profiles.firstOrNull { it.path == sel.path }
    }
    LaunchedEffect(selectedProfile?.path, selectedStats?.mediaCount, selectedStats?.sizeBytes) {
        val prof = selectedProfile
        mediaItems = if (prof != null && !prof.isZip) {
            VaultRepository.loadMedia(prof.path)
        } else {
            emptyList()
        }
    }

    fun startArchive(rawInput: String, fastUpdate: Boolean = false, since: String = "", until: String = "") {
        val targets = rawInput
            .split(',', '\n', ';', ' ')
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .distinctBy { it.lowercase(Locale.US) }
        if (targets.isEmpty()) return
        haptics.performHapticFeedback(HapticFeedbackType.LongPress)
        val p = state.prefs
        val proxyErr = validateProxyUrl(p.proxyUrl)
        if (proxyErr != null) {
            VaultRepository.reportError(proxyErr)
            return
        }
        val sections = buildList {
            add("profile")
            if (p.includePosts) add("posts")
            if (p.includeReels) add("reels")
            if (p.includeReposts && state.session.authenticated) add("reposts")
            if (p.includeStories && state.session.authenticated) add("stories")
            if (p.includeHighlights && state.session.authenticated) add("highlights")
            if (p.includeTagged && state.session.authenticated) add("tagged")
        }.let { if (it.size == 1) listOf("profile", "posts", "reels") else it }
        targets.forEach { target ->
            VaultRepository.enqueue(
                QueuedJob(
                    target = target,
                    format = p.format,
                    layout = p.layout,
                    mode = p.mode,
                    sections = sections,
                    mediaFilter = p.mediaFilter,
                    maxCount = p.maxCount,
                    since = since.trim(),
                    until = until.trim(),
                    dedupeReels = p.dedupeReels,
                    allowPrivate = p.allowPrivate,
                    proxyUrl = p.proxyUrl,
                    fastUpdate = fastUpdate
                )
            )
        }
        if (!SyncService.start(context)) {
            VaultRepository.reportError("Could not start background sync service (Android restriction)")
        }
        showCapture = false
        captureInput = ""
    }

    Scaffold(
        containerColor = VaultTokens.Void,
        topBar = {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(VaultTokens.Void)
                    .statusBarsPadding()
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 16.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween
                ) {
                    if (selectedProfile != null && tab == 0) {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            IconButton(onClick = { selectedProfile = null }) {
                                Icon(Icons.Rounded.ArrowBack, "Back", tint = VaultTokens.InkPrimary)
                            }
                            Column {
                                Text(
                                    "@${selectedProfile!!.username}",
                                    color = VaultTokens.InkPrimary,
                                    fontSize = 20.sp,
                                    fontWeight = FontWeight.Bold,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis
                                )
                                Text(
                                    "${mediaItems.size} items · ${formatBytes(selectedProfile!!.sizeBytes)}",
                                    style = VaultTokens.MonoTabular
                                )
                            }
                        }
                    } else {
                        Column {
                            Text(
                                if (tab == 0) "ReelVault" else "Queue",
                                color = VaultTokens.InkPrimary,
                                fontSize = 26.sp,
                                fontWeight = FontWeight.Bold,
                                letterSpacing = (-0.6).sp
                            )
                            if (tab == 0 && state.profiles.isNotEmpty()) {
                                val totalBytes = remember(state.profiles) { state.profiles.sumOf { it.sizeBytes } }
                                val totalItems = remember(state.profiles) { state.profiles.sumOf { it.mediaCount } }
                                Text(
                                    "${state.profiles.size} archived · $totalItems items · ${formatBytes(totalBytes)}",
                                    style = VaultTokens.MonoTabular
                                )
                            }
                        }
                    }

                    Row(verticalAlignment = Alignment.CenterVertically) {
                        if (tab == 0 && selectedProfile == null && state.profiles.any { !it.isZip }) {
                            IconButton(onClick = {
                                val all = state.profiles.filter { !it.isZip }.joinToString("\n") { it.username }
                                startArchive(all, fastUpdate = true)
                            }) {
                                Icon(Icons.Rounded.Sync, "Sync All", tint = VaultTokens.Accent)
                            }
                        }
                        if (tab == 0 && selectedProfile == null) {
                            IconButton(onClick = {
                                searchExpanded = !searchExpanded
                                if (!searchExpanded) searchQuery = ""
                            }) {
                                Icon(
                                    if (searchExpanded) Icons.Rounded.Close else Icons.Rounded.Search,
                                    "Search",
                                    tint = VaultTokens.InkSecondary
                                )
                            }
                        }
                        if (tab == 0 && selectedProfile != null && !selectedProfile!!.isZip) {
                            IconButton(onClick = { startArchive(selectedProfile!!.username, fastUpdate = true) }) {
                                Icon(Icons.Rounded.Sync, "Fast Update", tint = VaultTokens.Accent)
                            }
                        }
                        // Session status button: text + icon indicator so state is never shown by color alone.
                        Row(
                            modifier = Modifier
                                .clip(RoundedCornerShape(16.dp))
                                .background(VaultTokens.Elevated)
                                .border(1.dp, VaultTokens.Hairline, RoundedCornerShape(16.dp))
                                .clickable { showSessionSheet = true }
                                .padding(horizontal = 10.dp, vertical = 6.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(6.dp)
                        ) {
                            Icon(
                                if (state.session.authenticated) Icons.Rounded.CheckCircle else Icons.Rounded.Lock,
                                contentDescription = if (state.session.authenticated) "Signed in" else "Guest mode",
                                tint = if (state.session.authenticated) VaultTokens.Ok else VaultTokens.InkSecondary,
                                modifier = Modifier.size(14.dp)
                            )
                            Text(
                                if (state.session.authenticated) "In" else "Guest",
                                color = if (state.session.authenticated) VaultTokens.InkPrimary else VaultTokens.InkSecondary,
                                fontSize = 11.sp,
                                fontWeight = FontWeight.Medium
                            )
                        }
                    }
                }

                AnimatedVisibility(visible = searchExpanded && tab == 0 && selectedProfile == null) {
                    OutlinedTextField(
                        value = searchQuery,
                        onValueChange = { searchQuery = it },
                        placeholder = { Text("Search captions & hashtags…", color = VaultTokens.InkTertiary) },
                        singleLine = true,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = 16.dp, vertical = 6.dp),
                        shape = RoundedCornerShape(14.dp),
                        colors = textFieldColors()
                    )
                }

                state.lastError?.let { err ->
                    BannerStrip(
                        text = err,
                        color = VaultTokens.Error,
                        isError = true,
                        onAction = if (VaultRepository.needsInstagramAction(err)) ({ openFinishCheck() }) else null,
                        actionLabel = "Finish Instagram check"
                    ) { VaultRepository.clearBanner() }
                }
                state.lastNotice?.let { note ->
                    BannerStrip(note, VaultTokens.Ok, isError = false) { VaultRepository.clearBanner() }
                }
                if (state.isLoadingVault && state.profiles.isEmpty() && tab == 0) {
                    LinearProgressIndicator(
                        modifier = Modifier.fillMaxWidth().height(2.dp),
                        color = VaultTokens.Accent,
                        trackColor = VaultTokens.Hairline
                    )
                }
                state.lastRunSummary?.let { summary ->
                    SyncResultCard(
                        summary = summary,
                        onResume = {
                            VaultRepository.resumeJob(summary.job)
                            if (!SyncService.start(context)) {
                                VaultRepository.reportError("Could not start background sync service (Android restriction)")
                            }
                        },
                        onFinishCheck = { openFinishCheck() },
                        onDismiss = { VaultRepository.dismissRunSummary() }
                    )
                }
            }
        },
        bottomBar = {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(VaultTokens.Void)
                    .navigationBarsPadding()
            ) {
                AnimatedVisibility(
                    visible = state.active.isActive,
                    enter = fadeIn(),
                    exit = fadeOut()
                ) {
                    MiniActiveBar(
                        active = state.active,
                        onClick = { showActiveSheet = true },
                        onCancel = { VaultRepository.cancelAll() }
                    )
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(64.dp)
                        .background(VaultTokens.Surface)
                        .border(0.5.dp, VaultTokens.Hairline),
                    horizontalArrangement = Arrangement.SpaceEvenly,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    NavSlot(
                        icon = Icons.Rounded.GridView,
                        label = "Vault",
                        selected = tab == 0,
                        onClick = { tab = 0 }
                    )
                    FloatingActionButton(
                        onClick = { showCapture = true },
                        containerColor = VaultTokens.Accent,
                        contentColor = Color.White,
                        shape = CircleShape,
                        modifier = Modifier.size(48.dp)
                    ) {
                        Icon(Icons.Rounded.Add, "New Archive")
                    }
                    NavSlot(
                        icon = Icons.Rounded.Queue,
                        label = if (state.queue.isEmpty()) "Queue" else "Queue (${state.queue.size})",
                        selected = tab == 1,
                        onClick = { tab = 1 }
                    )
                }
            }
        }
    ) { padding ->
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
        ) {
            when {
                tab == 1 -> QueueView(
                    active = state.active,
                    queue = state.queue,
                    failed = state.failed,
                    recentResults = state.recentResults,
                    onRemove = { VaultRepository.removeFromQueue(it) },
                    onOpenActive = { showActiveSheet = true },
                    onResumeJob = { job ->
                        VaultRepository.resumeJob(job)
                        if (!SyncService.start(context)) {
                            VaultRepository.reportError("Could not start background sync service (Android restriction)")
                        }
                    },
                    onRetryFailed = {
                        VaultRepository.retryFailed()
                        if (!SyncService.start(context)) {
                            VaultRepository.reportError("Could not start background sync service (Android restriction)")
                        }
                    },
                    onClearFailed = { VaultRepository.clearFailed() },
                    onFinishCheck = { openFinishCheck() }
                )
                selectedProfile != null -> MediaGridView(
                    items = mediaItems,
                    imageLoader = imageLoader,
                    onOpen = { viewerMedia = it }
                )
                searchExpanded && searchQuery.isNotBlank() -> SearchResultsView(
                    hits = searchHits,
                    imageLoader = imageLoader,
                    onOpen = { hit ->
                        val f = File(hit.filePath)
                        if (f.exists()) {
                            val ext = f.extension.lowercase(Locale.US)
                            viewerMedia = VaultMediaItem(
                                path = f.absolutePath,
                                name = f.name,
                                section = hit.section,
                                isVideo = ext == "mp4" || ext == "mov",
                                sizeBytes = f.length(),
                                modifiedUnix = f.lastModified() / 1000L
                            )
                        }
                    }
                )
                state.profiles.isEmpty() -> EmptyVaultView(
                    onCapture = { showCapture = true },
                    onSignIn = { showLoginDialog = true },
                    isAuthed = state.session.authenticated
                )
                else -> ProfileListView(
                    profiles = state.profiles,
                    imageLoader = imageLoader,
                    hasCloudFolder = state.prefs.cloudTreeUri.isNotBlank(),
                    onSelect = { prof ->
                        if (prof.isZip) {
                            scope.launch { VaultRepository.exportZipToDownloads(File(prof.path)) }
                        } else {
                            selectedProfile = prof
                        }
                    },
                    onSync = { prof -> startArchive(prof.username, fastUpdate = true) },
                    onExportZip = { prof ->
                        scope.launch { VaultRepository.exportZipToDownloads(File(prof.path)) }
                    },
                    onUploadCloud = { prof ->
                        scope.launch { VaultRepository.exportToCloudTree(state.prefs.cloudTreeUri, File(prof.path)) }
                    },
                    onDelete = { prof -> pendingDelete = prof }
                )
            }
        }
    }

    if (showCapture) {
        ModalBottomSheet(
            onDismissRequest = { showCapture = false },
            sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
            containerColor = VaultTokens.Surface
        ) {
            CaptureSheetContent(
                input = captureInput,
                onInputChange = { captureInput = it },
                prefs = state.prefs,
                isAuthed = state.session.authenticated,
                onUpdatePrefs = { VaultRepository.updatePrefs(it) },
                onStart = { since, until -> startArchive(captureInput, since = since, until = until) },
                onFinishCheck = { openFinishCheck() },
                onClose = { showCapture = false }
            )
        }
    }

    if (showActiveSheet) {
        ModalBottomSheet(
            onDismissRequest = { showActiveSheet = false },
            containerColor = VaultTokens.Surface
        ) {
            ActiveJobSheet(
                active = state.active,
                queueCount = state.queue.size,
                onSkip = {
                    VaultRepository.skipActive()
                    showActiveSheet = false
                },
                onCancelAll = {
                    VaultRepository.cancelAll()
                    showActiveSheet = false
                }
            )
        }
    }

    if (showSessionSheet) {
        ModalBottomSheet(
            onDismissRequest = { showSessionSheet = false },
            sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
            containerColor = VaultTokens.Surface
        ) {
            SessionAndSettingsSheet(
                session = state.session,
                prefs = state.prefs,
                onUpdatePrefs = { VaultRepository.updatePrefs(it) },
                onSignIn = {
                    finishCheckMode = false
                    finishCheckUrl = null
                    showSessionSheet = false
                    showLoginDialog = true
                },
                onFinishCheck = { actionUrl -> openFinishCheck(actionUrl) },
                onClearSession = { VaultRepository.clearSession() }
            )
        }
    }

    if (showLoginDialog) {
        val savedLogin = remember(finishCheckMode) {
            if (finishCheckMode) VaultRepository.savedCookiesNetscape() else null
        }
        InstagramLoginDialog(
            initialCookiesNetscape = savedLogin,
            initialUrl = if (finishCheckMode) finishCheckUrl else null,
            onCookiesCaptured = { netscape, cb ->
                VaultRepository.saveCookiesAndVerify(netscape, cb)
            },
            onDismiss = {
                showLoginDialog = false
                finishCheckMode = false
                finishCheckUrl = null
            }
        )
    }

    viewerMedia?.let { item ->
        MediaViewerDialog(
            item = item,
            imageLoader = imageLoader,
            onDismiss = { viewerMedia = null }
        )
    }

    pendingDelete?.let { prof ->
        AlertDialog(
            onDismissRequest = { pendingDelete = null },
            containerColor = VaultTokens.Surface,
            title = { Text("Delete @${prof.username}?", color = VaultTokens.InkPrimary) },
            text = {
                Text(
                    "Removes this downloaded archive from device storage. This cannot be undone.",
                    color = VaultTokens.InkSecondary
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    val target = prof
                    pendingDelete = null
                    if (selectedProfile?.path == target.path) selectedProfile = null
                    scope.launch { VaultRepository.deleteArchive(target) }
                }) {
                    Text("Delete", color = VaultTokens.Error)
                }
            },
            dismissButton = {
                TextButton(onClick = { pendingDelete = null }) {
                    Text("Cancel", color = VaultTokens.InkSecondary)
                }
            }
        )
    }
}

@Composable
private fun NavSlot(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    label: String,
    selected: Boolean,
    onClick: () -> Unit
) {
    val tint = if (selected) VaultTokens.InkPrimary else VaultTokens.InkTertiary
    Column(
        modifier = Modifier
            .clip(RoundedCornerShape(10.dp))
            .clickable(onClick = onClick)
            .padding(horizontal = 20.dp, vertical = 8.dp),
        horizontalAlignment = Alignment.CenterHorizontally
    ) {
        Icon(icon, contentDescription = label, tint = tint, modifier = Modifier.size(22.dp))
        Spacer(Modifier.height(2.dp))
        Text(label, color = tint, fontSize = 11.sp, fontWeight = FontWeight.Medium)
    }
}

@Composable
private fun rememberWaitingMessage(active: ActiveProgress): String {
    var nowSec by remember(active.phase, active.waitUntilUnix) {
        mutableStateOf(System.currentTimeMillis() / 1000L)
    }
    LaunchedEffect(active.phase, active.waitUntilUnix) {
        while (active.phase == "waiting" && active.waitUntilUnix > nowSec) {
            delay(1000L)
            nowSec = System.currentTimeMillis() / 1000L
        }
    }
    val secs = active.waitingSecondsRemaining(nowSec)
    return if (secs > 0L) {
        "Paused for rate limit. Continuing in ${formatCountdown(secs)}"
    } else {
        "Paused for rate limit. Resuming now..."
    }
}

private fun formatCountdown(seconds: Long): String {
    val safe = seconds.coerceAtLeast(0L)
    return if (safe >= 60L) {
        "${safe / 60L}m ${safe % 60L}s"
    } else {
        "${safe}s"
    }
}

@Composable
private fun MiniActiveBar(active: ActiveProgress, onClick: () -> Unit, onCancel: () -> Unit) {
    val isWaiting = active.phase == "waiting"
    val waitingText = if (isWaiting) rememberWaitingMessage(active) else ""
    val isBackoff = isWaiting || active.message.contains("rate", true) || active.message.contains("retry", true)
    val accent = if (isBackoff) VaultTokens.Warn else VaultTokens.Accent
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .background(VaultTokens.Elevated)
            .clickable(onClick = onClick)
    ) {
        LinearProgressIndicator(
            progress = { (active.donePercent / 100.0).toFloat().coerceIn(0f, 1f) },
            modifier = Modifier.fillMaxWidth().height(2.dp),
            color = accent,
            trackColor = VaultTokens.Hairline
        )
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween
        ) {
            if (isWaiting) {
                Icon(
                    Icons.Rounded.Pause,
                    contentDescription = "Paused for rate limit",
                    tint = VaultTokens.Warn,
                    modifier = Modifier.size(16.dp)
                )
                Spacer(Modifier.width(8.dp))
            }
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    active.target.ifBlank { "Archiving" },
                    color = VaultTokens.InkPrimary,
                    fontSize = 13.sp,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
                val meta = if (isWaiting) {
                    waitingText
                } else {
                    buildString {
                        if (active.section.isNotBlank()) append("${active.section} · ")
                        if (active.totalItems > 0) append("${active.doneItems}/${active.totalItems}")
                        else append(active.phase)
                        if (active.speedBps > 0) append(" · ${formatSpeed(active.speedBps)}")
                    }
                }
                Text(meta, style = VaultTokens.MonoTabular, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            IconButton(onClick = onCancel, modifier = Modifier.size(32.dp)) {
                Icon(Icons.Rounded.Close, "Cancel", tint = VaultTokens.InkSecondary, modifier = Modifier.size(18.dp))
            }
        }
    }
}

@Composable
private fun BannerStrip(
    text: String,
    color: Color,
    isError: Boolean,
    actionLabel: String = "",
    onAction: (() -> Unit)? = null,
    onDismiss: () -> Unit
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp)
            .clip(RoundedCornerShape(10.dp))
            .background(color.copy(alpha = 0.14f))
            .border(0.5.dp, color.copy(alpha = 0.45f), RoundedCornerShape(10.dp))
            .padding(horizontal = 12.dp, vertical = 8.dp)
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(
                if (isError) Icons.Rounded.ErrorOutline else Icons.Rounded.CheckCircle,
                contentDescription = if (isError) "Error" else "Saved",
                tint = color,
                modifier = Modifier.size(16.dp)
            )
            Spacer(Modifier.width(8.dp))
            Text(text, color = VaultTokens.InkPrimary, fontSize = 12.sp, modifier = Modifier.weight(1f), maxLines = 3)
            IconButton(onClick = onDismiss, modifier = Modifier.size(32.dp)) {
                Icon(Icons.Rounded.Close, "Dismiss", tint = color, modifier = Modifier.size(16.dp))
            }
        }
        if (onAction != null && actionLabel.isNotBlank()) {
            Spacer(Modifier.height(6.dp))
            OutlinedButton(
                onClick = onAction,
                border = BorderStroke(1.dp, VaultTokens.Warn.copy(alpha = 0.7f)),
                shape = RoundedCornerShape(8.dp),
                contentPadding = PaddingValues(horizontal = 12.dp, vertical = 6.dp),
                modifier = Modifier.height(48.dp)
            ) {
                Text(actionLabel, color = VaultTokens.InkPrimary, fontSize = 12.sp)
            }
        }
    }
}

private val ORDERED_RESULT_SECTIONS = listOf("posts", "reels", "reposts", "stories", "highlights", "tagged", "profile")

@Composable
private fun SyncResultCard(
    summary: SyncRunSummary,
    onResume: () -> Unit,
    onFinishCheck: (() -> Unit)? = null,
    onDismiss: (() -> Unit)? = null
) {
    var expanded by remember(summary.id) { mutableStateOf(!summary.complete) }
    val statusColor = if (summary.complete) VaultTokens.Ok else VaultTokens.Warn
    val statusTitle = if (summary.complete) "Everything saved" else "Partly saved"
    val statusIcon = if (summary.complete) Icons.Rounded.CheckCircle else Icons.Rounded.WarningAmber

    Surface(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp)
            .animateContentSize(),
        color = VaultTokens.Surface,
        shape = RoundedCornerShape(12.dp),
        border = BorderStroke(1.dp, statusColor.copy(alpha = 0.55f))
    ) {
        Column(modifier = Modifier.padding(12.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween
            ) {
                Row(
                    modifier = Modifier.weight(1f).clickable { expanded = !expanded },
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Icon(statusIcon, contentDescription = statusTitle, tint = statusColor, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.width(8.dp))
                    Column {
                        Text(
                            "$statusTitle · ${summary.job.target}",
                            color = VaultTokens.InkPrimary,
                            fontSize = 13.sp,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis
                        )
                        Text(
                            "${summary.downloaded} new · ${summary.skipped} already saved · ${summary.failed} failed",
                            style = VaultTokens.MonoTabular
                        )
                    }
                }
                if (onDismiss != null) {
                    IconButton(onClick = onDismiss, modifier = Modifier.size(28.dp)) {
                        Icon(Icons.Rounded.Close, "Dismiss result", tint = VaultTokens.InkSecondary, modifier = Modifier.size(16.dp))
                    }
                }
            }

            if (summary.sectionItems.isNotEmpty()) {
                val ordered = ORDERED_RESULT_SECTIONS.filter { summary.sectionItems.containsKey(it) }
                val extras = summary.sectionItems.keys.filter { it !in ORDERED_RESULT_SECTIONS }.sorted()
                val keys = ordered + extras
                Spacer(Modifier.height(6.dp))
                Text(
                    keys.joinToString(" · ") { sec ->
                        val label = sec.replaceFirstChar { it.uppercase(Locale.US) }
                        "$label ${summary.sectionItems[sec] ?: 0L}"
                    },
                    style = VaultTokens.MonoTabular
                )
            }

            if (summary.cloudNote.isNotBlank()) {
                Spacer(Modifier.height(4.dp))
                Text("Cloud: ${summary.cloudNote}", color = VaultTokens.InkSecondary, fontSize = 11.sp)
            }

            if (expanded) {
                if (summary.stoppedReason.isNotBlank()) {
                    Spacer(Modifier.height(6.dp))
                    Text(
                        "Stopped: ${summary.stoppedReason}",
                        color = VaultTokens.Warn,
                        fontSize = 12.sp
                    )
                }
                if (summary.sectionErrors.isNotEmpty()) {
                    Spacer(Modifier.height(6.dp))
                    summary.sectionErrors.forEach { (sec, err) ->
                        val label = sec.replaceFirstChar { it.uppercase(Locale.US) }
                        Text(
                            "$label error: $err",
                            color = VaultTokens.Error,
                            fontSize = 11.5.sp
                        )
                    }
                }
                if (summary.notes.isNotEmpty()) {
                    Spacer(Modifier.height(6.dp))
                    summary.notes.forEach { note ->
                        Row(verticalAlignment = Alignment.Top, modifier = Modifier.padding(top = 2.dp)) {
                            Icon(Icons.Rounded.Info, contentDescription = "Info", tint = VaultTokens.InkSecondary, modifier = Modifier.size(13.dp).padding(top = 1.dp))
                            Spacer(Modifier.width(5.dp))
                            Text(note, color = VaultTokens.InkSecondary, fontSize = 11.5.sp)
                        }
                    }
                }
                if (summary.unavailable.isNotEmpty()) {
                    Spacer(Modifier.height(6.dp))
                    Text(
                        "Unavailable (${summary.unavailable.size} deleted on Instagram, not failures):",
                        color = VaultTokens.InkSecondary,
                        fontSize = 11.5.sp,
                        fontWeight = FontWeight.Medium
                    )
                    summary.unavailable.take(5).forEach { u ->
                        val reasonPart = if (u.reason.isNotBlank()) " (${u.reason})" else ""
                        val secPart = if (u.section.isNotBlank()) "${u.section}: " else ""
                        Text(
                            "- ${secPart}${u.id.ifBlank { u.url }}$reasonPart",
                            color = VaultTokens.InkTertiary,
                            fontSize = 11.sp,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis
                        )
                    }
                    if (summary.unavailable.size > 5) {
                        Text(
                            "- +${summary.unavailable.size - 5} more unavailable",
                            color = VaultTokens.InkTertiary,
                            fontSize = 11.sp
                        )
                    }
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth().padding(top = 6.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                val hasDetails = summary.stoppedReason.isNotBlank() ||
                    summary.sectionErrors.isNotEmpty() ||
                    summary.notes.isNotEmpty() ||
                    summary.unavailable.isNotEmpty()
                if (hasDetails) {
                    TextButton(onClick = { expanded = !expanded }, contentPadding = PaddingValues(horizontal = 4.dp, vertical = 0.dp)) {
                        Text(if (expanded) "Hide details" else "Show details", color = VaultTokens.InkSecondary, fontSize = 11.5.sp)
                    }
                } else {
                    Spacer(Modifier.width(1.dp))
                }
                val needsCheck = VaultRepository.needsInstagramAction(summary.stoppedReason) ||
                    summary.sectionErrors.values.any { VaultRepository.needsInstagramAction(it) }
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    if (needsCheck && onFinishCheck != null) {
                        OutlinedButton(
                            onClick = onFinishCheck,
                            border = BorderStroke(1.dp, VaultTokens.Warn.copy(alpha = 0.7f)),
                            shape = RoundedCornerShape(8.dp),
                            contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp),
                            modifier = Modifier.height(48.dp)
                        ) {
                            Text("Finish Instagram check", color = VaultTokens.InkPrimary, fontSize = 12.sp)
                        }
                    }
                    if (!summary.complete) {
                        Button(
                            onClick = onResume,
                            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent),
                            shape = RoundedCornerShape(8.dp),
                            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 4.dp),
                            modifier = Modifier.height(48.dp)
                        ) {
                            Text("Resume", fontSize = 12.sp, fontWeight = FontWeight.SemiBold)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun EmptyVaultView(onCapture: () -> Unit, onSignIn: () -> Unit, isAuthed: Boolean) {
    Column(
        modifier = Modifier.fillMaxSize().padding(32.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center
    ) {
        Box(
            modifier = Modifier
                .size(64.dp)
                .clip(RoundedCornerShape(18.dp))
                .background(VaultTokens.Elevated)
                .border(1.dp, VaultTokens.Hairline, RoundedCornerShape(18.dp)),
            contentAlignment = Alignment.Center
        ) {
            Icon(Icons.Rounded.GridView, null, tint = VaultTokens.InkSecondary, modifier = Modifier.size(28.dp))
        }
        Spacer(Modifier.height(16.dp))
        Text("Your archive is empty", color = VaultTokens.InkPrimary, fontSize = 18.sp, fontWeight = FontWeight.SemiBold)
        Spacer(Modifier.height(6.dp))
        Text(
            "Paste an Instagram handle or share any link straight to ReelVault.",
            color = VaultTokens.InkSecondary,
            fontSize = 13.sp
        )
        Spacer(Modifier.height(24.dp))
        Button(
            onClick = onCapture,
            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent),
            shape = RoundedCornerShape(12.dp),
            modifier = Modifier.fillMaxWidth().height(48.dp)
        ) {
            Text("Archive a Profile", fontWeight = FontWeight.SemiBold)
        }
        if (!isAuthed) {
            Spacer(Modifier.height(10.dp))
            OutlinedButton(
                onClick = onSignIn,
                shape = RoundedCornerShape(12.dp),
                border = BorderStroke(1.dp, VaultTokens.Hairline),
                modifier = Modifier.fillMaxWidth().height(48.dp)
            ) {
                Icon(Icons.Rounded.Lock, null, tint = VaultTokens.InkSecondary, modifier = Modifier.size(16.dp))
                Spacer(Modifier.width(8.dp))
                Text("Sign in to Instagram", color = VaultTokens.InkPrimary)
            }
        }
    }
}

@Composable
private fun ProfileListView(
    profiles: List<VaultProfileItem>,
    imageLoader: ImageLoader,
    hasCloudFolder: Boolean,
    onSelect: (VaultProfileItem) -> Unit,
    onSync: (VaultProfileItem) -> Unit,
    onExportZip: (VaultProfileItem) -> Unit,
    onUploadCloud: (VaultProfileItem) -> Unit,
    onDelete: (VaultProfileItem) -> Unit
) {
    LazyColumn(
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        items(profiles, key = { it.path }) { prof ->
            Surface(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(14.dp))
                    .clickable { onSelect(prof) },
                color = VaultTokens.Surface,
                border = BorderStroke(1.dp, VaultTokens.HairlineSubtle),
                shape = RoundedCornerShape(14.dp)
            ) {
                Row(
                    modifier = Modifier.padding(12.dp),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Box(
                        modifier = Modifier
                            .size(50.dp)
                            .clip(RoundedCornerShape(13.dp))
                            .background(VaultTokens.Elevated)
                            .border(1.dp, VaultTokens.HairlineSubtle, RoundedCornerShape(13.dp)),
                        contentAlignment = Alignment.Center
                    ) {
                        when {
                            prof.isZip -> Icon(Icons.Rounded.FolderZip, null, tint = VaultTokens.Accent)
                            prof.avatarPath.isNotBlank() -> AsyncImage(
                                model = File(prof.avatarPath),
                                imageLoader = imageLoader,
                                contentDescription = prof.username,
                                contentScale = ContentScale.Crop,
                                modifier = Modifier.fillMaxSize()
                            )
                            else -> Text(
                                prof.username.take(1).uppercase(Locale.US),
                                color = VaultTokens.InkPrimary,
                                fontWeight = FontWeight.Bold
                            )
                        }
                    }
                    Spacer(Modifier.width(12.dp))
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            "@${prof.username}",
                            color = VaultTokens.InkPrimary,
                            fontSize = 15.sp,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis
                        )
                        val meta = if (prof.isZip) {
                            "ZIP · ${formatBytes(prof.sizeBytes)}"
                        } else {
                            "${prof.mediaCount} items · ${formatBytes(prof.sizeBytes)}"
                        }
                        Text(meta, style = VaultTokens.MonoTabular)
                    }
                    if (hasCloudFolder) {
                        IconButton(onClick = { onUploadCloud(prof) }) {
                            Icon(Icons.Rounded.CloudUpload, "Upload to Drive folder", tint = VaultTokens.Accent)
                        }
                    }
                    if (prof.isZip) {
                        IconButton(onClick = { onExportZip(prof) }) {
                            Icon(Icons.Rounded.Download, "Save to Downloads", tint = VaultTokens.Accent)
                        }
                    } else {
                        IconButton(onClick = { onSync(prof) }) {
                            Icon(Icons.Rounded.Sync, "Sync new", tint = VaultTokens.InkSecondary)
                        }
                    }
                    IconButton(onClick = { onDelete(prof) }) {
                        Icon(Icons.Rounded.DeleteOutline, "Delete archive", tint = VaultTokens.InkTertiary)
                    }
                }
            }
        }
    }
}

@Composable
private fun MediaGridView(
    items: List<VaultMediaItem>,
    imageLoader: ImageLoader,
    onOpen: (VaultMediaItem) -> Unit
) {
    var filter by remember { mutableStateOf("All") }
    var sortMode by remember { mutableStateOf("Newest") }
    val sectionFilters = remember(items) {
        val extras = items.map { it.section.lowercase(Locale.US) }
            .filter { it in setOf("reposts", "stories", "highlights", "tagged", "igtv") }
            .distinct()
            .sorted()
            .map { it.replaceFirstChar { c -> c.uppercase(Locale.US) } }
        listOf("All", "Photos", "Reels") + extras
    }
    val filtered = remember(items, filter, sortMode) {
        val base = when (filter) {
            "Photos" -> items.filter { !it.isVideo }
            "Reels" -> items.filter { it.isVideo }
            "All" -> items
            else -> items.filter { it.section.equals(filter, ignoreCase = true) }
        }
        when (sortMode) {
            "Oldest" -> base.sortedBy { it.modifiedUnix }
            "Largest" -> base.sortedByDescending { it.sizeBytes }
            else -> base.sortedByDescending { it.modifiedUnix }
        }
    }
    Column(modifier = Modifier.fillMaxSize()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = 12.dp, vertical = 6.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            sectionFilters.forEach { label ->
                FilterChip(
                    selected = filter == label,
                    onClick = { filter = label },
                    label = { Text(label, fontSize = 12.sp) },
                    colors = FilterChipDefaults.filterChipColors(
                        selectedContainerColor = VaultTokens.Elevated,
                        selectedLabelColor = VaultTokens.InkPrimary,
                        labelColor = VaultTokens.InkSecondary
                    )
                )
            }
            TextButton(onClick = {
                sortMode = when (sortMode) {
                    "Newest" -> "Oldest"
                    "Oldest" -> "Largest"
                    else -> "Newest"
                }
            }) {
                Text("Sort: $sortMode", color = VaultTokens.Accent, fontSize = 12.sp)
            }
        }
        if (filtered.isEmpty()) {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Text("No items in this view", color = VaultTokens.InkSecondary, fontSize = 13.sp)
            }
            return@Column
        }
        LazyVerticalGrid(
            columns = GridCells.Fixed(3),
            modifier = Modifier.fillMaxSize(),
            horizontalArrangement = Arrangement.spacedBy(2.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp)
        ) {
            items(filtered, key = { it.path }) { item ->
                Box(
                    modifier = Modifier
                        .aspectRatio(1f)
                        .background(VaultTokens.Surface)
                        .border(0.5.dp, VaultTokens.HairlineSubtle)
                        .clickable { onOpen(item) }
                ) {
                    AsyncImage(
                        model = File(item.path),
                        imageLoader = imageLoader,
                        contentDescription = item.name,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize()
                    )
                    if (item.isVideo) {
                        Box(
                            modifier = Modifier
                                .fillMaxSize()
                                .background(
                                    Brush.verticalGradient(
                                        colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.55f)),
                                        startY = 120f
                                    )
                                )
                        )
                        Box(
                            modifier = Modifier
                                .align(Alignment.TopEnd)
                                .padding(6.dp)
                                .size(22.dp)
                                .background(Color.Black.copy(alpha = 0.62f), CircleShape)
                                .border(0.5.dp, Color.White.copy(alpha = 0.18f), CircleShape),
                            contentAlignment = Alignment.Center
                        ) {
                            Icon(
                                Icons.Rounded.PlayArrow,
                                contentDescription = "Video",
                                tint = Color.White,
                                modifier = Modifier.size(14.dp)
                            )
                        }
                        if (item.sizeBytes > 0) {
                            Text(
                                formatBytes(item.sizeBytes),
                                color = Color.White.copy(alpha = 0.9f),
                                fontSize = 9.5.sp,
                                fontWeight = FontWeight.Medium,
                                modifier = Modifier
                                    .align(Alignment.BottomStart)
                                    .padding(6.dp)
                                    .background(Color.Black.copy(alpha = 0.55f), RoundedCornerShape(4.dp))
                                    .padding(horizontal = 5.dp, vertical = 2.dp)
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SearchResultsView(
    hits: List<SearchHit>,
    imageLoader: ImageLoader,
    onOpen: (SearchHit) -> Unit
) {
    if (hits.isEmpty()) {
        Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
            Text("No matches in archive index", color = VaultTokens.InkTertiary, fontSize = 13.sp)
        }
        return
    }
    LazyColumn(
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        items(hits) { hit ->
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(12.dp))
                    .background(VaultTokens.Surface)
                    .border(0.5.dp, VaultTokens.Hairline, RoundedCornerShape(12.dp))
                    .clickable { onOpen(hit) }
                    .padding(10.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                AsyncImage(
                    model = File(hit.filePath),
                    imageLoader = imageLoader,
                    contentDescription = null,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.size(52.dp).clip(RoundedCornerShape(8.dp))
                )
                Spacer(Modifier.width(12.dp))
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        "@${hit.username} · ${hit.section}",
                        style = VaultTokens.MonoTabular
                    )
                    Text(
                        hit.caption.ifBlank { hit.filePath.substringAfterLast('/').substringAfterLast('\\') },
                        color = VaultTokens.InkPrimary,
                        fontSize = 13.sp,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis
                    )
                }
            }
        }
    }
}

@Composable
private fun QueueView(
    active: ActiveProgress,
    queue: List<QueuedJob>,
    failed: List<FailedJob>,
    recentResults: List<SyncRunSummary>,
    onRemove: (String) -> Unit,
    onOpenActive: () -> Unit,
    onResumeJob: (QueuedJob) -> Unit,
    onRetryFailed: () -> Unit,
    onClearFailed: () -> Unit,
    onFinishCheck: () -> Unit
) {
    if (!active.isActive && queue.isEmpty() && failed.isEmpty() && recentResults.isEmpty()) {
        Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
            Text("Queue is clear", color = VaultTokens.InkTertiary, fontSize = 14.sp)
        }
        return
    }
    LazyColumn(
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        if (active.isActive) {
            item {
                val isWaiting = active.phase == "waiting"
                val waitingText = if (isWaiting) rememberWaitingMessage(active) else ""
                val tint = if (isWaiting) VaultTokens.Warn else VaultTokens.Accent
                Surface(
                    modifier = Modifier.fillMaxWidth().clickable(onClick = onOpenActive),
                    color = VaultTokens.Elevated,
                    shape = RoundedCornerShape(14.dp),
                    border = BorderStroke(0.5.dp, tint.copy(alpha = 0.5f))
                ) {
                    Column(modifier = Modifier.padding(14.dp)) {
                        Text(
                            if (isWaiting) "PAUSED · ${active.target}" else "ACTIVE · ${active.target}",
                            color = VaultTokens.InkPrimary,
                            fontWeight = FontWeight.SemiBold
                        )
                        Spacer(Modifier.height(6.dp))
                        LinearProgressIndicator(
                            progress = { (active.donePercent / 100.0).toFloat().coerceIn(0f, 1f) },
                            modifier = Modifier.fillMaxWidth(),
                            color = tint,
                            trackColor = VaultTokens.Hairline
                        )
                        Spacer(Modifier.height(6.dp))
                        Text(
                            if (isWaiting) waitingText else "${active.section} · ${active.doneItems}/${active.totalItems} · ${formatSpeed(active.speedBps)}",
                            style = VaultTokens.MonoTabular
                        )
                    }
                }
            }
        }
        items(queue, key = { it.id }) { job ->
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(12.dp))
                    .background(VaultTokens.Surface)
                    .border(0.5.dp, VaultTokens.Hairline, RoundedCornerShape(12.dp))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(job.target, color = VaultTokens.InkPrimary, fontSize = 14.sp, fontWeight = FontWeight.Medium)
                    Text("${job.format.uppercase(Locale.US)} · ${job.mode}", style = VaultTokens.MonoTabular)
                }
                IconButton(onClick = { onRemove(job.id) }) {
                    Icon(Icons.Rounded.DeleteOutline, "Remove", tint = VaultTokens.InkTertiary)
                }
            }
        }
        if (failed.isNotEmpty()) {
            item {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(top = 12.dp),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Text("FAILED (${failed.size})", color = VaultTokens.Error, fontSize = 11.sp, letterSpacing = 0.8.sp)
                    Row {
                        TextButton(onClick = onRetryFailed) { Text("Resume All", color = VaultTokens.Accent, fontSize = 12.sp) }
                        TextButton(onClick = onClearFailed) { Text("Clear", color = VaultTokens.InkSecondary, fontSize = 12.sp) }
                    }
                }
            }
            items(failed, key = { "failed-${it.job.id}" }) { f ->
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(12.dp))
                        .background(VaultTokens.Error.copy(alpha = 0.08f))
                        .border(0.5.dp, VaultTokens.Error.copy(alpha = 0.3f), RoundedCornerShape(12.dp))
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text(f.job.target, color = VaultTokens.InkPrimary, fontSize = 14.sp, fontWeight = FontWeight.Medium)
                        Text(f.reason, color = VaultTokens.Error, fontSize = 11.sp, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        if (VaultRepository.needsInstagramAction(f.reason)) {
                            TextButton(
                                onClick = onFinishCheck,
                                contentPadding = PaddingValues(horizontal = 0.dp, vertical = 4.dp)
                            ) {
                                Text("Finish Instagram check", color = VaultTokens.Warn, fontSize = 12.sp)
                            }
                        }
                    }
                    TextButton(onClick = { onResumeJob(f.job) }) {
                        Text("Resume", color = VaultTokens.Accent, fontSize = 12.sp)
                    }
                }
            }
        }
        if (recentResults.isNotEmpty()) {
            item {
                Text(
                    "RECENT RESULTS (${recentResults.size})",
                    color = VaultTokens.InkTertiary,
                    fontSize = 11.sp,
                    letterSpacing = 0.8.sp,
                    modifier = Modifier.padding(top = 12.dp)
                )
            }
            items(recentResults, key = { "res-${it.id}" }) { summary ->
                SyncResultCard(
                    summary = summary,
                    onResume = { onResumeJob(summary.job) },
                    onFinishCheck = onFinishCheck
                )
            }
        }
    }
}

@Composable
private fun CaptureSheetContent(
    input: String,
    onInputChange: (String) -> Unit,
    prefs: AppPrefs,
    isAuthed: Boolean,
    onUpdatePrefs: ((AppPrefs) -> AppPrefs) -> Unit,
    onStart: (since: String, until: String) -> Unit,
    onFinishCheck: () -> Unit,
    onClose: () -> Unit
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var showOptions by remember { mutableStateOf(false) }
    var sinceText by remember { mutableStateOf("") }
    var untilText by remember { mutableStateOf("") }
    var previewText by remember { mutableStateOf<String?>(null) }
    var previewLoading by remember { mutableStateOf(false) }
    val clipboardText = remember {
        runCatching {
            val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
            val clip = cm?.primaryClip
            if (clip != null && clip.itemCount > 0) {
                clip.getItemAt(0)?.coerceToText(context)?.toString()?.trim().orEmpty()
            } else {
                ""
            }
        }.getOrDefault("")
    }
    val hasClipboardIG = clipboardText.contains("instagram.com", true)
    val dateError = remember(sinceText, untilText) {
        validateDateRange(sinceText, untilText)
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 20.dp)
            .padding(bottom = 28.dp)
            .animateContentSize()
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text("New Archive", color = VaultTokens.InkPrimary, fontSize = 20.sp, fontWeight = FontWeight.Bold)
            IconButton(onClick = onClose) {
                Icon(Icons.Rounded.Close, "Close", tint = VaultTokens.InkSecondary)
            }
        }
        Spacer(Modifier.height(10.dp))
        val parsedCount = input
            .split(',', '\n', ';', ' ')
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .distinctBy { it.lowercase(Locale.US) }
            .size
        OutlinedTextField(
            value = input,
            onValueChange = onInputChange,
            placeholder = { Text("@user1, @user2 or paste links…", color = VaultTokens.InkTertiary) },
            minLines = 1,
            maxLines = 4,
            shape = RoundedCornerShape(14.dp),
            colors = textFieldColors(),
            modifier = Modifier.fillMaxWidth()
        )
        if (hasClipboardIG && input != clipboardText) {
            Spacer(Modifier.height(8.dp))
            TextButton(onClick = { onInputChange(clipboardText) }) {
                Text("Paste copied Instagram link", color = VaultTokens.Accent, fontSize = 12.sp)
            }
        }
        if (parsedCount == 1) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(top = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween
            ) {
                Text(
                    previewText ?: if (previewLoading) "Checking profile…" else "",
                    color = VaultTokens.InkSecondary,
                    fontSize = 12.sp,
                    modifier = Modifier.weight(1f),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
                TextButton(
                    enabled = !previewLoading,
                    onClick = {
                        previewLoading = true
                        previewText = null
                        scope.launch {
                            val res = VaultRepository.lookupPreview(input)
                            previewText = res.getOrElse { it.message ?: "Lookup failed" }
                            previewLoading = false
                        }
                    }
                ) {
                    Text("Preview", color = VaultTokens.Accent, fontSize = 12.sp)
                }
            }
            if (VaultRepository.needsInstagramAction(previewText)) {
                TextButton(
                    onClick = onFinishCheck,
                    contentPadding = PaddingValues(horizontal = 0.dp, vertical = 4.dp),
                    modifier = Modifier.height(48.dp)
                ) {
                    Text("Finish Instagram check", color = VaultTokens.Warn, fontSize = 12.sp)
                }
            }
        }
        if (prefs.recentTargets.isNotEmpty()) {
            Spacer(Modifier.height(10.dp))
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp)
            ) {
                prefs.recentTargets.take(8).forEach { target ->
                    FilterChip(
                        selected = false,
                        onClick = { onInputChange(target) },
                        label = { Text(target, fontSize = 12.sp) }
                    )
                }
            }
        }
        Spacer(Modifier.height(12.dp))
        val summary = buildString {
            val parts = buildList {
                if (prefs.includePosts) add("Posts")
                if (prefs.includeReels) add("Reels")
                if (prefs.includeReposts && isAuthed) add("Reposts")
                if (prefs.includeStories && isAuthed) add("Stories")
                if (prefs.includeHighlights && isAuthed) add("Highlights")
                if (prefs.includeTagged && isAuthed) add("Tagged")
            }
            append(if (parts.isEmpty()) "Posts + Reels" else parts.joinToString(" + "))
            if (prefs.mediaFilter != "all") append(" · ${prefs.mediaFilter}")
            if (prefs.maxCount > 0) append(" · max ${prefs.maxCount}")
            append(" · ${prefs.format.uppercase(Locale.US)}")
        }
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(10.dp))
                .background(VaultTokens.Elevated)
                .clickable { showOptions = !showOptions }
                .padding(horizontal = 12.dp, vertical = 10.dp),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text(summary, style = VaultTokens.MonoTabular, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
            Spacer(Modifier.width(8.dp))
            Text(if (showOptions) "Hide" else "Customize", color = VaultTokens.Accent, fontSize = 12.sp)
        }
        if (showOptions) {
            Spacer(Modifier.height(10.dp))
            Text("WHAT TO DOWNLOAD (PROFILE ALWAYS INCLUDED)", color = VaultTokens.InkTertiary, fontSize = 11.sp, letterSpacing = 0.8.sp)
            val allSelected = if (isAuthed) {
                prefs.includePosts && prefs.includeReels && prefs.includeReposts &&
                    prefs.includeStories && prefs.includeHighlights && prefs.includeTagged
            } else {
                prefs.includePosts && prefs.includeReels
            }
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp)
            ) {
                SectionToggleChip("Everything", allSelected) { selectAll ->
                    onUpdatePrefs {
                        if (isAuthed) {
                            it.copy(
                                includePosts = selectAll,
                                includeReels = selectAll,
                                includeReposts = selectAll,
                                includeStories = selectAll,
                                includeHighlights = selectAll,
                                includeTagged = selectAll
                            )
                        } else {
                            it.copy(includePosts = selectAll, includeReels = selectAll)
                        }
                    }
                }
                SectionToggleChip("Posts", prefs.includePosts) { v -> onUpdatePrefs { it.copy(includePosts = v) } }
                SectionToggleChip("Reels", prefs.includeReels) { v -> onUpdatePrefs { it.copy(includeReels = v) } }
                SectionToggleChip("Reposts", prefs.includeReposts, enabled = isAuthed) { v -> onUpdatePrefs { it.copy(includeReposts = v) } }
                SectionToggleChip("Stories", prefs.includeStories, enabled = isAuthed) { v -> onUpdatePrefs { it.copy(includeStories = v) } }
                SectionToggleChip("Highlights", prefs.includeHighlights, enabled = isAuthed) { v -> onUpdatePrefs { it.copy(includeHighlights = v) } }
                SectionToggleChip("Tagged", prefs.includeTagged, enabled = isAuthed) { v -> onUpdatePrefs { it.copy(includeTagged = v) } }
            }
            if (!isAuthed) {
                Text(
                    "Login required for reposts, stories, highlights, and tagged.",
                    color = VaultTokens.InkSecondary,
                    fontSize = 11.sp,
                    modifier = Modifier.padding(top = 2.dp, bottom = 4.dp)
                )
            }
            ChipRow("Media Type", listOf("all", "photos", "videos"), prefs.mediaFilter) { v ->
                onUpdatePrefs { it.copy(mediaFilter = v) }
            }
            ChipRow("Max Items", listOf("0", "25", "50", "100"), prefs.maxCount.toString()) { v ->
                onUpdatePrefs { it.copy(maxCount = v.toIntOrNull() ?: 0) }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth().padding(vertical = 4.dp)) {
                OutlinedTextField(
                    value = sinceText,
                    onValueChange = { sinceText = it },
                    placeholder = { Text("Since YYYY-MM-DD", color = VaultTokens.InkTertiary, fontSize = 11.sp) },
                    singleLine = true,
                    isError = sinceText.isNotBlank() && parseStrictDate(sinceText) == null,
                    shape = RoundedCornerShape(10.dp),
                    colors = textFieldColors(),
                    modifier = Modifier.weight(1f)
                )
                OutlinedTextField(
                    value = untilText,
                    onValueChange = { untilText = it },
                    placeholder = { Text("Until YYYY-MM-DD", color = VaultTokens.InkTertiary, fontSize = 11.sp) },
                    singleLine = true,
                    isError = untilText.isNotBlank() && parseStrictDate(untilText) == null,
                    shape = RoundedCornerShape(10.dp),
                    colors = textFieldColors(),
                    modifier = Modifier.weight(1f)
                )
            }
            if (dateError != null) {
                Text(dateError, color = VaultTokens.Error, fontSize = 11.sp, modifier = Modifier.padding(top = 2.dp))
            }
            ChipRow("Format", listOf("folder", "zip"), prefs.format) { v ->
                onUpdatePrefs { it.copy(format = v) }
            }
            ChipRow("Layout", listOf("clean", "organized", "flat"), prefs.layout) { v ->
                onUpdatePrefs { it.copy(layout = v) }
            }
            ChipRow("Speed", listOf("safe", "balanced", "fast"), prefs.mode) { v ->
                onUpdatePrefs { it.copy(mode = v) }
            }
            Text(
                "Trial reels of public profiles are found automatically and saved inside Reels.",
                color = VaultTokens.InkTertiary,
                fontSize = 11.sp,
                modifier = Modifier.padding(top = 4.dp)
            )
        }
        Spacer(Modifier.height(18.dp))
        Button(
            onClick = { onStart(sinceText.trim(), untilText.trim()) },
            enabled = parsedCount > 0 && dateError == null,
            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent),
            shape = RoundedCornerShape(14.dp),
            modifier = Modifier.fillMaxWidth().height(52.dp)
        ) {
            val label = when {
                parsedCount > 1 -> "Queue $parsedCount Targets"
                else -> "Start Archive"
            }
            Text(label, fontWeight = FontWeight.SemiBold, fontSize = 15.sp)
        }
    }
}

@Composable
private fun ActiveJobSheet(
    active: ActiveProgress,
    queueCount: Int,
    onSkip: () -> Unit,
    onCancelAll: () -> Unit
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 20.dp)
            .padding(bottom = 28.dp)
    ) {
        val isWaiting = active.phase == "waiting"
        val waitingText = if (isWaiting) rememberWaitingMessage(active) else ""
        Text(active.target.ifBlank { "Archive Job" }, color = VaultTokens.InkPrimary, fontSize = 20.sp, fontWeight = FontWeight.Bold)
        Spacer(Modifier.height(4.dp))
        Text(
            if (isWaiting) waitingText else active.message.ifBlank { "Working..." },
            color = if (isWaiting) VaultTokens.Warn else VaultTokens.InkSecondary,
            fontSize = 13.sp
        )
        Spacer(Modifier.height(14.dp))
        LinearProgressIndicator(
            progress = { (active.donePercent / 100.0).toFloat().coerceIn(0f, 1f) },
            modifier = Modifier.fillMaxWidth().height(6.dp).clip(RoundedCornerShape(3.dp)),
            color = if (isWaiting) VaultTokens.Warn else VaultTokens.Accent,
            trackColor = VaultTokens.Elevated
        )
        Spacer(Modifier.height(12.dp))
        Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
            Text("${active.doneItems} / ${active.totalItems}", style = VaultTokens.MonoTabular)
            Text("Down ${active.downloaded} · Skip ${active.skipped}", style = VaultTokens.MonoTabular)
            Text(formatSpeed(active.speedBps), style = VaultTokens.MonoTabular)
        }
        if (queueCount > 0) {
            Spacer(Modifier.height(8.dp))
            Text("$queueCount more queued", color = VaultTokens.InkTertiary, fontSize = 12.sp)
        }
        Spacer(Modifier.height(18.dp))
        Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
            if (queueCount > 0) {
                OutlinedButton(
                    onClick = onSkip,
                    border = BorderStroke(1.dp, VaultTokens.Hairline),
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.weight(1f).height(48.dp)
                ) {
                    Text("Skip Current", color = VaultTokens.InkPrimary)
                }
            }
            OutlinedButton(
                onClick = onCancelAll,
                border = BorderStroke(1.dp, VaultTokens.Error.copy(alpha = 0.5f)),
                shape = RoundedCornerShape(12.dp),
                modifier = Modifier.weight(1f).height(48.dp)
            ) {
                Text(if (queueCount > 0) "Pause Batch" else "Cancel Job", color = VaultTokens.Error)
            }
        }
    }
}

@Composable
private fun SessionAndSettingsSheet(
    session: com.reelvault.app.data.SessionInfo,
    prefs: AppPrefs,
    onUpdatePrefs: ((AppPrefs) -> AppPrefs) -> Unit,
    onSignIn: () -> Unit,
    onFinishCheck: (String?) -> Unit,
    onClearSession: () -> Unit
) {
    val scope = rememberCoroutineScope()
    var checkingLogin by remember { mutableStateOf(false) }
    var checkResult by remember { mutableStateOf<com.reelvault.app.data.SessionVerification?>(null) }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = 20.dp)
            .padding(bottom = 28.dp)
    ) {
        Text("Session & Settings", color = VaultTokens.InkPrimary, fontSize = 20.sp, fontWeight = FontWeight.Bold)
        Spacer(Modifier.height(12.dp))
        Surface(
            color = VaultTokens.Elevated,
            shape = RoundedCornerShape(14.dp),
            modifier = Modifier.fillMaxWidth()
        ) {
            Column(modifier = Modifier.padding(14.dp)) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            if (session.authenticated) "Instagram Signed In" else "Public Mode",
                            color = if (session.authenticated) VaultTokens.Ok else VaultTokens.InkPrimary,
                            fontWeight = FontWeight.SemiBold
                        )
                        Text(
                            if (session.authenticated) "User ID ${session.userId} · Keystore encrypted"
                            else "Password is typed on Instagram's own page. ReelVault never sees or stores it.",
                            color = VaultTokens.InkSecondary,
                            fontSize = 12.sp
                        )
                    }
                    if (session.authenticated) {
                        TextButton(onClick = onClearSession) {
                            Text("Sign out", color = VaultTokens.Error)
                        }
                    } else {
                        Button(
                            onClick = onSignIn,
                            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent)
                        ) {
                            Text("Sign in")
                        }
                    }
                }
                if (session.authenticated) {
                    Spacer(Modifier.height(10.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        OutlinedButton(
                            enabled = !checkingLogin,
                            onClick = {
                                checkingLogin = true
                                checkResult = null
                                scope.launch {
                                    checkResult = VaultRepository.checkSavedLogin()
                                    checkingLogin = false
                                }
                            },
                            border = BorderStroke(1.dp, VaultTokens.Hairline),
                            shape = RoundedCornerShape(10.dp),
                            modifier = Modifier.height(48.dp)
                        ) {
                            Text(
                                if (checkingLogin) "Checking..." else "Check login",
                                color = VaultTokens.InkPrimary,
                                fontSize = 12.sp
                            )
                        }
                        if (checkResult?.state == "needs_action") {
                            Button(
                                onClick = {
                                    onFinishCheck(checkResult?.actionUrl?.takeIf { it.isNotBlank() })
                                },
                                colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent),
                                shape = RoundedCornerShape(10.dp),
                                modifier = Modifier.height(48.dp)
                            ) {
                                Text("Finish Instagram check", fontSize = 12.sp)
                            }
                        }
                    }
                    checkResult?.let { res ->
                        val (label, icon, tint) = when (res.state) {
                            "ok" -> Triple("Active", Icons.Rounded.CheckCircle, VaultTokens.Ok)
                            "needs_action" -> Triple("Action needed", Icons.Rounded.WarningAmber, VaultTokens.Warn)
                            "signed_out" -> Triple("Signed out", Icons.Rounded.ErrorOutline, VaultTokens.Error)
                            else -> Triple("Not confirmed", Icons.Rounded.Info, VaultTokens.InkSecondary)
                        }
                        Spacer(Modifier.height(8.dp))
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(6.dp)
                        ) {
                            Icon(icon, contentDescription = label, tint = tint, modifier = Modifier.size(16.dp))
                            Text(
                                "$label: ${res.message.ifBlank { "No details returned." }}",
                                color = VaultTokens.InkPrimary,
                                fontSize = 12.sp
                            )
                        }
                    }
                }
            }
        }
        Spacer(Modifier.height(14.dp))
        ChipRow("Output Format", listOf("folder", "zip"), prefs.format) { v ->
            onUpdatePrefs { it.copy(format = v) }
        }
        ChipRow("Folder Layout", listOf("clean", "organized", "flat"), prefs.layout) { v ->
            onUpdatePrefs { it.copy(layout = v) }
        }
        ChipRow("Speed Preset", listOf("safe", "balanced", "fast"), prefs.mode) { v ->
            onUpdatePrefs { it.copy(mode = v) }
        }
        ToggleRow("Include Posts", prefs.includePosts) { v ->
            onUpdatePrefs { it.copy(includePosts = v) }
        }
        ToggleRow("Include Reels", prefs.includeReels) { v ->
            onUpdatePrefs { it.copy(includeReels = v) }
        }
        ToggleRow("Include Reposts (login required)", prefs.includeReposts) { v ->
            onUpdatePrefs { it.copy(includeReposts = v) }
        }
        ToggleRow("Include Stories (login required)", prefs.includeStories) { v ->
            onUpdatePrefs { it.copy(includeStories = v) }
        }
        ToggleRow("Include Highlights (login required)", prefs.includeHighlights) { v ->
            onUpdatePrefs { it.copy(includeHighlights = v) }
        }
        ToggleRow("Include Tagged (login required)", prefs.includeTagged) { v ->
            onUpdatePrefs { it.copy(includeTagged = v) }
        }
        ToggleRow("Dedupe Duplicate Reels", prefs.dedupeReels) { v ->
            onUpdatePrefs { it.copy(dedupeReels = v) }
        }
        ChipRow("Media Type", listOf("all", "photos", "videos"), prefs.mediaFilter) { v ->
            onUpdatePrefs { it.copy(mediaFilter = v) }
        }
        ToggleRow("Allow Private (Following)", prefs.allowPrivate) { v ->
            onUpdatePrefs { it.copy(allowPrivate = v) }
        }
        ToggleRow("Hide from Gallery (.nomedia)", prefs.hideFromGallery) { v ->
            onUpdatePrefs { it.copy(hideFromGallery = v) }
        }
        Spacer(Modifier.height(10.dp))
        CloudFolderSection(prefs = prefs, onUpdatePrefs = onUpdatePrefs)
        Spacer(Modifier.height(10.dp))
        Text("PROXY URL (OPTIONAL)", color = VaultTokens.InkTertiary, fontSize = 11.sp, letterSpacing = 0.8.sp)
        Spacer(Modifier.height(4.dp))
        val proxyError = remember(prefs.proxyUrl) { validateProxyUrl(prefs.proxyUrl) }
        OutlinedTextField(
            value = prefs.proxyUrl,
            onValueChange = { v -> onUpdatePrefs { it.copy(proxyUrl = v.trim()) } },
            placeholder = { Text("http:// or socks5://...", color = VaultTokens.InkTertiary) },
            singleLine = true,
            isError = proxyError != null,
            shape = RoundedCornerShape(12.dp),
            colors = textFieldColors(),
            modifier = Modifier.fillMaxWidth()
        )
        if (proxyError != null) {
            Text(proxyError, color = VaultTokens.Error, fontSize = 11.sp, modifier = Modifier.padding(top = 4.dp))
        }
    }
}

@Composable
private fun CloudFolderSection(
    prefs: AppPrefs,
    onUpdatePrefs: ((AppPrefs) -> AppPrefs) -> Unit
) {
    val context = LocalContext.current
    val picker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocumentTree()
    ) { uri ->
        if (uri != null) {
            runCatching {
                context.contentResolver.takePersistableUriPermission(
                    uri,
                    Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
                )
            }
            onUpdatePrefs { it.copy(cloudTreeUri = uri.toString()) }
        }
    }
    val folderName = remember(prefs.cloudTreeUri) {
        if (prefs.cloudTreeUri.isBlank()) ""
        else runCatching {
            DocumentFile.fromTreeUri(context, Uri.parse(prefs.cloudTreeUri))?.name.orEmpty()
        }.getOrDefault("")
    }
    Column(modifier = Modifier.fillMaxWidth()) {
        Text("GOOGLE DRIVE / CLOUD FOLDER", color = VaultTokens.InkTertiary, fontSize = 11.sp, letterSpacing = 0.8.sp)
        if (folderName.isNotBlank()) {
            Spacer(Modifier.height(2.dp))
            Text("Selected: $folderName", color = VaultTokens.Ok, fontSize = 11.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        Spacer(Modifier.height(6.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            OutlinedButton(
                onClick = { picker.launch(null) },
                border = BorderStroke(1.dp, VaultTokens.Hairline),
                shape = RoundedCornerShape(10.dp),
                modifier = Modifier.weight(1f)
            ) {
                Icon(Icons.Rounded.CloudUpload, null, tint = VaultTokens.Accent, modifier = Modifier.size(16.dp))
                Spacer(Modifier.width(6.dp))
                Text(
                    if (prefs.cloudTreeUri.isBlank()) "Choose Drive Folder" else "Change Folder",
                    color = VaultTokens.InkPrimary,
                    fontSize = 12.sp
                )
            }
            if (prefs.cloudTreeUri.isNotBlank()) {
                TextButton(onClick = {
                    onUpdatePrefs {
                        it.copy(cloudTreeUri = "", autoUploadCloud = false, autoDeleteAfterCloud = false)
                    }
                }) {
                    Text("Clear", color = VaultTokens.Error, fontSize = 12.sp)
                }
            }
        }
        if (prefs.cloudTreeUri.isNotBlank()) {
            ToggleRow("Auto-upload after download", prefs.autoUploadCloud) { v ->
                onUpdatePrefs { it.copy(autoUploadCloud = v, autoDeleteAfterCloud = if (v) it.autoDeleteAfterCloud else false) }
            }
            if (prefs.autoUploadCloud) {
                ToggleRow("Auto-delete local copy after upload", prefs.autoDeleteAfterCloud) { v ->
                    onUpdatePrefs { it.copy(autoDeleteAfterCloud = v) }
                }
            }
        }
    }
}

@Composable
private fun SectionToggleChip(
    label: String,
    selected: Boolean,
    enabled: Boolean = true,
    onToggle: (Boolean) -> Unit
) {
    FilterChip(
        selected = selected && enabled,
        enabled = enabled,
        onClick = { onToggle(!selected) },
        label = { Text(label, fontSize = 12.sp) },
        colors = FilterChipDefaults.filterChipColors(
            selectedContainerColor = VaultTokens.Accent.copy(alpha = 0.24f),
            selectedLabelColor = VaultTokens.InkPrimary
        )
    )
}

@Composable
private fun ChipRow(label: String, options: List<String>, selected: String, onSelect: (String) -> Unit) {
    Column(modifier = Modifier.padding(vertical = 4.dp)) {
        Text(label.uppercase(Locale.US), color = VaultTokens.InkTertiary, fontSize = 11.sp, letterSpacing = 0.8.sp)
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            options.forEach { opt ->
                FilterChip(
                    selected = opt == selected,
                    onClick = { onSelect(opt) },
                    label = {
                        val text = if (opt == "0") "All" else opt.replaceFirstChar { it.uppercase() }
                        Text(text, fontSize = 12.sp)
                    },
                    colors = FilterChipDefaults.filterChipColors(
                        selectedContainerColor = VaultTokens.Accent.copy(alpha = 0.22f),
                        selectedLabelColor = VaultTokens.InkPrimary
                    )
                )
            }
        }
    }
}

@Composable
private fun ToggleRow(label: String, checked: Boolean, onCheckedChange: (Boolean) -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth().padding(vertical = 4.dp),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically
    ) {
        Text(label, color = VaultTokens.InkPrimary, fontSize = 14.sp)
        Switch(checked = checked, onCheckedChange = onCheckedChange)
    }
}

@Composable
private fun MediaViewerDialog(item: VaultMediaItem, imageLoader: ImageLoader, onDismiss: () -> Unit) {
    val context = LocalContext.current
    Dialog(onDismissRequest = onDismiss, properties = DialogProperties(usePlatformDefaultWidth = false)) {
        Box(modifier = Modifier.fillMaxSize().background(Color.Black)) {
            AsyncImage(
                model = File(item.path),
                imageLoader = imageLoader,
                contentDescription = item.name,
                contentScale = ContentScale.Fit,
                modifier = Modifier.fillMaxSize()
            )
            IconButton(
                onClick = onDismiss,
                modifier = Modifier.align(Alignment.TopEnd).statusBarsPadding().padding(12.dp)
            ) {
                Icon(Icons.Rounded.Close, "Close", tint = Color.White)
            }
            Column(
                modifier = Modifier
                    .align(Alignment.BottomCenter)
                    .fillMaxWidth()
                    .background(
                        Brush.verticalGradient(
                            colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.88f))
                        )
                    )
                    .navigationBarsPadding()
                    .padding(horizontal = 20.dp, vertical = 20.dp),
                horizontalAlignment = Alignment.CenterHorizontally
            ) {
                Text(
                    "${item.section.uppercase(Locale.US)} · ${formatBytes(item.sizeBytes)} · ${if (item.isVideo) "VIDEO" else "PHOTO"}",
                    style = VaultTokens.MonoTabular.copy(color = Color.White.copy(alpha = 0.72f)),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
                Spacer(Modifier.height(2.dp))
                Text(
                    item.name,
                    color = Color.White,
                    fontSize = 13.sp,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
                Spacer(Modifier.height(14.dp))
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    if (item.isVideo) {
                        Button(
                            onClick = {
                                runCatching {
                                    val contentUri = FileProvider.getUriForFile(
                                        context,
                                        "${context.packageName}.fileprovider",
                                        File(item.path)
                                    )
                                    val intent = Intent(Intent.ACTION_VIEW).apply {
                                        setDataAndType(contentUri, "video/*")
                                        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                                    }
                                    context.startActivity(intent)
                                }.onFailure { err ->
                                    VaultRepository.reportError("No video player available: ${err.message}")
                                }
                            },
                            colors = ButtonDefaults.buttonColors(containerColor = VaultTokens.Accent)
                        ) {
                            Icon(Icons.Rounded.PlayArrow, null)
                            Spacer(Modifier.width(6.dp))
                            Text("Play")
                        }
                    }
                    OutlinedButton(
                        onClick = {
                            runCatching {
                                val contentUri = FileProvider.getUriForFile(
                                    context,
                                    "${context.packageName}.fileprovider",
                                    File(item.path)
                                )
                                val mime = if (item.isVideo) "video/*" else "image/*"
                                val intent = Intent(Intent.ACTION_SEND).apply {
                                    type = mime
                                    putExtra(Intent.EXTRA_STREAM, contentUri)
                                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                                }
                                context.startActivity(Intent.createChooser(intent, "Share media"))
                            }.onFailure { err ->
                                VaultRepository.reportError("Could not share media: ${err.message}")
                            }
                        },
                        border = BorderStroke(1.dp, Color.White.copy(alpha = 0.35f))
                    ) {
                        Icon(Icons.Rounded.Share, null, tint = Color.White)
                        Spacer(Modifier.width(6.dp))
                        Text("Share", color = Color.White)
                    }
                }
            }
        }
    }
}

@Composable
private fun textFieldColors() = OutlinedTextFieldDefaults.colors(
    focusedBorderColor = VaultTokens.Accent,
    unfocusedBorderColor = VaultTokens.Hairline,
    focusedTextColor = VaultTokens.InkPrimary,
    unfocusedTextColor = VaultTokens.InkPrimary,
    focusedContainerColor = VaultTokens.Elevated,
    unfocusedContainerColor = VaultTokens.Elevated
)

private fun formatBytes(bytes: Long): String {
    if (bytes <= 0) return "0 B"
    val units = arrayOf("B", "KB", "MB", "GB")
    var value = bytes.toDouble()
    var idx = 0
    while (value >= 1024 && idx < units.lastIndex) {
        value /= 1024
        idx++
    }
    return String.format(Locale.US, if (idx == 0) "%.0f %s" else "%.1f %s", value, units[idx])
}

private fun formatSpeed(bps: Double): String {
    if (bps <= 0) return "--"
    return "${formatBytes(bps.toLong())}/s"
}

private val DATE_REGEX = Regex("""^\d{4}-\d{2}-\d{2}$""")

private fun parseStrictDate(raw: String): LocalDate? {
    val clean = raw.trim()
    if (!DATE_REGEX.matches(clean)) return null
    return runCatching { LocalDate.parse(clean) }.getOrNull()
}

private fun validateDateRange(sinceRaw: String, untilRaw: String): String? {
    val sinceBlank = sinceRaw.trim().isEmpty()
    val untilBlank = untilRaw.trim().isEmpty()
    val since = if (sinceBlank) null else parseStrictDate(sinceRaw)
    val until = if (untilBlank) null else parseStrictDate(untilRaw)
    if (!sinceBlank && since == null) return "Invalid Since date (use YYYY-MM-DD)"
    if (!untilBlank && until == null) return "Invalid Until date (use YYYY-MM-DD)"
    if (since != null && until != null && since.isAfter(until)) {
        return "Since date cannot be after Until date"
    }
    return null
}

private fun validateProxyUrl(raw: String): String? {
    val clean = raw.trim()
    if (clean.isEmpty()) return null
    val uri = runCatching { URI(clean) }.getOrNull() ?: return "Malformed proxy URL"
    val scheme = uri.scheme?.lowercase(Locale.US).orEmpty()
    if (scheme !in setOf("http", "https", "socks5", "socks5h")) {
        return "Proxy must use http, https, socks5, or socks5h"
    }
    if (uri.host.isNullOrBlank()) return "Proxy URL missing host"
    return null
}
