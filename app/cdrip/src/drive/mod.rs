//! Optical drives: which ones there are, what is in them, and raw reads of
//! audio sectors. One backend per system, all behind [`Drive`].

use std::io;

use serde::Serialize;

use crate::Toc;

mod image;
#[cfg(target_os = "linux")]
mod linux;
#[cfg(target_os = "macos")]
mod macos;
#[cfg(windows)]
mod windows;

#[cfg(target_os = "linux")]
use linux as sys;
#[cfg(target_os = "macos")]
use macos as sys;
#[cfg(windows)]
use windows as sys;

#[derive(Clone, Debug, Serialize)]
pub struct DriveInfo {
    /// What [`open`] takes: a device path or drive letter.
    pub id: String,
    pub vendor: String,
    pub model: String,
    /// Whether a disc is in it.
    pub disc: bool,
}

impl DriveInfo {
    pub fn name(&self) -> String {
        tidy(&format!("{} {}", self.vendor, self.model))
    }
}

/// Collapses the padding drives put in their names.
pub fn tidy(s: &str) -> String {
    s.split_whitespace().collect::<Vec<_>>().join(" ")
}

pub trait Drive: Send {
    fn info(&self) -> DriveInfo;
    fn toc(&mut self) -> io::Result<Toc>;
    /// Reads `count` audio sectors starting at `lba` into `buf`
    /// (`count * 2352` bytes).
    fn read(&mut self, lba: i32, count: usize, buf: &mut [u8]) -> io::Result<()>;
    /// The most sectors one `read` should ask for.
    fn max_sectors(&self) -> usize {
        24
    }
    /// Opens the tray (or pushes the disc out).
    fn eject(&mut self) -> io::Result<()> {
        Err(io::Error::new(io::ErrorKind::Unsupported, "this drive can't be ejected from here"))
    }
}

/// The optical drives on this machine.
pub fn list() -> Vec<DriveInfo> {
    #[cfg(any(target_os = "linux", target_os = "macos", windows))]
    {
        sys::list()
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos", windows)))]
    {
        Vec::new()
    }
}

/// Opens a drive by the id [`list`] gave it. `image:<file>` opens a disc
/// image instead (raw CD audio beside a `<file>.toc`), which the tests use.
pub fn open(id: &str) -> io::Result<Box<dyn Drive>> {
    if let Some(path) = id.strip_prefix("image:") {
        return Ok(Box::new(image::Image::open(path)?));
    }
    #[cfg(any(target_os = "linux", target_os = "macos", windows))]
    {
        sys::open(id)
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos", windows)))]
    {
        Err(io::Error::new(io::ErrorKind::Unsupported, "no CD drive support on this system"))
    }
}
