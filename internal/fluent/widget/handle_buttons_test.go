//go:build windows

package widget

import (
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestHandleButtonsShowsHoveredButtonsTooltip(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	now := time.Now()
	clicks := 0
	undo := &Button{Kind: ButtonIcon, Tooltip: "撤销", Shortcut: "Ctrl+Z", Bounds: gfx.Rect{X: 0, Y: 0, W: 30, H: 30}, OnClick: func() { clicks++ }}
	redo := &Button{Kind: ButtonIcon, Tooltip: "重做", Disabled: true, Bounds: gfx.Rect{X: 40, Y: 0, W: 30, H: 30}, OnClick: func() { clicks++ }}
	btns := []*Button{undo, redo}
	var tip Tooltip

	move := func(x float32) (bool, string) {
		return HandleButtons(nil, host.Event{Kind: host.EventMouseMove, X: x, Y: 15}, th, btns, &tip, now)
	}

	// The hovered button consumes the move; its tooltip must still be aimed at.
	consumed, hover := move(15)
	if !consumed || hover != "撤销" || tip.Text() != "撤销" || tip.shortcut != "Ctrl+Z" {
		t.Fatalf("over enabled button: consumed=%v hover=%q tip=%q/%q", consumed, hover, tip.Text(), tip.shortcut)
	}

	// A disabled button names itself too, without taking the event.
	consumed, hover = move(55)
	if consumed || hover != "重做" || tip.Text() != "重做" {
		t.Fatalf("over disabled button: consumed=%v hover=%q tip=%q", consumed, hover, tip.Text())
	}
	down := host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 55, Y: 15}
	up := host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: 55, Y: 15}
	HandleButtons(nil, down, th, btns, &tip, now)
	HandleButtons(nil, up, th, btns, &tip, now)
	if clicks != 0 {
		t.Fatalf("disabled button was clicked")
	}

	// Off every button the tooltip goes away.
	if consumed, hover = move(200); consumed || hover != "" || tip.Text() != "" {
		t.Fatalf("off buttons: consumed=%v hover=%q tip=%q", consumed, hover, tip.Text())
	}

	// Clicking a button dismisses its tooltip.
	move(15)
	if consumed, _ = HandleButtons(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 15, Y: 15}, th, btns, &tip, now); !consumed || tip.Text() != "" {
		t.Fatalf("click: consumed=%v tip=%q", consumed, tip.Text())
	}
}
