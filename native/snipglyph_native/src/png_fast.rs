//! PNG with 8-bit channels and no interlacing, which covers what SnipGlyph writes and mostly meets.

use std::ops::Range;

use flate2::{Compress, Compression, FlushCompress};
use rayon::prelude::*;

use crate::imgcodec::MAX_DECODE_PIXELS;
use crate::pixels;

const SIGNATURE: &[u8; 8] = b"\x89PNG\r\n\x1a\n";
const GRAY: u8 = 0;
const RGB: u8 = 2;
const INDEXED: u8 = 3;
const GRAY_ALPHA: u8 = 4;
const RGBA: u8 = 6;

/// How much filtered data one thread compresses at a time.
const STRIP_BYTES: usize = 256 * 1024;
const DEFLATE_WINDOW: usize = 32 * 1024;

fn chunks(data: &[u8]) -> impl Iterator<Item = (&[u8; 4], &[u8])> {
    let mut rest = data.get(8..).unwrap_or_default();
    std::iter::from_fn(move || {
        let (len, tail) = rest.split_first_chunk::<4>()?;
        let (kind, tail) = tail.split_first_chunk::<4>()?;
        let len = u32::from_be_bytes(*len) as usize;
        let body = tail.get(..len)?;
        rest = tail.get(len + 4..)?;
        Some((kind, body))
    })
}

fn paeth(left: u8, up: u8, corner: u8) -> u8 {
    let (a, b, c) = (left as i16, up as i16, corner as i16);
    let (pa, pb, pc) = ((b - c).abs(), (a - c).abs(), (a + b - 2 * c).abs());
    if pa <= pb && pa <= pc {
        left
    } else if pb <= pc {
        up
    } else {
        corner
    }
}

fn average(left: u8, up: u8) -> u8 {
    ((left as u16 + up as u16) / 2) as u8
}

/// Undoes one row's filter; `None` for a filter type that does not exist.
fn unfilter<const N: usize>(filter: u8, above: &[u8], row: &mut [u8]) -> Option<()> {
    let mut left = [0u8; N];
    let pixels = row.as_chunks_mut::<N>().0.iter_mut();
    let above_pixels = above.as_chunks::<N>().0;
    match filter {
        0 => {}
        1 => {
            for px in pixels {
                for i in 0..N {
                    left[i] = left[i].wrapping_add(px[i]);
                }
                *px = left;
            }
        }
        2 => row.iter_mut().zip(above).for_each(|(v, up)| *v = v.wrapping_add(*up)),
        3 => {
            for (px, up) in pixels.zip(above_pixels) {
                for i in 0..N {
                    left[i] = px[i].wrapping_add(average(left[i], up[i]));
                }
                *px = left;
            }
        }
        4 => {
            let mut corner = [0u8; N];
            for (px, up) in pixels.zip(above_pixels) {
                for i in 0..N {
                    left[i] = px[i].wrapping_add(paeth(left[i], up[i], corner[i]));
                }
                corner = *up;
                *px = left;
            }
        }
        _ => return None,
    }
    Some(())
}

/// Undoes every row's filter and closes the gaps the filter types leave.
fn unfilter_image<const N: usize>(mut raw: Vec<u8>, row_len: usize) -> Option<Vec<u8>> {
    let mut above = vec![0u8; row_len];
    let rows = raw.len() / (row_len + 1);
    for y in 0..rows {
        let line = &mut raw[y * (row_len + 1)..][..row_len + 1];
        let (filter, row) = line.split_first_mut()?;
        unfilter::<N>(*filter, &above, row)?;
        above.copy_from_slice(row);
        raw.copy_within(y * (row_len + 1) + 1..(y + 1) * (row_len + 1), y * row_len);
    }
    raw.truncate(rows * row_len);
    Some(raw)
}

struct Samples<'a> {
    width: u32,
    height: u32,
    color: u8,
    px: Vec<u8>,
    palette: &'a [u8],
    palette_alpha: &'a [u8],
}

impl Samples<'_> {
    /// Looks every index up in the palette, whose entries `entry` makes from RGBA.
    fn indexed(&self, entry: impl Fn([u8; 4]) -> [u8; 4]) -> Option<Vec<u8>> {
        let palette = self.palette.as_chunks::<3>().0;
        if *self.px.iter().max()? as usize >= palette.len() {
            return None;
        }
        let mut colors = [[0u8; 4]; 256];
        for (i, (slot, &[r, g, b])) in colors.iter_mut().zip(palette).enumerate() {
            *slot = entry([r, g, b, self.palette_alpha.get(i).copied().unwrap_or(255)]);
        }
        let mut out = vec![0u8; self.px.len() * 4];
        for (px, &i) in out.as_chunks_mut::<4>().0.iter_mut().zip(&self.px) {
            *px = colors[i as usize];
        }
        Some(out)
    }
}

/// Decodes to premultiplied BGRA and whether any of it is not opaque.
/// `None` means the file needs the general decoder.
pub fn decode_bgra(data: &[u8]) -> Option<(u32, u32, Vec<u8>, bool)> {
    let image = read_samples(data)?;
    let (width, height) = (image.width, image.height);
    let (bgra, has_alpha) = match image.color {
        GRAY => (pixels::gray_to_bgra(&image.px), false),
        RGB => (pixels::rgb_to_bgra(&image.px), false),
        GRAY_ALPHA => pixels::gray_alpha_to_premul_bgra(&image.px),
        INDEXED => {
            let premultiply = |[r, g, b, a]: [u8; 4]| [pixels::premul_u8(b, a), pixels::premul_u8(g, a), pixels::premul_u8(r, a), a];
            let bgra = image.indexed(premultiply)?;
            let has_alpha = bgra.as_chunks::<4>().0.iter().fold(255, |all, px| all & px[3]) != 255;
            (bgra, has_alpha)
        }
        _ => pixels::rgba_to_premul_bgra(image.px),
    };
    Some((width, height, bgra, has_alpha))
}

/// Decodes to straight RGBA, with the stored colors of translucent pixels.
/// `None` means the file needs the general decoder.
pub fn decode_rgba(data: &[u8]) -> Option<(u32, u32, Vec<u8>)> {
    let image = read_samples(data)?;
    let (width, height) = (image.width, image.height);
    let rgba = match image.color {
        GRAY => pixels::gray_to_bgra(&image.px),
        RGB => pixels::rgb_to_rgba(&image.px),
        GRAY_ALPHA => pixels::gray_alpha_to_straight(&image.px),
        INDEXED => image.indexed(|rgba| rgba)?,
        _ => image.px,
    };
    Some((width, height, rgba))
}

fn read_samples(data: &[u8]) -> Option<Samples<'_>> {
    let mut header = None;
    let mut palette: &[u8] = &[];
    let mut palette_alpha: &[u8] = &[];
    let mut parts: Vec<&[u8]> = Vec::new();
    for (kind, body) in chunks(data) {
        match kind {
            b"IHDR" => header = Some(<&[u8; 13]>::try_from(body).ok()?),
            b"PLTE" => palette = body,
            b"tRNS" => palette_alpha = body,
            b"IDAT" => parts.push(body),
            b"IEND" => break,
            _ => {}
        }
    }
    let &[w0, w1, w2, w3, h0, h1, h2, h3, 8, color, 0, 0, 0] = header? else { return None };
    let (width, height) = (u32::from_be_bytes([w0, w1, w2, w3]), u32::from_be_bytes([h0, h1, h2, h3]));
    let channels = match color {
        GRAY | INDEXED => 1,
        GRAY_ALPHA => 2,
        RGB => 3,
        RGBA => 4,
        _ => return None,
    };
    let is_keyed = color != INDEXED && !palette_alpha.is_empty();
    if is_keyed || width == 0 || height == 0 || width as u64 * height as u64 > MAX_DECODE_PIXELS {
        return None;
    }

    let row_len = width as usize * channels;
    let mut raw = vec![0u8; (row_len + 1) * height as usize];
    let joined;
    let compressed = match parts[..] {
        [one] => one,
        _ => {
            joined = parts.concat();
            &joined
        }
    };
    let inflated = libdeflater::Decompressor::new().zlib_decompress(compressed, &mut raw).ok()?;
    if inflated != raw.len() {
        return None;
    }
    let px = match channels {
        1 => unfilter_image::<1>(raw, row_len),
        2 => unfilter_image::<2>(raw, row_len),
        3 => unfilter_image::<3>(raw, row_len),
        _ => unfilter_image::<4>(raw, row_len),
    }?;
    Some(Samples { width, height, color, px, palette, palette_alpha })
}

/// Straight 32-bit pixels, `stride` bytes from one row to the next.
#[derive(Clone, Copy)]
pub struct Source<'a> {
    pub px: &'a [u8],
    pub width: usize,
    pub height: usize,
    pub stride: usize,
    pub bgra: bool,
}

impl Source<'_> {
    fn check(&self) -> Result<(), String> {
        let needed = self.height.checked_sub(1).and_then(|last| last.checked_mul(self.stride)?.checked_add(self.width.checked_mul(4)?));
        match needed {
            Some(n) if n <= self.px.len() && self.width > 0 && self.stride >= self.width * 4 => Ok(()),
            _ => Err("invalid png pixel buffer".to_string()),
        }
    }

    fn row(&self, y: usize) -> &[u8] {
        &self.px[y * self.stride..][..self.width * 4]
    }

    fn is_opaque(&self) -> bool {
        (0..self.height)
            .into_par_iter()
            .with_min_len(64)
            .all(|y| self.row(y).as_chunks::<4>().0.iter().fold(255, |all, px| all & px[3]) == 255)
    }

    /// Copies row `y` as RGB (`N` = 3) or RGBA.
    fn load<const N: usize>(&self, y: usize, out: &mut [u8]) {
        let (r, b) = if self.bgra { (2, 0) } else { (0, 2) };
        for (d, s) in out.as_chunks_mut::<N>().0.iter_mut().zip(self.row(y).as_chunks::<4>().0) {
            (d[0], d[1], d[2]) = (s[r], s[1], s[b]);
            if N == 4 {
                d[3] = s[3];
            }
        }
    }
}

fn cost(filtered: &[u8]) -> u32 {
    filtered.iter().map(|&v| (v as i8).unsigned_abs() as u32).sum()
}

/// Filters the rows from `first` on into `out`, each with the filter whose output is smallest in sum.
/// `before` is the row above the first of `src`.
fn filter_strip<const N: usize>(src: &Source, before: &[u8], first: usize, out: &mut [u8]) {
    let len = src.width * N;
    // Both rows are padded with one black pixel on the left.
    let mut above = vec![0u8; N + len];
    let mut row = vec![0u8; N + len];
    let mut tries: [Vec<u8>; 4] = std::array::from_fn(|_| vec![0u8; len]);
    match first {
        0 => above[N..].copy_from_slice(before),
        _ => src.load::<N>(first - 1, &mut above[N..]),
    }
    for (i, line) in out.chunks_exact_mut(len + 1).enumerate() {
        src.load::<N>(first + i, &mut row[N..]);
        let (kind, out) = line.split_first_mut().expect("a line holds its filter type");
        if row == above {
            *kind = 2;
            out.fill(0);
            continue;
        }
        let (px, left, up, corner) = (&row[N..], &row[..len], &above[N..], &above[..len]);
        let [sub, vertical, avg, pae] = &mut tries;
        for i in 0..len {
            sub[i] = px[i].wrapping_sub(left[i]);
        }
        for i in 0..len {
            vertical[i] = px[i].wrapping_sub(up[i]);
        }
        for i in 0..len {
            avg[i] = px[i].wrapping_sub(average(left[i], up[i]));
        }
        for i in 0..len {
            pae[i] = px[i].wrapping_sub(paeth(left[i], up[i], corner[i]));
        }
        let (mut best, mut least) = (px, cost(px));
        *kind = 0;
        for (n, filtered) in tries.iter().enumerate() {
            let sum = cost(filtered);
            if sum < least {
                (best, least, *kind) = (filtered, sum, n as u8 + 1);
            }
        }
        out.copy_from_slice(best);
        std::mem::swap(&mut row, &mut above);
    }
}

/// Replaces `out` with all of `input` compressed.
fn deflate(state: &mut Compress, input: &[u8], flush: FlushCompress, out: &mut Vec<u8>) -> Result<(), String> {
    out.clear();
    // miniz skips the flush when the output fills up first, so this leaves room for incompressible input.
    out.reserve(input.len() + input.len() / 8 + 256);
    let before = state.total_in();
    state.compress_vec(input, out, flush).map_err(|e| format!("deflate: {e}"))?;
    if state.total_in() - before != input.len() as u64 || out.len() == out.capacity() {
        return Err("deflate ran out of room".to_string());
    }
    Ok(())
}

/// Compresses `data[strip]` so that the pieces of `data` join into one deflate stream, ended by the last.
fn deflate_strip(
    (state, out): &mut (Compress, Vec<u8>),
    data: &[u8],
    strip: Range<usize>,
    is_last: bool,
) -> Result<Vec<u8>, String> {
    state.reset();
    let window = &data[strip.start.saturating_sub(DEFLATE_WINDOW)..strip.start];
    if !window.is_empty() {
        deflate(state, window, FlushCompress::Sync, out)?;
    }
    let flush = if is_last { FlushCompress::Finish } else { FlushCompress::Sync };
    deflate(state, &data[strip], flush, out)?;
    Ok(out.to_vec())
}

fn push_chunk(out: &mut Vec<u8>, kind: &[u8; 4], parts: &[&[u8]]) {
    let len: usize = parts.iter().map(|p| p.len()).sum();
    out.extend_from_slice(&(len as u32).to_be_bytes());
    let start = out.len();
    out.extend_from_slice(kind);
    parts.iter().for_each(|p| out.extend_from_slice(p));
    let crc = libdeflater::crc32(&out[start..]);
    out.extend_from_slice(&crc.to_be_bytes());
}

/// Encodes with deflate `level` 1 to 9 on every core; opaque images are written as RGB.
pub fn encode(src: Source, level: u32) -> Result<Vec<u8>, String> {
    src.check()?;
    Writer::new(src.width, src.height, src.is_opaque(), level)?.write(src)
}

/// Encodes an image whose rows arrive from top to bottom.
pub struct Writer {
    width: usize,
    rows_left: usize,
    is_opaque: bool,
    level: Compression,
    /// The last row so far as it is stored, black before the first.
    above: Vec<u8>,
    /// The end of the filtered data so far, which what follows may refer back to.
    window: Vec<u8>,
    checksum: libdeflater::Adler32,
    /// File bytes not handed out yet.
    out: Vec<u8>,
}

impl Writer {
    pub fn new(width: usize, height: usize, is_opaque: bool, level: u32) -> Result<Self, String> {
        let (Ok(w @ 1..), Ok(h @ 1..)) = (u32::try_from(width), u32::try_from(height)) else {
            return Err("invalid png dimensions".to_string());
        };
        let mut header = [0u8; 13];
        header[..4].copy_from_slice(&w.to_be_bytes());
        header[4..8].copy_from_slice(&h.to_be_bytes());
        header[8..10].copy_from_slice(&[8, if is_opaque { RGB } else { RGBA }]);
        let mut out = SIGNATURE.to_vec();
        push_chunk(&mut out, b"IHDR", &[&header]);
        Ok(Self {
            width,
            rows_left: height,
            is_opaque,
            level: Compression::new(level.clamp(1, 9)),
            above: vec![0; width * if is_opaque { 3 } else { 4 }],
            window: Vec::new(),
            checksum: libdeflater::Adler32::new(),
            out,
        })
    }

    pub fn rows_left(&self) -> usize {
        self.rows_left
    }

    /// Returns the next bytes of the file, which ends with the last row.
    pub fn write(&mut self, rows: Source) -> Result<Vec<u8>, String> {
        rows.check()?;
        if rows.width != self.width || rows.height > self.rows_left {
            return Err("png rows do not fit the image".to_string());
        }
        let line = self.above.len() + 1;
        let rows_per_strip = (STRIP_BYTES / line).max(1);
        let mut data = std::mem::take(&mut self.window);
        let start = data.len();
        data.resize(start + line * rows.height, 0);
        data[start..].par_chunks_mut(line * rows_per_strip).enumerate().for_each(|(i, out)| {
            if self.is_opaque {
                filter_strip::<3>(&rows, &self.above, i * rows_per_strip, out);
            } else {
                filter_strip::<4>(&rows, &self.above, i * rows_per_strip, out);
            }
        });
        if self.is_opaque {
            rows.load::<3>(rows.height - 1, &mut self.above);
        } else {
            rows.load::<4>(rows.height - 1, &mut self.above);
        }
        self.checksum.update(&data[start..]);
        self.rows_left -= rows.height;

        let is_done = self.rows_left == 0;
        let strips = (start..data.len())
            .into_par_iter()
            .step_by(STRIP_BYTES)
            .map_init(
                || (Compress::new(self.level, false), Vec::new()),
                |state, from| {
                    let to = (from + STRIP_BYTES).min(data.len());
                    deflate_strip(state, &data, from..to, is_done && to == data.len())
                },
            )
            .collect::<Result<Vec<_>, _>>()?;

        let checksum = self.checksum.sum().to_be_bytes();
        let mut body: Vec<&[u8]> = Vec::with_capacity(strips.len() + 2);
        if start == 0 {
            body.push(&[0x78, 0x01]);
        }
        body.extend(strips.iter().map(Vec::as_slice));
        if is_done {
            body.push(&checksum);
        }
        let mut out = std::mem::take(&mut self.out);
        out.reserve(strips.iter().map(Vec::len).sum::<usize>() + 32);
        push_chunk(&mut out, b"IDAT", &body);
        if is_done {
            push_chunk(&mut out, b"IEND", &[]);
        }
        self.window = data[data.len().saturating_sub(DEFLATE_WINDOW)..].to_vec();
        Ok(out)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Smooth areas, repeated rows and noise, so that every filter wins somewhere.
    fn sample(width: usize, height: usize, opaque: bool) -> Vec<u8> {
        let mut seed = 1u32;
        let mut px = Vec::with_capacity(width * height * 4);
        for y in 0..height {
            for x in 0..width {
                seed = seed.wrapping_mul(1_664_525).wrapping_add(1_013_904_223);
                let v = match y / 16 % 4 {
                    0 => [x as u8, y as u8, (x + y) as u8],
                    1 => [200, 100, (x / 8) as u8],
                    2 => [(seed >> 24) as u8, (seed >> 16) as u8, x as u8],
                    _ => [(x * y / 16) as u8, (x * 2) as u8, (seed >> 29) as u8],
                };
                px.extend([v[0], v[1], v[2], if opaque { 255 } else { (x * 3 + y) as u8 }]);
            }
        }
        px
    }

    fn decode_with_png_crate(data: &[u8]) -> (png::ColorType, Vec<u8>) {
        let mut reader = png::Decoder::new(std::io::Cursor::new(data)).read_info().unwrap();
        let mut buf = vec![0; reader.output_buffer_size().unwrap()];
        let info = reader.next_frame(&mut buf).unwrap();
        reader.finish().unwrap();
        (info.color_type, buf)
    }

    #[test]
    fn encoded_images_decode_identically_here_and_in_the_png_crate() {
        for (w, h) in [(1, 1), (3, 5), (257, 64), (1200, 700)] {
            for level in [1, 6] {
                let rgba = sample(w, h, true);
                let src = Source { px: &rgba, width: w, height: h, stride: w * 4, bgra: false };
                let png = encode(src, level).unwrap();
                let rgb: Vec<u8> = rgba.chunks(4).flat_map(|p| [p[0], p[1], p[2]]).collect();
                assert_eq!(decode_with_png_crate(&png), (png::ColorType::Rgb, rgb.clone()));
                assert_eq!(decode_bgra(&png).unwrap(), (w as u32, h as u32, pixels::rgb_to_bgra(&rgb), false));

                let rgba = sample(w, h, false);
                let png = encode(Source { px: &rgba, ..src }, level).unwrap();
                assert_eq!(decode_with_png_crate(&png), (png::ColorType::Rgba, rgba.clone()));
                let (bgra, has_alpha) = pixels::rgba_to_premul_bgra(rgba);
                assert_eq!(decode_bgra(&png).unwrap(), (w as u32, h as u32, bgra, has_alpha));
            }
        }
    }

    #[test]
    fn rows_written_in_pieces_make_the_same_image() {
        for opaque in [true, false] {
            let (w, h) = (300, 900);
            let rgba = sample(w, h, opaque);
            let mut writer = Writer::new(w, h, opaque, 4).unwrap();
            let mut file = Vec::new();
            let mut rows = rgba.chunks(w * 4);
            for count in [1, 2, 500, 90, 307] {
                assert!(writer.rows_left() >= count);
                let px = rows.by_ref().take(count).collect::<Vec<_>>().concat();
                let part = Source { px: &px, width: w, height: count, stride: w * 4, bgra: false };
                file.extend(writer.write(part).unwrap());
            }
            assert_eq!(writer.rows_left(), 0);
            assert_eq!(decode_rgba(&file).unwrap(), (w as u32, h as u32, rgba.clone()));
            assert_eq!(decode_with_png_crate(&file).1.len(), w * h * if opaque { 3 } else { 4 });
            let extra = Source { px: &rgba, width: w, height: 1, stride: w * 4, bgra: false };
            assert!(writer.write(extra).is_err());
        }
    }

    #[test]
    fn bgra_rows_with_padding_encode_like_packed_rgba() {
        let rgba = sample(5, 4, false);
        let mut padded = Vec::new();
        for row in rgba.chunks(20) {
            row.chunks(4).for_each(|p| padded.extend([p[2], p[1], p[0], p[3]]));
            padded.extend([7; 12]);
        }
        let packed = Source { px: &rgba, width: 5, height: 4, stride: 20, bgra: false };
        let strided = Source { px: &padded[..padded.len() - 12], stride: 32, bgra: true, ..packed };
        assert_eq!(encode(strided, 6).unwrap(), encode(packed, 6).unwrap());
        assert!(encode(Source { height: 5, ..packed }, 6).is_err());
    }

    #[test]
    fn small_color_types_decode_and_unusual_files_are_left_alone() {
        let write = |color, depth, palette: Option<&'static [u8]>, trns: Option<&'static [u8]>, data: &[u8]| {
            let mut out = Vec::new();
            let mut enc = png::Encoder::new(&mut out, 2, 2);
            enc.set_color(color);
            enc.set_depth(depth);
            palette.into_iter().for_each(|p| enc.set_palette(p));
            trns.into_iter().for_each(|t| enc.set_trns(t));
            enc.write_header().unwrap().write_image_data(data).unwrap();
            out
        };
        use png::{BitDepth::*, ColorType::*};
        let gray = write(Grayscale, Eight, None, None, &[1, 2, 3, 4]);
        assert_eq!(decode_bgra(&gray).unwrap().2, pixels::gray_to_bgra(&[1, 2, 3, 4]));
        let gray_alpha = write(GrayscaleAlpha, Eight, None, None, &[9, 255, 8, 0, 7, 255, 100, 128]);
        assert_eq!(decode_bgra(&gray_alpha).unwrap().2[8..], [7, 7, 7, 255, 50, 50, 50, 128]);
        assert_eq!(decode_rgba(&gray_alpha).unwrap().2[4..], [8, 8, 8, 0, 7, 7, 7, 255, 100, 100, 100, 128]);
        let indexed = write(Indexed, Eight, Some(&[1, 2, 3, 4, 5, 6]), Some(&[255, 0]), &[0, 1, 1, 0]);
        assert_eq!(
            decode_bgra(&indexed).unwrap(),
            (2, 2, vec![3, 2, 1, 255, 0, 0, 0, 0, 0, 0, 0, 0, 3, 2, 1, 255], true)
        );
        assert_eq!(decode_rgba(&indexed).unwrap().2, [1, 2, 3, 255, 4, 5, 6, 0, 4, 5, 6, 0, 1, 2, 3, 255]);
        assert!(decode_bgra(&write(Indexed, Eight, Some(&[1, 2, 3]), None, &[0, 1, 0, 0])).is_none());
        assert!(decode_bgra(&write(Indexed, One, Some(&[1, 2, 3]), None, &[0, 0])).is_none());
        assert!(decode_bgra(&write(Rgb, Eight, None, Some(&[0, 1, 0, 1, 0, 1]), &[0; 12])).is_none());
        assert!(decode_bgra(&write(Grayscale, Sixteen, None, None, &[0; 8])).is_none());
        assert!(decode_bgra(&gray[..gray.len() - 20]).is_none());
        assert!(decode_bgra(b"").is_none());
    }
}
