package flowers.scatter.polycarbonate

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.webkit.JavascriptInterface
import android.webkit.WebView
import android.graphics.Color
import android.view.ViewGroup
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

  override fun onCreate(savedInstanceState: Bundle?) {
    // The UI is dark whatever the phone's theme: light icons in the system bars.
    enableEdgeToEdge(SystemBarStyle.dark(Color.TRANSPARENT), SystemBarStyle.dark(Color.TRANSPARENT))
    super.onCreate(savedInstanceState)
    window.decorView.setBackgroundColor(Color.parseColor("#232428")) // the page's ground, behind the navigation bar
    PlaybackService.onAction = { action, value ->
      runOnUiThread { web?.evaluateJavascript("window.polycarbonateMedia && window.polycarbonateMedia('$action', $value)", null) }
    }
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
  // meant to be playing, it is set going again at once.
  override fun onPause() {
    super.onPause()
    if (PlaybackService.playing) web?.onResume()
  }

  override fun onDestroy() {
    PlaybackService.onAction = null
    PlaybackService.stop(applicationContext)
    super.onDestroy()
  }

  inner class Bridge {
    /** {title, artist, album, art, status: playing|paused|none, position, duration} (times in ms) */
    @JavascriptInterface
    fun update(json: String) = PlaybackService.update(applicationContext, json)
  }
}
