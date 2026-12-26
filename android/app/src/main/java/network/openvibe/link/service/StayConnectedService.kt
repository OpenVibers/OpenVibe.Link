package network.openvibe.link.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import network.openvibe.link.MainActivity
import network.openvibe.link.R
import network.openvibe.link.data.LinkController
import network.openvibe.link.data.Api
import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.Store
import org.json.JSONObject

/**
 * "Stay connected": the phone's one outbound connection to OpenVibe.Bot, held by an opt-in foreground service with a
 * notification the person can always see and stop (the same rule as the plan's "always visible", without any phone
 * automation). Nothing else runs here: no camera, no screen capture, no accessibility.
 */
class StayConnectedService : Service() {
    private val main = Handler(Looper.getMainLooper())
    private var tick: Runnable? = null
    private val pollScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var polling: Job? = null
    private var lastPoll = 0L

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            LinkController.stop()
            Store.keepConnected(false)
            stopSelf()
            return START_NOT_STICKY
        }
        Store.keepConnected(true)
        startForegroundCompat(this, NOTIFICATION_ID, notification("Connecting to OpenVibe…"))
        LinkController.start()
        watch()
        return START_STICKY
    }

    override fun onDestroy() {
        tick?.let { main.removeCallbacks(it) }
        tick = null
        pollScope.cancel()
        if (!Store.stayConnected) LinkController.stop()
        super.onDestroy()
    }

    private fun watch() {
        tick?.let { main.removeCallbacks(it) }
        val runnable = object : Runnable {
            override fun run() {
                val text = when {
                    LinkController.connected -> "Connected as ${Store.deviceLabel.ifBlank { "this phone" }}"
                    LinkController.state == "revoked" -> "This phone was unpaired: pair it again"
                    else -> "Offline. Reconnecting…"
                } + if (Store.agentsStopped) " · Agents stopped" else ""
                val manager = getSystemService(NotificationManager::class.java)
                manager?.notify(NOTIFICATION_ID, notification(text))
                if (Store.stayConnected && Store.signedIn && System.currentTimeMillis() - lastPoll >= 20_000 && polling?.isActive != true) {
                    lastPoll = System.currentTimeMillis()
                    polling = pollScope.launch { pollNotices() }
                }
                if (LinkController.state != "revoked") main.postDelayed(this, 5_000)
            }
        }
        tick = runnable
        main.post(runnable)
    }

    private suspend fun pollNotices() {
        try {
            if (LinkController.connected) {
                val id = LinkController.info()?.let { JSONObject(it).optString("device_id") }
                if (!id.isNullOrBlank()) runCatching { Api.devicePresence(id) }
            }
            val actions = Api.actions()
            val newest = actions.buckets.values.flatten().filter { it.isNotify && it.createdAt != null }
                .sortedBy { it.createdAt }
            val cursor = Store.noticeCursor()
            val manager = getSystemService(NotificationManager::class.java) ?: return
            for (item in newest.filter { it.createdAt!! > cursor }.takeLast(5)) {
                val open = PendingIntent.getActivity(this, item.id.hashCode(), Intent(this, MainActivity::class.java),
                    PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
                val notice = NotificationCompat.Builder(this, AGENTS_CHANNEL)
                    .setSmallIcon(R.drawable.ic_notify)
                    .setContentTitle(listOfNotNull(item.agent, item.title).joinToString(" · "))
                    .setContentText(item.summary?.removePrefix("notify · ").orEmpty())
                    .setAutoCancel(true).setContentIntent(open)
                    .setCategory(NotificationCompat.CATEGORY_MESSAGE)
                    .setPriority(NotificationCompat.PRIORITY_DEFAULT).build()
                try { manager.notify(item.id.hashCode(), notice) } catch (_: SecurityException) { /* notifications are off */ }
            }
            newest.lastOrNull()?.createdAt?.let(Store::advanceNoticeCursor)
        } catch (_: Exception) {
            // A transient Action Center or session failure is retried on the next poll.
        }
    }

    private fun notification(text: String): Notification {
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val stop = PendingIntent.getService(
            this, 1, Intent(this, StayConnectedService::class.java).setAction(ACTION_STOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        return NotificationCompat.Builder(this, CHANNEL)
            .setSmallIcon(R.drawable.ic_notify)
            .setContentTitle("OpenVibe Link")
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setContentIntent(open)
            .addAction(0, "Stop", stop)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()
    }

    companion object {
        const val ACTION_START = "network.openvibe.link.STAY_START"
        const val ACTION_STOP = "network.openvibe.link.STAY_STOP"
        const val CHANNEL = "stay_connected"
        const val AGENTS_CHANNEL = "your_agents"
        private const val NOTIFICATION_ID = 1001

        fun ensureChannel(context: Context) {
            val manager = context.getSystemService(NotificationManager::class.java) ?: return
            if (manager.getNotificationChannel(CHANNEL) == null) {
                manager.createNotificationChannel(
                    NotificationChannel(CHANNEL, context.getString(R.string.channel_stay_connected), NotificationManager.IMPORTANCE_LOW).apply {
                        description = "The phone's connection to OpenVibe"
                        setShowBadge(false)
                    },
                )
            }
            if (manager.getNotificationChannel(AGENTS_CHANNEL) == null) {
                manager.createNotificationChannel(NotificationChannel(AGENTS_CHANNEL, "Your agents", NotificationManager.IMPORTANCE_DEFAULT).apply {
                    description = "Notifications your agents asked to show on this phone"
                })
            }
        }

        /**
         * "This phone"'s notifications line from Android's current state: the app-wide switch and the "Your agents"
         * channel, made sure of first and then read (DeviceAccess.currentNotificationsLine holds the rule).
         */
        fun noticesLine(context: Context): String = DeviceAccess.currentNotificationsLine(
            stayConnected = Store.stayConnected,
            signedIn = Store.signedIn,
            // watch() stops its tick, and with it the notice poll, once the link is revoked.
            linkRevoked = LinkController.state == "revoked",
            sdk = Build.VERSION.SDK_INT,
            appAllowed = { NotificationManagerCompat.from(context).areNotificationsEnabled() },
            ensureChannel = { ensureChannel(context) },
            channelImportance = {
                context.getSystemService(NotificationManager::class.java)?.getNotificationChannel(AGENTS_CHANNEL)?.importance
            },
        )

        fun start(context: Context) {
            ensureChannel(context)
            val intent = Intent(context, StayConnectedService::class.java).setAction(ACTION_START)
            ContextCompat.startForegroundService(context, intent)
        }

        fun stop(context: Context) {
            context.startService(Intent(context, StayConnectedService::class.java).setAction(ACTION_STOP))
            context.stopService(Intent(context, StayConnectedService::class.java))
        }

        fun startForegroundCompat(service: Service, id: Int, notification: Notification) {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                service.startForeground(id, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
            } else {
                service.startForeground(id, notification)
            }
        }
    }
}
