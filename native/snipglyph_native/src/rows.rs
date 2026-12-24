//! PNG and JPEG encoding of images too tall to hold in memory, whose RGBA rows arrive from top to bottom.

use std::cell::RefCell;
use std::collections::HashMap;
use std::sync::{
    LazyLock, Mutex, MutexGuard,
    atomic::{AtomicU64, Ordering},
    mpsc::{Receiver, SyncSender, sync_channel},
};
use std::thread::{self, JoinHandle};

use jpeg_encoder::{Encoder as JpegEncoder, ImageBuffer, JpegColorType, SamplingFactor, rgb_to_ycbcr};

use crate::png_fast::{self, Source};

enum Encoder {
    Png(png_fast::Writer),
    Jpeg(JpegWriter),
}

struct JpegWriter {
    bytes_left: usize,
    rows: SyncSender<Vec<u8>>,
    file: JoinHandle<Result<Vec<u8>, String>>,
}

/// The one image type of the JPEG encoder, which is compiled anew for each: `with_row` shows it the RGBA of a row.
pub struct JpegRows<'a> {
    pub width: u16,
    pub height: u16,
    pub with_row: &'a dyn Fn(usize, &mut dyn FnMut(&[u8])),
}

impl ImageBuffer for JpegRows<'_> {
    fn get_jpeg_color_type(&self) -> JpegColorType {
        JpegColorType::Ycbcr
    }

    fn width(&self) -> u16 {
        self.width
    }

    fn height(&self) -> u16 {
        self.height
    }

    fn fill_buffers(&self, y: u16, planes: &mut [Vec<u8>; 4]) {
        (self.with_row)(y as usize, &mut |row| push_ycbcr(row, planes));
    }
}

fn push_ycbcr(row: &[u8], planes: &mut [Vec<u8>; 4]) {
    let px = row.as_chunks::<4>().0;
    let [ys, cbs, crs, _] = planes.each_mut().map(|plane| {
        let start = plane.len();
        plane.resize(start + px.len(), 0);
        &mut plane[start..]
    });
    for (((&[r, g, b, _], y), cb), cr) in px.iter().zip(ys).zip(cbs).zip(crs) {
        (*y, *cb, *cr) = rgb_to_ycbcr(r, g, b);
    }
}

/// Shows rows as they arrive, waiting for those yet to come.
fn incoming_rows(row_len: usize, rows: Receiver<Vec<u8>>) -> impl Fn(usize, &mut dyn FnMut(&[u8])) {
    // The index of the first of the latest rows, and their pixels.
    let latest = RefCell::new((0, Vec::new()));
    move |y, show| {
        let mut latest = latest.borrow_mut();
        let (first, px) = &mut *latest;
        while (y - *first) * row_len >= px.len() {
            *first += px.len() / row_len;
            // Unwinding ends an abandoned encoder without the panic hook's report.
            *px = rows.recv().unwrap_or_else(|gone| std::panic::resume_unwind(Box::new(gone)));
        }
        show(&px[(y - *first) * row_len..][..row_len]);
    }
}

impl JpegWriter {
    fn new(width: u32, height: u32, quality: u32) -> Result<Self, String> {
        let (Ok(w @ 1..), Ok(h @ 1..)) = (u16::try_from(width), u16::try_from(height)) else {
            return Err(format!("jpeg cannot be {width}x{height}"));
        };
        let (rows, incoming) = sync_channel(1);
        let encode = move || {
            let mut out = Vec::new();
            let mut encoder = JpegEncoder::new(&mut out, quality.clamp(1, 100) as u8);
            encoder.set_sampling_factor(SamplingFactor::F_2_2);
            let with_row = &incoming_rows(w as usize * 4, incoming);
            encoder
                .encode_image(JpegRows { width: w, height: h, with_row })
                .map_err(|e| format!("jpeg encode: {e}"))?;
            Ok(out)
        };
        let file = thread::Builder::new().name("jpeg".into()).spawn(encode).map_err(|e| e.to_string())?;
        Ok(Self { bytes_left: width as usize * height as usize * 4, rows, file })
    }
}

static NEXT_ID: AtomicU64 = AtomicU64::new(1);
static SESSIONS: LazyLock<Mutex<HashMap<u64, (usize, Encoder)>>> = LazyLock::new(Mutex::default);

fn sessions() -> Result<MutexGuard<'static, HashMap<u64, (usize, Encoder)>>, String> {
    SESSIONS.lock().map_err(|_| "row encoder mutex poisoned".to_string())
}

/// Starts an image; `setting` is the deflate level of a PNG or the quality of a JPEG.
pub fn begin(is_jpeg: bool, width: u32, height: u32, setting: u32) -> Result<u64, String> {
    let encoder = if is_jpeg {
        Encoder::Jpeg(JpegWriter::new(width, height, setting)?)
    } else {
        Encoder::Png(png_fast::Writer::new(width as usize, height as usize, true, setting)?)
    };
    let id = NEXT_ID.fetch_add(1, Ordering::Relaxed);
    sessions()?.insert(id, (width as usize, encoder));
    Ok(id)
}

/// Returns the next bytes of the file, which ends with the last row; that or an error ends the session.
pub fn write(handle: u64, rgba: &[u8]) -> Result<Vec<u8>, String> {
    let (width, mut encoder) = sessions()?.remove(&handle).ok_or("invalid row encoder handle")?;
    if rgba.is_empty() || rgba.len() % (width * 4) != 0 {
        return Err("the pixels are not whole rows".to_string());
    }
    let bytes = match &mut encoder {
        Encoder::Png(png) => {
            let height = rgba.len() / (width * 4);
            let bytes = png.write(Source { px: rgba, width, height, stride: width * 4, bgra: false })?;
            if png.rows_left() == 0 {
                return Ok(bytes);
            }
            bytes
        }
        Encoder::Jpeg(jpeg) => {
            jpeg.bytes_left = jpeg.bytes_left.checked_sub(rgba.len()).ok_or("too many jpeg rows")?;
            let is_running = jpeg.rows.send(rgba.to_vec()).is_ok();
            if jpeg.bytes_left == 0 || !is_running {
                let Encoder::Jpeg(jpeg) = encoder else { unreachable!() };
                return jpeg.file.join().map_err(|_| "jpeg encoder stopped".to_string())?;
            }
            Vec::new()
        }
    };
    sessions()?.insert(handle, (width, encoder));
    Ok(bytes)
}

pub fn abort(handle: u64) -> Result<(), String> {
    sessions()?.remove(&handle);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::imgcodec::decode_image_rgba;

    fn encode_in_pieces(is_jpeg: bool, setting: u32, rgba: &[u8], w: usize, h: usize) -> Vec<u8> {
        let id = begin(is_jpeg, w as u32, h as u32, setting).unwrap();
        let file = rgba.chunks(w * 4 * 37).flat_map(|px| write(id, px).unwrap()).collect();
        assert!(write(id, &rgba[..w * 4]).is_err());
        file
    }

    #[test]
    fn both_formats_take_rows_in_pieces() {
        let (w, h) = (203, 151);
        let rgba: Vec<u8> = (0..w * h).flat_map(|i| [(i % w) as u8, (i / w) as u8, 128, 7]).collect();
        let opaque: Vec<u8> = rgba.as_chunks::<4>().0.iter().flat_map(|&[r, g, b, _]| [r, g, b, 255]).collect();

        let png = encode_in_pieces(false, 4, &rgba, w, h);
        assert_eq!(decode_image_rgba(&png).unwrap(), (w as u32, h as u32, opaque.clone()));

        let (jw, jh, px) = decode_image_rgba(&encode_in_pieces(true, 95, &rgba, w, h)).unwrap();
        assert_eq!((jw as usize, jh as usize), (w, h));
        assert!(px.iter().zip(&opaque).all(|(a, b)| a.abs_diff(*b) <= 8));
    }

    #[test]
    fn jpeg_rows_match_the_encoders_own_rgba_reader() {
        let (w, h) = (203u16, 47u16);
        let rgba: Vec<u8> = (0..w as u32 * h as u32).flat_map(|i| (i.wrapping_mul(0x9E37_79B1) | 0xFF).to_be_bytes()).collect();
        let row_len = w as usize * 4;
        let with_row = &|y: usize, show: &mut dyn FnMut(&[u8])| show(&rgba[y * row_len..][..row_len]);
        let (mut own, mut rows) = (Vec::new(), Vec::new());
        JpegEncoder::new(&mut own, 90).encode(&rgba, w, h, jpeg_encoder::ColorType::Rgba).unwrap();
        JpegEncoder::new(&mut rows, 90).encode_image(JpegRows { width: w, height: h, with_row }).unwrap();
        assert!(own == rows);
    }

    #[test]
    fn bad_input_and_abandoned_images_end_the_session() {
        assert!(begin(true, 70_000, 10, 90).is_err());
        assert!(begin(false, 0, 10, 4).is_err());
        for is_jpeg in [true, false] {
            let id = begin(is_jpeg, 10, 100, 5).unwrap();
            write(id, &[0; 400]).unwrap();
            abort(id).unwrap();
            assert!(write(id, &[0; 400]).is_err());

            let id = begin(is_jpeg, 10, 100, 5).unwrap();
            assert!(write(id, &[0; 41]).is_err());
            let id = begin(is_jpeg, 10, 2, 5).unwrap();
            assert!(write(id, &[0; 120]).is_err());
        }
    }
}
