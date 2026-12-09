//go:build windows

package ui

import (
	"context"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// BBoxPt is an integer pixel coordinate (0 <= X < W, 0 <= Y < H) in original image pixels.
type BBoxPt struct {
	X int
	Y int
}

// BBox is an integer bounding box (X, Y, W, H) in original image pixels.
type BBox struct {
	X int
	Y int
	W int
	H int
}

// BBoxFromPoints computes BBox(left, top, right-left, bottom-top) matching image_bbox_tool.py Box.from_points.
func BBoxFromPoints(a, b BBoxPt) BBox {
	left := min(a.X, b.X)
	top := min(a.Y, b.Y)
	right := max(a.X, b.X)
	bottom := max(a.Y, b.Y)
	return BBox{X: left, Y: top, W: right - left, H: bottom - top}
}

// ParseCommaInts parses comma-separated integers (supporting both ',' and '，') matching image_bbox_tool.py.
func ParseCommaInts(raw, label string, expected int) ([]int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, i18n.Errorf("%s 不能为空", label)
	}
	normalized := strings.ReplaceAll(s, "，", ",")
	parts := strings.Split(normalized, ",")
	if len(parts) != expected {
		example := "x, y"
		if expected == 4 {
			example = "x, y, w, h"
		}
		return nil, i18n.Errorf("%s 格式不正确，请用逗号分隔（如 %s）", label, example)
	}
	out := make([]int, expected)
	for i, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			example := "x, y"
			if expected == 4 {
				example = "x, y, w, h"
			}
			return nil, i18n.Errorf("%s 格式不正确，请用逗号分隔（如 %s）", label, example)
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			return nil, i18n.Errorf("%s 中的每一项都必须是整数", label)
		}
		out[i] = v
	}
	return out, nil
}

type bboxViewport struct {
	imgW    int
	imgH    int
	scale   float32
	viewW   float32
	viewH   float32
	offsetX float32
	offsetY float32
}

func computeBBoxViewport(canvas gfx.Rect, imgW, imgH int) bboxViewport {
	if imgW <= 0 || imgH <= 0 || canvas.W <= 2 || canvas.H <= 2 {
		return bboxViewport{}
	}
	sc := float32(math.Min(float64(canvas.W)/float64(imgW), float64(canvas.H)/float64(imgH)))
	vw := max(1, float32(math.Round(float64(imgW)*float64(sc))))
	vh := max(1, float32(math.Round(float64(imgH)*float64(sc))))
	ox := canvas.X + max(0, (canvas.W-vw)*0.5)
	oy := canvas.Y + max(0, (canvas.H-vh)*0.5)
	return bboxViewport{
		imgW:    imgW,
		imgH:    imgH,
		scale:   sc,
		viewW:   vw,
		viewH:   vh,
		offsetX: ox,
		offsetY: oy,
	}
}

func (vp bboxViewport) valid() bool {
	return vp.imgW > 0 && vp.imgH > 0 && vp.viewW > 0 && vp.viewH > 0 && vp.scale > 0
}

func (vp bboxViewport) viewToImage(vx, vy float32) (BBoxPt, bool) {
	if !vp.valid() {
		return BBoxPt{}, false
	}
	if vx < vp.offsetX || vy < vp.offsetY || vx >= vp.offsetX+vp.viewW || vy >= vp.offsetY+vp.viewH {
		return BBoxPt{}, false
	}
	ix := int((vx - vp.offsetX) / vp.scale)
	iy := int((vy - vp.offsetY) / vp.scale)
	ix = max(0, min(vp.imgW-1, ix))
	iy = max(0, min(vp.imgH-1, iy))
	return BBoxPt{X: ix, Y: iy}, true
}

func (vp bboxViewport) clampViewToImage(vx, vy float32) (BBoxPt, bool) {
	if !vp.valid() {
		return BBoxPt{}, false
	}
	eps := float32(0.01)
	cx := max(vp.offsetX, min(vp.offsetX+vp.viewW-eps, vx))
	cy := max(vp.offsetY, min(vp.offsetY+vp.viewH-eps, vy))
	return vp.viewToImage(cx, cy)
}

func (vp bboxViewport) imagePointToView(pt BBoxPt) (float32, float32) {
	return vp.offsetX + (float32(pt.X)+0.5)*vp.scale,
		vp.offsetY + (float32(pt.Y)+0.5)*vp.scale
}

func (vp bboxViewport) imageBoxToViewRect(b BBox) gfx.Rect {
	left := vp.offsetX + float32(b.X)*vp.scale
	top := vp.offsetY + float32(b.Y)*vp.scale
	right := vp.offsetX + float32(b.X+b.W)*vp.scale
	bottom := vp.offsetY + float32(b.Y+b.H)*vp.scale
	w := max(1, right-left)
	h := max(1, bottom-top)
	return gfx.Rect{X: left, Y: top, W: w, H: h}
}

// bboxPage natively integrates the Image Coordinate & BBox Annotation Tool (#8, image_bbox_tool.py)
// directly into SnipGlyph's Direct2D/DirectComposition Workspace with 100% coordinate & visual parity
// plus clipboard paste, screenshot import, right-click quick point pick, and 1-click XY/XYWH/XYXY copy.
type bboxPage struct {
	ws *Workspace

	openBt     widget.Button
	pasteBt    widget.Button
	shotBt     widget.Button
	viewBt     widget.Button
	markPtBt   widget.Button
	copyXYBt   widget.Button
	markBoxBt  widget.Button
	clearBt    widget.Button
	copyXYWHBt widget.Button
	copyXYXYBt widget.Button

	xyEd   *text.Editor
	xywhEd *text.Editor

	img      *image.NRGBA
	imgName  string
	imgW     int
	imgH     int
	bmp      *com.ID2D1Bitmap1
	bmpEpoch uint64
	bmpDirty bool

	hasHover     bool
	hoverPt      BBoxPt
	hasCross     bool
	crossMarker  BBoxPt
	hasInputBox  bool
	inputBox     BBox
	hasSelectBox bool
	selectionBox BBox

	dragging bool
	dragA    BBoxPt
	dragB    BBoxPt

	bboxInfo string
	errMsg   string

	row1R      gfx.Rect
	row2R      gfx.Rect
	row3R      gfx.Rect
	canvasCard gfx.Rect
	vp         bboxViewport
}

func newBBoxPage(ws *Workspace) *bboxPage {
	p := &bboxPage{
		ws:       ws,
		bboxInfo: i18n.Tr("拖拽框选后会在这里显示 BBox"),
	}

	p.openBt = widget.Button{
		Kind:    widget.ButtonPrimary,
		Icon:    icons.Folder,
		Text:    i18n.Tr("打开图片"),
		Tooltip: i18n.Tr("选择本地图片文件 (支持拖入图片)"),
		OnClick: p.chooseImageFile,
	}
	p.pasteBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Clipboard,
		Text:    i18n.Tr("粘贴图片"),
		Tooltip: i18n.Tr("从剪贴板导入图片 (Ctrl+V)"),
		OnClick: p.pasteImage,
	}
	p.shotBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Camera,
		Text:    i18n.Tr("截图导入"),
		Tooltip: i18n.Tr("隐藏当前窗口并框选屏幕区域载入 BBox 工具"),
		OnClick: func() {
			if ws.opts.TriggerScreenshotBBox != nil {
				ws.HideImmediate()
				ws.opts.TriggerScreenshotBBox()
			}
		},
	}
	p.viewBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Eye,
		Text:    i18n.Tr("看大图"),
		Tooltip: i18n.Tr("在内置看图器中打开当前图片"),
		OnClick: func() {
			if p.img != nil {
				ws.OpenImageViewer(p.img, p.imgName, nil, 0)
			}
		},
	}

	p.xyEd = text.New(text.Config{
		Placeholder: "x, y",
		Monospace:   true,
		ClearButton: true,
		OnSubmit:    func(string) { p.markCrossFromInputs() },
	})
	p.xywhEd = text.New(text.Config{
		Placeholder: "x, y, w, h",
		Monospace:   true,
		ClearButton: true,
		OnSubmit:    func(string) { p.markBoxFromInputs() },
	})

	p.markPtBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("标记十字"),
		Tooltip: i18n.Tr("按输入的 XY 坐标在图中标记金色十字 (也可右键点击画布取点)"),
		OnClick: p.markCrossFromInputs,
	}
	p.copyXYBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Copy,
		Text:    i18n.Tr("复制 XY"),
		Tooltip: i18n.Tr("复制当前 XY 坐标 (x, y)"),
		OnClick: p.copyXY,
	}

	p.markBoxBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("标记红框"),
		Tooltip: i18n.Tr("按输入的 XYWH 在图中标记红框"),
		OnClick: p.markBoxFromInputs,
	}
	p.clearBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Broom,
		Text:    i18n.Tr("清除标记"),
		Tooltip: i18n.Tr("清除十字、输入红框与拖拽绿框"),
		OnClick: p.clearMarks,
	}
	p.copyXYWHBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Copy,
		Text:    i18n.Tr("复制 XYWH"),
		Tooltip: i18n.Tr("复制 x, y, w, h"),
		OnClick: func() { p.copyActiveBox(false) },
	}
	p.copyXYXYBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Copy,
		Text:    i18n.Tr("复制 XYXY"),
		Tooltip: i18n.Tr("复制 x1, y1, x2, y2"),
		OnClick: func() { p.copyActiveBox(true) },
	}
	return p
}

func (p *bboxPage) releaseGPUBitmaps() {
	com.Release(&p.bmp)
	p.bmpEpoch = 0
	p.bmpDirty = true
}

func (p *bboxPage) close() {
	p.xyEd.Close()
	p.xywhEd.Close()
	com.Release(&p.bmp)
}

// LoadImage loads an in-memory *image.NRGBA into the BBox tool and resets markers.
func (p *bboxPage) LoadImage(im *image.NRGBA, name string) {
	if im == nil {
		return
	}
	p.img = im
	p.imgW = im.Bounds().Dx()
	p.imgH = im.Bounds().Dy()
	p.imgName = strings.TrimSpace(name)
	if p.imgName == "" {
		p.imgName = fmt.Sprintf("image_%dx%d.png", p.imgW, p.imgH)
	}
	p.bmpDirty = true
	p.hasHover = false
	p.hasCross = false
	p.hasInputBox = false
	p.hasSelectBox = false
	p.dragging = false
	p.errMsg = ""
	p.bboxInfo = i18n.Tr("拖拽框选后会在这里显示 BBox")
	p.ws.invalidate()
}

// LoadFile decodes an image file asynchronously and loads it into the BBox tool.
func (p *bboxPage) LoadFile(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	go func() {
		im, err := DecodeImageFile(path)
		Post(func() {
			if p.ws.disposed {
				return
			}
			if err != nil || im == nil {
				p.errMsg = i18n.Tr("加载图片失败: ") + filepath.Base(path)
				p.ws.invalidate()
				return
			}
			p.LoadImage(im, filepath.Base(path))
		})
	}()
}

func (p *bboxPage) chooseImageFile() {
	if fp, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("选择一张图片"), i18n.Tr("图片文件 (*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif)"), "*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif"); ok && fp != "" {
		p.LoadFile(fp)
	}
}

func (p *bboxPage) pasteImage() {
	go func() {
		rc, err := winclip.ReadRich(context.Background())
		if err != nil {
			return
		}
		if rc.Image != nil {
			im := imageToNRGBA(rc.Image)
			Post(func() {
				if !p.ws.disposed {
					p.LoadImage(im, i18n.Trf("剪贴板_%dx%d.png", im.Bounds().Dx(), im.Bounds().Dy()))
				}
			})
			return
		}
		if len(rc.Files) > 0 && IsImageFilePath(rc.Files[0]) {
			fp := rc.Files[0]
			Post(func() {
				if !p.ws.disposed {
					p.LoadFile(fp)
				}
			})
		}
	}()
}

func (p *bboxPage) clearMarks() {
	p.hasCross = false
	p.hasInputBox = false
	p.hasSelectBox = false
	p.dragging = false
	p.errMsg = ""
	p.bboxInfo = i18n.Tr("拖拽框选后会在这里显示 BBox")
	p.ws.invalidate()
}

func (p *bboxPage) setBBoxInfo(box *BBox, prefix string) {
	p.errMsg = ""
	if box == nil {
		p.bboxInfo = i18n.Tr("拖拽框选后会在这里显示 BBox")
	} else {
		p.bboxInfo = fmt.Sprintf("%s: x=%d, y=%d, w=%d, h=%d", prefix, box.X, box.Y, box.W, box.H)
	}
}

func (p *bboxPage) ensureImageLoaded() bool {
	if p.img == nil || p.imgW <= 0 || p.imgH <= 0 {
		p.errMsg = i18n.Tr("请先打开、粘贴、截图或拖入一张图片")
		p.ws.invalidate()
		return false
	}
	return true
}

func (p *bboxPage) markCrossFromInputs() {
	if !p.ensureImageLoaded() {
		return
	}
	vals, err := ParseCommaInts(p.xyEd.Text(), "XY", 2)
	if err != nil {
		p.errMsg = err.Error()
		p.ws.invalidate()
		return
	}
	x, y := vals[0], vals[1]
	if x < 0 || x >= p.imgW || y < 0 || y >= p.imgH {
		p.errMsg = i18n.Trf("十字坐标超出图片范围 (允许 x=0~%d, y=0~%d)", p.imgW-1, p.imgH-1)
		p.ws.invalidate()
		return
	}
	p.errMsg = ""
	p.hasCross = true
	p.crossMarker = BBoxPt{X: x, Y: y}
	p.ws.invalidate()
}

func (p *bboxPage) markBoxFromInputs() {
	if !p.ensureImageLoaded() {
		return
	}
	vals, err := ParseCommaInts(p.xywhEd.Text(), "XYWH", 4)
	if err != nil {
		p.errMsg = err.Error()
		p.ws.invalidate()
		return
	}
	x, y, w, h := vals[0], vals[1], vals[2], vals[3]
	if w <= 0 || h <= 0 {
		p.errMsg = i18n.Tr("红框的 W 和 H 必须大于 0")
		p.ws.invalidate()
		return
	}
	if x < 0 || y < 0 || x+w > p.imgW || y+h > p.imgH {
		p.errMsg = i18n.Trf("红框超出图片范围 (尺寸 %d×%d，输入 x=%d, y=%d, w=%d, h=%d)", p.imgW, p.imgH, x, y, w, h)
		p.ws.invalidate()
		return
	}
	p.hasInputBox = true
	p.inputBox = BBox{X: x, Y: y, W: w, H: h}
	p.setBBoxInfo(&p.inputBox, i18n.Tr("输入红框"))
	p.ws.invalidate()
}

func (p *bboxPage) activeBox() (BBox, bool) {
	if p.hasSelectBox {
		return p.selectionBox, true
	}
	if p.hasInputBox {
		return p.inputBox, true
	}
	if vals, err := ParseCommaInts(p.xywhEd.Text(), "XYWH", 4); err == nil {
		return BBox{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}, true
	}
	return BBox{}, false
}

func (p *bboxPage) copyXY() {
	var txt string
	if p.hasCross {
		txt = fmt.Sprintf("%d, %d", p.crossMarker.X, p.crossMarker.Y)
	} else if vals, err := ParseCommaInts(p.xyEd.Text(), "XY", 2); err == nil {
		txt = fmt.Sprintf("%d, %d", vals[0], vals[1])
	} else if p.hasHover {
		txt = fmt.Sprintf("%d, %d", p.hoverPt.X, p.hoverPt.Y)
	}
	if txt == "" {
		return
	}
	copyTextAsync(txt, func(err error) {
		if !p.ws.disposed && err == nil {
			p.errMsg = ""
			p.bboxInfo = i18n.Tr("已复制 XY: ") + txt
			p.ws.invalidate()
		}
	})
}

func (p *bboxPage) copyActiveBox(xyxy bool) {
	b, ok := p.activeBox()
	if !ok {
		return
	}
	var txt, tag string
	if xyxy {
		txt = fmt.Sprintf("%d, %d, %d, %d", b.X, b.Y, b.X+b.W, b.Y+b.H)
		tag = "XYXY"
	} else {
		txt = fmt.Sprintf("%d, %d, %d, %d", b.X, b.Y, b.W, b.H)
		tag = "XYWH"
	}
	copyTextAsync(txt, func(err error) {
		if !p.ws.disposed && err == nil {
			p.errMsg = ""
			p.bboxInfo = i18n.Trf("已复制 %s: %s", tag, txt)
			p.ws.invalidate()
		}
	})
}

func (p *bboxPage) allButtons() []*widget.Button {
	return []*widget.Button{
		&p.openBt, &p.pasteBt, &p.shotBt, &p.viewBt,
		&p.markPtBt, &p.copyXYBt,
		&p.markBoxBt, &p.clearBt, &p.copyXYWHBt, &p.copyXYXYBt,
	}
}

func (p *bboxPage) layout(area gfx.Rect) {
	y := area.Y
	p.row1R = gfx.Rect{X: area.X, Y: y, W: area.W, H: 30}
	x := area.X
	placeRow1 := func(b *widget.Button) {
		bw := uiBtnWidth(b)
		b.Bounds = gfx.Rect{X: x, Y: y, W: bw, H: 28}
		x += bw + 6
	}
	p.viewBt.Disabled = p.img == nil
	placeRow1(&p.openBt)
	placeRow1(&p.pasteBt)
	placeRow1(&p.shotBt)
	placeRow1(&p.viewBt)
	y += 36

	const labelColW float32 = 138
	p.row2R = gfx.Rect{X: area.X, Y: y, W: area.W, H: 30}
	x2 := area.X + labelColW
	p.xyEd.SetBounds(gfx.Rect{X: x2, Y: y, W: 180, H: 28})
	x2 += 186
	wMarkPt := uiBtnWidth(&p.markPtBt)
	p.markPtBt.Bounds = gfx.Rect{X: x2, Y: y, W: wMarkPt, H: 28}
	x2 += wMarkPt + 6
	wCopyXY := uiBtnWidth(&p.copyXYBt)
	p.copyXYBt.Bounds = gfx.Rect{X: x2, Y: y, W: wCopyXY, H: 28}
	y += 36

	p.row3R = gfx.Rect{X: area.X, Y: y, W: area.W, H: 30}
	x3 := area.X + labelColW
	wMarkBox := uiBtnWidth(&p.markBoxBt)
	wClear := uiBtnWidth(&p.clearBt)
	wCopyXYWH := uiBtnWidth(&p.copyXYWHBt)
	wCopyXYXY := uiBtnWidth(&p.copyXYXYBt)
	btnsTotal := wMarkBox + wClear + wCopyXYWH + wCopyXYXY + 24
	edW := min(230, max(130, area.W-labelColW-btnsTotal-8))
	p.xywhEd.SetBounds(gfx.Rect{X: x3, Y: y, W: edW, H: 28})
	x3 += edW + 6
	for _, pair := range []struct {
		bt *widget.Button
		w  float32
	}{
		{&p.markBoxBt, wMarkBox},
		{&p.clearBt, wClear},
		{&p.copyXYWHBt, wCopyXYWH},
		{&p.copyXYXYBt, wCopyXYXY},
	} {
		if x3+pair.w > area.Right() {
			pair.bt.Bounds = gfx.Rect{}
			continue
		}
		pair.bt.Bounds = gfx.Rect{X: x3, Y: y, W: pair.w, H: 28}
		x3 += pair.w + 6
	}
	y += 36

	p.canvasCard = gfx.Rect{X: area.X, Y: y, W: area.W, H: max(120, area.Bottom()-y)}
	p.vp = computeBBoxViewport(p.canvasCard.Inset(8, 8), p.imgW, p.imgH)
}

func (p *bboxPage) handleEvent(ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	win := p.ws.win
	now := time.Now()

	for _, bt := range p.allButtons() {
		if bt.Bounds.Empty() {
			continue
		}
		if c, d := bt.HandleEvent(win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
		if bt.Hovered() && bt.Tooltip != "" {
			p.ws.tooltip.SetTarget(bt.Tooltip, bt.Bounds, now)
		}
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		if !p.xyEd.Bounds().Contains(ev.X, ev.Y) {
			p.xyEd.Focus(win, false, th.ReducedMotion)
		}
		if !p.xywhEd.Bounds().Contains(ev.X, ev.Y) {
			p.xywhEd.Focus(win, false, th.ReducedMotion)
		}
	}
	if c, d := p.xyEd.HandleEvent(win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}
	if c, d := p.xywhEd.HandleEvent(win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}

	switch ev.Kind {
	case host.EventKeyDown:
		if ev.Mods.Ctrl && ev.VK == 'V' && !p.xyEd.Focused() && !p.xywhEd.Focused() {
			p.pasteImage()
			return true, true
		}
		if ev.Mods.Ctrl && ev.VK == 'O' {
			p.chooseImageFile()
			return true, true
		}

	case host.EventMouseMove:
		if p.dragging {
			if nextHover, ok := p.vp.viewToImage(ev.X, ev.Y); ok {
				p.hasHover = true
				p.hoverPt = nextHover
			} else {
				p.hasHover = false
			}
			if nextDrag, ok := p.vp.clampViewToImage(ev.X, ev.Y); ok {
				p.dragB = nextDrag
				live := BBoxFromPoints(p.dragA, p.dragB)
				p.setBBoxInfo(&live, i18n.Tr("当前拖拽"))
			}
			if win != nil {
				win.SetCursor(host.CursorCross)
			}
			return true, true
		}
		nextPt, ok := p.vp.viewToImage(ev.X, ev.Y)
		if ok && win != nil {
			win.SetCursor(host.CursorCross)
		}
		if ok != p.hasHover || (ok && nextPt != p.hoverPt) {
			p.hasHover = ok
			p.hoverPt = nextPt
			dirty = true
		}

	case host.EventMouseLeave:
		if !p.dragging && p.hasHover {
			p.hasHover = false
			dirty = true
		}

	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			if pt, ok := p.vp.viewToImage(ev.X, ev.Y); ok {
				p.dragging = true
				p.dragA = pt
				p.dragB = pt
				p.hasSelectBox = false
				zero := BBox{X: pt.X, Y: pt.Y, W: 0, H: 0}
				p.setBBoxInfo(&zero, i18n.Tr("当前拖拽"))
				if win != nil {
					win.SetCapture()
					win.SetCursor(host.CursorCross)
				}
				return true, true
			}
		} else if ev.Button == host.ButtonRight {
			// Convenient right-click point pick: sets golden cross marker & fills XY input!
			if pt, ok := p.vp.viewToImage(ev.X, ev.Y); ok {
				p.hasCross = true
				p.crossMarker = pt
				p.xyEd.SetText(fmt.Sprintf("%d, %d", pt.X, pt.Y))
				p.errMsg = ""
				return true, true
			}
		}

	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && p.dragging {
			endPt, ok := p.vp.clampViewToImage(ev.X, ev.Y)
			if !ok {
				endPt = p.dragB
			}
			p.selectionBox = BBoxFromPoints(p.dragA, endPt)
			p.hasSelectBox = true
			p.dragging = false
			if win != nil {
				win.ReleaseCapture()
			}
			p.xywhEd.SetText(fmt.Sprintf("%d, %d, %d, %d", p.selectionBox.X, p.selectionBox.Y, p.selectionBox.W, p.selectionBox.H))
			p.setBBoxInfo(&p.selectionBox, i18n.Tr("拖拽结果"))
			return true, true
		}
	}
	return false, dirty
}

func (p *bboxPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	keep := false

	for _, bt := range p.allButtons() {
		if !bt.Bounds.Empty() && bt.Draw(c, th, now) {
			keep = true
		}
	}
	if p.xyEd.Draw(c, th, now) {
		keep = true
	}
	if p.xywhEd.Draw(c, th, now) {
		keep = true
	}

	// Row 1 metadata: Image info + live original-pixel mouse hover readout
	imgInfo := i18n.Tr("未加载图片")
	if p.img != nil {
		imgInfo = i18n.Trf("图片: %s   原始尺寸: %d × %d", p.imgName, p.imgW, p.imgH)
	}
	mouseInfo := i18n.Tr("鼠标: -")
	if p.hasHover {
		mouseInfo = i18n.Trf("鼠标: x=%d, y=%d", p.hoverPt.X, p.hoverPt.Y)
	}
	mouseW := float32(180)
	infoX := p.viewBt.Bounds.Right() + 12
	mouseX := max(infoX+60, p.row1R.Right()-mouseW)
	if mouseX > infoX+16 {
		c.DrawText(imgInfo, gfx.Rect{X: infoX, Y: p.row1R.Y, W: mouseX - infoX - 8, H: 28}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
		}, pal.Ink)
	}
	c.DrawText(mouseInfo, gfx.Rect{X: mouseX, Y: p.row1R.Y, W: p.row1R.Right() - mouseX, H: 28}, gfx.TextStyle{
		Family: th.FontMono, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true,
	}, pal.Accent)

	// Row 2 label + live status / validation error readout
	c.DrawText("XY (x, y)", gfx.Rect{X: p.row2R.X + 2, Y: p.row2R.Y, W: 130, H: 28}, gfx.TextStyle{
		Family: th.FontMono, Size: 12, VAlign: gfx.VAlignCenter,
	}, pal.Ink2)
	statusX := p.copyXYBt.Bounds.Right() + 14
	if p.row2R.Right() > statusX+30 {
		msg := p.bboxInfo
		col := pal.Ink2
		if p.errMsg != "" {
			msg = p.errMsg
			col = pal.Danger
		}
		c.DrawText(msg, gfx.Rect{X: statusX, Y: p.row2R.Y, W: p.row2R.Right() - statusX, H: 28}, gfx.TextStyle{
			Family: th.FontMono, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
		}, col)
	}

	// Row 3 label
	c.DrawText("XYWH (x, y, w, h)", gfx.Rect{X: p.row3R.X + 2, Y: p.row3R.Y, W: 134, H: 28}, gfx.TextStyle{
		Family: th.FontMono, Size: 12, VAlign: gfx.VAlignCenter,
	}, pal.Ink2)

	// Canvas Stage (exact rgb(32, 36, 44) dark stage matching image_bbox_tool.py so red/gold/green/cyan markers pop cleanly)
	stageBg := gfx.RGBA(32, 36, 44, 1)
	if !th.Dark {
		stageBg = gfx.RGBA(40, 45, 54, 1)
	}
	c.FillRoundedRect(p.canvasCard, theme.RadiusCard, stageBg)
	c.StrokeRoundedRect(p.canvasCard, theme.RadiusCard, pal.Stroke, 1)

	if p.img == nil {
		c.DrawText(i18n.Tr("把图片拖进窗口，或点击「打开图片 / 粘贴图片 / 截图导入」\n悬浮可看原始像素坐标，左键拖拽获取 BBox，右键点击快捷标记十字坐标"), p.canvasCard.Inset(24, 24), gfx.TextStyle{
			Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
		}, gfx.RGBA(230, 234, 240, 0.85))
		return keep
	}

	curEpoch := host.Device().Epoch()
	if (p.bmpDirty || p.bmp == nil || p.bmpEpoch != curEpoch) && p.ws.win != nil && p.ws.win.Surface() != nil {
		if p.bmpEpoch != curEpoch {
			com.Release(&p.bmp)
		}
		_ = p.ws.win.Surface().UpdateBitmapFromNRGBA(&p.bmp, p.imgW, p.imgH, p.img.Stride, p.img.Pix)
		p.bmpEpoch = curEpoch
		p.bmpDirty = false
	}

	if p.bmp != nil && p.vp.valid() {
		dst := gfx.Rect{X: p.vp.offsetX, Y: p.vp.offsetY, W: p.vp.viewW, H: p.vp.viewH}
		c.PushClip(p.canvasCard.Inset(2, 2))
		c.DrawBitmap(p.bmp, dst, 1.0, p.vp.scale >= 2.5)

		// 1. Hover crosshair across full image bounds: rgb(255, 64, 64), width 1
		if p.hasHover {
			cx, cy := p.vp.imagePointToView(p.hoverPt)
			hoverCol := gfx.RGBA(255, 64, 64, 0.92)
			c.Line(dst.X, cy, dst.Right(), cy, hoverCol, 1, false)
			c.Line(cx, dst.Y, cx, dst.Bottom(), hoverCol, 1, false)
		}

		// 2. Golden XY cross marker: rgb(255, 211, 105), width 2, arm 16
		if p.hasCross {
			cx, cy := p.vp.imagePointToView(p.crossMarker)
			crossCol := gfx.RGBA(255, 211, 105, 1)
			const arm = float32(16)
			c.Line(cx-arm, cy, cx+arm, cy, crossCol, 2, false)
			c.Line(cx, cy-arm, cx, cy+arm, crossCol, 2, false)
		}

		// 3. Green finalized drag selection box: rgb(80, 250, 123), width 2
		if p.hasSelectBox {
			r := p.vp.imageBoxToViewRect(p.selectionBox)
			c.StrokeRect(r, gfx.RGBA(80, 250, 123, 1), 2)
		}

		// 4. Red XYWH input box: rgb(255, 77, 79), width 3
		if p.hasInputBox {
			r := p.vp.imageBoxToViewRect(p.inputBox)
			c.StrokeRect(r, gfx.RGBA(255, 77, 79, 1), 3)
		}

		// 5. Cyan live drag box: rgb(0, 191, 255), width 2
		if p.dragging {
			r := p.vp.imageBoxToViewRect(BBoxFromPoints(p.dragA, p.dragB))
			c.StrokeRect(r, gfx.RGBA(0, 191, 255, 1), 2)
		}
		c.PopClip()
	}
	return keep
}

func (p *bboxPage) statusSummary() (hint, count string, isErr bool) {
	if p.errMsg != "" {
		return p.errMsg, "", true
	}
	if p.img == nil {
		return i18n.Tr("拖入图片、Ctrl+V 粘贴或点击截图导入以测量像素坐标与 BBox"), i18n.Tr("未加载"), false
	}
	return p.bboxInfo, fmt.Sprintf("%d × %d px", p.imgW, p.imgH), false
}
