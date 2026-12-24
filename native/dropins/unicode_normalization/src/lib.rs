use std::str::Chars;

use icu_normalizer::{DecomposingNormalizer, Decomposition};

pub trait UnicodeNormalization {
    fn nfd(&self) -> Decomposition<'static, Chars<'_>>;
}

impl UnicodeNormalization for str {
    fn nfd(&self) -> Decomposition<'static, Chars<'_>> {
        const { DecomposingNormalizer::new_nfd() }.normalize_iter(self.chars())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decomposes_accents() {
        assert_eq!("aéṩ한".nfd().collect::<String>(), "ae\u{301}s\u{323}\u{307}\u{1112}\u{1161}\u{11ab}");
    }
}
