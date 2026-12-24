//go:build windows

package ui

import (
	"image"

	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgview"
)

// previewImageSurface manages a shared GPU-backed preview thumbnail with DXGI device-lost
// epoch tracking, dynamic resolution upgrade tracking, and a single-draw-call checkerboard.
type previewImageSurface struct {
	cpu     *image.NRGBA
	bmp     *com.ID2D1Bitmap1
	epoch   uint64
	maxDim  int
	origW   int
	origH   int
	checker imgview.CheckerBrush
}

// SetCPU replaces any existing GPU/CPU image with a freshly decoded thumbnail.
func (s *previewImageSurface) SetCPU(img *image.NRGBA, origW, origH, maxDim int) {
	s.Clear()
	if img != nil {
		s.cpu = img
		s.origW = origW
		s.origH = origH
		s.maxDim = maxDim
	}
}

// Clear releases the cached GPU bitmap and pending CPU image while keeping the checkerboard brush warm.
func (s *previewImageSurface) Clear() {
	if s.bmp != nil {
		s.bmp.Release()
		s.bmp = nil
	}
	s.epoch = 0
	s.maxDim = 0
	s.cpu = nil
	s.origW = 0
	s.origH = 0
}

// Close releases all GPU resources including the checkerboard brush.
func (s *previewImageSurface) Close() {
	s.Clear()
	s.checker.Close()
}

// Empty reports whether neither a GPU bitmap nor a pending CPU image is loaded.
func (s *previewImageSurface) Empty() bool {
	return s.bmp == nil && s.cpu == nil
}

// NeedsHigherRes reports whether the image was decoded at a lower resolution than wantDim
// and the source image has additional pixels available.
func (s *previewImageSurface) NeedsHigherRes(wantDim int) bool {
	if s.maxDim <= 0 || wantDim <= s.maxDim+96 {
		return false
	}
	return s.origW > s.maxDim || s.origH > s.maxDim
}

// DrawBox uploads any pending CPU thumbnail to D2D1 (re-triggering onDeviceLost if the DXGI
// device epoch changed), paints the framed checkerboard card, and blits the image aspect-fitted
// with high-quality cubic resampling.
func (s *previewImageSurface) DrawBox(
	c *gfx.Canvas,
	surf *gfx.Surface,
	th *theme.Theme,
	box gfx.Rect,
	innerPad float32,
	onDeviceLost func(),
) {
	pal := th.Palette
	curEp := uint64(0)
	if surf != nil && surf.Device() != nil {
		curEp = surf.Device().Epoch()
	}
	if s.bmp != nil && curEp != 0 && s.epoch != curEp {
		s.Clear()
		if onDeviceLost != nil {
			onDeviceLost()
		}
	}
	if s.bmp == nil && s.cpu != nil && surf != nil {
		if bmp, err := surf.NewBitmapFromNRGBA(s.cpu.Bounds().Dx(), s.cpu.Bounds().Dy(), s.cpu.Pix); err == nil {
			s.bmp = bmp
			s.epoch = curEp
			s.cpu = nil
		}
	}

	c.FillRoundedRect(box, theme.RadiusCard, pal.Layer)
	s.checker.Draw(c, surf, box.Inset(1, 1), th.Dark, 8)
	c.StrokeRoundedRect(box, theme.RadiusCard, pal.Stroke, 1)

	if s.bmp == nil {
		return
	}
	sz := s.bmp.GetPixelSize()
	if sz.Width == 0 || sz.Height == 0 {
		return
	}
	inner := box.Inset(innerPad, innerPad)
	sw, sh := float32(sz.Width), float32(sz.Height)
	scale := min(inner.W/sw, inner.H/sh)
	dw, dh := sw*scale, sh*scale
	dst := gfx.Rect{
		X: inner.X + (inner.W-dw)*0.5,
		Y: inner.Y + (inner.H-dh)*0.5,
		W: dw,
		H: dh,
	}
	c.DrawBitmapSrc(s.bmp, dst, nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
}

// showPreviewTextContextMenu opens the native Copy / Select All popup menu for a read-only
// preview editor; extra items are appended after a separator. If onClose is non-nil, it runs on
// the UI thread when the menu dismisses instead of unconditionally reactivating winHost.
func showPreviewTextContextMenu(winHost *host.Window, ed *text.Editor, anchorPx image.Point, onClose func(), extra ...widget.MenuItem) {
	if ed == nil {
		return
	}
	items := []widget.MenuItem{
		{
			Text:     i18n.Tr("复制"),
			Shortcut: "Ctrl+C",
			Disabled: !ed.HasSelection(),
			OnClick: func() {
				ed.CopySelection()
			},
		},
		{
			Text:     i18n.Tr("全选"),
			Shortcut: "Ctrl+A",
			Disabled: ed.Len() == 0,
			OnClick: func() {
				ed.SelectAll()
				if winHost != nil {
					winHost.Invalidate()
				}
			},
		},
	}
	if len(extra) > 0 {
		items = append(items, widget.MenuItem{Separator: true})
		items = append(items, extra...)
	}
	_ = widget.ShowPopupMenu(anchorPx, items, func() {
		Post(func() {
			if onClose != nil {
				onClose()
				return
			}
			if winHost != nil && winHost.Visible() {
				winHost.Activate()
				winHost.Invalidate()
			}
		})
	})
}
