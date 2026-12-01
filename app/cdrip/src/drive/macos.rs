//! macOS: the CD media ioctls on the raw disk device. Drives and the discs
//! in them are found in the I/O Registry (through `ioreg`).

use std::fs::File;
use std::io;
use std::os::unix::io::AsRawFd;
use std::process::Command;

use super::{Drive, DriveInfo};
use crate::{Toc, SECTOR_BYTES};

// <IOKit/storage/IOCDMediaBSDClient.h>
const DKIOCCDREAD: libc::c_ulong = 0xC020_6460; // _IOWR('d', 96, dk_cd_read_t)
const DKIOCCDREADTOC: libc::c_ulong = 0xC018_6464; // _IOWR('d', 100, dk_cd_read_toc_t)
const AREA_USER: u8 = 0x10;
const TYPE_CDDA: u8 = 0x01;

#[repr(C)]
struct DkCdRead {
    offset: u64,
    sector_area: u8,
    sector_type: u8,
    reserved: [u8; 10],
    buffer_length: u32,
    buffer: *mut libc::c_void,
}

#[repr(C)]
struct DkCdReadToc {
    format: u8,
    format_as_time: u8,
    reserved0: [u8; 5],
    address: u8,
    reserved1: [u8; 6],
    buffer_length: u16,
    buffer: *mut libc::c_void,
}

pub struct MacDrive {
    file: File,
    info: DriveInfo,
}

/// The value of `"key" = "value"` (or `"key"="value"` inside a dictionary)
/// in a stretch of ioreg output.
fn prop(text: &str, key: &str) -> Option<String> {
    let at = text.find(&format!("\"{key}\""))?;
    let rest = text[at + key.len() + 2..].trim_start().strip_prefix('=')?.trim_start().strip_prefix('"')?;
    Some(rest[..rest.find('"')?].to_string())
}

/// Each optical drive is a subtree of the registry: the drive's own node
/// names it, and when a disc is in, a media node below carries the BSD name.
fn parse_ioreg(out: &str) -> Vec<DriveInfo> {
    let mut drives = Vec::new();
    // `ioreg -r` separates the subtrees it roots with blank lines.
    for tree in out.split("\n\n").filter(|t| t.contains("+-o ")) {
        let media = tree.find("IOCDMedia").map(|at| &tree[at..]);
        let bsd = media.and_then(|m| prop(m, "BSD Name"));
        drives.push(DriveInfo {
            id: bsd.as_ref().map(|b| format!("/dev/r{b}")).unwrap_or_default(),
            vendor: prop(tree, "Vendor Name").unwrap_or_default().trim().to_string(),
            model: prop(tree, "Product Name").unwrap_or_default().trim().to_string(),
            disc: bsd.is_some(),
        });
    }
    drives
}

pub fn list() -> Vec<DriveInfo> {
    let out = Command::new("/usr/sbin/ioreg").args(["-r", "-c", "IOCDBlockStorageDevice", "-l", "-w", "0"]).output();
    out.map(|o| parse_ioreg(&String::from_utf8_lossy(&o.stdout))).unwrap_or_default()
}

pub fn open(id: &str) -> io::Result<Box<dyn Drive>> {
    if id.is_empty() {
        return Err(io::Error::new(io::ErrorKind::NotFound, "no disc in the drive"));
    }
    let file = File::open(id)?;
    let info = list().into_iter().find(|d| d.id == id).unwrap_or(DriveInfo {
        id: id.to_string(),
        vendor: String::new(),
        model: String::new(),
        disc: true,
    });
    Ok(Box::new(MacDrive { file, info }))
}

impl Drive for MacDrive {
    fn info(&self) -> DriveInfo {
        self.info.clone()
    }

    fn toc(&mut self) -> io::Result<Toc> {
        let mut buf = [0u8; 804];
        let mut req = DkCdReadToc {
            format: 0,
            format_as_time: 0,
            reserved0: [0; 5],
            address: 0,
            reserved1: [0; 6],
            buffer_length: buf.len() as u16,
            buffer: buf.as_mut_ptr().cast(),
        };
        if unsafe { libc::ioctl(self.file.as_raw_fd(), DKIOCCDREADTOC, &mut req) } < 0 {
            return Err(io::Error::last_os_error());
        }
        Toc::parse(&buf[..(req.buffer_length as usize).min(buf.len())])
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "the disc's table of contents could not be read"))
    }

    fn read(&mut self, lba: i32, count: usize, buf: &mut [u8]) -> io::Result<()> {
        if lba < 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "before the start of the disc"));
        }
        let want = count * SECTOR_BYTES;
        let mut req = DkCdRead {
            offset: lba as u64 * SECTOR_BYTES as u64,
            sector_area: AREA_USER,
            sector_type: TYPE_CDDA,
            reserved: [0; 10],
            buffer_length: want as u32,
            buffer: buf.as_mut_ptr().cast(),
        };
        if unsafe { libc::ioctl(self.file.as_raw_fd(), DKIOCCDREAD, &mut req) } < 0 {
            return Err(io::Error::last_os_error());
        }
        if req.buffer_length as usize != want {
            return Err(io::Error::new(io::ErrorKind::UnexpectedEof, "the drive returned less than was asked for"));
        }
        Ok(())
    }

    fn eject(&mut self) -> io::Result<()> {
        let disk = self.info.id.replace("/dev/r", "/dev/");
        let out = Command::new("/usr/sbin/diskutil").args(["eject", &disk]).output()?;
        if out.status.success() {
            Ok(())
        } else {
            Err(io::Error::other(String::from_utf8_lossy(&out.stderr).trim().to_string()))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn layout_matches_the_headers() {
        assert_eq!(std::mem::size_of::<DkCdRead>(), 32);
        assert_eq!(std::mem::size_of::<DkCdReadToc>(), 24);
    }

    #[test]
    fn reads_the_registry() {
        let out = r#"+-o IODVDServices  <class IODVDServices, id 0x100000a1, registered, matched, active, busy 0 (5 ms), retain 6>
  | {
  |   "Device Characteristics" = {"Product Name"="DVD-RW  GX50N   ","Vendor Name"="HL-DT-ST","Product Revision Level"="RP09"}
  | }
  | 
  +-o IODVDBlockStorageDriver  <class IODVDBlockStorageDriver, id 0x100000a2>
    +-o HL-DT-ST DVD-RW GX50N Media  <class IOCDMedia, id 0x100000b0, registered>
        {
          "Content" = "CD_partition_scheme"
          "BSD Name" = "disk4"
        }

+-o IOBDServices  <class IOBDServices, id 0x100000c1>
    {
      "Device Characteristics" = {"Vendor Name"="PIONEER ","Product Name"="BD-RW   BDR-XD07"}
    }
"#;
        let d = parse_ioreg(out);
        assert_eq!(d.len(), 2);
        assert_eq!(
            (d[0].id.as_str(), d[0].vendor.as_str(), d[0].model.as_str(), d[0].disc),
            ("/dev/rdisk4", "HL-DT-ST", "DVD-RW  GX50N", true)
        );
        assert_eq!((d[1].id.as_str(), d[1].model.as_str(), d[1].disc), ("", "BD-RW   BDR-XD07", false));
    }
}
