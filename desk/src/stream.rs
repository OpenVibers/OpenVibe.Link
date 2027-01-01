//! `ov-desk stream`: the screen as live H.264 (Annex B) on stdout, for the Link's screen stream (`screen_stream`). The
//! Link's core reads it as a video.CommandSource and publishes it over WHIP, as it does rpicam-vid or ffmpeg.
//!
//! Before this the screen stream was 1 to 5 JPEG pictures a second, each made by forking a screenshot tool, re-encoded
//! by ffmpeg (or the core's uncompressed fallback). Here the screen is read through MIT-SHM and encoded in-process by
//! OpenH264 in its screen-content mode (made for desktops: text stays sharp, still areas cost almost nothing), at 15 a
//! second by default, with a keyframe every 2 seconds and one at once on SIGUSR1 (the core's RequestKeyframe: a PLI or a
//! new viewer).
//!
//!   ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-seconds 0] [-skip-still] [-encoder openh264|vaapi]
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
//! `-encoder vaapi` (plan 306, off by default) encodes on the GPU through VA-API (vaapi.rs, `-vaapi-device`). Where
//! VA-API cannot start or stops, OpenH264 carries on from that frame, with a keyframe (Screen). With `-skip-still` too,
//! the rules above hold for it as well: a keyframe due or asked for starts ffmpeg again, and its first picture is the IDR.
//!
//! On Windows (plan 306) the screen comes from DXGI Desktop Duplication (dxgi.rs), which reads only the rows Windows
//! says changed, into this same loop (`-skip-still` included). There is no SIGUSR1 there: keyframes come every 2
//! seconds. VA-API is Linux's: `-encoder vaapi` there says it is unavailable and OpenH264 encodes, as above.
//!
//! On macOS (plan 306) it comes from CGDisplayStream (quartz.rs), which also reads only the rows macOS says changed.
#[cfg(all(unix, not(target_os = "macos")))]
use crate::display::Display as Capture;
#[cfg(windows)]
use crate::dxgi::Dxgi as Capture;
use crate::vaapi::Vaapi;
use std::collections::VecDeque;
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
pub struct Options {
    pub display: String, pub fps: u32, pub max_width: usize, pub kbps: u32, pub seconds: f64, pub skip_still: bool,
    /// "openh264" (the default) or "vaapi".
    pub encoder: String, pub vaapi_device: String,
}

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
            encoder: if get("-encoder").as_deref() == Some("vaapi") { "vaapi".into() } else { "openh264".into() },
            vaapi_device: get("-vaapi-device").unwrap_or_else(|| crate::vaapi::DEFAULT_DEVICE.into()),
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
    /// Also left empty while VA-API's picture is still on its way. Returns the capture time of the frame the unit is:
    /// `taken` (when these planes were captured), but for a picture VA-API gives back a call late.
    fn encode_planes(&mut self, planes: (&[u8], &[u8], &[u8]), w: usize, h: usize, taken: Instant, at: Duration, au: &mut Vec<u8>) -> Result<Instant, String>;
    /// A further access unit out of the same call, oldest first, into `au` (cleared first), with its frame's capture
    /// time: VA-API's ffmpeg can answer two frames at once. OpenH264 never has one.
    fn next_unit(&mut self, _au: &mut Vec<u8>) -> Option<Instant> { None }
}

impl Codec for Encoder {
    fn force_idr(&mut self) { self.force_intra_frame(); }
    fn encode_planes(&mut self, planes: (&[u8], &[u8], &[u8]), w: usize, h: usize, taken: Instant, at: Duration, au: &mut Vec<u8>) -> Result<Instant, String> {
        let planes = YUVSlices::new(planes, (w, h), (w, w / 2, w / 2));
        // Real timestamps: OpenH264's rate control and its keyframe requests go by them (encode() sends 0 every time).
        let bits = self.encode_at(&planes, Timestamp::from_millis(at.as_millis() as u64)).map_err(|e| format!("encode: {e}"))?;
        bits.write_vec(au);
        Ok(taken)
    }
}

/// Starts a VA-API encoder for a w×h frame (Vaapi::start with the options' device, rate and bitrate; a stand-in in tests).
type StartVaapi = Box<dyn FnMut(usize, usize) -> Result<Vaapi, String>>;

/// The screen's encoder: VA-API while it works when `-encoder vaapi` asks for it, OpenH264 otherwise and from the first
/// frame VA-API cannot take (no device, no ffmpeg, no picture in time, ffmpeg ended), with a keyframe.
struct Screen {
    sw: Encoder,
    hw: Option<Vaapi>,
    start: StartVaapi,
    want_hw: bool,
    /// An IDR is owed from VA-API: ffmpeg starts again for the next frame, and its first picture is one.
    force: bool,
    tick: Duration,
    what: String,
    /// Units of the last call after the first one (next_unit).
    more: VecDeque<(Vec<u8>, Instant)>,
    /// The encoder that made the last frame: "vaapi" or "openh264".
    used: &'static str,
}

impl Screen {
    fn new(o: &Options, what: &str) -> Result<Screen, String> {
        let (device, fps, kbps) = (o.vaapi_device.clone(), o.fps, o.kbps);
        Ok(Screen::with(encoder(o)?, o.encoder == "vaapi", Box::new(move |w, h| Vaapi::start(&device, w, h, fps, kbps)),
            Duration::from_secs_f64(1.0 / o.fps as f64), what))
    }

    fn with(sw: Encoder, want_hw: bool, start: StartVaapi, tick: Duration, what: &str) -> Screen {
        Screen { sw, hw: None, start, want_hw, force: false, tick, what: what.into(), more: VecDeque::new(), used: "openh264" }
    }

    /// VA-API is given up for this run: said once, and OpenH264 encodes from this frame on, starting with an IDR.
    fn fall_back(&mut self, why: &str) {
        eprintln!("ov-desk {}: VA-API unavailable ({why}), OpenH264 instead", self.what);
        self.hw = None;
        self.want_hw = false;
        self.sw.force_intra_frame();
    }
}

impl Codec for Screen {
    fn force_idr(&mut self) { if self.want_hw { self.force = true; } else { self.sw.force_intra_frame(); } }

    fn encode_planes(&mut self, (y, u, v): (&[u8], &[u8], &[u8]), w: usize, h: usize, taken: Instant, at: Duration, au: &mut Vec<u8>) -> Result<Instant, String> {
        self.more.clear();
        if self.want_hw {
            // A keyframe owed or a new size starts ffmpeg again: its first frame is an IDR with SPS and PPS.
            if self.force || self.hw.as_ref().map(|e| e.size != (w, h)).unwrap_or(true) {
                self.force = false;
                drop(self.hw.take()); // the old ffmpeg ends before the new one opens the device
                match (self.start)(w, h) {
                    Ok(e) => self.hw = Some(e),
                    Err(e) => self.fall_back(&e),
                }
            }
            if let Some(hw) = self.hw.as_mut() {
                match hw.encode(y, u, v, taken, self.tick) {
                    Ok(units) => {
                        self.used = "vaapi";
                        let mut units = units.into_iter();
                        let Some((first, made)) = units.next() else { return Ok(taken) };
                        au.extend_from_slice(&first);
                        self.more.extend(units);
                        return Ok(made);
                    }
                    Err(e) => self.fall_back(&e),
                }
            }
        }
        self.used = "openh264";
        self.sw.encode_planes((y, u, v), w, h, taken, at, au)
    }

    fn next_unit(&mut self, au: &mut Vec<u8>) -> Option<Instant> {
        let (unit, made) = self.more.pop_front()?;
        au.clear();
        au.extend_from_slice(&unit);
        Some(made)
    }
}

/// What the loop did, said on stderr when it ends: the evidence for `-skip-still` on a real display. Every frame taken
/// is one of still_skipped, failed or encoded; every frame encoded is one of codec_skipped (rate control made nothing),
/// emitted (the sink took it), dropped (the sink left it out) or unsent (the sink had stopped). rows are the pixel rows
/// actually converted (whole 2-row chroma pairs). frame_ms is from the capture to the encoded frame, for the frames
/// emitted.
/// With VA-API, codec_skipped also counts a frame whose picture comes on a later call, and late counts the further
/// units a call gave back (VA-API answering two frames at once), each of them emitted, dropped or unsent as well:
/// encoded + late = codec_skipped + emitted + dropped + unsent. encoder names the one that made the last frame.
#[derive(Default, Debug)]
struct Tally {
    frames: u64, still_skipped: u64, failed: u64, encoded: u64, codec_skipped: u64, emitted: u64, dropped: u64, unsent: u64,
    rows: u64, rows_all: u64, frame_ms: Vec<f64>,
    late: u64,
}

impl Tally {
    fn say(&self, what: &str, cpu0: f64, skip_still: bool, encoder: &str) {
        eprintln!("ov-desk {what}: done {}", self.done(cpu0, skip_still, encoder));
    }

    /// The done line's fields, with this process's CPU since `cpu0` (ms) and its peak memory.
    fn done(&self, cpu0: f64, skip_still: bool, encoder: &str) -> serde_json::Value {
        let (cpu1, rss) = crate::rusage();
        let n = self.frames.max(1) as f64;
        serde_json::json!({
            "skip_still": skip_still, "frames": self.frames, "still_skipped": self.still_skipped, "failed": self.failed,
            "encoded": self.encoded, "codec_skipped": self.codec_skipped, "emitted": self.emitted, "dropped": self.dropped,
            "unsent": self.unsent,
            "encoder": encoder, "late": self.late,
            "rows_converted_pct": self.rows as f64 * 100.0 / self.rows_all.max(1) as f64,
            "frame_ms_p50": crate::pct(&self.frame_ms, 0.5), "frame_ms_p99": crate::pct(&self.frame_ms, 0.99),
            "cpu_ms_per_frame": (cpu1 - cpu0) / n, "max_rss_kb": rss,
        })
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
        let mut made = match codec.encode_planes((&self.py[..], &self.pu[..], &self.pv[..]), w, h, taken, at, &mut self.au) {
            Ok(made) => made,
            Err(e) => { self.tally.failed += 1; return Err(e); }
        };
        self.tally.encoded += 1;
        if self.au.is_empty() {
            self.tally.codec_skipped += 1;
            self.unsent_change |= changed;
            return Ok(true);
        }
        self.unsent_change = false;
        loop {
            // A unit VA-API gave back late keeps its own frame's times: since its capture, and since the start.
            let at = at.saturating_sub(taken.saturating_duration_since(made));
            if is_key(&self.au) {
                self.key_wanted = false;
                if let Some(g) = &mut self.gop { g.last = Some(at); }
            }
            let ms = made.elapsed().as_secs_f64() * 1000.0;
            match sink(&self.au, at) {
                Delivery::Sent => {
                    self.tally.emitted += 1;
                    if self.tally.frame_ms.len() < 100_000 { self.tally.frame_ms.push(ms); }
                }
                Delivery::Dropped => self.tally.dropped += 1,
                Delivery::Stop => {
                    self.tally.unsent += 1;
                    while codec.next_unit(&mut self.au).is_some() { self.tally.late += 1; self.tally.unsent += 1; }
                    return Ok(false);
                }
            }
            match codec.next_unit(&mut self.au) {
                Some(t) => { made = t; self.tally.late += 1; }
                None => return Ok(true),
            }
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
        .map(|_| ())
}

/// How a run went: the paths it took and each emitted access unit's time from capture to encoded (`ov-desk bench-h264`).
/// `bench-h264` is built on unix only (it counts ffmpeg's CPU); on Windows nothing reads these yet.
#[cfg_attr(not(unix), allow(dead_code))]
pub struct Stats { pub capture: &'static str, pub encoder: &'static str, pub size: (usize, usize), pub frame_ms: Vec<f64> }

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

/// How long the screen has to hand over its first picture before the run fails (DXGI waits up to 500 ms a tick for it).
const FIRST_PICTURE_WITHIN: Duration = Duration::from_secs(10);

/// A screen `produce` reads: X11 through MIT-SHM (display.rs), DXGI Desktop Duplication (dxgi.rs) or CGDisplayStream
/// (quartz.rs).
pub trait Source {
    /// The capture and JPEG paths, as Display::paths.
    fn paths(&self) -> (&'static str, &'static str);
    /// The screen as tightly packed BGRX no wider than max_width (0: its own width), valid until the next call; None
    /// while it has no picture to give (DXGI before Windows handed over its first one): nothing is encoded for that.
    fn picture(&mut self, max_width: usize) -> Result<Option<(&[u8], usize, usize)>, String>;
}

#[cfg(unix)]
impl Source for crate::display::Display {
    fn paths(&self) -> (&'static str, &'static str) { crate::display::Display::paths(self) }
    fn picture(&mut self, max_width: usize) -> Result<Option<(&[u8], usize, usize)>, String> { self.frame_bgrx(max_width).map(Some) }
}

#[cfg(windows)]
impl Source for crate::dxgi::Dxgi {
    fn paths(&self) -> (&'static str, &'static str) { crate::dxgi::Dxgi::paths(self) }
    fn picture(&mut self, max_width: usize) -> Result<Option<(&[u8], usize, usize)>, String> { self.frame_bgrx(max_width) }
}

/// Quartz waits for macOS's first frame itself (3 s at most, then an error), so it always has a picture to give.
#[cfg(target_os = "macos")]
impl Source for crate::quartz::Quartz {
    fn paths(&self) -> (&'static str, &'static str) { crate::quartz::Quartz::paths(self) }
    fn picture(&mut self, max_width: usize) -> Result<Option<(&[u8], usize, usize)>, String> { self.frame_bgrx(max_width).map(Some) }
}

/// The screen, captured and encoded at the paced rate: each access unit goes to `sink` with its time since the start
/// (the capture's); the loop ends when `sink` says Stop, after -seconds, or on a capture or encoder error. `stream` and
/// `publish` share it.
pub fn produce(o: &Options, keyframe: &AtomicBool, what: &str, sink: impl FnMut(&[u8], Duration) -> Delivery) -> Result<Stats, String> {
    // macOS: the window server's own stream, which says what changed (quartz.rs); Windows: DXGI; elsewhere X11.
    #[cfg(target_os = "macos")]
    let mut d = crate::quartz::Quartz::open(&o.display, o.fps)?;
    #[cfg(not(target_os = "macos"))]
    let mut d = Capture::open(&o.display)?;
    let enc = Screen::new(o, what)?;
    produce_from(o, &mut d, enc, FIRST_PICTURE_WITHIN, keyframe, what, sink)
}

/// produce, from any screen. A run in which the screen gave no picture fails, whether -seconds ended first or
/// `first_within` passed (a run without -seconds): a capture that only ever timed out is not a recording of the screen.
fn produce_from(o: &Options, d: &mut impl Source, mut enc: Screen, first_within: Duration, keyframe: &AtomicBool, what: &str,
                mut sink: impl FnMut(&[u8], Duration) -> Delivery) -> Result<Stats, String> {
    let (capture, _) = d.paths();
    let mut size = (0, 0);
    let mut packed: Vec<u8> = Vec::new();
    let start = Instant::now();
    let end = if o.seconds > 0.0 { Some(start + Duration::from_secs_f64(o.seconds)) } else { None };
    let tick = Duration::from_secs_f64(1.0 / o.fps as f64);
    let mut next = start;
    let mut said = false;
    let mut frames = Frames::new(o);
    let (cpu0, _) = crate::rusage();
    let none = |waited: Duration| format!("the screen gave no picture in {:.1} s ({capture}), nothing was sent", waited.as_secs_f64());
    let r = loop {
        let taken = Instant::now();
        if end.is_some_and(|e| taken >= e) { break if said { Ok(()) } else { Err(none(taken - start)) }; }
        if !said && taken >= start + first_within { break Err(none(taken - start)); }
        let got = match d.picture(o.max_width) { Ok(f) => f, Err(e) => break Err(e) };
        // No picture yet: nothing to encode, and the screen is asked again on the next tick.
        let Some((pix, w, h)) = got else { pace(&mut next, tick); continue };
        let (ew, eh) = (even(w), even(h));
        // The encoder reads tightly packed rows of the even size.
        let src: &[u8] = if ew == w && eh == h { pix } else {
            packed.clear();
            for y in 0..eh { packed.extend_from_slice(&pix[y * w * 4..y * w * 4 + ew * 4]); }
            &packed
        };
        size = (ew, eh);
        let at = taken.duration_since(start);
        let stepped = frames.step(src, ew, eh, taken, at, keyframe.swap(false, Ordering::SeqCst), &mut enc, &mut sink);
        // Said after the first frame, once it is known which encoder took it (VA-API may have given way already).
        if !said {
            eprintln!("ov-desk {what}: {ew}×{eh} at {} a second, {} kbit/s, capture {capture}, encoder {}, H.264 screen content{}", o.fps,
                o.kbps, enc.used, if o.skip_still { ", still frames skipped" } else { "" });
            said = true;
        }
        match stepped {
            Ok(true) => {}
            Ok(false) => break Ok(()),
            Err(e) => break Err(e),
        }
        pace(&mut next, tick);
    };
    let encoder = enc.used;
    drop(enc); // ffmpeg ends here, before the tally
    frames.tally.say(what, cpu0, o.skip_still, encoder);
    r.map(|()| Stats { capture, encoder, size, frame_ms: std::mem::take(&mut frames.tally.frame_ms) })
}

/// Waits for the next tick; a late one starts the pace again from now.
fn pace(next: &mut Instant, tick: Duration) {
    *next += tick;
    let now = Instant::now();
    if *next > now { std::thread::sleep(*next - now); } else { *next = now; }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn opts(fps: u32, skip_still: bool) -> Options {
        Options { display: ":0".into(), fps, max_width: 1600, kbps: 2500, seconds: 0.0, skip_still, encoder: "openh264".into(), vaapi_device: String::new() }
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
        fn encode_planes(&mut self, (y, u, v): (&[u8], &[u8], &[u8]), w: usize, h: usize, taken: Instant, _: Duration, au: &mut Vec<u8>) -> Result<Instant, String> {
            assert_eq!((y.len(), u.len(), v.len()), (w * h, w * h / 4, w * h / 4));
            let call = self.calls;
            self.calls += 1;
            if self.fail == Some(call) { return Err("encode: scripted failure".into()); }
            if self.skip.contains(&call) { self.force = false; return Ok(taken); }
            let idr = self.force || self.since >= self.period;
            self.force = false;
            self.since = if idr { 1 } else { self.since + 1 };
            au.extend_from_slice(if idr { IDR } else { P });
            Ok(taken)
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

    fn parsed(a: &[&str]) -> Options { Options::parse(&a.iter().map(|s| s.to_string()).collect::<Vec<_>>()) }

    #[test]
    fn openh264_unless_vaapi_is_asked_for() {
        assert_eq!(parsed(&[]).encoder, "openh264");
        assert_eq!(parsed(&["-encoder", "nvenc"]).encoder, "openh264");
        let o = parsed(&["-encoder", "vaapi", "-vaapi-device", "/dev/dri/renderD129"]);
        assert_eq!((o.encoder.as_str(), o.vaapi_device.as_str()), ("vaapi", "/dev/dri/renderD129"));
        assert_eq!(parsed(&["-encoder", "vaapi"]).vaapi_device, crate::vaapi::DEFAULT_DEVICE);
        // Both plan 306 switches together, each still off unless named.
        let both = parsed(&["-skip-still", "-encoder", "vaapi"]);
        assert!(both.skip_still && both.encoder == "vaapi");
    }

    const SW: usize = 64;
    const SH: usize = 64;

    /// The screen's encoder with VA-API asked for, `start` standing in for Vaapi::start; and how often it was called.
    fn screen_with(o: &Options, start: impl FnMut(usize, usize) -> Result<Vaapi, String> + 'static) -> Screen {
        Screen::with(encoder(o).unwrap(), true, Box::new(start), Duration::from_millis(20), "test")
    }

    fn counting(starts: &std::rc::Rc<std::cell::Cell<u32>>, mut f: impl FnMut(usize, usize) -> Result<Vaapi, String> + 'static)
        -> impl FnMut(usize, usize) -> Result<Vaapi, String> + 'static {
        let starts = starts.clone();
        move |w, h| { starts.set(starts.get() + 1); f(w, h) }
    }

    #[test]
    fn vaapi_that_cannot_start_gives_way_to_openh264_once_with_a_keyframe() {
        for skip_still in [false, true] {
            let o = opts(15, skip_still);
            let starts = std::rc::Rc::new(std::cell::Cell::new(0));
            let mut enc = screen_with(&o, counting(&starts, |_, _| Err("no /dev/dri/renderD128".into())));
            let mut f = Frames::new(&o);
            let tick = Duration::from_nanos(1_000_000_000 / 15);
            let base = Instant::now();
            let mut src = vec![40u8; SW * SH * 4];
            let mut got: Vec<(u32, bool)> = Vec::new();
            for i in 0..20u32 {
                src[(i as usize % SH) * SW * 4] ^= 0xff;
                let mut sink = |au: &[u8], _: Duration| { got.push((i, is_key(au))); Delivery::Sent };
                assert!(f.step(&src, SW, SH, base + tick * i, tick * i, i == 10, &mut enc, &mut sink).unwrap());
            }
            assert_eq!(starts.get(), 1, "skip {skip_still}: VA-API is tried once, not on every frame or keyframe");
            assert_eq!(enc.used, "openh264");
            assert_eq!(got.first(), Some(&(0, true)), "skip {skip_still}: OpenH264's first frame is an IDR: {got:?}");
            assert!(got.contains(&(10, true)), "skip {skip_still}: a request after the fallback is an OpenH264 IDR: {got:?}");
        }
    }

    #[test]
    fn vaapi_asked_for_where_it_cannot_run_streams_openh264_on_every_platform() {
        // The real start (Screen::new), not a stand-in: on Linux the device is missing; on Windows (DXGI, plan 306)
        // VA-API does not exist. Either way the stream goes on through OpenH264, starting with an IDR.
        let o = parsed(&["-encoder", "vaapi", "-vaapi-device", "/nonexistent/renderD128", "-fps", "15"]);
        let mut enc = Screen::new(&o, "test").unwrap();
        let mut f = Frames::new(&o);
        let tick = Duration::from_nanos(1_000_000_000 / 15);
        let base = Instant::now();
        let src = vec![40u8; SW * SH * 4];
        let mut got = Vec::new();
        for i in 0..3u32 {
            let mut sink = |au: &[u8], _: Duration| { got.push(is_key(au)); Delivery::Sent };
            assert!(f.step(&src, SW, SH, base + tick * i, tick * i, false, &mut enc, &mut sink).unwrap());
        }
        assert_eq!(enc.used, "openh264");
        assert!(!enc.want_hw, "VA-API is given up for the run, not tried again on every frame");
        assert_eq!(got.first(), Some(&true), "OpenH264's first frame is an IDR: {got:?}");
    }

    /// An asynchronous encoder: nothing for the first frame, then that frame's picture and the second's together.
    struct Late { calls: u32, first: Option<Instant>, more: VecDeque<(Vec<u8>, Instant)> }

    impl Codec for Late {
        fn force_idr(&mut self) {}
        fn encode_planes(&mut self, _: (&[u8], &[u8], &[u8]), _: usize, _: usize, taken: Instant, _: Duration, au: &mut Vec<u8>) -> Result<Instant, String> {
            self.calls += 1;
            match self.calls {
                1 => { self.first = Some(taken); Ok(taken) }
                2 => { au.extend_from_slice(IDR); self.more.push_back((P.to_vec(), taken)); Ok(self.first.unwrap()) }
                _ => { au.extend_from_slice(P); Ok(taken) }
            }
        }
        fn next_unit(&mut self, au: &mut Vec<u8>) -> Option<Instant> {
            let (unit, made) = self.more.pop_front()?;
            au.clear();
            au.extend_from_slice(&unit);
            Some(made)
        }
    }

    #[test]
    fn a_late_picture_keeps_its_own_time_and_the_tally_adds_up() {
        let tick = Duration::from_nanos(1_000_000_000 / 15);
        for stop_at in [None, Some(0usize)] {
            let o = opts(15, false);
            let mut f = Frames::new(&o);
            let mut codec = Late { calls: 0, first: None, more: VecDeque::new() };
            let base = Instant::now();
            let src = screen();
            let mut got: Vec<(Duration, bool)> = Vec::new();
            for i in 0..3u32 {
                let mut sink = |au: &[u8], at: Duration| {
                    let n = got.len();
                    got.push((at, is_key(au)));
                    if Some(n) == stop_at { Delivery::Stop } else { Delivery::Sent }
                };
                let go = f.step(&src, W, H, base + tick * i, tick * i, false, &mut codec, &mut sink).unwrap();
                if !go { break; }
            }
            let t = &f.tally;
            assert_eq!(t.encoded + t.late, t.codec_skipped + t.emitted + t.dropped + t.unsent, "{t:?}");
            assert_eq!((t.codec_skipped, t.late), (1, 1), "{t:?}");
            if stop_at.is_none() {
                // Frame 0's picture is sent with frame 0's time, not frame 1's; frame 1's follows at once.
                assert_eq!(got, vec![(Duration::ZERO, true), (tick, false), (tick * 2, false)]);
                assert_eq!(t.emitted, 3);
                assert!(f.gop.is_none());
            } else {
                // The sink stopped on the first of the two: the second is unsent too, and the loop ends.
                assert_eq!(got, vec![(Duration::ZERO, true)]);
                assert_eq!((t.emitted, t.unsent), (0, 2));
            }
        }
    }

    #[test]
    fn the_done_line_keeps_mains_counts_and_adds_the_encoders() {
        // main's -skip-still done line (#272) with every count it had, unsent among them, and this change's encoder
        // and late beside them, from a run where a late unit was stopped unsent.
        let tick = Duration::from_nanos(1_000_000_000 / 15);
        let o = opts(15, true);
        let mut f = Frames::new(&o);
        let mut codec = Late { calls: 0, first: None, more: VecDeque::new() };
        let base = Instant::now();
        let mut src = screen();
        let mut n = 0;
        for i in 0..2u32 {
            dirty(&mut src, i as usize);
            let mut sink = |_: &[u8], _: Duration| { n += 1; if n == 1 { Delivery::Sent } else { Delivery::Stop } };
            if !f.step(&src, W, H, base + tick * i, tick * i, false, &mut codec, &mut sink).unwrap() { break; }
        }
        let d = f.tally.done(crate::rusage().0, true, "vaapi");
        let keys: Vec<&str> = d.as_object().unwrap().keys().map(String::as_str).collect();
        for k in ["skip_still", "frames", "still_skipped", "failed", "encoded", "codec_skipped", "emitted", "dropped", "unsent",
            "rows_converted_pct", "frame_ms_p50", "frame_ms_p99", "cpu_ms_per_frame", "max_rss_kb", "encoder", "late"] {
            assert!(keys.contains(&k), "{k} missing from the done line: {d}");
        }
        assert_eq!((d["frames"].as_u64(), d["encoded"].as_u64(), d["codec_skipped"].as_u64()), (Some(2), Some(2), Some(1)), "{d}");
        assert_eq!((d["emitted"].as_u64(), d["unsent"].as_u64(), d["late"].as_u64()), (Some(1), Some(1), Some(1)), "{d}");
        assert_eq!((d["encoder"].as_str(), d["skip_still"].as_bool()), (Some("vaapi"), Some(true)), "{d}");
        assert!(d["max_rss_kb"].as_i64().unwrap() > 0 && d["cpu_ms_per_frame"].as_f64().unwrap() >= 0.0, "{d}");
    }

    // A stand-in ffmpeg in sh: unix only, as VA-API is.
    #[cfg(unix)]
    #[test]
    fn skip_still_keeps_its_wall_clock_keyframe_on_vaapi() {
        // A stand-in ffmpeg that answers every frame and never makes an IDR of its own after its first: the 2 s
        // keyframe under -skip-still (main's rule) must come from starting it again, on a still screen too.
        let fps = 15;
        let o = opts(fps, true);
        let starts = std::rc::Rc::new(std::cell::Cell::new(0));
        let mut enc = screen_with(&o, counting(&starts, |w, h| Ok(crate::vaapi::stub(&crate::vaapi::keeps_up(w, h), w, h, Duration::from_secs(5)))));
        let mut f = Frames::new(&o);
        let tick = Duration::from_nanos(1_000_000_000 / fps as u64);
        let base = Instant::now();
        let src = vec![40u8; SW * SH * 4];
        let mut idrs = Vec::new();
        for i in 0..fps * 5 {
            let mut sink = |au: &[u8], at: Duration| { if is_key(au) { idrs.push(at); } Delivery::Sent };
            assert!(f.step(&src, SW, SH, base + tick * i, tick * i, false, &mut enc, &mut sink).unwrap());
        }
        assert_eq!(enc.used, "vaapi");
        assert_eq!(idrs.first(), Some(&Duration::ZERO), "{idrs:?}");
        for pair in idrs.windows(2) {
            assert!(pair[1] - pair[0] <= KEYFRAME_EVERY + tick, "{:?} between keyframes: {idrs:?}", pair[1] - pair[0]);
        }
        assert!(idrs.len() >= 3, "5 s with {} keyframes: {idrs:?}", idrs.len());
        assert_eq!(starts.get() as usize, idrs.len(), "each keyframe is a fresh ffmpeg");
        assert!(f.tally.still_skipped > 0, "{:?}", f.tally);
    }

    // A stand-in ffmpeg in sh: unix only, as VA-API is.
    #[cfg(unix)]
    #[test]
    fn a_stalled_vaapi_hands_the_stream_to_openh264_with_a_keyframe() {
        let o = opts(15, false);
        let mut enc = screen_with(&o, |w, h| Ok(crate::vaapi::stub("exec cat >/dev/null", w, h, Duration::from_millis(200))));
        let mut f = Frames::new(&o);
        let tick = Duration::from_nanos(1_000_000_000 / 15);
        let base = Instant::now();
        let mut src = vec![40u8; SW * SH * 4];
        let mut got: Vec<(&'static str, bool)> = Vec::new();
        let mut i = 0u32;
        while got.last().map(|g| g.0) != Some("openh264") {
            assert!(base.elapsed() < Duration::from_secs(3), "VA-API still holds a silent stream after 3 s: {got:?}");
            src[(i as usize % SH) * SW * 4] ^= 0xff;
            let mut units = Vec::new();
            let mut sink = |au: &[u8], _: Duration| { units.push(is_key(au)); Delivery::Sent };
            assert!(f.step(&src, SW, SH, base + tick * i, tick * i, false, &mut enc, &mut sink).unwrap());
            got.extend(units.into_iter().map(|k| (enc.used, k)));
            i += 1;
        }
        assert_eq!(got.first(), Some(&("vaapi", true)), "{got:?}");
        assert_eq!(got.last(), Some(&("openh264", true)), "OpenH264 takes over with an IDR: {got:?}");
    }

    // DXGI before its first frame (dxgi.rs): a tick gives nothing new (a 500 ms timeout, a lost duplication, a pointer-only
    // update) or a whole picture copied into the kept frame. The kept frame and its gate are dxgi.rs's own (pixels::Kept),
    // fed here as dxgi.rs feeds them, so these run on every platform.
    const PW: usize = 64;
    const PH: usize = 48;
    struct Ticks { kept: crate::pixels::Kept, script: VecDeque<Option<Vec<u8>>>, asked: u32 }
    impl Source for Ticks {
        fn paths(&self) -> (&'static str, &'static str) { ("ticks", "none") }
        fn picture(&mut self, max_width: usize) -> Result<Option<(&[u8], usize, usize)>, String> {
            self.asked += 1;
            // A loop that never ends fails here rather than hanging.
            if self.asked > 300 { return Err("still asked for a picture after 300 ticks".into()); }
            // Past the script every tick times out.
            let changed = match self.script.pop_front().flatten() { Some(p) => { self.kept.copy(&p, PW * 4, (0, PH)); true } None => false };
            Ok(self.kept.view(changed, max_width))
        }
    }
    fn ticks(script: Vec<Option<Vec<u8>>>) -> Ticks {
        let mut kept = crate::pixels::Kept::default();
        kept.resize(PW, PH);
        Ticks { kept, script: script.into(), asked: 0 }
    }
    /// A known screen: its top half light grey, its bottom half dark grey.
    fn known() -> Vec<u8> {
        (0..PH).flat_map(|y| { let v = if y < PH / 2 { 200 } else { 60 }; std::iter::repeat([v, v, v, 0xff]).take(PW).flatten() }).collect()
    }
    /// Runs produce on `src`; answers what it returned and every access unit it sent, stopping after `keep` of them.
    fn run_ticks(o: &Options, src: &mut Ticks, first_within: Duration, keep: usize) -> (Result<Stats, String>, Vec<Vec<u8>>) {
        let mut sent: Vec<Vec<u8>> = Vec::new();
        let r = produce_from(o, src, Screen::new(o, "test").unwrap(), first_within, &AtomicBool::new(false), "test", |au, _| {
            sent.push(au.to_vec());
            if sent.len() >= keep { Delivery::Stop } else { Delivery::Sent }
        });
        (r, sent)
    }

    #[test]
    fn the_first_picture_sent_is_the_screen_not_the_black_before_it() {
        let o = opts(30, false);
        let mut src = ticks(vec![None, None, Some(known())]);
        let (r, sent) = run_ticks(&o, &mut src, FIRST_PICTURE_WITHIN, 1);
        assert!(r.is_ok(), "{:?}", r.err());
        assert_eq!(src.asked, 3, "the timeouts before the first frame were not waited through");
        assert_eq!(sent.len(), 1);
        // The first unit sent decodes to the known screen: light above, dark below, not black (Y 16) anywhere.
        use openh264::formats::YUVSource;
        let mut dec = openh264::decoder::Decoder::new().unwrap();
        let pic = dec.decode(&sent[0]).unwrap().expect("the first unit sent is a whole picture");
        assert_eq!(pic.dimensions(), (PW, PH));
        let (stride, _, _) = pic.strides();
        let band = |rows: std::ops::Range<usize>| {
            let n = rows.len() * PW;
            rows.flat_map(|y| pic.y()[y * stride..y * stride + PW].to_vec()).map(|v| v as usize).sum::<usize>() / n
        };
        let (mut py, mut pu, mut pv) = (Vec::new(), Vec::new(), Vec::new());
        crate::yuv::bgrx_to_i420_rows(&known(), PW, PH, 0..PH, &mut py, &mut pu, &mut pv);
        let (top, bottom) = (py[0] as usize, py[(PH - 1) * PW] as usize);
        let (got_top, got_bottom) = (band(0..PH / 2 - 2), band(PH / 2 + 2..PH));
        assert!(got_top.abs_diff(top) <= 6 && got_bottom.abs_diff(bottom) <= 6,
            "the first picture sent is Y {got_top}/{got_bottom}, the screen is {top}/{bottom}");
    }

    #[test]
    fn a_run_that_only_timed_out_fails_and_sends_nothing() {
        // -seconds ends with no picture (four 500 ms timeouts in `-seconds 2` on DXGI): a failure, not a black recording.
        let mut o = opts(30, false);
        o.seconds = 0.2;
        let mut src = ticks(Vec::new());
        let (r, sent) = run_ticks(&o, &mut src, FIRST_PICTURE_WITHIN, usize::MAX);
        assert!(sent.is_empty(), "{} units sent from a screen that gave no picture", sent.len());
        assert!(r.as_ref().is_err_and(|e| e.contains("no picture")), "a run without a picture ended {:?}", r.map(|s| s.size));
        assert!(src.asked > 1);
        // Without -seconds, the first picture's deadline ends it the same way.
        o.seconds = 0.0;
        let mut src = ticks(Vec::new());
        let (r, sent) = run_ticks(&o, &mut src, Duration::from_millis(100), usize::MAX);
        assert!(sent.is_empty() && r.as_ref().is_err_and(|e| e.contains("no picture")), "an endless run without a picture: {:?}", r.map(|s| s.size));
        // After a picture, a timeout keeps the last one standing and -seconds ends the run as it should.
        o.seconds = 0.2;
        let mut src = ticks(vec![Some(known())]);
        let (r, sent) = run_ticks(&o, &mut src, FIRST_PICTURE_WITHIN, usize::MAX);
        assert!(r.is_ok() && sent.len() > 1, "{:?}, {} sent", r.err(), sent.len());
    }
}
