package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/bind"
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
	if len(list) < 80 {
		t.Fatalf("expected implemented built-in shortcuts across 8 tabs, got %d", len(list))
	}
	for _, sc := range list {
		if _, ok := bind.ParseKeyCombo(sc.Binding); !ok {
			t.Fatalf("default shortcut %s (%s) has unparseable binding %q", sc.ID, sc.Label, sc.Binding)
		}
	}
	gestures := DefaultPinMouseBindings()
	if len(gestures) < 12 {
		t.Fatalf("expected implemented pin mouse bindings, got %d", len(gestures))
	}
	for _, g := range gestures {
		if _, ok := bind.ParseMouseGesture(g.Gesture); !ok {
			t.Fatalf("default pin gesture %s (%s) has unparseable gesture %q", g.ID, g.Label, g.Gesture)
		}
	}
	// Verify compiled tables work end-to-end.
	suite := DefaultSuiteConfig()
	kt := suite.BuildKeyTable()
	if !kt.Match("cap.record", 'G', false, false, false) {
		t.Fatalf("expected cap.record to match G by default")
	}
	gt := suite.BuildPinGestureTable()
	if !gt.Match("destroy", "middle", false, true, false) {
		t.Fatalf("expected Shift+Middle to match pin destroy gesture")
	}
	// Inject a deliberate conflict inside Tab 2 ("截图") and confirm detector catches it.
	list[35].Binding = list[34].Binding
	conflicts := DetectShortcutConflicts(list)
	if len(conflicts) == 0 {
		t.Fatalf("expected shortcut conflict to be detected")
	}
}

func TestDefaultBuiltInShortcutsHaveNoConflicts(t *testing.T) {
	if c := DetectShortcutConflicts(DefaultBuiltInShortcuts()); len(c) != 0 {
		t.Fatalf("default built-in shortcuts conflict: %+v", c)
	}
}

// A config saved by an older version lists every built-in shortcut with the defaults of its
// day, removed shortcuts included. Loading it must leave today's defaults in force.
func TestLegacyBuiltInShortcutListIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	legacy := `{"suite": {"builtin_shortcuts": [
		{"id": "shared.tool_rect", "tab": "截图与贴图", "label": "矩形/几何工具", "binding": "1"},
		{"id": "imgpin.rot_cw", "tab": "图像贴图", "label": "顺时针旋转 90°", "binding": "1"},
		{"id": "winpin.reset", "tab": "窗口贴图", "label": "重置窗口画面变换", "binding": "0"}
	]}}`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Suite.EffectiveBuiltInShortcuts(); !reflect.DeepEqual(got, DefaultBuiltInShortcuts()) {
		t.Fatal("the legacy shortcut list is still in force after loading")
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "builtin_shortcuts") {
		t.Fatal("the saved config still carries the legacy shortcut list")
	}
}

func TestShortcutOverridesSurviveSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	cfg := Default()
	cfg.Suite.ShortcutOverrides = map[string]string{"shared.tool_rect": "Alt+R", "gone.action": "X"}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Suite.BuildKeyTable().Match("shared.tool_rect", 'R', false, false, true) {
		t.Fatal("the rebound rectangle tool does not answer to Alt+R")
	}
	list := got.Suite.EffectiveBuiltInShortcuts()
	if len(list) != len(DefaultBuiltInShortcuts()) {
		t.Fatalf("an override for a removed shortcut added an entry: %d shortcuts", len(list))
	}
	if c := DetectShortcutConflicts(list); len(c) != 0 {
		t.Fatalf("unexpected conflicts: %+v", c)
	}
	// A rebinding onto a key the shared tab already uses is reported.
	got.Suite.ShortcutOverrides["imgpin.rot_cw"] = "Alt+R"
	if c := DetectShortcutConflicts(got.Suite.EffectiveBuiltInShortcuts()); len(c) != 1 {
		t.Fatalf("want 1 conflict, got %+v", c)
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

// Cloud upload keys are secrets like the others: kept out of exports and the settings diff,
// cleared by Load when they cannot be decrypted, and not wiped when an export is imported back.
func TestCloudProfileKeysAreSecrets(t *testing.T) {
	cfg := Default()
	cfg.Suite.Cloud.Profiles = []CloudProfile{{ID: "r2", Name: "R2", Bucket: "b", AccessKey: "AK", SecretKey: "cloud-secret-key", SessionToken: "cloud-session"}}

	exported, err := ExportSparseConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(exported); strings.Contains(s, "cloud-secret-key") || strings.Contains(s, "cloud-session") || strings.Contains(s, "dpapi:") {
		t.Fatalf("export carries a cloud secret: %s", s)
	}
	if cfg.Suite.Cloud.Profiles[0].SecretKey != "cloud-secret-key" {
		t.Fatal("exporting cleared the live config's key")
	}
	for p := range NonDefaultPaths(cfg) {
		if strings.Contains(p, "secret_key") || strings.Contains(p, "session_token") {
			t.Errorf("settings diff lists secret %s", p)
		}
	}

	back, err := ImportSparseConfig(cfg, exported)
	if err != nil {
		t.Fatal(err)
	}
	if got := back.Suite.Cloud.Profiles; len(got) != 1 || got[0].SecretKey != "cloud-secret-key" || got[0].SessionToken != "cloud-session" {
		t.Fatalf("importing the export wiped the profile's keys: %+v", got)
	}
	fresh, err := ImportSparseConfig(Default(), exported)
	if err != nil || len(fresh.Suite.Cloud.Profiles) != 1 || fresh.Suite.Cloud.Profiles[0].SecretKey != "" {
		t.Fatalf("on a new machine the profile comes without keys: %+v, %v", fresh.Suite.Cloud.Profiles, err)
	}

	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"suite":{"cloud":{"profiles":[{"id":"r2","bucket":"b","secret_key":"dpapi:AAAA"}]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if !errors.Is(err, ErrSecretUnreadable) {
		t.Fatalf("Load with an undecryptable cloud key: err = %v, want ErrSecretUnreadable", err)
	}
	if p := got.Suite.Cloud.Profiles; len(p) != 1 || p[0].SecretKey != "" || p[0].Bucket != "b" {
		t.Fatalf("undecryptable cloud key not cleared, or the profile lost: %+v", p)
	}
}

func TestDefaultAIIsDeepSeekEndpoint(t *testing.T) {
	got := Default().Suite.AI
	if got.Provider != string(ai.ProviderOpenAI) {
		t.Fatalf("default AI provider = %q, want %q", got.Provider, ai.ProviderOpenAI)
	}
	if got.BaseURL != ai.DefaultBaseURL {
		t.Fatalf("default AI base_url = %q, want %q", got.BaseURL, ai.DefaultBaseURL)
	}
	if got.Model != ai.DefaultModel {
		t.Fatalf("default AI model = %q, want %q", got.Model, ai.DefaultModel)
	}
	if !got.Vision {
		t.Fatal("default AI vision = false, want true")
	}
}
