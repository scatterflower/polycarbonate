//! Linux: SCSI commands through the block device (SG_IO).

use std::fs::{File, OpenOptions};
use std::io;
use std::os::unix::fs::OpenOptionsExt;
use std::os::unix::io::AsRawFd;

use super::{Drive, DriveInfo};
use crate::{Toc, SECTOR_BYTES};

const SG_IO: libc::c_ulong = 0x2285;
const SG_DXFER_FROM_DEV: libc::c_int = -3;
const CDROM_DRIVE_STATUS: libc::c_ulong = 0x5326;
const CDS_DISC_OK: libc::c_int = 4;

#[repr(C)]
struct SgIoHdr {
    interface_id: libc::c_int,
    dxfer_direction: libc::c_int,
    cmd_len: u8,
    mx_sb_len: u8,
    iovec_count: u16,
    dxfer_len: u32,
    dxferp: *mut libc::c_void,
    cmdp: *const u8,
    sbp: *mut u8,
    timeout: u32,
    flags: u32,
    pack_id: libc::c_int,
    usr_ptr: *mut libc::c_void,
    status: u8,
    masked_status: u8,
    msg_status: u8,
    sb_len_wr: u8,
    host_status: u16,
    driver_status: u16,
    resid: libc::c_int,
    duration: u32,
    info: u32,
}

pub struct LinuxDrive {
    file: File,
    info: DriveInfo,
}

fn open_dev(path: &str) -> io::Result<File> {
    OpenOptions::new().read(true).custom_flags(libc::O_NONBLOCK).open(path)
}

fn sysfs(dev: &str, what: &str) -> String {
    std::fs::read_to_string(format!("/sys/block/{dev}/device/{what}")).unwrap_or_default().trim().to_string()
}

pub fn list() -> Vec<DriveInfo> {
    let mut out = Vec::new();
    let Ok(dir) = std::fs::read_dir("/sys/block") else { return out };
    let mut names: Vec<String> = dir.flatten().filter_map(|e| e.file_name().into_string().ok()).filter(|n| n.starts_with("sr")).collect();
    names.sort();
    for n in names {
        let id = format!("/dev/{n}");
        let disc = open_dev(&id)
            .map(|f| unsafe { libc::ioctl(f.as_raw_fd(), CDROM_DRIVE_STATUS as _, libc::c_int::MAX) } == CDS_DISC_OK)
            .unwrap_or(false);
        out.push(DriveInfo { id, vendor: sysfs(&n, "vendor"), model: sysfs(&n, "model"), disc });
    }
    out
}

pub fn open(id: &str) -> io::Result<Box<dyn Drive>> {
    let file = open_dev(id)?;
    let dev = id.rsplit('/').next().unwrap_or("");
    let info = DriveInfo { id: id.to_string(), vendor: sysfs(dev, "vendor"), model: sysfs(dev, "model"), disc: true };
    Ok(Box::new(LinuxDrive { file, info }))
}

const SG_DXFER_NONE: libc::c_int = -1;

impl LinuxDrive {
    fn command(&self, cdb: &[u8], buf: &mut [u8], timeout_ms: u32) -> io::Result<()> {
        let mut sense = [0u8; 32];
        let mut hdr: SgIoHdr = unsafe { std::mem::zeroed() };
        hdr.interface_id = 'S' as libc::c_int;
        hdr.dxfer_direction = if buf.is_empty() { SG_DXFER_NONE } else { SG_DXFER_FROM_DEV };
        hdr.cmd_len = cdb.len() as u8;
        hdr.mx_sb_len = sense.len() as u8;
        hdr.dxfer_len = buf.len() as u32;
        hdr.dxferp = buf.as_mut_ptr().cast();
        hdr.cmdp = cdb.as_ptr();
        hdr.sbp = sense.as_mut_ptr();
        hdr.timeout = timeout_ms;
        if unsafe { libc::ioctl(self.file.as_raw_fd(), SG_IO as _, &mut hdr) } < 0 {
            return Err(io::Error::last_os_error());
        }
        if hdr.status != 0 || hdr.host_status != 0 || (hdr.driver_status & 0x0f) != 0 {
            let (key, asc, ascq) = (sense[2] & 0x0f, sense[12], sense[13]);
            return Err(io::Error::other(format!("the drive reported an error (sense {key:x}/{asc:02x}/{ascq:02x})")));
        }
        if hdr.resid != 0 {
            return Err(io::Error::new(io::ErrorKind::UnexpectedEof, "the drive returned less than was asked for"));
        }
        Ok(())
    }
}

impl Drive for LinuxDrive {
    fn info(&self) -> DriveInfo {
        self.info.clone()
    }

    fn toc(&mut self) -> io::Result<Toc> {
        // READ TOC, format 0, LBA addressing. The header says how long the
        // whole answer is; ask for exactly that.
        let mut head = [0u8; 4];
        self.command(&[0x43, 0, 0, 0, 0, 0, 0, 0, 4, 0], &mut head, 30_000)?;
        let len = (u16::from_be_bytes([head[0], head[1]]) as usize + 2).clamp(4, 804);
        let mut buf = vec![0u8; len];
        self.command(&[0x43, 0, 0, 0, 0, 0, 0, (len >> 8) as u8, len as u8, 0], &mut buf, 30_000)?;
        Toc::parse(&buf).ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "the disc's table of contents could not be read"))
    }

    fn read(&mut self, lba: i32, count: usize, buf: &mut [u8]) -> io::Result<()> {
        // READ CD: CD-DA sectors, user data only.
        let l = (lba as u32).to_be_bytes();
        let cdb = [0xBE, 0x04, l[0], l[1], l[2], l[3], (count >> 16) as u8, (count >> 8) as u8, count as u8, 0x10, 0, 0];
        self.command(&cdb, &mut buf[..count * SECTOR_BYTES], 60_000)
    }

    fn eject(&mut self) -> io::Result<()> {
        // These two are not read commands, so the device is opened for writing.
        let rw = LinuxDrive {
            file: OpenOptions::new().read(true).write(true).custom_flags(libc::O_NONBLOCK).open(&self.info.id)?,
            info: self.info.clone(),
        };
        let _ = rw.command(&[0x1E, 0, 0, 0, 0, 0], &mut [], 10_000); // allow medium removal
        rw.command(&[0x1B, 0, 0, 0, 0x02, 0], &mut [], 30_000) // start/stop unit: eject
    }
}
