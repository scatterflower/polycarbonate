//! The phone's own player on iOS (gen/apple/Sources/polycarbonate-app/Player.swift):
//! the same commands and events as the desktop engine, so the page drives both
//! the same way.

use std::ffi::{c_char, CStr, CString};
use std::sync::OnceLock;
use tauri::{AppHandle, Emitter};

extern "C" {
    fn pc_player_init(send: extern "C" fn(*const c_char));
    fn pc_player_load(deck: i32, url: *const c_char, meta: *const c_char);
    fn pc_player_play(deck: i32);
    fn pc_player_pause(deck: i32);
    fn pc_player_seek(deck: i32, secs: f64);
    fn pc_player_loop(deck: i32, on: bool);
    fn pc_player_release();
}

static APP: OnceLock<AppHandle> = OnceLock::new();

extern "C" fn on_event(json: *const c_char) {
    if json.is_null() {
        return;
    }
    let text = unsafe { CStr::from_ptr(json) }.to_string_lossy();
    if let (Some(app), Ok(ev)) = (APP.get(), serde_json::from_str::<serde_json::Value>(&text)) {
        let _ = app.emit("polycarbonate-audio", ev);
    }
}

pub fn attach(app: &AppHandle) {
    if APP.set(app.clone()).is_ok() {
        unsafe { pc_player_init(on_event) };
    }
}

/// One entry: the page's Output setting chooses between this and playing
/// through the web view.
#[tauri::command]
pub fn audio_devices() -> Vec<serde_json::Value> {
    vec![
        serde_json::json!({ "uid": "system", "name": "This device", "transport": "system", "rates": [], "max_bits": 0, "system": true, "codecs": "avplayer" }),
    ]
}

#[tauri::command]
pub fn audio_set_device() {}

#[tauri::command]
pub fn audio_load(deck: i32, url: String, meta: Option<serde_json::Value>) {
    let (Ok(url), Ok(meta)) = (CString::new(url), CString::new(meta.map(|m| m.to_string()).unwrap_or_else(|| "{}".into()))) else { return };
    unsafe { pc_player_load(deck, url.as_ptr(), meta.as_ptr()) }
}

#[tauri::command]
pub fn audio_play(deck: i32) {
    unsafe { pc_player_play(deck) }
}

#[tauri::command]
pub fn audio_pause(deck: i32) {
    unsafe { pc_player_pause(deck) }
}

#[tauri::command]
pub fn audio_seek(deck: i32, secs: f64) {
    unsafe { pc_player_seek(deck, secs) }
}

#[tauri::command]
pub fn audio_loop(deck: i32, on: bool) {
    unsafe { pc_player_loop(deck, on) }
}

#[tauri::command]
pub fn audio_release() {
    unsafe { pc_player_release() }
}
