//! `ov-desk shots`: one helper answers many pictures of an X display, so an agent's screenshots (a find, an input's two
//! receipt shots, a look) stop starting a process and opening a display each time. It opens the display once, says
//! `{"ready":true,...}`, then answers one JSON line per request on stdin:
//!
//!   {"id":1,"max_width":1280,"max_bytes":307200}  ->  {"id":1,"ok":true,"format":"jpeg","width":W,"height":H,"content_b64":"…"}
//!   {"op":"stop"}                                  ->  ends
//!
//! It ends when stdin closes (the plugin is gone), on `stop`, or after `-idle-seconds` (60) with no request, so an idle
//! machine keeps no capture buffer. The plugin starts a new one when it next needs a picture.
//!
//! Every picture is of the screen as it is now: the display is asked its size before each one and opened again when
//! the size changed since it was opened (a resolution change), when it cannot say (the X server went away) or after a
//! failed picture, so a kept helper never answers with the old geometry where a fresh `ov-desk shot` would see the new.
use crate::display::Display;
use base64::Engine as _;
use serde_json::{json, Value};
use std::io::{BufRead, BufReader, Read, Write};
use std::os::fd::FromRawFd;
use std::time::Duration;

/// What the helper takes pictures of: an open display, the size it was opened at and the size it has now.
pub trait Screen {
    fn opened_size(&self) -> (usize, usize);
    fn size_now(&self) -> Result<(usize, usize), String>;
    fn shot(&mut self, max_width: usize, max_bytes: usize) -> Result<(Vec<u8>, usize, usize), String>;
}

impl Screen for Display {
    fn opened_size(&self) -> (usize, usize) { (self.width, self.height) }
    fn size_now(&self) -> Result<(usize, usize), String> { Display::size_now(self) }
    fn shot(&mut self, max_width: usize, max_bytes: usize) -> Result<(Vec<u8>, usize, usize), String> { Display::shot(self, max_width, max_bytes) }
}

/// Whether the kept screen still has the size it was opened at (false when it cannot say).
fn current<S: Screen>(s: &S) -> bool {
    matches!(s.size_now(), Ok(now) if now == s.opened_size())
}

/// A picture of the screen as it is now. The kept display is opened again (the old one dropped first: its segment and
/// connection go) when its size changed or cannot be read; a picture during which the size changed is taken once more
/// on a display opened again; a failed picture drops the display, so the next request opens a fresh one.
pub fn shoot_current<S, O>(kept: &mut Option<S>, open: &mut O, max_width: usize, max_bytes: usize) -> Result<(Vec<u8>, usize, usize), String>
where
    S: Screen,
    O: FnMut() -> Result<S, String>,
{
    for _ in 0..2 {
        if !matches!(kept.as_ref(), Some(s) if current(s)) {
            *kept = None;
            *kept = Some(open()?);
        }
        let Some(s) = kept.as_mut() else { continue };
        match s.shot(max_width, max_bytes) {
            Ok(pic) if current(&*s) => return Ok(pic),
            Ok(_) => *kept = None,
            Err(e) => {
                *kept = None;
                return Err(e);
            }
        }
    }
    Err("the screen kept changing size while it was taken".into())
}

/// One request line answered; None when it asks to stop. Widths and byte caps floor as `ov-desk shot`'s do.
pub fn answer<F>(line: &str, shoot: &mut F) -> Option<Value>
where
    F: FnMut(usize, usize) -> Result<(Vec<u8>, usize, usize), String>,
{
    let req: Value = match serde_json::from_str(line) {
        Ok(v) => v,
        Err(_) => return Some(json!({"id": Value::Null, "ok": false, "err": "not a JSON line"})),
    };
    let id = req.get("id").cloned().unwrap_or(Value::Null);
    match req.get("op").and_then(Value::as_str).unwrap_or("shot") {
        "stop" => None,
        "shot" => {
            let mw = req.get("max_width").and_then(Value::as_u64).unwrap_or(1280).max(64) as usize;
            let mb = req.get("max_bytes").and_then(Value::as_u64).unwrap_or(300 * 1024).max(16 * 1024) as usize;
            Some(match shoot(mw, mb) {
                Ok((pic, w, h)) => json!({"id": id, "ok": true, "format": "jpeg", "width": w, "height": h,
                    "content_b64": base64::engine::general_purpose::STANDARD.encode(pic)}),
                Err(e) => json!({"id": id, "ok": false, "err": e}),
            })
        }
        _ => Some(json!({"id": id, "ok": false, "err": "unknown op"})),
    }
}

/// The request loop. `wait` says whether a line can be read before the idle time passes. Returns why it ended:
/// "stopped", "idle" or "closed".
pub fn serve<R, W, P, F>(input: R, out: &mut W, mut wait: P, shoot: &mut F) -> &'static str
where
    R: Read,
    W: Write,
    P: FnMut(&BufReader<R>) -> bool,
    F: FnMut(usize, usize) -> Result<(Vec<u8>, usize, usize), String>,
{
    let mut r = BufReader::new(input);
    let mut line = String::new();
    loop {
        if !wait(&r) {
            return "idle";
        }
        line.clear();
        match r.read_line(&mut line) {
            Ok(0) | Err(_) => return "closed",
            Ok(_) => {}
        }
        if line.trim().is_empty() {
            continue;
        }
        let Some(reply) = answer(line.trim(), shoot) else { return "stopped" };
        let mut b = serde_json::to_vec(&reply).unwrap_or_default();
        b.push(b'\n');
        if out.write_all(&b).and_then(|_| out.flush()).is_err() {
            return "closed";
        }
    }
}

/// Whether fd has a line to read within `idle` (or one is buffered already). A hang-up counts: the read then sees it.
fn ready<R: Read>(r: &BufReader<R>, fd: i32, idle: Duration) -> bool {
    if !r.buffer().is_empty() {
        return true;
    }
    let ms = idle.as_millis().min(i32::MAX as u128) as i32;
    let mut p = libc::pollfd { fd, events: libc::POLLIN, revents: 0 };
    loop {
        let n = unsafe { libc::poll(&mut p, 1, ms) };
        if n < 0 && std::io::Error::last_os_error().kind() == std::io::ErrorKind::Interrupted {
            continue;
        }
        return n > 0;
    }
}

pub fn run(args: &[String]) -> i32 {
    let arg = |name: &str| args.iter().position(|x| x == name).and_then(|i| args.get(i + 1)).cloned();
    let disp = arg("-display").or_else(|| std::env::var("DISPLAY").ok().filter(|d| !d.is_empty())).unwrap_or_else(|| ":0".into());
    let idle = arg("-idle-seconds").and_then(|v| v.parse::<f64>().ok()).unwrap_or(60.0).clamp(1.0, 3600.0);
    let idle = Duration::from_secs_f64(idle);
    let stdout = std::io::stdout();
    let mut out = stdout.lock();
    let d = match Display::open(&disp) {
        Ok(d) => d,
        Err(e) => {
            let _ = writeln!(out, "{}", json!({"ready": false, "error": e}));
            return 1;
        }
    };
    let (capture, encoder) = d.paths();
    let hello = json!({"ready": true, "helper": "ov-desk", "capture": capture, "encoder": encoder});
    if writeln!(out, "{hello}").and_then(|_| out.flush()).is_err() {
        return 1;
    }
    // fd 0 read directly: std's Stdin keeps a buffer of its own that poll cannot see.
    let input = unsafe { std::fs::File::from_raw_fd(0) };
    let mut kept = Some(d);
    let mut open = || Display::open(&disp);
    let why = serve(input, &mut out, |r| ready(r, 0, idle), &mut |w, b| shoot_current(&mut kept, &mut open, w, b));
    eprintln!("ov-desk shots: {why}");
    0
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn one_helper_answers_many_shots_then_stops() {
        let mut calls = Vec::new();
        let mut shoot = |w: usize, b: usize| -> Result<(Vec<u8>, usize, usize), String> {
            calls.push((w, b));
            if w == 999 { Err("no picture".into()) } else { Ok((vec![0xff, 0xd8], w, 100)) }
        };
        let input = "{\"id\":1,\"max_width\":640,\"max_bytes\":20000}\n\n{\"id\":2,\"max_width\":10}\n{\"id\":3,\"max_width\":999}\nnope\n{\"op\":\"stop\"}\n{\"id\":4}\n";
        let mut out = Vec::new();
        let why = serve(Cursor::new(input), &mut out, |_| true, &mut shoot);
        assert_eq!(why, "stopped");
        assert_eq!(calls, vec![(640, 20000), (64, 300 * 1024), (999, 300 * 1024)], "widths and byte caps floor like `shot`; nothing after stop");
        let lines: Vec<Value> = String::from_utf8(out).unwrap().lines().map(|l| serde_json::from_str(l).unwrap()).collect();
        assert_eq!(lines.len(), 4);
        assert_eq!(lines[0], json!({"id": 1, "ok": true, "format": "jpeg", "width": 640, "height": 100, "content_b64": "/9g="}));
        assert_eq!(lines[2], json!({"id": 3, "ok": false, "err": "no picture"}));
        assert_eq!(lines[3]["ok"], json!(false));
    }

    /// A stand-in display: its size is the shared one at open, and a picture is that size.
    struct Fake { opened: (usize, usize), now: std::rc::Rc<std::cell::Cell<Option<(usize, usize)>>>, fail: bool }
    impl Screen for Fake {
        fn opened_size(&self) -> (usize, usize) { self.opened }
        fn size_now(&self) -> Result<(usize, usize), String> { self.now.get().ok_or_else(|| "gone".to_string()) }
        fn shot(&mut self, _: usize, _: usize) -> Result<(Vec<u8>, usize, usize), String> {
            if self.fail { Err("no picture".into()) } else { Ok((vec![0xff, 0xd8], self.opened.0, self.opened.1)) }
        }
    }

    #[test]
    fn geometry_change_opens_the_display_again() {
        let now = std::rc::Rc::new(std::cell::Cell::new(Some((1280, 800))));
        let mut opens = 0;
        let mut kept: Option<Fake> = None;
        let mut open = || -> Result<Fake, String> {
            opens += 1;
            let opened = now.get().ok_or("display gone")?;
            Ok(Fake { opened, now: now.clone(), fail: false })
        };
        let size = |r: Result<(Vec<u8>, usize, usize), String>| r.map(|(_, w, h)| (w, h));
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Ok((1280, 800)));
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Ok((1280, 800)));
        drop(open);
        assert_eq!(opens, 1, "the same size: the kept display");
        // The resolution changes: the next picture is of the new screen, from a display opened again.
        now.set(Some((1920, 1080)));
        let mut open = || -> Result<Fake, String> { opens += 1; Ok(Fake { opened: now.get().ok_or("display gone")?, now: now.clone(), fail: false }) };
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Ok((1920, 1080)));
        assert_eq!(kept.as_ref().map(|k| k.opened), Some((1920, 1080)));
        // The server is gone: no picture from the old connection, and nothing kept.
        now.set(None);
        assert!(shoot_current(&mut kept, &mut open, 640, 0).is_err());
        assert!(kept.is_none());
        now.set(Some((800, 600)));
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Ok((800, 600)));
        drop(open);
        assert_eq!(opens, 4);
        // A failed picture drops the display: the next request opens a fresh one.
        kept.as_mut().unwrap().fail = true;
        let mut open = || -> Result<Fake, String> { opens += 1; Ok(Fake { opened: now.get().unwrap(), now: now.clone(), fail: false }) };
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Err("no picture".to_string()));
        assert!(kept.is_none());
        assert_eq!(size(shoot_current(&mut kept, &mut open, 640, 0)), Ok((800, 600)));
        drop(open);
        assert_eq!(opens, 5);
    }

    #[test]
    fn a_picture_taken_while_the_size_changed_is_taken_again() {
        // The size changes during the picture: that picture is dropped and one is taken from a display opened again.
        struct Racy { opened: (usize, usize), now: std::rc::Rc<std::cell::Cell<Option<(usize, usize)>>>, to: Option<(usize, usize)> }
        impl Screen for Racy {
            fn opened_size(&self) -> (usize, usize) { self.opened }
            fn size_now(&self) -> Result<(usize, usize), String> { self.now.get().ok_or_else(|| "gone".to_string()) }
            fn shot(&mut self, _: usize, _: usize) -> Result<(Vec<u8>, usize, usize), String> {
                if let Some(to) = self.to.take() { self.now.set(Some(to)); }
                Ok((vec![], self.opened.0, self.opened.1))
            }
        }
        let now = std::rc::Rc::new(std::cell::Cell::new(Some((1280, 800))));
        let mut opens = 0;
        let mut kept = None;
        let mut open = || -> Result<Racy, String> {
            opens += 1;
            Ok(Racy { opened: now.get().unwrap(), now: now.clone(), to: if opens == 1 { Some((1024, 768)) } else { None } })
        };
        assert_eq!(shoot_current(&mut kept, &mut open, 640, 0).map(|(_, w, h)| (w, h)), Ok((1024, 768)));
        drop(open);
        assert_eq!(opens, 2);
    }

    #[test]
    fn it_ends_when_idle_or_closed() {
        let mut shoot = |_: usize, _: usize| -> Result<(Vec<u8>, usize, usize), String> { Ok((vec![], 1, 1)) };
        assert_eq!(serve(Cursor::new(""), &mut Vec::new(), |_| true, &mut shoot), "closed");
        assert_eq!(serve(Cursor::new("{\"id\":1}\n"), &mut Vec::new(), |_| false, &mut shoot), "idle");
        // A real pipe with nothing written is not ready within the idle time; a written line is.
        let mut fds = [0i32; 2];
        assert_eq!(unsafe { libc::pipe(fds.as_mut_ptr()) }, 0);
        let (rd, mut wr) = unsafe { (std::fs::File::from_raw_fd(fds[0]), std::fs::File::from_raw_fd(fds[1])) };
        let r = BufReader::new(rd);
        assert!(!ready(&r, fds[0], Duration::from_millis(30)));
        wr.write_all(b"{}\n").unwrap();
        assert!(ready(&r, fds[0], Duration::from_millis(30)));
    }
}
