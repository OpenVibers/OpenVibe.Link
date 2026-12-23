//! `ov-desk stream`: the screen as live H.264 (Annex B) on stdout, for the Link's screen stream (`screen_stream`). The
//! Link's core reads it as a video.CommandSource and publishes it over WHIP, as it does rpicam-vid or ffmpeg.
//!
//! Before this the screen stream was 1 to 5 JPEG pictures a second, each made by forking a screenshot tool, re-encoded
//! by ffmpeg (or the core's uncompressed fallback). Here the screen is read through MIT-SHM and encoded in-process by
//! OpenH264 in its screen-content mode (made for desktops: text stays sharp, still areas cost almost nothing), at 15 a
//! second by default, with a keyframe every 2 seconds and one at once on SIGUSR1 (the core's RequestKeyframe: a PLI or a
//! new viewer).
//!
//!   ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-seconds 0] [-encoder openh264|vaapi]
//!
//! `-encoder vaapi` (plan 306, off by default) encodes on the GPU through VA-API (vaapi.rs, `-vaapi-device`). Where
//! VA-API cannot start or stops, OpenH264 carries on from the next frame, with a keyframe.
//!
//! It ends when stdout closes (the core stopped reading), on SIGTERM, or after -seconds.
use crate::display::Display;
use crate::vaapi::Vaapi;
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
pub struct Options {
    pub display: String, pub fps: u32, pub max_width: usize, pub kbps: u32, pub seconds: f64,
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
            encoder: if get("-encoder").as_deref() == Some("vaapi") { "vaapi".into() } else { "openh264".into() },
            vaapi_device: get("-vaapi-device").unwrap_or_else(|| crate::vaapi::DEFAULT_DEVICE.into()),
        }
    }
}

/// H.264 wants even sizes for its 4:2:0 picture: the last row or column is dropped when it is odd.
fn even(v: usize) -> usize { v & !1 }

pub fn run(o: &Options) -> Result<(), String> {
    unsafe { libc::signal(libc::SIGUSR1, on_keyframe_signal as *const () as libc::sighandler_t) };
    let mut out = std::io::stdout().lock();
    // One whole access unit, written whole (the crate's own write takes a short write as an error). The core closing its
    // end is how a stream normally stops.
    produce(o, &KEYFRAME, "stream", |au, _at| out.write_all(au).is_ok() && out.flush().is_ok()).map(|_| ())
}

/// How a run went: the paths it took and each access unit's time from capture to encoded (`ov-desk bench-h264`).
pub struct Stats { pub capture: &'static str, pub encoder: &'static str, pub size: (usize, usize), pub frame_ms: Vec<f64> }

/// Asks the next frame to be an IDR (a PLI, a new viewer): `ov-desk publish` sets it from the viewer's RTCP.
pub fn request_keyframe() { KEYFRAME.store(true, Ordering::SeqCst); }
pub fn keyframe_flag() -> &'static AtomicBool { &KEYFRAME }

/// The screen, captured and encoded at the paced rate: each access unit goes to `sink` with its time since the start;
/// the loop ends when `sink` says false, after -seconds, or on a capture or encoder error. `stream` and `publish` share it.
pub fn produce(o: &Options, keyframe: &AtomicBool, what: &str, mut sink: impl FnMut(&[u8], Duration) -> bool) -> Result<Stats, String> {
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
    let mut st = Stats { capture, encoder: "openh264", size: (0, 0), frame_ms: Vec::new() };
    // VA-API when asked, until it fails once; OpenH264 above is always ready to take over.
    let mut want_hw = o.encoder == "vaapi";
    let mut hw: Option<Vaapi> = None;
    loop {
        if end.map(|e| Instant::now() >= e).unwrap_or(false) { return Ok(st); }
        let captured = Instant::now();
        let (pix, w, h) = d.frame_bgrx(o.max_width)?;
        let (ew, eh) = (even(w), even(h));
        // The encoder reads tightly packed rows of the even size.
        let src: &[u8] = if ew == w && eh == h { pix } else {
            packed.clear();
            for y in 0..eh { packed.extend_from_slice(&pix[y * w * 4..y * w * 4 + ew * 4]); }
            &packed
        };
        crate::yuv::bgrx_to_i420(src, ew, eh, &mut py, &mut pu, &mut pv);
        let mut key = keyframe.swap(false, Ordering::SeqCst);
        let mut done = false;
        if want_hw {
            // A keyframe request or a new size starts ffmpeg again: its first frame is an IDR with SPS and PPS.
            if key || hw.as_ref().map(|v| v.size != (ew, eh)).unwrap_or(true) {
                drop(hw.take()); // the old ffmpeg ends before the new one opens the device
                hw = match Vaapi::start(&o.vaapi_device, ew, eh, o.fps, o.kbps) {
                    Ok(v) => Some(v),
                    Err(e) => { fallback(what, &e, &mut want_hw); None }
                };
            }
            if let Some(v) = hw.as_mut() {
                match v.encode(&py, &pu, &pv, captured, tick) {
                    Ok(units) => {
                        st.encoder = "vaapi";
                        done = true;
                        for (unit, at) in units {
                            st.frame_ms.push(at.elapsed().as_secs_f64() * 1000.0);
                            if !sink(&unit, start.elapsed()) { return Ok(st); }
                        }
                    }
                    Err(e) => { hw = None; fallback(what, &e, &mut want_hw); key = true; }
                }
            }
        }
        if !said && (done || !want_hw) {
            eprintln!("ov-desk {what}: {ew}×{eh} at {} a second, {} kbit/s, capture {capture}, encoder {}, H.264 screen content", o.fps, o.kbps, if done { "vaapi" } else { "openh264" });
            said = true;
        }
        st.size = (ew, eh);
        if !done {
            st.encoder = "openh264";
            let planes = YUVSlices::new((&py, &pu, &pv), (ew, eh), (ew, ew / 2, ew / 2));
            if key { enc.force_intra_frame(); }
            // Real timestamps: OpenH264's rate control and its keyframe requests go by them (encode() sends 0 every time).
            let at = start.elapsed();
            let bits = enc.encode_at(&planes, Timestamp::from_millis(at.as_millis() as u64)).map_err(|e| format!("encode: {e}"))?;
            au.clear();
            bits.write_vec(&mut au);
            if !au.is_empty() {
                st.frame_ms.push(captured.elapsed().as_secs_f64() * 1000.0);
                if !sink(&au, at) { return Ok(st); }
            }
        }
        next += tick;
        let now = Instant::now();
        if next > now { std::thread::sleep(next - now); } else { next = now; }
    }
}

/// VA-API is given up for this run: said once, and OpenH264 encodes from this frame on.
fn fallback(what: &str, why: &str, want_hw: &mut bool) {
    eprintln!("ov-desk {what}: VA-API unavailable ({why}), OpenH264 instead");
    *want_hw = false;
}

#[cfg(test)]
mod tests {
    use super::*;
    fn opts(a: &[&str]) -> Options { Options::parse(&a.iter().map(|s| s.to_string()).collect::<Vec<_>>()) }

    #[test]
    fn openh264_unless_vaapi_is_asked_for() {
        assert_eq!(opts(&[]).encoder, "openh264");
        assert_eq!(opts(&["-encoder", "nvenc"]).encoder, "openh264");
        let o = opts(&["-encoder", "vaapi", "-vaapi-device", "/dev/dri/renderD129"]);
        assert_eq!((o.encoder.as_str(), o.vaapi_device.as_str()), ("vaapi", "/dev/dri/renderD129"));
        assert_eq!(opts(&["-encoder", "vaapi"]).vaapi_device, crate::vaapi::DEFAULT_DEVICE);
    }

}
