//! VA-API hardware H.264 for `ov-desk stream` and `publish` (plan 306). It is off unless `-encoder vaapi` is asked for,
//! and OpenH264 takes over whenever it cannot run (stream.rs).
//!
//! The GPU's encoder runs through ffmpeg's h264_vaapi. ffmpeg loads libva, so ov-desk itself links nothing new and
//! starts the same on a machine with no GPU. ov-desk still captures and converts the screen. It writes NV12 frames to
//! ffmpeg's stdin and reads FLV back. Each FLV tag holds one access unit with its length; Annex B would only end at the
//! next frame's start code, one frame late. The stream is what OpenH264 makes: Constrained Baseline, no B frames, one
//! frame in flight (async_depth 1). A keyframe request starts ffmpeg again, so its next frame is an IDR.
//!
//! VA-API is Linux's. On Windows (DXGI capture, plan 306) `Vaapi::start` refuses, so `-encoder vaapi` says it is
//! unavailable there and OpenH264 encodes, by the same fallback.
#[cfg(any(unix, test))]
use std::io::{ErrorKind, Read};
#[cfg(unix)]
use std::collections::VecDeque;
#[cfg(unix)]
use std::io::Write;
#[cfg(unix)]
use std::os::fd::AsRawFd;
#[cfg(unix)]
use std::process::{Child, ChildStdin, Command, Stdio};
#[cfg(unix)]
use std::sync::mpsc::{channel, Receiver, RecvTimeoutError};
use std::time::{Duration, Instant};

pub const DEFAULT_DEVICE: &str = "/dev/dri/renderD128";
/// How long a frame may wait for its picture (ffmpeg starting, the driver opening, the GPU busy) before VA-API counts
/// as unavailable: the first frame of a start, and every frame after.
#[cfg(unix)]
const FIRST_WITHIN: Duration = Duration::from_secs(5);

#[cfg(any(unix, test))]
pub fn ffmpeg_args(device: &str, w: usize, h: usize, fps: u32, kbps: u32) -> Vec<String> {
    let (size, rate, gop, rate_k) = (format!("{w}x{h}"), fps.to_string(), (fps * 2).to_string(), format!("{kbps}k"));
    [
        "-hide_banner", "-nostdin", "-loglevel", "error", "-vaapi_device", device,
        "-f", "rawvideo", "-pix_fmt", "nv12", "-s", &size, "-framerate", &rate, "-i", "pipe:0",
        "-vf", "hwupload", "-c:v", "h264_vaapi", "-profile:v", "constrained_baseline", "-bf", "0", "-g", &gop,
        "-rc_mode", "VBR", "-b:v", &rate_k, "-maxrate", &rate_k, "-async_depth", "1",
        "-flush_packets", "1", "-f", "flv", "pipe:1",
    ]
    .iter()
    .map(|s| s.to_string())
    .collect()
}

/// One ffmpeg h264_vaapi encoder for one frame size.
#[cfg(unix)]
pub struct Vaapi {
    child: Child,
    stdin: Option<ChildStdin>,
    rx: Receiver<Vec<u8>>,
    pub size: (usize, usize),
    nv12: Vec<u8>,
    /// When each frame still in ffmpeg was captured: its access unit's latency is measured from there.
    pending: VecDeque<Instant>,
    first: bool,
    /// Since when a picture is owed (a frame went in and nothing came out since): FIRST_WITHIN after it, VA-API has
    /// stalled (a GPU hang, ffmpeg no longer reading) and gives way to OpenH264, as if ffmpeg had ended.
    owed_since: Instant,
    /// FIRST_WITHIN; shorter in tests.
    stall: Duration,
}

#[cfg(unix)]
impl Vaapi {
    pub fn start(device: &str, w: usize, h: usize, fps: u32, kbps: u32) -> Result<Vaapi, String> {
        if !std::path::Path::new(device).exists() { return Err(format!("no {device}")); }
        let mut cmd = Command::new("ffmpeg");
        cmd.args(ffmpeg_args(device, w, h, fps, kbps));
        Vaapi::spawn(cmd, w, h)
    }

    fn spawn(mut cmd: Command, w: usize, h: usize) -> Result<Vaapi, String> {
        let mut child = cmd
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .map_err(|e| format!("ffmpeg: {e}"))?;
        let stdin = child.stdin.take();
        // Writes that cannot block: an ffmpeg that stops reading must not hold the capture loop (write_within).
        if let Some(s) = &stdin {
            let fd = s.as_raw_fd();
            unsafe { libc::fcntl(fd, libc::F_SETFL, libc::fcntl(fd, libc::F_GETFL) | libc::O_NONBLOCK) };
        }
        let out = child.stdout.take().ok_or("ffmpeg: no stdout")?;
        let (tx, rx) = channel();
        std::thread::spawn(move || { let _ = read_flv(out, |au, _| tx.send(au).is_ok()); });
        Ok(Vaapi { child, stdin, rx, size: (w, h), nv12: Vec::new(), pending: VecDeque::new(), first: true, owed_since: Instant::now(), stall: FIRST_WITHIN })
    }

    /// One I420 frame in; the access units that came out within `wait`, each with its frame's capture time. An error
    /// when ffmpeg ended or stalled: no picture within FIRST_WITHIN of one being owed, the first or any later.
    pub fn encode(&mut self, y: &[u8], u: &[u8], v: &[u8], captured: Instant, wait: Duration) -> Result<Vec<(Vec<u8>, Instant)>, String> {
        self.nv12.clear();
        self.nv12.extend_from_slice(y);
        for (a, b) in u.iter().zip(v) { self.nv12.push(*a); self.nv12.push(*b); }
        if self.pending.is_empty() { self.owed_since = Instant::now(); }
        let deadline = self.owed_since + self.stall;
        let stalled = format!("no picture in {:?}", self.stall);
        let stdin = self.stdin.as_mut().ok_or("ffmpeg ended")?;
        match write_within(stdin, &self.nv12, deadline) {
            Ok(true) => {}
            Ok(false) => return Err(stalled),
            Err(()) => return Err("ffmpeg ended".into()),
        }
        self.pending.push_back(captured);
        let mut got = Vec::new();
        let first = std::mem::replace(&mut self.first, false);
        let left = deadline.saturating_duration_since(Instant::now());
        match self.rx.recv_timeout(if first { left } else { wait.min(left) }) {
            Ok(au) => got.push(au),
            Err(RecvTimeoutError::Timeout) if first || Instant::now() >= deadline => return Err(stalled),
            Err(RecvTimeoutError::Timeout) => {}
            Err(RecvTimeoutError::Disconnected) => return Err("ffmpeg ended".into()),
        }
        while let Ok(au) = self.rx.try_recv() { got.push(au); }
        if !got.is_empty() { self.owed_since = Instant::now(); }
        Ok(got.into_iter().map(|au| (au, self.pending.pop_front().unwrap_or(captured))).collect())
    }
}

/// All of `buf` into ffmpeg's (non-blocking) stdin by `deadline`: Ok(false) when it took too little in time, Err when
/// it is gone.
#[cfg(unix)]
fn write_within(w: &mut ChildStdin, mut buf: &[u8], deadline: Instant) -> Result<bool, ()> {
    while !buf.is_empty() {
        match w.write(buf) {
            Ok(0) => return Err(()),
            Ok(n) => buf = &buf[n..],
            Err(e) if e.kind() == ErrorKind::Interrupted => {}
            Err(e) if e.kind() == ErrorKind::WouldBlock => {
                let left = deadline.saturating_duration_since(Instant::now());
                if left.is_zero() { return Ok(false); }
                let mut p = libc::pollfd { fd: w.as_raw_fd(), events: libc::POLLOUT, revents: 0 };
                let ms = left.as_micros().div_ceil(1000).min(i32::MAX as u128) as libc::c_int;
                unsafe { libc::poll(&mut p, 1, ms) };
            }
            Err(_) => return Err(()),
        }
    }
    Ok(true)
}

#[cfg(unix)]
impl Drop for Vaapi {
    fn drop(&mut self) {
        drop(self.stdin.take());
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// Where VA-API does not exist (Windows): an encoder that never starts, so OpenH264 encodes from the first frame.
#[cfg(not(unix))]
#[allow(dead_code)] // never made: start refuses
pub struct Vaapi { pub size: (usize, usize) }

#[cfg(not(unix))]
impl Vaapi {
    pub fn start(_device: &str, _w: usize, _h: usize, _fps: u32, _kbps: u32) -> Result<Vaapi, String> {
        Err("VA-API runs on Linux only".into())
    }

    pub fn encode(&mut self, _y: &[u8], _u: &[u8], _v: &[u8], _captured: Instant, _wait: Duration) -> Result<Vec<(Vec<u8>, Instant)>, String> {
        Err("VA-API runs on Linux only".into())
    }
}

#[cfg(any(unix, test))]
fn invalid(what: &str) -> std::io::Error { std::io::Error::new(ErrorKind::InvalidData, what.to_string()) }

/// FLV's H.264 video tags as Annex B access units, with whether each is a keyframe. The codec configuration (avcC)
/// carries the SPS and PPS; they go before each keyframe that does not carry its own.
#[cfg(any(unix, test))]
pub fn read_flv<R: Read>(mut r: R, mut emit: impl FnMut(Vec<u8>, bool) -> bool) -> std::io::Result<()> {
    let mut head = [0u8; 9];
    r.read_exact(&mut head)?;
    if &head[..3] != b"FLV" { return Err(invalid("not FLV")); }
    let offset = u32::from_be_bytes([head[5], head[6], head[7], head[8]]) as u64;
    std::io::copy(&mut r.by_ref().take(offset.saturating_sub(9)), &mut std::io::sink())?;
    let (mut params, mut len_size) = (Vec::new(), 4usize);
    // The previous tag's size, then the 11-byte tag header: type, data size, timestamp, stream id.
    let mut tag = [0u8; 15];
    loop {
        match r.read_exact(&mut tag) {
            Ok(()) => {}
            Err(e) if e.kind() == ErrorKind::UnexpectedEof => return Ok(()),
            Err(e) => return Err(e),
        }
        let mut body = vec![0u8; u32::from_be_bytes([0, tag[5], tag[6], tag[7]]) as usize];
        r.read_exact(&mut body)?;
        // A video tag (9) of AVC (codec 7): frame type and codec, packet type, composition time, then the data.
        if tag[4] & 0x1f != 9 || body.len() < 5 || body[0] & 0x0f != 7 { continue; }
        let key = body[0] >> 4 == 1;
        match body[1] {
            0 => (params, len_size) = avcc(&body[5..]).ok_or_else(|| invalid("bad avcC"))?,
            1 => {
                let au = annexb(&body[5..], len_size, if key { &params } else { &[] }).ok_or_else(|| invalid("bad NAL lengths"))?;
                if !au.is_empty() && !emit(au, key) { return Ok(()); }
            }
            _ => {}
        }
    }
}

/// An AVCDecoderConfigurationRecord's SPS and PPS as Annex B, and the size of the NAL lengths that follow.
#[cfg(any(unix, test))]
fn avcc(rec: &[u8]) -> Option<(Vec<u8>, usize)> {
    let len_size = (*rec.get(4)? & 3) as usize + 1;
    let (mut out, mut i) = (Vec::new(), 5);
    for set in 0..2 {
        let n = if set == 0 { rec.get(i)? & 0x1f } else { *rec.get(i)? };
        i += 1;
        for _ in 0..n {
            let l = u16::from_be_bytes([*rec.get(i)?, *rec.get(i + 1)?]) as usize;
            out.extend_from_slice(&[0, 0, 0, 1]);
            out.extend_from_slice(rec.get(i + 2..i + 2 + l)?);
            i += 2 + l;
        }
    }
    Some((out, len_size))
}

/// Length-prefixed NALs as Annex B, `params` first unless the unit has its own SPS.
#[cfg(any(unix, test))]
fn annexb(data: &[u8], len_size: usize, params: &[u8]) -> Option<Vec<u8>> {
    let (mut nals, mut i) = (Vec::new(), 0);
    while i < data.len() {
        let l = data.get(i..i + len_size)?.iter().fold(0usize, |a, &b| a << 8 | b as usize);
        nals.push(data.get(i + len_size..i + len_size + l)?);
        i += len_size + l;
    }
    if nals.is_empty() { return Some(Vec::new()); }
    let mut au = if nals.iter().any(|n| n.first().map(|b| b & 0x1f) == Some(7)) { Vec::new() } else { params.to_vec() };
    for n in nals {
        au.extend_from_slice(&[0, 0, 0, 1]);
        au.extend_from_slice(n);
    }
    Some(au)
}

/// One FLV tag (the previous tag's size, the 11-byte header, the body), for the tests here and in stream.rs.
#[cfg(test)]
pub(crate) fn tag(kind: u8, body: &[u8]) -> Vec<u8> {
    let n = body.len() as u32;
    let mut t = vec![0, 0, 0, 0, kind, (n >> 16) as u8, (n >> 8) as u8, n as u8, 0, 0, 0, 0, 0, 0, 0];
    t.extend_from_slice(body);
    t
}

/// A stand-in for ffmpeg: it says the FLV header, the avcC and one keyframe at once, then runs `then` in sh.
#[cfg(all(test, unix))]
pub(crate) fn stub(then: &str, w: usize, h: usize, stall: Duration) -> Vaapi {
    let mut flv = b"FLV\x01\x01\x00\x00\x00\x09".to_vec();
    flv.extend(tag(9, &[0x17, 0, 0, 0, 0, 1, 0x42, 0, 0x1f, 0xff, 0xe1, 0, 3, 0x67, 0x42, 0x1f, 1, 0, 2, 0x68, 0xce]));
    flv.extend(tag(9, &[0x17, 1, 0, 0, 0, 0, 0, 0, 3, 0x65, 0x88, 0x84]));
    let octal: String = flv.iter().map(|b| format!("\\{b:03o}")).collect();
    let mut cmd = Command::new("sh");
    cmd.arg("-c").arg(format!("printf '{octal}'; {then}"));
    let mut v = Vaapi::spawn(cmd, w, h).expect("sh runs");
    v.stall = stall;
    v
}

/// The sh that answers each w×h NV12 frame it reads with one P frame (after the stand-in's keyframe).
#[cfg(all(test, unix))]
pub(crate) fn keeps_up(w: usize, h: usize) -> String {
    let one = tag(9, &[0x27, 1, 0, 0, 0, 0, 0, 0, 2, 0x41, 0x9a]);
    let octal: String = one.iter().map(|b| format!("\\{b:03o}")).collect();
    format!("while dd bs={} count=1 iflag=fullblock of=/dev/null 2>/dev/null; do printf '{octal}'; done", w * h * 3 / 2)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn flv_tags_become_annex_b_access_units_with_parameters_before_keyframes() {
        let mut flv = b"FLV\x01\x01\x00\x00\x00\x09".to_vec();
        // The script tag (18) is skipped; then the avcC: SPS 67 42 1f, PPS 68 ce, 4-byte lengths.
        flv.extend(tag(18, &[2, 0, 0, 0, 0]));
        flv.extend(tag(9, &[0x17, 0, 0, 0, 0, 1, 0x42, 0, 0x1f, 0xff, 0xe1, 0, 3, 0x67, 0x42, 0x1f, 1, 0, 2, 0x68, 0xce]));
        flv.extend(tag(9, &[0x17, 1, 0, 0, 0, 0, 0, 0, 3, 0x65, 0x88, 0x84]));
        flv.extend(tag(9, &[0x27, 1, 0, 0, 0, 0, 0, 0, 2, 0x41, 0x9a]));
        let mut got = Vec::new();
        read_flv(&flv[..], |au, key| { got.push((au, key)); true }).unwrap();
        assert_eq!(got.len(), 2);
        assert_eq!(got[0], (vec![0, 0, 0, 1, 0x67, 0x42, 0x1f, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88, 0x84], true));
        assert_eq!(got[1], (vec![0, 0, 0, 1, 0x41, 0x9a], false));
    }

    #[test]
    fn a_keyframe_with_its_own_sps_is_not_given_a_second() {
        assert_eq!(annexb(&[0, 0, 0, 1, 0x67, 0, 0, 0, 1, 0x65], 4, &[0, 0, 0, 1, 0x67, 9]).unwrap(), [0, 0, 0, 1, 0x67, 0, 0, 0, 1, 0x65]);
        assert!(annexb(&[0, 0, 0, 9, 0x65], 4, &[]).is_none(), "a NAL longer than its tag");
    }

    #[test]
    fn the_hardware_stream_is_what_publish_negotiates() {
        let a = ffmpeg_args(DEFAULT_DEVICE, 1600, 900, 15, 2500).join(" ");
        for want in ["-vaapi_device /dev/dri/renderD128", "-s 1600x900", "-c:v h264_vaapi", "-profile:v constrained_baseline", "-bf 0", "-g 30", "-b:v 2500k", "-f flv pipe:1"] {
            assert!(a.contains(want), "{want} in {a}");
        }
    }

    #[cfg(unix)]
    fn frame(w: usize, h: usize) -> (Vec<u8>, Vec<u8>, Vec<u8>) { (vec![16; w * h], vec![128; w * h / 4], vec![128; w * h / 4]) }

    #[cfg(unix)]
    #[test]
    fn an_encoder_that_goes_quiet_counts_as_unavailable() {
        // It keeps reading frames but no picture comes out after the first (a GPU hang): VA-API must give up, so that
        // OpenH264 takes over, instead of the stream freezing for as long as ffmpeg lives.
        let stall = Duration::from_millis(300);
        let mut v = stub("exec cat 3>&1 >/dev/null", 64, 64, stall);
        let (y, u, p) = frame(64, 64);
        assert_eq!(v.encode(&y, &u, &p, Instant::now(), Duration::from_millis(20)).unwrap().len(), 1);
        let quiet = Instant::now();
        let err = loop {
            match v.encode(&y, &u, &p, Instant::now(), Duration::from_millis(20)) {
                Ok(units) => assert!(units.is_empty()),
                Err(e) => break e,
            }
            assert!(quiet.elapsed() < Duration::from_secs(3), "still waiting on a silent encoder after 3 s");
        };
        assert!(quiet.elapsed() >= stall - Duration::from_millis(30), "gave up after {:?}, before {stall:?}", quiet.elapsed());
        assert!(err.contains("no picture"), "{err}");
    }

    #[cfg(unix)]
    #[test]
    fn an_encoder_that_takes_no_frames_counts_as_unavailable() {
        // It stops reading its input: a frame larger than the pipe must not block the capture loop for ever.
        let (tx, rx) = channel();
        std::thread::spawn(move || {
            let mut v = stub("exec sleep 30", 640, 480, Duration::from_millis(300));
            let (y, u, p) = frame(640, 480);
            let _ = tx.send(v.encode(&y, &u, &p, Instant::now(), Duration::from_millis(66)).map(|units| units.len()));
        });
        let r = rx.recv_timeout(Duration::from_secs(5)).expect("encode() still blocked on ffmpeg's stdin after 5 s");
        assert!(r.is_err(), "{r:?}");
    }

    #[cfg(unix)]
    #[test]
    fn an_encoder_that_keeps_up_is_never_given_up() {
        // One picture for each 64×64 NV12 frame read (6144 bytes): thirty frames, thirty access units, no error.
        let mut v = stub(&keeps_up(64, 64), 64, 64, Duration::from_millis(300));
        let (y, u, p) = frame(64, 64);
        let mut units = 0;
        for _ in 0..30 { units += v.encode(&y, &u, &p, Instant::now(), Duration::from_millis(20)).expect("a working encoder").len(); }
        // The first answer was said before any frame was read, so at most one is still on its way.
        assert!(units >= 29, "{units} access units for 30 frames");
    }

    #[cfg(unix)]
    #[test]
    fn a_missing_device_refuses_to_start() {
        let err = Vaapi::start("/nonexistent/renderD128", 64, 64, 15, 500).err().expect("no device, no encoder");
        assert!(err.contains("no /nonexistent"), "{err}");
    }

    #[cfg(not(unix))]
    #[test]
    fn vaapi_refuses_to_start_off_linux() {
        let err = Vaapi::start(DEFAULT_DEVICE, 64, 64, 15, 500).err().expect("no VA-API on Windows");
        assert!(err.contains("Linux only"), "{err}");
    }
}
