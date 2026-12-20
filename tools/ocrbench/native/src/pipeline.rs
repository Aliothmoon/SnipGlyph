//! PP-OCR pre- and post-processing shared by every backend, following
//! PaddleX 3.x: DetResizeForTest + ImageNet normalisation, DBPostProcess,
//! get_rotate_crop_image, OCRReisizeNormImg and CTCLabelDecode.

use rten_imageproc::{PointF, RotatedRect, min_area_rect};

/// A BGR8 image.
pub struct Img {
    pub w: usize,
    pub h: usize,
    pub px: Vec<u8>, // w*h*3, BGR
}

impl Img {
    pub fn from_bgra(src: &[u8], w: usize, h: usize, stride: usize) -> Img {
        let mut px = Vec::with_capacity(w * h * 3);
        for y in 0..h {
            let row = &src[y * stride..y * stride + w * 4];
            for p in row.chunks_exact(4) {
                px.extend_from_slice(&p[..3]);
            }
        }
        Img { w, h, px }
    }
}

/// Clockwise from top-left, in source image pixels.
pub type Quad = [[f32; 2]; 4];

pub struct DetParams {
    pub thresh: f32,
    pub box_thresh: f32,
    pub unclip: f32,
    pub max_candidates: usize,
    pub limit_side: usize, // PaddleX limit_type "min": upscale when the short side is below this
    pub max_side: usize,   // PaddleX max_side_limit
}

/// Per-output-pixel source taps for one axis of a bilinear resize
/// (half-pixel centres, as cv2.INTER_LINEAR).
fn taps(src: usize, dst: usize) -> Vec<(usize, usize, f32)> {
    let scale = src as f32 / dst as f32;
    (0..dst)
        .map(|i| {
            let f = ((i as f32 + 0.5) * scale - 0.5).max(0.0);
            let i0 = (f as usize).min(src - 1);
            let i1 = (i0 + 1).min(src - 1);
            (i0, i1, f - i0 as f32)
        })
        .collect()
}

/// Resizes img to (dw, dh) with bilinear filtering and writes planar CHW
/// floats, mapping each byte v of channel c to (v*scale - mean[c]) / std[c].
fn resize_norm_chw(img: &Img, dw: usize, dh: usize, mean: [f32; 3], std: [f32; 3], out: &mut [f32], out_w: usize) {
    let xs = taps(img.w, dw);
    let ys = taps(img.h, dh);
    let plane = dh * out_w;
    let mul: [f32; 3] = std::array::from_fn(|c| 1.0 / 255.0 / std[c]);
    let add: [f32; 3] = std::array::from_fn(|c| -mean[c] / std[c]);
    let stride = img.w * 3;
    for (y, &(y0, y1, fy)) in ys.iter().enumerate() {
        let r0 = &img.px[y0 * stride..y0 * stride + stride];
        let r1 = &img.px[y1 * stride..y1 * stride + stride];
        for (x, &(x0, x1, fx)) in xs.iter().enumerate() {
            for c in 0..3 {
                let a = r0[x0 * 3 + c] as f32;
                let b = r0[x1 * 3 + c] as f32;
                let d = r1[x0 * 3 + c] as f32;
                let e = r1[x1 * 3 + c] as f32;
                let top = a + (b - a) * fx;
                let bot = d + (e - d) * fx;
                let v = top + (bot - top) * fy;
                out[c * plane + y * out_w + x] = v * mul[c] + add[c];
            }
        }
    }
}

/// The detector input size for an image, per PaddleX DetResizeForTest
/// (limit_type "min" plus max_side_limit), rounded to multiples of 32.
pub fn det_size(w: usize, h: usize, p: &DetParams) -> (usize, usize) {
    let mut ratio = 1.0f32;
    let short = w.min(h) as f32;
    if short < p.limit_side as f32 {
        ratio = p.limit_side as f32 / short;
    }
    let long = w.max(h) as f32 * ratio;
    if long > p.max_side as f32 {
        ratio = p.max_side as f32 / w.max(h) as f32;
    }
    let r32 = |v: f32| (((v / 32.0).round() as usize) * 32).max(32);
    (r32(w as f32 * ratio), r32(h as f32 * ratio))
}

pub fn det_input(img: &Img, dw: usize, dh: usize) -> Vec<f32> {
    let mut out = vec![0f32; 3 * dw * dh];
    resize_norm_chw(img, dw, dh, [0.485, 0.456, 0.406], [0.229, 0.224, 0.225], &mut out, dw);
    out
}

fn order_corners(c: [PointF; 4]) -> Quad {
    // get_mini_boxes: sort by x, then split the left and right pairs by y.
    let mut pts: Vec<[f32; 2]> = c.iter().map(|p| [p.x, p.y]).collect();
    pts.sort_by(|a, b| a[0].total_cmp(&b[0]));
    let (lt, lb) = if pts[0][1] <= pts[1][1] { (pts[0], pts[1]) } else { (pts[1], pts[0]) };
    let (rt, rb) = if pts[2][1] <= pts[3][1] { (pts[2], pts[3]) } else { (pts[3], pts[2]) };
    [lt, rt, rb, lb]
}

/// Mean probability inside the quad (box_score_fast).
fn box_score(map: &[f32], mw: usize, mh: usize, q: &Quad) -> f32 {
    let xmin = q.iter().map(|p| p[0]).fold(f32::MAX, f32::min).floor().clamp(0.0, (mw - 1) as f32) as usize;
    let xmax = q.iter().map(|p| p[0]).fold(f32::MIN, f32::max).ceil().clamp(0.0, (mw - 1) as f32) as usize;
    let ymin = q.iter().map(|p| p[1]).fold(f32::MAX, f32::min).floor().clamp(0.0, (mh - 1) as f32) as usize;
    let ymax = q.iter().map(|p| p[1]).fold(f32::MIN, f32::max).ceil().clamp(0.0, (mh - 1) as f32) as usize;
    let inside = |x: f32, y: f32| {
        // Convex quad, clockwise in image space: every edge cross product has the same sign.
        let mut pos = false;
        let mut neg = false;
        for i in 0..4 {
            let a = q[i];
            let b = q[(i + 1) % 4];
            let cross = (b[0] - a[0]) * (y - a[1]) - (b[1] - a[1]) * (x - a[0]);
            if cross > 1e-3 {
                pos = true;
            } else if cross < -1e-3 {
                neg = true;
            }
        }
        !(pos && neg)
    };
    let (mut sum, mut n) = (0f64, 0usize);
    for y in ymin..=ymax {
        for x in xmin..=xmax {
            if inside(x as f32, y as f32) {
                sum += map[y * mw + x] as f64;
                n += 1;
            }
        }
    }
    if n == 0 { 0.0 } else { (sum / n as f64) as f32 }
}

/// DBPostProcess on a [mh, mw] probability map, returning quads scaled to
/// the source image.
pub fn db_boxes(map: &[f32], mw: usize, mh: usize, src_w: usize, src_h: usize, p: &DetParams) -> Vec<Quad> {
    let mask: Vec<bool> = map.iter().map(|&v| v > p.thresh).collect();
    let contours = components(&mask, mw, mh);
    let sx = src_w as f32 / mw as f32;
    let sy = src_h as f32 / mh as f32;
    let mut out = Vec::new();
    let debug = std::env::var_os("OCRBENCH_DEBUG").is_some();
    if debug {
        eprintln!("db: {} contours", contours.len());
    }
    for pts in contours.iter().take(p.max_candidates) {
        let Some(rect) = min_area_rect(pts) else { continue };
        if rect.width().min(rect.height()) < 3.0 {
            continue;
        }
        let q = order_corners(rect.corners());
        let score = box_score(map, mw, mh, &q);
        if debug {
            let c = rect.center();
            eprintln!("db: rect c=({:.0},{:.0}) w={:.1} h={:.1} pts={} score={:.3}", c.x, c.y, rect.width(), rect.height(), pts.len(), score);
        }
        if score < p.box_thresh {
            continue;
        }
        // unclip: offset the rect outwards by area * ratio / perimeter.
        let (w, h) = (rect.width(), rect.height());
        let d = w * h * p.unclip / (2.0 * (w + h));
        let grown: RotatedRect = rect.expanded(2.0 * d, 2.0 * d);
        if grown.width().min(grown.height()) < 5.0 {
            continue;
        }
        let mut q = order_corners(grown.corners());
        for c in q.iter_mut() {
            c[0] = (c[0] * sx).round().clamp(0.0, src_w as f32);
            c[1] = (c[1] * sy).round().clamp(0.0, src_h as f32);
        }
        let bw = dist(q[0], q[1]);
        let bh = dist(q[0], q[3]);
        if bw <= 3.0 || bh <= 3.0 {
            continue;
        }
        out.push(q);
    }
    out
}

/// 8-connected components of mask, each as the leftmost and rightmost pixel
/// of every row it spans: enough for min_area_rect, which takes the convex
/// hull. (rten-imageproc's find_contours drops some long thin components.)
fn components(mask: &[bool], w: usize, h: usize) -> Vec<Vec<PointF>> {
    let mut seen = vec![false; w * h];
    let mut out = Vec::new();
    let mut stack = Vec::new();
    let mut rows: Vec<(i32, i32)> = Vec::new();
    for start in 0..w * h {
        if !mask[start] || seen[start] {
            continue;
        }
        let y0 = start / w;
        rows.clear();
        seen[start] = true;
        stack.push(start);
        while let Some(i) = stack.pop() {
            let (x, y) = (i % w, i / w);
            let r = y - y0; // raster order: no pixel of this component lies above y0
            if r >= rows.len() {
                rows.resize(r + 1, (i32::MAX, i32::MIN));
            }
            let e = &mut rows[r];
            e.0 = e.0.min(x as i32);
            e.1 = e.1.max(x as i32);
            for dy in -1i32..=1 {
                let ny = y as i32 + dy;
                if ny < 0 || ny >= h as i32 {
                    continue;
                }
                for dx in -1i32..=1 {
                    let nx = x as i32 + dx;
                    if nx < 0 || nx >= w as i32 {
                        continue;
                    }
                    let j = ny as usize * w + nx as usize;
                    if mask[j] && !seen[j] {
                        seen[j] = true;
                        stack.push(j);
                    }
                }
            }
        }
        let mut pts = Vec::with_capacity(rows.len() * 2);
        for (r, &(lo, hi)) in rows.iter().enumerate() {
            if lo <= hi {
                let y = (y0 + r) as f32;
                pts.push(PointF::from_yx(y, lo as f32));
                if hi != lo {
                    pts.push(PointF::from_yx(y, hi as f32));
                }
            }
        }
        out.push(pts);
    }
    out
}

fn dist(a: [f32; 2], b: [f32; 2]) -> f32 {
    ((a[0] - b[0]).powi(2) + (a[1] - b[1]).powi(2)).sqrt()
}

/// sorted_boxes: top to bottom, then left to right within a 10 px band.
pub fn sort_boxes(b: &mut [Quad]) {
    b.sort_by(|a, c| (a[0][1], a[0][0]).partial_cmp(&(c[0][1], c[0][0])).unwrap());
    for i in 0..b.len().saturating_sub(1) {
        for j in (0..=i).rev() {
            if (b[j + 1][0][1] - b[j][0][1]).abs() < 10.0 && b[j + 1][0][0] < b[j][0][0] {
                b.swap(j, j + 1);
            } else {
                break;
            }
        }
    }
}

/// get_rotate_crop_image: samples the quad into an upright image, turning
/// crops at least 1.5x taller than wide a quarter turn counter-clockwise.
/// Returns the crop and whether it was turned.
pub fn crop(img: &Img, q: &Quad) -> (Img, bool) {
    let cw = dist(q[0], q[1]).max(dist(q[2], q[3])).round().max(1.0) as usize;
    let ch = dist(q[0], q[3]).max(dist(q[1], q[2])).round().max(1.0) as usize;
    let ux = [(q[1][0] - q[0][0]) / cw as f32, (q[1][1] - q[0][1]) / cw as f32];
    let vy = [(q[3][0] - q[0][0]) / ch as f32, (q[3][1] - q[0][1]) / ch as f32];
    let mut px = vec![0u8; cw * ch * 3];
    let (iw, ih) = (img.w as i64, img.h as i64);
    let get = |x: i64, y: i64, c: usize| img.px[((y.clamp(0, ih - 1) * iw + x.clamp(0, iw - 1)) * 3) as usize + c] as f32;
    for v in 0..ch {
        for u in 0..cw {
            let fu = u as f32 + 0.5;
            let fv = v as f32 + 0.5;
            let sx = q[0][0] + ux[0] * fu + vy[0] * fv - 0.5;
            let sy = q[0][1] + ux[1] * fu + vy[1] * fv - 0.5;
            let x0 = sx.floor();
            let y0 = sy.floor();
            let (ax, ay) = (sx - x0, sy - y0);
            let (x0, y0) = (x0 as i64, y0 as i64);
            for c in 0..3 {
                let top = get(x0, y0, c) * (1.0 - ax) + get(x0 + 1, y0, c) * ax;
                let bot = get(x0, y0 + 1, c) * (1.0 - ax) + get(x0 + 1, y0 + 1, c) * ax;
                px[(v * cw + u) * 3 + c] = (top * (1.0 - ay) + bot * ay).round() as u8;
            }
        }
    }
    let out = Img { w: cw, h: ch, px };
    if ch as f32 / cw as f32 >= 1.5 { (rot90_ccw(&out), true) } else { (out, false) }
}

fn rot90_ccw(img: &Img) -> Img {
    let (w, h) = (img.h, img.w);
    let mut px = vec![0u8; w * h * 3];
    for y in 0..img.h {
        for x in 0..img.w {
            // (x, y) -> (y, W-1-x)
            let (nx, ny) = (y, img.w - 1 - x);
            px[(ny * w + nx) * 3..(ny * w + nx) * 3 + 3].copy_from_slice(&img.px[(y * img.w + x) * 3..(y * img.w + x) * 3 + 3]);
        }
    }
    Img { w, h, px }
}

pub const REC_H: usize = 48;
const REC_MIN_W: usize = 320;
const REC_MAX_W: usize = 3200;

/// Builds an [n, 3, 48, W] batch per OCRReisizeNormImg: W fits the widest
/// crop (at least 320), each crop keeps its aspect ratio and the rest is zero.
/// Returns the tensor, W, and each crop's resized width.
pub fn rec_input(crops: &[&Img]) -> (Vec<f32>, usize, Vec<usize>) {
    let ratio = crops.iter().map(|c| c.w as f32 / c.h as f32).fold(REC_MIN_W as f32 / REC_H as f32, f32::max);
    let w = ((REC_H as f32 * ratio) as usize).min(REC_MAX_W);
    let mut out = vec![0f32; crops.len() * 3 * REC_H * w];
    let mut widths = Vec::with_capacity(crops.len());
    for (i, c) in crops.iter().enumerate() {
        let rw = ((REC_H as f32 * c.w as f32 / c.h as f32).ceil() as usize).clamp(1, w);
        let dst = &mut out[i * 3 * REC_H * w..(i + 1) * 3 * REC_H * w];
        resize_norm_chw(c, rw, REC_H, [0.5; 3], [0.5; 3], dst, w);
        widths.push(rw);
    }
    (out, w, widths)
}

pub struct Decoded {
    pub text: String,
    pub conf: f32,
    /// Per emitted character: text, centre as a fraction of the crop width, probability.
    pub chars: Vec<(String, f32, f32)>,
}

/// Greedy CTC decode of one [t, c] row block. Class 0 is blank, then the
/// dictionary, then a space.
pub fn ctc_decode(probs: &[f32], t: usize, c: usize, dict: &[String], input_w: usize, resized_w: usize) -> Decoded {
    let mut text = String::new();
    let mut chars = Vec::new();
    let mut prev = 0usize;
    let mut sum = 0f32;
    let step = input_w as f32 / t as f32;
    for ti in 0..t {
        let row = &probs[ti * c..(ti + 1) * c];
        let (mut best, mut bp) = (0usize, f32::MIN);
        for (k, &v) in row.iter().enumerate() {
            if v > bp {
                bp = v;
                best = k;
            }
        }
        if best != 0 && best != prev {
            let s = if best - 1 < dict.len() { dict[best - 1].as_str() } else { " " };
            text.push_str(s);
            sum += bp;
            let cx = ((ti as f32 + 0.5) * step / resized_w as f32).clamp(0.0, 1.0);
            chars.push((s.to_string(), cx, bp));
        }
        prev = best;
    }
    let conf = if chars.is_empty() { 0.0 } else { sum / chars.len() as f32 };
    Decoded { text, conf, chars }
}

fn is_cjk(ch: char) -> bool {
    matches!(ch as u32,
        0x3040..=0x30FF | 0x3400..=0x4DBF | 0x4E00..=0x9FFF | 0xF900..=0xFAFF | 0xAC00..=0xD7AF | 0x3000..=0x303F | 0xFF00..=0xFFEF)
}

pub struct Word {
    pub text: String,
    pub quad: Quad,
    pub conf: f32,
}

/// Splits a decoded line into words (CJK characters stand alone, other runs
/// split at spaces) and places each along the line quad from the CTC
/// character centres.
pub fn words(d: &Decoded, q: &Quad, rotated: bool) -> Vec<Word> {
    let n = d.chars.len();
    if n == 0 {
        return Vec::new();
    }
    // Character extents: halfway to each neighbour; the ends mirror the inner gap.
    let cx: Vec<f32> = d.chars.iter().map(|c| c.1).collect();
    let gap = if n > 1 { (cx[n - 1] - cx[0]) / (n - 1) as f32 } else { 0.5 };
    let lo = |i: usize| if i == 0 { (cx[0] - gap / 2.0).max(0.0) } else { (cx[i - 1] + cx[i]) / 2.0 };
    let hi = |i: usize| if i + 1 == n { (cx[n - 1] + gap / 2.0).min(1.0) } else { (cx[i] + cx[i + 1]) / 2.0 };
    // Along-line axis: p0->p1 for horizontal crops, p0->p3 for turned ones.
    let (a0, a1, b0, b1) = if rotated { (q[0], q[3], q[1], q[2]) } else { (q[0], q[1], q[3], q[2]) };
    let lerp = |p: [f32; 2], r: [f32; 2], t: f32| [p[0] + (r[0] - p[0]) * t, p[1] + (r[1] - p[1]) * t];
    let place = |s: f32, e: f32| -> Quad {
        let (ts, te, bs, be) = (lerp(a0, a1, s), lerp(a0, a1, e), lerp(b0, b1, s), lerp(b0, b1, e));
        // Turned crops run down the left edge, so s..e spans top to bottom.
        if rotated { [ts, bs, be, te] } else { [ts, te, be, bs] }
    };
    let mut out = Vec::new();
    let mut start: Option<usize> = None;
    let flush = |out: &mut Vec<Word>, s: usize, e: usize| {
        let text: String = d.chars[s..=e].iter().map(|c| c.0.as_str()).collect();
        let conf = d.chars[s..=e].iter().map(|c| c.2).fold(f32::MAX, f32::min);
        out.push(Word { text, quad: place(lo(s), hi(e)), conf });
    };
    for i in 0..n {
        let ch = d.chars[i].0.chars().next().unwrap_or(' ');
        if ch == ' ' {
            if let Some(s) = start.take() {
                flush(&mut out, s, i - 1);
            }
        } else if is_cjk(ch) {
            if let Some(s) = start.take() {
                flush(&mut out, s, i - 1);
            }
            flush(&mut out, i, i);
        } else if start.is_none() {
            start = Some(i);
        }
    }
    if let Some(s) = start {
        flush(&mut out, s, n - 1);
    }
    out
}
