//go:build windows

package capture

import (
	"fmt"
	"image/color"
	"math"
	"strings"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/shellexec"
)

// 7 grouped annotation tool slots matching clean single-row Icon Toolbar design.
var toolbarSlotGroups = [7][]annotate.ToolKind{
	{annotate.ToolGeometry, annotate.ToolSpotlight},
	{annotate.ToolPencil, annotate.ToolHighlighter},
	{annotate.ToolArrow, annotate.ToolBrokenLine, annotate.ToolMagnifier},
	{annotate.ToolText, annotate.ToolWatermark},
	{annotate.ToolSerial},
	{annotate.ToolMosaic, annotate.ToolAutoMosaic},
	{annotate.ToolEraser},
}

func toolMeta(t annotate.ToolKind, geoShape annotate.GeometryShape) (icons.ID, string, string) {
	switch t {
	case annotate.ToolGeometry:
		if geoShape == annotate.ShapeEllipse {
			return icons.Ellipse, i18n.Tr("椭圆 / 矩形"), "Shift+1"
		}
		return icons.Rect, i18n.Tr("矩形 / 椭圆"), "Shift+1"
	case annotate.ToolSpotlight:
		return icons.Spotlight, i18n.Tr("聚光灯高亮"), "Shift+0"
	case annotate.ToolPencil:
		return icons.Pencil, i18n.Tr("自由铅笔"), "Shift+5"
	case annotate.ToolHighlighter:
		return icons.Highlighter, i18n.Tr("荧光马克笔"), "Shift+6"
	case annotate.ToolArrow:
		return icons.Arrow, i18n.Tr("箭头标注"), "Shift+3"
	case annotate.ToolBrokenLine:
		return icons.Polyline, i18n.Tr("直线 / 折线"), "Shift+2"
	case annotate.ToolMagnifier:
		return icons.Magnifier, i18n.Tr("局部放大镜"), "Shift+="
	case annotate.ToolText:
		return icons.Text, i18n.Tr("文字标注"), "Shift+8"
	case annotate.ToolWatermark:
		return icons.Watermark, i18n.Tr("水印图章"), "Shift+-"
	case annotate.ToolSerial:
		return icons.Serial, i18n.Tr("步骤序号"), "Shift+4"
	case annotate.ToolMosaic:
		return icons.Mosaic, i18n.Tr("马赛克 / 模糊"), "Shift+7"
	case annotate.ToolAutoMosaic:
		return icons.AutoMosaic, i18n.Tr("智能隐私打码"), "Shift+["
	case annotate.ToolEraser:
		return icons.Eraser, i18n.Tr("橡皮擦"), "Shift+9"
	default:
		return icons.Cursor, "", ""
	}
}

// cleanCommonPalette returns the 6 crisp high-contrast annotation colors (+ Purple/Orange)
// with Coral Red first.
func cleanCommonPalette() []color.NRGBA {
	return []color.NRGBA{
		{R: 216, G: 74, B: 47, A: 255},   // Coral Red
		{R: 227, G: 195, B: 99, A: 255},  // Warm Gold
		{R: 106, G: 172, B: 97, A: 255},  // Sage Green
		{R: 4, G: 133, B: 247, A: 255},   // Brand Accent Blue
		{R: 138, G: 66, B: 245, A: 255},  // Violet
		{R: 25, G: 25, B: 25, A: 255},    // Charcoal Black
		{R: 255, G: 255, B: 255, A: 255}, // Pure White
	}
}

type tbSurfaceTheme struct {
	cardBg     gfx.Color
	cardBorder gfx.Color
	divider    gfx.Color
	fg         gfx.Color
	fgMuted    gfx.Color
	fgDisabled gfx.Color
	hoverBg    gfx.Color
	activeBg   gfx.Color
	accent     gfx.Color
	danger     gfx.Color
	success    gfx.Color
}

// accent is the theme's accent, so the capture overlay matches the rest of the app.
func (s *interactiveSession) accent() gfx.Color {
	if s.th != nil {
		return s.th.Palette.Accent
	}
	return gfx.Hex(0x0485F7, 1)
}

// hudAccent is the accent tuned for the HUD pills that stay dark in the light theme too.
func (s *interactiveSession) hudAccent() gfx.Color { return theme.AccentOnDark(s.accent()) }

func (s *interactiveSession) toolbarTheme(alpha float32) tbSurfaceTheme {
	return toolbarThemeFor(s.th, alpha)
}

// DragHUDOpacity is how opaque the toolbars over a region (the screenshot toolbar, the
// recording setup bar) stay while the user drags the region or draws in it, so they don't
// hide what is being framed.
const DragHUDOpacity = 0.18

// hudOpacityTarget is the opacity the HUD is heading to: DragHUDOpacity while the region
// is dragged or drawn in, else opaque. Hit tests go by it; drawing eases toward it.
func (s *interactiveSession) hudOpacityTarget() float32 {
	if s.drawingAnn {
		if !(s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && !s.pressed) {
			return DragHUDOpacity
		}
	}
	if s.pressed && s.dragging && !s.tbDragging {
		return DragHUDOpacity
	}
	return 1.0
}

func (s *interactiveSession) anyPanelContains(x, y int) bool {
	if s.hudOpacityTarget() < 0.5 {
		return false
	}
	return (!s.infoPanelR.Empty() && s.infoPanelR.Contains(x, y)) ||
		(!s.tbPanelR.Empty() && s.tbPanelR.Contains(x, y)) ||
		(!s.propPanelR.Empty() && s.propPanelR.Contains(x, y)) ||
		(!s.popPanelR.Empty() && s.popPanelR.Contains(x, y))
}

func (s *interactiveSession) drawCard(cv *gfx.Canvas, r Rect, ox, oy int, rad float32, tt tbSurfaceTheme, shadowAlpha float32) {
	paintCard(cv, gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top + oy), W: float32(r.Dx()), H: float32(r.Dy())}, rad, tt, shadowAlpha)
}

func (s *interactiveSession) drawIconCell(cv *gfx.Canvas, r Rect, ox, oy int, ic icons.ID, active, hovered, disabled, danger bool, fgOverride gfx.Color, tt tbSurfaceTheme) {
	fr := gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top + oy), W: float32(r.Dx()), H: float32(r.Dy())}
	paintIconCell(cv, fr, s.scale, ic, active, hovered, disabled, danger, fgOverride, tt)
}

// drawHUDStack lays out ShotInfoBar, single-row Icon Toolbar (Layer 0), contextual Property
// Sub-bar (Layer 1), open Split/More Popover, and Hover Tooltip with strict active-monitor
// clamping and zero overlap!
func (s *interactiveSession) drawHUDStack(cv *gfx.Canvas, sel Rect, ox, oy int) {
	alpha := s.hudDrawOpacity()
	tt := s.toolbarTheme(alpha)
	mon := s.monitorForRect(sel)
	sc := s.scale

	// 1. Top-Left ShotInfoBar
	s.drawInfoBar(cv, sel, mon, ox, oy, tt, alpha)

	if s.stage != stagePreSelect {
		s.drawQRCanvasMarker(cv, sel, ox, oy, tt, alpha)
	}

	if s.stage == stagePreSelect {
		return
	}

	// 2. Single-Row Primary Icon Toolbar (Layer 0): the buttons placed on it, then cancel and copy.
	var tb tbScratch
	cells, totalW, barH := tb.barCells(s.toolbar, shotbar.Count(s.toolbar, shotbar.InMore) > 0, sc)

	hasPropBar := (s.stage == stageAnnotating && s.activeTool != annotate.ToolNone) || s.doc.Selected() != nil
	propH := 0
	propGap := int(5 * sc)
	if hasPropBar {
		propH = int(36 * sc)
	}

	barR, flippedAbove := s.placeToolbarBar(sel, mon, totalW, barH, hasPropBar, propH, propGap)
	s.tbPanelR = barR
	s.drawCard(cv, barR, ox, oy, 8*sc, tt, 0.42*alpha)
	slotAnchors, moreAnchor := s.drawToolbarCells(cv, cells, barR, ox, oy, tt)

	// 3. Context-Sensitive Secondary Property Sub-bar (Layer 1)
	if hasPropBar {
		propY := barR.Bottom + propGap
		if flippedAbove {
			propY = barR.Top - propGap - propH
		}
		s.drawPropertySubBar(cv, barR, propY, propH, mon, ox, oy, tt, alpha)
	}

	// 4. Open Split-Button Sub-Tool Menu or More (⋯) Menu
	if s.openSlotMenu >= 0 && s.openSlotMenu < len(toolbarSlotGroups) && !slotAnchors[s.openSlotMenu].Empty() {
		s.drawSlotSubMenu(cv, slotAnchors[s.openSlotMenu], toolbarSlotGroups[s.openSlotMenu], flippedAbove, mon, ox, oy, tt, alpha)
	} else if s.moreMenuOpen && !moreAnchor.Empty() {
		s.drawMoreActionsMenu(cv, moreAnchor, flippedAbove, mon, ox, oy, tt, alpha)
	} else if s.tbCtxMenu {
		s.drawToolbarCtxMenu(cv, mon, ox, oy, tt, alpha)
	}

	// 5. Instant Hover Tooltip ("功能名称  [快捷键]") on top of everything!
	if alpha > 0.5 && s.hoverBtnID != "" && !s.tbDragging {
		if hb, ok := s.findButtonByID(s.hoverBtnID); ok && hb.label != "" {
			s.drawHoverTooltip(cv, hb, mon, ox, oy, tt)
		}
	}
}

// placeToolbarBar places the w×h toolbar for selection sel on monitor mon: where the user
// pinned it, else under the selection, else above it, else docked inside its bottom; clear
// of the info bar. The property bar, propH high and propGap off the bar when hasPropBar,
// goes with it; flippedAbove reports whether it and the menus open above the bar.
func (s *interactiveSession) placeToolbarBar(sel, mon Rect, w, h int, hasPropBar bool, propH, propGap int) (bar Rect, flippedAbove bool) {
	sc := s.scale
	margin := int(8 * sc)
	gap := int(7 * sc)
	stackH := h
	if hasPropBar {
		stackH += propGap + propH
	}

	var x, y int
	if s.tbPinnedPos {
		x = min(max(s.tbPosX, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))
		y = min(max(s.tbPosY, mon.Top+margin), max(mon.Top+margin, mon.Bottom-stackH-margin))
		return Rect{x, y, x + w, y + h}, false
	}
	x = min(max(sel.Right-w, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))
	belowY := sel.Bottom + s.border + gap
	if !s.infoPanelR.Empty() && s.infoPanelR.Top >= sel.Bottom && rectsOverlapX(x, w, s.infoPanelR.Left, s.infoPanelR.Dx()) {
		belowY = max(belowY, s.infoPanelR.Bottom+gap)
	}
	if belowY+stackH <= mon.Bottom-margin {
		return Rect{x, belowY, x + w, belowY + h}, false
	}
	// Flip ABOVE selection (avoiding ShotInfoBar if above!)
	aboveTop := sel.Top - s.border - gap
	if !s.infoPanelR.Empty() && s.infoPanelR.Bottom <= sel.Top && rectsOverlapX(x, w, s.infoPanelR.Left, s.infoPanelR.Dx()) {
		aboveTop = min(aboveTop, s.infoPanelR.Top-gap)
	}
	if aboveTop-stackH >= mon.Top+margin {
		y = aboveTop - h
		return Rect{x, y, x + w, y + h}, true
	}
	// Fullscreen / tall selection: dock inside bottom-right of monitor/selection, away from top-left InfoBar!
	inBottom := min(sel.Bottom, mon.Bottom) - margin
	y = max(mon.Top+margin, inBottom-h)
	flippedAbove = hasPropBar
	if !s.infoPanelR.Empty() && (Rect{x, y - propH - propGap, x + w, y + h}).Intersect(s.infoPanelR).area() > 0 {
		y = min(mon.Bottom-h-margin, s.infoPanelR.Bottom+gap)
		flippedAbove = false
	}
	return Rect{x, y, x + w, y + h}, flippedAbove
}

// drawToolbarCells draws the toolbar's cells in bar and adds their hit buttons. It returns
// where each drawing tool group's button and More are, to open their menus under; an empty
// Rect for one not on the bar.
func (s *interactiveSession) drawToolbarCells(cv *gfx.Canvas, cells []tbCell, bar Rect, ox, oy int, tt tbSurfaceTheme) (slotAnchors [len(toolbarSlotGroups)]Rect, moreAnchor Rect) {
	sc := s.scale
	for _, c := range cells {
		r := c.r.Add(bar.Left, bar.Top)
		switch c.kind {
		case cellGrip:
			s.toolbarButtons = append(s.toolbarButtons, hitButton{
				rect: r, id: "tb:grip", label: i18n.Tr("拖拽移动工具栏 (双击复位，右键自定义)"), icon: icons.GripDots,
			})
			icons.Draw(cv, icons.GripDots, gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top+oy) + 6*sc, W: float32(r.Dx()), H: float32(r.Dy()) - 12*sc}, tt.fgMuted)
		case cellDivider:
			s.drawVertDivider(cv, r.Left+r.Dx()/2, bar.Top, bar.Dy(), ox, oy, tt.divider)
		case cellSlot:
			// Each drawing tool group shows the tool last picked from it.
			curTool := s.slotTools[c.slot]
			if curTool == annotate.ToolNone {
				curTool = toolbarSlotGroups[c.slot][0]
			}
			ic, lbl, hk := toolMeta(curTool, s.geoShape)
			isActive := s.stage == stageAnnotating && s.activeTool == curTool
			id := slotIDs[c.slot]
			slotAnchors[c.slot] = r
			s.toolbarButtons = append(s.toolbarButtons, hitButton{
				rect: r, id: id, label: lbl, shortcut: hk, icon: ic, active: isActive, tool: curTool,
			})
			s.drawIconCell(cv, r, ox, oy, ic, isActive, s.hoverBtnID == id, false, false, gfx.Color{}, tt)
		case cellChevron:
			cid := chevIDs[c.slot]
			s.toolbarButtons = append(s.toolbarButtons, hitButton{
				rect: r, id: cid, label: i18n.Tr("展开更多此类工具"), icon: icons.ChevronDown, active: s.openSlotMenu == c.slot,
			})
			cfr := gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top + oy), W: float32(r.Dx()), H: float32(r.Dy())}
			paintChevron(cv, cfr, sc, s.hoverBtnID == cid || s.openSlotMenu == c.slot, tt)
		case cellButton:
			b := toolbarButton(c.item)
			var active, disabled, danger bool
			var fg gfx.Color
			switch c.item {
			case shotbar.Undo:
				disabled = !s.doc.CanUndo()
			case shotbar.Redo:
				disabled = !s.doc.CanRedo()
			case shotbar.More:
				active = s.moreMenuOpen
				moreAnchor = r
			case tailCancel:
				danger = true
			case tailCopy:
				fg = tt.success
			}
			s.toolbarButtons = append(s.toolbarButtons, hitButton{
				rect: r, id: b.hitID, label: b.label, shortcut: b.hk, icon: b.icon, active: active, disabled: disabled, danger: danger, action: b.action,
			})
			s.drawIconCell(cv, r, ox, oy, b.icon, active, s.hoverBtnID == b.hitID, disabled, danger, fg, tt)
		}
	}
	return slotAnchors, moreAnchor
}

func rectsOverlapX(x1, w1, x2, w2 int) bool {
	return x1 < x2+w2 && x1+w1 > x2
}

func (s *interactiveSession) drawVertDivider(cv *gfx.Canvas, x, barY, barH, ox, oy int, col gfx.Color) {
	pad := float32(10) * s.scale
	fx := float32(x+ox) + 0.5
	cv.Line(fx, float32(barY+oy)+pad, fx, float32(barY+barH+oy)-pad, col, 1, false)
}

// drawQRCanvasMarker paints a subtle clickable dot over an asynchronously detected QR code
// inside the active selection and opens a compact Copy / Open-URL bubble when clicked.
func (s *interactiveSession) drawQRCanvasMarker(cv *gfx.Canvas, sel Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	txt, pt, open := s.getQRHit()
	if txt == "" || !sel.Contains(pt.X, pt.Y) {
		return
	}
	sc := s.scale
	rad := float32(9 * sc)
	cx := float32(pt.X + ox)
	cy := float32(pt.Y + oy)
	dotR := Rect{
		Left:   pt.X - int(rad+4),
		Top:    pt.Y - int(rad+4),
		Right:  pt.X + int(rad+4),
		Bottom: pt.Y + int(rad+4),
	}
	s.infoButtons = append(s.infoButtons, hitButton{id: "qr:dot", label: i18n.Tr("复制二维码"), rect: dotR})
	cv.FillCircle(cx, cy, rad+3, tt.accent.WithAlpha(0.24*alpha))
	cv.FillCircle(cx, cy, rad, tt.accent.WithAlpha(0.95*alpha))
	cv.StrokeCircle(cx, cy, rad, gfx.RGBA(255, 255, 255, 0.92*alpha), float32(1.5*sc))
	cv.FillCircle(cx, cy, rad*0.32, gfx.RGBA(255, 255, 255, alpha))

	if !open {
		return
	}
	safeURL := IsSafeHTTPURL(txt)
	btnH := int(28 * sc)
	pad := int(6 * sc)
	copyW := int(62 * sc)
	openW := int(74 * sc)
	bubW := pad*2 + copyW
	if safeURL {
		bubW += int(6*sc) + openW
	}
	bubH := btnH + pad*2
	bx := pt.X + int(rad+8)
	by := pt.Y - bubH/2
	mon := s.monitorForPoint(pt.X, pt.Y)
	if bx+bubW > mon.Right-8 {
		bx = pt.X - int(rad+8) - bubW
	}
	by = max(mon.Top+8, min(mon.Bottom-bubH-8, by))
	bubR := Rect{Left: bx, Top: by, Right: bx + bubW, Bottom: by + bubH}
	s.drawCard(cv, bubR, ox, oy, 8, tt, 0.22)

	cR := Rect{Left: bx + pad, Top: by + pad, Right: bx + pad + copyW, Bottom: by + pad + btnH}
	s.infoButtons = append(s.infoButtons, hitButton{id: "qr:copy", label: i18n.Tr("复制二维码"), rect: cR})
	cRectF := gfx.Rect{X: float32(cR.Left + ox), Y: float32(cR.Top + oy), W: float32(cR.Dx()), H: float32(cR.Dy())}
	cv.FillRoundedRect(cRectF, 6, tt.accent)
	s.drawText(i18n.Tr("复制"), s.tfSmall, cRectF, gfx.RGBA(255, 255, 255, 1))

	if safeURL {
		oR := Rect{Left: cR.Right + int(6*sc), Top: by + pad, Right: cR.Right + int(6*sc) + openW, Bottom: by + pad + btnH}
		s.infoButtons = append(s.infoButtons, hitButton{id: "qr:open", label: i18n.Tr("打开链接"), rect: oR})
		oRectF := gfx.Rect{X: float32(oR.Left + ox), Y: float32(oR.Top + oy), W: float32(oR.Dx()), H: float32(oR.Dy())}
		cv.FillRoundedRect(oRectF, 6, tt.hoverBg)
		cv.StrokeRoundedRect(oRectF, 6, tt.cardBorder, 1)
		s.drawText(i18n.Tr("打开链接"), s.tfSmall, oRectF, tt.fg)
	}
}

func (s *interactiveSession) drawInfoBar(cv *gfx.Canvas, sel, mon Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	sc := s.scale
	h := int(30 * sc)
	gap := int(6 * sc)
	margin := int(6 * sc)

	wVal, hVal := sel.Dx(), sel.Dy()
	unit := "px"
	if s.useDP {
		wVal = int(math.Round(float64(wVal) / float64(sc)))
		hVal = int(math.Round(float64(hVal) / float64(sc)))
		unit = "dp"
	}
	dimLabel := fmt.Sprintf("%d × %d %s", wVal, hVal, unit)
	if s.lockAspect && s.aspectLabel != "" {
		dimLabel += " · " + s.aspectLabel
	}
	dimW := max(int(92*sc), int(s.measureTextWidth(dimLabel, s.tfMono))+int(18*sc))

	type infoIconSpec struct {
		id       string
		label    string
		shortcut string
		icon     icons.ID
		active   bool
	}
	var iconPills []infoIconSpec
	if s.stage != stagePreSelect {
		iconPills = append(iconPills,
			infoIconSpec{id: "info:colorpick", label: i18n.Tr("选色放大镜模式"), shortcut: "K", icon: icons.Palette, active: s.colorPickMode},
			infoIconSpec{id: "info:cursor", label: i18n.Tr("包含鼠标光标"), shortcut: "`", icon: icons.Cursor, active: s.showCursor},
			infoIconSpec{id: "info:aspect", label: i18n.Tr("锁定宽高比"), icon: icons.Lock, active: s.lockAspect},
			infoIconSpec{id: "info:round", label: i18n.Trf("圆角裁剪 (%dpx)", s.cornerRadius), icon: icons.RoundCorner, active: s.cornerRadius > 0},
			infoIconSpec{id: "info:fx", label: i18n.Tr("边缘特效: ") + effectLabel(s.effect), icon: icons.ShadowEffect, active: s.effect != EffectNone},
			infoIconSpec{id: "info:refresh", label: i18n.Tr("刷新屏幕画面"), shortcut: "F5", icon: icons.Refresh},
		)
		if s.getQRText() != "" {
			iconPills = append(iconPills, infoIconSpec{id: "info:qr", label: i18n.Tr("复制识别到的二维码"), icon: icons.QRCode, active: true})
		}
	}

	cellSz := int(26 * sc)
	totalW := int(8*sc) + dimW
	if len(iconPills) > 0 {
		totalW += int(6*sc) + len(iconPills)*(cellSz+int(2*sc))
	}

	x := min(max(sel.Left, mon.Left+margin), max(mon.Left+margin, mon.Right-totalW-margin))
	y := sel.Top - s.border - gap - h
	if y < mon.Top+margin {
		// On tiny selections near top edge, place below selection instead of covering the tiny selection!
		if sel.Dy() < int(80*sc) && sel.Bottom+s.border+gap+h <= mon.Bottom-margin {
			y = sel.Bottom + s.border + gap
		} else {
			y = max(mon.Top+margin, sel.Top+gap)
		}
	}
	barR := Rect{x, y, x + totalW, y + h}
	s.infoPanelR = barR

	darkPillBg := gfx.RGBA(20, 22, 26, 0.84*alpha)
	fr := gfx.Rect{X: float32(barR.Left + ox), Y: float32(barR.Top + oy), W: float32(barR.Dx()), H: float32(barR.Dy())}
	cv.FillRoundedRect(fr, float32(h)*0.5, darkPillBg)
	cv.StrokeRoundedRect(fr, float32(h)*0.5, gfx.RGBA(255, 255, 255, 0.16*alpha), 1)

	dimR := Rect{x + int(4*sc), y + int(2*sc), x + int(4*sc) + dimW, y + h - int(2*sc)}
	s.infoButtons = append(s.infoButtons, hitButton{rect: dimR, id: "info:unit", label: i18n.Tr("切换 px / dp 单位"), shortcut: "I"})
	if s.hoverBtnID == "info:unit" {
		cv.FillRoundedRect(gfx.Rect{X: float32(dimR.Left + ox), Y: float32(dimR.Top + oy), W: float32(dimR.Dx()), H: float32(dimR.Dy())}, float32(dimR.Dy())*0.5, gfx.RGBA(255, 255, 255, 0.12*alpha))
	}
	s.drawText(dimLabel, s.tfMono, gfx.Rect{X: float32(dimR.Left + ox), Y: float32(dimR.Top + oy), W: float32(dimR.Dx()), H: float32(dimR.Dy())}, gfx.RGBA(255, 255, 255, 0.96*alpha))

	cx := dimR.Right + int(4*sc)
	darkInfoTheme := s.toolbarTheme(alpha)
	if !s.th.Dark {
		// Inside dark translucent ShotInfoBar pill, keep icons crisp white!
		darkInfoTheme.fg = gfx.RGBA(248, 250, 252, 0.95*alpha)
		darkInfoTheme.hoverBg = gfx.RGBA(255, 255, 255, 0.15*alpha)
		darkInfoTheme.activeBg = s.hudAccent().WithAlpha(0.32 * alpha)
		darkInfoTheme.accent = s.hudAccent().MulAlpha(alpha)
	}
	for _, sp := range iconPills {
		br := Rect{cx, y + (h-cellSz)/2, cx + cellSz, y + (h+cellSz)/2}
		s.infoButtons = append(s.infoButtons, hitButton{
			rect: br, id: sp.id, label: sp.label, shortcut: sp.shortcut, icon: sp.icon, active: sp.active,
		})
		s.drawIconCell(cv, br, ox, oy, sp.icon, sp.active, s.hoverBtnID == sp.id, false, false, gfx.Color{}, darkInfoTheme)
		cx += cellSz + int(2*sc)
	}
}

func (s *interactiveSession) drawPropertySubBar(cv *gfx.Canvas, tbR Rect, propY, propH int, mon Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	sc := s.scale
	tool := s.activeTool
	if sel := s.doc.Selected(); sel != nil && tool == annotate.ToolNone {
		tool = sel.Tool
	}
	if tool == annotate.ToolNone {
		return
	}

	type propCtrl struct {
		id      string
		tooltip string
		icon    icons.ID
		text    string
		dotPx   float32
		w       int
		active  bool
		divider bool
		isColor bool
		swatch  color.NRGBA
	}
	var ctrls []propCtrl
	iconW := int(28 * sc)
	dotW := int(24 * sc)
	pillW := int(44 * sc)

	addIcon := func(id, tip string, ic icons.ID, active bool) {
		ctrls = append(ctrls, propCtrl{id: id, tooltip: tip, icon: ic, w: iconW, active: active})
	}
	addText := func(id, tip, txt string, w int, active bool) {
		ctrls = append(ctrls, propCtrl{id: id, tooltip: tip, text: txt, w: w, active: active})
	}
	addDot := func(id, tip string, diam float32, active bool) {
		ctrls = append(ctrls, propCtrl{id: id, tooltip: tip, dotPx: diam, w: dotW, active: active})
	}
	addDiv := func() {
		ctrls = append(ctrls, propCtrl{divider: true, w: int(9 * sc)})
	}
	addStrokeDots := func(small, med, large float32) {
		cur := s.strokeWidth
		addDot("st:w1", i18n.Trf("细 (%.0fpx)", small), 4.5, absF(cur-small) < 1.1)
		addDot("st:w2", i18n.Trf("中 (%.0fpx)", med), 7.5, absF(cur-med) <= 1.6)
		addDot("st:w3", i18n.Trf("粗 (%.0fpx)", large), 11.0, cur >= large-1.0)
		addText("st:wval", i18n.Tr("滚轮微调粗细"), fmt.Sprintf("%.0fpx", cur), int(38*sc), false)
	}
	showSwatches := true
	useHlSwatches := false

	switch tool {
	case annotate.ToolGeometry:
		addIcon("st:geo_rect", i18n.Tr("矩形"), icons.Rect, s.geoShape == annotate.ShapeRect)
		addIcon("st:geo_elli", i18n.Tr("椭圆"), icons.Ellipse, s.geoShape == annotate.ShapeEllipse)
		addDiv()
		fillIc := icons.Rect
		if s.geoFilled {
			fillIc = icons.RectFilled
		}
		addIcon("st:fill", i18n.Tr("切换实心填充"), fillIc, s.geoFilled)
		addDiv()
		addStrokeDots(2, 4, 8)
	case annotate.ToolArrow:
		addIcon("st:arr_1", i18n.Tr("单向箭头"), icons.Arrow, s.arrowShape != annotate.ArrowSolidBoth)
		addIcon("st:arr_2", i18n.Tr("双向箭头"), icons.ArrowDouble, s.arrowShape == annotate.ArrowSolidBoth)
		addDiv()
		addStrokeDots(2, 4, 8)
	case annotate.ToolBrokenLine:
		addIcon("st:line_str", i18n.Tr("直线 (按住 Shift 锁定 45°)"), icons.LineStraight, !s.linePolyMode)
		addIcon("st:line_poly", i18n.Tr("多段折线 (点击加点 · 双击/右键完成)"), icons.Polyline, s.linePolyMode)
		addDiv()
		addStrokeDots(2, 4, 8)
	case annotate.ToolPencil:
		addStrokeDots(2, 4, 9)
	case annotate.ToolHighlighter:
		useHlSwatches = true
		addIcon("st:hl_line", i18n.Tr("自由涂抹"), icons.Highlighter, s.hlMode == annotate.HighlighterLine)
		addIcon("st:hl_rect", i18n.Tr("矩形荧光框"), icons.RectFilled, s.hlMode == annotate.HighlighterRect)
		addDiv()
		blendTxt := i18n.Tr("叠底")
		if s.hlBlend != annotate.BlendMultiply {
			blendTxt = i18n.Tr("半透")
		}
		addText("st:hl_blend", i18n.Tr("切换正片叠底 / 半透明混合"), blendTxt, pillW, s.hlBlend == annotate.BlendMultiply)
		addDiv()
		addStrokeDots(3, 5, 8)
	case annotate.ToolText:
		addText("st:fs1", i18n.Tr("小字号 (14pt)"), i18n.Tr("小"), int(28*sc), s.textFontSize <= 15)
		addText("st:fs2", i18n.Tr("标准字号 (20pt)"), i18n.Tr("中"), int(28*sc), s.textFontSize > 15 && s.textFontSize <= 25)
		addText("st:fs3", i18n.Tr("大字号 (32pt)"), i18n.Tr("大"), int(28*sc), s.textFontSize > 25)
		addText("st:fsval", i18n.Tr("滚轮调整字号"), fmt.Sprintf("%.0fpt", s.textFontSize), int(40*sc), false)
		addDiv()
		addIcon("st:txt_bold", i18n.Tr("粗体"), icons.Bold, s.textBold)
		addText("st:txt_out", i18n.Tr("文字描边"), i18n.Tr("描边"), int(40*sc), s.textOutline)
		addText("st:txt_bg", i18n.Tr("背景底卡"), i18n.Tr("底卡"), int(40*sc), s.textBgCard)
	case annotate.ToolSerial:
		addText("st:ser_solid", i18n.Tr("实心徽章"), "●", int(26*sc), s.serialStyle == annotate.SerialSolidCircle || s.serialStyle == annotate.SerialOutlinedCircle)
		addText("st:ser_ring", i18n.Tr("空心圆环"), "○", int(26*sc), s.serialStyle == annotate.SerialHollowCircle)
		addText("st:ser_sq", i18n.Tr("圆角方章"), "■", int(26*sc), s.serialStyle == annotate.SerialRoundedSquare)
		addDiv()
		addText("st:ser_123", i18n.Tr("数字序号"), "123", int(36*sc), s.serialFmt == annotate.SerialArabic)
		addText("st:ser_abc", i18n.Tr("字母序号"), "ABC", int(36*sc), s.serialFmt == annotate.SerialUpperAlpha)
		addDiv()
		addText("st:ser_dec", i18n.Tr("起始序号 -1"), "-", int(24*sc), false)
		addText("st:ser_num", i18n.Tr("当前下一个序号"), fmt.Sprintf("#%d", s.serialNext), int(34*sc), false)
		addText("st:ser_inc", i18n.Tr("起始序号 +1"), "+", int(24*sc), false)
	case annotate.ToolMosaic:
		showSwatches = s.mosaicMode == annotate.MosaicSolidFill
		addIcon("st:mos_br", i18n.Tr("画笔涂抹打码"), icons.Pencil, s.mosaicBrush)
		addIcon("st:mos_rc", i18n.Tr("矩形区域打码"), icons.Rect, !s.mosaicBrush)
		addDiv()
		addIcon("st:mos_px", i18n.Tr("像素马赛克"), icons.Mosaic, s.mosaicMode == annotate.MosaicPixelate)
		addIcon("st:mos_bl", i18n.Tr("高斯模糊"), icons.Blur, s.mosaicMode == annotate.MosaicBlur)
		addIcon("st:mos_in", i18n.Tr("智能消除笔"), icons.Eraser, s.mosaicMode == annotate.MosaicInpaint)
		addDiv()
		addDot("st:ms1", i18n.Tr("轻度粒度"), 4.5, s.mosaicStrength <= 10)
		addDot("st:ms2", i18n.Tr("中度粒度"), 7.5, s.mosaicStrength > 10 && s.mosaicStrength <= 22)
		addDot("st:ms3", i18n.Tr("重度粒度"), 11.0, s.mosaicStrength > 22)
	case annotate.ToolAutoMosaic:
		showSwatches = false
		addIcon("st:am_px", i18n.Tr("像素马赛克"), icons.Mosaic, s.doc.AutoMode == annotate.MosaicPixelate)
		addIcon("st:am_bl", i18n.Tr("高斯模糊"), icons.Blur, s.doc.AutoMode == annotate.MosaicBlur)
		addDiv()
		addText("st:am_all", i18n.Tr("全部遮挡"), i18n.Tr("全遮挡"), int(52*sc), false)
		addText("st:am_none", i18n.Tr("全部取消遮挡"), i18n.Tr("全取消"), int(52*sc), false)
		addText("st:am_rescan", i18n.Tr("重新识别区域"), i18n.Tr("重扫"), int(42*sc), false)
	case annotate.ToolEraser:
		showSwatches = false
		addIcon("st:era_br", i18n.Tr("画笔擦除"), icons.Eraser, s.eraserBrush)
		addIcon("st:era_rc", i18n.Tr("矩形擦除"), icons.Rect, !s.eraserBrush)
		addDiv()
		addStrokeDots(2, 5, 9)
		addDiv()
		addIcon("st:clear_all", i18n.Tr("清空全部标注 (可 Ctrl+Z 撤销)"), icons.Broom, false)
	case annotate.ToolSpotlight:
		showSwatches = false
		addIcon("st:spot_elli", i18n.Tr("圆形 / 椭圆聚光灯"), icons.Ellipse, s.spotShape == annotate.ShapeEllipse)
		addIcon("st:spot_rect", i18n.Tr("圆角矩形聚光灯"), icons.Rect, s.spotShape == annotate.ShapeRect)
		addDiv()
		op := s.doc.SpotlightOpacity
		addText("st:sp_50", i18n.Tr("遮罩暗度 50%"), "50%", int(38*sc), op <= 0.56)
		addText("st:sp_70", i18n.Tr("遮罩暗度 70%"), "70%", int(38*sc), op > 0.56 && op <= 0.78)
		addText("st:sp_85", i18n.Tr("遮罩暗度 85%"), "85%", int(38*sc), op > 0.78)
	case annotate.ToolMagnifier:
		addIcon("st:mag_el", i18n.Tr("圆形放大镜"), icons.Ellipse, s.magShape == annotate.ShapeEllipse)
		addIcon("st:mag_rc", i18n.Tr("方形放大镜"), icons.Rect, s.magShape == annotate.ShapeRect)
		addDiv()
		for _, z := range []float32{1.5, 2.0, 3.0, 4.0} {
			lbl := fmt.Sprintf("%.1f×", z)
			if z == float32(int(z)) {
				lbl = fmt.Sprintf("%.0f×", z)
			}
			addText(fmt.Sprintf("st:mz:%.1f", z), i18n.Tr("放大倍率 ")+lbl, lbl, int(36*sc), absF(s.magZoom-z) < 0.2)
		}
	case annotate.ToolWatermark:
		wm := s.doc.Watermark
		pos := annotate.WatermarkTile
		wmTxt := ""
		if wm != nil {
			pos = wm.Position
			wmTxt = wm.Text
		}
		if s.typingWatermark {
			wmTxt = s.textEdit.DisplayString()
		}
		addText("st:wm_input", i18n.Tr("点击输入自定义水印或图章内容 (Enter 完成)"), wmTxt, int(154*sc), s.typingWatermark)
		addText("st:wm_preset", i18n.Tr("切换常用图章预设词条"), i18n.Tr("模板"), int(38*sc), false)
		addDiv()
		addText("st:wm_tile", i18n.Tr("全图斜向平铺"), i18n.Tr("平铺"), int(38*sc), pos == annotate.WatermarkTile)
		addText("st:wm_br", i18n.Tr("右下角图章"), i18n.Tr("右下"), int(38*sc), pos == annotate.WatermarkBottomRight)
		addText("st:wm_ct", i18n.Tr("居中图章"), i18n.Tr("居中"), int(38*sc), pos == annotate.WatermarkCenter)
		addDiv()
		addText("st:wm_s1", i18n.Tr("小字号"), i18n.Tr("小"), int(26*sc), wm != nil && wm.FontSize <= 18)
		addText("st:wm_s2", i18n.Tr("中字号"), i18n.Tr("中"), int(26*sc), wm != nil && wm.FontSize > 18 && wm.FontSize <= 30)
		addText("st:wm_s3", i18n.Tr("大字号"), i18n.Tr("大"), int(26*sc), wm != nil && wm.FontSize > 30)
		addIcon("st:wm_clear", i18n.Tr("清除水印图章"), icons.Trash, false)
	}

	if showSwatches {
		addDiv()
		var pal []color.NRGBA
		if useHlSwatches {
			pal = annotate.DefaultHighlighterPalette()
		} else {
			pal = cleanCommonPalette()
		}
		swSz := int(20 * sc)
		for i, col := range pal {
			ctrls = append(ctrls, propCtrl{
				id:      fmt.Sprintf("sw:%d", i),
				tooltip: i18n.Trf("颜色 #%02X%02X%02X", col.R, col.G, col.B),
				w:       swSz,
				isColor: true,
				swatch:  col,
			})
		}
	}

	padX := int(7 * sc)
	gap := int(3 * sc)
	totalW := padX * 2
	for i, c := range ctrls {
		totalW += c.w
		if i+1 < len(ctrls) && !c.divider && !ctrls[i+1].divider {
			totalW += gap
		}
	}

	margin := int(8 * sc)
	// Align Property Sub-bar directly under the left side (annotation tool side!) of Primary Toolbar!
	px := min(max(tbR.Left, mon.Left+margin), max(mon.Left+margin, mon.Right-totalW-margin))
	propR := Rect{px, propY, px + totalW, propY + propH}
	s.propPanelR = propR
	s.drawCard(cv, propR, ox, oy, 8*sc, tt, 0.36*alpha)

	curCol := s.toolColor
	if tool == annotate.ToolHighlighter {
		curCol = s.hlColor
	} else if tool == annotate.ToolWatermark && s.doc.Watermark != nil {
		curCol = s.doc.Watermark.Color
	} else if sel := s.doc.Selected(); sel != nil {
		curCol = sel.Color
	}

	cx := px + padX
	cellH := int(26 * sc)
	cy := propY + (propH-cellH)/2
	for i, c := range ctrls {
		if c.divider {
			s.drawVertDivider(cv, cx+c.w/2, propY, propH, ox, oy, tt.divider)
			cx += c.w
			continue
		}
		if c.isColor {
			sr := Rect{cx, propY + (propH-c.w)/2, cx + c.w, propY + (propH+c.w)/2}
			s.styleButtons = append(s.styleButtons, hitButton{
				rect: sr, id: c.id, label: c.tooltip, isColor: true, swatch: c.swatch,
			})
			fr := gfx.Rect{X: float32(sr.Left + ox), Y: float32(sr.Top + oy), W: float32(sr.Dx()), H: float32(sr.Dy())}
			if s.hoverBtnID == c.id {
				fr = fr.Inset(-1*sc, -1*sc)
			}
			cv.FillRoundedRect(fr, 4.5*sc, gfx.RGBA(c.swatch.R, c.swatch.G, c.swatch.B, alpha))
			cv.StrokeRoundedRect(fr, 4.5*sc, gfx.RGBA(128, 128, 128, 0.35*alpha), 1)
			if curCol.R == c.swatch.R && curCol.G == c.swatch.G && curCol.B == c.swatch.B {
				outR := fr.Inset(-2.2*sc, -2.2*sc)
				cv.StrokeRoundedRect(outR, 6*sc, tt.accent, 1.8*sc)
			}
			cx += c.w + gap
			continue
		}
		br := Rect{cx, cy, cx + c.w, cy + cellH}
		s.styleButtons = append(s.styleButtons, hitButton{
			rect: br, id: c.id, label: c.tooltip, icon: c.icon, active: c.active,
		})
		if c.icon != icons.None {
			s.drawIconCell(cv, br, ox, oy, c.icon, c.active, s.hoverBtnID == c.id, false, c.id == "st:clear_all", gfx.Color{}, tt)
		} else if c.dotPx > 0 {
			fr := gfx.Rect{X: float32(br.Left + ox), Y: float32(br.Top + oy), W: float32(br.Dx()), H: float32(br.Dy())}
			if c.active {
				cv.FillRoundedRect(fr, 5*sc, tt.activeBg)
			} else if s.hoverBtnID == c.id {
				cv.FillRoundedRect(fr, 5*sc, tt.hoverBg)
			}
			dotCol := tt.fgMuted
			if c.active {
				dotCol = tt.accent
			}
			cv.FillCircle(fr.X+fr.W*0.5, fr.Y+fr.H*0.5, c.dotPx*0.5*sc, dotCol)
		} else if c.id == "st:wm_input" {
			fr := gfx.Rect{X: float32(br.Left + ox), Y: float32(br.Top + oy), W: float32(br.Dx()), H: float32(br.Dy())}
			cv.FillRoundedRect(fr, 5*sc, tt.hoverBg)
			borderCol := tt.divider
			if c.active {
				borderCol = tt.accent
			}
			cv.StrokeRoundedRect(fr, 5*sc, borderCol, 1.2*sc)
			icons.Draw(cv, icons.Edit, gfx.Rect{X: fr.X + 5*sc, Y: fr.Y + (fr.H-13*sc)*0.5, W: 13 * sc, H: 13 * sc}, tt.fgMuted)
			txtR := gfx.Rect{X: fr.X + 21*sc, Y: fr.Y, W: max(20*sc, fr.W-26*sc), H: fr.H}
			disp := c.text
			tcol := tt.fg
			if disp == "" {
				disp = i18n.Tr("点击输入水印/图章…")
				tcol = tt.fgMuted
			} else if c.active && s.caretOn {
				cur := max(0, min(s.textEdit.Cursor, len(s.textEdit.Runes)))
				disp = string(s.textEdit.Runes[:cur]) + s.textEdit.IMEComp + "|" + string(s.textEdit.Runes[cur:])
			}
			s.drawText(disp, s.tfSmallLeft, txtR, tcol)
		} else {
			fr := gfx.Rect{X: float32(br.Left + ox), Y: float32(br.Top + oy), W: float32(br.Dx()), H: float32(br.Dy())}
			if c.active {
				cv.FillRoundedRect(fr, 5*sc, tt.activeBg)
			} else if s.hoverBtnID == c.id {
				cv.FillRoundedRect(fr, 5*sc, tt.hoverBg)
			}
			tcol := tt.fg
			if c.active {
				tcol = tt.accent
			}
			s.drawText(c.text, s.tfSmall, fr, tcol)
		}
		cx += c.w
		if i+1 < len(ctrls) && !ctrls[i+1].divider {
			cx += gap
		}
	}
}

func (s *interactiveSession) drawSlotSubMenu(cv *gfx.Canvas, anchor Rect, tools []annotate.ToolKind, preferAbove bool, mon Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	sc := s.scale
	rowH := int(32 * sc)
	pad := int(5 * sc)
	w := int(186 * sc)
	h := pad*2 + len(tools)*rowH

	popR := s.placePopover(anchor.Left, w, h, preferAbove, mon)
	s.drawCard(cv, popR, ox, oy, 8*sc, tt, 0.48*alpha)

	x := popR.Left
	ry := popR.Top + pad
	for _, t := range tools {
		ic, lbl, hk := toolMeta(t, s.geoShape)
		id := subtoolID(t)
		rr := Rect{x + pad, ry, x + w - pad, ry + rowH}
		active := s.activeTool == t
		s.popButtons = append(s.popButtons, hitButton{
			rect: rr, id: id, icon: ic, active: active, tool: t,
		})
		fr := gfx.Rect{X: float32(rr.Left + ox), Y: float32(rr.Top + oy), W: float32(rr.Dx()), H: float32(rr.Dy())}
		if active {
			cv.FillRoundedRect(fr, 5*sc, tt.activeBg)
		} else if s.hoverBtnID == id {
			cv.FillRoundedRect(fr, 5*sc, tt.hoverBg)
		}
		fg := tt.fg
		if active {
			fg = tt.accent
		}
		icons.Draw(cv, ic, gfx.Rect{X: fr.X + 8*sc, Y: fr.Y + (fr.H-16*sc)*0.5, W: 16 * sc, H: 16 * sc}, fg)
		s.drawText(lbl, s.tfSmallLeft, gfx.Rect{X: fr.X + 32*sc, Y: fr.Y, W: fr.W - 84*sc, H: fr.H}, fg)
		if hk != "" {
			s.drawText(hk, s.tfMono, gfx.Rect{X: fr.Right() - 56*sc, Y: fr.Y, W: 50 * sc, H: fr.H}, tt.fgMuted)
		}
		ry += rowH
	}
}

// placePopover places a w×h toolbar menu with its left edge at x, kept on monitor mon, under
// the toolbar and its property bar, or above both when preferAbove or there is no room
// below. It records the menu as the open popover and returns where it went.
func (s *interactiveSession) placePopover(x, w, h int, preferAbove bool, mon Rect) Rect {
	sc := s.scale
	margin := int(8 * sc)
	x = min(max(x, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))
	y := s.tbPanelR.Bottom + int(6*sc)
	if !s.propPanelR.Empty() && s.propPanelR.Top > s.tbPanelR.Top {
		y = s.propPanelR.Bottom + int(6*sc)
	}
	if preferAbove || y+h > mon.Bottom-margin {
		topRef := s.tbPanelR.Top
		if !s.propPanelR.Empty() && s.propPanelR.Top < topRef {
			topRef = s.propPanelR.Top
		}
		y = max(mon.Top+margin, topRef-int(6*sc)-h)
	}
	s.popPanelR = Rect{x, y, x + w, y + h}
	return s.popPanelR
}

func (s *interactiveSession) drawMoreActionsMenu(cv *gfx.Canvas, anchor Rect, preferAbove bool, mon Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	sc := s.scale
	var tb tbScratch
	rows := tb.moreRows(s.toolbar, s.geoShape)
	w, rowH, pad := moreMenuSize(sc)
	h := pad*2 + len(rows)*rowH

	popR := s.placePopover(anchor.Right-w, w, h, preferAbove, mon)
	s.drawCard(cv, popR, ox, oy, 8*sc, tt, 0.48*alpha)

	text := func(txt string, mono bool, r gfx.Rect, col gfx.Color) {
		if mono {
			s.drawText(txt, s.tfMono, r, col)
		} else {
			s.drawText(txt, s.tfSmallLeft, r, col)
		}
	}
	x := popR.Left
	ry := popR.Top + pad
	for _, it := range rows {
		rr := Rect{x + pad, ry, x + w - pad, ry + rowH}
		active := it.tool != annotate.ToolNone && s.activeTool == it.tool
		disabled := (it.item == shotbar.Undo && !s.doc.CanUndo()) || (it.item == shotbar.Redo && !s.doc.CanRedo())
		s.popButtons = append(s.popButtons, hitButton{
			rect: rr, id: it.id, icon: it.icon, tool: it.tool, action: it.action, active: active, disabled: disabled,
		})
		fr := gfx.Rect{X: float32(rr.Left + ox), Y: float32(rr.Top + oy), W: float32(rr.Dx()), H: float32(rr.Dy())}
		paintMenuRow(cv, fr, sc, it.icon, it.label, it.hk, active, s.hoverBtnID == it.id, disabled, tt, text)
		ry += rowH
	}
}

func (s *interactiveSession) findButtonByID(id string) (hitButton, bool) {
	for _, list := range [][]hitButton{s.popButtons, s.toolbarButtons, s.styleButtons, s.infoButtons} {
		for _, b := range list {
			if b.id == id {
				return b, true
			}
		}
	}
	return hitButton{}, false
}

func (s *interactiveSession) drawHoverTooltip(cv *gfx.Canvas, hb hitButton, mon Rect, ox, oy int, tt tbSurfaceTheme) {
	sc := s.scale
	lw := s.measureTextWidth(hb.label, s.tfSmall)
	var kw float32
	if hb.shortcut != "" {
		kw = s.measureTextWidth(hb.shortcut, s.tfMono)
	}
	w := int(lw + 18*sc)
	if kw > 0 {
		w += int(kw + 16*sc)
	}
	h := int(28 * sc)
	gap := int(6 * sc)
	margin := int(6 * sc)

	tx := hb.rect.Left + (hb.rect.Dx()-w)/2
	tx = min(max(tx, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))

	// Place above toolbar if PropBar or Popover sits below, else below button!
	belowY := hb.rect.Bottom + gap
	aboveY := hb.rect.Top - gap - h
	ty := aboveY
	if ty < mon.Top+margin || (Rect{tx, ty, tx + w, ty + h}.Intersect(s.propPanelR).area() > 0) {
		ty = belowY
	}
	if (Rect{tx, ty, tx + w, ty + h}).Intersect(s.propPanelR).area() > 0 || (Rect{tx, ty, tx + w, ty + h}).Intersect(s.popPanelR).area() > 0 {
		if aboveY >= mon.Top+margin {
			ty = aboveY
		} else {
			ty = max(belowY, s.propPanelR.Bottom+gap)
		}
	}
	if ty+h > mon.Bottom-margin {
		ty = max(mon.Top+margin, aboveY)
	}

	tr := Rect{tx, ty, tx + w, ty + h}
	s.drawCard(cv, tr, ox, oy, 6*sc, tt, 0.45)
	fr := gfx.Rect{X: float32(tr.Left + ox), Y: float32(tr.Top + oy), W: float32(tr.Dx()), H: float32(tr.Dy())}
	if kw == 0 {
		s.drawText(hb.label, s.tfSmall, fr, tt.fg)
		return
	}
	s.drawText(hb.label, s.tfSmallLeft, gfx.Rect{X: fr.X + 9*sc, Y: fr.Y, W: lw + 6*sc, H: fr.H}, tt.fg)
	capW := kw + 10*sc
	capR := gfx.Rect{X: fr.Right() - capW - 6*sc, Y: fr.Y + (fr.H-18*sc)*0.5, W: capW, H: 18 * sc}
	cv.FillRoundedRect(capR, 4*sc, tt.hoverBg)
	cv.StrokeRoundedRect(capR, 4*sc, tt.divider, 1)
	s.drawText(hb.shortcut, s.tfMono, capR, tt.fgMuted)
}

// popoverOpen reports whether a toolbar menu is open.
func (s *interactiveSession) popoverOpen() bool {
	return s.openSlotMenu >= 0 || s.moreMenuOpen || s.tbCtxMenu
}

// closePopovers closes the toolbar's menus.
func (s *interactiveSession) closePopovers() {
	s.openSlotMenu = -1
	s.moreMenuOpen = false
	s.tbCtxMenu = false
}

// drawToolbarCtxMenu draws the toolbar's right-click menu where it was clicked.
func (s *interactiveSession) drawToolbarCtxMenu(cv *gfx.Canvas, mon Rect, ox, oy int, tt tbSurfaceTheme, alpha float32) {
	sc := s.scale
	w, rowH, pad := moreMenuSize(sc)
	h := pad*2 + rowH
	margin := int(8 * sc)
	x := min(max(s.tbCtxX, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))
	y := s.tbCtxY + int(4*sc)
	if y+h > mon.Bottom-margin {
		y = s.tbCtxY - int(4*sc) - h
	}
	popR := Rect{x, y, x + w, y + h}
	s.popPanelR = popR
	s.drawCard(cv, popR, ox, oy, 8*sc, tt, 0.48*alpha)
	rr := Rect{x + pad, y + pad, x + w - pad, y + pad + rowH}
	const id = "tb:customize"
	s.popButtons = append(s.popButtons, hitButton{rect: rr, id: id, icon: icons.Settings})
	fr := gfx.Rect{X: float32(rr.Left + ox), Y: float32(rr.Top + oy), W: float32(rr.Dx()), H: float32(rr.Dy())}
	paintMenuRow(cv, fr, sc, icons.Settings, i18n.Tr("自定义工具栏…"), "", false, s.hoverBtnID == id, false, tt, func(txt string, mono bool, r gfx.Rect, col gfx.Color) {
		s.drawText(txt, s.tfSmallLeft, r, col)
	})
}

// toggleSlotSubMenu opens drawing tool group idx's sub-tool menu, closing any other, or
// closes it if it is open.
func (s *interactiveSession) toggleSlotSubMenu(idx int) {
	open := s.openSlotMenu != idx
	s.closePopovers()
	if open {
		s.openSlotMenu = idx
	}
	s.invalidateAll()
}

// ---------- Loupe (13x11 Integer Pixel Grid + Dual-Stroke Crosshair + Swatch), Mode Switcher & Toast ----------

func (s *interactiveSession) drawColorLoupe(ox, oy int) {
	sc := s.scale
	const cols, rows = 13, 11
	cell := max(9, int(math.Round(float64(11*sc))))
	gPad := int(6 * sc)
	gridW := cols * cell
	gridH := rows * cell
	w := gridW + gPad*2
	footerH := int(62 * sc)
	h := gPad + gridH + footerH
	pad := int(20 * sc)
	mon := s.monitorForPoint(s.mouseX, s.mouseY)
	margin := int(8 * sc)

	lx := s.mouseX + pad
	if lx+w > mon.Right-margin {
		lx = s.mouseX - pad - w
	}
	ly := s.mouseY + pad
	if ly+h > mon.Bottom-margin {
		ly = s.mouseY - pad - h
	}
	// Dodge toolbar if overlapping
	if !s.tbPanelR.Empty() && (Rect{lx, ly, lx + w, ly + h}).Intersect(s.tbPanelR).area() > 0 {
		altY := s.mouseY - pad - h
		if altY >= mon.Top+margin {
			ly = altY
		}
	}
	lx = min(max(lx, mon.Left+margin), max(mon.Left+margin, mon.Right-w-margin))
	ly = min(max(ly, mon.Top+margin), max(mon.Top+margin, mon.Bottom-h-margin))

	box := gfx.Rect{X: float32(lx + ox), Y: float32(ly + oy), W: float32(w), H: float32(h)}
	rr := box.Rounded(8 * sc)
	s.setColor(gfx.RGBA(20, 22, 27, 0.94))
	s.rt.FillRoundedRectangle(&rr, s.brush)

	gx := float32(lx + ox + gPad)
	gy := float32(ly + oy + gPad)
	cf := float32(cell)
	halfC, halfR := cols/2, rows/2
	for r := 0; r < rows; r++ {
		sy := s.mouseY + r - halfR
		for c := 0; c < cols; c++ {
			sx := s.mouseX + c - halfC
			pxCol := s.pixelAt(sx, sy)
			pr, pg, pb := pxCol.R, pxCol.G, pxCol.B
			cr := com.D2D1_RECT_F{
				Left: gx + float32(c)*cf, Top: gy + float32(r)*cf,
				Right: gx + float32(c+1)*cf, Bottom: gy + float32(r+1)*cf,
			}
			s.setColor(gfx.RGBA(pr, pg, pb, 1))
			s.rt.FillRectangle(&cr, s.brush)
		}
	}
	// Subtle pixel gridlines + outer grid frame
	s.setColor(gfx.RGBA(255, 255, 255, 0.14))
	for c := 1; c < cols; c++ {
		x := gx + float32(c)*cf
		s.rt.DrawLine(com.D2D1_POINT_2F{X: x, Y: gy}, com.D2D1_POINT_2F{X: x, Y: gy + float32(gridH)}, s.brush, 1, nil)
	}
	for r := 1; r < rows; r++ {
		y := gy + float32(r)*cf
		s.rt.DrawLine(com.D2D1_POINT_2F{X: gx, Y: y}, com.D2D1_POINT_2F{X: gx + float32(gridW), Y: y}, s.brush, 1, nil)
	}
	gFrame := com.D2D1_RECT_F{Left: gx, Top: gy, Right: gx + float32(gridW), Bottom: gy + float32(gridH)}
	s.setColor(gfx.RGBA(255, 255, 255, 0.25))
	s.rt.DrawRectangle(&gFrame, s.brush, 1, nil)

	// High-contrast dual-stroke center pixel crosshair (visible on EVERY pixel color!)
	cx0, cy0 := gx+float32(halfC)*cf, gy+float32(halfR)*cf
	outerC := com.D2D1_RECT_F{Left: cx0 - 1, Top: cy0 - 1, Right: cx0 + cf + 1, Bottom: cy0 + cf + 1}
	innerC := com.D2D1_RECT_F{Left: cx0 + 0.5, Top: cy0 + 0.5, Right: cx0 + cf - 0.5, Bottom: cy0 + cf - 0.5}
	s.setColor(gfx.RGBA(0, 0, 0, 0.90))
	s.rt.DrawRectangle(&outerC, s.brush, 1.5, nil)
	s.setColor(gfx.Hex(0xFFFFFF, 1))
	s.rt.DrawRectangle(&innerC, s.brush, 1.5, nil)

	// Footer readout: Swatch + Color Code + Coordinates/Size + Shortcut hint
	col := s.colorUnderCursor()
	fy := gy + float32(gridH) + 5*sc
	swSz := 14 * sc
	swR := com.D2D1_RECT_F{Left: gx + 2*sc, Top: fy + 1*sc, Right: gx + 2*sc + swSz, Bottom: fy + 1*sc + swSz}
	s.setColor(gfx.RGBA(col.R, col.G, col.B, 1))
	s.rt.FillRectangle(&swR, s.brush)
	s.setColor(gfx.RGBA(255, 255, 255, 0.75))
	s.rt.DrawRectangle(&swR, s.brush, 1, nil)

	s.drawText(s.formatColor(col), s.tfMono, gfx.Rect{X: gx + swSz + 6*sc, Y: fy - 1*sc, W: float32(gridW) - swSz - 6*sc, H: 17 * sc}, gfx.Hex(0xFFFFFF, 1))
	coordLine := "(" + s.currentCoordsString() + ")"
	if !s.sel.Empty() {
		coordLine = fmt.Sprintf("(%s)  %d×%d", s.currentCoordsString(), s.sel.Dx(), s.sel.Dy())
	}
	s.drawText(coordLine, s.tfSmall, gfx.Rect{X: gx, Y: fy + 18*sc, W: float32(gridW), H: 16 * sc}, gfx.RGBA(226, 232, 240, 0.92))
	s.drawText(i18n.Tr("C 复制色值 · Shift 切格式"), s.tfSmall, gfx.Rect{X: gx, Y: fy + 35*sc, W: float32(gridW), H: 15 * sc}, gfx.RGBA(161, 161, 170, 0.88))

	st := box.Inset(0.5, 0.5).Rounded(8*sc - 0.5)
	s.setColor(gfx.RGBA(255, 255, 255, 0.22))
	s.rt.DrawRoundedRectangle(&st, s.brush, 1, nil)
}

func (s *interactiveSession) drawModeSwitcherHUD(ox, oy int) {
	sc := s.scale
	mon := s.monitorForPoint(s.mouseX, s.mouseY)
	modes := []CaptureMode{ModeRect, ModeFreehand, ModePolygon, ModeMultiWindow}
	itemW, h := int(88*sc), int(38*sc)
	totalW := len(modes)*itemW + int(16*sc)
	cx := mon.Left + (mon.Dx()-totalW)/2
	cy := mon.Top + int(48*sc)
	box := gfx.Rect{X: float32(cx + ox), Y: float32(cy + oy), W: float32(totalW), H: float32(h)}
	rr := box.Rounded(10 * sc)
	s.setColor(gfx.RGBA(24, 26, 32, 0.94))
	s.rt.FillRoundedRectangle(&rr, s.brush)
	x := cx + int(8*sc)
	for _, m := range modes {
		fr := gfx.Rect{X: float32(x + ox), Y: float32(cy + int(5*sc) + oy), W: float32(itemW - int(4*sc)), H: float32(h - int(10*sc))}
		if s.mode == m {
			pr := fr.Rounded(6 * sc)
			s.setColor(s.hudAccent())
			s.rt.FillRoundedRectangle(&pr, s.brush)
		}
		fg := gfx.Hex(0xFFFFFF, 1)
		if s.mode == m {
			fg = theme.OnAccentFor(s.hudAccent())
		}
		s.drawText(m.Label(), s.tfSmall, fr, fg)
		x += itemW
	}
}

func (s *interactiveSession) drawShortcutCheatSheet(ox, oy int) {
	sc := s.scale
	mon := s.monitorForPoint(s.mouseX, s.mouseY)
	w, h := int(340*sc), int(156*sc)
	x := mon.Left + (mon.Dx()-w)/2
	y := mon.Top + int(56*sc)
	box := gfx.Rect{X: float32(x + ox), Y: float32(y + oy), W: float32(w), H: float32(h)}
	rr := box.Rounded(10 * sc)
	s.setColor(gfx.RGBA(22, 24, 30, 0.94))
	s.rt.FillRoundedRectangle(&rr, s.brush)
	st := box.Inset(0.5, 0.5).Rounded(10*sc - 0.5)
	s.setColor(gfx.RGBA(255, 255, 255, 0.18))
	s.rt.DrawRoundedRectangle(&st, s.brush, 1, nil)
	lines := []string{i18n.Tr("快捷键速查 (按 F1 关闭)"), i18n.Tr("单击: 锁定默认高亮窗口   右键: 取消选区 / 退出"), i18n.Tr("双击 / Enter: 复制完成   F3 / Ctrl+T: 贴到屏幕"), i18n.Tr("Shift+1..9: 标注工具     滚轮: 层级 / 笔画粗细"), i18n.Tr("K: 选色放大镜模式        `: 包含鼠标光标开关")}
	ly := float32(y+oy) + 10*sc
	for i, ln := range lines {
		tf := s.tfSmall
		col := gfx.RGBA(226, 232, 240, 0.94)
		if i == 0 {
			tf = s.tfIcon
			col = s.hudAccent()
		}
		s.drawText(ln, tf, gfx.Rect{X: float32(x+ox) + 12*sc, Y: ly, W: float32(w) - 24*sc, H: 24 * sc}, col)
		ly += 27 * sc
	}
}

func (s *interactiveSession) drawToastBanner(ox, oy int) {
	sc := s.scale
	mon := s.monitorForPoint(s.mouseX, s.mouseY)
	tw := int(s.measureTextWidth(s.toastMsg, s.tfIcon)) + int(32*sc)
	w := max(int(180*sc), min(int(440*sc), tw))
	h := int(32 * sc)
	x := mon.Left + (mon.Dx()-w)/2
	y := mon.Top + int(18*sc)
	box := gfx.Rect{X: float32(x + ox), Y: float32(y + oy), W: float32(w), H: float32(h)}
	rr := box.Rounded(8 * sc)
	s.setColor(gfx.RGBA(24, 26, 32, 0.93))
	s.rt.FillRoundedRectangle(&rr, s.brush)
	st := box.Inset(0.5, 0.5).Rounded(8*sc - 0.5)
	s.setColor(gfx.RGBA(255, 255, 255, 0.16))
	s.rt.DrawRoundedRectangle(&st, s.brush, 1, nil)
	s.drawText(s.toastMsg, s.tfIcon, box, gfx.Hex(0xFFFFFF, 1))
}

// ---------- Hit Testing & Button Dispatch ----------

func (s *interactiveSession) hitTestButtons(x, y int) (hitButton, bool) {
	if s.hudOpacityTarget() < 0.5 {
		return hitButton{}, false
	}
	// Priority order matches visual z-order (Popover -> Toolbar -> PropBar -> InfoBar)!
	for _, list := range [][]hitButton{s.popButtons, s.toolbarButtons, s.styleButtons, s.infoButtons} {
		for _, b := range list {
			if b.rect.Contains(x, y) {
				return b, true
			}
		}
	}
	return hitButton{}, false
}

func (s *interactiveSession) onButtonClick(b hitButton) {
	if b.disabled {
		return
	}
	if b.isColor {
		s.applyPickedColor(b.swatch)
		s.invalidateAll()
		return
	}
	if b.tool != annotate.ToolNone {
		s.selectTool(b.tool)
		return
	}
	if b.action != ActionNone {
		s.closePopovers()
		s.finishWith(b.action)
		return
	}
	// Split-button chevron click
	var slotIdx int
	if _, err := fmt.Sscanf(b.id, "chev:%d", &slotIdx); err == nil {
		s.toggleSlotSubMenu(slotIdx)
		return
	}
	// A More menu row of a button without an action of its own (undo, redo) does what the
	// button does, and closes the menu.
	id, inMenu := strings.CutPrefix(b.id, menuPrefix)
	if inMenu {
		s.closePopovers()
	}
	switch id {
	case "tb:more":
		open := !s.moreMenuOpen
		s.closePopovers()
		s.moreMenuOpen = open
	case "tb:customize":
		s.closePopovers()
		s.cancel()
		if s.opts.OnCustomizeToolbar != nil {
			go s.opts.OnCustomizeToolbar()
		}
		return
	case "op:cancel":
		s.cancel()
		return
	case "op:undo":
		if s.doc.Undo() {
			s.annDirty = true
		}
	case "op:redo":
		if s.doc.Redo() {
			s.annDirty = true
		}
	case "info:unit":
		s.useDP = !s.useDP
	case "info:cursor":
		s.showCursor = !s.showCursor
		s.annDirty = true
	case "info:aspect":
		s.lockAspect = !s.lockAspect
		if s.lockAspect && s.sel.Dy() > 0 {
			s.aspectVal = float64(s.sel.Dx()) / float64(s.sel.Dy())
			s.aspectLabel = ""
		} else {
			s.aspectLabel = ""
		}
	case "info:round":
		switch {
		case s.cornerRadius == 0:
			s.cornerRadius = 8
		case s.cornerRadius < 16:
			s.cornerRadius = 16
		case s.cornerRadius < 28:
			s.cornerRadius = 28
		default:
			s.cornerRadius = 0
		}
	case "info:fx":
		s.effect = VisualEffect((int(s.effect) + 1) % 3)
		if s.effect != EffectNone && s.effectInt == 0 {
			s.effectInt = 24
		}
	case "info:colorpick":
		s.toggleColorPickMode()
	case "info:refresh":
		s.refreshScreenFrame()
	case "qr:dot":
		s.qrMu.Lock()
		s.qrBubbleOpen = !s.qrBubbleOpen
		s.qrMu.Unlock()
		s.invalidateAll()
		return
	case "info:qr", "qr:copy":
		s.outQR = s.getQRText()
		s.finishWith(ActionQRCopy)
		return
	case "qr:open":
		if raw := s.getQRText(); IsSafeHTTPURL(raw) {
			shellexec.Start(raw, "", "")
			s.outQR = raw
			s.finishWith(ActionQRCopy)
		}
		return

	// --- Property Sub-bar Controls ---
	case "st:geo_rect":
		s.geoShape = annotate.ShapeRect
		if sel := s.doc.Selected(); sel != nil {
			sel.GeoShape = s.geoShape
			s.annDirty = true
		}
	case "st:geo_elli":
		s.geoShape = annotate.ShapeEllipse
		if sel := s.doc.Selected(); sel != nil {
			sel.GeoShape = s.geoShape
			s.annDirty = true
		}
	case "st:fill":
		s.geoFilled = !s.geoFilled
		if sel := s.doc.Selected(); sel != nil {
			sel.Filled = s.geoFilled
			s.annDirty = true
		}
	case "st:w1":
		s.setStrokePreset(2)
	case "st:w2":
		s.setStrokePreset(4)
	case "st:w3":
		s.setStrokePreset(8)
	case "st:arr_1":
		s.arrowShape = annotate.ArrowSolid
		if sel := s.doc.Selected(); sel != nil {
			sel.ArrowShape = s.arrowShape
			s.annDirty = true
		}
	case "st:arr_2":
		s.arrowShape = annotate.ArrowSolidBoth
		if sel := s.doc.Selected(); sel != nil {
			sel.ArrowShape = s.arrowShape
			s.annDirty = true
		}
	case "st:line_str":
		s.linePolyMode = false
	case "st:line_poly":
		s.linePolyMode = true
	case "st:hl_line":
		s.hlMode = annotate.HighlighterLine
	case "st:hl_rect":
		s.hlMode = annotate.HighlighterRect
	case "st:hl_blend":
		if s.hlBlend == annotate.BlendMultiply {
			s.hlBlend = annotate.BlendAlpha
		} else {
			s.hlBlend = annotate.BlendMultiply
		}
	case "st:fs1":
		s.setTextSizePreset(14)
	case "st:fs2":
		s.setTextSizePreset(20)
	case "st:fs3":
		s.setTextSizePreset(32)
	case "st:txt_bold":
		s.textBold = !s.textBold
		if s.draftItem != nil && s.draftItem.Tool == annotate.ToolText {
			s.draftItem.Bold = s.textBold
			annotate.SyncTextItemBounds(s.draftItem)
			s.annDirty = true
		}
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
			sel.Bold = s.textBold
			annotate.SyncTextItemBounds(sel)
			s.annDirty = true
		}
	case "st:txt_out":
		s.textOutline = !s.textOutline
		if s.draftItem != nil && s.draftItem.Tool == annotate.ToolText {
			s.draftItem.TextStroke = s.textOutline
			s.annDirty = true
		}
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
			sel.TextStroke = s.textOutline
			s.annDirty = true
		}
	case "st:txt_bg":
		s.textBgCard = !s.textBgCard
		bgCol := annotate.Color{R: 255, G: 255, B: 255, A: 255}
		if s.toolColor.R > 220 && s.toolColor.G > 220 && s.toolColor.B > 220 {
			bgCol = annotate.Color{R: 24, G: 26, B: 32, A: 255}
		}
		if s.draftItem != nil && s.draftItem.Tool == annotate.ToolText {
			s.draftItem.TextBg = s.textBgCard
			s.draftItem.TextBgCol = bgCol
			s.draftItem.TextBgOpacity = 0.88
			s.draftItem.TextBgRadius = 4
			s.draftItem.TextBgPad = 4
			annotate.SyncTextItemBounds(s.draftItem)
			s.annDirty = true
		}
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
			sel.TextBg = s.textBgCard
			if sel.TextBgOpacity <= 0 {
				sel.TextBgCol = bgCol
				sel.TextBgOpacity = 0.88
				sel.TextBgRadius = 4
				sel.TextBgPad = 4
			}
			annotate.SyncTextItemBounds(sel)
			s.annDirty = true
		}
	case "st:ser_solid":
		s.serialStyle = annotate.SerialSolidCircle
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialStyle = s.serialStyle
			s.annDirty = true
		}
	case "st:ser_ring":
		s.serialStyle = annotate.SerialHollowCircle
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialStyle = s.serialStyle
			s.annDirty = true
		}
	case "st:ser_sq":
		s.serialStyle = annotate.SerialRoundedSquare
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialStyle = s.serialStyle
			s.annDirty = true
		}
	case "st:ser_123":
		s.serialFmt = annotate.SerialArabic
		s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialFormat = s.serialFmt
			s.annDirty = true
		}
	case "st:ser_abc":
		s.serialFmt = annotate.SerialUpperAlpha
		s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialFormat = s.serialFmt
			s.annDirty = true
		}
	case "st:ser_dec":
		if s.serialNext > 1 {
			s.serialNext--
		}
	case "st:ser_inc":
		s.serialNext++
	case "st:mos_br":
		s.mosaicBrush = true
	case "st:mos_rc":
		s.mosaicBrush = false
	case "st:mos_px":
		s.mosaicMode = annotate.MosaicPixelate
	case "st:mos_bl":
		s.mosaicMode = annotate.MosaicBlur
	case "st:mos_in":
		s.mosaicMode = annotate.MosaicInpaint
	case "st:ms1":
		s.mosaicStrength = 8
	case "st:ms2":
		s.mosaicStrength = 16
	case "st:ms3":
		s.mosaicStrength = 28
	case "st:am_px":
		s.doc.AutoMode = annotate.MosaicPixelate
		s.annDirty = true
	case "st:am_bl":
		s.doc.AutoMode = annotate.MosaicBlur
		s.annDirty = true
	case "st:am_all":
		for i := range s.doc.AutoTargets {
			s.doc.AutoTargets[i].Masked = true
		}
		s.annDirty = true
	case "st:am_none":
		for i := range s.doc.AutoTargets {
			s.doc.AutoTargets[i].Masked = false
		}
		s.annDirty = true
	case "st:am_rescan":
		if !s.autoMosScanning {
			s.startAsyncAutoMosaicScan()
		}
	case "st:era_br":
		s.eraserBrush = true
	case "st:era_rc":
		s.eraserBrush = false
	case "st:clear_all":
		s.doc.ClearAllUndoable()
		s.annDirty = true
		s.showToast(i18n.Tr("已清空标注 (Ctrl+Z 可恢复)"))
	case "st:spot_elli":
		s.spotShape = annotate.ShapeEllipse
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSpotlight {
			sel.GeoShape = s.spotShape
			s.annDirty = true
		}
	case "st:spot_rect":
		s.spotShape = annotate.ShapeRect
		if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolSpotlight {
			sel.GeoShape = s.spotShape
			sel.CornerRad = 14 * s.scale
			s.annDirty = true
		}
	case "st:sp_50":
		s.doc.SpotlightOpacity = 0.50
		s.annDirty = true
	case "st:sp_70":
		s.doc.SpotlightOpacity = 0.70
		s.annDirty = true
	case "st:sp_85":
		s.doc.SpotlightOpacity = 0.85
		s.annDirty = true
	case "st:mag_el":
		s.magShape = annotate.ShapeEllipse
	case "st:mag_rc":
		s.magShape = annotate.ShapeRect
	case "st:mz:1.5":
		s.magZoom = 1.5
	case "st:mz:2.0":
		s.magZoom = 2.0
	case "st:mz:3.0":
		s.magZoom = 3.0
	case "st:mz:4.0":
		s.magZoom = 4.0
	case "st:wm_input":
		s.startWatermarkEditing()
	case "st:wm_preset":
		s.cycleWatermarkPreset()
	case "st:wm_clear":
		if s.typingWatermark {
			s.commitWatermarkEdit()
		}
		s.doc.Watermark = nil
		s.annDirty = true
		s.showToast(i18n.Tr("已清除水印图章"))
	case "st:wm_tile":
		if s.doc.Watermark != nil {
			s.doc.Watermark.Position = annotate.WatermarkTile
			s.annDirty = true
		}
	case "st:wm_br":
		if s.doc.Watermark != nil {
			s.doc.Watermark.Position = annotate.WatermarkBottomRight
			s.annDirty = true
		}
	case "st:wm_ct":
		if s.doc.Watermark != nil {
			s.doc.Watermark.Position = annotate.WatermarkCenter
			s.annDirty = true
		}
	case "st:wm_s1":
		if s.doc.Watermark != nil {
			s.doc.Watermark.FontSize = 16
			s.annDirty = true
		}
	case "st:wm_s2":
		if s.doc.Watermark != nil {
			s.doc.Watermark.FontSize = 24
			s.annDirty = true
		}
	case "st:wm_s3":
		if s.doc.Watermark != nil {
			s.doc.Watermark.FontSize = 38
			s.annDirty = true
		}
	}
	s.invalidateAll()
}

func (s *interactiveSession) setStrokePreset(w float32) {
	s.strokeWidth = w
	if sel := s.doc.Selected(); sel != nil {
		sel.StrokeWidth = w
		s.annDirty = true
	}
}

func (s *interactiveSession) setTextSizePreset(sz float32) {
	s.textFontSize = sz
	if s.draftItem != nil && s.draftItem.Tool == annotate.ToolText {
		s.draftItem.FontSize = sz
		s.syncTextDraft()
	}
	if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
		sel.FontSize = sz
		annotate.SyncTextItemBounds(sel)
		s.annDirty = true
	}
}
