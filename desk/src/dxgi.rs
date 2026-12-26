//! The Windows screen for `ov-desk stream` (plan 306): DXGI Desktop Duplication, Windows' own native capture.
//!
//! The desktop image stays on the GPU. Windows says which rectangles changed since the last frame (dirty rectangles,
//! and the destinations of moved ones), and only those rows are copied to a staging texture and read into the kept
//! frame. When nothing new was drawn, nothing is copied at all and the kept frame is used again. The frame then goes
//! through the same shrink, I420 conversion and OpenH264 loop as the X11 capture.
//!
//! `-display :N` names the screen: the N-th output over every adapter, :0 the first. The pointer is not drawn, as on
//! X11. A rotated screen comes as Windows hands it over, unrotated. While the desktop cannot be duplicated (a locked
//! screen, a UAC prompt, a mode change), the last frame stands and duplication is tried again on the next tick.
use crate::pixels::{changed_rows, copy_rows, shrink_bgrx};
use std::mem::size_of;
use windows::core::Interface;
use windows::Win32::Foundation::{HMODULE, RECT};
use windows::Win32::Graphics::Direct3D::D3D_DRIVER_TYPE_UNKNOWN;
use windows::Win32::Graphics::Direct3D11::*;
use windows::Win32::Graphics::Dxgi::Common::{DXGI_FORMAT_B8G8R8A8_UNORM, DXGI_SAMPLE_DESC};
use windows::Win32::Graphics::Dxgi::*;

pub struct Dxgi {
    device: ID3D11Device,
    ctx: ID3D11DeviceContext,
    output: IDXGIOutput1,
    dup: Option<IDXGIOutputDuplication>,
    staging: Option<ID3D11Texture2D>,
    pub width: usize,
    pub height: usize,
    /// The kept frame, tightly packed BGRX at the screen's size; only changed rows are written into it.
    frame: Vec<u8>,
    /// Every row must be read on the next frame: the first one, and after duplication was lost or the size changed.
    whole: bool,
    scaled: Vec<u8>,
    scaled_w: usize,
    scaled_h: usize,
    boxes: Vec<(i32, i32, i32, i32)>,
    moves: Vec<DXGI_OUTDUPL_MOVE_RECT>,
    dirty: Vec<RECT>,
    ticks: u64,
    rows_seen: u64,
    rows_copied: u64,
}

fn err(what: &'static str) -> impl FnOnce(windows::core::Error) -> String { move |e| format!("{what}: {e}") }

impl Dxgi {
    /// Duplicates the screen named ":N" (the N-th output over every adapter).
    pub fn open(name: &str) -> Result<Dxgi, String> {
        let want: u32 = name.trim_start_matches(':').split('.').next().unwrap_or("").parse()
            .map_err(|_| format!("display {name}: on Windows it is a screen's number, :0 the first"))?;
        let factory: IDXGIFactory1 = unsafe { CreateDXGIFactory1() }.map_err(err("DXGI"))?;
        let mut seen = 0;
        for a in 0.. {
            let Ok(adapter) = (unsafe { factory.EnumAdapters1(a) }) else { break };
            for o in 0.. {
                let Ok(output) = (unsafe { adapter.EnumOutputs(o) }) else { break };
                if seen == want {
                    let (mut device, mut ctx) = (None, None);
                    unsafe {
                        D3D11CreateDevice(&adapter, D3D_DRIVER_TYPE_UNKNOWN, HMODULE::default(), D3D11_CREATE_DEVICE_BGRA_SUPPORT, None,
                            D3D11_SDK_VERSION, Some(&mut device), None, Some(&mut ctx))
                    }.map_err(err("Direct3D 11"))?;
                    let mut d = Dxgi {
                        device: device.ok_or("Direct3D 11 gave no device")?, ctx: ctx.ok_or("Direct3D 11 gave no context")?,
                        output: output.cast().map_err(err("DXGI 1.2"))?, dup: None, staging: None, width: 0, height: 0,
                        frame: Vec::new(), whole: true, scaled: Vec::new(), scaled_w: 0, scaled_h: 0, boxes: Vec::new(),
                        moves: Vec::new(), dirty: Vec::new(), ticks: 0, rows_seen: 0, rows_copied: 0,
                    };
                    d.duplicate()?;
                    return Ok(d);
                }
                seen += 1;
            }
        }
        Err(format!("display {name}: this machine has {seen} screen(s)"))
    }

    fn duplicate(&mut self) -> Result<(), String> {
        let dup = unsafe { self.output.DuplicateOutput(&self.device) }
            .map_err(|e| format!("desktop duplication: {e} (a locked screen, a remote session's console, or no desktop)"))?;
        let desc = unsafe { dup.GetDesc() };
        self.resize(desc.ModeDesc.Width as usize, desc.ModeDesc.Height as usize);
        self.dup = Some(dup);
        self.whole = true;
        Ok(())
    }

    fn resize(&mut self, w: usize, h: usize) {
        if (w, h) == (self.width, self.height) { return; }
        (self.width, self.height) = (w, h);
        self.frame = vec![0; w * h * 4];
        self.staging = None;
        self.scaled_w = 0;
        self.whole = true;
    }

    /// How pictures are made here, as Display::paths: the capture, and no JPEG encoder.
    pub fn paths(&self) -> (&'static str, &'static str) { ("dxgi", "none") }

    /// The screen as BGRX no wider than max_width (0: its own width), tightly packed, valid until the next call: the
    /// kept frame, or its shrunk copy, made again only when a row changed.
    pub fn frame_bgrx(&mut self, max_width: usize) -> Result<(&[u8], usize, usize), String> {
        let changed = self.next()?;
        let (sw, sh) = (self.width, self.height);
        if max_width == 0 || max_width >= sw { return Ok((&self.frame, sw, sh)); }
        if changed || self.scaled_w != max_width {
            self.scaled_h = shrink_bgrx(&mut self.scaled, &self.frame, sw, sh, max_width);
            self.scaled_w = max_width;
        }
        Ok((&self.scaled[..max_width * self.scaled_h * 4], max_width, self.scaled_h))
    }

    /// Reads what changed into the kept frame; true when a row did.
    fn next(&mut self) -> Result<bool, String> {
        self.ticks += 1;
        self.rows_seen += self.height as u64;
        if self.dup.is_none() && self.duplicate().is_err() { return Ok(false); }
        let dup = self.dup.clone().expect("duplicated");
        let mut info = DXGI_OUTDUPL_FRAME_INFO::default();
        let mut res: Option<IDXGIResource> = None;
        // The first picture is waited for; after it, nothing new answers at once and the kept frame stands.
        let wait = if self.whole { 500 } else { 0 };
        match unsafe { dup.AcquireNextFrame(wait, &mut info, &mut res) } {
            Ok(()) => {}
            Err(e) if e.code() == DXGI_ERROR_WAIT_TIMEOUT => return Ok(false),
            Err(e) if e.code() == DXGI_ERROR_ACCESS_LOST => { self.dup = None; return Ok(false); }
            Err(e) => return Err(format!("desktop duplication: {e}")),
        }
        let r = self.take(&dup, &info, res);
        let _ = unsafe { dup.ReleaseFrame() };
        r
    }

    fn take(&mut self, dup: &IDXGIOutputDuplication, info: &DXGI_OUTDUPL_FRAME_INFO, res: Option<IDXGIResource>) -> Result<bool, String> {
        // Only the pointer moved: no new desktop image.
        if info.LastPresentTime == 0 { return Ok(false); }
        let tex: ID3D11Texture2D = res.ok_or("desktop duplication gave no picture")?.cast().map_err(err("desktop picture"))?;
        let mut td = D3D11_TEXTURE2D_DESC::default();
        unsafe { tex.GetDesc(&mut td) };
        self.resize(td.Width as usize, td.Height as usize);
        let (w, h) = (self.width, self.height);
        if w == 0 || h == 0 { return Err("desktop duplication gave an empty picture".into()); }
        let rows = if self.whole { Some((0, h)) } else { self.reported(dup, info.TotalMetadataBufferSize as usize, w, h) };
        let Some((first, end)) = rows else { return Ok(false) };
        if self.staging.is_none() {
            let desc = D3D11_TEXTURE2D_DESC {
                Width: w as u32, Height: h as u32, MipLevels: 1, ArraySize: 1, Format: DXGI_FORMAT_B8G8R8A8_UNORM,
                SampleDesc: DXGI_SAMPLE_DESC { Count: 1, Quality: 0 }, Usage: D3D11_USAGE_STAGING, BindFlags: 0,
                CPUAccessFlags: D3D11_CPU_ACCESS_READ.0 as u32, MiscFlags: 0,
            };
            let mut t = None;
            unsafe { self.device.CreateTexture2D(&desc, None, Some(&mut t)) }.map_err(err("staging texture"))?;
            self.staging = t;
        }
        let staging = self.staging.as_ref().ok_or("no staging texture")?;
        // Only the changed band crosses from the GPU, into the same rows of the staging texture.
        let bx = D3D11_BOX { left: 0, top: first as u32, front: 0, right: w as u32, bottom: end as u32, back: 1 };
        let mut map = D3D11_MAPPED_SUBRESOURCE::default();
        unsafe {
            self.ctx.CopySubresourceRegion(staging, 0, 0, first as u32, 0, &tex, 0, Some(&bx));
            self.ctx.Map(staging, 0, D3D11_MAP_READ, 0, Some(&mut map)).map_err(err("reading the picture"))?;
            let pitch = map.RowPitch as usize;
            let src = std::slice::from_raw_parts(map.pData as *const u8, pitch * (h - 1) + w * 4);
            copy_rows(&mut self.frame, src, w, pitch, (first, end));
            self.ctx.Unmap(staging, 0);
        }
        self.whole = false;
        self.rows_copied += (end - first) as u64;
        Ok(true)
    }

    /// The rows Windows says changed (moved rectangles' destinations and dirty rectangles); every row when it cannot say.
    fn reported(&mut self, dup: &IDXGIOutputDuplication, size: usize, w: usize, h: usize) -> Option<(usize, usize)> {
        if size == 0 { return Some((0, h)); }
        self.moves.resize(size / size_of::<DXGI_OUTDUPL_MOVE_RECT>() + 1, Default::default());
        self.dirty.resize(size / size_of::<RECT>() + 1, Default::default());
        let (mut moved, mut dirty) = (0u32, 0u32);
        let ok = unsafe {
            dup.GetFrameMoveRects((self.moves.len() * size_of::<DXGI_OUTDUPL_MOVE_RECT>()) as u32, self.moves.as_mut_ptr(), &mut moved).is_ok()
                && dup.GetFrameDirtyRects((self.dirty.len() * size_of::<RECT>()) as u32, self.dirty.as_mut_ptr(), &mut dirty).is_ok()
        };
        if !ok { return Some((0, h)); }
        self.boxes.clear();
        let moved = self.moves[..moved as usize / size_of::<DXGI_OUTDUPL_MOVE_RECT>()].iter().map(|m| m.DestinationRect);
        let dirty = self.dirty[..dirty as usize / size_of::<RECT>()].iter().copied();
        self.boxes.extend(moved.chain(dirty).map(|r| (r.left, r.top, r.right, r.bottom)));
        changed_rows(&self.boxes, w, h)
    }
}

impl Drop for Dxgi {
    /// What the capture read, for comparing it with X11's: every tick reads every row there.
    fn drop(&mut self) {
        let pct = if self.rows_seen == 0 { 0.0 } else { self.rows_copied as f64 * 100.0 / self.rows_seen as f64 };
        eprintln!("ov-desk dxgi: {} ticks, {pct:.1}% of the screen's rows read", self.ticks);
    }
}
