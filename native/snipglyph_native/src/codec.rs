//! Quick WebP encoding and a streaming animated GIF encoder.

use std::collections::{HashMap, VecDeque};
use std::ops::Range;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::{
    Arc, LazyLock, Mutex, MutexGuard,
    atomic::{AtomicU64, Ordering},
    mpsc,
};

use gif::Frame;
use quantette::{
    PaletteSize,
    color_map::{IndexedColorMap, NearestNeighborColorMap},
    deps::palette::Srgb,
    wu::{BinnerU8x3, WuU8x3},
};

use crate::export::{ExportParams, encode_webp_libwebp};

/// Encodes straight BGRA8888 pixels into WebP, trading some size for speed.
/// quality >= 100 uses lossless VP8L; quality 1..=99 uses lossy VP8.
pub fn encode_webp_bgra(
    bgra: &[u8],
    width: u32,
    height: u32,
    quality: u32,
    exif: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    let expected = (width as usize)
        .checked_mul(height as usize)
        .and_then(|n| n.checked_mul(4))
        .ok_or_else(|| "webp dimensions overflow".to_string())?;
    if width == 0 || height == 0 || bgra.len() < expected {
        return Err("invalid webp pixel buffer".to_string());
    }
    let lossless = quality >= 100;
    let params = ExportParams {
        lossless,
        quality: quality.clamp(1, 100) as u8,
        effort: if lossless { 0 } else { 2 },
        optimize_alpha: false,
        metadata_mode: "keep".to_string(),
        ..ExportParams::default()
    };
    encode_webp_libwebp(&bgra[..expected], true, width, height, &params, exif, None)
}

/// How many bytes of pixels may be waiting for compression at once.
const MAX_QUEUED_BYTES: usize = 256 << 20;

const TRANSPARENT: u32 = 0;

fn opaque(bgra: &[u8; 4]) -> u32 {
    u32::from_le_bytes(*bgra) | 0xFF00_0000
}

fn hash(color: u32, bits: u32) -> usize {
    (color.wrapping_mul(0x9E37_79B1) >> (32 - bits)) as usize
}

struct Indexed {
    palette: Vec<u8>,
    indexes: Vec<u8>,
    transparent: Option<u8>,
}

/// Keeps every color as it is; `None` when there are more than 256.
fn index_exactly(px: &[u32]) -> Option<Indexed> {
    const BITS: u32 = 10;
    const EMPTY: u32 = 1;
    let mut keys = [EMPTY; 1 << BITS];
    let mut values = [0u8; 1 << BITS];
    let mut colors: Vec<u32> = Vec::with_capacity(256);
    let mut indexes = vec![0u8; px.len()];
    let (mut last, mut last_index) = (EMPTY, 0);
    for (index, &color) in indexes.iter_mut().zip(px) {
        if color != last {
            let mut at = hash(color, BITS);
            while keys[at] != color && keys[at] != EMPTY {
                at = (at + 1) % keys.len();
            }
            if keys[at] == EMPTY {
                values[at] = u8::try_from(colors.len()).ok()?;
                keys[at] = color;
                colors.push(color);
            }
            (last, last_index) = (color, values[at]);
        }
        *index = last_index;
    }
    let palette = colors.iter().map(|c| c.to_le_bytes()).flat_map(|[b, g, r, _]| [r, g, b]).collect();
    let transparent = colors.iter().position(|&c| c == TRANSPARENT).map(|i| i as u8);
    Some(Indexed { palette, indexes, transparent })
}

/// Reduces the colors to 256, one of them transparent if `px` has transparent pixels.
fn index_reduced(px: &[u32]) -> Result<Indexed, String> {
    const BITS: u32 = 13;
    let srgb = |color: u32| {
        let [b, g, r, _] = color.to_le_bytes();
        Srgb::new(r, g, b)
    };
    let colors: Vec<Srgb<u8>> = px.iter().filter(|&&c| c != TRANSPARENT).map(|&c| srgb(c)).collect();
    let has_transparent = colors.len() < px.len();
    let size = PaletteSize::try_from(256 - has_transparent as u16).unwrap_or(PaletteSize::MAX);
    let palette = WuU8x3::run_slice(&colors, BinnerU8x3::rgb())
        .map_err(|e| format!("gif palette: {e}"))?
        .palette(size);
    let nearest = NearestNeighborColorMap::<_, u8, 3>::new(palette);
    let mut palette: Vec<u8> = nearest.palette().iter().flat_map(|c| [c.red, c.green, c.blue]).collect();
    let transparent = has_transparent.then_some((palette.len() / 3) as u8);
    if has_transparent {
        palette.extend([0; 3]);
    }

    let mut cache = vec![(TRANSPARENT, 0u8); 1 << BITS];
    let indexes = px
        .iter()
        .map(|&color| match transparent {
            Some(index) if color == TRANSPARENT => index,
            _ => {
                let slot = &mut cache[hash(color, BITS)];
                if slot.0 != color {
                    *slot = (color, nearest.palette_index(&srgb(color)));
                }
                slot.1
            }
        })
        .collect();
    Ok(Indexed { palette, indexes, transparent })
}

#[derive(Clone, Debug, PartialEq)]
struct Area {
    x: Range<usize>,
    y: Range<usize>,
}

/// The smallest area holding every pixel whose color differs.
fn changed_area(old: &[[u8; 4]], new: &[[u8; 4]], width: usize) -> Option<Area> {
    let (mut x, mut y) = (width..0, usize::MAX..0);
    for (row, (old, new)) in old.chunks(width).zip(new.chunks(width)).enumerate() {
        if old.as_flattened() == new.as_flattened() {
            continue;
        }
        let differs = |i: &usize| opaque(&old[*i]) != opaque(&new[*i]);
        if let (Some(first), Some(last)) = ((0..width).find(differs), (0..width).rfind(differs)) {
            x = x.start.min(first)..x.end.max(last + 1);
            y = y.start.min(row)..row + 1;
        }
    }
    (!x.is_empty()).then_some(Area { x, y })
}

fn compress(px: &[u32], area: &Area) -> Result<Frame<'static>, String> {
    let indexed = match index_exactly(px) {
        Some(indexed) => indexed,
        None => index_reduced(px)?,
    };
    let mut frame = Frame {
        left: area.x.start as u16,
        top: area.y.start as u16,
        width: area.x.len() as u16,
        height: area.y.len() as u16,
        palette: Some(indexed.palette),
        transparent: indexed.transparent,
        buffer: indexed.indexes.into(),
        ..Frame::default()
    };
    frame.make_lzw_pre_encoded();
    Ok(frame)
}

struct QueuedFrame {
    delay: u16,
    compressed: mpsc::Receiver<Result<Frame<'static>, String>>,
}

struct GifSession {
    width: usize,
    height: usize,
    encoder: gif::Encoder<Vec<u8>>,
    shown: Vec<[u8; 4]>,
    /// Frames in display order; the last one stays here so that its delay can still grow.
    queue: VecDeque<QueuedFrame>,
    max_queued: usize,
}

impl GifSession {
    fn add(&mut self, bgra: &[u8], delay: u16) -> Result<(), String> {
        let expected = self.width * self.height * 4;
        let new = bgra.get(..expected).ok_or("gif frame buffer too short")?.as_chunks::<4>().0;
        if self.shown.is_empty() {
            self.shown = new.to_vec();
            let area = Area { x: 0..self.width, y: 0..self.height };
            return self.enqueue(new.iter().map(opaque).collect(), area, delay);
        }
        let Some(area) = changed_area(&self.shown, new, self.width) else {
            let last = self.queue.back_mut().ok_or("gif has no previous frame")?;
            if let Some(longer) = last.delay.checked_add(delay) {
                last.delay = longer;
                return Ok(());
            }
            return self.enqueue(vec![TRANSPARENT], Area { x: 0..1, y: 0..1 }, delay);
        };
        let mut px = Vec::with_capacity(area.x.len() * area.y.len());
        for y in area.y.clone() {
            let row = y * self.width + area.x.start..y * self.width + area.x.end;
            let (old, new) = (&mut self.shown[row.clone()], &new[row]);
            px.extend(old.iter().zip(new).map(|(old, new)| {
                if opaque(old) == opaque(new) { TRANSPARENT } else { opaque(new) }
            }));
            old.copy_from_slice(new);
        }
        self.enqueue(px, area, delay)
    }

    fn enqueue(&mut self, px: Vec<u32>, area: Area, delay: u16) -> Result<(), String> {
        let (done, compressed) = mpsc::sync_channel(1);
        rayon::spawn(move || {
            // Without an answer the receiver reports the panic, which rayon would turn into an abort.
            if let Ok(frame) = catch_unwind(AssertUnwindSafe(|| compress(&px, &area))) {
                let _ = done.send(frame);
            }
        });
        self.queue.push_back(QueuedFrame { delay, compressed });
        while self.queue.len() > self.max_queued {
            self.write_oldest()?;
        }
        Ok(())
    }

    fn write_oldest(&mut self) -> Result<(), String> {
        let Some(QueuedFrame { delay, compressed }) = self.queue.pop_front() else {
            return Ok(());
        };
        let mut frame = compressed.recv().map_err(|_| "gif frame compression panicked")??;
        frame.delay = delay;
        self.encoder
            .write_lzw_pre_encoded_frame(&frame)
            .map_err(|e| format!("gif write frame failed: {e}"))
    }
}

static NEXT_GIF_ID: AtomicU64 = AtomicU64::new(1);
static GIF_SESSIONS: LazyLock<Mutex<HashMap<u64, Arc<Mutex<GifSession>>>>> = LazyLock::new(Mutex::default);

fn gif_sessions() -> Result<MutexGuard<'static, HashMap<u64, Arc<Mutex<GifSession>>>>, String> {
    GIF_SESSIONS.lock().map_err(|_| "gif mutex poisoned".to_string())
}

fn lock(session: &Mutex<GifSession>) -> Result<MutexGuard<'_, GifSession>, String> {
    session.lock().map_err(|_| "gif session poisoned".to_string())
}

pub fn gif_begin(width: u32, height: u32, repeat_count: u32) -> Result<u64, String> {
    let (Ok(w @ 1..), Ok(h @ 1..)) = (u16::try_from(width), u16::try_from(height)) else {
        return Err("invalid gif dimensions".to_string());
    };
    let mut encoder =
        gif::Encoder::new(Vec::new(), w, h, &[]).map_err(|e| format!("gif encoder init failed: {e}"))?;
    let repeat = match repeat_count {
        0 => gif::Repeat::Infinite,
        n => gif::Repeat::Finite(n.min(u16::MAX as u32) as u16),
    };
    encoder.set_repeat(repeat).map_err(|e| format!("gif repeat failed: {e}"))?;
    let frame_bytes = w as usize * h as usize * 4;
    let session = GifSession {
        width: w as usize,
        height: h as usize,
        encoder,
        shown: Vec::new(),
        queue: VecDeque::new(),
        max_queued: (MAX_QUEUED_BYTES / frame_bytes).min(rayon::current_num_threads() + 1).max(2),
    };
    let id = NEXT_GIF_ID.fetch_add(1, Ordering::Relaxed);
    gif_sessions()?.insert(id, Arc::new(Mutex::new(session)));
    Ok(id)
}

/// Appends an image shown for `delay_cs` hundredths of a second; alpha is ignored.
pub fn gif_add_frame_bgra(handle: u64, bgra: &[u8], delay_cs: u32) -> Result<(), String> {
    let session = gif_sessions()?.get(&handle).cloned().ok_or("invalid gif handle")?;
    lock(&session)?.add(bgra, delay_cs.min(u16::MAX as u32) as u16)
}

pub fn gif_finish(handle: u64) -> Result<Vec<u8>, String> {
    let session = gif_sessions()?.remove(&handle).ok_or("invalid gif handle")?;
    let mut session = lock(&session)?;
    while !session.queue.is_empty() {
        session.write_oldest()?;
    }
    let empty = gif::Encoder::new(Vec::new(), 1, 1, &[]).map_err(|e| format!("gif finalize failed: {e}"))?;
    std::mem::replace(&mut session.encoder, empty)
        .into_inner()
        .map_err(|e| format!("gif finalize failed: {e}"))
}

pub fn gif_abort(handle: u64) -> Result<(), String> {
    gif_sessions()?.remove(&handle);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::anim::{count_gif_frames, decode_frame};

    /// A smooth picture with far more than 256 colors.
    fn picture(width: usize, height: usize, shift: usize) -> Vec<u8> {
        let mut px = Vec::with_capacity(width * height * 4);
        for y in 0..height {
            for x in 0..width {
                let wave = ((x + shift) as f32 / 23.0).sin() * 60.0 + (y as f32 / 17.0).cos() * 60.0;
                px.extend([(x + shift) as u8, (128.0 + wave) as u8, (y * 255 / height) as u8, 255]);
            }
        }
        px
    }

    fn squared_error(a: &[u8], b: &[u8]) -> u64 {
        a.iter().zip(b).map(|(&a, &b)| (a as i64 - b as i64).pow(2) as u64).sum()
    }

    fn encode(width: u32, height: u32, frames: &[(&[u8], u32)]) -> Vec<u8> {
        let handle = gif_begin(width, height, 0).unwrap();
        for (px, delay) in frames {
            gif_add_frame_bgra(handle, px, *delay).unwrap();
        }
        gif_finish(handle).unwrap()
    }

    #[test]
    fn frames_of_few_colors_survive_exactly_and_repeats_only_last_longer() {
        let (w, h) = (40, 30);
        let first: Vec<u8> = (0..w * h).flat_map(|i| [i as u8 / 5, 7, 200, 255]).collect();
        let mut second = first.clone();
        second[(12 * w + 9) * 4..][..4].copy_from_slice(&[1, 2, 3, 255]);
        second[(20 * w + 30) * 4..][..4].copy_from_slice(&[4, 5, 6, 255]);
        let mut other_alpha = second.clone();
        other_alpha.iter_mut().skip(3).step_by(4).for_each(|a| *a = 9);
        let frames = [(&first[..], 5), (&second, 8), (&second, 3), (&other_alpha, 2), (&first, 65535), (&first, 1)];
        let gif = encode(w as u32, h as u32, &frames);

        assert_eq!(count_gif_frames(&gif).unwrap(), 4);
        for (i, want) in [&first, &second, &first, &first].into_iter().enumerate() {
            assert_eq!(&decode_frame(&gif, i as u32).unwrap().2, want, "frame {i}");
        }
        let mut dec = gif::DecodeOptions::new().read_info(&gif[..]).unwrap();
        let mut seen = Vec::new();
        while let Some(f) = dec.read_next_frame().unwrap() {
            seen.push((f.left, f.top, f.width, f.height, f.delay));
        }
        assert_eq!(seen, [(0, 0, 40, 30, 5), (9, 12, 22, 9, 13), (9, 12, 22, 9, 65535), (0, 0, 1, 1, 1)]);
    }

    #[test]
    fn many_colors_are_reduced_at_least_as_well_as_the_gif_crate_does() {
        let (w, h) = (320, 200);
        let frames = [picture(w, h, 0), picture(w, h, 40)];
        let gif = encode(w as u32, h as u32, &[(&frames[0], 5), (&frames[1], 5)]);
        for (i, want) in frames.iter().enumerate() {
            let mut rgba = want.clone();
            rgba.chunks_exact_mut(4).for_each(|p| p.swap(0, 2));
            let mut reference = Vec::new();
            let mut enc = gif::Encoder::new(&mut reference, w as u16, h as u16, &[]).unwrap();
            enc.write_frame(&Frame::from_rgba_speed(w as u16, h as u16, &mut rgba, 10)).unwrap();
            drop(enc);
            let ours = squared_error(&decode_frame(&gif, i as u32).unwrap().2, want);
            let theirs = squared_error(&decode_frame(&reference, 0).unwrap().2, want);
            assert!(ours <= theirs, "frame {i}: {ours} against {theirs}");
        }
    }

    #[test]
    fn frames_queue_beyond_the_limit_in_order() {
        let frames: Vec<Vec<u8>> = (0..60).map(|i| [i * 4, 0, 255 - i, 255].repeat(6)).collect();
        let gif = encode(3, 2, &frames.iter().map(|f| (&f[..], 2)).collect::<Vec<_>>());
        for (i, want) in frames.iter().enumerate() {
            assert_eq!(&decode_frame(&gif, i as u32).unwrap().2, want);
        }
    }

    #[test]
    fn bad_input_is_refused() {
        assert!(gif_begin(0, 5, 0).is_err() && gif_begin(5, 65536, 0).is_err());
        let handle = gif_begin(2, 2, 0).unwrap();
        assert!(gif_add_frame_bgra(handle, &[0; 15], 5).is_err());
        gif_abort(handle).unwrap();
        assert!(gif_add_frame_bgra(handle, &[0; 16], 5).is_err() && gif_finish(handle).is_err());
        assert!(encode_webp_bgra(&[0; 15], 2, 2, 80, None).is_err());
    }
}
