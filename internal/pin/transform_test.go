package pin

import (
	"image"
	"image/color"
	"testing"
)

// DisplayToSource undoes ApplyImageTransform: the centre of every displayed pixel maps back
// to the centre of the source pixel it came from, for every rotation and flip.
func TestDisplayToSourceInvertsTransform(t *testing.T) {
	const sw, sh = 7, 4
	src := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			src.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 0, 255})
		}
	}
	for rot := 0; rot < 4; rot++ {
		for _, fh := range []bool{false, true} {
			for _, fv := range []bool{false, true} {
				tr := TransformState{Rot90: rot, FlipH: fh, FlipV: fv}
				dst := ApplyImageTransform(src, tr)
				b := dst.Bounds()
				for dy := 0; dy < b.Dy(); dy++ {
					for dx := 0; dx < b.Dx(); dx++ {
						c := dst.NRGBAAt(dx, dy)
						sx, sy := DisplayToSource(float32(dx)+0.5, float32(dy)+0.5, sw, sh, tr)
						if int(sx) != int(c.R) || int(sy) != int(c.G) {
							t.Fatalf("%+v: display (%d,%d) maps to (%.1f,%.1f), want pixel (%d,%d)", tr, dx, dy, sx, sy, c.R, c.G)
						}
					}
				}
			}
		}
	}
}
