package annotate

import (
	"image"
	"math"
)

// InpaintRect fills the rectangular region [rx0, rx1] x [ry0, ry1] inside img by
// propagating surrounding border colors smoothly inward (onion-peel boundary-inward
// initialization followed by harmonic Gauss-Seidel relaxation).
func InpaintRect(img *image.NRGBA, rx0, ry0, rx1, ry1 int) {
	if img == nil {
		return
	}
	b := img.Bounds()
	x0 := clampI(rx0, b.Min.X, b.Max.X-1)
	y0 := clampI(ry0, b.Min.Y, b.Max.Y-1)
	x1 := clampI(rx1, b.Min.X, b.Max.X-1)
	y1 := clampI(ry1, b.Min.Y, b.Max.Y-1)
	if x0 > x1 || y0 > y1 {
		return
	}
	mw := x1 - x0 + 1
	mh := y1 - y0 + 1
	mask := make([]uint8, mw*mh)
	for i := range mask {
		mask[i] = 1
	}
	InpaintMask(img, x0, y0, x1, y1, mask, mw)
}

// InpaintMask inpaints all non-zero pixels in mask (covering [minX..maxX] x [minY..maxY],
// stride maskW) using Telea-inspired boundary-inward weighted propagation + harmonic smoothing.
func InpaintMask(img *image.NRGBA, minX, minY, maxX, maxY int, mask []uint8, maskW int) {
	if img == nil || maskW <= 0 {
		return
	}
	b := img.Bounds()
	minX = clampI(minX, b.Min.X, b.Max.X-1)
	minY = clampI(minY, b.Min.Y, b.Max.Y-1)
	maxX = clampI(maxX, b.Min.X, b.Max.X-1)
	maxY = clampI(maxY, b.Min.Y, b.Max.Y-1)
	if minX > maxX || minY > maxY {
		return
	}

	gx0 := max(b.Min.X, minX-1)
	gy0 := max(b.Min.Y, minY-1)
	gx1 := min(b.Max.X-1, maxX+1)
	gy1 := min(b.Max.Y-1, maxY+1)
	gw := gx1 - gx0 + 1
	gh := gy1 - gy0 + 1
	if gw <= 0 || gh <= 0 {
		return
	}

	known := make([]uint8, gw*gh)
	origMask := make([]uint8, gw*gh)
	bufR := make([]float32, gw*gh)
	bufG := make([]float32, gw*gh)
	bufB := make([]float32, gw*gh)
	bufA := make([]float32, gw*gh)

	unknownCount := 0
	for y := gy0; y <= gy1; y++ {
		gy := y - gy0
		for x := gx0; x <= gx1; x++ {
			gx := x - gx0
			gi := gy*gw + gx
			off := (y-b.Min.Y)*img.Stride + (x-b.Min.X)*4
			bufR[gi] = float32(img.Pix[off+0])
			bufG[gi] = float32(img.Pix[off+1])
			bufB[gi] = float32(img.Pix[off+2])
			bufA[gi] = float32(img.Pix[off+3])

			if x >= minX && x <= maxX && y >= minY && y <= maxY {
				mi := (y-minY)*maskW + (x - minX)
				if mi >= 0 && mi < len(mask) && mask[mi] != 0 {
					known[gi] = 1
					origMask[gi] = 1
					unknownCount++
				}
			}
		}
	}
	if unknownCount == 0 {
		return
	}

	dx8 := [8]int{-1, 0, 1, -1, 1, -1, 0, 1}
	dy8 := [8]int{-1, -1, -1, 0, 0, 1, 1, 1}
	w8 := [8]float32{0.707, 1.0, 0.707, 1.0, 1.0, 0.707, 1.0, 0.707}

	frontier := make([]int, 0, gw+gh)
	for unknownCount > 0 {
		frontier = frontier[:0]
		for gy := 0; gy < gh; gy++ {
			row := gy * gw
			for gx := 0; gx < gw; gx++ {
				gi := row + gx
				if known[gi] != 1 {
					continue
				}
				var sr, sg, sb, sa, sw float32
				for k := 0; k < 8; k++ {
					nx, ny := gx+dx8[k], gy+dy8[k]
					if nx < 0 || nx >= gw || ny < 0 || ny >= gh {
						continue
					}
					ni := ny*gw + nx
					if known[ni] == 0 {
						w := w8[k]
						sr += bufR[ni] * w
						sg += bufG[ni] * w
						sb += bufB[ni] * w
						sa += bufA[ni] * w
						sw += w
					}
				}
				if sw > 0 {
					bufR[gi] = sr / sw
					bufG[gi] = sg / sw
					bufB[gi] = sb / sw
					bufA[gi] = sa / sw
					frontier = append(frontier, gi)
				}
			}
		}
		if len(frontier) == 0 {
			break
		}
		for _, gi := range frontier {
			known[gi] = 0
		}
		unknownCount -= len(frontier)
	}

	span := max(maxX-minX+1, maxY-minY+1)
	iters := clampI(span/2, 8, 28)
	const omega = float32(1.45)
	for it := 0; it < iters; it++ {
		for gy := 0; gy < gh; gy++ {
			row := gy * gw
			for gx := 0; gx < gw; gx++ {
				gi := row + gx
				if origMask[gi] == 0 {
					continue
				}
				var sr, sg, sb, sa, cnt float32
				if gx > 0 {
					ni := gi - 1
					sr += bufR[ni]
					sg += bufG[ni]
					sb += bufB[ni]
					sa += bufA[ni]
					cnt++
				}
				if gx+1 < gw {
					ni := gi + 1
					sr += bufR[ni]
					sg += bufG[ni]
					sb += bufB[ni]
					sa += bufA[ni]
					cnt++
				}
				if gy > 0 {
					ni := gi - gw
					sr += bufR[ni]
					sg += bufG[ni]
					sb += bufB[ni]
					sa += bufA[ni]
					cnt++
				}
				if gy+1 < gh {
					ni := gi + gw
					sr += bufR[ni]
					sg += bufG[ni]
					sb += bufB[ni]
					sa += bufA[ni]
					cnt++
				}
				if cnt > 0 {
					inv := 1.0 / cnt
					bufR[gi] = bufR[gi]*(1-omega) + sr*inv*omega
					bufG[gi] = bufG[gi]*(1-omega) + sg*inv*omega
					bufB[gi] = bufB[gi]*(1-omega) + sb*inv*omega
					bufA[gi] = bufA[gi]*(1-omega) + sa*inv*omega
				}
			}
		}
	}

	clampByte := func(v float32) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		return uint8(math.Round(float64(v)))
	}
	for y := minY; y <= maxY; y++ {
		gy := y - gy0
		for x := minX; x <= maxX; x++ {
			gx := x - gx0
			gi := gy*gw + gx
			if origMask[gi] == 0 {
				continue
			}
			off := (y-b.Min.Y)*img.Stride + (x-b.Min.X)*4
			img.Pix[off+0] = clampByte(bufR[gi])
			img.Pix[off+1] = clampByte(bufG[gi])
			img.Pix[off+2] = clampByte(bufB[gi])
			img.Pix[off+3] = clampByte(bufA[gi])
		}
	}
}
