//! Audio CD extraction for the Polycarbonate app.
//!
//! The disc is read in the machine the app runs on, checked (against
//! AccurateRip where the disc is known there, otherwise by reading it twice),
//! and written out as tagged FLAC files for the app to upload.
//!
//! - [`drive`]: finding drives, reading the table of contents and raw audio
//!   sectors (Windows, macOS, Linux, plus a file-backed drive for tests).
//! - [`ar`]: AccurateRip disc ids, checksums, database lookups, drive offsets.
//! - [`rip`]: the extraction itself, with progress and live read speed.
//! - [`flac`]: FLAC encoding and Vorbis comments.

pub mod ar;
pub mod drive;
pub mod flac;
pub mod rip;

use serde::Serialize;

/// Bytes in one sector of CD audio (588 stereo 16-bit samples).
pub const SECTOR_BYTES: usize = 2352;
/// Stereo samples in one sector.
pub const SECTOR_SAMPLES: usize = 588;
/// Sectors a drive delivers per second at 1x.
pub const SECTORS_PER_SECOND: f64 = 75.0;
/// Sectors between the end of the audio session and a following data
/// session's first track (lead-out, lead-in and pregap).
const SESSION_GAP: i32 = 11400;

#[derive(Clone, Debug, Serialize)]
pub struct TocTrack {
    pub n: u8,
    /// First sector, counted from the start of the programme area (track 1
    /// of an ordinary disc starts at 0).
    pub lba: i32,
    pub sectors: i32,
    pub audio: bool,
}

#[derive(Clone, Debug, Serialize)]
pub struct Toc {
    pub tracks: Vec<TocTrack>,
    /// First sector of the lead-out.
    pub leadout: i32,
}

impl Toc {
    /// Builds a TOC from (track number, is audio, first sector) rows and the
    /// lead-out position.
    pub fn new(rows: &[(u8, bool, i32)], leadout: i32) -> Toc {
        let mut tracks = Vec::with_capacity(rows.len());
        for (i, &(n, audio, lba)) in rows.iter().enumerate() {
            let mut end = rows.get(i + 1).map_or(leadout, |r| r.2);
            // The last audio track before a data session stops where its own
            // session does, not where the data track starts.
            if audio && rows.get(i + 1).is_some_and(|r| !r.1) {
                end -= SESSION_GAP;
            }
            tracks.push(TocTrack { n, lba, sectors: (end - lba).max(0), audio });
        }
        Toc { tracks, leadout }
    }

    /// Parses the answer to a SCSI READ TOC (format 0, LBA addressing); the
    /// Windows and macOS calls return the same layout.
    pub fn parse(resp: &[u8]) -> Option<Toc> {
        if resp.len() < 4 {
            return None;
        }
        let len = (u16::from_be_bytes([resp[0], resp[1]]) as usize + 2).min(resp.len());
        let mut rows = Vec::new();
        let mut leadout = None;
        let mut p = 4;
        while p + 8 <= len {
            let (ctrl, n) = (resp[p + 1] & 0x0f, resp[p + 2]);
            let lba = i32::from_be_bytes([resp[p + 4], resp[p + 5], resp[p + 6], resp[p + 7]]);
            if n == 0xAA {
                leadout = Some(lba);
            } else if (1..=99).contains(&n) {
                rows.push((n, ctrl & 0x04 == 0, lba));
            }
            p += 8;
        }
        let leadout = leadout?;
        if rows.is_empty() {
            return None;
        }
        Some(Toc::new(&rows, leadout))
    }

    pub fn audio_tracks(&self) -> impl Iterator<Item = &TocTrack> {
        self.tracks.iter().filter(|t| t.audio)
    }

    pub fn track(&self, n: u8) -> Option<&TocTrack> {
        self.tracks.iter().find(|t| t.n == n)
    }

    /// One past the last sector of audio on the disc.
    pub fn audio_end(&self) -> i32 {
        self.audio_tracks().map(|t| t.lba + t.sectors).max().unwrap_or(0)
    }

    /// The string a MusicBrainz TOC lookup takes: first track, last track,
    /// lead-out, then each track's start (all with the 150-sector pregap).
    pub fn mb_toc(&self) -> String {
        let audio: Vec<&TocTrack> = self.audio_tracks().collect();
        let (Some(first), Some(last)) = (audio.first(), audio.last()) else { return String::new() };
        let mut parts = vec![first.n.to_string(), last.n.to_string(), (last.lba + last.sectors + 150).to_string()];
        parts.extend(audio.iter().map(|t| (t.lba + 150).to_string()));
        parts.join(" ")
    }

    /// The FreeDB disc id (every track counts, data ones included).
    pub fn freedb_id(&self) -> u32 {
        let digits = |mut v: i32| {
            let mut s = 0;
            while v > 0 {
                s += v % 10;
                v /= 10;
            }
            s
        };
        let Some(first) = self.tracks.first() else { return 0 };
        let sum: i32 = self.tracks.iter().map(|t| digits((t.lba + 150) / 75)).sum();
        let total = (self.leadout + 150) / 75 - (first.lba + 150) / 75;
        ((sum % 255) as u32) << 24 | (total as u32) << 8 | self.tracks.len() as u32
    }
}
