//! Windows' media controls (the flyout by the volume slider, media keys,
//! headset buttons, the lock screen). A desktop program gets them by asking
//! for its window's `SystemMediaTransportControls` and keeping it told what is
//! playing; the web view's own integration is switched off (see
//! `tauri.windows.conf.json`), since it knows nothing of direct output.

use std::ffi::c_void;

use windows::core::HSTRING;
use windows::Foundation::{TypedEventHandler, Uri};
use windows::Media::{
    MediaPlaybackStatus, MediaPlaybackType, SystemMediaTransportControls, SystemMediaTransportControlsButton as Button,
    SystemMediaTransportControlsButtonPressedEventArgs as Pressed,
};
use windows::Storage::Streams::RandomAccessStreamReference;
use windows::Win32::Foundation::HWND;
use windows::Win32::System::WinRT::ISystemMediaTransportControlsInterop;

pub struct Media(SystemMediaTransportControls);

impl Media {
    /// Takes the controls for a window. `on` is told which button was pressed:
    /// `play`, `pause`, `stop`, `next` or `previous`.
    pub fn attach(hwnd: *mut c_void, on: impl Fn(&'static str) + Send + 'static) -> windows::core::Result<Media> {
        let interop = windows::core::factory::<SystemMediaTransportControls, ISystemMediaTransportControlsInterop>()?;
        let c: SystemMediaTransportControls = unsafe { interop.GetForWindow(HWND(hwnd))? };
        c.SetIsEnabled(true)?;
        c.SetIsPlayEnabled(true)?;
        c.SetIsPauseEnabled(true)?;
        c.SetIsStopEnabled(true)?;
        c.SetIsNextEnabled(true)?;
        c.SetIsPreviousEnabled(true)?;
        c.ButtonPressed(&TypedEventHandler::<SystemMediaTransportControls, Pressed>::new(move |_, args| {
            if let Some(args) = args.as_ref() {
                match args.Button()? {
                    Button::Play => on("play"),
                    Button::Pause => on("pause"),
                    Button::Stop => on("stop"),
                    Button::Next => on("next"),
                    Button::Previous => on("previous"),
                    _ => {}
                }
            }
            Ok(())
        }))?;
        Ok(Media(c))
    }

    /// What is playing (`status`: `playing`, `paused` or anything else for nothing).
    pub fn update(&self, title: &str, artist: &str, album: &str, art: &str, status: &str) -> windows::core::Result<()> {
        let c = &self.0;
        if status != "playing" && status != "paused" {
            c.DisplayUpdater()?.ClearAll()?;
            return c.SetPlaybackStatus(MediaPlaybackStatus::Closed);
        }
        let u = c.DisplayUpdater()?;
        u.SetType(MediaPlaybackType::Music)?;
        let m = u.MusicProperties()?;
        m.SetTitle(&HSTRING::from(title))?;
        m.SetArtist(&HSTRING::from(artist))?;
        m.SetAlbumTitle(&HSTRING::from(album))?;
        if !art.is_empty() {
            // (a cover that can't be fetched just leaves the tile without one)
            if let Ok(r) = Uri::CreateUri(&HSTRING::from(art)).and_then(|uri| RandomAccessStreamReference::CreateFromUri(&uri)) {
                let _ = u.SetThumbnail(&r);
            }
        }
        u.Update()?;
        c.SetPlaybackStatus(if status == "playing" { MediaPlaybackStatus::Playing } else { MediaPlaybackStatus::Paused })
    }
}
