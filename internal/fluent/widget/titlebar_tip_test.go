//go:build windows

package widget

import (
	"testing"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestTitleBarButtonsNameThemselves(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	tb := NewTitleBar("t", icons.None)
	tb.ShowMin, tb.ShowMax = true, true
	var tip Tooltip
	tb.Tip = &tip
	center := func(r gfx.Rect) (float32, float32) { return r.X + r.W/2, r.Y + r.H/2 }
	move := func(r gfx.Rect) {
		x, y := center(r)
		tb.HandleEvent(nil, host.Event{Kind: host.EventMouseMove, X: x, Y: y}, th)
	}

	tb.Layout(400, false)
	for _, c := range []struct {
		b    *Button
		want string
	}{{&tb.closeBtn, "关闭"}, {&tb.maxBtn, "最大化"}, {&tb.minBtn, "最小化"}} {
		move(c.b.Bounds)
		if tip.Text() != c.want {
			t.Fatalf("over %v: tooltip %q, want %q", c.b.Icon, tip.Text(), c.want)
		}
	}

	tb.Layout(400, true)
	move(tb.maxBtn.Bounds)
	if tip.Text() != "还原" {
		t.Fatalf("maximized: tooltip %q, want 还原", tip.Text())
	}

	tb.HandleEvent(nil, host.Event{Kind: host.EventMouseMove, X: 20, Y: 20}, th)
	if tip.Text() != "" {
		t.Fatalf("off the buttons the tooltip stayed: %q", tip.Text())
	}
}

// A clicked title-bar button stays unnamed while the pointer stays on it, as with Windows'
// own tooltips: clicking close and stirring the pointer as the window fades out must not
// bring the tooltip back.
func TestTitleBarTipStaysDownOnAClickedButton(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	tb := NewTitleBar("t", icons.None)
	tb.ShowMin, tb.ShowMax = true, true
	var tip Tooltip
	tb.Tip = &tip
	tb.OnClose = func() {}
	tb.Layout(480, false)
	mid := func(r gfx.Rect) (float32, float32) { return r.X + r.W/2, r.Y + r.H/2 }
	send := func(kind host.EventKind, x, y float32) {
		tb.HandleEvent(nil, host.Event{Kind: kind, Button: host.ButtonLeft, X: x, Y: y}, th)
	}
	want := func(step, name string) {
		t.Helper()
		if got := tip.Text(); got != name {
			t.Fatalf("%s: tooltip %q, want %q", step, got, name)
		}
	}
	cx, cy := mid(tb.closeBtn.Bounds)
	mx, my := mid(tb.maxBtn.Bounds)

	send(host.EventMouseMove, cx, cy)
	want("hover close", tb.closeBtn.Tooltip)
	send(host.EventMouseDown, cx, cy)
	want("press close", "")
	send(host.EventMouseMove, cx+1, cy)
	want("stir while pressed", "")
	send(host.EventMouseUp, cx+1, cy)
	send(host.EventMouseMove, cx+2, cy)
	want("stir after the click", "")

	send(host.EventMouseMove, mx, my)
	want("move on to maximize", tb.maxBtn.Tooltip)
	send(host.EventMouseMove, cx, cy)
	want("back on close", tb.closeBtn.Tooltip)

	send(host.EventMouseDown, cx, cy)
	send(host.EventMouseLeave, 0, 0)
	send(host.EventMouseMove, cx, cy)
	want("back on close after leaving the window", tb.closeBtn.Tooltip)
}
