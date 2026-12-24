package script

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"sync"

	"SnipGlyph/internal/native"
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

// prelude defines console, SnipConst, ShotAction and snipglyph on top of hostCall.
//
//go:embed prelude.js
var prelude string

// Engine is a persistent JavaScript runtime with the SnipConst, ShotAction and snipglyph.* APIs,
// created by the first script and running one script at a time.
type Engine struct {
	mu   sync.Mutex
	js   *native.ScriptRuntime
	host Host
	logs []string
}

// NewEngine creates a scripting Engine bound to `host`.
func NewEngine(host Host) *Engine {
	return &Engine{host: host}
}

// ExecInline evaluates an inline JavaScript snippet (`snipglyph.exe -r "<js>"`).
func (e *Engine) ExecInline(code string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.js == nil {
		js, err := native.NewScriptRuntime(prelude, e.answer)
		if err != nil {
			return "", err
		}
		e.js = js
	}
	return e.js.Eval(code)
}

// ExecFile reads and evaluates a `.js` file (`snipglyph.exe -f "<path>"`).
func (e *Engine) ExecFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return e.ExecInline(string(bytes.TrimPrefix(raw, []byte("\ufeff"))))
}

// Logs returns lines emitted via `console.log(...)` inside scripts.
func (e *Engine) Logs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.logs...)
}

// hostCall is one request from prelude.js.
type hostCall struct {
	Op    string   `json:"op"`
	Text  string   `json:"text"`
	N     int      `json:"n"`
	On    bool     `json:"on"`
	Rect  Rect     `json:"rect"`
	Paths []string `json:"paths"`
}

func (e *Engine) answer(request string) (string, bool) {
	var call hostCall
	if err := json.Unmarshal([]byte(request), &call); err != nil {
		return "", false
	}
	reply := e.handle(call)
	if reply == nil {
		return "", false
	}
	raw, err := json.Marshal(reply)
	return string(raw), err == nil
}

func (e *Engine) handle(call hostCall) any {
	switch call.Op {
	case "log":
		e.logs = append(e.logs, call.Text)
		return nil
	case "runSystem":
		// Explorer starts it: not in SnipGlyph's process tree, with the current environment.
		// It still runs in SnipGlyph's working directory, as before, not explorer's.
		wd, _ := os.Getwd()
		shellexec.Start("cmd.exe", "/c "+call.Text, wd)
		return nil
	case "runSystemSync":
		return runSystemSync(call.Text)
	}
	if e.host == nil {
		return replyWithoutHost(call.Op)
	}
	return callHost(e.host, call)
}

func replyWithoutHost(op string) any {
	switch op {
	case "cursorPos", "getSpRect":
		return Rect{}
	case "saveAllPinImageTo":
		return 0
	case "toggleWindowTopmostUnderMouse":
		return false
	}
	return nil
}

func callHost(h Host, call hostCall) any {
	switch call.Op {
	case "cursorPos":
		x, y := h.CursorPos()
		return Rect{X: x, Y: y}
	case "getSpRect":
		return h.GetSpecialRect(call.N)
	case "saveAllPinImageTo":
		return h.SaveAllPinImageTo(call.Text)
	case "toggleWindowTopmostUnderMouse":
		return h.ToggleWindowTopmostUnderMouse()

	case "screenShot":
		h.ScreenShot(call.Text)
	case "screenShotWithRect":
		h.ScreenShotWithRect(call.Rect, call.Text)
	case "directScreenShot":
		h.DirectScreenShot(call.Rect, call.Text)
	case "setScreenShotRect":
		h.SetScreenShotRect(call.Rect)
	case "switchScreenshotMode":
		h.SwitchScreenshotMode(call.Text)
	case "delayScreenShot":
		h.DelayScreenShot(call.N, call.Text)
	case "longScreenShot":
		h.LongScreenShot(call.Rect)
	case "gifScreenShot":
		h.GifScreenShot(call.Rect)
	case "gifShotPause":
		h.GifShotPause()

	case "pinFromClipboard":
		h.PinFromClipboard()
	case "pinFromFiles":
		h.PinFromFiles(call.Paths)
	case "pinFromSelectedFile":
		h.PinSelectedFile()
	case "openViewer":
		h.OpenImageViewer(call.Paths)
	case "restoreLastClosedPin":
		h.RestoreLastClosedPin()
	case "closeAllPin":
		h.CloseAllPin()
	case "destroyAllPin":
		h.DestroyAllPin()
	case "hideOrShowAllPin":
		h.HideOrShowAllPin()
	case "hideOrShowPinsExceptSelected":
		h.HideOrShowPinsExceptSelected()
	case "switchPinGroup":
		h.SwitchPinGroup(call.Text)
	case "trigMousePenetration":
		h.TrigMousePenetration()
	case "setAllPinToRoiMode":
		h.SetAllPinToRoiMode(call.On)

	case "translateClipboard":
		h.TranslateClipboard()
	case "disableShortcuts":
		h.DisableShortcuts(call.On)
	case "moveCursorBy":
		h.MoveCursorBy(call.Rect.X, call.Rect.Y)
	case "quit":
		h.Quit()
	default:
		slog.Error("script: unknown host call", "op", call.Op)
	}
	return nil
}

func runSystemSync(cmd string) any {
	// Its output is read, so it stays a child; it still gets the current environment.
	shellexec.RefreshEnv()
	c := exec.Command("cmd", "/c", cmd)
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = &out
	code := 0
	if err := c.Run(); err != nil {
		code = 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	return map[string]any{"exitCode": code, "output": out.String()}
}
