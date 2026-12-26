//! What changed on the screen since the last frame (dirty rectangles), for the live screen's `-skip-still` (plan 306).
//!
//! The frame is already in memory after the MIT-SHM read, so it is compared with the last one row by row: an unchanged
//! row costs one memcmp, and only a changed row is searched for its first and last changed pixel. That needs no second
//! X round trip (XDamage) and serves every capture path that hands over BGRX frames, the native Windows and macOS ones
//! to come included.

/// A box of pixels: x and y its top left corner.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Rect {
    pub x: usize,
    pub y: usize,
    pub w: usize,
    pub h: usize,
}

/// The last frame, kept to compare the next one with.
#[derive(Default)]
pub struct Damage {
    prev: Vec<u8>,
    w: usize,
    h: usize,
}

impl Damage {
    /// The box around every pixel that changed since the last frame given, or None when nothing did. The first frame,
    /// and any change of size, is all changed. `pix` is w×h BGRX, tightly packed.
    pub fn update(&mut self, pix: &[u8], w: usize, h: usize) -> Option<Rect> {
        let stride = w * 4;
        let pix = &pix[..stride * h];
        if self.w != w || self.h != h || self.prev.len() != pix.len() {
            self.prev.clear();
            self.prev.extend_from_slice(pix);
            (self.w, self.h) = (w, h);
            return Some(Rect { x: 0, y: 0, w, h });
        }
        if stride == 0 { return None; }
        let (mut x0, mut x1, mut y0, mut y1) = (w, 0, h, 0);
        for (y, (row, old)) in pix.chunks_exact(stride).zip(self.prev.chunks_exact_mut(stride)).enumerate() {
            if row == old { continue; }
            let differs = |(a, b): (&[u8], &[u8])| a != b;
            let first = row.chunks_exact(4).zip(old.chunks_exact(4)).position(differs).unwrap_or(0);
            let from_end = row.chunks_exact(4).rev().zip(old.chunks_exact(4).rev()).position(differs).unwrap_or(0);
            x0 = x0.min(first);
            x1 = x1.max(w - from_end);
            if y0 == h { y0 = y; }
            y1 = y + 1;
            old.copy_from_slice(row);
        }
        if y0 == h { None } else { Some(Rect { x: x0, y: y0, w: x1 - x0, h: y1 - y0 }) }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn frame(w: usize, h: usize) -> Vec<u8> { vec![40u8; w * h * 4] }
    fn paint(f: &mut [u8], w: usize, x: usize, y: usize) { f[(y * w + x) * 4 + 1] ^= 0xff; }

    #[test]
    fn the_first_frame_and_a_new_size_are_all_changed() {
        let mut d = Damage::default();
        assert_eq!(d.update(&frame(8, 6), 8, 6), Some(Rect { x: 0, y: 0, w: 8, h: 6 }));
        assert_eq!(d.update(&frame(8, 6), 8, 6), None);
        assert_eq!(d.update(&frame(10, 6), 10, 6), Some(Rect { x: 0, y: 0, w: 10, h: 6 }));
    }

    #[test]
    fn a_still_screen_is_unchanged() {
        let mut d = Damage::default();
        let f = frame(64, 48);
        d.update(&f, 64, 48);
        for _ in 0..5 { assert_eq!(d.update(&f, 64, 48), None); }
    }

    #[test]
    fn the_box_holds_exactly_the_changed_pixels() {
        let (w, h) = (64, 48);
        let mut d = Damage::default();
        let mut f = frame(w, h);
        d.update(&f, w, h);
        paint(&mut f, w, 10, 7);
        paint(&mut f, w, 30, 20);
        assert_eq!(d.update(&f, w, h), Some(Rect { x: 10, y: 7, w: 21, h: 14 }));
        // Compared with the frame just seen, not the first one.
        assert_eq!(d.update(&f, w, h), None);
        paint(&mut f, w, 63, 47);
        assert_eq!(d.update(&f, w, h), Some(Rect { x: 63, y: 47, w: 1, h: 1 }));
        paint(&mut f, w, 0, 0);
        assert_eq!(d.update(&f, w, h), Some(Rect { x: 0, y: 0, w: 1, h: 1 }));
    }
}
