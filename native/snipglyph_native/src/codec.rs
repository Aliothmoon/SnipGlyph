use image_webp::{ColorType, EncoderParams, WebPEncoder};
use std::collections::HashMap;
use std::sync::{
    LazyLock, Mutex,
    atomic::{AtomicU64, Ordering},
};

struct GifSession {
    width: u16,
    height: u16,
    encoder: gif::Encoder<Vec<u8>>,
    prev_bgra: Option<Vec<u8>>,
    pending_frame: Option<gif::Frame<'static>>,
}

static NEXT_GIF_ID: AtomicU64 = AtomicU64::new(1);
static GIF_SESSIONS: LazyLock<Mutex<HashMap<u64, GifSession>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

/// Encodes BGRA8888 (straight or premultiplied) pixels into WebP.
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

    let src = &bgra[..expected];
    let has_alpha = src.chunks_exact(4).any(|px| px[3] != 255);

    let mut out = Vec::new();
    let mut enc = WebPEncoder::new(&mut out);
    let mut params = EncoderParams::default();
    if quality < 100 {
        params.use_lossy = true;
        params.lossy_quality = quality.clamp(1, 99) as u8;
    } else {
        params.use_lossy = false;
    }
    enc.set_params(params);
    if let Some(exif_bytes) = exif && !exif_bytes.is_empty() {
        enc.set_exif_metadata(exif_bytes.to_vec());
    }

    if has_alpha {
        let mut rgba = vec![0u8; expected];
        for (dst, px) in rgba.chunks_exact_mut(4).zip(src.chunks_exact(4)) {
            dst[0] = px[2];
            dst[1] = px[1];
            dst[2] = px[0];
            dst[3] = px[3];
        }
        enc.encode(&rgba, width, height, ColorType::Rgba8)
            .map_err(|e| format!("webp encode error: {e}"))?;
    } else {
        let mut rgb = vec![0u8; (width as usize) * (height as usize) * 3];
        for (dst, px) in rgb.chunks_exact_mut(3).zip(src.chunks_exact(4)) {
            dst[0] = px[2];
            dst[1] = px[1];
            dst[2] = px[0];
        }
        enc.encode(&rgb, width, height, ColorType::Rgb8)
            .map_err(|e| format!("webp encode error: {e}"))?;
    }
    Ok(out)
}

pub fn gif_begin(width: u32, height: u32, repeat_count: u32) -> Result<u64, String> {
    if width == 0 || height == 0 || width > u16::MAX as u32 || height > u16::MAX as u32 {
        return Err("invalid gif dimensions".to_string());
    }
    let w = width as u16;
    let h = height as u16;
    let mut encoder = gif::Encoder::new(Vec::new(), w, h, &[])
        .map_err(|e| format!("gif encoder init failed: {e}"))?;
    let rep = if repeat_count == 0 {
        gif::Repeat::Infinite
    } else {
        gif::Repeat::Finite(repeat_count.min(u16::MAX as u32) as u16)
    };
    encoder
        .set_repeat(rep)
        .map_err(|e| format!("gif repeat failed: {e}"))?;
    let id = NEXT_GIF_ID.fetch_add(1, Ordering::Relaxed);
    GIF_SESSIONS
        .lock()
        .map_err(|_| "gif mutex poisoned".to_string())?
        .insert(
            id,
            GifSession {
                width: w,
                height: h,
                encoder,
                prev_bgra: None,
                pending_frame: None,
            },
        );
    Ok(id)
}

/// Ensures NeuQuant 4D quantization never maps transparent pixels (`alpha == 0`) to an
/// opaque palette slot or maps opaque pixels (`alpha != 0`) to `frame.transparent`.
fn enforce_gif_transparency(frame: &mut gif::Frame<'static>, rgba: &[u8]) {
    let t_idx = match frame.transparent {
        Some(idx) => idx,
        None => {
            frame.transparent = Some(255);
            255
        }
    };

    let mut alt_cache: Option<u8> = None;
    let pal_snapshot = frame.palette.clone();
    let buf = frame.buffer.to_mut();

    for (slot, px) in buf.iter_mut().zip(rgba.chunks_exact(4)) {
        if px[3] == 0 {
            *slot = t_idx;
        } else if *slot == t_idx {
            let replacement = if let Some(alt) = alt_cache {
                alt
            } else if let Some(ref pal) = pal_snapshot {
                let entries = pal.len() / 3;
                if entries <= 1 {
                    let mut grown = pal.clone();
                    grown.extend_from_slice(&[px[0], px[1], px[2]]);
                    frame.palette = Some(grown);
                    alt_cache = Some(1);
                    1
                } else {
                    let mut best_idx = if t_idx == 0 { 1u8 } else { 0u8 };
                    let mut best_dist = u32::MAX;
                    for idx in 0..entries {
                        if idx as u8 == t_idx {
                            continue;
                        }
                        let dr = (pal[idx * 3] as i32) - (px[0] as i32);
                        let dg = (pal[idx * 3 + 1] as i32) - (px[1] as i32);
                        let db = (pal[idx * 3 + 2] as i32) - (px[2] as i32);
                        let dist = (dr * dr + dg * dg + db * db) as u32;
                        if dist < best_dist {
                            best_dist = dist;
                            best_idx = idx as u8;
                        }
                    }
                    alt_cache = Some(best_idx);
                    best_idx
                }
            } else {
                if t_idx == 0 { 1 } else { 0 }
            };
            *slot = replacement;
        }
    }
}

pub fn gif_add_frame_bgra(
    handle: u64,
    bgra: &[u8],
    delay_cs: u32,
    speed: u32,
) -> Result<(), String> {
    let delay = delay_cs.min(u16::MAX as u32) as u16;
    let spd = (speed as i32).clamp(1, 30);

    let (w, h, prev_opt, mut old_pending) = {
        let mut guard = GIF_SESSIONS
            .lock()
            .map_err(|_| "gif mutex poisoned".to_string())?;
        let sess = guard
            .get_mut(&handle)
            .ok_or_else(|| "invalid gif handle".to_string())?;
        let expected = (sess.width as usize) * (sess.height as usize) * 4;
        if bgra.len() < expected {
            return Err("gif frame buffer too short".to_string());
        }
        let src = &bgra[..expected];
        // Fast zero-allocation path: exact byte match with previous frame merges delay directly.
        if let (Some(prev), Some(pf)) = (sess.prev_bgra.as_ref(), sess.pending_frame.as_mut())
            && src == prev.as_slice()
            && (pf.delay as u32) + (delay as u32) <= (u16::MAX as u32)
        {
            pf.delay += delay;
            return Ok(());
        }
        (
            sess.width,
            sess.height,
            sess.prev_bgra.take(),
            sess.pending_frame.take(),
        )
    };

    let expected = (w as usize) * (h as usize) * 4;
    let src = &bgra[..expected];

    let (flush_first, next_pending, next_prev) = match prev_opt {
        None => {
            // Keyframe 0: full opaque canvas.
            let mut rgba = vec![0u8; expected];
            for (dst, px) in rgba.chunks_exact_mut(4).zip(src.chunks_exact(4)) {
                dst[0] = px[2];
                dst[1] = px[1];
                dst[2] = px[0];
                dst[3] = 255;
            }
            let mut f = gif::Frame::from_rgba_speed(w, h, &mut rgba, spd);
            f.delay = delay;
            f.dispose = gif::DisposalMethod::Keep;
            (old_pending.take(), f, src.to_vec())
        }
        Some(mut prev) => {
            let wu = w as usize;
            let hu = h as usize;
            let mut min_x = wu;
            let mut min_y = hu;
            let mut max_x = 0usize;
            let mut max_y = 0usize;

            for y in 0..hu {
                let row_off = y * wu * 4;
                let src_row = &src[row_off..row_off + wu * 4];
                let prv_row = &prev[row_off..row_off + wu * 4];
                if src_row == prv_row {
                    continue;
                }
                for x in 0..wu {
                    let i = x * 4;
                    if src_row[i] != prv_row[i]
                        || src_row[i + 1] != prv_row[i + 1]
                        || src_row[i + 2] != prv_row[i + 2]
                    {
                        if x < min_x {
                            min_x = x;
                        }
                        if x > max_x {
                            max_x = x;
                        }
                        if y < min_y {
                            min_y = y;
                        }
                        if y > max_y {
                            max_y = y;
                        }
                    }
                }
            }

            if min_x > max_x || min_y > max_y {
                // RGB unchanged (only alpha differed or delay overflowed u16::MAX).
                if let Some(mut pf) = old_pending.take() {
                    if (pf.delay as u32) + (delay as u32) <= (u16::MAX as u32) {
                        pf.delay += delay;
                        (None, pf, prev)
                    } else {
                        let mut tiny = [0u8, 0u8, 0u8, 0u8];
                        let mut keep = gif::Frame::from_rgba_speed(1, 1, &mut tiny, 30);
                        keep.delay = delay;
                        keep.dispose = gif::DisposalMethod::Keep;
                        (Some(pf), keep, prev)
                    }
                } else {
                    let mut tiny = [0u8, 0u8, 0u8, 0u8];
                    let mut keep = gif::Frame::from_rgba_speed(1, 1, &mut tiny, 30);
                    keep.delay = delay;
                    keep.dispose = gif::DisposalMethod::Keep;
                    (None, keep, prev)
                }
            } else {
                let sub_w = (max_x - min_x + 1) as u16;
                let sub_h = (max_y - min_y + 1) as u16;
                let mut sub_rgba = vec![0u8; (sub_w as usize) * (sub_h as usize) * 4];
                let mut has_transparent = false;
                for sy in 0..(sub_h as usize) {
                    let y = min_y + sy;
                    let row_off = y * wu * 4;
                    let dst_row_off = sy * (sub_w as usize) * 4;
                    for sx in 0..(sub_w as usize) {
                        let x = min_x + sx;
                        let si = row_off + x * 4;
                        let di = dst_row_off + sx * 4;
                        if src[si] != prev[si]
                            || src[si + 1] != prev[si + 1]
                            || src[si + 2] != prev[si + 2]
                        {
                            sub_rgba[di] = src[si + 2];
                            sub_rgba[di + 1] = src[si + 1];
                            sub_rgba[di + 2] = src[si];
                            sub_rgba[di + 3] = 255;
                            prev[si..si + 4].copy_from_slice(&src[si..si + 4]);
                        } else {
                            has_transparent = true;
                        }
                    }
                }
                let mut f = gif::Frame::from_rgba_speed(sub_w, sub_h, &mut sub_rgba, spd);
                if has_transparent {
                    enforce_gif_transparency(&mut f, &sub_rgba);
                }
                f.left = min_x as u16;
                f.top = min_y as u16;
                f.delay = delay;
                f.dispose = gif::DisposalMethod::Keep;
                (old_pending.take(), f, prev)
            }
        }
    };

    let mut guard = GIF_SESSIONS
        .lock()
        .map_err(|_| "gif mutex poisoned".to_string())?;
    let sess = guard
        .get_mut(&handle)
        .ok_or_else(|| "invalid gif handle".to_string())?;
    if let Some(pf) = flush_first {
        sess.encoder
            .write_frame(&pf)
            .map_err(|e| format!("gif write_frame failed: {e}"))?;
    }
    sess.pending_frame = Some(next_pending);
    sess.prev_bgra = Some(next_prev);
    Ok(())
}

pub fn gif_finish(handle: u64) -> Result<Vec<u8>, String> {
    let mut sess = GIF_SESSIONS
        .lock()
        .map_err(|_| "gif mutex poisoned".to_string())?
        .remove(&handle)
        .ok_or_else(|| "invalid gif handle".to_string())?;
    if let Some(pf) = sess.pending_frame.take() {
        sess.encoder
            .write_frame(&pf)
            .map_err(|e| format!("gif write_frame failed: {e}"))?;
    }
    sess.encoder
        .into_inner()
        .map_err(|e| format!("gif finalize failed: {e}"))
}

pub fn gif_abort(handle: u64) -> Result<(), String> {
    let _ = GIF_SESSIONS
        .lock()
        .map_err(|_| "gif mutex poisoned".to_string())?
        .remove(&handle);
    Ok(())
}
