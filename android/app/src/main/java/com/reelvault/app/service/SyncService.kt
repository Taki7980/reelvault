package com.reelvault.app.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import com.reelvault.app.MainActivity
import com.reelvault.app.R
import com.reelvault.app.data.VaultRepository
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

/**
 * Android 14/15 dataSync Foreground Service that drains VaultRepository's FIFO queue
 * while keeping the process alive and showing live progress in the notification shade.
 */
class SyncService : Service() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var workerJob: Job? = null
    private var wakeLock: PowerManager.WakeLock? = null
    private var wifiLock: WifiManager.WifiLock? = null

    override fun onCreate() {
        super.onCreate()
        VaultRepository.init(this)
        ensureChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_CANCEL) {
            VaultRepository.cancelAll()
            stopSelf()
            return START_NOT_STICKY
        }

        val notification = buildNotification("Starting archive…", 0, true)
        val started = runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                startForeground(NOTIF_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
            } else {
                startForeground(NOTIF_ID, notification)
            }
        }
        if (started.isFailure) {
            stopSelf()
            return START_NOT_STICKY
        }

        if (workerJob?.isActive != true) {
            acquireLocks()
            var lastNotifyMs = 0L
            var lastPhase = ""
            var lastWakeRefreshMs = System.currentTimeMillis()
            val progressObserver = serviceScope.launch {
                VaultRepository.state
                    .map { it.active }
                    .distinctUntilChanged()
                    .collectLatest { act ->
                        if (!act.isActive) return@collectLatest
                        val phaseChanged = act.phase != lastPhase
                        lastPhase = act.phase
                        val title = if (act.section.isNotBlank()) "${act.target} · ${act.section}" else act.target
                        if (act.phase == "waiting") {
                            while (currentCoroutineContext().isActive) {
                                refreshWakeLockIfNeeded(lastWakeRefreshMs)?.let { lastWakeRefreshMs = it }
                                val rem = act.waitingSecondsRemaining()
                                val waitBody = if (rem > 0) {
                                    "Paused for rate limit. Continuing in ${formatCountdown(rem)}"
                                } else {
                                    "Resuming archive..."
                                }
                                notify(buildNotification("$title · $waitBody", 0, true))
                                lastNotifyMs = System.currentTimeMillis()
                                if (rem <= 0) break
                                delay(1000L)
                            }
                            return@collectLatest
                        }
                        val now = System.currentTimeMillis()
                        refreshWakeLockIfNeeded(lastWakeRefreshMs)?.let { lastWakeRefreshMs = it }
                        if (phaseChanged || now - lastNotifyMs >= 1000L) {
                            lastNotifyMs = now
                            val body = if (act.totalItems > 0) {
                                "${act.doneItems} / ${act.totalItems} items"
                            } else {
                                act.message
                            }
                            val pct = act.donePercent.toInt().coerceIn(0, 100)
                            notify(buildNotification("$title · $body", pct, act.totalItems <= 0))
                        }
                    }
            }
            workerJob = serviceScope.launch {
                try {
                    var completedCount = 0
                    while (true) {
                        if (VaultRepository.state.value.stopRequested) break
                        if (VaultRepository.state.value.queue.isEmpty()) break
                        if (!waitForNetworkIfNeeded()) break
                        val next = VaultRepository.popNextJob() ?: break
                        // Refresh WakeLock per job so long multi-profile batches do not expire.
                        runCatching { wakeLock?.acquire(WAKE_LOCK_TIMEOUT_MS) }
                        // Inter-account cooldown protects phone IP from burst 429s during batch syncs.
                        if (completedCount > 0) {
                            delay(6_000L)
                        }
                        VaultRepository.runJobBlocking(next)
                        completedCount++
                    }
                } finally {
                    progressObserver.cancel()
                    workerJob = null
                    releaseLocks()
                    runCatching { stopForeground(STOP_FOREGROUND_REMOVE) }
                    stopSelf()
                }
            }
        }
        return START_NOT_STICKY
    }

    override fun onTimeout(startId: Int, fgsType: Int) {
        // Android 15 enforces a 6-hour daily dataSync foreground limit.
        VaultRepository.cancelAll()
        stopSelf()
    }

    private fun isNetworkAvailable(): Boolean {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return true
        return runCatching {
            val net = cm.activeNetwork ?: return@runCatching false
            val caps = cm.getNetworkCapabilities(net) ?: return@runCatching false
            caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
        }.getOrDefault(true)
    }

    private suspend fun waitForNetworkIfNeeded(): Boolean {
        if (isNetworkAvailable()) return true
        notify(buildNotification("No network connection. Queue paused safely.", 0, true))
        var lastRefreshMs = System.currentTimeMillis()
        while (currentCoroutineContext().isActive) {
            if (VaultRepository.state.value.stopRequested) return false
            if (VaultRepository.state.value.queue.isEmpty()) return false
            if (isNetworkAvailable()) return true
            refreshWakeLockIfNeeded(lastRefreshMs)?.let { lastRefreshMs = it }
            delay(3_000L)
        }
        return false
    }

    private fun refreshWakeLockIfNeeded(lastRefreshMs: Long): Long? {
        val now = System.currentTimeMillis()
        if (now - lastRefreshMs < WAKE_LOCK_REFRESH_MS) return null
        runCatching { wakeLock?.acquire(WAKE_LOCK_TIMEOUT_MS) }
        return now
    }

    private fun formatCountdown(seconds: Long): String {
        val safe = seconds.coerceAtLeast(0L)
        return if (safe >= 60L) {
            val mins = safe / 60L
            val secs = safe % 60L
            "${mins}m ${secs}s"
        } else {
            "${safe}s"
        }
    }

    private fun acquireLocks() {
        val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
        wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "reelvault:sync").apply {
            setReferenceCounted(false)
            acquire(WAKE_LOCK_TIMEOUT_MS)
        }
        val wm = applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager
        val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            WifiManager.WIFI_MODE_FULL_LOW_LATENCY
        } else {
            @Suppress("DEPRECATION")
            WifiManager.WIFI_MODE_FULL_HIGH_PERF
        }
        wifiLock = wm.createWifiLock(mode, "reelvault:wifi").apply {
            setReferenceCounted(false)
            acquire()
        }
    }

    private fun releaseLocks() {
        runCatching { if (wakeLock?.isHeld == true) wakeLock?.release() }
        runCatching { if (wifiLock?.isHeld == true) wifiLock?.release() }
    }

    private fun ensureChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val ch = NotificationChannel(CHANNEL_ID, "ReelVault Downloads", NotificationManager.IMPORTANCE_LOW)
            val nm = getSystemService(NotificationManager::class.java)
            nm.createNotificationChannel(ch)
        }
    }

    private fun notify(notification: Notification) {
        runCatching {
            val nm = getSystemService(NotificationManager::class.java)
            nm?.notify(NOTIF_ID, notification)
        }
    }

    private fun buildNotification(text: String, progress: Int, indeterminate: Boolean): Notification {
        val openIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )
        val cancelIntent = PendingIntent.getService(
            this,
            1,
            Intent(this, SyncService::class.java).setAction(ACTION_CANCEL),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_reelvault)
            .setContentTitle("ReelVault")
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setProgress(100, progress, indeterminate)
            .setContentIntent(openIntent)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Cancel", cancelIntent)
            .build()
    }

    override fun onDestroy() {
        releaseLocks()
        serviceScope.cancel()
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    companion object {
        private const val CHANNEL_ID = "reelvault_sync"
        private const val NOTIF_ID = 4101
        private const val ACTION_CANCEL = "com.reelvault.app.CANCEL"
        private const val WAKE_LOCK_TIMEOUT_MS = 60 * 60 * 1000L
        private const val WAKE_LOCK_REFRESH_MS = 10 * 60 * 1000L

        fun start(context: Context): Boolean {
            val intent = Intent(context, SyncService::class.java)
            return runCatching {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    context.startForegroundService(intent)
                } else {
                    context.startService(intent)
                }
                true
            }.getOrDefault(false)
        }
    }
}
