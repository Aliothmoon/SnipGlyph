use icu_segmenter::GraphemeClusterSegmenter;

pub trait UnicodeSegmentation {
    /// Splits into extended grapheme clusters; the legacy kind is not offered.
    fn graphemes(&self, extended: bool) -> impl Iterator<Item = &str>;
}

impl UnicodeSegmentation for str {
    fn graphemes(&self, _extended: bool) -> impl Iterator<Item = &str> {
        let ends = const { GraphemeClusterSegmenter::new() }.segment_str(self).skip(1);
        ends.scan(0, |start, end| Some(&self[std::mem::replace(start, end)..end]))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn splits_clusters() {
        let split = |s: &'static str| s.graphemes(true).collect::<Vec<_>>();
        assert!(split("").is_empty());
        assert_eq!(split("a\r\n\u{1c}\u{1d}e\u{301}中👨‍👩‍👧"), ["a", "\r\n", "\u{1c}", "\u{1d}", "e\u{301}", "中", "👨‍👩‍👧"]);
    }
}
