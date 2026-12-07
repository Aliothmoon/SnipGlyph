//go:build windows

package save

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// ModernSaveOptions configures the Modern Save Fluent 2 GPU Window.
type ModernSaveOptions struct {
	Image            *image.NRGBA
	Meta             Meta
	InitialDir       string
	FilenameTemplate string
	FavoriteDirs     []string
	Presets          []SizePreset
	Quality          int
	WriteEXIF        bool
	Conflict         ConflictPolicy
	OnSaved          func(savedPath string)
	OnClassic        func()
}

var (
	saveWinMu        sync.Mutex
	saveLastW        = 780
	saveLastH        = 500
	saveLastTopMost  = false
)

var saveFormats = []Format{FormatPNG, FormatJPG, FormatWebP, FormatTIFF, FormatBMP, FormatPDF}
var saveFormatLabels = []string{"PNG (无损透明)", "JPEG (有损压缩)", "WebP (现代高压缩)", "TIFF (无损印刷)", "BMP (原始位图)", "PDF (单页文档)"}

// OpenModernSaveDialog opens the GPU-accelerated Modern Save Window with live preview,
// estimated file size, favorite path tabs, resize (px/%), shared presets, and EXIF toggle.
// Must be called on the UI thread (host.Do).
func OpenModernSaveDialog(opts ModernSaveOptions) (*host.Window, error) {
	if opts.Image == nil {
		return nil, fmt.Errorf("nil image")
	}
	th := theme.Current()
	origW, origH := opts.Image.Bounds().Dx(), opts.Image.Bounds().Dy()
	curDir := opts.InitialDir
	if curDir == "" {
		home, _ := os.UserHomeDir()
		curDir = filepath.Join(home, "Desktop")
	}
	tmpl := opts.FilenameTemplate
	if tmpl == "" {
		tmpl = DefaultFilenameTemplate
	}
	opts.Meta.Width = origW
	opts.Meta.Height = origH
	if opts.Meta.Now.IsZero() {
		opts.Meta.Now = time.Now()
	}
	initName := ExpandTemplate(tmpl, opts.Meta, false)

	favDirs := append([]string(nil), opts.FavoriteDirs...)
	if len(favDirs) == 0 {
		home, _ := os.UserHomeDir()
		favDirs = []string{
			filepath.Join(home, "Desktop"),
			filepath.Join(home, "Pictures"),
			filepath.Join(home, "Documents"),
		}
	}

	presets := opts.Presets
	if len(presets) == 0 {
		presets = DefaultSizePresets()
	}
	presetLabels := []string{"原始尺寸"}
	for _, p := range presets {
		if p.HasSize {
			presetLabels = append(presetLabels, fmt.Sprintf("%s (%d×%d)", p.Title, p.Width, p.Height))
		}
	}

	saveWinMu.Lock()
	winW, winH, topMost := saveLastW, saveLastH, saveLastTopMost
	saveWinMu.Unlock()

	curFmtIdx := 0
	for i, f := range saveFormats {
		if f == FormatFromExt(initName) {
			curFmtIdx = i
			break
		}
	}
	quality := opts.Quality
	if quality <= 0 || quality > 100 {
		quality = 95
	}
	outW, outH := origW, origH
	usePercent := false
	estBytes := 0
	statusMsg := ""

	var win *host.Window
	var previewBmp *com.ID2D1Bitmap1

	tb := widget.NewTitleBar("保存图像 · SnipGlyph", icons.Image)
	pinBtn := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Pin, Active: topMost, Tooltip: "置顶窗口"}
	tb.Extra = []*widget.Button{&pinBtn}

	edName := text.New(text.Config{Placeholder: "文件名或粘贴 file:// 路径"})
	edName.SetText(initName)
	edW := text.New(text.Config{Placeholder: "宽"})
	edH := text.New(text.Config{Placeholder: "高"})
	edW.SetText(strconv.Itoa(outW))
	edH.SetText(strconv.Itoa(outH))

	ddFmt := widget.NewDropdown(saveFormatLabels, curFmtIdx)
	ddPreset := widget.NewDropdown(presetLabels, 0)
	togEXIF := widget.NewToggle(opts.WriteEXIF)
	togAspect := widget.NewToggle(true)

	btnUnit := widget.Button{Kind: widget.ButtonStandard, Text: "像素 px"}
	btnQMinus := widget.Button{Kind: widget.ButtonStandard, Text: "-5"}
	btnQPlus := widget.Button{Kind: widget.ButtonStandard, Text: "+5"}
	btnResetSz := widget.Button{Kind: widget.ButtonSubtle, Text: "重置尺寸"}
	btnClassic := widget.Button{Kind: widget.ButtonSubtle, Text: "经典保存..."}
	btnCancel := widget.Button{Kind: widget.ButtonStandard, Text: "取消"}
	btnSave := widget.Button{Kind: widget.ButtonPrimary, Text: "保存"}

	tabBtns := make([]*widget.Button, len(favDirs))
	for i, d := range favDirs {
		lbl := filepath.Base(d)
		if lbl == "" || lbl == "." || lbl == `\` {
			lbl = d
		}
		b := &widget.Button{Kind: widget.ButtonSubtle, Text: lbl, Active: strings.EqualFold(d, curDir)}
		dirCopy := d
		idx := i
		b.OnClick = func() {
			curDir = dirCopy
			for j, ob := range tabBtns {
				ob.Active = j == idx
			}
			win.Invalidate()
		}
		tabBtns[i] = b
	}

	buildOutputImage := func() *image.NRGBA {
		if outW == origW && outH == origH {
			return opts.Image
		}
		return resizeNRGBA(opts.Image, max(1, outW), max(1, outH))
	}

	recalcEstimate := func() {
		img := buildOutputImage()
		if data, err := Encode(img, saveFormats[ddFmt.Selected], EncodeOptions{
			Quality:   quality,
			WriteEXIF: togEXIF.Checked,
			Now:       opts.Meta.Now,
		}); err == nil {
			estBytes = len(data)
		}
	}
	recalcEstimate()

	syncExt := func(fmtKind Format) {
		name := strings.TrimSpace(edName.Text())
		if name == "" {
			name = "SnipGlyph"
		}
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		edName.SetText(stem + "." + string(fmtKind))
	}

	edName.SetText(initName)
	ddFmt.OnChange = func(idx int) {
		syncExt(saveFormats[idx])
		recalcEstimate()
		win.Invalidate()
	}
	ddPreset.OnChange = func(idx int) {
		if idx == 0 {
			outW, outH = origW, origH
		} else {
			si := 0
			for _, p := range presets {
				if !p.HasSize {
					continue
				}
				si++
				if si == idx {
					outW, outH = p.Width, p.Height
					togAspect.SetChecked(p.LockAspect, th)
					break
				}
			}
		}
		if usePercent {
			edW.SetText(strconv.Itoa(int(math.Round(float64(outW) * 100 / float64(origW)))))
			edH.SetText(strconv.Itoa(int(math.Round(float64(outH) * 100 / float64(origH)))))
		} else {
			edW.SetText(strconv.Itoa(outW))
			edH.SetText(strconv.Itoa(outH))
		}
		recalcEstimate()
		win.Invalidate()
	}
	btnUnit.OnClick = func() {
		usePercent = !usePercent
		if usePercent {
			btnUnit.Text = "百分比 %"
			edW.SetText(strconv.Itoa(int(math.Round(float64(outW) * 100 / float64(origW)))))
			edH.SetText(strconv.Itoa(int(math.Round(float64(outH) * 100 / float64(origH)))))
		} else {
			btnUnit.Text = "像素 px"
			edW.SetText(strconv.Itoa(outW))
			edH.SetText(strconv.Itoa(outH))
		}
		win.Invalidate()
	}
	btnResetSz.OnClick = func() {
		outW, outH = origW, origH
		if usePercent {
			edW.SetText("100")
			edH.SetText("100")
		} else {
			edW.SetText(strconv.Itoa(origW))
			edH.SetText(strconv.Itoa(origH))
		}
		recalcEstimate()
		win.Invalidate()
	}
	btnQMinus.OnClick = func() {
		quality = max(5, quality-5)
		recalcEstimate()
		win.Invalidate()
	}
	btnQPlus.OnClick = func() {
		quality = min(100, quality+5)
		recalcEstimate()
		win.Invalidate()
	}

	closeWin := func() {
		if win != nil && !win.Closed() {
			saveWinMu.Lock()
			saveLastW = int(win.WidthDIP())
			saveLastH = int(win.HeightDIP())
			saveLastTopMost = topMost
			saveWinMu.Unlock()
			win.FadeClose(th.ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	btnCancel.OnClick = closeWin
	pinBtn.OnClick = func() {
		topMost = !topMost
		pinBtn.Active = topMost
		if win != nil {
			win.SetTopMost(topMost)
			win.Invalidate()
		}
	}
	btnClassic.OnClick = func() {
		closeWin()
		if opts.OnClassic != nil {
			go opts.OnClassic()
		}
	}
	btnSave.OnClick = func() {
		rawName := strings.TrimSpace(edName.Text())
		if d, f, ok := ParseFileURL(rawName); ok {
			curDir = d
			rawName = f
		}
		if rawName == "" {
			rawName = ExpandTemplate(DefaultFilenameTemplate, opts.Meta, false)
		}
		// Parse any manual size edits before writing.
		if vw, err := strconv.Atoi(strings.TrimSpace(edW.Text())); err == nil && vw > 0 {
			if usePercent {
				outW = max(1, int(math.Round(float64(origW)*float64(vw)/100)))
			} else {
				outW = vw
			}
		}
		if vh, err := strconv.Atoi(strings.TrimSpace(edH.Text())); err == nil && vh > 0 {
			if usePercent {
				outH = max(1, int(math.Round(float64(origH)*float64(vh)/100)))
			} else {
				outH = vh
			}
		}
		target := filepath.Join(curDir, ExpandTemplate(rawName, opts.Meta, false))
		saved, err := WriteImage(target, buildOutputImage(), saveFormats[ddFmt.Selected], EncodeOptions{
			Quality:   quality,
			WriteEXIF: togEXIF.Checked,
			Now:       opts.Meta.Now,
		}, opts.Conflict)
		if err != nil {
			statusMsg = "保存失败: " + err.Error()
			win.Invalidate()
			return
		}
		closeWin()
		if opts.OnSaved != nil {
			go opts.OnSaved(saved)
		}
	}

	allEds := []*text.Editor{edName, edW, edH}
	var focusedEd *text.Editor
	allBtns := []*widget.Button{&btnUnit, &btnQMinus, &btnQPlus, &btnResetSz, &btnClassic, &btnCancel, &btnSave}

	layout := func(w, h float32) {
		tb.Layout(w, false)
		rightW := float32(330)
		rx := w - rightW + 14
		rw := rightW - 28
		y := tb.Height + 12

		// Path tabs row
		tx := rx
		for _, b := range tabBtns {
			bw := float32(len([]rune(b.Text))*12 + 20)
			if bw < 56 {
				bw = 56
			}
			b.Bounds = gfx.Rect{X: tx, Y: y, W: bw, H: 26}
			tx += bw + 6
		}
		y += 38

		edName.SetBounds(gfx.Rect{X: rx, Y: y + 20, W: rw, H: 32})
		y += 64

		ddFmt.Bounds = gfx.Rect{X: rx, Y: y + 20, W: rw, H: 32}
		y += 64

		btnQMinus.Bounds = gfx.Rect{X: rx + 110, Y: y, W: 36, H: 28}
		btnQPlus.Bounds = gfx.Rect{X: rx + 200, Y: y, W: 36, H: 28}
		y += 40

		togEXIF.Bounds = gfx.Rect{X: rx + rw - 40, Y: y + 4, W: 40, H: 20}
		y += 38

		ddPreset.Bounds = gfx.Rect{X: rx, Y: y, W: rw - 76, H: 30}
		btnResetSz.Bounds = gfx.Rect{X: rx + rw - 70, Y: y, W: 70, H: 30}
		y += 38

		edW.SetBounds(gfx.Rect{X: rx, Y: y, W: 76, H: 30})
		edH.SetBounds(gfx.Rect{X: rx + 94, Y: y, W: 76, H: 30})
		btnUnit.Bounds = gfx.Rect{X: rx + 180, Y: y, W: 74, H: 30}
		togAspect.Bounds = gfx.Rect{X: rx + rw - 40, Y: y + 5, W: 40, H: 20}

		btnClassic.Bounds = gfx.Rect{X: 14, Y: h - 46, W: 96, H: 32}
		btnSave.Bounds = gfx.Rect{X: w - 14 - 88, Y: h - 46, W: 88, H: 34}
		btnCancel.Bounds = gfx.Rect{X: w - 14 - 174, Y: h - 46, W: 78, H: 34}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        "保存图像",
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  640,
		MinHeightDIP: 440,
		Resizable:    true,
		Frameless:    true,
		TopMost:      topMost,
		Backdrop:     host.BackdropMica,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest: func(x, y float32) host.HitResult {
			return tb.HitTest(x, y)
		},
		OnDestroy: func() {
			com.Release(&previewBmp)
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				closeWin()
				return
			}
			for _, dd := range []*widget.Dropdown{ddFmt, ddPreset} {
				if c, d := dd.HandleOverlayEvent(win, ev, curTh, win.HeightDIP()); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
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
			for _, dd := range []*widget.Dropdown{ddFmt, ddPreset} {
				if c, d := dd.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, tg := range []*widget.Toggle{togEXIF, togAspect} {
				if c, d := tg.HandleEvent(win, ev, curTh); c || d {
					if d {
						recalcEstimate()
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, b := range append(tabBtns, allBtns...) {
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

			// Left preview card
			pvRect := gfx.Rect{X: 14, Y: tb.Height + 10, W: w - 344, H: h - tb.Height - 66}
			c.FillRoundedRect(pvRect, 8, pal.Layer)
			c.StrokeRoundedRect(pvRect.Inset(0.5, 0.5), 8, pal.Stroke, 1)

			if previewBmp == nil && win.Surface() != nil {
				previewBmp, _ = win.Surface().NewBitmapFromNRGBA(origW, origH, opts.Image.Pix)
			}
			if previewBmp != nil {
				availW, availH := pvRect.W-20, pvRect.H-42
				sc := min(availW/float32(origW), availH/float32(origH))
				if sc > 1 {
					sc = 1
				}
				dw, dh := float32(origW)*sc, float32(origH)*sc
				dst := gfx.Rect{X: pvRect.X + (pvRect.W-dw)/2, Y: pvRect.Y + 10 + (availH-dh)/2, W: dw, H: dh}
				c.DrawBitmap(previewBmp, dst, 1.0, true)
			}
			infoTxt := fmt.Sprintf("%d × %d px  ·  预估 %.1f KB  ·  %s", outW, outH, float64(estBytes)/1024.0, curDir)
			if statusMsg != "" {
				infoTxt = statusMsg
			}
			c.DrawText(infoTxt, gfx.Rect{X: pvRect.X + 10, Y: pvRect.Bottom() - 26, W: pvRect.W - 20, H: 22}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 11.5, Weight: 400, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink2)

			// Right labels
			rx := w - 316
			lbl := func(t string, y float32) {
				c.DrawText(t, gfx.Rect{X: rx, Y: y, W: 280, H: 18}, gfx.TextStyle{
					Family: curTh.FontSans, Size: 12, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
				}, pal.Ink2)
			}
			lbl("文件名 (支持 $时间$ / %变量% / file://)", edName.Bounds().Y-18)
			lbl("图像格式", ddFmt.Bounds.Y-18)
			c.DrawText(fmt.Sprintf("压缩质量: %d%%", quality), gfx.Rect{X: rx, Y: btnQMinus.Bounds.Y, W: 105, H: 28}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 12.5, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
			}, pal.Ink)
			c.DrawText("写入 EXIF 信息", gfx.Rect{X: rx, Y: togEXIF.Bounds.Y - 4, W: 140, H: 28}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 12.5, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
			}, pal.Ink)

			for _, b := range append(tabBtns, allBtns...) {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, ed := range allEds {
				if ed.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, tg := range []*widget.Toggle{togEXIF, togAspect} {
				if tg.Draw(c, curTh, now) {
					anim = true
				}
			}
			if ddFmt.Draw(c, curTh, now) {
				anim = true
			}
			if ddPreset.Draw(c, curTh, now) {
				anim = true
			}
			if ddFmt.DrawOverlay(c, curTh, now) {
				anim = true
			}
			if ddPreset.DrawOverlay(c, curTh, now) {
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

func resizeNRGBA(src *image.NRGBA, dw, dh int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	xr, yr := float64(sw)/float64(dw), float64(sh)/float64(dh)
	for y := 0; y < dh; y++ {
		sy := min(sh-1, int(float64(y)*yr))
		for x := 0; x < dw; x++ {
			sx := min(sw-1, int(float64(x)*xr))
			so := sy*src.Stride + sx*4
			do := y*dst.Stride + x*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}
