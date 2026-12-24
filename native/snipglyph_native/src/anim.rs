//! Streaming decoders for animated images, composited frame by frame into premultiplied BGRA.

use std::collections::HashMap;
use std::io::Cursor;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, LazyLock, Mutex};

use serde::Serialize;

use crate::imgcodec::{DetectedFormat, check_size, png_to_premul_bgra, render_jxl_frame_bgra, sniff_format};
use crate::pixels;

const MAX_GIF_FRAMES: u32 = 1 << 16;

#[derive(Debug, Clone, Serialize)]
pub struct AnimInfoJson {
    pub width: u32,
    pub height: u32,
    pub frame_count: u32,
    pub loop_count: u32,
    pub format: String,
}

#[derive(Clone, Copy, Default)]
struct Rect {
    x0: usize,
    y0: usize,
    x1: usize,
    y1: usize,
}

/// What happens to a frame's area before the next frame is drawn.
#[derive(Clone, Copy, PartialEq)]
enum Dispose {
    Keep,
    Clear,
    Restore,
}

struct Canvas {
    px: Vec<u8>,
    width: usize,
    height: usize,
    last: (Dispose, Rect),
    /// The pixels `last` covered, when it asked for them back.
    saved: Vec<u8>,
}

impl Canvas {
    fn new(width: u32, height: u32) -> Self {
        let (width, height) = (width as usize, height as usize);
        Self {
            px: vec![0; width * height * 4],
            width,
            height,
            last: (Dispose::Keep, Rect::default()),
            saved: Vec::new(),
        }
    }

    fn reset(&mut self) {
        self.px.fill(0);
        self.last = (Dispose::Keep, Rect::default());
    }

    fn rows(&mut self, r: Rect) -> impl Iterator<Item = &mut [u8]> {
        self.px
            .chunks_exact_mut(self.width * 4)
            .take(r.y1)
            .skip(r.y0)
            .map(move |row| &mut row[r.x0 * 4..r.x1 * 4])
    }

    /// Disposes of the last frame and returns the part of the canvas the next one covers.
    fn begin_frame(&mut self, x: usize, y: usize, w: usize, h: usize, dispose: Dispose) -> Rect {
        let (undo, area) = self.last;
        match undo {
            Dispose::Keep => {}
            Dispose::Clear => self.rows(area).for_each(|row| row.fill(0)),
            Dispose::Restore => {
                let saved = std::mem::take(&mut self.saved);
                let row_len = (area.x1 - area.x0) * 4;
                if row_len > 0 {
                    self.rows(area).zip(saved.chunks_exact(row_len)).for_each(|(row, old)| row.copy_from_slice(old));
                }
                self.saved = saved;
            }
        }
        let rect = Rect {
            x0: x.min(self.width),
            y0: y.min(self.height),
            x1: (x + w).min(self.width),
            y1: (y + h).min(self.height),
        };
        if dispose == Dispose::Restore {
            let mut saved = std::mem::take(&mut self.saved);
            saved.clear();
            self.rows(rect).for_each(|row| saved.extend_from_slice(row));
            self.saved = saved;
        }
        self.last = (dispose, rect);
        rect
    }
}

type Palette = [[u8; 4]; 256];

fn bgra_palette(rgb: &[u8]) -> Palette {
    let mut out = [[0; 4]; 256];
    for (slot, &[r, g, b]) in out.iter_mut().zip(rgb.as_chunks::<3>().0) {
        *slot = [b, g, r, 255];
    }
    out
}

struct GifAnim {
    data: Arc<[u8]>,
    dec: gif::Decoder<Cursor<Arc<[u8]>>>,
    global: Palette,
    canvas: Canvas,
}

fn gif_decoder(data: &Arc<[u8]>) -> Result<gif::Decoder<Cursor<Arc<[u8]>>>, String> {
    gif::DecodeOptions::new()
        .read_info(Cursor::new(data.clone()))
        .map_err(|e| format!("gif open: {e}"))
}

/// Counts frames without decompressing them.
pub fn count_gif_frames(data: &[u8]) -> Result<u32, String> {
    let mut opts = gif::DecodeOptions::new();
    opts.skip_frame_decoding(true);
    let mut dec = opts.read_info(data).map_err(|e| format!("gif header: {e}"))?;
    let mut count = 0;
    while count < MAX_GIF_FRAMES && matches!(dec.next_frame_info(), Ok(Some(_))) {
        count += 1;
    }
    Ok(count)
}

impl GifAnim {
    fn open(data: Arc<[u8]>) -> Result<Self, String> {
        let dec = gif_decoder(&data)?;
        let (w, h) = (dec.width() as u32, dec.height() as u32);
        check_size("gif", w, h)?;
        let global = bgra_palette(dec.global_palette().unwrap_or_default());
        Ok(Self { data, dec, global, canvas: Canvas::new(w, h) })
    }

    fn rewind(&mut self) -> Result<(), String> {
        self.dec = gif_decoder(&self.data)?;
        self.canvas.reset();
        Ok(())
    }

    fn draw(&mut self) -> Result<u32, String> {
        let frame = self
            .dec
            .read_next_frame()
            .map_err(|e| format!("gif frame: {e}"))?
            .ok_or("gif has no more frames")?;
        let mut palette = frame.palette.as_deref().map_or(self.global, bgra_palette);
        if let Some(t) = frame.transparent {
            palette[t as usize] = [0; 4];
        }
        let dispose = match frame.dispose {
            gif::DisposalMethod::Background => Dispose::Clear,
            gif::DisposalMethod::Previous => Dispose::Restore,
            _ => Dispose::Keep,
        };
        let (w, h) = (frame.width as usize, frame.height as usize);
        let area = self.canvas.begin_frame(frame.left as usize, frame.top as usize, w, h, dispose);
        if w > 0 {
            for (row, src) in self.canvas.rows(area).zip(frame.buffer.chunks_exact(w)) {
                for (px, &index) in row.as_chunks_mut::<4>().0.iter_mut().zip(src) {
                    let color = palette[index as usize];
                    if color[3] != 0 {
                        *px = color;
                    }
                }
            }
        }
        // Browsers play frames shorter than 20 ms at 100 ms.
        let delay = frame.delay as u32 * 10;
        Ok(if delay < 20 { 100 } else { delay })
    }
}

struct ApngAnim {
    data: Arc<[u8]>,
    reader: png::Reader<Cursor<Arc<[u8]>>>,
    canvas: Canvas,
    frame: Vec<u8>,
}

fn apng_reader(data: &Arc<[u8]>, frame: &mut Vec<u8>) -> Result<png::Reader<Cursor<Arc<[u8]>>>, String> {
    let mut dec = png::Decoder::new(Cursor::new(data.clone()));
    dec.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    let mut reader = dec.read_info().map_err(|e| format!("apng open: {e}"))?;
    let info = reader.info();
    check_size("apng", info.width, info.height)?;
    // A default image without a frame control of its own is not part of the animation.
    let skip_default = info.animation_control.is_some() && info.frame_control.is_none();
    frame.resize(reader.output_buffer_size().ok_or("apng buffer overflow")?, 0);
    if skip_default {
        reader.next_frame(frame).map_err(|e| format!("apng default image: {e}"))?;
    }
    Ok(reader)
}

impl ApngAnim {
    fn open(data: Arc<[u8]>) -> Result<Self, String> {
        let mut frame = Vec::new();
        let reader = apng_reader(&data, &mut frame)?;
        let canvas = Canvas::new(reader.info().width, reader.info().height);
        Ok(Self { data, reader, canvas, frame })
    }

    fn rewind(&mut self) -> Result<(), String> {
        self.reader = apng_reader(&self.data, &mut self.frame)?;
        self.canvas.reset();
        Ok(())
    }

    fn draw(&mut self) -> Result<u32, String> {
        let out = self.reader.next_frame(&mut self.frame).map_err(|e| format!("apng frame: {e}"))?;
        let control = self.reader.info().frame_control().copied().unwrap_or(png::FrameControl {
            width: out.width,
            height: out.height,
            delay_num: 1,
            delay_den: 10,
            ..Default::default()
        });
        let (bgra, _) = png_to_premul_bgra(out.color_type, &self.frame[..out.buffer_size()])?;
        let dispose = match control.dispose_op {
            png::DisposeOp::None => Dispose::Keep,
            png::DisposeOp::Background => Dispose::Clear,
            png::DisposeOp::Previous => Dispose::Restore,
        };
        let (w, h) = (out.width as usize, out.height as usize);
        let area = self.canvas.begin_frame(control.x_offset as usize, control.y_offset as usize, w, h, dispose);
        for (row, src) in self.canvas.rows(area).zip(bgra.chunks_exact(w * 4)) {
            let src = &src[..row.len()];
            match control.blend_op {
                png::BlendOp::Source => row.copy_from_slice(src),
                png::BlendOp::Over => pixels::blend_over(row, src),
            }
        }
        let den = if control.delay_den == 0 { 100 } else { control.delay_den as u32 };
        Ok((control.delay_num as u32 * 1000 / den).max(16))
    }
}

struct JxlAnim {
    img: jxl_oxide::JxlImage,
    frame: Vec<u8>,
}

fn webp_animation(data: Arc<[u8]>) -> Result<image_webp::Animation, String> {
    let anim = image_webp::Animation::open_bgra(data).map_err(|e| format!("webp open: {e}"))?;
    let (w, h) = anim.dimensions();
    check_size("webp", w, h)?;
    Ok(anim)
}

enum Backend {
    Gif(GifAnim),
    WebP(image_webp::Animation),
    Apng(ApngAnim),
    Jxl(JxlAnim),
}

impl Backend {
    fn rewind(&mut self) -> Result<(), String> {
        match self {
            Self::Gif(a) => a.rewind(),
            Self::WebP(a) => {
                a.rewind();
                Ok(())
            }
            Self::Apng(a) => a.rewind(),
            Self::Jxl(_) => Ok(()),
        }
    }

    /// Draws the next frame, which is number `index`, and returns its duration in milliseconds.
    fn draw(&mut self, index: u32) -> Result<u32, String> {
        match self {
            Self::Gif(a) => a.draw(),
            Self::WebP(a) => {
                let delay = a.next_frame().map_err(|e| format!("webp frame: {e}"))?;
                Ok(if delay < 10 { 100 } else { delay })
            }
            Self::Apng(a) => a.draw(),
            Self::Jxl(a) => {
                let (_, _, bgra, _, delay) = render_jxl_frame_bgra(&a.img, index as usize)?;
                a.frame = bgra;
                Ok(delay)
            }
        }
    }

    fn pixels(&mut self) -> Vec<u8> {
        match self {
            Self::Gif(a) => a.canvas.px.clone(),
            Self::WebP(a) => a.canvas().to_vec(),
            Self::Apng(a) => a.canvas.px.clone(),
            Self::Jxl(a) => std::mem::take(&mut a.frame),
        }
    }
}

struct AnimSession {
    width: u32,
    height: u32,
    frame_count: u32,
    loop_count: u32,
    next: u32,
    backend: Backend,
}

impl AnimSession {
    fn open(data: &[u8]) -> Result<Self, String> {
        let shared = || Arc::<[u8]>::from(data);
        let (width, height, frame_count, loop_count, backend) = match sniff_format(data) {
            DetectedFormat::Gif => {
                let anim = GifAnim::open(shared())?;
                (anim.dec.width() as u32, anim.dec.height() as u32, count_gif_frames(data)?, 0, Backend::Gif(anim))
            }
            DetectedFormat::WebP => {
                let anim = webp_animation(shared())?;
                let (w, h) = anim.dimensions();
                (w, h, anim.num_frames(), anim.loop_count(), Backend::WebP(anim))
            }
            DetectedFormat::Apng => {
                let anim = ApngAnim::open(shared())?;
                let info = anim.reader.info();
                let (frames, loops) = info.animation_control.map_or((1, 0), |c| (c.num_frames, c.num_plays));
                (info.width, info.height, frames, loops, Backend::Apng(anim))
            }
            DetectedFormat::Jxl => {
                let img = jxl_oxide::JxlImage::builder()
                    .read(Cursor::new(data))
                    .map_err(|e| format!("jxl anim open: {e}"))?;
                let loops = img.image_header().metadata.animation.as_ref().map_or(0, |a| a.num_loops);
                let frames = img.num_loaded_keyframes() as u32;
                (img.width(), img.height(), frames, loops, Backend::Jxl(JxlAnim { img, frame: Vec::new() }))
            }
            other => return Err(format!("format {} does not support streaming animation", other.label())),
        };
        Ok(Self { width, height, frame_count: frame_count.max(1), loop_count, next: 0, backend })
    }

    fn rewind(&mut self) -> Result<(), String> {
        self.next = 0;
        self.backend.rewind()
    }

    /// Draws one frame, starting over after the last one or one that cannot be decoded.
    fn advance(&mut self) -> Result<u32, String> {
        if self.next >= self.frame_count {
            self.rewind()?;
        }
        let delay = match self.backend.draw(self.next) {
            Err(_) if self.next > 0 => {
                self.rewind()?;
                self.backend.draw(0)?
            }
            result => result?,
        };
        self.next += 1;
        Ok(delay)
    }

    fn seek(&mut self, target: u32) -> Result<u32, String> {
        let target = target % self.frame_count;
        if matches!(self.backend, Backend::Jxl(_)) {
            self.next = target;
        } else if target < self.next {
            self.rewind()?;
        }
        let mut delay = 0;
        for _ in self.next..=target {
            delay = self.advance()?;
        }
        Ok(delay)
    }

    fn output(&mut self, delay: u32) -> AnimFrame {
        (self.width, self.height, delay, self.next - 1, self.backend.pixels())
    }
}

/// Width, height, duration in milliseconds, frame index and premultiplied BGRA.
type AnimFrame = (u32, u32, u32, u32, Vec<u8>);

static NEXT_ID: AtomicU64 = AtomicU64::new(1);
static SESSIONS: LazyLock<Mutex<HashMap<u64, Arc<Mutex<AnimSession>>>>> = LazyLock::new(Default::default);

fn with_session<T>(handle: u64, f: impl FnOnce(&mut AnimSession) -> Result<T, String>) -> Result<T, String> {
    let session = SESSIONS.lock().unwrap().get(&handle).cloned().ok_or("invalid anim handle")?;
    let mut session = session.lock().map_err(|_| "animation decoder crashed")?;
    f(&mut session)
}

pub fn anim_open(data: &[u8]) -> Result<(u64, AnimInfoJson), String> {
    let session = AnimSession::open(data)?;
    let info = AnimInfoJson {
        width: session.width,
        height: session.height,
        frame_count: session.frame_count,
        loop_count: session.loop_count,
        format: sniff_format(data).label().to_string(),
    };
    let id = NEXT_ID.fetch_add(1, Ordering::Relaxed);
    SESSIONS.lock().unwrap().insert(id, Arc::new(Mutex::new(session)));
    Ok((id, info))
}

pub fn anim_next_frame(handle: u64) -> Result<AnimFrame, String> {
    with_session(handle, |s| {
        let delay = s.advance()?;
        Ok(s.output(delay))
    })
}

pub fn anim_seek(handle: u64, target: u32) -> Result<AnimFrame, String> {
    with_session(handle, |s| {
        let delay = s.seek(target)?;
        Ok(s.output(delay))
    })
}

pub fn anim_close(handle: u64) -> Result<(), String> {
    SESSIONS.lock().unwrap().remove(&handle);
    Ok(())
}

/// Decodes one frame, or the last one if there are fewer, of a GIF or animated WebP.
pub fn decode_frame(data: &[u8], index: u32) -> Result<(u32, u32, Vec<u8>), String> {
    let data = Arc::<[u8]>::from(data);
    let (w, h, mut backend) = if sniff_format(&data) == DetectedFormat::WebP {
        let anim = webp_animation(data)?;
        let (w, h) = anim.dimensions();
        (w, h, Backend::WebP(anim))
    } else {
        let anim = GifAnim::open(data)?;
        (anim.dec.width() as u32, anim.dec.height() as u32, Backend::Gif(anim))
    };
    backend.draw(0)?;
    for i in 1..=index {
        if backend.draw(i).is_err() {
            break;
        }
    }
    Ok((w, h, backend.pixels()))
}

#[cfg(test)]
mod tests {
    use super::*;

    const RED: [u8; 4] = [0, 0, 255, 255];
    const GREEN: [u8; 4] = [0, 255, 0, 255];
    const CLEAR: [u8; 4] = [0; 4];

    fn all_frames(data: &[u8]) -> Vec<(u32, Vec<[u8; 4]>)> {
        let (id, info) = anim_open(data).unwrap();
        let frames = (0..info.frame_count)
            .map(|i| {
                let (w, h, delay, index, px) = anim_next_frame(id).unwrap();
                assert_eq!((w, h, index), (info.width, info.height, i));
                (delay, px.as_chunks::<4>().0.to_vec())
            })
            .collect::<Vec<_>>();
        for (i, (_, want)) in frames.iter().enumerate().rev() {
            let (_, _, _, index, px) = anim_seek(id, i as u32).unwrap();
            assert_eq!(index, i as u32);
            assert_eq!(px.as_chunks::<4>().0, want);
        }
        anim_close(id).unwrap();
        frames
    }

    #[test]
    fn gif_frames_honor_disposal_and_transparency() {
        let mut out = Vec::new();
        let palette = [255, 0, 0, 0, 255, 0];
        let mut enc = gif::Encoder::new(&mut out, 2, 1, &palette).unwrap();
        let mut frame = |pixels: &[u8], left: u16, dispose, delay| {
            let mut f = gif::Frame::from_indexed_pixels(pixels.len() as u16, 1, pixels, Some(2));
            (f.left, f.dispose, f.delay) = (left, dispose, delay);
            enc.write_frame(&f).unwrap();
        };
        frame(&[0, 0], 0, gif::DisposalMethod::Keep, 5);
        frame(&[1], 1, gif::DisposalMethod::Previous, 1);
        frame(&[2, 1], 0, gif::DisposalMethod::Background, 7);
        frame(&[1], 0, gif::DisposalMethod::Keep, 7);
        drop(enc);
        assert_eq!(count_gif_frames(&out).unwrap(), 4);
        assert_eq!(
            all_frames(&out),
            [
                (50, vec![RED, RED]),
                (100, vec![RED, GREEN]),
                (70, vec![RED, GREEN]),
                (70, vec![GREEN, CLEAR]),
            ]
        );
        assert_eq!(decode_frame(&out, 99).unwrap(), (2, 1, [GREEN, CLEAR].concat()));
    }

    #[test]
    fn apng_frames_use_their_own_control_and_skip_the_default_image() {
        for with_default in [false, true] {
            let mut out = Vec::new();
            let mut enc = png::Encoder::new(&mut out, 2, 1);
            enc.set_color(png::ColorType::Rgba);
            enc.set_animated(3, 0).unwrap();
            enc.set_sep_def_img(with_default).unwrap();
            enc.set_frame_delay(1, 20).unwrap();
            let mut w = enc.write_header().unwrap();
            if with_default {
                w.write_image_data(&[9; 8]).unwrap();
            }
            w.write_image_data(&[255, 0, 0, 255, 255, 0, 0, 255]).unwrap();
            w.set_frame_dimension(1, 1).unwrap();
            w.set_frame_position(1, 0).unwrap();
            w.set_dispose_op(png::DisposeOp::Background).unwrap();
            w.set_blend_op(png::BlendOp::Over).unwrap();
            w.write_image_data(&[0, 255, 0, 128]).unwrap();
            w.set_frame_position(0, 0).unwrap();
            w.set_frame_delay(3, 10).unwrap();
            w.set_dispose_op(png::DisposeOp::None).unwrap();
            w.write_image_data(&[0, 255, 0, 255]).unwrap();
            w.finish().unwrap();
            assert_eq!(
                all_frames(&out),
                [(50, vec![RED, RED]), (50, vec![RED, [0, 128, 127, 255]]), (300, vec![GREEN, CLEAR])]
            );
        }
    }
}
