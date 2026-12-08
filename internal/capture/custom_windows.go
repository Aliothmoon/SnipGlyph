//go:build windows

package capture

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
)

// CustomDialogOptions configures the Alt+1 Custom & Delayed Screenshot window.
type CustomDialogOptions struct {
	Presets       []save.SizePreset
	LastRect      Rect
	OnStart       func(rect Rect, delaySec float64)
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
	presetNames = append(presetNames, i18n.Tr("自定义参数"))
	for _, p := range presets {
		presetNames = append(presetNames, fmt.Sprintf("%s (%d×%d)", i18n.Tr(p.Title), p.Width, p.Height))
	}
	locDelays := make([]string, len(delayLabels))
	for i, s := range delayLabels {
		locDelays[i] = i18n.Tr(s)
	}

	tb := widget.NewTitleBar(i18n.Tr("自定义截图与延时截图"), icons.Camera)
	ddPreset := widget.NewDropdown(presetNames, 0)
	ddDelay := widget.NewDropdown(locDelays, 0)
	togSize := widget.NewToggle(true)
	togPos := widget.NewToggle(false)
	togAspect := widget.NewToggle(false)

	edW := text.New(text.Config{Placeholder: i18n.Tr("宽")})
	edH := text.New(text.Config{Placeholder: i18n.Tr("高")})
	edX := text.New(text.Config{Placeholder: "X"})
	edY := text.New(text.Config{Placeholder: "Y"})
	edW.SetText("1080")
	edH.SetText("720")
	edX.SetText("0")
	edY.SetText("0")
	edW.SelectAll()

	aspectRatio := 1080.0 / 720.0
	syncingWH := false
	refreshAspect := func() {
		w, errW := strconv.Atoi(strings.TrimSpace(edW.Text()))
		h, errH := strconv.Atoi(strings.TrimSpace(edH.Text()))
		if errW == nil && errH == nil && w > 0 && h > 0 {
			aspectRatio = float64(w) / float64(h)
		}
	}

	btnLast := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("上次截图区域"), Tooltip: i18n.Tr("填入上次截图的尺寸与位置")}
	btnSwap := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("交换宽高"), Tooltip: i18n.Tr("互换宽度与高度")}
	btnAddPreset := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("+ 存为预设"), Tooltip: i18n.Tr("保存当前参数为尺寸预设")}
	btnCancel := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消"), Tooltip: i18n.Tr("关闭对话框  [Esc]")}
	btnStart := widget.Button{Kind: widget.ButtonPrimary, Text: i18n.Tr("开始截图"), Tooltip: i18n.Tr("立即或按延时开始截图  [Enter]")}

	var win *host.Window
	var tip widget.Tooltip
	tip.OnWake = func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}
	focusedEd := edW
	allEds := []*text.Editor{edW, edH, edX, edY}
	allBtns := []*widget.Button{&btnLast, &btnSwap, &btnAddPreset, &btnCancel, &btnStart}

	isEdEnabled := func(ed *text.Editor) bool {
		if ed == edW || ed == edH {
			return togSize.Checked
		}
		return togPos.Checked
	}

	syncEnabledState := func() {
		btnSwap.Disabled = !togSize.Checked
		if focusedEd != nil && !isEdEnabled(focusedEd) {
			focusedEd.Focus(win, false, th.ReducedMotion)
			focusedEd = nil
		}
	}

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
			syncingWH = true
			togSize.SetChecked(true, th)
			togPos.SetChecked(true, th)
			edW.SetText(strconv.Itoa(r.Dx()))
			edH.SetText(strconv.Itoa(r.Dy()))
			edX.SetText(strconv.Itoa(r.Left))
			edY.SetText(strconv.Itoa(r.Top))
			syncingWH = false
			refreshAspect()
			syncEnabledState()
			win.Invalidate()
		}
	}
	btnSwap.OnClick = func() {
		if !togSize.Checked {
			return
		}
		syncingWH = true
		w, h := edW.Text(), edH.Text()
		edW.SetText(h)
		edH.SetText(w)
		syncingWH = false
		refreshAspect()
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
			Title:      i18n.Trf("自定义 %d×%d", w, h),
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
		syncingWH = true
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
		syncingWH = false
		refreshAspect()
		syncEnabledState()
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
			if w > vs.Dx() || h > vs.Dy() {
				scale := min(float64(vs.Dx())/float64(w), float64(vs.Dy())/float64(h))
				w = max(16, int(float64(w)*scale))
				h = max(16, int(float64(h)*scale))
			}
			if togPos.Checked {
				rect = Rect{x, y, x + w, y + h}
			} else {
				mon := MonitorUnderCursorRect()
				if mon.Empty() {
					mon = vs
				}
				cx := mon.Left + (mon.Dx()-w)/2
				cy := mon.Top + (mon.Dy()-h)/2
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
		btnCancel.Bounds = gfx.Rect{X: w - pad - 188, Y: h - 48, W: 84, H: 34}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:       i18n.Tr("自定义截图与延时截图"),
		WidthDIP:    440,
		HeightDIP:   336,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    th.HostBackdrop,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnHitTest: func(x, y float32) host.HitResult {
			return tb.HitTest(x, y)
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			now := time.Now()
			if ev.Kind == host.EventKeyDown {
				switch ev.VK {
				case 0x1B: // Esc
					if ddPreset.IsOpen() || ddDelay.IsOpen() {
						ddPreset.Close(curTh)
						ddDelay.Close(curTh)
						win.Invalidate()
						return
					}
					closeWin()
					return
				case 0x0D: // Enter -> Start capture!
					if !ddPreset.IsOpen() && !ddDelay.IsOpen() && btnStart.OnClick != nil {
						btnStart.OnClick()
						return
					}
				case 0x09: // Tab cycles through enabled inputs
					var enabled []*text.Editor
					for _, ed := range allEds {
						if isEdEnabled(ed) {
							enabled = append(enabled, ed)
						}
					}
					if len(enabled) > 0 {
						nextIdx := 0
						for i, ed := range enabled {
							if ed == focusedEd {
								if ev.Mods.Shift {
									nextIdx = (i + len(enabled) - 1) % len(enabled)
								} else {
									nextIdx = (i + 1) % len(enabled)
								}
								break
							}
						}
						for _, ed := range allEds {
							ed.Focus(win, ed == enabled[nextIdx], curTh.ReducedMotion)
						}
						focusedEd = enabled[nextIdx]
						win.Invalidate()
						return
					}
				}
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
					in := isEdEnabled(ed) && ed.Bounds().Contains(ev.X, ev.Y)
					ed.Focus(win, in, curTh.ReducedMotion)
					if in {
						focusedEd = ed
					}
				}
			}
			for _, ed := range allEds {
				if !isEdEnabled(ed) {
					continue
				}
				if ed == focusedEd || ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
					before := ed.Text()
					c, d := ed.HandleEvent(win, ev, curTh)
					if after := ed.Text(); after != before && !syncingWH {
						if ed == edW && togAspect.Checked && aspectRatio > 0 {
							if wv, err := strconv.Atoi(strings.TrimSpace(after)); err == nil && wv > 0 {
								syncingWH = true
								edH.SetText(strconv.Itoa(max(1, int(math.Round(float64(wv)/aspectRatio)))))
								syncingWH = false
							}
						} else if ed == edH && togAspect.Checked && aspectRatio > 0 {
							if hv, err := strconv.Atoi(strings.TrimSpace(after)); err == nil && hv > 0 {
								syncingWH = true
								edW.SetText(strconv.Itoa(max(1, int(math.Round(float64(hv)*aspectRatio)))))
								syncingWH = false
							}
						} else if ed == edW || ed == edH {
							refreshAspect()
						}
						d = true
					}
					if d {
						win.Invalidate()
					}
					if c {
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
				prev := tg.Checked
				if c, d := tg.HandleEvent(win, ev, curTh); c || d {
					if tg.Checked != prev {
						if tg == togAspect && togAspect.Checked {
							refreshAspect()
						}
						syncEnabledState()
					}
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			var hovTip string
			var hovRect gfx.Rect
			for _, b := range allBtns {
				if c, d := b.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						tip.Dismiss()
						return
					}
				}
				if !b.Disabled && b.Tooltip != "" && b.Bounds.Contains(ev.X, ev.Y) {
					hovTip = b.Tooltip
					hovRect = b.Bounds
				}
			}
			if ev.Kind == host.EventMouseMove {
				tip.SetTarget(hovTip, hovRect, now)
			} else if ev.Kind == host.EventMouseLeave {
				tip.Dismiss()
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
			drawLbl := func(txt string, x, y, lw float32, col gfx.Color) {
				c.DrawText(txt, gfx.Rect{X: x, Y: y, W: lw, H: 28}, gfx.TextStyle{
					Family: curTh.FontSans, Size: 13, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
				}, col)
			}
			pad := float32(18)
			szCol := pal.Ink
			if !togSize.Checked {
				szCol = pal.Ink3
			}
			posCol := pal.Ink
			if !togPos.Checked {
				posCol = pal.Ink3
			}
			drawLbl(i18n.Tr("固定尺寸"), pad+48, togSize.Bounds.Y-4, 68, pal.Ink)
			drawLbl("×", edW.Bounds().Right()+4, edW.Bounds().Y+2, 14, szCol)
			drawLbl(i18n.Tr("锁定纵横比"), pad+48, togAspect.Bounds.Y-4, 90, szCol)
			drawLbl(i18n.Tr("固定位置"), pad+48, togPos.Bounds.Y-4, 68, pal.Ink)
			drawLbl(",", edX.Bounds().Right()+5, edX.Bounds().Y+2, 12, posCol)
			drawLbl(i18n.Tr("截图延迟"), pad, ddDelay.Bounds.Y+2, 100, pal.Ink)

			for _, tg := range []*widget.Toggle{togSize, togPos, togAspect} {
				if tg.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, ed := range allEds {
				if ed.Draw(c, curTh, now) {
					anim = true
				}
				if !isEdEnabled(ed) {
					c.FillRoundedRect(ed.Bounds(), theme.RadiusControl, pal.WindowBg.WithAlpha(0.56))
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
			if tip.Draw(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	edW.Focus(win, true, th.ReducedMotion)
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
