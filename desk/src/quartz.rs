//! The macOS screen for `ov-desk stream` (plan 306): CGDisplayStream, the window server's own capture, which hands over
//! each new frame with the rectangles that changed since the last one. Only those rows are copied out of the frame's
//! IOSurface into the kept picture, and only the rows changed since the stream loop last looked are copied on to it, so
//! a still screen costs no copy at all. The rest of the loop is the X11 one: shrink, I420, OpenH264 screen content.
//!
//! `-display :N` is the N-th active display (`:0`, the first, is the main one). Screen Recording must already be
//! allowed for the program that runs ov-desk: without it macOS sends the wallpaper alone, so ov-desk refuses to start
//! rather than stream that. When ov-desk ends it says how much it read, e.g. `ov-desk quartz: 150 frames, 3.2% of the
//! screen's rows read`, the number to set beside X11's 100%.
//!
//! Nothing runs this yet: the release ships ov-desk for Linux only and the computer plugin offers `ov-desk stream` only
//! on an X11 session.

/// A changed rectangle as macOS reports it (a CGRect): from the top left, in the stream's output pixels.
#[repr(C)]
#[derive(Clone, Copy, Debug)]
pub struct Rect { pub x: f64, pub y: f64, pub w: f64, pub h: f64 }

/// The rows [top, bottom) that the rectangles touch on a picture `height` rows tall, with `scale` picture rows to a
/// rectangle's row; None when they touch none. Partial rows count whole, so a fractional rectangle is never missed.
pub fn dirty_band(rects: &[Rect], scale: f64, height: usize) -> Option<(usize, usize)> {
    let mut band: Option<(usize, usize)> = None;
    for r in rects {
        if !(r.w > 0.0 && r.h > 0.0) { continue; }
        let top = (r.y * scale).floor().max(0.0);
        let bottom = ((r.y + r.h) * scale).ceil().min(height as f64);
        if bottom <= top { continue; }
        let (t, b) = (top as usize, bottom as usize);
        band = Some(band.map_or((t, b), |(bt, bb)| (bt.min(t), bb.max(b))));
    }
    band
}

/// `-display :N` (or `N`, or XQuartz's `/private/tmp/…:N`, or `:N.S`) → N.
pub fn display_index(name: &str) -> Result<usize, String> {
    let n = name.rsplit(':').next().unwrap_or("").split('.').next().unwrap_or("");
    n.parse().map_err(|_| format!("display {name}: give -display :N, the N-th active display (:0 is the main one)"))
}

const BAD_RUN: u64 = 30;

/// The picture kept between macOS's frames and the stream loop's ticks.
#[derive(Default)]
pub struct Kept {
    pix: Vec<u8>,
    w: usize,
    h: usize,
    pending: Option<(usize, usize)>, // rows changed since the stream loop last took the picture
    pub frames: u64,
    pub bad: u64,
    bad_run: u64,
    missed: bool, // a frame was lost since the last one read: its rectangles were never copied
    blank: bool,  // macOS said the display is blank: the kept picture is black until the next frame
    rows_read: u64,
    rows_seen: u64,
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub stopped: bool,
}

impl Kept {
    /// One complete frame: `src` is w×h BGRA, `stride` bytes a row. `rects` is what changed since the last frame, or None
    /// when macOS could not say, and then every row is read. The first frame, a new size and the first good frame after
    /// one that could not be read (whose changes `rects` no longer lists) are read whole. Answers
    /// false, keeping the old picture, for a frame that does not hold its own size.
    pub fn frame(&mut self, src: &[u8], stride: usize, w: usize, h: usize, rects: Option<&[Rect]>, scale: f64) -> bool {
        let row = w * 4;
        if w == 0 || h == 0 || stride < row || src.len() < stride * (h - 1) + row { self.unreadable(); return false; }
        self.bad_run = 0;
        let band = if self.frames == 0 || w != self.w || h != self.h {
            self.pix.clear();
            self.pix.resize(row * h, 0);
            (self.w, self.h, self.pending) = (w, h, None);
            Some((0, h))
        } else if self.missed {
            Some((0, h))
        } else {
            match rects { None => Some((0, h)), Some(r) => dirty_band(r, scale, h) }
        };
        (self.missed, self.blank) = (false, false);
        self.frames += 1;
        self.rows_seen += h as u64;
        if let Some((t, b)) = band {
            for y in t..b { self.pix[y * row..(y + 1) * row].copy_from_slice(&src[y * stride..y * stride + row]); }
            self.rows_read += (b - t) as u64;
            self.pending = Some(self.pending.map_or((t, b), |(pt, pb)| (pt.min(t), pb.max(b))));
        }
        true
    }

    /// Brings `out`, the stream loop's own copy, up to date: only the rows changed since the last call are copied.
    /// Answers whether any were.
    pub fn take(&mut self, out: &mut Vec<u8>) -> bool {
        let Some((t, b)) = self.pending.take() else { return false };
        let row = self.w * 4;
        if out.len() != self.pix.len() { out.clear(); out.extend_from_slice(&self.pix); } else { out[t * row..b * row].copy_from_slice(&self.pix[t * row..b * row]); }
        true
    }

    pub fn size(&self) -> (usize, usize) { (self.w, self.h) }

    /// A complete frame that could not be read.
    /// The rectangles of the next good frame say only what changed since this one, so that frame is read whole.
    pub fn unreadable(&mut self) { self.bad += 1; self.bad_run += 1; self.missed = true; }

    /// The display went blank (asleep, or its picture withheld). The picture kept from before is no longer the screen, so
    /// it turns black, and the stream loop is given it at its next look instead of the old pixels. The next complete
    /// frame is read whole: what the display shows after a blank is not listed as a change from the picture before it.
    pub fn blanked(&mut self) {
        self.missed = true;
        if self.blank || self.pix.is_empty() { return; }
        self.blank = true;
        self.pix.fill(0);
        self.pending = Some((0, self.h));
    }

    /// So many unreadable frames in a row that the stream is failing, not still (an error, not the old picture).
    pub fn failing(&self) -> bool { self.bad_run >= BAD_RUN }

    /// The line ov-desk prints when it ends.
    pub fn summary(&self) -> String {
        let pct = if self.rows_seen == 0 { 0.0 } else { self.rows_read as f64 * 100.0 / self.rows_seen as f64 };
        let bad = if self.bad > 0 { format!(", {} unreadable", self.bad) } else { String::new() };
        format!("ov-desk quartz: {} frames{bad}, {pct:.1}% of the screen's rows read", self.frames)
    }
}

#[cfg(target_os = "macos")]
pub use mac::Quartz;

#[cfg(target_os = "macos")]
mod mac {
    use super::{display_index, Kept, Rect};
    use crate::pixels::shrink_bgrx;
    use std::ffi::c_void;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::{Condvar, Mutex, OnceLock};
    use std::time::{Duration, Instant};

    type Cf = *const c_void;
    #[link(name = "CoreGraphics", kind = "framework")]
    extern "C" {
        fn CGPreflightScreenCaptureAccess() -> bool;
        fn CGGetActiveDisplayList(max: u32, displays: *mut u32, count: *mut u32) -> i32;
        fn CGDisplayCopyDisplayMode(display: u32) -> *mut c_void;
        fn CGDisplayModeGetPixelWidth(mode: *mut c_void) -> usize;
        fn CGDisplayModeGetPixelHeight(mode: *mut c_void) -> usize;
        fn CGDisplayModeRelease(mode: *mut c_void);
    }
    #[link(name = "CoreFoundation", kind = "framework")]
    extern "C" {
        fn CFRelease(x: Cf);
        fn CFNumberCreate(alloc: Cf, kind: isize, value: *const c_void) -> Cf;
        fn CFDictionaryCreate(alloc: Cf, keys: *const Cf, values: *const Cf, n: isize, kcb: *const c_void, vcb: *const c_void) -> Cf;
        static kCFTypeDictionaryKeyCallBacks: [usize; 6];
        static kCFTypeDictionaryValueCallBacks: [usize; 5];
        static kCFBooleanTrue: Cf;
    }
    #[link(name = "IOSurface", kind = "framework")]
    extern "C" {
        fn IOSurfaceLock(s: *mut c_void, options: u32, seed: *mut u32) -> i32;
        fn IOSurfaceUnlock(s: *mut c_void, options: u32, seed: *mut u32) -> i32;
        fn IOSurfaceGetBaseAddress(s: *mut c_void) -> *const u8;
        fn IOSurfaceGetBytesPerRow(s: *mut c_void) -> usize;
        fn IOSurfaceGetWidth(s: *mut c_void) -> usize;
        fn IOSurfaceGetHeight(s: *mut c_void) -> usize;
    }
    extern "C" {
        fn dispatch_queue_create(label: *const u8, attr: *const c_void) -> *mut c_void;
        fn dispatch_release(obj: *mut c_void);
        static _NSConcreteGlobalBlock: [usize; 32];
    }
    /// CGDisplayStream, looked up when ov-desk starts: Apple deprecated it in macOS 14 for ScreenCaptureKit, so a macOS
    /// without it is an error at run time, not a binary that does not load.
    type Create = unsafe extern "C" fn(u32, usize, usize, i32, Cf, *mut c_void, *const Block) -> *mut c_void;
    type StartStop = unsafe extern "C" fn(*mut c_void) -> i32;
    type GetRects = unsafe extern "C" fn(*const c_void, i32, *mut usize) -> *const Rect;
    struct Api { _lib: libloading::Library, create: Create, start: StartStop, stop: StartStop, rects: GetRects, min_frame_time: Cf, show_cursor: Cf }
    unsafe impl Send for Api {}
    unsafe impl Sync for Api {}
    static API: OnceLock<Result<Api, String>> = OnceLock::new();
    fn api() -> Result<&'static Api, String> {
        API.get_or_init(|| unsafe {
            let lib = libloading::Library::new("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics").map_err(|e| e.to_string())?;
            let no = |e: libloading::Error| format!("this macOS has no CGDisplayStream ({e})");
            let create = *lib.get::<Create>(b"CGDisplayStreamCreateWithDispatchQueue\0").map_err(no)?;
            let (start, stop) = (*lib.get::<StartStop>(b"CGDisplayStreamStart\0").map_err(no)?, *lib.get::<StartStop>(b"CGDisplayStreamStop\0").map_err(no)?);
            let rects = *lib.get::<GetRects>(b"CGDisplayStreamUpdateGetRects\0").map_err(no)?;
            // The two keys are CFStrings the framework exports: the symbol is the variable, its value the string.
            let min_frame_time = **lib.get::<*const Cf>(b"kCGDisplayStreamMinimumFrameTime\0").map_err(no)?;
            let show_cursor = **lib.get::<*const Cf>(b"kCGDisplayStreamShowCursor\0").map_err(no)?;
            Ok(Api { _lib: lib, create, start, stop, rects, min_frame_time, show_cursor })
        }).as_ref().map_err(|e| e.clone())
    }
    const BGRA: i32 = 0x42475241; // 'BGRA'
    const FRAME_COMPLETE: i32 = 0;
    const FRAME_BLANK: i32 = 2;
    const STOPPED: i32 = 3;
    const DIRTY_RECTS: i32 = 2; // refreshed and moved, together
    const LOCK_READ_ONLY: u32 = 1;
    const FLOAT64: isize = 6;
    const FIRST_FRAME: Duration = Duration::from_secs(3);

    /// The frame handler as a global block (the Clang blocks ABI): it captures nothing, so Block_copy hands it back as it
    /// is, and what it fills is the static below. That is also why a process opens one stream.
    #[repr(C)]
    struct Descriptor { reserved: usize, size: usize }
    #[repr(C)]
    struct Block { isa: *const c_void, flags: i32, reserved: i32, invoke: unsafe extern "C" fn(*const Block, i32, u64, *mut c_void, *const c_void), descriptor: *const Descriptor }
    const BLOCK_IS_GLOBAL: i32 = 1 << 28;
    static DESCRIPTOR: Descriptor = Descriptor { reserved: 0, size: std::mem::size_of::<Block>() };

    struct Shared { kept: Mutex<Kept>, cv: Condvar, pixel_h: Mutex<usize> }
    static SHARED: OnceLock<Shared> = OnceLock::new();
    static OPEN: AtomicBool = AtomicBool::new(false);
    fn shared() -> &'static Shared { SHARED.get_or_init(|| Shared { kept: Mutex::new(Kept::default()), cv: Condvar::new(), pixel_h: Mutex::new(0) }) }

    unsafe extern "C" fn on_frame(_: *const Block, status: i32, _: u64, surface: *mut c_void, update: *const c_void) {
        let s = shared();
        let mut k = s.kept.lock().unwrap_or_else(|e| e.into_inner());
        if status == STOPPED { k.stopped = true; }
        if status == FRAME_BLANK { k.blanked(); }
        // A complete frame that cannot be read is counted, so a stream of them is not taken for a still screen.
        if status == FRAME_COMPLETE && (surface.is_null() || IOSurfaceLock(surface, LOCK_READ_ONLY, std::ptr::null_mut()) != 0) {
            k.unreadable();
        } else if status == FRAME_COMPLETE {
            let (base, stride, w, h) = (IOSurfaceGetBaseAddress(surface), IOSurfaceGetBytesPerRow(surface), IOSurfaceGetWidth(surface), IOSurfaceGetHeight(surface));
            let mut n = 0usize;
            let p = match api() { Ok(a) if !update.is_null() => (a.rects)(update, DIRTY_RECTS, &mut n), _ => std::ptr::null() };
            // No list is not "nothing changed": then every row is read.
            let rects = if p.is_null() { None } else { Some(std::slice::from_raw_parts(p, n)) };
            let ph = *s.pixel_h.lock().unwrap_or_else(|e| e.into_inner());
            let scale = if ph > 0 { h as f64 / ph as f64 } else { 1.0 };
            if base.is_null() || h == 0 { k.unreadable(); } else { k.frame(std::slice::from_raw_parts(base, stride * h), stride, w, h, rects, scale); }
            IOSurfaceUnlock(surface, LOCK_READ_ONLY, std::ptr::null_mut());
        }
        drop(k);
        s.cv.notify_all();
    }

    pub struct Quartz { stream: *mut c_void, queue: *mut c_void, out: Vec<u8>, scaled: Vec<u8>, scaled_wh: (usize, usize) }

    impl Quartz {
        /// Starts the display's stream at most `fps` frames a second and at its full pixel size (ov-desk shrinks).
        pub fn open(name: &str, fps: u32) -> Result<Quartz, String> {
            let index = display_index(name)?;
            let a = api()?;
            if !unsafe { CGPreflightScreenCaptureAccess() } {
                return Err("Screen Recording is not allowed for this program: System Settings → Privacy & Security → Screen Recording".into());
            }
            let mut ids = [0u32; 16];
            let mut count = 0u32;
            if unsafe { CGGetActiveDisplayList(16, ids.as_mut_ptr(), &mut count) } != 0 || index >= count as usize {
                return Err(format!("display {name}: this Mac has {count} active display(s)"));
            }
            let id = ids[index];
            let mode = unsafe { CGDisplayCopyDisplayMode(id) };
            if mode.is_null() { return Err(format!("display {name}: no display mode")); }
            let (pw, ph) = unsafe { (CGDisplayModeGetPixelWidth(mode), CGDisplayModeGetPixelHeight(mode)) };
            unsafe { CGDisplayModeRelease(mode) };
            if OPEN.swap(true, Ordering::SeqCst) { return Err("one screen stream at a time".into()); }
            let s = shared();
            *s.kept.lock().unwrap_or_else(|e| e.into_inner()) = Kept::default();
            *s.pixel_h.lock().unwrap_or_else(|e| e.into_inner()) = ph;
            #[allow(unused_unsafe)] // an extern static's address needs no unsafe from Rust 1.82
            let isa = unsafe { std::ptr::addr_of!(_NSConcreteGlobalBlock) } as *const c_void;
            let block: &'static Block = Box::leak(Box::new(Block {
                isa,
                flags: BLOCK_IS_GLOBAL, reserved: 0, invoke: on_frame, descriptor: &DESCRIPTOR,
            }));
            let every = 1.0 / fps.max(1) as f64;
            unsafe {
                let num = CFNumberCreate(std::ptr::null(), FLOAT64, &every as *const f64 as *const c_void);
                let keys = [a.min_frame_time, a.show_cursor];
                let values = [num, kCFBooleanTrue];
                let props = CFDictionaryCreate(std::ptr::null(), keys.as_ptr(), values.as_ptr(), 2,
                    std::ptr::addr_of!(kCFTypeDictionaryKeyCallBacks) as *const c_void, std::ptr::addr_of!(kCFTypeDictionaryValueCallBacks) as *const c_void);
                CFRelease(num);
                let queue = dispatch_queue_create(c"network.openvibe.ov-desk.screen".as_ptr().cast(), std::ptr::null());
                let stream = (a.create)(id, pw, ph, BGRA, props, queue, block);
                CFRelease(props);
                if stream.is_null() { dispatch_release(queue); OPEN.store(false, Ordering::SeqCst); return Err(format!("display {name}: macOS would not stream it")); }
                let q = Quartz { stream, queue, out: Vec::new(), scaled: Vec::new(), scaled_wh: (0, 0) };
                let rc = (a.start)(stream);
                if rc != 0 { return Err(format!("display {name}: the stream did not start (CGError {rc})")); }
                Ok(q)
            }
        }

        pub fn paths(&self) -> (&'static str, &'static str) { ("quartz", "") }

        /// The newest picture as BGRX no wider than max_width (0: its own width). It waits for the first frame (3 s at
        /// most), then never: between frames the kept picture is the screen. A stopped stream is an error, not a still.
        pub fn frame_bgrx(&mut self, max_width: usize) -> Result<(&[u8], usize, usize), String> {
            let s = shared();
            let mut k = s.kept.lock().unwrap_or_else(|e| e.into_inner());
            let until = Instant::now() + FIRST_FRAME;
            while k.frames == 0 && !k.stopped && !k.failing() {
                let now = Instant::now();
                if now >= until { return Err("no picture from macOS in 3 s".into()); }
                k = s.cv.wait_timeout(k, until - now).unwrap_or_else(|e| e.into_inner()).0;
            }
            if k.failing() { return Err("macOS keeps sending frames that cannot be read".into()); }
            if k.stopped { return Err("macOS stopped the screen stream (the display went away, or Screen Recording was turned off)".into()); }
            let changed = k.take(&mut self.out);
            let (w, h) = k.size();
            drop(k);
            if max_width > 0 && max_width < w {
                if changed || self.scaled_wh.0 != max_width {
                    self.scaled_wh = (max_width, shrink_bgrx(&mut self.scaled, &self.out, w, h, max_width));
                }
                let (sw, sh) = self.scaled_wh;
                return Ok((&self.scaled[..sw * sh * 4], sw, sh));
            }
            Ok((&self.out[..w * h * 4], w, h))
        }
    }

    impl Drop for Quartz {
        fn drop(&mut self) {
            if let Ok(a) = api() { unsafe { (a.stop)(self.stream); } }
            unsafe { CFRelease(self.stream); dispatch_release(self.queue); }
            eprintln!("{}", shared().kept.lock().unwrap_or_else(|e| e.into_inner()).summary());
            OPEN.store(false, Ordering::SeqCst);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn r(x: f64, y: f64, w: f64, h: f64) -> Rect { Rect { x, y, w, h } }

    /// A w×h BGRA frame, each row's pixels the row's number plus `tag`, with `pad` bytes after each row.
    fn screen(w: usize, h: usize, pad: usize, tag: u8) -> Vec<u8> {
        let mut v = Vec::new();
        for y in 0..h { v.extend(std::iter::repeat(y as u8 ^ tag).take(w * 4)); v.extend(std::iter::repeat(0xee).take(pad)); }
        v
    }

    #[test]
    fn the_band_covers_every_changed_row_and_nothing_else() {
        assert_eq!(dirty_band(&[], 1.0, 100), None);
        assert_eq!(dirty_band(&[r(0.0, 10.0, 50.0, 5.0)], 1.0, 100), Some((10, 15)));
        // Two boxes: the span of both. A fractional box counts its partial rows.
        assert_eq!(dirty_band(&[r(0.0, 40.0, 5.0, 2.0), r(9.0, 10.5, 5.0, 1.0)], 1.0, 100), Some((10, 42)));
        assert_eq!(dirty_band(&[r(0.0, 10.5, 5.0, 1.0)], 1.0, 100), Some((10, 12)));
        // Past the edges: clamped. Empty, inverted or wholly outside: nothing.
        assert_eq!(dirty_band(&[r(0.0, -5.0, 5.0, 10.0), r(0.0, 95.0, 5.0, 50.0)], 1.0, 100), Some((0, 100)));
        assert_eq!(dirty_band(&[r(0.0, 5.0, 0.0, 5.0), r(0.0, 5.0, 5.0, -1.0), r(0.0, 120.0, 5.0, 5.0)], 1.0, 100), None);
        // A picture twice the rectangles' size: twice the rows.
        assert_eq!(dirty_band(&[r(0.0, 10.0, 5.0, 5.0)], 2.0, 100), Some((20, 30)));
    }

    #[test]
    fn displays_are_numbered_from_the_main_one() {
        assert_eq!(display_index(":0"), Ok(0));
        assert_eq!(display_index(":1.0"), Ok(1));
        assert_eq!(display_index("2"), Ok(2));
        assert_eq!(display_index("/private/tmp/com.apple.launchd.x/org.xquartz:0"), Ok(0));
        assert!(display_index("main").is_err());
    }

    #[test]
    fn only_the_changed_rows_are_copied_and_a_still_screen_costs_nothing() {
        let (w, h, pad) = (8, 10, 12);
        let stride = w * 4 + pad;
        let mut k = Kept::default();
        let mut out = Vec::new();
        // The first frame is read whole and taken whole.
        assert!(k.frame(&screen(w, h, pad, 0), stride, w, h, Some(&[]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!(out, screen(w, h, 0, 0));
        // The next one differs everywhere, but macOS says rows 3 and 4 changed: only they are read.
        assert!(k.frame(&screen(w, h, pad, 0x80), stride, w, h, Some(&[r(1.0, 3.0, 2.0, 2.0)]), 1.0));
        assert!(k.take(&mut out));
        for y in 0..h { assert_eq!(out[y * w * 4], y as u8 ^ if y == 3 || y == 4 { 0x80 } else { 0 }, "row {y}"); }
        // A still screen: no rows read, nothing to take, the picture stays; taking twice changes nothing.
        assert!(k.frame(&screen(w, h, pad, 0x40), stride, w, h, Some(&[]), 1.0));
        assert!(!k.take(&mut out));
        assert!(!k.take(&mut out));
        assert_eq!(out[0], 0);
        // Two frames between ticks: the stream loop gets the rows of both.
        k.frame(&screen(w, h, pad, 0x40), stride, w, h, Some(&[r(0.0, 0.0, 1.0, 1.0)]), 1.0);
        k.frame(&screen(w, h, pad, 0x40), stride, w, h, Some(&[r(0.0, 9.0, 1.0, 1.0)]), 1.0);
        assert!(k.take(&mut out));
        assert_eq!((out[0], out[5 * w * 4], out[9 * w * 4]), (0x40, 5, 9 ^ 0x40));
        // 10 + 2 + 0 + 1 + 1 of 50 rows.
        assert_eq!(k.summary(), "ov-desk quartz: 5 frames, 28.0% of the screen's rows read");
    }

    #[test]
    fn no_rectangle_list_or_a_new_size_reads_every_row() {
        let (w, h) = (4, 6);
        let mut k = Kept::default();
        let mut out = Vec::new();
        k.frame(&screen(w, h, 0, 0), w * 4, w, h, Some(&[]), 1.0);
        k.take(&mut out);
        // macOS gave no list: that is not "nothing changed".
        assert!(k.frame(&screen(w, h, 0, 0x80), w * 4, w, h, None, 1.0));
        assert!(k.take(&mut out));
        assert_eq!(out, screen(w, h, 0, 0x80));
        // A new size is read whole, whatever the rectangles say.
        assert!(k.frame(&screen(6, 4, 0, 0x20), 24, 6, 4, Some(&[]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!(k.size(), (6, 4));
        assert_eq!(out, screen(6, 4, 0, 0x20));
        // A frame shorter than its own size is refused and counted; the picture stays.
        assert!(!k.frame(&[0u8; 10], 24, 6, 4, None, 1.0));
        assert!(!k.take(&mut out));
        assert_eq!(k.summary(), "ov-desk quartz: 3 frames, 1 unreadable, 100.0% of the screen's rows read");
        // Frame after frame that cannot be read is a failing stream, not a still one; one good frame ends that.
        for _ in 1..BAD_RUN - 1 { k.frame(&[0u8; 10], 24, 6, 4, None, 1.0); }
        assert!(!k.failing());
        k.unreadable();
        assert!(k.failing());
        assert!(k.frame(&screen(6, 4, 0, 0), 24, 6, 4, Some(&[]), 1.0));
        assert!(!k.failing());
    }

    #[test]
    fn after_an_unreadable_frame_the_next_good_one_is_read_whole() {
        // macOS's rectangles say what changed since the frame before. When that frame could not be read, what it
        // changed was never copied, so the next good frame must be read whole, not only by its own rectangles.
        let (w, h) = (4, 6);
        let mut k = Kept::default();
        let mut out = Vec::new();
        assert!(k.frame(&screen(w, h, 0, 0), w * 4, w, h, Some(&[]), 1.0));
        assert!(k.take(&mut out));
        // The screen changes in a frame whose surface cannot be locked (on_frame) or that is short (frame).
        k.unreadable();
        // The next frame says only row 4 changed since that one; the screen now shows the new rows 1, 2 and 4.
        assert!(k.frame(&screen(w, h, 0, 0x80), w * 4, w, h, Some(&[r(0.0, 4.0, 1.0, 1.0)]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!(out, screen(w, h, 0, 0x80), "rows changed in the unreadable frame stay stale");
        // The same after a frame refused as short.
        assert!(!k.frame(&[0u8; 10], w * 4, w, h, Some(&[]), 1.0));
        assert!(k.frame(&screen(w, h, 0, 0x40), w * 4, w, h, Some(&[r(0.0, 0.0, 1.0, 1.0)]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!(out, screen(w, h, 0, 0x40));
        // And once read whole, the rectangles count again.
        assert!(k.frame(&screen(w, h, 0, 0x20), w * 4, w, h, Some(&[r(0.0, 5.0, 1.0, 1.0)]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!((out[0], out[5 * w * 4]), (0x40, 5 ^ 0x20));
    }

    #[test]
    fn a_blank_display_is_never_streamed_as_its_old_picture() {
        // macOS says the display went blank (FrameBlank) after a good frame: the old pixels are no longer the screen.
        let (w, h) = (4, 6);
        let mut k = Kept::default();
        let mut out = Vec::new();
        assert!(k.frame(&screen(w, h, 0, 0x80), w * 4, w, h, Some(&[]), 1.0));
        assert!(k.take(&mut out));
        k.blanked();
        assert!(k.take(&mut out), "the blank is a change the stream loop must pick up");
        assert_eq!(out, vec![0u8; w * h * 4], "a blank display is streamed as its old picture");
        // Tick after tick of a blank display: still black, and nothing more to copy; a second blank copies nothing.
        assert!(!k.take(&mut out));
        k.blanked();
        assert!(!k.take(&mut out));
        assert_eq!(out, vec![0u8; w * h * 4]);
        // The display comes back: its first frame is read whole, whatever its rectangles say; then they count again.
        assert!(k.frame(&screen(w, h, 0, 0x40), w * 4, w, h, Some(&[r(0.0, 4.0, 1.0, 1.0)]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!(out, screen(w, h, 0, 0x40));
        assert!(k.frame(&screen(w, h, 0, 0x20), w * 4, w, h, Some(&[r(0.0, 5.0, 1.0, 1.0)]), 1.0));
        assert!(k.take(&mut out));
        assert_eq!((out[0], out[5 * w * 4]), (0x40, 5 ^ 0x20));
        // A blank before any frame keeps nothing to show; the first frame is still what ends the wait.
        let mut k = Kept::default();
        k.blanked();
        assert!(!k.take(&mut Vec::new()));
        assert_eq!((k.frames, k.bad), (0, 0));
    }
}
