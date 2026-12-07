//go:build windows

package capture

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/save"
)

// CustomDialogOptions configures the Alt+1 Custom & Delayed Screenshot window.
type CustomDialogOptions struct {
	Presets      []save.SizePreset
	LastRect     Rect
	OnStart      func(rect Rect, delaySec float64)
	OnSavePresets func(presets []save.SizePreset)
}

var delayLabels = []string{"无延迟", "0.5 秒", "1 秒", "3 秒", "5 秒", "10 秒", "30 秒", "60 秒"}
var delayValues = []float64{0, 0.5, 1, 3, 5, 10, 30, 60}

// OpenCustomDialog opens Alt+1 Custom & Delayed Screenshot Fluent 2 GPU window.
// Must be called on the UI thread (host.Do).
func OpenCustomDialog(opts CustomDialogOptions) (*host.Window, error) {
	th := theme.Current()
	presets := opts.Presets
	if len(presets) == 0 {
		presets = save.DefaultSizePresets()
	}

	presetNames := make([]string, 0, len(presets)+1)
	presetNames = append(presetNames, "自定义参数")
	for _, p := range presets {
		presetNames = append(presetNames, fmt.Sprintf("%s (%d×%d)", p.Title, p.Width, p.Height))
	}

	tb := widget.NewTitleBar("自定义截图与延时截图", icons.Camera)
	ddPreset := widget.NewDropdown(presetNames, 0)
	ddDelay := widget.NewDropdown(delayLabels, 0)
	togSize := widget.NewToggle(true)
	togPos := widget.NewToggle(false)
	togAspect := widget.NewToggle(false)

	edW := text.New(text.Config{Placeholder: "宽"})
	edH := text.New(text.Config{Placeholder: "高"})
	edX := text.New(text.Config{Placeholder: "X"})
	edY := text.New(text.Config{Placeholder: "Y"})
	edW.SetText("1080")
	edH.SetText("720")
	edX.SetText("0")
	edY.SetText("0")

	btnLast := widget.Button{Kind: widget.ButtonStandard, Text: "上次截图区域"}
	btnSwap := widget.Button{Kind: widget.ButtonStandard, Text: "交换宽高"}
	btnAddPreset := widget.Button{Kind: widget.ButtonSubtle, Text: "+ 存为预设"}
	btnCancel := widget.Button{Kind: widget.ButtonStandard, Text: "取消"}
	btnStart := widget.Button{Kind: widget.ButtonPrimary, Text: "开始截图"}

	var win *host.Window
	var focusedEd *text.Editor
	allEds := []*text.Editor{edW, edH, edX, edY}
	allBtns := []*widget.Button{&btnLast, &btnSwap, &btnAddPreset, &btnCancel, &btnStart}

	closeWin := func() {
		if win != nil && !win.Closed() {
			win.FadeClose(th.ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	btnCancel.OnClick = closeWin

	btnLast.OnClick = func() {
		r := opts.LastRect
		if r.Empty() {
			if lr, ok := GlobalHistory.LastRect(); ok {
				r = lr
			}
		}
		if !r.Empty() {
			togSize.SetChecked(true, th)
			togPos.SetChecked(true, th)
			edW.SetText(strconv.Itoa(r.Dx()))
			edH.SetText(strconv.Itoa(r.Dy()))
			edX.SetText(strconv.Itoa(r.Left))
			edY.SetText(strconv.Itoa(r.Top))
			win.Invalidate()
		}
	}
	btnSwap.OnClick = func() {
		w, h := edW.Text(), edH.Text()
		edW.SetText(h)
		edH.SetText(w)
		win.Invalidate()
	}
	btnAddPreset.OnClick = func() {
		w, _ := strconv.Atoi(strings.TrimSpace(edW.Text()))
		h, _ := strconv.Atoi(strings.TrimSpace(edH.Text()))
		x, _ := strconv.Atoi(strings.TrimSpace(edX.Text()))
		y, _ := strconv.Atoi(strings.TrimSpace(edY.Text()))
		if w <= 0 && h <= 0 && !togPos.Checked {
			return
		}
		np := save.SizePreset{
			Title:      fmt.Sprintf("自定义 %d×%d", w, h),
			HasSize:    togSize.Checked,
			Width:      w,
			Height:     h,
			LockAspect: togAspect.Checked,
			HasPos:     togPos.Checked,
			X:          x,
			Y:          y,
			DelaySec:   delayValues[ddDelay.Selected],
		}
		presets = append(presets, np)
		ddPreset.Items = append(ddPreset.Items, fmt.Sprintf("%s (%d×%d)", np.Title, np.Width, np.Height))
		ddPreset.Selected = len(ddPreset.Items) - 1
		if opts.OnSavePresets != nil {
			opts.OnSavePresets(presets)
		}
		win.Invalidate()
	}
	ddPreset.OnChange = func(idx int) {
		if idx <= 0 || idx-1 >= len(presets) {
			return
		}
		p := presets[idx-1]
		togSize.SetChecked(p.HasSize, th)
		togPos.SetChecked(p.HasPos, th)
		togAspect.SetChecked(p.LockAspect, th)
		if p.Width > 0 {
			edW.SetText(strconv.Itoa(p.Width))
		}
		if p.Height > 0 {
			edH.SetText(strconv.Itoa(p.Height))
		}
		edX.SetText(strconv.Itoa(p.X))
		edY.SetText(strconv.Itoa(p.Y))
		win.Invalidate()
	}
	btnStart.OnClick = func() {
		var rect Rect
		vs := VirtualScreen()
		w, _ := strconv.Atoi(strings.TrimSpace(edW.Text()))
		h, _ := strconv.Atoi(strings.TrimSpace(edH.Text()))
		x, _ := strconv.Atoi(strings.TrimSpace(edX.Text()))
		y, _ := strconv.Atoi(strings.TrimSpace(edY.Text()))
		if togSize.Checked && w > 0 && h > 0 {
			// Oversize clamping : scale down proportionally to fit screen.
			if w > vs.Dx() || h > vs.Dy() {
				scale := min(float64(vs.Dx())/float64(w), float64(vs.Dy())/float64(h))
				w = max(16, int(float64(w)*scale))
				h = max(16, int(float64(h)*scale))
			}
			if togPos.Checked {
				rect = Rect{x, y, x + w, y + h}
			} else {
				// Center on primary/virtual screen
				cx := vs.Left + (vs.Dx()-w)/2
				cy := vs.Top + (vs.Dy()-h)/2
				rect = Rect{cx, cy, cx + w, cy + h}
			}
		}
		delay := delayValues[ddDelay.Selected]
		closeWin()
		if opts.OnStart != nil {
			go func() {
				if delay <= 0 {
					time.Sleep(80 * time.Millisecond)
				}
				opts.OnStart(rect, delay)
			}()
		}
	}

	layout := func(w, h float32) {
		tb.Layout(w, false)
		pad := float32(18)
		y := tb.Height + 12
		ddPreset.Bounds = gfx.Rect{X: pad, Y: y, W: w - pad*2 - 118, H: 32}
		btnLast.Bounds = gfx.Rect{X: w - pad - 110, Y: y, W: 110, H: 32}
		y += 46

		togSize.Bounds = gfx.Rect{X: pad, Y: y + 6, W: 40, H: 20}
		edW.SetBounds(gfx.Rect{X: pad + 116, Y: y, W: 82, H: 32})
		edH.SetBounds(gfx.Rect{X: pad + 216, Y: y, W: 82, H: 32})
		btnSwap.Bounds = gfx.Rect{X: w - pad - 86, Y: y, W: 86, H: 32}
		y += 42

		togAspect.Bounds = gfx.Rect{X: pad, Y: y + 4, W: 40, H: 20}
		btnAddPreset.Bounds = gfx.Rect{X: w - pad - 102, Y: y - 2, W: 102, H: 30}
		y += 38

		togPos.Bounds = gfx.Rect{X: pad, Y: y + 6, W: 40, H: 20}
		edX.SetBounds(gfx.Rect{X: pad + 116, Y: y, W: 82, H: 32})
		edY.SetBounds(gfx.Rect{X: pad + 216, Y: y, W: 82, H: 32})
		y += 44

		ddDelay.Bounds = gfx.Rect{X: pad + 116, Y: y, W: 182, H: 32}

		btnStart.Bounds = gfx.Rect{X: w - pad - 96, Y: h - 48, W: 96, H: 34}
		btnCancel.Bounds = gfx.Rect{X: w - pad - 186, Y: h - 48, W: 80, H: 34}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:       "自定义截图与延时截图",
		WidthDIP:    440,
		HeightDIP:   336,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropMica,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnHitTest: func(x, y float32) host.HitResult {
			return tb.HitTest(x, y)
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				closeWin()
				return
			}
			if c, d := ddPreset.HandleOverlayEvent(win, ev, curTh, win.HeightDIP()); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if c, d := ddDelay.HandleOverlayEvent(win, ev, curTh, win.HeightDIP()); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if ev.Kind == host.EventMouseDown {
				focusedEd = nil
				for _, ed := range allEds {
					in := ed.Bounds().Contains(ev.X, ev.Y)
					ed.Focus(win, in, curTh.ReducedMotion)
					if in {
						focusedEd = ed
					}
				}
			}
			for _, ed := range allEds {
				if ed == focusedEd || ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
					if c, d := ed.HandleEvent(win, ev, curTh); d {
						win.Invalidate()
					} else if c {
						return
					}
				}
			}
			for _, dd := range []*widget.Dropdown{ddPreset, ddDelay} {
				if c, d := dd.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, tg := range []*widget.Toggle{togSize, togPos, togAspect} {
				if c, d := tg.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, b := range allBtns {
				if c, d := b.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			curTh := theme.Current()
			pal := curTh.Palette
			w, h := c.Width(), c.Height()
			layout(w, h)
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, curTh, now)
			drawLbl := func(txt string, x, y, lw float32) {
				c.DrawText(txt, gfx.Rect{X: x, Y: y, W: lw, H: 28}, gfx.TextStyle{
					Family: curTh.FontSans, Size: 13, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
				}, pal.Ink)
			}
			pad := float32(18)
			drawLbl("固定尺寸", pad+48, togSize.Bounds.Y-4, 68)
			drawLbl("×", edW.Bounds().Right()+4, edW.Bounds().Y+2, 14)
			drawLbl("锁定纵横比", pad+48, togAspect.Bounds.Y-4, 90)
			drawLbl("固定位置", pad+48, togPos.Bounds.Y-4, 68)
			drawLbl(",", edX.Bounds().Right()+5, edX.Bounds().Y+2, 12)
			drawLbl("截图延迟", pad, ddDelay.Bounds.Y+2, 100)

			for _, tg := range []*widget.Toggle{togSize, togPos, togAspect} {
				if tg.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, ed := range allEds {
				if ed.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, b := range allBtns {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			if ddPreset.Draw(c, curTh, now) {
				anim = true
			}
			if ddDelay.Draw(c, curTh, now) {
				anim = true
			}
			if ddPreset.DrawOverlay(c, curTh, now) {
				anim = true
			}
			if ddDelay.DrawOverlay(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
