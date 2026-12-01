//! FLAC files out of CD audio: the encoding is `flacenc`'s, the Vorbis
//! comment block is added here.

use flacenc::component::BitRepr;
use flacenc::error::{SourceError, Verify};
use flacenc::source::{Fill, Source};

/// CD audio (16-bit little-endian stereo) fed to the encoder as it stands.
struct Cdda<'a> {
    pcm: &'a [u8],
    pos: usize,
}

impl Source for Cdda<'_> {
    fn channels(&self) -> usize {
        2
    }
    fn bits_per_sample(&self) -> usize {
        16
    }
    fn sample_rate(&self) -> usize {
        44100
    }
    fn read_samples<F: Fill>(&mut self, block_size: usize, dest: &mut F) -> Result<usize, SourceError> {
        let end = (self.pos + block_size * 4).min(self.pcm.len());
        dest.fill_le_bytes(&self.pcm[self.pos..end], 2)?;
        let n = (end - self.pos) / 4;
        self.pos = end;
        Ok(n)
    }
    fn len_hint(&self) -> Option<usize> {
        Some(self.pcm.len() / 4)
    }
}

/// How hard the encoder works. The audio that comes back out is the same at
/// every level; what changes is the file size and the time it takes.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Compression {
    /// Fixed predictors only: quickest, largest files.
    Fast,
    /// The encoder's defaults (linear prediction, order 10).
    #[default]
    Standard,
    /// Longer, finer predictors (order 12, the most a standard stream allows for CD audio).
    High,
}

impl Compression {
    pub fn parse(s: &str) -> Compression {
        match s {
            "fast" => Compression::Fast,
            "high" => Compression::High,
            _ => Compression::Standard,
        }
    }

    pub fn name(self) -> &'static str {
        match self {
            Compression::Fast => "fast",
            Compression::Standard => "standard",
            Compression::High => "high",
        }
    }
}

/// Encodes one track and tags it. `pcm` is whole stereo samples. `threads`
/// caps the encoder's worker threads (0: one per core).
pub fn encode(pcm: &[u8], tags: &[(String, String)], level: Compression, threads: usize) -> Result<Vec<u8>, String> {
    let mut config = flacenc::config::Encoder::default();
    config.workers = std::num::NonZeroUsize::new(threads);
    match level {
        Compression::Fast => config.subframe_coding.use_lpc = false,
        Compression::Standard => {}
        Compression::High => {
            config.subframe_coding.qlpc.lpc_order = 12;
            config.subframe_coding.qlpc.quant_precision = 14;
        }
    }
    let config = config.into_verified().map_err(|(_, e)| format!("FLAC settings: {e}"))?;
    let block = config.block_size;
    let stream =
        flacenc::encode_with_fixed_block_size(&config, Cdda { pcm, pos: 0 }, block).map_err(|e| format!("FLAC encoding failed: {e}"))?;
    let mut sink = flacenc::bitsink::ByteSink::new();
    stream.write(&mut sink).map_err(|e| format!("FLAC encoding failed: {e}"))?;
    with_comments(sink.as_slice(), tags)
}

/// Rewrites the metadata of a FLAC stream so that it carries exactly these
/// comments (in a block straight after the stream info).
fn with_comments(flac: &[u8], tags: &[(String, String)]) -> Result<Vec<u8>, String> {
    if flac.len() < 8 || &flac[..4] != b"fLaC" {
        return Err("the encoder did not produce a FLAC stream".into());
    }
    // Walk the metadata blocks: 1 byte (last flag + type), 3 bytes of length.
    let mut blocks: Vec<(u8, &[u8])> = Vec::new();
    let mut p = 4;
    loop {
        if p + 4 > flac.len() {
            return Err("the FLAC stream is cut short".into());
        }
        let (head, len) = (flac[p], u32::from_be_bytes([0, flac[p + 1], flac[p + 2], flac[p + 3]]) as usize);
        if p + 4 + len > flac.len() {
            return Err("the FLAC stream is cut short".into());
        }
        blocks.push((head & 0x7f, &flac[p + 4..p + 4 + len]));
        p += 4 + len;
        if head & 0x80 != 0 {
            break;
        }
    }
    let audio = &flac[p..];

    let vendor = concat!("Polycarbonate ", env!("CARGO_PKG_VERSION"));
    let mut vc = Vec::new();
    vc.extend_from_slice(&(vendor.len() as u32).to_le_bytes());
    vc.extend_from_slice(vendor.as_bytes());
    let tags: Vec<String> =
        tags.iter().filter(|(k, v)| !k.is_empty() && !v.is_empty()).map(|(k, v)| format!("{}={}", k.to_ascii_uppercase(), v)).collect();
    vc.extend_from_slice(&(tags.len() as u32).to_le_bytes());
    for t in &tags {
        vc.extend_from_slice(&(t.len() as u32).to_le_bytes());
        vc.extend_from_slice(t.as_bytes());
    }
    // Room for tag edits later without rewriting the file.
    let padding = vec![0u8; 4096];

    // The encoder records a short final block as the stream's minimum block
    // size. The format excludes the last block from that figure, and decoders
    // take "minimum equals maximum" as the sign of a fixed block size (without
    // it they can't place frames by number, and report every frame as out of step).
    let mut info = blocks.first().filter(|b| b.0 == 0 && b.1.len() == 34).ok_or("the FLAC stream has no stream info")?.1.to_vec();
    let (max0, max1) = (info[2], info[3]);
    info[0] = max0;
    info[1] = max1;
    blocks[0].1 = &info;

    let mut out_blocks: Vec<(u8, &[u8])> = Vec::new();
    for (i, &(kind, body)) in blocks.iter().enumerate() {
        if kind == 4 || kind == 1 {
            continue; // replaced below
        }
        out_blocks.push((kind, body));
        if i == 0 {
            out_blocks.push((4, &vc));
        }
    }
    out_blocks.push((1, &padding));

    let mut out = Vec::with_capacity(flac.len() + vc.len() + padding.len() + 16);
    out.extend_from_slice(b"fLaC");
    for (i, (kind, body)) in out_blocks.iter().enumerate() {
        let last = if i + 1 == out_blocks.len() { 0x80 } else { 0 };
        out.push(kind | last);
        out.extend_from_slice(&(body.len() as u32).to_be_bytes()[1..]);
        out.extend_from_slice(body);
    }
    out.extend_from_slice(audio);
    Ok(out)
}
