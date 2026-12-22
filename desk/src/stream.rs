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
//! it did: frames taken and encoded, still frames skipped, the share of rows converted, frame latency, CPU a frame (the
//! whole process) and peak memory.
//!
//! `-skip-still` (plan 306, off unless asked for) works from what changed since the last frame (damage.rs): only the
//! changed rows are converted to YUV, and a still screen is encoded 5 times a second instead of at the full rate, the
//! same heartbeat the Go desk recipe keeps (mpdecimate max=fps/5-1, internal/stream/encode.go). A keyframe request is
//! never skipped.
use crate::display::Display;
use openh264::encoder::{BitRate, Encoder, EncoderConfig, FrameRate, IntraFramePeriod, RateControlMode, UsageType};
use openh264::formats::YUVSlices;
use openh264::{OpenH264API, Timestamp};
use std::io::Write;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

/// Set by SIGUSR1: the Link's core asks for a keyframe (a PLI, a new viewer) and the next frame is an IDR.
static KEYFRAME: AtomicBool = AtomicBool::new(false);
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

/// What the loop did, said on stderr when it ends: the evidence for `-skip-still` on a real display. frame_ms is from the
/// capture to the encoded frame, for the frames encoded.
#[derive(Default)]
struct Tally { frames: u64, encoded: u64, rows: u64, rows_all: u64, frame_ms: Vec<f64> }

impl Tally {
    fn say(&self, what: &str, cpu0: f64, skip_still: bool) {
        let (cpu1, rss) = crate::rusage();
        let n = self.frames.max(1) as f64;
        eprintln!("ov-desk {what}: done {}", serde_json::json!({
            "skip_still": skip_still, "frames": self.frames, "encoded": self.encoded, "still_skipped": self.frames - self.encoded,
            "rows_converted_pct": self.rows as f64 * 100.0 / self.rows_all.max(1) as f64,
            "frame_ms_p50": crate::pct(&self.frame_ms, 0.5), "frame_ms_p99": crate::pct(&self.frame_ms, 0.99),
            "cpu_ms_per_frame": (cpu1 - cpu0) / n, "max_rss_kb": rss,
        }));
    }
}

pub fn run(o: &Options) -> Result<(), String> {
    unsafe { libc::signal(libc::SIGUSR1, on_keyframe_signal as *const () as libc::sighandler_t) };
    let mut out = std::io::stdout().lock();
    // One whole access unit, written whole (the crate's own write takes a short write as an error). The core closing its
    // end is how a stream normally stops.
    produce(o, &KEYFRAME, "stream", |au, _at| out.write_all(au).is_ok() && out.flush().is_ok())
}

/// Asks the next frame to be an IDR (a PLI, a new viewer): `ov-desk publish` sets it from the viewer's RTCP.
pub fn request_keyframe() { KEYFRAME.store(true, Ordering::SeqCst); }
pub fn keyframe_flag() -> &'static AtomicBool { &KEYFRAME }

/// The screen, captured and encoded at the paced rate: each access unit goes to `sink` with its time since the start;
/// the loop ends when `sink` says false, after -seconds, or on a capture or encoder error. `stream` and `publish` share it.
pub fn produce(o: &Options, keyframe: &AtomicBool, what: &str, mut sink: impl FnMut(&[u8], Duration) -> bool) -> Result<(), String> {
    let mut d = Display::open(&o.display)?;
    let (capture, _) = d.paths();
    let config = EncoderConfig::new()
        .usage_type(UsageType::ScreenContentRealTime)
        .rate_control_mode(RateControlMode::Bitrate)
        .bitrate(BitRate::from_bps(o.kbps * 1000))
        .max_frame_rate(FrameRate::from_hz(o.fps as f32))
        .intra_frame_period(IntraFramePeriod::from_num_frames(o.fps * 2))
        .skip_frames(true)
        .scene_change_detect(true);
    let mut enc = Encoder::with_api_config(OpenH264API::from_source(), config).map_err(|e| format!("encoder: {e}"))?;
    let (mut py, mut pu, mut pv) = (Vec::new(), Vec::new(), Vec::new());
    let mut packed: Vec<u8> = Vec::new();
    let mut au: Vec<u8> = Vec::with_capacity(256 * 1024);
    let start = Instant::now();
    let end = if o.seconds > 0.0 { Some(start + Duration::from_secs_f64(o.seconds)) } else { None };
    let tick = Duration::from_secs_f64(1.0 / o.fps as f64);
    let mut next = start;
    let mut said = false;
    let mut damage = crate::damage::Damage::default();
    let mut still = Still::new(o);
    let mut tally = Tally::default();
    let (cpu0, _) = crate::rusage();
    let r = loop {
        if end.map(|e| Instant::now() >= e).unwrap_or(false) { break Ok(()); }
        let t0 = Instant::now();
        let (pix, w, h) = match d.frame_bgrx(o.max_width) { Ok(f) => f, Err(e) => break Err(e) };
        let (ew, eh) = (even(w), even(h));
        // The encoder reads tightly packed rows of the even size.
        let src: &[u8] = if ew == w && eh == h { pix } else {
            packed.clear();
            for y in 0..eh { packed.extend_from_slice(&pix[y * w * 4..y * w * 4 + ew * 4]); }
            &packed
        };
        // Without -skip-still every row is converted; with it, the rows that changed (the planes keep the rest).
        let rows = if o.skip_still { damage.update(src, ew, eh).map(|r| r.y..r.y + r.h).unwrap_or(0..0) } else { 0..eh };
        tally.frames += 1;
        tally.rows_all += eh as u64;
        if still.encode(!rows.is_empty(), keyframe.load(Ordering::SeqCst)) {
            tally.rows += rows.len() as u64;
            crate::yuv::bgrx_to_i420_rows(src, ew, eh, rows, &mut py, &mut pu, &mut pv);
            let planes = YUVSlices::new((&py, &pu, &pv), (ew, eh), (ew, ew / 2, ew / 2));
            if !said {
                eprintln!("ov-desk {what}: {ew}×{eh} at {} a second, {} kbit/s, capture {capture}, H.264 screen content{}", o.fps, o.kbps,
                    if o.skip_still { ", still frames skipped" } else { "" });
                said = true;
            }
            if keyframe.swap(false, Ordering::SeqCst) { enc.force_intra_frame(); }
            // Real timestamps: OpenH264's rate control and its keyframe requests go by them (encode() sends 0 every time).
            let at = start.elapsed();
            let bits = match enc.encode_at(&planes, Timestamp::from_millis(at.as_millis() as u64)) { Ok(b) => b, Err(e) => break Err(format!("encode: {e}")) };
            au.clear();
            bits.write_vec(&mut au);
            tally.encoded += 1;
            if tally.frame_ms.len() < 100_000 { tally.frame_ms.push(t0.elapsed().as_secs_f64() * 1000.0); }
            if !au.is_empty() && !sink(&au, at) { break Ok(()); }
        }
        next += tick;
        let now = Instant::now();
        if next > now { std::thread::sleep(next - now); } else { next = now; }
    };
    tally.say(what, cpu0, o.skip_still);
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
}
