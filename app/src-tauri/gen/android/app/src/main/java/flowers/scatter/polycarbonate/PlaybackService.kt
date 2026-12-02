package flowers.scatter.polycarbonate

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.AudioManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.SystemClock
import android.support.v4.media.MediaMetadataCompat
import android.support.v4.media.session.MediaSessionCompat
import android.support.v4.media.session.PlaybackStateCompat
import androidx.core.app.NotificationCompat
import androidx.media.session.MediaButtonReceiver
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL
import kotlin.concurrent.thread

// For playing through the web view (Settings, Output, "Web player"); the
// phone's own player, the default, is PlayerService. This service is what
// makes Android treat the app as a music player while the web view plays: a
// media session (lock screen, notification, headset and car buttons, the
// system's output switcher) and a foreground notification so the app is not
// stopped in the background. It holds no wake lock of its own: the system
// keeps the phone awake while audio is coming out.
//
// After a pause the service stays in the foreground for ten minutes: the
// figure Android's own media library uses and the system itself enforces for
// a paused media session. Within that time Play resumes at once. After it the
// service steps down (the notification and session stay), and Play from the
// notification, the system's player or a headset brings it back up: those
// presses carry a short allowance to start a foreground service.
class PlaybackService : Service() {
  companion object {
    /** Music is meant to be sounding (the page said so). */
    @Volatile var playing = false
    /** Where button presses go: (action, value). Set by the activity. */
    @Volatile var onAction: ((String, Long) -> Unit)? = null
    private const val CHANNEL = "playback"
    private const val EXTRA = "state"
    @Volatile private var running = false

    fun update(context: Context, json: String) {
      val status = try { JSONObject(json).optString("status") } catch (e: Exception) { return }
      playing = status == "playing"
      if (status != "playing" && status != "paused") { stop(context); return }
      // Nothing to keep alive for a player that is paused and has no session yet.
      if (!running && !playing) return
      val intent = Intent(context, PlaybackService::class.java).putExtra(EXTRA, json)
      try {
        // (already running: a plain start is always allowed, and reaches onStartCommand the same)
        if (!running && Build.VERSION.SDK_INT >= 26) context.startForegroundService(intent) else context.startService(intent)
      } catch (e: Exception) { /* not allowed from the background just now: the next report tries again */ }
    }

    fun stop(context: Context) {
      playing = false
      if (running) context.stopService(Intent(context, PlaybackService::class.java))
    }
  }

  private lateinit var session: MediaSessionCompat
  private val main = Handler(Looper.getMainLooper())
  private var artUrl = ""
  private var art: Bitmap? = null
  private var last: JSONObject? = null
  // Paused this long, the service leaves the foreground (and can be reclaimed
  // by the system); the notification stays, and can be swiped away.
  private val stepDown = Runnable {
    if (!playing) {
      if (Build.VERSION.SDK_INT >= 24) stopForeground(STOP_FOREGROUND_DETACH) else @Suppress("DEPRECATION") stopForeground(false)
    }
  }
  private val foregroundAfterPauseMs = 10 * 60 * 1000L

  // Headphones pulled out, Bluetooth gone: don't carry on through the speaker.
  private val noisy = object : BroadcastReceiver() {
    override fun onReceive(c: Context?, i: Intent?) { if (playing) onAction?.invoke("pause", 0) }
  }

  override fun onBind(intent: Intent?): IBinder? = null

  override fun onCreate() {
    super.onCreate()
    running = true
    if (Build.VERSION.SDK_INT >= 26) {
      val ch = NotificationChannel(CHANNEL, "Playback", NotificationManager.IMPORTANCE_LOW)
      ch.setShowBadge(false)
      getSystemService(NotificationManager::class.java).createNotificationChannel(ch)
    }
    session = MediaSessionCompat(this, "Polycarbonate")
    session.setCallback(object : MediaSessionCompat.Callback() {
      // Play may arrive after the service has stepped down: go back to the
      // foreground here, while the press's allowance to do so still holds.
      override fun onPlay() {
        last?.let { startInForeground(notification(it.optString("title"), it.optString("artist"), true)) }
        onAction?.invoke("play", 0)
      }
      override fun onPause() { onAction?.invoke("pause", 0) }
      // Stop (and the notification being swiped away) ends the session.
      override fun onStop() { onAction?.invoke("pause", 0); stopSelf() }
      override fun onSkipToNext() { onAction?.invoke("next", 0) }
      override fun onSkipToPrevious() { onAction?.invoke("previous", 0) }
      override fun onSeekTo(pos: Long) { onAction?.invoke("seek", pos) }
    })
    val open = packageManager.getLaunchIntentForPackage(packageName)
    if (open != null) session.setSessionActivity(PendingIntent.getActivity(this, 0, open, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT))
    session.isActive = true
    val filter = IntentFilter(AudioManager.ACTION_AUDIO_BECOMING_NOISY)
    if (Build.VERSION.SDK_INT >= 33) registerReceiver(noisy, filter, Context.RECEIVER_NOT_EXPORTED) else registerReceiver(noisy, filter)
  }

  override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
    MediaButtonReceiver.handleIntent(session, intent) // a headset or notification button
    val json = intent?.getStringExtra(EXTRA)
    if (json != null) { try { last = JSONObject(json) } catch (e: Exception) {} }
    // Every start is answered by going to the foreground at once: a service
    // started as a foreground one (by a media button, say) that doesn't is
    // killed by the system a few seconds later, and the app with it.
    show()
    return START_NOT_STICKY
  }

  private fun show() {
    val s = last
    if (s == null) {
      // Started by a button with nothing known yet: a foreground service must
      // still show itself promptly.
      startInForeground(notification("Polycarbonate", "", false))
      return
    }
    val isPlaying = s.optString("status") == "playing"
    val duration = s.optLong("duration", 0)
    val url = s.optString("art")
    if (url != artUrl) { artUrl = url; art = null; if (url.isNotEmpty()) fetchArt(url) }

    val meta = MediaMetadataCompat.Builder()
      .putString(MediaMetadataCompat.METADATA_KEY_TITLE, s.optString("title"))
      .putString(MediaMetadataCompat.METADATA_KEY_ARTIST, s.optString("artist"))
      .putString(MediaMetadataCompat.METADATA_KEY_ALBUM, s.optString("album"))
    if (duration > 0) meta.putLong(MediaMetadataCompat.METADATA_KEY_DURATION, duration)
    art?.let { meta.putBitmap(MediaMetadataCompat.METADATA_KEY_ALBUM_ART, it) }
    session.setMetadata(meta.build())
    session.setPlaybackState(PlaybackStateCompat.Builder()
      .setActions(PlaybackStateCompat.ACTION_PLAY or PlaybackStateCompat.ACTION_PAUSE or PlaybackStateCompat.ACTION_PLAY_PAUSE or
        PlaybackStateCompat.ACTION_SKIP_TO_NEXT or PlaybackStateCompat.ACTION_SKIP_TO_PREVIOUS or PlaybackStateCompat.ACTION_SEEK_TO or PlaybackStateCompat.ACTION_STOP)
      .setState(if (isPlaying) PlaybackStateCompat.STATE_PLAYING else PlaybackStateCompat.STATE_PAUSED,
        s.optLong("position", 0), if (isPlaying) 1f else 0f, SystemClock.elapsedRealtime())
      .build())

    startInForeground(notification(s.optString("title"), s.optString("artist"), isPlaying))
    main.removeCallbacks(stepDown)
    if (isPlaying) {
    } else {
      // Paused: the foreground state goes a while later (see the top of this file).
      release()
      main.postDelayed(stepDown, foregroundAfterPauseMs)
    }
  }

  private fun startInForeground(n: Notification) {
    try {
      if (Build.VERSION.SDK_INT >= 29) startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK) else startForeground(1, n)
    } catch (e: Exception) {
      getSystemService(NotificationManager::class.java).notify(1, n)
    }
  }

  private fun notification(title: String, artist: String, isPlaying: Boolean): Notification {
    fun button(icon: Int, label: String, action: Long) =
      NotificationCompat.Action(icon, label, MediaButtonReceiver.buildMediaButtonPendingIntent(this, action))
    val b = NotificationCompat.Builder(this, CHANNEL)
      .setSmallIcon(R.drawable.ic_stat_playing)
      .setContentTitle(title)
      .setContentText(artist)
      .setLargeIcon(art)
      .setContentIntent(session.controller.sessionActivity)
      .setDeleteIntent(MediaButtonReceiver.buildMediaButtonPendingIntent(this, PlaybackStateCompat.ACTION_STOP))
      .setVisibility(NotificationCompat.VISIBILITY_PUBLIC)
      .setOnlyAlertOnce(true)
      .setShowWhen(false)
      .setOngoing(isPlaying)
      .addAction(button(android.R.drawable.ic_media_previous, "Previous", PlaybackStateCompat.ACTION_SKIP_TO_PREVIOUS))
      .addAction(if (isPlaying) button(android.R.drawable.ic_media_pause, "Pause", PlaybackStateCompat.ACTION_PAUSE)
                 else button(android.R.drawable.ic_media_play, "Play", PlaybackStateCompat.ACTION_PLAY))
      .addAction(button(android.R.drawable.ic_media_next, "Next", PlaybackStateCompat.ACTION_SKIP_TO_NEXT))
      .setStyle(androidx.media.app.NotificationCompat.MediaStyle().setMediaSession(session.sessionToken).setShowActionsInCompactView(0, 1, 2))
    return b.build()
  }

  // The cover comes from the server, off the main thread; the notification is
  // redrawn when it arrives (if it is still the cover that is wanted).
  private fun fetchArt(url: String) {
    thread {
      val bmp = try {
        val c = URL(url).openConnection() as HttpURLConnection
        c.connectTimeout = 8000; c.readTimeout = 8000
        c.inputStream.use { BitmapFactory.decodeStream(it) }
      } catch (e: Exception) { null }
      if (bmp != null) main.post { if (url == artUrl && running) { art = bmp; show() } }
    }
  }

  private fun release() {
  }

  // The app was swiped away: the web view (and the music) goes with it.
  override fun onTaskRemoved(rootIntent: Intent?) {
    stopSelf()
    super.onTaskRemoved(rootIntent)
  }

  override fun onDestroy() {
    running = false
    playing = false
    main.removeCallbacks(stepDown)
    try { unregisterReceiver(noisy) } catch (e: Exception) {}
    release()
    session.isActive = false
    session.release()
    getSystemService(NotificationManager::class.java).cancel(1)
    super.onDestroy()
  }
}
