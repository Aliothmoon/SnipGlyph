use rxing::{
    BarcodeFormat, BinaryBitmap, DecodeHints, Luma8LuminanceSource, MultiFormatReader, common::HybridBinarizer,
    multi::{GenericMultipleBarcodeReader, MultipleBarcodeReader},
};
use serde::Serialize;
use std::collections::HashSet;

#[derive(Serialize)]
pub struct BarcodeHit {
    pub format: String,
    pub text: String,
    pub points: Vec<[f32; 2]>,
}

/// Decodes QR codes and/or 20+ industrial barcodes from premultiplied BGRA8888 pixels.
pub fn decode_barcodes_bgra(
    bgra: &[u8],
    width: u32,
    height: u32,
    qr_only: bool,
) -> Result<String, String> {
    let expected = (width as usize)
        .checked_mul(height as usize)
        .and_then(|n| n.checked_mul(4))
        .ok_or_else(|| "image dimensions overflow".to_string())?;
    if width == 0 || height == 0 || bgra.len() < expected {
        return Err("invalid image buffer size".to_string());
    }

    // Convert BGRA8888 -> Luma8 (auto-vectorized BT.601 luminance without per-pixel capacity checks).
    let luma: Vec<u8> = bgra[..expected]
        .chunks_exact(4)
        .map(|px| {
            let b = px[0] as u32;
            let g = px[1] as u32;
            let r = px[2] as u32;
            ((r * 77 + g * 150 + b * 29) >> 8) as u8
        })
        .collect();

    let mut hints = DecodeHints::default();
    hints.TryHarder = Some(true);
    hints.AlsoInverted = Some(true);
    if qr_only {
        let mut formats = HashSet::new();
        formats.insert(BarcodeFormat::QR_CODE);
        formats.insert(BarcodeFormat::MICRO_QR_CODE);
        formats.insert(BarcodeFormat::RECTANGULAR_MICRO_QR_CODE);
        hints.PossibleFormats = Some(formats);
    }

    let src = Luma8LuminanceSource::new(luma, width, height)
        .map_err(|e| format!("luma source error: {e}"))?;
    let mut bitmap = BinaryBitmap::new(HybridBinarizer::new(src));
    let mut multi = GenericMultipleBarcodeReader::new(MultiFormatReader::default());
    let mut results: Vec<BarcodeHit> = multi
        .decode_multiple_with_hints(&mut bitmap, &hints)
        .unwrap_or_default()
        .iter()
        .map(|r| BarcodeHit {
            format: format!("{:?}", r.getBarcodeFormat()),
            text: r.getText().to_string(),
            points: r.getPoints().iter().map(|p| [p.x, p.y]).collect(),
        })
        .collect();

    // Deduplicate identical (format, text) hits while preserving order.
    let mut seen = HashSet::new();
    results.retain(|h| seen.insert((h.format.clone(), h.text.clone())));

    serde_json::to_string(&results).map_err(|e| format!("json error: {e}"))
}
