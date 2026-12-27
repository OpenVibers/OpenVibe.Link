//! Pixel work every capture path shares: the shrink, and what a native capture (DXGI's dirty and moved rectangles on
//! Windows, plan 306) says changed, turned into the rows to read again.

/// The rows a set of changed boxes touches, clamped to a w×h frame: (first, end), end exclusive, or None when no box
/// touches the frame. A box is (left, top, right, bottom) in pixels, right and bottom exclusive, as Windows' RECT; an
/// empty or inverted box is ignored.
#[cfg(any(windows, test))]
pub fn changed_rows(boxes: &[(i32, i32, i32, i32)], w: usize, h: usize) -> Option<(usize, usize)> {
    let (w, h) = (w as i64, h as i64);
    let mut band: Option<(i64, i64)> = None;
    for &(l, t, r, b) in boxes {
        let (l, t, r, b) = (l.max(0) as i64, t.max(0) as i64, (r as i64).min(w), (b as i64).min(h));
        if r <= l || b <= t { continue; }
        band = Some(band.map_or((t, b), |(y0, y1)| (y0.min(t), y1.max(b))));
    }
    band.map(|(y0, y1)| (y0 as usize, y1 as usize))
}

/// Copies rows first..end of a pitched BGRX picture (rows `pitch` bytes apart, as a mapped texture) into `dst`, a
/// tightly packed frame w pixels wide. Every other row of `dst` stays as it was.
#[cfg(any(windows, test))]
pub fn copy_rows(dst: &mut [u8], src: &[u8], w: usize, pitch: usize, (first, end): (usize, usize)) {
    let row = w * 4;
    for y in first..end {
        dst[y * row..(y + 1) * row].copy_from_slice(&src[y * pitch..y * pitch + row]);
    }
}

/// The picture a native capture keeps between ticks (DXGI on Windows, plan 306): tightly packed BGRX at the screen's
/// size, with only the rows that changed written into it again. It holds no picture until the screen has handed over a
/// whole one (the first, and again after the size changed): its zeroed buffer is never offered as the screen, so a
/// timeout, a lost duplication or a pointer-only update before that gives no picture rather than a black one.
#[cfg(any(windows, test))]
#[derive(Default)]
pub struct Kept {
    pub width: usize,
    pub height: usize,
    frame: Vec<u8>,
    /// Every row of `frame` came from the screen.
    shown: bool,
    scaled: Vec<u8>,
    scaled_w: usize,
    scaled_h: usize,
}

#[cfg(any(windows, test))]
impl Kept {
    /// Sets the screen's size; true when it changed, and the kept picture is then gone until a whole one is copied.
    pub fn resize(&mut self, w: usize, h: usize) -> bool {
        if (w, h) == (self.width, self.height) { return false; }
        (self.width, self.height) = (w, h);
        self.frame = vec![0; w * h * 4];
        self.shown = false;
        self.scaled_w = 0;
        true
    }

    /// Copies rows first..end of a pitched BGRX picture of the kept size (rows `pitch` bytes apart) into the kept one.
    /// Only a copy of every row makes it a picture of the screen.
    pub fn copy(&mut self, src: &[u8], pitch: usize, rows: (usize, usize)) {
        copy_rows(&mut self.frame, src, self.width, pitch, rows);
        if rows.0 == 0 && rows.1 >= self.height { self.shown = true; }
    }

    /// The kept picture no wider than max_width (0: its own width), valid until the next call, shrunk again only when
    /// `changed` or the width asked for differs; None while the screen has not handed over a whole picture.
    pub fn view(&mut self, changed: bool, max_width: usize) -> Option<(&[u8], usize, usize)> {
        if !self.shown { return None; }
        let (sw, sh) = (self.width, self.height);
        if max_width == 0 || max_width >= sw { return Some((&self.frame, sw, sh)); }
        if changed || self.scaled_w != max_width {
            self.scaled_h = shrink_bgrx(&mut self.scaled, &self.frame, sw, sh, max_width);
            self.scaled_w = max_width;
        }
        Some((&self.scaled[..max_width * self.scaled_h * 4], max_width, self.scaled_h))
    }
}

/// Shrinks a BGRX frame (sw×sh, tightly packed) to w wide, keeping its shape, into dst (grown when too small): each output
/// pixel averages the source pixels it covers, so a picture of text stays legible. Answers the new height. Link's
/// shrinkBGRX, line for line.
pub fn shrink_bgrx(dst: &mut Vec<u8>, src: &[u8], sw: usize, sh: usize, w: usize) -> usize {
    if w >= sw {
        dst.clear();
        dst.extend_from_slice(&src[..sw * sh * 4]);
        return sh;
    }
    let h = std::cmp::max(1, sh * w / sw);
    if dst.len() < w * h * 4 { dst.resize(w * h * 4, 0); }
    let xs: Vec<usize> = (0..=w).map(|x| x * sw / w).collect();
    let max_n = (sw / w + 1) * (sh / h + 1);
    let inv: Vec<u64> = (0..=max_n).map(|n| if n == 0 { 0 } else { ((1u64 << 24) + n as u64 / 2) / n as u64 }).collect();
    let mut br = vec![0u64; w];
    let mut gg = vec![0u64; w];
    for y in 0..h {
        let (y0, y1) = (y * sh / h, (y + 1) * sh / h);
        br.fill(0);
        gg.fill(0);
        for yy in y0..y1 {
            let row = &src[yy * sw * 4..(yy + 1) * sw * 4];
            for x in 0..w {
                let (mut a, mut b) = (0u64, 0u64);
                for px in row[xs[x] * 4..xs[x + 1] * 4].chunks_exact(4) {
                    let v = u32::from_le_bytes([px[0], px[1], px[2], px[3]]);
                    a += (v & 0xff) as u64 | ((v & 0xff0000) as u64) << 16;
                    b += ((v >> 8) & 0xff) as u64;
                }
                br[x] += a;
                gg[x] += b;
            }
        }
        let out = &mut dst[y * w * 4..(y + 1) * w * 4];
        for x in 0..w {
            let r = inv[(xs[x + 1] - xs[x]) * (y1 - y0)];
            let o = &mut out[x * 4..x * 4 + 4];
            o[0] = std::cmp::min(255, ((br[x] & 0xffffffff) * r + (1 << 23)) >> 24) as u8;
            o[1] = std::cmp::min(255, (gg[x] * r + (1 << 23)) >> 24) as u8;
            o[2] = std::cmp::min(255, ((br[x] >> 32) * r + (1 << 23)) >> 24) as u8;
            o[3] = 0xff;
        }
    }
    h
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn shrink_averages_spans() {
        // 4×2 white and black columns to 2 wide: each output pixel averages a white and a black one.
        let mut src = Vec::new();
        for _ in 0..2 { for x in 0..4 { let v = if x % 2 == 0 { 255 } else { 0 }; src.extend_from_slice(&[v, v, v, 0]); } }
        let mut dst = Vec::new();
        let h = shrink_bgrx(&mut dst, &src, 4, 2, 2);
        assert_eq!(h, 1);
        assert_eq!(&dst[..8], &[128, 128, 128, 255, 128, 128, 128, 255]);
    }

    #[test]
    fn changed_rows_span_every_box_inside_the_frame() {
        // Nothing reported, or only empty boxes and boxes outside the frame: no row changed.
        assert_eq!(changed_rows(&[], 64, 48), None);
        assert_eq!(changed_rows(&[(5, 5, 5, 9), (9, 9, 3, 3), (70, 0, 90, 10), (0, 48, 10, 60), (-20, -20, 0, 0)], 64, 48), None);
        // One box: its own rows.
        assert_eq!(changed_rows(&[(10, 7, 11, 8)], 64, 48), Some((7, 8)));
        // A dirty box and a moved box's destination: the rows from the first top to the last bottom.
        assert_eq!(changed_rows(&[(0, 30, 64, 34), (2, 3, 9, 6)], 64, 48), Some((3, 34)));
        // Boxes reaching past the edges are clamped to the frame.
        assert_eq!(changed_rows(&[(-4, -9, 3, 2), (60, 40, 99, 99)], 64, 48), Some((0, 48)));
    }

    #[test]
    fn copy_rows_reads_the_pitch_and_leaves_other_rows() {
        // A 3×4 picture whose rows are 16 bytes apart (12 of pixels, 4 of padding), each byte its row number + 1.
        let (w, h, pitch) = (3, 4, 16);
        let src: Vec<u8> = (0..h * pitch).map(|i| if i % pitch < w * 4 { (i / pitch) as u8 + 1 } else { 0xee }).collect();
        let mut dst = vec![0u8; w * h * 4];
        copy_rows(&mut dst, &src, w, pitch, (1, 3));
        let rows: Vec<&[u8]> = dst.chunks_exact(w * 4).collect();
        assert!(rows[0].iter().all(|&b| b == 0) && rows[3].iter().all(|&b| b == 0), "rows outside the band were written");
        assert!(rows[1].iter().all(|&b| b == 2) && rows[2].iter().all(|&b| b == 3), "the band was not copied: {dst:?}");
        // The whole picture, as on the first frame.
        copy_rows(&mut dst, &src, w, pitch, (0, h));
        assert!(dst.chunks_exact(w * 4).enumerate().all(|(y, r)| r.iter().all(|&b| b == y as u8 + 1)));
    }

    #[test]
    fn kept_offers_no_picture_until_the_screen_gave_a_whole_one() {
        let (w, h) = (4, 4);
        let pic: Vec<u8> = (0..w * h * 4).map(|i| (i / (w * 4)) as u8 * 50 + 10).collect();
        let mut k = Kept::default();
        assert!(k.resize(w, h));
        // A timeout before the first frame: no picture, not the zeroed buffer.
        assert!(k.view(false, 0).is_none() && k.view(false, 2).is_none(), "a black picture before the first frame");
        // A band alone (dirty rectangles) is not yet the screen.
        k.copy(&pic, w * 4, (1, 3));
        assert!(k.view(true, 0).is_none(), "a partly read screen offered as a picture");
        k.copy(&pic, w * 4, (0, h));
        assert_eq!(k.view(true, 0).map(|(p, pw, ph)| (p.to_vec(), pw, ph)), Some((pic.clone(), w, h)));
        // A later timeout keeps it; the same size again keeps it.
        assert!(!k.resize(w, h));
        assert_eq!(k.view(false, 0).map(|(p, _, _)| p.to_vec()), Some(pic.clone()));
        assert_eq!(k.view(false, 2).map(|(_, pw, ph)| (pw, ph)), Some((2, 2)));
        // A new size (a mode change): no picture until a whole one of that size.
        assert!(k.resize(6, 4));
        assert!(k.view(false, 0).is_none() && k.view(false, 2).is_none(), "the zeroed buffer offered after a mode change");
    }
}
