//! Command-line check of the CD path, without the app around it.
//!
//!   riptest list
//!   riptest toc <drive>
//!   riptest eject <drive>
//!   riptest dump <drive> <first sector> <sectors> <sectors per read> <file>
//!   riptest rip <drive> <out dir> [--offset N] [--tracks 1,2,5] [--flac fast|standard|high]
//!   riptest encode <raw audio file> [out dir]
//!
//! `<drive>` is an id from `list` (`E:`, `/dev/sr0`, `/dev/rdisk4`) or
//! `image:<file>` for a disc image.

use std::sync::atomic::AtomicBool;

use cdrip::{ar, drive, rip};

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let fail = |m: String| -> ! {
        eprintln!("{m}");
        std::process::exit(1)
    };
    match args.first().map(String::as_str) {
        Some("list") => {
            for d in drive::list() {
                println!("{:<14} {:<28} {}", d.id, d.name(), if d.disc { "disc" } else { "empty" });
            }
        }
        Some("eject") if args.len() >= 2 => {
            let mut d = drive::open(&args[1]).unwrap_or_else(|e| fail(format!("open: {e}")));
            match d.eject() {
                Ok(()) => println!("ejected"),
                Err(e) => fail(format!("eject: {e}")),
            }
        }
        Some("toc") if args.len() >= 2 => {
            let mut d = drive::open(&args[1]).unwrap_or_else(|e| fail(format!("open: {e}")));
            let toc = d.toc().unwrap_or_else(|e| fail(format!("toc: {e}")));
            for t in &toc.tracks {
                println!("{:>2} {:>7} {:>7} {}", t.n, t.lba, t.sectors, if t.audio { "audio" } else { "data" });
            }
            println!("leadout {}", toc.leadout);
            println!("musicbrainz {}", toc.mb_toc());
            println!("accuraterip {}", ar::disc_id_string(&toc));
            println!("{}", ar::url(&toc));
        }
        // Raw sectors to a file, `chunk` at a time (to see whether a drive
        // returns the same audio however it is asked).
        Some("dump") if args.len() >= 6 => {
            let mut d = drive::open(&args[1]).unwrap_or_else(|e| fail(format!("open: {e}")));
            let (lba, count, chunk): (i32, i32, i32) = (args[2].parse().unwrap(), args[3].parse().unwrap(), args[4].parse().unwrap());
            let mut out = vec![0u8; count as usize * cdrip::SECTOR_BYTES];
            let mut at = 0;
            while at < count {
                let n = chunk.min(count - at);
                d.read(lba + at, n as usize, &mut out[at as usize * cdrip::SECTOR_BYTES..][..n as usize * cdrip::SECTOR_BYTES])
                    .unwrap_or_else(|e| fail(format!("read {}: {e}", lba + at)));
                at += n;
            }
            std::fs::write(&args[5], out).unwrap_or_else(|e| fail(e.to_string()));
        }
        // Encode a raw CD-audio file at every compression level: size and time.
        Some("encode") if args.len() >= 2 => {
            let pcm = std::fs::read(&args[1]).unwrap_or_else(|e| fail(e.to_string()));
            let pcm = &pcm[..pcm.len() / 4 * 4];
            for level in ["fast", "standard", "high"] {
                let t = std::time::Instant::now();
                let out = cdrip::flac::encode(pcm, &[], cdrip::flac::Compression::parse(level), 0).unwrap_or_else(|e| fail(e));
                let secs = t.elapsed().as_secs_f64();
                println!(
                    "{level:<9} {:>10} bytes  {:>5.1}%  {secs:>6.2}s  {:>5.0}x",
                    out.len(),
                    100.0 * out.len() as f64 / pcm.len() as f64,
                    pcm.len() as f64 / 176400.0 / secs
                );
                if let Some(dir) = args.get(2) {
                    std::fs::write(format!("{dir}/{level}.flac"), out).unwrap_or_else(|e| fail(e.to_string()));
                }
            }
        }
        Some("rip") if args.len() >= 3 => {
            let mut d = drive::open(&args[1]).unwrap_or_else(|e| fail(format!("open: {e}")));
            let toc = d.toc().unwrap_or_else(|e| fail(format!("toc: {e}")));
            let opt = |name: &str| args.iter().position(|a| a == name).and_then(|i| args.get(i + 1));
            let only: Option<Vec<u8>> = opt("--tracks").map(|v| v.split(',').filter_map(|s| s.parse().ok()).collect());
            let tracks = toc
                .audio_tracks()
                .filter(|t| only.as_ref().is_none_or(|o| o.contains(&t.n)))
                .map(|t| rip::TrackJob {
                    n: t.n,
                    file: format!("{:02}.flac", t.n),
                    tags: vec![("TITLE".into(), format!("Track {:02}", t.n)), ("TRACKNUMBER".into(), t.n.to_string())],
                })
                .collect();
            let opts = rip::Options {
                out_dir: args[2].clone().into(),
                offset: opt("--offset").and_then(|v| v.parse().ok()),
                tracks,
                compression: cdrip::flac::Compression::parse(opt("--flac").map_or("standard", String::as_str)),
            };
            let cancel = AtomicBool::new(false);
            let mut last = String::new();
            let res = rip::rip(d.as_mut(), &toc, &opts, &cancel, &mut |e| match e {
                rip::Event::Progress { track, phase, done, disc, speed } => {
                    let line = format!("  track {track} {phase} {:>3.0}%  disc {:>3.0}%  {speed:.1}x", done * 100.0, disc * 100.0);
                    // one line a second or so is plenty for a log
                    let key = format!("{track}{phase}{}", (done * 10.0) as u32);
                    if key != last {
                        println!("{line}");
                        last = key;
                    }
                }
                other => println!("{}", serde_json(&other)),
            });
            match res {
                Ok(r) => println!("done: {} tracks, {} accurate", r.len(), r.iter().filter(|t| t.status == "accurate").count()),
                Err(e) => fail(e),
            }
        }
        _ => fail("usage: riptest list | toc <drive> | rip <drive> <out dir> [--offset N] [--tracks 1,2]".into()),
    }
}

fn serde_json(e: &rip::Event) -> String {
    format!("{e:?}")
}
