//go:build windows

package text

import (
	"testing"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestEditorTrailingButtonsNameThemselves(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	move := func(ed *Editor, x float32) {
		ed.HandleEvent(nil, host.Event{Kind: host.EventMouseMove, X: x, Y: 16}, th)
	}
	btnX := func(ed *Editor) float32 { r := ed.trailingBtnRect(); return r.X + r.W/2 }

	clear := New(Config{ClearButton: true})
	defer clear.Close()
	clear.SetBounds(gfx.Rect{W: 200, H: 32})
	clear.SetText("abc")
	move(clear, btnX(clear))
	if tip, _, ok := clear.TrailingTip(); !ok || tip != "清除" {
		t.Fatalf("over clear button: tip=%q ok=%v", tip, ok)
	}
	move(clear, 20)
	if _, _, ok := clear.TrailingTip(); ok {
		t.Fatalf("tooltip left on after moving into the text")
	}
	move(clear, btnX(clear))
	clear.SetText("")
	if _, _, ok := clear.TrailingTip(); ok {
		t.Fatalf("an empty box has no clear button to name")
	}

	pwd := New(Config{Password: true, PasswordEye: true})
	defer pwd.Close()
	pwd.SetBounds(gfx.Rect{W: 200, H: 32})
	move(pwd, btnX(pwd))
	if tip, _, ok := pwd.TrailingTip(); !ok || tip != "显示密码" {
		t.Fatalf("over eye: tip=%q ok=%v", tip, ok)
	}
	pwd.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: btnX(pwd), Y: 16}, th)
	if tip, _, ok := pwd.TrailingTip(); !ok || tip != "隐藏密码" {
		t.Fatalf("over eye after reveal: tip=%q ok=%v", tip, ok)
	}
}
