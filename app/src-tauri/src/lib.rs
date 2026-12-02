//! Polycarbonate app shell. The UI is the same web frontend the server embeds; this
//! adds what a browser can't do: exclusive, bit-perfect output to an audio
//! device (macOS and Windows), the phone's own player with its lock-screen
//! controls (iOS here, Android in its activity), and reading audio CDs in this
//! machine's drive (desktop systems).

#[cfg(any(target_os = "macos", target_os = "windows", target_os = "linux"))]
mod cd;

#[cfg(any(target_os = "macos", target_os = "windows"))]
mod engine;
#[cfg(target_os = "macos")]
mod hal;
#[cfg(target_os = "ios")]
mod ios_player;
#[cfg(any(target_os = "macos", target_os = "windows"))]
mod pcm;
#[cfg(target_os = "windows")]
mod smtc;
#[cfg(any(target_os = "macos", target_os = "windows"))]
mod source;
#[cfg(target_os = "windows")]
mod wasapi;

#[cfg(target_os = "macos")]
pub mod native {
    pub use crate::engine::{Engine, Event};
    pub use crate::hal::{find_device, list_outputs, Capture, DeviceInfo};
}
#[cfg(target_os = "windows")]
pub mod native {
    pub use crate::engine::{Engine, Event};
    pub use crate::wasapi::{find_device, list_outputs, silence_test, DeviceInfo};
}

#[cfg(any(target_os = "macos", target_os = "windows"))]
mod cmds {
    use crate::engine::Engine;
    #[cfg(target_os = "macos")]
    use crate::hal;
    #[cfg(target_os = "windows")]
    use crate::wasapi as hal;
    use tauri::State;

    #[tauri::command]
    pub fn audio_devices() -> Vec<hal::DeviceInfo> {
        hal::list_outputs()
    }
    #[tauri::command]
    pub fn audio_set_device(e: State<Engine>, uid: Option<String>, exclusive: bool, bits: Option<u32>) {
        e.set_device(uid, exclusive, bits.unwrap_or(0))
    }
    #[tauri::command]
    pub fn audio_load(e: State<Engine>, deck: usize, url: String) {
        e.load(deck, url)
    }
    #[tauri::command]
    pub fn audio_play(e: State<Engine>, deck: usize) {
        e.play(deck)
    }
    #[tauri::command]
    pub fn audio_pause(e: State<Engine>, deck: usize) {
        e.pause(deck)
    }
    #[tauri::command]
    pub fn audio_seek(e: State<Engine>, deck: usize, secs: f64) {
        e.seek(deck, secs)
    }
    #[tauri::command]
    pub fn audio_loop(e: State<Engine>, deck: usize, on: bool) {
        e.set_loop(deck, on)
    }
    #[tauri::command]
    pub fn audio_release(e: State<Engine>) {
        e.release()
    }
    #[tauri::command]
    pub fn audio_tap(e: State<Engine>, on: bool) {
        e.set_tap(on)
    }
    /// Recent output for the visualizers: raw little-endian Float32, stereo.
    #[tauri::command]
    pub fn audio_take_tap(e: State<Engine>) -> tauri::ipc::Response {
        let t = e.take_tap();
        let mut bytes = Vec::with_capacity(t.len() * 4);
        for s in t {
            bytes.extend_from_slice(&s.to_le_bytes());
        }
        tauri::ipc::Response::new(bytes)
    }
}

#[cfg(not(any(target_os = "macos", target_os = "windows", target_os = "ios")))]
mod cmds {
    #[tauri::command]
    pub fn audio_devices() -> Vec<serde_json::Value> {
        Vec::new()
    }
}

fn is_web_address(url: &str) -> bool {
    (url.starts_with("https://") || url.starts_with("http://")) && url.len() < 4096 && !url.chars().any(|c| c.is_control() || c == '"')
}

/// Opens a web address in the system's browser. Links in the UI that would
/// open a new window come here: a web view has no windows of its own to open,
/// and the app's own view must never be taken over by another site.
#[tauri::command]
fn open_external(app: tauri::AppHandle, url: String) -> Result<(), String> {
    use tauri_plugin_opener::OpenerExt;
    if !is_web_address(&url) {
        return Err("not a web address".into());
    }
    app.opener().open_url(url, None::<&str>).map_err(|e| e.to_string())
}

/// The app's view shows the app's own bundled pages and nothing else. A
/// navigation anywhere else (a link the page did not intercept) is refused,
/// and handed to the system's browser if it is a web address.
fn own_pages_only<R: tauri::Runtime>() -> tauri::plugin::TauriPlugin<R> {
    tauri::plugin::Builder::new("own-pages-only")
        .on_navigation(|webview, url| {
            // (a development build is served from this machine)
            let dev = cfg!(debug_assertions) && matches!(url.host_str(), Some("localhost") | Some("127.0.0.1"));
            let own = dev || matches!(url.scheme(), "tauri" | "about" | "blob" | "data") || url.host_str() == Some("tauri.localhost");
            if !own && is_web_address(url.as_str()) {
                // Handed over from another thread: this runs on the interface
                // thread, and on Android opening a link from there waits on
                // that same thread for ever.
                use tauri::Manager;
                let (app, url) = (webview.app_handle().clone(), url.to_string());
                std::thread::spawn(move || {
                    use tauri_plugin_opener::OpenerExt;
                    let _ = app.opener().open_url(url, None::<&str>);
                });
            }
            own
        })
        .build()
}

/// Windows: what the system's media controls should show. Inert elsewhere
/// (the web view's own media session does this on the other systems).
#[tauri::command]
fn media_update(_app: tauri::AppHandle, _title: String, _artist: String, _album: String, _art: String, _status: String) {
    #[cfg(target_os = "windows")]
    {
        use tauri::Manager;
        if let Some(m) = _app.try_state::<smtc::Media>() {
            let _ = m.update(&_title, &_artist, &_album, &_art, &_status);
        }
    }
}

/// Debug builds only: lets a scripted self-test (POLYCARBONATE_EVAL_FILE) report back
/// and quit. Inert in release builds.
#[tauri::command]
fn debug_log(_app: tauri::AppHandle, _msg: String) {
    #[cfg(debug_assertions)]
    {
        if _msg == "__exit__" {
            _app.exit(0);
        } else {
            println!("[ui] {_msg}");
            // On a phone there is no console to read: keep a log in the app's
            // container too, where the test driver can fetch it.
            #[cfg(target_os = "ios")]
            {
                use std::io::Write;
                let path = std::path::PathBuf::from(std::env::var("HOME").unwrap_or_default()).join("Documents/ui.log");
                if let Ok(mut f) = std::fs::OpenOptions::new().create(true).append(true).open(path) {
                    let _ = writeln!(f, "{_msg}");
                }
            }
        }
    }
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    let builder = tauri::Builder::default().plugin(tauri_plugin_opener::init()).plugin(own_pages_only());

    let builder = builder.on_page_load(|webview, payload| {
        use tauri::webview::PageLoadEvent;
        match payload.event() {
            // The UI routes every view through the URL, so the system's own
            // back/forward gestures (two-finger swipe on a trackpad, edge swipe
            // on iOS) can drive it once WebKit is told to honour them.
            PageLoadEvent::Started => {
                #[cfg(any(target_os = "macos", target_os = "ios"))]
                let _ = webview.with_webview(|wv| unsafe {
                    let wk = wv.inner() as *mut objc2::runtime::AnyObject;
                    if !wk.is_null() {
                        let _: () = objc2::msg_send![&*wk, setAllowsBackForwardNavigationGestures: true];
                    }
                });
            }
            // Debug builds: run a scripted self-test, if one was given.
            PageLoadEvent::Finished => {
                #[cfg(debug_assertions)]
                if let Some(js) = std::env::var("POLYCARBONATE_EVAL_FILE").ok().and_then(|p| {
                    // A relative path is taken from the home directory (on a
                    // phone, the app's own container).
                    let p = std::path::PathBuf::from(p);
                    let p = if p.is_absolute() { p } else { std::path::PathBuf::from(std::env::var("HOME").unwrap_or_default()).join(p) };
                    std::fs::read_to_string(p).ok()
                }) {
                    let _ = webview.eval(&js);
                }
            }
        }
        let _ = &webview;
    });

    #[cfg(any(target_os = "macos", target_os = "windows"))]
    let builder = builder
        .setup(|app| {
            use tauri::{Emitter, Manager};
            let handle = app.handle().clone();
            app.manage(engine::Engine::new(move |ev| {
                let _ = handle.emit("polycarbonate-audio", ev);
            }));
            app.manage(cd::Cd::default());
            #[cfg(target_os = "windows")]
            if let Some(hwnd) = app.get_webview_window("main").and_then(|w| w.hwnd().ok()) {
                let handle = app.handle().clone();
                if let Ok(m) = smtc::Media::attach(hwnd.0 as *mut std::ffi::c_void, move |action| {
                    let _ = handle.emit("polycarbonate-media", action);
                }) {
                    app.manage(m);
                }
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            cmds::audio_devices,
            cmds::audio_set_device,
            cmds::audio_load,
            cmds::audio_play,
            cmds::audio_pause,
            cmds::audio_seek,
            cmds::audio_loop,
            cmds::audio_release,
            cmds::audio_tap,
            cmds::audio_take_tap,
            debug_log,
            open_external,
            media_update,
            cd::cd_drives,
            cd::cd_toc,
            cd::cd_rip,
            cd::cd_cancel,
            cd::cd_send,
            cd::cd_clear,
            cd::cd_player,
            cd::cd_eject,
            cd::cd_stop
        ]);

    #[cfg(target_os = "linux")]
    let builder = builder
        .setup(|app| {
            use tauri::Manager;
            app.manage(cd::Cd::default());
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            cmds::audio_devices,
            debug_log,
            open_external,
            media_update,
            cd::cd_drives,
            cd::cd_toc,
            cd::cd_rip,
            cd::cd_cancel,
            cd::cd_send,
            cd::cd_clear,
            cd::cd_player,
            cd::cd_eject,
            cd::cd_stop
        ]);

    #[cfg(target_os = "ios")]
    let builder = builder
        .setup(|app| {
            ios_player::attach(app.handle());
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            ios_player::audio_devices,
            ios_player::audio_set_device,
            ios_player::audio_load,
            ios_player::audio_play,
            ios_player::audio_pause,
            ios_player::audio_seek,
            ios_player::audio_loop,
            ios_player::audio_release,
            debug_log,
            open_external,
            media_update
        ]);

    // (Android's player is reached through the activity: see PlayerService.kt.)
    #[cfg(not(any(target_os = "macos", target_os = "windows", target_os = "linux", target_os = "ios")))]
    let builder = builder.invoke_handler(tauri::generate_handler![cmds::audio_devices, debug_log, open_external, media_update]);

    builder.build(tauri::generate_context!()).expect("error while building the Polycarbonate app").run(|_app, _event| {
        if let tauri::RunEvent::Exit = _event {
            // Don't leave ripped files behind in the temporary folder.
            #[cfg(any(target_os = "macos", target_os = "windows", target_os = "linux"))]
            {
                use tauri::Manager;
                _app.state::<cd::Cd>().clear();
            }
            // Give the audio device back (rate, format, exclusive access) on quit.
            #[cfg(any(target_os = "macos", target_os = "windows"))]
            {
                use tauri::Manager;
                _app.state::<engine::Engine>().release();
                std::thread::sleep(std::time::Duration::from_millis(250));
            }
        }
    });
}
