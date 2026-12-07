//go:build windows

package widget

import (
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestToggleAndDropdownState(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	tog := NewToggle(false)
	tog.Bounds = gfx.Rect{X: 0, Y: 0, W: 40, H: 20}
	var got bool
	tog.OnChange = func(v bool) { got = v }

	tog.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 10, Y: 10}, th)
	tog.HandleEvent(nil, host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: 10, Y: 10}, th)
	if !tog.Checked || !got {
		t.Fatalf("toggle did not flip on click: checked=%v got=%v", tog.Checked, got)
	}

	dd := NewDropdown([]string{"自动", "浅色", "深色"}, 0)
	dd.Bounds = gfx.Rect{X: 10, Y: 10, W: 140, H: 32}
	changedTo := -1
	dd.OnChange = func(i int) { changedTo = i }
	dd.Open(th)
	if !dd.IsOpen() {
		t.Fatal("dropdown expected open")
	}
	dd.HandleOverlayEvent(nil, host.Event{Kind: host.EventKeyDown, VK: 0x28}, th, 400) // Down -> 1
	dd.HandleOverlayEvent(nil, host.Event{Kind: host.EventKeyDown, VK: 0x0D}, th, 400) // Enter
	if changedTo != 1 || dd.Selected != 1 {
		t.Fatalf("dropdown selection = (%d, %d), want (1, 1)", dd.Selected, changedTo)
	}

	dlg := NewConfirmDialog()
	confirmed := false
	dlg.Open("清空", "确认清空吗？", "清空", "取消", true, func() { confirmed = true }, th)
	if !dlg.Active() {
		t.Fatal("dialog expected active")
	}
	dlg.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: 0x0D}, th)
	if !confirmed {
		t.Fatal("Enter should confirm dialog")
	}
	_, _, _, _ = dlg.presence.Sample(time.Now().Add(time.Second))
}
