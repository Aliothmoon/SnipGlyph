//! Built-in OCR (snipglyph_ocr: PP-OCRv6 on rten) behind handles, for the
//! OCR worker process when OneOCR is unavailable.

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, LazyLock, Mutex};

use snipglyph_ocr::Engine;

static OCR_NEXT_ID: AtomicU64 = AtomicU64::new(1);
static OCR_ENGINES: LazyLock<Mutex<HashMap<u64, Arc<Engine>>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

pub fn open(det_onnx: &[u8], rec_onnx: &[u8], dict_txt: &str, threads: u32) -> Result<u64, String> {
    let engine = Engine::open_from_bytes(det_onnx, rec_onnx, dict_txt, threads as usize)?;
    let id = OCR_NEXT_ID.fetch_add(1, Ordering::Relaxed);
    OCR_ENGINES.lock().unwrap().insert(id, Arc::new(engine));
    Ok(id)
}

/// Returns the result as JSON shaped like Go's ocr.Result.
pub fn recognize(
    handle: u64,
    bgra: &[u8],
    width: u32,
    height: u32,
    stride: u32,
) -> Result<Vec<u8>, String> {
    let engine = OCR_ENGINES
        .lock()
        .unwrap()
        .get(&handle)
        .cloned()
        .ok_or("invalid ocr handle")?;
    let res = engine.recognize(bgra, width as usize, height as usize, stride as usize)?;
    serde_json::to_vec(&res).map_err(|e| format!("serialize ocr result: {e}"))
}

pub fn close(handle: u64) -> Result<(), String> {
    OCR_ENGINES.lock().unwrap().remove(&handle);
    Ok(())
}

pub fn version() -> &'static str {
    snipglyph_ocr::VERSION
}
