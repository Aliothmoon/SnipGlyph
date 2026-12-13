package script

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/dop251/goja"

	"SnipGlyph/internal/shellexec"
)

// Rect is a plain pixel rectangle passed between JS scripts and SnipGlyph host actions.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// SpecialRect constants matching standard `SnipConst.*`.
const (
	SpRectScreenUnderMouse = 1
	SpRectAllScreen        = 2
	SpRectWindowUnderMouse = 3
	SpRectActiveWindow     = 4
	SpRectLastShotRect     = 5
)

// ShotAction names matching all 18 `ShotAction.*` actions.
const (
	ActionEdit             = "Edit"
	ActionCopy             = "Copy"
	ActionPin              = "Pin"
	ActionSave             = "Save"
	ActionQuickSave        = "QuickSave"
	ActionCopyOcrText      = "CopyOcrText"
	ActionTranslate        = "Translate"
	ActionOcrTable         = "OcrTable"
	ActionOcrDocument      = "OcrDocument"
	ActionLatexRecognition = "LatexRecognition"
	ActionLongShot         = "LongShot"
	ActionGifShot          = "GifShot"
	ActionWinRoi           = "WinRoi"
	ActionPrint            = "Print"
	ActionCopyQRCodeText   = "CopyQRCodeText"
	ActionAirDrop          = "AirDrop"
	ActionImageEdit        = "ImageEdit"
	ActionClose            = "Close"
)

// Host defines all native operations invoked by the embedded `snipglyph.*` JS API.
type Host interface {
	CursorPos() (int, int)
	GetSpecialRect(kind int) Rect
	ScreenShot(action string)
	ScreenShotWithRect(r Rect, action string)
	DirectScreenShot(r Rect, action string)
	SetScreenShotRect(r Rect)
	SwitchScreenshotMode(mode string)
	DelayScreenShot(delayMs int, action string)
	LongScreenShot(r Rect)
	GifScreenShot(r Rect)
	GifShotPause()
	PinFromClipboard()
	PinFromFiles(paths []string)
	PinSelectedFile()
	OpenImageViewer(paths []string)
	RestoreLastClosedPin()
	CloseAllPin()
	DestroyAllPin()
	HideOrShowAllPin()
	HideOrShowPinsExceptSelected()
	SwitchPinGroup(nameOrIdx string)
	TrigMousePenetration()
	SetAllPinToRoiMode(on bool)
	SaveAllPinImageTo(dir string) int
	TranslateClipboard()
	DisableShortcuts(off bool)
	MoveCursorBy(dx, dy int)
	ToggleWindowTopmostUnderMouse() bool
	Quit()
}

// Engine hosts a persistent goja JavaScript runtime pre-populated with complete
// `SnipConst`, `ShotAction`, and `snipglyph.*` APIs (zero CGo, thread-safe serialized execution).
type Engine struct {
	mu   sync.Mutex
	vm   *goja.Runtime
	host Host
	logs []string
}

// NewEngine creates and initializes a persistent JS scripting Engine bound to `host`.
func NewEngine(host Host) *Engine {
	e := &Engine{
		vm:   goja.New(),
		host: host,
	}
	e.installGlobals()
	return e
}

// ExecInline evaluates an inline JavaScript snippet (`snipglyph.exe -r "<js>"`).
func (e *Engine) ExecInline(code string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	val, err := e.vm.RunString(code)
	if err != nil {
		return "", err
	}
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return "", nil
	}
	return val.String(), nil
}

// ExecFile reads and evaluates a `.js` file (`snipglyph.exe -f "<path>"`).
func (e *Engine) ExecFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return e.ExecInline(string(raw))
}

// Logs returns lines emitted via `console.log(...)` inside scripts.
func (e *Engine) Logs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.logs...)
}

func (e *Engine) parseRect(v goja.Value) Rect {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return Rect{}
	}
	obj := v.ToObject(e.vm)
	if obj == nil {
		return Rect{}
	}
	getInt := func(k string) int {
		fv := obj.Get(k)
		if fv == nil || goja.IsUndefined(fv) || goja.IsNull(fv) {
			return 0
		}
		return int(fv.ToInteger())
	}
	return Rect{
		X: getInt("x"),
		Y: getInt("y"),
		W: getInt("w"),
		H: getInt("h"),
	}
}

func (e *Engine) rectToJS(r Rect) map[string]int {
	return map[string]int{"x": r.X, "y": r.Y, "w": r.W, "h": r.H}
}

func (e *Engine) installGlobals() {
	vm := e.vm

	// Console logger
	_ = vm.Set("console", map[string]any{
		"log": func(call goja.FunctionCall) goja.Value {
			var parts []byte
			for i, a := range call.Arguments {
				if i > 0 {
					parts = append(parts, ' ')
				}
				parts = append(parts, a.String()...)
			}
			e.logs = append(e.logs, string(parts))
			return goja.Undefined()
		},
	})

	// SnipConst (5 special regions)
	_ = vm.Set("SnipConst", map[string]int{
		"SpRectScreenUnderMouse": SpRectScreenUnderMouse,
		"SpRectAllScreen":        SpRectAllScreen,
		"SpRectWindowUnderMouse": SpRectWindowUnderMouse,
		"SpRectActiveWindow":     SpRectActiveWindow,
		"SpRectLastShotRect":     SpRectLastShotRect,
	})

	// ShotAction (all 18 actions)
	_ = vm.Set("ShotAction", map[string]string{
		"Edit":             ActionEdit,
		"Copy":             ActionCopy,
		"Pin":              ActionPin,
		"Save":             ActionSave,
		"QuickSave":        ActionQuickSave,
		"CopyOcrText":      ActionCopyOcrText,
		"Translate":        ActionTranslate,
		"OcrTable":         ActionOcrTable,
		"OcrDocument":      ActionOcrDocument,
		"LatexRecognition": ActionLatexRecognition,
		"LongShot":         ActionLongShot,
		"GifShot":          ActionGifShot,
		"WinRoi":           ActionWinRoi,
		"Print":            ActionPrint,
		"CopyQRCodeText":   ActionCopyQRCodeText,
		"AirDrop":          ActionAirDrop,
		"ImageEdit":        ActionImageEdit,
		"Close":            ActionClose,
	})

	strArg := func(call goja.FunctionCall, idx int, def string) string {
		if idx >= len(call.Arguments) || goja.IsUndefined(call.Arguments[idx]) || goja.IsNull(call.Arguments[idx]) {
			return def
		}
		return call.Arguments[idx].String()
	}
	intArg := func(call goja.FunctionCall, idx int, def int) int {
		if idx >= len(call.Arguments) || goja.IsUndefined(call.Arguments[idx]) || goja.IsNull(call.Arguments[idx]) {
			return def
		}
		return int(call.Arguments[idx].ToInteger())
	}
	boolArg := func(call goja.FunctionCall, idx int, def bool) bool {
		if idx >= len(call.Arguments) || goja.IsUndefined(call.Arguments[idx]) || goja.IsNull(call.Arguments[idx]) {
			return def
		}
		return call.Arguments[idx].ToBoolean()
	}

	// Complete snipglyph.* namespace (~36 methods!)
	api := map[string]any{
		// Region constructors
		"genRect": func(x, y, w, h int) map[string]int {
			return e.rectToJS(Rect{X: x, Y: y, W: w, H: h})
		},
		"genRectUnderCursor": func(w, h int) map[string]int {
			cx, cy := 0, 0
			if e.host != nil {
				cx, cy = e.host.CursorPos()
			}
			return e.rectToJS(Rect{X: cx - w/2, Y: cy - h/2, W: w, H: h})
		},
		"getSpRect": func(kind int) map[string]int {
			if e.host == nil {
				return e.rectToJS(Rect{})
			}
			return e.rectToJS(e.host.GetSpecialRect(kind))
		},

		// Interactive & direct capture
		"screenShot": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.ScreenShot(strArg(call, 0, ActionEdit))
			}
			return goja.Undefined()
		},
		"screenShotWithRect": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.ScreenShotWithRect(e.parseRect(call.Argument(0)), strArg(call, 1, ActionEdit))
			}
			return goja.Undefined()
		},
		"screenShotAndCopy": func() {
			if e.host != nil {
				e.host.ScreenShot(ActionCopy)
			}
		},
		"screenShotAndPin": func() {
			if e.host != nil {
				e.host.ScreenShot(ActionPin)
			}
		},
		"directScreenShot": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.DirectScreenShot(e.parseRect(call.Argument(0)), strArg(call, 1, ActionCopy))
			}
			return goja.Undefined()
		},
		"directScreenShotToPin": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.DirectScreenShot(e.parseRect(call.Argument(0)), ActionPin)
			}
			return goja.Undefined()
		},
		"setScreenShotRect": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.SetScreenShotRect(e.parseRect(call.Argument(0)))
			}
			return goja.Undefined()
		},
		"setScreenShotRectSize": func(w, h int) {
			if e.host != nil {
				r := e.host.GetSpecialRect(SpRectLastShotRect)
				r.W, r.H = w, h
				e.host.SetScreenShotRect(r)
			}
		},
		"switchScreenshotMode": func(mode string) {
			if e.host != nil {
				e.host.SwitchScreenshotMode(mode)
			}
		},

		// Delayed, LongShot, Screen Recording
		"delayScreenShot": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.DelayScreenShot(intArg(call, 0, 3000), strArg(call, 1, ActionEdit))
			}
			return goja.Undefined()
		},
		"delayScreenShotSec": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.DelayScreenShot(intArg(call, 0, 3)*1000, strArg(call, 1, ActionEdit))
			}
			return goja.Undefined()
		},
		"longScreenShot": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.LongScreenShot(e.parseRect(call.Argument(0)))
			}
			return goja.Undefined()
		},
		"gifScreenShot": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.GifScreenShot(e.parseRect(call.Argument(0)))
			}
			return goja.Undefined()
		},
		"gifShotPause": func() {
			if e.host != nil {
				e.host.GifShotPause()
			}
		},

		// Pin batch management (including exact camelCase & typo compat alias!)
		"pinFromClipBoard": func() {
			if e.host != nil {
				e.host.PinFromClipboard()
			}
		},
		"pinFromClipboard": func() {
			if e.host != nil {
				e.host.PinFromClipboard()
			}
		},
		"pinFromFiles": func(call goja.FunctionCall) goja.Value {
			if e.host == nil || len(call.Arguments) == 0 {
				return goja.Undefined()
			}
			var paths []string
			if exported := call.Argument(0).Export(); exported != nil {
				switch v := exported.(type) {
				case []any:
					for _, x := range v {
						paths = append(paths, fmt.Sprint(x))
					}
				case string:
					paths = append(paths, v)
				}
			}
			e.host.PinFromFiles(paths)
			return goja.Undefined()
		},
		"pinFromSelectedFile": func() {
			if e.host != nil {
				e.host.PinSelectedFile()
			}
		},
		"openViewer": func(call goja.FunctionCall) goja.Value {
			if e.host == nil || len(call.Arguments) == 0 {
				return goja.Undefined()
			}
			var paths []string
			if exported := call.Argument(0).Export(); exported != nil {
				switch v := exported.(type) {
				case []any:
					for _, x := range v {
						paths = append(paths, fmt.Sprint(x))
					}
				case string:
					paths = append(paths, v)
				}
			}
			e.host.OpenImageViewer(paths)
			return goja.Undefined()
		},
		"restoreLastClosedPin": func() {
			if e.host != nil {
				e.host.RestoreLastClosedPin()
			}
		},
		"closeAllPin": func() {
			if e.host != nil {
				e.host.CloseAllPin()
			}
		},
		"destroyAllPin": func() {
			if e.host != nil {
				e.host.DestroyAllPin()
			}
		},
		"hideOrShowAllPin": func() {
			if e.host != nil {
				e.host.HideOrShowAllPin()
			}
		},
		"hideOrShowPinsExceptSelected": func() {
			if e.host != nil {
				e.host.HideOrShowPinsExceptSelected()
			}
		},
		"switchPinGroup": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.SwitchPinGroup(strArg(call, 0, ""))
			}
			return goja.Undefined()
		},
		"trigMousePenetration": func() {
			if e.host != nil {
				e.host.TrigMousePenetration()
			}
		},
		"setAllPinToRoiMode": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.SetAllPinToRoiMode(boolArg(call, 0, true))
			}
			return goja.Undefined()
		},
		"saveAllPinImageTo": func(dir string) int {
			if e.host == nil {
				return 0
			}
			return e.host.SaveAllPinImageTo(dir)
		},

		// System & utility helpers
		"translateClipboard": func() {
			if e.host != nil {
				e.host.TranslateClipboard()
			}
		},
		"disableShortcuts": func(call goja.FunctionCall) goja.Value {
			if e.host != nil {
				e.host.DisableShortcuts(boolArg(call, 0, true))
			}
			return goja.Undefined()
		},
		"moveCursorBy": func(dx, dy int) {
			if e.host != nil {
				e.host.MoveCursorBy(dx, dy)
			}
		},
		"toggleWindowTopmostUnderMouse": func() bool {
			if e.host == nil {
				return false
			}
			return e.host.ToggleWindowTopmostUnderMouse()
		},
		"runSystem": func(cmd string) {
			// Explorer starts it: not in SnipGlyph's process tree, with the current environment.
			// It still runs in SnipGlyph's working directory, as before, not explorer's.
			wd, _ := os.Getwd()
			shellexec.Start("cmd.exe", "/c "+cmd, wd)
		},
		"runSystemSync": func(cmd string) map[string]any {
			// Its output is read, so it stays a child; it still gets the current environment.
			shellexec.RefreshEnv()
			c := exec.Command("cmd", "/c", cmd)
			var out bytes.Buffer
			c.Stdout = &out
			c.Stderr = &out
			err := c.Run()
			code := 0
			if err != nil {
				code = 1
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
			}
			return map[string]any{"exitCode": code, "output": out.String()}
		},
		"quit": func() {
			if e.host != nil {
				e.host.Quit()
			}
		},
	}

	_ = vm.Set("snipglyph", api)
}
