use std::collections::HashMap;
use std::io::Read;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, LazyLock, Mutex};

use flate2::read::GzDecoder;
use resvg::{tiny_skia, usvg};

static FONTDB: LazyLock<Arc<usvg::fontdb::Database>> = LazyLock::new(|| {
    let mut db = usvg::fontdb::Database::new();
    db.load_system_fonts();
    Arc::new(db)
});

static SVG_NEXT_ID: AtomicU64 = AtomicU64::new(1);
static SVG_TREES: LazyLock<Mutex<HashMap<u64, Arc<usvg::Tree>>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

fn maybe_gunzip_svg(data: &[u8]) -> Result<std::borrow::Cow<'_, [u8]>, String> {
    if data.len() >= 2 && data[0] == 0x1F && data[1] == 0x8B {
        let dec = GzDecoder::new(data);
        let mut out = Vec::new();
        dec.take(32 * 1024 * 1024)
            .read_to_end(&mut out)
            .map_err(|e| format!("svgz gunzip error: {e}"))?;
        Ok(std::borrow::Cow::Owned(out))
    } else {
        Ok(std::borrow::Cow::Borrowed(data))
    }
}

fn parse_tree(svg_bytes: &[u8]) -> Result<usvg::Tree, String> {
    let raw = maybe_gunzip_svg(svg_bytes)?;
    let mut opts = usvg::Options::default();
    opts.fontdb = Arc::clone(&FONTDB);
    usvg::Tree::from_data(&raw, &opts).map_err(|e| format!("usvg parse error: {e}"))
}

pub fn probe_svg_size(svg_bytes: &[u8]) -> Result<(f32, f32), String> {
    let tree = parse_tree(svg_bytes)?;
    let sz = tree.size();
    Ok((sz.width().max(1.0), sz.height().max(1.0)))
}

pub fn svg_open(svg_bytes: &[u8]) -> Result<(u64, f32, f32), String> {
    let tree = parse_tree(svg_bytes)?;
    let sz = tree.size();
    let w = sz.width().max(1.0);
    let h = sz.height().max(1.0);
    let id = SVG_NEXT_ID.fetch_add(1, Ordering::Relaxed);
    SVG_TREES.lock().unwrap().insert(id, Arc::new(tree));
    Ok((id, w, h))
}

pub fn svg_render_viewport(
    handle: u64,
    out_w: u32,
    out_h: u32,
    tx: f32,
    ty: f32,
    scale: f32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let tree = {
        let guard = SVG_TREES.lock().unwrap();
        guard.get(&handle).cloned().ok_or("invalid svg handle")?
    };
    let cw = out_w.clamp(1, 8192);
    let ch = out_h.clamp(1, 8192);
    let sc = scale.clamp(0.01, 256.0);
    let mut pixmap = tiny_skia::Pixmap::new(cw, ch)
        .ok_or_else(|| format!("failed to allocate svg viewport pixmap {cw}x{ch}"))?;
    let transform = tiny_skia::Transform::from_scale(sc, sc).post_translate(tx, ty);
    resvg::render(&tree, transform, &mut pixmap.as_mut());
    let mut bgra = pixmap.take();
    for px in bgra.chunks_exact_mut(4) {
        px.swap(0, 2);
    }
    Ok((cw, ch, bgra))
}

pub fn svg_close(handle: u64) -> Result<(), String> {
    SVG_TREES.lock().unwrap().remove(&handle);
    Ok(())
}

/// Rasterizes arbitrary SVG/SVGZ 1.1 bytes into premultiplied BGRA8888 for Direct2D.
pub fn render_svg_bgra(
    svg_bytes: &[u8],
    target_w: u32,
    target_h: u32,
    scale_x100: u32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let tree = parse_tree(svg_bytes)?;

    let svg_size = tree.size();
    let sw = svg_size.width().max(1.0);
    let sh = svg_size.height().max(1.0);

    let scale = (scale_x100 as f32 / 100.0).clamp(0.1, 16.0);
    let (out_w, out_h, sx, sy) = match (target_w, target_h) {
        (0, 0) => {
            let w = (sw * scale).ceil().clamp(1.0, 8192.0) as u32;
            let h = (sh * scale).ceil().clamp(1.0, 8192.0) as u32;
            (w, h, w as f32 / sw, h as f32 / sh)
        }
        (w, 0) => {
            let s = w as f32 / sw;
            let h = (sh * s).ceil().clamp(1.0, 8192.0) as u32;
            (w.clamp(1, 8192), h, s, s)
        }
        (0, h) => {
            let s = h as f32 / sh;
            let w = (sw * s).ceil().clamp(1.0, 8192.0) as u32;
            (w, h.clamp(1, 8192), s, s)
        }
        (w, h) => {
            let cw = w.clamp(1, 8192);
            let ch = h.clamp(1, 8192);
            let s = (cw as f32 / sw).min(ch as f32 / sh);
            (cw, ch, s, s)
        }
    };

    let mut pixmap = tiny_skia::Pixmap::new(out_w, out_h)
        .ok_or_else(|| format!("failed to allocate pixmap {out_w}x{out_h}"))?;
    let transform = tiny_skia::Transform::from_scale(sx, sy);
    resvg::render(&tree, transform, &mut pixmap.as_mut());

    // tiny-skia stores premultiplied RGBA; swizzle in-place to premultiplied BGRA for Direct2D.
    let mut bgra = pixmap.take();
    for px in bgra.chunks_exact_mut(4) {
        px.swap(0, 2);
    }
    Ok((out_w, out_h, bgra))
}
