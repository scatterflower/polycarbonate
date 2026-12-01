//! A disc image standing in for a drive, so the extraction can be tested
//! without one: `<file>` is the disc's audio from sector 0 as raw 16-bit
//! stereo, `<file>.toc` one line of track start sectors followed by the
//! lead-out. Faults can be dialled in through the environment:
//!
//! - `CDRIP_IMAGE_OFFSET=n`: the drive reads n samples early (so the right
//!   read-offset correction is +n).
//! - `CDRIP_IMAGE_FLAKY=lba[,lba...]`: these sectors come back damaged the
//!   first `CDRIP_IMAGE_FLAKY_READS` times (default 2) they are read.
//! - `CDRIP_IMAGE_SPEED=x`: reads are paced at x times real time.

use std::collections::HashMap;
use std::fs::File;
use std::io::{self, Read, Seek, SeekFrom};
use std::time::{Duration, Instant};

use super::{Drive, DriveInfo};
use crate::{Toc, SECTORS_PER_SECOND, SECTOR_BYTES};

pub struct Image {
    path: String,
    file: File,
    len: u64,
    toc: Toc,
    offset: i64,
    flaky: HashMap<i32, u32>,
    speed: f64,
    clock: Option<(Instant, f64)>,
}

impl Image {
    pub fn open(path: &str) -> io::Result<Image> {
        let file = File::open(path)?;
        let len = file.metadata()?.len();
        let bad = |m: &str| io::Error::new(io::ErrorKind::InvalidData, m.to_string());
        let text = std::fs::read_to_string(format!("{path}.toc"))?;
        let nums: Vec<i32> = text.split_whitespace().map(|v| v.parse().map_err(|_| bad("bad .toc"))).collect::<Result<_, _>>()?;
        if nums.len() < 2 {
            return Err(bad("bad .toc"));
        }
        let rows: Vec<(u8, bool, i32)> = nums[..nums.len() - 1].iter().enumerate().map(|(i, &l)| (i as u8 + 1, true, l)).collect();
        let env = |k: &str| std::env::var(k).ok();
        let reads = env("CDRIP_IMAGE_FLAKY_READS").and_then(|v| v.parse().ok()).unwrap_or(2);
        Ok(Image {
            path: path.to_string(),
            file,
            len,
            toc: Toc::new(&rows, nums[nums.len() - 1]),
            offset: env("CDRIP_IMAGE_OFFSET").and_then(|v| v.parse().ok()).unwrap_or(0),
            flaky: env("CDRIP_IMAGE_FLAKY")
                .map(|v| v.split(',').filter_map(|s| s.trim().parse().ok()).map(|l| (l, reads)).collect())
                .unwrap_or_default(),
            speed: env("CDRIP_IMAGE_SPEED").and_then(|v| v.parse().ok()).unwrap_or(0.0),
            clock: None,
        })
    }
}

impl Drive for Image {
    fn info(&self) -> DriveInfo {
        DriveInfo { id: format!("image:{}", self.path), vendor: "POLYCARB".into(), model: "DISC IMAGE".into(), disc: true }
    }

    fn toc(&mut self) -> io::Result<Toc> {
        Ok(self.toc.clone())
    }

    fn read(&mut self, lba: i32, count: usize, buf: &mut [u8]) -> io::Result<()> {
        if lba < 0 || lba + count as i32 > self.toc.leadout {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "outside the disc"));
        }
        if self.speed > 0.0 {
            self.clock = Some((Instant::now(), 0.0));
        }
        let buf = &mut buf[..count * SECTOR_BYTES];
        buf.fill(0);
        // Reading early: what comes back for a position is the audio from
        // `offset` samples before it.
        let start = lba as i64 * SECTOR_BYTES as i64 - self.offset * 4;
        let (from, skip) = if start < 0 { (0, (-start) as usize) } else { (start as u64, 0) };
        if from < self.len && skip < buf.len() {
            self.file.seek(SeekFrom::Start(from))?;
            let want = (buf.len() - skip).min((self.len - from) as usize);
            self.file.read_exact(&mut buf[skip..skip + want])?;
        }
        for i in 0..count {
            if let Some(left) = self.flaky.get_mut(&(lba + i as i32)) {
                if *left > 0 {
                    *left -= 1;
                    let at = i * SECTOR_BYTES + 100 + (*left as usize % 7) * 4;
                    buf[at] ^= 0x5a;
                    buf[at + 900] = buf[at + 900].wrapping_add(1 + *left as u8);
                }
            }
        }
        if self.speed > 0.0 {
            // Each read takes as long as a drive at this speed would take over it.
            let started = self.clock.take().map_or_else(Instant::now, |c| c.0);
            let due = Duration::from_secs_f64(count as f64 / (SECTORS_PER_SECOND * self.speed));
            if let Some(wait) = due.checked_sub(started.elapsed().min(due)) {
                std::thread::sleep(wait);
            }
        }
        Ok(())
    }
}
