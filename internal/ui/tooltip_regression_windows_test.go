//go:build windows

package ui

import (
	"testing"
	"time"

	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestWorkspaceTooltipDisabledAndSettingsEyeNoLeak(t *testing.T) {
	ws := &Workspace{}
	now := time.Now()
	th := theme.Current()

	// 1. Disabled icon-only button (e.g. Translate clearSrc) still names itself on hover.
	bt := widget.Button{
		Tooltip:  "清空",
		Disabled: true,
		Bounds:   gfx.Rect{X: 100, Y: 50, W: 28, H: 28},
	}
	evOn := host.Event{Kind: host.EventMouseMove, X: 114, Y: 64}
	ws.tooltip.BeginMove()
	ws.buttonTip(&bt, evOn, now)
	ws.tooltip.EndMove()
	if got := ws.tooltip.Text(); got != "清空" {
		t.Fatalf("disabled button tooltip = %q, want %q", got, "清空")
	}

	// Moving away must clear it.
	evOff := host.Event{Kind: host.EventMouseMove, X: 10, Y: 10}
	ws.tooltip.BeginMove()
	ws.buttonTip(&bt, evOff, now)
	ws.tooltip.EndMove()
	if got := ws.tooltip.Text(); got != "" {
		t.Fatalf("expected tooltip cleared off-button, got %q", got)
	}

	// 2. Moving from a lower settings row's password eye directly onto an upper row's button
	// must clear eyeHot and never leak the password-eye tooltip.
	upperBt := &widget.Button{Tooltip: "测试连接", Bounds: gfx.Rect{X: 20, Y: 20, W: 80, H: 28}}
	pwEd := text.New(text.Config{Password: true, PasswordEye: true})
	defer pwEd.Close()
	pwEd.SetBounds(gfx.Rect{X: 20, Y: 80, W: 200, H: 30})
	pwEd.SetText("secret")

	rows := []settingRow{
		{btns: []*widget.Button{upperBt}},
		{ed: pwEd},
	}

	// Hover the password eye on the right end of pwEd.
	eyeX, eyeY := float32(205), float32(95)
	evEye := host.Event{Kind: host.EventMouseMove, X: eyeX, Y: eyeY}
	handleSettingRows(rows, nil, evEye, th)
	if tip, r, ok := pwEd.TrailingTip(); !ok || tip == "" || !r.Contains(eyeX, eyeY) {
		t.Fatalf("expected password eye active at (%.0f,%.0f), got ok=%v tip=%q r=%+v", eyeX, eyeY, ok, tip, r)
	}

	// Jump straight to upperBt on row 0 (upperBt consumes the move).
	evUpper := host.Event{Kind: host.EventMouseMove, X: 50, Y: 34}
	ws.tooltip.BeginMove()
	handleSettingRows(rows, nil, evUpper, th)
	for i := range rows {
		for _, b := range rows[i].btns {
			ws.buttonTip(b, evUpper, now)
		}
		if rows[i].ed != nil {
			ws.editorTip(rows[i].ed, evUpper, now)
		}
	}
	ws.tooltip.EndMove()

	if got := ws.tooltip.Text(); got != "测试连接" {
		t.Fatalf("upper button tooltip overwritten/leaked: got %q, want %q", got, "测试连接")
	}
	if _, _, stillHot := pwEd.TrailingTip(); stillHot {
		t.Fatal("lower password editor retained stale eyeHot after moving to upper row")
	}
}
