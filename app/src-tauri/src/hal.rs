//! Minimal CoreAudio HAL bindings: just what a bit-perfect output needs.
//!
//! Hand-declared rather than generated so the build needs no bindgen/libclang.
//! "Bit-perfect" here means: the device is taken exclusively (hog mode), its
//! sample rate is switched to the track's, its physical format is set to the
//! widest integer format it offers, and samples are handed over untouched.
//! The HAL's own Float32 hop is lossless for sources up to 24 bits.
#![allow(non_upper_case_globals, non_snake_case, dead_code)]

use std::ffi::c_void;
use std::time::{Duration, Instant};

pub type OSStatus = i32;
pub type AudioObjectID = u32;

const fn fourcc(s: &[u8; 4]) -> u32 {
    ((s[0] as u32) << 24) | ((s[1] as u32) << 16) | ((s[2] as u32) << 8) | (s[3] as u32)
}

const kAudioObjectSystemObject: AudioObjectID = 1;
const kScopeGlobal: u32 = fourcc(b"glob");
const kScopeOutput: u32 = fourcc(b"outp");
const kScopeInput: u32 = fourcc(b"inpt");
const kElementMain: u32 = 0;

const kHardwareDevices: u32 = fourcc(b"dev#");
const kHardwareDefaultOutput: u32 = fourcc(b"dOut");
const kDeviceUID: u32 = fourcc(b"uid ");
const kObjectName: u32 = fourcc(b"lnam");
const kDeviceTransport: u32 = fourcc(b"tran");
const kDeviceStreamConfiguration: u32 = fourcc(b"slay");
const kDeviceNominalRate: u32 = fourcc(b"nsrt");
const kDeviceAvailableRates: u32 = fourcc(b"nsr#");
const kDeviceHogMode: u32 = fourcc(b"oink");
const kDeviceStreams: u32 = fourcc(b"stm#");
const kStreamPhysicalFormat: u32 = fourcc(b"pft ");
const kStreamAvailablePhysicalFormats: u32 = fourcc(b"pfta");
const kStreamVirtualFormat: u32 = fourcc(b"sfmt");

const kFormatLinearPCM: u32 = fourcc(b"lpcm");
const kFlagIsFloat: u32 = 1;
const kFlagIsBigEndian: u32 = 2;
const kFlagIsSignedInteger: u32 = 4;
const kFlagIsAlignedHigh: u32 = 16;

pub use crate::pcm::{DeviceInfo, SampleKind};

fn kind_of(f: &Asbd) -> Result<SampleKind, String> {
    if f.format_id != kFormatLinearPCM || f.channels == 0 {
        return Err("device stream is not PCM".into());
    }
    if f.flags & kFlagIsBigEndian != 0 {
        return Err("big-endian device streams are not supported".into());
    }
    let bytes = f.bytes_per_frame / f.channels;
    if f.flags & kFlagIsFloat != 0 {
        return if f.bits == 32 { Ok(SampleKind::F32) } else { Err("unsupported float stream".into()) };
    }
    match (bytes, f.bits) {
        (2, 16) => Ok(SampleKind::I16),
        (3, 24) => Ok(SampleKind::I24Packed),
        (4, 32) => Ok(SampleKind::I32),
        (4, 24) => Ok(if f.flags & kFlagIsAlignedHigh != 0 { SampleKind::I24High } else { SampleKind::I24Low }),
        _ => Err(format!("unsupported device stream ({} bits in {} bytes)", f.bits, bytes)),
    }
}

#[repr(C)]
#[derive(Clone, Copy)]
pub struct Address {
    selector: u32,
    scope: u32,
    element: u32,
}

#[repr(C)]
#[derive(Clone, Copy, Debug, Default)]
pub struct Asbd {
    pub sample_rate: f64,
    pub format_id: u32,
    pub flags: u32,
    pub bytes_per_packet: u32,
    pub frames_per_packet: u32,
    pub bytes_per_frame: u32,
    pub channels: u32,
    pub bits: u32,
    reserved: u32,
}

#[repr(C)]
#[derive(Clone, Copy, Default)]
struct RangedAsbd {
    format: Asbd,
    min_rate: f64,
    max_rate: f64,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct ValueRange {
    min: f64,
    max: f64,
}

#[repr(C)]
pub struct AudioBuffer {
    pub channels: u32,
    pub byte_size: u32,
    pub data: *mut c_void,
}

#[repr(C)]
pub struct AudioBufferList {
    pub count: u32,
    pub buffers: [AudioBuffer; 1], // variable length
}

pub type IOProc = unsafe extern "C" fn(
    device: AudioObjectID,
    now: *const c_void,
    input: *const AudioBufferList,
    input_time: *const c_void,
    output: *mut AudioBufferList,
    output_time: *const c_void,
    client: *mut c_void,
) -> OSStatus;
type IOProcID = *mut c_void;

#[link(name = "CoreAudio", kind = "framework")]
extern "C" {
    fn AudioObjectGetPropertyDataSize(id: AudioObjectID, addr: *const Address, qsize: u32, q: *const c_void, size: *mut u32) -> OSStatus;
    fn AudioObjectGetPropertyData(
        id: AudioObjectID,
        addr: *const Address,
        qsize: u32,
        q: *const c_void,
        size: *mut u32,
        data: *mut c_void,
    ) -> OSStatus;
    fn AudioObjectSetPropertyData(
        id: AudioObjectID,
        addr: *const Address,
        qsize: u32,
        q: *const c_void,
        size: u32,
        data: *const c_void,
    ) -> OSStatus;
    fn AudioDeviceCreateIOProcID(dev: AudioObjectID, proc_: IOProc, client: *mut c_void, out: *mut IOProcID) -> OSStatus;
    fn AudioDeviceDestroyIOProcID(dev: AudioObjectID, id: IOProcID) -> OSStatus;
    fn AudioDeviceStart(dev: AudioObjectID, id: IOProcID) -> OSStatus;
    fn AudioDeviceStop(dev: AudioObjectID, id: IOProcID) -> OSStatus;
}

#[link(name = "CoreFoundation", kind = "framework")]
extern "C" {
    fn CFStringGetCString(s: *const c_void, buf: *mut u8, size: isize, encoding: u32) -> u8;
    fn CFRelease(obj: *const c_void);
}
const kCFStringEncodingUTF8: u32 = 0x0800_0100;

fn addr(selector: u32, scope: u32) -> Address {
    Address { selector, scope, element: kElementMain }
}

fn err(what: &str, st: OSStatus) -> String {
    let b = (st as u32).to_be_bytes();
    if b.iter().all(|c| c.is_ascii_graphic() || *c == b' ') {
        format!("{what}: '{}'", String::from_utf8_lossy(&b))
    } else {
        format!("{what}: {st}")
    }
}

fn get<T: Copy>(id: AudioObjectID, selector: u32, scope: u32, init: T) -> Result<T, String> {
    let a = addr(selector, scope);
    let mut v = init;
    let mut size = std::mem::size_of::<T>() as u32;
    let st = unsafe { AudioObjectGetPropertyData(id, &a, 0, std::ptr::null(), &mut size, &mut v as *mut T as *mut c_void) };
    if st != 0 {
        Err(err("get property", st))
    } else {
        Ok(v)
    }
}

fn set<T: Copy>(id: AudioObjectID, selector: u32, scope: u32, v: T) -> Result<(), String> {
    let a = addr(selector, scope);
    let st = unsafe {
        AudioObjectSetPropertyData(id, &a, 0, std::ptr::null(), std::mem::size_of::<T>() as u32, &v as *const T as *const c_void)
    };
    if st != 0 {
        Err(err("set property", st))
    } else {
        Ok(())
    }
}

fn get_vec<T: Copy>(id: AudioObjectID, selector: u32, scope: u32, zero: T) -> Result<Vec<T>, String> {
    let a = addr(selector, scope);
    let mut size = 0u32;
    let st = unsafe { AudioObjectGetPropertyDataSize(id, &a, 0, std::ptr::null(), &mut size) };
    if st != 0 {
        return Err(err("property size", st));
    }
    let n = size as usize / std::mem::size_of::<T>();
    let mut v = vec![zero; n];
    if n == 0 {
        return Ok(v);
    }
    let st = unsafe { AudioObjectGetPropertyData(id, &a, 0, std::ptr::null(), &mut size, v.as_mut_ptr() as *mut c_void) };
    if st != 0 {
        return Err(err("get property", st));
    }
    v.truncate(size as usize / std::mem::size_of::<T>());
    Ok(v)
}

fn get_string(id: AudioObjectID, selector: u32) -> String {
    let Ok(cf) = get::<*const c_void>(id, selector, kScopeGlobal, std::ptr::null()) else { return String::new() };
    if cf.is_null() {
        return String::new();
    }
    let mut buf = [0u8; 512];
    let ok = unsafe { CFStringGetCString(cf, buf.as_mut_ptr(), buf.len() as isize, kCFStringEncodingUTF8) };
    unsafe { CFRelease(cf) };
    if ok == 0 {
        return String::new();
    }
    let end = buf.iter().position(|c| *c == 0).unwrap_or(0);
    String::from_utf8_lossy(&buf[..end]).into_owned()
}

/// Channels the device exposes in a scope (sum over its streams).
fn channel_count(id: AudioObjectID, scope: u32) -> u32 {
    let a = addr(kDeviceStreamConfiguration, scope);
    let mut size = 0u32;
    if unsafe { AudioObjectGetPropertyDataSize(id, &a, 0, std::ptr::null(), &mut size) } != 0 || size < 8 {
        return 0;
    }
    // u64 backing keeps the AudioBufferList aligned.
    let mut raw = vec![0u64; (size as usize + 7) / 8];
    if unsafe { AudioObjectGetPropertyData(id, &a, 0, std::ptr::null(), &mut size, raw.as_mut_ptr() as *mut c_void) } != 0 {
        return 0;
    }
    let abl = raw.as_ptr() as *const AudioBufferList;
    let n = unsafe { (*abl).count } as usize;
    let bufs = unsafe { std::slice::from_raw_parts((*abl).buffers.as_ptr(), n) };
    bufs.iter().map(|b| b.channels).sum()
}

fn rates_of(id: AudioObjectID) -> Vec<u32> {
    const COMMON: [u32; 14] = [8000, 11025, 16000, 22050, 32000, 44100, 48000, 88200, 96000, 176400, 192000, 352800, 384000, 705600];
    let mut out = Vec::new();
    if let Ok(ranges) = get_vec(id, kDeviceAvailableRates, kScopeOutput, ValueRange { min: 0.0, max: 0.0 }) {
        for r in &ranges {
            if (r.min - r.max).abs() < 0.5 {
                out.push(r.min.round() as u32);
            } else {
                out.extend(COMMON.iter().chain([768000u32].iter()).filter(|c| (**c as f64) >= r.min && (**c as f64) <= r.max));
            }
        }
    }
    out.sort_unstable();
    out.dedup();
    out
}

fn first_output_stream(id: AudioObjectID) -> Result<AudioObjectID, String> {
    get_vec(id, kDeviceStreams, kScopeOutput, 0u32)?.first().copied().ok_or_else(|| "device has no output stream".into())
}

fn integer_formats(stream: AudioObjectID) -> Vec<RangedAsbd> {
    get_vec(stream, kStreamAvailablePhysicalFormats, kScopeGlobal, RangedAsbd::default())
        .unwrap_or_default()
        .into_iter()
        .filter(|f| {
            f.format.format_id == kFormatLinearPCM && f.format.flags & kFlagIsFloat == 0 && f.format.flags & kFlagIsSignedInteger != 0
        })
        .collect()
}

pub fn default_output() -> Option<AudioObjectID> {
    get(kAudioObjectSystemObject, kHardwareDefaultOutput, kScopeGlobal, 0u32).ok().filter(|d| *d != 0)
}

pub fn list_outputs() -> Vec<DeviceInfo> {
    let def = default_output();
    let ids = get_vec(kAudioObjectSystemObject, kHardwareDevices, kScopeGlobal, 0u32).unwrap_or_default();
    let mut out = Vec::new();
    for id in ids {
        let channels = channel_count(id, kScopeOutput);
        if channels == 0 {
            continue;
        }
        let tr = get(id, kDeviceTransport, kScopeGlobal, 0u32).unwrap_or(0);
        let transport = match &tr.to_be_bytes() {
            b"usb " => "USB",
            b"bltn" => "Built-in",
            b"virt" => "Virtual",
            b"blue" | b"blea" => "Bluetooth",
            b"hdmi" => "HDMI",
            b"dprt" => "DisplayPort",
            b"airp" => "AirPlay",
            b"thun" => "Thunderbolt",
            b"grup" => "Aggregate",
            _ => "Other",
        };
        let mut bit_depths: Vec<u32> =
            first_output_stream(id).map(|s| integer_formats(s).iter().map(|f| f.format.bits).collect()).unwrap_or_default();
        bit_depths.sort_unstable();
        bit_depths.dedup();
        let max_bits = bit_depths.last().copied().unwrap_or(0);
        out.push(DeviceInfo {
            uid: get_string(id, kDeviceUID),
            name: get_string(id, kObjectName),
            transport: transport.into(),
            channels,
            rates: rates_of(id),
            max_bits,
            bit_depths,
            is_default: Some(id) == def,
        });
    }
    out
}

pub fn find_device(uid: &str) -> Option<AudioObjectID> {
    get_vec(kAudioObjectSystemObject, kHardwareDevices, kScopeGlobal, 0u32)
        .unwrap_or_default()
        .into_iter()
        .find(|id| channel_count(*id, kScopeOutput) > 0 && get_string(*id, kDeviceUID) == uid)
}

fn wait_until(ms: u64, mut ok: impl FnMut() -> bool) -> bool {
    let t = Instant::now();
    loop {
        if ok() {
            return true;
        }
        if t.elapsed() > Duration::from_millis(ms) {
            return false;
        }
        std::thread::sleep(Duration::from_millis(20));
    }
}

/// An output device opened for playback, with an IOProc installed.
pub struct Output {
    dev: AudioObjectID,
    stream: AudioObjectID,
    proc_id: IOProcID,
    running: bool,
    hogged: bool,
    prev_rate: f64,
    prev_format: Option<Asbd>,
    pub name: String,
    pub uid: String,
    pub rate: u32,
    pub bits: u32,     // physical (wire) bit depth
    pub channels: u32, // channels in the first output stream
    pub exclusive: bool,
    pub kind: SampleKind, // layout of the IOProc's buffers
    pub want_bits: u32,   // 0 = widest the device offers
}

// Only ever touched from the engine's control thread.
unsafe impl Send for Output {}

impl Output {
    /// Open `dev`, optionally taking it exclusively, and install `proc_`.
    pub fn open(dev: AudioObjectID, exclusive: bool, proc_: IOProc, client: *mut c_void) -> Result<Output, String> {
        let stream = first_output_stream(dev)?;
        let prev_rate = get(dev, kDeviceNominalRate, kScopeGlobal, 0f64)?;
        let prev_format = get(stream, kStreamPhysicalFormat, kScopeGlobal, Asbd::default()).ok();
        let mut hogged = false;
        if exclusive {
            let me = std::process::id() as i32;
            let owner = get(dev, kDeviceHogMode, kScopeGlobal, -1i32).unwrap_or(-1);
            if owner != -1 && owner != me {
                return Err(format!("device is held exclusively by another program (pid {owner})"));
            }
            if owner != me {
                set(dev, kDeviceHogMode, kScopeGlobal, me).map_err(|e| format!("exclusive access refused ({e})"))?;
            }
            hogged = true;
        }
        let mut proc_id: IOProcID = std::ptr::null_mut();
        let st = unsafe { AudioDeviceCreateIOProcID(dev, proc_, client, &mut proc_id) };
        if st != 0 {
            if hogged {
                let _ = set(dev, kDeviceHogMode, kScopeGlobal, -1i32);
            }
            return Err(err("install IOProc", st));
        }
        let mut out = Output {
            dev,
            stream,
            proc_id,
            running: false,
            hogged,
            prev_rate,
            prev_format,
            name: get_string(dev, kObjectName),
            uid: get_string(dev, kDeviceUID),
            rate: prev_rate.round() as u32,
            bits: 0,
            channels: 2,
            exclusive,
            kind: SampleKind::F32,
            want_bits: 0,
        };
        out.refresh();
        Ok(out)
    }

    fn refresh(&mut self) {
        if let Ok(r) = get(self.dev, kDeviceNominalRate, kScopeGlobal, 0f64) {
            self.rate = r.round() as u32;
        }
        if let Ok(f) = get(self.stream, kStreamPhysicalFormat, kScopeGlobal, Asbd::default()) {
            self.bits = f.bits;
            self.channels = f.channels.max(1);
        }
    }

    pub fn supports(&self, rate: u32) -> bool {
        rates_of(self.dev).contains(&rate)
    }

    /// Switch the device to `rate` and (when exclusive) its widest integer
    /// wire format. Must be called while stopped.
    pub fn configure(&mut self, rate: u32) -> Result<(), String> {
        if !self.supports(rate) {
            return Err(format!("{} does not support {} Hz", self.name, rate));
        }
        let want = rate as f64;
        let cur = get(self.dev, kDeviceNominalRate, kScopeGlobal, 0f64)?;
        if (cur - want).abs() > 0.5 {
            set(self.dev, kDeviceNominalRate, kScopeGlobal, want)?;
            let dev = self.dev;
            if !wait_until(4000, || get(dev, kDeviceNominalRate, kScopeGlobal, 0f64).map(|r| (r - want).abs() < 0.5).unwrap_or(false)) {
                return Err(format!("{} did not switch to {} Hz", self.name, rate));
            }
        }
        if self.exclusive {
            // Widest integer format the stream offers at this rate (same channel
            // count as now), so any source depth up to it passes unaltered.
            let cur_ch = get(self.stream, kStreamPhysicalFormat, kScopeGlobal, Asbd::default()).map(|f| f.channels).unwrap_or(2);
            let fits: Vec<RangedAsbd> = integer_formats(self.stream)
                .into_iter()
                .filter(|f| f.format.channels == cur_ch && want >= f.min_rate - 0.5 && want <= f.max_rate + 0.5)
                .collect();
            // The chosen depth if the device has it at this rate, else the widest.
            let best = fits
                .iter()
                .find(|f| self.want_bits != 0 && f.format.bits == self.want_bits)
                .copied()
                .or_else(|| fits.iter().max_by_key(|f| f.format.bits).copied());
            if let Some(f) = best {
                let mut target = f.format;
                target.sample_rate = want;
                let stream = self.stream;
                let cur = get(stream, kStreamPhysicalFormat, kScopeGlobal, Asbd::default())?;
                if cur.bits != target.bits || (cur.sample_rate - want).abs() > 0.5 || cur.flags != target.flags {
                    set(stream, kStreamPhysicalFormat, kScopeGlobal, target)?;
                    wait_until(3000, || {
                        get(stream, kStreamPhysicalFormat, kScopeGlobal, Asbd::default())
                            .map(|c| c.bits == target.bits && (c.sample_rate - want).abs() < 0.5)
                            .unwrap_or(false)
                    });
                }
            }
        }
        // What the IOProc will be writing: Float32 on a mixable stream, or the
        // integer wire format itself once the device is ours alone.
        let v = get(self.stream, kStreamVirtualFormat, kScopeGlobal, Asbd::default())?;
        self.kind = kind_of(&v)?;
        self.refresh();
        if self.rate != rate {
            return Err(format!("{} is at {} Hz, wanted {}", self.name, self.rate, rate));
        }
        Ok(())
    }

    pub fn start(&mut self) -> Result<(), String> {
        if self.running {
            return Ok(());
        }
        let st = unsafe { AudioDeviceStart(self.dev, self.proc_id) };
        if st != 0 {
            return Err(err("start device", st));
        }
        self.running = true;
        Ok(())
    }

    pub fn stop(&mut self) {
        if self.running {
            unsafe { AudioDeviceStop(self.dev, self.proc_id) };
            self.running = false;
        }
    }

    pub fn is_running(&self) -> bool {
        self.running
    }
}

impl Drop for Output {
    fn drop(&mut self) {
        self.stop();
        unsafe { AudioDeviceDestroyIOProcID(self.dev, self.proc_id) };
        // Hand the device back the way we found it.
        if self.exclusive {
            if let Some(f) = self.prev_format {
                let _ = set(self.stream, kStreamPhysicalFormat, kScopeGlobal, f);
            }
        }
        let _ = set(self.dev, kDeviceNominalRate, kScopeGlobal, self.prev_rate);
        if self.hogged {
            let _ = set(self.dev, kDeviceHogMode, kScopeGlobal, -1i32);
        }
    }
}

/// Records a device's input side (used by the loopback self-test).
pub struct Capture {
    dev: AudioObjectID,
    proc_id: IOProcID,
    pub samples: Box<std::sync::Mutex<Vec<f32>>>,
}

unsafe extern "C" fn capture_proc(
    _d: AudioObjectID,
    _n: *const c_void,
    input: *const AudioBufferList,
    _it: *const c_void,
    _o: *mut AudioBufferList,
    _ot: *const c_void,
    client: *mut c_void,
) -> OSStatus {
    let sink = &*(client as *const std::sync::Mutex<Vec<f32>>);
    if input.is_null() || (*input).count == 0 {
        return 0;
    }
    let b = &(*input).buffers[0];
    if b.data.is_null() {
        return 0;
    }
    let s = std::slice::from_raw_parts(b.data as *const f32, b.byte_size as usize / 4);
    if let Ok(mut v) = sink.lock() {
        v.extend_from_slice(s);
    }
    0
}

impl Capture {
    pub fn start(dev: AudioObjectID) -> Result<Capture, String> {
        if channel_count(dev, kScopeInput) == 0 {
            return Err("device has no input".into());
        }
        let samples = Box::new(std::sync::Mutex::new(Vec::new()));
        let mut proc_id: IOProcID = std::ptr::null_mut();
        let client = &*samples as *const std::sync::Mutex<Vec<f32>> as *mut c_void;
        let st = unsafe { AudioDeviceCreateIOProcID(dev, capture_proc, client, &mut proc_id) };
        if st != 0 {
            return Err(err("install capture IOProc", st));
        }
        let st = unsafe { AudioDeviceStart(dev, proc_id) };
        if st != 0 {
            return Err(err("start capture", st));
        }
        Ok(Capture { dev, proc_id, samples })
    }
    pub fn stop(self) -> Vec<f32> {
        unsafe {
            AudioDeviceStop(self.dev, self.proc_id);
            AudioDeviceDestroyIOProcID(self.dev, self.proc_id);
        }
        std::mem::take(&mut *self.samples.lock().unwrap())
    }
}
