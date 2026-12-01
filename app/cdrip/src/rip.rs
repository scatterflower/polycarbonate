//! The extraction: read each track, make sure of it, encode it.
//!
//! A track is read once and its AccurateRip checksum compared with what
//! other people got from the same disc. A match settles it. Otherwise (the
//! disc isn't in the database, or the read doesn't match) the track is read
//! a second time and the two reads compared sector by sector; sectors that
//! differ are read again until one version has come back three times.
//!
//! Encoding happens on a thread of its own, so the drive goes straight on to
//! the next track while the last one is being compressed and written.
//!
//! Every track is read with five sectors to spare on both sides, which is
//! what lets a different pressing of the disc (the same audio a few samples
//! along) be recognised without reading anything again.

use std::collections::VecDeque;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use serde::Serialize;

use crate::drive::Drive;
use crate::{ar, flac, Toc, TocTrack, SECTORS_PER_SECOND, SECTOR_BYTES, SECTOR_SAMPLES};

/// Spare samples read on each side of a track.
const MARGIN: usize = ar::EDGE;
/// A damaged sector is settled when one version of it has been read this often.
const AGREE: u32 = 3;
/// How many more times a sector that won't settle is read.
const REREADS: u32 = 16;

pub struct TrackJob {
    pub n: u8,
    /// File name to write inside the output directory.
    pub file: String,
    pub tags: Vec<(String, String)>,
}

pub struct Options {
    pub out_dir: PathBuf,
    /// The drive's read offset correction in samples, when it is known.
    pub offset: Option<i32>,
    pub tracks: Vec<TrackJob>,
    pub compression: flac::Compression,
}

#[derive(Clone, Debug, Serialize)]
#[serde(tag = "type", rename_all = "lowercase")]
pub enum Event {
    /// The read offset in use and where it came from: `set`, `list`
    /// (AccurateRip's drive list), `detected` (worked out from this disc) or
    /// `unknown`.
    Offset { offset: i32, source: &'static str },
    /// Whether AccurateRip knows the disc.
    Database { found: bool, pressings: usize, error: Option<String> },
    /// What the drive is doing. `phase`: `offset`, `read`, `verify` or `reread`. `done` is
    /// how far through the phase (0 to 1), `disc` how far through the whole
    /// job, `speed` the read speed as a multiple of real time.
    Progress { track: u8, phase: &'static str, done: f64, disc: f64, speed: f64 },
    /// A track has been read and is being encoded (while the drive reads on).
    Encoding { track: u8 },
    /// A track is finished: checked, encoded and written.
    Track(TrackResult),
}

#[derive(Clone, Debug, Default, Serialize)]
pub struct TrackResult {
    pub n: u8,
    pub file: String,
    pub bytes: u64,
    /// `accurate` (matches AccurateRip), `verified` (two reads agree, disc
    /// not in AccurateRip), `differs` (reads agree with each other but not
    /// with AccurateRip) or `damaged` (some sectors never read the same twice).
    pub status: &'static str,
    /// How many submitted rips this one matches.
    pub confidence: u8,
    /// The best-attested checksum's count, for "N of M".
    pub of: u8,
    /// Set when the match is with another pressing, this many samples along.
    pub pressing: Option<i32>,
    pub crc32: String,
    pub ar1: String,
    pub ar2: String,
    /// Sectors that had to be read again, and those that never settled.
    pub reread: u32,
    pub unsure: u32,
    /// Average read speed over the first pass.
    pub speed: f64,
}

/// What the encoder thread reports back.
enum Encoded {
    Started(u8),
    Finished(Result<TrackResult, String>),
}

/// A track handed to the encoder thread.
struct ToEncode {
    res: TrackResult,
    pcm: Vec<u8>,
    tags: Vec<(String, String)>,
    path: PathBuf,
}

struct Meter<'a> {
    on: &'a mut dyn FnMut(Event),
    /// Finished tracks, as the encoder reports them.
    encoded: Option<std::sync::mpsc::Receiver<Encoded>>,
    results: Vec<TrackResult>,
    failed: Option<String>,
    cancel: &'a AtomicBool,
    window: VecDeque<(Instant, usize)>,
    last: Instant,
    // where the phase in progress sits within the whole job
    track: u8,
    phase: &'static str,
    disc_from: f64,
    disc_span: f64,
}

impl Meter<'_> {
    fn phase(&mut self, track: u8, phase: &'static str, disc_from: f64, disc_span: f64) {
        (self.track, self.phase, self.disc_from, self.disc_span) = (track, phase, disc_from, disc_span);
        self.window.clear();
        self.emit(0.0, true);
    }

    /// Sectors per second lately, as a multiple of real time.
    fn speed(&self) -> f64 {
        let (Some(first), Some(last)) = (self.window.front(), self.window.back()) else { return 0.0 };
        let dt = last.0.duration_since(first.0).as_secs_f64();
        if dt < 0.05 {
            return 0.0;
        }
        let sectors: usize = self.window.iter().skip(1).map(|w| w.1).sum();
        sectors as f64 / dt / SECTORS_PER_SECOND
    }

    /// Passes on what the encoder has finished since last asked. With `wait`,
    /// blocks until the encoder has nothing more to say (it has shut down).
    fn collect(&mut self, wait: bool) {
        loop {
            let Some(rx) = &self.encoded else { return };
            let msg = if wait { rx.recv().ok() } else { rx.try_recv().ok() };
            match msg {
                Some(Encoded::Started(track)) => (self.on)(Event::Encoding { track }),
                Some(Encoded::Finished(Ok(res))) => {
                    (self.on)(Event::Track(res.clone()));
                    self.results.push(res);
                }
                Some(Encoded::Finished(Err(e))) => {
                    self.failed.get_or_insert(e);
                }
                None => return,
            }
        }
    }

    fn read(&mut self, sectors: usize, done: f64) {
        self.collect(false);
        let now = Instant::now();
        if self.window.is_empty() {
            self.window.push_back((now, 0));
        } else {
            self.window.push_back((now, sectors));
        }
        while self.window.len() > 2 && now.duration_since(self.window[1].0) > Duration::from_millis(1500) {
            self.window.pop_front();
        }
        self.emit(done, false);
    }

    fn emit(&mut self, done: f64, force: bool) {
        if !force && self.last.elapsed() < Duration::from_millis(150) {
            return;
        }
        self.last = Instant::now();
        let speed = self.speed();
        (self.on)(Event::Progress {
            track: self.track,
            phase: self.phase,
            done,
            disc: (self.disc_from + self.disc_span * done).clamp(0.0, 1.0),
            speed,
        });
    }

    /// Stops the job if it was cancelled or the encoder has failed.
    fn cancelled(&self) -> Result<(), String> {
        if let Some(e) = &self.failed {
            return Err(e.clone());
        }
        if self.cancel.load(Ordering::Relaxed) {
            Err("cancelled".into())
        } else {
            Ok(())
        }
    }
}

/// One read of a stretch of the disc.
struct Pass {
    /// First sector held; `data` is whole sectors from there.
    first: i32,
    data: Vec<u8>,
    /// Sectors the drive refused to read (left as silence).
    failed: Vec<i32>,
}

impl Pass {
    fn sector(&self, lba: i32) -> &[u8] {
        let at = (lba - self.first) as usize * SECTOR_BYTES;
        &self.data[at..at + SECTOR_BYTES]
    }
    fn sector_mut(&mut self, lba: i32) -> &mut [u8] {
        let at = (lba - self.first) as usize * SECTOR_BYTES;
        &mut self.data[at..at + SECTOR_BYTES]
    }
}

/// Reads sectors `from..to`. Anything outside what the disc holds comes back
/// as silence (the lead-in and lead-out, which most drives won't read).
fn read_pass(drive: &mut dyn Drive, toc: &Toc, from: i32, to: i32, m: &mut Meter) -> Result<Pass, String> {
    let mut pass = Pass { first: from, data: vec![0u8; (to - from) as usize * SECTOR_BYTES], failed: Vec::new() };
    let (lo, hi) = (from.max(0), to.min(toc.audio_end()));
    let step = drive.max_sectors().max(1) as i32;
    let mut lba = lo;
    while lba < hi {
        m.cancelled()?;
        let n = step.min(hi - lba);
        let at = (lba - from) as usize * SECTOR_BYTES;
        let buf = &mut pass.data[at..at + n as usize * SECTOR_BYTES];
        if drive.read(lba, n as usize, buf).is_err() {
            // Find the sectors at fault one at a time.
            for s in lba..lba + n {
                let one = &mut pass.data[(s - from) as usize * SECTOR_BYTES..][..SECTOR_BYTES];
                if !(0..3).any(|_| drive.read(s, 1, one).is_ok()) {
                    one.fill(0);
                    pass.failed.push(s);
                }
            }
        }
        lba += n;
        m.read(n as usize, (lba - lo) as f64 / (hi - lo).max(1) as f64);
    }
    Ok(pass)
}

/// The sector range that covers samples `a..b` of the disc as the drive
/// delivers them (that is, with the read offset already added).
fn sectors_for(a: i64, b: i64) -> (i32, i32) {
    let s = SECTOR_SAMPLES as i64;
    (a.div_euclid(s) as i32, ((b + s - 1).div_euclid(s)) as i32)
}

/// A track with its margins, as samples, cut from a pass.
fn cut(pass: &Pass, a: i64, b: i64) -> &[u8] {
    let skip = (a - pass.first as i64 * SECTOR_SAMPLES as i64) as usize * 4;
    &pass.data[skip..skip + (b - a) as usize * 4]
}

struct Check {
    ar1: u32,
    ar2: u32,
    confidence: u8,
    pressing: Option<i32>,
}

/// Compares a track (with margins) against the database.
fn check(db: Option<&ar::Disc>, index: usize, with_margins: &[u8], first: bool, last: bool, search: bool) -> Check {
    let words = ar::words(with_margins);
    let len = words.len() - 2 * MARGIN;
    let (ar1, ar2) = ar::checksums(&words[MARGIN..MARGIN + len], first, last);
    let mut out = Check { ar1, ar2, confidence: 0, pressing: None };
    let Some(db) = db else { return out };
    out.confidence = db.confidence(index, ar1).max(db.confidence(index, ar2));
    if out.confidence == 0 && search {
        if let Some((shift, conf)) = ar::locate(db, index, &words, MARGIN, len, first, last) {
            out.confidence = conf;
            out.pressing = Some(shift);
        }
    }
    out
}

fn crc32(data: &[u8]) -> u32 {
    let mut table = [0u32; 256];
    for (i, t) in table.iter_mut().enumerate() {
        let mut c = i as u32;
        for _ in 0..8 {
            c = if c & 1 != 0 { 0xEDB8_8320 ^ (c >> 1) } else { c >> 1 };
        }
        *t = c;
    }
    !data.iter().fold(!0u32, |c, &b| table[((c ^ b as u32) & 0xff) as usize] ^ (c >> 8))
}

/// Works out the drive's read offset from the disc itself: reads a track with
/// no correction and finds the shift at which AccurateRip recognises it.
fn detect_offset(drive: &mut dyn Drive, toc: &Toc, db: &ar::Disc, m: &mut Meter) -> Result<Option<i32>, String> {
    let audio: Vec<&TocTrack> = toc.audio_tracks().collect();
    // Middle tracks first (their checksums cover the whole track), short ones
    // before long ones, and no more than three attempts.
    let mut order: Vec<usize> = (0..audio.len()).filter(|&i| audio[i].sectors >= 750).collect();
    order.sort_by_key(|&i| ((i == 0 || i + 1 == audio.len()) as u8, audio[i].sectors));
    for &i in order.iter().take(3) {
        let t = audio[i];
        let (a, b) =
            (t.lba as i64 * SECTOR_SAMPLES as i64 - MARGIN as i64, (t.lba + t.sectors) as i64 * SECTOR_SAMPLES as i64 + MARGIN as i64);
        let (s0, s1) = sectors_for(a, b);
        m.phase(t.n, "offset", 0.0, 0.0);
        let pass = read_pass(drive, toc, s0, s1, m)?;
        let words = ar::words(cut(&pass, a, b));
        if let Some((shift, _)) = ar::locate(db, i, &words, MARGIN, words.len() - 2 * MARGIN, i == 0, i + 1 == audio.len()) {
            return Ok(Some(shift));
        }
    }
    Ok(None)
}

/// Rips the tracks asked for. Events report progress; the result of each
/// track arrives as it is finished. Returns an error (after cleaning nothing
/// up: finished files stay) if the drive fails outright or the job is cancelled.
pub fn rip(
    drive: &mut dyn Drive,
    toc: &Toc,
    opts: &Options,
    cancel: &AtomicBool,
    on: &mut dyn FnMut(Event),
) -> Result<Vec<TrackResult>, String> {
    std::fs::create_dir_all(&opts.out_dir).map_err(|e| format!("could not make {}: {e}", opts.out_dir.display()))?;
    let info = drive.info();
    let audio: Vec<TocTrack> = toc.audio_tracks().cloned().collect();
    // The encoder: takes finished reads one at a time. One track may wait
    // behind the one being encoded; past that the drive waits too, so memory
    // stays bounded if a disk or CPU can't keep up.
    let (to_encoder, jobs) = std::sync::mpsc::sync_channel::<ToEncode>(1);
    let (report, encoded) = std::sync::mpsc::channel::<Encoded>();
    let level = opts.compression;
    let encoder = std::thread::Builder::new()
        .name("polycarbonate-flac".into())
        .spawn(move || {
            for job in jobs {
                let _ = report.send(Encoded::Started(job.res.n));
                let done = flac::encode(&job.pcm, &job.tags, level, 0).and_then(|data| {
                    std::fs::write(&job.path, &data).map_err(|e| format!("could not write {}: {e}", job.path.display()))?;
                    Ok(TrackResult { bytes: data.len() as u64, ..job.res })
                });
                if report.send(Encoded::Finished(done)).is_err() {
                    break;
                }
            }
        })
        .map_err(|e| format!("could not start the encoder: {e}"))?;
    let mut m = Meter {
        on,
        encoded: Some(encoded),
        results: Vec::new(),
        failed: None,
        cancel,
        window: VecDeque::new(),
        last: Instant::now(),
        track: 0,
        phase: "read",
        disc_from: 0.0,
        disc_span: 0.0,
    };
    let read = read_tracks(drive, toc, opts, &audio, &info, &mut m, &to_encoder);
    // No more tracks are coming: let the encoder finish what it has (or, if
    // the job failed or was cancelled, just stop) and collect its results.
    drop(to_encoder);
    if read.is_err() {
        m.encoded = None;
    }
    m.collect(true);
    let _ = encoder.join();
    read?;
    if let Some(e) = m.failed.take() {
        return Err(e);
    }
    let mut results = std::mem::take(&mut m.results);
    results.sort_by_key(|r| opts.tracks.iter().position(|j| j.n == r.n));
    Ok(results)
}

fn read_tracks(
    drive: &mut dyn Drive,
    toc: &Toc,
    opts: &Options,
    audio: &[TocTrack],
    info: &crate::drive::DriveInfo,
    m: &mut Meter,
    to_encoder: &std::sync::mpsc::SyncSender<ToEncode>,
) -> Result<(), String> {
    let (db, db_err) = match ar::fetch(toc) {
        Ok(db) => (db, None),
        Err(e) => (None, Some(e)),
    };
    (m.on)(Event::Database { found: db.is_some(), pressings: db.as_ref().map_or(0, ar::Disc::pressings), error: db_err });

    let (offset, source) = if let Some(o) = opts.offset {
        (o, "set")
    } else if let Some(o) = ar::fetch_drive_offset(&info.vendor, &info.model) {
        (o, "list")
    } else if let Some(o) = match &db {
        Some(db) => detect_offset(drive, toc, db, m)?,
        None => None,
    } {
        (o, "detected")
    } else {
        (0, "unknown")
    };
    (m.on)(Event::Offset { offset, source });

    let disc_id = ar::disc_id_string(toc);
    let total: f64 = opts.tracks.iter().filter_map(|j| toc.track(j.n)).map(|t| t.sectors as f64).sum::<f64>().max(1.0);
    let mut before = 0.0;
    for job in &opts.tracks {
        m.cancelled()?;
        let Some(index) = audio.iter().position(|t| t.n == job.n) else { return Err(format!("track {} is not an audio track", job.n)) };
        let t = &audio[index];
        let (first, last) = (index == 0, index + 1 == audio.len());
        let share = t.sectors as f64 / total;
        let len = t.sectors as usize * SECTOR_SAMPLES;
        // Samples of the track plus margins, where the drive delivers them.
        let a = t.lba as i64 * SECTOR_SAMPLES as i64 - MARGIN as i64 + offset as i64;
        let b = a + (len + 2 * MARGIN) as i64;
        let (s0, s1) = sectors_for(a, b);

        // With the database to check against, one read is usually all it takes.
        let read_share = if db.is_some() { 0.96 } else { 0.49 };
        m.phase(job.n, "read", before, share * read_share);
        let started = Instant::now();
        let mut one = read_pass(drive, toc, s0, s1, m)?;
        let speed = (s1.min(toc.audio_end()) - s0.max(0)) as f64 / started.elapsed().as_secs_f64().max(0.001) / SECTORS_PER_SECOND;

        let mut res =
            TrackResult { n: job.n, file: job.file.clone(), speed, of: db.as_ref().map_or(0, |d| d.best(index)), ..Default::default() };
        let mut chk = check(db.as_ref(), index, cut(&one, a, b), first, last, false);
        if chk.confidence == 0 || !one.failed.is_empty() {
            m.phase(job.n, "verify", before + share * read_share, share * (0.97 - read_share));
            let two = read_pass(drive, toc, s0, s1, m)?;
            let mut bad: Vec<i32> =
                (s0..s1).filter(|&s| one.sector(s) != two.sector(s) || one.failed.contains(&s) || two.failed.contains(&s)).collect();
            bad.dedup();
            res.reread = bad.len() as u32;
            if !bad.is_empty() {
                m.phase(job.n, "reread", before + share * 0.97, share * 0.03);
            }
            let mut scratch = vec![0u8; SECTOR_BYTES];
            for (i, &s) in bad.iter().enumerate() {
                m.cancelled()?;
                // The versions of this sector seen so far, and how often.
                let mut seen: Vec<(Vec<u8>, u32)> = Vec::new();
                let note = |v: &[u8], seen: &mut Vec<(Vec<u8>, u32)>| match seen.iter_mut().find(|e| e.0 == v) {
                    Some(e) => {
                        e.1 += 1;
                        e.1
                    }
                    None => {
                        seen.push((v.to_vec(), 1));
                        1
                    }
                };
                if !one.failed.contains(&s) {
                    note(one.sector(s), &mut seen);
                }
                if !two.failed.contains(&s) {
                    note(two.sector(s), &mut seen);
                }
                let mut settled = false;
                for _ in 0..REREADS {
                    // Read somewhere else first, so the drive really goes back
                    // to the disc instead of answering from its buffer.
                    let away = if s - 4000 >= 0 { s - 4000 } else { (s + 4000).min(toc.audio_end() - 1) };
                    let _ = drive.read(away.max(0), 1, &mut scratch);
                    if drive.read(s, 1, &mut scratch).is_ok() && note(&scratch, &mut seen) >= AGREE {
                        settled = true;
                        break;
                    }
                    m.read(1, i as f64 / bad.len() as f64);
                }
                if let Some(best) = seen.iter().max_by_key(|e| e.1) {
                    one.sector_mut(s).copy_from_slice(&best.0);
                }
                if !settled {
                    res.unsure += 1;
                }
            }
            chk = check(db.as_ref(), index, cut(&one, a, b), first, last, true);
        }
        res.confidence = chk.confidence;
        res.pressing = chk.pressing;
        res.ar1 = format!("{:08x}", chk.ar1);
        res.ar2 = format!("{:08x}", chk.ar2);
        res.status = if chk.confidence > 0 {
            "accurate"
        } else if res.unsure > 0 {
            "damaged"
        } else if db.is_some() {
            "differs"
        } else {
            "verified"
        };

        let pcm = cut(&one, a, b)[MARGIN * 4..(MARGIN + len) * 4].to_vec();
        drop(one);
        res.crc32 = format!("{:08x}", crc32(&pcm));
        let mut tags = job.tags.clone();
        tags.push(("ACCURATERIPDISCID".into(), format!("{disc_id}-{}", job.n)));
        tags.push((
            "ACCURATERIPRESULT".into(),
            match res.status {
                "accurate" => format!("AccurateRip: Accurate (confidence {})   [{}]", res.confidence, res.ar2.to_uppercase()),
                _ if db.is_none() => format!("AccurateRip: Not in database   [{}]", res.ar2.to_uppercase()),
                _ => format!("AccurateRip: Inaccurate (confidence 0 of {})   [{}]", res.of, res.ar2.to_uppercase()),
            },
        ));
        tags.push(("POLYCARBONATE_RIP_TOOL".into(), concat!("Polycarbonate ", env!("CARGO_PKG_VERSION")).into()));
        tags.push((
            "POLYCARBONATE_RIP_DRIVE".into(),
            format!("{} (read offset {}{})", info.name(), if offset >= 0 { "+" } else { "" }, offset),
        ));
        before += share;
        m.emit(1.0, true);
        // Hand it over and go on reading. (If the encoder has gone, its error is waiting in the meter.)
        if to_encoder.send(ToEncode { res, pcm, tags, path: opts.out_dir.join(&job.file) }).is_err() {
            m.collect(false);
            return Err(m.failed.clone().unwrap_or_else(|| "the encoder stopped".into()));
        }
        m.collect(false);
    }
    Ok(())
}
