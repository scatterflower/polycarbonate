package flowers.scatter.polycarbonate

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.PowerManager
import android.provider.Settings
import android.os.Build
import android.os.Bundle
import android.webkit.JavascriptInterface
import android.webkit.WebView
import android.graphics.Color
import android.view.ViewGroup
import androidx.activity.OnBackPressedCallback
import androidx.activity.SystemBarStyle
import androidx.activity.enableEdgeToEdge
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat

// The app is the web UI in a web view. What Android needs beyond that is here
// and in PlaybackService: the page reports what is playing (through the
// `PolycarbonateAndroid` object it is given), the service shows it to the
// system and keeps the app alive in the background, and the system's buttons
// come back to the page as `polycarbonateMedia(action)` calls.
class MainActivity : TauriActivity() {
  private var web: WebView? = null
  private var inBackground = false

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
    // The playback notification is a notification: ask to show it (Android 13 on).
    if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
      requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)
    }
  }

  override fun onWebViewCreate(webView: WebView) {
    web = webView
    // Play must work when asked for by a notification or headset button, with
    // no finger on the page.
    webView.settings.mediaPlaybackRequiresUserGesture = false
    webView.addJavascriptInterface(Bridge(), "PolycarbonateAndroid")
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
  // and in Bridge.update).
  override fun onPause() {
    super.onPause()
    inBackground = true
    if (PlaybackService.playing) web?.onResume()
  }

  override fun onResume() {
    super.onResume()
    inBackground = false
  }

  override fun onDestroy() {
    PlaybackService.onAction = null
    PlaybackService.stop(applicationContext)
    super.onDestroy()
  }

  inner class Bridge {
    /** {title, artist, album, art, status: playing|paused|none, position, duration} (times in ms) */
    @JavascriptInterface
    fun update(json: String) {
      PlaybackService.update(applicationContext, json)
      if (PlaybackService.playing) runOnUiThread { if (inBackground) web?.onResume() else askToRunUnrestricted() }
    }
  }

  // Many phones stop a background app to save battery whatever it is doing,
  // music included. The first time something plays, Android's own dialog asks
  // whether this app may be left running. Asked once; the answer is the listener's.
  private fun askToRunUnrestricted() {
    val prefs = getSharedPreferences("polycarbonate", Context.MODE_PRIVATE)
    if (prefs.getBoolean("askedBattery", false)) return
    prefs.edit().putBoolean("askedBattery", true).apply()
    val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
    if (pm.isIgnoringBatteryOptimizations(packageName)) return
    try {
      startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
    } catch (e: Exception) { /* a phone without that screen */ }
  }
}
