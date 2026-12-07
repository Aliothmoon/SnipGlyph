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

    let mut has_alpha = false;
    let mut rgba = Vec::with_capacity(expected);
    for px in bgra[..expected].chunks_exact(4) {
        let a = px[3];
        if a != 255 {
            has_alpha = true;
        }
        rgba.push(px[2]);
        rgba.push(px[1]);
        rgba.push(px[0]);
        rgba.push(a);
    }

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
        enc.encode(&rgba, width, height, ColorType::Rgba8)
            .map_err(|e| format!("webp encode error: {e}"))?;
    } else {
        let mut rgb = Vec::with_capacity((width as usize) * (height as usize) * 3);
        for px in rgba.chunks_exact(4) {
            rgb.push(px[0]);
            rgb.push(px[1]);
            rgb.push(px[2]);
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
            },
        );
    Ok(id)
}

pub fn gif_add_frame_bgra(
    handle: u64,
    bgra: &[u8],
    delay_cs: u32,
    speed: u32,
) -> Result<(), String> {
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
    let mut rgba = Vec::with_capacity(expected);
    for px in bgra[..expected].chunks_exact(4) {
        rgba.push(px[2]);
        rgba.push(px[1]);
        rgba.push(px[0]);
        rgba.push(px[3]);
    }
    let spd = (speed as i32).clamp(1, 30);
    let mut frame = gif::Frame::from_rgba_speed(sess.width, sess.height, &mut rgba, spd);
    frame.delay = delay_cs.min(u16::MAX as u32) as u16;
    sess.encoder
        .write_frame(&frame)
        .map_err(|e| format!("gif write_frame failed: {e}"))
}

pub fn gif_finish(handle: u64) -> Result<Vec<u8>, String> {
    let sess = GIF_SESSIONS
        .lock()
        .map_err(|_| "gif mutex poisoned".to_string())?
        .remove(&handle)
        .ok_or_else(|| "invalid gif handle".to_string())?;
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
