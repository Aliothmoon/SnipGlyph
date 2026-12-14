package translate

import (
	"strings"
	"unicode"
)

// IsRTLLang reports whether l refers to a right-to-left language or script
// (such as Persian, Arabic, Hebrew, Urdu, Pashto, Sindhi, Uyghur, Yiddish,
// Dhivehi, or Central Kurdish). BCP-47 region/script subtags (e.g. "fa-IR",
// "ar_SA", "ku-Arab", "az-Latn") and legacy/engine aliases ("iw", "per",
// "ara", "Persian") are handled.
func IsRTLLang(l Lang) bool {
	s := strings.ToLower(strings.TrimSpace(string(l)))
	if s == "" || s == "auto" {
		return false
	}
	switch s {
	case "persian", "farsi", "dari", "arabic", "hebrew", "urdu", "pashto",
		"sindhi", "uyghur", "uighur", "yiddish", "dhivehi", "divehi",
		"sorani", "syriac", "kurdish (sorani)",
		"波斯语", "阿拉伯语", "希伯来语", "乌尔都语", "普什图语", "信德语", "维吾尔语", "意第绪语":
		return true
	}

	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '_'
	})
	if len(parts) == 0 {
		return false
	}

	// Respect an explicit 4-letter ISO 15924 script subtag when present
	// (e.g. "ku-Arab" is RTL while "ku-Latn" / "az-Latn" / "ug-Latn" are LTR).
	for _, sub := range parts[1:] {
		if len(sub) != 4 || !isASCIIAlpha(sub) {
			continue
		}
		if isRTLScript(sub) {
			return true
		}
		return false
	}

	switch parts[0] {
	case "ar", "ara", "arb", "arz", "ary", "apc", "acm", "acw", "acx",
		"aec", "afb", "ajp", "apd", "arq", "ars", "ayl", // Arabic & regional varieties
		"fa", "fas", "per", "pes", "prs", // Persian / Farsi / Dari (incl. Baidu "per")
		"he", "iw", "heb", // Hebrew (incl. legacy Google code "iw")
		"ur", "urd", // Urdu
		"ps", "pus", "pbu", "pst", // Pashto
		"sd", "snd", // Sindhi
		"ug", "uig", // Uyghur
		"yi", "ji", "yid", // Yiddish (incl. legacy "ji")
		"dv", "div", // Dhivehi / Maldivian
		"ckb", "sdh", // Central (Sorani) & Southern Kurdish
		"syr", "syc", "arc", // Syriac / Aramaic
		"nqo",       // N'Ko
		"ks", "kas", // Kashmiri (Perso-Arabic default; ks-Deva handled above)
		"bal", "bgn", "bcc", "bgp", // Balochi
		"pnb", "lah", "skr", "khw", // Western Punjabi (Shahmukhi), Saraiki, Khowar
		"mzn", "glk", "lrc", "luz", "bqi": // Mazanderani, Gilaki, Luri
		return true
	}
	return false
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func isRTLScript(script string) bool {
	switch script {
	case "arab", "hebr", "syrc", "thaa", "nkoo", "adlm", "rohg",
		"samr", "mand", "mend", "yezi", "armi", "avst", "phnx",
		"phli", "phlp", "prti", "sogd", "sogo", "sarb", "narb",
		"chrs", "elym", "hatr", "lydi", "mani", "merc", "mero",
		"nbat", "palm", "khar", "orkh":
		return true
	}
	return false
}

// isRTLRune reports whether r belongs to a strong right-to-left script.
func isRTLRune(r rune) bool {
	if r == '\u200F' || r == '\u061C' { // RLM / ALM
		return true
	}
	if r < 0x0590 {
		return false
	}
	return unicode.In(r,
		unicode.Hebrew,
		unicode.Arabic,
		unicode.Syriac,
		unicode.Thaana,
		unicode.Nko,
		unicode.Samaritan,
		unicode.Mandaic,
		unicode.Adlam,
		unicode.Hanifi_Rohingya,
	)
}

// IsRTLText reports whether text should be laid out with a right-to-left base
// direction based on its characters alone (used when no explicit language tag
// is known, such as source input or saved history entries).
//
// It counts words rather than letters, so an untranslated Latin nickname
// stays a single vote however long it is: "GGGGGG یک آزمایش است" and
// "Christopher گفت" both resolve to RTL, while an English sentence quoting one
// Persian word stays LTR. A word is a run of letters in one direction, ended
// by whitespace or a direction change. Han and kana are written without
// spaces, so each one counts as a word of its own.
func IsRTLText(text string) bool {
	const noRun, rtlRun, ltrRun = 0, 1, 2
	var rtl, ltr, run int
	for _, r := range text {
		switch {
		case isRTLRune(r):
			if run != rtlRun {
				rtl++
				run = rtlRun
			}
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			ltr++
			run = noRun
		case unicode.IsLetter(r):
			if run != ltrRun {
				ltr++
				run = ltrRun
			}
		case unicode.IsSpace(r):
			run = noRun
		}
	}
	return rtl > 0 && rtl >= ltr
}

// UseRTL decides whether a translation output (or text with an associated
// language tag) should be rendered right-to-left. When lang is explicitly
// specified (non-empty and not "auto"), lang is authoritative; otherwise it
// falls back to analyzing text.
func UseRTL(lang Lang, text string) bool {
	trimmed := strings.TrimSpace(string(lang))
	if trimmed != "" && !strings.EqualFold(trimmed, string(Auto)) {
		return IsRTLLang(lang)
	}
	return IsRTLText(text)
}
