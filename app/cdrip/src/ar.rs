//! AccurateRip: a public database of checksums of other people's rips of the
//! same disc. A track whose checksum is in it was read without error.

use std::io::Read;
use std::time::Duration;

use crate::{Toc, SECTOR_SAMPLES};

/// The first and last five sectors of a disc are left out of its checksums
/// (drives can't all read them), and a pressing may sit this many samples
/// either way from another.
pub const EDGE: usize = 5 * SECTOR_SAMPLES;
/// How far either side of the expected position a matching pressing is looked for.
pub const SEARCH: i32 = EDGE as i32 - 1;

const HOST: &str = "http://www.accuraterip.com";
const AGENT: &str = concat!("Polycarbonate/", env!("CARGO_PKG_VERSION"));

/// (id1, id2): the two disc ids AccurateRip files a disc under. Only audio
/// tracks count, but the end of the disc is the real lead-out.
pub fn disc_ids(toc: &Toc) -> (u32, u32) {
    let (mut id1, mut id2, mut n) = (0u32, 0u32, 0u32);
    for t in toc.audio_tracks() {
        id1 = id1.wrapping_add(t.lba as u32);
        id2 = id2.wrapping_add((t.lba.max(1) as u32).wrapping_mul(t.n as u32));
        n += 1;
    }
    id1 = id1.wrapping_add(toc.leadout as u32);
    id2 = id2.wrapping_add((toc.leadout as u32).wrapping_mul(n + 1));
    (id1, id2)
}

/// `NNN-id1-id2-freedb`, the form the ids are written in tags and file names.
pub fn disc_id_string(toc: &Toc) -> String {
    let (id1, id2) = disc_ids(toc);
    format!("{:03}-{:08x}-{:08x}-{:08x}", toc.audio_tracks().count(), id1, id2, toc.freedb_id())
}

pub fn url(toc: &Toc) -> String {
    let (id1, _) = disc_ids(toc);
    format!("{HOST}/accuraterip/{:x}/{:x}/{:x}/dBAR-{}.bin", id1 & 15, (id1 >> 4) & 15, (id1 >> 8) & 15, disc_id_string(toc))
}

#[derive(Clone, Copy, Debug)]
pub struct Entry {
    /// How many people's rips produced this checksum.
    pub confidence: u8,
    pub crc: u32,
    /// The checksum of one sector part-way into the track, for finding where
    /// a pressing sits.
    pub locator: u32,
}

/// What the database holds for one disc: for each audio track (in order), the
/// checksums of every pressing that has been submitted.
#[derive(Clone, Debug, Default)]
pub struct Disc {
    pub tracks: Vec<Vec<Entry>>,
}

impl Disc {
    /// Reads a dBAR file: a run of blocks, each a 13-byte header (track
    /// count and the three disc ids) and 9 bytes per track.
    pub fn parse(data: &[u8], tracks: usize) -> Disc {
        let mut disc = Disc { tracks: vec![Vec::new(); tracks] };
        let mut p = 0;
        while p + 13 <= data.len() {
            let n = data[p] as usize;
            p += 13;
            if p + 9 * n > data.len() {
                break;
            }
            for i in 0..n {
                let e = &data[p + 9 * i..p + 9 * i + 9];
                let crc = u32::from_le_bytes([e[1], e[2], e[3], e[4]]);
                if i < tracks && e[0] > 0 && crc != 0 {
                    disc.tracks[i].push(Entry { confidence: e[0], crc, locator: u32::from_le_bytes([e[5], e[6], e[7], e[8]]) });
                }
            }
            p += 9 * n;
        }
        disc
    }

    pub fn pressings(&self) -> usize {
        self.tracks.iter().map(Vec::len).max().unwrap_or(0)
    }

    /// The confidence a checksum has for a track (by its place among the
    /// audio tracks, from 0), or 0 when nobody has submitted it.
    pub fn confidence(&self, index: usize, crc: u32) -> u8 {
        self.tracks.get(index).map_or(0, |es| es.iter().filter(|e| e.crc == crc).map(|e| e.confidence).max().unwrap_or(0))
    }

    /// The most-submitted checksum's confidence for a track.
    pub fn best(&self, index: usize) -> u8 {
        self.tracks.get(index).map_or(0, |es| es.iter().map(|e| e.confidence).max().unwrap_or(0))
    }
}

fn agent() -> ureq::Agent {
    ureq::AgentBuilder::new().timeout_connect(Duration::from_secs(10)).timeout(Duration::from_secs(40)).user_agent(AGENT).build()
}

/// Looks the disc up. `Ok(None)` means the database doesn't know it.
pub fn fetch(toc: &Toc) -> Result<Option<Disc>, String> {
    match agent().get(&url(toc)).call() {
        Ok(resp) => {
            let mut data = Vec::new();
            resp.into_reader().take(4 << 20).read_to_end(&mut data).map_err(|e| format!("AccurateRip: {e}"))?;
            let disc = Disc::parse(&data, toc.audio_tracks().count());
            Ok((disc.pressings() > 0).then_some(disc))
        }
        Err(ureq::Error::Status(404, _)) => Ok(None),
        Err(ureq::Error::Status(code, _)) => Err(format!("AccurateRip answered {code}")),
        Err(e) => Err(format!("AccurateRip could not be reached ({e})")),
    }
}

/// Stereo 16-bit little-endian bytes as the 32-bit words the checksum sums.
pub fn words(pcm: &[u8]) -> Vec<u32> {
    pcm.chunks_exact(4).map(|b| u32::from_le_bytes([b[0], b[1], b[2], b[3]])).collect()
}

/// The multipliers (1-based sample positions) a track's checksum covers.
fn span(len: usize, first: bool, last: bool) -> (usize, usize) {
    let lo = if first { EDGE } else { 1 };
    let hi = if last { len.saturating_sub(EDGE) } else { len };
    (lo, hi)
}

/// Both versions of the checksum of one track. Each sample is multiplied by
/// its position; v1 keeps the low half of every product, v2 adds the high
/// half in as well.
pub fn checksums(track: &[u32], first: bool, last: bool) -> (u32, u32) {
    let (lo, hi) = span(track.len(), first, last);
    let (mut low, mut high) = (0u32, 0u32);
    for m in lo..=hi {
        let p = track[m - 1] as u64 * m as u64;
        low = low.wrapping_add(p as u32);
        high = high.wrapping_add((p >> 32) as u32);
    }
    (low, low.wrapping_add(high))
}

/// A position-weighted sum over a window of `buf`, at every shift from
/// `-SEARCH` to `+SEARCH` samples, each one worked out from the last.
/// `origin` is where the sample with multiplier 1 sits at shift 0; the window
/// covers multipliers `lo..=hi`. Calls `hit(shift, sum)` for every shift.
fn slide(buf: &[u32], origin: usize, lo: usize, hi: usize, mut hit: impl FnMut(i32, u32)) {
    if hi < lo || origin < SEARCH as usize || buf.len() < origin + hi + SEARCH as usize {
        return;
    }
    // x(o, m): the sample multiplied by m when the window is taken o samples late.
    let at = |o: i32, m: usize| buf[(origin as i64 + o as i64 + m as i64 - 1) as usize];
    let mut o = -SEARCH;
    let (mut crc, mut sum) = (0u32, 0u32);
    for m in lo..=hi {
        let x = at(o, m);
        crc = crc.wrapping_add(x.wrapping_mul(m as u32));
        sum = sum.wrapping_add(x);
    }
    loop {
        hit(o, crc);
        if o == SEARCH {
            break;
        }
        // Moving one sample later: every sample's multiplier drops by one,
        // the first leaves and a new one arrives at the top.
        let (gone, new) = (at(o, lo), at(o, hi + 1));
        sum = sum.wrapping_sub(gone).wrapping_add(new);
        crc = crc.wrapping_sub(gone.wrapping_mul(lo as u32)).wrapping_add(new.wrapping_mul(hi as u32 + 1)).wrapping_sub(sum);
        o += 1;
    }
}

/// The v1 checksum of a track at every shift. `buf` holds the track with
/// `margin` extra samples on both sides (`margin` must be at least `SEARCH`).
pub fn scan(buf: &[u32], margin: usize, len: usize, first: bool, last: bool, hit: impl FnMut(i32, u32)) {
    let (lo, hi) = span(len, first, last);
    if buf.len() >= len + 2 * margin {
        slide(buf, margin, lo, hi, hit);
    }
}

/// The sector of a track the database keeps a separate small checksum of, so
/// that a pressing can be located without summing the whole track at every shift.
const LOCATOR_SECTOR: usize = 450;

/// Looks for the track among the database's pressings at shifts other than 0.
/// Returns the shift and confidence of the best-attested match. `buf` is the
/// track with `margin` samples either side.
pub fn locate(db: &Disc, index: usize, buf: &[u32], margin: usize, len: usize, first: bool, last: bool) -> Option<(i32, u8)> {
    let entries = db.tracks.get(index)?;
    if buf.len() < len + 2 * margin || margin < SEARCH as usize {
        return None;
    }
    let mut best: Option<(i32, u8)> = None;
    let mut offer = |shift: i32, conf: u8| {
        if conf > 0 && best.is_none_or(|(s, c)| conf > c || (conf == c && shift.abs() < s.abs())) {
            best = Some((shift, conf));
        }
    };
    // Old-style (v1) checksums can be followed along directly.
    scan(buf, margin, len, first, last, |shift, crc| offer(shift, db.confidence(index, crc)));
    // The newer (v2) ones can't, so find where the locator sector matches and
    // check the whole track there.
    if len >= (LOCATOR_SECTOR + 1) * SECTOR_SAMPLES {
        let mut shifts = Vec::new();
        slide(buf, margin + LOCATOR_SECTOR * SECTOR_SAMPLES, 1, SECTOR_SAMPLES, |shift, crc| {
            if crc != 0 && entries.iter().any(|e| e.locator == crc) && !shifts.contains(&shift) {
                shifts.push(shift);
            }
        });
        for shift in shifts.into_iter().take(16) {
            let start = (margin as i64 + shift as i64) as usize;
            let (v1, v2) = checksums(&buf[start..start + len], first, last);
            offer(shift, db.confidence(index, v1).max(db.confidence(index, v2)));
        }
    }
    best
}

/// Finds a drive's read offset in AccurateRip's published list (the page of
/// `vendor - model` rows that EAC and dBpoweramp use).
pub fn offset_in_list(html: &str, vendor: &str, model: &str) -> Option<i32> {
    let norm = |s: &str| s.split_whitespace().collect::<Vec<_>>().join(" ").to_ascii_uppercase();
    // The list files some makers under their trade names.
    let vendor = match norm(vendor).as_str() {
        "HL-DT-ST" => "LG ELECTRONICS".to_string(),
        "JLMS" => "LITE-ON".to_string(),
        "MATSHITA" => "PANASONIC".to_string(),
        v => v.to_string(),
    };
    let want = norm(&format!("{vendor} - {model}"));
    let cells: Vec<String> = html
        .split("<td")
        .skip(1)
        .map(|c| {
            let c = c.split("</td").next().unwrap_or("");
            let mut out = String::new();
            let mut in_tag = true; // the rest of the <td ...> tag comes first
            for ch in c.chars() {
                match ch {
                    '<' => in_tag = true,
                    '>' => in_tag = false,
                    _ if !in_tag => out.push(ch),
                    _ => {}
                }
            }
            out.replace("&nbsp;", " ").replace("&amp;", "&").trim().to_string()
        })
        .collect();
    for w in cells.windows(2) {
        if norm(&w[0]) == want {
            return w[1].trim_start_matches('+').parse::<i32>().ok(); // "[Purged]" has no stable offset
        }
    }
    None
}

/// Drives AccurateRip's list doesn't carry, with offsets confirmed here.
const KNOWN_DRIVES: &[(&str, &str, i32)] = &[
    ("SONY", "PS-SYSTEM 302R", 216), // the PlayStation 3's drive
];

/// A drive's read offset: from the few known here, else AccurateRip's list online.
pub fn fetch_drive_offset(vendor: &str, model: &str) -> Option<i32> {
    let tidy = |s: &str| s.split_whitespace().collect::<Vec<_>>().join(" ").to_ascii_uppercase();
    if let Some(k) = KNOWN_DRIVES.iter().find(|k| k.0 == tidy(vendor) && k.1 == tidy(model)) {
        return Some(k.2);
    }
    let resp = agent().get(&format!("{HOST}/driveoffsets.htm")).call().ok()?;
    let mut raw = Vec::new();
    resp.into_reader().take(16 << 20).read_to_end(&mut raw).ok()?;
    offset_in_list(&String::from_utf8_lossy(&raw), vendor, model)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn noise(n: usize) -> Vec<u32> {
        let mut s = 0x2545F491u32;
        (0..n)
            .map(|_| {
                s ^= s << 13;
                s ^= s >> 17;
                s ^= s << 5;
                s
            })
            .collect()
    }

    #[test]
    fn scan_agrees_with_direct_checksum() {
        let margin = EDGE;
        let len = 20 * SECTOR_SAMPLES;
        let buf = noise(len + 2 * margin);
        for (first, last) in [(false, false), (true, false), (false, true)] {
            let mut seen = 0;
            scan(&buf, margin, len, first, last, |o, crc| {
                if o % 977 == 0 || o == -SEARCH || o == SEARCH {
                    let start = (margin as i32 + o) as usize;
                    assert_eq!(crc, checksums(&buf[start..start + len], first, last).0, "shift {o}");
                    seen += 1;
                }
            });
            assert!(seen >= 7);
        }
    }

    #[test]
    fn finds_a_shifted_pressing_by_either_checksum() {
        let margin = EDGE;
        let len = 600 * SECTOR_SAMPLES;
        let buf = noise(len + 2 * margin);
        for (shift, use_v2) in [(216i32, true), (-1403, true), (30, false), (SEARCH, true)] {
            let start = (margin as i32 + shift) as usize;
            let (v1, v2) = checksums(&buf[start..start + len], false, false);
            let at = start + LOCATOR_SECTOR * SECTOR_SAMPLES;
            let locator =
                buf[at..at + SECTOR_SAMPLES].iter().enumerate().fold(0u32, |c, (i, &x)| c.wrapping_add(x.wrapping_mul(i as u32 + 1)));
            let db = Disc {
                tracks: vec![vec![Entry { confidence: 9, crc: if use_v2 { v2 } else { v1 }, locator: if use_v2 { locator } else { 1 } }]],
            };
            assert_eq!(locate(&db, 0, &buf, margin, len, false, false), Some((shift, 9)));
        }
        let none = Disc { tracks: vec![vec![Entry { confidence: 3, crc: 12345, locator: 54321 }]] };
        assert_eq!(locate(&none, 0, &buf, margin, len, false, false), None);
    }

    #[test]
    fn ids_of_a_known_disc() {
        let lbas = [0, 15045, 32270, 51493, 69105, 83973, 99005, 119780, 134145, 153090];
        let rows: Vec<(u8, bool, i32)> = lbas.iter().enumerate().map(|(i, &l)| (i as u8 + 1, true, l)).collect();
        let toc = Toc::new(&rows, 168513);
        assert_eq!(disc_id_string(&toc), "010-000e22d3-00714d4f-7208c60a");
        assert_eq!(toc.mb_toc(), "1 10 168663 150 15195 32420 51643 69255 84123 99155 119930 134295 153240");
    }

    #[test]
    fn drive_list_lookup() {
        let html = r##"<tr><td bgcolor="#F4F4F4"><font face="Arial" size="2">PIONEER - BD-RW   BDR-209D</font></td>
<td align="center"><font face="Arial" size="2">+667</font></td><td>9</td><td>100%</td></tr>
<tr><td><font>LG Electronics - DVDRAM GH24NSD1</font></td><td align="center"><font>+6</font></td></tr>
<tr><td><font>ACME - WOBBLY</font></td><td><font><i>[Purged]</i></font></td></tr>"##;
        assert_eq!(offset_in_list(html, "PIONEER ", "BD-RW   BDR-209D"), Some(667));
        assert_eq!(offset_in_list(html, "HL-DT-ST", "DVDRAM GH24NSD1 "), Some(6));
        assert_eq!(offset_in_list(html, "ACME", "WOBBLY"), None);
        assert_eq!(offset_in_list(html, "SONY", "PS-SYSTEM 302R"), None);
    }
}
