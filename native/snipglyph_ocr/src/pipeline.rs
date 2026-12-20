//! PP-OCR pre- and post-processing, following PaddleX 3.x: DetResizeForTest
//! and ImageNet normalisation, DBPostProcess, get_rotate_crop_image,
//! OCRReisizeNormImg and greedy CTC decoding.

use fast_image_resize::{
    FilterType, PixelType, ResizeAlg, ResizeOptions, Resizer, images::Image, images::ImageRef,
};
use rayon::prelude::*;

/// Zero-copy borrowed view over a top-down BGRA8 bitmap.
#[derive(Clone, Copy)]
pub struct ImgRef<'a> {
    pub w: usize,
    pub h: usize,
    pub stride: usize,
    pub px: &'a [u8],
}

/// Corners clockwise from top-left, in source image pixels.
pub type Quad = [[f32; 2]; 4];

/// A source region and the detector input size it is resized to.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Tile {
    pub x0: usize,
    pub x1: usize,
    pub y0: usize,
    pub y1: usize,
    pub dw: usize,
    pub dh: usize,
    /// Boxes whose centre falls in [keep_x0, keep_x1) x [keep_y0, keep_y1) belong to this tile.
    pub keep_x0: f32,
    pub keep_x1: f32,
    pub keep_y0: f32,
    pub keep_y1: f32,
}

pub struct DetParams {
    pub thresh: f32,
    pub box_thresh: f32,
    pub unclip: f32,
    pub max_candidates: usize,
    /// Images whose short side is below this are upscaled (PaddleX limit_type "min").
    pub min_side: usize,
    /// Longest detector input side. Screenshots lose nothing at 2048 and it
    /// saves a sixth of the time on 150% and 4K captures.
    pub max_side: usize,
    /// Overlap between tiles of tall/wide images, in detector pixels.
    pub overlap: usize,
}

pub const DET_PARAMS: DetParams = DetParams {
    thresh: 0.2,
    box_thresh: 0.4,
    unclip: 1.4,
    max_candidates: 3000,
    min_side: 64,
    max_side: 2048,
    overlap: 128,
};

fn round32(v: f32) -> usize {
    (((v / 32.0).round() as usize) * 32).max(32)
}

/// Plans 1D overlapping bands along one axis at scale `s`.
fn plan_bands(total: usize, s: f32, max_side: usize, overlap_det: usize) -> Vec<(usize, usize, f32, f32)> {
    if total as f32 * s <= max_side as f32 * 1.25 {
        return vec![(0, total, f32::MIN, f32::MAX)];
    }
    let band = (max_side as f32 / s).ceil().max(1.0) as usize;
    let overlap = (overlap_det as f32 / s).ceil() as usize;
    let overlap = overlap.min(band / 2);
    let mut segs = Vec::new();
    let mut p0 = 0;
    loop {
        let p1 = (p0 + band).min(total);
        segs.push((p0, p1, 0.0f32, 0.0f32));
        if p1 == total {
            break;
        }
        p0 = p1 - overlap;
    }
    let n = segs.len();
    let half = overlap as f32 / 2.0;
    for (i, seg) in segs.iter_mut().enumerate() {
        seg.2 = if i == 0 { f32::MIN } else { seg.0 as f32 + half };
        seg.3 = if i + 1 == n { f32::MAX } else { seg.1 as f32 - half };
    }
    segs
}

/// Plans detection: one pass over the whole image, or overlapping bands for
/// long vertical captures (e.g. scrolling screenshots) or ultrawide multi-monitor
/// captures so text stays legible at `max_side`.
pub fn plan_tiles(w: usize, h: usize, p: &DetParams) -> Vec<Tile> {
    let short = w.min(h) as f32;
    let up = if short < p.min_side as f32 {
        p.min_side as f32 / short
    } else {
        1.0
    };
    let s_w = (p.max_side as f32 / w as f32).min(up);
    let s_h = (p.max_side as f32 / h as f32).min(up);

    // Fits comfortably in a single pass: standard screens (including 16:9 4K / 21:9)
    // run in one pass; only tall scrolling captures or ultrawide multi-monitor strips
    // (> 2.5:1 aspect) split into overlapping tiles.
    let need_vert = h as f32 * s_w > p.max_side as f32 * 1.25;
    let need_horiz = (w as f32 > h as f32 * 2.5) && (w as f32 * s_h > p.max_side as f32 * 1.25);
    if !need_vert && !need_horiz {
        let ratio = up.min(p.max_side as f32 / w.max(h) as f32);
        return vec![Tile {
            x0: 0,
            x1: w,
            y0: 0,
            y1: h,
            dw: round32(w as f32 * ratio),
            dh: round32(h as f32 * ratio),
            keep_x0: f32::MIN,
            keep_x1: f32::MAX,
            keep_y0: f32::MIN,
            keep_y1: f32::MAX,
        }];
    }

    // Choose scale from the shorter side (capped so degenerate 1x50000 strips don't explode tiles).
    let s = if need_vert { s_w } else { s_h }.min(2.0);
    let xs = plan_bands(w, s, p.max_side, p.overlap);
    let ys = plan_bands(h, s, p.max_side, p.overlap);
    let mut tiles = Vec::with_capacity(xs.len() * ys.len());
    for &(y0, y1, ky0, ky1) in &ys {
        for &(x0, x1, kx0, kx1) in &xs {
            tiles.push(Tile {
                x0,
                x1,
                y0,
                y1,
                dw: round32((x1 - x0) as f32 * s),
                dh: round32((y1 - y0) as f32 * s),
                keep_x0: kx0,
                keep_x1: kx1,
                keep_y0: ky0,
                keep_y1: ky1,
            });
        }
    }
    tiles
}

/// Per-output-pixel source taps for one axis of a bilinear resize
/// (half-pixel centres, as cv2.INTER_LINEAR), offset by `from`.
fn taps(from: usize, src: usize, dst: usize) -> Vec<(usize, usize, f32)> {
    let scale = src as f32 / dst as f32;
    (0..dst)
        .map(|i| {
            let f = ((i as f32 + 0.5) * scale - 0.5).max(0.0);
            let i0 = (f as usize).min(src - 1);
            let i1 = (i0 + 1).min(src - 1);
            (from + i0, from + i1, f - i0 as f32)
        })
        .collect()
}

/// Converts a tightly packed BGRA8 buffer of shape `(dh, dw)` into planar `[3, dh, dw]` f32
/// using ImageNet normalization. Processes rows in parallel and writes each channel in
/// 64-pixel bursts to avoid L1d 32 KiB set-aliasing on power-of-two planes like 2048x1152.
fn bgra_to_norm_chw_parallel(
    bgra: &[u8],
    dw: usize,
    dh: usize,
    mean: [f32; 3],
    std: [f32; 3],
) -> Vec<f32> {
    let plane = dw * dh;
    let total = 3 * plane;
    let mut out = Vec::<f32>::with_capacity(total);
    // Safety: every element in 0..total is written below before out is returned.
    #[allow(clippy::uninit_vec)]
    unsafe {
        out.set_len(total);
    }
    let mul: [f32; 3] = std::array::from_fn(|c| 1.0 / 255.0 / std[c]);
    let add: [f32; 3] = std::array::from_fn(|c| -mean[c] / std[c]);

    let (p0, rest) = out.split_at_mut(plane);
    let (p1, p2) = rest.split_at_mut(plane);

    const ROWS_PER_CHUNK: usize = 32;
    let row_elems = ROWS_PER_CHUNK * dw;
    let bgra_chunk = ROWS_PER_CHUNK * dw * 4;

    p0.par_chunks_mut(row_elems)
        .zip(p1.par_chunks_mut(row_elems))
        .zip(p2.par_chunks_mut(row_elems))
        .zip(bgra.par_chunks(bgra_chunk))
        .for_each(|(((b_dst, g_dst), r_dst), src_chunk)| {
            const TILE: usize = 64;
            let n_px = b_dst.len();
            let mut tb = [0.0f32; TILE];
            let mut tg = [0.0f32; TILE];
            let mut tr = [0.0f32; TILE];
            let mut off = 0;
            while off < n_px {
                let len = (n_px - off).min(TILE);
                let px = &src_chunk[off * 4..(off + len) * 4];
                for i in 0..len {
                    let p = i * 4;
                    tb[i] = px[p] as f32 * mul[0] + add[0];
                    tg[i] = px[p + 1] as f32 * mul[1] + add[1];
                    tr[i] = px[p + 2] as f32 * mul[2] + add[2];
                }
                b_dst[off..off + len].copy_from_slice(&tb[..len]);
                g_dst[off..off + len].copy_from_slice(&tg[..len]);
                r_dst[off..off + len].copy_from_slice(&tr[..len]);
                off += len;
            }
        });
    out
}

/// Fallback parallel bilinear resize + normalize directly from strided BGRA8.
#[allow(clippy::too_many_arguments)]
fn resize_norm_chw_bgra_parallel(
    img: &ImgRef<'_>,
    x0: usize,
    x1: usize,
    y0: usize,
    y1: usize,
    dw: usize,
    dh: usize,
    mean: [f32; 3],
    std: [f32; 3],
) -> Vec<f32> {
    let xs = taps(x0, x1 - x0, dw);
    let ys = taps(y0, y1 - y0, dh);
    let plane = dh * dw;
    let total = 3 * plane;
    let mut out = Vec::<f32>::with_capacity(total);
    #[allow(clippy::uninit_vec)]
    unsafe {
        out.set_len(total);
    }
    let mul: [f32; 3] = std::array::from_fn(|c| 1.0 / 255.0 / std[c]);
    let add: [f32; 3] = std::array::from_fn(|c| -mean[c] / std[c]);
    let (p0, rest) = out.split_at_mut(plane);
    let (p1, p2) = rest.split_at_mut(plane);

    p0.par_chunks_mut(dw)
        .zip(p1.par_chunks_mut(dw))
        .zip(p2.par_chunks_mut(dw))
        .zip(ys.par_iter())
        .for_each(|(((b_row, g_row), r_row), &(ry0, ry1, fy))| {
            let r0 = &img.px[ry0 * img.stride..ry0 * img.stride + img.w * 4];
            let r1 = &img.px[ry1 * img.stride..ry1 * img.stride + img.w * 4];
            const TILE: usize = 64;
            let mut tb = [0.0f32; TILE];
            let mut tg = [0.0f32; TILE];
            let mut tr = [0.0f32; TILE];
            let mut off = 0;
            while off < dw {
                let len = (dw - off).min(TILE);
                for i in 0..len {
                    let (rx0, rx1, fx) = xs[off + i];
                    let p00 = rx0 * 4;
                    let p01 = rx1 * 4;
                    let interp = |c: usize| {
                        let a = r0[p00 + c] as f32;
                        let b = r0[p01 + c] as f32;
                        let d = r1[p00 + c] as f32;
                        let e = r1[p01 + c] as f32;
                        let top = a + (b - a) * fx;
                        let bot = d + (e - d) * fx;
                        (top + (bot - top) * fy) * mul[c] + add[c]
                    };
                    tb[i] = interp(0);
                    tg[i] = interp(1);
                    tr[i] = interp(2);
                }
                b_row[off..off + len].copy_from_slice(&tb[..len]);
                g_row[off..off + len].copy_from_slice(&tg[..len]);
                r_row[off..off + len].copy_from_slice(&tr[..len]);
                off += len;
            }
        });
    out
}

/// The detector input for a tile: `[3, dh, dw]`, BGR with ImageNet statistics
/// applied per channel index, as PaddleOCR does. Runs on the current Rayon pool.
pub fn det_input(img: &ImgRef<'_>, t: &Tile) -> Vec<f32> {
    const MEAN: [f32; 3] = [0.485, 0.456, 0.406];
    const STD: [f32; 3] = [0.229, 0.224, 0.225];
    // Fast path: tightly packed BGRA -> AVX2/SSE4.1 SIMD resize via fast_image_resize.
    let tight_len = img.w * img.h * 4;
    if img.stride == img.w * 4 && img.px.len() >= tight_len {
        let tw = t.x1 - t.x0;
        let th = t.y1 - t.y0;
        if tw == t.dw && th == t.dh && t.x0 == 0 && t.y0 == 0 && tw == img.w && th == img.h {
            return bgra_to_norm_chw_parallel(&img.px[..tight_len], t.dw, t.dh, MEAN, STD);
        }
        if let Ok(src_ref) =
            ImageRef::new(img.w as u32, img.h as u32, &img.px[..tight_len], PixelType::U8x4)
        {
            let mut dst = Image::new(t.dw as u32, t.dh as u32, PixelType::U8x4);
            let opts = ResizeOptions::new()
                .resize_alg(ResizeAlg::Convolution(FilterType::Bilinear))
                .use_alpha(false)
                .crop(t.x0 as f64, t.y0 as f64, tw as f64, th as f64);
            let mut resizer = Resizer::new();
            if resizer.resize(&src_ref, &mut dst, &opts).is_ok() {
                return bgra_to_norm_chw_parallel(dst.buffer(), t.dw, t.dh, MEAN, STD);
            }
        }
    }
    resize_norm_chw_bgra_parallel(img, t.x0, t.x1, t.y0, t.y1, t.dw, t.dh, MEAN, STD)
}

/// Self-contained rotated rectangle (replaces the `rten-imageproc` dependency).
#[derive(Clone, Copy, Debug)]
pub struct RotatedRect {
    center: [f32; 2],
    u: [f32; 2],
    v: [f32; 2],
    width: f32,
    height: f32,
}

impl RotatedRect {
    pub fn width(&self) -> f32 {
        self.width
    }

    pub fn height(&self) -> f32 {
        self.height
    }

    pub fn expanded(&self, dw: f32, dh: f32) -> Self {
        Self {
            width: self.width + dw,
            height: self.height + dh,
            ..*self
        }
    }

    pub fn corners(&self) -> [[f32; 2]; 4] {
        let hw = self.width * 0.5;
        let hh = self.height * 0.5;
        let ux = self.u[0] * hw;
        let uy = self.u[1] * hw;
        let vx = self.v[0] * hh;
        let vy = self.v[1] * hh;
        let [cx, cy] = self.center;
        [
            [cx - ux - vx, cy - uy - vy],
            [cx + ux - vx, cy + uy - vy],
            [cx + ux + vx, cy + uy + vy],
            [cx - ux + vx, cy - uy + vy],
        ]
    }
}

/// Andrew's monotone chain convex hull + minimum-area oriented bounding box.
pub fn min_area_rect(points: &[[f32; 2]]) -> Option<RotatedRect> {
    if points.len() < 2 {
        return None;
    }
    let mut pts = points.to_vec();
    pts.sort_unstable_by(|a, b| a[0].total_cmp(&b[0]).then(a[1].total_cmp(&b[1])));
    pts.dedup();
    if pts.len() < 2 {
        return None;
    }
    let cross = |o: [f32; 2], a: [f32; 2], b: [f32; 2]| {
        (a[0] - o[0]) * (b[1] - o[1]) - (a[1] - o[1]) * (b[0] - o[0])
    };
    let mut hull = Vec::with_capacity(pts.len() * 2);
    for &p in &pts {
        while hull.len() >= 2 && cross(hull[hull.len() - 2], hull[hull.len() - 1], p) <= 0.0 {
            hull.pop();
        }
        hull.push(p);
    }
    let lower_len = hull.len();
    for &p in pts.iter().rev().skip(1) {
        while hull.len() > lower_len && cross(hull[hull.len() - 2], hull[hull.len() - 1], p) <= 0.0
        {
            hull.pop();
        }
        hull.push(p);
    }
    if hull.len() > 1 {
        hull.pop();
    }
    let m = hull.len();
    if m < 2 {
        return None;
    }
    if m == 2 {
        let a = hull[0];
        let b = hull[1];
        let dx = b[0] - a[0];
        let dy = b[1] - a[1];
        let len = (dx * dx + dy * dy).sqrt();
        if len <= 1e-6 {
            return None;
        }
        let u = [dx / len, dy / len];
        let v = [-u[1], u[0]];
        return Some(RotatedRect {
            center: [(a[0] + b[0]) * 0.5, (a[1] + b[1]) * 0.5],
            u,
            v,
            width: len,
            height: 0.0,
        });
    }

    let mut best_area = f32::MAX;
    let mut best: Option<RotatedRect> = None;
    for i in 0..m {
        let a = hull[i];
        let b = hull[(i + 1) % m];
        let dx = b[0] - a[0];
        let dy = b[1] - a[1];
        let len = (dx * dx + dy * dy).sqrt();
        if len <= 1e-6 {
            continue;
        }
        let u = [dx / len, dy / len];
        let v = [-u[1], u[0]];
        let (mut min_u, mut max_u) = (f32::MAX, f32::MIN);
        let (mut min_v, mut max_v) = (f32::MAX, f32::MIN);
        for &p in &hull {
            let pu = p[0] * u[0] + p[1] * u[1];
            let pv = p[0] * v[0] + p[1] * v[1];
            min_u = min_u.min(pu);
            max_u = max_u.max(pu);
            min_v = min_v.min(pv);
            max_v = max_v.max(pv);
        }
        let w = max_u - min_u;
        let h = max_v - min_v;
        let area = w * h;
        if area < best_area {
            best_area = area;
            let cu = 0.5 * (min_u + max_u);
            let cv = 0.5 * (min_v + max_v);
            best = Some(RotatedRect {
                center: [cu * u[0] + cv * v[0], cu * u[1] + cv * v[1]],
                u,
                v,
                width: w,
                height: h,
            });
        }
    }
    best
}

#[inline]
fn order_corners(mut pts: [[f32; 2]; 4]) -> Quad {
    // Stack-only sort by x (4-element sorting network), then split left/right pairs by y.
    if pts[0][0] > pts[1][0] {
        pts.swap(0, 1);
    }
    if pts[2][0] > pts[3][0] {
        pts.swap(2, 3);
    }
    if pts[0][0] > pts[2][0] {
        pts.swap(0, 2);
    }
    if pts[1][0] > pts[3][0] {
        pts.swap(1, 3);
    }
    if pts[1][0] > pts[2][0] {
        pts.swap(1, 2);
    }
    let (lt, lb) = if pts[0][1] <= pts[1][1] {
        (pts[0], pts[1])
    } else {
        (pts[1], pts[0])
    };
    let (rt, rb) = if pts[2][1] <= pts[3][1] {
        (pts[2], pts[3])
    } else {
        (pts[3], pts[2])
    };
    [lt, rt, rb, lb]
}

/// Mean probability inside the convex CW quad using scanline x-interval clipping.
fn box_score(map: &[f32], mw: usize, mh: usize, q: &Quad) -> f32 {
    let xmin_f = q.iter().map(|p| p[0]).fold(f32::MAX, f32::min);
    let xmax_f = q.iter().map(|p| p[0]).fold(f32::MIN, f32::max);
    let ymin = q
        .iter()
        .map(|p| p[1])
        .fold(f32::MAX, f32::min)
        .floor()
        .clamp(0.0, (mh - 1) as f32) as usize;
    let ymax = q
        .iter()
        .map(|p| p[1])
        .fold(f32::MIN, f32::max)
        .ceil()
        .clamp(0.0, (mh - 1) as f32) as usize;
    let xmin_b = xmin_f.floor().clamp(0.0, (mw - 1) as f32);
    let xmax_b = xmax_f.ceil().clamp(0.0, (mw - 1) as f32);

    // Precompute edge vectors (dx, dy) and origin for CW quad interior:
    // dx * (y - ay) - dy * (x - ax) >= -1e-3
    let edges: [(f32, f32, f32, f32); 4] = std::array::from_fn(|i| {
        let a = q[i];
        let b = q[(i + 1) % 4];
        (a[0], a[1], b[0] - a[0], b[1] - a[1])
    });

    let (mut sum, mut n) = (0.0f64, 0usize);
    for y in ymin..=ymax {
        let yf = y as f32;
        let mut xl = xmin_b;
        let mut xr = xmax_b;
        let mut ok = true;
        for &(ax, ay, dx, dy) in &edges {
            let rhs = dx * (yf - ay) + 1e-3;
            if dy > 1e-6 {
                xr = xr.min(ax + rhs / dy);
            } else if dy < -1e-6 {
                xl = xl.max(ax + rhs / dy);
            } else if rhs < 0.0 {
                ok = false;
                break;
            }
        }
        if !ok || xl > xr {
            continue;
        }
        let x0 = xl.ceil().max(0.0) as usize;
        let x1 = xr.floor().min((mw - 1) as f32) as usize;
        if x0 <= x1 {
            let row = &map[y * mw + x0..=y * mw + x1];
            let row_sum: f32 = row.iter().copied().sum();
            sum += row_sum as f64;
            n += row.len();
        }
    }
    if n == 0 { 0.0 } else { (sum / n as f64) as f32 }
}

/// 8-connected components via in-place horizontal run-length flood-fill (zero `seen` buffer,
/// zero integer division/modulo). Emits leftmost/rightmost pixels per row for `min_area_rect`.
/// When `min_span > 0`, tiny specks whose bounding box width & height are both `< min_span`
/// are discarded before allocating point vectors or counting toward `max_candidates`.
fn components_u8(
    mask: &mut [u8],
    w: usize,
    h: usize,
    min_span: usize,
    max_candidates: usize,
) -> Vec<Vec<[f32; 2]>> {
    let mut out = Vec::new();
    let mut stack: Vec<(usize, usize, usize)> = Vec::new();
    let mut rows: Vec<(usize, usize)> = Vec::new();

    for y0 in 0..h {
        let row_off = y0 * w;
        let mut x0 = 0;
        while x0 < w {
            if mask[row_off + x0] == 0 {
                x0 += 1;
                continue;
            }
            // Scan the seed run on y0 and clear it in place.
            let mut xr = x0;
            while xr + 1 < w && mask[row_off + xr + 1] != 0 {
                xr += 1;
            }
            mask[row_off + x0..=row_off + xr].fill(0);

            rows.clear();
            let mut min_x = x0;
            let mut max_x = xr;
            let mut max_y = y0;
            stack.push((y0, x0, xr));

            while let Some((y, l, r)) = stack.pop() {
                let ry = y - y0;
                if ry >= rows.len() {
                    rows.resize(ry + 1, (usize::MAX, 0));
                }
                if l < rows[ry].0 {
                    rows[ry].0 = l;
                }
                if r > rows[ry].1 {
                    rows[ry].1 = r;
                }
                if l < min_x {
                    min_x = l;
                }
                if r > max_x {
                    max_x = r;
                }
                if y > max_y {
                    max_y = y;
                }

                let nx0 = l.saturating_sub(1);
                let nx1 = (r + 1).min(w - 1);
                let y_lo = y.saturating_sub(1);
                let y_hi = (y + 1).min(h - 1);
                for ny in y_lo..=y_hi {
                    if ny == y {
                        continue;
                    }
                    let off = ny * w;
                    let mut x = nx0;
                    while x <= nx1 {
                        if mask[off + x] == 0 {
                            x += 1;
                            continue;
                        }
                        let mut rl = x;
                        while rl > 0 && mask[off + rl - 1] != 0 {
                            rl -= 1;
                        }
                        let mut rr = x;
                        while rr + 1 < w && mask[off + rr + 1] != 0 {
                            rr += 1;
                        }
                        mask[off + rl..=off + rr].fill(0);
                        stack.push((ny, rl, rr));
                        x = rr + 2;
                    }
                }
            }

            if min_span == 0 || (max_x - min_x + 1 >= min_span && max_y - y0 + 1 >= min_span) {
                let mut pts = Vec::with_capacity(rows.len() * 2);
                for (r, &(lo, hi)) in rows.iter().enumerate() {
                    if lo <= hi {
                        let y = (y0 + r) as f32;
                        pts.push([lo as f32, y]);
                        if hi != lo {
                            pts.push([hi as f32, y]);
                        }
                    }
                }
                out.push(pts);
                if out.len() >= max_candidates {
                    return out;
                }
            }
            x0 = xr + 1;
        }
    }
    out
}

/// Public helper kept for unit tests.
#[cfg(test)]
pub fn components(mask: &[bool], w: usize, h: usize) -> Vec<Vec<[f32; 2]>> {
    let mut u8mask: Vec<u8> = mask.iter().map(|&b| u8::from(b)).collect();
    components_u8(&mut u8mask, w, h, 0, usize::MAX)
}

#[inline]
fn dist(a: [f32; 2], b: [f32; 2]) -> f32 {
    ((a[0] - b[0]).powi(2) + (a[1] - b[1]).powi(2)).sqrt()
}

/// DBPostProcess on a tile's `[mh, mw]` probability map, returning quads in
/// source image pixels.
pub fn db_boxes(
    map: &[f32],
    mw: usize,
    mh: usize,
    img_w: usize,
    img_h: usize,
    t: &Tile,
    p: &DetParams,
) -> Vec<Quad> {
    let mut mask: Vec<u8> = map.iter().map(|&v| u8::from(v > p.thresh)).collect();
    // Filter < 3 px specks BEFORE counting toward max_candidates so noisy upper
    // regions never truncate real text lower in the screenshot.
    let comps = components_u8(&mut mask, mw, mh, 3, p.max_candidates);
    let sx = (t.x1 - t.x0) as f32 / mw as f32;
    let sy = (t.y1 - t.y0) as f32 / mh as f32;
    let mut out = Vec::new();
    for pts in &comps {
        let Some(rect) = min_area_rect(pts) else {
            continue;
        };
        if rect.width().min(rect.height()) < 3.0 {
            continue;
        }
        let ordered = order_corners(rect.corners());
        if box_score(map, mw, mh, &ordered) < p.box_thresh {
            continue;
        }
        // unclip: offset the rect outwards by area * ratio / perimeter.
        let (w, h) = (rect.width(), rect.height());
        let d = w * h * p.unclip / (2.0 * (w + h));
        let grown = rect.expanded(2.0 * d, 2.0 * d);
        if grown.width().min(grown.height()) < 5.0 {
            continue;
        }
        let mut q = order_corners(grown.corners());
        for c in q.iter_mut() {
            c[0] = ((c[0] * sx).round() + t.x0 as f32).clamp(t.x0 as f32, img_w as f32);
            c[1] = ((c[1] * sy).round() + t.y0 as f32).clamp(t.y0 as f32, img_h as f32);
        }
        if dist(q[0], q[1]) <= 3.0 || dist(q[0], q[3]) <= 3.0 {
            continue;
        }
        let cx = q.iter().map(|c| c[0]).sum::<f32>() * 0.25;
        let cy = q.iter().map(|c| c[1]).sum::<f32>() * 0.25;
        if cx >= t.keep_x0 && cx < t.keep_x1 && cy >= t.keep_y0 && cy < t.keep_y1 {
            out.push(q);
        }
    }
    out
}

/// sorted_boxes: top to bottom, then left to right within a height-aware band
/// (scales gracefully from 8 px tiny fonts up to 4K 200% DPI UI text).
pub fn sort_boxes(b: &mut [Quad]) {
    b.sort_by(|a, c| {
        a[0][1]
            .total_cmp(&c[0][1])
            .then(a[0][0].total_cmp(&c[0][0]))
    });
    for i in 0..b.len().saturating_sub(1) {
        for j in (0..=i).rev() {
            let ha = (b[j][3][1] - b[j][0][1]).abs();
            let hb = (b[j + 1][3][1] - b[j + 1][0][1]).abs();
            let band = (ha.min(hb) * 0.6).clamp(6.0, 24.0);
            if (b[j + 1][0][1] - b[j][0][1]).abs() < band && b[j + 1][0][0] < b[j][0][0] {
                b.swap(j, j + 1);
            } else {
                break;
            }
        }
    }
}

pub const REC_H: usize = 48;
/// Default minimum recognition input width (verified on 16-image benchmark).
pub const DEFAULT_REC_MIN_W: usize = 128;
const REC_MAX_W: usize = 3200;

/// Estimates recognition input width for a quad (used for LPT longest-first scheduling).
pub fn estimate_rec_width(q: &Quad, min_w: usize) -> usize {
    let cw = dist(q[0], q[1]).max(dist(q[2], q[3])).max(1.0);
    let ch = dist(q[0], q[3]).max(dist(q[1], q[2])).max(1.0);
    let (ew, eh) = if ch / cw >= 1.5 { (ch, cw) } else { (cw, ch) };
    let rw = ((REC_H as f32 * ew / eh).ceil() as usize).clamp(1, REC_MAX_W);
    rw.max(min_w).next_multiple_of(8).min(REC_MAX_W)
}

/// Fused single-pass `crop + rot90_ccw + OCRResizeNormImg` directly from BGRA8 into
/// `[3, 48, W]` f32 (values mapped to `(v/255 - 0.5) / 0.5 = v / 127.5 - 1.0`, zero-padded
/// on the right to `W`, where `W` is rounded up to a multiple of 8 for stride-8 rec).
/// Returns `(tensor_data, input_w, resized_w, turned)`.
pub fn rec_input_from_bgra(img: &ImgRef<'_>, q: &Quad, min_w: usize) -> (Vec<f32>, usize, usize, bool) {
    let cw_f = dist(q[0], q[1]).max(dist(q[2], q[3])).max(1.0);
    let ch_f = dist(q[0], q[3]).max(dist(q[1], q[2])).max(1.0);
    let turned = ch_f / cw_f >= 1.5;
    let (eff_w, eff_h) = if turned { (ch_f, cw_f) } else { (cw_f, ch_f) };

    let rw = ((REC_H as f32 * eff_w / eff_h).ceil() as usize).clamp(1, REC_MAX_W);
    let w = rw.max(min_w).next_multiple_of(8).min(REC_MAX_W);
    let rw = rw.min(w);
    let plane = REC_H * w;
    let mut out = vec![0.0f32; 3 * plane];
    let (pb, rest) = out.split_at_mut(plane);
    let (pg, pr) = rest.split_at_mut(plane);

    const MUL: f32 = 1.0 / 127.5;
    const ADD: f32 = -1.0;

    // Axis-aligned horizontal fast path (nearly 100% of desktop UI screenshots).
    let axis_aligned = !turned
        && (q[1][1] - q[0][1]).abs() < 0.25
        && (q[3][0] - q[0][0]).abs() < 0.25
        && q[1][0] > q[0][0]
        && q[3][1] > q[0][1];

    if axis_aligned {
        let src_x0 = q[0][0];
        let src_y0 = q[0][1];
        let src_w = q[1][0] - q[0][0];
        let src_h = q[3][1] - q[0][1];
        let iw_max = (img.w - 1) as isize;
        let ih_max = (img.h - 1) as isize;

        let mut x_taps = Vec::with_capacity(rw);
        let sx_step = src_w / rw as f32;
        for u in 0..rw {
            let sx = src_x0 + (u as f32 + 0.5) * sx_step - 0.5;
            let xf = sx.floor();
            let ax = sx - xf;
            let x0 = (xf as isize).clamp(0, iw_max) as usize;
            let x1 = (xf as isize + 1).clamp(0, iw_max) as usize;
            x_taps.push((x0 * 4, x1 * 4, ax));
        }

        let sy_step = src_h / REC_H as f32;
        for v in 0..REC_H {
            let sy = src_y0 + (v as f32 + 0.5) * sy_step - 0.5;
            let yf = sy.floor();
            let ay = sy - yf;
            let y0 = (yf as isize).clamp(0, ih_max) as usize;
            let y1 = (yf as isize + 1).clamp(0, ih_max) as usize;
            let r0 = &img.px[y0 * img.stride..y0 * img.stride + img.w * 4];
            let r1 = &img.px[y1 * img.stride..y1 * img.stride + img.w * 4];
            let row_off = v * w;
            let b_dst = &mut pb[row_off..row_off + rw];
            let g_dst = &mut pg[row_off..row_off + rw];
            let r_dst = &mut pr[row_off..row_off + rw];
            for (u, &(p0, p1, ax)) in x_taps.iter().enumerate() {
                let sample = |c: usize| {
                    let a = r0[p0 + c] as f32;
                    let b = r0[p1 + c] as f32;
                    let d = r1[p0 + c] as f32;
                    let e = r1[p1 + c] as f32;
                    let top = a + (b - a) * ax;
                    let bot = d + (e - d) * ax;
                    (top + (bot - top) * ay) * MUL + ADD
                };
                b_dst[u] = sample(0);
                g_dst[u] = sample(1);
                r_dst[u] = sample(2);
            }
        }
        return (out, w, rw, false);
    }

    // General affine warp (rotated / vertical crops). For turned crops (rot90_ccw):
    //   output (u in 0..rw, v in 0..REC_H) maps to original crop (cu = 1 - fv, cv = fu)
    //   i.e., origin at q[1], along-u axis = q[2] - q[1] (down), along-v axis = q[0] - q[1] (left).
    let (origin, du, dv) = if turned {
        (
            q[1],
            [
                (q[2][0] - q[1][0]) / rw as f32,
                (q[2][1] - q[1][1]) / rw as f32,
            ],
            [
                (q[0][0] - q[1][0]) / REC_H as f32,
                (q[0][1] - q[1][1]) / REC_H as f32,
            ],
        )
    } else {
        (
            q[0],
            [
                (q[1][0] - q[0][0]) / rw as f32,
                (q[1][1] - q[0][1]) / rw as f32,
            ],
            [
                (q[3][0] - q[0][0]) / REC_H as f32,
                (q[3][1] - q[0][1]) / REC_H as f32,
            ],
        )
    };

    let iw_max = (img.w - 1) as isize;
    let ih_max = (img.h - 1) as isize;
    let stride = img.stride;
    let px = img.px;

    for v in 0..REC_H {
        let fv = v as f32 + 0.5;
        let base_x = origin[0] + dv[0] * fv - 0.5;
        let base_y = origin[1] + dv[1] * fv - 0.5;
        let row_off = v * w;
        let b_dst = &mut pb[row_off..row_off + rw];
        let g_dst = &mut pg[row_off..row_off + rw];
        let r_dst = &mut pr[row_off..row_off + rw];
        for u in 0..rw {
            let fu = u as f32 + 0.5;
            let sx = base_x + du[0] * fu;
            let sy = base_y + du[1] * fu;
            let (xf, yf) = (sx.floor(), sy.floor());
            let (ax, ay) = (sx - xf, sy - yf);
            let x0 = (xf as isize).clamp(0, iw_max) as usize * 4;
            let x1 = (xf as isize + 1).clamp(0, iw_max) as usize * 4;
            let y0 = (yf as isize).clamp(0, ih_max) as usize * stride;
            let y1 = (yf as isize + 1).clamp(0, ih_max) as usize * stride;
            let sample = |c: usize| {
                let a = px[y0 + x0 + c] as f32;
                let b = px[y0 + x1 + c] as f32;
                let d = px[y1 + x0 + c] as f32;
                let e = px[y1 + x1 + c] as f32;
                let top = a + (b - a) * ax;
                let bot = d + (e - d) * ax;
                (top + (bot - top) * ay) * MUL + ADD
            };
            b_dst[u] = sample(0);
            g_dst[u] = sample(1);
            r_dst[u] = sample(2);
        }
    }
    (out, w, rw, turned)
}

pub struct Decoded<'a> {
    pub text: String,
    /// Per emitted character: borrowed token text, centre as a fraction of the
    /// crop's length, probability. Zero per-character heap allocation.
    pub chars: Vec<(&'a str, f32, f32)>,
}

/// Greedy CTC decode of `[t, c]` class probabilities (fallback path when `LinearHead` is absent).
/// Uses mathematical O(1) early-exit (`p > 0.5` is guaranteed unique argmax on softmax output).
pub fn ctc_decode<'a>(
    probs: &[f32],
    t: usize,
    c: usize,
    dict: &[&'a str],
    input_w: usize,
    resized_w: usize,
) -> Decoded<'a> {
    let mut text = String::new();
    let mut chars = Vec::new();
    let mut prev = 0usize;
    let step = input_w as f32 / t as f32;
    for ti in 0..t {
        let row = &probs[ti * c..(ti + 1) * c];
        let (best, bp) = if row[0] > 0.5 {
            (0usize, row[0])
        } else if prev != 0 && prev < c && row[prev] > 0.5 {
            (prev, row[prev])
        } else {
            let (mut b_idx, mut b_val) = (0usize, row[0]);
            for (k, &v) in row.iter().enumerate().skip(1) {
                if v > b_val {
                    b_val = v;
                    b_idx = k;
                    if v > 0.5 {
                        break;
                    }
                }
            }
            (b_idx, b_val)
        };
        if best != 0 && best != prev {
            let s = if best - 1 < dict.len() {
                dict[best - 1]
            } else {
                " "
            };
            text.push_str(s);
            let cx = ((ti as f32 + 0.5) * step / resized_w as f32).clamp(0.0, 1.0);
            chars.push((s, cx, bp));
        }
        prev = best;
    }
    Decoded { text, chars }
}

fn stands_alone(ch: char) -> bool {
    matches!(ch as u32,
        0x3040..=0x30FF | 0x3400..=0x4DBF | 0x4E00..=0x9FFF | 0xF900..=0xFAFF | 0xAC00..=0xD7AF | 0x3000..=0x303F | 0xFF00..=0xFFEF)
}

pub struct Word {
    pub text: String,
    pub quad: Quad,
    pub conf: f32,
}

/// Splits a decoded line into words, CJK characters standing alone as
/// OneOCR reports them and other runs split at spaces, and places each
/// along the line quad from the CTC character centres.
pub fn words(d: &Decoded<'_>, q: &Quad, turned: bool) -> Vec<Word> {
    let n = d.chars.len();
    if n == 0 {
        return Vec::new();
    }
    let gap = if n > 1 {
        (d.chars[n - 1].1 - d.chars[0].1) / (n - 1) as f32
    } else {
        0.5
    };
    let lo = |i: usize| {
        if i == 0 {
            (d.chars[0].1 - gap * 0.5).max(0.0)
        } else {
            (d.chars[i - 1].1 + d.chars[i].1) * 0.5
        }
    };
    let hi = |i: usize| {
        if i + 1 == n {
            (d.chars[n - 1].1 + gap * 0.5).min(1.0)
        } else {
            (d.chars[i].1 + d.chars[i + 1].1) * 0.5
        }
    };
    let (a0, a1, b0, b1) = if turned {
        (q[0], q[3], q[1], q[2])
    } else {
        (q[0], q[1], q[3], q[2])
    };
    let lerp =
        |p: [f32; 2], r: [f32; 2], t: f32| [p[0] + (r[0] - p[0]) * t, p[1] + (r[1] - p[1]) * t];
    let place = |s: f32, e: f32| -> Quad {
        let (ts, te, bs, be) = (
            lerp(a0, a1, s),
            lerp(a0, a1, e),
            lerp(b0, b1, s),
            lerp(b0, b1, e),
        );
        if turned {
            [ts, bs, be, te]
        } else {
            [ts, te, be, bs]
        }
    };
    let mut out = Vec::new();
    let mut flush = |s: usize, e: usize| {
        let mut text = String::new();
        let mut conf = f32::MAX;
        for &(tok, _, p) in &d.chars[s..=e] {
            text.push_str(tok);
            conf = conf.min(p);
        }
        out.push(Word {
            text,
            quad: place(lo(s), hi(e)),
            conf,
        });
    };
    let mut start: Option<usize> = None;
    for i in 0..n {
        let ch = d.chars[i].0.chars().next().unwrap_or(' ');
        if ch == ' ' || stands_alone(ch) {
            if let Some(s) = start.take() {
                flush(s, i - 1);
            }
            if ch != ' ' {
                flush(i, i);
            }
        } else if start.is_none() {
            start = Some(i);
        }
    }
    if let Some(s) = start {
        flush(s, n - 1);
    }
    out
}

#[derive(Clone, Copy, PartialEq)]
enum Kind {
    Wide,
    Narrow,
    Skip,
}

fn kind(s: &str) -> Kind {
    let Some(ch) = s.chars().next() else {
        return Kind::Skip;
    };
    match ch as u32 {
        0x3000..=0x303F | 0xFF00..=0xFFEF | 0x2000..=0x206F => Kind::Skip,
        _ if stands_alone(ch) => Kind::Wide,
        _ if ch.is_whitespace() => Kind::Skip,
        _ => Kind::Narrow,
    }
}

fn latin_pair(a: &str, b: &str) -> bool {
    let first = |s: &str| s.chars().next().unwrap_or(' ');
    let (a, b) = (first(a), first(b));
    let wordish = |ch: char| ch.is_alphanumeric() || ch == '\u{B7}';
    wordish(a) && wordish(b) && !(a.is_ascii_digit() && b.is_ascii_digit())
}

/// Cheap pre-check: returns false when a line cannot possibly insert any space
/// (pure CJK, single-word Latin with no model spaces, vertical text, etc.),
/// avoiding any pixel sampling or heap allocations.
fn has_gap_candidate(d: &Decoded<'_>) -> bool {
    if d.chars.len() < 2 {
        return false;
    }
    let mut has_model_space = false;
    let mut has_latin_pair = false;
    let mut prev_solid: Option<(usize, Kind, &str)> = None;
    for (i, &(tok, _, _)) in d.chars.iter().enumerate() {
        if tok == " " {
            continue;
        }
        let k = kind(tok);
        if let Some((pi, pk, ps)) = prev_solid {
            if i > pi + 1 {
                if pk != Kind::Skip && k != Kind::Skip {
                    has_model_space = true;
                }
            } else {
                match (pk, k) {
                    (Kind::Wide, Kind::Narrow) | (Kind::Narrow, Kind::Wide) => return true,
                    (Kind::Narrow, Kind::Narrow) if latin_pair(ps, tok) => {
                        has_latin_pair = true;
                    }
                    _ => {}
                }
            }
        }
        prev_solid = Some((i, k, tok));
    }
    has_model_space && has_latin_pair
}

/// Samples a `u8` luma map of the upright crop directly from BGRA8 (only called for
/// lines that pass `has_gap_candidate`).
fn sample_crop_luma(img: &ImgRef<'_>, q: &Quad) -> (usize, usize, Vec<u8>) {
    let cw = dist(q[0], q[1]).max(dist(q[2], q[3])).round().max(1.0) as usize;
    let ch = dist(q[0], q[3]).max(dist(q[1], q[2])).round().max(1.0) as usize;
    let mut lum = Vec::with_capacity(cw * ch);

    let axis_aligned = (q[1][1] - q[0][1]).abs() < 0.25
        && (q[3][0] - q[0][0]).abs() < 0.25
        && q[1][0] > q[0][0]
        && q[3][1] > q[0][1];

    let iw_max = (img.w - 1) as isize;
    let ih_max = (img.h - 1) as isize;

    if axis_aligned {
        let x0 = (q[0][0].round() as isize).clamp(0, iw_max) as usize;
        let y0 = (q[0][1].round() as isize).clamp(0, ih_max) as usize;
        let x1 = (x0 + cw).min(img.w);
        let y1 = (y0 + ch).min(img.h);
        let actual_w = x1.saturating_sub(x0);
        let actual_h = y1.saturating_sub(y0);
        if actual_w >= 2 && actual_h >= 2 {
            lum.clear();
            for y in y0..y1 {
                let row = &img.px[y * img.stride + x0 * 4..y * img.stride + x1 * 4];
                for p in row.chunks_exact(4) {
                    lum.push(((p[0] as u32 * 29 + p[1] as u32 * 150 + p[2] as u32 * 77) >> 8) as u8);
                }
            }
            return (actual_w, actual_h, lum);
        }
    }

    let ux = [
        (q[1][0] - q[0][0]) / cw as f32,
        (q[1][1] - q[0][1]) / cw as f32,
    ];
    let vy = [
        (q[3][0] - q[0][0]) / ch as f32,
        (q[3][1] - q[0][1]) / ch as f32,
    ];
    for v in 0..ch {
        let fv = v as f32 + 0.5;
        let bx = q[0][0] + vy[0] * fv;
        let by = q[0][1] + vy[1] * fv;
        for u in 0..cw {
            let fu = u as f32 + 0.5;
            let x = ((bx + ux[0] * fu) as isize).clamp(0, iw_max) as usize;
            let y = ((by + ux[1] * fu) as isize).clamp(0, ih_max) as usize;
            let off = y * img.stride + x * 4;
            let l = (img.px[off] as u32 * 29
                + img.px[off + 1] as u32 * 150
                + img.px[off + 2] as u32 * 77)
                >> 8;
            lum.push(l as u8);
        }
    }
    (cw, ch, lum)
}

/// Core gap-space insertion on an already-sampled `(cw, ch)` luma plane (`u8`).
/// Uses a stack `[u32; 256]` border histogram (zero sort/alloc) and computes contrast
/// from single-pass `min`/`max`.
fn add_gap_spaces_luma(d: &mut Decoded<'_>, cw: usize, ch: usize, lum: &[u8]) {
    const WN_SPACED: f32 = 0.26;
    const WN_ALONE: f32 = 0.36;
    const NN_MIN: f32 = 0.36;
    if cw < 2 || ch < 2 || lum.len() < cw * ch {
        return;
    }

    let mut hist = [0u32; 256];
    let mut border_n = 0u32;
    let top_row = &lum[..cw];
    let bot_row = &lum[(ch - 1) * cw..ch * cw];
    for &v in top_row {
        hist[v as usize] += 1;
    }
    for &v in bot_row {
        hist[v as usize] += 1;
    }
    border_n += (cw * 2) as u32;
    for y in 1..ch - 1 {
        hist[lum[y * cw] as usize] += 1;
        hist[lum[y * cw + cw - 1] as usize] += 1;
        border_n += 2;
    }
    let mid = border_n / 2;
    let mut acc = 0u32;
    let mut bg = 0i32;
    for (v, &cnt) in hist.iter().enumerate() {
        acc += cnt;
        if acc > mid {
            bg = v as i32;
            break;
        }
    }

    let (mut lmin, mut lmax) = (255u8, 0u8);
    for &v in &lum[..cw * ch] {
        if v < lmin {
            lmin = v;
        }
        if v > lmax {
            lmax = v;
        }
    }
    let contrast = (lmax as i32 - bg).max(bg - lmin as i32);
    if contrast < 32 {
        return;
    }
    let thresh = (contrast * 2 / 5).max(24);
    let mut col_ink = vec![false; cw];
    let (mut top, mut bottom) = (ch, 0usize);
    for y in 0..ch {
        let row = &lum[y * cw..(y + 1) * cw];
        let mut row_has_ink = false;
        for (x, &v) in row.iter().enumerate() {
            if (v as i32 - bg).abs() >= thresh {
                col_ink[x] = true;
                row_has_ink = true;
            }
        }
        if row_has_ink {
            if y < top {
                top = y;
            }
            bottom = y;
        }
    }
    if bottom < top {
        return;
    }
    let text_h = (bottom - top + 1) as f32;
    let gap = |a: f32, b: f32| {
        let (from, to) = (
            (a * cw as f32) as usize,
            ((b * cw as f32) as usize).min(cw),
        );
        let (mut best, mut run) = (0, 0);
        for &ink in col_ink.get(from..to).unwrap_or(&[]) {
            run = if ink { 0 } else { run + 1 };
            best = best.max(run);
        }
        best as f32 / text_h
    };

    let solid: Vec<usize> = (0..d.chars.len())
        .filter(|&i| d.chars[i].0 != " ")
        .collect();
    let pairs: Vec<(usize, usize, f32, bool)> = solid
        .windows(2)
        .map(|w| {
            (
                w[0],
                w[1],
                gap(d.chars[w[0]].1, d.chars[w[1]].1),
                w[1] > w[0] + 1,
            )
        })
        .collect();
    let mut spaced: Vec<f32> = pairs
        .iter()
        .filter(|p| {
            p.3 && kind(d.chars[p.0].0) != Kind::Skip && kind(d.chars[p.1].0) != Kind::Skip
        })
        .map(|p| p.2)
        .collect();
    spaced.sort_unstable_by(f32::total_cmp);
    let typical = spaced.get(spaced.len() / 2).copied();
    let mut insert_before = vec![false; d.chars.len()];
    let mut any_insert = false;
    for &(i, j, g, model) in &pairs {
        if model {
            continue;
        }
        let (a, b) = (d.chars[i].0, d.chars[j].0);
        let min = match (kind(a), kind(b), typical) {
            (Kind::Wide, Kind::Narrow, t) | (Kind::Narrow, Kind::Wide, t) => {
                if t.is_some() {
                    WN_SPACED
                } else {
                    WN_ALONE
                }
            }
            (Kind::Narrow, Kind::Narrow, Some(t)) if latin_pair(a, b) => NN_MIN.max(0.8 * t),
            _ => continue,
        };
        if g >= min {
            insert_before[j] = true;
            any_insert = true;
        }
    }
    if !any_insert {
        return;
    }
    let mut out = Vec::with_capacity(d.chars.len() + 4);
    for (i, &ch) in d.chars.iter().enumerate() {
        if insert_before[i] {
            let prev = d.chars[i - 1];
            out.push((" ", (prev.1 + ch.1) * 0.5, prev.2.min(ch.2)));
        }
        out.push(ch);
    }
    d.text.clear();
    for &(tok, _, _) in &out {
        d.text.push_str(tok);
    }
    d.chars = out;
}

/// Puts back spaces the recogniser drops, as in `"12:30 价格 1,000"`, sampling luma
/// directly from BGRA only when the line has candidate gap pairs.
pub fn add_gap_spaces_from_bgra(d: &mut Decoded<'_>, img: &ImgRef<'_>, q: &Quad, turned: bool) {
    if turned || !has_gap_candidate(d) {
        return;
    }
    let (cw, ch, lum) = sample_crop_luma(img, q);
    add_gap_spaces_luma(d, cw, ch, &lum);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn components_finds_every_long_thin_bar() {
        let (w, h) = (300, 80);
        let mut mask = vec![false; w * h];
        for k in 0..6 {
            for y in 4 + k * 12..8 + k * 12 {
                for x in 10 + k..290 - k {
                    mask[y * w + x] = true;
                }
            }
        }
        let comps = components(&mask, w, h);
        assert_eq!(comps.len(), 6);
        for c in &comps {
            let r = min_area_rect(c).unwrap();
            assert!(r.width().max(r.height()) > 260.0);
        }
    }

    #[test]
    fn components_joins_diagonal_neighbours() {
        let (w, h) = (4, 4);
        let mut mask = vec![false; 16];
        mask[0] = true;
        mask[5] = true;
        mask[10] = true;
        assert_eq!(components(&mask, w, h).len(), 1);
    }

    #[test]
    fn plan_tiles_single_pass_for_screens() {
        for (w, h) in [(1920, 1080), (3840, 2160), (1080, 1920), (320, 56)] {
            let t = plan_tiles(w, h, &DET_PARAMS);
            assert_eq!(t.len(), 1, "{w}x{h}");
            assert!(
                t[0].dw.max(t[0].dh) <= DET_PARAMS.max_side.max(64 * 6),
                "{w}x{h}: {:?}",
                t[0]
            );
            assert_eq!(t[0].dw % 32, 0);
        }
        let t = plan_tiles(420, 30, &DET_PARAMS);
        assert_eq!(t[0].dh, 64);
    }

    #[test]
    fn plan_tiles_bands_tall_and_ultrawide_captures() {
        let tiles = plan_tiles(1920, 20000, &DET_PARAMS);
        assert!(tiles.len() > 5);
        assert_eq!(tiles[0].y0, 0);
        assert_eq!(tiles.last().unwrap().y1, 20000);
        for pair in tiles.windows(2) {
            assert!(pair[1].y0 < pair[0].y1, "tiles overlap");
            assert_eq!(pair[0].keep_y1, pair[1].keep_y0, "keep ranges meet");
        }
        for t in &tiles {
            assert!(t.dh <= DET_PARAMS.max_side + 32);
        }

        let wide = plan_tiles(7680, 1080, &DET_PARAMS);
        assert!(wide.len() >= 3);
        assert_eq!(wide[0].x0, 0);
        assert_eq!(wide.last().unwrap().x1, 7680);
    }

    #[test]
    fn sort_boxes_reads_rows_left_to_right() {
        let q =
            |x: f32, y: f32| -> Quad { [[x, y], [x + 10.0, y], [x + 10.0, y + 5.0], [x, y + 5.0]] };
        let mut b = vec![q(50.0, 13.0), q(0.0, 40.0), q(10.0, 10.0)];
        sort_boxes(&mut b);
        assert_eq!(b[0][0], [10.0, 10.0]);
        assert_eq!(b[1][0], [50.0, 13.0]);
        assert_eq!(b[2][0], [0.0, 40.0]);
    }

    #[test]
    fn ctc_decode_collapses_repeats_and_blanks() {
        let dict = ["a", "b"];
        let seq = [1, 1, 0, 1, 2, 3, 2];
        let c = 4;
        let mut probs = vec![0.0f32; seq.len() * c];
        for (t, &k) in seq.iter().enumerate() {
            probs[t * c + k] = 0.9;
        }
        let d = ctc_decode(&probs, seq.len(), c, &dict, 70, 70);
        assert_eq!(d.text, "aab b");
        assert_eq!(d.chars.len(), 5);
        assert!(
            d.chars.windows(2).all(|p| p[0].1 < p[1].1),
            "centres increase"
        );
    }

    fn blocks_bgra(w: usize, h: usize, cols: &[(usize, usize)]) -> Vec<u8> {
        let mut px = vec![255u8; w * h * 4];
        for &(a, b) in cols {
            for y in 4..h - 4 {
                for x in a..b {
                    let off = (y * w + x) * 4;
                    px[off..off + 3].fill(0);
                }
            }
        }
        px
    }

    fn decoded<'a>(chars: &[(&'a str, f32)]) -> Decoded<'a> {
        Decoded {
            text: chars.iter().map(|c| c.0).collect(),
            chars: chars.iter().map(|c| (c.0, c.1, 0.9)).collect(),
        }
    }

    #[test]
    fn add_gap_spaces_between_cjk_and_latin() {
        let px = blocks_bgra(100, 20, &[(10, 30), (45, 55), (57, 67)]);
        let img = ImgRef { w: 100, h: 20, stride: 400, px: &px };
        let q: Quad = [[0.0, 0.0], [100.0, 0.0], [100.0, 20.0], [0.0, 20.0]];
        let mut d = decoded(&[("\u{4EF7}", 0.2), ("1", 0.5), ("\u{683C}", 0.62)]);
        add_gap_spaces_from_bgra(&mut d, &img, &q, false);
        assert_eq!(d.text, "\u{4EF7} 1\u{683C}");
        assert_eq!(d.chars.len(), 4);
        assert_eq!(d.chars[1].0, " ");
    }

    #[test]
    fn add_gap_spaces_leaves_latin_and_punctuation_alone() {
        let px = blocks_bgra(100, 20, &[(10, 20), (45, 55), (80, 90)]);
        let img = ImgRef { w: 100, h: 20, stride: 400, px: &px };
        let q: Quad = [[0.0, 0.0], [100.0, 0.0], [100.0, 20.0], [0.0, 20.0]];
        let mut d = decoded(&[("i", 0.15), ("l", 0.5), ("\u{FF0C}", 0.85)]);
        add_gap_spaces_from_bgra(&mut d, &img, &q, false);
        assert_eq!(d.text, "il\u{FF0C}");
    }

    #[test]
    fn add_gap_spaces_follows_the_models_spacing_in_latin() {
        let px = blocks_bgra(100, 20, &[(5, 15), (25, 35), (60, 70), (72, 82)]);
        let img = ImgRef { w: 100, h: 20, stride: 400, px: &px };
        let q: Quad = [[0.0, 0.0], [100.0, 0.0], [100.0, 20.0], [0.0, 20.0]];
        let mut d = decoded(&[("a", 0.1), (" ", 0.2), ("b", 0.3), ("c", 0.65), ("d", 0.77)]);
        add_gap_spaces_from_bgra(&mut d, &img, &q, false);
        assert_eq!(d.text, "a b cd");
        let mut d = decoded(&[("a", 0.1), ("b", 0.3), ("c", 0.65)]);
        add_gap_spaces_from_bgra(&mut d, &img, &q, false);
        assert_eq!(d.text, "abc");
    }

    #[test]
    fn add_gap_spaces_skips_vertical_text() {
        let px = blocks_bgra(100, 20, &[(10, 30), (45, 55)]);
        let img = ImgRef { w: 100, h: 20, stride: 400, px: &px };
        let q: Quad = [[0.0, 0.0], [100.0, 0.0], [100.0, 20.0], [0.0, 20.0]];
        let mut d = decoded(&[("\u{4EF7}", 0.2), ("1", 0.5)]);
        add_gap_spaces_from_bgra(&mut d, &img, &q, true);
        assert_eq!(d.text, "\u{4EF7}1");
    }

    #[test]
    fn words_split_latin_at_spaces_and_cjk_per_char() {
        let mk = |s: &[&'static str]| Decoded {
            text: s.concat(),
            chars: s
                .iter()
                .enumerate()
                .map(|(i, &c)| (c, (i as f32 + 0.5) / s.len() as f32, 0.9))
                .collect(),
        };
        let q: Quad = [[0.0, 0.0], [100.0, 0.0], [100.0, 10.0], [0.0, 10.0]];
        let w = words(&mk(&["O", "K", " ", "g", "o", "中", "文"]), &q, false);
        let texts: Vec<_> = w.iter().map(|w| w.text.as_str()).collect();
        assert_eq!(texts, ["OK", "go", "中", "文"]);
        assert!(
            w.windows(2)
                .all(|p| p[0].quad[1][0] <= p[1].quad[0][0] + 0.01),
            "left to right"
        );
        let v: Quad = [[0.0, 0.0], [10.0, 0.0], [10.0, 100.0], [0.0, 100.0]];
        let w = words(&mk(&["竖", "排"]), &v, true);
        assert!(w[0].quad[0][1] < w[1].quad[0][1]);
        assert!(
            (w[0].quad[1][0] - 10.0).abs() < 0.01,
            "words span the column"
        );
    }
}
