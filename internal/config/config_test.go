package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, Default()) {
		t.Fatalf("got %+v, want defaults", c)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", FileName)
	want := Default()
	want.Hotkeys.InputTranslate = "Ctrl+Alt+Q"
	want.Hotkeys.SilentOCR = "" // disabled
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadPartialFileKeepsOtherDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"hotkeys":{"screenshot_ocr":"F1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Hotkeys.ScreenshotOCR = "F1"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadBrokenFileReturnsDefaultsAndError(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"hotkeys":`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err == nil {
		t.Fatal("want parse error")
	}
	if !reflect.DeepEqual(got, Default()) {
		t.Fatalf("got %+v, want defaults", got)
	}
}

func TestSecretIsEncryptedOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	c := Default()
	c.Translate.Baidu = Baidu{AppID: "app", Key: "s3cret-value"}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "s3cret-value") || !strings.Contains(string(data), `"key": "dpapi:`) {
		t.Fatalf("secret not encrypted on disk:\n%s", data)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Translate.Baidu.Key != "s3cret-value" {
		t.Fatalf("decrypted %q", got.Translate.Baidu.Key)
	}
}

func TestSecretPlainValueIsAccepted(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"translate":{"baidu":{"app_id":"a","key":"typed-by-hand"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Translate.Baidu.Key != "typed-by-hand" || !got.Translate.Baidu.Configured() {
		t.Fatalf("got %+v", got.Translate.Baidu)
	}
	if got.Translate.TargetLang != "zh-Hans" {
		t.Errorf("default target lost: %q", got.Translate.TargetLang)
	}
}

func TestSecretUndecryptableBecomesEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"hotkeys":{"screenshot_ocr":"F2"},"translate":{"baidu":{"app_id":"a","key":"dpapi:AAAA"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if !errors.Is(err, ErrSecretUnreadable) {
		t.Fatalf("err = %v, want ErrSecretUnreadable", err)
	}
	// One bad secret must not throw away the rest of the file.
	if got.Translate.Baidu.Key != "" || got.Translate.Baidu.AppID != "a" || got.Hotkeys.ScreenshotOCR != "F2" {
		t.Fatalf("got %+v", got)
	}
}

func TestRecordingAudioOffByDefault(t *testing.T) {
	r := Default().Suite.Recorder
	if r.RecordSystemAudio || r.RecordMic {
		t.Fatalf("recording defaults: system audio=%v mic=%v, want both off", r.RecordSystemAudio, r.RecordMic)
	}
}

func TestAutoClearPolicyParsing(t *testing.T) {
	def := Default()
	if def.Clipboard.AutoClear.Enabled || def.History.AutoClear.Enabled {
		t.Fatalf("auto_clear should default to disabled: clip=%+v hist=%+v", def.Clipboard.AutoClear, def.History.AutoClear)
	}
	if def.Clipboard.AutoClear.NormalizedPolicy() != AutoClear24Hours {
		t.Fatalf("default policy = %q, want %q", def.Clipboard.AutoClear.NormalizedPolicy(), AutoClear24Hours)
	}

	onRestart := AutoClear{Enabled: true, Policy: AutoClearOnRestart}
	if !onRestart.ClearOnRestart() {
		t.Fatalf("ClearOnRestart = false, want true")
	}
	if _, ok := onRestart.MaxAge(); ok {
		t.Fatalf("on_restart should not report a MaxAge duration")
	}

	cases := []struct {
		policy string
		want   time.Duration
	}{
		{AutoClear1Hour, time.Hour},
		{AutoClear6Hours, 6 * time.Hour},
		{AutoClear12Hours, 12 * time.Hour},
		{AutoClear24Hours, 24 * time.Hour},
		{AutoClear7Days, 7 * 24 * time.Hour},
		{"unknown", 24 * time.Hour},
		{"", 24 * time.Hour},
	}
	for _, tc := range cases {
		ac := AutoClear{Enabled: true, Policy: tc.policy}
		got, ok := ac.MaxAge()
		if !ok || got != tc.want {
			t.Errorf("policy %q: MaxAge = (%v, %v), want (%v, true)", tc.policy, got, ok, tc.want)
		}
		if ac.ClearOnRestart() {
			t.Errorf("policy %q: ClearOnRestart = true, want false", tc.policy)
		}
	}

	disabled := AutoClear{Enabled: false, Policy: AutoClear6Hours}
	if disabled.ClearOnRestart() {
		t.Fatalf("disabled ClearOnRestart = true")
	}
	if _, ok := disabled.MaxAge(); ok {
		t.Fatalf("disabled MaxAge ok = true")
	}
}

func TestAutoClearTightensFrom(t *testing.T) {
	off24 := AutoClear{Policy: AutoClear24Hours}
	on1h := AutoClear{Enabled: true, Policy: AutoClear1Hour}
	on24 := AutoClear{Enabled: true, Policy: AutoClear24Hours}
	on7d := AutoClear{Enabled: true, Policy: AutoClear7Days}
	onRestart := AutoClear{Enabled: true, Policy: AutoClearOnRestart}

	cases := []struct {
		name       string
		prev, next AutoClear
		want       time.Duration
		ok         bool
	}{
		{"enable timed", off24, on24, 24 * time.Hour, true},
		{"shorten", on7d, on1h, time.Hour, true},
		{"restart to timed", onRestart, on24, 24 * time.Hour, true},
		{"lengthen", on1h, on7d, 0, false},
		{"unchanged", on24, on24, 0, false},
		{"disable", on24, off24, 0, false},
		{"enable restart only", off24, onRestart, 0, false},
		{"timed to restart", on1h, onRestart, 0, false},
	}
	for _, tc := range cases {
		got, ok := tc.next.TightensFrom(tc.prev)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: TightensFrom = (%v, %v), want (%v, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
