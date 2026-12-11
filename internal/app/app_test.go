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

func TestBuildEnginesDeepSeekDefaultAndOpenAICompat(t *testing.T) {
	cfg := config.Default()
	cfg.Suite.AI.APIKey = "sk-deepseek-test"
	// Clearing BaseURL/Model must still fall back to DeepSeek defaults.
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
	wantName := "AI (" + ai.DeepSeekDefaultModel + ")"
	if aiName != wantName {
		t.Fatalf("DeepSeek engine name = %q, want %q (ids=%v)", aiName, wantName, a.engineIDs)
	}

	// Existing configs explicitly set to openai continue to work unchanged.
	cfg2 := config.Default()
	cfg2.Suite.AI.Provider = string(ai.ProviderOpenAI)
	cfg2.Suite.AI.BaseURL = ai.OpenAIDefaultBaseURL
	cfg2.Suite.AI.Model = ""
	cfg2.Suite.AI.APIKey = "sk-openai-test"
	a2 := &App{cfg: cfg2}
	if problems := a2.buildEngines(); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	aiName2 := ""
	for i, id := range a2.engineIDs {
		if id == "ai" {
			aiName2 = a2.engines[i].Name()
		}
	}
	wantName2 := "AI (" + ai.OpenAIDefaultModel + ")"
	if aiName2 != wantName2 {
		t.Fatalf("OpenAI compat engine name = %q, want %q (ids=%v)", aiName2, wantName2, a2.engineIDs)
	}
}
