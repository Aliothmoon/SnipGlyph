use icu_properties::{CodePointMapData, props};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Script(props::Script);

macro_rules! scripts {
    ($($name:ident = $icu:ident),* $(,)?) => {
        #[allow(non_upper_case_globals)]
        impl Script {
            $(pub const $name: Self = Self(props::Script::$icu);)*
        }
    };
}

scripts! {
    Arabic = Arabic,
    Bengali = Bengali,
    Devanagari = Devanagari,
    Gurmukhi = Gurmukhi,
    Mandaic = Mandaic,
    Manichaean = Manichaean,
    Modi = Modi,
    Mongolian = Mongolian,
    Nko = Nko,
    Ogham = Ogham,
    Phags_Pa = PhagsPa,
    Psalter_Pahlavi = PsalterPahlavi,
    Sharada = Sharada,
    Syloti_Nagri = SylotiNagri,
    Syriac = Syriac,
    Tirhuta = Tirhuta,
}

pub trait UnicodeScript {
    fn script(&self) -> Script;
}

impl UnicodeScript for char {
    fn script(&self) -> Script {
        Script(const { CodePointMapData::<props::Script>::new() }.get(*self))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn finds_scripts() {
        assert_eq!('ع'.script(), Script::Arabic);
        assert_eq!('\u{a840}'.script(), Script::Phags_Pa);
        assert_ne!('中'.script(), Script::Mongolian);
    }
}
