package selbar

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinOfficialManifestParsesCleanly(t *testing.T) {
	m, err := BuiltinOfficialManifest()
	if err != nil {
		t.Fatalf("BuiltinOfficialManifest failed: %v", err)
	}
	if m.Schema != SupportedRuleSchema || m.ID != "mioclip-official" {
		t.Fatalf("unexpected manifest header: schema=%q id=%q", m.Schema, m.ID)
	}
	if len(m.Items) < 10 {
		t.Fatalf("expected >=10 official rules, got %d", len(m.Items))
	}
	for _, it := range m.Items {
		if it.Status != RuleStatusSupported {
			t.Errorf("official rule %q unexpectedly marked %s (%s)", it.ID, it.Status, it.CompatReason)
		}
	}

	compiled := CompileRules(nil, nil, []*ResolvedManifest{m})
	// Spot-check key official adapters: Word, Windows Terminal, File Explorer, Chrome, Image Viewer.
	word := compiled.ResolveProfile(WindowSnapshot{Process: "WINWORD.EXE"}, nil, nil, nil, nil)
	if word.Mode != CaptureModePureUIA || word.PreferPlace != BarPlaceBelow || word.Editable != EditablePolicyClientCursors {
		t.Fatalf("unexpected Word profile: %+v", word)
	}

	wt := compiled.ResolveProfile(WindowSnapshot{Process: "WindowsTerminal.exe"}, nil, nil, nil, nil)
	if wt.AutoCopyMs != 160 || wt.CopyShortcut != CopyShortcutCtrlShiftC || wt.ClientInsets.Top != 40 {
		t.Fatalf("unexpected Windows Terminal profile: %+v", wt)
	}

	explorer := compiled.ResolveProfile(WindowSnapshot{Process: "explorer.exe"}, nil, nil, nil, nil)
	if !explorer.SuppressNonIB || explorer.Editable != EditablePolicyWin32EditOnly {
		t.Fatalf("unexpected Explorer profile: %+v", explorer)
	}

	chrome := compiled.ResolveProfile(WindowSnapshot{Process: "chrome.exe"}, nil, nil, nil, nil)
	if !chrome.IsBrowser || len(chrome.AddressBarIDs) == 0 || len(chrome.TitleSuffixes) == 0 {
		t.Fatalf("unexpected Chrome profile: %+v", chrome)
	}

	// Hovering over a WeChat image preview popup while foreground is another window still marks editable=never.
	imgPreview := WindowSnapshot{Process: "wechat.exe", ClassName: "WeChatImagePreviewWnd"}
	p := compiled.ResolveProfile(WindowSnapshot{Process: "wechat.exe"}, nil, &imgPreview, nil, nil)
	if p.Editable != EditablePolicyNever {
		t.Fatalf("expected image preview hover to force EditablePolicyNever, got %q", p.Editable)
	}
}

func TestManifestForwardCompatAndPriorityOverride(t *testing.T) {
	raw := []byte(`{
		"schema": "mioclip.rules/v1",
		"id": "custom-pack",
		"name": { "zh": "测试包", "en": "Test Pack" },
		"version": "1.0.0",
		"rules": [
			{
				"id": "future-rule",
				"name": "Future API",
				"kind": "adapter",
				"apiVersion": 99,
				"match": { "process": ["notepad.exe"] },
				"adapter": { "editable": "always" }
			},
			{
				"id": "macos-only",
				"name": "Mac Only",
				"kind": "app",
				"platforms": ["macos"],
				"match": { "process": ["notepad.exe"] },
				"mode": "disabled"
			},
			{
				"id": "low-prio",
				"name": "Low Priority",
				"kind": "adapter",
				"priority": 1,
				"match": { "process": ["mintty.exe"] },
				"adapter": { "copyShortcut": "ctrl+c", "pasteShortcut": "ctrl+v" }
			},
			{
				"id": "high-prio",
				"name": "High Priority",
				"kind": "adapter",
				"priority": 10,
				"match": { "process": ["mintty.exe"], "excludeWindowTitle": ["*Password*"] },
				"adapter": { "copyShortcut": "ctrl+insert", "pasteShortcut": "shift+insert" }
			}
		]
	}`)
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if len(m.Items) != 3 {
		t.Fatalf("expected 3 Windows items (macos-only skipped), got %d", len(m.Items))
	}
	if m.Items[0].Status != RuleStatusUpgradeRequired {
		t.Fatalf("future-rule should be upgrade_required, got %s", m.Items[0].Status)
	}

	compiled := CompileRules(
		[]AppRule{{Process: "winword.exe", Mode: CaptureModeDisabled, Enabled: true}},
		nil,
		[]*ResolvedManifest{m},
	)
	// High priority wins on normal mintty window.
	p1 := compiled.ResolveProfile(WindowSnapshot{Process: "mintty.exe", Title: "bash"}, nil, nil, nil, nil)
	if p1.CopyShortcut != CopyShortcutCtrlInsert || p1.PasteShortcut != PasteShortcutShiftInsert {
		t.Fatalf("expected high priority shortcuts, got copy=%q paste=%q", p1.CopyShortcut, p1.PasteShortcut)
	}
	// Excluded title falls through to low priority rule.
	p2 := compiled.ResolveProfile(WindowSnapshot{Process: "mintty.exe", Title: "Enter Password"}, nil, nil, nil, nil)
	if p2.CopyShortcut != CopyShortcutCtrlC {
		t.Fatalf("expected excluded title to fall back to low priority, got %q", p2.CopyShortcut)
	}
	// Local user app override always takes precedence.
	official, _ := BuiltinOfficialManifest()
	merged := CompileRules(
		[]AppRule{{Process: "winword", Mode: CaptureModeDisabled, Enabled: true}},
		nil,
		[]*ResolvedManifest{official},
	)
	w := merged.ResolveProfile(WindowSnapshot{Process: "WINWORD.EXE"}, nil, nil, nil, nil)
	if w.Mode != CaptureModeDisabled {
		t.Fatalf("local user rule must override official pack, got %q", w.Mode)
	}
}

func TestWebsiteExclusionRulesAndWhitelistPrecedence(t *testing.T) {
	patterns := []string{
		"figma.com",
		"*.github.com",
		"!docs.figma.com",
		"!github.com/*/releases/*",
		"regex:.*notion\\.site/p/.*",
	}
	cases := []struct {
		url      string
		excluded bool
	}{
		{"https://figma.com/file/123", true},
		{"https://docs.figma.com/guide", false}, // Exact domain doesn't match subdomain + explicit whitelist
		{"https://github.com/org/repo", true},
		{"https://gist.github.com/abc", true},
		{"https://github.com/org/repo/releases/tag/v1.0", false}, // Whitelist wins
		{"https://team.notion.site/p/secret", true},
		{"https://example.org/docs", false},
	}
	for _, tc := range cases {
		got := IsWebsiteExcludedByPatterns(patterns, tc.url, "", nil)
		if got != tc.excluded {
			t.Errorf("url=%q: got excluded=%v, want %v", tc.url, got, tc.excluded)
		}
	}
}

func TestAnalyzeTextAndActionMatching(t *testing.T) {
	// Code file extensions without scheme/path must NOT be treated as URLs.
	for _, fileLike := range []string{"main.go", "README.md", "lib.rs", "app.py", "config.json"} {
		if f := AnalyzeText(fileLike); f.URL != "" {
			t.Errorf("%q wrongly detected as URL %q", fileLike, f.URL)
		}
	}
	// Bare domain with path or standard TLD IS a URL.
	if f := AnalyzeText("check github.com/mioclip/mioclip now"); f.URL != "https://github.com/mioclip/mioclip" {
		t.Fatalf("expected narrowed github URL, got %q", f.URL)
	}
	if f := AnalyzeText("visit example.rs/docs"); f.URL != "https://example.rs/docs" {
		t.Fatalf("expected path-qualified .rs URL, got %q", f.URL)
	}
	// Email must not trigger bogus bare-domain URL.
	emailFacts := AnalyzeText("contact alice@example.com please")
	if emailFacts.Email != "alice@example.com" {
		t.Fatalf("expected email alice@example.com, got %q", emailFacts.Email)
	}
	if emailFacts.URL != "" {
		t.Fatalf("email domain should not also emit URL, got %q", emailFacts.URL)
	}

	// Local existing path detection.
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "hello.txt")
	if err := os.WriteFile(tmpFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f := AnalyzeText(`"` + tmpFile + `"`); f.LocalPath != tmpFile {
		t.Fatalf("expected existing local path %q, got %q", tmpFile, f.LocalPath)
	}

	// Hold gesture in editable field offers ONLY Paste.
	cfg := DefaultConfig()
	holdOffers := MatchOffers(cfg, OfferContext{
		Selection:   Selection{TriggerKind: TriggerHold, IsEditable: true},
		ClipboardOK: true,
		AIConfigOK:  true,
		TranslateOK: true,
	})
	if len(holdOffers) != 1 || holdOffers[0].ID != ActionPaste {
		t.Fatalf("expected Hold to offer only Paste, got %+v", holdOffers)
	}

	// Default config hides AI Summarize and AI Polish while keeping AI Explain enabled.
	aiOffers := MatchOffers(cfg, OfferContext{
		Selection:   Selection{Text: "hello world", IsEditable: false, TriggerKind: TriggerDrag},
		Facts:       AnalyzeText("hello world"),
		ClipboardOK: true,
		AIConfigOK:  true,
		TranslateOK: true,
	})
	hasExplain := false
	for _, o := range aiOffers {
		if o.ID == ActionAISummarize || o.ID == ActionAIPolish {
			t.Errorf("default config should keep %s in hidden tray", o.ID)
		}
		if o.ID == ActionAIExplain {
			hasExplain = true
		}
	}
	if !hasExplain {
		t.Errorf("default config with AIConfigOK should still offer %s", ActionAIExplain)
	}

	// Read-only selection hides Cut and Paste, and no-AI hides AI Explain as well.
	roOffers := MatchOffers(cfg, OfferContext{
		Selection:   Selection{Text: "hello world", IsEditable: false, TriggerKind: TriggerDrag},
		Facts:       AnalyzeText("hello world"),
		ClipboardOK: true,
		AIConfigOK:  false,
		TranslateOK: true,
	})
	for _, o := range roOffers {
		if o.ID == ActionCut || o.ID == ActionPaste || o.ID == ActionAISummarize || o.ID == ActionAIPolish || o.ID == ActionAIExplain {
			t.Errorf("read-only / no-AI selection should not offer %s", o.ID)
		}
	}
}
