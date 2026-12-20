//! OCR benchmark engine: PP-OCR detection + recognition on a choice of
//! inference runtimes behind one C ABI, so the Go harness links it the same
//! way SnipGlyph links its Rust engine.

mod backends;
#[cfg(feature = "ncnn")]
mod ncnn;
mod pipeline;

use std::cell::RefCell;
use std::ffi::{CStr, CString, c_char};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::time::Instant;

use pipeline::{DetParams, Img};
use serde::{Deserialize, Serialize};

thread_local! {
    static LAST_ERROR: RefCell<CString> = RefCell::new(CString::default());
}

fn set_error(msg: String) -> i32 {
    LAST_ERROR.with(|e| *e.borrow_mut() = CString::new(msg.replace('\0', " ")).unwrap_or_default());
    -1
}

#[derive(Deserialize)]
struct Config {
    backend: String,
    det: String,
    rec: String,
    dict: String,
    #[serde(default)]
    threads: usize,
    #[serde(default)]
    ort_dll: String,
    #[serde(default = "default_max_side")]
    det_max_side: usize,
    #[serde(default = "default_rec_batch")]
    rec_batch: usize,
    #[serde(default = "default_box_thresh")]
    box_thresh: f32,
    #[serde(default)]
    rec_parallel: bool,
}

fn default_max_side() -> usize {
    4000
}
fn default_rec_batch() -> usize {
    1
}
fn default_box_thresh() -> f32 {
    0.4
}

pub struct Engine {
    backend: Box<dyn backends::Backend>,
    dict: Vec<String>,
    det: DetParams,
    rec_batch: usize,
    rec_parallel: bool,
}

#[derive(Serialize, Default)]
struct Timing {
    pre: f64,
    det: f64,
    post: f64,
    crop: f64,
    rec_pre: f64,
    rec: f64,
    decode: f64,
    total: f64,
}

#[derive(Serialize)]
struct WordOut {
    text: String,
    conf: f32,
    #[serde(rename = "box")]
    quad: pipeline::Quad,
}

#[derive(Serialize)]
struct LineOut {
    text: String,
    conf: f32,
    #[serde(rename = "box")]
    quad: pipeline::Quad,
    vertical: bool,
    words: Vec<WordOut>,
}

#[derive(Serialize)]
struct RunOut {
    det_size: [usize; 2],
    boxes: usize,
    rec_width_sum: usize,
    timing: Timing,
    lines: Vec<LineOut>,
}

fn ms(t: Instant) -> f64 {
    t.elapsed().as_secs_f64() * 1000.0
}

impl Engine {
    fn open(cfg: Config) -> Result<Engine, String> {
        let dict_json = std::fs::read(&cfg.dict).map_err(|e| format!("read {}: {e}", cfg.dict))?;
        let dict: Vec<String> = serde_json::from_slice(&dict_json).map_err(|e| format!("parse dict: {e}"))?;
        let backend = backends::open(&cfg.backend, &cfg.det, &cfg.rec, cfg.threads, &cfg.ort_dll)?;
        Ok(Engine {
            backend,
            dict,
            det: DetParams {
                thresh: 0.2,
                box_thresh: cfg.box_thresh,
                unclip: 1.4,
                max_candidates: 3000,
                limit_side: 64,
                max_side: cfg.det_max_side,
            },
            rec_batch: cfg.rec_batch.max(1),
            rec_parallel: cfg.rec_parallel,
        })
    }

    fn run(&mut self, img: &Img) -> Result<RunOut, String> {
        let t0 = Instant::now();
        let mut tm = Timing::default();

        let t = Instant::now();
        let (dw, dh) = pipeline::det_size(img.w, img.h, &self.det);
        let x = pipeline::det_input(img, dw, dh);
        tm.pre = ms(t);

        let t = Instant::now();
        let map = self.backend.det(x, dh, dw)?;
        tm.det = ms(t);
        if map.len() != dw * dh {
            return Err(format!("det output has {} values, want {}", map.len(), dw * dh));
        }

        if let Some(path) = std::env::var_os("OCRBENCH_DUMP_DET") {
            // Debug aid: the probability map as an 8-bit PGM.
            let mut pgm = format!("P5\n{dw} {dh}\n255\n").into_bytes();
            pgm.extend(map.iter().map(|&v| (v.clamp(0.0, 1.0) * 255.0) as u8));
            let _ = std::fs::write(path, pgm);
        }

        let t = Instant::now();
        let mut quads = pipeline::db_boxes(&map, dw, dh, img.w, img.h, &self.det);
        pipeline::sort_boxes(&mut quads);
        tm.post = ms(t);

        let t = Instant::now();
        let crops: Vec<(Img, bool)> = quads.iter().map(|q| pipeline::crop(img, q)).collect();
        tm.crop = ms(t);

        let mut decoded: Vec<Option<pipeline::Decoded>> = (0..crops.len()).map(|_| None).collect();
        let mut rec_width_sum = 0;
        if self.rec_parallel {
            // One crop per inference, lines run concurrently by the backend.
            let t = Instant::now();
            let mut widths = Vec::with_capacity(crops.len());
            let items: Vec<(Vec<f32>, usize)> = crops
                .iter()
                .map(|(c, _)| {
                    let (x, w, rw) = pipeline::rec_input(&[c]);
                    widths.push((w, rw[0]));
                    (x, w)
                })
                .collect();
            tm.rec_pre = ms(t);
            rec_width_sum = widths.iter().map(|w| w.0).sum();

            let t = Instant::now();
            let outs = self.backend.rec_many(items)?;
            tm.rec = ms(t);

            let t = Instant::now();
            for (i, ((probs, steps, classes), (w, rw))) in outs.into_iter().zip(widths).enumerate() {
                decoded[i] = Some(pipeline::ctc_decode(&probs, steps, classes, &self.dict, w, rw));
            }
            tm.decode = ms(t);
        } else {
            // Batch crops of similar aspect ratio together, as PaddleX does.
            let mut order: Vec<usize> = (0..crops.len()).collect();
            order.sort_by(|&a, &b| {
                let ra = crops[a].0.w as f32 / crops[a].0.h as f32;
                let rb = crops[b].0.w as f32 / crops[b].0.h as f32;
                ra.total_cmp(&rb)
            });
            for chunk in order.chunks(self.rec_batch) {
                let t = Instant::now();
                let batch: Vec<&Img> = chunk.iter().map(|&i| &crops[i].0).collect();
                let (x, w, widths) = pipeline::rec_input(&batch);
                tm.rec_pre += ms(t);
                rec_width_sum += w * chunk.len();

                let t = Instant::now();
                let (probs, steps, classes) = self.backend.rec(x, chunk.len(), w)?;
                tm.rec += ms(t);

                let t = Instant::now();
                for (k, &i) in chunk.iter().enumerate() {
                    let block = &probs[k * steps * classes..(k + 1) * steps * classes];
                    decoded[i] = Some(pipeline::ctc_decode(block, steps, classes, &self.dict, w, widths[k]));
                }
                tm.decode += ms(t);
            }
        }

        let mut lines = Vec::new();
        for (i, d) in decoded.into_iter().enumerate() {
            let d = d.unwrap();
            if d.text.trim().is_empty() {
                continue;
            }
            let rotated = crops[i].1;
            let words = pipeline::words(&d, &quads[i], rotated)
                .into_iter()
                .map(|w| WordOut { text: w.text, conf: w.conf, quad: w.quad })
                .collect();
            lines.push(LineOut { text: d.text, conf: d.conf, quad: quads[i], vertical: rotated, words });
        }
        tm.total = ms(t0);
        Ok(RunOut { det_size: [dw, dh], boxes: quads.len(), rec_width_sum, timing: tm, lines })
    }
}

fn guard<F: FnOnce() -> Result<i32, String>>(f: F) -> i32 {
    match catch_unwind(AssertUnwindSafe(f)) {
        Ok(Ok(v)) => v,
        Ok(Err(e)) => set_error(e),
        Err(p) => {
            let msg = p
                .downcast_ref::<&str>()
                .map(|s| s.to_string())
                .or_else(|| p.downcast_ref::<String>().cloned())
                .unwrap_or_else(|| "unknown panic".into());
            set_error(format!("panic: {msg}"))
        }
    }
}

/// Opens an engine from a JSON config (see Config). Returns 0 on success.
///
/// # Safety
/// `config` is a NUL-terminated string and `out` is writable.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ob_open(config: *const c_char, out: *mut *mut Engine) -> i32 {
    guard(|| {
        let s = unsafe { CStr::from_ptr(config) }.to_str().map_err(|e| e.to_string())?;
        let cfg: Config = serde_json::from_str(s).map_err(|e| format!("config: {e}"))?;
        let e = Engine::open(cfg)?;
        unsafe { *out = Box::into_raw(Box::new(e)) };
        Ok(0)
    })
}

/// Recognises a BGRA image; on success *out_ptr holds UTF-8 JSON to release
/// with ob_free.
///
/// # Safety
/// `e` comes from ob_open, `bgra` holds `stride * h` bytes, and the out
/// pointers are writable.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ob_run(e: *mut Engine, bgra: *const u8, w: u32, h: u32, stride: u32, out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    guard(|| {
        let e = unsafe { &mut *e };
        let (w, h, stride) = (w as usize, h as usize, stride as usize);
        let src = unsafe { std::slice::from_raw_parts(bgra, stride * h) };
        let img = Img::from_bgra(src, w, h, stride);
        let out = e.run(&img)?;
        let json = serde_json::to_vec(&out).map_err(|e| e.to_string())?.into_boxed_slice();
        unsafe {
            *out_len = json.len();
            *out_ptr = Box::into_raw(json) as *mut u8;
        }
        Ok(0)
    })
}

/// # Safety
/// `ptr` and `len` come from one ob_run result, released once.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ob_free(ptr: *mut u8, len: usize) {
    if !ptr.is_null() {
        unsafe { drop(Box::from_raw(std::ptr::slice_from_raw_parts_mut(ptr, len))) };
    }
}

/// # Safety
/// `e` comes from ob_open and is not used afterwards.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ob_close(e: *mut Engine) {
    if !e.is_null() {
        unsafe { drop(Box::from_raw(e)) };
    }
}

/// The calling thread's last error; valid until its next failing call.
#[unsafe(no_mangle)]
pub extern "C" fn ob_last_error() -> *const c_char {
    LAST_ERROR.with(|e| e.borrow().as_ptr())
}
