//! Built-in OCR for machines without OneOCR: PaddleOCR PP-OCRv6 (tiny
//! detector, small recogniser; Apache-2.0) on the pure-Rust rten runtime.
//!
//! Models are supplied by the caller (embedded via Go `//go:embed` in FP16
//! ONNX format so Rust LTO and `.rlib` caches stay small and clean).
//! The result mirrors Go's `ocr.Result`: lines with a quad and per-word
//! quads and confidences, so the Go side treats both engines alike.

mod head;
mod sgq;
mod pipeline;

use std::sync::Arc;

use head::LinearHead;
use pipeline::{DET_PARAMS, ImgRef, Quad};
use rayon::prelude::*;
use rten::{Model, ModelOptions, OpRegistry, RunOptions, ThreadPool, op_registry};
use rten_tensor::NdTensor;
use rten_tensor::prelude::*;
use serde::Serialize;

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

/// Only the 28 ONNX operators actually present in PP-OCRv6 tiny det + small rec,
/// allowing Fat LTO + `--gc-sections` to dead-strip ~130+ unused rten operators.
fn ppocr_ops() -> OpRegistry {
    op_registry!(
        Add,
        AveragePool,
        BatchNormalization,
        Concat,
        Conv,
        ConvTranspose,
        Div,
        Erf,
        GlobalAveragePool,
        HardSigmoid,
        Identity,
        MatMul,
        MaxPool,
        Mul,
        Pow,
        ReduceMean,
        Relu,
        Reshape,
        Resize,
        Shape,
        Sigmoid,
        Slice,
        Softmax,
        Sqrt,
        Squeeze,
        Sub,
        Transpose,
        Unsqueeze
    )
}

pub struct Engine {
    det: Model,
    rec: Model,
    head: Option<LinearHead>,
    dict_buf: String,
    dict_spans: Vec<(u32, u32)>,
    pool: Option<Arc<ThreadPool>>,
    rec_min_w: usize,
}

/// The model as rten should load it: with the int8 weights build.py stores
/// expanded to FP32 (see the sgq module).
fn model_bytes(onnx: &[u8]) -> Result<Vec<u8>, String> {
    Ok(sgq::expand(onnx)?.unwrap_or_else(|| onnx.to_vec()))
}

impl Engine {
    /// Loads PP-OCRv6 ONNX models and newline-separated dictionary from raw bytes.
    /// `threads == 0` uses rten's default physical-core pool; `threads > 0` constructs
    /// an explicit `rten::ThreadPool` without mutating process environment variables.
    pub fn open_from_bytes(
        det_onnx: &[u8],
        rec_onnx: &[u8],
        dict_txt: &str,
        threads: usize,
    ) -> Result<Engine, String> {
        // Load detection and recognition models concurrently to cut cold worker startup.
        let (det_res, rec_res) = std::thread::scope(|s| {
            let det_handle = s.spawn(|| {
                ModelOptions::with_ops(ppocr_ops())
                    .load(model_bytes(det_onnx).map_err(|e| format!("detection model: {e}"))?)
                    .map_err(|e| format!("load detection model: {e}"))
            });
            let rec_res = (|| {
                let mut rec_opts = ModelOptions::with_ops(ppocr_ops());
                rec_opts.prepack_weights(true);
                let rec = rec_opts
                    .load(model_bytes(rec_onnx).map_err(|e| format!("recognition model: {e}"))?)
                    .map_err(|e| format!("load recognition model: {e}"))?;
                let head = LinearHead::try_extract(&rec);
                Ok::<_, String>((rec, head))
            })();
            let det_res = det_handle
                .join()
                .unwrap_or_else(|_| Err("detection model loader panicked".into()));
            (det_res, rec_res)
        });
        let det = det_res?;
        let (rec, head) = rec_res?;

        let dict_buf = dict_txt.to_owned();
        let mut dict_spans = Vec::new();
        let mut off = 0usize;
        for line in dict_buf.split('\n') {
            let trimmed = line.strip_suffix('\r').unwrap_or(line);
            if !trimmed.is_empty() {
                let start = off as u32;
                let end = (off + trimmed.len()) as u32;
                dict_spans.push((start, end));
            }
            off += line.len() + 1;
        }
        if dict_spans.is_empty() {
            return Err("empty OCR dictionary".into());
        }

        let pool = if threads > 0 {
            Some(Arc::new(ThreadPool::with_num_threads(threads)))
        } else {
            None
        };

        Ok(Engine {
            det,
            rec,
            head,
            dict_buf,
            dict_spans,
            pool,
            rec_min_w: pipeline::DEFAULT_REC_MIN_W,
        })
    }

    fn dict_slices(&self) -> Vec<&str> {
        self.dict_spans
            .iter()
            .map(|&(s, e)| &self.dict_buf[s as usize..e as usize])
            .collect()
    }

    fn run_in_pool<R: Send, F: FnOnce() -> R + Send>(&self, f: F) -> R {
        match &self.pool {
            Some(p) => p.run(f),
            None => rten::thread_pool().run(f),
        }
    }

    fn shared_run_opts(&self) -> Option<RunOptions> {
        self.pool
            .as_ref()
            .map(|p| RunOptions::default().with_thread_pool(Some(Arc::clone(p))))
    }

    /// Recognises text in a top-down BGRA bitmap.
    pub fn recognize(
        &self,
        bgra: &[u8],
        w: usize,
        h: usize,
        stride: usize,
    ) -> Result<OcrResult, String> {
        let min_len = h
            .checked_sub(1)
            .and_then(|rows| rows.checked_mul(stride))
            .and_then(|off| w.checked_mul(4).and_then(|rw| off.checked_add(rw)))
            .ok_or_else(|| format!("image dimensions overflow: {w}x{h} (stride {stride})"))?;
        if w == 0 || h == 0 || stride < w * 4 || bgra.len() < min_len {
            return Err(format!(
                "invalid image {w}x{h} (stride {stride}, {} bytes)",
                bgra.len()
            ));
        }
        let img = ImgRef {
            w,
            h,
            stride,
            px: bgra,
        };
        let quads = self.detect(&img)?;
        self.recognize_lines(&img, &quads)
    }

    fn detect(&self, img: &ImgRef<'_>) -> Result<Vec<Quad>, String> {
        let mut quads = Vec::new();
        let run_opts = self.shared_run_opts();
        for tile in pipeline::plan_tiles(img.w, img.h, &DET_PARAMS) {
            let input_data = self.run_in_pool(|| pipeline::det_input(img, &tile));
            let x = NdTensor::from_data([1, 3, tile.dh, tile.dw], input_data);
            let out = self
                .det
                .run_one(x.into(), run_opts.clone())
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
                img.h,
                &tile,
                &DET_PARAMS,
            ));
        }
        pipeline::sort_boxes(&mut quads);
        Ok(quads)
    }

    /// Recognises lines concurrently in Longest-Processing-Time-First (LPT) order
    /// (widest crops dispatched first) to eliminate tail stragglers, then restores
    /// reading order.
    fn recognize_lines(&self, img: &ImgRef<'_>, quads: &[Quad]) -> Result<OcrResult, String> {
        if quads.is_empty() {
            return Ok(OcrResult::default());
        }
        let dict = self.dict_slices();
        let mut order: Vec<(usize, usize)> = quads
            .iter()
            .enumerate()
            .map(|(i, q)| (i, pipeline::estimate_rec_width(q, self.rec_min_w)))
            .collect();
        order.sort_unstable_by(|a, b| b.1.cmp(&a.1));

        let run_opts = self.shared_run_opts();
        let results: Vec<(usize, Option<Line>)> = self.run_in_pool(|| {
            order
                .par_iter()
                .map(|&(idx, _)| {
                    self.recognize_line(img, &quads[idx], &dict, run_opts.clone())
                        .map(|line| (idx, line))
                })
                .collect::<Result<_, String>>()
        })?;

        let mut ordered: Vec<Option<Line>> = (0..quads.len()).map(|_| None).collect();
        for (idx, line) in results {
            ordered[idx] = line;
        }
        Ok(OcrResult {
            angle: 0.0,
            lines: ordered.into_iter().flatten().collect(),
        })
    }

    fn recognize_line(
        &self,
        img: &ImgRef<'_>,
        q: &Quad,
        dict: &[&str],
        opts: Option<RunOptions>,
    ) -> Result<Option<Line>, String> {
        let (x_data, w, rw, turned) = pipeline::rec_input_from_bgra(img, q, self.rec_min_w);
        let x = NdTensor::from_data([1, 3, pipeline::REC_H, w], x_data);

        let mut d = if let Some(head) = &self.head {
            let input_id = *self
                .rec
                .input_ids()
                .first()
                .ok_or("recognition model has no inputs")?;
            let [feat_val] = self
                .rec
                .run_n(vec![(input_id, x.into())], [head.squeeze_id], opts)
                .map_err(|e| format!("recognition: {e}"))?;
            let feat: NdTensor<f32, 3> = feat_val
                .try_into()
                .map_err(|e| format!("recognition feature output: {e:?}"))?;
            let [_, _k, steps] = feat.shape();
            head.decode(&feat.into_data(), steps, dict, w, rw)
        } else {
            let out = self
                .rec
                .run_one(x.into(), opts)
                .map_err(|e| format!("recognition: {e}"))?;
            let probs: NdTensor<f32, 3> = out
                .try_into()
                .map_err(|e| format!("recognition output: {e:?}"))?;
            let [_, steps, classes] = probs.shape();
            pipeline::ctc_decode(&probs.into_data(), steps, classes, dict, w, rw)
        };

        pipeline::add_gap_spaces_from_bgra(&mut d, img, q, turned);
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
    use std::path::PathBuf;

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
            let blend = |v: u8| ((v as u32 * a as u32 + 255 * (255 - a as u32)) / 255) as u8;
            bgra[i * 4..i * 4 + 4].copy_from_slice(&[blend(b), blend(g), blend(r), 255]);
        }
        (bgra, w, h)
    }

    fn load_test_models() -> Option<(Vec<u8>, Vec<u8>, String)> {
        let manifest = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        // Prefer staged FP16 models under internal/ocr/embedded/, fall back to models/
        let embedded = manifest.join("../../internal/ocr/embedded");
        if embedded.join("det.onnx").is_file()
            && embedded.join("rec.onnx").is_file()
            && embedded.join("dict.txt").is_file()
        {
            return Some((
                std::fs::read(embedded.join("det.onnx")).unwrap(),
                std::fs::read(embedded.join("rec.onnx")).unwrap(),
                std::fs::read_to_string(embedded.join("dict.txt")).unwrap(),
            ));
        }
        let models = manifest.join("models");
        let det = models.join("det/inference.onnx");
        let rec = models.join("rec/inference.onnx");
        let dict_json = manifest.join("../../tools/ocrbench/models/PP-OCRv6_small_rec_onnx/dict.json");
        if det.is_file() && rec.is_file() && dict_json.is_file() {
            let chars: Vec<String> =
                serde_json::from_slice(&std::fs::read(&dict_json).unwrap()).unwrap();
            return Some((
                std::fs::read(det).unwrap(),
                std::fs::read(rec).unwrap(),
                chars.join("\n"),
            ));
        }
        None
    }

    #[test]
    fn recognizes_the_go_self_test_image() {
        let Some((det, rec, dict)) = load_test_models() else {
            eprintln!("skipping: OCR models not downloaded yet");
            return;
        };
        let e = Engine::open_from_bytes(&det, &rec, &dict, 0).unwrap();
        assert!(e.head.is_some(), "expected externalized LinearHead");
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
        let Some((det, rec, dict)) = load_test_models() else {
            return;
        };
        let e = Engine::open_from_bytes(&det, &rec, &dict, 0).unwrap();
        assert!(e.recognize(&[0; 10], 4, 4, 16).is_err());
    }

    #[test]
    fn recognizes_mixed_text_with_high_confidence() {
        let Some((det, rec, dict)) = load_test_models() else {
            eprintln!("skipping: OCR models not downloaded yet");
            return;
        };
        let e = Engine::open_from_bytes(&det, &rec, &dict, 0).unwrap();
        let path = concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../internal/ocr/testdata/mixed.png"
        );
        let (bgra, w, h) = load_png(path);
        let r = e.recognize(&bgra, w, h, w * 4).unwrap();
        assert_eq!(r.lines.len(), 3, "got {} lines: {:?}", r.lines.len(), r.lines);
        for (i, line) in r.lines.iter().enumerate() {
            assert!(!line.words.is_empty(), "line {i} has no words");
            let min_conf = line
                .words
                .iter()
                .map(|w| w.conf)
                .fold(f32::INFINITY, f32::min);
            assert!(
                min_conf >= 0.8,
                "line {i} min word confidence {min_conf} < 0.8 ({:?})",
                line.text
            );
        }
    }
}
