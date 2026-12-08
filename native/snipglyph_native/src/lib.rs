mod barcode;
mod codec;
mod html;
mod math;
mod svg;

use std::any::Any;
use std::cell::RefCell;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::slice;
use std::sync::Once;

pub const SG_OK: i32 = 0;
pub const SG_ERR_INVALID_ARG: i32 = -1;
pub const SG_ERR_FAILED: i32 = -2;
pub const SG_ERR_PANIC: i32 = -99;

static PANIC_HOOK_ONCE: Once = Once::new();

thread_local! {
    static LAST_ERROR: RefCell<String> = const { RefCell::new(String::new()) };
    static LAST_PANIC_DETAIL: RefCell<String> = const { RefCell::new(String::new()) };
}

/// Installs a non-stderr panic hook (safe in `-H=windowsgui` processes where stderr is closed)
/// that records exact file:line:column and panic payload into thread-local storage.
pub(crate) fn install_panic_hook() {
    PANIC_HOOK_ONCE.call_once(|| {
        std::panic::set_hook(Box::new(|info| {
            let loc = info
                .location()
                .map(|l| format!("{}:{}:{}", l.file(), l.line(), l.column()))
                .unwrap_or_else(|| "unknown".to_string());
            let payload = if let Some(s) = info.payload().downcast_ref::<&str>() {
                (*s).to_string()
            } else if let Some(s) = info.payload().downcast_ref::<String>() {
                s.clone()
            } else {
                "unknown panic payload".to_string()
            };
            let formatted = format!("rust panic at {loc}: {payload}");
            LAST_PANIC_DETAIL.with(|slot| {
                *slot.borrow_mut() = formatted;
            });
        }));
    });
}

pub(crate) fn clear_panic_detail() {
    LAST_PANIC_DETAIL.with(|slot| slot.borrow_mut().clear());
}

pub(crate) fn take_panic_message(payload: &(dyn Any + Send)) -> String {
    let from_hook = LAST_PANIC_DETAIL.with(|slot| {
        let mut b = slot.borrow_mut();
        std::mem::take(&mut *b)
    });
    if !from_hook.is_empty() {
        return from_hook;
    }
    if let Some(s) = payload.downcast_ref::<&str>() {
        format!("rust panic: {s}")
    } else if let Some(s) = payload.downcast_ref::<String>() {
        format!("rust panic: {s}")
    } else {
        "rust panic: unknown payload".to_string()
    }
}

fn set_last_error(msg: String) {
    LAST_ERROR.with(|slot| {
        *slot.borrow_mut() = msg;
    });
}

fn clear_last_error() {
    LAST_ERROR.with(|slot| slot.borrow_mut().clear());
    clear_panic_detail();
}

/// Allocates a boxed byte slice and hands ownership to the caller (released via `sg_free`).
unsafe fn write_out_bytes(data: Vec<u8>, out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    if out_ptr.is_null() || out_len.is_null() {
        set_last_error("null output pointer".to_string());
        return SG_ERR_INVALID_ARG;
    }
    let mut boxed = data.into_boxed_slice();
    let len = boxed.len();
    let ptr = boxed.as_mut_ptr();
    std::mem::forget(boxed);
    unsafe {
        *out_ptr = ptr;
        *out_len = len;
    }
    SG_OK
}

unsafe fn read_utf8<'a>(ptr: *const u8, len: usize) -> Result<&'a str, String> {
    if len == 0 {
        return Ok("");
    }
    if ptr.is_null() {
        return Err("null input pointer".to_string());
    }
    let bytes = unsafe { slice::from_raw_parts(ptr, len) };
    std::str::from_utf8(bytes).map_err(|e| format!("invalid utf-8: {e}"))
}

unsafe fn read_bytes<'a>(ptr: *const u8, len: usize) -> Result<&'a [u8], String> {
    if len == 0 {
        return Ok(&[]);
    }
    if ptr.is_null() {
        return Err("null input pointer".to_string());
    }
    Ok(unsafe { slice::from_raw_parts(ptr, len) })
}

fn run_ffi<F: FnOnce() -> Result<(), String>>(f: F) -> i32 {
    install_panic_hook();
    clear_last_error();
    match catch_unwind(AssertUnwindSafe(f)) {
        Ok(Ok(())) => SG_OK,
        Ok(Err(msg)) => {
            set_last_error(msg);
            SG_ERR_FAILED
        }
        Err(payload) => {
            set_last_error(take_panic_message(payload.as_ref()));
            SG_ERR_PANIC
        }
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_abi_version() -> u32 {
    1
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_free(ptr: *mut u8, len: usize) {
    if ptr.is_null() || len == 0 {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| unsafe {
        let slice_ptr = std::ptr::slice_from_raw_parts_mut(ptr, len);
        let _ = Box::from_raw(slice_ptr);
    }));
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_last_error(out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    let msg = LAST_ERROR.with(|slot| slot.borrow().clone());
    unsafe { write_out_bytes(msg.into_bytes(), out_ptr, out_len) }
}

// ---------- Formula Engine ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_math_is_formula(text_ptr: *const u8, text_len: usize) -> i32 {
    match catch_unwind(AssertUnwindSafe(|| unsafe {
        let text = read_utf8(text_ptr, text_len).ok()?;
        Some(if math::is_latex_formula(text) { 1 } else { 0 })
    })) {
        Ok(Some(v)) => v,
        _ => 0,
    }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_math_to_svg(
    latex_ptr: *const u8,
    latex_len: usize,
    display_mode: u32,
    font_size_px: u32,
    color_rgba: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let latex = read_utf8(latex_ptr, latex_len)?;
        let svg_str = math::render_svg(latex, display_mode != 0, font_size_px, color_rgba)?;
        let code = write_out_bytes(svg_str.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write svg output".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_math_to_bgra(
    latex_ptr: *const u8,
    latex_len: usize,
    display_mode: u32,
    font_size_px: u32,
    dpi_scale_x100: u32,
    color_rgba: u32,
    out_w: *mut u32,
    out_h: *mut u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null dimension output".to_string());
        }
        let latex = read_utf8(latex_ptr, latex_len)?;
        let (w, h, bgra) = math::render_bgra(
            latex,
            display_mode != 0,
            font_size_px,
            dpi_scale_x100,
            color_rgba,
        )?;
        *out_w = w;
        *out_h = h;
        let code = write_out_bytes(bgra, out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write bgra output".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_math_convert(
    latex_ptr: *const u8,
    latex_len: usize,
    target_fmt: u32,
    display_mode: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let latex = read_utf8(latex_ptr, latex_len)?;
        let converted = math::convert(latex, target_fmt, display_mode != 0)?;
        let code = write_out_bytes(converted.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write math convert output".to_string());
        }
        Ok(())
    })
}

// ---------- HTML & Markdown Engine (Blitz 0.3) ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_markdown_to_html(
    md_ptr: *const u8,
    md_len: usize,
    render_math_svg: u32,
    dark_mode: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let md = read_utf8(md_ptr, md_len)?;
        let out = html::markdown_to_html(md, render_math_svg != 0, dark_mode != 0);
        let code = write_out_bytes(out.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write html output".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_create(
    content_ptr: *const u8,
    content_len: usize,
    is_markdown: u32,
    max_width_px: u32,
    dpi_scale_x100: u32,
    dark_mode: u32,
    out_handle: *mut u64,
) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() {
            return Err("null handle out ptr".to_string());
        }
        let content = read_utf8(content_ptr, content_len)?;
        let h = html::create(
            content,
            is_markdown != 0,
            max_width_px,
            dpi_scale_x100,
            dark_mode != 0,
        )?;
        *out_handle = h;
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_html_destroy(handle: u64) -> i32 {
    run_ffi(|| html::destroy(handle))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_measure(
    handle: u64,
    max_width_px: u32,
    dpi_scale_x100: u32,
    out_w: *mut u32,
    out_h: *mut u32,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null out dimensions".to_string());
        }
        let (w, h) = html::measure(handle, max_width_px, dpi_scale_x100)?;
        *out_w = w;
        *out_h = h;
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_render_bgra(
    handle: u64,
    width_px: u32,
    height_px: u32,
    scroll_y_px: i32,
    out_w: *mut u32,
    out_h: *mut u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null out dimensions".to_string());
        }
        let (w, h, bgra) = html::render_bgra(handle, width_px, height_px, scroll_y_px)?;
        *out_w = w;
        *out_h = h;
        let code = write_out_bytes(bgra, out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write html bgra".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_html_pointer(
    handle: u64,
    kind: u32,
    x_px: i32,
    y_px: i32,
    buttons: u32,
    mods: u32,
) -> i32 {
    run_ffi(|| html::pointer_event(handle, kind, x_px, y_px, buttons, mods))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_get_selected_text(
    handle: u64,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let s = html::get_selected_text(handle)?;
        let code = write_out_bytes(s.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write selected text".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_get_plain_text(
    handle: u64,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let s = html::get_plain_text(handle)?;
        let code = write_out_bytes(s.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write plain text".to_string());
        }
        Ok(())
    })
}

// ---------- General SVG Engine (resvg 0.50) ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_svg_to_bgra(
    svg_ptr: *const u8,
    svg_len: usize,
    target_w: u32,
    target_h: u32,
    scale_x100: u32,
    out_w: *mut u32,
    out_h: *mut u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null out dimensions".to_string());
        }
        let svg_bytes = read_bytes(svg_ptr, svg_len)?;
        let (w, h, bgra) = svg::render_svg_bgra(svg_bytes, target_w, target_h, scale_x100)?;
        *out_w = w;
        *out_h = h;
        let code = write_out_bytes(bgra, out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write svg bgra".to_string());
        }
        Ok(())
    })
}

// ---------- Industrial Barcode & QR Decoder (rxing 0.9) ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_barcode_decode_bgra(
    bgra_ptr: *const u8,
    width: u32,
    height: u32,
    qr_only: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let len = (width as usize)
            .checked_mul(height as usize)
            .and_then(|n| n.checked_mul(4))
            .ok_or_else(|| "barcode image overflow".to_string())?;
        let bgra = read_bytes(bgra_ptr, len)?;
        let json = barcode::decode_barcodes_bgra(bgra, width, height, qr_only != 0)?;
        let code = write_out_bytes(json.into_bytes(), out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write barcode json".to_string());
        }
        Ok(())
    })
}

// ---------- Permissive WebP & Animated GIF Codecs ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_encode_webp_bgra(
    bgra_ptr: *const u8,
    width: u32,
    height: u32,
    quality: u32,
    exif_ptr: *const u8,
    exif_len: usize,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let len = (width as usize)
            .checked_mul(height as usize)
            .and_then(|n| n.checked_mul(4))
            .ok_or_else(|| "webp image overflow".to_string())?;
        let bgra = read_bytes(bgra_ptr, len)?;
        let exif = if exif_ptr.is_null() || exif_len == 0 {
            None
        } else {
            Some(read_bytes(exif_ptr, exif_len)?)
        };
        let webp = codec::encode_webp_bgra(bgra, width, height, quality, exif)?;
        let code = write_out_bytes(webp, out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write webp bytes".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_gif_begin(
    width: u32,
    height: u32,
    repeat_count: u32,
    out_handle: *mut u64,
) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() {
            return Err("null gif handle ptr".to_string());
        }
        *out_handle = codec::gif_begin(width, height, repeat_count)?;
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_gif_add_frame_bgra(
    handle: u64,
    bgra_ptr: *const u8,
    byte_len: usize,
    delay_cs: u32,
    speed: u32,
) -> i32 {
    run_ffi(|| unsafe {
        let bgra = read_bytes(bgra_ptr, byte_len)?;
        codec::gif_add_frame_bgra(handle, bgra, delay_cs, speed)
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_gif_finish(
    handle: u64,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let bytes = codec::gif_finish(handle)?;
        let code = write_out_bytes(bytes, out_ptr, out_len);
        if code != SG_OK {
            return Err("failed to write gif bytes".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_gif_abort(handle: u64) -> i32 {
    run_ffi(|| codec::gif_abort(handle))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_math_svg_and_conversions() {
        let latex = r"\frac{-b \pm \sqrt{b^2 - 4ac}}{2a}";
        assert!(math::is_latex_formula(latex));
        assert!(!math::is_latex_formula(r"C:\Users\Alioth\Documents\file.txt"));
        assert!(!math::is_latex_formula("hello world"));

        let svg = math::render_svg(latex, true, 32, 0x111111FF).expect("svg");
        assert!(svg.contains("<svg"));
        assert!(svg.contains("<path"));

        let (w, h, bgra) = math::render_bgra(latex, true, 32, 150, 0x111111FF).expect("bgra");
        assert!(w > 20 && h > 20);
        assert_eq!(bgra.len(), (w as usize) * (h as usize) * 4);

        let mml = math::convert(latex, math::FMT_MATHML, true).expect("mathml");
        assert!(mml.contains("<math"));
        let omml = math::convert(latex, math::FMT_OMML, true).expect("omml");
        assert!(omml.contains("oMath"));
        let typst = math::convert(latex, math::FMT_TYPST, true).expect("typst");
        assert!(!typst.is_empty());
        let am = math::convert(latex, math::FMT_ASCIIMATH, true).expect("asciimath");
        assert!(am.contains("sqrt"));
    }

    #[test]
    fn test_html_blitz_markdown_and_selection() {
        let md = "# Title\n\nInline $x^2 + 1$ and **bold** text.\n\n| A | B |\n|---|---|\n| 1 | 2 |";
        let h = html::create(md, true, 480, 100, false).expect("create html");
        let (w, hh) = html::measure(h, 480, 100).expect("measure");
        assert!(w == 480 && hh >= 60);
        let (rw, rh, bgra) = html::render_bgra(h, w, hh, 0).expect("render");
        assert_eq!(bgra.len(), (rw as usize) * (rh as usize) * 4);
        assert!(bgra.iter().any(|&b| b != 0));
        html::destroy(h).expect("destroy");
    }

    #[test]
    fn test_webp_and_gif_encoding() {
        let w = 16u32;
        let h = 16u32;
        let mut bgra = vec![0u8; (w * h * 4) as usize];
        for px in bgra.chunks_exact_mut(4) {
            px[0] = 247;
            px[1] = 133;
            px[2] = 4;
            px[3] = 255;
        }
        let webp_lossless = codec::encode_webp_bgra(&bgra, w, h, 100, None).expect("webp lossless");
        assert!(webp_lossless.starts_with(b"RIFF"));
        let webp_lossy = codec::encode_webp_bgra(&bgra, w, h, 80, None).expect("webp lossy");
        assert!(webp_lossy.starts_with(b"RIFF"));

        let gh = codec::gif_begin(w, h, 0).expect("gif begin");
        codec::gif_add_frame_bgra(gh, &bgra, 10, 10).expect("gif frame");
        let gif_bytes = codec::gif_finish(gh).expect("gif finish");
        assert!(gif_bytes.starts_with(b"GIF89a") || gif_bytes.starts_with(b"GIF87a"));
    }
}
