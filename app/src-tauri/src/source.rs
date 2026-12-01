//! Progressive HTTP source: a track is downloaded into memory in the
//! background while the decoder reads (and seeks) over what has arrived.

use std::io::{self, Read, Seek, SeekFrom};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

use symphonia::core::io::MediaSource;

#[derive(Default)]
struct State {
    data: Vec<u8>,
    started: bool,      // response headers are in
    total: Option<u64>, // Content-Length, when the server sent one
    done: bool,
    error: Option<String>,
}

pub struct HttpBuf {
    st: Mutex<State>,
    cv: Condvar,
    cancel: AtomicBool,
}

impl HttpBuf {
    pub fn open(url: &str) -> Arc<HttpBuf> {
        let buf = Arc::new(HttpBuf { st: Mutex::new(State::default()), cv: Condvar::new(), cancel: AtomicBool::new(false) });
        let (b, url) = (buf.clone(), url.to_string());
        std::thread::Builder::new().name("polycarbonate-fetch".into()).spawn(move || b.download(&url)).ok();
        buf
    }

    fn fail(&self, msg: String) {
        let mut s = self.st.lock().unwrap();
        s.error = Some(msg);
        s.started = true;
        s.done = true;
        self.cv.notify_all();
    }

    fn download(&self, url: &str) {
        let agent = ureq::AgentBuilder::new().timeout_connect(Duration::from_secs(10)).build();
        let resp = match agent.get(url).call() {
            Ok(r) => r,
            Err(ureq::Error::Status(code, _)) => return self.fail(format!("server answered {code}")),
            Err(e) => return self.fail(format!("could not reach the server ({e})")),
        };
        let total = resp.header("Content-Length").and_then(|v| v.parse::<u64>().ok());
        {
            let mut s = self.st.lock().unwrap();
            s.total = total;
            s.started = true;
            if let Some(t) = total {
                s.data.reserve(t.min(1 << 30) as usize);
            }
            self.cv.notify_all();
        }
        let mut rd = resp.into_reader();
        let mut chunk = vec![0u8; 256 * 1024];
        loop {
            if self.cancel.load(Ordering::Relaxed) {
                break;
            }
            match rd.read(&mut chunk) {
                Ok(0) => break,
                Ok(n) => {
                    let mut s = self.st.lock().unwrap();
                    s.data.extend_from_slice(&chunk[..n]);
                    self.cv.notify_all();
                }
                Err(e) => return self.fail(format!("download interrupted ({e})")),
            }
        }
        let mut s = self.st.lock().unwrap();
        s.done = true;
        self.cv.notify_all();
    }

    pub fn cancel(&self) {
        self.cancel.store(true, Ordering::Relaxed);
        self.cv.notify_all();
    }

    pub fn error(&self) -> Option<String> {
        self.st.lock().unwrap().error.clone()
    }

    pub fn reader(self: &Arc<Self>) -> HttpReader {
        HttpReader { buf: self.clone(), pos: 0 }
    }
}

/// A cursor over an [`HttpBuf`]; reads block until the bytes have arrived.
pub struct HttpReader {
    buf: Arc<HttpBuf>,
    pos: u64,
}

impl HttpReader {
    fn total(&self) -> Option<u64> {
        let mut s = self.buf.st.lock().unwrap();
        while !s.started && !self.buf.cancel.load(Ordering::Relaxed) {
            s = self.buf.cv.wait_timeout(s, Duration::from_millis(200)).unwrap().0;
        }
        if s.done && s.error.is_none() {
            Some(s.data.len() as u64)
        } else {
            s.total
        }
    }
}

impl Read for HttpReader {
    fn read(&mut self, out: &mut [u8]) -> io::Result<usize> {
        let mut s = self.buf.st.lock().unwrap();
        loop {
            if self.buf.cancel.load(Ordering::Relaxed) {
                return Err(io::Error::new(io::ErrorKind::Interrupted, "cancelled"));
            }
            let have = s.data.len() as u64;
            if self.pos < have {
                let start = self.pos as usize;
                let n = out.len().min(s.data.len() - start);
                out[..n].copy_from_slice(&s.data[start..start + n]);
                self.pos += n as u64;
                return Ok(n);
            }
            if let Some(e) = &s.error {
                return Err(io::Error::new(io::ErrorKind::Other, e.clone()));
            }
            if s.done {
                return Ok(0);
            }
            s = self.buf.cv.wait_timeout(s, Duration::from_millis(200)).unwrap().0;
        }
    }
}

impl Seek for HttpReader {
    fn seek(&mut self, to: SeekFrom) -> io::Result<u64> {
        let target = match to {
            SeekFrom::Start(p) => p as i64,
            SeekFrom::Current(d) => self.pos as i64 + d,
            SeekFrom::End(d) => match self.total() {
                Some(t) => t as i64 + d,
                None => return Err(io::Error::new(io::ErrorKind::Unsupported, "length unknown")),
            },
        };
        if target < 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "seek before start"));
        }
        self.pos = target as u64;
        Ok(self.pos)
    }
}

impl MediaSource for HttpReader {
    // Live transcodes carry no length and can't be seeked.
    fn is_seekable(&self) -> bool {
        self.total().is_some()
    }
    fn byte_len(&self) -> Option<u64> {
        self.total()
    }
}
