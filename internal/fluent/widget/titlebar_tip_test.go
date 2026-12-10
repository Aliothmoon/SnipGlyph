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
