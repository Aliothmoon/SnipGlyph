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
	dlg.layout(gfx.Rect{W: 800, H: 600}, th)
	dlg.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: 0x09, Mods: host.Modifiers{Shift: true}}, th) // to the confirm button
	dlg.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: 0x0D}, th)
	if !confirmed {
		t.Fatal("Enter on the focused confirm button should confirm the dialog")
	}
	_, _, _, _ = dlg.presence.Sample(time.Now().Add(time.Second))
}

func TestSliderSegmentedAndProgressBar(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())

	sl := NewSlider(0, 100, 5, 50)
	sl.Bounds = gfx.Rect{X: 0, Y: 0, W: 218, H: 24} // track: 9..209 (200 DIP wide)
	var changed, committed float32
	sl.OnChange = func(v float32) { changed = v }
	sl.OnCommit = func(v float32) { committed = v }

	sl.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 159, Y: 12}, th) // 75%
	sl.HandleEvent(nil, host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: 159, Y: 12}, th)
	if sl.Value != 75 || changed != 75 || committed != 75 {
		t.Fatalf("slider click = (val=%v, ch=%v, cm=%v), want 75", sl.Value, changed, committed)
	}
	sl.HandleEvent(nil, host.Event{Kind: host.EventMouseWheel, WheelDelta: 120, X: 100, Y: 12}, th)
	if sl.Value != 80 {
		t.Fatalf("slider wheel = %v, want 80", sl.Value)
	}

	seg := NewSegmentedControl([]string{"对比", "结果", "原图"}, 0)
	seg.Bounds = gfx.Rect{X: 0, Y: 0, W: 186, H: 28}
	gotIdx := -1
	seg.OnChange = func(i int) { gotIdx = i }
	seg.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 150, Y: 14}, th)
	if seg.Selected != 2 || gotIdx != 2 {
		t.Fatalf("segmented click = (%d, %d), want (2, 2)", seg.Selected, gotIdx)
	}

	pb := NewProgressBar()
	pb.Bounds = gfx.Rect{X: 0, Y: 0, W: 200, H: 8}
	pb.Progress = 0.5
	if pb.Indeterminate {
		t.Fatal("expected determinate by default")
	}
}

// A Choices control lays its items out as separate option buttons across its bounds; a
// click in the gap between two buttons picks neither.
func TestSegmentedChoicesLayoutAndHits(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	seg := NewSegmentedControl([]string{"加后缀", "输出目录", "安全覆盖"}, 0)
	seg.Choices = true
	seg.Bounds = gfx.Rect{X: 10, Y: 0, W: 308, H: 28} // 3 × 100 + 2 × 4 gap
	first, last := seg.itemRect(0), seg.itemRect(2)
	if first.X != 10 || first.W != 100 || last.Right() != seg.Bounds.Right() {
		t.Fatalf("buttons at %+v .. %+v, want 100 wide from 10 to the right edge", first, last)
	}
	gotIdx := -1
	seg.OnChange = func(i int) { gotIdx = i }
	seg.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 112, Y: 14}, th)
	if seg.Selected != 0 || gotIdx != -1 {
		t.Fatalf("click in the gap selected %d (OnChange %d), want nothing", seg.Selected, gotIdx)
	}
	seg.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 260, Y: 14}, th)
	if seg.Selected != 2 || gotIdx != 2 {
		t.Fatalf("click on the third button = (%d, %d), want (2, 2)", seg.Selected, gotIdx)
	}
}
