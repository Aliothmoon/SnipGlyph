//go:build windows

package viewer

import (
	"encoding/base64"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgview"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// drawPixelGrid renders crisp 1px pixel boundaries when physical zoom >= 800%.
func (v *Window) drawPixelGrid(c *gfx.Canvas, st, dr gfx.Rect, dw, dh int, th *theme.Theme) {
	if !v.showPixelGrid || v.camera.Zoom < 8.0 || dw <= 0 || dh <= 0 {
		return
	}
	stepX := dr.W / float32(dw)
	stepY := dr.H / float32(dh)
	if stepX < 6 || stepY < 6 {
		return
	}
	cx0, cy0 := max(st.X, dr.X), max(st.Y, dr.Y)
	cx1, cy1 := min(st.Right(), dr.Right()), min(st.Bottom(), dr.Bottom())
	if cx1 <= cx0 || cy1 <= cy0 {
		return
	}
	col := gfx.RGBA(255, 255, 255, 0.22)
	if !th.Dark {
		col = gfx.RGBA(0, 0, 0, 0.18)
	}
	colStart := max(0, int(math.Floor(float64((cx0-dr.X)/stepX))))
	colEnd := min(dw, int(math.Ceil(float64((cx1-dr.X)/stepX))))
	for ix := colStart; ix <= colEnd; ix++ {
		x := dr.X + float32(ix)*stepX
		if x >= cx0 && x <= cx1 {
			c.Line(x, cy0, x, cy1, col, 1, false)
		}
	}
	rowStart := max(0, int(math.Floor(float64((cy0-dr.Y)/stepY))))
	rowEnd := min(dh, int(math.Ceil(float64((cy1-dr.Y)/stepY))))
	for iy := rowStart; iy <= rowEnd; iy++ {
		y := dr.Y + float32(iy)*stepY
		if y >= cy0 && y <= cy1 {
			c.Line(cx0, y, cx1, y, col, 1, false)
		}
	}
}

// drawLoupe renders the hold-Z floating 4x pixel magnifier near the cursor with crosshair & #RRGGBB readout.
func (v *Window) drawLoupe(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	if !v.loupeActive || !v.hoverInStage {
		return
	}
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 {
		return
	}
	dw, dh := v.xform.DisplaySize(rw, rh)
	dpi := c.DPI()
	ix, iy, inside := v.camera.ScreenToImage(v.hoverX, v.hoverY, st, float32(dw), float32(dh), dpi)
	if !inside {
		return
	}

	const size = float32(156)
	const offset = float32(22)
	lx := v.hoverX + offset
	ly := v.hoverY + offset
	if lx+size > st.Right()-8 {
		lx = v.hoverX - offset - size
	}
	if ly+size+28 > st.Bottom()-8 {
		ly = v.hoverY - offset - size - 28
	}
	lr := gfx.Rect{X: lx, Y: ly, W: size, H: size}

	loupeCam := v.camera
	loupeCam.Zoom = min(64.0, max(4.0, v.camera.Zoom*3.0))
	scale := loupeCam.DIPPerImagePx(dpi)
	loupeCam.PanX = (float32(dw)*0.5 - ix) * scale
	loupeCam.PanY = (float32(dh)*0.5 - iy) * scale

	c.FillRoundedRect(lr, 10, th.Palette.Flyout)
	c.PushClip(lr)
	v.checker.Draw(c, v.win.Surface(), lr, th.Dark, 8)
	v.imgSurf.Draw(c, v.win.Surface(), lr, &loupeCam, v.xform, imgview.RenderOptions{
		NearestThreshold: 1.0,
		ColorManagement:  v.settings.ColorManagement,
	})
	cx, cy := lr.X+lr.W*0.5, lr.Y+lr.H*0.5
	c.Line(cx-12, cy, cx+12, cy, gfx.RGBA(0, 0, 0, 0.7), 2.5, false)
	c.Line(cx, cy-12, cx, cy+12, gfx.RGBA(0, 0, 0, 0.7), 2.5, false)
	c.Line(cx-12, cy, cx+12, cy, gfx.RGB(255, 255, 255), 1.2, false)
	c.Line(cx, cy-12, cx, cy+12, gfx.RGB(255, 255, 255), 1.2, false)
	c.PopClip()
	c.StrokeRoundedRect(lr, 10, th.Palette.Accent, 2)

	hudR := gfx.Rect{X: lr.X, Y: lr.Bottom() + 4, W: lr.W, H: 22}
	c.FillRoundedRect(hudR, 5, gfx.RGBA(18, 20, 24, 0.88))
	hudTxt := v.hoverInfo
	if hudTxt == "" {
		hudTxt = fmt.Sprintf("(%d, %d)", int(ix), int(iy))
	}
	c.DrawText(hudTxt, hudR, gfx.TextStyle{
		Family:  th.FontMono,
		Size:    11,
		Weight:  com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
		Align:   gfx.AlignCenter,
		VAlign:  gfx.VAlignCenter,
		Tabular: true,
	}, gfx.RGB(255, 255, 255))
}

// drawRuler renders the U-key Pixel Measure / Ruler line, endpoint reticles, and ΔX/ΔY/Dist/Angle pill.
func (v *Window) drawRuler(c *gfx.Canvas, st, dr gfx.Rect, dw, dh int, th *theme.Theme) {
	if !v.rulerMode || dw <= 0 || dh <= 0 {
		return
	}
	badgeR := gfx.Rect{X: st.X + (st.W-230)*0.5, Y: st.Y + 10, W: 230, H: 24}
	c.FillRoundedRect(badgeR, 12, th.Palette.Accent.WithAlpha(0.9))
	drawTxt(c, th, i18n.Tr("像素标尺模式 · 拖动测量 · Esc 退出"), badgeR, 11.5, 600, th.Palette.OnAccent, gfx.AlignCenter, gfx.VAlignCenter, false)

	if !v.rulerHasLine {
		return
	}
	toScreen := func(ix, iy float32) (float32, float32) {
		return dr.X + ix*(dr.W/float32(dw)), dr.Y + iy*(dr.H/float32(dh))
	}
	x0, y0 := toScreen(v.rulerX0, v.rulerY0)
	x1, y1 := toScreen(v.rulerX1, v.rulerY1)

	c.PushClip(st)
	c.Line(x0, y0, x1, y1, gfx.RGBA(0, 0, 0, 0.65), 3.2, true)
	c.Line(x0, y0, x1, y1, th.Palette.Accent, 1.8, true)
	c.FillRoundedRect(gfx.Rect{X: x0 - 4, Y: y0 - 4, W: 8, H: 8}, 4, gfx.RGB(255, 255, 255))
	c.StrokeRoundedRect(gfx.Rect{X: x0 - 4, Y: y0 - 4, W: 8, H: 8}, 4, th.Palette.Accent, 1.5)
	c.FillRoundedRect(gfx.Rect{X: x1 - 4, Y: y1 - 4, W: 8, H: 8}, 4, gfx.RGB(255, 255, 255))
	c.StrokeRoundedRect(gfx.Rect{X: x1 - 4, Y: y1 - 4, W: 8, H: 8}, 4, th.Palette.Accent, 1.5)

	dx := v.rulerX1 - v.rulerX0
	dy := v.rulerY1 - v.rulerY0
	dist := math.Hypot(float64(dx), float64(dy))
	angle := math.Atan2(float64(-dy), float64(dx)) * 180.0 / math.Pi
	lbl := fmt.Sprintf("ΔX %.0f · ΔY %.0f · %.1f px · %.1f°", math.Abs(float64(dx)), math.Abs(float64(dy)), dist, angle)

	mx := (x0+x1)*0.5 - 115
	my := (y0+y1)*0.5 - 28
	if mx < st.X+8 {
		mx = st.X + 8
	}
	if mx+230 > st.Right()-8 {
		mx = st.Right() - 238
	}
	if my < st.Y+40 {
		my = (y0+y1)*0.5 + 14
	}
	pillR := gfx.Rect{X: mx, Y: my, W: 230, H: 24}
	c.FillRoundedRect(pillR, 6, gfx.RGBA(18, 20, 24, 0.88))
	c.StrokeRoundedRect(pillR, 6, th.Palette.Accent.WithAlpha(0.8), 1)
	c.DrawText(lbl, pillR, gfx.TextStyle{
		Family:  th.FontMono,
		Size:    11,
		Weight:  com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
		Align:   gfx.AlignCenter,
		VAlign:  gfx.VAlignCenter,
		Tabular: true,
	}, gfx.RGB(255, 255, 255))
	c.PopClip()
}

func (v *Window) actionToggleLockView() {
	if v.camera.Mode == imgview.ZoomLock && v.camera.LockPan {
		v.camera.Mode = imgview.ParseZoomMode(v.settings.DefaultZoomMode)
		v.camera.LockPan = false
		v.toast(i18n.Tr("已解除缩放与位置锁定"))
	} else {
		v.camera.Mode = imgview.ZoomLock
		v.camera.LockPan = true
		v.toast(i18n.Tr("已锁定缩放与平移位置"))
	}
	v.win.Invalidate()
}

func (v *Window) actionScanBarcode() {
	img := v.currentBakedNRGBA()
	if img == nil {
		return
	}
	if v.cb.OnScanBarcode != nil {
		v.cb.OnScanBarcode(img)
		return
	}
	v.toast(i18n.Tr("条码识别功能未连接"))
}

func (v *Window) actionToggleRuler() {
	v.rulerMode = !v.rulerMode
	v.rulerDragging = false
	if !v.rulerMode {
		v.rulerHasLine = false
		v.win.SetCursor(host.CursorArrow)
	}
	v.win.Invalidate()
}

func (v *Window) actionAdjustOpacity(deltaPct int) {
	if v.winOpacityPct == 0 {
		v.winOpacityPct = 100
	}
	nv := v.winOpacityPct + deltaPct
	if nv < 20 {
		nv = 20
	}
	if nv > 100 {
		nv = 100
	}
	if nv == v.winOpacityPct {
		return
	}
	v.winOpacityPct = nv
	alpha := uint8(math.Round(float64(nv) * 255.0 / 100.0))
	v.win.SetOpacity(alpha)
	v.toast(i18n.Trf("窗口不透明度 %d%%", nv))
	v.win.Invalidate()
}

func (v *Window) actionToggleClickThrough() {
	v.setClickThrough(!v.clickThrough)
}

func (v *Window) setClickThrough(on bool) {
	if v.clickThrough == on {
		return
	}
	v.clickThrough = on
	if v.clickThrough && !v.topMost {
		v.topMost = true
		v.win.SetTopMost(true)
	}
	v.win.SetClickThrough(v.clickThrough)
	if v.clickThrough {
		v.openClickThroughBar()
		v.toast(i18n.Tr("已开启鼠标穿透模式（点击顶部悬浮条可退出）"))
	} else {
		v.closeClickThroughBar()
		v.toast(i18n.Tr("已关闭鼠标穿透模式"))
	}
	v.win.Invalidate()
}

func (v *Window) openClickThroughBar() {
	v.closeClickThroughBar()
	if v.win == nil || v.win.Closed() {
		return
	}
	th := theme.Current()
	var mb *host.Window
	exitBtn := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Eye, Text: i18n.Tr("退出穿透")}
	exitBtn.OnClick = func() {
		if !v.closed {
			v.setClickThrough(false)
		}
	}

	mb, _ = host.NewWindow(host.WindowConfig{
		Title:       i18n.Tr("穿透控制"),
		WidthDIP:    112,
		HeightDIP:   30,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		NoActivate:  true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnEvent: func(ev host.Event) {
			if c, d := exitBtn.HandleEvent(mb, ev, theme.Current()); c || d {
				mb.Invalidate()
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			exitBtn.Bounds = gfx.Rect{X: 3, Y: 3, W: c.Width() - 6, H: c.Height() - 6}
			return exitBtn.Draw(c, theme.Current(), now)
		},
	})
	if mb != nil {
		host.SetExcludedFromCapture(mb.HWND(), true)
		v.clickThroughBar = mb
		wb := v.win.BoundsPx()
		dpi := float32(v.win.DPI())
		bw := int(math.Round(112.0 * float64(dpi) / 96.0))
		mb.SetPosition(wb.Min.X+(wb.Dx()-bw)/2, wb.Min.Y+8)
		mb.FadeShow(false, th.ReducedMotion)
	}
}

func (v *Window) closeClickThroughBar() {
	if v.clickThroughBar != nil && !v.clickThroughBar.Closed() {
		v.clickThroughBar.Close()
	}
	v.clickThroughBar = nil
}

func (v *Window) actionCopyEncoded(mode string) {
	img := v.currentBakedNRGBA()
	if img == nil {
		return
	}
	title := strings.TrimSuffix(v.curEntry.Title, filepath.Ext(v.curEntry.Title))
	if title == "" {
		title = "image"
	}
	go func() {
		res, err := save.Export(save.ExportSource{Image: img}, save.DefaultExportOptions(save.FormatPNG))
		if err != nil {
			v.toast(i18n.Tr("编码失败: ") + err.Error())
			return
		}
		b64 := base64.StdEncoding.EncodeToString(res.Data)
		var out string
		var msg string
		switch mode {
		case "base64":
			out = b64
			msg = i18n.Tr("已复制 Base64 编码")
		case "markdown":
			out = fmt.Sprintf("![%s](data:image/png;base64,%s)", title, b64)
			msg = i18n.Tr("已复制 Markdown 图片链接")
		default:
			out = "data:image/png;base64," + b64
			msg = i18n.Tr("已复制 DataURL")
		}
		winclip.SetTextAsync(out, winclip.WriteOptions{}, func(cerr error) {
			if cerr == nil {
				v.toast(msg)
			}
		})
	}()
}

func (v *Window) actionExtractAllFrames() {
	if len(v.curRawBytes) == 0 || v.imgSurf.Anim() == nil {
		v.toast(i18n.Tr("当前不是可导出的动态图像"))
		return
	}
	rawSnap := append([]byte(nil), v.curRawBytes...)
	initDir := v.col.Dir()
	stem := strings.TrimSuffix(filepath.Base(v.curEntry.Title), filepath.Ext(v.curEntry.Title))
	if stem == "" {
		stem = "anim"
	}
	owner := v.win.HWND()
	go func() {
		dir, ok, err := save.ShowFolderPickerDialog(owner, initDir, i18n.Tr("选择动图帧导出目录"))
		if err != nil || !ok || dir == "" {
			return
		}
		stream, err := imgcodec.OpenAnimBytes(rawSnap)
		if err != nil {
			v.toast(i18n.Tr("无法解析动图帧：") + err.Error())
			return
		}
		defer stream.Close()
		total := max(1, stream.FrameCount())
		written := 0
		for i := 0; i < total; i++ {
			fr, ferr := stream.Seek(i)
			if ferr != nil || fr.Width <= 0 || fr.Height <= 0 || len(fr.BGRA) < fr.Width*fr.Height*4 {
				continue
			}
			nrgba := (&imgcodec.DecodedImage{Width: fr.Width, Height: fr.Height, Stride: fr.Width * 4, PremulBGRA: fr.BGRA}).ToNRGBA()
			res, eerr := save.Export(save.ExportSource{Image: nrgba}, save.DefaultExportOptions(save.FormatPNG))
			if eerr != nil {
				continue
			}
			dst := filepath.Join(dir, fmt.Sprintf("%s_%04d.png", stem, i+1))
			if os.WriteFile(dst, res.Data, 0o644) == nil {
				written++
			}
		}
		v.toast(i18n.Trf("已导出 %d 帧至 %s", written, filepath.Base(dir)))
	}()
}

func (v *Window) actionOpenInExternalEditor(slot int) {
	eds := v.cachedEditors()
	if slot < 0 || slot >= len(eds) {
		return
	}
	ed := eds[slot]
	diskPath := v.curEntry.Path
	var fallback *image.NRGBA
	if diskPath == "" {
		fallback = v.currentBakedNRGBA()
	}
	go func() {
		if err := LaunchExternalEditor(ed, diskPath, fallback); err != nil {
			v.toast(i18n.Tr("启动外部程序失败：") + err.Error())
		} else {
			v.toast(i18n.Trf("已在 %s 中打开", ed.Name))
		}
	}()
}

func (v *Window) cachedEditors() []ExternalEditor {
	if !v.editorsLoaded {
		v.editors = DiscoverExternalEditors(v.settings.ExternalEditors)
		v.editorsLoaded = true
	}
	return v.editors
}

func (v *Window) refreshDominantPaletteAsync(gen uint64, dec *imgcodec.DecodedImage) {
	v.paletteColors = nil
	v.paletteRects = nil
	if dec == nil || dec.Width <= 0 || dec.Height <= 0 || len(dec.PremulBGRA) < dec.Height*dec.Stride || !native.Available() {
		return
	}
	// Subsample directly from immutable PremulBGRA inside a background goroutine (<=80 KB, 0 ms UI stall!).
	go func() {
		w, h := dec.Width, dec.Height
		total := w * h
		step := 1
		if total > 20_000 {
			step = int(math.Sqrt(float64(total) / 20_000.0))
			if step < 1 {
				step = 1
			}
		}
		est := ((w + step - 1) / step) * ((h + step - 1) / step)
		rgba := make([]byte, 0, est*4)
		for y := 0; y < h; y += step {
			row := dec.PremulBGRA[y*dec.Stride : y*dec.Stride+w*4]
			for x := 0; x < w; x += step {
				o := x * 4
				a := row[o+3]
				if a < 32 {
					continue
				}
				b, g, r := row[o], row[o+1], row[o+2]
				if a < 255 {
					ia := uint32(a)
					r = uint8(min(255, int(uint32(r)*255/ia)))
					g = uint8(min(255, int(uint32(g)*255/ia)))
					b = uint8(min(255, int(uint32(b)*255/ia)))
				}
				rgba = append(rgba, r, g, b, 255)
			}
		}
		count := len(rgba) / 4
		if count == 0 {
			return
		}
		pal, err := native.DominantPaletteRGBA(rgba, count, 1, 5)
		if err != nil || len(pal) == 0 {
			return
		}
		host.Post(func() {
			if v.closed || v.loadGen.Load() != gen {
				return
			}
			v.paletteColors = pal
			v.win.Invalidate()
		})
	}()
}

func (v *Window) actionWallpaperPos(pos WallpaperPosition, label string) {
	if v.curEntry.Path == "" {
		return
	}
	p := v.curEntry.Path
	go func() {
		if err := SetDesktopWallpaperPos(p, pos); err != nil {
			v.toast(i18n.Tr("设置壁纸失败：") + err.Error())
		} else {
			v.toast(i18n.Tr("已设为桌面壁纸：") + label)
		}
	}()
}
