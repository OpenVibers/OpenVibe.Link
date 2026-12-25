//! `ov-desk stream`: the screen as live H.264 (Annex B) on stdout, for the Link's screen stream (`screen_stream`). The
//! Link's core reads it as a video.CommandSource and publishes it over WHIP, as it does rpicam-vid or ffmpeg.
//!
//! Before this the screen stream was 1 to 5 JPEG pictures a second, each made by forking a screenshot tool, re-encoded
//! by ffmpeg (or the core's uncompressed fallback). Here the screen is read through MIT-SHM and encoded in-process by
//! OpenH264 in its screen-content mode (made for desktops: text stays sharp, still areas cost almost nothing), at 15 a
//! second by default, with a keyframe every 2 seconds and one at once on SIGUSR1 (the core's RequestKeyframe: a PLI or a
//! new viewer).
//!
//!   ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-seconds 0] [-skip-still]
//!
//! It ends when stdout closes (the core stopped reading), on SIGTERM, or after -seconds, and then says on stderr what
//! it did: frames taken, still frames skipped, frames encoded and what became of them (skipped by the codec, emitted,
//! dropped, unsent), the share of rows converted, frame latency, CPU a frame (the whole process) and peak memory.
//!
//! `-skip-still` (plan 306, off unless asked for) works from what changed since the last frame (damage.rs): only the
//! changed rows are converted to YUV, and a still screen is encoded 5 times a second instead of at the full rate, the
//! same heartbeat the Go desk recipe keeps (mpdecimate max=fps/5-1, internal/stream/encode.go). As there, a keyframe
//! still comes every 2 seconds of wall clock (-force_key_frames), and a keyframe request is never skipped: it is
//! repeated until the codec makes the IDR. OpenH264's rate control then goes by the frames' timestamps, not by their
//! count (see encoder()).
//!
//! On Windows (plan 306) the screen comes from DXGI Desktop Duplication (dxgi.rs), which reads only the rows Windows
//! says changed, into this same loop (`-skip-still` included). There is no SIGUSR1 there: keyframes come every 2
//! seconds.
#[cfg(unix)]
use crate::display::Display as Screen;
#[cfg(windows)]
use crate::dxgi::Dxgi as Screen;
use openh264::encoder::{BitRate, Encoder, EncoderConfig, FrameRate, IntraFramePeriod, RateControlMode, UsageType};
use openh264::formats::YUVSlices;
use openh264::{OpenH264API, Timestamp};
use std::io::Write;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

/// Set by SIGUSR1: the Link's core asks for a keyframe (a PLI, a new viewer) and the next frame is an IDR.
static KEYFRAME: AtomicBool = AtomicBool::new(false);
#[cfg(unix)]
extern "C" fn on_keyframe_signal(_: libc::c_int) { KEYFRAME.store(true, Ordering::SeqCst); }

#[derive(Clone)]
pub struct Options { pub display: String, pub fps: u32, pub max_width: usize, pub kbps: u32, pub seconds: f64, pub skip_still: bool }

impl Options {
    pub fn parse(args: &[String]) -> Options {
        let get = |n: &str| args.iter().position(|x| x == n).and_then(|i| args.get(i + 1)).cloned();
        let num = |n: &str, d: f64| get(n).and_then(|v| v.parse::<f64>().ok()).unwrap_or(d);
        let display = get("-display").or_else(|| std::env::var("DISPLAY").ok().filter(|d| !d.is_empty())).unwrap_or_else(|| ":0".into());
        Options {
            display,
            fps: num("-fps", 15.0).clamp(1.0, 30.0) as u32,
            max_width: num("-max-width", 1600.0).clamp(320.0, 3840.0) as usize,
            kbps: num("-kbps", 2500.0).clamp(200.0, 20000.0) as u32,
            seconds: num("-seconds", 0.0).max(0.0),
            skip_still: args.iter().any(|a| a == "-skip-still"),
        }
    }
}

/// H.264 wants even sizes for its 4:2:0 picture: the last row or column is dropped when it is odd.
fn even(v: usize) -> usize { v & !1 }

/// Which still frames `-skip-still` leaves out: at most fps/5-1 in a row, so a still screen still sends 5 frames a
/// second (below 10 a second, none is left out). A changed frame or a keyframe request is always encoded.
struct Still { max_run: u32, run: u32 }

impl Still {
    fn new(o: &Options) -> Still { Still { max_run: if o.skip_still { (o.fps / 5).saturating_sub(1) } else { 0 }, run: 0 } }
    /// Whether this frame is encoded.
    fn encode(&mut self, changed: bool, keyframe: bool) -> bool {
        if changed || keyframe || self.run >= self.max_run { self.run = 0; return true; }
        self.run += 1;
        false
    }
}

/// A keyframe at least this often, in wall-clock time, as the Go desk recipe's -force_key_frames keeps it. The encoder's
/// own period counts encoded frames (fps×2 of them), and `-skip-still` encodes a still screen at 5 a second, which
/// would stretch it to 6 seconds at 15 a second.
const KEYFRAME_EVERY: Duration = Duration::from_secs(2);

/// The wall-clock keyframe cadence under `-skip-still`: an IDR is due once KEYFRAME_EVERY has passed since the last
/// one the encoder actually made (its own, a forced one or a requested one), or before the first.
struct Gop { last: Option<Duration> }

impl Gop {
    fn due(&self, at: Duration) -> bool { !matches!(self.last, Some(l) if at < l + KEYFRAME_EVERY) }
}

/// Whether an access unit holds an IDR slice (NAL type 5). Here, not in publish.rs, because this loop is built on every
/// platform and `publish` on unix only.
pub(crate) fn is_key(au: &[u8]) -> bool {
    let mut i = 0;
    while i + 3 < au.len() {
        if au[i] == 0 && au[i + 1] == 0 && au[i + 2] == 1 {
            if au[i + 3] & 0x1f == 5 { return true; }
            i += 3;
        } else { i += 1; }
    }
    false
}

/// What became of an access unit handed to the sink.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Delivery {
    /// Sent on (written to stdout, queued for WebRTC).
    Sent,
    /// Left out, and the loop goes on (the publisher's queue was full; it asks for a keyframe).
    Dropped,
    /// Not sent, and the loop ends (stdout closed, the publisher stopped).
    Stop,
}

/// The encoder as the loop drives it, so the loop can be tested without OpenH264.
trait Codec {
    /// The next frame encoded is an IDR.
    fn force_idr(&mut self);
    /// The access unit for these planes (w×h I420) at `at` since the start, into `au`; left empty when the codec
    /// skipped the frame (its rate control).
    fn encode_planes(&mut self, planes: (&[u8], &[u8], &[u8]), w: usize, h: usize, at: Duration, au: &mut Vec<u8>) -> Result<(), String>;
}

impl Codec for Encoder {
    fn force_idr(&mut self) { self.force_intra_frame(); }
    fn encode_planes(&mut self, planes: (&[u8], &[u8], &[u8]), w: usize, h: usize, at: Duration, au: &mut Vec<u8>) -> Result<(), String> {
        let planes = YUVSlices::new(planes, (w, h), (w, w / 2, w / 2));
        // Real timestamps: OpenH264's rate control and its keyframe requests go by them (encode() sends 0 every time).
        let bits = self.encode_at(&planes, Timestamp::from_millis(at.as_millis() as u64)).map_err(|e| format!("encode: {e}"))?;
        bits.write_vec(au);
        Ok(())
    }
}

/// What the loop did, said on stderr when it ends: the evidence for `-skip-still` on a real display. Every frame taken
/// is one of still_skipped, failed or encoded; every frame encoded is one of codec_skipped (rate control made nothing),
/// emitted (the sink took it), dropped (the sink left it out) or unsent (the sink had stopped). rows are the pixel rows
/// actually converted (whole 2-row chroma pairs). frame_ms is from the capture to the encoded frame, for the frames
/// emitted.
#[derive(Default, Debug)]
struct Tally {
    frames: u64, still_skipped: u64, failed: u64, encoded: u64, codec_skipped: u64, emitted: u64, dropped: u64, unsent: u64,
    rows: u64, rows_all: u64, frame_ms: Vec<f64>,
}

impl Tally {
    fn say(&self, what: &str, cpu0: f64, skip_still: bool) {
        let (cpu1, rss) = crate::rusage();
        let n = self.frames.max(1) as f64;
        eprintln!("ov-desk {what}: done {}", serde_json::json!({
            "skip_still": skip_still, "frames": self.frames, "still_skipped": self.still_skipped, "failed": self.failed,
            "encoded": self.encoded, "codec_skipped": self.codec_skipped, "emitted": self.emitted, "dropped": self.dropped,
            "unsent": self.unsent,
            "rows_converted_pct": self.rows as f64 * 100.0 / self.rows_all.max(1) as f64,
            "frame_ms_p50": crate::pct(&self.frame_ms, 0.5), "frame_ms_p99": crate::pct(&self.frame_ms, 0.99),
            "cpu_ms_per_frame": (cpu1 - cpu0) / n, "max_rss_kb": rss,
        }));
    }
}

/// The loop's state from one frame to the next: the last frame (damage), the still run, the keyframe cadence, a
/// keyframe asked for and not yet made, a change the codec skipped, the planes and the tally.
struct Frames {
    skip_still: bool,
    damage: crate::damage::Damage,
    still: Still,
    gop: Option<Gop>,
    key_wanted: bool,
    unsent_change: bool,
    py: Vec<u8>,
    pu: Vec<u8>,
    pv: Vec<u8>,
    au: Vec<u8>,
    tally: Tally,
}

impl Frames {
    fn new(o: &Options) -> Frames {
        Frames {
            skip_still: o.skip_still, damage: Default::default(), still: Still::new(o),
            gop: if o.skip_still { Some(Gop { last: None }) } else { None },
            key_wanted: false, unsent_change: false,
            py: Vec::new(), pu: Vec::new(), pv: Vec::new(), au: Vec::with_capacity(256 * 1024), tally: Tally::default(),
        }
    }

    /// One frame: `src` (w×h BGRX, tightly packed, both even) captured at `taken`, `at` since the start; `requested`
    /// says a keyframe was asked for since the last frame. False when the sink said stop.
    ///
    /// A keyframe request stays wanted until the codec makes an IDR (a frame its rate control skipped does not answer
    /// it), and with `-skip-still` an IDR is forced every KEYFRAME_EVERY of wall clock. A change the codec skipped keeps
    /// the next frame from being left out as still.
    #[allow(clippy::too_many_arguments)]
    fn step(&mut self, src: &[u8], w: usize, h: usize, taken: Instant, at: Duration, requested: bool,
            codec: &mut impl Codec, sink: &mut impl FnMut(&[u8], Duration) -> Delivery) -> Result<bool, String> {
        self.key_wanted |= requested;
        // Without -skip-still every row is converted; with it, the rows that changed (the planes keep the rest).
        let rows = if self.skip_still { self.damage.update(src, w, h).map(|r| r.y..r.y + r.h).unwrap_or(0..0) } else { 0..h };
        self.tally.frames += 1;
        self.tally.rows_all += h as u64;
        let changed = !rows.is_empty() || self.unsent_change;
        let key = self.key_wanted || self.gop.as_ref().is_some_and(|g| g.due(at));
        if !self.still.encode(changed, key) {
            self.tally.still_skipped += 1;
            return Ok(true);
        }
        self.tally.rows += crate::yuv::bgrx_to_i420_rows(src, w, h, rows, &mut self.py, &mut self.pu, &mut self.pv) as u64;
        if key { codec.force_idr(); }
        self.au.clear();
        if let Err(e) = codec.encode_planes((&self.py[..], &self.pu[..], &self.pv[..]), w, h, at, &mut self.au) {
            self.tally.failed += 1;
            return Err(e);
        }
        self.tally.encoded += 1;
        if self.au.is_empty() {
            self.tally.codec_skipped += 1;
            self.unsent_change |= changed;
            return Ok(true);
        }
        self.unsent_change = false;
        if is_key(&self.au) {
            self.key_wanted = false;
            if let Some(g) = &mut self.gop { g.last = Some(at); }
        }
        let ms = taken.elapsed().as_secs_f64() * 1000.0;
        match sink(&self.au, at) {
            Delivery::Sent => {
                self.tally.emitted += 1;
                if self.tally.frame_ms.len() < 100_000 { self.tally.frame_ms.push(ms); }
                Ok(true)
            }
            Delivery::Dropped => { self.tally.dropped += 1; Ok(true) }
            Delivery::Stop => { self.tally.unsent += 1; Ok(false) }
        }
    }
}

pub fn run(o: &Options) -> Result<(), String> {
    #[cfg(unix)]
    unsafe { libc::signal(libc::SIGUSR1, on_keyframe_signal as *const () as libc::sighandler_t) };
    let mut out = std::io::stdout().lock();
    // One whole access unit, written whole (the crate's own write takes a short write as an error). The core closing its
    // end is how a stream normally stops.
    produce(o, &KEYFRAME, "stream", |au, _at| if out.write_all(au).is_ok() && out.flush().is_ok() { Delivery::Sent } else { Delivery::Stop })
}

/// Asks the next frame to be an IDR (a PLI, a new viewer): `ov-desk publish` sets it from the viewer's RTCP.
#[cfg(unix)]
pub fn request_keyframe() { KEYFRAME.store(true, Ordering::SeqCst); }
#[cfg(unix)]
pub fn keyframe_flag() -> &'static AtomicBool { &KEYFRAME }

/// The encoder `stream` and `publish` use. OpenH264's bitrate mode drains its buffer by kbps/fps for each frame it is
/// given, not by the time that passed, so `-skip-still`, which gives it 5 frames a second on a still screen, would leave
/// that buffer fuller and the next change would wait for it (at 600 kbit/s and 30 a second, 266 ms after 1.5 s of still
/// screen where every frame encoded showed it at once; OpenH264 itself warns "suggest to use other rate control modes"
/// when the input rate differs). With `-skip-still` the rate control goes by the frames' timestamps instead, as libx264
/// does in the Go recipe (-fps_mode vfr), and a left-out still frame changes nothing for the next one.
fn encoder(o: &Options) -> Result<Encoder, String> {
    let config = EncoderConfig::new()
        .usage_type(UsageType::ScreenContentRealTime)
        .rate_control_mode(if o.skip_still { RateControlMode::Timestamp } else { RateControlMode::Bitrate })
        .bitrate(BitRate::from_bps(o.kbps * 1000))
        .max_frame_rate(FrameRate::from_hz(o.fps as f32))
        .intra_frame_period(IntraFramePeriod::from_num_frames(o.fps * 2))
        .skip_frames(true)
        .scene_change_detect(true);
    Encoder::with_api_config(OpenH264API::from_source(), config).map_err(|e| format!("encoder: {e}"))
}

/// The screen, captured and encoded at the paced rate: each access unit goes to `sink` with its time since the start
/// (the capture's); the loop ends when `sink` says Stop, after -seconds, or on a capture or encoder error. `stream` and
/// `publish` share it.
pub fn produce(o: &Options, keyframe: &AtomicBool, what: &str, mut sink: impl FnMut(&[u8], Duration) -> Delivery) -> Result<(), String> {
    let mut d = Screen::open(&o.display)?;
    let (capture, _) = d.paths();
    let mut enc = encoder(o)?;
    let mut packed: Vec<u8> = Vec::new();
    let start = Instant::now();
    let end = if o.seconds > 0.0 { Some(start + Duration::from_secs_f64(o.seconds)) } else { None };
    let tick = Duration::from_secs_f64(1.0 / o.fps as f64);
    let mut next = start;
    let mut said = false;
    let mut frames = Frames::new(o);
    let (cpu0, _) = crate::rusage();
    let r = loop {
        if end.map(|e| Instant::now() >= e).unwrap_or(false) { break Ok(()); }
        let taken = Instant::now();
        let (pix, w, h) = match d.frame_bgrx(o.max_width) { Ok(f) => f, Err(e) => break Err(e) };
        let (ew, eh) = (even(w), even(h));
        // The encoder reads tightly packed rows of the even size.
        let src: &[u8] = if ew == w && eh == h { pix } else {
            packed.clear();
            for y in 0..eh { packed.extend_from_slice(&pix[y * w * 4..y * w * 4 + ew * 4]); }
            &packed
        };
        if !said {
            eprintln!("ov-desk {what}: {ew}×{eh} at {} a second, {} kbit/s, capture {capture}, H.264 screen content{}", o.fps, o.kbps,
                if o.skip_still { ", still frames skipped" } else { "" });
            said = true;
        }
        let at = taken.duration_since(start);
        match frames.step(src, ew, eh, taken, at, keyframe.swap(false, Ordering::SeqCst), &mut enc, &mut sink) {
            Ok(true) => {}
            Ok(false) => break Ok(()),
            Err(e) => break Err(e),
        }
        next += tick;
        let now = Instant::now();
        if next > now { std::thread::sleep(next - now); } else { next = now; }
    };
    frames.tally.say(what, cpu0, o.skip_still);
    r
}

#[cfg(test)]
mod tests {
    use super::*;

    fn opts(fps: u32, skip_still: bool) -> Options {
        Options { display: ":0".into(), fps, max_width: 1600, kbps: 2500, seconds: 0.0, skip_still }
    }

    fn encoded(o: &Options, changed: impl Fn(u32) -> bool, key: impl Fn(u32) -> bool) -> Vec<u32> {
        let mut s = Still::new(o);
        (0..o.fps * 2).filter(|&i| s.encode(changed(i), key(i))).collect()
    }

    #[test]
    fn skip_still_is_off_unless_asked_for() {
        let o = Options::parse(&["-fps".into(), "15".into()]);
        assert!(!o.skip_still);
        assert_eq!(encoded(&o, |_| false, |_| false).len(), 30, "off: every frame of a still screen is encoded");
        assert!(Options::parse(&["-skip-still".into()]).skip_still);
    }

    #[test]
    fn a_still_screen_keeps_five_frames_a_second() {
        for fps in [10, 15, 30] {
            let got = encoded(&opts(fps, true), |i| i == 0, |_| false);
            assert_eq!(got.len(), 10, "{fps} a second: two still seconds are ten frames, got {got:?}");
            assert_eq!(got[0], 0);
        }
        // Below 10 a second nothing is left out, as in the Go recipe.
        assert_eq!(encoded(&opts(5, true), |_| false, |_| false).len(), 10);
    }

    #[test]
    fn changes_and_keyframe_requests_are_never_skipped() {
        let o = opts(15, true);
        assert_eq!(encoded(&o, |_| true, |_| false).len(), 30);
        let got = encoded(&o, |_| false, |i| i == 4);
        assert!(got.contains(&4), "a keyframe request on a still frame: {got:?}");
    }

    const IDR: &[u8] = &[0, 0, 0, 1, 0x65, 0x88];
    const P: &[u8] = &[0, 0, 0, 1, 0x41, 0x9a];

    /// OpenH264 as far as the loop can see it: an IDR first, then every `period` encoded frames or when forced. `skip`
    /// and `fail` script which calls its rate control skips (forgetting a forced IDR, the worst case) or that fail.
    struct Fake { period: u32, since: u32, force: bool, calls: u32, skip: Vec<u32>, fail: Option<u32> }

    impl Fake {
        fn new(period: u32) -> Fake { Fake { period, since: period, force: false, calls: 0, skip: Vec::new(), fail: None } }
    }

    impl Codec for Fake {
        fn force_idr(&mut self) { self.force = true; }
        fn encode_planes(&mut self, (y, u, v): (&[u8], &[u8], &[u8]), w: usize, h: usize, _: Duration, au: &mut Vec<u8>) -> Result<(), String> {
            assert_eq!((y.len(), u.len(), v.len()), (w * h, w * h / 4, w * h / 4));
            let call = self.calls;
            self.calls += 1;
            if self.fail == Some(call) { return Err("encode: scripted failure".into()); }
            if self.skip.contains(&call) { self.force = false; return Ok(()); }
            let idr = self.force || self.since >= self.period;
            self.force = false;
            self.since = if idr { 1 } else { self.since + 1 };
            au.extend_from_slice(if idr { IDR } else { P });
            Ok(())
        }
    }

    const W: usize = 16;
    const H: usize = 12;

    fn screen() -> Vec<u8> { vec![40u8; W * H * 4] }
    fn dirty(f: &mut [u8], row: usize) { f[row * W * 4 + 1] ^= 0xff; }

    /// A still screen for `secs` at `fps`: when each IDR the sink got was made, and the loop's tally.
    fn still_idrs(skip_still: bool, fps: u32, secs: u32) -> (Vec<Duration>, Tally) {
        let o = opts(fps, skip_still);
        let mut f = Frames::new(&o);
        let mut codec = Fake::new(fps * 2);
        let tick = Duration::from_nanos(1_000_000_000 / fps as u64);
        let src = screen();
        let mut idrs = Vec::new();
        let mut sink = |au: &[u8], at: Duration| { if is_key(au) { idrs.push(at); } Delivery::Sent };
        for i in 0..fps * secs {
            assert!(f.step(&src, W, H, Instant::now(), tick * i, false, &mut codec, &mut sink).unwrap());
        }
        (idrs, f.tally)
    }

    #[test]
    fn wall_clock_gop_holds_on_a_still_screen() {
        for fps in [10, 15, 30, 60] {
            let tick = Duration::from_nanos(1_000_000_000 / fps as u64);
            for skip_still in [false, true] {
                let (idrs, t) = still_idrs(skip_still, fps, 10);
                assert_eq!(idrs.first(), Some(&Duration::ZERO), "{fps}/s skip {skip_still}: the first frame is an IDR");
                for pair in idrs.windows(2) {
                    let gap = pair[1] - pair[0];
                    assert!(gap <= KEYFRAME_EVERY + tick, "{fps}/s skip {skip_still}: {gap:?} between keyframes, {idrs:?}");
                }
                assert!(idrs.len() >= 5, "{fps}/s skip {skip_still}: 10 s with {} keyframes", idrs.len());
                if skip_still {
                    // Still frames are still left out: about 5 a second, the keyframes among them.
                    assert!(t.still_skipped > 0 && t.emitted <= 6 * 10, "{fps}/s: {t:?}");
                } else {
                    assert_eq!((t.still_skipped, t.emitted), (0, (fps * 10) as u64));
                }
            }
        }
    }

    #[test]
    fn a_requested_refresh_survives_a_codec_skip() {
        let o = opts(15, true);
        let mut f = Frames::new(&o);
        let mut codec = Fake::new(30);
        let tick = Duration::from_nanos(1_000_000_000 / 15);
        let src = screen();
        let mut got: Vec<(u32, bool)> = Vec::new();
        let mut frame = 0u32;
        let mut step = |f: &mut Frames, codec: &mut Fake, requested: bool, got: &mut Vec<(u32, bool)>| {
            let i = frame;
            frame += 1;
            let mut sink = |au: &[u8], _: Duration| { got.push((i, is_key(au))); Delivery::Sent };
            assert!(f.step(&src, W, H, Instant::now(), tick * i, requested, codec, &mut sink).unwrap());
        };
        for _ in 0..4 { step(&mut f, &mut codec, false, &mut got); }
        // Frame 4 is a still frame the loop would leave out: the request makes it encoded, and an IDR.
        step(&mut f, &mut codec, true, &mut got);
        assert_eq!(got.last(), Some(&(4, true)), "{got:?}");
        // Frame 5 is still: left out.
        step(&mut f, &mut codec, false, &mut got);
        assert_eq!(got.last(), Some(&(4, true)));
        // A request on frame 6, which the codec's rate control skips: frame 7 is still encoded and is the IDR.
        codec.skip.push(codec.calls);
        step(&mut f, &mut codec, true, &mut got);
        assert_eq!(got.last(), Some(&(4, true)), "the skipped frame sent nothing");
        step(&mut f, &mut codec, false, &mut got);
        assert_eq!(got.last(), Some(&(7, true)), "the refresh came on the very next frame: {got:?}");
        assert!(!f.key_wanted);
        assert_eq!(f.tally.codec_skipped, 1);
    }

    /// With the encoder `-skip-still` uses (the real OpenH264): 2 s of noise (its rate control's buffer fills), `still`
    /// still frames, then one small change. Answers how many frames after the change the first access unit came out,
    /// the loop leaving still frames out (`leave_out`) or encoding every one.
    fn change_shown_after(fps: u32, kbps: u32, still: u32, leave_out: bool) -> Option<u32> {
        const SW: usize = 320;
        const SH: usize = 240;
        let mut enc = encoder(&Options { kbps, ..opts(fps, true) }).unwrap();
        let mut f = Frames::new(&Options { kbps, ..opts(fps, leave_out) });
        let tick = Duration::from_nanos(1_000_000_000 / fps as u64);
        let mut src = vec![40u8; SW * SH * 4];
        let change = 2 * fps + still;
        let mut shown = None;
        for i in 0..change + 2 * fps {
            if i < 2 * fps {
                let mut x = (i + 1).wrapping_mul(2_654_435_761);
                for b in src.iter_mut() { x ^= x << 13; x ^= x >> 17; x ^= x << 5; *b = x as u8; }
            }
            if i == change { for p in &mut src[(10 * SW + 10) * 4..(10 * SW + 20) * 4] { *p = 7; } }
            let mut sink = |_: &[u8], _: Duration| { if i >= change && shown.is_none() { shown = Some(i - change); } Delivery::Sent };
            assert!(f.step(&src, SW, SH, Instant::now(), tick * i, false, &mut enc, &mut sink).unwrap());
        }
        shown
    }

    #[test]
    fn leaving_still_frames_out_does_not_hold_back_the_next_change() {
        // OpenH264's bitrate mode drained its buffer per frame given: left-out still frames kept it full, and the change
        // after 1.5 s of still screen came 8 frames (266 ms) late at 600 kbit/s and 30 a second.
        for (fps, kbps, still) in [(30, 600, 45), (30, 600, 30), (15, 200, 22)] {
            let all = change_shown_after(fps, kbps, still, false);
            let skipping = change_shown_after(fps, kbps, still, true);
            assert!(all.is_some() && skipping.is_some(), "{fps}/s {kbps} kbit/s: the change never came out ({all:?}, {skipping:?})");
            assert!(skipping.unwrap() <= all.unwrap() + 1,
                "{fps}/s {kbps} kbit/s, {still} still frames: shown {skipping:?} frames after the change with still frames left out, {all:?} with all encoded");
        }
    }

    #[test]
    fn row_pair_skip_error_stop_are_tallied_as_they_happened() {
        let o = opts(15, true);
        let mut f = Frames::new(&o);
        let mut codec = Fake::new(30);
        let mut src = screen();
        let at = Duration::ZERO;
        let answer = std::cell::Cell::new(Delivery::Sent);
        let mut sent = 0u32;
        let mut sink = |_: &[u8], _: Duration| { if answer.get() == Delivery::Sent { sent += 1; } answer.get() };
        // 0: the first frame, every row converted.
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        assert_eq!(f.tally.rows, 12);
        // 1: one dirty row (5) is its whole chroma pair (4-5).
        dirty(&mut src, 5);
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        assert_eq!(f.tally.rows, 14);
        // 2: row 7 changes and the codec's rate control skips the frame: encoded, not emitted.
        dirty(&mut src, 7);
        codec.skip.push(codec.calls);
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        assert_eq!((f.tally.encoded, f.tally.codec_skipped, f.tally.emitted), (3, 1, 2));
        // 3: nothing changed since, but the change was never sent, so the frame is not left out as still.
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        assert_eq!((f.tally.still_skipped, f.tally.emitted), (0, 3));
        // 4: still now: left out.
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        assert_eq!(f.tally.still_skipped, 1);
        // 5: the publisher's queue is full: dropped, and the loop goes on.
        answer.set(Delivery::Dropped);
        dirty(&mut src, 0);
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        // 6: the sink has stopped: the frame is not counted as emitted, and the loop ends.
        answer.set(Delivery::Stop);
        dirty(&mut src, 11);
        assert!(!f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        let t = &f.tally;
        assert_eq!((t.frames, t.still_skipped, t.failed, t.encoded), (7, 1, 0, 6));
        assert_eq!((t.codec_skipped, t.emitted, t.dropped, t.unsent), (1, 3, 1, 1));
        assert_eq!(t.frames, t.still_skipped + t.failed + t.encoded);
        assert_eq!(t.encoded, t.codec_skipped + t.emitted + t.dropped + t.unsent);
        assert_eq!(t.frame_ms.len() as u64, t.emitted);
        assert_eq!(sent as u64, t.emitted);
        // Rows: 12, then the pairs 4-5, 6-7, 0-1 and 10-11; the still frames converted none.
        assert_eq!((t.rows, t.rows_all), (12 + 2 + 2 + 2 + 2, 7 * 12));

        // An encoder failure ends the loop and is counted as failed, not encoded.
        let mut f = Frames::new(&o);
        let mut codec = Fake::new(30);
        codec.fail = Some(1);
        let mut sink = |_: &[u8], _: Duration| Delivery::Sent;
        let mut src = screen();
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).unwrap());
        dirty(&mut src, 3);
        assert!(f.step(&src, W, H, Instant::now(), at, false, &mut codec, &mut sink).is_err());
        let t = &f.tally;
        assert_eq!((t.frames, t.failed, t.encoded, t.emitted), (2, 1, 1, 1));
    }
}
