// Package config loads and saves the user's settings file.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// FileName is the settings file inside the roaming app directory.
const FileName = "config.json"

type Config struct {
	// Language sets the UI language: "auto" (follow Windows), "zh-CN", or "en".
	Language string `json:"language"`
	// StartMinimized hides the main window at manual startup and keeps the app in the tray.
	StartMinimized bool           `json:"start_minimized,omitempty"`
	Appearance     Appearance     `json:"appearance"`
	OCR            OCR            `json:"ocr"`
	Hotkeys        Hotkeys        `json:"hotkeys"`
	Translate      Translate      `json:"translate"`
	History        History        `json:"history"`
	Clipboard      Clipboard      `json:"clipboard"`
	Launcher       LauncherConfig `json:"launcher"`
	Suite          SuiteConfig    `json:"suite"`
}

// Appearance controls theme, Windows 11 backdrop material, system accent, and animations.
type Appearance struct {
	// Theme: "auto" (follow Windows), "light", or "dark".
	Theme string `json:"theme"`
	// Backdrop: "mica", "acrylic", or "opaque".
	Backdrop string `json:"backdrop"`
	// Accent: "system" (follow Windows accent) or "default".
	Accent string `json:"accent"`
	// Animations: "auto" (follow Windows), "on", or "off".
	Animations string `json:"animations"`
}

type OCR struct {
	// Dir overrides where OneOCR files (oneocr.dll, onnxruntime.dll,
	// oneocr.onemodel) are loaded from. Relative paths resolve against
	// the executable's directory.
	Dir string `json:"dir"`
	// Engine picks the OCR engine: "auto" (default: OneOCR when it loads,
	// else the built-in PP-OCRv6 engine), "oneocr" or "builtin".
	Engine string `json:"engine,omitempty"`
}

// Auto-clear policy values for Clipboard.AutoClear and History.AutoClear.
const (
	AutoClearOnRestart = "on_restart"
	AutoClear1Hour     = "1h"
	AutoClear6Hours    = "6h"
	AutoClear12Hours   = "12h"
	AutoClear24Hours   = "24h"
	AutoClear7Days     = "7d"
)

// AutoClearPolicies lists the selectable auto-clear timing policies in UI order.
var AutoClearPolicies = []string{
	AutoClearOnRestart,
	AutoClear1Hour,
	AutoClear6Hours,
	AutoClear12Hours,
	AutoClear24Hours,
	AutoClear7Days,
}

// AutoClear configures automatic clearing of stored clipboard or history items.
type AutoClear struct {
	Enabled bool   `json:"enabled,omitempty"`
	Policy  string `json:"policy,omitempty"`
}

// NormalizedPolicy returns a valid canonical policy, falling back to AutoClear24Hours.
func (a AutoClear) NormalizedPolicy() string {
	switch strings.ToLower(strings.TrimSpace(a.Policy)) {
	case AutoClearOnRestart:
		return AutoClearOnRestart
	case AutoClear1Hour:
		return AutoClear1Hour
	case AutoClear6Hours:
		return AutoClear6Hours
	case AutoClear12Hours:
		return AutoClear12Hours
	case AutoClear24Hours:
		return AutoClear24Hours
	case AutoClear7Days:
		return AutoClear7Days
	default:
		return AutoClear24Hours
	}
}

// ClearOnRestart reports whether stored items should be cleared each time the app restarts.
func (a AutoClear) ClearOnRestart() bool {
	return a.Enabled && a.NormalizedPolicy() == AutoClearOnRestart
}

// MaxAge returns the retention duration when time-based auto-clearing is enabled.
func (a AutoClear) MaxAge() (time.Duration, bool) {
	if !a.Enabled {
		return 0, false
	}
	switch a.NormalizedPolicy() {
	case AutoClear1Hour:
		return time.Hour, true
	case AutoClear6Hours:
		return 6 * time.Hour, true
	case AutoClear12Hours:
		return 12 * time.Hour, true
	case AutoClear24Hours:
		return 24 * time.Hour, true
	case AutoClear7Days:
		return 7 * 24 * time.Hour, true
	default:
		return 0, false
	}
}

// TightensFrom reports whether switching from prev to a makes the running
// time-based pruner delete records that prev kept, returning a's retention.
// Enabling a timed policy, shortening one, or moving from on-restart to a
// timed policy all qualify; restart-only policies never prune while running.
func (a AutoClear) TightensFrom(prev AutoClear) (time.Duration, bool) {
	next, ok := a.MaxAge()
	if !ok {
		return 0, false
	}
	if old, ok := prev.MaxAge(); ok && old <= next {
		return 0, false
	}
	return next, true
}

type Clipboard struct {
	// Enabled records everything copied, for the clipboard history panel.
	Enabled bool `json:"enabled"`
	// Limit is how many unpinned items the default tab keeps.
	Limit int `json:"limit"`
	// AutoClear controls automatic pruning of unpinned items in the default tab.
	AutoClear AutoClear `json:"auto_clear,omitempty"`
}

// LauncherShortcut defines a user-registered custom quick-launch entry with trigger keywords.
type LauncherShortcut struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Keywords []string `json:"keywords"`
	Target   string   `json:"target"`
	Args     string   `json:"args,omitempty"`
	WorkDir  string   `json:"work_dir,omitempty"`
	IconPath string   `json:"icon_path,omitempty"`
}

// LauncherConfig controls the built-in native quick launcher and Everything-style file search.
type LauncherConfig struct {
	Enabled         bool               `json:"enabled"`
	UseIndexService bool               `json:"use_index_service"`
	FallbackFolders []string           `json:"fallback_folders,omitempty"`
	Shortcuts       []LauncherShortcut `json:"shortcuts,omitempty"`
	// HideHidden / HideSystem drop entries with that attribute and everything inside
	// such folders from file search.
	HideHidden bool `json:"hide_hidden,omitempty"`
	HideSystem bool `json:"hide_system,omitempty"`
	// DisablePinyin turns off matching Chinese file names by pinyin (on by default).
	DisablePinyin bool `json:"disable_pinyin,omitempty"`
	// ExcludeFolders are left out of file search together with their contents.
	ExcludeFolders []string `json:"exclude_folders,omitempty"`
	// Columns are the file search result columns' widths as last dragged.
	Columns FileSearchColumns `json:"file_search_columns"`
}

// FileSearchColumns are file search result column widths in DIPs; 0 keeps a column's
// default. The path column takes the width the others leave.
type FileSearchColumns struct {
	Name  float32 `json:"name,omitempty"`
	Size  float32 `json:"size,omitempty"`
	Mtime float32 `json:"mtime,omitempty"`
}

type History struct {
	// Enabled records the text of OCR and translation results for the
	// history window.
	Enabled bool `json:"enabled"`
	// AutoClear controls automatic pruning of OCR/translation history entries.
	AutoClear AutoClear `json:"auto_clear,omitempty"`
}

type Translate struct {
	// Engine is the default engine: "index" (the default), "google", "baidu",
	// "ai" or "youdao". When empty or not configured, the first configured
	// engine is used.
	Engine string `json:"engine"`
	// TargetLang is a built-in language tag (e.g. "zh-Hans", "en") or a
	// manually entered language code (e.g. "fa"). When set to Chinese,
	// Chinese source text automatically translates to English.
	TargetLang string          `json:"target_lang"`
	Baidu      Baidu           `json:"baidu"`
	Index      IndexTranslate  `json:"index"`
	Google     GoogleTranslate `json:"google"`
}

// GoogleTranslate uses the free Google Translate endpoint without an API key.
// It shares the proxy setting in Translate.Baidu.Proxy.
type GoogleTranslate struct {
	Enabled bool   `json:"enabled"`
	BaseURL string `json:"base_url,omitempty"` // "" for https://translate.googleapis.com
}

// IndexTranslate is Bilibili's Index-Translate model behind an
// OpenAI-compatible API. It needs no key, so it is on by default and
// translation works out of the box; enabled, it sends the text to BaseURL.
// It shares the Baidu proxy setting.
type IndexTranslate struct {
	Enabled bool   `json:"enabled"`
	BaseURL string `json:"base_url"` // "" for the free public API
	Model   string `json:"model"`    // "" for Index-Translate-35B-A3B
}

// Baidu holds credentials for the Baidu general translation API
// (https://fanyi-api.baidu.com).
type Baidu struct {
	AppID string `json:"app_id"`
	Key   Secret `json:"key"`
	// Proxy is "" to follow the Windows proxy, "direct", or a proxy URL
	// such as "http://127.0.0.1:7890" or "socks5://127.0.0.1:1080".
	Proxy string `json:"proxy"`
}

func (b Baidu) Configured() bool { return b.AppID != "" && b.Key != "" }

// Hotkeys holds one hotkey string per action, in the format accepted by
// hotkey.Parse. An empty string disables the action's hotkey.
type Hotkeys struct {
	ScreenshotOCR         string `json:"screenshot_ocr"`
	SilentOCR             string `json:"silent_ocr"`
	ScreenshotTranslate   string `json:"screenshot_translate"`
	SelectionTranslate    string `json:"selection_translate"`
	InputTranslate        string `json:"input_translate"`
	ClipboardHistory      string `json:"clipboard_history"`
	InteractiveCapture    string `json:"interactive_capture"`
	CustomCapture         string `json:"custom_capture"`
	CaptureAndCopy        string `json:"capture_and_copy"`
	PinClipboard          string `json:"pin_clipboard"`
	RestoreClosedPin      string `json:"restore_closed_pin"`
	SwitchPinGroup        string `json:"switch_pin_group"`
	MinimizeToTray        string `json:"minimize_to_tray"`
	RestoreAllTrayWindows string `json:"restore_all_tray_windows"`
	QuickLauncher         string `json:"quick_launcher"`
}

// Field returns the hotkey of the action named name (its JSON name, which is also its id in
// the tools catalog), or nil for an unknown name.
func (h *Hotkeys) Field(name string) *string {
	switch name {
	case "screenshot_ocr":
		return &h.ScreenshotOCR
	case "silent_ocr":
		return &h.SilentOCR
	case "screenshot_translate":
		return &h.ScreenshotTranslate
	case "selection_translate":
		return &h.SelectionTranslate
	case "input_translate":
		return &h.InputTranslate
	case "clipboard_history":
		return &h.ClipboardHistory
	case "interactive_capture":
		return &h.InteractiveCapture
	case "custom_capture":
		return &h.CustomCapture
	case "capture_and_copy":
		return &h.CaptureAndCopy
	case "pin_clipboard":
		return &h.PinClipboard
	case "restore_closed_pin":
		return &h.RestoreClosedPin
	case "switch_pin_group":
		return &h.SwitchPinGroup
	case "minimize_to_tray":
		return &h.MinimizeToTray
	case "restore_all_tray_windows":
		return &h.RestoreAllTrayWindows
	case "quick_launcher":
		return &h.QuickLauncher
	}
	return nil
}

func Default() Config {
	return Config{
		Language: "auto",
		Appearance: Appearance{
			Theme:      "auto",
			Backdrop:   "mica",
			Accent:     "system",
			Animations: "auto",
		},
		Hotkeys: Hotkeys{
			ScreenshotOCR:         "Win+Alt+Shift+C",
			SilentOCR:             "Win+Alt+C",
			ScreenshotTranslate:   "Win+Alt+S",
			SelectionTranslate:    "Win+Alt+X",
			InputTranslate:        "Win+Alt+I",
			ClipboardHistory:      "Alt+V",
			InteractiveCapture:    "Ctrl+F1",
			CustomCapture:         "Alt+1",
			CaptureAndCopy:        "Ctrl+Alt+1",
			PinClipboard:          "F3",
			RestoreClosedPin:      "Ctrl+3",
			SwitchPinGroup:        "Ctrl+`",
			MinimizeToTray:        "Win+Shift+Z",
			RestoreAllTrayWindows: "",
			QuickLauncher:         "Alt+Space",
		},
		Translate: Translate{
			Engine:     "index",
			TargetLang: "zh-Hans",
			Index:      IndexTranslate{Enabled: true},
		},
		History:   History{Enabled: true, AutoClear: AutoClear{Policy: AutoClear24Hours}},
		Clipboard: Clipboard{Enabled: true, Limit: 20000, AutoClear: AutoClear{Policy: AutoClear24Hours}},
		Launcher:  LauncherConfig{Enabled: true, UseIndexService: true},
		Suite:     DefaultSuiteConfig(),
	}
}

// Load reads path on top of the defaults, so settings missing from the file
// keep their default values. A missing file yields Default() and no error;
// an undecryptable secret, the rest of the settings and ErrSecretUnreadable.
func Load(path string) (Config, error) {
	c := Default()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return Default(), fmt.Errorf("parse %s: %w", path, err)
	}
	c.Suite.SelectionBar.Normalize()
	err = nil
	for _, s := range c.secrets() {
		if s.sealed() {
			*s = ""
			err = ErrSecretUnreadable
		}
	}
	return c, err
}

// ErrSecretUnreadable comes from Load, with the settings otherwise intact,
// when a stored secret cannot be decrypted, as in a file from another
// Windows account. The secret is empty; saving the settings would erase
// it from the file too.
var ErrSecretUnreadable = errors.New("a stored secret cannot be decrypted and must be entered again")

// secrets lists every Secret field of c, including each cloud upload profile's keys.
func (c *Config) secrets() []*Secret {
	s := []*Secret{&c.Translate.Baidu.Key, &c.Suite.AI.APIKey, &c.Suite.AI.AppSecret}
	for i := range c.Suite.Cloud.Profiles {
		p := &c.Suite.Cloud.Profiles[i]
		s = append(s, &p.SecretKey, &p.SessionToken)
	}
	return s
}

// withoutSecrets returns c with every secret empty. The slices that hold secrets are
// copied first, so the caller's Config keeps its own.
func (c Config) withoutSecrets() Config {
	c.Suite.Cloud.Profiles = slices.Clone(c.Suite.Cloud.Profiles)
	for _, s := range c.secrets() {
		*s = ""
	}
	return c
}

// Save writes c to path atomically, creating the directory if needed.
var saveFileMu sync.Mutex

func writeConfigBytes(path string, data []byte) error {
	saveFileMu.Lock()
	defer saveFileMu.Unlock()
	data = append(data, '\n')
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), FileName+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func Save(path string, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigBytes(path, data)
}

// SaveAsync marshals c synchronously on the caller's thread (avoiding any slice/map
// data races) and performs the atomic disk write on a serialized background goroutine.
func SaveAsync(path string, c Config, onDone func(error)) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	go func() {
		err := writeConfigBytes(path, data)
		if onDone != nil {
			onDone(err)
		}
	}()
	return nil
}
