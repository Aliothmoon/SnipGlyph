package hook

import (
	"SnipGlyph/internal/i18n"
	"path/filepath"
	"strings"
)

// MouseButtonKind identifies the dragged mouse button for Global Mouse gestures.
type MouseButtonKind string

const (
	MouseLeft   MouseButtonKind = "left"
	MouseMiddle MouseButtonKind = "middle"
	MouseRight  MouseButtonKind = "right"
)

// ModMask encodes required keyboard modifiers for Global Mouse gestures.
// every global mouse gesture MUST include at least one modifier key.
type ModMask uint8

const (
	ModCtrl  ModMask = 1 << 0
	ModShift ModMask = 1 << 1
	ModAlt   ModMask = 1 << 2
	ModWin   ModMask = 1 << 3
)

// GlobalMouseActionID names all 10 Global Mouse gesture actions.
type GlobalMouseActionID string

const (
	ActionCapturePin       GlobalMouseActionID = "capture_pin"  // Default Win+LeftDrag
	ActionCaptureCopy      GlobalMouseActionID = "capture_copy" // Default Win+MiddleDrag
	ActionCaptureOCR       GlobalMouseActionID = "capture_ocr"  // Default Win+RightDrag
	ActionCaptureQuickSave GlobalMouseActionID = "capture_quicksave"
	ActionCaptureTranslate GlobalMouseActionID = "capture_translate"
	ActionCaptureEdit      GlobalMouseActionID = "capture_edit"
	ActionCaptureSave      GlobalMouseActionID = "capture_save"
	ActionCaptureLongShot  GlobalMouseActionID = "capture_longshot"
	ActionCaptureGIF       GlobalMouseActionID = "capture_gif"
	ActionCaptureFormula   GlobalMouseActionID = "capture_formula"
)

// GestureBinding binds a modifier + mouse drag to one of the 10 Global Mouse actions.
type GestureBinding struct {
	Action  GlobalMouseActionID `json:"action"`
	Label   string              `json:"label"`
	Enabled bool                `json:"enabled"`
	Mods    ModMask             `json:"mods"`
	Button  MouseButtonKind     `json:"button"`
}

// Config configures the Global Mouse gesture hook and process/game suppression rules.
type Config struct {
	Enabled               bool             `json:"enabled"`
	PauseInFullscreenGame bool             `json:"pause_in_fullscreen_game"`
	IgnoreProcesses       []string         `json:"ignore_processes"` // Evaluated against window process under cursor!
	MinDragPx             int              `json:"min_drag_px"`      // Minimum drag distance to avoid accidental clicks
	Bindings              []GestureBinding `json:"bindings"`
}

// DefaultConfig returns exact Windows default Global Mouse bindings:
//   - Win+LeftDrag   -> Capture & Pin
//   - Win+MiddleDrag -> Capture & Copy
//   - Win+RightDrag  -> Capture & Copy OCR Text
//   - Plus 7 additional disabled-by-default bindings ready for customization.
func DefaultConfig() Config {
	return Config{
		Enabled:               false, // Opt-in from Settings so Win+Click is never unexpectedly intercepted
		PauseInFullscreenGame: true,
		MinDragPx:             16,
		Bindings: []GestureBinding{
			{Action: ActionCapturePin, Label: i18n.Tr("截图并贴图"), Enabled: true, Mods: ModWin, Button: MouseLeft},
			{Action: ActionCaptureCopy, Label: i18n.Tr("截图并复制"), Enabled: true, Mods: ModWin, Button: MouseMiddle},
			{Action: ActionCaptureOCR, Label: i18n.Tr("截图并复制文本"), Enabled: true, Mods: ModWin, Button: MouseRight},
			{Action: ActionCaptureQuickSave, Label: i18n.Tr("截图并快存"), Enabled: false, Mods: ModWin | ModShift, Button: MouseLeft},
			{Action: ActionCaptureTranslate, Label: i18n.Tr("截图并翻译"), Enabled: false, Mods: ModWin | ModAlt, Button: MouseLeft},
			{Action: ActionCaptureEdit, Label: i18n.Tr("截图并编辑"), Enabled: false, Mods: ModWin | ModCtrl, Button: MouseLeft},
			{Action: ActionCaptureSave, Label: i18n.Tr("截图并保存"), Enabled: false, Mods: ModWin | ModShift, Button: MouseRight},
			{Action: ActionCaptureLongShot, Label: i18n.Tr("长截图"), Enabled: false, Mods: ModWin | ModAlt, Button: MouseMiddle},
			{Action: ActionCaptureGIF, Label: i18n.Tr("录屏 / GIF"), Enabled: false, Mods: ModWin | ModAlt, Button: MouseRight},
			{Action: ActionCaptureFormula, Label: i18n.Tr("截图并识别公式"), Enabled: false, Mods: ModWin | ModCtrl, Button: MouseRight},
		},
	}
}

// MatchBinding finds the enabled gesture binding matching (mods, btn).
// Enforces rule that Mods must be non-zero (at least one modifier required).
func (c Config) MatchBinding(mods ModMask, btn MouseButtonKind) (GestureBinding, bool) {
	if !c.Enabled || mods == 0 {
		return GestureBinding{}, false
	}
	for _, b := range c.Bindings {
		if b.Enabled && b.Mods != 0 && b.Mods == mods && b.Button == btn {
			return b, true
		}
	}
	return GestureBinding{}, false
}

// MatchProcessWildcard checks whether `exePath` matches any `*`-wildcard entry in `patterns`.
func MatchProcessWildcard(exePath string, patterns []string) bool {
	if exePath == "" || len(patterns) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(exePath))
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if ok, err := filepath.Match(pat, base); err == nil && ok {
			return true
		}
		if !strings.HasSuffix(pat, ".exe") {
			if ok, err := filepath.Match(pat+".exe", base); err == nil && ok {
				return true
			}
		}
	}
	return false
}
