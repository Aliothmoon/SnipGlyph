//! Conversions into the premultiplied BGRA8888 that Direct2D draws, and downscaling of it.

use rayon::prelude::*;
use snipglyph_resample::{Area, Filter, Image, resize};

const BLOCK_PIXELS: usize = 1024;

fn swap_red_blue(v: u32) -> u32 {
    (v & 0xFF00_FF00) | ((v & 0xFF) << 16) | ((v >> 16) & 0xFF)
}

/// `(channel * a + 127) / 255` on both 16-bit halves of `v` at once.
fn mul_div_255(v: u32, a: u32) -> u32 {
    let t = v * a + 0x007F_007F;
    ((t + 0x0001_0001 + ((t >> 8) & 0x00FF_00FF)) >> 8) & 0x00FF_00FF
}

fn premultiply(v: u32) -> u32 {
    let a = v >> 24;
    mul_div_255(v & 0x00FF_00FF, a) | (mul_div_255((v >> 8) & 0xFF, a) << 8) | (v & 0xFF00_0000)
}

pub fn premul_u8(v: u8, a: u8) -> u8 {
    mul_div_255(v as u32, a as u32) as u8
}

fn to_premul_bgra<const FROM_RGBA: bool>(px: &mut [u8]) -> bool {
    let order = |v| if FROM_RGBA { swap_red_blue(v) } else { v };
    let mut has_alpha = false;
    for block in px.as_chunks_mut::<4>().0.chunks_mut(BLOCK_PIXELS) {
        let common = block.iter().fold(u32::MAX, |acc, p| acc & u32::from_le_bytes(*p));
        if common >> 24 == 255 {
            if FROM_RGBA {
                block.iter_mut().for_each(|p| *p = order(u32::from_le_bytes(*p)).to_le_bytes());
            }
            continue;
        }
        has_alpha = true;
        block.iter_mut().for_each(|p| *p = premultiply(order(u32::from_le_bytes(*p))).to_le_bytes());
    }
    has_alpha
}

/// Converts straight RGBA in place; the flag says whether any pixel is not opaque.
pub fn rgba_to_premul_bgra(mut rgba: Vec<u8>) -> (Vec<u8>, bool) {
    let has_alpha = to_premul_bgra::<true>(&mut rgba);
    (rgba, has_alpha)
}

/// Converts straight BGRA in place; the flag says whether any pixel is not opaque.
pub fn bgra_to_premul_bgra(mut bgra: Vec<u8>) -> (Vec<u8>, bool) {
    let has_alpha = to_premul_bgra::<false>(&mut bgra);
    (bgra, has_alpha)
}

fn expand<const N: usize>(src: &[u8], f: impl Fn(&[u8; N]) -> [u8; 4]) -> Vec<u8> {
    let src = src.as_chunks::<N>().0;
    let mut out = vec![0u8; src.len() * 4];
    for (s, d) in src.iter().zip(out.as_chunks_mut::<4>().0) {
        *d = f(s);
    }
    out
}

pub fn rgb_to_bgra(rgb: &[u8]) -> Vec<u8> {
    expand(rgb, |&[r, g, b]| [b, g, r, 255])
}

pub fn rgb_to_rgba(rgb: &[u8]) -> Vec<u8> {
    expand(rgb, |&[r, g, b]| [r, g, b, 255])
}

/// Gray in 32 bits reads the same as RGBA and as BGRA.
pub fn gray_to_bgra(gray: &[u8]) -> Vec<u8> {
    expand(gray, |&[g]| [g, g, g, 255])
}

pub fn gray_alpha_to_straight(gray_alpha: &[u8]) -> Vec<u8> {
    expand(gray_alpha, |&[g, a]| [g, g, g, a])
}

pub fn gray_alpha_to_premul_bgra(gray_alpha: &[u8]) -> (Vec<u8>, bool) {
    bgra_to_premul_bgra(gray_alpha_to_straight(gray_alpha))
}

/// Swaps red and blue in place.
pub fn bgra_to_rgba(px: &mut [u8]) {
    px.as_chunks_mut::<4>().0.iter_mut().for_each(|p| *p = swap_red_blue(u32::from_le_bytes(*p)).to_le_bytes());
}

/// Draws premultiplied `src` over premultiplied `dst`.
pub fn blend_over(dst: &mut [u8], src: &[u8]) {
    for (d, s) in dst.as_chunks_mut::<4>().0.iter_mut().zip(src.as_chunks::<4>().0) {
        let (under, over) = (u32::from_le_bytes(*d), u32::from_le_bytes(*s));
        let rest = 255 - (over >> 24);
        let kept = mul_div_255(under & 0x00FF_00FF, rest) | (mul_div_255((under >> 8) & 0x00FF_00FF, rest) << 8);
        *d = (over + kept).to_le_bytes();
    }
}

/// The size of a `w` x `h` image shrunk to fit a `max_dim` square; 0 means no limit.
pub fn fit_within(w: u32, h: u32, max_dim: u32) -> (u32, u32) {
    if max_dim == 0 || (w <= max_dim && h <= max_dim) {
        return (w, h);
    }
    let scale = max_dim as f64 / w.max(h) as f64;
    let shrink = |v: u32| ((v as f64 * scale).round() as u32).max(1);
    (shrink(w), shrink(h))
}

/// Box-filters premultiplied BGRA down to `to`; pixels already that size are returned as they are.
pub fn downscale(bgra: Vec<u8>, from: (u32, u32), to: (u32, u32)) -> Result<Vec<u8>, String> {
    downscale_area(bgra, from, (from.0 as f64, from.1 as f64), to)
}

/// Like `downscale`, for an image that fills only the top left `area` of `bgra`.
pub fn downscale_area(
    bgra: Vec<u8>,
    from: (u32, u32),
    area: (f64, f64),
    to: (u32, u32),
) -> Result<Vec<u8>, String> {
    if from == to {
        return Ok(bgra);
    }
    let src = Image::packed(&bgra, from.0 as usize, from.1 as usize);
    let area = Area { left: 0.0, top: 0.0, width: area.0, height: area.1 };
    resize(src, area, to.0 as usize, to.1 as usize, Filter::Box)
        .ok_or_else(|| format!("cannot scale {from:?} to {to:?}"))
}

/// Undoes the premultiplication of RGBA or BGRA in place.
pub fn unpremultiply(px: &mut [u8]) {
    const HALF: u32 = 1 << 15;
    static SCALES: [u32; 256] = {
        let mut scales = [0; 256];
        let mut a = 1;
        while a < 256 {
            scales[a] = (255u32 << 16).div_ceil(a as u32);
            a += 1;
        }
        scales
    };
    px.par_chunks_mut(1 << 18).for_each(|px| {
        for [r, g, b, a] in px.as_chunks_mut::<4>().0 {
            let scale = SCALES[*a as usize];
            for c in [r, g, b] {
                *c = ((*c as u32 * scale + HALF) >> 16).min(255) as u8;
            }
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn premultiply_rounds_every_value_and_alpha() {
        for a in 0..=255u8 {
            for v in 0..=255u8 {
                let want = ((v as u32 * a as u32 + 127) / 255) as u8;
                assert_eq!(premul_u8(v, a), want, "{v} * {a}");
                let px = premultiply(u32::from_le_bytes([v, 255 - v, v, a])).to_le_bytes();
                let mid = (((255 - v) as u32 * a as u32 + 127) / 255) as u8;
                assert_eq!(px, [want, mid, want, a]);
            }
        }
    }

    #[test]
    fn unpremultiply_undoes_what_premultiply_kept() {
        for a in 1..=255u8 {
            for v in 0..=255u8 {
                let mut px = [premul_u8(v, a), 0, premul_u8(255, a), a];
                let want = (px[0] as f64 * 255.0 / a as f64).round() as u8;
                unpremultiply(&mut px);
                assert_eq!(px, [want, 0, 255, a], "{v} at {a}");
            }
        }
        let mut hidden = [7, 7, 7, 0];
        unpremultiply(&mut hidden);
        assert_eq!(hidden, [0; 4]);
    }

    #[test]
    fn rgba_blocks_convert_independently() {
        let mut rgba = [10u8, 20, 30, 255].repeat(BLOCK_PIXELS + 7);
        let last = rgba.len() - 4;
        rgba[last..].copy_from_slice(&[255, 128, 0, 128]);
        let (bgra, has_alpha) = rgba_to_premul_bgra(rgba);
        assert!(has_alpha);
        assert_eq!(&bgra[..4], &[30, 20, 10, 255]);
        assert_eq!(&bgra[last..], &[0, 64, 128, 128]);
        assert!(!rgba_to_premul_bgra([1u8, 2, 3, 255].repeat(9)).1);
    }

    #[test]
    fn blending_replaces_under_opaque_and_keeps_under_transparent() {
        let under = [10u8, 20, 30, 255, 40, 50, 60, 255, 255, 255, 255, 255];
        let mut dst = under;
        blend_over(&mut dst, &[1, 2, 3, 255, 0, 0, 0, 0, 0, 64, 128, 128]);
        assert_eq!(dst, [1, 2, 3, 255, 40, 50, 60, 255, 127, 191, 255, 255]);
    }

    #[test]
    fn downscale_keeps_flat_colors_and_rounds_the_size() {
        assert_eq!(fit_within(1920, 1080, 256), (256, 144));
        assert_eq!(fit_within(3, 4000, 100), (1, 100));
        assert_eq!(fit_within(50, 40, 100), (50, 40));
        let px = downscale([9u8, 99, 199, 255].repeat(100 * 60), (100, 60), (33, 20)).unwrap();
        assert_eq!(px, [9u8, 99, 199, 255].repeat(33 * 20));
    }
}
