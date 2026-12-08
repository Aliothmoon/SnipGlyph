//go:build windows

package ui

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// ImageViewerEntry represents one lazy-decoded item inside the built-in Image Viewer gallery.
type ImageViewerEntry struct {
	Title   string
	Load    func() (*image.NRGBA, error)
	LoadRaw func() ([]byte, error)
}

// ImageViewerOptions configures SnipGlyph's built-in lightweight GPU Image Viewer window.
type ImageViewerOptions struct {
	Title       string
	Initial     *image.NRGBA
	Gallery     []ImageViewerEntry
	InitialIdx  int
	OnPin       func(img *image.NRGBA)
	OnPinGIF    func(gifBytes []byte, title string)
	OnEdit      func(img *image.NRGBA)
	OnSave      func(img *image.NRGBA)
	OnOpenBench func(img *image.NRGBA, name string)
	OnOpenBBox  func(img *image.NRGBA, name string)
	OnToast     func(msg string)
}

var (
	viewerSizeMu sync.Mutex
	viewerLastW  = 980
	viewerLastH  = 680
)

// IsImageFilePath reports whether path has a supported raster image file extension.
func IsImageFilePath(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png", ".jpg", ".jpeg", ".bmp", ".webp", ".gif":
		return true
	default:
		return false
	}
}

// DecodeImageBytes decodes PNG/JPEG/BMP/WebP/GIF bytes into a contiguous *image.NRGBA.
func DecodeImageBytes(data []byte) (*image.NRGBA, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty image bytes")
	}
	im, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		im, _, err = image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
	}
	return imageToNRGBA(im), nil
}

// DecodeImageFile decodes a raster image file on disk into *image.NRGBA.
func DecodeImageFile(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	im, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	return imageToNRGBA(im), nil
}

func imageToNRGBA(im image.Image) *image.NRGBA {
	if im == nil {
		return nil
	}
	if n, ok := im.(*image.NRGBA); ok && n.Rect.Min.X == 0 && n.Rect.Min.Y == 0 {
		return n
	}
	b := im.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), im, b.Min, draw.Src)
	return out
}

func rotateNRGBA90CW(src *image.NRGBA) *image.NRGBA {
	if src == nil {
		return nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, h, w))
	for y := 0; y < h; y++ {
		sRow := y * src.Stride
		for x := 0; x < w; x++ {
			si := sRow + x*4
			dx, dy := h-1-y, x
			di := dy*dst.Stride + dx*4
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}

func rotateNRGBA90CCW(src *image.NRGBA) *image.NRGBA {
	if src == nil {
		return nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, h, w))
	for y := 0; y < h; y++ {
		sRow := y * src.Stride
		for x := 0; x < w; x++ {
			si := sRow + x*4
			dx, dy := y, w-1-x
			di := dy*dst.Stride + dx*4
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}

func flipNRGBAHorizontal(src *image.NRGBA) *image.NRGBA {
	if src == nil {
		return nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sRow := y * src.Stride
		dRow := y * dst.Stride
		for x := 0; x < w; x++ {
			si := sRow + x*4
			di := dRow + (w-1-x)*4
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}

// OpenImageViewer launches SnipGlyph's built-in GPU Image Viewer window with cursor-centered zoom,
// smooth drag panning, 1:1 / Fit toggle, 90° rotation, horizontal mirror, checkerboard alpha backdrop,
// live pixel inspector, clipboard gallery navigation, drag-and-drop file loading, and 1-click actions.
func OpenImageViewer(opts ImageViewerOptions) (*host.Window, error) {
	th := theme.Current()

	gallery := opts.Gallery
	idx := opts.InitialIdx
	if len(gallery) == 0 && opts.Initial != nil {
		initImg := opts.Initial
		initTitle := opts.Title
		if initTitle == "" {
			initTitle = fmt.Sprintf("%d × %d", initImg.Bounds().Dx(), initImg.Bounds().Dy())
		}
		gallery = []ImageViewerEntry{{
			Title: initTitle,
			Load:  func() (*image.NRGBA, error) { return initImg, nil },
		}}
		idx = 0
	}
	if idx < 0 || idx >= len(gallery) {
		idx = 0
	}

	viewerSizeMu.Lock()
	winW, winH := viewerLastW, viewerLastH
	viewerSizeMu.Unlock()

	var (
		win         *host.Window
		curImg      *image.NRGBA
		curTitle    string
		loading     bool
		loadSeq     int
		bmp         *com.ID2D1Bitmap1
		bmpEpoch    uint64
		bmpDirty    bool
		stageR      gfx.Rect
		dstR        gfx.Rect
		zoom        = float32(1.0)
		fitMode     = true
		panX, panY  float32
		dragging    bool
		dragLastX   float32
		dragLastY   float32
		checkerBg   = true
		hoverOK     bool
		hoverPxX    int
		hoverPxY    int
		tip         widget.Tooltip
		curGIFBytes []byte
		animFrames  []*image.NRGBA
		animDelays  []time.Duration
		animIdx     int
		animTick    time.Time
		animTimer   *time.Timer
	)

	stopAnim := func() {
		if animTimer != nil {
			animTimer.Stop()
			animTimer = nil
		}
	}

	tb := widget.NewTitleBar(i18n.Tr("看图 · SnipGlyph"), icons.Image)
	tb.ShowMin = true
	tb.ShowMax = true

	computeFitZoom := func() float32 {
		if curImg == nil || stageR.Empty() {
			return 1.0
		}
		iw := float32(max(1, curImg.Bounds().Dx()))
		ih := float32(max(1, curImg.Bounds().Dy()))
		availW := max(32, stageR.W-24)
		availH := max(32, stageR.H-24)
		return min(availW/iw, availH/ih, 1.0)
	}

	resetFit := func() {
		fitMode = true
		panX, panY = 0, 0
		zoom = computeFitZoom()
	}

	setZoomAt := func(newZoom, pivotX, pivotY float32) {
		if curImg == nil || stageR.Empty() {
			return
		}
		newZoom = max(0.05, min(32.0, newZoom))
		oldZoom := zoom
		if fitMode {
			oldZoom = computeFitZoom()
		}
		if oldZoom <= 0 {
			oldZoom = 1
		}
		cx := stageR.X + stageR.W*0.5 + panX
		cy := stageR.Y + stageR.H*0.5 + panY
		relX := (pivotX - cx) / oldZoom
		relY := (pivotY - cy) / oldZoom
		fitMode = false
		zoom = newZoom
		newCX := pivotX - relX*newZoom
		newCY := pivotY - relY*newZoom
		panX = newCX - (stageR.X + stageR.W*0.5)
		panY = newCY - (stageR.Y + stageR.H*0.5)
	}

	updateHoverPixel := func(mx, my float32) {
		hoverOK = false
		if curImg == nil || dstR.Empty() || !stageR.Contains(mx, my) || !dstR.Contains(mx, my) {
			return
		}
		iw, ih := curImg.Bounds().Dx(), curImg.Bounds().Dy()
		if iw <= 0 || ih <= 0 {
			return
		}
		px := int((mx - dstR.X) * float32(iw) / max(1, dstR.W))
		py := int((my - dstR.Y) * float32(ih) / max(1, dstR.H))
		px = max(0, min(iw-1, px))
		py = max(0, min(ih-1, py))
		hoverPxX, hoverPxY = px, py
		hoverOK = true
	}

	applyLoadedImage := func(im *image.NRGBA, title string) {
		if im == nil {
			return
		}
		curImg = im
		curTitle = strings.TrimSpace(title)
		if curTitle == "" {
			curTitle = fmt.Sprintf("%d × %d", im.Bounds().Dx(), im.Bounds().Dy())
		}
		tb.Title = i18n.Tr("看图 · ") + filepath.Base(curTitle)
		bmpDirty = true
		hoverOK = false
		resetFit()
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}

	applyLoadedMedia := func(im *image.NRGBA, rawBytes []byte, frames []*image.NRGBA, delays []time.Duration, title string) {
		stopAnim()
		if len(frames) > 0 {
			curGIFBytes = rawBytes
			animFrames = frames
			animDelays = delays
			animIdx = 0
			animTick = time.Now()
			im = frames[0]
		} else {
			curGIFBytes = nil
			animFrames = nil
			animDelays = nil
			animIdx = 0
		}
		applyLoadedImage(im, title)
	}

	loadGalleryIndex := func(newIdx int) {
		if len(gallery) == 0 {
			return
		}
		stopAnim()
		newIdx = (newIdx%len(gallery) + len(gallery)) % len(gallery)
		idx = newIdx
		entry := gallery[idx]
		loadSeq++
		seq := loadSeq
		loading = true
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
		go func() {
			var rawBytes []byte
			var frames []*image.NRGBA
			var delays []time.Duration
			if entry.LoadRaw != nil {
				if raw, rErr := entry.LoadRaw(); rErr == nil && winclip.IsGIFBytes(raw) {
					if frms, dls, _, _, gErr := winclip.DecodeGIFAnimation(raw, 0); gErr == nil && len(frms) > 0 {
						rawBytes = raw
						frames = frms
						delays = dls
					}
				}
			}
			var im *image.NRGBA
			var err error
			if len(frames) > 0 {
				im = frames[0]
			} else if entry.Load != nil {
				im, err = entry.Load()
			}
			Post(func() {
				if seq != loadSeq || (win != nil && win.Closed()) {
					return
				}
				loading = false
				if err == nil && im != nil {
					applyLoadedMedia(im, rawBytes, frames, delays, entry.Title)
				} else if win != nil && !win.Closed() {
					win.Invalidate()
				}
			})
		}()
	}

	openDiskDialog := func() {
		if p, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("打开图片"), i18n.Tr("图片文件 (*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif)"), "*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif"); ok && p != "" {
			go func() {
				var raw []byte
				var frames []*image.NRGBA
				var delays []time.Duration
				if data := winclip.ReadGIFFileLimited(p, 64<<20); len(data) > 0 {
					if frms, dls, _, _, gErr := winclip.DecodeGIFAnimation(data, 0); gErr == nil && len(frms) > 0 {
						raw, frames, delays = data, frms, dls
					}
				}
				var im *image.NRGBA
				var err error
				if len(frames) > 0 {
					im = frames[0]
				} else {
					im, err = DecodeImageFile(p)
				}
				if err != nil || im == nil {
					return
				}
				rawCopy := raw
				Post(func() {
					gallery = append(gallery, ImageViewerEntry{
						Title: filepath.Base(p),
						Load:  func() (*image.NRGBA, error) { return im, nil },
						LoadRaw: func() ([]byte, error) {
							return rawCopy, nil
						},
					})
					idx = len(gallery) - 1
					applyLoadedMedia(im, rawCopy, frames, delays, filepath.Base(p))
				})
			}()
		}
	}

	btnPrev := widget.Button{Kind: widget.ButtonIcon, Icon: icons.ChevronLeft, Tooltip: i18n.Tr("上一张 (←)")}
	btnNext := widget.Button{Kind: widget.ButtonIcon, Icon: icons.ChevronRight, Tooltip: i18n.Tr("下一张 (→)")}
	btnOpen := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Folder, Tooltip: i18n.Tr("打开本地图片 (Ctrl+O)")}
	btnFit := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("适应"), Tooltip: i18n.Tr("适应窗口 (双击 / 0)")}
	btn100 := widget.Button{Kind: widget.ButtonSubtle, Text: "1:1", Tooltip: i18n.Tr("原始尺寸 100% (1)")}
	btnZoomOut := widget.Button{Kind: widget.ButtonSubtle, Text: "−", Tooltip: i18n.Tr("缩小 (-)")}
	btnZoomIn := widget.Button{Kind: widget.ButtonSubtle, Text: "+", Tooltip: i18n.Tr("放大 (+)")}
	btnRotL := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("左旋"), Tooltip: i18n.Tr("逆时针旋转 90° (Shift+R)")}
	btnRotR := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("右旋"), Tooltip: i18n.Tr("顺时针旋转 90° (R)")}
	btnFlipH := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("镜像"), Tooltip: i18n.Tr("水平镜像翻转 (H)")}
	btnChecker := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("棋盘"), Active: true, Tooltip: i18n.Tr("切换透明棋盘格底色 (B)")}

	btnBench := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Stitch, Text: i18n.Tr("工作台"), Tooltip: i18n.Tr("发送到图片工作台")}
	btnBBox := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Crop, Text: "BBox", Tooltip: i18n.Tr("在 BBox 坐标工具中打开")}
	btnEdit := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Edit, Text: i18n.Tr("标注"), Tooltip: i18n.Tr("打开标注编辑器")}
	btnPin := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Pin, Text: i18n.Tr("贴图"), Tooltip: i18n.Tr("贴到屏幕")}
	btnSave := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Save, Text: i18n.Tr("保存"), Tooltip: i18n.Tr("保存图片 (Ctrl+S)")}
	btnCopy := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Copy, Text: i18n.Tr("复制"), Tooltip: i18n.Tr("复制图片 (Ctrl+C)")}

	btnPrev.OnClick = func() {
		if len(gallery) > 1 {
			loadGalleryIndex(idx - 1)
		}
	}
	btnNext.OnClick = func() {
		if len(gallery) > 1 {
			loadGalleryIndex(idx + 1)
		}
	}
	btnOpen.OnClick = openDiskDialog
	btnFit.OnClick = func() {
		resetFit()
		if win != nil {
			win.Invalidate()
		}
	}
	btn100.OnClick = func() {
		fitMode = false
		zoom = 1.0
		panX, panY = 0, 0
		if win != nil {
			win.Invalidate()
		}
	}
	btnZoomOut.OnClick = func() {
		cur := zoom
		if fitMode {
			cur = computeFitZoom()
		}
		setZoomAt(cur/1.25, stageR.X+stageR.W*0.5, stageR.Y+stageR.H*0.5)
		if win != nil {
			win.Invalidate()
		}
	}
	btnZoomIn.OnClick = func() {
		cur := zoom
		if fitMode {
			cur = computeFitZoom()
		}
		setZoomAt(cur*1.25, stageR.X+stageR.W*0.5, stageR.Y+stageR.H*0.5)
		if win != nil {
			win.Invalidate()
		}
	}
	btnRotL.OnClick = func() {
		if curImg != nil {
			if len(animFrames) > 1 {
				for i := range animFrames {
					animFrames[i] = rotateNRGBA90CCW(animFrames[i])
				}
				curImg = animFrames[animIdx]
				curGIFBytes = nil
			} else {
				curImg = rotateNRGBA90CCW(curImg)
			}
			bmpDirty = true
			resetFit()
			if win != nil {
				win.Invalidate()
			}
		}
	}
	btnRotR.OnClick = func() {
		if curImg != nil {
			if len(animFrames) > 1 {
				for i := range animFrames {
					animFrames[i] = rotateNRGBA90CW(animFrames[i])
				}
				curImg = animFrames[animIdx]
				curGIFBytes = nil
			} else {
				curImg = rotateNRGBA90CW(curImg)
			}
			bmpDirty = true
			resetFit()
			if win != nil {
				win.Invalidate()
			}
		}
	}
	btnFlipH.OnClick = func() {
		if curImg != nil {
			if len(animFrames) > 1 {
				for i := range animFrames {
					animFrames[i] = flipNRGBAHorizontal(animFrames[i])
				}
				curImg = animFrames[animIdx]
				curGIFBytes = nil
			} else {
				curImg = flipNRGBAHorizontal(curImg)
			}
			bmpDirty = true
			if win != nil {
				win.Invalidate()
			}
		}
	}
	btnChecker.OnClick = func() {
		checkerBg = !checkerBg
		btnChecker.Active = checkerBg
		if win != nil {
			win.Invalidate()
		}
	}
	btnCopy.OnClick = func() {
		if len(curGIFBytes) > 0 {
			raw := curGIFBytes
			winclip.SetGIFBytesAsync(raw, func(err error) {
				if err == nil && opts.OnToast != nil {
					Post(func() { opts.OnToast(i18n.Tr("GIF 动图已复制到剪贴板")) })
				}
			})
			return
		}
		if curImg == nil {
			return
		}
		im := curImg
		winclip.SetImageAsync(im, true, func(err error) {
			if err == nil && opts.OnToast != nil {
				Post(func() { opts.OnToast(i18n.Tr("图片已复制到剪贴板")) })
			}
		})
	}
	btnSave.OnClick = func() {
		if curImg == nil {
			return
		}
		if len(curGIFBytes) > 0 {
			defaultName := fmt.Sprintf("anim_%dx%d.gif", curImg.Bounds().Dx(), curImg.Bounds().Dy())
			if strings.EqualFold(filepath.Ext(curTitle), ".gif") {
				defaultName = filepath.Base(curTitle)
			}
			if path, ok, _ := save.ShowClassicSaveDialog("", defaultName); ok && path != "" {
				if strings.EqualFold(filepath.Ext(path), ".gif") {
					if err := os.WriteFile(path, curGIFBytes, 0o644); err == nil && opts.OnToast != nil {
						opts.OnToast(i18n.Tr("已保存 GIF 动图"))
					}
					return
				}
				fmtKind := save.FormatFromExt(path)
				if data, err := save.Encode(curImg, fmtKind, save.EncodeOptions{Quality: 92}); err == nil {
					_ = os.WriteFile(path, data, 0o644)
					if opts.OnToast != nil {
						opts.OnToast(i18n.Tr("已保存当前帧图片"))
					}
				}
			}
			return
		}
		im := curImg
		if opts.OnSave != nil {
			opts.OnSave(im)
			return
		}
		if path, ok, _ := save.ShowClassicSaveDialog("", fmt.Sprintf("image_%dx%d.png", im.Bounds().Dx(), im.Bounds().Dy())); ok && path != "" {
			fmtKind := save.FormatFromExt(path)
			if data, err := save.Encode(im, fmtKind, save.EncodeOptions{Quality: 92}); err == nil {
				_ = os.WriteFile(path, data, 0o644)
				if opts.OnToast != nil {
					opts.OnToast(i18n.Tr("已保存图片"))
				}
			}
		}
	}
	btnPin.OnClick = func() {
		if len(curGIFBytes) > 0 && opts.OnPinGIF != nil {
			opts.OnPinGIF(curGIFBytes, curTitle)
			return
		}
		if curImg != nil && opts.OnPin != nil {
			opts.OnPin(curImg)
		}
	}
	btnEdit.OnClick = func() {
		if curImg != nil && opts.OnEdit != nil {
			opts.OnEdit(curImg)
		}
	}
	btnBench.OnClick = func() {
		if curImg != nil && opts.OnOpenBench != nil {
			opts.OnOpenBench(curImg, curTitle)
		}
	}
	btnBBox.OnClick = func() {
		if curImg != nil && opts.OnOpenBBox != nil {
			opts.OnOpenBBox(curImg, curTitle)
		}
	}

	saveNormalSize := func() {
		if win != nil && !win.Closed() && !win.Maximized() && !win.Minimized() {
			viewerSizeMu.Lock()
			viewerLastW = int(win.WidthDIP())
			viewerLastH = int(win.HeightDIP())
			viewerSizeMu.Unlock()
		}
	}
	closeWin := func() {
		saveNormalSize()
		if win != nil && !win.Closed() {
			win.FadeClose(theme.Current().ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	tb.OnMinimize = func() {
		if win != nil {
			win.Minimize()
		}
	}
	tb.OnMaximize = func() {
		if win != nil {
			win.ToggleMaximize()
		}
	}

	leftBtns := []*widget.Button{
		&btnPrev, &btnNext, &btnOpen,
		&btnFit, &btn100, &btnZoomOut, &btnZoomIn,
		&btnRotL, &btnRotR, &btnFlipH, &btnChecker,
	}
	rightBtns := []*widget.Button{
		&btnBench, &btnBBox, &btnEdit, &btnPin, &btnSave, &btnCopy,
	}
	allBtns := append(append([]*widget.Button(nil), leftBtns...), rightBtns...)

	layout := func(w, h float32) {
		tb.Layout(w, win != nil && win.Maximized())
		hasImg := curImg != nil
		btnPrev.Disabled = len(gallery) <= 1
		btnNext.Disabled = len(gallery) <= 1
		for _, b := range []*widget.Button{&btnFit, &btn100, &btnZoomOut, &btnZoomIn, &btnRotL, &btnRotR, &btnFlipH, &btnCopy, &btnSave} {
			b.Disabled = !hasImg
		}
		btnPin.Disabled = !hasImg || (opts.OnPin == nil && (len(curGIFBytes) == 0 || opts.OnPinGIF == nil))
		btnEdit.Disabled = !hasImg || opts.OnEdit == nil
		btnBench.Disabled = !hasImg || opts.OnOpenBench == nil
		btnBBox.Disabled = !hasImg || opts.OnOpenBBox == nil
		btnFit.Active = fitMode
		btn100.Active = !fitMode && math.Abs(float64(zoom-1.0)) < 0.005

		y := tb.Height + 5
		x := float32(12)
		for _, b := range []*widget.Button{&btnPrev, &btnNext, &btnOpen} {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 28, H: 28}
			x += 30
		}
		x += 6
		for _, b := range []*widget.Button{&btnFit, &btn100} {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 40, H: 28}
			x += 42
		}
		for _, b := range []*widget.Button{&btnZoomOut, &btnZoomIn} {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 26, H: 28}
			x += 28
		}
		x += 6
		for _, b := range []*widget.Button{&btnRotL, &btnRotR, &btnFlipH, &btnChecker} {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 40, H: 28}
			x += 42
		}

		stageTop := tb.Height + 38
		stageR = gfx.Rect{X: 12, Y: stageTop, W: max(80, w-24), H: max(80, h-stageTop-40)}

		rx := w - 12
		by := h - 34
		placeRight := func(b *widget.Button, bw float32, show bool) {
			if !show {
				b.Bounds = gfx.Rect{}
				return
			}
			rx -= bw
			b.Bounds = gfx.Rect{X: rx, Y: by, W: bw, H: 28}
			rx -= 6
		}
		placeRight(&btnCopy, uiBtnWidth(&btnCopy), true)
		placeRight(&btnSave, uiBtnWidth(&btnSave), true)
		placeRight(&btnPin, uiBtnWidth(&btnPin), opts.OnPin != nil || opts.OnPinGIF != nil)
		placeRight(&btnEdit, uiBtnWidth(&btnEdit), opts.OnEdit != nil)
		placeRight(&btnBBox, uiBtnWidth(&btnBBox), opts.OnOpenBBox != nil)
		placeRight(&btnBench, uiBtnWidth(&btnBench), opts.OnOpenBench != nil)
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("看图 · SnipGlyph"),
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  640,
		MinHeightDIP: 440,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnDropFiles: func(paths []string) {
			var entries []ImageViewerEntry
			for _, p := range paths {
				if !IsImageFilePath(p) {
					continue
				}
				fp := p
				entries = append(entries, ImageViewerEntry{
					Title: filepath.Base(fp),
					Load:  func() (*image.NRGBA, error) { return DecodeImageFile(fp) },
					LoadRaw: func() ([]byte, error) {
						return winclip.ReadGIFFileLimited(fp, 64<<20), nil
					},
				})
			}
			if len(entries) > 0 {
				gallery = entries
				loadGalleryIndex(0)
			}
		},
		OnDestroy: func() {
			stopAnim()
			saveNormalSize()
			com.Release(&bmp)
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			now := time.Now()

			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}

			var hovTip string
			var hovRect gfx.Rect
			for _, b := range allBtns {
				if b.Bounds.Empty() {
					continue
				}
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

			switch ev.Kind {
			case host.EventResize:
				saveNormalSize()
			case host.EventKeyDown:
				if ev.Mods.Ctrl {
					switch ev.VK {
					case 'C':
						btnCopy.OnClick()
						return
					case 'S':
						btnSave.OnClick()
						return
					case 'O':
						openDiskDialog()
						return
					case 'V':
						go func() {
							rc, err := winclip.ReadRich(context.Background())
							if err != nil {
								return
							}
							if len(rc.GIF) > 0 {
								if frames, delays, origW, origH, gErr := winclip.DecodeGIFAnimation(rc.GIF, 0); gErr == nil && len(frames) > 0 {
									rawCopy := rc.GIF
									first := frames[0]
									title := i18n.Trf("粘贴 GIF %d×%d", origW, origH)
									if len(rc.Files) == 1 {
										title = filepath.Base(rc.Files[0])
									}
									Post(func() {
										gallery = append(gallery, ImageViewerEntry{
											Title:   title,
											Load:    func() (*image.NRGBA, error) { return first, nil },
											LoadRaw: func() ([]byte, error) { return rawCopy, nil },
										})
										idx = len(gallery) - 1
										applyLoadedMedia(first, rawCopy, frames, delays, title)
									})
									return
								}
							}
							if rc.Image != nil {
								im := imageToNRGBA(rc.Image)
								Post(func() {
									gallery = append(gallery, ImageViewerEntry{
										Title: i18n.Trf("粘贴图片 %d×%d", im.Bounds().Dx(), im.Bounds().Dy()),
										Load:  func() (*image.NRGBA, error) { return im, nil },
									})
									idx = len(gallery) - 1
									applyLoadedMedia(im, nil, nil, nil, gallery[idx].Title)
								})
							} else if len(rc.Files) > 0 && IsImageFilePath(rc.Files[0]) {
								fp := rc.Files[0]
								im, err := DecodeImageFile(fp)
								if err == nil && im != nil {
									Post(func() {
										gallery = append(gallery, ImageViewerEntry{
											Title: filepath.Base(fp),
											Load:  func() (*image.NRGBA, error) { return im, nil },
										})
										idx = len(gallery) - 1
										applyLoadedMedia(im, nil, nil, nil, filepath.Base(fp))
									})
								}
							}
						}()
						return
					case '0':
						btnFit.OnClick()
						return
					case '1':
						btn100.OnClick()
						return
					}
				}
				switch ev.VK {
				case 0x1B: // Esc
					closeWin()
				case 0x25: // Left
					btnPrev.OnClick()
				case 0x27: // Right
					btnNext.OnClick()
				case '0':
					btnFit.OnClick()
				case '1':
					btn100.OnClick()
				case 0xBB, 0x6B: // + / Numpad +
					btnZoomIn.OnClick()
				case 0xBD, 0x6D: // - / Numpad -
					btnZoomOut.OnClick()
				case 'R':
					if ev.Mods.Shift {
						btnRotL.OnClick()
					} else {
						btnRotR.OnClick()
					}
				case 'H':
					btnFlipH.OnClick()
				case 'B':
					btnChecker.OnClick()
				}

			case host.EventMouseWheel:
				if curImg != nil && stageR.Contains(ev.X, ev.Y) {
					cur := zoom
					if fitMode {
						cur = computeFitZoom()
					}
					factor := float32(math.Pow(1.18, float64(ev.WheelDelta)/120.0))
					setZoomAt(cur*factor, ev.X, ev.Y)
					updateHoverPixel(ev.X, ev.Y)
					win.Invalidate()
				}

			case host.EventMouseDoubleClick:
				if ev.Button == host.ButtonLeft && curImg != nil && stageR.Contains(ev.X, ev.Y) {
					if fitMode || math.Abs(float64(zoom-1.0)) > 0.01 {
						setZoomAt(1.0, ev.X, ev.Y)
					} else {
						resetFit()
					}
					updateHoverPixel(ev.X, ev.Y)
					win.Invalidate()
				}

			case host.EventMouseDown:
				if ev.Button == host.ButtonLeft && curImg != nil && stageR.Contains(ev.X, ev.Y) {
					dragging = true
					dragLastX, dragLastY = ev.X, ev.Y
					if fitMode {
						zoom = computeFitZoom()
						fitMode = false
					}
					win.SetCapture()
					win.SetCursor(host.CursorSizeAll)
				}

			case host.EventMouseMove:
				if dragging {
					panX += ev.X - dragLastX
					panY += ev.Y - dragLastY
					dragLastX, dragLastY = ev.X, ev.Y
					win.SetCursor(host.CursorSizeAll)
					win.Invalidate()
					return
				}
				oldOK, oldX, oldY := hoverOK, hoverPxX, hoverPxY
				updateHoverPixel(ev.X, ev.Y)
				if hovTip == "" {
					if curImg != nil && stageR.Contains(ev.X, ev.Y) {
						win.SetCursor(host.CursorHand)
					} else {
						win.SetCursor(host.CursorArrow)
					}
				}
				if hoverOK != oldOK || hoverPxX != oldX || hoverPxY != oldY {
					win.Invalidate()
				}

			case host.EventMouseUp:
				if dragging && ev.Button == host.ButtonLeft {
					dragging = false
					win.ReleaseCapture()
					updateHoverPixel(ev.X, ev.Y)
					win.SetCursor(host.CursorHand)
					win.Invalidate()
				}

			case host.EventMouseLeave:
				if hoverOK {
					hoverOK = false
					win.Invalidate()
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
			} else {
				c.StrokeRoundedRect(c.Bounds(), theme.RadiusWindow, pal.StrokeStrong, 1)
			}
			anim := tb.Draw(c, curTh, now)

			c.FillRoundedRect(stageR, 8, pal.Layer)
			c.StrokeRoundedRect(stageR, 8, pal.Stroke, 1)

			if curImg == nil {
				msg := i18n.Tr("拖入图片文件、按 Ctrl+V 粘贴或点击左上角打开图片")
				if loading {
					msg = i18n.Tr("正在解码原始分辨率图片…")
				}
				c.DrawText(msg, stageR.Inset(24, 24), gfx.TextStyle{
					Family: curTh.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
				}, pal.Ink3)
			} else {
				if len(animFrames) > 1 && win != nil && !win.Closed() && !win.Minimized() {
					if animTick.IsZero() {
						animTick = now
					}
					delay := 100 * time.Millisecond
					if animIdx < len(animDelays) && animDelays[animIdx] > 0 {
						delay = animDelays[animIdx]
					}
					if now.Sub(animTick) >= delay {
						animIdx = (animIdx + 1) % len(animFrames)
						curImg = animFrames[animIdx]
						animTick = now
						bmpDirty = true
						if animIdx < len(animDelays) && animDelays[animIdx] > 0 {
							delay = animDelays[animIdx]
						}
					}
					rem := delay - now.Sub(animTick)
					if rem < 10*time.Millisecond {
						rem = 10 * time.Millisecond
					}
					stopAnim()
					seqNow := loadSeq
					animTimer = time.AfterFunc(rem, func() {
						Post(func() {
							if seqNow != loadSeq || len(animFrames) <= 1 || win == nil || win.Closed() || win.Minimized() {
								return
							}
							win.Invalidate()
						})
					})
				} else {
					stopAnim()
				}
				curEpoch := host.Device().Epoch()
				if (bmpDirty || bmp == nil || bmpEpoch != curEpoch) && win.Surface() != nil {
					if bmpEpoch != curEpoch {
						com.Release(&bmp)
					}
					_ = win.Surface().UpdateBitmapFromNRGBA(&bmp, curImg.Bounds().Dx(), curImg.Bounds().Dy(), curImg.Stride, curImg.Pix)
					bmpEpoch = curEpoch
					bmpDirty = false
				}
				effZoom := zoom
				if fitMode {
					effZoom = computeFitZoom()
				}
				iw := float32(curImg.Bounds().Dx())
				ih := float32(curImg.Bounds().Dy())
				dw := max(1, iw*effZoom)
				dh := max(1, ih*effZoom)
				dstR = gfx.Rect{
					X: stageR.X + (stageR.W-dw)*0.5 + panX,
					Y: stageR.Y + (stageR.H-dh)*0.5 + panY,
					W: dw,
					H: dh,
				}

				clip := stageR.Inset(2, 2)
				c.PushClip(clip)
				visDst := gfx.Rect{
					X: max(clip.X, dstR.X),
					Y: max(clip.Y, dstR.Y),
				}
				visRight := min(clip.Right(), dstR.Right())
				visBot := min(clip.Bottom(), dstR.Bottom())
				if visRight > visDst.X && visBot > visDst.Y {
					visDst.W = visRight - visDst.X
					visDst.H = visBot - visDst.Y
					if checkerBg {
						drawCheckerboard(c, visDst, curTh.Dark)
					} else {
						c.FillRect(visDst, gfx.RGBA(18, 20, 24, 1))
					}
				}
				if bmp != nil {
					c.DrawBitmap(bmp, dstR, 1.0, effZoom >= 2.5)
				}
				c.StrokeRect(dstR, pal.StrokeStrong, 1)
				c.PopClip()
			}

			for _, b := range allBtns {
				if !b.Bounds.Empty() && b.Draw(c, curTh, now) {
					anim = true
				}
			}

			statusMaxX := w - 24
			for _, b := range rightBtns {
				if !b.Bounds.Empty() && b.Bounds.X-10 < statusMaxX {
					statusMaxX = b.Bounds.X - 10
				}
			}
			if statusMaxX > 24 && curImg != nil {
				effZoom := zoom
				if fitMode {
					effZoom = computeFitZoom()
				}
				var parts []string
				if len(gallery) > 1 {
					parts = append(parts, fmt.Sprintf("%d/%d", idx+1, len(gallery)))
				}
				if len(animFrames) > 1 {
					parts = append(parts, i18n.Trf("GIF %d/%d帧", animIdx+1, len(animFrames)))
				}
				parts = append(parts,
					fmt.Sprintf("%d × %d px", curImg.Bounds().Dx(), curImg.Bounds().Dy()),
					fmt.Sprintf("%.0f%%", effZoom*100),
				)
				if hoverOK {
					off := hoverPxY*curImg.Stride + hoverPxX*4
					if off+3 < len(curImg.Pix) {
						r, g, b := curImg.Pix[off], curImg.Pix[off+1], curImg.Pix[off+2]
						parts = append(parts, fmt.Sprintf("(%d, %d) #%02X%02X%02X", hoverPxX, hoverPxY, r, g, b))
					}
				}
				c.DrawText(strings.Join(parts, "  ·  "), gfx.Rect{X: 14, Y: h - 34, W: max(32, statusMaxX-14), H: 28}, gfx.TextStyle{
					Family: curTh.FontMono, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
				}, pal.Ink2)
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
	win.FadeShow(true, th.ReducedMotion)
	if len(gallery) > 0 {
		if opts.Initial != nil && len(opts.Gallery) == 0 {
			applyLoadedImage(opts.Initial, gallery[0].Title)
		} else {
			loadGalleryIndex(idx)
		}
	}
	return win, nil
}

func drawCheckerboard(c *gfx.Canvas, r gfx.Rect, dark bool) {
	base := gfx.RGBA(244, 245, 247, 1)
	alt := gfx.RGBA(224, 226, 231, 1)
	if dark {
		base = gfx.RGBA(34, 36, 42, 1)
		alt = gfx.RGBA(48, 51, 58, 1)
	}
	c.FillRect(r, base)
	cell := float32(12)
	maxCols := int((r.W / cell) + 2)
	maxRows := int((r.H / cell) + 2)
	if maxCols*maxRows > 3200 {
		cell = max(cell, float32(math.Sqrt(float64(r.W*r.H)/1600.0)))
	}
	startCol := int(math.Floor(float64(r.X / cell)))
	endCol := int(math.Ceil(float64(r.Right() / cell)))
	startRow := int(math.Floor(float64(r.Y / cell)))
	endRow := int(math.Ceil(float64(r.Bottom() / cell)))
	for row := startRow; row < endRow; row++ {
		y0 := max(r.Y, float32(row)*cell)
		y1 := min(r.Bottom(), float32(row+1)*cell)
		if y1 <= y0 {
			continue
		}
		for col := startCol; col < endCol; col++ {
			if (row+col)&1 == 0 {
				continue
			}
			x0 := max(r.X, float32(col)*cell)
			x1 := min(r.Right(), float32(col+1)*cell)
			if x1 > x0 {
				c.FillRect(gfx.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}, alt)
			}
		}
	}
}
