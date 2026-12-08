package script

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mockHost struct {
	calls []string
}

func (m *mockHost) CursorPos() (int, int)            { return 500, 400 }
func (m *mockHost) GetSpecialRect(kind int) Rect     { return Rect{X: kind * 10, Y: 20, W: 300, H: 200} }
func (m *mockHost) ScreenShot(a string)              { m.calls = append(m.calls, "shot:"+a) }
func (m *mockHost) ScreenShotWithRect(r Rect, a string) { m.calls = append(m.calls, "shotR:"+a) }
func (m *mockHost) DirectScreenShot(r Rect, a string)   { m.calls = append(m.calls, "direct:"+a) }
func (m *mockHost) SetScreenShotRect(r Rect)            { m.calls = append(m.calls, "setRect") }
func (m *mockHost) SwitchScreenshotMode(mode string)    { m.calls = append(m.calls, "mode:"+mode) }
func (m *mockHost) DelayScreenShot(ms int, a string)    { m.calls = append(m.calls, "delay:"+a) }
func (m *mockHost) LongScreenShot(r Rect)               { m.calls = append(m.calls, "long") }
func (m *mockHost) GifScreenShot(r Rect)                { m.calls = append(m.calls, "gif") }
func (m *mockHost) GifShotPause()                       { m.calls = append(m.calls, "gifPause") }
func (m *mockHost) PinFromClipboard()                   { m.calls = append(m.calls, "pinClip") }
func (m *mockHost) PinFromFiles(p []string)             { m.calls = append(m.calls, "pinFiles:"+strings.Join(p, ",")) }
func (m *mockHost) PinSelectedFile()                    { m.calls = append(m.calls, "pinSel") }
func (m *mockHost) OpenImageViewer(p []string)          { m.calls = append(m.calls, "openViewer:"+strings.Join(p, ",")) }
func (m *mockHost) RestoreLastClosedPin()               { m.calls = append(m.calls, "restorePin") }
func (m *mockHost) CloseAllPin()                        { m.calls = append(m.calls, "closeAll") }
func (m *mockHost) DestroyAllPin()                      { m.calls = append(m.calls, "destroyAll") }
func (m *mockHost) HideOrShowAllPin()                   { m.calls = append(m.calls, "hideShowAll") }
func (m *mockHost) HideOrShowPinsExceptSelected()       { m.calls = append(m.calls, "hideOthers") }
func (m *mockHost) SwitchPinGroup(g string)             { m.calls = append(m.calls, "group:"+g) }
func (m *mockHost) TrigMousePenetration()               { m.calls = append(m.calls, "clickThrough") }
func (m *mockHost) SetAllPinToRoiMode(on bool)          { m.calls = append(m.calls, "roi") }
func (m *mockHost) SaveAllPinImageTo(dir string) int    { m.calls = append(m.calls, "saveAll:"+dir); return 3 }
func (m *mockHost) TranslateClipboard()                 { m.calls = append(m.calls, "trClip") }
func (m *mockHost) DisableShortcuts(off bool)           { m.calls = append(m.calls, "disableHK") }
func (m *mockHost) MoveCursorBy(dx, dy int)             { m.calls = append(m.calls, "moveCur") }
func (m *mockHost) ToggleWindowTopmostUnderMouse() bool { m.calls = append(m.calls, "topmost"); return true }
func (m *mockHost) Quit()                               { m.calls = append(m.calls, "quit") }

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
	_ = os.WriteFile(jsPath, []byte(`snipglyph.toggleWindowTopmostUnderMouse(); "ok"`), 0o644)
	res, err := eng.ExecFile(jsPath)
	if err != nil || res != "ok" {
		t.Fatalf("ExecFile failed: err=%v res=%q", err, res)
	}
}
