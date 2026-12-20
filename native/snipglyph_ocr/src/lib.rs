//! Built-in OCR for machines without OneOCR: PaddleOCR PP-OCRv6 (tiny
//! detector, small recogniser; Apache-2.0) on the pure-Rust rten runtime,
//! with the models embedded in the binary.
//!
//! The result mirrors Go's `ocr.Result`: lines with a quad and per-word
//! quads and confidences, so the Go side treats both engines alike.

mod pipeline;

use pipeline::{DET_PARAMS, Img, Quad};
use rayon::prelude::*;
use rten::Model;
use rten_tensor::NdTensor;
use rten_tensor::prelude::*;
use serde::Serialize;

mod models {
    include!(concat!(env!("OUT_DIR"), "/models.rs"));
}

/// Names the embedded models, for logs and the settings page.
pub const VERSION: &str = "PP-OCRv6";

#[derive(Serialize, Clone, Copy, Debug, PartialEq)]
pub struct Point {
    pub x: f32,
    pub y: f32,
}

#[derive(Serialize, Debug)]
pub struct Word {
    pub text: String,
    #[serde(rename = "box")]
    pub quad: [Point; 4],
    pub conf: f32,
}

#[derive(Serialize, Debug)]
pub struct Line {
    pub text: String,
    #[serde(rename = "box")]
    pub quad: [Point; 4],
    pub words: Vec<Word>,
}

#[derive(Serialize, Debug, Default)]
pub struct OcrResult {
    pub angle: f32,
    pub lines: Vec<Line>,
}

fn points(q: &Quad) -> [Point; 4] {
    q.map(|p| Point { x: p[0], y: p[1] })
}

pub struct Engine {
    det: Model,
    rec: Model,
    dict: Vec<&'static str>,
}

impl Engine {
    /// Loads the embedded models (about 40 ms). `threads` sizes rten's pool
    /// when it is first used in the process; 0 keeps rten's default of one
    /// thread per physical core.
    pub fn open(threads: usize) -> Result<Engine, String> {
        if threads > 0 && std::env::var_os("RTEN_NUM_THREADS").is_none() {
            // SAFETY: called before rten starts its pool, from the thread that opens the engine.
            unsafe { std::env::set_var("RTEN_NUM_THREADS", threads.to_string()) };
        }
        let det = Model::load_static_slice(models::DET_ONNX)
            .map_err(|e| format!("load detection model: {e}"))?;
        let rec = Model::load_static_slice(models::REC_ONNX)
            .map_err(|e| format!("load recognition model: {e}"))?;
        let dict = models::DICT.lines().collect();
        Ok(Engine { det, rec, dict })
    }

    /// Recognises text in a top-down BGRA bitmap.
    pub fn recognize(
        &self,
        bgra: &[u8],
        w: usize,
        h: usize,
        stride: usize,
    ) -> Result<OcrResult, String> {
        if w == 0 || h == 0 || stride < w * 4 || bgra.len() < stride * (h - 1) + w * 4 {
            return Err(format!(
                "invalid image {w}x{h} (stride {stride}, {} bytes)",
                bgra.len()
            ));
        }
        let img = Img::from_bgra(bgra, w, h, stride);
        let quads = self.detect(&img)?;
        self.recognize_lines(&img, &quads)
    }

    fn detect(&self, img: &Img) -> Result<Vec<Quad>, String> {
        let mut quads = Vec::new();
        for tile in pipeline::plan_tiles(img.w, img.h, &DET_PARAMS) {
            let x = NdTensor::from_data([1, 3, tile.dh, tile.dw], pipeline::det_input(img, &tile));
            let out = self
                .det
                .run_one(x.into(), None)
                .map_err(|e| format!("detection: {e}"))?;
            let map: NdTensor<f32, 4> = out
                .try_into()
                .map_err(|e| format!("detection output: {e:?}"))?;
            let [_, _, mh, mw] = map.shape();
            quads.extend(pipeline::db_boxes(
                &map.into_data(),
                mw,
                mh,
                img.w,
                &tile,
                &DET_PARAMS,
            ));
        }
        pipeline::sort_boxes(&mut quads);
        Ok(quads)
    }

    /// Recognises each line on its own, all lines at once inside rten's pool:
    /// a single line keeps few of its threads busy, so running lines side by
    /// side uses the cores far better than batching or going one by one.
    fn recognize_lines(&self, img: &Img, quads: &[Quad]) -> Result<OcrResult, String> {
        let lines: Vec<Option<Line>> = rten::thread_pool().run(|| {
            quads
                .par_iter()
                .map(|q| self.recognize_line(img, q))
                .collect::<Result<_, String>>()
        })?;
        Ok(OcrResult {
            angle: 0.0,
            lines: lines.into_iter().flatten().collect(),
        })
    }

    fn recognize_line(&self, img: &Img, q: &Quad) -> Result<Option<Line>, String> {
        let (crop, turned) = pipeline::crop(img, q);
        let (x, w, rw) = pipeline::rec_input(&crop);
        let x = NdTensor::from_data([1, 3, pipeline::REC_H, w], x);
        let out = self
            .rec
            .run_one(x.into(), None)
            .map_err(|e| format!("recognition: {e}"))?;
        let probs: NdTensor<f32, 3> = out
            .try_into()
            .map_err(|e| format!("recognition output: {e:?}"))?;
        let [_, steps, classes] = probs.shape();
        let mut d = pipeline::ctc_decode(&probs.into_data(), steps, classes, &self.dict, w, rw);
        pipeline::add_gap_spaces(&mut d, &crop, turned);
        if d.text.trim().is_empty() {
            return Ok(None);
        }
        let words = pipeline::words(&d, q, turned)
            .into_iter()
            .map(|w| Word {
                text: w.text,
                quad: points(&w.quad),
                conf: w.conf,
            })
            .collect();
        Ok(Some(Line {
            text: d.text.trim().to_string(),
            quad: points(q),
            words,
        }))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn load_png(path: &str) -> (Vec<u8>, usize, usize) {
        let dec = png::Decoder::new(std::io::BufReader::new(std::fs::File::open(path).unwrap()));
        let mut r = dec.read_info().unwrap();
        let mut buf = vec![0; r.output_buffer_size().unwrap()];
        let info = r.next_frame(&mut buf).unwrap();
        let (w, h) = (info.width as usize, info.height as usize);
        let ch = info.color_type.samples();
        let mut bgra = vec![0u8; w * h * 4];
        for i in 0..w * h {
            let p = &buf[i * ch..i * ch + ch];
            let (r, g, b, a) = match ch {
                4 => (p[0], p[1], p[2], p[3]),
                3 => (p[0], p[1], p[2], 255),
                _ => (p[0], p[0], p[0], 255),
            };
            // Flatten onto white, as a screenshot would show it.
            let blend = |v: u8| ((v as u32 * a as u32 + 255 * (255 - a as u32)) / 255) as u8;
            bgra[i * 4..i * 4 + 4].copy_from_slice(&[blend(b), blend(g), blend(r), 255]);
        }
        (bgra, w, h)
    }

    #[test]
    fn recognizes_the_go_self_test_image() {
        let e = Engine::open(0).unwrap();
        let path = concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../internal/ocr/testdata/selftest.png"
        );
        let (bgra, w, h) = load_png(path);
        let r = e.recognize(&bgra, w, h, w * 4).unwrap();
        let text: Vec<_> = r.lines.iter().map(|l| l.text.as_str()).collect();
        assert_eq!(text, ["SnipGlyph OCR 123"]);
        let words: Vec<_> = r.lines[0].words.iter().map(|w| w.text.as_str()).collect();
        assert_eq!(words, ["SnipGlyph", "OCR", "123"]);
        let json = serde_json::to_string(&r).unwrap();
        assert!(json.contains(r#""box":[{"x":"#), "{json}");
    }

    #[test]
    fn rejects_short_buffers() {
        let e = Engine::open(0).unwrap();
        assert!(e.recognize(&[0; 10], 4, 4, 16).is_err());
    }
}
