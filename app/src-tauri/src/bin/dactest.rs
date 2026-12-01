//! Headless check of the native output path.
//!
//!   dactest list
//!   dactest play  <device-name-part> <url> [seconds] [url2]
//!   dactest verify <loopback-device-name-part> <url> [seconds] [url2]
//!
//! `verify` plays into a loopback device (e.g. BlackHole), records what came out
//! of it and compares that sample-for-sample against an independent decode of
//! the same URL(s). With two URLs it also checks the handover is gapless.
#[cfg(not(any(target_os = "macos", target_os = "windows")))]
fn main() {
    eprintln!("macOS and Windows only");
}

// Windows:
//   dactest list
//   dactest silence <device-name-part> [rate] [bits] [shared]   takes the device and runs it on digital silence (no sound)
//   dactest play <device-name-part> <url> [seconds]             audible
#[cfg(target_os = "windows")]
fn main() {
    use polycarbonate_app_lib::native::*;
    use std::time::{Duration, Instant};
    let args: Vec<String> = std::env::args().collect();
    let mode = args.get(1).map(String::as_str).unwrap_or("list");
    if mode == "list" {
        for d in list_outputs() {
            println!(
                "{:<44} depths={:?} rates={:?}{}",
                d.name,
                d.bit_depths,
                d.rates,
                if d.is_default { "  [system default]" } else { "" }
            );
        }
        return;
    }
    let want = args.get(2).expect("device name").to_lowercase();
    let dev = list_outputs().into_iter().find(|d| d.name.to_lowercase().contains(&want)).expect("no such output device");
    println!("device: {} ({})", dev.name, dev.uid);
    if mode == "silence" {
        let rates: Vec<u32> = match args.get(3).and_then(|v| v.parse().ok()) {
            Some(r) => vec![r],
            None => dev.rates.clone(),
        };
        let bits = args.get(4).and_then(|v| v.parse().ok()).unwrap_or(0);
        let shared = args.get(5).is_some_and(|v| v == "shared");
        for r in rates {
            match silence_test(&dev.uid, r, !shared, bits, 600) {
                Ok(s) => println!("  ok   {s}"),
                Err(e) => println!("  FAIL {r} Hz: {e}"),
            }
        }
        return;
    }
    let url = args.get(3).expect("url").clone();
    let secs: f64 = args.get(4).and_then(|s| s.parse().ok()).unwrap_or(6.0);
    let t0 = Instant::now();
    let failed = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
    let f2 = failed.clone();
    let eng = Engine::new(move |e| {
        if e.kind != "time" {
            println!(
                "  [{:6.2}s] deck {} {} {}{}",
                t0.elapsed().as_secs_f64(),
                e.deck,
                e.kind,
                e.msg.clone().unwrap_or_default(),
                e.format.as_ref().map(|f| format!("{:?}", f)).unwrap_or_default()
            );
        }
        if e.kind == "error" {
            f2.store(true, std::sync::atomic::Ordering::Relaxed);
        }
    });
    eng.set_device(Some(dev.uid.clone()), true, 0);
    eng.load(0, url);
    eng.play(0);
    let end = Instant::now() + Duration::from_secs_f64(secs);
    while Instant::now() < end && !failed.load(std::sync::atomic::Ordering::Relaxed) {
        std::thread::sleep(Duration::from_millis(50));
    }
    eng.pause(0);
    std::thread::sleep(Duration::from_millis(200));
    eng.release();
    std::thread::sleep(Duration::from_millis(400));
}

#[cfg(target_os = "macos")]
fn main() {
    use polycarbonate_app_lib::native::*;
    use std::time::{Duration, Instant};
    let args: Vec<String> = std::env::args().collect();
    let mode = args.get(1).map(String::as_str).unwrap_or("list");
    if mode == "list" {
        for d in list_outputs() {
            println!(
                "{:<28} {:<9} ch={} depths={:?} rates={:?}{}",
                d.name,
                d.transport,
                d.channels,
                d.bit_depths,
                d.rates,
                if d.is_default { "  [system default]" } else { "" }
            );
        }
        return;
    }
    let want = args.get(2).expect("device name");
    let url = args.get(3).expect("url").clone();
    let secs: f64 = args.get(4).and_then(|s| s.parse().ok()).unwrap_or(6.0);
    let url2 = args.get(5).cloned();
    let dev = list_outputs().into_iter().find(|d| d.name.to_lowercase().contains(&want.to_lowercase())).expect("no such output device");
    if dev.is_default && mode == "verify" {
        eprintln!("refusing: {} is the system default output", dev.name);
        std::process::exit(2);
    }
    println!("device: {} ({})", dev.name, dev.uid);

    let log = std::sync::Arc::new(std::sync::Mutex::new(Vec::<(f64, Event)>::new()));
    let (l2, t0) = (log.clone(), Instant::now());
    let eng = Engine::new(move |e| {
        if e.kind != "time" {
            println!(
                "  [{:6.2}s] deck {} {} {}{}",
                t0.elapsed().as_secs_f64(),
                e.deck,
                e.kind,
                e.msg.clone().unwrap_or_default(),
                e.format.as_ref().map(|f| format!("{:?}", f)).unwrap_or_default()
            );
        }
        l2.lock().unwrap().push((t0.elapsed().as_secs_f64(), e));
    });
    let bits: u32 = std::env::var("BITS").ok().and_then(|b| b.parse().ok()).unwrap_or(0);
    eng.set_device(Some(dev.uid.clone()), true, bits);
    let cap = if mode == "verify" { Some(Capture::start(find_device(&dev.uid).unwrap()).expect("capture")) } else { None };
    eng.load(0, url.clone());
    eng.play(0);
    if let Some(u2) = &url2 {
        std::thread::sleep(Duration::from_millis(1500));
        eng.load(1, u2.clone());
    }
    let end = Instant::now() + Duration::from_secs_f64(secs);
    let mut chained = false;
    while Instant::now() < end {
        std::thread::sleep(Duration::from_millis(50));
        let ended0 = log.lock().unwrap().iter().any(|(_, e)| e.kind == "ended" && e.deck == 0);
        if ended0 && !chained {
            chained = true;
            if url2.is_some() {
                eng.play(1);
            } else {
                break;
            }
        }
        if log.lock().unwrap().iter().any(|(_, e)| e.kind == "error") {
            break;
        }
    }
    let last = log.lock().unwrap().iter().rev().find(|(_, e)| e.kind == "time").map(|(_, e)| (e.deck, e.pos.unwrap_or(0.0)));
    println!("last position: {:?}", last);
    eng.pause(0);
    eng.pause(1);
    std::thread::sleep(Duration::from_millis(200));
    let got = cap.map(|c| c.stop());
    eng.release();
    std::thread::sleep(Duration::from_millis(600));

    let Some(got) = got else { return };
    // Independent reference: ffmpeg decodes the same URL(s) to raw f32le stereo.
    let mut reference: Vec<f32> = Vec::new();
    for u in std::iter::once(&url).chain(url2.iter()) {
        let out =
            std::process::Command::new("ffmpeg").args(["-v", "error", "-i", u, "-f", "f32le", "-ac", "2", "-"]).output().expect("ffmpeg");
        reference.extend(out.stdout.chunks_exact(4).map(|b| f32::from_le_bytes([b[0], b[1], b[2], b[3]])));
    }
    let first = got.iter().position(|s| *s != 0.0).unwrap_or(0) & !1;
    let rfirst = reference.iter().position(|s| *s != 0.0).unwrap_or(0) & !1;
    // The capture ends in silence from wherever we stopped; compare up to the
    // last sound, less a device buffer of slack.
    let last = got.iter().rposition(|s| *s != 0.0).unwrap_or(0);
    let n = (last.saturating_sub(first)).min(reference.len() - rfirst).saturating_sub(4096);
    let mut bad = 0usize;
    let mut first_bad = None;
    for i in 0..n {
        if got[first + i].to_bits() != reference[rfirst + i].to_bits() {
            bad += 1;
            if first_bad.is_none() {
                first_bad = Some(i);
            }
        }
    }
    println!(
        "captured {} samples, reference {} samples, compared {} ({:.2}s)",
        got.len(),
        reference.len(),
        n,
        n as f64 / 2.0 / log.lock().unwrap().iter().find_map(|(_, e)| e.format.as_ref().map(|f| f.rate)).unwrap_or(1) as f64
    );
    println!("mismatched samples: {}{}", bad, first_bad.map(|i| format!(" (first at sample {i})")).unwrap_or_default());
    println!("{}", if bad == 0 && n > 10_000 { "BIT-EXACT" } else { "NOT bit-exact" });
    if bad != 0 || n <= 10_000 {
        std::process::exit(1);
    }
}
