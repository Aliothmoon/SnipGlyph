package script

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mockHost struct {
	calls []string
}

func (m *mockHost) CursorPos() (int, int)               { return 500, 400 }
func (m *mockHost) GetSpecialRect(kind int) Rect        { return Rect{X: kind * 10, Y: 20, W: 300, H: 200} }
func (m *mockHost) ScreenShot(a string)                 { m.calls = append(m.calls, "shot:"+a) }
func (m *mockHost) ScreenShotWithRect(r Rect, a string) { m.calls = append(m.calls, "shotR:"+a) }
func (m *mockHost) DirectScreenShot(r Rect, a string)   { m.calls = append(m.calls, "direct:"+a) }
func (m *mockHost) SetScreenShotRect(r Rect)            { m.calls = append(m.calls, "setRect") }
func (m *mockHost) SwitchScreenshotMode(mode string)    { m.calls = append(m.calls, "mode:"+mode) }
func (m *mockHost) DelayScreenShot(ms int, a string)    { m.calls = append(m.calls, "delay:"+a) }
func (m *mockHost) LongScreenShot(r Rect)               { m.calls = append(m.calls, "long") }
func (m *mockHost) GifScreenShot(r Rect)                { m.calls = append(m.calls, "gif") }
func (m *mockHost) GifShotPause()                       { m.calls = append(m.calls, "gifPause") }
func (m *mockHost) PinFromClipboard()                   { m.calls = append(m.calls, "pinClip") }
func (m *mockHost) PinFromFiles(p []string) {
	m.calls = append(m.calls, "pinFiles:"+strings.Join(p, ","))
}
func (m *mockHost) PinSelectedFile() { m.calls = append(m.calls, "pinSel") }
func (m *mockHost) OpenImageViewer(p []string) {
	m.calls = append(m.calls, "openViewer:"+strings.Join(p, ","))
}
func (m *mockHost) RestoreLastClosedPin()         { m.calls = append(m.calls, "restorePin") }
func (m *mockHost) CloseAllPin()                  { m.calls = append(m.calls, "closeAll") }
func (m *mockHost) DestroyAllPin()                { m.calls = append(m.calls, "destroyAll") }
func (m *mockHost) HideOrShowAllPin()             { m.calls = append(m.calls, "hideShowAll") }
func (m *mockHost) HideOrShowPinsExceptSelected() { m.calls = append(m.calls, "hideOthers") }
func (m *mockHost) SwitchPinGroup(g string)       { m.calls = append(m.calls, "group:"+g) }
func (m *mockHost) TrigMousePenetration()         { m.calls = append(m.calls, "clickThrough") }
func (m *mockHost) SetAllPinToRoiMode(on bool)    { m.calls = append(m.calls, "roi") }
func (m *mockHost) SaveAllPinImageTo(dir string) int {
	m.calls = append(m.calls, "saveAll:"+dir)
	return 3
}
func (m *mockHost) TranslateClipboard()       { m.calls = append(m.calls, "trClip") }
func (m *mockHost) DisableShortcuts(off bool) { m.calls = append(m.calls, "disableHK") }
func (m *mockHost) MoveCursorBy(dx, dy int)   { m.calls = append(m.calls, "moveCur") }
func (m *mockHost) ToggleWindowTopmostUnderMouse() bool {
	m.calls = append(m.calls, "topmost")
	return true
}
func (m *mockHost) Quit() { m.calls = append(m.calls, "quit") }

func TestScriptEngineAllHostAPIs(t *testing.T) {
	mh := &mockHost{}
	eng := NewEngine(mh)

	out, err := eng.ExecInline(`
		(function() {
			var r1 = snipglyph.genRectUnderCursor(100, 80);
			if (r1.x !== 450 || r1.y !== 360) throw new Error("bad cursor rect");
			var r2 = snipglyph.getSpRect(SnipConst.SpRectActiveWindow);
			snipglyph.directScreenShot(r2, ShotAction.CopyOcrText);
			snipglyph.pinFromClipBoard();
			snipglyph.pinFromFiles(["a.png", "b.png"]);
			snipglyph.openViewer(["photo.avif"]);
			snipglyph.destroyAllPin();
			snipglyph.switchPinGroup("Work");
			var saved = snipglyph.saveAllPinImageTo("C:/tmp");
			console.log("saved=" + saved);
			return saved;
		})();
	`)
	if err != nil {
		t.Fatalf("ExecInline failed: %v", err)
	}
	if out != "3" {
		t.Fatalf("expected return '3', got %q", out)
	}
	joined := strings.Join(mh.calls, "|")
	for _, want := range []string{"direct:CopyOcrText", "pinClip", "pinFiles:a.png,b.png", "openViewer:photo.avif", "destroyAll", "group:Work", "saveAll:C:/tmp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing host call %q in %q", want, joined)
		}
	}

	// Test ExecFile
	jsPath := filepath.Join(t.TempDir(), "action.js")
	_ = os.WriteFile(jsPath, []byte("\ufeff"+`snipglyph.toggleWindowTopmostUnderMouse(); "ok"`), 0o644)
	res, err := eng.ExecFile(jsPath)
	if err != nil || res != "ok" {
		t.Fatalf("ExecFile failed: err=%v res=%q", err, res)
	}
}

// echoHost records every call with its arguments.
type echoHost struct{ calls []string }

func (h *echoHost) add(format string, args ...any) {
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
}

func (h *echoHost) CursorPos() (int, int)               { return -7, 9 }
func (h *echoHost) GetSpecialRect(kind int) Rect        { return Rect{X: kind, Y: 2, W: 3, H: 4} }
func (h *echoHost) ScreenShot(a string)                 { h.add("ScreenShot %s", a) }
func (h *echoHost) ScreenShotWithRect(r Rect, a string) { h.add("ScreenShotWithRect %v %s", r, a) }
func (h *echoHost) DirectScreenShot(r Rect, a string)   { h.add("DirectScreenShot %v %s", r, a) }
func (h *echoHost) SetScreenShotRect(r Rect)            { h.add("SetScreenShotRect %v", r) }
func (h *echoHost) SwitchScreenshotMode(mode string)    { h.add("SwitchScreenshotMode %s", mode) }
func (h *echoHost) DelayScreenShot(ms int, a string)    { h.add("DelayScreenShot %d %s", ms, a) }
func (h *echoHost) LongScreenShot(r Rect)               { h.add("LongScreenShot %v", r) }
func (h *echoHost) GifScreenShot(r Rect)                { h.add("GifScreenShot %v", r) }
func (h *echoHost) GifShotPause()                       { h.add("GifShotPause") }
func (h *echoHost) PinFromClipboard()                   { h.add("PinFromClipboard") }
func (h *echoHost) PinFromFiles(p []string)             { h.add("PinFromFiles %q", p) }
func (h *echoHost) PinSelectedFile()                    { h.add("PinSelectedFile") }
func (h *echoHost) OpenImageViewer(p []string)          { h.add("OpenImageViewer %q", p) }
func (h *echoHost) RestoreLastClosedPin()               { h.add("RestoreLastClosedPin") }
func (h *echoHost) CloseAllPin()                        { h.add("CloseAllPin") }
func (h *echoHost) DestroyAllPin()                      { h.add("DestroyAllPin") }
func (h *echoHost) HideOrShowAllPin()                   { h.add("HideOrShowAllPin") }
func (h *echoHost) HideOrShowPinsExceptSelected()       { h.add("HideOrShowPinsExceptSelected") }
func (h *echoHost) SwitchPinGroup(g string)             { h.add("SwitchPinGroup %q", g) }
func (h *echoHost) TrigMousePenetration()               { h.add("TrigMousePenetration") }
func (h *echoHost) SetAllPinToRoiMode(on bool)          { h.add("SetAllPinToRoiMode %t", on) }
func (h *echoHost) SaveAllPinImageTo(dir string) int    { h.add("SaveAllPinImageTo %s", dir); return 5 }
func (h *echoHost) TranslateClipboard()                 { h.add("TranslateClipboard") }
func (h *echoHost) DisableShortcuts(off bool)           { h.add("DisableShortcuts %t", off) }
func (h *echoHost) MoveCursorBy(dx, dy int)             { h.add("MoveCursorBy %d %d", dx, dy) }
func (h *echoHost) ToggleWindowTopmostUnderMouse() bool { h.add("ToggleTopmost"); return true }
func (h *echoHost) Quit()                               { h.add("Quit") }

func TestScriptArguments(t *testing.T) {
	for _, c := range []struct{ js, result, call string }{
		{`JSON.stringify(snipglyph.genRect(1, "2", 3.9, -4.9))`, `{"x":1,"y":2,"w":3,"h":-4}`, ""},
		{`JSON.stringify(snipglyph.genRect())`, `{"x":0,"y":0,"w":0,"h":0}`, ""},
		{`JSON.stringify(snipglyph.genRectUnderCursor(5, 4))`, `{"x":-9,"y":7,"w":5,"h":4}`, ""},
		{`JSON.stringify(snipglyph.getSpRect(SnipConst.SpRectLastShotRect))`, `{"x":5,"y":2,"w":3,"h":4}`, ""},

		{`snipglyph.screenShot()`, "", "ScreenShot Edit"},
		{`snipglyph.screenShot(ShotAction.Save)`, "", "ScreenShot Save"},
		{`snipglyph.screenShotWithRect({x: 1, y: 2, w: 3, h: 4})`, "", "ScreenShotWithRect {1 2 3 4} Edit"},
		{`snipglyph.screenShotAndCopy()`, "", "ScreenShot Copy"},
		{`snipglyph.screenShotAndPin()`, "", "ScreenShot Pin"},
		{`snipglyph.directScreenShot({x: 1})`, "", "DirectScreenShot {1 0 0 0} Copy"},
		{`snipglyph.directScreenShotToPin(null)`, "", "DirectScreenShot {0 0 0 0} Pin"},
		{`snipglyph.setScreenShotRect(snipglyph.genRect(1, 2, 3, 4))`, "", "SetScreenShotRect {1 2 3 4}"},
		{`snipglyph.setScreenShotRectSize(8, 9)`, "", "SetScreenShotRect {5 2 8 9}"},
		{`snipglyph.switchScreenshotMode("window")`, "", "SwitchScreenshotMode window"},

		{`snipglyph.delayScreenShot()`, "", "DelayScreenShot 3000 Edit"},
		{`snipglyph.delayScreenShot(500, "Pin")`, "", "DelayScreenShot 500 Pin"},
		{`snipglyph.delayScreenShotSec(2)`, "", "DelayScreenShot 2000 Edit"},
		{`snipglyph.longScreenShot()`, "", "LongScreenShot {0 0 0 0}"},
		{`snipglyph.gifScreenShot({w: 10, h: 20})`, "", "GifScreenShot {0 0 10 20}"},
		{`snipglyph.gifShotPause()`, "", "GifShotPause"},

		{`snipglyph.pinFromClipBoard()`, "", "PinFromClipboard"},
		{`snipglyph.pinFromClipboard()`, "", "PinFromClipboard"},
		{`snipglyph.pinFromFiles("C:\\图.png")`, "", `PinFromFiles ["C:\\图.png"]`},
		{`snipglyph.pinFromFiles(["a", 1])`, "", `PinFromFiles ["a" "1"]`},
		{`snipglyph.pinFromFiles()`, "", ""},
		{`snipglyph.pinFromSelectedFile()`, "", "PinSelectedFile"},
		{`snipglyph.openViewer(["a b"])`, "", `OpenImageViewer ["a b"]`},
		{`snipglyph.restoreLastClosedPin()`, "", "RestoreLastClosedPin"},
		{`snipglyph.closeAllPin()`, "", "CloseAllPin"},
		{`snipglyph.destroyAllPin()`, "", "DestroyAllPin"},
		{`snipglyph.hideOrShowAllPin()`, "", "HideOrShowAllPin"},
		{`snipglyph.hideOrShowPinsExceptSelected()`, "", "HideOrShowPinsExceptSelected"},
		{`snipglyph.switchPinGroup(2)`, "", `SwitchPinGroup "2"`},
		{`snipglyph.switchPinGroup()`, "", `SwitchPinGroup ""`},
		{`snipglyph.trigMousePenetration()`, "", "TrigMousePenetration"},
		{`snipglyph.setAllPinToRoiMode()`, "", "SetAllPinToRoiMode true"},
		{`snipglyph.setAllPinToRoiMode(0)`, "", "SetAllPinToRoiMode false"},
		{`snipglyph.saveAllPinImageTo("D:/x")`, "5", "SaveAllPinImageTo D:/x"},

		{`snipglyph.translateClipboard()`, "", "TranslateClipboard"},
		{`snipglyph.disableShortcuts()`, "", "DisableShortcuts true"},
		{`snipglyph.disableShortcuts(false)`, "", "DisableShortcuts false"},
		{`snipglyph.moveCursorBy(-3, 4)`, "", "MoveCursorBy -3 4"},
		{`snipglyph.toggleWindowTopmostUnderMouse()`, "true", "ToggleTopmost"},
		{`snipglyph.quit()`, "", "Quit"},
	} {
		h := &echoHost{}
		out, err := NewEngine(h).ExecInline(c.js)
		if err != nil || out != c.result {
			t.Errorf("%s = %q, %v; want %q", c.js, out, err, c.result)
		}
		if got := strings.Join(h.calls, "|"); got != c.call {
			t.Errorf("%s called %q; want %q", c.js, got, c.call)
		}
	}
}

func TestScriptErrorsAndState(t *testing.T) {
	eng := NewEngine(nil)
	if _, err := eng.ExecInline(`throw new Error("出错了")`); err == nil || !strings.Contains(err.Error(), "出错了") {
		t.Fatalf("err = %v", err)
	}
	if _, err := eng.ExecInline(`let = ;`); err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("err = %v", err)
	}
	if _, err := eng.ExecInline(`(function f() { f(); })()`); err == nil {
		t.Fatal("endless recursion must be reported")
	}
	if _, err := eng.ExecInline(`var kept = 41`); err != nil {
		t.Fatal(err)
	}
	if out, err := eng.ExecInline(`console.log("a", 1, null); kept + 1`); err != nil || out != "42" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if got := eng.Logs(); len(got) != 1 || got[0] != "a 1 null" {
		t.Fatalf("logs = %q", got)
	}
	if out, _ := eng.ExecInline(`typeof __host + typeof snipglyph.getSpRect(1).x`); out != "undefinednumber" {
		t.Fatalf("out = %q", out)
	}
}

func TestScriptRunSystemSync(t *testing.T) {
	out, err := NewEngine(nil).ExecInline(`const r = snipglyph.runSystemSync("echo hi& exit 3"); r.exitCode + ":" + r.output.trim()`)
	if err != nil || out != "3:hi" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

func BenchmarkEngineFirstScript(b *testing.B) {
	for b.Loop() {
		if _, err := NewEngine(nil).ExecInline(`1`); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScriptLoop(b *testing.B) {
	eng := NewEngine(nil)
	for b.Loop() {
		if _, err := eng.ExecInline(`(() => { let s = 0; for (let i = 0; i < 1e6; i++) s = (s + i * 7) % 1000003; return s; })()`); err != nil {
			b.Fatal(err)
		}
	}
}
