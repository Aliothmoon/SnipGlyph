//! PP-OCR pre- and post-processing, following PaddleX 3.x: DetResizeForTest
//! and ImageNet normalisation, DBPostProcess, get_rotate_crop_image,
//! OCRReisizeNormImg and greedy CTC decoding.

use rten_imageproc::{PointF, min_area_rect};

/// A BGR8 image.
pub struct Img {
    pub w: usize,
    pub h: usize,
    pub px: Vec<u8>,
}

impl Img {
    /// Drops the alpha channel of a top-down BGRA bitmap.
    pub fn from_bgra(src: &[u8], w: usize, h: usize, stride: usize) -> Img {
        let mut px = Vec::with_capacity(w * h * 3);
        for y in 0..h {
            for p in src[y * stride..y * stride + w * 4].chunks_exact(4) {
                px.extend_from_slice(&p[..3]);
            }
        }
        Img { w, h, px }
    }
}

/// Corners clockwise from top-left, in source image pixels.
pub type Quad = [[f32; 2]; 4];

/// A source region and the detector input size it is resized to.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Tile {
    pub y0: usize,
    pub y1: usize,
    pub dw: usize,
    pub dh: usize,
    /// Boxes whose centre falls in [keep0, keep1) belong to this tile.
    pub keep0: f32,
    pub keep1: f32,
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
    /// Overlap between tiles of tall images, in detector pixels.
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

/// Plans detection: one pass over the whole image, or, for images still
/// taller than 1.25x max_side once fitted to max_side across, overlapping
/// horizontal bands at that scale, so long captures keep legible text.
pub fn plan_tiles(w: usize, h: usize, p: &DetParams) -> Vec<Tile> {
    let short = w.min(h) as f32;
    let up = if short < p.min_side as f32 {
        p.min_side as f32 / short
    } else {
        1.0
    };
    let across = (p.max_side as f32 / w as f32).min(up);
    if h as f32 * across <= p.max_side as f32 * 1.25 {
        let ratio = up.min(p.max_side as f32 / w.max(h) as f32);
        return vec![Tile {
            y0: 0,
            y1: h,
            dw: round32(w as f32 * ratio),
            dh: round32(h as f32 * ratio),
            keep0: f32::MIN,
            keep1: f32::MAX,
        }];
    }
    let s = across;
    let band = (p.max_side as f32 / s).ceil() as usize;
    let overlap = (p.overlap as f32 / s).ceil() as usize;
    let mut tiles = Vec::new();
    let mut y0 = 0;
    loop {
        let y1 = (y0 + band).min(h);
        tiles.push(Tile {
            y0,
            y1,
            dw: round32(w as f32 * s),
            dh: round32((y1 - y0) as f32 * s),
            keep0: 0.0,
            keep1: 0.0,
        });
        if y1 == h {
            break;
        }
        y0 = y1 - overlap;
    }
    let n = tiles.len();
    let half = overlap as f32 / 2.0;
    for (i, t) in tiles.iter_mut().enumerate() {
        t.keep0 = if i == 0 { f32::MIN } else { t.y0 as f32 + half };
        t.keep1 = if i + 1 == n {
            f32::MAX
        } else {
            t.y1 as f32 - half
        };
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

/// Resizes rows y0..y1 of img to (dw, dh) bilinearly and writes planar CHW
/// floats into out (row stride out_w), mapping byte v of channel c to
/// (v / 255 - mean[c]) / std[c].
#[allow(clippy::too_many_arguments)]
fn resize_norm_chw(
    img: &Img,
    y0: usize,
    y1: usize,
    dw: usize,
    dh: usize,
    mean: [f32; 3],
    std: [f32; 3],
    out: &mut [f32],
    out_w: usize,
) {
    let xs = taps(0, img.w, dw);
    let ys = taps(y0, y1 - y0, dh);
    let plane = dh * out_w;
    let mul: [f32; 3] = std::array::from_fn(|c| 1.0 / 255.0 / std[c]);
    let add: [f32; 3] = std::array::from_fn(|c| -mean[c] / std[c]);
    let stride = img.w * 3;
    for (y, &(r0, r1, fy)) in ys.iter().enumerate() {
        let r0 = &img.px[r0 * stride..r0 * stride + stride];
        let r1 = &img.px[r1 * stride..r1 * stride + stride];
        for (x, &(x0, x1, fx)) in xs.iter().enumerate() {
            for c in 0..3 {
                let a = r0[x0 * 3 + c] as f32;
                let b = r0[x1 * 3 + c] as f32;
                let d = r1[x0 * 3 + c] as f32;
                let e = r1[x1 * 3 + c] as f32;
                let top = a + (b - a) * fx;
                let bot = d + (e - d) * fx;
                out[c * plane + y * out_w + x] = (top + (bot - top) * fy) * mul[c] + add[c];
            }
        }
    }
}

/// The detector input for a tile: [3, dh, dw], BGR with ImageNet statistics
/// applied per channel index, as PaddleOCR does.
pub fn det_input(img: &Img, t: &Tile) -> Vec<f32> {
    let mut out = vec![0f32; 3 * t.dw * t.dh];
    resize_norm_chw(
        img,
        t.y0,
        t.y1,
        t.dw,
        t.dh,
        [0.485, 0.456, 0.406],
        [0.229, 0.224, 0.225],
        &mut out,
        t.dw,
    );
    out
}

fn order_corners(c: [PointF; 4]) -> Quad {
    // get_mini_boxes: sort by x, then split the left and right pairs by y.
    let mut pts: Vec<[f32; 2]> = c.iter().map(|p| [p.x, p.y]).collect();
    pts.sort_by(|a, b| a[0].total_cmp(&b[0]));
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

/// Mean probability inside the quad (box_score_fast).
fn box_score(map: &[f32], mw: usize, mh: usize, q: &Quad) -> f32 {
    let lo = |i: usize, n: usize| {
        q.iter()
            .map(|p| p[i])
            .fold(f32::MAX, f32::min)
            .floor()
            .clamp(0.0, (n - 1) as f32) as usize
    };
    let hi = |i: usize, n: usize| {
        q.iter()
            .map(|p| p[i])
            .fold(f32::MIN, f32::max)
            .ceil()
            .clamp(0.0, (n - 1) as f32) as usize
    };
    let (xmin, xmax, ymin, ymax) = (lo(0, mw), hi(0, mw), lo(1, mh), hi(1, mh));
    let inside = |x: f32, y: f32| {
        // A convex quad: the point is inside when no two edges disagree on its side.
        let (mut pos, mut neg) = (false, false);
        for i in 0..4 {
            let (a, b) = (q[i], q[(i + 1) % 4]);
            let cross = (b[0] - a[0]) * (y - a[1]) - (b[1] - a[1]) * (x - a[0]);
            pos |= cross > 1e-3;
            neg |= cross < -1e-3;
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

/// 8-connected components of mask, each given as the leftmost and rightmost
/// pixel of every row it spans: enough for min_area_rect, which works on the
/// convex hull. (rten-imageproc's find_contours misses some long thin
/// components, losing whole text lines.)
pub fn components(mask: &[bool], w: usize, h: usize) -> Vec<Vec<PointF>> {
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
            let r = y - y0; // raster order: nothing of this component lies above y0
            if r >= rows.len() {
                rows.resize(r + 1, (i32::MAX, i32::MIN));
            }
            rows[r].0 = rows[r].0.min(x as i32);
            rows[r].1 = rows[r].1.max(x as i32);
            for ny in y.saturating_sub(1)..=(y + 1).min(h - 1) {
                for nx in x.saturating_sub(1)..=(x + 1).min(w - 1) {
                    let j = ny * w + nx;
                    if mask[j] && !seen[j] {
                        seen[j] = true;
                        stack.push(j);
                    }
                }
            }
        }
        let mut pts = Vec::with_capacity(rows.len() * 2);
        for (r, &(lo, hi)) in rows.iter().enumerate() {
            let y = (y0 + r) as f32;
            pts.push(PointF::from_yx(y, lo as f32));
            if hi != lo {
                pts.push(PointF::from_yx(y, hi as f32));
            }
        }
        out.push(pts);
    }
    out
}

fn dist(a: [f32; 2], b: [f32; 2]) -> f32 {
    ((a[0] - b[0]).powi(2) + (a[1] - b[1]).powi(2)).sqrt()
}

/// DBPostProcess on a tile's [mh, mw] probability map, returning quads in
/// source image pixels.
pub fn db_boxes(
    map: &[f32],
    mw: usize,
    mh: usize,
    img_w: usize,
    t: &Tile,
    p: &DetParams,
) -> Vec<Quad> {
    let mask: Vec<bool> = map.iter().map(|&v| v > p.thresh).collect();
    let sx = img_w as f32 / mw as f32;
    let sy = (t.y1 - t.y0) as f32 / mh as f32;
    let mut out = Vec::new();
    for pts in components(&mask, mw, mh).iter().take(p.max_candidates) {
        let Some(rect) = min_area_rect(pts) else {
            continue;
        };
        if rect.width().min(rect.height()) < 3.0 {
            continue;
        }
        if box_score(map, mw, mh, &order_corners(rect.corners())) < p.box_thresh {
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
            c[0] = (c[0] * sx).round().clamp(0.0, img_w as f32);
            c[1] = ((c[1] * sy).round() + t.y0 as f32).clamp(t.y0 as f32, t.y1 as f32);
        }
        if dist(q[0], q[1]) <= 3.0 || dist(q[0], q[3]) <= 3.0 {
            continue;
        }
        let cy = q.iter().map(|c| c[1]).sum::<f32>() / 4.0;
        if cy >= t.keep0 && cy < t.keep1 {
            out.push(q);
        }
    }
    out
}

/// sorted_boxes: top to bottom, then left to right within a 10 px band.
pub fn sort_boxes(b: &mut [Quad]) {
    b.sort_by(|a, c| {
        a[0][1]
            .total_cmp(&c[0][1])
            .then(a[0][0].total_cmp(&c[0][0]))
    });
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
    let ux = [
        (q[1][0] - q[0][0]) / cw as f32,
        (q[1][1] - q[0][1]) / cw as f32,
    ];
    let vy = [
        (q[3][0] - q[0][0]) / ch as f32,
        (q[3][1] - q[0][1]) / ch as f32,
    ];
    let mut px = vec![0u8; cw * ch * 3];
    let (iw, ih) = (img.w as i64, img.h as i64);
    let get = |x: i64, y: i64, c: usize| {
        img.px[((y.clamp(0, ih - 1) * iw + x.clamp(0, iw - 1)) * 3) as usize + c] as f32
    };
    for v in 0..ch {
        for u in 0..cw {
            let (fu, fv) = (u as f32 + 0.5, v as f32 + 0.5);
            let sx = q[0][0] + ux[0] * fu + vy[0] * fv - 0.5;
            let sy = q[0][1] + ux[1] * fu + vy[1] * fv - 0.5;
            let (x0, y0) = (sx.floor(), sy.floor());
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
    if ch as f32 / cw as f32 >= 1.5 {
        (rot90_ccw(&out), true)
    } else {
        (out, false)
    }
}

fn rot90_ccw(img: &Img) -> Img {
    let (w, h) = (img.h, img.w);
    let mut px = vec![0u8; w * h * 3];
    for y in 0..img.h {
        for x in 0..img.w {
            let (nx, ny) = (y, img.w - 1 - x);
            px[(ny * w + nx) * 3..(ny * w + nx) * 3 + 3]
                .copy_from_slice(&img.px[(y * img.w + x) * 3..(y * img.w + x) * 3 + 3]);
        }
    }
    Img { w, h, px }
}

pub const REC_H: usize = 48;
const REC_MIN_W: usize = 320;
const REC_MAX_W: usize = 3200;

/// The recogniser input for one crop per OCRReisizeNormImg: [3, 48, W] with W
/// at least 320, the crop resized to height 48 at its aspect ratio and the
/// rest zero. Returns the tensor, W and the crop's resized width.
pub fn rec_input(c: &Img) -> (Vec<f32>, usize, usize) {
    let ratio = (c.w as f32 / c.h as f32).max(REC_MIN_W as f32 / REC_H as f32);
    let w = ((REC_H as f32 * ratio) as usize).min(REC_MAX_W);
    let rw = ((REC_H as f32 * c.w as f32 / c.h as f32).ceil() as usize).clamp(1, w);
    let mut out = vec![0f32; 3 * REC_H * w];
    resize_norm_chw(c, 0, c.h, rw, REC_H, [0.5; 3], [0.5; 3], &mut out, w);
    (out, w, rw)
}

pub struct Decoded {
    pub text: String,
    /// Per emitted character: text, centre as a fraction of the crop's
    /// length, probability.
    pub chars: Vec<(String, f32, f32)>,
}

/// Greedy CTC decode of [t, c] class probabilities. Class 0 is blank, then
/// the dictionary, then a space.
pub fn ctc_decode(
    probs: &[f32],
    t: usize,
    c: usize,
    dict: &[&str],
    input_w: usize,
    resized_w: usize,
) -> Decoded {
    let mut text = String::new();
    let mut chars = Vec::new();
    let mut prev = 0usize;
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
            let s = if best - 1 < dict.len() {
                dict[best - 1]
            } else {
                " "
            };
            text.push_str(s);
            let cx = ((ti as f32 + 0.5) * step / resized_w as f32).clamp(0.0, 1.0);
            chars.push((s.to_string(), cx, bp));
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
pub fn words(d: &Decoded, q: &Quad, turned: bool) -> Vec<Word> {
    let n = d.chars.len();
    if n == 0 {
        return Vec::new();
    }
    // Character extents: halfway to each neighbour; the ends mirror the mean gap.
    let cx: Vec<f32> = d.chars.iter().map(|c| c.1).collect();
    let gap = if n > 1 {
        (cx[n - 1] - cx[0]) / (n - 1) as f32
    } else {
        0.5
    };
    let lo = |i: usize| {
        if i == 0 {
            (cx[0] - gap / 2.0).max(0.0)
        } else {
            (cx[i - 1] + cx[i]) / 2.0
        }
    };
    let hi = |i: usize| {
        if i + 1 == n {
            (cx[n - 1] + gap / 2.0).min(1.0)
        } else {
            (cx[i] + cx[i + 1]) / 2.0
        }
    };
    // The reading axis runs p0->p1, or down p0->p3 for turned (vertical) crops.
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
        let text: String = d.chars[s..=e].iter().map(|c| c.0.as_str()).collect();
        let conf = d.chars[s..=e].iter().map(|c| c.2).fold(f32::MAX, f32::min);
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
    /// Ideographs, kana and hangul.
    Wide,
    /// Latin letters, digits and other narrow text.
    Narrow,
    /// Spaces, full-width and typographic punctuation: their blank halves
    /// would read as gaps.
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

/// Whether a gap between two Latin characters may be a lost space: both
/// letters, digits or the middle dot UIs set between items, but not two
/// digits, as tabular "1" leaves a gap as wide as a space. Other punctuation
/// has wide blank margins.
fn latin_pair(a: &str, b: &str) -> bool {
    let first = |s: &str| s.chars().next().unwrap_or(' ');
    let (a, b) = (first(a), first(b));
    let wordish = |ch: char| ch.is_alphanumeric() || ch == '\u{B7}';
    wordish(a) && wordish(b) && !(a.is_ascii_digit() && b.is_ascii_digit())
}

/// Puts back spaces the recogniser drops, as in "12:30 价格 1,000", from the
/// blank column runs between characters in the crop, measured against the
/// line's ink height. Where the model spaced other words in the line, the
/// gaps it spaced set the scale: CJK next to Latin then needs `WN_SPACED` and
/// two Latin characters 0.8 of the line's typical space. In lines it spaced
/// nowhere CJK next to Latin needs `WN_ALONE`, and Latin pairs, whose
/// monospace and digit glyphs have wide margins, are left alone, as are CJK
/// pairs (small kana leave blanks) and vertical text. The thresholds come
/// from synthetic screenshots in five CJK fonts at 12 to 28 px.
pub fn add_gap_spaces(d: &mut Decoded, c: &Img, turned: bool) {
    const WN_SPACED: f32 = 0.26;
    const WN_ALONE: f32 = 0.36;
    const NN_MIN: f32 = 0.36;
    if turned || d.chars.len() < 2 || c.w < 2 || c.h < 2 {
        return;
    }
    let lum: Vec<i32> =
        c.px.chunks_exact(3)
            .map(|p| (p[0] as i32 * 29 + p[1] as i32 * 150 + p[2] as i32 * 77) >> 8)
            .collect();
    // Background: the median of the crop's border.
    let mut border: Vec<i32> = Vec::with_capacity(2 * (c.w + c.h));
    for x in 0..c.w {
        border.push(lum[x]);
        border.push(lum[(c.h - 1) * c.w + x]);
    }
    for y in 0..c.h {
        border.push(lum[y * c.w]);
        border.push(lum[y * c.w + c.w - 1]);
    }
    border.sort_unstable();
    let bg = border[border.len() / 2];
    let contrast = lum.iter().map(|&v| (v - bg).abs()).max().unwrap_or(0);
    if contrast < 32 {
        return;
    }
    let thresh = (contrast * 2 / 5).max(24);
    let mut col_ink = vec![false; c.w];
    let (mut top, mut bottom) = (c.h, 0);
    for y in 0..c.h {
        for x in 0..c.w {
            if (lum[y * c.w + x] - bg).abs() >= thresh {
                col_ink[x] = true;
                top = top.min(y);
                bottom = bottom.max(y);
            }
        }
    }
    if bottom < top {
        return;
    }
    let text_h = (bottom - top + 1) as f32;
    // Widest blank run between two character centres, in text heights.
    let gap = |a: f32, b: f32| {
        let (from, to) = (
            (a * c.w as f32) as usize,
            ((b * c.w as f32) as usize).min(c.w),
        );
        let (mut best, mut run) = (0, 0);
        for &ink in col_ink.get(from..to).unwrap_or(&[]) {
            run = if ink { 0 } else { run + 1 };
            best = best.max(run);
        }
        best as f32 / text_h
    };
    // Neighbouring non-space characters: indices, gap and whether the model
    // spaced them.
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
            p.3 && kind(&d.chars[p.0].0) != Kind::Skip && kind(&d.chars[p.1].0) != Kind::Skip
        })
        .map(|p| p.2)
        .collect();
    spaced.sort_unstable_by(f32::total_cmp);
    let typical = spaced.get(spaced.len() / 2).copied();
    let mut insert_before = vec![false; d.chars.len()];
    for &(i, j, g, model) in &pairs {
        if model {
            continue;
        }
        let (a, b) = (&d.chars[i].0, &d.chars[j].0);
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
        }
    }
    if !insert_before.contains(&true) {
        return;
    }
    let mut out = Vec::with_capacity(d.chars.len() + 4);
    for (i, ch) in d.chars.iter().enumerate() {
        if insert_before[i] {
            let prev = &d.chars[i - 1];
            out.push((" ".to_string(), (prev.1 + ch.1) / 2.0, prev.2.min(ch.2)));
        }
        out.push(ch.clone());
    }
    d.text = out.iter().map(|c| c.0.as_str()).collect();
    d.chars = out;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn components_finds_every_long_thin_bar() {
        // Six long bars like detector kernels of text lines, 4 px tall, 8 apart.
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
        // Short images are upscaled to the 64 px minimum.
        let t = plan_tiles(420, 30, &DET_PARAMS);
        assert_eq!(t[0].dh, 64);
    }

    #[test]
    fn plan_tiles_bands_tall_captures() {
        let tiles = plan_tiles(1920, 20000, &DET_PARAMS);
        assert!(tiles.len() > 5);
        assert_eq!(tiles[0].y0, 0);
        assert_eq!(tiles.last().unwrap().y1, 20000);
        for pair in tiles.windows(2) {
            assert!(pair[1].y0 < pair[0].y1, "tiles overlap");
            assert_eq!(pair[0].keep1, pair[1].keep0, "keep ranges meet");
        }
        for t in &tiles {
            assert!(t.dh <= DET_PARAMS.max_side + 32);
        }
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
        // Classes: blank, a, b, space. Steps: a a blank a b space b.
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

    fn blocks(w: usize, h: usize, cols: &[(usize, usize)]) -> Img {
        let mut px = vec![255u8; w * h * 3];
        for &(a, b) in cols {
            for y in 4..h - 4 {
                for x in a..b {
                    px[(y * w + x) * 3..(y * w + x) * 3 + 3].fill(0);
                }
            }
        }
        Img { w, h, px }
    }

    fn decoded(chars: &[(&str, f32)]) -> Decoded {
        Decoded {
            text: chars.iter().map(|c| c.0).collect(),
            chars: chars.iter().map(|c| (c.0.to_string(), c.1, 0.9)).collect(),
        }
    }

    #[test]
    fn add_gap_spaces_between_cjk_and_latin() {
        // Text 12 px tall: a 15 px blank run is a space, 2 px is not.
        let c = blocks(100, 20, &[(10, 30), (45, 55), (57, 67)]);
        let mut d = decoded(&[("\u{4EF7}", 0.2), ("1", 0.5), ("\u{683C}", 0.62)]);
        add_gap_spaces(&mut d, &c, false);
        assert_eq!(d.text, "\u{4EF7} 1\u{683C}");
        assert_eq!(d.chars.len(), 4);
        assert_eq!(d.chars[1].0, " ");
    }

    #[test]
    fn add_gap_spaces_leaves_latin_and_punctuation_alone() {
        let c = blocks(100, 20, &[(10, 20), (45, 55), (80, 90)]);
        let mut d = decoded(&[("i", 0.15), ("l", 0.5), ("\u{FF0C}", 0.85)]);
        add_gap_spaces(&mut d, &c, false);
        assert_eq!(d.text, "il\u{FF0C}");
    }

    #[test]
    fn add_gap_spaces_follows_the_models_spacing_in_latin() {
        let c = blocks(100, 20, &[(5, 15), (25, 35), (60, 70), (72, 82)]);
        let mut d = decoded(&[("a", 0.1), (" ", 0.2), ("b", 0.3), ("c", 0.65), ("d", 0.77)]);
        add_gap_spaces(&mut d, &c, false);
        assert_eq!(d.text, "a b cd");
        // Without a space from the model there is no scale to go by.
        let mut d = decoded(&[("a", 0.1), ("b", 0.3), ("c", 0.65)]);
        add_gap_spaces(&mut d, &c, false);
        assert_eq!(d.text, "abc");
    }

    #[test]
    fn add_gap_spaces_skips_vertical_text() {
        let c = blocks(100, 20, &[(10, 30), (45, 55)]);
        let mut d = decoded(&[("\u{4EF7}", 0.2), ("1", 0.5)]);
        add_gap_spaces(&mut d, &c, true);
        assert_eq!(d.text, "\u{4EF7}1");
    }

    #[test]
    fn words_split_latin_at_spaces_and_cjk_per_char() {
        let mk = |s: &[&str]| Decoded {
            text: s.concat(),
            chars: s
                .iter()
                .enumerate()
                .map(|(i, c)| (c.to_string(), (i as f32 + 0.5) / s.len() as f32, 0.9))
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
        // A turned (vertical) line runs down the quad.
        let v: Quad = [[0.0, 0.0], [10.0, 0.0], [10.0, 100.0], [0.0, 100.0]];
        let w = words(&mk(&["竖", "排"]), &v, true);
        assert!(w[0].quad[0][1] < w[1].quad[0][1]);
        assert!(
            (w[0].quad[1][0] - 10.0).abs() < 0.01,
            "words span the column"
        );
    }
}
