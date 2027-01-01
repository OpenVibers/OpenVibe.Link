//! ov-desk: the Rust desk helper of a lent desktop. It speaks the protocol of Link's Go helper (`openvibe-link
//! desk-display`, internal/deskdisplay) exactly, so the computer plugin can run either:
//!
//!   ov-desk desk-display WIDTH HEIGHT APPS_JSON     (the plugin's pipe on fds 3 and 4)
//!   ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-skip-still] [-encoder openh264|vaapi]   (live H.264 on stdout)
//!   ov-desk bench [-display :97] [-seconds 60] [-fps 30] [-width 0] [-moves 2000]
//!   ov-desk bench-h264 [-display :0] [-seconds 10] [-fps 15] [-skip-still] [-encoder openh264|vaapi]   (the live screen's encoder timed)
//!
//! Why Rust (2026-11-17, the owner: "use rust … for the most ultimate maximized optimized efficient agent workers"): on
//! the same loop and the same libjpeg-turbo it measured less CPU a frame and less memory than the Go helper (the race
//! in docs/computer.md), and its platform bindings are the way to native capture on Windows and macOS.
//!
//! On Windows only `stream` is built so far (plan 306): the screen through DXGI Desktop Duplication.
#[cfg(unix)]
mod display;
#[cfg(unix)]
mod annexb;
#[cfg(target_os = "linux")] // its pipe is Linux's pipe2
mod browser;
mod damage;
#[cfg(windows)]
mod dxgi;
#[cfg(unix)]
mod keys;
mod pixels;
#[cfg(unix)]
mod publish;
#[cfg(any(test, target_os = "macos"))]
mod quartz;
#[cfg(unix)]
mod serve;
#[cfg(unix)]
mod shots;
mod stream;
mod vaapi;
mod yuv;

#[cfg(unix)]
use std::os::fd::FromRawFd;
#[cfg(unix)]
use std::time::{Duration, Instant};

#[cfg(windows)]
const USAGE: &str = "usage: ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-seconds 0] [-skip-still]\n";
#[cfg(unix)]
const USAGE: &str = "usage: ov-desk desk-display WIDTH HEIGHT APPS_JSON
       ov-desk stream [-display :0] [-fps 15] [-max-width 1600] [-kbps 2500] [-seconds 0] [-skip-still] [-encoder openh264|vaapi]
       ov-desk shots [-display :0] [-idle-seconds 60]
       ov-desk bench [-display :0] [-seconds 10] [-fps 30] [-width 0] [-moves 2000]
       ov-desk bench-h264 [-display :0] [-seconds 10] [-fps 15] [-skip-still] [-encoder openh264|vaapi]
";

#[cfg(unix)]
fn arg(args: &[String], name: &str) -> Option<String> {
    args.iter().position(|x| x == name).and_then(|i| args.get(i + 1)).cloned()
}

/// The p-th share (0..1) of v, sorted; 0 for none. `bench` and the `done` line of `stream` use it.
fn pct(v: &[f64], p: f64) -> f64 {
    if v.is_empty() { return 0.0; }
    let mut s = v.to_vec();
    s.sort_by(|a, b| a.partial_cmp(b).unwrap_or(std::cmp::Ordering::Equal));
    s[(p * (s.len() - 1) as f64) as usize]
}

/// The whole process's CPU time so far in ms (user and system) and its peak memory in KB.
#[cfg(unix)]
fn rusage() -> (f64, i64) { rusage_of(libc::RUSAGE_SELF) }

/// CPU milliseconds and peak memory (KB) of this process, or of its waited-for children (ffmpeg, for VA-API). Linux gives
/// ru_maxrss in KB, macOS in bytes (getrusage(2)), so max_rss_kb and ffmpeg_max_rss_kb mean the same on both.
#[cfg(unix)]
fn rusage_of(who: libc::c_int) -> (f64, i64) {
    let mut ru: libc::rusage = unsafe { std::mem::zeroed() };
    unsafe { libc::getrusage(who, &mut ru) };
    ((ru.ru_utime.tv_sec + ru.ru_stime.tv_sec) as f64 * 1000.0 + (ru.ru_utime.tv_usec + ru.ru_stime.tv_usec) as f64 / 1000.0,
     maxrss_kb(ru.ru_maxrss as i64, MAXRSS_IN_BYTES))
}

#[cfg(unix)]
const MAXRSS_IN_BYTES: bool = cfg!(any(target_os = "macos", target_os = "ios"));

#[cfg(unix)]
fn maxrss_kb(raw: i64, in_bytes: bool) -> i64 { if in_bytes { raw / 1024 } else { raw } }

/// The same on Windows, for the `done` line of `stream`: kernel and user time (100 ns units) and the peak working set.
/// A call Windows refuses counts as 0.
#[cfg(windows)]
fn rusage() -> (f64, i64) {
    use windows::Win32::Foundation::FILETIME;
    use windows::Win32::System::ProcessStatus::{GetProcessMemoryInfo, PROCESS_MEMORY_COUNTERS};
    use windows::Win32::System::Threading::{GetCurrentProcess, GetProcessTimes};
    let ticks = |t: FILETIME| ((t.dwHighDateTime as u64) << 32 | t.dwLowDateTime as u64) as f64 / 10_000.0;
    let (mut created, mut exited, mut kernel, mut user) = (FILETIME::default(), FILETIME::default(), FILETIME::default(), FILETIME::default());
    let cb = std::mem::size_of::<PROCESS_MEMORY_COUNTERS>() as u32;
    let mut mem = PROCESS_MEMORY_COUNTERS { cb, ..Default::default() };
    unsafe {
        let me = GetCurrentProcess();
        let cpu = if GetProcessTimes(me, &mut created, &mut exited, &mut kernel, &mut user).is_ok() { ticks(kernel) + ticks(user) } else { 0.0 };
        let peak = if GetProcessMemoryInfo(me, &mut mem, cb).is_ok() { (mem.PeakWorkingSetSize / 1024) as i64 } else { 0 };
        (cpu, peak)
    }
}

/// One picture of an X display, as the computer plugin's `screen` sends it (Link v0.78): JPEG at most max_width wide and
/// max_bytes long (quality, then width, step down as the plugin's own encoder does), as one JSON line on stdout:
/// {"format":"jpeg","width":W,"height":H,"content_b64":"…"}. It replaces a forked screenshot tool writing a PNG that the
/// plugin opened, shrank and encoded again with Pillow.
#[cfg(unix)]
fn shot(args: &[String]) -> i32 {
    let disp = arg(args, "-display").or_else(|| std::env::var("DISPLAY").ok().filter(|d| !d.is_empty())).unwrap_or_else(|| ":0".into());
    let num = |n: &str, d: f64| arg(args, n).and_then(|v| v.parse::<f64>().ok()).unwrap_or(d);
    let (max_width, max_bytes) = (num("-max-width", 1280.0).max(64.0) as usize, num("-max-bytes", 300.0 * 1024.0).max(16.0 * 1024.0) as usize);
    let mut d = match display::Display::open(&disp) { Ok(d) => d, Err(e) => { eprintln!("ov-desk shot: {e}"); return 1; } };
    match d.shot(max_width, max_bytes) {
        Ok((pic, w, h)) => {
            use base64::Engine;
            let b64 = base64::engine::general_purpose::STANDARD.encode(&pic);
            println!("{{\"format\":\"jpeg\",\"width\":{w},\"height\":{h},\"content_b64\":\"{b64}\"}}");
            0
        }
        Err(e) => { eprintln!("ov-desk shot: {e}"); 1 }
    }
}

/// The desk loop timed: shots at a pace (or flat out), then pointer moves; one JSON line.
#[cfg(unix)]
fn bench(args: &[String]) -> i32 {
    let disp = arg(args, "-display").unwrap_or_else(|| ":0".into());
    let num = |n: &str, d: f64| arg(args, n).and_then(|v| v.parse::<f64>().ok()).unwrap_or(d);
    let (secs, fps, width, moves) = (num("-seconds", 10.0), num("-fps", 30.0), num("-width", 0.0) as usize, num("-moves", 2000.0) as usize);
    let mut d = match display::Display::open(&disp) { Ok(d) => d, Err(e) => { eprintln!("{e}"); return 1; } };
    for _ in 0..10 { if let Err(e) = d.shot(width, 0) { eprintln!("{e}"); return 1; } }
    let (mut frames, mut bytes) = (Vec::new(), 0usize);
    let (cpu0, _) = rusage();
    let start = Instant::now();
    let end = start + Duration::from_secs_f64(secs);
    let mut next = start;
    while Instant::now() < end {
        let t0 = Instant::now();
        let (pic, _, _) = match d.shot(width, 0) { Ok(p) => p, Err(e) => { eprintln!("{e}"); return 1; } };
        frames.push(t0.elapsed().as_secs_f64() * 1000.0);
        bytes += pic.len();
        if fps > 0.0 {
            next += Duration::from_secs_f64(1.0 / fps);
            let now = Instant::now();
            if next > now { std::thread::sleep(next - now); }
        }
    }
    let wall = start.elapsed().as_secs_f64();
    let (cpu1, rss) = rusage();
    let mut mv = Vec::new();
    for i in 0..moves {
        let t0 = Instant::now();
        if d.move_to(((i * 37) % d.width) as i64, ((i * 53) % d.height) as i64).is_err() { eprintln!("move failed"); return 1; }
        mv.push(t0.elapsed().as_secs_f64() * 1000.0);
    }
    let (capture, encoder) = d.paths();
    let n = frames.len() as f64;
    println!("{}", serde_json::json!({
        "lang": "rust", "capture": capture, "encoder": encoder, "width": width, "fps": fps, "frames": frames.len(),
        "frames_per_s": n / wall, "frame_ms_p50": pct(&frames, 0.5), "frame_ms_p90": pct(&frames, 0.9), "frame_ms_p99": pct(&frames, 0.99),
        "frame_ms_max": pct(&frames, 1.0), "cpu_ms_per_frame": (cpu1 - cpu0) / n, "cpu_pct_of_core": (cpu1 - cpu0) / (wall * 1000.0) * 100.0,
        "max_rss_kb": rss, "jpeg_kb_avg": bytes as f64 / n / 1024.0, "move_ms_p50": pct(&mv, 0.5), "move_ms_p99": pct(&mv, 0.99),
    }));
    0
}

/// The live screen's encoder timed (plan 306): `stream` for -seconds into nothing, one JSON line with bench's keys, so
/// OpenH264 and VA-API compare like for like. A frame's time runs from its capture to its encoded access unit; CPU and
/// peak memory count ffmpeg's too (`ffmpeg_max_rss_kb`), since VA-API's work happens there.
#[cfg(unix)]
fn bench_h264(args: &[String]) -> i32 {
    let mut o = stream::Options::parse(args);
    if o.seconds == 0.0 { o.seconds = 10.0; }
    let (cpu0, _) = rusage();
    let (kids0, _) = rusage_of(libc::RUSAGE_CHILDREN);
    let (mut bytes, start) = (0usize, Instant::now());
    let st = match stream::produce(&o, &std::sync::atomic::AtomicBool::new(false), "bench-h264", |au, _| { bytes += au.len(); stream::Delivery::Sent }) {
        Ok(st) => st,
        Err(e) => { eprintln!("ov-desk bench-h264: {e}"); return 1; }
    };
    let wall = start.elapsed().as_secs_f64();
    let ((cpu1, rss), (kids1, kids_rss)) = (rusage(), rusage_of(libc::RUSAGE_CHILDREN));
    let (f, n) = (&st.frame_ms, st.frame_ms.len().max(1) as f64);
    let cpu = cpu1 - cpu0 + kids1 - kids0;
    println!("{}", serde_json::json!({
        "lang": "rust", "capture": st.capture, "encoder_asked": o.encoder, "encoder": st.encoder, "width": st.size.0, "height": st.size.1,
        "fps": o.fps, "kbps": o.kbps, "frames": f.len(), "frames_per_s": f.len() as f64 / wall, "frame_ms_p50": pct(f, 0.5),
        "frame_ms_p90": pct(f, 0.9), "frame_ms_p99": pct(f, 0.99), "frame_ms_max": pct(f, 1.0), "cpu_ms_per_frame": cpu / n,
        "cpu_pct_of_core": cpu / (wall * 1000.0) * 100.0, "max_rss_kb": rss, "ffmpeg_max_rss_kb": kids_rss, "kb_per_frame": bytes as f64 / n / 1024.0,
    }));
    0
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let code = match args.get(1).map(String::as_str) {
        #[cfg(unix)]
        Some("desk-display") => {
            if args.len() != 5 { eprint!("{USAGE}"); std::process::exit(2); }
            let (w, h) = (args[2].parse::<usize>().unwrap_or(0), args[3].parse::<usize>().unwrap_or(0));
            if !(320..=7680).contains(&w) || !(240..=4320).contains(&h) { eprint!("{USAGE}"); std::process::exit(2); }
            let apps = match serve::parse_apps(&args[4]) { Ok(a) => a, Err(e) => { eprintln!("desk-display: {e}"); std::process::exit(2); } };
            // fds 3 and 4 are the plugin's pipe.
            let ok = unsafe { libc::fcntl(3, libc::F_GETFD) } >= 0 && unsafe { libc::fcntl(4, libc::F_GETFD) } >= 0;
            if !ok { eprintln!("desk-display: fds 3 and 4 are the plugin's pipe"); std::process::exit(2); }
            let (input, output) = unsafe { (std::fs::File::from_raw_fd(3), std::fs::File::from_raw_fd(4)) };
            match serve::serve(w, h, apps, input, output) { Ok(()) => 0, Err(e) => { eprintln!("desk-display: {e}"); 1 } }
        }
        #[cfg(unix)]
        Some("bench") => bench(&args[2..]),
        #[cfg(unix)]
        Some("bench-h264") => bench_h264(&args[2..]),
        #[cfg(unix)]
        Some("shot") => shot(&args[2..]),
        #[cfg(unix)]
        Some("shots") => shots::run(&args[2..]),
        Some("stream") => match stream::run(&stream::Options::parse(&args[2..])) { Ok(()) => 0, Err(e) => { eprintln!("ov-desk stream: {e}"); 1 } },
        #[cfg(target_os = "linux")]
        Some("browser") => browser::run(&args[2..]),
        #[cfg(unix)]
        Some("publish") => match publish::Options::parse(&args[2..]).and_then(publish::run) { Ok(c) => c, Err(e) => { eprintln!("ov-desk publish: {e}"); 1 } },
        Some("--version") | Some("version") => { println!("ov-desk {}", env!("CARGO_PKG_VERSION")); 0 }
        _ => { eprint!("{USAGE}"); 2 }
    };
    std::process::exit(code);
}

#[cfg(test)]
mod tests {
    #[cfg(unix)]
    use super::*;

    #[cfg(unix)]
    #[test]
    fn peak_memory_is_in_kb_on_macos_as_on_linux() {
        // 50 MB peak: Linux's getrusage says 51200 (KB), macOS's 52428800 (bytes); both are 51200 KB.
        assert_eq!(maxrss_kb(51200, false), 51200);
        assert_eq!(maxrss_kb(52_428_800, true), 51200);
        assert_eq!(MAXRSS_IN_BYTES, cfg!(target_os = "macos"));
        let (_, kb) = rusage();
        assert!(kb > 0 && kb < 64 * 1024 * 1024, "peak memory {kb} KB is not in KB");
        // bench-h264's ffmpeg_max_rss_kb goes through the same conversion (0 before any child was waited for).
        let (_, kids) = rusage_of(libc::RUSAGE_CHILDREN);
        assert!((0..64 * 1024 * 1024).contains(&kids), "children's peak memory {kids} KB is not in KB");
    }

    /// The `done` line's CPU and memory come from this process on every platform (getrusage, or GetProcessTimes and the
    /// peak working set on Windows), not a 0 standing in for them.
    #[test]
    fn rusage_measures_this_process() {
        let (cpu0, peak) = super::rusage();
        assert!(peak > 1024, "peak memory {peak} KB");
        let start = std::time::Instant::now();
        let mut x = 1u64;
        while super::rusage().0 <= cpu0 && start.elapsed() < std::time::Duration::from_secs(5) {
            for _ in 0..100_000 { x = std::hint::black_box(x.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1)); }
        }
        assert!(super::rusage().0 > cpu0, "no CPU time counted after {:?} of work", start.elapsed());
    }
}
