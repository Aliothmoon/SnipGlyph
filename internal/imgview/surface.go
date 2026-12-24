//go:build windows

package imgview

import (
	"encoding/binary"
	"math"
	"unsafe"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/native"
)

// ChannelMode selects GPU-accelerated color channel / visual inspection filters (zero CPU copy).
type ChannelMode uint8

const (
	ChannelRGBA ChannelMode = iota
	ChannelR
	ChannelG
	ChannelB
	ChannelA
	ChannelGrayscale
	ChannelInvert
	ChannelProtanopia   // Red-blindness CVD GPU simulation (Machado 2009)
	ChannelDeuteranopia // Green-blindness CVD GPU simulation (Machado 2009)
	ChannelTritanopia   // Blue-blindness CVD GPU simulation (Machado 2009)
)

func (m ChannelMode) Next() ChannelMode {
	return (m + 1) % 10
}

func (m ChannelMode) Label() string {
	switch m {
	case ChannelR:
		return "R"
	case ChannelG:
		return "G"
	case ChannelB:
		return "B"
	case ChannelA:
		return "A"
	case ChannelGrayscale:
		return "Gray"
	case ChannelInvert:
		return "Invert"
	case ChannelProtanopia:
		return "Protan"
	case ChannelDeuteranopia:
		return "Deutan"
	case ChannelTritanopia:
		return "Tritan"
	default:
		return "RGBA"
	}
}

// Transform holds zero-copy GPU orientation, user rotation/flip, and channel inspection state.
type Transform struct {
	EXIFOrient uint8 // 1..8
	Rot90      int   // 0..3 clockwise 90-degree turns
	FlipH      bool
	FlipV      bool
	Channel    ChannelMode
	Adjust     AdjustParams
}

// DisplaySize returns the upright display dimensions after EXIF orientation and user rotation.
func (t Transform) DisplaySize(rawW, rawH int) (int, int) {
	w, h := rawW, rawH
	if t.EXIFOrient >= 5 && t.EXIFOrient <= 8 {
		w, h = h, w
	}
	if ((t.Rot90%4)+4)%4%2 == 1 {
		w, h = h, w
	}
	return w, h
}

// Matrix builds the exact GPU 3x2 affine transform mapping raw image coordinates [0,rawW]x[0,rawH]
// into upright display coordinates [0,dispW]x[0,dispH].
func (t Transform) Matrix(rawW, rawH int) com.D2D1_MATRIX_3X2_F {
	m, w, h := com.MatrixEXIFOrientation(t.EXIFOrient, float32(rawW), float32(rawH))
	rot := ((t.Rot90 % 4) + 4) % 4
	if rot != 0 {
		rm := com.MatrixRotation90CW(rot, w, h)
		m = com.MatrixMultiply(m, rm)
		if rot%2 == 1 {
			w, h = h, w
		}
	}
	if t.FlipH {
		m = com.MatrixMultiply(m, com.MatrixFlipH(w))
	}
	if t.FlipV {
		m = com.MatrixMultiply(m, com.MatrixFlipV(h))
	}
	return m
}

// InversePixel maps an upright display pixel coordinate (dx, dy) back to raw pixel (rx, ry).
func (t Transform) InversePixel(dx, dy, rawW, rawH int) (int, int) {
	dw, dh := t.DisplaySize(rawW, rawH)
	if dw <= 0 || dh <= 0 {
		return 0, 0
	}
	x, y := dx, dy
	w, h := dw, dh
	if t.FlipV {
		y = h - 1 - y
	}
	if t.FlipH {
		x = w - 1 - x
	}
	// Undo user rotation (clockwise rot90 -> inverse is 4-rot90 CW)
	switch ((t.Rot90 % 4) + 4) % 4 {
	case 1: // undo 90 CW: (x',y') = (h-1-y, x) => x = y', y = h-1-x' where h was pre-rot height (=w now)
		x, y = y, w-1-x
		w, h = h, w
	case 2:
		x, y = w-1-x, h-1-y
	case 3: // undo 270 CW: (x',y') = (y, w-1-x) => x = w-1-y' (=h-1-y'), y = x'
		x, y = h-1-y, x
		w, h = h, w
	}
	// Undo EXIF orientation (1..8)
	switch t.EXIFOrient {
	case 2:
		x = w - 1 - x
	case 3:
		x, y = w-1-x, h-1-y
	case 4:
		y = h - 1 - y
	case 5:
		x, y = y, x
	case 6: // undo 90 CW
		x, y = y, w-1-x
	case 7: // undo transverse (h-1-y, w-1-x)
		x, y = h-1-y, w-1-x
	case 8: // undo 270 CW
		x, y = h-1-y, x
	}
	return x, y
}

// TileSpec describes one rectangular tile in an oversized virtual image grid (with overlap guard).
type TileSpec struct {
	Col, Row int
	SrcX     int // interior logical origin in raw image
	SrcY     int
	SrcW     int
	SrcH     int
	PadX     int // padded fetch origin (includes overlap border for seam-free cubic filtering)
	PadY     int
	PadW     int
	PadH     int
}

// BuildTileGrid partitions a raw image into uniform tiles with 2px overlap seam guards.
func BuildTileGrid(imgW, imgH, tileSize, overlap int) []TileSpec {
	if tileSize < 256 {
		tileSize = 2048
	}
	if overlap < 0 {
		overlap = 0
	}
	cols := (imgW + tileSize - 1) / tileSize
	rows := (imgH + tileSize - 1) / tileSize
	out := make([]TileSpec, 0, cols*rows)
	for r := 0; r < rows; r++ {
		sy := r * tileSize
		sh := min(tileSize, imgH-sy)
		py0 := max(0, sy-overlap)
		py1 := min(imgH, sy+sh+overlap)
		for c := 0; c < cols; c++ {
			sx := c * tileSize
			sw := min(tileSize, imgW-sx)
			px0 := max(0, sx-overlap)
			px1 := min(imgW, sx+sw+overlap)
			out = append(out, TileSpec{
				Col: c, Row: r,
				SrcX: sx, SrcY: sy, SrcW: sw, SrcH: sh,
				PadX: px0, PadY: py0, PadW: px1 - px0, PadH: py1 - py0,
			})
		}
	}
	return out
}

type gpuTile struct {
	spec    TileSpec
	bmp     *com.ID2D1Bitmap1
	lastUse uint64
	bytes   int64
}

type mipLevel struct {
	w, h int
	bgra []byte
	bmp  *com.ID2D1Bitmap1
}

// RenderOptions configures interpolation, color management, and SVG crispness.
type RenderOptions struct {
	NearestThreshold float32 // physical zoom >= this uses NEAREST_NEIGHBOR (default 2.0 = 200%)
	Interacting      bool    // true during active wheel zoom / drag pan -> fast MIP linear
	ColorManagement  bool    // enable GPU ICC ColorManagement when profile present
	MaxTileVRAMBytes int64   // LRU VRAM budget for oversized tile atlas (default 256 MB)
}

// ImageSurface manages GPU bitmaps, 2x MIP pyramids, oversized virtual tile atlases (>16384px),
// D2D1 Effect chains (ICC ColorManagement + ColorMatrix), and cached SVG vector re-rasterization.
type ImageSurface struct {
	img    *imgcodec.DecodedImage
	svgDoc *native.SVGDocument
	anim   *AnimPlayer
	epoch  uint64
	maxTex int

	// Standard image + 2x MIP pyramid (level 0 = full res, level 1 = 1/2, level 2 = 1/4 ...)
	mips []mipLevel

	// Oversized virtual tile atlas (when W > maxTex || H > maxTex || W*H >= 64MP)
	tiled    bool
	overview mipLevel
	tiles    []gpuTile
	useClock uint64
	tileVRAM int64

	// Cached D2D1 Effect chain resources (rebuilt on epoch or ICC change)
	cmEff    *com.ID2D1Effect // CLSID_D2D1ColorMatrix
	cmmEff   *com.ID2D1Effect // CLSID_D2D1ColorManagement
	srcCC    *com.ID2D1ColorContext
	dstCC    *com.ID2D1ColorContext
	iccBound bool

	// Crisp settled vector SVG overlay bitmap
	svgOverlay    *com.ID2D1Bitmap1
	svgOverlayKey svgOverlaySpec
}

type svgOverlaySpec struct {
	outW, outH int
	tx, ty     float32
	scale      float32
}

// SetStatic loads a decoded static/multipage image into the GPU surface (releasing previous VRAM).
func (s *ImageSurface) SetStatic(img *imgcodec.DecodedImage, svgDoc *native.SVGDocument) {
	s.Close()
	s.img = img
	s.svgDoc = svgDoc
	if img == nil || img.Width <= 0 || img.Height <= 0 {
		return
	}
	// Pre-compute CPU 2x MIP pyramid lazily on first upload when maxTex is known.
}

// SetAnimation attaches a streaming AnimPlayer (releasing previous static/anim resources).
func (s *ImageSurface) SetAnimation(anim *AnimPlayer) {
	s.Close()
	s.anim = anim
}

func (s *ImageSurface) Anim() *AnimPlayer               { return s.anim }
func (s *ImageSurface) Decoded() *imgcodec.DecodedImage { return s.img }
func (s *ImageSurface) IsTiled() bool                   { return s.tiled }

// RawSize returns the pre-transform pixel dimensions of the active media.
func (s *ImageSurface) RawSize() (int, int) {
	if s.anim != nil {
		return s.anim.Width(), s.anim.Height()
	}
	if s.img != nil {
		return s.img.Width, s.img.Height
	}
	return 0, 0
}

// EnsureReady creates or recovers GPU resources on the current Direct2D device epoch.
func (s *ImageSurface) EnsureReady(surf *gfx.Surface) {
	if s == nil || surf == nil {
		return
	}
	ep := surf.Device().Epoch()
	if s.epoch != ep {
		s.releaseGPUResources()
		s.epoch = ep
		s.maxTex = surf.MaxBitmapSize()
	}
	if s.anim != nil {
		s.anim.Upload(surf)
		return
	}
	if s.img == nil || len(s.img.PremulBGRA) == 0 {
		return
	}
	if s.maxTex < 2048 {
		s.maxTex = surf.MaxBitmapSize()
	}
	// Decide oversized tile mode vs standard MIP mode
	oversized := s.img.Width > s.maxTex || s.img.Height > s.maxTex || int64(s.img.Width)*int64(s.img.Height) >= 64_000_000
	if oversized {
		s.ensureTiled(surf)
	} else {
		s.ensureStandardMips(surf)
	}
}

func (s *ImageSurface) ensureStandardMips(surf *gfx.Surface) {
	if len(s.mips) == 0 {
		s.tiled = false
		s.mips = append(s.mips, mipLevel{w: s.img.Width, h: s.img.Height, bgra: s.img.PremulBGRA})
		// Build up to 3 half-resolution 2x box-filtered MIP levels for images > 2048px (zero moire shimmer!).
		curW, curH, curPx := s.img.Width, s.img.Height, s.img.PremulBGRA
		for lvl := 0; lvl < 3 && max(curW, curH) > 2048 && min(curW, curH) >= 512; lvl++ {
			nw, nh, nextPx := boxDownsample2xBGRA(curPx, curW, curH)
			s.mips = append(s.mips, mipLevel{w: nw, h: nh, bgra: nextPx})
			curW, curH, curPx = nw, nh, nextPx
		}
	}
	for i := range s.mips {
		if s.mips[i].bmp == nil && len(s.mips[i].bgra) > 0 {
			bmp, err := surf.NewBitmapFromPremulBGRA(s.mips[i].w, s.mips[i].h, s.mips[i].bgra)
			if err == nil && bmp != nil {
				s.mips[i].bmp = bmp
			}
		}
	}
}

func (s *ImageSurface) ensureTiled(surf *gfx.Surface) {
	s.tiled = true
	if s.overview.bmp == nil {
		if len(s.overview.bgra) == 0 {
			ow, oh, opx := boxDownsampleToMaxBGRA(s.img.PremulBGRA, s.img.Width, s.img.Height, 2048)
			s.overview = mipLevel{w: ow, h: oh, bgra: opx}
		}
		if bmp, err := surf.NewBitmapFromPremulBGRA(s.overview.w, s.overview.h, s.overview.bgra); err == nil {
			s.overview.bmp = bmp
		}
	}
	if len(s.tiles) == 0 {
		tileEdge := min(2048, max(512, s.maxTex/2))
		specs := BuildTileGrid(s.img.Width, s.img.Height, tileEdge, 2)
		s.tiles = make([]gpuTile, len(specs))
		for i, sp := range specs {
			s.tiles[i].spec = sp
		}
	}
}

func (s *ImageSurface) uploadTile(surf *gfx.Surface, t *gpuTile, maxVRAM int64) *com.ID2D1Bitmap1 {
	if t.bmp != nil {
		s.useClock++
		t.lastUse = s.useClock
		return t.bmp
	}
	// Slice padded tile rectangle out of raw PremulBGRA
	sp := t.spec
	rawStride := s.img.Stride
	if rawStride <= 0 {
		rawStride = s.img.Width * 4
	}
	tileStride := sp.PadW * 4
	buf := make([]byte, tileStride*sp.PadH)
	for row := 0; row < sp.PadH; row++ {
		srcOff := (sp.PadY+row)*rawStride + sp.PadX*4
		copy(buf[row*tileStride:(row+1)*tileStride], s.img.PremulBGRA[srcOff:srcOff+tileStride])
	}
	bmp, err := surf.NewBitmapFromPremulBGRA(sp.PadW, sp.PadH, buf)
	if err != nil || bmp == nil {
		return nil
	}
	s.useClock++
	t.bmp = bmp
	t.lastUse = s.useClock
	t.bytes = int64(sp.PadW) * int64(sp.PadH) * 4
	s.tileVRAM += t.bytes

	if maxVRAM <= 0 {
		maxVRAM = 256 << 20
	}
	for s.tileVRAM > maxVRAM {
		// Evict least-recently-used tile (excluding current)
		oldest := -1
		var oldestUse uint64 = math.MaxUint64
		for i := range s.tiles {
			if s.tiles[i].bmp != nil && &s.tiles[i] != t && s.tiles[i].lastUse < oldestUse {
				oldestUse = s.tiles[i].lastUse
				oldest = i
			}
		}
		if oldest < 0 {
			break
		}
		com.Release(&s.tiles[oldest].bmp)
		s.tileVRAM -= s.tiles[oldest].bytes
		s.tiles[oldest].bytes = 0
	}
	return t.bmp
}

// Draw renders the image (static, MIP, oversized tile atlas, animated, or settled crisp SVG)
// into viewRect using zero-copy GPU transforms, optional ICC ColorManagement, and ColorMatrix channels.
func (s *ImageSurface) Draw(c *gfx.Canvas, surf *gfx.Surface, view gfx.Rect, cam *Camera, xf Transform, opts RenderOptions) {
	if s == nil || c == nil || surf == nil || cam == nil {
		return
	}
	s.EnsureReady(surf)
	rawW, rawH := s.RawSize()
	if rawW <= 0 || rawH <= 0 {
		return
	}
	dispW, dispH := xf.DisplaySize(rawW, rawH)
	dpi := c.DPI()
	dr := cam.DisplayRect(view, float32(dispW), float32(dispH), dpi)

	// Decide interpolation mode from physical zoom ratio & interaction state
	nearThresh := opts.NearestThreshold
	if nearThresh <= 0 {
		nearThresh = 2.0
	}
	interp := com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC
	if cam.Zoom >= nearThresh {
		interp = com.D2D1_INTERPOLATION_MODE_NEAREST_NEIGHBOR
	} else if opts.Interacting {
		interp = com.D2D1_INTERPOLATION_MODE_MULTI_SAMPLE_LINEAR
	}

	// Settled crisp vector SVG fast path (no rotation/channel filter -> exact viewport resvg raster!)
	if s.svgDoc != nil && !opts.Interacting && xf.Channel == ChannelRGBA && xf.Rot90 == 0 && !xf.FlipH && !xf.FlipV && cam.Zoom > 1.25 {
		if s.drawCrispSVGOverlay(c, surf, view, dr, float32(rawW), float32(rawH), dpi) {
			return
		}
	}

	// Build GPU 3x2 transform: raw pixel coords [0,rawW]x[0,rawH] -> upright [0,dispW]x[0,dispH] -> screen DIP dr
	scale := dr.W / float32(dispW)
	rawToUpright := xf.Matrix(rawW, rawH)
	uprightToScreen := com.D2D1_MATRIX_3X2_F{
		M11: scale,
		M22: scale,
		M31: dr.X,
		M32: dr.Y,
	}
	fullMat := com.MatrixMultiply(rawToUpright, uprightToScreen)

	c.PushClip(view)
	defer c.PopClip()
	c.PushTransform(fullMat)
	defer c.PopTransform()

	// 1. Animation path
	if s.anim != nil {
		bmp := s.anim.Upload(surf)
		if bmp != nil {
			s.drawBitmapWithEffects(c, surf, bmp, gfx.Rect{W: float32(rawW), H: float32(rawH)}, nil, interp, xf.Channel, xf.Adjust, opts.ColorManagement)
		}
		return
	}

	// 2. Oversized virtual tile atlas path (>16384px long screenshots & panoramas!)
	if s.tiled {
		// Always draw low-res overview proxy first so zoom/pan never flashes blank
		if s.overview.bmp != nil {
			s.drawBitmapWithEffects(c, surf, s.overview.bmp, gfx.Rect{W: float32(rawW), H: float32(rawH)}, nil, com.D2D1_INTERPOLATION_MODE_LINEAR, xf.Channel, xf.Adjust, opts.ColorManagement)
		}
		// Only stream high-res tiles when zoomed in enough to benefit past overview resolution
		overScale := float32(s.overview.w) / float32(rawW)
		if cam.Zoom > overScale*1.15 {
			for i := range s.tiles {
				sp := s.tiles[i].spec
				// Frustum cull tile bounds in screen space
				if !tileIntersectsView(sp, fullMat, view) {
					continue
				}
				tbmp := s.uploadTile(surf, &s.tiles[i], opts.MaxTileVRAMBytes)
				if tbmp == nil {
					continue
				}
				srcSub := gfx.Rect{
					X: float32(sp.SrcX - sp.PadX),
					Y: float32(sp.SrcY - sp.PadY),
					W: float32(sp.SrcW),
					H: float32(sp.SrcH),
				}
				dstRect := gfx.Rect{
					X: float32(sp.SrcX),
					Y: float32(sp.SrcY),
					W: float32(sp.SrcW),
					H: float32(sp.SrcH),
				}
				s.drawBitmapWithEffects(c, surf, tbmp, dstRect, &srcSub, interp, xf.Channel, xf.Adjust, opts.ColorManagement)
			}
		}
		return
	}

	// 3. Standard MIP-pyramid path: pick smallest MIP level whose pixels >= on-screen physical draw size
	if len(s.mips) == 0 {
		return
	}
	chosen := 0
	if cam.Zoom < 0.75 && len(s.mips) > 1 {
		for i := 1; i < len(s.mips); i++ {
			ratio := float32(s.mips[i].w) / float32(rawW)
			if ratio >= cam.Zoom*0.95 {
				chosen = i
			}
		}
	}
	bmp := s.mips[chosen].bmp
	if bmp == nil {
		bmp = s.mips[0].bmp
	}
	if bmp != nil {
		s.drawBitmapWithEffects(c, surf, bmp, gfx.Rect{W: float32(rawW), H: float32(rawH)}, nil, interp, xf.Channel, xf.Adjust, opts.ColorManagement)
	}
}

func (s *ImageSurface) drawCrispSVGOverlay(c *gfx.Canvas, surf *gfx.Surface, view, dr gfx.Rect, rawW, rawH, dpi float32) bool {
	// Intersect image screen rect with visible viewport
	ix0 := max(view.X, dr.X)
	iy0 := max(view.Y, dr.Y)
	ix1 := min(view.X+view.W, dr.X+dr.W)
	iy1 := min(view.Y+view.H, dr.Y+dr.H)
	if ix1 <= ix0+1 || iy1 <= iy0+1 {
		return false
	}
	dpiScale := dpi / 96.0
	outW := int(math.Ceil(float64((ix1 - ix0) * dpiScale)))
	outH := int(math.Ceil(float64((iy1 - iy0) * dpiScale)))
	if outW < 4 || outH < 4 || outW > 4096 || outH > 4096 {
		return false
	}
	// Map SVG coordinates -> overlay pixel coordinates
	pxScale := (dr.W * dpiScale) / rawW
	tx := (dr.X - ix0) * dpiScale
	ty := (dr.Y - iy0) * dpiScale
	spec := svgOverlaySpec{outW: outW, outH: outH, tx: float32(math.Round(float64(tx))), ty: float32(math.Round(float64(ty))), scale: pxScale}
	if s.svgOverlay == nil || s.svgOverlayKey != spec {
		rendered, err := s.svgDoc.RenderViewport(spec.outW, spec.outH, spec.tx, spec.ty, spec.scale)
		if err != nil || len(rendered.Pix) == 0 {
			return false
		}
		com.Release(&s.svgOverlay)
		bmp, err := surf.NewBitmapFromPremulBGRA(rendered.Width, rendered.Height, rendered.Pix)
		if err != nil || bmp == nil {
			return false
		}
		s.svgOverlay = bmp
		s.svgOverlayKey = spec
	}
	c.PushClip(view)
	c.DrawBitmapSrc(s.svgOverlay, gfx.Rect{X: ix0, Y: iy0, W: ix1 - ix0, H: iy1 - iy0}, nil, 1.0, com.D2D1_INTERPOLATION_MODE_LINEAR)
	c.PopClip()
	return true
}

func (s *ImageSurface) drawBitmapWithEffects(c *gfx.Canvas, surf *gfx.Surface, bmp *com.ID2D1Bitmap1, dst gfx.Rect, src *gfx.Rect, interp uint32, ch ChannelMode, adj AdjustParams, useICC bool) {
	hasICC := useICC && s.img != nil && len(s.img.Meta.ICCProfile) > 0
	hasAdj := !adj.IsZero()
	if ch == ChannelRGBA && !hasICC && !hasAdj {
		c.DrawBitmapSrc(bmp, dst, src, 1.0, interp)
		return
	}
	dc := surf.DC()
	if dc == nil {
		c.DrawBitmapSrc(bmp, dst, src, 1.0, interp)
		return
	}

	var curImg *com.ID2D1Image = &bmp.ID2D1Image
	var owned []*com.ID2D1Image
	defer func() {
		for i := range owned {
			com.Release(&owned[i])
		}
	}()

	// Optional GPU ICC ColorManagement Effect
	if hasICC {
		if !s.iccBound {
			s.bindICCEffect(dc, s.img.Meta.ICCProfile)
		}
		if s.cmmEff != nil {
			s.cmmEff.SetInput(0, curImg, true)
			if out := s.cmmEff.GetOutput(); out != nil {
				owned = append(owned, out)
				curImg = out
			}
		}
	}

	// Optional GPU ColorMatrix (real-time Exposure/Contrast/Sat/Temp/Tint + Channel/CVD)
	if ch != ChannelRGBA || hasAdj {
		if s.cmEff == nil {
			if eff, err := dc.CreateEffect(&com.CLSID_D2D1ColorMatrix); err == nil {
				s.cmEff = eff
			}
		}
		if s.cmEff != nil {
			var mat com.D2D1_MATRIX_5X4_F
			straight := false
			if hasAdj && ch != ChannelRGBA {
				adjMat := adj.ColorMatrix()
				chMat, chStr := colorMatrixForChannel(ch)
				mat = multiplyColorMatrix5x4(adjMat, chMat)
				straight = true || chStr
			} else if hasAdj {
				mat = adj.ColorMatrix()
				straight = true
			} else {
				mat, straight = colorMatrixForChannel(ch)
			}
			s.cmEff.SetInput(0, curImg, true)
			alphaMode := com.D2D1_COLORMATRIX_ALPHA_MODE_PREMULTIPLIED
			if straight {
				alphaMode = com.D2D1_COLORMATRIX_ALPHA_MODE_STRAIGHT
			}
			_ = s.cmEff.SetValueU32(com.D2D1_COLORMATRIX_PROP_ALPHA_MODE, alphaMode)
			_ = s.cmEff.SetValue(com.D2D1_COLORMATRIX_PROP_COLOR_MATRIX, unsafe.Pointer(&mat), uint32(unsafe.Sizeof(mat)))
			if out := s.cmEff.GetOutput(); out != nil {
				owned = append(owned, out)
				curImg = out
			}
		}
	}

	// Map bitmap pixel size -> dst rect with an additional scale+translate if bitmap is a MIP/overview
	sz := bmp.GetPixelSize()
	bw, bh := float32(sz.Width), float32(sz.Height)
	srcRect := gfx.Rect{W: bw, H: bh}
	if src != nil {
		srcRect = *src
	}
	// Effects work in pixels, so their output is one context pixel, not one DIP,
	// per bitmap pixel: at 150% it spans two thirds of the bitmap's DIP size.
	pxDIP := float32(1)
	if dpi := c.DPI(); dpi > 0 {
		pxDIP = 96 / dpi
	}
	sx := dst.W / (max(1, srcRect.W) * pxDIP)
	sy := dst.H / (max(1, srcRect.H) * pxDIP)
	srcRect = gfx.Rect{X: srcRect.X * pxDIP, Y: srcRect.Y * pxDIP, W: srcRect.W * pxDIP, H: srcRect.H * pxDIP}
	c.PushTransform(com.D2D1_MATRIX_3X2_F{
		M11: sx,
		M22: sy,
		M31: dst.X,
		M32: dst.Y,
	})
	zeroPt := com.D2D1_POINT_2F{}
	c.DrawImage(curImg, &zeroPt, &srcRect, interp)
	c.PopTransform()
}

func (s *ImageSurface) bindICCEffect(dc *com.ID2D1DeviceContext, icc []byte) {
	s.iccBound = true
	srcCC, err := dc.CreateColorContext(com.D2D1_COLOR_SPACE_CUSTOM, icc)
	if err != nil || srcCC == nil {
		return
	}
	dstCC, err := dc.CreateColorContext(com.D2D1_COLOR_SPACE_SRGB, nil)
	if err != nil || dstCC == nil {
		com.Release(&srcCC)
		return
	}
	cmm, err := dc.CreateEffect(&com.CLSID_D2D1ColorManagement)
	if err != nil || cmm == nil {
		com.Release(&srcCC)
		com.Release(&dstCC)
		return
	}
	_ = cmm.SetValuePtr(com.D2D1_COLORMANAGEMENT_PROP_SOURCE_COLOR_CONTEXT, uintptr(unsafe.Pointer(srcCC)))
	_ = cmm.SetValuePtr(com.D2D1_COLORMANAGEMENT_PROP_DESTINATION_COLOR_CONTEXT, uintptr(unsafe.Pointer(dstCC)))
	_ = cmm.SetValueU32(com.D2D1_COLORMANAGEMENT_PROP_QUALITY, com.D2D1_COLORMANAGEMENT_QUALITY_BEST)
	s.srcCC = srcCC
	s.dstCC = dstCC
	s.cmmEff = cmm
}

func colorMatrixForChannel(ch ChannelMode) (com.D2D1_MATRIX_5X4_F, bool) {
	switch ch {
	case ChannelR:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{1, 1, 1, 0},
			{0, 0, 0, 0},
			{0, 0, 0, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, true
	case ChannelG:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0, 0, 0, 0},
			{1, 1, 1, 0},
			{0, 0, 0, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, true
	case ChannelB:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0, 0, 0, 0},
			{0, 0, 0, 0},
			{1, 1, 1, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, true
	case ChannelA:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0, 0, 0, 0},
			{0, 0, 0, 0},
			{0, 0, 0, 0},
			{1, 1, 1, 0},
			{0, 0, 0, 1},
		}}, true
	case ChannelGrayscale:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0.2126, 0.2126, 0.2126, 0},
			{0.7152, 0.7152, 0.7152, 0},
			{0.0722, 0.0722, 0.0722, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, false
	case ChannelInvert:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{-1, 0, 0, 0},
			{0, -1, 0, 0},
			{0, 0, -1, 0},
			{0, 0, 0, 1},
			{1, 1, 1, 0},
		}}, true
	case ChannelProtanopia:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0.152286, 0.114503, -0.003882, 0},
			{1.052583, 0.786281, -0.048116, 0},
			{-0.204868, 0.099216, 1.051998, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, false
	case ChannelDeuteranopia:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{0.367322, 0.280085, -0.011820, 0},
			{0.860646, 0.672501, 0.042940, 0},
			{-0.227968, 0.047413, 0.968881, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, false
	case ChannelTritanopia:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{1.255528, -0.078411, 0.004733, 0},
			{-0.076749, 0.930809, 0.691367, 0},
			{-0.178779, 0.147602, 0.303900, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, false
	default:
		return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
			{1, 0, 0, 0},
			{0, 1, 0, 0},
			{0, 0, 1, 0},
			{0, 0, 0, 1},
			{0, 0, 0, 0},
		}}, false
	}
}

func tileIntersectsView(sp TileSpec, m com.D2D1_MATRIX_3X2_F, view gfx.Rect) bool {
	pts := [4][2]float32{
		{float32(sp.SrcX), float32(sp.SrcY)},
		{float32(sp.SrcX + sp.SrcW), float32(sp.SrcY)},
		{float32(sp.SrcX), float32(sp.SrcY + sp.SrcH)},
		{float32(sp.SrcX + sp.SrcW), float32(sp.SrcY + sp.SrcH)},
	}
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for _, p := range pts {
		sx := p[0]*m.M11 + p[1]*m.M21 + m.M31
		sy := p[0]*m.M12 + p[1]*m.M22 + m.M32
		if sx < minX {
			minX = sx
		}
		if sy < minY {
			minY = sy
		}
		if sx > maxX {
			maxX = sx
		}
		if sy > maxY {
			maxY = sy
		}
	}
	return maxX >= view.X && minX <= view.X+view.W && maxY >= view.Y && minY <= view.Y+view.H
}

func boxDownsample2xBGRA(src []byte, sw, sh int) (int, int, []byte) {
	dw := max(1, sw/2)
	dh := max(1, sh/2)
	dst := make([]byte, dw*dh*4)
	const lanes, half = 0x00ff00ff00ff00ff, 0x00020002
	eachRows(dh, dw*dh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			r0 := src[y*2*sw*4:][:dw*8]
			r1 := src[min(sh-1, y*2+1)*sw*4:][:dw*8]
			row := dst[y*dw*4:][:dw*4]
			for len(row) >= 4 && len(r0) >= 8 && len(r1) >= 8 {
				a, b := binary.LittleEndian.Uint64(r0), binary.LittleEndian.Uint64(r1)
				even := a&lanes + b&lanes
				odd := a>>8&lanes + b>>8&lanes
				e := (uint32(even) + uint32(even>>32) + half) >> 2 & 0x00ff00ff
				o := (uint32(odd) + uint32(odd>>32) + half) >> 2 & 0x00ff00ff
				binary.LittleEndian.PutUint32(row, e|o<<8)
				row, r0, r1 = row[4:], r0[8:], r1[8:]
			}
		}
	})
	return dw, dh, dst
}

func boxDownsampleToMaxBGRA(src []byte, sw, sh, maxDim int) (int, int, []byte) {
	if max(sw, sh) <= maxDim {
		cp := make([]byte, len(src))
		copy(cp, src)
		return sw, sh, cp
	}
	scale := float64(maxDim) / float64(max(sw, sh))
	dw := max(1, int(math.Round(float64(sw)*scale)))
	dh := max(1, int(math.Round(float64(sh)*scale)))
	dst := make([]byte, dw*dh*4)
	rx := float64(sw) / float64(dw)
	ry := float64(sh) / float64(dh)
	eachRows(dh, dw*dh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			sy0 := int(float64(y) * ry)
			sy1 := min(sh, max(sy0+1, int(math.Ceil(float64(y+1)*ry))))
			for x := 0; x < dw; x++ {
				sx0 := int(float64(x) * rx)
				sx1 := min(sw, max(sx0+1, int(math.Ceil(float64(x+1)*rx))))
				var sb, sg, sr, sa, cnt uint32
				// Large cells are sampled on a grid of about 4x4.
				stepY := max(1, (sy1-sy0)/4)
				stepX := max(1, (sx1-sx0)/4)
				for sy := sy0; sy < sy1; sy += stepY {
					row := sy * sw * 4
					for sx := sx0; sx < sx1; sx += stepX {
						p := src[row+sx*4:][:4]
						sb += uint32(p[0])
						sg += uint32(p[1])
						sr += uint32(p[2])
						sa += uint32(p[3])
						cnt++
					}
				}
				p := dst[(y*dw+x)*4:][:4]
				p[0], p[1], p[2], p[3] = uint8(sb/cnt), uint8(sg/cnt), uint8(sr/cnt), uint8(sa/cnt)
			}
		}
	})
	return dw, dh, dst
}

func (s *ImageSurface) releaseGPUResources() {
	for i := range s.mips {
		com.Release(&s.mips[i].bmp)
	}
	com.Release(&s.overview.bmp)
	for i := range s.tiles {
		com.Release(&s.tiles[i].bmp)
		s.tiles[i].bytes = 0
	}
	s.tileVRAM = 0
	com.Release(&s.cmEff)
	com.Release(&s.cmmEff)
	com.Release(&s.srcCC)
	com.Release(&s.dstCC)
	s.iccBound = false
	com.Release(&s.svgOverlay)
}

// Close releases all GPU textures, D2D1 Effects, animation streams, and cached SVG trees.
// ReleaseGPU eagerly drops all device-dependent D2D1 bitmaps, tiles, and effects
// while keeping CPU-decoded pixels, MIP buffers, SVG docs, and AnimPlayer intact.
func (s *ImageSurface) ReleaseGPU() {
	if s == nil {
		return
	}
	s.releaseGPUResources()
	s.epoch = 0
	if s.anim != nil {
		s.anim.ReleaseGPU()
	}
}

func (s *ImageSurface) Close() {
	if s == nil {
		return
	}
	s.releaseGPUResources()
	s.mips = nil
	s.tiles = nil
	s.overview = mipLevel{}
	s.tiled = false
	if s.anim != nil {
		s.anim.Close()
		s.anim = nil
	}
	if s.svgDoc != nil {
		s.svgDoc.Close()
		s.svgDoc = nil
	}
	s.img = nil
}
