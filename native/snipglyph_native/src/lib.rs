mod anim;
mod barcode;
mod codec;
mod export;
mod html;
mod imgcodec;
mod math;
mod ocr;
mod pixels;
mod png_fast;
mod rows;
mod script;
mod svg;

// Links the C SQLite that internal/sqlite calls.
use libsqlite3_sys as _;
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
    match catch_unwind(AssertUnwindSafe(|| unsafe {
        let msg = LAST_ERROR.with(|slot| slot.borrow().clone());
        write_out_bytes(msg.into_bytes(), out_ptr, out_len)
    })) {
        Ok(code) => code,
        Err(_) => SG_ERR_PANIC,
    }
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

/// Writes 1 to out_hit when the point, in device px, is on the document's text.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_hit_text(handle: u64, x_px: i32, y_px: i32, out_hit: *mut u32) -> i32 {
    run_ffi(|| unsafe {
        if out_hit.is_null() {
            return Err("null out_hit".to_string());
        }
        *out_hit = html::hit_text(handle, x_px, y_px)? as u32;
        Ok(())
    })
}

/// Selects the word at the point, in device px, writing 1 to out_ok when there was one.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_html_select_word(handle: u64, x_px: i32, y_px: i32, out_ok: *mut u32) -> i32 {
    run_ffi(|| unsafe {
        if out_ok.is_null() {
            return Err("null out_ok".to_string());
        }
        *out_ok = html::select_word(handle, x_px, y_px)? as u32;
        Ok(())
    })
}

/// Highlights selected text in rgba (0xRRGGBBAA, straight alpha) rather than Blitz's blue.
#[unsafe(no_mangle)]
pub extern "C" fn sg_html_set_selection_color(handle: u64, rgba: u32) -> i32 {
    run_ffi(|| html::set_selection_color(handle, rgba))
}

/// Selects all the document's text.
#[unsafe(no_mangle)]
pub extern "C" fn sg_html_select_all(handle: u64) -> i32 {
    run_ffi(|| html::select_all(handle))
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
) -> i32 {
    run_ffi(|| unsafe {
        let bgra = read_bytes(bgra_ptr, byte_len)?;
        codec::gif_add_frame_bgra(handle, bgra, delay_cs)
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

// ---------- Unified Image Codec, Streaming Animation, Vector SVG & ICC ----------

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_img_probe(
    data_ptr: *const u8,
    data_len: usize,
    out_meta_ptr: *mut *mut u8,
    out_meta_len: *mut usize,
    out_icc_ptr: *mut *mut u8,
    out_icc_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let data = read_bytes(data_ptr, data_len)?;
        let (meta, icc) = imgcodec::probe_image(data)?;
        let json = serde_json::to_vec(&meta).map_err(|e| format!("serialize meta: {e}"))?;
        if write_out_bytes(json, out_meta_ptr, out_meta_len) != SG_OK {
            return Err("failed to write probe meta".to_string());
        }
        if !out_icc_ptr.is_null() && !out_icc_len.is_null() {
            if icc.is_empty() {
                *out_icc_ptr = std::ptr::null_mut();
                *out_icc_len = 0;
            } else if write_out_bytes(icc, out_icc_ptr, out_icc_len) != SG_OK {
                return Err("failed to write icc".to_string());
            }
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_img_decode_bgra(
    data_ptr: *const u8,
    data_len: usize,
    max_dim: u32,
    frame_idx: u32,
    out_w: *mut u32,
    out_h: *mut u32,
    out_px_ptr: *mut *mut u8,
    out_px_len: *mut usize,
    out_meta_ptr: *mut *mut u8,
    out_meta_len: *mut usize,
    out_icc_ptr: *mut *mut u8,
    out_icc_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null out dimensions".to_string());
        }
        let data = read_bytes(data_ptr, data_len)?;
        let (w, h, px, meta, icc) = imgcodec::decode_image_bgra(data, max_dim, frame_idx)?;
        *out_w = w;
        *out_h = h;
        if write_out_bytes(px, out_px_ptr, out_px_len) != SG_OK {
            return Err("failed to write decoded pixels".to_string());
        }
        if !out_meta_ptr.is_null() && !out_meta_len.is_null() {
            let json = serde_json::to_vec(&meta).map_err(|e| format!("serialize meta: {e}"))?;
            if write_out_bytes(json, out_meta_ptr, out_meta_len) != SG_OK {
                return Err("failed to write decoded meta".to_string());
            }
        }
        if !out_icc_ptr.is_null() && !out_icc_len.is_null() {
            if icc.is_empty() {
                *out_icc_ptr = std::ptr::null_mut();
                *out_icc_len = 0;
            } else if write_out_bytes(icc, out_icc_ptr, out_icc_len) != SG_OK {
                return Err("failed to write decoded icc".to_string());
            }
        }
        Ok(())
    })
}

/// Decodes the first frame to straight RGBA.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_img_decode_rgba(
    data_ptr: *const u8,
    data_len: usize,
    out_w: *mut u32,
    out_h: *mut u32,
    out_px_ptr: *mut *mut u8,
    out_px_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() {
            return Err("null out dimensions".to_string());
        }
        let (w, h, px) = imgcodec::decode_image_rgba(read_bytes(data_ptr, data_len)?)?;
        *out_w = w;
        *out_h = h;
        if write_out_bytes(px, out_px_ptr, out_px_len) != SG_OK {
            return Err("failed to write decoded pixels".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_anim_open(
    data_ptr: *const u8,
    data_len: usize,
    out_handle: *mut u64,
    out_info_ptr: *mut *mut u8,
    out_info_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() {
            return Err("null out_handle".to_string());
        }
        let data = read_bytes(data_ptr, data_len)?;
        let (h, info) = anim::anim_open(data)?;
        *out_handle = h;
        let json = serde_json::to_vec(&info).map_err(|e| format!("serialize anim info: {e}"))?;
        if write_out_bytes(json, out_info_ptr, out_info_len) != SG_OK {
            return Err("failed to write anim info".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_anim_next_frame(
    handle: u64,
    out_w: *mut u32,
    out_h: *mut u32,
    out_delay_ms: *mut u32,
    out_frame_idx: *mut u32,
    out_px_ptr: *mut *mut u8,
    out_px_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() || out_delay_ms.is_null() || out_frame_idx.is_null() {
            return Err("null anim frame out ptr".to_string());
        }
        let (w, h, delay, idx, px) = anim::anim_next_frame(handle)?;
        *out_w = w;
        *out_h = h;
        *out_delay_ms = delay;
        *out_frame_idx = idx;
        if write_out_bytes(px, out_px_ptr, out_px_len) != SG_OK {
            return Err("failed to write anim frame".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_anim_seek(
    handle: u64,
    frame_idx: u32,
    out_w: *mut u32,
    out_h: *mut u32,
    out_delay_ms: *mut u32,
    out_frame_idx: *mut u32,
    out_px_ptr: *mut *mut u8,
    out_px_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if out_w.is_null() || out_h.is_null() || out_delay_ms.is_null() || out_frame_idx.is_null() {
            return Err("null anim seek out ptr".to_string());
        }
        let (w, h, delay, idx, px) = anim::anim_seek(handle, frame_idx)?;
        *out_w = w;
        *out_h = h;
        *out_delay_ms = delay;
        *out_frame_idx = idx;
        if write_out_bytes(px, out_px_ptr, out_px_len) != SG_OK {
            return Err("failed to write sought frame".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_anim_close(handle: u64) -> i32 {
    run_ffi(|| anim::anim_close(handle))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_svg_open(
    svg_ptr: *const u8,
    svg_len: usize,
    out_handle: *mut u64,
    out_w: *mut f32,
    out_h: *mut f32,
) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() || out_w.is_null() || out_h.is_null() {
            return Err("null svg open out ptr".to_string());
        }
        let data = read_bytes(svg_ptr, svg_len)?;
        let (h, w, hh) = svg::svg_open(data)?;
        *out_handle = h;
        *out_w = w;
        *out_h = hh;
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_svg_render_viewport(
    handle: u64,
    out_w: u32,
    out_h: u32,
    tx: f32,
    ty: f32,
    scale: f32,
    res_w: *mut u32,
    res_h: *mut u32,
    out_px_ptr: *mut *mut u8,
    out_px_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if res_w.is_null() || res_h.is_null() {
            return Err("null svg render out dims".to_string());
        }
        let (w, h, px) = svg::svg_render_viewport(handle, out_w, out_h, tx, ty, scale)?;
        *res_w = w;
        *res_h = h;
        if write_out_bytes(px, out_px_ptr, out_px_len) != SG_OK {
            return Err("failed to write svg viewport".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_svg_close(handle: u64) -> i32 {
    run_ffi(|| svg::svg_close(handle))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_apply_icc_bgra(
    bgra_ptr: *const u8,
    bgra_len: usize,
    src_icc_ptr: *const u8,
    src_icc_len: usize,
    dst_icc_ptr: *const u8,
    dst_icc_len: usize,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let bgra = read_bytes(bgra_ptr, bgra_len)?;
        let src_icc = read_bytes(src_icc_ptr, src_icc_len)?;
        let dst_icc = if dst_icc_ptr.is_null() || dst_icc_len == 0 {
            None
        } else {
            Some(read_bytes(dst_icc_ptr, dst_icc_len)?)
        };
        let mapped = imgcodec::apply_icc_bgra(bgra, src_icc, dst_icc)?;
        if write_out_bytes(mapped, out_ptr, out_len) != SG_OK {
            return Err("failed to write icc bgra".to_string());
        }
        Ok(())
    })
}

/// Encodes straight RGBA8 pixels using JSON ExportParams (oxipng/libdeflate, libwebp, quantette, jpeg-encoder, qoi, tiff, bmp).
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_encode_image_rgba(
    rgba_ptr: *const u8,
    rgba_len: usize,
    width: u32,
    height: u32,
    params_ptr: *const u8,
    params_len: usize,
    exif_ptr: *const u8,
    exif_len: usize,
    icc_ptr: *const u8,
    icc_len: usize,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if rgba_ptr.is_null() || rgba_len == 0 || out_ptr.is_null() || out_len.is_null() {
            return Err("null pointer argument".to_string());
        }
        let rgba = read_bytes(rgba_ptr, rgba_len)?;
        let params_json = read_utf8(params_ptr, params_len)?;
        let exif = if exif_ptr.is_null() || exif_len == 0 {
            None
        } else {
            Some(read_bytes(exif_ptr, exif_len)?)
        };
        let icc = if icc_ptr.is_null() || icc_len == 0 {
            None
        } else {
            Some(read_bytes(icc_ptr, icc_len)?)
        };
        let encoded = export::encode_image_rgba(rgba, width, height, params_json, exif, icc)?;
        if write_out_bytes(encoded, out_ptr, out_len) != SG_OK {
            return Err("failed to write encoded image bytes".to_string());
        }
        Ok(())
    })
}

/// Encodes straight 32-bit pixels to PNG on every core, for speed rather than size.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_encode_png(
    px_ptr: *const u8,
    px_len: usize,
    width: u32,
    height: u32,
    stride: usize,
    is_bgra: u32,
    level: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let source = png_fast::Source {
            px: read_bytes(px_ptr, px_len)?,
            width: width as usize,
            height: height as usize,
            stride,
            bgra: is_bgra != 0,
        };
        if write_out_bytes(png_fast::encode(source, level)?, out_ptr, out_len) != SG_OK {
            return Err("failed to write png bytes".to_string());
        }
        Ok(())
    })
}

/// Compresses `src` into `dst` as a zlib stream and stores its length in `out_len`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_zlib_pack(
    src_ptr: *const u8,
    src_len: usize,
    level: i32,
    dst_ptr: *mut u8,
    dst_len: usize,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if dst_ptr.is_null() || out_len.is_null() {
            return Err("null output pointer".to_string());
        }
        let level = libdeflater::CompressionLvl::new(level).map_err(|e| format!("zlib level: {e:?}"))?;
        let dst = std::slice::from_raw_parts_mut(dst_ptr, dst_len);
        *out_len = libdeflater::Compressor::new(level)
            .zlib_compress(read_bytes(src_ptr, src_len)?, dst)
            .map_err(|e| format!("zlib: {e}"))?;
        Ok(())
    })
}

/// Expands a zlib stream that must fill `dst` exactly.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_zlib_unpack(src_ptr: *const u8, src_len: usize, dst_ptr: *mut u8, dst_len: usize) -> i32 {
    run_ffi(|| unsafe {
        if dst_ptr.is_null() {
            return Err("null output pointer".to_string());
        }
        let dst = std::slice::from_raw_parts_mut(dst_ptr, dst_len);
        let n = libdeflater::Decompressor::new()
            .zlib_decompress(read_bytes(src_ptr, src_len)?, dst)
            .map_err(|e| format!("zlib: {e}"))?;
        if n != dst_len {
            return Err(format!("zlib stream holds {n} of {dst_len} bytes"));
        }
        Ok(())
    })
}

/// Starts a PNG (`setting` is the deflate level) or JPEG (its quality) whose rows arrive from top to bottom.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_rows_begin(is_jpeg: u32, width: u32, height: u32, setting: u32, out_handle: *mut u64) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() {
            return Err("null out_handle".to_string());
        }
        *out_handle = rows::begin(is_jpeg != 0, width, height, setting)?;
        Ok(())
    })
}

/// Appends whole RGBA rows, whose alpha is ignored, and returns the next bytes of the file.
/// The last row or an error ends the session.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_rows_write(
    handle: u64,
    rgba_ptr: *const u8,
    rgba_len: usize,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let bytes = rows::write(handle, read_bytes(rgba_ptr, rgba_len)?)?;
        if write_out_bytes(bytes, out_ptr, out_len) != SG_OK {
            return Err("failed to write image bytes".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_rows_abort(handle: u64) -> i32 {
    run_ffi(|| rows::abort(handle))
}

/// Losslessly re-optimizes existing PNG bytes via oxipng + libdeflate/zopfli.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_optimize_png(
    png_ptr: *const u8,
    png_len: usize,
    effort: u8,
    optimize_alpha: u8,
    strip_mode_ptr: *const u8,
    strip_mode_len: usize,
    max_threads: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if png_ptr.is_null() || png_len == 0 || out_ptr.is_null() || out_len.is_null() {
            return Err("null pointer argument".to_string());
        }
        let data = read_bytes(png_ptr, png_len)?;
        let strip_raw = read_utf8(strip_mode_ptr, strip_mode_len).unwrap_or("privacy");
        let strip_mode = if strip_raw.is_empty() { "privacy" } else { strip_raw };
        let out = export::optimize_png_bytes(data, effort, optimize_alpha != 0, strip_mode, max_threads)?;
        if write_out_bytes(out, out_ptr, out_len) != SG_OK {
            return Err("failed to write optimized png bytes".to_string());
        }
        Ok(())
    })
}

/// SIMD premultiplied-alpha safe resize of straight RGBA8 pixels.
/// filter: 0=Lanczos3, 1=CatmullRom, 2=Bilinear, 3=Nearest.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_resize_rgba(
    rgba_ptr: *const u8,
    rgba_len: usize,
    src_w: u32,
    src_h: u32,
    dst_w: u32,
    dst_h: u32,
    filter: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if rgba_ptr.is_null() || rgba_len == 0 || out_ptr.is_null() || out_len.is_null() {
            return Err("null pointer argument".to_string());
        }
        let rgba = read_bytes(rgba_ptr, rgba_len)?;
        let resized = export::resize_rgba(rgba, src_w, src_h, dst_w, dst_h, filter)?;
        if write_out_bytes(resized, out_ptr, out_len) != SG_OK {
            return Err("failed to write resized rgba bytes".to_string());
        }
        Ok(())
    })
}

/// Extracts dominant RGB swatch triples (`[r0,g0,b0, r1,g1,b1, ...]`) from straight RGBA8 pixels.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_dominant_palette_rgba(
    rgba_ptr: *const u8,
    rgba_len: usize,
    width: u32,
    height: u32,
    max_colors: u8,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        if rgba_ptr.is_null() || rgba_len == 0 || out_ptr.is_null() || out_len.is_null() {
            return Err("null pointer argument".to_string());
        }
        let rgba = read_bytes(rgba_ptr, rgba_len)?;
        let pal = export::dominant_palette_rgba(rgba, width, height, max_colors);
        let mut flat = Vec::with_capacity(pal.len() * 3);
        for rgb in pal {
            flat.extend_from_slice(&rgb);
        }
        if write_out_bytes(flat, out_ptr, out_len) != SG_OK {
            return Err("failed to write palette bytes".to_string());
        }
        Ok(())
    })
}

/// Loads the built-in OCR models from caller-supplied bytes (ONNX and the
/// dictionary build.py packs, plain or gzipped); `threads` sizes the
/// inference pool (0: rten's default physical-core pool).
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_ocr_open(
    det_ptr: *const u8,
    det_len: usize,
    rec_ptr: *const u8,
    rec_len: usize,
    dict_ptr: *const u8,
    dict_len: usize,
    threads: u32,
    out_handle: *mut u64,
) -> i32 {
    run_ffi(|| unsafe {
        if out_handle.is_null() {
            return Err("null out_handle".to_string());
        }
        let det = read_bytes(det_ptr, det_len)?;
        let rec = read_bytes(rec_ptr, rec_len)?;
        let dict = read_bytes(dict_ptr, dict_len)?;
        *out_handle = ocr::open(det, rec, dict, threads)?;
        Ok(())
    })
}

/// Recognises a top-down BGRA bitmap; writes JSON shaped like Go's ocr.Result.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_ocr_recognize(
    handle: u64,
    bgra_ptr: *const u8,
    bgra_len: usize,
    width: u32,
    height: u32,
    stride: u32,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let bgra = read_bytes(bgra_ptr, bgra_len)?;
        let json = ocr::recognize(handle, bgra, width, height, stride)?;
        if write_out_bytes(json, out_ptr, out_len) != SG_OK {
            return Err("failed to write ocr result".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn sg_ocr_close(handle: u64) -> i32 {
    run_ffi(|| ocr::close(handle))
}

/// Writes the name of the embedded OCR models, e.g. "PP-OCRv6".
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_ocr_version(out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    run_ffi(|| unsafe {
        if write_out_bytes(ocr::version().as_bytes().to_vec(), out_ptr, out_len) != SG_OK {
            return Err("failed to write ocr version".to_string());
        }
        Ok(())
    })
}

// ---------- Script Engine ----------

/// Opens a JavaScript global scope and runs `prelude` in it. Calls on one handle must not overlap.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_script_open(
    host: script::HostCall,
    user: usize,
    prelude_ptr: *const u8,
    prelude_len: usize,
    out_handle: *mut u64,
) -> i32 {
    run_ffi(|| unsafe {
        let runtime = script::Runtime::new(host, user, read_utf8(prelude_ptr, prelude_len)?)?;
        *out_handle = Box::into_raw(Box::new(runtime)) as u64;
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_script_eval(
    handle: u64,
    code_ptr: *const u8,
    code_len: usize,
    out_ptr: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    run_ffi(|| unsafe {
        let runtime = &*(handle as *const script::Runtime);
        let text = runtime.eval(read_utf8(code_ptr, code_len)?)?;
        if write_out_bytes(text.into_bytes(), out_ptr, out_len) != SG_OK {
            return Err("failed to write script result".to_string());
        }
        Ok(())
    })
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn sg_script_close(handle: u64) -> i32 {
    run_ffi(|| unsafe {
        drop(Box::from_raw(handle as *mut script::Runtime));
        Ok(())
    })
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
        assert!(w > 0 && w <= 480 && hh >= 60, "{w}x{hh}");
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
        codec::gif_add_frame_bgra(gh, &bgra, 10).expect("gif frame");
        let gif_bytes = codec::gif_finish(gh).expect("gif finish");
        assert!(gif_bytes.starts_with(b"GIF89a") || gif_bytes.starts_with(b"GIF87a"));
    }
}
