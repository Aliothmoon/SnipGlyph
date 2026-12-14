package translate

import "testing"

func TestIsRTLLang(t *testing.T) {
	rtlCases := []Lang{
		"fa", "FA", "fa-IR", "fa_AF", "fas", "per", "prs", "Persian", "Farsi", "波斯语",
		"ar", "ar-SA", "ar_EG", "ara", "arb", "Arabic", "阿拉伯语",
		"he", "he-IL", "iw", "heb", "Hebrew", "希伯来语",
		"ur", "ur-PK", "urd", "Urdu",
		"ps", "ps-AF", "sd", "ug", "ug-Arab", "yi", "ji", "dv", "ckb", "ku-Arab", "az-Arab", "pa-Arab",
	}
	for _, lang := range rtlCases {
		if !IsRTLLang(lang) {
			t.Errorf("IsRTLLang(%q) = false, want true", lang)
		}
	}

	ltrCases := []Lang{
		"", Auto, ChineseSimplified, ChineseTraditional, English, Japanese, Korean, French, German, Spanish, Russian,
		"zh", "en-US", "tr", "hi", "th", "vi",
		"ku-Latn", "az-Latn", "ug-Latn", "fa-Latn", "ks-Deva", "pa-Guru", "sd-Deva",
	}
	for _, lang := range ltrCases {
		if IsRTLLang(lang) {
			t.Errorf("IsRTLLang(%q) = true, want false", lang)
		}
	}
}

func TestIsRTLText(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{"GGGGGG یک آزمایش است", true},
		{"یک آزمایش است", true},
		{"مرحبا بالعالم", true},
		{"شلوم שלום עולם", true},
		{"Hello 123 یک آزمایش کامل است", true},
		// A nickname longer than the RTL text around it is still one word.
		{"Christopher گفت", true},
		{"Christopher Nolan گفت که فیلم بعدی را می‌سازد", true},
		{"李明 گفت که فردا می‌آید", true},
		{"阿拉伯语的你好是 مرحبا", false},
		{"GGGGGG is a test", false},
		{"The word سلام means hello in Persian", false},
		{"你好世界", false},
		{"", false},
		{"12345 !@#", false},
	}
	for _, tt := range tests {
		if got := IsRTLText(tt.text); got != tt.want {
			t.Errorf("IsRTLText(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestUseRTL(t *testing.T) {
	// Explicit RTL target wins even if an untranslated Latin nickname is longer than the RTL words.
	if !UseRTL("fa", "VeryLongEnglishNickname یک") {
		t.Error("UseRTL(fa, long Latin + Persian) = false, want true")
	}
	if !UseRTL("ar-SA", "OK") {
		t.Error("UseRTL(ar-SA, OK) = false, want true")
	}
	// Explicit LTR target stays LTR even when quoting a Persian word.
	if UseRTL(English, "سلام") {
		t.Error("UseRTL(en, Persian) = true, want false")
	}
	// Auto / empty target falls back to inspecting the text content.
	if !UseRTL(Auto, "GGGGGG یک آزمایش است") {
		t.Error("UseRTL(auto, mixed Persian) = false, want true")
	}
	if UseRTL("", "GGGGGG is a test") {
		t.Error("UseRTL('', English) = true, want false")
	}
}
