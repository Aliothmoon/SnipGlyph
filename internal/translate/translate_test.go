package translate

import (
	"testing"

	"SnipGlyph/internal/i18n"
)

func TestDetect(t *testing.T) {
	tests := map[string]Lang{
		"这是一段中文。":                 ChineseSimplified,
		"Go 语言的 goroutine 调度":     ChineseSimplified,
		"The word 你好 means hello": Auto,
		"Hello, world":            Auto,
		"日本語のテキストです":              Japanese,
		"漢字だけでもカナが一つ":             Japanese,
		"안녕하세요 세계":                Korean,
		"Привет, мир":             Auto,
		"":                        Auto,
		"12345 !!!":               Auto,
		"時間:12:30 價格":             ChineseSimplified, // traditional is still Chinese
	}
	for in, want := range tests {
		if got := Detect(in); got != want {
			t.Errorf("Detect(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestDirection(t *testing.T) {
	if from, to := Direction("中文文本", ChineseSimplified); from != ChineseSimplified || to != English {
		t.Errorf("zh with zh-Hans: %s -> %s", from, to)
	}
	if from, to := Direction("中文文本", ChineseTraditional); from != ChineseSimplified || to != English {
		t.Errorf("zh with zh-Hant: %s -> %s", from, to)
	}
	if from, to := Direction("中文文本", Lang("fa")); from != ChineseSimplified || to != Lang("fa") {
		t.Errorf("zh with custom fa: %s -> %s, want zh-Hans -> fa", from, to)
	}
	if from, to := Direction("English text", ""); from != Auto || to != ChineseSimplified {
		t.Errorf("en with default: %s -> %s", from, to)
	}
	if _, to := Direction("English text", Japanese); to != Japanese {
		t.Errorf("preferred target ignored: %s", to)
	}
	if !IsBuiltinTarget(English) || IsBuiltinTarget(Lang("fa")) {
		t.Error("IsBuiltinTarget mismatch")
	}
}

func TestLangNameLocalizedCustomAndCaseInsensitive(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })

	i18n.Set(i18n.ZhCN)
	if got := Lang("fa").Name(); got != "波斯语" {
		t.Errorf("zh Lang(fa).Name() = %q, want 波斯语", got)
	}
	if got := Lang("FA").Name(); got != "波斯语" {
		t.Errorf("zh Lang(FA).Name() = %q, want 波斯语", got)
	}
	if got := Lang("xx-custom").Name(); got != "xx-custom" {
		t.Errorf("unknown Lang.Name() = %q, want xx-custom", got)
	}

	i18n.Set(i18n.En)
	if got := Lang("fa").Name(); got != "Persian" {
		t.Errorf("en Lang(fa).Name() = %q, want Persian", got)
	}
}
