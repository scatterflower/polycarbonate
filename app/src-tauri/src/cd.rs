//! Audio CDs: the app reads the disc in this machine's drive, checks the
//! result and leaves FLAC files for the UI to upload (the `cdrip` crate does
//! the work; this is its bridge to the frontend).
//!
//! One rip at a time. Progress goes to the UI as `polycarbonate-cd` events.
//!
//! The finished files are sent to the server from here too, not from the
//! page: a whole album held in the web view's memory gets its process killed,
//! and a hidden window's scripts are slowed to a crawl.

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use cdrip::{ar, drive, rip};
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Emitter, State};

#[derive(Default)]
pub struct Cd {
    /// Where the disc can be played from: `http://127.0.0.1:<port>/<key>`.
    player: std::sync::OnceLock<Option<String>>,
    /// Bumped to end every stream being played from the disc (which lets go of the drive).
    epoch: Arc<std::sync::atomic::AtomicU64>,
    running: Arc<AtomicBool>,
    sending: Arc<AtomicBool>,
    cancel: Arc<AtomicBool>,
    /// Where the current (or last) rip's files are.
    dir: Arc<Mutex<Option<PathBuf>>>,
}

impl Cd {
    /// Deletes what the last rip left behind.
    pub fn clear(&self) {
        if self.running.load(Ordering::SeqCst) || self.sending.load(Ordering::SeqCst) {
            return;
        }
        if let Some(dir) = self.dir.lock().unwrap().take() {
            let _ = std::fs::remove_dir_all(dir);
        }
    }
}

#[derive(Serialize)]
pub struct Disc {
    drive: String,
    tracks: Vec<cdrip::TocTrack>,
    /// What MusicBrainz identifies the disc by.
    #[serde(rename = "mbToc")]
    mb_toc: String,
    #[serde(rename = "accurateRipId")]
    accuraterip_id: String,
}

#[derive(Deserialize)]
pub struct Job {
    n: u8,
    tags: Vec<(String, String)>,
}

/// The optical drives on this machine and whether each holds a disc.
#[tauri::command(async)]
pub fn cd_drives() -> Vec<drive::DriveInfo> {
    #[allow(unused_mut)]
    let mut drives = drive::list();
    // Debug builds: a disc image can stand in for a drive, so the whole path
    // can be driven on a machine without one (see `cdrip::drive::image`).
    #[cfg(debug_assertions)]
    if let Ok(path) = std::env::var("POLYCARBONATE_CD_IMAGE") {
        if let Ok(d) = drive::open(&format!("image:{path}")) {
            drives.push(d.info());
        }
    }
    drives
}

/// The table of contents of the disc in a drive.
#[tauri::command(async)]
pub fn cd_toc(drive: String) -> Result<Disc, String> {
    let mut d = drive::open(&drive).map_err(|e| format!("The drive could not be opened ({e})"))?;
    let toc = d.toc().map_err(|e| format!("The disc could not be read ({e})"))?;
    if toc.audio_tracks().next().is_none() {
        return Err("That is not an audio CD".into());
    }
    Ok(Disc { drive: d.info().name(), mb_toc: toc.mb_toc(), accuraterip_id: ar::disc_id_string(&toc), tracks: toc.tracks })
}

/// Starts ripping. Returns at once; `polycarbonate-cd` events follow, ending
/// with `{type: "done", error?, cancelled}`.
/// `compression` is the FLAC effort: `fast`, `standard` or `high`.
#[tauri::command]
pub fn cd_rip(
    app: AppHandle,
    cd: State<Cd>,
    drive: String,
    offset: Option<i32>,
    compression: Option<String>,
    tracks: Vec<Job>,
) -> Result<(), String> {
    if cd.running.swap(true, Ordering::SeqCst) {
        return Err("A disc is already being ripped".into());
    }
    cd.cancel.store(false, Ordering::SeqCst);
    let dir = std::env::temp_dir().join(format!("polycarbonate-rip-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    *cd.dir.lock().unwrap() = Some(dir.clone());
    let (running, cancel) = (cd.running.clone(), cd.cancel.clone());
    let spawned = std::thread::Builder::new().name("polycarbonate-rip".into()).spawn(move || {
        let emit = |v: serde_json::Value| {
            let _ = app.emit("polycarbonate-cd", v);
        };
        let result = (|| {
            let mut d = drive::open(&drive).map_err(|e| format!("The drive could not be opened ({e})"))?;
            let toc = d.toc().map_err(|e| format!("The disc could not be read ({e})"))?;
            let opts = rip::Options {
                out_dir: dir,
                offset,
                compression: cdrip::flac::Compression::parse(compression.as_deref().unwrap_or("standard")),
                tracks: tracks.into_iter().map(|j| rip::TrackJob { n: j.n, file: format!("{:02}.flac", j.n), tags: j.tags }).collect(),
            };
            rip::rip(d.as_mut(), &toc, &opts, &cancel, &mut |e| emit(serde_json::to_value(&e).unwrap_or_default()))
        })();
        running.store(false, Ordering::SeqCst);
        let cancelled = cancel.load(Ordering::SeqCst);
        emit(serde_json::json!({ "type": "done", "cancelled": cancelled, "error": result.err().filter(|_| !cancelled) }));
    });
    if spawned.is_err() {
        cd.running.store(false, Ordering::SeqCst);
        return Err("The rip could not be started".into());
    }
    Ok(())
}

#[tauri::command]
pub fn cd_cancel(cd: State<Cd>) {
    cd.cancel.store(true, Ordering::SeqCst);
}

#[derive(Deserialize)]
pub struct Upload {
    n: u8,
    /// The name the file is to have in the library.
    name: String,
}

/// Percent-encodes a query value.
fn query(v: &str) -> String {
    v.bytes()
        .map(|b| if b.is_ascii_alphanumeric() || b"-._~".contains(&b) { (b as char).to_string() } else { format!("%{b:02X}") })
        .collect()
}

/// A file being sent, counting what has gone.
struct Counted<'a> {
    file: std::fs::File,
    sent: &'a mut u64,
    cancel: &'a AtomicBool,
    tick: &'a mut dyn FnMut(u64),
}

impl std::io::Read for Counted<'_> {
    fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
        if self.cancel.load(Ordering::Relaxed) {
            return Err(std::io::Error::other("cancelled"));
        }
        let n = self.file.read(buf)?;
        *self.sent += n as u64;
        (self.tick)(*self.sent);
        Ok(n)
    }
}

/// Sends the ripped tracks to an upload batch on the server (the UI opens the
/// batch and files it afterwards). Returns at once; `polycarbonate-cd` events
/// follow: `{type: "sending", done, total, frac, rate}` as it goes (rate in
/// bytes a second) and `{type: "sent", error?}` at the end.
#[tauri::command]
pub fn cd_send(
    app: AppHandle,
    cd: State<Cd>,
    server: String,
    token: String,
    batch: String,
    album: String,
    files: Vec<Upload>,
) -> Result<(), String> {
    let dir = cd.dir.lock().unwrap().clone().ok_or("Nothing has been ripped")?;
    if cd.running.load(Ordering::SeqCst) || cd.sending.swap(true, Ordering::SeqCst) {
        return Err("The disc is still being worked on".into());
    }
    cd.cancel.store(false, Ordering::SeqCst);
    let (sending, cancel) = (cd.sending.clone(), cd.cancel.clone());
    let spawned = std::thread::Builder::new().name("polycarbonate-send".into()).spawn(move || {
        let emit = |v: serde_json::Value| { let _ = app.emit("polycarbonate-cd", v); };
        let result = (|| -> Result<(), String> {
            use std::time::{Duration, Instant};
            let agent = ureq::AgentBuilder::new().timeout_connect(Duration::from_secs(10)).timeout_read(Duration::from_secs(120)).timeout_write(Duration::from_secs(60)).build();
            let sizes: Vec<u64> = files.iter().map(|f| std::fs::metadata(dir.join(format!("{:02}.flac", f.n))).map(|m| m.len()).unwrap_or(0)).collect();
            let total: u64 = sizes.iter().sum::<u64>().max(1);
            let mut before = 0u64;
            // (when, bytes) a moment ago, for the rate
            let mut mark = (Instant::now(), 0u64);
            let mut rate = 0.0f64;
            let mut last = Instant::now();
            for (i, f) in files.iter().enumerate() {
                let path = dir.join(format!("{:02}.flac", f.n));
                let url = format!("{}/api/uploads/{}/file?album={}&name={}", server.trim_end_matches('/'), query(&batch), query(&album), query(&f.name));
                // A dropped connection or a restarting server is retried for about a minute.
                let mut attempt = 0;
                loop {
                    let file = std::fs::File::open(&path).map_err(|e| format!("Track {} is not there ({e})", f.n))?;
                    let mut sent = 0u64;
                    let mut tick = |sent: u64| {
                        let now = Instant::now();
                        let sofar = before + sent;
                        if now.duration_since(mark.0) > Duration::from_millis(700) {
                            rate = sofar.saturating_sub(mark.1) as f64 / now.duration_since(mark.0).as_secs_f64();
                            mark = (now, sofar);
                        }
                        if now.duration_since(last) > Duration::from_millis(200) {
                            last = now;
                            emit(serde_json::json!({ "type": "sending", "done": i, "total": files.len(), "frac": sofar as f64 / total as f64, "rate": rate }));
                        }
                    };
                    let body = Counted { file, sent: &mut sent, cancel: &cancel, tick: &mut tick };
                    let res = agent.put(&url).set("Authorization", &format!("Bearer {token}")).set("Content-Type", "audio/flac").set("Content-Length", &sizes[i].to_string()).send(body);
                    if cancel.load(Ordering::SeqCst) {
                        return Err("cancelled".into());
                    }
                    match res {
                        Ok(_) => break,
                        Err(ureq::Error::Status(code, resp)) if code != 408 && code != 429 && code < 500 => {
                            let said = resp.into_string().ok().and_then(|t| serde_json::from_str::<serde_json::Value>(&t).ok()).and_then(|v| v["error"].as_str().map(str::to_string));
                            return Err(said.unwrap_or_else(|| format!("{} was refused ({code})", f.name)));
                        }
                        Err(e) if attempt >= 6 => return Err(format!("{} could not be sent ({e})", f.name)),
                        Err(_) => {
                            attempt += 1;
                            std::thread::sleep(Duration::from_secs((2 * attempt).min(15)));
                        }
                    }
                }
                before += sizes[i];
                emit(serde_json::json!({ "type": "sending", "done": i + 1, "total": files.len(), "frac": before as f64 / total as f64, "rate": rate }));
            }
            Ok(())
        })();
        sending.store(false, Ordering::SeqCst);
        let cancelled = cancel.load(Ordering::SeqCst);
        emit(serde_json::json!({ "type": "sent", "cancelled": cancelled, "error": result.err().filter(|_| !cancelled) }));
    });
    if spawned.is_err() {
        cd.sending.store(false, Ordering::SeqCst);
        return Err("The upload could not be started".into());
    }
    Ok(())
}

/// Opens the drive's tray. Not while the disc is being ripped.
#[tauri::command(async)]
pub fn cd_eject(cd: State<Cd>, drive: String) -> Result<(), String> {
    if cd.running.load(Ordering::SeqCst) {
        return Err("The disc is being ripped".into());
    }
    // Anything being played from the disc lets go of the drive first.
    cd.epoch.fetch_add(1, Ordering::SeqCst);
    std::thread::sleep(std::time::Duration::from_millis(400));
    let mut d = drive::open(&drive).map_err(|e| format!("The drive could not be opened ({e})"))?;
    d.eject().map_err(|e| format!("The drive would not eject ({e})"))
}

/// Ends whatever is being played from the disc and lets go of the drive (so
/// that it can be ejected, by this app or by the system).
#[tauri::command]
pub fn cd_stop(cd: State<Cd>) {
    cd.epoch.fetch_add(1, Ordering::SeqCst);
}

// ---------- playing a disc without ripping it ----------
// A track is served as a WAV file over a loopback HTTP port, read from the
// drive as it is sent. Being ordinary HTTP with a length and byte ranges, it
// plays (and seeks) in the web view's player and in the native engine alike.
// The address carries a random key, so nothing else on the machine finds it.

/// The address tracks are played from: append `/<track>.wav?drive=<id>`.
#[tauri::command]
pub fn cd_player(cd: State<Cd>) -> Result<String, String> {
    let (running, epoch) = (cd.running.clone(), cd.epoch.clone());
    cd.player
        .get_or_init(|| {
            let listener = std::net::TcpListener::bind(("127.0.0.1", 0)).ok()?;
            let port = listener.local_addr().ok()?.port();
            // (the hasher's per-process random state is the key's source)
            use std::hash::{BuildHasher, Hasher};
            let key = format!(
                "{:016x}{:016x}",
                std::collections::hash_map::RandomState::new().build_hasher().finish(),
                std::collections::hash_map::RandomState::new().build_hasher().finish()
            );
            let (k, lock) = (key.clone(), Arc::new(Mutex::new(())));
            std::thread::Builder::new()
                .name("polycarbonate-cd-player".into())
                .spawn(move || {
                    for conn in listener.incoming().flatten() {
                        let (k, lock, running, epoch) = (k.clone(), lock.clone(), running.clone(), epoch.clone());
                        let _ = std::thread::Builder::new().name("polycarbonate-cd-stream".into()).spawn(move || {
                            let _ = serve(conn, &k, &lock, &running, &epoch);
                        });
                    }
                })
                .ok()?;
            Some(format!("http://127.0.0.1:{port}/{key}"))
        })
        .clone()
        .ok_or_else(|| "The disc player could not be started".into())
}

fn unquery(v: &str) -> String {
    let b = v.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        match (b[i], b.get(i + 1..i + 3).and_then(|h| std::str::from_utf8(h).ok()).and_then(|h| u8::from_str_radix(h, 16).ok())) {
            (b'%', Some(x)) => {
                out.push(x);
                i += 3;
            }
            (c, _) => {
                out.push(c);
                i += 1;
            }
        }
    }
    String::from_utf8_lossy(&out).into_owned()
}

/// Answers one request: GET or HEAD of `/<key>/<n>.wav?drive=<id>`, with an
/// optional byte range. The drive is read in step with the client; `lock`
/// keeps two requests from moving the one laser at the same instant.
fn serve(
    mut conn: std::net::TcpStream,
    key: &str,
    lock: &Mutex<()>,
    ripping: &AtomicBool,
    epoch: &std::sync::atomic::AtomicU64,
) -> std::io::Result<()> {
    let born = epoch.load(Ordering::SeqCst);
    use std::io::{BufRead, BufReader, Write};
    conn.set_read_timeout(Some(std::time::Duration::from_secs(15)))?;
    // Short, so a paused player (which stops taking data) doesn't keep this
    // thread from noticing it has been told to stop.
    conn.set_write_timeout(Some(std::time::Duration::from_secs(2)))?;
    let mut reader = BufReader::new(conn.try_clone()?);
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let mut parts = line.split_whitespace();
    let (method, target) = (parts.next().unwrap_or(""), parts.next().unwrap_or(""));
    let mut range: Option<(u64, Option<u64>)> = None;
    loop {
        let mut h = String::new();
        if reader.read_line(&mut h)? == 0 || h.trim().is_empty() {
            break;
        }
        if let Some((name, value)) = h.split_once(':') {
            if name.eq_ignore_ascii_case("range") {
                if let Some((a, b)) = value.trim().strip_prefix("bytes=").and_then(|v| v.split_once('-')) {
                    if let Ok(a) = a.trim().parse() {
                        range = Some((a, b.trim().parse().ok()));
                    }
                }
            }
        }
    }
    const CORS: &str = "Access-Control-Allow-Origin: *\r\nConnection: close\r\n";
    let refuse = |conn: &mut std::net::TcpStream, status: &str| {
        conn.write_all(format!("HTTP/1.1 {status}\r\n{CORS}Content-Length: 0\r\n\r\n").as_bytes())
    };
    let (path, query_part) = target.split_once('?').unwrap_or((target, ""));
    let track = path
        .strip_prefix('/')
        .and_then(|p| p.strip_prefix(key))
        .and_then(|p| p.strip_prefix('/'))
        .and_then(|p| p.strip_suffix(".wav"))
        .and_then(|n| n.parse::<u8>().ok());
    let drive_id = query_part.split('&').find_map(|kv| kv.strip_prefix("drive=")).map(unquery);
    let (Some(n), Some(drive_id)) = (track, drive_id) else { return refuse(&mut conn, "404 Not Found") };
    if method != "GET" && method != "HEAD" {
        return refuse(&mut conn, "405 Method Not Allowed");
    }
    if ripping.load(Ordering::SeqCst) {
        return refuse(&mut conn, "503 Service Unavailable");
    } // the drive is busy with the rip
    #[cfg(debug_assertions)]
    let allowed = drive_id.starts_with("image:") && std::env::var("POLYCARBONATE_CD_IMAGE").is_ok_and(|p| drive_id == format!("image:{p}"));
    #[cfg(not(debug_assertions))]
    let allowed = false;
    if !allowed && !drive::list().iter().any(|d| d.id == drive_id) {
        return refuse(&mut conn, "404 Not Found");
    }
    let opened = drive::open(&drive_id).and_then(|mut d| d.toc().map(|t| (d, t)));
    let Ok((mut d, toc)) = opened else { return refuse(&mut conn, "404 Not Found") };
    let Some(t) = toc.track(n).filter(|t| t.audio).cloned() else { return refuse(&mut conn, "404 Not Found") };

    const HEAD: u64 = 44;
    let data = t.sectors as u64 * cdrip::SECTOR_BYTES as u64;
    let total = HEAD + data;
    let (from, to) = match range {
        Some((a, _)) if a >= total => {
            return conn.write_all(
                format!("HTTP/1.1 416 Range Not Satisfiable\r\n{CORS}Content-Range: bytes */{total}\r\nContent-Length: 0\r\n\r\n")
                    .as_bytes(),
            )
        }
        Some((a, b)) => (a, b.map_or(total, |b| (b + 1).min(total))),
        None => (0, total),
    };
    let status =
        if range.is_some() { format!("206 Partial Content\r\nContent-Range: bytes {from}-{}/{total}", to - 1) } else { "200 OK".into() };
    conn.write_all(format!("HTTP/1.1 {status}\r\n{CORS}Content-Type: audio/wav\r\nAccept-Ranges: bytes\r\nCache-Control: no-store\r\nContent-Length: {}\r\n\r\n", to - from).as_bytes())?;
    if method == "HEAD" {
        return Ok(());
    }

    // The 44-byte header of a 16-bit stereo 44.1 kHz WAV of this length.
    let mut head = Vec::with_capacity(HEAD as usize);
    head.extend_from_slice(b"RIFF");
    head.extend_from_slice(&((36 + data) as u32).to_le_bytes());
    head.extend_from_slice(b"WAVEfmt ");
    for v in [16u32, 0x0002_0001, 44100, 176_400, 0x0010_0004] {
        head.extend_from_slice(&v.to_le_bytes());
    }
    head.extend_from_slice(b"data");
    head.extend_from_slice(&(data as u32).to_le_bytes());
    let mut at = from;
    if at < HEAD {
        let end = to.min(HEAD);
        conn.write_all(&head[at as usize..end as usize])?;
        at = end;
    }
    let step = d.max_sectors().max(1);
    let mut buf = vec![0u8; step * cdrip::SECTOR_BYTES];
    while at < to {
        if ripping.load(Ordering::SeqCst) || epoch.load(Ordering::SeqCst) != born {
            break;
        }
        let off = at - HEAD;
        let sector = (off / cdrip::SECTOR_BYTES as u64) as i32;
        let count = step.min((t.sectors - sector) as usize);
        let chunk = &mut buf[..count * cdrip::SECTOR_BYTES];
        {
            let _one_at_a_time = lock.lock().unwrap();
            // A sector that will not read plays as silence rather than ending the track.
            if !(0..3).any(|_| d.read(t.lba + sector, count, chunk).is_ok()) {
                chunk.fill(0);
            }
        }
        let skip = (off % cdrip::SECTOR_BYTES as u64) as usize;
        let take = ((to - at) as usize).min(chunk.len() - skip);
        // Written a piece at a time: a player that is paused takes nothing,
        // and the wait for it is where a stop is noticed. Ten idle minutes
        // and the drive is let go regardless.
        let (mut sent, mut idle) = (0, 0);
        while sent < take {
            if ripping.load(Ordering::SeqCst) || epoch.load(Ordering::SeqCst) != born || idle > 300 {
                return Ok(());
            }
            match conn.write(&chunk[skip + sent..skip + take]) {
                Ok(0) => return Ok(()),
                Ok(n) => {
                    sent += n;
                    idle = 0;
                }
                Err(e) if matches!(e.kind(), std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut) => idle += 1,
                Err(e) => return Err(e),
            }
        }
        at += take as u64;
    }
    Ok(())
}

/// Deletes the ripped files (after they are uploaded, or to throw them away).
#[tauri::command]
pub fn cd_clear(cd: State<Cd>) {
    cd.clear();
}
