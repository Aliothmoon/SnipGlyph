//! Resizes packed images of four 8-bit channels.
//!
//! Every output pixel is a weighted sum over a window of source rows, then over a window of
//! columns, in fixed point. Alpha gets no special treatment, so callers premultiply it.

mod kernel;
mod weights;

use kernel::{ROWS, Rows};
use rayon::prelude::*;
use weights::Weights;

/// Weighted source pixels that are worth handing to another thread.
const TASK_COST: usize = 1 << 18;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Filter {
    Nearest,
    Box,
    Bilinear,
    CatmullRom,
    Lanczos3,
}

#[derive(Clone, Copy)]
pub struct Image<'a> {
    pub px: &'a [u8],
    pub width: usize,
    pub height: usize,
    /// Bytes from one row to the next.
    pub stride: usize,
}

/// The part of the source to resize, in pixels.
#[derive(Clone, Copy, Debug)]
pub struct Area {
    pub left: f64,
    pub top: f64,
    pub width: f64,
    pub height: f64,
}

impl<'a> Image<'a> {
    pub fn packed(px: &'a [u8], width: usize, height: usize) -> Self {
        Self { px, width, height, stride: width * 4 }
    }

    pub fn area(&self) -> Area {
        Area { left: 0.0, top: 0.0, width: self.width as f64, height: self.height as f64 }
    }

    fn holds(&self, area: &Area) -> bool {
        let len = self.stride.checked_mul(self.height.saturating_sub(1)).and_then(|n| n.checked_add(self.width * 4));
        self.height > 0
            && self.stride >= self.width * 4
            && len.is_some_and(|len| self.px.len() >= len)
            && area.left >= 0.0
            && area.top >= 0.0
            && area.width > 0.0
            && area.height > 0.0
            && area.left + area.width <= self.width as f64
            && area.top + area.height <= self.height as f64
    }
}

/// Resizes `area` of `src` to a packed `width` x `height` image, or returns `None` if the sizes don't fit together.
pub fn resize(src: Image, area: Area, width: usize, height: usize, filter: Filter) -> Option<Vec<u8>> {
    if width == 0 || height == 0 || !src.holds(&area) {
        return None;
    }
    let mut out = vec![0u8; width.checked_mul(height)?.checked_mul(4)?];
    if filter == Filter::Nearest {
        nearest(src, area, width, &mut out);
        return Some(out);
    }

    let across = (width as f64 != area.width || area.left.fract() != 0.0)
        .then(|| Weights::new(src.width, area.left, area.width, width, filter, kernel::COLUMNS_STEP));
    let down = (height as f64 != area.height || area.top.fract() != 0.0)
        .then(|| Weights::new(src.height, area.top, area.height, height, filter, kernel::ROWS_STEP));
    let columns = across.as_ref().map_or(area.left as usize..area.left as usize + width, Weights::span);
    let rows = Rows { px: &src.px[columns.start * 4..], stride: src.stride, last: src.height - 1 };
    let kernels = kernel::pick();

    let row_bytes = width * 4;
    // Windows are padded, so they may reach past the last column.
    let strip_bytes = across.as_ref().map_or(0, |w| (columns.len() + w.window) * 4);
    let cost = ROWS
        * (across.as_ref().map_or(0, |w| width * w.window) + down.as_ref().map_or(1, |w| w.window) * columns.len());

    out.par_chunks_mut(ROWS * row_bytes)
        .enumerate()
        .with_min_len((TASK_COST / cost).max(1))
        .for_each_init(
            || vec![0u8; ROWS * strip_bytes],
            |strip, (band, out)| {
                let count = out.len() / row_bytes;
                for i in 0..count {
                    let y = band * ROWS + i;
                    let line = if across.is_some() {
                        &mut strip[i * strip_bytes..][..columns.len() * 4]
                    } else {
                        &mut out[i * row_bytes..][..row_bytes]
                    };
                    match &down {
                        Some(down) => kernels.sum_rows(&rows, down, y, line),
                        None => line.copy_from_slice(&rows.px[(area.top as usize + y) * rows.stride..][..line.len()]),
                    }
                }
                if let Some(across) = &across {
                    kernels.sum_columns(strip, strip_bytes, across, columns.start, out);
                }
            },
        );
    Some(out)
}

fn nearest(src: Image, area: Area, width: usize, out: &mut [u8]) {
    let height = out.len() / (width * 4);
    let pick = |from: f64, step: f64, i: usize, len: usize| ((from + step * 0.5 + step * i as f64) as usize).min(len - 1);
    let columns: Vec<usize> =
        (0..width).map(|x| pick(area.left, area.width / width as f64, x, src.width) * 4).collect();
    out.par_chunks_mut(width * 4).enumerate().with_min_len((TASK_COST / width).max(1)).for_each(|(y, line)| {
        let row = &src.px[pick(area.top, area.height / height as f64, y, src.height) * src.stride..];
        for (out, &x) in line.as_chunks_mut::<4>().0.iter_mut().zip(&columns) {
            out.copy_from_slice(&row[x..x + 4]);
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    const FILTERS: [Filter; 5] =
        [Filter::Nearest, Filter::Box, Filter::Bilinear, Filter::CatmullRom, Filter::Lanczos3];

    fn noise(len: usize) -> Vec<u8> {
        let mut state = 0x9E37_79B9u32;
        (0..len)
            .map(|_| {
                state ^= state << 13;
                state ^= state >> 17;
                state ^= state << 5;
                (state >> 24) as u8
            })
            .collect()
    }

    #[test]
    fn flat_colors_stay_flat_at_every_size() {
        let color = [9u8, 99, 199, 255];
        for (w, h) in [(1, 1), (2, 3), (5, 40), (37, 21), (130, 9)] {
            let px = color.repeat(w * h);
            let src = Image::packed(&px, w, h);
            for (to_w, to_h) in [(1, 1), (3, 2), (7, 90), (64, 5), (w, 11), (11, h), (w, h)] {
                for filter in FILTERS {
                    let out = resize(src, src.area(), to_w, to_h, filter).unwrap();
                    assert_eq!(out, color.repeat(to_w * to_h), "{w}x{h} to {to_w}x{to_h} {filter:?}");
                }
            }
        }
    }

    #[test]
    fn a_region_of_a_padded_image_resizes_like_its_packed_copy() {
        let (w, h, stride) = (60, 50, 60 * 4 + 20);
        let px = noise(stride * h);
        let copy: Vec<u8> = (8..40).flat_map(|y| px[y * stride + 5 * 4..][..45 * 4].to_vec()).collect();
        let area = Area { left: 5.0, top: 8.0, width: 45.0, height: 32.0 };
        for (to_w, to_h) in [(45, 32), (45, 10), (20, 32)] {
            let whole = Image::packed(&copy, 45, 32);
            // A box window never reaches past the region it shrinks.
            assert_eq!(
                resize(Image { px: &px, width: w, height: h, stride }, area, to_w, to_h, Filter::Box),
                resize(whole, whole.area(), to_w, to_h, Filter::Box),
            );
        }
    }

    #[test]
    fn every_kernel_agrees_with_the_portable_one() {
        for (w, h) in [(3, 5), (7, 7), (33, 30), (101, 64)] {
            let px = noise(w * h * 4);
            for filter in &FILTERS[1..] {
                for (to_w, to_h) in [(2, 3), (17, 9), (75, 101)] {
                    let down = Weights::new(h, 0.0, h as f64, to_h, *filter, kernel::ROWS_STEP);
                    let across = Weights::new(w, 0.0, w as f64, to_w, *filter, kernel::COLUMNS_STEP);
                    let rows = Rows { px: &px, stride: w * 4, last: h - 1 };
                    let run = |kernels: &kernel::Kernels| {
                        let strip_bytes = (w + across.window) * 4;
                        let mut strip = vec![0u8; ROWS * strip_bytes];
                        for (y, line) in strip.chunks_exact_mut(strip_bytes).enumerate() {
                            kernels.sum_rows(&rows, &down, y.min(to_h - 1), &mut line[..w * 4]);
                        }
                        let mut out = vec![0u8; 3 * to_w * 4];
                        kernels.sum_columns(&strip, strip_bytes, &across, 0, &mut out);
                        (strip, out)
                    };
                    let want = run(&kernel::PORTABLE);
                    for kernels in kernel::available() {
                        assert!(run(&kernels) == want, "{w}x{h} to {to_w}x{to_h} {filter:?}");
                    }
                }
            }
        }
    }

    #[test]
    fn sizes_that_do_not_fit_are_refused() {
        let px = [0u8; 4 * 4 * 4];
        let src = Image::packed(&px, 4, 4);
        assert!(resize(src, src.area(), 0, 4, Filter::Box).is_none());
        assert!(resize(src, Area { left: 1.0, ..src.area() }, 2, 2, Filter::Box).is_none());
        assert!(resize(Image::packed(&px, 5, 4), src.area(), 2, 2, Filter::Box).is_none());
    }
}
