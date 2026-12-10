//go:build windows

package export

import (
	"testing"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestBatchViewCloseDrawerClearsTooltip(t *testing.T) {
	v := NewBatchView(BatchViewOptions{}, nil)
	defer v.Release()

	// Open compare drawer and hover + click btnCloseDraw.
	v.drawerOpen = true
	v.btnCloseDraw.Bounds = gfx.Rect{X: 300, Y: 200, W: 24, H: 24}
	v.btnPickOut.Bounds = gfx.Rect{X: 40, Y: 40, W: 100, H: 28}
	v.btnPickOut.Tooltip = "选择输出目录"
	th := theme.Current()

	v.btnCloseDraw.HandleEvent(nil, host.Event{Kind: host.EventMouseMove, X: 312, Y: 212}, th)
	if tip, _, ok := v.HoveredTip(312, 212); !ok || tip == "" {
		t.Fatalf("expected close-drawer tooltip while hovered, got ok=%v tip=%q", ok, tip)
	}

	// Clicking close-drawer hides it and must never leave a phantom tooltip at (0,0) or shadow other buttons.
	v.btnCloseDraw.OnClick()
	if v.drawerOpen {
		t.Fatal("expected drawer closed after clicking btnCloseDraw")
	}
	if tip, r, ok := v.HoveredTip(0, 0); ok {
		t.Fatalf("phantom tooltip stuck after closing drawer: tip=%q rect=%+v", tip, r)
	}
	if tip, r, ok := v.HoveredTip(312, 212); ok {
		t.Fatalf("closed drawer button still reported tooltip: tip=%q rect=%+v", tip, r)
	}
	if tip, _, ok := v.HoveredTip(80, 54); !ok || tip != v.btnPickOut.Tooltip {
		t.Fatalf("expected visible button tooltip after drawer close, got ok=%v tip=%q want=%q", ok, tip, v.btnPickOut.Tooltip)
	}
}
