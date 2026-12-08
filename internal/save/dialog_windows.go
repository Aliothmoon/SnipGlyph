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
	"SnipGlyph/internal/i18n"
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
	saveWinMu       sync.Mutex
	saveLastW       = 780
	saveLastH       = 510
	saveLastTopMost = false
)

var saveFormats = []Format{FormatPNG, FormatJPG, FormatWebP, FormatTIFF, FormatBMP, FormatPDF}
var saveFormatLabels = []string{"PNG (无损透明)", "JPEG (有损压缩)", "WebP (现代高压缩)", "TIFF (无损印刷)", "BMP (原始位图)", "PDF (单页文档)"}

func formatHasLossyQuality(f Format) bool {
	return f == FormatJPG || f == FormatWebP
}

// OpenModernSaveDialog opens the GPU-accelerated Modern Save Window with live preview,
// auto-focused filename, working aspect-ratio lock, folder picker, bilinear resize, and Enter-to-save.
func OpenModernSaveDialog(opts ModernSaveOptions) (*host.Window, error) {
	if opts.Image == nil {
		return nil, fmt.Errorf("nil image")
	}
	th := theme.Current()
	origW, origH := opts.Image.Bounds().Dx(), opts.Image.Bounds().Dy()
	aspect := float64(origW) / float64(max(1, origH))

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
	presetLabels := []string{i18n.Tr("原始尺寸")}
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
	lockAspect := true
	syncingWH := false
	estBytes := 0
	var estGen uint64
	var estMu sync.Mutex
	statusMsg := ""

	var win *host.Window
	var previewBmp *com.ID2D1Bitmap1
	var tip widget.Tooltip

	tb := widget.NewTitleBar(i18n.Tr("保存图像 · SnipGlyph"), icons.Save)
	pinBtn := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Pin, Active: topMost, Tooltip: i18n.Tr("置顶窗口")}
	tb.Extra = []*widget.Button{&pinBtn}

	edName := text.New(text.Config{Placeholder: i18n.Tr("文件名或粘贴 file:// 路径")})
	edName.SetText(initName)
	edW := text.New(text.Config{Placeholder: i18n.Tr("宽")})
	edH := text.New(text.Config{Placeholder: i18n.Tr("高")})
	edW.SetText(strconv.Itoa(outW))
	edH.SetText(strconv.Itoa(outH))

	locFmtLabels := make([]string, len(saveFormatLabels))
	for i, s := range saveFormatLabels {
		locFmtLabels[i] = i18n.Tr(s)
	}
	ddFmt := widget.NewDropdown(locFmtLabels, curFmtIdx)
	ddPreset := widget.NewDropdown(presetLabels, 0)
	togEXIF := widget.NewToggle(opts.WriteEXIF)

	btnBrowse := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Folder, Tooltip: i18n.Tr("选择保存文件夹...")}
	btnLockAspect := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Lock, Active: true, Tooltip: i18n.Tr("锁定宽高比")}
	btnUnit := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("像素 px"), Tooltip: i18n.Tr("切换像素 / 百分比缩放")}
	btnQMinus := widget.Button{Kind: widget.ButtonStandard, Text: "-5"}
	btnQPlus := widget.Button{Kind: widget.ButtonStandard, Text: "+5"}
	btnResetSz := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("重置尺寸")}
	btnClassic := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("经典另存为...")}
	btnCancel := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消")}
	btnSave := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Save, Text: i18n.Tr("保存")}

	tabBtns := make([]*widget.Button, min(3, len(favDirs)))
	for i := range tabBtns {
		d := favDirs[i]
		lbl := filepath.Base(d)
		if lbl == "" || lbl == "." || lbl == `\` {
			lbl = d
		}
		b := &widget.Button{Kind: widget.ButtonSubtle, Text: lbl, Tooltip: d, Active: strings.EqualFold(d, curDir)}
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

	buildOutputImage := func(w, h int) *image.NRGBA {
		if w == origW && h == origH {
			return opts.Image
		}
		return resizeNRGBA(opts.Image, max(1, w), max(1, h))
	}

	recalcEstimateAsync := func() {
		estMu.Lock()
		estGen++
		myGen := estGen
		wSnap, hSnap := outW, outH
		fmtSnap := saveFormats[ddFmt.Selected]
		qSnap := quality
		exifSnap := togEXIF.Checked
		estMu.Unlock()

		go func() {
			img := buildOutputImage(wSnap, hSnap)
			data, err := Encode(img, fmtSnap, EncodeOptions{
				Quality:   qSnap,
				WriteEXIF: exifSnap,
				Now:       opts.Meta.Now,
			})
			if err != nil {
				return
			}
			estMu.Lock()
			ok := estGen == myGen
			if ok {
				estBytes = len(data)
			}
			estMu.Unlock()
			if ok {
				host.Post(func() {
					if win != nil && !win.Closed() {
						win.Invalidate()
					}
				})
			}
		}()
	}
	recalcEstimateAsync()

	// Live width/height change handlers with aspect-ratio lock!
	onWidthEdited := func(txt string) {
		if syncingWH {
			return
		}
		v, err := strconv.Atoi(strings.TrimSpace(txt))
		if err != nil || v <= 0 {
			return
		}
		syncingWH = true
		if usePercent {
			outW = max(1, int(math.Round(float64(origW)*float64(v)/100)))
			if lockAspect {
				outH = max(1, int(math.Round(float64(origH)*float64(v)/100)))
				edH.SetText(strconv.Itoa(v))
			}
		} else {
			outW = min(16384, v)
			if lockAspect {
				outH = max(1, int(math.Round(float64(outW)/aspect)))
				edH.SetText(strconv.Itoa(outH))
			}
		}
		syncingWH = false
		recalcEstimateAsync()
	}
	onHeightEdited := func(txt string) {
		if syncingWH {
			return
		}
		v, err := strconv.Atoi(strings.TrimSpace(txt))
		if err != nil || v <= 0 {
			return
		}
		syncingWH = true
		if usePercent {
			outH = max(1, int(math.Round(float64(origH)*float64(v)/100)))
			if lockAspect {
				outW = max(1, int(math.Round(float64(origW)*float64(v)/100)))
				edW.SetText(strconv.Itoa(v))
			}
		} else {
			outH = min(16384, v)
			if lockAspect {
				outW = max(1, int(math.Round(float64(outH)*aspect)))
				edW.SetText(strconv.Itoa(outW))
			}
		}
		syncingWH = false
		recalcEstimateAsync()
	}
	btnLockAspect.OnClick = func() {
		lockAspect = !lockAspect
		btnLockAspect.Active = lockAspect
		if lockAspect {
			btnLockAspect.Icon = icons.Lock
		} else {
			btnLockAspect.Icon = icons.Unlock
		}
		win.Invalidate()
	}
	btnBrowse.OnClick = func() {
		curName := strings.TrimSpace(edName.Text())
		if curName == "" {
			curName = initName
		}
		if picked, ok, _ := ShowClassicSaveDialog(curDir, curName); ok && picked != "" {
			curDir = filepath.Dir(picked)
			edName.SetText(filepath.Base(picked))
			for _, ob := range tabBtns {
				ob.Active = false
			}
			win.Invalidate()
		}
	}

	syncExt := func(fmtKind Format) {
		name := strings.TrimSpace(edName.Text())
		if name == "" {
			name = "SnipGlyph"
		}
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		edName.SetText(stem + "." + string(fmtKind))
	}

	ddFmt.OnChange = func(idx int) {
		syncExt(saveFormats[idx])
		recalcEstimateAsync()
		win.Invalidate()
	}
	ddPreset.OnChange = func(idx int) {
		syncingWH = true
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
					lockAspect = p.LockAspect
					btnLockAspect.Active = lockAspect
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
		syncingWH = false
		recalcEstimateAsync()
		win.Invalidate()
	}
	btnUnit.OnClick = func() {
		syncingWH = true
		usePercent = !usePercent
		if usePercent {
			btnUnit.Text = i18n.Tr("百分比 %")
			edW.SetText(strconv.Itoa(int(math.Round(float64(outW) * 100 / float64(origW)))))
			edH.SetText(strconv.Itoa(int(math.Round(float64(outH) * 100 / float64(origH)))))
		} else {
			btnUnit.Text = i18n.Tr("像素 px")
			edW.SetText(strconv.Itoa(outW))
			edH.SetText(strconv.Itoa(outH))
		}
		syncingWH = false
		win.Invalidate()
	}
	btnResetSz.OnClick = func() {
		syncingWH = true
		outW, outH = origW, origH
		if usePercent {
			edW.SetText("100")
			edH.SetText("100")
		} else {
			edW.SetText(strconv.Itoa(origW))
			edH.SetText(strconv.Itoa(origH))
		}
		syncingWH = false
		recalcEstimateAsync()
		win.Invalidate()
	}
	btnQMinus.OnClick = func() {
		quality = max(5, quality-5)
		recalcEstimateAsync()
		win.Invalidate()
	}
	btnQPlus.OnClick = func() {
		quality = min(100, quality+5)
		recalcEstimateAsync()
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
		if picked, ok, _ := ShowClassicSaveDialog(curDir, strings.TrimSpace(edName.Text())); ok && picked != "" {
			saved, err := WriteImage(picked, buildOutputImage(outW, outH), FormatFromExt(picked), EncodeOptions{
				Quality:   quality,
				WriteEXIF: togEXIF.Checked,
				Now:       opts.Meta.Now,
			}, ConflictOverwrite)
			if err == nil {
				closeWin()
				if opts.OnSaved != nil {
					go opts.OnSaved(saved)
				}
				return
			}
		}
		if opts.OnClassic != nil {
			closeWin()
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
		target := filepath.Join(curDir, ExpandTemplate(rawName, opts.Meta, false))
		saved, err := WriteImage(target, buildOutputImage(outW, outH), saveFormats[ddFmt.Selected], EncodeOptions{
			Quality:   quality,
			WriteEXIF: togEXIF.Checked,
			Now:       opts.Meta.Now,
		}, opts.Conflict)
		if err != nil {
			statusMsg = i18n.Tr("保存失败: ") + err.Error()
			win.Invalidate()
			return
		}
		closeWin()
		if opts.OnSaved != nil {
			go opts.OnSaved(saved)
		}
	}

	allEds := []*text.Editor{edName, edW, edH}
	focusedEd := edName
	allBtns := []*widget.Button{&btnBrowse, &btnLockAspect, &btnUnit, &btnQMinus, &btnQPlus, &btnResetSz, &btnClassic, &btnCancel, &btnSave}

	layout := func(w, h float32) {
		tb.Layout(w, false)
		hasQ := formatHasLossyQuality(saveFormats[ddFmt.Selected])
		btnQMinus.Disabled = !hasQ
		btnQPlus.Disabled = !hasQ

		rightW := float32(334)
		rx := w - rightW + 14
		rw := rightW - 28
		y := tb.Height + 10

		// Path chips + trailing folder browse icon button
		tx := rx
		maxTabRight := rx + rw - 36
		for _, b := range tabBtns {
			bw := min(84, max(54, float32(len([]rune(b.Text))*11+18)))
			if tx+bw > maxTabRight {
				bw = max(0, maxTabRight-tx)
			}
			b.Bounds = gfx.Rect{X: tx, Y: y, W: bw, H: 28}
			tx += bw + 5
		}
		btnBrowse.Bounds = gfx.Rect{X: rx + rw - 30, Y: y, W: 30, H: 28}
		y += 38

		edName.SetBounds(gfx.Rect{X: rx, Y: y + 18, W: rw, H: 32})
		y += 60

		ddFmt.Bounds = gfx.Rect{X: rx, Y: y + 18, W: rw, H: 32}
		y += 60

		btnQMinus.Bounds = gfx.Rect{X: rx + 118, Y: y, W: 38, H: 28}
		btnQPlus.Bounds = gfx.Rect{X: rx + 162, Y: y, W: 38, H: 28}
		y += 38

		togEXIF.Bounds = gfx.Rect{X: rx + rw - 40, Y: y + 4, W: 40, H: 20}
		y += 38

		ddPreset.Bounds = gfx.Rect{X: rx, Y: y + 18, W: rw - 76, H: 30}
		btnResetSz.Bounds = gfx.Rect{X: rx + rw - 70, Y: y + 18, W: 70, H: 30}
		y += 56

		// Width [Lock/×] Height [px/%]
		edW.SetBounds(gfx.Rect{X: rx, Y: y, W: 78, H: 30})
		btnLockAspect.Bounds = gfx.Rect{X: rx + 82, Y: y, W: 30, H: 30}
		edH.SetBounds(gfx.Rect{X: rx + 116, Y: y, W: 78, H: 30})
		btnUnit.Bounds = gfx.Rect{X: rx + 200, Y: y, W: rw - 200, H: 30}

		btnClassic.Bounds = gfx.Rect{X: 14, Y: h - 46, W: 108, H: 32}
		btnSave.Bounds = gfx.Rect{X: w - 14 - 92, Y: h - 46, W: 92, H: 34}
		btnCancel.Bounds = gfx.Rect{X: w - 14 - 178, Y: h - 46, W: 78, H: 34}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("保存图像"),
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  660,
		MinHeightDIP: 470,
		Resizable:    true,
		Frameless:    true,
		TopMost:      topMost,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnDestroy:    func() { com.Release(&previewBmp) },
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			now := time.Now()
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
			if ev.Kind == host.EventKeyDown {
				switch ev.VK {
				case 0x1B: // Esc
					closeWin()
					return
				case 0x0D: // Enter -> Save immediately!
					btnSave.OnClick()
					return
				case 0x09: // Tab -> Cycle focus across edName / edW / edH
					curIdx := 0
					for i, ed := range allEds {
						if ed == focusedEd {
							curIdx = i
							break
						}
					}
					nextIdx := (curIdx + 1) % len(allEds)
					if ev.Mods.Shift {
						nextIdx = (curIdx + len(allEds) - 1) % len(allEds)
					}
					for i, ed := range allEds {
						ed.Focus(win, i == nextIdx, curTh.ReducedMotion)
					}
					focusedEd = allEds[nextIdx]
					win.Invalidate()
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
					before := ed.Text()
					c, d := ed.HandleEvent(win, ev, curTh)
					if ed.Text() != before {
						if ed == edW {
							onWidthEdited(edW.Text())
						} else if ed == edH {
							onHeightEdited(edH.Text())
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
			if c, d := togEXIF.HandleEvent(win, ev, curTh); c || d {
				if d {
					recalcEstimateAsync()
					win.Invalidate()
				}
				if c {
					return
				}
			}
			var hovTip string
			var hovRect gfx.Rect
			for _, b := range append(append([]*widget.Button(nil), tabBtns...), allBtns...) {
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

			pvRect := gfx.Rect{X: 14, Y: tb.Height + 10, W: w - 348, H: h - tb.Height - 66}
			c.FillRoundedRect(pvRect, 8, pal.Layer)
			c.StrokeRoundedRect(pvRect, 8, pal.Stroke, 1)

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
				c.DrawBitmap(previewBmp, dst, 1.0, false)
			}
			estMu.Lock()
			eb := estBytes
			estMu.Unlock()
			infoTxt := i18n.Trf("%d × %d px  ·  预估 %.1f KB  ·  %s", outW, outH, float64(eb)/1024.0, curDir)
			infoCol := pal.Ink2
			if statusMsg != "" {
				infoTxt = statusMsg
				infoCol = pal.Danger
			}
			c.DrawText(infoTxt, gfx.Rect{X: pvRect.X + 10, Y: pvRect.Bottom() - 26, W: pvRect.W - 20, H: 22}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 11.5, Weight: 400, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
			}, infoCol)

			rx := w - 320
			lbl := func(t string, y float32) {
				c.DrawText(t, gfx.Rect{X: rx, Y: y, W: 286, H: 18}, gfx.TextStyle{
					Family: curTh.FontSans, Size: 11.5, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
				}, pal.Ink2)
			}
			lbl(i18n.Tr("文件名 (Enter 直接保存)"), edName.Bounds().Y-18)
			lbl(i18n.Tr("图像格式"), ddFmt.Bounds.Y-18)
			lbl(i18n.Tr("尺寸预设与宽高缩放"), ddPreset.Bounds.Y-18)

			qCol := pal.Ink
			qTxt := i18n.Trf("压缩质量: %d%%", quality)
			if !formatHasLossyQuality(saveFormats[ddFmt.Selected]) {
				qCol = pal.Ink3
				qTxt = i18n.Tr("压缩质量: 无损")
			}
			c.DrawText(qTxt, gfx.Rect{X: rx, Y: btnQMinus.Bounds.Y, W: 116, H: 28}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 12, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, qCol)
			c.DrawText(i18n.Tr("写入 EXIF 时间信息"), gfx.Rect{X: rx, Y: togEXIF.Bounds.Y - 4, W: 150, H: 28}, gfx.TextStyle{
				Family: curTh.FontSans, Size: 12, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
			}, pal.Ink)

			for _, b := range append(append([]*widget.Button(nil), tabBtns...), allBtns...) {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, ed := range allEds {
				if ed.Draw(c, curTh, now) {
					anim = true
				}
			}
			if togEXIF.Draw(c, curTh, now) {
				anim = true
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
			if tip.Draw(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	tip.OnWake = func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}
	// Auto-focus filename editor on open so user can immediately type or press Enter!
	edName.Focus(win, true, th.ReducedMotion)
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}

// resizeNRGBA scales src to (dw, dh) using smooth bilinear interpolation.
func resizeNRGBA(src *image.NRGBA, dw, dh int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if dw <= 0 || dh <= 0 || sw <= 0 || sh <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, max(1, dw), max(1, dh)))
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	xr, yr := float64(sw)/float64(dw), float64(sh)/float64(dh)
	for y := 0; y < dh; y++ {
		fy := (float64(y)+0.5)*yr - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := min(sh-1, int(fy))
		y1 := min(sh-1, y0+1)
		wy := fy - float64(y0)
		for x := 0; x < dw; x++ {
			fx := (float64(x)+0.5)*xr - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := min(sw-1, int(fx))
			x1 := min(sw-1, x0+1)
			wx := fx - float64(x0)

			o00 := y0*src.Stride + x0*4
			o10 := y0*src.Stride + x1*4
			o01 := y1*src.Stride + x0*4
			o11 := y1*src.Stride + x1*4
			do := y*dst.Stride + x*4
			for ch := 0; ch < 4; ch++ {
				top := float64(src.Pix[o00+ch])*(1-wx) + float64(src.Pix[o10+ch])*wx
				bot := float64(src.Pix[o01+ch])*(1-wx) + float64(src.Pix[o11+ch])*wx
				dst.Pix[do+ch] = byte(min(255, max(0, int(math.Round(top*(1-wy)+bot*wy)))))
			}
		}
	}
	return dst
}
