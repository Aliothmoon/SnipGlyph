use anyrender::{
    AntiAliasing, BoxShadowKind, Filter, Glyph, ImageRenderer, MaskMode, NonUniformRoundedRect,
    NormalizedCoord, Paint, PaintRef, PaintScene, RegisterResourceError, RenderContext, ResourceId,
};
use kurbo::{Affine, Shape, Stroke, Vec2};
use peniko::{BlendMode, Color, Fill, FontData, StyleRef};
use std::any::Any;
use anyrender_vello_cpu::VelloCpuImageRenderer;
use atomic_refcell::AtomicRefCell;
use blitz_dom::node::SpecialElementData;
use blitz_dom::{BaseDocument, Document, DocumentConfig, NodeId};
use blitz_html::HtmlDocument;
use blitz_traits::{
    events::{
        BlitzPointerEvent, BlitzPointerId, MouseEventButton, MouseEventButtons, Point,
        PointerCoords, PointerDetails, UiEvent,
    },
    shell::{ColorScheme, Viewport},
};
use keyboard_types::Modifiers;
use pulldown_cmark::{Options as MdOptions, Parser as MdParser, html as md_html};
use std::collections::HashMap;
use std::sync::{
    Arc, LazyLock,
    atomic::{AtomicU64, Ordering},
    mpsc,
};
use std::thread;

struct HtmlSession {
    doc: BaseDocument,
    plain_text: String,
    scale: f32,
    width_px: u32,
    height_px: u32,
    /// The widest width and scale the last measure fitted the content into.
    measured_for: Option<(u32, f32)>,
    dark_mode: bool,
    renderer: Option<VelloCpuImageRenderer>,
    rgba_scratch: Vec<u8>,
    /// What selected text is highlighted with, instead of Blitz's fixed light blue.
    selection: Option<Color>,
}

enum HtmlCmd {
    Create {
        content: String,
        is_markdown: bool,
        max_width_px: u32,
        dpi_scale_x100: u32,
        dark_mode: bool,
        reply: mpsc::SyncSender<Result<u64, String>>,
    },
    Destroy {
        handle: u64,
        reply: mpsc::SyncSender<Result<(), String>>,
    },
    Measure {
        handle: u64,
        max_width_px: u32,
        dpi_scale_x100: u32,
        reply: mpsc::SyncSender<Result<(u32, u32), String>>,
    },
    RenderBgra {
        handle: u64,
        width_px: u32,
        height_px: u32,
        scroll_y_px: i32,
        reply: mpsc::SyncSender<Result<(u32, u32, Vec<u8>), String>>,
    },
    Pointer {
        handle: u64,
        kind: u32,
        x_px: i32,
        y_px: i32,
        buttons_mask: u32,
        mods_mask: u32,
        reply: mpsc::SyncSender<Result<(), String>>,
    },
    GetSelectedText {
        handle: u64,
        reply: mpsc::SyncSender<Result<String, String>>,
    },
    HitText {
        handle: u64,
        x_px: i32,
        y_px: i32,
        reply: mpsc::SyncSender<Result<bool, String>>,
    },
    SelectAll {
        handle: u64,
        reply: mpsc::SyncSender<Result<(), String>>,
    },
    SetSelectionColor {
        handle: u64,
        rgba: u32,
        reply: mpsc::SyncSender<Result<(), String>>,
    },
    SelectWord {
        handle: u64,
        x_px: i32,
        y_px: i32,
        reply: mpsc::SyncSender<Result<bool, String>>,
    },
    GetPlainText {
        handle: u64,
        reply: mpsc::SyncSender<Result<String, String>>,
    },
}

static NEXT_HTML_ID: AtomicU64 = AtomicU64::new(1);

/// Dedicated thread owning all `!Send` Blitz `BaseDocument` sessions cleanly and safely.
static HTML_WORKER: LazyLock<mpsc::Sender<HtmlCmd>> = LazyLock::new(|| {
    let (tx, rx) = mpsc::channel::<HtmlCmd>();
    let _ = thread::Builder::new()
        .name("snipglyph-blitz".to_string())
        .spawn(move || worker_loop(rx));
    tx
});

fn run_session_op<T>(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: Option<u64>,
    f: impl FnOnce(&mut HashMap<u64, HtmlSession>) -> Result<T, String>,
) -> Result<T, String> {
    crate::clear_panic_detail();
    match std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| f(sessions))) {
        Ok(res) => res,
        Err(payload) => {
            if let Some(h) = handle {
                // Evict potentially inconsistent DOM session so subsequent documents remain clean.
                sessions.remove(&h);
            }
            Err(crate::take_panic_message(payload.as_ref()))
        }
    }
}

fn worker_loop(rx: mpsc::Receiver<HtmlCmd>) {
    crate::install_panic_hook();
    let mut sessions: HashMap<u64, HtmlSession> = HashMap::new();
    while let Ok(cmd) = rx.recv() {
        match cmd {
            HtmlCmd::Create {
                content,
                is_markdown,
                max_width_px,
                dpi_scale_x100,
                dark_mode,
                reply,
            } => {
                let res = run_session_op(&mut sessions, None, |s| {
                    create_local(
                        s,
                        &content,
                        is_markdown,
                        max_width_px,
                        dpi_scale_x100,
                        dark_mode,
                    )
                });
                let _ = reply.send(res);
            }
            HtmlCmd::Destroy { handle, reply } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    s.remove(&handle);
                    Ok(())
                });
                let _ = reply.send(res);
            }
            HtmlCmd::Measure {
                handle,
                max_width_px,
                dpi_scale_x100,
                reply,
            } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    measure_local(s, handle, max_width_px, dpi_scale_x100)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::RenderBgra {
                handle,
                width_px,
                height_px,
                scroll_y_px,
                reply,
            } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    render_bgra_local(s, handle, width_px, height_px, scroll_y_px)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::Pointer {
                handle,
                kind,
                x_px,
                y_px,
                buttons_mask,
                mods_mask,
                reply,
            } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    pointer_local(s, handle, kind, x_px, y_px, buttons_mask, mods_mask)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::GetSelectedText { handle, reply } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    s.get(&handle)
                        .map(|sess| sess.doc.get_selected_text().unwrap_or_default())
                        .ok_or_else(|| "invalid html handle".to_string())
                });
                let _ = reply.send(res);
            }
            HtmlCmd::HitText {
                handle,
                x_px,
                y_px,
                reply,
            } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    hit_text_local(s, handle, x_px, y_px)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::SelectWord {
                handle,
                x_px,
                y_px,
                reply,
            } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    select_word_local(s, handle, x_px, y_px)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::SetSelectionColor { handle, rgba, reply } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    let sess = s
                        .get_mut(&handle)
                        .ok_or_else(|| "invalid html handle".to_string())?;
                    let [r, g, b, a] = rgba.to_be_bytes();
                    sess.selection = Some(Color::from_rgba8(r, g, b, a));
                    Ok(())
                });
                let _ = reply.send(res);
            }
            HtmlCmd::SelectAll { handle, reply } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    select_all_local(s, handle)
                });
                let _ = reply.send(res);
            }
            HtmlCmd::GetPlainText { handle, reply } => {
                let res = run_session_op(&mut sessions, Some(handle), |s| {
                    s.get(&handle)
                        .map(|sess| sess.plain_text.clone())
                        .ok_or_else(|| "invalid html handle".to_string())
                });
                let _ = reply.send(res);
            }
        }
    }
}

/// Converts Markdown (including inline `$...$` and block `$$...$$` math) to styled HTML.
pub fn markdown_to_html(md: &str, render_math_svg: bool, dark_mode: bool) -> String {
    let preprocessed = if render_math_svg {
        replace_markdown_math_with_svg(md, dark_mode)
    } else {
        md.to_string()
    };

    let mut opts = MdOptions::empty();
    opts.insert(MdOptions::ENABLE_TABLES);
    opts.insert(MdOptions::ENABLE_STRIKETHROUGH);
    opts.insert(MdOptions::ENABLE_TASKLISTS);
    let parser = MdParser::new_ext(&preprocessed, opts);
    let mut body = String::with_capacity(preprocessed.len() + 256);
    md_html::push_html(&mut body, parser);
    wrap_html_document(&body, dark_mode, true)
}

fn replace_markdown_math_with_svg(md: &str, dark_mode: bool) -> String {
    let color = if dark_mode { 0xF3F3F3FF } else { 0x1A1A1AFF };
    let mut out = String::with_capacity(md.len() + 256);
    let bytes = md.as_bytes();
    let n = bytes.len();
    let mut i = 0usize;
    let mut in_fence = false;
    let mut in_inline_code = false;

    while i < n {
        if !in_inline_code && i + 2 < n && &bytes[i..i + 3] == b"```" {
            in_fence = !in_fence;
            out.push_str("```");
            i += 3;
            continue;
        }
        if !in_fence && bytes[i] == b'`' {
            in_inline_code = !in_inline_code;
            out.push('`');
            i += 1;
            continue;
        }
        if in_fence || in_inline_code {
            let ch = md[i..].chars().next().unwrap();
            out.push(ch);
            i += ch.len_utf8();
            continue;
        }

        if i + 1 < n && bytes[i] == b'$' && bytes[i + 1] == b'$' {
            if let Some(rel_end) = md[i + 2..].find("$$") {
                let expr = md[i + 2..i + 2 + rel_end].trim();
                if !expr.is_empty()
                    && let Ok(svg) = crate::math::render_svg(expr, true, 22, color)
                {
                    out.push_str("<div class=\"sg-math-block\">");
                    out.push_str(&svg);
                    out.push_str("</div>");
                    i += 2 + rel_end + 2;
                    continue;
                }
            }
        }

        if bytes[i] == b'$' && (i == 0 || bytes[i - 1] != b'\\') {
            if let Some(rel_end) = md[i + 1..].find('$') {
                let expr = &md[i + 1..i + 1 + rel_end];
                if !expr.is_empty()
                    && !expr.contains('\n')
                    && !expr.starts_with(' ')
                    && !expr.ends_with(' ')
                    && let Ok(svg) = crate::math::render_svg(expr, false, 16, color)
                {
                    out.push_str("<span class=\"sg-math-inline\">");
                    out.push_str(&svg);
                    out.push_str("</span>");
                    i += 1 + rel_end + 1;
                    continue;
                }
            }
        }

        let ch = md[i..].chars().next().unwrap();
        out.push(ch);
        i += ch.len_utf8();
    }
    out
}

fn wrap_html_document(raw_html: &str, dark_mode: bool, is_markdown: bool) -> String {
    let trimmed = raw_html.trim();
    let lower = trimmed.to_ascii_lowercase();
    let (bg, fg, border, code_bg, link) = if dark_mode {
        ("#202020", "#F3F3F3", "#3A3A3A", "#2C2C2C", "#60CDFF")
    } else {
        ("#FFFFFF", "#1B1B1B", "#E0E0E0", "#F3F4F6", "#0067C0")
    };
    let base_css = format!(
        r#"<style>
html {{ margin: 0; padding: 0; background: {bg}; }}
body {{
  margin: 0;
  padding: 10px 12px;
  background: {bg};
  color: {fg};
  font-family: "Microsoft YaHei UI", "Segoe UI", sans-serif;
  font-size: 14px;
  line-height: 1.55;
  overflow-wrap: break-word;
}}
a {{ color: {link}; }}
pre, code {{
  font-family: "Cascadia Code", "Consolas", monospace;
  background: {code_bg};
  border-radius: 4px;
}}
code {{ padding: 1px 4px; font-size: 0.92em; }}
pre {{ padding: 8px 10px; overflow-x: auto; }}
pre code {{ background: transparent; padding: 0; }}
table {{ border-collapse: collapse; margin: 6px 0; max-width: 100%; }}
th, td {{ border: 1px solid {border}; padding: 4px 8px; text-align: left; }}
blockquote {{
  margin: 6px 0;
  padding: 2px 10px;
  border-left: 3px solid {link};
  opacity: 0.9;
}}
img, svg {{ max-width: 100%; height: auto; }}
.sg-math-block {{ display: block; text-align: center; margin: 8px 0; }}
.sg-math-inline {{ display: inline-block; vertical-align: middle; }}
</style>"#
    );

    if !is_markdown && (lower.contains("<html") || lower.contains("<!doctype")) {
        if let Some(pos) = lower.find("<head>") {
            let mut s = String::with_capacity(trimmed.len() + base_css.len());
            s.push_str(&trimmed[..pos + 6]);
            s.push_str(&base_css);
            s.push_str(&trimmed[pos + 6..]);
            return s;
        }
        return format!("{base_css}{trimmed}");
    }

    format!(
        "<!DOCTYPE html><html><head><meta charset=\"utf-8\">{base_css}</head><body>{trimmed}</body></html>"
    )
}

fn strip_html_to_plain(html: &str) -> String {
    let mut out = String::with_capacity(html.len() / 2);
    let mut in_tag = false;
    let mut in_skip = false;
    let mut tag_buf = String::new();
    for ch in html.chars() {
        match ch {
            '<' => {
                in_tag = true;
                tag_buf.clear();
            }
            '>' if in_tag => {
                in_tag = false;
                let t = tag_buf.trim().to_ascii_lowercase();
                if t.starts_with("style") || t.starts_with("script") {
                    in_skip = true;
                } else if t.starts_with("/style") || t.starts_with("/script") {
                    in_skip = false;
                } else if t.starts_with("br")
                    || t.starts_with("/p")
                    || t.starts_with("/div")
                    || t.starts_with("/li")
                    || t.starts_with("/tr")
                    || t.starts_with("/h")
                {
                    if !out.ends_with('\n') {
                        out.push('\n');
                    }
                }
            }
            _ if in_tag => tag_buf.push(ch),
            _ if !in_skip => out.push(ch),
            _ => {}
        }
    }
    out.replace("&nbsp;", " ")
        .replace("&lt;", "<")
        .replace("&gt;", ">")
        .replace("&amp;", "&")
        .replace("&quot;", "\"")
        .trim()
        .to_string()
}

/// The tallest a document measures, in device px: a text pin scrolls through all of it.
const MAX_DOC_HEIGHT_PX: u32 = 1 << 20;

fn measure_doc_height(doc: &BaseDocument, scale: f32) -> u32 {
    let root = doc.root_element();
    let fl = root.final_layout();
    let h_css = fl.size.height.max(fl.scrollable_overflow_rect.bottom());
    let h_px = (h_css * scale).ceil() as u32;
    h_px.max(32)
}

fn create_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    content: &str,
    is_markdown: bool,
    max_width_px: u32,
    dpi_scale_x100: u32,
    dark_mode: bool,
) -> Result<u64, String> {
    let scale = (dpi_scale_x100 as f32 / 100.0).clamp(0.1, 16.0);
    let width_px = max_width_px.clamp(80, 4096);
    let init_h = 600u32;

    let html = if is_markdown {
        markdown_to_html(content, true, dark_mode)
    } else {
        wrap_html_document(content, dark_mode, false)
    };
    let plain_text = if is_markdown {
        content.to_string()
    } else {
        strip_html_to_plain(content)
    };

    let scheme = if dark_mode {
        ColorScheme::Dark
    } else {
        ColorScheme::Light
    };
    let viewport = Viewport::new(width_px, init_h, scale, scheme);
    let mut cfg = DocumentConfig::default();
    cfg.viewport = Some(viewport);

    let mut doc: BaseDocument = HtmlDocument::from_html(&html, cfg).into_inner();
    doc.resolve(0.0);

    let measured_h = measure_doc_height(&doc, scale).clamp(32, MAX_DOC_HEIGHT_PX);
    let final_vp = Viewport::new(width_px, measured_h, scale, scheme);
    doc.set_viewport(final_vp);
    doc.resolve(0.0);

    let id = NEXT_HTML_ID.fetch_add(1, Ordering::Relaxed);
    sessions.insert(
        id,
        HtmlSession {
            doc,
            plain_text,
            scale,
            width_px,
            height_px: measured_h,
            measured_for: None,
            dark_mode,
            renderer: None,
            rgba_scratch: Vec::new(),
            selection: None,
        },
    );
    Ok(id)
}

fn measure_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: u64,
    max_width_px: u32,
    dpi_scale_x100: u32,
) -> Result<(u32, u32), String> {
    let sess = sessions
        .get_mut(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;
    let scale = (dpi_scale_x100 as f32 / 100.0).clamp(0.1, 16.0);
    let w = max_width_px.clamp(80, 4096);
    if let Some((mw, ms)) = sess.measured_for {
        if mw == w && (ms - scale).abs() < 1e-4 {
            return Ok((sess.width_px, sess.height_px));
        }
    }
    let scheme = if sess.dark_mode {
        ColorScheme::Dark
    } else {
        ColorScheme::Light
    };
    sess.scale = scale;
    // Lay out at the widest allowed, then narrow to what the content takes, so a short text
    // gets a small pin rather than the whole width.
    sess.doc.set_viewport(Viewport::new(w, 600, scale, scheme));
    sess.doc.resolve(0.0);
    let fit = content_width_px(&sess.doc, scale).clamp(1, w);
    sess.doc.set_viewport(Viewport::new(fit, 600, scale, scheme));
    sess.doc.resolve(0.0);
    let h = measure_doc_height(&sess.doc, scale).clamp(32, MAX_DOC_HEIGHT_PX);
    sess.width_px = fit;
    sess.height_px = h;
    sess.measured_for = Some((w, scale));
    sess.doc.set_viewport(Viewport::new(fit, h, scale, scheme));
    sess.doc.resolve(0.0);
    Ok((fit, h))
}

/// The width, in device px, the document's content takes: its widest line of text or
/// replaced element (image, SVG, control), with the margins, borders and paddings that
/// stand right of it.
fn content_width_px(doc: &BaseDocument, scale: f32) -> u32 {
    let mut right = 0f32;
    content_right(doc, doc.root_element().id, 0.0, 0.0, &mut right);
    // A pixel to spare, so rounding never wraps the widest line.
    ((right + 1.0) * scale).ceil() as u32
}

fn content_right(doc: &BaseDocument, id: NodeId, parent_x: f32, outer: f32, right: &mut f32) {
    let node = &doc.tree()[id];
    let l = node.final_layout();
    let x = parent_x + l.location.x;
    let after = outer + l.margin.right; // right of this box
    let inner = after + l.border.right + l.padding.right; // right of its content
    if let Some(el) = node.element_data() {
        if node.flags.is_inline_root() {
            if let Some(tl) = &el.inline_layout_data {
                let x0 = x + l.border.left + l.padding.left;
                *right = right.max(x0 + tl.layout.width() + inner);
            }
        }
        if matches!(
            el.special_data,
            SpecialElementData::Image(_)
                | SpecialElementData::Canvas(_)
                | SpecialElementData::SubDocument(_)
                | SpecialElementData::TextInput(_)
                | SpecialElementData::CheckboxInput(_)
        ) {
            *right = right.max(x + l.size.width + after);
        }
    }
    if let Some(children) = &*node.layout_children.borrow() {
        for &c in children.iter() {
            content_right(doc, c, x, inner, right);
        }
    }
}

/// Whether the point, in device px in the viewport, is on text: where pressing selects
/// text rather than moves the window showing it.
fn hit_text_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: u64,
    x_px: i32,
    y_px: i32,
) -> Result<bool, String> {
    let sess = sessions
        .get(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;
    let scroll = sess.doc.viewport_scroll();
    let x = x_px as f32 / sess.scale + scroll.x as f32;
    let y = y_px as f32 / sess.scale + scroll.y as f32;
    Ok(sess.doc.hit(x, y).is_some_and(|hit| hit.is_text))
}

/// Selects all the document's text: from the start of its first run of text to the end of
/// its last.
fn select_all_local(sessions: &mut HashMap<u64, HtmlSession>, handle: u64) -> Result<(), String> {
    let sess = sessions
        .get_mut(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;
    let mut roots = Vec::new();
    inline_roots(&sess.doc, sess.doc.root_element().id, &mut roots);
    if let (Some(&(first, _)), Some(&(last, len))) = (roots.first(), roots.last()) {
        sess.doc.set_text_selection(first, 0, last, len);
    }
    Ok(())
}

/// Selects the word at the point, in device px in the viewport, reporting whether there was
/// one: a run of letters and digits, of spaces, or of other characters, as a double-click
/// selects in a text box.
fn select_word_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: u64,
    x_px: i32,
    y_px: i32,
) -> Result<bool, String> {
    let sess = sessions
        .get_mut(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;
    let scroll = sess.doc.viewport_scroll();
    let x = x_px as f32 / sess.scale + scroll.x as f32;
    let y = y_px as f32 / sess.scale + scroll.y as f32;
    let Some((root, offset)) = sess.doc.find_text_position(x, y) else {
        return Ok(false);
    };
    let Some(text) = sess
        .doc
        .get_node(root)
        .and_then(|n| n.element_data())
        .and_then(|el| el.inline_layout_data.as_ref())
        .map(|tl| tl.text.clone())
    else {
        return Ok(false);
    };
    let (lo, hi) = word_bounds(&text, offset);
    if lo == hi {
        return Ok(false);
    }
    sess.doc.set_text_selection(root, lo, root, hi);
    Ok(true)
}

fn char_class(c: char) -> u8 {
    if c.is_whitespace() {
        0
    } else if c.is_alphanumeric() || c == '_' {
        1
    } else {
        2
    }
}

/// The byte range of the word of text at byte offset: the character after it, or before it
/// at the end.
fn word_bounds(text: &str, offset: usize) -> (usize, usize) {
    let mut at = offset.min(text.len());
    while !text.is_char_boundary(at) {
        at -= 1;
    }
    let Some(c) = text[at..].chars().next().or_else(|| text[..at].chars().next_back()) else {
        return (0, 0);
    };
    if at == text.len() {
        at -= c.len_utf8();
    }
    let class = char_class(c);
    let lo = text[..at]
        .char_indices()
        .rev()
        .take_while(|&(_, c)| char_class(c) == class)
        .last()
        .map_or(at, |(i, _)| i);
    let hi = text[at..]
        .char_indices()
        .find(|&(_, c)| char_class(c) != class)
        .map_or(text.len(), |(i, _)| at + i);
    (lo, hi)
}

/// Collects the runs of text under id in document order, with their lengths in bytes.
fn inline_roots(doc: &BaseDocument, id: NodeId, out: &mut Vec<(NodeId, usize)>) {
    let node = &doc.tree()[id];
    if node.flags.is_inline_root() {
        if let Some(tl) = node.element_data().and_then(|el| el.inline_layout_data.as_ref()) {
            if !tl.text.is_empty() {
                out.push((id, tl.text.len()));
            }
            return;
        }
    }
    if let Some(children) = &*node.layout_children.borrow() {
        for &c in children.iter() {
            inline_roots(doc, c, out);
        }
    }
}

/// The colour Blitz fills selected text with, which it does not let a page style.
const BLITZ_SELECTION_RGBA: (u8, u8, u8, u8) = (180, 213, 255, 255);

/// Paints into a scene as Blitz does, but with selected text highlighted in color.
struct TintSelection<'s, S> {
    scene: &'s mut S,
    color: Color,
}

impl<S: PaintScene> RenderContext for TintSelection<'_, S> {
    fn try_register_custom_resource(
        &mut self,
        resource: Box<dyn Any>,
    ) -> Result<ResourceId, RegisterResourceError> {
        self.scene.try_register_custom_resource(resource)
    }
    fn unregister_resource(&mut self, resource_id: ResourceId) {
        self.scene.unregister_resource(resource_id)
    }
    fn renderer_specific_context(&self) -> Option<Box<dyn Any>> {
        self.scene.renderer_specific_context()
    }
}

impl<S: PaintScene> PaintScene for TintSelection<'_, S> {
    fn reset(&mut self) {
        self.scene.reset()
    }

    fn push_layer(
        &mut self,
        fill: Fill,
        blend: impl Into<BlendMode>,
        alpha: f32,
        transform: Affine,
        clip: &impl Shape,
        filter: Option<Arc<Filter>>,
        backdrop_filter: Option<Arc<Filter>>,
    ) {
        self.scene
            .push_layer(fill, blend, alpha, transform, clip, filter, backdrop_filter)
    }

    fn push_clip_layer(&mut self, fill: Fill, transform: Affine, clip: &impl Shape) {
        self.scene.push_clip_layer(fill, transform, clip)
    }

    fn push_mask_layer(&mut self, fill: Fill, mode: MaskMode, transform: Affine, clip: &impl Shape) {
        self.scene.push_mask_layer(fill, mode, transform, clip)
    }

    fn pop_layer(&mut self) {
        self.scene.pop_layer()
    }

    fn stroke<'a>(
        &mut self,
        style: &Stroke,
        transform: Affine,
        brush: impl Into<PaintRef<'a>>,
        brush_transform: Option<Affine>,
        shape: &impl Shape,
        anti_aliasing: AntiAliasing,
    ) {
        self.scene
            .stroke(style, transform, brush, brush_transform, shape, anti_aliasing)
    }

    fn fill<'a>(
        &mut self,
        style: Fill,
        transform: Affine,
        brush: impl Into<PaintRef<'a>>,
        brush_transform: Option<Affine>,
        shape: &impl Shape,
        anti_aliasing: AntiAliasing,
    ) {
        let mut brush: PaintRef<'a> = brush.into();
        if let Paint::Solid(c) = brush {
            let p = c.to_rgba8();
            if (p.r, p.g, p.b, p.a) == BLITZ_SELECTION_RGBA {
                brush = Paint::Solid(self.color);
            }
        }
        self.scene
            .fill(style, transform, brush, brush_transform, shape, anti_aliasing)
    }

    fn draw_glyphs<'a, 's: 'a>(
        &'s mut self,
        font: &'a FontData,
        font_size: f32,
        hint: bool,
        normalized_coords: &'a [NormalizedCoord],
        embolden: Vec2,
        style: impl Into<StyleRef<'a>>,
        brush: impl Into<PaintRef<'a>>,
        brush_alpha: f32,
        transform: Affine,
        glyph_transform: Option<Affine>,
        glyphs: impl Iterator<Item = Glyph> + Clone,
        anti_aliasing: AntiAliasing,
    ) {
        self.scene.draw_glyphs(
            font,
            font_size,
            hint,
            normalized_coords,
            embolden,
            style,
            brush,
            brush_alpha,
            transform,
            glyph_transform,
            glyphs,
            anti_aliasing,
        )
    }

    fn draw_box_shadow(
        &mut self,
        transform: Affine,
        box_shape: &NonUniformRoundedRect,
        offset: Vec2,
        spread: f64,
        std_dev: f64,
        color: Color,
        kind: BoxShadowKind,
    ) {
        self.scene
            .draw_box_shadow(transform, box_shape, offset, spread, std_dev, color, kind)
    }
}

fn render_bgra_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: u64,
    width_px: u32,
    height_px: u32,
    scroll_y_px: i32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let sess = sessions
        .get_mut(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;
    let w = width_px.clamp(1, 4096);
    let h = height_px.clamp(1, 4096);
    let scheme = if sess.dark_mode {
        ColorScheme::Dark
    } else {
        ColorScheme::Light
    };

    if w != sess.width_px || h != sess.height_px {
        sess.width_px = w;
        sess.height_px = h;
        sess.doc
            .set_viewport(Viewport::new(w, h, sess.scale, scheme));
    }
    let scroll_css = (scroll_y_px.max(0) as f64) / (sess.scale as f64);
    sess.doc
        .set_viewport_scroll(blitz_dom::Point { x: 0.0, y: scroll_css });
    sess.doc.resolve(0.0);

    let renderer = sess
        .renderer
        .get_or_insert_with(|| VelloCpuImageRenderer::new(w, h));
    renderer.resize(w, h);
    renderer.reset();

    let scale_f64 = sess.scale as f64;
    let doc_ref = &mut sess.doc;
    let buf = &mut sess.rgba_scratch;
    let selection = sess.selection;
    renderer.render_to_vec(
        |scene| match selection {
            Some(color) => {
                let mut tinted = TintSelection { scene, color };
                blitz_paint::paint_scene(&mut tinted, doc_ref, scale_f64, w, h, 0, 0);
            }
            None => blitz_paint::paint_scene(scene, doc_ref, scale_f64, w, h, 0, 0),
        },
        buf,
    );

    let mut bgra = Vec::with_capacity(buf.len());
    for px in buf.chunks_exact(4) {
        bgra.push(px[2]);
        bgra.push(px[1]);
        bgra.push(px[0]);
        bgra.push(px[3]);
    }
    Ok((w, h, bgra))
}

fn pointer_local(
    sessions: &mut HashMap<u64, HtmlSession>,
    handle: u64,
    kind: u32,
    x_px: i32,
    y_px: i32,
    buttons_mask: u32,
    mods_mask: u32,
) -> Result<(), String> {
    let sess = sessions
        .get_mut(&handle)
        .ok_or_else(|| "invalid html handle".to_string())?;

    // Client coordinates, in the viewport; page coordinates, in the document scrolled under it.
    let cx = (x_px as f32) / sess.scale;
    let cy = (y_px as f32) / sess.scale;
    let scroll = sess.doc.viewport_scroll();
    let (px, py) = (cx + scroll.x as f32, cy + scroll.y as f32);
    let mut mods = Modifiers::empty();
    if mods_mask & 1 != 0 {
        mods |= Modifiers::SHIFT;
    }
    if mods_mask & 2 != 0 {
        mods |= Modifiers::CONTROL;
    }
    if mods_mask & 4 != 0 {
        mods |= Modifiers::ALT;
    }
    let mut buttons = MouseEventButtons::None;
    if buttons_mask & 1 != 0 {
        buttons |= MouseEventButtons::Primary;
    }
    if buttons_mask & 2 != 0 {
        buttons |= MouseEventButtons::Secondary;
    }
    let ev = BlitzPointerEvent {
        id: BlitzPointerId::mouse(),
        is_primary: true,
        coords: PointerCoords {
            page_x: px,
            page_y: py,
            screen_x: cx,
            screen_y: cy,
            client_x: cx,
            client_y: cy,
        },
        button: if buttons_mask & 2 != 0 {
            MouseEventButton::Secondary
        } else {
            MouseEventButton::Main
        },
        buttons,
        mods,
        details: PointerDetails {
            pressure: if buttons_mask != 0 { 0.5 } else { 0.0 },
            ..PointerDetails::default()
        },
        element: Point { x: px, y: py },
        active_pointers: Arc::new(AtomicRefCell::new(Vec::new())),
    };
    let ui_ev = match kind {
        0 => UiEvent::PointerMove(ev),
        1 => UiEvent::PointerDown(ev),
        2 => UiEvent::PointerUp(ev),
        _ => UiEvent::PointerLeave(ev),
    };
    sess.doc.handle_ui_event(ui_ev);
    sess.doc.resolve(0.0);
    Ok(())
}

pub fn create(
    content: &str,
    is_markdown: bool,
    max_width_px: u32,
    dpi_scale_x100: u32,
    dark_mode: bool,
) -> Result<u64, String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::Create {
            content: content.to_string(),
            is_markdown,
            max_width_px,
            dpi_scale_x100,
            dark_mode,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn destroy(handle: u64) -> Result<(), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::Destroy { handle, reply: tx })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn measure(handle: u64, max_width_px: u32, dpi_scale_x100: u32) -> Result<(u32, u32), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::Measure {
            handle,
            max_width_px,
            dpi_scale_x100,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn render_bgra(
    handle: u64,
    width_px: u32,
    height_px: u32,
    scroll_y_px: i32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::RenderBgra {
            handle,
            width_px,
            height_px,
            scroll_y_px,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn pointer_event(
    handle: u64,
    kind: u32,
    x_px: i32,
    y_px: i32,
    buttons_mask: u32,
    mods_mask: u32,
) -> Result<(), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::Pointer {
            handle,
            kind,
            x_px,
            y_px,
            buttons_mask,
            mods_mask,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn get_selected_text(handle: u64) -> Result<String, String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::GetSelectedText { handle, reply: tx })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn hit_text(handle: u64, x_px: i32, y_px: i32) -> Result<bool, String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::HitText {
            handle,
            x_px,
            y_px,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn select_word(handle: u64, x_px: i32, y_px: i32) -> Result<bool, String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::SelectWord {
            handle,
            x_px,
            y_px,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn set_selection_color(handle: u64, rgba: u32) -> Result<(), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::SetSelectionColor {
            handle,
            rgba,
            reply: tx,
        })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn select_all(handle: u64) -> Result<(), String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::SelectAll { handle, reply: tx })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}

pub fn get_plain_text(handle: u64) -> Result<String, String> {
    let (tx, rx) = mpsc::sync_channel(1);
    HTML_WORKER
        .send(HtmlCmd::GetPlainText { handle, reply: tx })
        .map_err(|_| "blitz worker closed".to_string())?;
    rx.recv().map_err(|_| "blitz worker dropped reply".to_string())?
}
