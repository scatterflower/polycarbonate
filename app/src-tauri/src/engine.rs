//! Native playback engine: two decks (current + preloaded next, for gapless
//! transitions) decoded to PCM and rendered straight to an audio device:
//! CoreAudio on macOS (`hal.rs`), WASAPI on Windows (`wasapi.rs`).
//!
//! Threads: a control thread owns the device and all policy; one decoder thread
//! per loaded stream fills a lock-free ring; the device's realtime callback
//! drains the active deck's ring and never blocks or allocates.

use std::ffi::c_void;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering::Relaxed};
use std::sync::mpsc::{self, RecvTimeoutError};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use ringbuf::traits::{Consumer, Observer, Producer, Split};
use ringbuf::{HeapCons, HeapRb};
use symphonia::core::audio::SampleBuffer;
use symphonia::core::codecs::{DecoderOptions, CODEC_TYPE_NULL};
use symphonia::core::errors::Error as SymError;
use symphonia::core::formats::{FormatOptions, SeekMode, SeekTo};
use symphonia::core::io::MediaSourceStream;
use symphonia::core::meta::MetadataOptions;
use symphonia::core::probe::Hint;
use symphonia::core::units::Time;

#[cfg(target_os = "macos")]
use crate::hal::{self, AudioBufferList, Output};
use crate::pcm::SampleKind;
use crate::source::HttpBuf;
#[cfg(target_os = "windows")]
use crate::wasapi::{self as hal, Output};

/// Symphonia's own codecs plus Opus (via libopus), which the server's lossy
/// stream profiles use.
fn codecs() -> &'static symphonia::core::codecs::CodecRegistry {
    static REG: std::sync::OnceLock<symphonia::core::codecs::CodecRegistry> = std::sync::OnceLock::new();
    REG.get_or_init(|| {
        let mut r = symphonia::core::codecs::CodecRegistry::new();
        symphonia::default::register_enabled_codecs(&mut r);
        r.register_all::<symphonia_adapter_libopus::OpusDecoder>();
        r
    })
}

const NONE: usize = usize::MAX;
const RING_SECONDS: usize = 3;
/// Ring samples are always stereo-interleaved Float32.
const RING_CH: usize = 2;

#[derive(Clone, Debug, serde::Serialize)]
pub struct Event {
    pub deck: usize,
    pub kind: &'static str, // playing | waiting | ended | time | error | format | released
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pos: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub dur: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub msg: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub format: Option<FormatInfo>,
}

#[derive(Clone, Debug, serde::Serialize)]
pub struct FormatInfo {
    pub device: String,
    pub rate: u32, // device rate == source rate
    pub source_bits: u32,
    pub lossy: bool,      // the stream the engine received was a lossy codec
    pub device_bits: u32, // wire depth
    pub integer: bool,    // samples are written as integers (no float hop)
    pub exclusive: bool,
    pub bit_perfect: bool,
}

fn ev(deck: usize, kind: &'static str) -> Event {
    Event { deck, kind, pos: None, dur: None, msg: None, format: None }
}

#[derive(Clone, Copy, Debug, PartialEq)]
struct Fmt {
    rate: u32,
    bits: u32,
    channels: u32,
    lossy: bool,
}

/// What the decoder thread reports back about its stream.
#[derive(Default)]
struct Info {
    fmt: Mutex<Option<Fmt>>,
    err: Mutex<Option<String>>,
    dur: Mutex<Option<f64>>,
    base: Mutex<f64>,  // stream time of the first sample in the ring
    eof: AtomicBool,   // decoder has pushed everything
    played: AtomicU64, // frames rendered so far
}

/// The realtime side of a loaded stream.
struct Stream {
    cons: HeapCons<f32>,
    info: Arc<Info>,
}

/// State shared with the IOProc.
struct Rt {
    decks: [Mutex<Option<Stream>>; 2],
    active: AtomicUsize,
    playing: AtomicBool,
    armed: AtomicBool,         // the other deck may be chained into at EOF
    chained_from: AtomicUsize, // set by the IOProc when it did so
    drained: AtomicBool,       // active deck ran out with nothing to chain
    underrun: AtomicBool,
    kind: std::sync::atomic::AtomicU32, // SampleKind of the device buffers
    rate: std::sync::atomic::AtomicU32, // device rate, for fade timing
    // Click-free transitions: output gain ramps over a few ms whenever sound is
    // interrupted mid-stream (pause, resume, seek, skip). At gain 1 the samples
    // are written untouched, so steady playback stays bit-exact.
    gain: std::sync::atomic::AtomicU32, // f32 bits; owned by the IOProc
    duck: AtomicBool,                   // hold the output at silence (stream being swapped)
    snap: AtomicBool,                   // next start is a fresh track: begin at full gain, no ramp
    tap: Mutex<Vec<f32>>,               // recent output for the visualizer (stereo)
    tap_on: AtomicBool,
}

/// Write one sample in the device's layout. For integer layouts the scale is a
/// power of two, so PCM that arrived as n-bit integers leaves as the same bits.
#[inline(always)]
unsafe fn put(kind: SampleKind, p: *mut u8, x: f32) {
    #[inline(always)]
    fn q(x: f32, scale: f64, lo: f64, hi: f64) -> i32 {
        (x as f64 * scale).round().clamp(lo, hi) as i32
    }
    match kind {
        SampleKind::F32 => (p as *mut f32).write_unaligned(x),
        SampleKind::I32 => (p as *mut i32).write_unaligned(q(x, 2147483648.0, -2147483648.0, 2147483647.0)),
        SampleKind::I24High => (p as *mut i32).write_unaligned(q(x, 8388608.0, -8388608.0, 8388607.0) << 8),
        SampleKind::I24Low => (p as *mut i32).write_unaligned(q(x, 8388608.0, -8388608.0, 8388607.0)),
        SampleKind::I24Packed => {
            let v = q(x, 8388608.0, -8388608.0, 8388607.0);
            *p = v as u8;
            *p.add(1) = (v >> 8) as u8;
            *p.add(2) = (v >> 16) as u8;
        }
        SampleKind::I16 => (p as *mut i16).write_unaligned(q(x, 32768.0, -32768.0, 32767.0) as i16),
    }
}

/// CoreAudio's callback: one buffer list to fill.
#[cfg(target_os = "macos")]
unsafe extern "C" fn render(
    _dev: u32,
    _now: *const c_void,
    _in: *const AudioBufferList,
    _it: *const c_void,
    out: *mut AudioBufferList,
    _ot: *const c_void,
    client: *mut c_void,
) -> i32 {
    if out.is_null() || (*out).count == 0 {
        return 0;
    }
    let bufs = std::slice::from_raw_parts_mut((*out).buffers.as_mut_ptr(), (*out).count as usize);
    for b in bufs.iter_mut() {
        if !b.data.is_null() {
            std::ptr::write_bytes(b.data as *mut u8, 0, b.byte_size as usize);
        }
    }
    let b0 = &mut bufs[0];
    if b0.data.is_null() || b0.channels == 0 {
        return 0;
    }
    fill(client, b0.data as *mut u8, b0.byte_size as usize, b0.channels as usize);
    0
}

/// WASAPI's render thread: one buffer of `bytes` to fill.
#[cfg(target_os = "windows")]
unsafe fn render(client: *mut c_void, data: *mut u8, bytes: usize, channels: usize) {
    std::ptr::write_bytes(data, 0, bytes);
    fill(client, data, bytes, channels);
}

/// The realtime core, whatever the device API: fills a zeroed buffer of
/// interleaved frames (in the device's sample layout) from the active deck.
unsafe fn fill(client: *mut c_void, base: *mut u8, byte_size: usize, ch: usize) {
    let rt = &*(client as *const Rt);
    let playing = rt.playing.load(Relaxed);
    let want = playing && !rt.duck.load(Relaxed);
    let mut gain = f32::from_bits(rt.gain.load(Relaxed));
    if want && rt.snap.swap(false, Relaxed) {
        gain = 1.0;
    }
    if !want && gain <= 0.0 {
        return;
    } // silent and staying that way
    let step = 1.0 / (rt.rate.load(Relaxed) as f32 * FADE_SECONDS).max(1.0);
    let kind = SampleKind::from_u32(rt.kind.load(Relaxed));
    let bps = kind.bytes();
    let frames = byte_size / (bps * ch);
    let tap_on = rt.tap_on.load(Relaxed);
    let mut tap = if tap_on { rt.tap.try_lock().ok() } else { None };
    let mut filled = 0usize;
    let mut scratch = [0f32; 4096];

    for _ in 0..2 {
        let a = rt.active.load(Relaxed);
        if a > 1 {
            break;
        }
        let mut exhausted = false;
        if let Ok(mut g) = rt.decks[a].try_lock() {
            if let Some(s) = g.as_mut() {
                while filled < frames {
                    if !want && gain <= 0.0 {
                        break;
                    } // faded out: stop consuming
                    let n = (frames - filled).min(scratch.len() / 2);
                    let k = s.cons.pop_slice(&mut scratch[..n * 2]) / 2;
                    let ramping = !want || gain < 1.0;
                    for i in 0..k {
                        let (mut l, mut r) = (scratch[i * 2], scratch[i * 2 + 1]);
                        if ramping {
                            gain = if want { (gain + step).min(1.0) } else { (gain - step).max(0.0) };
                            l *= gain;
                            r *= gain;
                        }
                        let p = base.add((filled + i) * ch * bps);
                        // Stereo goes to the first two channels; a mono device gets the average.
                        if ch == 1 {
                            put(kind, p, (l + r) * 0.5);
                        } else {
                            put(kind, p, l);
                            put(kind, p.add(bps), r);
                        }
                    }
                    if let Some(t) = tap.as_mut() {
                        if t.len() < 96_000 {
                            t.extend_from_slice(&scratch[..k * 2]);
                        }
                    }
                    s.info.played.fetch_add(k as u64, Relaxed);
                    filled += k;
                    if k < n {
                        break;
                    }
                }
                if filled < frames {
                    exhausted = s.info.eof.load(Relaxed) && s.cons.is_empty();
                }
            }
        }
        if filled >= frames || !want {
            break;
        }
        if exhausted {
            if rt.armed.swap(false, Relaxed) {
                rt.active.store(1 - a, Relaxed);
                rt.chained_from.store(a, Relaxed);
                continue; // keep filling this same buffer from the next deck: gapless
            }
            rt.drained.store(true, Relaxed);
        } else {
            rt.underrun.store(true, Relaxed);
        }
        break;
    }
    rt.gain.store(gain.to_bits(), Relaxed);
}

/// Length of the fade applied when sound is cut or resumed mid-stream.
const FADE_SECONDS: f32 = 0.012;

enum Cmd {
    Load(usize, String),
    Play(usize),
    Pause(usize),
    Seek(usize, f64),
    Loop(usize, bool),
    Device(Option<String>, bool, u32),
    Tap(bool),
    Release,
}

/// Handle used by the app; cheap to clone.
#[derive(Clone)]
pub struct Engine {
    tx: mpsc::Sender<Cmd>,
    rt: Arc<Rt>,
}

impl Engine {
    pub fn new(emit: impl Fn(Event) + Send + 'static) -> Engine {
        let rt = Arc::new(Rt {
            decks: [Mutex::new(None), Mutex::new(None)],
            active: AtomicUsize::new(0),
            playing: AtomicBool::new(false),
            armed: AtomicBool::new(false),
            chained_from: AtomicUsize::new(NONE),
            drained: AtomicBool::new(false),
            underrun: AtomicBool::new(false),
            kind: std::sync::atomic::AtomicU32::new(0),
            rate: std::sync::atomic::AtomicU32::new(44100),
            gain: std::sync::atomic::AtomicU32::new(0),
            duck: AtomicBool::new(false),
            snap: AtomicBool::new(false),
            tap: Mutex::new(Vec::with_capacity(96_000)),
            tap_on: AtomicBool::new(false),
        });
        let (tx, rx) = mpsc::channel();
        let r = rt.clone();
        std::thread::Builder::new()
            .name("polycarbonate-audio".into())
            .spawn(move || Control::new(r, Box::new(emit)).run(rx))
            .expect("audio thread");
        Engine { tx, rt }
    }
    pub fn load(&self, deck: usize, url: String) {
        let _ = self.tx.send(Cmd::Load(deck & 1, url));
    }
    pub fn play(&self, deck: usize) {
        let _ = self.tx.send(Cmd::Play(deck & 1));
    }
    pub fn pause(&self, deck: usize) {
        let _ = self.tx.send(Cmd::Pause(deck & 1));
    }
    pub fn seek(&self, deck: usize, secs: f64) {
        let _ = self.tx.send(Cmd::Seek(deck & 1, secs.max(0.0)));
    }
    pub fn set_loop(&self, deck: usize, on: bool) {
        let _ = self.tx.send(Cmd::Loop(deck & 1, on));
    }
    /// `bits`: wire depth to ask the device for (0 = its widest).
    pub fn set_device(&self, uid: Option<String>, exclusive: bool, bits: u32) {
        let _ = self.tx.send(Cmd::Device(uid, exclusive, bits));
    }
    pub fn set_tap(&self, on: bool) {
        let _ = self.tx.send(Cmd::Tap(on));
    }
    /// Stop and hand the device back to the system.
    pub fn release(&self) {
        let _ = self.tx.send(Cmd::Release);
    }
    /// Drain the visualizer tap: recent output, stereo-interleaved.
    pub fn take_tap(&self) -> Vec<f32> {
        match self.rt.tap.lock() {
            Ok(mut t) => std::mem::take(&mut *t),
            Err(_) => Vec::new(),
        }
    }
}

#[derive(Default)]
struct Deck {
    url: String,
    src: Option<Arc<HttpBuf>>,
    info: Option<Arc<Info>>,
    gen: Arc<AtomicU64>, // bumping it retires the current decoder thread
    want_play: bool,
    looping: bool,
    reported_err: bool,
}

struct Control {
    rt: Arc<Rt>,
    emit: Box<dyn Fn(Event) + Send>,
    decks: [Deck; 2],
    out: Option<Output>,
    device: Option<String>,
    exclusive: bool,
    want_bits: u32,
    waiting: bool,
    last_time: Instant,
    start_deadline: Option<Instant>,
    idle_since: Option<Instant>,
}

/// How long a silent device stays ours before it goes back to the system.
const IDLE_RELEASE: Duration = Duration::from_secs(45);

impl Control {
    fn new(rt: Arc<Rt>, emit: Box<dyn Fn(Event) + Send>) -> Control {
        Control {
            rt,
            emit,
            decks: [Deck::default(), Deck::default()],
            out: None,
            device: None,
            exclusive: true,
            want_bits: 0,
            waiting: false,
            last_time: Instant::now(),
            start_deadline: None,
            idle_since: None,
        }
    }

    fn run(mut self, rx: mpsc::Receiver<Cmd>) {
        loop {
            match rx.recv_timeout(Duration::from_millis(20)) {
                Ok(c) => self.handle(c),
                Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => break,
            }
            self.tick();
        }
        self.close_output(); // restores the device
    }

    fn active(&self) -> usize {
        self.rt.active.load(Relaxed) & 1
    }

    /// Stop sounding. The output fades over a few ms and the device is left
    /// running on silence: starting and stopping the stream itself is what
    /// makes a DAC click, so that only happens for a rate change or when the
    /// device is handed back.
    fn halt(&mut self) {
        self.rt.playing.store(false, Relaxed);
        self.rt.armed.store(false, Relaxed);
    }

    /// Wait out a fade in progress before the stream is pulled from under it.
    fn settle(&self) {
        let running = self.out.as_ref().map(|o| o.is_running()).unwrap_or(false);
        if running && f32::from_bits(self.rt.gain.load(Relaxed)) > 0.0 {
            std::thread::sleep(Duration::from_millis(30));
        }
    }

    /// Give the device back (fading first if it is sounding).
    fn close_output(&mut self) {
        self.halt();
        self.settle();
        self.out = None;
        self.rt.gain.store(0, Relaxed);
    }

    fn handle(&mut self, c: Cmd) {
        match c {
            Cmd::Load(d, url) => {
                let a = self.active();
                if d == a && self.rt.playing.load(Relaxed) {
                    self.halt();
                }
                if d != a {
                    self.rt.armed.store(false, Relaxed);
                }
                self.decks[d].want_play = false;
                self.decks[d].reported_err = false;
                self.decks[d].url = url.clone();
                if let Some(old) = self.decks[d].src.take() {
                    old.cancel();
                }
                if url.is_empty() {
                    self.decks[d].gen.fetch_add(1, Relaxed);
                    self.decks[d].info = None;
                    *self.rt.decks[d].lock().unwrap() = None;
                    return;
                }
                self.decks[d].src = Some(HttpBuf::open(&url));
                self.start_decoder(d, 0.0);
            }
            Cmd::Play(d) => {
                let a = self.active();
                if d != a {
                    // Switching decks by hand (not a gapless chain).
                    self.halt();
                    self.decks[a].want_play = false;
                    self.rt.active.store(d, Relaxed);
                }
                self.decks[d].want_play = true;
                self.start_deadline = Some(Instant::now() + Duration::from_secs(20));
                if self.rt.playing.load(Relaxed) && self.active() == d {
                    (self.emit)(ev(d, "playing"));
                }
            }
            Cmd::Pause(d) => {
                self.decks[d].want_play = false;
                if d == self.active() {
                    self.halt();
                }
            }
            Cmd::Seek(d, t) => {
                if self.decks[d].src.is_some() {
                    self.start_decoder(d, t);
                    self.waiting = false;
                }
            }
            Cmd::Loop(d, on) => {
                self.decks[d].looping = on;
            }
            Cmd::Device(uid, exclusive, bits) => {
                if uid != self.device || exclusive != self.exclusive || bits != self.want_bits {
                    self.want_bits = bits;
                    let resume = self.rt.playing.load(Relaxed);
                    self.close_output();
                    self.device = uid;
                    self.exclusive = exclusive;
                    if resume {
                        let a = self.active();
                        self.decks[a].want_play = true;
                    }
                }
            }
            Cmd::Tap(on) => {
                self.rt.tap_on.store(on, Relaxed);
                if !on {
                    if let Ok(mut t) = self.rt.tap.lock() {
                        t.clear();
                    }
                }
            }
            Cmd::Release => {
                self.close_output();
                for d in 0..2 {
                    self.decks[d].want_play = false;
                    self.decks[d].gen.fetch_add(1, Relaxed);
                    if let Some(s) = self.decks[d].src.take() {
                        s.cancel();
                    }
                    self.decks[d].info = None;
                    *self.rt.decks[d].lock().unwrap() = None;
                }
                (self.emit)(ev(0, "released"));
            }
        }
    }

    /// (Re)start decoding deck `d` from `at` seconds into a fresh ring.
    fn start_decoder(&mut self, d: usize, at: f64) {
        let active = d == self.active();
        if active {
            // Duck, let the fade finish, then swap. A track starting from the
            // top comes in at full gain (its first samples untouched); a seek
            // lands mid-waveform, so it ramps in.
            self.rt.duck.store(true, Relaxed);
            self.settle();
            self.rt.snap.store(at <= 0.0, Relaxed);
        }
        let Some(src) = self.decks[d].src.clone() else { return };
        let gen = self.decks[d].gen.fetch_add(1, Relaxed) + 1;
        let info = Arc::new(Info::default());
        *info.base.lock().unwrap() = at;
        self.decks[d].info = Some(info.clone());
        if d != self.active() {
            self.rt.armed.store(false, Relaxed);
        }
        // Drop whatever was queued: a seek or reload should be heard at once.
        *self.rt.decks[d].lock().unwrap() = None;
        if active {
            self.rt.duck.store(false, Relaxed);
        }
        let (rt, live) = (self.rt.clone(), self.decks[d].gen.clone());
        std::thread::Builder::new()
            .name(format!("polycarbonate-decode-{d}"))
            .spawn(move || {
                if let Err(e) = decode(&rt, d, gen, &live, &src, at, &info) {
                    if live.load(Relaxed) == gen {
                        *info.err.lock().unwrap() = Some(e);
                    }
                }
                // A retired thread must not flag EOF: its ring may still be draining.
                if live.load(Relaxed) == gen {
                    info.eof.store(true, Relaxed);
                }
            })
            .ok();
    }

    fn fmt_of(&self, d: usize) -> Option<Fmt> {
        self.decks[d].info.as_ref().and_then(|i| *i.fmt.lock().unwrap())
    }

    fn position(&self, d: usize) -> (f64, Option<f64>) {
        let Some(i) = self.decks[d].info.as_ref() else { return (0.0, None) };
        let rate = i.fmt.lock().unwrap().map(|f| f.rate).unwrap_or(0);
        let base = *i.base.lock().unwrap();
        let pos = if rate > 0 { base + i.played.load(Relaxed) as f64 / rate as f64 } else { base };
        (pos, *i.dur.lock().unwrap())
    }

    fn fail(&mut self, d: usize, msg: String) {
        self.decks[d].want_play = false;
        if d == self.active() {
            self.halt();
        }
        let mut e = ev(d, "error");
        e.msg = Some(msg);
        (self.emit)(e);
    }

    /// Bring the device up for the active deck once its format is known.
    fn try_start(&mut self) {
        let a = self.active();
        if !self.decks[a].want_play || self.rt.playing.load(Relaxed) {
            return;
        }
        let Some(fmt) = self.fmt_of(a) else {
            if self.start_deadline.map(|t| Instant::now() > t).unwrap_or(false) {
                self.start_deadline = None;
                self.fail(a, "the track did not start loading".into());
            }
            return;
        };
        if self.out.is_none() {
            let dev = match &self.device {
                Some(uid) => hal::find_device(uid),
                None => hal::default_output(),
            };
            let Some(dev) = dev else { return self.fail(a, "the output device is not connected".into()) };
            let client = Arc::as_ptr(&self.rt) as *mut c_void;
            match Output::open(dev, self.exclusive, render, client) {
                Ok(o) => self.out = Some(o),
                Err(e) => return self.fail(a, e),
            }
        }
        let out = self.out.as_mut().unwrap();
        // Reconfigure only when something actually differs. Resuming on a
        // device that is already running at the right rate just raises the
        // gain again: no stream restart, so nothing for the DAC to click on.
        if !out.is_running() || out.rate != fmt.rate || out.want_bits != self.want_bits {
            if out.is_running() && f32::from_bits(self.rt.gain.load(Relaxed)) > 0.0 {
                std::thread::sleep(Duration::from_millis(30));
            }
            out.stop();
            out.want_bits = self.want_bits;
            if let Err(e) = out.configure(fmt.rate) {
                return self.fail(a, e);
            }
            self.rt.kind.store(out.kind as u32, Relaxed);
            self.rt.rate.store(out.rate, Relaxed);
            self.rt.gain.store(0, Relaxed);
            if let Err(e) = out.start() {
                return self.fail(a, e);
            }
            // Let the DAC lock onto the new stream on silence before any music.
            std::thread::sleep(Duration::from_millis(150));
        }
        self.rt.drained.store(false, Relaxed);
        self.rt.underrun.store(false, Relaxed);
        self.rt.chained_from.store(NONE, Relaxed);
        self.rt.playing.store(true, Relaxed);
        let info = FormatInfo {
            device: out.name.clone(),
            rate: out.rate,
            source_bits: fmt.bits,
            lossy: fmt.lossy,
            device_bits: out.bits,
            integer: out.kind.is_integer(),
            exclusive: out.exclusive,
            // Untouched samples: exclusive access, matching rate, and a wire
            // depth that holds the source. (Samples travel as Float32 inside
            // the engine, which is exact for sources up to 24 bits.)
            bit_perfect: !fmt.lossy
                && out.exclusive
                && out.rate == fmt.rate
                && fmt.bits <= 24
                && out.bits >= fmt.bits
                && out.kind.exact_bits() >= fmt.bits.min(24),
        };
        let mut e = ev(a, "format");
        e.format = Some(info);
        (self.emit)(e);
        (self.emit)(ev(a, "playing"));
        self.waiting = false;
        self.start_deadline = None;
    }

    fn tick(&mut self) {
        // Decoder/network failures.
        for d in 0..2 {
            let err = self.decks[d].info.as_ref().and_then(|i| i.err.lock().unwrap().take());
            if let Some(e) = err {
                if !self.decks[d].reported_err {
                    self.decks[d].reported_err = true;
                    if d == self.active() || self.decks[d].want_play {
                        self.fail(d, e);
                    }
                }
            }
        }

        // The IOProc rolled straight into the preloaded deck.
        let from = self.rt.chained_from.swap(NONE, Relaxed);
        if from != NONE {
            self.decks[from].want_play = false;
            self.decks[1 - from].want_play = true;
            (self.emit)(ev(from, "ended"));
        }

        // The active deck finished with nothing chained.
        if self.rt.drained.swap(false, Relaxed) && self.rt.playing.load(Relaxed) {
            let a = self.active();
            if self.decks[a].looping && self.decks[a].src.is_some() {
                self.start_decoder(a, 0.0);
            } else {
                self.halt();
                self.decks[a].want_play = false;
                (self.emit)(ev(a, "ended"));
            }
        }

        self.try_start();

        let a = self.active();
        let playing = self.rt.playing.load(Relaxed);

        // Paused or finished for a while: stop holding the device exclusively
        // (and put its sample rate back) so other programs can use it. It is
        // simply reopened on the next play.
        if playing || self.decks[a].want_play || self.out.is_none() {
            self.idle_since = None;
        } else if self.idle_since.get_or_insert_with(Instant::now).elapsed() > IDLE_RELEASE {
            self.close_output();
            self.idle_since = None;
        }

        // Arm the other deck for a gapless handover when it can simply continue
        // on the device as configured.
        if playing {
            let o = 1 - a;
            let ok = match (self.fmt_of(o), self.out.as_ref()) {
                (Some(f), Some(out)) => {
                    f.rate == out.rate && (!out.exclusive || out.bits >= f.bits)
                    // only a fresh, never-rendered stream: a deck that already played out is not "next"
                    && self.decks[o].info.as_ref().map(|i| i.played.load(Relaxed) == 0 && i.err.lock().unwrap().is_none()).unwrap_or(false)
                }
                _ => false,
            };
            if ok != self.rt.armed.load(Relaxed) && from == NONE {
                self.rt.armed.store(ok, Relaxed);
            }
        }

        // Buffering feedback.
        if playing {
            let starved = self.rt.underrun.swap(false, Relaxed);
            let eof = self.decks[a].info.as_ref().map(|i| i.eof.load(Relaxed)).unwrap_or(true);
            if starved && !eof && !self.waiting {
                self.waiting = true;
                (self.emit)(ev(a, "waiting"));
            } else if !starved && self.waiting {
                self.waiting = false;
                (self.emit)(ev(a, "playing"));
            }
        }

        if playing && self.last_time.elapsed() >= Duration::from_millis(200) {
            self.last_time = Instant::now();
            let (pos, dur) = self.position(a);
            let mut e = ev(a, "time");
            e.pos = Some(pos);
            e.dur = dur;
            (self.emit)(e);
        }
    }
}

/// Decoder thread body. Exits as soon as `live` no longer equals `gen`.
fn decode(rt: &Arc<Rt>, d: usize, gen: u64, live: &AtomicU64, src: &Arc<HttpBuf>, at: f64, info: &Arc<Info>) -> Result<(), String> {
    let alive = || live.load(Relaxed) == gen;
    let mss = MediaSourceStream::new(Box::new(src.reader()), Default::default());
    let probed = symphonia::default::get_probe()
        .format(&Hint::new(), mss, &FormatOptions { enable_gapless: true, ..Default::default() }, &MetadataOptions::default())
        .map_err(|e| src.error().unwrap_or_else(|| format!("unrecognized audio ({e})")))?;
    let mut format = probed.format;
    let track = format.tracks().iter().find(|t| t.codec_params.codec != CODEC_TYPE_NULL).ok_or("no audio track")?;
    let track_id = track.id;
    let params = track.codec_params.clone();
    let rate = params.sample_rate.ok_or("unknown sample rate")?;
    let src_ch = params.channels.map(|c| c.count()).unwrap_or(2).max(1);
    // Lossy codecs have no intrinsic depth; they decode to float.
    let lossy = params.bits_per_sample.is_none();
    let bits = params.bits_per_sample.unwrap_or(24);
    let mut decoder = codecs().make(&params, &DecoderOptions::default()).map_err(|e| format!("unsupported codec ({e})"))?;

    if let (Some(n), true) = (params.n_frames, rate > 0) {
        *info.dur.lock().unwrap() = Some(n as f64 / rate as f64);
    }

    let mut base = 0.0;
    if at > 0.0 {
        match format.seek(SeekMode::Accurate, SeekTo::Time { time: Time::from(at), track_id: Some(track_id) }) {
            Ok(to) => {
                base = to.actual_ts as f64 / rate as f64;
                decoder.reset();
            }
            Err(_) => {
                base = 0.0;
            } // unseekable (live transcode): play from the top
        }
    }
    *info.base.lock().unwrap() = base;

    // Install the realtime half. Publishing the format last means "format
    // known" implies "stream is in place".
    let (mut prod, cons) = HeapRb::<f32>::new(rate as usize * RING_CH * RING_SECONDS).split();
    {
        let mut slot = rt.decks[d].lock().unwrap();
        if !alive() {
            return Ok(());
        }
        *slot = Some(Stream { cons, info: info.clone() });
    }
    *info.fmt.lock().unwrap() = Some(Fmt { rate, bits, channels: src_ch as u32, lossy });

    let mut sbuf: Option<SampleBuffer<f32>> = None;
    let mut stereo: Vec<f32> = Vec::new();
    while alive() {
        let packet = match format.next_packet() {
            Ok(p) => p,
            Err(SymError::IoError(e)) if e.kind() == std::io::ErrorKind::UnexpectedEof => break,
            Err(SymError::IoError(e)) if e.kind() == std::io::ErrorKind::Interrupted => return Ok(()),
            Err(SymError::ResetRequired) => break,
            Err(e) => return Err(src.error().unwrap_or_else(|| format!("stream error ({e})"))),
        };
        if packet.track_id() != track_id {
            continue;
        }
        let decoded = match decoder.decode(&packet) {
            Ok(b) => b,
            Err(SymError::DecodeError(_)) => continue, // skip a damaged frame
            Err(e) => return Err(format!("decode error ({e})")),
        };
        let spec = *decoded.spec();
        let nch = spec.channels.count().max(1);
        let need = decoded.capacity() as u64;
        if sbuf.as_ref().map(|b| (b.capacity() as u64) < need * nch as u64).unwrap_or(true) {
            sbuf = Some(SampleBuffer::<f32>::new(need, spec));
        }
        let sb = sbuf.as_mut().unwrap();
        sb.copy_interleaved_ref(decoded);
        let s = sb.samples();
        // Integer PCM -> f32 here is an exact power-of-two scale. Stereo passes
        // through; mono is duplicated; surround keeps its front pair.
        let out: &[f32] = if nch == 2 {
            s
        } else {
            stereo.clear();
            for f in s.chunks_exact(nch) {
                stereo.push(f[0]);
                stereo.push(if nch == 1 { f[0] } else { f[1] });
            }
            &stereo
        };
        let mut off = 0;
        while off < out.len() {
            if !alive() {
                return Ok(());
            }
            let room = prod.vacant_len() & !1; // whole frames only
            if room == 0 {
                std::thread::sleep(Duration::from_millis(4));
                continue;
            }
            let n = room.min(out.len() - off);
            off += prod.push_slice(&out[off..off + n]);
        }
    }
    Ok(())
}
