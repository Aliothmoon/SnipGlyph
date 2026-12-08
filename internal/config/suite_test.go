package config

import (
	"strings"
	"testing"

	"SnipGlyph/internal/hotkey"
)

func TestDefaultGlobalHotkeysParseCleanly(t *testing.T) {
	h := Default().Hotkeys
	if h.InteractiveCapture != "Ctrl+F1" || h.PinClipboard != "F3" {
		t.Fatalf("unexpected defaults: capture=%q pin=%q", h.InteractiveCapture, h.PinClipboard)
	}
	seen := map[hotkey.Hotkey]string{}
	for name, raw := range map[string]string{
		"ScreenshotOCR":       h.ScreenshotOCR,
		"SilentOCR":           h.SilentOCR,
		"ScreenshotTranslate": h.ScreenshotTranslate,
		"SelectionTranslate":  h.SelectionTranslate,
		"InputTranslate":      h.InputTranslate,
		"ClipboardHistory":    h.ClipboardHistory,
		"InteractiveCapture":  h.InteractiveCapture,
		"CustomCapture":       h.CustomCapture,
		"CaptureAndCopy":      h.CaptureAndCopy,
		"PinClipboard":        h.PinClipboard,
		"RestoreClosedPin":    h.RestoreClosedPin,
		"SwitchPinGroup":      h.SwitchPinGroup,
	} {
		hk, err := hotkey.Parse(raw)
		if err != nil {
			t.Fatalf("default hotkey %s (%q) failed to parse: %v", name, raw, err)
		}
		if prev, dup := seen[hk]; dup {
			t.Fatalf("default hotkey collision between %s and %s (%s)", prev, name, hk)
		}
		seen[hk] = name
	}
}

func TestBuiltInShortcutsCountAndConflictDetection(t *testing.T) {
	list := DefaultBuiltInShortcuts()
	if len(list) != 98 {
		t.Fatalf("expected exactly 98 built-in shortcuts across 8 tabs, got %d", len(list))
	}
	if len(DefaultPinMouseBindings()) != 18 {
		t.Fatalf("expected 18 pin mouse bindings, got %d", len(DefaultPinMouseBindings()))
	}
	// Inject a deliberate conflict inside Tab 2 ("截图") and confirm detector catches it.
	list[35].Binding = list[34].Binding
	conflicts := DetectShortcutConflicts(list)
	if len(conflicts) == 0 {
		t.Fatalf("expected shortcut conflict to be detected")
	}
}

func TestSparseConfigExportImportAndNonDefaultPaths(t *testing.T) {
	cfg := Default()
	cfg.Suite.Recorder.FPS = 60
	cfg.Suite.Save.Quality = 85
	cfg.Suite.AI.APIKey = "super-secret-token"

	exported, err := ExportSparseConfig(cfg)
	if err != nil {
		t.Fatalf("ExportSparseConfig failed: %v", err)
	}
	s := string(exported)
	if strings.Contains(s, "super-secret-token") {
		t.Fatalf("ExportSparseConfig must strip encrypted secrets!")
	}
	if !strings.Contains(s, `"fps": 60`) || !strings.Contains(s, `"quality": 85`) {
		t.Fatalf("ExportSparseConfig missing modified fields: %s", s)
	}
	if strings.Contains(s, `"auto_trim"`) {
		t.Fatalf("ExportSparseConfig should be sparse and omit unmodified defaults: %s", s)
	}

	imported, err := ImportSparseConfig(Default(), exported)
	if err != nil {
		t.Fatalf("ImportSparseConfig failed: %v", err)
	}
	if imported.Suite.Recorder.FPS != 60 || imported.Suite.Save.Quality != 85 {
		t.Fatalf("ImportSparseConfig did not restore overrides: fps=%d quality=%d",
			imported.Suite.Recorder.FPS, imported.Suite.Save.Quality)
	}

	nd := NonDefaultPaths(imported)
	if !nd["suite.recorder.fps"] || !nd["suite.save.quality"] {
		t.Fatalf("NonDefaultPaths missing expected modified keys: %+v", nd)
	}
}

func TestNonDefaultPathsExcludesSecrets(t *testing.T) {
	cfg := Default()
	cfg.Translate.Baidu.Key = "super-secret-baidu-key"
	cfg.Suite.AI.APIKey = "sk-secret-openai-key"
	cfg.Suite.AI.AppSecret = "secret-app-key"

	if diff := NonDefaultPaths(cfg); len(diff) != 0 {
		t.Fatalf("expected secret-only changes to produce 0 exported non-default paths, got %v", diff)
	}

	cfg.Suite.Capture.ElementMarginPx = 12
	diff2 := NonDefaultPaths(cfg)
	if len(diff2) != 1 {
		t.Fatalf("expected 1 non-default path after changing ElementMarginPx, got %v", diff2)
	}
}
