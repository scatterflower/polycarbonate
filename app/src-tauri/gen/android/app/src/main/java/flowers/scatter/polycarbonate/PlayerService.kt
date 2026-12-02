package flowers.scatter.polycarbonate

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Handler
import android.os.Looper
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.ForwardingPlayer
import androidx.media3.common.MediaItem
import androidx.media3.common.MediaMetadata
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.session.DefaultMediaNotificationProvider
import androidx.media3.session.MediaSession
import androidx.media3.session.MediaSessionService
import org.json.JSONObject

// The phone's own player: ExoPlayer inside a media session service. The page
// decides what plays (the queue lives there) and this plays it: decoding,
// audio focus, the notification, lock screen, headset and car controls, and
// staying alive in the background are all the system's usual machinery.
//
// The page drives two "decks", as it does everywhere else: the one sounding
// and the one holding the next track. Here they are the current item of the
// player's playlist and the item after it, so the change from one to the next
// is made by the player itself, without a gap and without waiting for the page.
//
// Commands arrive as JSON (see MainActivity.report): {op, deck, url, meta,
// secs, on}. Events go back as {deck, kind, pos, dur, msg}; the kinds are the
// ones the desktop engine sends (time, playing, waiting, ended, error) plus
// play and pause for changes the page did not ask for (a headset button, a
// call, the notification).
@androidx.annotation.OptIn(androidx.media3.common.util.UnstableApi::class)
class PlayerService : MediaSessionService() {
  companion object {
    /** Events for the page, as JSON. Set by the activity. */
    @Volatile var onEvent: ((String) -> Unit)? = null
    /** Next / previous pressed outside the app. Set by the activity. */
    @Volatile var onAction: ((String) -> Unit)? = null
    /** Music is meant to be sounding. */
    @Volatile var playing = false
    private var instance: PlayerService? = null
    private val waiting = ArrayList<JSONObject>()

    /** Main thread only. Starts the service on the first command. */
    fun command(context: Context, m: JSONObject) {
      val s = instance
      if (s != null) { s.run(m); return }
      if (m.optString("op") == "release") { waiting.clear(); return }
      waiting.add(m)
      // (Refused if the app is in the background with nothing playing; the
      // page hears nothing back and its own watchdog reports the failure.)
      try { context.startService(Intent(context, PlayerService::class.java)) } catch (e: Exception) { waiting.clear() }
    }

    fun stop() {
      waiting.clear()
      instance?.shutDown()
    }
  }

  private lateinit var player: ExoPlayer
  private var session: MediaSession? = null
  private val main = Handler(Looper.getMainLooper())
  private var fromPage = false // a change the page asked for is not reported back to it as news

  private val tick = object : Runnable {
    override fun run() {
      if (player.isPlaying) emit("time")
      main.postDelayed(this, 500)
    }
  }

  override fun onCreate() {
    super.onCreate()
    player = ExoPlayer.Builder(this)
      .setAudioAttributes(AudioAttributes.Builder().setUsage(C.USAGE_MEDIA).setContentType(C.AUDIO_CONTENT_TYPE_MUSIC).build(), true)
      .setHandleAudioBecomingNoisy(true)
      .setWakeMode(C.WAKE_MODE_NETWORK)
      .build()
    player.addListener(listener)
    // Next and previous belong to the page's queue, not this two-item list.
    val outward = object : ForwardingPlayer(player) {
      private val extra = intArrayOf(Player.COMMAND_SEEK_TO_NEXT, Player.COMMAND_SEEK_TO_NEXT_MEDIA_ITEM, Player.COMMAND_SEEK_TO_PREVIOUS, Player.COMMAND_SEEK_TO_PREVIOUS_MEDIA_ITEM)
      override fun getAvailableCommands(): Player.Commands = super.getAvailableCommands().buildUpon().addAll(*extra).build()
      override fun isCommandAvailable(command: Int): Boolean = extra.contains(command) || super.isCommandAvailable(command)
      override fun hasNextMediaItem() = true
      override fun hasPreviousMediaItem() = true
      override fun seekToNext() { onAction?.invoke("next") }
      override fun seekToNextMediaItem() { onAction?.invoke("next") }
      override fun seekToPrevious() { onAction?.invoke("previous") }
      override fun seekToPreviousMediaItem() { onAction?.invoke("previous") }
    }
    val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
      PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
    session = MediaSession.Builder(this, outward).setSessionActivity(open).build()
    setMediaNotificationProvider(DefaultMediaNotificationProvider.Builder(this).build().also { it.setSmallIcon(R.drawable.ic_stat_playing) })
    // (Sessions are otherwise only taken up when a controller connects; this
    // one is driven from the activity directly, so it is registered here for
    // the notification and the foreground state to follow it.)
    addSession(session!!)
    instance = this
    main.post(tick)
    val queued = ArrayList(waiting)
    waiting.clear()
    queued.forEach { run(it) }
  }

  override fun onGetSession(controllerInfo: MediaSession.ControllerInfo): MediaSession? = session

  // Swiping the app away ends playback, as closing a player does.
  override fun onTaskRemoved(rootIntent: Intent?) { shutDown() }

  override fun onDestroy() {
    main.removeCallbacks(tick)
    instance = null
    playing = false
    session?.release()
    session = null
    player.removeListener(listener)
    player.release()
    super.onDestroy()
  }

  private fun shutDown() {
    fromPage = true
    player.stop()
    player.clearMediaItems()
    fromPage = false
    playing = false
    stopSelf()
  }

  private fun deckAt(index: Int): Int = if (index in 0 until player.mediaItemCount) player.getMediaItemAt(index).mediaId.toIntOrNull() ?: -1 else -1
  private fun currentDeck(): Int = deckAt(player.currentMediaItemIndex)
  private fun indexOf(deck: Int): Int = (0 until player.mediaItemCount).firstOrNull { deckAt(it) == deck } ?: -1

  private fun run(m: JSONObject) {
    fromPage = true
    try { handle(m) } finally { fromPage = false }
  }

  private fun handle(m: JSONObject) {
    val deck = m.optInt("deck", 0)
    val cur = currentDeck()
    when (m.optString("op")) {
      "load" -> {
        val url = m.optString("url")
        val at = indexOf(deck)
        if (url.isEmpty()) {
          if (at < 0) return
          if (at == player.currentMediaItemIndex) { player.playWhenReady = false; player.clearMediaItems() } else player.removeMediaItem(at)
          return
        }
        // (The page lines the next track up again whenever its plan changes;
        // the same address twice is the same track.)
        if (at >= 0 && player.getMediaItemAt(at).localConfiguration?.uri.toString() == url && at != player.currentMediaItemIndex) return
        val meta = m.optJSONObject("meta") ?: JSONObject()
        val item = MediaItem.Builder().setMediaId(deck.toString()).setUri(url).setMediaMetadata(
          MediaMetadata.Builder()
            .setTitle(meta.optString("title")).setArtist(meta.optString("artist")).setAlbumTitle(meta.optString("album"))
            .setArtworkUri(meta.optString("art").takeIf { it.isNotEmpty() }?.let { Uri.parse(it) })
            .build()).build()
        if (cur < 0 || cur == deck) {
          player.repeatMode = Player.REPEAT_MODE_OFF
          player.setMediaItem(item)
          player.prepare()
        } else {
          val after = player.currentMediaItemIndex + 1
          if (player.mediaItemCount > after) player.removeMediaItems(after, player.mediaItemCount)
          player.addMediaItem(item)
        }
      }
      "play" -> {
        if (cur != deck) {
          val at = indexOf(deck)
          if (at < 0) return
          // The page skipped to the track it had lined up.
          player.repeatMode = Player.REPEAT_MODE_OFF
          player.seekTo(at, 0)
          if (at > 0) player.removeMediaItems(0, at)
        }
        if (player.playbackState == Player.STATE_IDLE) player.prepare()
        player.play()
      }
      "pause" -> if (cur == deck) player.pause()
      "seek" -> if (cur == deck) { player.seekTo((m.optDouble("secs", 0.0) * 1000).toLong()); emit("time") }
      "loop" -> if (cur == deck) player.repeatMode = if (m.optBoolean("on")) Player.REPEAT_MODE_ONE else Player.REPEAT_MODE_OFF
      "release" -> shutDown()
    }
    playing = player.playWhenReady && player.mediaItemCount > 0
  }

  private fun emit(kind: String, deck: Int = currentDeck(), msg: String? = null) {
    if (deck < 0) return
    val e = JSONObject().put("deck", deck).put("kind", kind)
    if (kind == "time") {
      e.put("pos", player.currentPosition / 1000.0)
      val d = player.duration
      if (d != C.TIME_UNSET && d > 0) e.put("dur", d / 1000.0)
    }
    if (msg != null) e.put("msg", msg)
    onEvent?.invoke(e.toString())
  }

  private val listener = object : Player.Listener {
    override fun onMediaItemTransition(item: MediaItem?, reason: Int) {
      if (reason != Player.MEDIA_ITEM_TRANSITION_REASON_AUTO) return
      // The track ended and the one lined up after it has begun.
      val now = currentDeck()
      val at = player.currentMediaItemIndex
      if (now >= 0) emit("ended", 1 - now)
      if (at > 0) player.removeMediaItems(0, at)
      if (now >= 0 && player.isPlaying) emit("playing", now)
    }

    override fun onPlaybackStateChanged(state: Int) {
      when (state) {
        Player.STATE_BUFFERING -> emit("waiting")
        Player.STATE_READY -> { emit("time"); if (player.playWhenReady) emit("playing") }
        Player.STATE_ENDED -> emit("ended")
        else -> {}
      }
    }

    override fun onIsPlayingChanged(isPlaying: Boolean) {
      if (isPlaying) emit("playing")
    }

    override fun onPlayWhenReadyChanged(playWhenReady: Boolean, reason: Int) {
      playing = playWhenReady && player.mediaItemCount > 0
      if (fromPage || player.playbackState == Player.STATE_ENDED) return
      emit(if (playWhenReady) "play" else "pause")
    }

    override fun onPlayerError(error: PlaybackException) {
      emit("error", msg = "Could not play this track (${error.errorCodeName.lowercase().replace('_', ' ')}).")
    }
  }
}
