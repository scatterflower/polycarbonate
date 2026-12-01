//! Windows: the CD-ROM class driver's own calls on the drive letter, which
//! need no special rights.

use std::io;
use std::ptr::{null, null_mut};

use windows_sys::Win32::Foundation::{CloseHandle, GENERIC_READ, HANDLE, INVALID_HANDLE_VALUE};
use windows_sys::Win32::Storage::FileSystem::{
    CreateFileW, GetDriveTypeW, GetLogicalDrives, FILE_SHARE_READ, FILE_SHARE_WRITE, OPEN_EXISTING,
};
use windows_sys::Win32::System::IO::DeviceIoControl;

use super::{Drive, DriveInfo};
use crate::{Toc, SECTOR_BYTES};

const DRIVE_CDROM: u32 = 5;
const IOCTL_CDROM_RAW_READ: u32 = 0x0002_403E;
const IOCTL_CDROM_READ_TOC_EX: u32 = 0x0002_4054;
const IOCTL_STORAGE_CHECK_VERIFY2: u32 = 0x002D_0800;
const IOCTL_STORAGE_QUERY_PROPERTY: u32 = 0x002D_1400;
const IOCTL_STORAGE_MEDIA_REMOVAL: u32 = 0x002D_4804;
const IOCTL_STORAGE_EJECT_MEDIA: u32 = 0x002D_4808;
const FSCTL_LOCK_VOLUME: u32 = 0x0009_0018;
const FSCTL_DISMOUNT_VOLUME: u32 = 0x0009_0020;
const TRACK_MODE_CDDA: i32 = 2;

#[repr(C)]
struct RawReadInfo {
    disk_offset: i64, // in 2048-byte units, whatever the sector type
    sector_count: u32,
    track_mode: i32,
}

struct Handle(HANDLE);
unsafe impl Send for Handle {}
impl Drop for Handle {
    fn drop(&mut self) {
        unsafe { CloseHandle(self.0) };
    }
}

fn open_letter(letter: char, access: u32) -> io::Result<Handle> {
    let path: Vec<u16> = format!("\\\\.\\{letter}:").encode_utf16().chain(Some(0)).collect();
    let h = unsafe { CreateFileW(path.as_ptr(), access, FILE_SHARE_READ | FILE_SHARE_WRITE, null(), OPEN_EXISTING, 0, null_mut()) };
    if h == INVALID_HANDLE_VALUE {
        Err(io::Error::last_os_error())
    } else {
        Ok(Handle(h))
    }
}

fn ioctl(h: &Handle, code: u32, input: &[u8], output: &mut [u8]) -> io::Result<usize> {
    let mut got = 0u32;
    let ok = unsafe {
        DeviceIoControl(
            h.0,
            code,
            if input.is_empty() { null() } else { input.as_ptr().cast() },
            input.len() as u32,
            if output.is_empty() { null_mut() } else { output.as_mut_ptr().cast() },
            output.len() as u32,
            &mut got,
            null_mut(),
        )
    };
    if ok == 0 {
        Err(io::Error::last_os_error())
    } else {
        Ok(got as usize)
    }
}

/// Vendor and product, from the device descriptor.
fn identify(h: &Handle) -> (String, String) {
    let query = [0u8; 12]; // StorageDeviceProperty, PropertyStandardQuery
    let mut buf = [0u8; 1024];
    let Ok(n) = ioctl(h, IOCTL_STORAGE_QUERY_PROPERTY, &query, &mut buf) else { return Default::default() };
    let text = |at: usize| {
        let off = u32::from_le_bytes([buf[at], buf[at + 1], buf[at + 2], buf[at + 3]]) as usize;
        if off == 0 || off >= n {
            return String::new();
        }
        let end = buf[off..n].iter().position(|&b| b == 0).map_or(n, |p| off + p);
        String::from_utf8_lossy(&buf[off..end]).trim().to_string()
    };
    if n < 20 {
        return Default::default();
    }
    (text(12), text(16)) // VendorIdOffset, ProductIdOffset
}

fn letters() -> Vec<char> {
    let mask = unsafe { GetLogicalDrives() };
    ('A'..='Z')
        .enumerate()
        .filter(|(i, _)| mask & (1 << i) != 0)
        .map(|(_, c)| c)
        .filter(|c| {
            let root: Vec<u16> = format!("{c}:\\").encode_utf16().chain(Some(0)).collect();
            unsafe { GetDriveTypeW(root.as_ptr()) == DRIVE_CDROM }
        })
        .collect()
}

pub fn list() -> Vec<DriveInfo> {
    letters()
        .into_iter()
        .filter_map(|c| {
            let h = open_letter(c, 0).ok()?;
            let (vendor, model) = identify(&h);
            let disc = ioctl(&h, IOCTL_STORAGE_CHECK_VERIFY2, &[], &mut []).is_ok();
            Some(DriveInfo { id: format!("{c}:"), vendor, model, disc })
        })
        .collect()
}

pub struct WinDrive {
    h: Handle,
    info: DriveInfo,
}

pub fn open(id: &str) -> io::Result<Box<dyn Drive>> {
    let letter = id
        .chars()
        .next()
        .filter(|c| c.is_ascii_alphabetic())
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "not a drive letter"))?;
    let h = open_letter(letter.to_ascii_uppercase(), GENERIC_READ)?;
    let (vendor, model) = identify(&h);
    Ok(Box::new(WinDrive { h, info: DriveInfo { id: id.to_string(), vendor, model, disc: true } }))
}

impl Drive for WinDrive {
    fn info(&self) -> DriveInfo {
        self.info.clone()
    }

    fn toc(&mut self) -> io::Result<Toc> {
        let req = [0u8; 4]; // format 0 (TOC), LBA addressing, from the first track
        let mut buf = [0u8; 804];
        let n = ioctl(&self.h, IOCTL_CDROM_READ_TOC_EX, &req, &mut buf)?;
        Toc::parse(&buf[..n]).ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "the disc's table of contents could not be read"))
    }

    fn read(&mut self, lba: i32, count: usize, buf: &mut [u8]) -> io::Result<()> {
        if lba < 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "before the start of the disc"));
        }
        let req = RawReadInfo { disk_offset: lba as i64 * 2048, sector_count: count as u32, track_mode: TRACK_MODE_CDDA };
        let input = unsafe { std::slice::from_raw_parts((&req as *const RawReadInfo).cast::<u8>(), std::mem::size_of::<RawReadInfo>()) };
        let want = count * SECTOR_BYTES;
        let got = ioctl(&self.h, IOCTL_CDROM_RAW_READ, input, &mut buf[..want])?;
        if got != want {
            return Err(io::Error::new(io::ErrorKind::UnexpectedEof, "the drive returned less than was asked for"));
        }
        Ok(())
    }

    fn max_sectors(&self) -> usize {
        20
    }

    fn eject(&mut self) -> io::Result<()> {
        // Windows mounts an audio CD as a volume: let go of that first (if
        // something has files open on it, eject anyway), allow removal, eject.
        let _ = ioctl(&self.h, FSCTL_LOCK_VOLUME, &[], &mut []);
        let _ = ioctl(&self.h, FSCTL_DISMOUNT_VOLUME, &[], &mut []);
        let _ = ioctl(&self.h, IOCTL_STORAGE_MEDIA_REMOVAL, &[0], &mut []);
        ioctl(&self.h, IOCTL_STORAGE_EJECT_MEDIA, &[], &mut []).map(|_| ())
    }
}
