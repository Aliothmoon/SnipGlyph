use std::collections::HashMap;
use std::io::{Cursor, Read};
use std::ptr::NonNull;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{LazyLock, Mutex};

use flate2::read::GzDecoder;
use serde::Serialize;

use crate::svg;

const MAX_DECODE_PIXELS: u64 = 200_000_000; // 200 MP hard OOM safety cap

#[derive(Debug, Clone, Serialize)]
pub struct ExifInfo {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub camera_make: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub camera_model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub lens_model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub exposure_time: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub f_number: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub iso: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub focal_length: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub date_taken: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gps_lat: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gps_lon: Option<f64>,
}

impl Default for ExifInfo {
    fn default() -> Self {
        Self {
            camera_make: String::new(),
            camera_model: String::new(),
            lens_model: String::new(),
            exposure_time: String::new(),
            f_number: String::new(),
            iso: String::new(),
            focal_length: String::new(),
            date_taken: String::new(),
            gps_lat: None,
            gps_lon: None,
        }
    }
}

#[derive(Debug, Clone, Serialize)]
pub struct ImageMetaJson {
    pub width: u32,
    pub height: u32,
    /// "static" | "animated" | "multipage" | "vector"
    pub kind: String,
    pub frame_count: u32,
    pub orientation: u8,
    pub bits_per_pixel: u8,
    pub has_alpha: bool,
    pub is_hdr: bool,
    pub format: String,
    pub exif: ExifInfo,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub gen_prompt: String,
    pub has_icc: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DetectedFormat {
    Png,
    Apng,
    Jpeg,
    WebP,
    Gif,
    Avif,
    Jxl,
    Svg,
    Svgz,
    Psd,
    Qoi,
    Ico,
    Tiff,
    Bmp,
    Dds,
    Hdr,
    Tga,
    Pnm,
    Unknown,
}

impl DetectedFormat {
    pub fn label(self) -> &'static str {
        match self {
            Self::Png => "PNG",
            Self::Apng => "APNG",
            Self::Jpeg => "JPEG",
            Self::WebP => "WebP",
            Self::Gif => "GIF",
            Self::Avif => "AVIF",
            Self::Jxl => "JXL",
            Self::Svg => "SVG",
            Self::Svgz => "SVGZ",
            Self::Psd => "PSD",
            Self::Qoi => "QOI",
            Self::Ico => "ICO",
            Self::Tiff => "TIFF",
            Self::Bmp => "BMP",
            Self::Dds => "DDS",
            Self::Hdr => "HDR",
            Self::Tga => "TGA",
            Self::Pnm => "PNM",
            Self::Unknown => "Unknown",
        }
    }
}

pub fn sniff_format(data: &[u8]) -> DetectedFormat {
    if data.len() < 4 {
        return DetectedFormat::Unknown;
    }
    if data.len() >= 8 && &data[0..8] == b"\x89PNG\r\n\x1a\n" {
        if png_has_actl(data) {
            return DetectedFormat::Apng;
        }
        return DetectedFormat::Png;
    }
    if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
        return DetectedFormat::Jpeg;
    }
    if data.len() >= 12 && &data[0..4] == b"RIFF" && &data[8..12] == b"WEBP" {
        return DetectedFormat::WebP;
    }
    if data.len() >= 6 && (&data[0..6] == b"GIF87a" || &data[0..6] == b"GIF89a") {
        return DetectedFormat::Gif;
    }
    if (data[0] == 0xFF && data[1] == 0x0A)
        || (data.len() >= 12 && &data[0..12] == b"\x00\x00\x00\x0CJXL \r\n\x87\n")
    {
        return DetectedFormat::Jxl;
    }
    if data.len() >= 12 && &data[4..8] == b"ftyp" {
        let brand = &data[8..12];
        if brand == b"avif" || brand == b"avis" {
            return DetectedFormat::Avif;
        }
        // Check compatible brands inside ftyp box for avif/avis
        let box_len = u32::from_be_bytes([data[0], data[1], data[2], data[3]]) as usize;
        let end = box_len.min(data.len()).min(128);
        let mut pos = 16;
        while pos + 4 <= end {
            if &data[pos..pos + 4] == b"avif" || &data[pos..pos + 4] == b"avis" {
                return DetectedFormat::Avif;
            }
            pos += 4;
        }
    }
    if &data[0..4] == b"8BPS" {
        return DetectedFormat::Psd;
    }
    if &data[0..4] == b"qoif" {
        return DetectedFormat::Qoi;
    }
    if &data[0..4] == b"DDS " {
        return DetectedFormat::Dds;
    }
    if data[0] == b'B' && data[1] == b'M' {
        return DetectedFormat::Bmp;
    }
    if (&data[0..4] == b"II*\x00") || (&data[0..4] == b"MM\x00*") {
        return DetectedFormat::Tiff;
    }
    if data[0] == 0 && data[1] == 0 && (data[2] == 1 || data[2] == 2) && data[3] == 0 {
        return DetectedFormat::Ico;
    }
    if data.len() >= 10 && (&data[0..10] == b"#?RADIANCE" || &data[0..6] == b"#?RGBE") {
        return DetectedFormat::Hdr;
    }
    if data[0] == 0x1F && data[1] == 0x8B {
        if looks_like_svgz(data) {
            return DetectedFormat::Svgz;
        }
    }
    if looks_like_svg(data) {
        return DetectedFormat::Svg;
    }
    if data[0] == b'P' && (b'1'..=b'7').contains(&data[1]) && data[2].is_ascii_whitespace() {
        return DetectedFormat::Pnm;
    }
    // TGA footer signature ("TRUEVISION-XFILE.\0")
    if data.len() >= 26 && &data[data.len() - 18..data.len() - 1] == b"TRUEVISION-XFILE." {
        return DetectedFormat::Tga;
    }
    DetectedFormat::Unknown
}

fn looks_like_svg(data: &[u8]) -> bool {
    let slice = &data[..data.len().min(1024)];
    let s = match std::str::from_utf8(slice) {
        Ok(s) => s,
        Err(e) => match std::str::from_utf8(&slice[..e.valid_up_to()]) {
            Ok(s) => s,
            Err(_) => return false,
        },
    };
    let trimmed = s.trim_start_matches('\u{feff}').trim_start();
    if trimmed.starts_with("<svg") {
        return true;
    }
    if trimmed.starts_with("<?xml") || trimmed.starts_with("<!DOCTYPE svg") || trimmed.starts_with("<!--") {
        return s.contains("<svg");
    }
    false
}

fn looks_like_svgz(data: &[u8]) -> bool {
    let mut dec = GzDecoder::new(data);
    let mut buf = [0u8; 512];
    let n = dec.read(&mut buf).unwrap_or(0);
    n > 0 && looks_like_svg(&buf[..n])
}

fn png_has_actl(data: &[u8]) -> bool {
    let mut pos = 8usize;
    while pos + 12 <= data.len() {
        let len = u32::from_be_bytes([data[pos], data[pos + 1], data[pos + 2], data[pos + 3]]) as usize;
        let ctype = &data[pos + 4..pos + 8];
        if ctype == b"acTL" {
            return true;
        }
        if ctype == b"IDAT" || ctype == b"IEND" {
            return false;
        }
        let next = pos.saturating_add(12).saturating_add(len);
        if next <= pos || next > data.len() {
            break;
        }
        pos = next;
    }
    false
}

// ---------- Pixel Helpers (Premultiplied BGRA8888 for Direct2D) ----------

#[inline]
fn premul_u8(v: u8, a: u8) -> u8 {
    if a == 255 {
        v
    } else if a == 0 {
        0
    } else {
        ((v as u16 * a as u16 + 127) / 255) as u8
    }
}

fn rgba_to_premul_bgra(rgba: &[u8]) -> (Vec<u8>, bool) {
    let mut out = vec![0u8; rgba.len()];
    let mut has_alpha = false;
    for (src, dst) in rgba.chunks_exact(4).zip(out.chunks_exact_mut(4)) {
        let a = src[3];
        if a != 255 {
            has_alpha = true;
            dst[0] = premul_u8(src[2], a);
            dst[1] = premul_u8(src[1], a);
            dst[2] = premul_u8(src[0], a);
            dst[3] = a;
        } else {
            dst[0] = src[2];
            dst[1] = src[1];
            dst[2] = src[0];
            dst[3] = 255;
        }
    }
    (out, has_alpha)
}

fn rgb_to_premul_bgra(rgb: &[u8]) -> Vec<u8> {
    let px = rgb.len() / 3;
    let mut out = vec![0u8; px * 4];
    for (src, dst) in rgb.chunks_exact(3).zip(out.chunks_exact_mut(4)) {
        dst[0] = src[2];
        dst[1] = src[1];
        dst[2] = src[0];
        dst[3] = 255;
    }
    out
}

fn gray_to_premul_bgra(gray: &[u8]) -> Vec<u8> {
    let mut out = vec![0u8; gray.len() * 4];
    for (&g, dst) in gray.iter().zip(out.chunks_exact_mut(4)) {
        dst[0] = g;
        dst[1] = g;
        dst[2] = g;
        dst[3] = 255;
    }
    out
}

fn gray_alpha_to_premul_bgra(ga: &[u8]) -> (Vec<u8>, bool) {
    let px = ga.len() / 2;
    let mut out = vec![0u8; px * 4];
    let mut has_alpha = false;
    for (src, dst) in ga.chunks_exact(2).zip(out.chunks_exact_mut(4)) {
        let a = src[1];
        let g = premul_u8(src[0], a);
        if a != 255 {
            has_alpha = true;
        }
        dst[0] = g;
        dst[1] = g;
        dst[2] = g;
        dst[3] = a;
    }
    (out, has_alpha)
}

fn cmyk_to_premul_bgra(cmyk: &[u8], icc: Option<&[u8]>) -> Vec<u8> {
    let px = cmyk.len() / 4;
    if let Some(profile_bytes) = icc {
        if let Ok(src_prof) = moxcms::ColorProfile::new_from_slice(profile_bytes) {
            let dst_prof = moxcms::ColorProfile::new_srgb();
            if let Ok(xf) = src_prof.create_transform_8bit(
                moxcms::Layout::Rgba,
                &dst_prof,
                moxcms::Layout::Rgba,
                moxcms::TransformOptions::default(),
            ) {
                let mut rgba = vec![0u8; px * 4];
                if xf.transform(cmyk, &mut rgba).is_ok() {
                    let mut out = vec![0u8; px * 4];
                    for (src, dst) in rgba.chunks_exact(4).zip(out.chunks_exact_mut(4)) {
                        dst[0] = src[2];
                        dst[1] = src[1];
                        dst[2] = src[0];
                        dst[3] = 255;
                    }
                    return out;
                }
            }
        }
    }
    // Adobe inverted CMYK fallback (common in JPEG APP14)
    let mut out = vec![0u8; px * 4];
    for (src, dst) in cmyk.chunks_exact(4).zip(out.chunks_exact_mut(4)) {
        let k = src[3] as u32;
        let r = (src[0] as u32 * k + 127) / 255;
        let g = (src[1] as u32 * k + 127) / 255;
        let b = (src[2] as u32 * k + 127) / 255;
        dst[0] = b.min(255) as u8;
        dst[1] = g.min(255) as u8;
        dst[2] = r.min(255) as u8;
        dst[3] = 255;
    }
    out
}

fn downscale_premul_bgra(src: &[u8], sw: u32, sh: u32, max_dim: u32) -> (u32, u32, Vec<u8>) {
    if max_dim == 0 || (sw <= max_dim && sh <= max_dim) {
        return (sw, sh, src.to_vec());
    }
    let scale = (max_dim as f64 / sw as f64).min(max_dim as f64 / sh as f64);
    let dw = ((sw as f64 * scale).round() as u32).max(1);
    let dh = ((sh as f64 * scale).round() as u32).max(1);
    let mut dst = vec![0u8; (dw as usize) * (dh as usize) * 4];
    let rx = sw as f64 / dw as f64;
    let ry = sh as f64 / dh as f64;
    for y in 0..dh {
        let sy0 = ((y as f64) * ry).floor() as u32;
        let sy1 = (((y + 1) as f64) * ry).ceil().min(sh as f64) as u32;
        let sy1 = sy1.max(sy0 + 1).min(sh);
        for x in 0..dw {
            let sx0 = ((x as f64) * rx).floor() as u32;
            let sx1 = (((x + 1) as f64) * rx).ceil().min(sw as f64) as u32;
            let sx1 = sx1.max(sx0 + 1).min(sw);
            let mut sb = 0u64;
            let mut sg = 0u64;
            let mut sr = 0u64;
            let mut sa = 0u64;
            let mut cnt = 0u64;
            for sy in sy0..sy1 {
                let row = (sy as usize) * (sw as usize) * 4;
                for sx in sx0..sx1 {
                    let i = row + (sx as usize) * 4;
                    sb += src[i] as u64;
                    sg += src[i + 1] as u64;
                    sr += src[i + 2] as u64;
                    sa += src[i + 3] as u64;
                    cnt += 1;
                }
            }
            let di = ((y as usize) * (dw as usize) + (x as usize)) * 4;
            dst[di] = (sb / cnt) as u8;
            dst[di + 1] = (sg / cnt) as u8;
            dst[di + 2] = (sr / cnt) as u8;
            dst[di + 3] = (sa / cnt) as u8;
        }
    }
    (dw, dh, dst)
}

// ---------- EXIF, ICC & AI Generation Prompt Extraction ----------

fn parse_exif_from_container(data: &[u8]) -> (u8, ExifInfo, String) {
    let mut cur = Cursor::new(data);
    let exif = match exif::Reader::new().read_from_container(&mut cur) {
        Ok(e) => e,
        Err(_) => return (1, ExifInfo::default(), String::new()),
    };
    extract_exif_fields(&exif)
}

fn parse_exif_raw(raw_tiff: &[u8]) -> (u8, ExifInfo, String) {
    let slice = if raw_tiff.starts_with(b"Exif\0\0") {
        &raw_tiff[6..]
    } else {
        raw_tiff
    };
    let exif = match exif::Reader::new().read_raw(slice.to_vec()) {
        Ok(e) => e,
        Err(_) => return (1, ExifInfo::default(), String::new()),
    };
    extract_exif_fields(&exif)
}

fn extract_exif_fields(ex: &exif::Exif) -> (u8, ExifInfo, String) {
    let mut orient = 1u8;
    if let Some(f) = ex.get_field(exif::Tag::Orientation, exif::In::PRIMARY) {
        if let Some(v) = f.value.get_uint(0) {
            if (1..=8).contains(&v) {
                orient = v as u8;
            }
        }
    }
    let get_str = |tag: exif::Tag| -> String {
        ex.get_field(tag, exif::In::PRIMARY)
            .map(|f| f.display_value().with_unit(ex).to_string().trim().trim_matches('"').to_string())
            .unwrap_or_default()
    };
    let mut info = ExifInfo {
        camera_make: get_str(exif::Tag::Make),
        camera_model: get_str(exif::Tag::Model),
        lens_model: get_str(exif::Tag::LensModel),
        exposure_time: get_str(exif::Tag::ExposureTime),
        f_number: get_str(exif::Tag::FNumber),
        iso: get_str(exif::Tag::PhotographicSensitivity),
        focal_length: get_str(exif::Tag::FocalLength),
        date_taken: get_str(exif::Tag::DateTimeOriginal),
        gps_lat: parse_gps_coord(ex, exif::Tag::GPSLatitude, exif::Tag::GPSLatitudeRef, "S"),
        gps_lon: parse_gps_coord(ex, exif::Tag::GPSLongitude, exif::Tag::GPSLongitudeRef, "W"),
    };
    if info.date_taken.is_empty() {
        info.date_taken = get_str(exif::Tag::DateTime);
    }
    let mut prompt = String::new();
    if let Some(uc) = ex.get_field(exif::Tag::UserComment, exif::In::PRIMARY) {
        if let exif::Value::Undefined(ref bytes, _) = uc.value {
            if let Some(decoded) = decode_exif_user_comment(bytes) {
                if looks_like_ai_prompt(&decoded) {
                    prompt = decoded;
                }
            }
        }
    }
    (orient, info, prompt)
}

fn parse_gps_coord(ex: &exif::Exif, val_tag: exif::Tag, ref_tag: exif::Tag, neg_ref: &str) -> Option<f64> {
    let f = ex.get_field(val_tag, exif::In::PRIMARY)?;
    if let exif::Value::Rational(ref rats) = f.value {
        if rats.len() >= 3 {
            let deg = rats[0].to_f64();
            let min = rats[1].to_f64();
            let sec = rats[2].to_f64();
            if deg.is_finite() && min.is_finite() && sec.is_finite() {
                let mut v = deg + min / 60.0 + sec / 3600.0;
                if let Some(rf) = ex.get_field(ref_tag, exif::In::PRIMARY) {
                    if rf.display_value().to_string().contains(neg_ref) {
                        v = -v;
                    }
                }
                return Some(v);
            }
        }
    }
    None
}

fn decode_exif_user_comment(bytes: &[u8]) -> Option<String> {
    if bytes.len() <= 8 {
        return None;
    }
    let prefix = &bytes[0..8];
    let body = &bytes[8..];
    if prefix.starts_with(b"UNICODE") {
        // Detect UTF-16BE vs UTF-16LE
        let u16s: Vec<u16> = if body.len() >= 2 && body[0] == 0 && body[1] != 0 {
            body.chunks_exact(2).map(|c| u16::from_be_bytes([c[0], c[1]])).collect()
        } else {
            body.chunks_exact(2).map(|c| u16::from_le_bytes([c[0], c[1]])).collect()
        };
        let s = String::from_utf16_lossy(&u16s).trim_matches('\0').trim().to_string();
        return if s.is_empty() { None } else { Some(s) };
    }
    let s = String::from_utf8_lossy(body).trim_matches('\0').trim().to_string();
    if s.is_empty() { None } else { Some(s) }
}

fn looks_like_ai_prompt(s: &str) -> bool {
    s.contains("Steps:") || s.contains("Negative prompt:") || s.contains("\"class_type\"") || s.contains("Sampler:") || s.len() > 24
}

fn extract_jpeg_icc(data: &[u8]) -> Option<Vec<u8>> {
    if data.len() < 4 || data[0] != 0xFF || data[1] != 0xD8 {
        return None;
    }
    let mut chunks: HashMap<u8, Vec<u8>> = HashMap::new();
    let mut total_chunks = 0u8;
    let mut pos = 2usize;
    while pos + 4 <= data.len() {
        if data[pos] != 0xFF {
            break;
        }
        while pos < data.len() && data[pos] == 0xFF {
            pos += 1;
        }
        if pos >= data.len() {
            break;
        }
        let marker = data[pos];
        pos += 1;
        if marker == 0xDA || marker == 0xD9 {
            break;
        }
        if (0xD0..=0xD7).contains(&marker) || marker == 0x01 {
            continue;
        }
        if pos + 2 > data.len() {
            break;
        }
        let seg_len = u16::from_be_bytes([data[pos], data[pos + 1]]) as usize;
        if seg_len < 2 || pos + seg_len > data.len() {
            break;
        }
        let payload = &data[pos + 2..pos + seg_len];
        if marker == 0xE2 && payload.len() > 14 && &payload[0..12] == b"ICC_PROFILE\0" {
            let seq = payload[12];
            let cnt = payload[13];
            if seq >= 1 && cnt >= 1 {
                total_chunks = cnt;
                chunks.insert(seq, payload[14..].to_vec());
            }
        }
        pos += seg_len;
    }
    if total_chunks == 0 || chunks.len() != total_chunks as usize {
        return None;
    }
    let mut out = Vec::new();
    for i in 1..=total_chunks {
        out.extend_from_slice(chunks.get(&i)?);
    }
    Some(out)
}

fn extract_png_chunks(data: &[u8]) -> (Option<Vec<u8>>, String, Option<Vec<u8>>) {
    let mut icc: Option<Vec<u8>> = None;
    let mut raw_exif: Option<Vec<u8>> = None;
    let mut prompt_parts: Vec<String> = Vec::new();
    let mut pos = 8usize;
    while pos + 12 <= data.len() {
        let len = u32::from_be_bytes([data[pos], data[pos + 1], data[pos + 2], data[pos + 3]]) as usize;
        let ctype = &data[pos + 4..pos + 8];
        let next = pos.saturating_add(12).saturating_add(len);
        if next > data.len() {
            break;
        }
        let payload = &data[pos + 8..pos + 8 + len];
        if ctype == b"iCCP" {
            if let Some(nul) = payload.iter().position(|&b| b == 0) {
                if nul + 2 <= payload.len() && payload[nul + 1] == 0 {
                    let mut dec = flate2::read::ZlibDecoder::new(&payload[nul + 2..]);
                    let mut buf = Vec::new();
                    if dec.read_to_end(&mut buf).is_ok() && !buf.is_empty() {
                        icc = Some(buf);
                    }
                }
            }
        } else if ctype == b"eXIf" {
            raw_exif = Some(payload.to_vec());
        } else if ctype == b"tEXt" {
            if let Some(nul) = payload.iter().position(|&b| b == 0) {
                let key = String::from_utf8_lossy(&payload[..nul]);
                let val = String::from_utf8_lossy(&payload[nul + 1..]);
                if matches!(key.as_ref(), "parameters" | "prompt" | "workflow" | "Comment" | "Description") && !val.trim().is_empty() {
                    prompt_parts.push(format!("{key}: {}", val.trim()));
                }
            }
        } else if ctype == b"iTXt" {
            if let Some(nul) = payload.iter().position(|&b| b == 0) {
                let key = String::from_utf8_lossy(&payload[..nul]);
                if matches!(key.as_ref(), "parameters" | "prompt" | "workflow" | "Comment" | "Description") && nul + 3 < payload.len() {
                    let comp_flag = payload[nul + 1];
                    let rest = &payload[nul + 3..];
                    // skip language tag\0 + translated keyword\0
                    if let Some(p1) = rest.iter().position(|&b| b == 0) {
                        let rest2 = &rest[p1 + 1..];
                        if let Some(p2) = rest2.iter().position(|&b| b == 0) {
                            let text_bytes = &rest2[p2 + 1..];
                            let val = if comp_flag == 1 {
                                let mut dec = flate2::read::ZlibDecoder::new(text_bytes);
                                let mut s = String::new();
                                let _ = dec.read_to_string(&mut s);
                                s
                            } else {
                                String::from_utf8_lossy(text_bytes).to_string()
                            };
                            if !val.trim().is_empty() {
                                prompt_parts.push(format!("{key}: {}", val.trim()));
                            }
                        }
                    }
                }
            }
        } else if ctype == b"IEND" {
            break;
        }
        pos = next;
    }
    (icc, prompt_parts.join("\n"), raw_exif)
}

// ---------- Pure-Rust AVIF Decoder (avif-parse 2.1 + rav1d 1.1) ----------

struct DecodedAv1Plane {
    w: usize,
    h: usize,
    bpc: u8,
    layout: u32,
    y: Vec<u16>,
    u: Vec<u16>,
    v: Vec<u16>,
    cw: usize,
    ch: usize,
    full_range: bool,
    matrix_coeffs: u32,
}

fn decode_av1_obu_rav1d(obu: &[u8]) -> Result<DecodedAv1Plane, String> {
    use rav1d::include::dav1d::data::Dav1dData;
    use rav1d::include::dav1d::dav1d::{Dav1dContext, Dav1dSettings};
    use rav1d::include::dav1d::headers::{
        DAV1D_PIXEL_LAYOUT_I400, DAV1D_PIXEL_LAYOUT_I420, DAV1D_PIXEL_LAYOUT_I422,
        DAV1D_PIXEL_LAYOUT_I444,
    };
    use rav1d::include::dav1d::picture::Dav1dPicture;

    if obu.is_empty() {
        return Err("empty AV1 OBU".to_string());
    }
    unsafe {
        let mut settings = std::mem::zeroed::<Dav1dSettings>();
        rav1d::src::lib::dav1d_default_settings(NonNull::new(&mut settings).unwrap());
        settings.n_threads = 4;
        settings.max_frame_delay = 1;
        settings.apply_grain = 1;

        let mut ctx: Option<Dav1dContext> = None;
        let rc = rav1d::src::lib::dav1d_open(
            NonNull::new(&mut ctx),
            NonNull::new(&mut settings),
        );
        if rc.0 < 0 || ctx.is_none() {
            return Err(format!("rav1d open failed: {}", rc.0));
        }

        let mut data = std::mem::zeroed::<Dav1dData>();
        let dst_ptr = rav1d::src::lib::dav1d_data_create(NonNull::new(&mut data), obu.len());
        if dst_ptr.is_null() {
            rav1d::src::lib::dav1d_close(NonNull::new(&mut ctx));
            return Err("rav1d data alloc failed".to_string());
        }
        std::ptr::copy_nonoverlapping(obu.as_ptr(), dst_ptr, obu.len());

        let send_rc = rav1d::src::lib::dav1d_send_data(ctx, NonNull::new(&mut data));
        if send_rc.0 < 0 {
            rav1d::src::lib::dav1d_data_unref(NonNull::new(&mut data));
            rav1d::src::lib::dav1d_close(NonNull::new(&mut ctx));
            return Err(format!("rav1d send_data failed: {}", send_rc.0));
        }

        let mut pic = std::mem::zeroed::<Dav1dPicture>();
        let mut got = false;
        for _ in 0..8 {
            let grc = rav1d::src::lib::dav1d_get_picture(ctx, NonNull::new(&mut pic));
            if grc.0 == 0 {
                got = true;
                break;
            }
            // -EAGAIN (-11): flush once by sending empty drain
            if grc.0 == -11 {
                continue;
            }
            break;
        }
        if !got {
            rav1d::src::lib::dav1d_close(NonNull::new(&mut ctx));
            return Err("rav1d produced no picture".to_string());
        }

        let w = pic.p.w.max(0) as usize;
        let h = pic.p.h.max(0) as usize;
        let bpc = pic.p.bpc.clamp(8, 12) as u8;
        let layout = pic.p.layout;
        if w == 0 || h == 0 || (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
            rav1d::src::lib::dav1d_picture_unref(NonNull::new(&mut pic));
            rav1d::src::lib::dav1d_close(NonNull::new(&mut ctx));
            return Err(format!("invalid AV1 dimensions {w}x{h}"));
        }

        let (full_range, matrix_coeffs) = if let Some(sh) = pic.seq_hdr {
            let sh_ref = sh.as_ref();
            (sh_ref.color_range != 0, sh_ref.mtrx)
        } else {
            (false, 1) // BT.709 default
        };

        let (cw, ch) = match layout {
            x if x == DAV1D_PIXEL_LAYOUT_I400 => (0, 0),
            x if x == DAV1D_PIXEL_LAYOUT_I420 => ((w + 1) / 2, (h + 1) / 2),
            x if x == DAV1D_PIXEL_LAYOUT_I422 => ((w + 1) / 2, h),
            x if x == DAV1D_PIXEL_LAYOUT_I444 => (w, h),
            _ => ((w + 1) / 2, (h + 1) / 2),
        };

        let copy_plane = |ptr_opt: Option<NonNull<std::ffi::c_void>>, stride: isize, pw: usize, ph: usize| -> Vec<u16> {
            let mut out = vec![0u16; pw * ph];
            let Some(ptr) = ptr_opt else { return out; };
            let base = ptr.as_ptr() as *const u8;
            if bpc == 8 {
                for row in 0..ph {
                    let src = base.offset(row as isize * stride);
                    let row_slice = std::slice::from_raw_parts(src, pw);
                    let dst_row = &mut out[row * pw..(row + 1) * pw];
                    for (d, &s) in dst_row.iter_mut().zip(row_slice.iter()) {
                        *d = s as u16;
                    }
                }
            } else {
                for row in 0..ph {
                    let src = base.offset(row as isize * stride) as *const u16;
                    let row_slice = std::slice::from_raw_parts(src, pw);
                    out[row * pw..(row + 1) * pw].copy_from_slice(row_slice);
                }
            }
            out
        };

        let y = copy_plane(pic.data[0], pic.stride[0], w, h);
        let u = if cw > 0 && ch > 0 { copy_plane(pic.data[1], pic.stride[1], cw, ch) } else { Vec::new() };
        let v = if cw > 0 && ch > 0 { copy_plane(pic.data[2], pic.stride[1], cw, ch) } else { Vec::new() };

        rav1d::src::lib::dav1d_picture_unref(NonNull::new(&mut pic));
        rav1d::src::lib::dav1d_close(NonNull::new(&mut ctx));

        Ok(DecodedAv1Plane { w, h, bpc, layout, y, u, v, cw, ch, full_range, matrix_coeffs })
    }
}

fn decode_avif_bgra(data: &[u8]) -> Result<(u32, u32, Vec<u8>, bool), String> {
    use rav1d::include::dav1d::headers::{
        DAV1D_PIXEL_LAYOUT_I400, DAV1D_PIXEL_LAYOUT_I420, DAV1D_PIXEL_LAYOUT_I422,
    };
    let mut cur = Cursor::new(data);
    let avif = avif_parse::read_avif(&mut cur).map_err(|e| format!("avif parse error: {e:?}"))?;
    let color = decode_av1_obu_rav1d(&avif.primary_item)?;
    let alpha_plane = if let Some(ref alpha_obu) = avif.alpha_item {
        decode_av1_obu_rav1d(alpha_obu).ok()
    } else {
        None
    };

    let w = color.w;
    let h = color.h;
    let max_val = ((1u32 << color.bpc) - 1) as f32;
    let half = (1u32 << (color.bpc - 1)) as f32;
    let y_off = if color.full_range { 0.0 } else { 16.0 * (1u32 << (color.bpc - 8)) as f32 };
    let y_scale = if color.full_range { 1.0 / max_val } else { 1.0 / (219.0 * (1u32 << (color.bpc - 8)) as f32) };
    let uv_scale = if color.full_range { 1.0 / max_val } else { 1.0 / (224.0 * (1u32 << (color.bpc - 8)) as f32) };

    // Matrix coefficients: 1=BT.709, 5/6=BT.601, 9=BT.2020, 0=Identity(GBR)
    let (kr, kb): (f32, f32) = match color.matrix_coeffs {
        5 | 6 => (0.299, 0.114),
        9 | 10 => (0.2627, 0.0593),
        _ => (0.2126, 0.0722),
    };
    let kg = 1.0 - kr - kb;
    let is_identity = color.matrix_coeffs == 0 && color.layout != DAV1D_PIXEL_LAYOUT_I400 && !color.u.is_empty();

    let mut out = vec![0u8; w * h * 4];
    let mut has_alpha = false;
    let a_max = alpha_plane.as_ref().map(|a| ((1u32 << a.bpc) - 1) as f32).unwrap_or(255.0);

    for row in 0..h {
        let crow = if color.layout == DAV1D_PIXEL_LAYOUT_I420 { (row / 2).min(color.ch.saturating_sub(1)) } else { row.min(color.ch.saturating_sub(1)) };
        for col in 0..w {
            let yi = row * w + col;
            let (rf, gf, bf) = if color.layout == DAV1D_PIXEL_LAYOUT_I400 || color.u.is_empty() {
                let l = ((color.y[yi] as f32 - y_off) * y_scale).clamp(0.0, 1.0);
                (l, l, l)
            } else {
                let ccol = if color.layout == DAV1D_PIXEL_LAYOUT_I420 || color.layout == DAV1D_PIXEL_LAYOUT_I422 {
                    (col / 2).min(color.cw.saturating_sub(1))
                } else {
                    col.min(color.cw.saturating_sub(1))
                };
                let ci = crow * color.cw + ccol;
                if is_identity {
                    // AV1 Identity matrix stores G in Y, B in U, R in V
                    let g = (color.y[yi] as f32 / max_val).clamp(0.0, 1.0);
                    let b = (color.u[ci] as f32 / max_val).clamp(0.0, 1.0);
                    let r = (color.v[ci] as f32 / max_val).clamp(0.0, 1.0);
                    (r, g, b)
                } else {
                    let yv = ((color.y[yi] as f32 - y_off) * y_scale).clamp(0.0, 1.0);
                    let cb = (color.u[ci] as f32 - half) * uv_scale;
                    let cr = (color.v[ci] as f32 - half) * uv_scale;
                    let r = (yv + 2.0 * (1.0 - kr) * cr).clamp(0.0, 1.0);
                    let b = (yv + 2.0 * (1.0 - kb) * cb).clamp(0.0, 1.0);
                    let g = (yv - (2.0 * kb * (1.0 - kb) * cb + 2.0 * kr * (1.0 - kr) * cr) / kg).clamp(0.0, 1.0);
                    (r, g, b)
                }
            };

            let a = if let Some(ref ap) = alpha_plane {
                let ar = row.min(ap.h.saturating_sub(1));
                let ac = col.min(ap.w.saturating_sub(1));
                ((ap.y[ar * ap.w + ac] as f32 / a_max) * 255.0).round().clamp(0.0, 255.0) as u8
            } else {
                255u8
            };
            if a != 255 {
                has_alpha = true;
            }
            let r8 = (rf * 255.0).round().clamp(0.0, 255.0) as u8;
            let g8 = (gf * 255.0).round().clamp(0.0, 255.0) as u8;
            let b8 = (bf * 255.0).round().clamp(0.0, 255.0) as u8;
            let di = yi * 4;
            if avif.premultiplied_alpha || a == 255 {
                out[di] = b8;
                out[di + 1] = g8;
                out[di + 2] = r8;
                out[di + 3] = a;
            } else {
                out[di] = premul_u8(b8, a);
                out[di + 1] = premul_u8(g8, a);
                out[di + 2] = premul_u8(r8, a);
                out[di + 3] = a;
            }
        }
    }
    Ok((w as u32, h as u32, out, has_alpha))
}

// ---------- JXL Helper ----------

fn render_jxl_frame_bgra(img: &jxl_oxide::JxlImage, frame_idx: usize) -> Result<(u32, u32, Vec<u8>, bool, u32), String> {
    let render = img
        .render_frame(frame_idx)
        .map_err(|e| format!("jxl render_frame({frame_idx}): {e}"))?;
    let fb = render.image_all_channels();
    let w = fb.width() as u32;
    let h = fb.height() as u32;
    let ch = fb.channels();
    let buf = fb.buf();
    let mut out = vec![0u8; (w as usize) * (h as usize) * 4];
    let mut has_alpha = false;
    let to_u8 = |v: f32| -> u8 { (v.clamp(0.0, 1.0) * 255.0 + 0.5) as u8 };

    match ch {
        1 => {
            for (i, &g) in buf.iter().enumerate() {
                let v = to_u8(g);
                let di = i * 4;
                out[di] = v;
                out[di + 1] = v;
                out[di + 2] = v;
                out[di + 3] = 255;
            }
        }
        2 => {
            for (i, px) in buf.chunks_exact(2).enumerate() {
                let a = to_u8(px[1]);
                if a != 255 { has_alpha = true; }
                let v = premul_u8(to_u8(px[0]), a);
                let di = i * 4;
                out[di] = v;
                out[di + 1] = v;
                out[di + 2] = v;
                out[di + 3] = a;
            }
        }
        3 => {
            for (i, px) in buf.chunks_exact(3).enumerate() {
                let di = i * 4;
                out[di] = to_u8(px[2]);
                out[di + 1] = to_u8(px[1]);
                out[di + 2] = to_u8(px[0]);
                out[di + 3] = 255;
            }
        }
        _ => {
            for (i, px) in buf.chunks_exact(ch).enumerate() {
                let a = to_u8(px[3]);
                if a != 255 { has_alpha = true; }
                let di = i * 4;
                out[di] = premul_u8(to_u8(px[2]), a);
                out[di + 1] = premul_u8(to_u8(px[1]), a);
                out[di + 2] = premul_u8(to_u8(px[0]), a);
                out[di + 3] = a;
            }
        }
    }
    let ticks = render.duration();
    let delay_ms = if ticks > 0 {
        if let Some(ref anim) = img.image_header().metadata.animation {
            let num = anim.tps_numerator.max(1) as u64;
            let den = anim.tps_denominator.max(1) as u64;
            ((ticks as u64 * den * 1000) / num).clamp(10, 60_000) as u32
        } else {
            100
        }
    } else {
        100
    };
    Ok((w, h, out, has_alpha, delay_ms))
}

// ---------- Fast Probe (Metadata, EXIF, ICC, AI Prompt) ----------

pub fn probe_image(data: &[u8]) -> Result<(ImageMetaJson, Vec<u8>), String> {
    let fmt = sniff_format(data);
    let mut meta = ImageMetaJson {
        width: 0,
        height: 0,
        kind: "static".to_string(),
        frame_count: 1,
        orientation: 1,
        bits_per_pixel: 32,
        has_alpha: false,
        is_hdr: false,
        format: fmt.label().to_string(),
        exif: ExifInfo::default(),
        gen_prompt: String::new(),
        has_icc: false,
    };
    let mut icc: Vec<u8> = Vec::new();

    match fmt {
        DetectedFormat::Svg | DetectedFormat::Svgz => {
            let (w, h) = svg::probe_svg_size(data)?;
            meta.width = w.ceil().max(1.0) as u32;
            meta.height = h.ceil().max(1.0) as u32;
            meta.kind = "vector".to_string();
            meta.has_alpha = true;
            return Ok((meta, icc));
        }
        DetectedFormat::Jpeg => {
            let mut dec = zune_jpeg::JpegDecoder::new(Cursor::new(data));
            dec.decode_headers().map_err(|e| format!("jpeg headers: {e:?}"))?;
            let (w, h) = dec.dimensions().ok_or("jpeg missing dimensions")?;
            meta.width = w as u32;
            meta.height = h as u32;
            meta.bits_per_pixel = 24;
            let (orient, ex, pr) = parse_exif_from_container(data);
            meta.orientation = orient;
            meta.exif = ex;
            meta.gen_prompt = pr;
            if let Some(p) = extract_jpeg_icc(data) {
                meta.has_icc = true;
                icc = p;
            }
            return Ok((meta, icc));
        }
        DetectedFormat::Png | DetectedFormat::Apng => {
            let dec = png::Decoder::new(Cursor::new(data));
            let reader = dec.read_info().map_err(|e| format!("png info: {e}"))?;
            let info = reader.info();
            meta.width = info.width;
            meta.height = info.height;
            meta.has_alpha = matches!(info.color_type, png::ColorType::Rgba | png::ColorType::GrayscaleAlpha) || info.trns.is_some();
            if let Some(ref ac) = info.animation_control {
                if ac.num_frames > 1 {
                    meta.kind = "animated".to_string();
                    meta.frame_count = ac.num_frames;
                    meta.format = "APNG".to_string();
                }
            }
            let (p_icc, prompt, raw_exif) = extract_png_chunks(data);
            if let Some(p) = p_icc {
                meta.has_icc = true;
                icc = p;
            }
            meta.gen_prompt = prompt;
            if let Some(ex_raw) = raw_exif {
                let (orient, ex, pr) = parse_exif_raw(&ex_raw);
                meta.orientation = orient;
                meta.exif = ex;
                if meta.gen_prompt.is_empty() {
                    meta.gen_prompt = pr;
                }
            }
            return Ok((meta, icc));
        }
        DetectedFormat::WebP => {
            let mut dec = image_webp::WebPDecoder::new(Cursor::new(data))
                .map_err(|e| format!("webp header: {e}"))?;
            let (w, h) = dec.dimensions();
            meta.width = w;
            meta.height = h;
            meta.has_alpha = dec.has_alpha();
            if dec.is_animated() && dec.num_frames() > 1 {
                meta.kind = "animated".to_string();
                meta.frame_count = dec.num_frames();
            }
            if let Ok(Some(p)) = dec.icc_profile() {
                meta.has_icc = true;
                icc = p;
            }
            if let Ok(Some(ex_raw)) = dec.exif_metadata() {
                let (orient, ex, pr) = parse_exif_raw(&ex_raw);
                meta.orientation = orient;
                meta.exif = ex;
                meta.gen_prompt = pr;
            }
            return Ok((meta, icc));
        }
        DetectedFormat::Gif => {
            let mut opts = gif::DecodeOptions::new();
            opts.set_color_output(gif::ColorOutput::Indexed);
            let mut dec = opts.read_info(Cursor::new(data)).map_err(|e| format!("gif header: {e}"))?;
            meta.width = dec.width() as u32;
            meta.height = dec.height() as u32;
            meta.has_alpha = true;
            let mut count = 0u32;
            while let Ok(Some(_)) = dec.read_next_frame() {
                count += 1;
                if count >= 2000 {
                    break;
                }
            }
            meta.frame_count = count.max(1);
            if count > 1 {
                meta.kind = "animated".to_string();
            }
            return Ok((meta, icc));
        }
        DetectedFormat::Jxl => {
            let img = jxl_oxide::JxlImage::builder()
                .read(Cursor::new(data))
                .map_err(|e| format!("jxl header: {e}"))?;
            meta.width = img.width();
            meta.height = img.height();
            meta.is_hdr = img.hdr_type().is_some();
            meta.has_alpha = !img.image_header().metadata.ec_info.is_empty();
            let nf = img.num_loaded_keyframes().max(1) as u32;
            meta.frame_count = nf;
            if img.image_header().metadata.animation.is_some() && nf > 1 {
                meta.kind = "animated".to_string();
            }
            if let Some(p) = img.original_icc() {
                meta.has_icc = true;
                icc = p.to_vec();
            }
            return Ok((meta, icc));
        }
        DetectedFormat::Avif => {
            if let Ok(sz) = imagesize::blob_size(data) {
                meta.width = sz.width as u32;
                meta.height = sz.height as u32;
            }
            let (orient, ex, pr) = parse_exif_from_container(data);
            meta.orientation = orient;
            meta.exif = ex;
            meta.gen_prompt = pr;
            return Ok((meta, icc));
        }
        DetectedFormat::Psd => {
            let psd_img = psd::Psd::from_bytes(data).map_err(|e| format!("psd parse: {e}"))?;
            meta.width = psd_img.width();
            meta.height = psd_img.height();
            meta.has_alpha = true;
            return Ok((meta, icc));
        }
        DetectedFormat::Tiff => {
            let (orient, ex, pr) = parse_exif_from_container(data);
            meta.orientation = orient;
            meta.exif = ex;
            meta.gen_prompt = pr;
            let mut dec = tiff::decoder::Decoder::new(Cursor::new(data))
                .map_err(|e| format!("tiff header: {e}"))?;
            let (w, h) = dec.dimensions().map_err(|e| format!("tiff dims: {e}"))?;
            meta.width = w;
            meta.height = h;
            let mut pages = 1u32;
            while dec.next_image().is_ok() && pages < 512 {
                pages += 1;
            }
            meta.frame_count = pages;
            if pages > 1 {
                meta.kind = "multipage".to_string();
            }
            return Ok((meta, icc));
        }
        _ => {
            if let Ok(sz) = imagesize::blob_size(data) {
                meta.width = sz.width as u32;
                meta.height = sz.height as u32;
                return Ok((meta, icc));
            }
            Err(format!("unsupported format for probe: {}", fmt.label()))
        }
    }
}

// ---------- Unified Static Decode (Premultiplied BGRA8888) ----------

pub fn decode_image_bgra(
    data: &[u8],
    max_dim: u32,
    frame_idx: u32,
) -> Result<(u32, u32, Vec<u8>, ImageMetaJson, Vec<u8>), String> {
    let fmt = sniff_format(data);
    let (mut meta, icc) = probe_image(data).unwrap_or_else(|_| {
        (
            ImageMetaJson {
                width: 0,
                height: 0,
                kind: "static".to_string(),
                frame_count: 1,
                orientation: 1,
                bits_per_pixel: 32,
                has_alpha: false,
                is_hdr: false,
                format: fmt.label().to_string(),
                exif: ExifInfo::default(),
                gen_prompt: String::new(),
                has_icc: false,
            },
            Vec::new(),
        )
    });

    let (w, h, bgra, has_alpha): (u32, u32, Vec<u8>, bool) = match fmt {
        DetectedFormat::Svg | DetectedFormat::Svgz => {
            let target = if max_dim > 0 { max_dim } else { 0 };
            let (w, h, px) = svg::render_svg_bgra(data, target, target, 100)?;
            (w, h, px, true)
        }
        DetectedFormat::Jpeg => {
            let mut dec = zune_jpeg::JpegDecoder::new(Cursor::new(data));
            let pixels = dec.decode().map_err(|e| format!("zune-jpeg: {e:?}"))?;
            let (w, h) = dec.dimensions().ok_or("jpeg missing dimensions")?;
            let cs = dec.input_colorspace().unwrap_or(zune_jpeg::zune_core::colorspace::ColorSpace::RGB);
            let bgra = match cs {
                zune_jpeg::zune_core::colorspace::ColorSpace::YCCK
                | zune_jpeg::zune_core::colorspace::ColorSpace::CMYK => {
                    cmyk_to_premul_bgra(&pixels, if icc.is_empty() { None } else { Some(&icc) })
                }
                zune_jpeg::zune_core::colorspace::ColorSpace::Luma => gray_to_premul_bgra(&pixels),
                _ => {
                    if pixels.len() == w * h * 4 {
                        rgba_to_premul_bgra(&pixels).0
                    } else if pixels.len() == w * h {
                        gray_to_premul_bgra(&pixels)
                    } else {
                        rgb_to_premul_bgra(&pixels)
                    }
                }
            };
            (w as u32, h as u32, bgra, false)
        }
        DetectedFormat::Png => {
            // Fast path via zune-png; fallback to png crate for edge bit depths
            let mut zdec = zune_png::PngDecoder::new(Cursor::new(data));
            match zdec.decode() {
                Ok(zune_png::zune_core::result::DecodingResult::U8(raw)) => {
                    let (w, h) = zdec.dimensions().ok_or("png dims")?;
                    let cs = zdec.colorspace().unwrap_or(zune_png::zune_core::colorspace::ColorSpace::RGBA);
                    let (bgra, alpha) = match cs {
                        zune_png::zune_core::colorspace::ColorSpace::RGBA => rgba_to_premul_bgra(&raw),
                        zune_png::zune_core::colorspace::ColorSpace::RGB => (rgb_to_premul_bgra(&raw), false),
                        zune_png::zune_core::colorspace::ColorSpace::LumaA => gray_alpha_to_premul_bgra(&raw),
                        zune_png::zune_core::colorspace::ColorSpace::Luma => (gray_to_premul_bgra(&raw), false),
                        _ => decode_png_crate_frame0(data)?,
                    };
                    (w as u32, h as u32, bgra, alpha)
                }
                _ => {
                    let (bgra, alpha, w, h) = decode_png_crate_full(data)?;
                    (w, h, bgra, alpha)
                }
            }
        }
        DetectedFormat::Apng => {
            let (bgra, alpha, w, h) = decode_png_crate_full(data)?;
            (w, h, bgra, alpha)
        }
        DetectedFormat::WebP => {
            let mut dec = image_webp::WebPDecoder::new(Cursor::new(data))
                .map_err(|e| format!("webp open: {e}"))?;
            let (w, h) = dec.dimensions();
            if (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
                return Err(format!("webp dimensions too large: {w}x{h}"));
            }
            let sz = dec.output_buffer_size().ok_or("webp buffer overflow")?;
            let mut raw = vec![0u8; sz];
            if dec.is_animated() {
                let target = frame_idx.min(dec.num_frames().saturating_sub(1));
                for _ in 0..=target {
                    dec.read_frame(&mut raw).map_err(|e| format!("webp frame: {e}"))?;
                }
            } else {
                dec.read_image(&mut raw).map_err(|e| format!("webp decode: {e}"))?;
            }
            let (bgra, alpha) = if dec.has_alpha() {
                rgba_to_premul_bgra(&raw)
            } else {
                (rgb_to_premul_bgra(&raw), false)
            };
            (w, h, bgra, alpha)
        }
        DetectedFormat::Gif => {
            let mut anim = open_gif_session(data)?;
            let target = (frame_idx as usize).min(anim.frame_count.saturating_sub(1) as usize);
            let mut frame_bgra = Vec::new();
            for _ in 0..=target {
                let (px, _) = anim.next_frame()?;
                frame_bgra = px;
            }
            (anim.width, anim.height, frame_bgra, true)
        }
        DetectedFormat::Jxl => {
            let img = jxl_oxide::JxlImage::builder()
                .read(Cursor::new(data))
                .map_err(|e| format!("jxl read: {e}"))?;
            let idx = (frame_idx as usize).min(img.num_loaded_keyframes().saturating_sub(1));
            let (w, h, px, alpha, _) = render_jxl_frame_bgra(&img, idx)?;
            (w, h, px, alpha)
        }
        DetectedFormat::Avif => {
            decode_avif_bgra(data)?
        }
        DetectedFormat::Psd => {
            let psd_img = psd::Psd::from_bytes(data).map_err(|e| format!("psd decode: {e}"))?;
            let w = psd_img.width();
            let h = psd_img.height();
            if (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
                return Err(format!("psd dimensions too large: {w}x{h}"));
            }
            let rgba = psd_img.rgba();
            let (bgra, alpha) = rgba_to_premul_bgra(&rgba);
            (w, h, bgra, alpha)
        }
        DetectedFormat::Tiff => {
            let mut dec = tiff::decoder::Decoder::new(Cursor::new(data))
                .map_err(|e| format!("tiff open: {e}"))?;
            for _ in 0..frame_idx {
                if dec.next_image().is_err() {
                    break;
                }
            }
            let (w, h) = dec.dimensions().map_err(|e| format!("tiff dims: {e}"))?;
            if (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
                return Err(format!("tiff dimensions too large: {w}x{h}"));
            }
            let res = dec.read_image().map_err(|e| format!("tiff read: {e}"))?;
            let ct = dec.colortype().map_err(|e| format!("tiff colortype: {e}"))?;
            let (bgra, alpha) = tiff_result_to_premul_bgra(res, ct, w as usize, h as usize, &icc)?;
            (w, h, bgra, alpha)
        }
        _ => {
            let dyn_img = image::load_from_memory(data).map_err(|e| format!("image decode: {e}"))?;
            let rgba = dyn_img.to_rgba8();
            let (w, h) = rgba.dimensions();
            let (bgra, alpha) = rgba_to_premul_bgra(rgba.as_raw());
            (w, h, bgra, alpha)
        }
    };

    meta.width = w;
    meta.height = h;
    meta.has_alpha = has_alpha;

    let (fw, fh, final_bgra) = downscale_premul_bgra(&bgra, w, h, max_dim);
    // Clear icc if CMYK was already transformed on CPU
    if matches!(fmt, DetectedFormat::Jpeg) && meta.has_icc {
        // Keep icc for GPU ColorManagement on RGB JPEGs
    }
    Ok((fw, fh, final_bgra, meta, icc))
}

fn decode_png_crate_frame0(data: &[u8]) -> Result<(Vec<u8>, bool), String> {
    let (bgra, alpha, _, _) = decode_png_crate_full(data)?;
    Ok((bgra, alpha))
}

fn decode_png_crate_full(data: &[u8]) -> Result<(Vec<u8>, bool, u32, u32), String> {
    let mut dec = png::Decoder::new(Cursor::new(data));
    dec.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    let mut reader = dec.read_info().map_err(|e| format!("png read_info: {e}"))?;
    let mut buf = vec![0u8; reader.output_buffer_size().ok_or("png output size overflow")?];
    let info = reader.next_frame(&mut buf).map_err(|e| format!("png next_frame: {e}"))?;
    let bytes = &buf[..info.buffer_size()];
    let (bgra, alpha) = match info.color_type {
        png::ColorType::Rgba => rgba_to_premul_bgra(bytes),
        png::ColorType::Rgb => (rgb_to_premul_bgra(bytes), false),
        png::ColorType::GrayscaleAlpha => gray_alpha_to_premul_bgra(bytes),
        png::ColorType::Grayscale => (gray_to_premul_bgra(bytes), false),
        _ => return Err("unexpected expanded png color type".to_string()),
    };
    Ok((bgra, alpha, info.width, info.height))
}

fn tiff_result_to_premul_bgra(
    res: tiff::decoder::DecodingResult,
    ct: tiff::ColorType,
    w: usize,
    h: usize,
    icc: &[u8],
) -> Result<(Vec<u8>, bool), String> {
    let u8_buf: Vec<u8> = match res {
        tiff::decoder::DecodingResult::U8(v) => v,
        tiff::decoder::DecodingResult::U16(v) => v.into_iter().map(|x| (x >> 8) as u8).collect(),
        tiff::decoder::DecodingResult::F32(v) => v.into_iter().map(|x| (x.clamp(0.0, 1.0) * 255.0 + 0.5) as u8).collect(),
        _ => return Err("unsupported tiff sample format".to_string()),
    };
    match ct {
        tiff::ColorType::RGBA(_) => Ok(rgba_to_premul_bgra(&u8_buf)),
        tiff::ColorType::RGB(_) => Ok((rgb_to_premul_bgra(&u8_buf), false)),
        tiff::ColorType::Gray(_) => Ok((gray_to_premul_bgra(&u8_buf), false)),
        tiff::ColorType::GrayA(_) => Ok(gray_alpha_to_premul_bgra(&u8_buf)),
        tiff::ColorType::CMYK(_) => Ok((cmyk_to_premul_bgra(&u8_buf, if icc.is_empty() { None } else { Some(icc) }), false)),
        _ => {
            if u8_buf.len() == w * h * 4 {
                Ok(rgba_to_premul_bgra(&u8_buf))
            } else if u8_buf.len() == w * h * 3 {
                Ok((rgb_to_premul_bgra(&u8_buf), false))
            } else {
                Err(format!("unsupported tiff color type: {ct:?}"))
            }
        }
    }
}

// ---------- CPU ICC Color Transform Helper (moxcms 0.8) ----------

pub fn apply_icc_bgra(bgra: &[u8], src_icc: &[u8], dst_icc: Option<&[u8]>) -> Result<Vec<u8>, String> {
    if bgra.len() % 4 != 0 {
        return Err("invalid bgra buffer length".to_string());
    }
    let src_prof = moxcms::ColorProfile::new_from_slice(src_icc)
        .map_err(|e| format!("invalid source ICC: {e:?}"))?;
    let dst_prof = if let Some(d) = dst_icc {
        moxcms::ColorProfile::new_from_slice(d).unwrap_or_else(|_| moxcms::ColorProfile::new_srgb())
    } else {
        moxcms::ColorProfile::new_srgb()
    };
    let xf = src_prof
        .create_transform_8bit(
            moxcms::Layout::Rgba,
            &dst_prof,
            moxcms::Layout::Rgba,
            moxcms::TransformOptions::default(),
        )
        .map_err(|e| format!("create ICC transform: {e:?}"))?;

    // Unpremultiply BGRA -> straight RGBA -> ICC -> premul BGRA
    let mut straight = vec![0u8; bgra.len()];
    for (s, d) in bgra.chunks_exact(4).zip(straight.chunks_exact_mut(4)) {
        let a = s[3];
        if a == 255 {
            d[0] = s[2];
            d[1] = s[1];
            d[2] = s[0];
            d[3] = 255;
        } else if a > 0 {
            let inv = 255.0 / a as f32;
            d[0] = ((s[2] as f32 * inv).min(255.0)) as u8;
            d[1] = ((s[1] as f32 * inv).min(255.0)) as u8;
            d[2] = ((s[0] as f32 * inv).min(255.0)) as u8;
            d[3] = a;
        }
    }
    let mut mapped = vec![0u8; bgra.len()];
    xf.transform(&straight, &mut mapped)
        .map_err(|e| format!("ICC transform failed: {e:?}"))?;
    Ok(rgba_to_premul_bgra(&mapped).0)
}

// ---------- Streaming Animation Decoder (GIF / WebP / APNG / JXL) ----------

#[derive(Debug, Clone, Serialize)]
pub struct AnimInfoJson {
    pub width: u32,
    pub height: u32,
    pub frame_count: u32,
    pub loop_count: u32,
    pub format: String,
}

enum AnimBackend {
    Gif {
        data: Vec<u8>,
        dec: Option<gif::Decoder<Cursor<Vec<u8>>>>,
        canvas: Vec<u8>,       // straight RGBA
        prev_backup: Vec<u8>,  // lazily populated when Dispose::Previous
        prev_dispose: gif::DisposalMethod,
        prev_rect: (usize, usize, usize, usize),
    },
    WebP {
        data: Vec<u8>,
        dec: image_webp::WebPDecoder<Cursor<Vec<u8>>>,
        has_alpha: bool,
        scratch: Vec<u8>,
    },
    Apng {
        data: Vec<u8>,
        reader: Option<png::Reader<Cursor<Vec<u8>>>>,
        canvas: Vec<u8>,      // straight RGBA
        prev_backup: Vec<u8>,
        prev_dispose: png::DisposeOp,
        prev_rect: (usize, usize, usize, usize),
        frame_buf: Vec<u8>,
    },
    Jxl {
        img: jxl_oxide::JxlImage,
    },
}

struct AnimSession {
    width: u32,
    height: u32,
    frame_count: u32,
    loop_count: u32,
    format: String,
    cur_idx: u32,
    backend: AnimBackend,
}

static ANIM_NEXT_ID: AtomicU64 = AtomicU64::new(1);
static ANIM_SESSIONS: LazyLock<Mutex<HashMap<u64, AnimSession>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

fn open_gif_session(data: &[u8]) -> Result<AnimSession, String> {
    // Quick frame count pass using indexed mode (no RGBA expansion)
    let mut opts = gif::DecodeOptions::new();
    opts.set_color_output(gif::ColorOutput::Indexed);
    let mut probe = opts.read_info(Cursor::new(data)).map_err(|e| format!("gif open: {e}"))?;
    let w = probe.width() as u32;
    let h = probe.height() as u32;
    if w == 0 || h == 0 || (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
        return Err(format!("invalid gif dims {w}x{h}"));
    }
    let mut count = 0u32;
    while let Ok(Some(_)) = probe.read_next_frame() {
        count += 1;
        if count >= 4096 {
            break;
        }
    }
    let mut sess = AnimSession {
        width: w,
        height: h,
        frame_count: count.max(1),
        loop_count: 0,
        format: "GIF".to_string(),
        cur_idx: 0,
        backend: AnimBackend::Gif {
            data: data.to_vec(),
            dec: None,
            canvas: vec![0u8; (w as usize) * (h as usize) * 4],
            prev_backup: Vec::new(),
            prev_dispose: gif::DisposalMethod::Keep,
            prev_rect: (0, 0, 0, 0),
        },
    };
    sess.reset_backend()?;
    Ok(sess)
}

fn open_webp_session(data: &[u8]) -> Result<AnimSession, String> {
    let owned = data.to_vec();
    let dec = image_webp::WebPDecoder::new(Cursor::new(owned.clone()))
        .map_err(|e| format!("webp anim open: {e}"))?;
    let (w, h) = dec.dimensions();
    if w == 0 || h == 0 || (w as u64) * (h as u64) > MAX_DECODE_PIXELS {
        return Err(format!("invalid webp dims {w}x{h}"));
    }
    let has_alpha = dec.has_alpha();
    let frame_count = dec.num_frames().max(1);
    let loop_count = match dec.loop_count() {
        image_webp::LoopCount::Forever => 0,
        image_webp::LoopCount::Times(n) => n.get() as u32,
    };
    let sz = dec.output_buffer_size().ok_or("webp output size overflow")?;
    Ok(AnimSession {
        width: w,
        height: h,
        frame_count,
        loop_count,
        format: "WebP".to_string(),
        cur_idx: 0,
        backend: AnimBackend::WebP {
            data: owned,
            dec,
            has_alpha,
            scratch: vec![0u8; sz],
        },
    })
}

fn open_apng_session(data: &[u8]) -> Result<AnimSession, String> {
    let mut dec = png::Decoder::new(Cursor::new(data.to_vec()));
    dec.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    let reader = dec.read_info().map_err(|e| format!("apng open: {e}"))?;
    let w = reader.info().width;
    let h = reader.info().height;
    let (frame_count, loop_count) = reader
        .info()
        .animation_control
        .as_ref()
        .map(|ac| (ac.num_frames.max(1), ac.num_plays))
        .unwrap_or((1, 0));
    let buf_sz = reader.output_buffer_size().ok_or("apng buffer overflow")?;
    Ok(AnimSession {
        width: w,
        height: h,
        frame_count,
        loop_count,
        format: "APNG".to_string(),
        cur_idx: 0,
        backend: AnimBackend::Apng {
            data: data.to_vec(),
            reader: Some(reader),
            canvas: vec![0u8; (w as usize) * (h as usize) * 4],
            prev_backup: Vec::new(),
            prev_dispose: png::DisposeOp::None,
            prev_rect: (0, 0, 0, 0),
            frame_buf: vec![0u8; buf_sz],
        },
    })
}

fn open_jxl_session(data: &[u8]) -> Result<AnimSession, String> {
    let img = jxl_oxide::JxlImage::builder()
        .read(Cursor::new(data))
        .map_err(|e| format!("jxl anim open: {e}"))?;
    let w = img.width();
    let h = img.height();
    let frame_count = img.num_loaded_keyframes().max(1) as u32;
    let loop_count = img
        .image_header()
        .metadata
        .animation
        .as_ref()
        .map(|a| a.num_loops)
        .unwrap_or(0);
    Ok(AnimSession {
        width: w,
        height: h,
        frame_count,
        loop_count,
        format: "JXL".to_string(),
        cur_idx: 0,
        backend: AnimBackend::Jxl { img },
    })
}

impl AnimSession {
    fn reset_backend(&mut self) -> Result<(), String> {
        self.cur_idx = 0;
        match &mut self.backend {
            AnimBackend::Gif { data, dec, canvas, prev_backup, prev_dispose, prev_rect } => {
                let mut opts = gif::DecodeOptions::new();
                opts.set_color_output(gif::ColorOutput::RGBA);
                let d = opts.read_info(Cursor::new(data.clone())).map_err(|e| format!("gif reset: {e}"))?;
                *dec = Some(d);
                canvas.fill(0);
                prev_backup.clear();
                *prev_dispose = gif::DisposalMethod::Keep;
                *prev_rect = (0, 0, 0, 0);
            }
            AnimBackend::WebP { data, dec, .. } => {
                *dec = image_webp::WebPDecoder::new(Cursor::new(data.clone()))
                    .map_err(|e| format!("webp reset: {e}"))?;
            }
            AnimBackend::Apng { data, reader, canvas, prev_backup, prev_dispose, prev_rect, .. } => {
                let mut d = png::Decoder::new(Cursor::new(data.clone()));
                d.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
                *reader = Some(d.read_info().map_err(|e| format!("apng reset: {e}"))?);
                canvas.fill(0);
                prev_backup.clear();
                *prev_dispose = png::DisposeOp::None;
                *prev_rect = (0, 0, 0, 0);
            }
            AnimBackend::Jxl { .. } => {}
        }
        Ok(())
    }

    fn next_frame(&mut self) -> Result<(Vec<u8>, u32), String> {
        let cw = self.width as usize;
        let ch = self.height as usize;

        match &mut self.backend {
            AnimBackend::Gif { dec, canvas, prev_backup, prev_dispose, prev_rect, .. } => {
                // Apply previous frame disposal
                match *prev_dispose {
                    gif::DisposalMethod::Background => {
                        let (x0, y0, x1, y1) = *prev_rect;
                        for y in y0..y1 {
                            let row = y * cw * 4;
                            canvas[row + x0 * 4..row + x1 * 4].fill(0);
                        }
                    }
                    gif::DisposalMethod::Previous => {
                        if prev_backup.len() == canvas.len() {
                            canvas.copy_from_slice(prev_backup);
                        }
                    }
                    _ => {}
                }
                let frame_opt = dec
                    .as_mut()
                    .ok_or("gif decoder closed")?
                    .read_next_frame()
                    .map_err(|e| format!("gif frame: {e}"))?;
                let Some(frame) = frame_opt else {
                    // Wrap around to frame 0
                    self.reset_backend()?;
                    return self.next_frame();
                };
                if frame.dispose == gif::DisposalMethod::Previous {
                    if prev_backup.len() != canvas.len() {
                        *prev_backup = canvas.clone();
                    } else {
                        prev_backup.copy_from_slice(canvas);
                    }
                }
                let left = frame.left as usize;
                let top = frame.top as usize;
                let fw = frame.width as usize;
                let fh = frame.height as usize;
                let x1 = (left + fw).min(cw);
                let y1 = (top + fh).min(ch);
                for y in top..y1 {
                    let sy = y - top;
                    for x in left..x1 {
                        let sx = x - left;
                        let si = (sy * fw + sx) * 4;
                        if si + 4 <= frame.buffer.len() && frame.buffer[si + 3] > 0 {
                            let di = (y * cw + x) * 4;
                            canvas[di..di + 4].copy_from_slice(&frame.buffer[si..si + 4]);
                        }
                    }
                }
                *prev_dispose = frame.dispose;
                *prev_rect = (left.min(cw), top.min(ch), x1, y1);
                let mut delay_ms = (frame.delay as u32) * 10;
                if delay_ms < 20 {
                    delay_ms = 100; // HTML5/browser GIF timing normalization
                }
                self.cur_idx = (self.cur_idx + 1) % self.frame_count.max(1);
                Ok((rgba_to_premul_bgra(canvas).0, delay_ms))
            }
            AnimBackend::WebP { dec, has_alpha, scratch, .. } => {
                let res = dec.read_frame(scratch);
                let delay_ms = match res {
                    Ok(d) => d,
                    Err(image_webp::DecodingError::NoMoreFrames) => {
                        dec.reset_animation();
                        self.cur_idx = 0;
                        dec.read_frame(scratch).map_err(|e| format!("webp frame0: {e}"))?
                    }
                    Err(e) => return Err(format!("webp frame: {e}")),
                };
                let bgra = if *has_alpha {
                    rgba_to_premul_bgra(scratch).0
                } else {
                    rgb_to_premul_bgra(scratch)
                };
                self.cur_idx = (self.cur_idx + 1) % self.frame_count.max(1);
                let norm_delay = if delay_ms < 10 { 100 } else { delay_ms };
                Ok((bgra, norm_delay))
            }
            AnimBackend::Apng { reader, canvas, prev_backup, prev_dispose, prev_rect, frame_buf, .. } => {
                match *prev_dispose {
                    png::DisposeOp::Background => {
                        let (x0, y0, x1, y1) = *prev_rect;
                        for y in y0..y1 {
                            let row = y * cw * 4;
                            canvas[row + x0 * 4..row + x1 * 4].fill(0);
                        }
                    }
                    png::DisposeOp::Previous => {
                        if prev_backup.len() == canvas.len() {
                            canvas.copy_from_slice(prev_backup);
                        }
                    }
                    _ => {}
                }
                let rdr = reader.as_mut().ok_or("apng reader closed")?;
                let fc = rdr.info().frame_control().cloned();
                let info = match rdr.next_frame(frame_buf) {
                    Ok(i) => i,
                    Err(_) => {
                        self.reset_backend()?;
                        return self.next_frame();
                    }
                };
                let (x_off, y_off, fw, fh, dispose, blend, delay_ms) = if let Some(f) = fc {
                    let den = if f.delay_den == 0 { 100u32 } else { f.delay_den as u32 };
                    let ms = ((f.delay_num as u32) * 1000 / den).max(16);
                    (f.x_offset as usize, f.y_offset as usize, f.width as usize, f.height as usize, f.dispose_op, f.blend_op, ms)
                } else {
                    (0, 0, info.width as usize, info.height as usize, png::DisposeOp::None, png::BlendOp::Source, 100)
                };
                if dispose == png::DisposeOp::Previous {
                    if prev_backup.len() != canvas.len() {
                        *prev_backup = canvas.clone();
                    } else {
                        prev_backup.copy_from_slice(canvas);
                    }
                }
                let src_bytes = &frame_buf[..info.buffer_size()];
                let x1 = (x_off + fw).min(cw);
                let y1 = (y_off + fh).min(ch);
                let bpp = match info.color_type {
                    png::ColorType::Rgba => 4usize,
                    png::ColorType::Rgb => 3,
                    png::ColorType::GrayscaleAlpha => 2,
                    _ => 1,
                };
                for y in y_off..y1 {
                    let sy = y - y_off;
                    for x in x_off..x1 {
                        let sx = x - x_off;
                        let si = (sy * fw + sx) * bpp;
                        let (sr, sg, sb, sa) = match bpp {
                            4 => (src_bytes[si], src_bytes[si + 1], src_bytes[si + 2], src_bytes[si + 3]),
                            3 => (src_bytes[si], src_bytes[si + 1], src_bytes[si + 2], 255),
                            2 => (src_bytes[si], src_bytes[si], src_bytes[si], src_bytes[si + 1]),
                            _ => (src_bytes[si], src_bytes[si], src_bytes[si], 255),
                        };
                        let di = (y * cw + x) * 4;
                        if blend == png::BlendOp::Source || sa == 255 {
                            canvas[di] = sr;
                            canvas[di + 1] = sg;
                            canvas[di + 2] = sb;
                            canvas[di + 3] = sa;
                        } else if sa > 0 {
                            let da = canvas[di + 3] as u32;
                            let sa32 = sa as u32;
                            let inv = 255 - sa32;
                            let out_a = sa32 + (da * inv + 127) / 255;
                            if out_a > 0 {
                                canvas[di] = ((sr as u32 * sa32 + canvas[di] as u32 * da * inv / 255) / out_a).min(255) as u8;
                                canvas[di + 1] = ((sg as u32 * sa32 + canvas[di + 1] as u32 * da * inv / 255) / out_a).min(255) as u8;
                                canvas[di + 2] = ((sb as u32 * sa32 + canvas[di + 2] as u32 * da * inv / 255) / out_a).min(255) as u8;
                                canvas[di + 3] = out_a.min(255) as u8;
                            }
                        }
                    }
                }
                *prev_dispose = dispose;
                *prev_rect = (x_off.min(cw), y_off.min(ch), x1, y1);
                self.cur_idx = (self.cur_idx + 1) % self.frame_count.max(1);
                Ok((rgba_to_premul_bgra(canvas).0, delay_ms))
            }
            AnimBackend::Jxl { img } => {
                let idx = (self.cur_idx as usize) % self.frame_count.max(1) as usize;
                let (_, _, bgra, _, delay_ms) = render_jxl_frame_bgra(img, idx)?;
                self.cur_idx = ((idx + 1) as u32) % self.frame_count.max(1);
                Ok((bgra, delay_ms))
            }
        }
    }
}

pub fn anim_open(data: &[u8]) -> Result<(u64, AnimInfoJson), String> {
    let fmt = sniff_format(data);
    let sess = match fmt {
        DetectedFormat::Gif => open_gif_session(data)?,
        DetectedFormat::WebP => open_webp_session(data)?,
        DetectedFormat::Apng => open_apng_session(data)?,
        DetectedFormat::Jxl => open_jxl_session(data)?,
        _ => return Err(format!("format {} does not support streaming animation", fmt.label())),
    };
    let info = AnimInfoJson {
        width: sess.width,
        height: sess.height,
        frame_count: sess.frame_count,
        loop_count: sess.loop_count,
        format: sess.format.clone(),
    };
    let id = ANIM_NEXT_ID.fetch_add(1, Ordering::Relaxed);
    ANIM_SESSIONS.lock().unwrap().insert(id, sess);
    Ok((id, info))
}

pub fn anim_next_frame(handle: u64) -> Result<(u32, u32, u32, u32, Vec<u8>), String> {
    let mut map = ANIM_SESSIONS.lock().unwrap();
    let sess = map.get_mut(&handle).ok_or("invalid anim handle")?;
    let frame_idx = sess.cur_idx;
    let (bgra, delay_ms) = sess.next_frame()?;
    Ok((sess.width, sess.height, delay_ms, frame_idx, bgra))
}

pub fn anim_seek(handle: u64, target_idx: u32) -> Result<(u32, u32, u32, u32, Vec<u8>), String> {
    let mut map = ANIM_SESSIONS.lock().unwrap();
    let sess = map.get_mut(&handle).ok_or("invalid anim handle")?;
    let target = target_idx % sess.frame_count.max(1);
    if matches!(sess.backend, AnimBackend::Jxl { .. }) {
        sess.cur_idx = target;
        let (bgra, delay_ms) = sess.next_frame()?;
        return Ok((sess.width, sess.height, delay_ms, target, bgra));
    }
    sess.reset_backend()?;
    let mut last_bgra = Vec::new();
    let mut last_delay = 100u32;
    for _ in 0..=target {
        let (px, d) = sess.next_frame()?;
        last_bgra = px;
        last_delay = d;
    }
    Ok((sess.width, sess.height, last_delay, target, last_bgra))
}

pub fn anim_close(handle: u64) -> Result<(), String> {
    ANIM_SESSIONS.lock().unwrap().remove(&handle);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::codec;

    #[test]
    fn test_imgcodec_webp_gif_svg_png_roundtrip() {
        // 1. Encode lossless WebP and decode via imgcodec
        let w = 24u32;
        let h = 16u32;
        let mut bgra = vec![0u8; (w * h * 4) as usize];
        for px in bgra.chunks_exact_mut(4) {
            px[0] = 200; // B
            px[1] = 100; // G
            px[2] = 50;  // R
            px[3] = 255; // A
        }
        let webp = codec::encode_webp_bgra(&bgra, w, h, 100, None).expect("encode webp");
        assert_eq!(sniff_format(&webp), DetectedFormat::WebP);
        let (dw, dh, out, meta, _) = decode_image_bgra(&webp, 0, 0).expect("decode webp");
        assert_eq!((dw, dh), (w, h));
        assert_eq!(meta.format, "WebP");
        assert_eq!(&out[0..4], &[200, 100, 50, 255]);

        // 2. Encode 2-frame GIF and stream via anim_open / anim_next_frame / anim_seek
        let gh = codec::gif_begin(16, 16, 0).expect("gif begin");
        let f1 = vec![255, 0, 0, 255].repeat(16 * 16);
        let f2 = vec![0, 255, 0, 255].repeat(16 * 16);
        codec::gif_add_frame_bgra(gh, &f1, 5, 10).expect("f1");
        codec::gif_add_frame_bgra(gh, &f2, 8, 10).expect("f2");
        let gif_bytes = codec::gif_finish(gh).expect("gif finish");
        assert_eq!(sniff_format(&gif_bytes), DetectedFormat::Gif);
        let (ah, ainfo) = anim_open(&gif_bytes).expect("anim open");
        assert_eq!(ainfo.frame_count, 2);
        let (aw, ah2, d0, idx0, px0) = anim_next_frame(ah).expect("frame 0");
        assert_eq!((aw, ah2, idx0), (16, 16, 0));
        assert!(d0 >= 20);
        assert_eq!(px0.len(), 16 * 16 * 4);
        let (_, _, _, idx1, _) = anim_next_frame(ah).expect("frame 1");
        assert_eq!(idx1, 1);
        let (_, _, _, idx_seek, _) = anim_seek(ah, 0).expect("seek 0");
        assert_eq!(idx_seek, 0);
        anim_close(ah).expect("close");

        // 3. SVG & SVGZ cached vector tree viewport render
        let svg_doc = br##"<svg xmlns="http://www.w3.org/2000/svg" width="100" height="50"><rect width="100" height="50" fill="#336699"/></svg>"##;
        assert_eq!(sniff_format(svg_doc), DetectedFormat::Svg);
        let (sh, sw, sh_h) = svg::svg_open(svg_doc).expect("svg open");
        assert_eq!((sw as u32, sh_h as u32), (100, 50));
        let (rw, rh, spx) = svg::svg_render_viewport(sh, 200, 100, 0.0, 0.0, 2.0).expect("svg render");
        assert_eq!((rw, rh), (200, 100));
        assert_eq!(&spx[0..4], &[0x99, 0x66, 0x33, 0xFF]);
        svg::svg_close(sh).expect("svg close");

        // 4. Downscale box filter cap check
        let (tw, th, tpx, _, _) = decode_image_bgra(&webp, 12, 0).expect("decode thumb");
        assert_eq!((tw, th), (12, 8));
        assert_eq!(tpx.len(), 12 * 8 * 4);
    }
}
