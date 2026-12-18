package floatball

import (
	"SnipGlyph/internal/i18n"
	"image"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ButtonVisibility places each floating ball tool on the hover wheel, in its More menu, or nowhere.
type ButtonVisibility int

const (
	VisWheel ButtonVisibility = iota // a button on the wheel (stored as 0, the old "always show")
	VisMoreTools
	VisHidden
)

// MaxWheelTools is how many tools the wheel holds; a More button joins them when tools are in More.
const MaxWheelTools = 6

// ToolButton places one floating ball tool. The list order is the wheel's top-to-bottom order
// and the More menu's order.
type ToolButton struct {
	ID         string           `json:"id"`
	Visibility ButtonVisibility `json:"visibility"`
}

// Floating ball tool IDs.
const (
	ToolCapture        = "capture"
	ToolPin            = "pin"
	ToolLongShot       = "longshot"
	ToolRecord         = "record"
	ToolOCR            = "ocr"
	ToolTranslate      = "translate"
	ToolStitch         = "stitch"
	ToolWorkspace      = "workspace"
	ToolWhiteboard     = "whiteboard"
	ToolCustomCapture  = "custom_capture"
	ToolCaptureCopy    = "capture_copy"
	ToolSilentOCR      = "silent_ocr"
	ToolRestorePin     = "restore_pin"
	ToolInputTranslate = "input_translate"
	ToolClipboard      = "clipboard"
	ToolLauncher       = "launcher"
	ToolFileSearch     = "file_search"
	ToolViewer         = "viewer"
	ToolCompress       = "compress"
)

// defaultTools lists every tool in its default order and place; tools added later default to More.
var defaultTools = []ToolButton{
	{ToolCapture, VisWheel},
	{ToolPin, VisWheel},
	{ToolLongShot, VisWheel},
	{ToolRecord, VisWheel},
	{ToolOCR, VisMoreTools},
	{ToolTranslate, VisMoreTools},
	{ToolStitch, VisMoreTools},
	{ToolWorkspace, VisMoreTools},
	{ToolWhiteboard, VisMoreTools},
	{ToolCustomCapture, VisMoreTools},
	{ToolCaptureCopy, VisMoreTools},
	{ToolSilentOCR, VisMoreTools},
	{ToolRestorePin, VisMoreTools},
	{ToolInputTranslate, VisMoreTools},
	{ToolClipboard, VisMoreTools},
	{ToolLauncher, VisMoreTools},
	{ToolFileSearch, VisMoreTools},
	{ToolViewer, VisMoreTools},
	{ToolCompress, VisMoreTools},
}

// DefaultButtons returns every tool in its default order and place.
func DefaultButtons() []ToolButton { return slices.Clone(defaultTools) }

// ToolLabel returns the localized name of a floating ball tool ("" for an unknown ID).
func ToolLabel(id string) string {
	switch id {
	case ToolCapture:
		return i18n.Tr("区域截图")
	case ToolPin:
		return i18n.Tr("贴图剪贴板")
	case ToolLongShot:
		return i18n.Tr("滚动长截图")
	case ToolRecord:
		return i18n.Tr("区域录屏 / GIF")
	case ToolOCR:
		return i18n.Tr("屏幕文字识别")
	case ToolTranslate:
		return i18n.Tr("截图翻译")
	case ToolStitch:
		return i18n.Tr("拼图工作台")
	case ToolWorkspace:
		return i18n.Tr("打开主工作台")
	case ToolWhiteboard:
		return i18n.Tr("演示白板")
	case ToolCustomCapture:
		return i18n.Tr("自定义 / 延时截图")
	case ToolCaptureCopy:
		return i18n.Tr("截图并复制")
	case ToolSilentOCR:
		return i18n.Current().ActionSilentOCR
	case ToolRestorePin:
		return i18n.Tr("恢复贴图")
	case ToolInputTranslate:
		return i18n.Current().ActionInputTranslate
	case ToolClipboard:
		return i18n.Current().ActionClipboardHistory
	case ToolLauncher:
		return i18n.Tr("快捷启动器")
	case ToolFileSearch:
		return i18n.Tr("本地文件搜索")
	case ToolViewer:
		return i18n.Tr("打开看图器")
	case ToolCompress:
		return i18n.Tr("图片压缩")
	}
	return ""
}

// NormalizeButtons returns a complete tool list: unknown and repeated IDs dropped, missing
// tools appended in their default place, and wheel tools past MaxWheelTools moved to More.
// An empty list yields the defaults.
func NormalizeButtons(in []ToolButton) []ToolButton {
	if len(in) == 0 {
		return DefaultButtons()
	}
	out := make([]ToolButton, 0, len(defaultTools))
	seen := make(map[string]bool, len(defaultTools))
	wheel := 0
	add := func(b ToolButton) {
		if ToolLabel(b.ID) == "" || seen[b.ID] {
			return
		}
		seen[b.ID] = true
		if b.Visibility < VisWheel || b.Visibility > VisHidden {
			b.Visibility = VisMoreTools
		}
		if b.Visibility == VisWheel {
			if wheel == MaxWheelTools {
				b.Visibility = VisMoreTools
			} else {
				wheel++
			}
		}
		out = append(out, b)
	}
	for _, b := range in {
		add(b)
	}
	for _, b := range defaultTools {
		add(b)
	}
	return out
}

// Config controls all Floating Ball behaviors.
type Config struct {
	Enabled           bool     `json:"enabled"`
	X                 int      `json:"x"`
	Y                 int      `json:"y"`
	IdleOpacity       float64  `json:"idle_opacity"` // 1.0, 0.8, 0.6 (default), 0.5, 0.2
	IdleDelaySec      int      `json:"idle_delay_sec"`
	EdgeTuck          bool     `json:"edge_tuck"`
	HideInFullscreen  bool     `json:"hide_in_fullscreen"`  // Win default true
	HideDuringCapture bool     `json:"hide_during_capture"` // Default true
	IgnoreProcesses   []string `json:"ignore_processes"`    // Wildcard `*` process patterns
	HideUntilDate     string   `json:"hide_until_date"`     // YYYY-MM-DD ("今日不再显示", auto-restores next day!)
	PermanentlyClosed bool     `json:"permanently_closed"`
	DropAction        string   `json:"drop_action,omitempty"` // "pin" (default), "editor", "stitch", "compress"
	// CenterAction is the tool a click on the ball runs. Without one (CenterNone, the default)
	// the click opens the wheel, as resting on the ball does.
	CenterAction string       `json:"center_action,omitempty"`
	Buttons      []ToolButton `json:"buttons"`
}

// CenterNone is the CenterAction of a ball without a quick action of its own.
const CenterNone = ""

// QuickAction returns the tool a click on the ball runs, or CenterNone when it has none.
func (c Config) QuickAction() string {
	if a := strings.TrimSpace(c.CenterAction); ToolLabel(a) != "" {
		return a
	}
	return CenterNone
}

// CenterChoices lists what the ball's click can be set to: CenterNone, then every tool.
func CenterChoices() []string {
	out := []string{CenterNone}
	for _, b := range defaultTools {
		out = append(out, b.ID)
	}
	return out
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
		X:                 -1,    // Auto right-edge dock
		Y:                 260,
		IdleOpacity:       0.60,
		IdleDelaySec:      3,
		EdgeTuck:          true,
		HideInFullscreen:  true,
		HideDuringCapture: true,
		Buttons:           DefaultButtons(),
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

// VisibleButtons returns the tool IDs on the wheel and in the More menu, in order.
func (c Config) VisibleButtons() (wheel, more []string) {
	for _, b := range NormalizeButtons(c.Buttons) {
		switch b.Visibility {
		case VisWheel:
			wheel = append(wheel, b.ID)
		case VisMoreTools:
			more = append(more, b.ID)
		}
	}
	return wheel, more
}

// MoveButton puts tool id at visibility vis, before the tool at index before among the tools
// with that visibility (at their end when out of range), and returns the new list. A move onto
// a wheel already holding MaxWheelTools other tools returns the list as it was and false.
func MoveButton(buttons []ToolButton, id string, vis ButtonVisibility, before int) ([]ToolButton, bool) {
	i := slices.IndexFunc(buttons, func(b ToolButton) bool { return b.ID == id })
	if i < 0 {
		return buttons, false
	}
	out := slices.Delete(slices.Clone(buttons), i, i+1)
	if vis == VisWheel {
		n := 0
		for _, b := range out {
			if b.Visibility == VisWheel {
				n++
			}
		}
		if n >= MaxWheelTools {
			return buttons, false
		}
	}
	at := len(out)
	n := 0
	for j, b := range out {
		if b.Visibility != vis {
			continue
		}
		if n == before {
			at = j
			break
		}
		n++
	}
	return slices.Insert(out, at, ToolButton{ID: id, Visibility: vis}), true
}

// ButtonIDs returns, in order, the tools of buttons with visibility vis.
func ButtonIDs(buttons []ToolButton, vis ButtonVisibility) []string {
	var out []string
	for _, b := range buttons {
		if b.Visibility == vis {
			out = append(out, b.ID)
		}
	}
	return out
}
