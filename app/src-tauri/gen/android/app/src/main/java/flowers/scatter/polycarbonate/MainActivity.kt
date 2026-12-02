package flowers.scatter.polycarbonate

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.PowerManager
import android.provider.Settings
import org.json.JSONObject
import android.os.Build
import android.os.Bundle
import android.webkit.WebView
import android.graphics.Color
import android.view.ViewGroup
import androidx.activity.OnBackPressedCallback
import androidx.activity.SystemBarStyle
import androidx.activity.enableEdgeToEdge
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature

// The app is the web UI in a web view. What Android needs beyond that is here
// and in PlaybackService: the page reports what is playing (by posting to the
// `PolycarbonateAndroid` object it is given), the service shows it to the
// system and keeps the app alive in the background, and the system's buttons
// come back to the page as `polycarbonateMedia(action)` calls.
class MainActivity : TauriActivity() {
  private var web: WebView? = null
  private var inBackground = false
  private var askedNotifications = false

  // Some phones stop background apps to save battery, music or not. Once, the
  // first time something plays on a phone that restricts this app, the page is
  // told so it can offer the way to the system's battery settings.
  private fun hintAboutBattery() {
    val prefs = getSharedPreferences("polycarbonate", Context.MODE_PRIVATE)
    if (prefs.getBoolean("batteryHint", false)) return
    prefs.edit().putBoolean("batteryHint", true).apply()
    val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
    if (!pm.isIgnoringBatteryOptimizations(packageName)) {
      web?.evaluateJavascript("window.polycarbonateHint && window.polycarbonateHint('battery')", null)
    }
  }

  // Back is the page's to decide (below), not the web view's history alone.
  override val handleBackNavigation: Boolean = false

  override fun onCreate(savedInstanceState: Bundle?) {
    // The UI is dark whatever the phone's theme: light icons in the system bars.
    enableEdgeToEdge(SystemBarStyle.dark(Color.TRANSPARENT), SystemBarStyle.dark(Color.TRANSPARENT))
    super.onCreate(savedInstanceState)
    window.decorView.setBackgroundColor(Color.parseColor("#232428")) // the page's ground, behind the navigation bar
    PlaybackService.onAction = { action, value ->
      runOnUiThread {
        // A paused web view will not play: wake it before asking it to.
        if (inBackground && action != "pause") web?.onResume()
        web?.evaluateJavascript("window.polycarbonateMedia && window.polycarbonateMedia('$action', $value)", null)
      }
    }
    // The phone's own player (PlayerService): its events go to the page, and
    // next / previous pressed outside the app are the page's to act on.
    PlayerService.onEvent = { json -> runOnUiThread { web?.evaluateJavascript("window.polycarbonateAudio && window.polycarbonateAudio($json)", null) } }
    PlayerService.onAction = { action -> runOnUiThread { web?.evaluateJavascript("window.polycarbonateMedia && window.polycarbonateMedia('$action', 0)", null) } }
    // Back closes what is on top (the queue, a menu, a dialog), then goes back
    // a page; from the top level the app steps aside, and the music plays on.
    onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
      override fun handleOnBackPressed() {
        val w = web
        if (w == null) { moveTaskToBack(true); return }
        w.evaluateJavascript("window.polycarbonateBack ? window.polycarbonateBack() : null") { handled ->
          if (handled != "true") { if (handled == "null" && w.canGoBack()) w.goBack() else moveTaskToBack(true) }
        }
      }
    })
  }

  override fun onWebViewCreate(webView: WebView) {
    web = webView
    // Play must work when asked for by a notification or headset button, with
    // no finger on the page.
    webView.settings.mediaPlaybackRequiresUserGesture = false
    // The page's line to the app: `PolycarbonateAndroid.postMessage(json)`.
    // It exists only for the app's own bundled pages (and the view is not
    // allowed to navigate anywhere else: see own_pages_only in lib.rs).
    if (WebViewFeature.isFeatureSupported(WebViewFeature.WEB_MESSAGE_LISTENER)) {
      WebViewCompat.addWebMessageListener(webView, "PolycarbonateAndroid", setOf("http://tauri.localhost", "https://tauri.localhost")) { _, message, _, isMainFrame, _ ->
        val json = message.data
        if (isMainFrame && json != null) report(json)
      }
    }
    // The page is kept clear of the system bars and the keyboard here, by
    // insetting the view: a web view reports only some of these to the page
    // (and not consistently), so the page is given a plain rectangle instead.
    // The window's own colour, the page's ground, shows behind the bars.
    ViewCompat.setOnApplyWindowInsetsListener(webView) { v, insets ->
      val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
      val keys = insets.getInsets(WindowInsetsCompat.Type.ime())
      val lp = v.layoutParams as? ViewGroup.MarginLayoutParams
      if (lp != null) {
        val bottom = maxOf(bars.bottom, keys.bottom)
        if (lp.bottomMargin != bottom || lp.topMargin != bars.top || lp.leftMargin != bars.left || lp.rightMargin != bars.right) {
          lp.bottomMargin = bottom; lp.topMargin = bars.top; lp.leftMargin = bars.left; lp.rightMargin = bars.right
          v.layoutParams = lp
        }
      }
      WindowInsetsCompat.CONSUMED // (nothing left over for the web view to report a second time)
    }
  }

  // Leaving the screen pauses a web view, audio and all. While music is
  // meant to be playing, it is set going again at once; and if playback is
  // started later from the notification or a headset, it is woken then (above
  // and in report).
  override fun onPause() {
    super.onPause()
    inBackground = true
    if (PlaybackService.playing || PlayerService.playing) web?.onResume()
  }

  override fun onResume() {
    super.onResume()
    inBackground = false
  }

  override fun onDestroy() {
    PlaybackService.onAction = null
    PlaybackService.stop(applicationContext)
    PlayerService.onEvent = null
    PlayerService.onAction = null
    PlayerService.stop()
    super.onDestroy()
  }

  /**
   * What the page posts: what is playing, as {title, artist, album, art,
   * status: playing|paused|none, position, duration} (times in ms) when the
   * page plays through the web view itself; or a request, {cmd: ...}.
   */
  private fun report(json: String) {
    if (json.contains("\"cmd\"")) {
      val cmd = try { JSONObject(json).optString("cmd") } catch (e: Exception) { "" }
      // The system's own list of apps and their battery setting: the listener
      // changes it there (the app does not ask for an exemption itself).
      if (cmd == "batterySettings") try { startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)) } catch (e: Exception) {}
      // A command for the phone's own player: {cmd: "audio", op, deck, ...}.
      if (cmd == "audio") {
        val m = try { JSONObject(json) } catch (e: Exception) { return }
        PlayerService.command(applicationContext, m)
        if (m.optString("op") == "play") startedPlaying()
      }
      return
    }
    PlaybackService.update(applicationContext, json)
    if (!PlaybackService.playing) return
    startedPlaying()
  }

  private fun startedPlaying() {
    hintAboutBattery()
    if (inBackground) { web?.onResume(); return }
    // The player notification is asked for when there is first something to
    // show in it (Android 13 on), not at launch.
    if (!askedNotifications && Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
      askedNotifications = true
      requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)
    }
  }
}
