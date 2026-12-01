//! Windows output: WASAPI, with the device taken in exclusive mode so that
//! samples reach it untouched (no system mixer, no resampling, no volume).
//!
//! The same shape as `hal.rs` on macOS: [`list_outputs`], [`find_device`] and
//! an [`Output`] that is opened, configured for a rate, started and stopped.
//! A started output runs one event-driven render thread, which asks the
//! engine to fill each buffer the device hands over.

use std::ffi::c_void;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering::Relaxed};
use std::sync::{mpsc, Arc};

use windows::core::{GUID, HRESULT, PCWSTR};
use windows::Win32::Devices::FunctionDiscovery::PKEY_Device_FriendlyName;
use windows::Win32::Foundation::{CloseHandle, HANDLE, WAIT_OBJECT_0};
use windows::Win32::Media::Audio::{
    eConsole, eRender, IAudioClient, IAudioRenderClient, IMMDevice, IMMDeviceEnumerator, MMDeviceEnumerator, AUDCLNT_SHAREMODE_EXCLUSIVE,
    AUDCLNT_SHAREMODE_SHARED, AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM, AUDCLNT_STREAMFLAGS_EVENTCALLBACK,
    AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY, DEVICE_STATE_ACTIVE, WAVEFORMATEX, WAVEFORMATEXTENSIBLE, WAVEFORMATEXTENSIBLE_0,
};
use windows::Win32::System::Com::{CoCreateInstance, CoInitializeEx, CoTaskMemFree, CLSCTX_ALL, COINIT_MULTITHREADED, STGM_READ};
use windows::Win32::System::Threading::{
    AvRevertMmThreadCharacteristics, AvSetMmThreadCharacteristicsW, CreateEventW, SetEvent, WaitForSingleObject,
};

pub use crate::pcm::{DeviceInfo, SampleKind};

/// Fills `bytes` of interleaved frames for `channels` channels.
pub type Render = unsafe fn(client: *mut c_void, data: *mut u8, bytes: usize, channels: usize);

const SUBTYPE_PCM: GUID = GUID::from_u128(0x00000001_0000_0010_8000_00aa00389b71);
const SUBTYPE_FLOAT: GUID = GUID::from_u128(0x00000003_0000_0010_8000_00aa00389b71);
const WAVE_FORMAT_EXTENSIBLE: u16 = 0xFFFE;
const AUDCLNT_E_BUFFER_SIZE_NOT_ALIGNED: HRESULT = HRESULT(0x88890019u32 as i32);
const RATES: [u32; 12] = [44100, 48000, 88200, 96000, 176400, 192000, 352800, 384000, 705600, 768000, 32000, 22050];

/// The integer layouts a device may take, widest first: (bits in a sample's
/// container, bits that count, how the engine writes it).
const LAYOUTS: [(u16, u16, SampleKind); 4] =
    [(32, 32, SampleKind::I32), (32, 24, SampleKind::I24High), (24, 24, SampleKind::I24Packed), (16, 16, SampleKind::I16)];

fn com() {
    // Once per thread; a thread that already chose another model keeps it.
    thread_local!(static INIT: () = unsafe { let _ = CoInitializeEx(None, COINIT_MULTITHREADED); });
    INIT.with(|_| {});
}

fn say(what: &str, e: windows::core::Error) -> String {
    format!("{what} failed ({:#010x} {})", e.code().0 as u32, e.message())
}

fn format(rate: u32, container: u16, valid: u16, float: bool) -> WAVEFORMATEXTENSIBLE {
    let align = 2 * container / 8;
    WAVEFORMATEXTENSIBLE {
        Format: WAVEFORMATEX {
            wFormatTag: WAVE_FORMAT_EXTENSIBLE,
            nChannels: 2,
            nSamplesPerSec: rate,
            nAvgBytesPerSec: rate * align as u32,
            nBlockAlign: align,
            wBitsPerSample: container,
            cbSize: 22,
        },
        Samples: WAVEFORMATEXTENSIBLE_0 { wValidBitsPerSample: valid },
        dwChannelMask: 3, // front left, front right
        SubFormat: if float { SUBTYPE_FLOAT } else { SUBTYPE_PCM },
    }
}

fn enumerator() -> Result<IMMDeviceEnumerator, String> {
    com();
    unsafe { CoCreateInstance(&MMDeviceEnumerator, None, CLSCTX_ALL) }.map_err(|e| say("opening the audio system", e))
}

fn id_of(dev: &IMMDevice) -> String {
    unsafe {
        let Ok(p) = dev.GetId() else { return String::new() };
        let s = p.to_string().unwrap_or_default();
        CoTaskMemFree(Some(p.0 as *const c_void));
        s
    }
}

fn name_of(dev: &IMMDevice) -> String {
    unsafe {
        dev.OpenPropertyStore(STGM_READ).and_then(|s| s.GetValue(&PKEY_Device_FriendlyName)).map(|v| v.to_string()).unwrap_or_default()
    }
}

fn devices() -> Vec<IMMDevice> {
    let Ok(en) = enumerator() else { return Vec::new() };
    unsafe {
        let Ok(list) = en.EnumAudioEndpoints(eRender, DEVICE_STATE_ACTIVE) else { return Vec::new() };
        (0..list.GetCount().unwrap_or(0)).filter_map(|i| list.Item(i).ok()).collect()
    }
}

fn device(uid: &str) -> Result<IMMDevice, String> {
    let wide: Vec<u16> = uid.encode_utf16().chain(Some(0)).collect();
    unsafe { enumerator()?.GetDevice(PCWSTR(wide.as_ptr())) }.map_err(|_| "the output device is not connected".to_string())
}

fn client(dev: &IMMDevice) -> Result<IAudioClient, String> {
    unsafe { dev.Activate::<IAudioClient>(CLSCTX_ALL, None) }.map_err(|e| say("opening the device", e))
}

/// Whether the device takes this format when held exclusively.
fn takes(c: &IAudioClient, f: &WAVEFORMATEXTENSIBLE) -> bool {
    unsafe { c.IsFormatSupported(AUDCLNT_SHAREMODE_EXCLUSIVE, f as *const _ as *const WAVEFORMATEX, None) }.is_ok()
}

pub fn default_output() -> Option<String> {
    let en = enumerator().ok()?;
    let dev = unsafe { en.GetDefaultAudioEndpoint(eRender, eConsole) }.ok()?;
    Some(id_of(&dev)).filter(|s| !s.is_empty())
}

/// COM work is done on a thread of its own: callers include the UI thread,
/// which lives in a different COM model.
fn on_thread<T: Send + 'static>(f: impl FnOnce() -> T + Send + 'static) -> Option<T> {
    std::thread::Builder::new().name("polycarbonate-wasapi".into()).spawn(f).ok()?.join().ok()
}

pub fn list_outputs() -> Vec<DeviceInfo> {
    on_thread(|| {
        let default = default_output().unwrap_or_default();
        let mut out = Vec::new();
        for dev in devices() {
            let uid = id_of(&dev);
            let Ok(c) = client(&dev) else { continue };
            let mut rates = Vec::new();
            let mut depths = Vec::new();
            for rate in RATES {
                let mut any = false;
                for (container, valid, _) in LAYOUTS {
                    if takes(&c, &format(rate, container, valid, false)) {
                        any = true;
                        if !depths.contains(&(valid as u32)) {
                            depths.push(valid as u32);
                        }
                    }
                }
                if any {
                    rates.push(rate);
                }
            }
            rates.sort_unstable();
            depths.sort_unstable();
            out.push(DeviceInfo {
                is_default: uid == default,
                uid,
                name: name_of(&dev),
                transport: "WASAPI".into(),
                channels: 2,
                max_bits: depths.last().copied().unwrap_or(0),
                rates,
                bit_depths: depths,
            });
        }
        out
    })
    .unwrap_or_default()
}

pub fn find_device(uid: &str) -> Option<String> {
    device(uid).ok().map(|_| uid.to_string())
}

/// What a running render thread shares with its owner.
struct Shared {
    stop: AtomicBool,
    running: AtomicBool,
    /// Buffers handed to the device so far.
    buffers: AtomicU64,
}

struct Running {
    shared: Arc<Shared>,
    wake: usize, // the render thread's event handle
    thread: Option<std::thread::JoinHandle<()>>,
}

/// An output device opened for playback.
pub struct Output {
    render: Render,
    client: usize,
    fmt: WAVEFORMATEXTENSIBLE,
    live: Option<Running>,
    pub name: String,
    pub uid: String,
    pub rate: u32,
    pub bits: u32, // bits per sample on the wire
    pub exclusive: bool,
    pub kind: SampleKind, // layout of the buffers the render thread fills
    pub want_bits: u32,   // 0 = widest the device offers
}

impl Output {
    /// Open the device `uid`. `render` will be called with `client` from the
    /// render thread once started.
    pub fn open(uid: String, exclusive: bool, render: Render, client: *mut c_void) -> Result<Output, String> {
        let dev = device(&uid)?;
        Ok(Output {
            render,
            client: client as usize,
            fmt: format(44100, 16, 16, false),
            live: None,
            name: name_of(&dev),
            uid,
            rate: 0,
            bits: 0,
            exclusive,
            kind: SampleKind::I16,
            want_bits: 0,
        })
    }

    /// Choose the format for `rate`: held exclusively, the chosen depth if the
    /// device has it at this rate, else the widest integer format it takes.
    /// Shared, Float32 at the track's rate, which Windows converts to whatever
    /// its mixer is running at. Must be called while stopped.
    pub fn configure(&mut self, rate: u32) -> Result<(), String> {
        self.stop();
        let c = client(&device(&self.uid)?)?;
        if self.exclusive {
            let mut order: Vec<(u16, u16, SampleKind)> = LAYOUTS.to_vec();
            order.sort_by_key(|l| l.1 as u32 != self.want_bits); // the asked-for depth first (stable: widest first after it)
            let Some(&(container, valid, kind)) =
                order.iter().find(|&&(container, valid, _)| takes(&c, &format(rate, container, valid, false)))
            else {
                return Err(format!("{} does not support {} Hz", self.name, rate));
            };
            self.fmt = format(rate, container, valid, false);
            self.kind = kind;
            self.bits = valid as u32;
        } else {
            self.fmt = format(rate, 32, 32, true);
            self.kind = SampleKind::F32;
            self.bits = 32;
        }
        self.rate = rate;
        Ok(())
    }

    pub fn start(&mut self) -> Result<(), String> {
        if self.is_running() {
            return Ok(());
        }
        self.stop();
        let shared = Arc::new(Shared { stop: AtomicBool::new(false), running: AtomicBool::new(false), buffers: AtomicU64::new(0) });
        let (ready, started) = mpsc::channel::<Result<usize, String>>();
        let (uid, fmt, exclusive, render, client_ptr, sh) =
            (self.uid.clone(), self.fmt, self.exclusive, self.render, self.client, shared.clone());
        let thread = std::thread::Builder::new()
            .name("polycarbonate-render".into())
            .spawn(move || render_thread(uid, fmt, exclusive, render, client_ptr, sh, ready))
            .map_err(|e| format!("could not start the audio thread: {e}"))?;
        match started.recv() {
            Ok(Ok(wake)) => {
                self.live = Some(Running { shared, wake, thread: Some(thread) });
                Ok(())
            }
            Ok(Err(e)) => {
                let _ = thread.join();
                Err(e)
            }
            Err(_) => {
                let _ = thread.join();
                Err("the audio thread stopped before it started".into())
            }
        }
    }

    pub fn stop(&mut self) {
        if let Some(mut live) = self.live.take() {
            live.shared.stop.store(true, Relaxed);
            unsafe {
                let _ = SetEvent(HANDLE(live.wake as *mut c_void));
            }
            if let Some(t) = live.thread.take() {
                let _ = t.join();
            }
        }
    }

    /// False once stopped, and also if the device went away under the stream.
    pub fn is_running(&self) -> bool {
        self.live.as_ref().is_some_and(|l| l.shared.running.load(Relaxed))
    }

    pub fn buffers(&self) -> u64 {
        self.live.as_ref().map_or(0, |l| l.shared.buffers.load(Relaxed))
    }
}

impl Drop for Output {
    fn drop(&mut self) {
        // Releasing the stream is what gives an exclusively held device back.
        self.stop();
    }
}

/// Opens the stream and feeds it until told to stop. Reports the handle of
/// its wake-up event once the stream is running (or why it could not start).
fn render_thread(
    uid: String,
    fmt: WAVEFORMATEXTENSIBLE,
    exclusive: bool,
    render: Render,
    client_ptr: usize,
    shared: Arc<Shared>,
    ready: mpsc::Sender<Result<usize, String>>,
) {
    com();
    let wf = &fmt as *const _ as *const WAVEFORMATEX;
    let block = fmt.Format.nBlockAlign as usize;
    let rate = fmt.Format.nSamplesPerSec;
    let setup = (|| -> Result<(IAudioClient, IAudioRenderClient, HANDLE, u32), String> {
        unsafe {
            let dev = device(&uid)?;
            let mut c = client(&dev)?;
            let mut period = 0i64;
            c.GetDevicePeriod(Some(&mut period), None).map_err(|e| say("asking the device's period", e))?;
            if exclusive {
                let flags = AUDCLNT_STREAMFLAGS_EVENTCALLBACK;
                if let Err(e) = c.Initialize(AUDCLNT_SHAREMODE_EXCLUSIVE, flags, period, period, wf, None) {
                    if e.code() != AUDCLNT_E_BUFFER_SIZE_NOT_ALIGNED {
                        return Err(match e.code().0 as u32 {
                            0x8889000A => "the device is in use by another program".to_string(),
                            0x8889000E => "exclusive access to the device is switched off in Windows' sound settings".to_string(),
                            _ => say("taking the device", e),
                        });
                    }
                    // The device wants a whole number of its own frames: ask
                    // how many, and open again for exactly that long.
                    let frames = c.GetBufferSize().map_err(|e| say("sizing the buffer", e))?;
                    period = (10_000_000.0 * frames as f64 / rate as f64 + 0.5) as i64;
                    c = client(&dev)?;
                    c.Initialize(AUDCLNT_SHAREMODE_EXCLUSIVE, flags, period, period, wf, None).map_err(|e| say("taking the device", e))?;
                }
            } else {
                let flags =
                    AUDCLNT_STREAMFLAGS_EVENTCALLBACK | AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM | AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY;
                c.Initialize(AUDCLNT_SHAREMODE_SHARED, flags, period.max(200_000), 0, wf, None)
                    .map_err(|e| say("opening the device", e))?;
            }
            let event = CreateEventW(None, false, false, PCWSTR::null()).map_err(|e| say("making the wake-up event", e))?;
            c.SetEventHandle(event).map_err(|e| say("arming the device", e))?;
            let frames = c.GetBufferSize().map_err(|e| say("sizing the buffer", e))?;
            let rc: IAudioRenderClient = c.GetService().map_err(|e| say("opening the stream", e))?;
            // Start on a buffer of silence, so the device has something in hand.
            let p = rc.GetBuffer(frames).map_err(|e| say("the first buffer", e))?;
            std::ptr::write_bytes(p, 0, frames as usize * block);
            rc.ReleaseBuffer(frames, 0).map_err(|e| say("the first buffer", e))?;
            c.Start().map_err(|e| say("starting the device", e))?;
            Ok((c, rc, event, frames))
        }
    })();
    let (c, rc, event, frames) = match setup {
        Ok(v) => v,
        Err(e) => {
            let _ = ready.send(Err(e));
            return;
        }
    };
    shared.running.store(true, Relaxed);
    let _ = ready.send(Ok(event.0 as usize));
    unsafe {
        let mut task = 0u32;
        let mm = AvSetMmThreadCharacteristicsW(windows::core::w!("Pro Audio"), &mut task).ok();
        let mut quiet = 0;
        while !shared.stop.load(Relaxed) {
            if WaitForSingleObject(event, 500) != WAIT_OBJECT_0 {
                quiet += 1;
                if quiet > 6 {
                    break;
                } // the device has stopped asking: it is gone
                continue;
            }
            quiet = 0;
            if shared.stop.load(Relaxed) {
                break;
            }
            // Exclusive: the whole buffer each time. Shared: whatever has been played out of it.
            let want = if exclusive {
                frames
            } else {
                match c.GetCurrentPadding() {
                    Ok(p) => frames.saturating_sub(p),
                    Err(_) => break,
                }
            };
            if want == 0 {
                continue;
            }
            let Ok(p) = rc.GetBuffer(want) else { break };
            render(client_ptr as *mut c_void, p, want as usize * block, 2);
            if rc.ReleaseBuffer(want, 0).is_err() {
                break;
            }
            shared.buffers.fetch_add(1, Relaxed);
        }
        let _ = c.Stop();
        if let Some(h) = mm {
            let _ = AvRevertMmThreadCharacteristics(h);
        }
        shared.running.store(false, Relaxed);
        drop(rc);
        drop(c);
        let _ = CloseHandle(event);
    }
}

/// Opens a device the way playback would and runs it on digital silence for
/// a moment: proves the device can be taken, at what format, and that it
/// keeps asking for audio, without making a sound. For `dactest`.
pub fn silence_test(uid: &str, rate: u32, exclusive: bool, bits: u32, millis: u64) -> Result<String, String> {
    unsafe fn nothing(_: *mut c_void, data: *mut u8, bytes: usize, _: usize) {
        std::ptr::write_bytes(data, 0, bytes);
    }
    let uid = uid.to_string();
    on_thread(move || {
        let mut out = Output::open(uid, exclusive, nothing, std::ptr::null_mut())?;
        out.want_bits = bits;
        out.configure(rate)?;
        out.start()?;
        std::thread::sleep(std::time::Duration::from_millis(millis));
        let (n, alive) = (out.buffers(), out.is_running());
        out.stop();
        Ok(format!(
            "{} Hz, {}-bit {:?}, {}: {} buffers in {} ms{}",
            out.rate,
            out.bits,
            out.kind,
            if exclusive { "exclusive" } else { "shared" },
            n,
            millis,
            if alive { "" } else { " (the stream died)" }
        ))
    })
    .unwrap_or_else(|| Err("the test thread failed".into()))
}
