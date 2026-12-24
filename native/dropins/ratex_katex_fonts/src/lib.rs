//! The KaTeX fonts under `fonts/` are the upstream files, gzip-compressed, under the SIL Open Font
//! License in `fonts/OFL.txt`.

use std::borrow::Cow;

macro_rules! fonts {
    ($($name:literal),* $(,)?) => {
        &[$(($name, include_bytes!(concat!("../fonts/", $name, ".gz")))),*]
    };
}

static FONTS: &[(&str, &[u8])] = fonts![
    "KaTeX_AMS-Regular.ttf",
    "KaTeX_Caligraphic-Bold.ttf",
    "KaTeX_Caligraphic-Regular.ttf",
    "KaTeX_Fraktur-Bold.ttf",
    "KaTeX_Fraktur-Regular.ttf",
    "KaTeX_Main-Bold.ttf",
    "KaTeX_Main-BoldItalic.ttf",
    "KaTeX_Main-Italic.ttf",
    "KaTeX_Main-Regular.ttf",
    "KaTeX_Math-BoldItalic.ttf",
    "KaTeX_Math-Italic.ttf",
    "KaTeX_SansSerif-Bold.ttf",
    "KaTeX_SansSerif-Italic.ttf",
    "KaTeX_SansSerif-Regular.ttf",
    "KaTeX_Script-Regular.ttf",
    "KaTeX_Size1-Regular.ttf",
    "KaTeX_Size2-Regular.ttf",
    "KaTeX_Size3-Regular.ttf",
    "KaTeX_Size4-Regular.ttf",
    "KaTeX_Typewriter-Regular.ttf",
];

/// Returns the font bytes for a KaTeX TTF filename (e.g. `KaTeX_Main-Regular.ttf`).
pub fn ttf_bytes(filename: &str) -> Option<Cow<'static, [u8]>> {
    let (_, packed) = FONTS.iter().find(|(name, _)| *name == filename)?;
    let size = u32::from_le_bytes(*packed.last_chunk()?) as usize;
    let mut ttf = vec![0; size];
    libdeflater::Decompressor::new().gzip_decompress(packed, &mut ttf).ok()?;
    Some(Cow::Owned(ttf))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_font_unpacks_to_a_truetype_file() {
        for (name, packed) in FONTS {
            let ttf = ttf_bytes(name).unwrap_or_else(|| panic!("{name} does not unpack"));
            assert!(ttf.starts_with(&[0, 1, 0, 0]), "{name}");
            assert!(ttf.len() > packed.len(), "{name}");
        }
        assert!(ttf_bytes("KaTeX_Missing.ttf").is_none());
    }
}
