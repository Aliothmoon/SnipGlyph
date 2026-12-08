//go:build windows

package imgview

import (
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

// CheckerMode selects transparency checkerboard visibility (matching ImageGlass).
type CheckerMode uint8

const (
	CheckerNone   CheckerMode = iota // Solid background only
	CheckerImage                     // Checkerboard clipped strictly to image bounds
	CheckerCanvas                    // Checkerboard across full viewport area
)

func (m CheckerMode) Next() CheckerMode {
	return (m + 1) % 3
}

// CheckerBrush renders an arbitrarily large transparency checkerboard in ONE single GPU draw call
// via a wrapped ID2D1BitmapBrush1 (eliminating thousands of per-frame CPU FillRect calls).
type CheckerBrush struct {
	bmp    *com.ID2D1Bitmap1
	brush  *com.ID2D1BitmapBrush1
	epoch  uint64
	cellPx int
	dark   bool
}

// Draw fills rect with a crisp wrapped checkerboard pattern.
func (cb *CheckerBrush) Draw(c *gfx.Canvas, surf *gfx.Surface, rect gfx.Rect, dark bool, cellDIP int) {
	if cb == nil || c == nil || surf == nil || rect.Empty() {
		return
	}
	if cellDIP < 4 {
		cellDIP = 10
	}
	if cellDIP > 48 {
		cellDIP = 48
	}
	ep := surf.Device().Epoch()
	if cb.brush == nil || cb.epoch != ep || cb.cellPx != cellDIP || cb.dark != dark {
		cb.rebuild(surf, ep, cellDIP, dark)
	}
	if cb.brush != nil {
		c.FillBitmapBrush(rect, cb.brush)
	}
}

func (cb *CheckerBrush) rebuild(surf *gfx.Surface, ep uint64, cell int, dark bool) {
	cb.Close()
	dc := surf.DC()
	if dc == nil {
		return
	}
	// Build a 2*cell x 2*cell premultiplied BGRA8888 tile
	var cA, cB [4]byte
	if dark {
		cA = [4]byte{48, 48, 48, 255}
		cB = [4]byte{34, 34, 34, 255}
	} else {
		cA = [4]byte{244, 244, 244, 255}
		cB = [4]byte{222, 222, 222, 255}
	}
	sz := cell * 2
	pix := make([]byte, sz*sz*4)
	for y := 0; y < sz; y++ {
		by := y >= cell
		row := y * sz * 4
		for x := 0; x < sz; x++ {
			col := cA
			if (x >= cell) != by {
				col = cB
			}
			copy(pix[row+x*4:row+x*4+4], col[:])
		}
	}
	bmp, err := surf.NewBitmapFromPremulBGRA(sz, sz, pix)
	if err != nil || bmp == nil {
		return
	}
	bbProps := com.D2D1_BITMAP_BRUSH_PROPERTIES1{
		ExtendModeX:       com.D2D1_EXTEND_MODE_WRAP,
		ExtendModeY:       com.D2D1_EXTEND_MODE_WRAP,
		InterpolationMode: com.D2D1_INTERPOLATION_MODE_NEAREST_NEIGHBOR,
	}
	bProps := com.D2D1_BRUSH_PROPERTIES{
		Opacity:   1,
		Transform: com.MatrixIdentity(),
	}
	br, err := dc.CreateBitmapBrush(bmp, &bbProps, &bProps)
	if err != nil || br == nil {
		com.Release(&bmp)
		return
	}
	cb.bmp = bmp
	cb.brush = br
	cb.epoch = ep
	cb.cellPx = cell
	cb.dark = dark
}

// Close releases GPU bitmap and brush resources.
func (cb *CheckerBrush) Close() {
	if cb == nil {
		return
	}
	com.Release(&cb.brush)
	com.Release(&cb.bmp)
}
