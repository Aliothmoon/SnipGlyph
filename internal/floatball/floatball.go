package floatball

import (
	"SnipGlyph/internal/i18n"
	"image"
	"path/filepath"
	"strings"
	"time"
)

// DisplayMode selects compact Floating Ball (expands on hover) vs persistent Toolbar strip.
type DisplayMode int

const (
	ModeBall DisplayMode = iota
	ModeToolbar
)

// ButtonVisibility places each floating ball action into AlwaysShow, MoreTools, or Hidden.
type ButtonVisibility int

const (
	VisAlwaysShow ButtonVisibility = iota
	VisMoreTools
	VisHidden
)

// ToolButton configures one customizable tool entry on the Floating Ball / Toolbar.
type ToolButton struct {
	ID         string           `json:"id"`
	Label      string           `json:"label"`
	Visibility ButtonVisibility `json:"visibility"`
}

// Config controls all Floating Ball / Toolbar behaviors.
type Config struct {
	Enabled           bool         `json:"enabled"`
	Mode              DisplayMode  `json:"mode"`
	X                 int          `json:"x"`
	Y                 int          `json:"y"`
	IdleOpacity       float64      `json:"idle_opacity"` // 1.0, 0.8, 0.6 (default), 0.5, 0.2
	IdleDelaySec      int          `json:"idle_delay_sec"`
	EdgeTuck          bool         `json:"edge_tuck"`
	HideInFullscreen  bool         `json:"hide_in_fullscreen"`  // Win default true
	HideDuringCapture bool         `json:"hide_during_capture"` // Default true
	IgnoreProcesses   []string     `json:"ignore_processes"`    // Wildcard `*` process patterns
	HideUntilDate     string       `json:"hide_until_date"`     // YYYY-MM-DD ("今日不再显示", auto-restores next day!)
	PermanentlyClosed bool         `json:"permanently_closed"`
	DropAction        string       `json:"drop_action,omitempty"` // "pin" (default), "editor", "stitch", "compress"
	Buttons           []ToolButton `json:"buttons"`
}

// Configurable file drop-target routes for the floating ball / toolbar.
const (
	DropActionPin      = "pin"
	DropActionEditor   = "editor"
	DropActionStitch   = "stitch"
	DropActionCompress = "compress"
)

// EffectiveDropAction returns a valid drop route ("pin" by default).
func (c Config) EffectiveDropAction() string {
	switch strings.ToLower(strings.TrimSpace(c.DropAction)) {
	case DropActionEditor:
		return DropActionEditor
	case DropActionStitch:
		return DropActionStitch
	case DropActionCompress:
		return DropActionCompress
	default:
		return DropActionPin
	}
}

// DropActionLabel returns the localized display name for a drop route.
func DropActionLabel(act string) string {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case DropActionEditor:
		return i18n.Tr("标注编辑")
	case DropActionStitch:
		return i18n.Tr("图片工作台")
	case DropActionCompress:
		return i18n.Tr("图片压缩")
	default:
		return i18n.Tr("贴到屏幕")
	}
}

// DefaultConfig returns Floating Ball defaults.
func DefaultConfig() Config {
	return Config{
		Enabled:           false, // User-toggleable from tray / settings
		Mode:              ModeBall,
		X:                 -1, // Auto right-edge dock
		Y:                 260,
		IdleOpacity:       0.60,
		IdleDelaySec:      3,
		EdgeTuck:          true,
		HideInFullscreen:  true,
		HideDuringCapture: true,
		Buttons: []ToolButton{
			{ID: "capture", Label: i18n.Tr("截图"), Visibility: VisAlwaysShow},
			{ID: "pin", Label: i18n.Tr("贴图"), Visibility: VisAlwaysShow},
			{ID: "longshot", Label: i18n.Tr("长图"), Visibility: VisAlwaysShow},
			{ID: "record", Label: i18n.Tr("录屏"), Visibility: VisAlwaysShow},
			{ID: "ocr", Label: i18n.Tr("文字"), Visibility: VisMoreTools},
			{ID: "translate", Label: i18n.Tr("翻译"), Visibility: VisMoreTools},
			{ID: "stitch", Label: i18n.Tr("拼图"), Visibility: VisMoreTools},
			{ID: "workspace", Label: i18n.Tr("工作台"), Visibility: VisMoreTools},
		},
	}
}

// ShouldShowToday returns false when permanently closed or hidden for today (`今日不再显示`),
// automatically resuming on the next calendar day!
func (c Config) ShouldShowToday(now time.Time) bool {
	if !c.Enabled || c.PermanentlyClosed {
		return false
	}
	if c.HideUntilDate != "" && c.HideUntilDate == now.Format("2006-01-02") {
		return false
	}
	return true
}

// ClampPositionToScreen enforces docking invariant: at least half of the ball/toolbar
// always stays visible within the monitor work area so it can never be lost off-screen.
func ClampPositionToScreen(x, y, w, h int, workArea image.Rectangle) (int, int, int) {
	halfW := max(1, w/2)
	halfH := max(1, h/2)
	minX := workArea.Min.X - halfW
	maxX := workArea.Max.X - halfW
	minY := workArea.Min.Y - halfH
	maxY := workArea.Max.Y - halfH
	if x < minX {
		x = minX
	}
	if x > maxX {
		x = maxX
	}
	if y < minY {
		y = minY
	}
	if y > maxY {
		y = maxY
	}
	// Detect edge proximity (0=none, -1=left edge, +1=right edge) for idle edge-tucking.
	edge := 0
	if x <= workArea.Min.X+12 {
		edge = -1
	} else if x+w >= workArea.Max.X-12 {
		edge = 1
	}
	return x, y, edge
}

// MatchIgnoreProcess reports whether `procName` matches any wildcard pattern (`*`) in `patterns`.
func MatchIgnoreProcess(procName string, patterns []string) bool {
	if procName == "" {
		return false
	}
	lower := strings.ToLower(filepath.Base(procName))
	for _, p := range patterns {
		pat := strings.ToLower(strings.TrimSpace(p))
		if pat == "" {
			continue
		}
		if matched, err := filepath.Match(pat, lower); err == nil && matched {
			return true
		}
		if !strings.HasSuffix(pat, ".exe") {
			if matched, err := filepath.Match(pat+".exe", lower); err == nil && matched {
				return true
			}
		}
	}
	return false
}

// VisibleButtons returns the ordered AlwaysShow and MoreTools button lists.
func (c Config) VisibleButtons() (primary, more []ToolButton) {
	for _, b := range c.Buttons {
		switch b.Visibility {
		case VisAlwaysShow:
			primary = append(primary, b)
		case VisMoreTools:
			more = append(more, b)
		}
	}
	return primary, more
}
