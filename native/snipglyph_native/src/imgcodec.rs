use std::collections::HashMap;
use std::io::{Cursor, Read};
use std::ptr::NonNull;

use flate2::read::GzDecoder;
use rayon::prelude::*;
use serde::Serialize;
use zune_jpeg::zune_core::{
    colorspace::ColorSpace,
    options::{DecoderOptions, JpegScale},
};

use crate::pixels::{self, premul_u8};
use crate::{anim, png_fast, svg};

pub(crate) const MAX_DECODE_PIXELS: u64 = 200_000_000; // 200 MP hard OOM safety cap

pub(crate) fn check_size(what: &str, w: u32, h: u32) -> Result<(), String> {
    if w == 0 || h == 0 || w as u64 * h as u64 > MAX_DECODE_PIXELS {
        return Err(format!("unsupported {what} dimensions {w}x{h}"));
    }
    Ok(())
}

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
    let a_max = alpha_plane.as_ref().map(|a| ((1u32 << a.bpc) - 1) as f32).unwrap_or(255.0);

    let convert_row = |(row, out): (usize, &mut [u8])| {
        let mut has_alpha = false;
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
            let di = col * 4;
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
        has_alpha
    };
    let has_alpha = out.par_chunks_mut(w * 4).enumerate().map(convert_row).reduce(|| false, |a, b| a | b);
    Ok((w as u32, h as u32, out, has_alpha))
}

// ---------- JXL Helper ----------

pub(crate) fn render_jxl_frame_bgra(img: &jxl_oxide::JxlImage, frame_idx: usize) -> Result<(u32, u32, Vec<u8>, bool, u32), String> {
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
            let dec = gif::Decoder::new(data).map_err(|e| format!("gif header: {e}"))?;
            meta.width = dec.width() as u32;
            meta.height = dec.height() as u32;
            meta.has_alpha = true;
            meta.frame_count = anim::count_gif_frames(data)?.max(1);
            if meta.frame_count > 1 {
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
            let size = imagesize::blob_size(data).map_err(|e| format!("psd header: {e}"))?;
            meta.width = size.width as u32;
            meta.height = size.height as u32;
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

struct Decoded {
    /// Size of the image in the file.
    image: (u32, u32),
    /// Size of `bgra`, which decoders that can scale make smaller.
    size: (u32, u32),
    bgra: Vec<u8>,
    has_alpha: bool,
}

impl Decoded {
    fn full(w: u32, h: u32, bgra: Vec<u8>, has_alpha: bool) -> Self {
        Self { image: (w, h), size: (w, h), bgra, has_alpha }
    }
}

/// Decodes a JPEG through the smallest DCT scale that covers `max_dim`; the flag says whether it is CMYK.
fn decode_jpeg(data: &[u8], max_dim: u32) -> Result<(Decoded, bool), String> {
    let options = DecoderOptions::default().set_max_width(1 << 16).set_max_height(1 << 16);
    let mut dec = zune_jpeg::JpegDecoder::new_with_options(Cursor::new(data), options);
    dec.decode_headers().map_err(|e| format!("jpeg headers: {e:?}"))?;
    let (w, h) = dec.dimensions().ok_or("jpeg missing dimensions")?;
    let image = (w as u32, h as u32);
    check_size("jpeg", image.0, image.1)?;
    let target = pixels::fit_within(image.0, image.1, max_dim);
    let covers = |(scale, _): &(JpegScale, f64)| {
        dec.scaled_dimensions(*scale)
            .is_some_and(|(w, h)| w >= target.0 as usize && h >= target.1 as usize)
    };
    let (scale, shrink) = [(JpegScale::Eighth, 8.0), (JpegScale::Quarter, 4.0), (JpegScale::Half, 2.0)]
        .into_iter()
        .find(covers)
        .map_or((None, 1.0), |(scale, shrink)| (Some(scale), shrink));
    let is_cmyk = matches!(dec.input_colorspace(), Some(ColorSpace::CMYK | ColorSpace::YCCK));
    dec.set_options(options.jpeg_set_out_colorspace(ColorSpace::RGBA).jpeg_set_scale(scale));
    let rgba = dec.decode().map_err(|e| format!("zune-jpeg: {e:?}"))?;
    let (sw, sh) = dec.output_dimensions().ok_or("jpeg missing dimensions")?;
    if rgba.len() != sw * sh * 4 {
        return Err("jpeg decoded to an unexpected size".to_string());
    }
    let (bgra, has_alpha) = pixels::rgba_to_premul_bgra(rgba);
    // The scaled image rounds up to whole pixels, so its last row and column can lie partly outside.
    let area = (w as f64 / shrink, h as f64 / shrink);
    let bgra = pixels::downscale_area(bgra, (sw as u32, sh as u32), area, target)?;
    Ok((Decoded { image, size: target, bgra, has_alpha }, is_cmyk))
}

fn decode_still_webp(data: &[u8], image: (u32, u32), max_dim: u32) -> Result<Decoded, String> {
    check_size("webp", image.0, image.1)?;
    let size = pixels::fit_within(image.0, image.1, max_dim);
    let bgra = image_webp::decode_bgra(data, size).map_err(|e| format!("webp decode: {e}"))?;
    let has_alpha = bgra.as_chunks::<4>().0.iter().fold(255, |all, px| all & px[3]) != 255;
    Ok(Decoded { image, size, bgra, has_alpha })
}

pub fn decode_image_bgra(
    data: &[u8],
    max_dim: u32,
    frame_idx: u32,
) -> Result<(u32, u32, Vec<u8>, ImageMetaJson, Vec<u8>), String> {
    let fmt = sniff_format(data);
    let (mut meta, mut icc) = probe_image(data).unwrap_or_else(|_| {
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

    let decoded = match fmt {
        DetectedFormat::Svg | DetectedFormat::Svgz => {
            let (w, h, px) = svg::render_svg_bgra(data, max_dim, max_dim, 100)?;
            Decoded::full(w, h, px, true)
        }
        DetectedFormat::Jpeg => {
            let (decoded, is_cmyk) = decode_jpeg(data, max_dim)?;
            if is_cmyk {
                // The profile describes the CMYK samples, and these pixels are RGB already.
                icc.clear();
            }
            decoded
        }
        DetectedFormat::Png | DetectedFormat::Apng => {
            let (w, h, bgra, alpha) = match png_fast::decode_bgra(data) {
                Some(decoded) => decoded,
                None => decode_png_crate(data)?,
            };
            Decoded::full(w, h, bgra, alpha)
        }
        DetectedFormat::WebP => {
            let head = image_webp::WebPDecoder::new(Cursor::new(data)).map_err(|e| format!("webp open: {e}"))?;
            if head.is_animated() {
                let (w, h, bgra) = anim::decode_frame(data, frame_idx)?;
                Decoded::full(w, h, bgra, head.has_alpha())
            } else {
                decode_still_webp(data, head.dimensions(), max_dim)?
            }
        }
        DetectedFormat::Gif => {
            let (w, h, bgra) = anim::decode_frame(data, frame_idx)?;
            Decoded::full(w, h, bgra, true)
        }
        DetectedFormat::Jxl => {
            let img = jxl_oxide::JxlImage::builder()
                .read(Cursor::new(data))
                .map_err(|e| format!("jxl read: {e}"))?;
            let idx = (frame_idx as usize).min(img.num_loaded_keyframes().saturating_sub(1));
            let (w, h, px, alpha, _) = render_jxl_frame_bgra(&img, idx)?;
            Decoded::full(w, h, px, alpha)
        }
        DetectedFormat::Avif => {
            let (w, h, px, alpha) = decode_avif_bgra(data)?;
            Decoded::full(w, h, px, alpha)
        }
        DetectedFormat::Psd => {
            let psd_img = psd::Psd::from_bytes(data).map_err(|e| format!("psd decode: {e}"))?;
            let (w, h) = (psd_img.width(), psd_img.height());
            check_size("psd", w, h)?;
            let (bgra, alpha) = pixels::rgba_to_premul_bgra(psd_img.rgba());
            Decoded::full(w, h, bgra, alpha)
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
            check_size("tiff", w, h)?;
            let res = dec.read_image().map_err(|e| format!("tiff read: {e}"))?;
            let ct = dec.colortype().map_err(|e| format!("tiff colortype: {e}"))?;
            let (bgra, alpha) = tiff_result_to_premul_bgra(res, ct, w as usize, h as usize, &icc)?;
            Decoded::full(w, h, bgra, alpha)
        }
        _ => {
            let rgba = image::load_from_memory(data).map_err(|e| format!("image decode: {e}"))?.into_rgba8();
            let (w, h) = rgba.dimensions();
            let (bgra, alpha) = pixels::rgba_to_premul_bgra(rgba.into_raw());
            Decoded::full(w, h, bgra, alpha)
        }
    };

    let (w, h) = decoded.image;
    meta.width = w;
    meta.height = h;
    meta.has_alpha = decoded.has_alpha;
    let target = pixels::fit_within(w, h, max_dim);
    let bgra = pixels::downscale(decoded.bgra, decoded.size, target)?;
    Ok((target.0, target.1, bgra, meta, icc))
}

/// Decodes the first frame to straight RGBA; PNG keeps the stored colors of translucent pixels.
pub fn decode_image_rgba(data: &[u8]) -> Result<(u32, u32, Vec<u8>), String> {
    if matches!(sniff_format(data), DetectedFormat::Png | DetectedFormat::Apng) {
        if let Some(decoded) = png_fast::decode_rgba(data) {
            return Ok(decoded);
        }
        let (info, px) = read_png_crate(data)?;
        let rgba = match info.color_type {
            png::ColorType::Rgba => px,
            png::ColorType::Rgb => pixels::rgb_to_rgba(&px),
            png::ColorType::GrayscaleAlpha => pixels::gray_alpha_to_straight(&px),
            _ => pixels::gray_to_bgra(&px),
        };
        return Ok((info.width, info.height, rgba));
    }
    let (w, h, mut px, meta, _) = decode_image_bgra(data, 0, 0)?;
    if meta.has_alpha {
        pixels::unpremultiply(&mut px);
    }
    pixels::bgra_to_rgba(&mut px);
    Ok((w, h, px))
}

fn decode_png_crate(data: &[u8]) -> Result<(u32, u32, Vec<u8>, bool), String> {
    let (info, px) = read_png_crate(data)?;
    let (bgra, alpha) = png_to_premul_bgra(info.color_type, &px)?;
    Ok((info.width, info.height, bgra, alpha))
}

/// Reads 8-bit samples without a palette.
fn read_png_crate(data: &[u8]) -> Result<(png::OutputInfo, Vec<u8>), String> {
    let mut dec = png::Decoder::new(Cursor::new(data));
    dec.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    let mut reader = dec.read_info().map_err(|e| format!("png read_info: {e}"))?;
    check_size("png", reader.info().width, reader.info().height)?;
    let mut buf = vec![0u8; reader.output_buffer_size().ok_or("png output size overflow")?];
    let info = reader.next_frame(&mut buf).map_err(|e| format!("png next_frame: {e}"))?;
    buf.truncate(info.buffer_size());
    Ok((info, buf))
}

/// Converts what the png crate returns with `EXPAND` and `STRIP_16` set.
pub(crate) fn png_to_premul_bgra(color: png::ColorType, bytes: &[u8]) -> Result<(Vec<u8>, bool), String> {
    Ok(match color {
        png::ColorType::Rgba => pixels::rgba_to_premul_bgra(bytes.to_vec()),
        png::ColorType::Rgb => (pixels::rgb_to_bgra(bytes), false),
        png::ColorType::GrayscaleAlpha => pixels::gray_alpha_to_premul_bgra(bytes),
        png::ColorType::Grayscale => (pixels::gray_to_bgra(bytes), false),
        png::ColorType::Indexed => return Err("unexpected expanded png color type".to_string()),
    })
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
        tiff::ColorType::RGBA(_) => Ok(pixels::rgba_to_premul_bgra(u8_buf)),
        tiff::ColorType::RGB(_) => Ok((pixels::rgb_to_bgra(&u8_buf), false)),
        tiff::ColorType::Gray(_) => Ok((pixels::gray_to_bgra(&u8_buf), false)),
        tiff::ColorType::GrayA(_) => Ok(pixels::gray_alpha_to_premul_bgra(&u8_buf)),
        tiff::ColorType::CMYK(_) => Ok((cmyk_to_premul_bgra(&u8_buf, if icc.is_empty() { None } else { Some(icc) }), false)),
        _ => {
            if u8_buf.len() == w * h * 4 {
                Ok(pixels::rgba_to_premul_bgra(u8_buf))
            } else if u8_buf.len() == w * h * 3 {
                Ok((pixels::rgb_to_bgra(&u8_buf), false))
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
    Ok(pixels::rgba_to_premul_bgra(mapped).0)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::anim::{anim_close, anim_next_frame, anim_open, anim_seek};
    use crate::codec;

    /// A gradient whose left half is translucent.
    fn gradient(w: usize, h: usize) -> Vec<u8> {
        (0..w * h)
            .flat_map(|i| {
                let (x, y) = (i % w, i / w);
                [(x * 255 / w) as u8, (y * 255 / h) as u8, 90, if x * 2 < w { 128 } else { 255 }]
            })
            .collect()
    }

    fn max_difference(a: &[u8], b: &[u8]) -> u8 {
        assert_eq!(a.len(), b.len());
        a.iter().zip(b).map(|(a, b)| a.abs_diff(*b)).max().unwrap()
    }

    #[test]
    fn jpeg_thumbnails_match_shrunk_full_decodes() {
        let (w, h) = (640, 401);
        let rgba = gradient(w, h);
        for color in [jpeg_encoder::ColorType::Rgba, jpeg_encoder::ColorType::Luma] {
            let is_gray = color == jpeg_encoder::ColorType::Luma;
            let src = if is_gray { rgba.chunks(4).map(|p| p[0]).collect() } else { rgba.clone() };
            let mut jpeg = Vec::new();
            jpeg_encoder::Encoder::new(&mut jpeg, 95).encode(&src, w as u16, h as u16, color).unwrap();
            let (fw, fh, full, meta, _) = decode_image_bgra(&jpeg, 0, 0).unwrap();
            assert_eq!((fw, fh, meta.has_alpha), (w as u32, h as u32, false));
            assert_eq!(full.len(), w * h * 4);
            for max_dim in [500, 300, 150, 70] {
                let (tw, th, thumb, meta, _) = decode_image_bgra(&jpeg, max_dim, 0).unwrap();
                assert_eq!((tw, th), pixels::fit_within(fw, fh, max_dim));
                assert_eq!((meta.width, meta.height), (fw, fh));
                let want = pixels::downscale(full.clone(), (fw, fh), (tw, th)).unwrap();
                assert!(max_difference(&thumb, &want) <= 6, "{max_dim}: {}", max_difference(&thumb, &want));
            }
        }
    }

    #[test]
    fn webp_stills_decode_premultiplied_and_scale_like_a_box_filter() {
        let (w, h) = (320, 200);
        let mut rgba = gradient(w, h);
        let mut webp = Vec::new();
        image_webp::WebPEncoder::new(&mut webp)
            .encode(&rgba, w as u32, h as u32, image_webp::ColorType::Rgba8)
            .unwrap();
        let (_, _, full, meta, _) = decode_image_bgra(&webp, 0, 0).unwrap();
        assert!(meta.has_alpha);
        rgba = pixels::rgba_to_premul_bgra(rgba).0;
        assert!(max_difference(&full, &rgba) <= 1);
        let (tw, th, thumb, meta, _) = decode_image_bgra(&webp, 64, 0).unwrap();
        assert_eq!((tw, th, meta.width, meta.height), (64, 40, 320, 200));
        let want = pixels::downscale(full, (320, 200), (64, 40)).unwrap();
        assert!(max_difference(&thumb, &want) <= 3, "{}", max_difference(&thumb, &want));
    }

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
        codec::gif_add_frame_bgra(gh, &f1, 5).expect("f1");
        codec::gif_add_frame_bgra(gh, &f2, 8).expect("f2");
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
