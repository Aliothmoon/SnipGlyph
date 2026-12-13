package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/recorder"
)

func TestFormatOCRErrorBothLanguages(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })

	cases := []*ocr.Error{
		{Code: ocr.ErrCodeNotInstalled},
		{Code: ocr.ErrCodeCustomDirMissing, Arg: `C:\ocr`, Detail: "oneocr.dll"},
		{Code: ocr.ErrCodeStageFailed, Detail: "access denied"},
		{Code: ocr.ErrCodeLoadDLL, Arg: "oneocr.dll", Detail: "err"},
		{Code: ocr.ErrCodeBadArch, Arg: "oneocr.dll", Detail: "193"},
		{Code: ocr.ErrCodeMissingProc, Arg: "CreateOcrPipeline", Detail: "missing"},
		{Code: ocr.ErrCodeModelPathEncoding, Arg: `C:\非ASCII\oneocr.onemodel`},
		{Code: ocr.ErrCodeModelOpen, Arg: `C:\oneocr.onemodel`},
		{Code: ocr.ErrCodeModelKey},
		{Code: ocr.ErrCodePipelineInit, Arg: "RunOcrPipeline", Detail: "3"},
		{Code: ocr.ErrCodeSelfTest, Detail: "mismatch"},
		{Code: ocr.ErrCodeWorkerStart, Detail: "eof"},
		{Code: ocr.ErrCodeWorkerTimeout},
		{Code: ocr.ErrCodeWorkerIO, Detail: "broken pipe"},
	}

	for _, lang := range []i18n.Lang{i18n.ZhCN, i18n.En} {
		i18n.Set(lang)
		for _, tc := range cases {
			msg := formatOCRError(tc)
			if msg == "" {
				t.Errorf("lang=%s code=%s returned empty message", lang, tc.Code)
			}
			if strings.Contains(msg, "%!") {
				t.Errorf("lang=%s code=%s has format error: %q", lang, tc.Code, msg)
			}
		}
	}
}

func TestLoadConfigReturnsSecretUnreadableWithoutOverwriting(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })

	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	raw := `{"language":"en","translate":{"baidu":{"app_id":"a","key":"dpapi:AAAA"}}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &App{opts: Options{ConfigPath: path}}
	err := a.loadConfig()
	if !errors.Is(err, config.ErrSecretUnreadable) {
		t.Fatalf("err = %v, want ErrSecretUnreadable", err)
	}
	if i18n.Active() != i18n.En {
		t.Errorf("active lang = %q, want %q", i18n.Active(), i18n.En)
	}
	// Disk file must remain untouched so the encrypted blob is not erased.
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != raw {
		t.Fatalf("config file was modified on ErrSecretUnreadable: %s", after)
	}
}

func TestCheckHotkeysLocalized(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })

	h := config.Hotkeys{
		ScreenshotOCR: "Ctrl+Alt+A",
		SilentOCR:     "Ctrl+Alt+A",
	}
	i18n.Set(i18n.En)
	err := checkHotkeys(h)
	if err == nil || !strings.Contains(err.Error(), "same hotkey") {
		t.Fatalf("en dup err = %v", err)
	}
	i18n.Set(i18n.ZhCN)
	err = checkHotkeys(h)
	if err == nil || !strings.Contains(err.Error(), "同一个快捷键") {
		t.Fatalf("zh dup err = %v", err)
	}
}

func TestMatchIgnoredProcess(t *testing.T) {
	cases := []struct {
		src  string
		list []string
		want bool
	}{
		{"KeePass.exe", []string{"keepass"}, true},
		{"keepass.exe", []string{"KeePass.exe"}, true},
		{`C:\Program Files\1Password\1Password.exe`, []string{"1password.exe"}, true},
		{"chrome.exe", []string{"keepass.exe", "bitwarden"}, false},
		{"", []string{"keepass.exe"}, false},
	}
	for _, tc := range cases {
		if got := matchIgnoredProcess(tc.src, tc.list); got != tc.want {
			t.Errorf("matchIgnoredProcess(%q, %v) = %v, want %v", tc.src, tc.list, got, tc.want)
		}
	}
}

func TestLauncherFindsMainPanelCommand(t *testing.T) {
	p := launcher.NewSnipGlyphProvider((&App{}).buildLauncherSnipCmds())
	for _, q := range []string{"主面板", "主窗口", "zmb", "main"} {
		found := false
		for _, it := range p.Query(context.Background(), q, launcher.ModeAll) {
			found = found || it.Key == "snip:main_panel"
		}
		if !found {
			t.Errorf("query %q does not offer the main panel command", q)
		}
	}
}

func TestRecorderSetupChoicesBecomeDefaults(t *testing.T) {
	a := &App{cfg: config.Default()}
	chosen := a.recorderConfig()
	chosen.FPS, chosen.DelaySec = 60, 5
	chosen.Quality, chosen.Mode = recorder.QualityOriginal, recorder.ModeQuickMP4
	chosen.RecordSystemAudio, chosen.RecordMic, chosen.RecordInputEvents = true, true, false // audio is off by default
	a.rememberRecorderConfig(chosen)
	if got := a.recorderConfig(); got != chosen {
		t.Fatalf("next recording defaults = %+v, want %+v", got, chosen)
	}
}

func TestIndexTranslateIsTheDefaultEngine(t *testing.T) {
	cfg := config.Default()
	cfg.Translate.Baidu = config.Baidu{AppID: "id", Key: "key"}
	for _, engine := range []string{"index", "", "youdao"} { // explicit, empty, or not configured
		cfg.Translate.Engine = engine
		a := &App{cfg: cfg}
		if problems := a.buildEngines(); len(problems) > 0 {
			t.Fatal(problems)
		}
		if got := a.engineIDs[a.defaultEngine]; got != "index" {
			t.Errorf("engine %q: default = %q of %v, want index", engine, got, a.engineIDs)
		}
	}
	cfg.Translate.Engine = "baidu"
	a := &App{cfg: cfg}
	a.buildEngines()
	if got := a.engineIDs[a.defaultEngine]; got != "baidu" {
		t.Errorf("engine baidu: default = %q, want baidu", got)
	}
}

func TestBuildEnginesUsesDeepSeekDefaultEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Suite.AI.APIKey = "sk-deepseek-test"
	// Clearing BaseURL/Model must still fall back to DeepSeek defaults under OpenAI-compatible provider.
	cfg.Suite.AI.BaseURL = ""
	cfg.Suite.AI.Model = ""
	a := &App{cfg: cfg}
	if problems := a.buildEngines(); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	var aiName string
	for i, id := range a.engineIDs {
		if id == "ai" {
			aiName = a.engines[i].Name()
		}
	}
	wantName := "AI (" + ai.DefaultModel + ")"
	if aiName != wantName {
		t.Fatalf("AI engine name = %q, want %q (ids=%v)", aiName, wantName, a.engineIDs)
	}
}

func TestBuildEnginesSupportsGoogleAndCustomDefault(t *testing.T) {
	cfg := config.Default()
	cfg.Translate.Google.Enabled = true
	cfg.Translate.Engine = "google"
	a := &App{cfg: cfg}
	if problems := a.buildEngines(); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if got := a.engineIDs[a.defaultEngine]; got != "google" {
		t.Fatalf("default engine = %q of %v, want google", got, a.engineIDs)
	}
	if len(a.engineIDs) < 2 || a.engineIDs[0] != "index" || a.engineIDs[1] != "google" {
		t.Fatalf("expected index and google to coexist, got %v", a.engineIDs)
	}

	// Selecting "ai" as default also resolves when AI provider is Youdao.
	cfg.Translate.Engine = "ai"
	cfg.Suite.AI.Provider = string(ai.ProviderYoudao)
	cfg.Suite.AI.AppID = "yd-id"
	cfg.Suite.AI.AppSecret = "yd-secret"
	a2 := &App{cfg: cfg}
	if problems := a2.buildEngines(); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if got := a2.engineIDs[a2.defaultEngine]; got != "youdao" {
		t.Fatalf("default engine for ai+youdao = %q of %v, want youdao", got, a2.engineIDs)
	}
}

func TestTrayMenuIncludesSilentOCR(t *testing.T) {
	a := &App{cfg: config.Default()}
	items := a.menu()
	tr := i18n.Current()
	ocrIdx, silentIdx, transIdx := -1, -1, -1
	for i, it := range items {
		switch it.Text {
		case tr.ActionScreenshotOCR:
			ocrIdx = i
		case tr.ActionSilentOCR:
			silentIdx = i
		case tr.ActionScreenshotTranslate:
			transIdx = i
		}
	}
	if silentIdx < 0 {
		t.Fatalf("tray menu missing Silent OCR (%q)", tr.ActionSilentOCR)
	}
	if !(ocrIdx >= 0 && ocrIdx < silentIdx && silentIdx < transIdx) {
		t.Fatalf("expected Silent OCR between Screenshot OCR and Screenshot Translate, got indices (%d, %d, %d)", ocrIdx, silentIdx, transIdx)
	}
}

func TestShouldOpenWorkspaceOnStartupRespectsStartMinimized(t *testing.T) {
	cfg := config.Default()
	if !shouldOpenWorkspaceOnStartup(Options{}, cfg) {
		t.Fatal("manual startup with StartMinimized=false should open workspace")
	}
	cfg.StartMinimized = true
	if shouldOpenWorkspaceOnStartup(Options{}, cfg) {
		t.Fatal("manual startup with StartMinimized=true should stay hidden in tray")
	}
	cfg.StartMinimized = false
	if shouldOpenWorkspaceOnStartup(Options{StartInBackground: true}, cfg) {
		t.Fatal("--background startup should stay hidden in tray")
	}
}

func TestBuildImageTranslateClientHonorsDefaultAndFreeFallbacks(t *testing.T) {
	// Out-of-the-box default (Index-Translate enabled, no AI API key) falls back to Index-Translate.
	cfg := config.Default()
	a := &App{cfg: cfg}
	if got := a.buildImageTranslateClient().Provider(); got != ai.ProviderIndex {
		t.Fatalf("default image translate provider = %q, want %q", got, ai.ProviderIndex)
	}

	// Selecting Google as default engine uses Google Translate.
	cfg.Translate.Google.Enabled = true
	cfg.Translate.Engine = "google"
	a = &App{cfg: cfg}
	if got := a.buildImageTranslateClient().Provider(); got != ai.ProviderGoogle {
		t.Fatalf("google default image translate provider = %q, want %q", got, ai.ProviderGoogle)
	}

	// Selecting AI engine with a configured OpenAI key uses OpenAI; without a key it falls back to free engines.
	cfg.Translate.Engine = "ai"
	cfg.Suite.AI.Provider = string(ai.ProviderOpenAI)
	cfg.Suite.AI.APIKey = ""
	a = &App{cfg: cfg}
	if got := a.buildImageTranslateClient().Provider(); got != ai.ProviderIndex {
		t.Fatalf("ai engine without key should fall back to index, got %q", got)
	}

	cfg.Suite.AI.APIKey = config.Secret("sk-test")
	a = &App{cfg: cfg}
	if got := a.buildImageTranslateClient().Provider(); got != ai.ProviderOpenAI {
		t.Fatalf("ai engine with key = %q, want %q", got, ai.ProviderOpenAI)
	}
}
