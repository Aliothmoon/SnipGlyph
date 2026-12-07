use resvg::{tiny_skia, usvg};
use std::sync::{Arc, LazyLock};

static FONTDB: LazyLock<Arc<usvg::fontdb::Database>> = LazyLock::new(|| {
    let mut db = usvg::fontdb::Database::new();
    db.load_system_fonts();
    Arc::new(db)
});

/// Rasterizes arbitrary SVG 1.1 bytes into premultiplied BGRA8888 for Direct2D.
pub fn render_svg_bgra(
    svg_bytes: &[u8],
    target_w: u32,
    target_h: u32,
    scale_x100: u32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let mut opts = usvg::Options::default();
    opts.fontdb = Arc::clone(&FONTDB);

    let tree = usvg::Tree::from_data(svg_bytes, &opts)
        .map_err(|e| format!("usvg parse error: {e}"))?;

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

    // tiny-skia stores premultiplied RGBA; swizzle to premultiplied BGRA for Direct2D.
    let raw = pixmap.data();
    let mut bgra = Vec::with_capacity(raw.len());
    for px in raw.chunks_exact(4) {
        bgra.push(px[2]);
        bgra.push(px[1]);
        bgra.push(px[0]);
        bgra.push(px[3]);
    }
    Ok((out_w, out_h, bgra))
}
