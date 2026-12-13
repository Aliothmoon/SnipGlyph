//go:build windows

package recog

import (
	"testing"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/i18n"
)

func TestBuildRecogTranslateLangsSupportsCustomAndNormalizesChinese(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })
	i18n.Set(i18n.ZhCN)

	// Custom primary target "fa" is appended, selected, localized, and followed by 自定义….
	langs, labels, sel := buildRecogTranslateLangs("fa", "en", "Hello world")
	if len(langs) != len(ai.SupportedLanguages)+1 {
		t.Fatalf("langs len = %d, want %d", len(langs), len(ai.SupportedLanguages)+1)
	}
	if sel != len(langs)-1 || langs[sel].Code != "fa" || langs[sel].Name != "波斯语" {
		t.Fatalf("selected custom lang = (%d, %+v), want last entry fa/波斯语", sel, langs[sel])
	}
	if got, want := labels[len(labels)-1], i18n.Tr("自定义…"); got != want {
		t.Fatalf("last label = %q, want %q", got, want)
	}

	// Built-in "zh-Hans" maps cleanly to SupportedLanguages[0] ("zh") without duplicating.
	langs2, _, sel2 := buildRecogTranslateLangs("zh-Hans", "en", "Hello world")
	if len(langs2) != len(ai.SupportedLanguages) {
		t.Fatalf("zh-Hans duplicated langs: len=%d want %d", len(langs2), len(ai.SupportedLanguages))
	}
	if sel2 != 0 || langs2[sel2].Code != "zh" {
		t.Fatalf("zh-Hans selected = (%d, %+v), want (0, zh)", sel2, langs2[sel2])
	}
}
