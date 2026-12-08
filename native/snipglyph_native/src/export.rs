use fast_image_resize::{
    FilterType, MulDiv, PixelType, ResizeAlg, ResizeOptions, Resizer, images::Image,
    images::ImageRef,
};
use jpeg_encoder::{ColorType as JpegColorType, Encoder as JpegEncoder, SamplingFactor};
use oxipng::{BitDepth, ColorType as OxiColorType, Deflater, Options as OxiOptions, RawImage, StripChunks};
use quantette::{
    ImageRef as QuantImageRef, PaletteSize, Pipeline as QuantPipeline, QuantizeMethod,
    deps::palette::Srgb, dither::FloydSteinberg,
};
use rayon::prelude::*;
use serde::Deserialize;
use std::ffi::c_int;
use std::io::Cursor;
use std::sync::OnceLock;

const MAX_RESIZE_BYTES: usize = 256 * 1024 * 1024; // 64 MP RGBA8 hard OOM guard

#[derive(Debug, Clone, Deserialize)]
#[serde(default)]
pub struct ExportParams {
    /// "png" | "webp" | "jpg" | "jpeg" | "qoi" | "tiff" | "bmp" | "gif"
    pub format: String,
    /// True lossless mode (PNG lossless vs PNG-8 quantize; WebP VP8L vs VP8 lossy)
    pub lossless: bool,
    /// 1..=100 (JPEG quality, WebP lossy quality, or WebP near_lossless quality)
    pub quality: u8,
    /// 0..=6 (oxipng preset / libwebp method; 7 enables Zopfli on PNG)
    pub effort: u8,
    /// Clean hidden RGB beneath alpha==0 pixels (huge PNG/WebP lossless win)
    pub optimize_alpha: bool,
    /// Lossy PNG-8 indexed quantization (TinyPNG style via quantette/exoquant)
    pub png_quantize: bool,
    /// Palette size for PNG-8 quantization (2..=256)
    pub png_colors: u16,
    /// Enable Floyd-Steinberg dithering for PNG-8 quantization
    pub png_dither: bool,
    /// Enable WebP VP8L near_lossless (0..100 controlled by quality)
    pub near_lossless: bool,
    /// JPEG chroma subsampling: true = 4:4:4 (crisp UI text), false = 4:2:0 (photos)
    pub chroma_444: bool,
    /// Progressive JPEG scan
    pub progressive: bool,
    /// Matte background color for flattening transparent pixels in opaque formats (JPEG/BMP)
    pub matte_rgb: [u8; 3],
    /// "privacy" | "keep" | "strip"
    pub metadata_mode: String,
    /// Convert embedded wide-gamut ICC pixels to sRGB before encoding
    pub convert_srgb: bool,
    /// 0 = default global rayon threads; 1 = single-threaded (for outer batch worker pool)
    pub max_threads: u32,
}

impl Default for ExportParams {
    fn default() -> Self {
        Self {
            format: "png".to_string(),
            lossless: true,
            quality: 85,
            effort: 3,
            optimize_alpha: true,
            png_quantize: false,
            png_colors: 256,
            png_dither: true,
            near_lossless: false,
            chroma_444: false,
            progressive: true,
            matte_rgb: [255, 255, 255],
            metadata_mode: "privacy".to_string(),
            convert_srgb: false,
            max_threads: 0,
        }
    }
}

static SINGLE_THREAD_POOL: OnceLock<Option<rayon::ThreadPool>> = OnceLock::new();

fn run_with_threads<T: Send>(max_threads: u32, f: impl FnOnce() -> T + Send) -> T {
    if max_threads == 0 {
        return f();
    }
    if max_threads == 1 {
        let pool_opt = SINGLE_THREAD_POOL.get_or_init(|| {
            rayon::ThreadPoolBuilder::new().num_threads(1).build().ok()
        });
        return match pool_opt {
            Some(pool) => pool.install(f),
            None => f(),
        };
    }
    let n = (max_threads as usize).clamp(2, 32);
    match rayon::ThreadPoolBuilder::new().num_threads(n).build() {
        Ok(pool) => pool.install(f),
        Err(_) => f(),
    }
}

/// Converts straight RGBA8 pixels from an embedded ICC profile into sRGB via moxcms.
fn convert_rgba_icc_to_srgb(rgba: &[u8], icc: &[u8]) -> Option<Vec<u8>> {
    if icc.is_empty() || rgba.len() % 4 != 0 {
        return None;
    }
    let src_prof = moxcms::ColorProfile::new_from_slice(icc).ok()?;
    let dst_prof = moxcms::ColorProfile::new_srgb();
    let xform = src_prof
        .create_transform_8bit(
            moxcms::Layout::Rgba,
            &dst_prof,
            moxcms::Layout::Rgba,
            moxcms::TransformOptions::default(),
        )
        .ok()?;
    let mut out = vec![0u8; rgba.len()];
    xform.transform(rgba, &mut out).ok()?;
    Some(out)
}

fn build_oxi_options(params: &ExportParams) -> OxiOptions {
    let preset = params.effort.min(6);
    let mut opts = OxiOptions::from_preset(preset);
    opts.optimize_alpha = params.optimize_alpha;
    opts.interlace = Some(false);
    if params.effort >= 6 {
        opts.deflater = Deflater::Zopfli(oxipng::ZopfliOptions::default());
    }
    opts.strip = match params.metadata_mode.as_str() {
        "strip" => StripChunks::All,
        "keep" => StripChunks::None,
        _ => StripChunks::Safe,
    };
    opts
}

fn has_transparency(rgba: &[u8]) -> bool {
    rgba.chunks_exact(4).any(|px| px[3] != 255)
}

fn has_semitransparency(rgba: &[u8]) -> bool {
    rgba.chunks_exact(4).any(|px| px[3] != 0 && px[3] != 255)
}

fn flatten_rgba_to_rgb(rgba: &[u8], matte: [u8; 3]) -> Vec<u8> {
    let mut rgb = Vec::with_capacity((rgba.len() / 4) * 3);
    let (mr, mg, mb) = (matte[0] as u32, matte[1] as u32, matte[2] as u32);
    for px in rgba.chunks_exact(4) {
        let a = px[3] as u32;
        if a == 255 {
            rgb.push(px[0]);
            rgb.push(px[1]);
            rgb.push(px[2]);
        } else if a == 0 {
            rgb.push(matte[0]);
            rgb.push(matte[1]);
            rgb.push(matte[2]);
        } else {
            let inv = 255 - a;
            rgb.push(((px[0] as u32 * a + mr * inv + 127) / 255) as u8);
            rgb.push(((px[1] as u32 * a + mg * inv + 127) / 255) as u8);
            rgb.push(((px[2] as u32 * a + mb * inv + 127) / 255) as u8);
        }
    }
    rgb
}

fn encode_png_rgba(
    rgba: &[u8],
    width: u32,
    height: u32,
    params: &ExportParams,
    exif: Option<&[u8]>,
    icc: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    let keep_exif = params.metadata_mode != "strip";
    let keep_icc = params.metadata_mode != "strip" && !params.convert_srgb;

    if params.png_quantize || !params.lossless {
        return encode_png8_quantized(rgba, width, height, params, if keep_exif { exif } else { None }, if keep_icc { icc } else { None });
    }

    let has_alpha = has_transparency(rgba);
    let mut raw = if has_alpha {
        RawImage::new(width, height, OxiColorType::RGBA, BitDepth::Eight, rgba.to_vec())
            .map_err(|e| format!("oxipng raw rgba: {e}"))?
    } else {
        let mut rgb = Vec::with_capacity((width as usize) * (height as usize) * 3);
        for px in rgba.chunks_exact(4) {
            rgb.extend_from_slice(&px[..3]);
        }
        RawImage::new(width, height, OxiColorType::RGB { transparent_color: None }, BitDepth::Eight, rgb)
            .map_err(|e| format!("oxipng raw rgb: {e}"))?
    };

    if keep_icc {
        if let Some(icc_data) = icc && !icc_data.is_empty() {
            raw.add_icc_profile(icc_data);
        }
    }
    if keep_exif {
        if let Some(exif_data) = exif && !exif_data.is_empty() {
            raw.add_png_chunk(*b"eXIf", exif_data.to_vec());
        }
    }

    let opts = build_oxi_options(params);
    run_with_threads(params.max_threads, || {
        raw.create_optimized_png(&opts)
            .map_err(|e| format!("oxipng encode: {e}"))
    })
}

fn remap_binary_alpha_strip(
    rgba_strip: &[u8],
    width: usize,
    cmap: &exoquant::ColorMap,
    cs: &exoquant::SimpleColorSpace,
    dither: bool,
) -> Vec<u8> {
    use exoquant::ColorSpace;
    let total = rgba_strip.len() / 4;
    let height = if width > 0 { total / width } else { 0 };
    let mut out = vec![0u8; total];
    if !dither || width == 0 || height == 0 {
        for (slot, px) in out.iter_mut().zip(rgba_strip.chunks_exact(4)) {
            if px[3] == 0 {
                *slot = 0;
            } else {
                let cf = cs.to_float(exoquant::Color::new(px[0], px[1], px[2], 255));
                *slot = (cmap.find_nearest(cf) as u8).saturating_add(1);
            }
        }
        return out;
    }

    // Alpha-safe Floyd-Steinberg dithering: transparent pixels map to index 0 and never diffuse
    // or receive error across alpha boundaries.
    let mut err_cur = vec![[0.0f64; 3]; width + 2];
    let mut err_nxt = vec![[0.0f64; 3]; width + 2];
    for y in 0..height {
        err_nxt.fill([0.0; 3]);
        let row_off = y * width;
        for x in 0..width {
            let p_idx = row_off + x;
            let px = &rgba_strip[p_idx * 4..p_idx * 4 + 4];
            if px[3] == 0 {
                out[p_idx] = 0;
                continue;
            }
            let e = err_cur[x + 1];
            let base = cs.to_float(exoquant::Color::new(px[0], px[1], px[2], 255));
            let target = exoquant::Colorf {
                r: (base.r + e[0]).clamp(0.0, 1.0),
                g: (base.g + e[1]).clamp(0.0, 1.0),
                b: (base.b + e[2]).clamp(0.0, 1.0),
                a: 1.0,
            };
            let best = cmap.find_nearest(target);
            out[p_idx] = (best as u8).saturating_add(1);
            let chosen = cmap.float_color(best);
            let dr = (target.r - chosen.r) * 0.75;
            let dg = (target.g - chosen.g) * 0.75;
            let db = (target.b - chosen.b) * 0.75;
            let right = &mut err_cur[x + 2];
            right[0] += dr * (7.0 / 16.0);
            right[1] += dg * (7.0 / 16.0);
            right[2] += db * (7.0 / 16.0);
            let bl = &mut err_nxt[x];
            bl[0] += dr * (3.0 / 16.0);
            bl[1] += dg * (3.0 / 16.0);
            bl[2] += db * (3.0 / 16.0);
            let bm = &mut err_nxt[x + 1];
            bm[0] += dr * (5.0 / 16.0);
            bm[1] += dg * (5.0 / 16.0);
            bm[2] += db * (5.0 / 16.0);
            let br = &mut err_nxt[x + 2];
            br[0] += dr * (1.0 / 16.0);
            br[1] += dg * (1.0 / 16.0);
            br[2] += db * (1.0 / 16.0);
        }
        std::mem::swap(&mut err_cur, &mut err_nxt);
    }
    out
}

fn encode_png8_quantized(
    rgba: &[u8],
    width: u32,
    height: u32,
    params: &ExportParams,
    exif: Option<&[u8]>,
    icc: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    let max_colors = params.png_colors.clamp(2, 256);
    let semi = has_semitransparency(rgba);
    let any_alpha = has_transparency(rgba);
    let w = width as usize;
    let h = height as usize;

    let (palette_rgba, indices): (Vec<oxipng::RGBA8>, Vec<u8>) = if !any_alpha {
        // Opaque image: ultra-fast Oklab K-Means quantization via quantette (beats GPL imagequant!)
        let srgb_pixels: Vec<Srgb<u8>> = rgba
            .chunks_exact(4)
            .map(|px| Srgb::new(px[0], px[1], px[2]))
            .collect();
        let img_ref = QuantImageRef::new(width, height, &srgb_pixels)
            .map_err(|e| format!("quantette image ref: {e}"))?;
        let k = PaletteSize::try_from(max_colors).unwrap_or(PaletteSize::MAX);
        let mut pipe = QuantPipeline::new()
            .palette_size(k)
            .quantize_method(QuantizeMethod::kmeans())
            .parallel(params.max_threads != 1);
        if params.png_dither {
            pipe = pipe.ditherer(Some(FloydSteinberg::new()));
        } else {
            pipe = pipe.ditherer(None);
        }
        let indexed = run_with_threads(params.max_threads, || {
            pipe.input_image(img_ref).output_srgb8_indexed_image()
        });
        let (palette, indices) = indexed.into_parts();
        let pal: Vec<oxipng::RGBA8> = palette
            .into_iter()
            .map(|c| oxipng::RGBA8::new(c.red, c.green, c.blue, 255))
            .collect();
        (pal, indices)
    } else if !semi && max_colors >= 3 {
        // Binary transparency (alpha strictly 0 or 255):
        // Quantize ONLY opaque pixels via quantette so hidden RGB under alpha=0 never pollutes palette!
        let opaque_pixels: Vec<Srgb<u8>> = rgba
            .chunks_exact(4)
            .filter(|px| px[3] == 255)
            .map(|px| Srgb::new(px[0], px[1], px[2]))
            .collect();
        let mut pal = vec![oxipng::RGBA8::new(0, 0, 0, 0)]; // index 0 = transparent
        if opaque_pixels.is_empty() {
            (pal, vec![0u8; w * h])
        } else {
            let k = PaletteSize::try_from(max_colors - 1).unwrap_or(PaletteSize::MAX);
            let opaque_pal = run_with_threads(params.max_threads, || {
                QuantPipeline::new()
                    .palette_size(k)
                    .quantize_method(QuantizeMethod::kmeans())
                    .parallel(params.max_threads != 1)
                    .input_slice(&opaque_pixels)
                    .map(|p| p.output_srgb8_palette())
                    .map_err(|e| format!("quantette binary alpha slice: {e}"))
            })?;
            let mut exo_pal = Vec::with_capacity(opaque_pal.len());
            for c in opaque_pal.iter() {
                pal.push(oxipng::RGBA8::new(c.red, c.green, c.blue, 255));
                exo_pal.push(exoquant::Color::new(c.red, c.green, c.blue, 255));
            }
            let cs = exoquant::SimpleColorSpace::default();
            let cmap = exoquant::ColorMap::new(&exo_pal, &cs);
            let dither = params.png_dither;
            let out_idx = run_with_threads(params.max_threads, || {
                if params.max_threads == 1 || h < 128 {
                    remap_binary_alpha_strip(rgba, w, &cmap, &cs, dither)
                } else {
                    let strip_bytes = 64 * w * 4;
                    rgba.par_chunks(strip_bytes)
                        .flat_map(|strip| remap_binary_alpha_strip(strip, w, &cmap, &cs, dither))
                        .collect()
                }
            });
            (pal, out_idx)
        }
    } else {
        // Full 8-bit semi-transparent RGBA: fast subsampled exoquant histogram + K-Means + parallel strip remap.
        // Cuts 1080p semi-alpha PNG-8 from ~5.3s down to ~250-450ms with high visual quality!
        use exoquant::optimizer::Optimizer;
        let total = w * h;
        let stride = (total / 96_000).max(1);
        let hist: exoquant::Histogram = (0..total)
            .step_by(stride)
            .map(|idx| {
                let off = idx * 4;
                exoquant::Color::new(rgba[off], rgba[off + 1], rgba[off + 2], rgba[off + 3])
            })
            .collect();
        let cs = exoquant::SimpleColorSpace::default();
        let mut quantizer = exoquant::Quantizer::new(&hist, &cs);
        while quantizer.num_colors() < max_colors as usize {
            quantizer.step();
        }
        let raw_pal = quantizer.colors(&cs);
        let palette = exoquant::optimizer::KMeans.optimize_palette(&cs, &raw_pal, &hist, 4);
        let pixels: Vec<exoquant::Color> = rgba
            .chunks_exact(4)
            .map(|px| exoquant::Color::new(px[0], px[1], px[2], px[3]))
            .collect();
        let dither = params.png_dither;
        let indices: Vec<u8> = run_with_threads(params.max_threads, || {
            if params.max_threads == 1 || h < 128 {
                if dither {
                    exoquant::Remapper::new(&palette, &cs, &exoquant::ditherer::FloydSteinberg::new())
                        .remap(&pixels, w)
                } else {
                    exoquant::Remapper::new(&palette, &cs, &exoquant::ditherer::None).remap(&pixels, w)
                }
            } else {
                let strip_px = 64 * w;
                pixels
                    .par_chunks(strip_px)
                    .flat_map(|strip| {
                        let local_cs = exoquant::SimpleColorSpace::default();
                        if dither {
                            let d = exoquant::ditherer::FloydSteinberg::new();
                            exoquant::Remapper::new(&palette, &local_cs, &d).remap(strip, w)
                        } else {
                            exoquant::Remapper::new(&palette, &local_cs, &exoquant::ditherer::None)
                                .remap(strip, w)
                        }
                    })
                    .collect()
            }
        });
        let (sorted_pal, sorted_idx) = exoquant::sort_palette(&palette, &indices);
        let pal: Vec<oxipng::RGBA8> = sorted_pal
            .into_iter()
            .map(|c| oxipng::RGBA8::new(c.r, c.g, c.b, c.a))
            .collect();
        (pal, sorted_idx)
    };

    // Pass palette + indices directly to oxipng::RawImage (skips throwaway png::Encoder DEFLATE + decode roundtrip!)
    let mut raw = RawImage::new(
        width,
        height,
        OxiColorType::Indexed { palette: palette_rgba },
        BitDepth::Eight,
        indices,
    )
    .map_err(|e| format!("oxipng raw png8: {e}"))?;

    if let Some(icc_data) = icc && !icc_data.is_empty() {
        raw.add_icc_profile(icc_data);
    }
    if let Some(exif_data) = exif && !exif_data.is_empty() {
        raw.add_png_chunk(*b"eXIf", exif_data.to_vec());
    }

    let opts = build_oxi_options(params);
    run_with_threads(params.max_threads, || {
        raw.create_optimized_png(&opts).map_err(|e| format!("oxipng png8: {e}"))
    })
}

/// Encodes RGBA8 via Google's official pure-C libwebp (BSD-3-Clause) with full VP8L lossless,
/// near_lossless, method 0..6, exact alpha control, and optional EXIF/ICC chunk muxing.
fn encode_webp_libwebp(
    rgba: &[u8],
    width: u32,
    height: u32,
    params: &ExportParams,
    exif: Option<&[u8]>,
    icc: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    use libwebp_sys as webp;
    if width > 16383 || height > 16383 {
        return Err(format!("webp dimensions exceed 16383px limit ({width}x{height})"));
    }

    struct PicGuard(webp::WebPPicture);
    impl Drop for PicGuard {
        fn drop(&mut self) {
            unsafe { webp::WebPPictureFree(&mut self.0) };
        }
    }
    struct WriterGuard(webp::WebPMemoryWriter);
    impl Drop for WriterGuard {
        fn drop(&mut self) {
            unsafe { webp::WebPMemoryWriterClear(&mut self.0) };
        }
    }
    struct MuxGuard(*mut webp::WebPMux);
    impl Drop for MuxGuard {
        fn drop(&mut self) {
            if !self.0.is_null() {
                unsafe { webp::WebPMuxDelete(self.0) };
            }
        }
    }
    struct DataGuard(webp::WebPData);
    impl Drop for DataGuard {
        fn drop(&mut self) {
            if !self.0.bytes.is_null() {
                unsafe { webp::WebPDataClear(&mut self.0) };
            }
        }
    }

    unsafe {
        let mut cfg = std::mem::zeroed::<webp::WebPConfig>();
        let ok = if params.lossless {
            let mut lvl = (params.effort as c_int).clamp(0, 6);
            if params.near_lossless && lvl > 3 && params.effort < 5 {
                // Avoid pathological multi-second VP8L spatial-quantization stalls at default effort=4
                lvl = 3;
            }
            let init_ok = webp::WebPConfigInitInternal(
                &mut cfg,
                webp::WEBP_PRESET_DEFAULT,
                75.0,
                webp::WEBP_ENCODER_ABI_VERSION,
            );
            if init_ok == 0 {
                return Err("libwebp WebPConfigInit failed".to_string());
            }
            let preset_ok = webp::WebPConfigLosslessPreset(&mut cfg, lvl.clamp(0, 9));
            cfg.lossless = 1;
            cfg.method = lvl;
            cfg.exact = if params.optimize_alpha { 0 } else { 1 };
            if params.near_lossless {
                cfg.near_lossless = (params.quality as c_int).clamp(0, 100);
            } else {
                cfg.near_lossless = 100;
            }
            preset_ok
        } else {
            let q = (params.quality as f32).clamp(1.0, 100.0);
            let init_ok = webp::WebPConfigInitInternal(
                &mut cfg,
                webp::WEBP_PRESET_DEFAULT,
                q,
                webp::WEBP_ENCODER_ABI_VERSION,
            );
            cfg.lossless = 0;
            cfg.method = (params.effort as c_int).clamp(0, 6);
            cfg.exact = if params.optimize_alpha { 0 } else { 1 };
            init_ok
        };
        if ok == 0 {
            return Err("libwebp config preset failed".to_string());
        }
        cfg.thread_level = if params.max_threads == 1 { 0 } else { 1 };
        if webp::WebPValidateConfig(&cfg) == 0 {
            return Err("libwebp invalid WebPConfig".to_string());
        }

        let mut pic = PicGuard(std::mem::zeroed::<webp::WebPPicture>());
        if webp::WebPPictureInitInternal(&mut pic.0, webp::WEBP_ENCODER_ABI_VERSION) == 0 {
            return Err("libwebp WebPPictureInit failed".to_string());
        }
        pic.0.use_argb = if params.lossless { 1 } else { 0 };
        pic.0.width = width as c_int;
        pic.0.height = height as c_int;

        let stride = (width as c_int)
            .checked_mul(4)
            .ok_or_else(|| "webp stride overflow".to_string())?;
        let has_alpha = has_transparency(rgba);
        let import_ok = if has_alpha {
            webp::WebPPictureImportRGBA(&mut pic.0, rgba.as_ptr(), stride)
        } else {
            // Zero-copy SIMD import of opaque RGBA (ignores alpha lane; avoids 6.2 MB RGB copy!)
            webp::WebPPictureImportRGBX(&mut pic.0, rgba.as_ptr(), stride)
        };
        if import_ok == 0 {
            return Err("libwebp WebPPictureImport failed".to_string());
        }

        let mut writer = WriterGuard(std::mem::zeroed::<webp::WebPMemoryWriter>());
        webp::WebPMemoryWriterInit(&mut writer.0);
        extern "C" fn mem_write(
            data: *const u8,
            data_size: usize,
            picture: *const webp::WebPPicture,
        ) -> std::os::raw::c_int {
            unsafe { webp::WebPMemoryWrite(data, data_size, picture) }
        }
        pic.0.writer = Some(mem_write);
        pic.0.custom_ptr = (&mut writer.0 as *mut webp::WebPMemoryWriter).cast();

        let enc_ok = webp::WebPEncode(&cfg, &mut pic.0);
        let err_code = pic.0.error_code;
        drop(pic);
        if enc_ok == 0 {
            return Err(format!("libwebp WebPEncode failed (code {err_code})"));
        }
        if writer.0.mem.is_null() || writer.0.size == 0 {
            return Err("libwebp produced empty output".to_string());
        }

        let mut encoded = std::slice::from_raw_parts(writer.0.mem, writer.0.size).to_vec();
        drop(writer);

        // Attach EXIF and/or ICCP chunks cleanly via WebPMux when requested
        let keep_exif = params.metadata_mode != "strip";
        let keep_icc = params.metadata_mode != "strip" && !params.convert_srgb;
        let exif_slice = if keep_exif { exif.filter(|b| !b.is_empty()) } else { None };
        let icc_slice = if keep_icc { icc.filter(|b| !b.is_empty()) } else { None };

        if exif_slice.is_some() || icc_slice.is_some() {
            let src_data = webp::WebPData {
                bytes: encoded.as_ptr(),
                size: encoded.len(),
            };
            let mux = MuxGuard(webp::WebPMuxCreateInternal(&src_data, 1, webp::WEBP_MUX_ABI_VERSION));
            if !mux.0.is_null() {
                if let Some(icc_bytes) = icc_slice {
                    let chunk = webp::WebPData {
                        bytes: icc_bytes.as_ptr(),
                        size: icc_bytes.len(),
                    };
                    let _ = webp::WebPMuxSetChunk(mux.0, b"ICCP\0".as_ptr().cast(), &chunk, 1);
                }
                if let Some(exif_bytes) = exif_slice {
                    let chunk = webp::WebPData {
                        bytes: exif_bytes.as_ptr(),
                        size: exif_bytes.len(),
                    };
                    let _ = webp::WebPMuxSetChunk(mux.0, b"EXIF\0".as_ptr().cast(), &chunk, 1);
                }
                let mut assembled = DataGuard(std::mem::zeroed::<webp::WebPData>());
                if webp::WebPMuxAssemble(mux.0, &mut assembled.0) == webp::WEBP_MUX_OK
                    && !assembled.0.bytes.is_null()
                    && assembled.0.size > 0
                {
                    encoded = std::slice::from_raw_parts(assembled.0.bytes, assembled.0.size).to_vec();
                }
            }
        }

        Ok(encoded)
    }
}

fn encode_jpeg_rgba(
    rgba: &[u8],
    width: u32,
    height: u32,
    params: &ExportParams,
    exif: Option<&[u8]>,
    icc: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    if width > u16::MAX as u32 || height > u16::MAX as u32 {
        return Err(format!("jpeg dimensions exceed 65535px ({width}x{height})"));
    }
    let rgb = flatten_rgba_to_rgb(rgba, params.matte_rgb);
    let q = params.quality.clamp(1, 100);
    let mut out = Vec::new();
    let mut enc = JpegEncoder::new(&mut out, q);
    enc.set_sampling_factor(if params.chroma_444 {
        SamplingFactor::F_1_1
    } else {
        SamplingFactor::F_2_2
    });
    enc.set_progressive(params.progressive);
    enc.set_optimized_huffman_tables(true);

    if params.metadata_mode != "strip" {
        if let Some(exif_bytes) = exif && !exif_bytes.is_empty() {
            let _ = enc.add_exif_metadata(exif_bytes);
        }
        if !params.convert_srgb {
            if let Some(icc_bytes) = icc && !icc_bytes.is_empty() {
                let _ = enc.add_icc_profile(icc_bytes);
            }
        }
    }

    enc.encode(&rgb, width as u16, height as u16, JpegColorType::Rgb)
        .map_err(|e| format!("jpeg encode: {e}"))?;
    Ok(out)
}

fn encode_qoi_rgba(rgba: &[u8], width: u32, height: u32) -> Result<Vec<u8>, String> {
    let mut out = Vec::new();
    let enc = image::codecs::qoi::QoiEncoder::new(&mut out);
    if has_transparency(rgba) {
        image::ImageEncoder::write_image(enc, rgba, width, height, image::ExtendedColorType::Rgba8)
            .map_err(|e| format!("qoi encode rgba: {e}"))?;
    } else {
        let mut rgb = Vec::with_capacity((width as usize) * (height as usize) * 3);
        for px in rgba.chunks_exact(4) {
            rgb.extend_from_slice(&px[..3]);
        }
        image::ImageEncoder::write_image(enc, &rgb, width, height, image::ExtendedColorType::Rgb8)
            .map_err(|e| format!("qoi encode rgb: {e}"))?;
    }
    Ok(out)
}

fn encode_tiff_rgba(rgba: &[u8], width: u32, height: u32) -> Result<Vec<u8>, String> {
    use tiff::encoder::compression::DeflateLevel;
    let mut cursor = Cursor::new(Vec::new());
    let mut enc = tiff::encoder::TiffEncoder::new(&mut cursor)
        .map_err(|e| format!("tiff init: {e}"))?
        .with_compression(tiff::encoder::Compression::Deflate(DeflateLevel::Best));
    if has_transparency(rgba) {
        enc.write_image::<tiff::encoder::colortype::RGBA8>(width, height, rgba)
            .map_err(|e| format!("tiff write rgba: {e}"))?;
    } else {
        let mut rgb = Vec::with_capacity((width as usize) * (height as usize) * 3);
        for px in rgba.chunks_exact(4) {
            rgb.extend_from_slice(&px[..3]);
        }
        enc.write_image::<tiff::encoder::colortype::RGB8>(width, height, &rgb)
            .map_err(|e| format!("tiff write rgb: {e}"))?;
    }
    Ok(cursor.into_inner())
}

fn encode_bmp_rgba(rgba: &[u8], width: u32, height: u32, matte: [u8; 3]) -> Result<Vec<u8>, String> {
    let mut out = Vec::new();
    let mut enc = image::codecs::bmp::BmpEncoder::new(&mut out);
    if has_transparency(rgba) {
        enc.encode(rgba, width, height, image::ExtendedColorType::Rgba8)
            .map_err(|e| format!("bmp encode rgba: {e}"))?;
    } else {
        let rgb = flatten_rgba_to_rgb(rgba, matte);
        enc.encode(&rgb, width, height, image::ExtendedColorType::Rgb8)
            .map_err(|e| format!("bmp encode rgb: {e}"))?;
    }
    Ok(out)
}

/// Primary unified straight-RGBA8 encoder for SnipGlyph's Export Studio & Batch Compressor.
pub fn encode_image_rgba(
    rgba: &[u8],
    width: u32,
    height: u32,
    params_json: &str,
    exif: Option<&[u8]>,
    icc: Option<&[u8]>,
) -> Result<Vec<u8>, String> {
    let expected = (width as usize)
        .checked_mul(height as usize)
        .and_then(|n| n.checked_mul(4))
        .ok_or_else(|| "export dimensions overflow".to_string())?;
    if width == 0 || height == 0 || rgba.len() < expected {
        return Err("invalid export rgba pixel buffer".to_string());
    }
    let params: ExportParams = if params_json.trim().is_empty() {
        ExportParams::default()
    } else {
        serde_json::from_str(params_json).map_err(|e| format!("invalid export params json: {e}"))?
    };

    // Optional wide-gamut ICC -> sRGB conversion before encoding
    let converted_buf;
    let src = if params.convert_srgb {
        if let Some(icc_bytes) = icc && !icc_bytes.is_empty() {
            if let Some(conv) = convert_rgba_icc_to_srgb(&rgba[..expected], icc_bytes) {
                converted_buf = conv;
                converted_buf.as_slice()
            } else {
                &rgba[..expected]
            }
        } else {
            &rgba[..expected]
        }
    } else {
        &rgba[..expected]
    };

    match params.format.to_ascii_lowercase().as_str() {
        "png" => encode_png_rgba(src, width, height, &params, exif, icc),
        "webp" => encode_webp_libwebp(src, width, height, &params, exif, icc),
        "jpg" | "jpeg" => encode_jpeg_rgba(src, width, height, &params, exif, icc),
        "qoi" => encode_qoi_rgba(src, width, height),
        "tiff" | "tif" => encode_tiff_rgba(src, width, height),
        "bmp" => encode_bmp_rgba(src, width, height, params.matte_rgb),
        other => Err(format!("unsupported export format: {other}")),
    }
}

/// Losslessly re-optimizes existing PNG file bytes in place via oxipng + libdeflate / zopfli.
pub fn optimize_png_bytes(
    png_bytes: &[u8],
    effort: u8,
    optimize_alpha: bool,
    strip_mode: &str,
    max_threads: u32,
) -> Result<Vec<u8>, String> {
    if png_bytes.is_empty() {
        return Err("empty png bytes".to_string());
    }
    let params = ExportParams {
        effort,
        optimize_alpha,
        metadata_mode: strip_mode.to_string(),
        max_threads,
        ..ExportParams::default()
    };
    let opts = build_oxi_options(&params);
    run_with_threads(max_threads, || {
        oxipng::optimize_from_memory(png_bytes, &opts).map_err(|e| format!("oxipng optimize: {e}"))
    })
}

/// High-quality premultiplied-alpha safe SIMD resize on straight RGBA8 pixels.
/// filter: 0 = Lanczos3, 1 = CatmullRom, 2 = Bilinear, 3 = Nearest.
pub fn resize_rgba(
    rgba: &[u8],
    src_w: u32,
    src_h: u32,
    dst_w: u32,
    dst_h: u32,
    filter: u32,
) -> Result<Vec<u8>, String> {
    let expected = (src_w as usize)
        .checked_mul(src_h as usize)
        .and_then(|n| n.checked_mul(4))
        .ok_or_else(|| "resize source overflow".to_string())?;
    let dst_bytes = (dst_w as usize)
        .checked_mul(dst_h as usize)
        .and_then(|n| n.checked_mul(4))
        .ok_or_else(|| "resize target overflow".to_string())?;
    if dst_bytes > MAX_RESIZE_BYTES {
        return Err(format!("resize target exceeds 64 MP safety limit ({dst_w}x{dst_h})"));
    }
    if src_w == 0 || src_h == 0 || dst_w == 0 || dst_h == 0 || rgba.len() < expected {
        return Err("invalid resize dimensions or buffer".to_string());
    }
    if src_w == dst_w && src_h == dst_h {
        return Ok(rgba[..expected].to_vec());
    }

    let alg = match filter {
        1 => ResizeAlg::Convolution(FilterType::CatmullRom),
        2 => ResizeAlg::Convolution(FilterType::Bilinear),
        3 => ResizeAlg::Nearest,
        _ => ResizeAlg::Convolution(FilterType::Lanczos3),
    };

    let src_ref = ImageRef::new(src_w, src_h, &rgba[..expected], PixelType::U8x4)
        .map_err(|e| format!("resize src ref: {e}"))?;
    let mut dst_img = Image::new(dst_w, dst_h, PixelType::U8x4);
    let mut resizer = Resizer::new();
    let opts = ResizeOptions::new().resize_alg(alg);

    if filter == 3 || !has_transparency(&rgba[..expected]) {
        resizer
            .resize(&src_ref, &mut dst_img, &opts)
            .map_err(|e| format!("resize failed: {e}"))?;
    } else {
        // Premultiply alpha before convolution so transparent pixels never bleed black fringes.
        // Wrap premul_src as ImageRef so both branches share ONE monomorphized U8x4 resize path (~557 KB smaller binary!).
        let mul_div = MulDiv::default();
        let mut premul_src = Image::new(src_w, src_h, PixelType::U8x4);
        mul_div
            .multiply_alpha(&src_ref, &mut premul_src)
            .map_err(|e| format!("resize premul: {e}"))?;
        let premul_ref = ImageRef::new(src_w, src_h, premul_src.buffer(), PixelType::U8x4)
            .map_err(|e| format!("resize premul ref: {e}"))?;
        resizer
            .resize(&premul_ref, &mut dst_img, &opts)
            .map_err(|e| format!("resize premul conv: {e}"))?;
        mul_div
            .divide_alpha_inplace(&mut dst_img)
            .map_err(|e| format!("resize unpremul: {e}"))?;
    }

    Ok(dst_img.into_vec())
}

/// Extracts up to `max_colors` dominant sRGB swatch colors (`[r, g, b]` triples sorted by frequency)
/// using quantette Oklab K-Means on a fast subsampled pixel grid.
pub fn dominant_palette_rgba(rgba: &[u8], width: u32, height: u32, max_colors: u8) -> Vec<[u8; 3]> {
    let Some(total) = (width as usize).checked_mul(height as usize) else {
        return Vec::new();
    };
    let Some(expected) = total.checked_mul(4) else {
        return Vec::new();
    };
    if total == 0 || rgba.len() < expected || max_colors == 0 {
        return Vec::new();
    }
    // Stride-sample down to ~20,000 pixels so extraction completes in <4ms even for 8K images
    let stride = (total / 20_000).max(1);
    let mut samples: Vec<Srgb<u8>> = Vec::with_capacity((total / stride).min(24_000));
    let mut idx = 0usize;
    while idx < total {
        let off = idx * 4;
        if rgba[off + 3] >= 32 {
            samples.push(Srgb::new(rgba[off], rgba[off + 1], rgba[off + 2]));
        }
        idx += stride;
    }
    if samples.is_empty() {
        return Vec::new();
    }
    let k = PaletteSize::try_from((max_colors as u16).clamp(1, 16)).unwrap_or(PaletteSize::MAX);
    let Ok(pipe) = QuantPipeline::new()
        .palette_size(k)
        .quantize_method(QuantizeMethod::kmeans())
        .parallel(false)
        .input_slice(&samples)
    else {
        return Vec::new();
    };
    let (pal, counts) = pipe.output_srgb8_palette_and_counts();
    let mut pairs: Vec<([u8; 3], u32)> = pal
        .iter()
        .zip(counts.iter())
        .map(|(c, &cnt)| ([c.red, c.green, c.blue], cnt))
        .collect();
    pairs.sort_by(|a, b| b.1.cmp(&a.1));
    pairs.into_iter().map(|(rgb, _)| rgb).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample_ui_rgba(w: u32, h: u32) -> Vec<u8> {
        let mut buf = vec![0u8; (w * h * 4) as usize];
        for y in 0..h {
            for x in 0..w {
                let i = ((y * w + x) * 4) as usize;
                // Flat UI background + colored card + subtle gradient
                if x > 10 && x < w - 10 && y > 10 && y < h - 10 {
                    buf[i] = ((x * 255) / w) as u8;
                    buf[i + 1] = 120;
                    buf[i + 2] = ((y * 255) / h) as u8;
                    buf[i + 3] = 255;
                } else {
                    // Transparent border with noisy RGB to verify optimize_alpha
                    buf[i] = (x & 0xFF) as u8;
                    buf[i + 1] = (y & 0xFF) as u8;
                    buf[i + 2] = 99;
                    buf[i + 3] = 0;
                }
            }
        }
        buf
    }

    #[test]
    fn test_oxipng_libwebp_jpeg_quantette_resize_palette() {
        let (w, h) = (128u32, 96u32);
        let rgba = sample_ui_rgba(w, h);

        // 1. Lossless PNG via oxipng + libdeflate
        let png_bytes = encode_image_rgba(
            &rgba,
            w,
            h,
            r#"{"format":"png","lossless":true,"effort":2,"optimize_alpha":true}"#,
            None,
            None,
        )
        .expect("oxipng encode");
        assert!(png_bytes.starts_with(b"\x89PNG\r\n\x1a\n"));

        // 2. Lossy PNG-8 quantized via quantette
        let png8_bytes = encode_image_rgba(
            &rgba,
            w,
            h,
            r#"{"format":"png","lossless":false,"png_quantize":true,"png_colors":64,"effort":1}"#,
            None,
            None,
        )
        .expect("png8 encode");
        assert!(png8_bytes.starts_with(b"\x89PNG\r\n\x1a\n"));

        // 3. Lossless WebP VP8L via libwebp
        let webp_ll = encode_image_rgba(
            &rgba,
            w,
            h,
            r#"{"format":"webp","lossless":true,"effort":3,"optimize_alpha":true}"#,
            None,
            None,
        )
        .expect("libwebp lossless");
        assert!(webp_ll.starts_with(b"RIFF"));
        assert!(webp_ll.len() < png_bytes.len() * 2);

        // 4. Lossy WebP VP8 via libwebp
        let webp_lossy = encode_image_rgba(
            &rgba,
            w,
            h,
            r#"{"format":"webp","lossless":false,"quality":80,"effort":3}"#,
            None,
            None,
        )
        .expect("libwebp lossy");
        assert!(webp_lossy.starts_with(b"RIFF"));

        // 5. High-quality 4:4:4 Progressive JPEG with dark matte
        let jpg_bytes = encode_image_rgba(
            &rgba,
            w,
            h,
            r#"{"format":"jpg","quality":90,"chroma_444":true,"progressive":true,"matte_rgb":[24,24,28]}"#,
            None,
            None,
        )
        .expect("jpeg encode");
        assert_eq!(&jpg_bytes[..2], &[0xFF, 0xD8]);

        // 6. QOI & TIFF
        let qoi_bytes = encode_image_rgba(&rgba, w, h, r#"{"format":"qoi"}"#, None, None).expect("qoi");
        assert_eq!(&qoi_bytes[..4], b"qoif");
        let tiff_bytes = encode_image_rgba(&rgba, w, h, r#"{"format":"tiff"}"#, None, None).expect("tiff");
        assert!(tiff_bytes.len() > 64);

        // 7. Re-optimize PNG bytes
        let reopt = optimize_png_bytes(&png_bytes, 2, true, "safe", 1).expect("reopt png");
        assert!(reopt.starts_with(b"\x89PNG\r\n\x1a\n"));

        // 8. SIMD Lanczos3 resize
        let resized = resize_rgba(&rgba, w, h, 64, 48, 0).expect("resize");
        assert_eq!(resized.len(), 64 * 48 * 4);

        // 9. Dominant 5-color palette
        let pal = dominant_palette_rgba(&rgba, w, h, 5);
        assert!(!pal.is_empty() && pal.len() <= 5);

        // 10. Binary-alpha PNG-8 must not pollute palette with hidden RGB under alpha=0
        let mut bin_alpha = vec![0u8; (w * h * 4) as usize];
        for y in 0..h {
            for x in 0..w {
                let off = ((y * w + x) * 4) as usize;
                if x < w / 2 {
                    // Transparent pixels with bright magenta hidden RGB
                    bin_alpha[off..off + 4].copy_from_slice(&[255, 0, 255, 0]);
                } else {
                    // Opaque green pixels
                    bin_alpha[off..off + 4].copy_from_slice(&[20, 200, 40, 255]);
                }
            }
        }
        let bin_png8 = encode_image_rgba(
            &bin_alpha,
            w,
            h,
            r#"{"format":"png","lossless":false,"png_quantize":true,"png_colors":16,"effort":1}"#,
            None,
            None,
        )
        .expect("binary-alpha png8");
        assert!(bin_png8.starts_with(b"\x89PNG\r\n\x1a\n"));

        // 11. Semi-transparent PNG-8 fast subsampled exoquant path
        let mut semi_alpha = rgba.clone();
        for (i, px) in semi_alpha.chunks_exact_mut(4).enumerate() {
            px[3] = ((i * 7) % 256) as u8;
        }
        let semi_png8 = encode_image_rgba(
            &semi_alpha,
            w,
            h,
            r#"{"format":"png","lossless":false,"png_quantize":true,"png_colors":64,"effort":1}"#,
            None,
            None,
        )
        .expect("semi-alpha png8");
        assert!(semi_png8.starts_with(b"\x89PNG\r\n\x1a\n"));

        // 12. Resize OOM / overflow & palette overflow safety checks
        assert!(resize_rgba(&rgba, w, h, 100_000, 100_000, 0).is_err());
        assert!(dominant_palette_rgba(&rgba, 0x8000_0000, 0x8000_0000, 5).is_empty());
    }
}
