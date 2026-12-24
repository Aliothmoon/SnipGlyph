//! The two weighted sums, for the CPU at hand.

use crate::weights::Weights;

/// Output rows whose columns are summed together.
pub const ROWS: usize = 4;
/// Multiples that windows of rows and columns must be padded to.
pub const ROWS_STEP: usize = 2;
pub const COLUMNS_STEP: usize = 4;

pub struct Rows<'a> {
    pub px: &'a [u8],
    pub stride: usize,
    /// Index of the last row; windows reaching past it have no weight there.
    pub last: usize,
}

impl Rows<'_> {
    fn at(&self, y: usize) -> *const u8 {
        self.px[y.min(self.last) * self.stride..].as_ptr()
    }
}

type SumRows = unsafe fn(rows: &Rows, start: usize, weights: &[i16], shift: u32, out: &mut [u8]);
type SumColumns = unsafe fn(rows: [*const u8; ROWS], first: usize, weights: &Weights, out: [*mut u8; ROWS]);

#[derive(Clone, Copy)]
pub struct Kernels {
    sum_rows: SumRows,
    sum_columns: SumColumns,
}

impl Kernels {
    /// Writes output row `y` from the source rows in its window.
    pub fn sum_rows(&self, rows: &Rows, weights: &Weights, y: usize, out: &mut [u8]) {
        assert!(rows.last * rows.stride + out.len() <= rows.px.len());
        let (start, window) = weights.at(y);
        // SAFETY: every row holds as many bytes as `out`.
        unsafe { (self.sum_rows)(rows, start, window, weights.shift, out) }
    }

    /// Writes up to `ROWS` packed output rows from the rows of `strip`, whose first pixel is source column `first`.
    pub fn sum_columns(&self, strip: &[u8], strip_bytes: usize, weights: &Weights, first: usize, out: &mut [u8]) {
        let row_bytes = weights.iter().len() * 4;
        let count = out.len() / row_bytes;
        assert!((1..=ROWS).contains(&count) && strip.len() >= count * strip_bytes);
        assert!(weights.span().start >= first && (weights.span().end - first + weights.window) * 4 <= strip_bytes);
        // A short last band sums its last row again, which writes the same pixels.
        let row = |i: usize| i.min(count - 1);
        let rows = std::array::from_fn(|i| strip[row(i) * strip_bytes..].as_ptr());
        let start = out.as_mut_ptr();
        // SAFETY: every window ends within its row of `strip`, and each output row lies within `out`.
        unsafe { (self.sum_columns)(rows, first, weights, std::array::from_fn(|i| start.add(row(i) * row_bytes))) }
    }
}

#[cfg(any(test, not(target_arch = "x86_64")))]
pub const PORTABLE: Kernels = Kernels { sum_rows: portable::sum_rows, sum_columns: portable::sum_columns };

pub fn pick() -> Kernels {
    #[cfg(target_arch = "x86_64")]
    if std::is_x86_feature_detected!("avx2") {
        return x86::AVX2;
    } else {
        return x86::SSE2;
    }
    #[cfg(not(target_arch = "x86_64"))]
    PORTABLE
}

#[cfg(test)]
pub fn available() -> Vec<Kernels> {
    #[cfg(target_arch = "x86_64")]
    return if std::is_x86_feature_detected!("avx2") { vec![x86::SSE2, x86::AVX2] } else { vec![x86::SSE2] };
    #[cfg(not(target_arch = "x86_64"))]
    vec![PORTABLE]
}

mod portable {
    use super::Rows;

    fn round(sum: i32, shift: u32) -> u8 {
        (sum + (1 << (shift - 1)) >> shift).clamp(0, 255) as u8
    }

    pub unsafe fn sum_rows(rows: &Rows, start: usize, weights: &[i16], shift: u32, out: &mut [u8]) {
        for (x, out) in out.iter_mut().enumerate() {
            let term = |(i, w): (usize, &i16)| unsafe { *rows.at(start + i).add(x) } as i32 * *w as i32;
            *out = round(weights.iter().enumerate().map(term).sum(), shift);
        }
    }

    #[cfg(any(test, not(target_arch = "x86_64")))]
    pub unsafe fn sum_columns(
        rows: [*const u8; super::ROWS],
        first: usize,
        weights: &super::Weights,
        out: [*mut u8; super::ROWS],
    ) {
        for (x, (start, window)) in weights.iter().enumerate() {
            for (row, out) in rows.iter().zip(out) {
                for channel in 0..4 {
                    let at = |i: usize| (start - first + i) * 4 + channel;
                    let term = |(i, w): (usize, &i16)| unsafe { *row.add(at(i)) } as i32 * *w as i32;
                    let sum = window.iter().enumerate().map(term).sum();
                    unsafe { *out.add(x * 4 + channel) = round(sum, weights.shift) };
                }
            }
        }
    }
}

#[cfg(target_arch = "x86_64")]
mod x86 {
    use super::{COLUMNS_STEP, Kernels, ROWS, ROWS_STEP, Rows, Weights, portable};
    use std::arch::x86_64::*;

    pub const SSE2: Kernels = Kernels { sum_rows: sum_rows::<__m128i>, sum_columns: sum_columns::<__m128i> };
    pub const AVX2: Kernels = Kernels { sum_rows: sum_rows_avx2, sum_columns: sum_columns_avx2 };

    #[target_feature(enable = "avx2")]
    unsafe fn sum_rows_avx2(rows: &Rows, start: usize, weights: &[i16], shift: u32, out: &mut [u8]) {
        unsafe { sum_rows::<__m256i>(rows, start, weights, shift, out) }
    }

    #[target_feature(enable = "avx2")]
    unsafe fn sum_columns_avx2(rows: [*const u8; ROWS], first: usize, weights: &Weights, out: [*mut u8; ROWS]) {
        unsafe { sum_columns::<__m256i>(rows, first, weights, out) }
    }

    trait Vector: Copy {
        const BYTES: usize;
        /// Rows one vector holds four pixels of.
        const ROWS: usize;
        /// Where `narrow` puts the pixel of each row that `sum_columns` sums.
        const PIXEL_OF_ROW: [usize; ROWS];

        unsafe fn splat(v: i32) -> Self;
        unsafe fn load(p: *const u8) -> Self;
        unsafe fn load_pixels(rows: &[*const u8], offset: usize) -> Self;
        unsafe fn store(self, p: *mut u8);
        /// Pairs each byte with the one in `other`, widened to 16 bits.
        unsafe fn pair_bytes(self, other: Self) -> [Self; 4];
        /// Pairs the channels of the first and of the last two pixels, widened to 16 bits.
        unsafe fn pair_pixels(self) -> [Self; 2];
        /// Adds the weighted sum of each pair.
        unsafe fn add_weighted(self, pairs: Self, weights: Self) -> Self;
        unsafe fn narrow(sums: [Self; 4], shift: u32) -> Self;
    }

    fn weight_pair(w: &[i16; 2]) -> i32 {
        w[0] as u16 as i32 | (w[1] as i32) << 16
    }

    #[inline(always)]
    unsafe fn sum_rows<V: Vector>(rows: &Rows, start: usize, weights: &[i16], shift: u32, out: &mut [u8]) {
        if out.len() < V::BYTES {
            return unsafe { portable::sum_rows(rows, start, weights, shift, out) };
        }
        let last = out.len() - V::BYTES;
        for x in (0..last).step_by(V::BYTES).chain([last]) {
            unsafe {
                let mut sums = [V::splat(1 << (shift - 1)); 4];
                for (i, w) in weights.as_chunks::<ROWS_STEP>().0.iter().enumerate() {
                    let y = start + i * ROWS_STEP;
                    let pairs = V::load(rows.at(y).add(x)).pair_bytes(V::load(rows.at(y + 1).add(x)));
                    let w = V::splat(weight_pair(w));
                    for (sum, pairs) in sums.iter_mut().zip(pairs) {
                        *sum = sum.add_weighted(pairs, w);
                    }
                }
                V::narrow(sums, shift).store(out.as_mut_ptr().add(x));
            }
        }
    }

    #[inline(always)]
    unsafe fn sum_columns<V: Vector>(rows: [*const u8; ROWS], first: usize, weights: &Weights, out: [*mut u8; ROWS]) {
        for (x, (start, window)) in weights.iter().enumerate() {
            unsafe {
                let mut sums = [V::splat(1 << (weights.shift - 1)); 4];
                for (i, w) in window.as_chunks::<COLUMNS_STEP>().0.iter().enumerate() {
                    let offset = (start - first + i * COLUMNS_STEP) * 4;
                    let w = [V::splat(weight_pair(&[w[0], w[1]])), V::splat(weight_pair(&[w[2], w[3]]))];
                    for (sum, rows) in sums.iter_mut().zip(rows.chunks_exact(V::ROWS)) {
                        let pairs = V::load_pixels(rows, offset).pair_pixels();
                        *sum = sum.add_weighted(pairs[0], w[0]).add_weighted(pairs[1], w[1]);
                    }
                }
                let mut px = [0u32; 8];
                V::narrow(sums, weights.shift).store(px.as_mut_ptr().cast());
                for (out, i) in out.iter().zip(V::PIXEL_OF_ROW) {
                    out.add(x * 4).cast::<u32>().write_unaligned(px[i]);
                }
            }
        }
    }

    impl Vector for __m128i {
        const BYTES: usize = 16;
        const ROWS: usize = 1;
        const PIXEL_OF_ROW: [usize; ROWS] = [0, 1, 2, 3];

        #[inline(always)]
        unsafe fn splat(v: i32) -> Self {
            unsafe { _mm_set1_epi32(v) }
        }
        #[inline(always)]
        unsafe fn load(p: *const u8) -> Self {
            unsafe { _mm_loadu_si128(p.cast()) }
        }
        #[inline(always)]
        unsafe fn load_pixels(rows: &[*const u8], offset: usize) -> Self {
            unsafe { Self::load(rows[0].add(offset)) }
        }
        #[inline(always)]
        unsafe fn store(self, p: *mut u8) {
            unsafe { _mm_storeu_si128(p.cast(), self) }
        }
        #[inline(always)]
        unsafe fn pair_bytes(self, other: Self) -> [Self; 4] {
            unsafe {
                let zero = _mm_setzero_si128();
                let (lo, hi) = (_mm_unpacklo_epi8(self, other), _mm_unpackhi_epi8(self, other));
                [
                    _mm_unpacklo_epi8(lo, zero),
                    _mm_unpackhi_epi8(lo, zero),
                    _mm_unpacklo_epi8(hi, zero),
                    _mm_unpackhi_epi8(hi, zero),
                ]
            }
        }
        #[inline(always)]
        unsafe fn pair_pixels(self) -> [Self; 2] {
            unsafe {
                let zero = _mm_setzero_si128();
                let next = _mm_srli_si128::<4>(self);
                [
                    _mm_unpacklo_epi8(_mm_unpacklo_epi8(self, next), zero),
                    _mm_unpacklo_epi8(_mm_unpackhi_epi8(self, next), zero),
                ]
            }
        }
        #[inline(always)]
        unsafe fn add_weighted(self, pairs: Self, weights: Self) -> Self {
            unsafe { _mm_add_epi32(self, _mm_madd_epi16(pairs, weights)) }
        }
        #[inline(always)]
        unsafe fn narrow(sums: [Self; 4], shift: u32) -> Self {
            unsafe {
                let shift = _mm_cvtsi32_si128(shift as i32);
                let ab = _mm_packs_epi32(_mm_sra_epi32(sums[0], shift), _mm_sra_epi32(sums[1], shift));
                let cd = _mm_packs_epi32(_mm_sra_epi32(sums[2], shift), _mm_sra_epi32(sums[3], shift));
                _mm_packus_epi16(ab, cd)
            }
        }
    }

    impl Vector for __m256i {
        const BYTES: usize = 32;
        const ROWS: usize = 2;
        const PIXEL_OF_ROW: [usize; ROWS] = [0, 4, 1, 5];

        #[inline(always)]
        unsafe fn splat(v: i32) -> Self {
            unsafe { _mm256_set1_epi32(v) }
        }
        #[inline(always)]
        unsafe fn load(p: *const u8) -> Self {
            unsafe { _mm256_loadu_si256(p.cast()) }
        }
        #[inline(always)]
        unsafe fn load_pixels(rows: &[*const u8], offset: usize) -> Self {
            unsafe { _mm256_loadu2_m128i(rows[1].add(offset).cast(), rows[0].add(offset).cast()) }
        }
        #[inline(always)]
        unsafe fn store(self, p: *mut u8) {
            unsafe { _mm256_storeu_si256(p.cast(), self) }
        }
        #[inline(always)]
        unsafe fn pair_bytes(self, other: Self) -> [Self; 4] {
            unsafe {
                let zero = _mm256_setzero_si256();
                let (lo, hi) = (_mm256_unpacklo_epi8(self, other), _mm256_unpackhi_epi8(self, other));
                [
                    _mm256_unpacklo_epi8(lo, zero),
                    _mm256_unpackhi_epi8(lo, zero),
                    _mm256_unpacklo_epi8(hi, zero),
                    _mm256_unpackhi_epi8(hi, zero),
                ]
            }
        }
        #[inline(always)]
        unsafe fn pair_pixels(self) -> [Self; 2] {
            unsafe {
                let first = _mm_setr_epi8(0, -1, 4, -1, 1, -1, 5, -1, 2, -1, 6, -1, 3, -1, 7, -1);
                let last = _mm_setr_epi8(8, -1, 12, -1, 9, -1, 13, -1, 10, -1, 14, -1, 11, -1, 15, -1);
                [
                    _mm256_shuffle_epi8(self, _mm256_broadcastsi128_si256(first)),
                    _mm256_shuffle_epi8(self, _mm256_broadcastsi128_si256(last)),
                ]
            }
        }
        #[inline(always)]
        unsafe fn add_weighted(self, pairs: Self, weights: Self) -> Self {
            unsafe { _mm256_add_epi32(self, _mm256_madd_epi16(pairs, weights)) }
        }
        #[inline(always)]
        unsafe fn narrow(sums: [Self; 4], shift: u32) -> Self {
            unsafe {
                let shift = _mm_cvtsi32_si128(shift as i32);
                let ab = _mm256_packs_epi32(_mm256_sra_epi32(sums[0], shift), _mm256_sra_epi32(sums[1], shift));
                let cd = _mm256_packs_epi32(_mm256_sra_epi32(sums[2], shift), _mm256_sra_epi32(sums[3], shift));
                _mm256_packus_epi16(ab, cd)
            }
        }
    }
}
