package annotate

import (
	"image"
	"sync"
)

const maxPooledInpaintCells = 2_000_000

type inpaintRun struct {
	gy int
	x0 int // inclusive
	x1 int // exclusive
}

type inpaintPt struct {
	gx int32
	gy int32
}

type inpaintScratch struct {
	known        []uint8
	bufR         []float32
	bufG         []float32
	bufB         []float32
	bufA         []float32
	frontierA    []inpaintPt
	frontierB    []inpaintPt
	interiorRuns []inpaintRun
	allRuns      []inpaintRun
	edgePts      []inpaintPt
}

var inpaintPool = sync.Pool{
	New: func() any { return &inpaintScratch{} },
}

func (sc *inpaintScratch) ensure(n int) {
	if cap(sc.known) < n {
		sc.known = make([]uint8, n)
		sc.bufR = make([]float32, n)
		sc.bufG = make([]float32, n)
		sc.bufB = make([]float32, n)
		sc.bufA = make([]float32, n)
	} else {
		sc.known = sc.known[:n]
		sc.bufR = sc.bufR[:n]
		sc.bufG = sc.bufG[:n]
		sc.bufB = sc.bufB[:n]
		sc.bufA = sc.bufA[:n]
		clear(sc.known)
	}
	sc.frontierA = sc.frontierA[:0]
	sc.frontierB = sc.frontierB[:0]
	sc.interiorRuns = sc.interiorRuns[:0]
	sc.allRuns = sc.allRuns[:0]
	sc.edgePts = sc.edgePts[:0]
}

// InpaintRect fills the rectangular region [rx0, rx1] x [ry0, ry1] inside img by
// propagating surrounding border colors smoothly inward (O(N) BFS boundary-inward
// initialization followed by sparse row-run harmonic SOR Gauss-Seidel relaxation).
func InpaintRect(img *image.NRGBA, rx0, ry0, rx1, ry1 int) {
	if img == nil {
		return
	}
	sc := inpaintPool.Get().(*inpaintScratch)
	inpaintRegion(img, rx0, ry0, rx1, ry1, nil, 0, sc)
	if cap(sc.known) <= maxPooledInpaintCells {
		inpaintPool.Put(sc)
	}
}

// InpaintMask inpaints all non-zero pixels in mask (covering [minX..maxX] x [minY..maxY],
// stride maskW) using Telea-inspired O(N) BFS boundary-inward propagation + sparse harmonic smoothing.
func InpaintMask(img *image.NRGBA, minX, minY, maxX, maxY int, mask []uint8, maskW int) {
	if img == nil || maskW <= 0 {
		return
	}
	sc := inpaintPool.Get().(*inpaintScratch)
	inpaintRegion(img, minX, minY, maxX, maxY, mask, maskW, sc)
	if cap(sc.known) <= maxPooledInpaintCells {
		inpaintPool.Put(sc)
	}
}

func inpaintRegion(img *image.NRGBA, minX, minY, maxX, maxY int, mask []uint8, maskW int, sc *inpaintScratch) {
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

	total := gw * gh
	sc.ensure(total)
	known := sc.known
	bufR := sc.bufR
	bufG := sc.bufG
	bufB := sc.bufB
	bufA := sc.bufA

	pix := img.Pix
	stride := img.Stride
	bMinX, bMinY := b.Min.X, b.Min.Y
	maskLen := len(mask)
	fullRect := mask == nil
	allOpaque := true
	unknownCount := 0

	for y := gy0; y <= gy1; y++ {
		gy := y - gy0
		rowBase := gy * gw
		pixRow := (y - bMinY) * stride
		inY := y >= minY && y <= maxY
		mRow := (y - minY) * maskW
		rR := bufR[rowBase : rowBase+gw]
		rG := bufG[rowBase : rowBase+gw]
		rB := bufB[rowBase : rowBase+gw]
		rA := bufA[rowBase : rowBase+gw]
		rK := known[rowBase : rowBase+gw]
		srcRow := pix[pixRow+(gx0-bMinX)*4 : pixRow+(gx1-bMinX+1)*4]

		runStart := -1
		for gx := 0; gx < gw; gx++ {
			so := gx * 4
			rR[gx] = float32(srcRow[so+0])
			rG[gx] = float32(srcRow[so+1])
			rB[gx] = float32(srcRow[so+2])
			a := srcRow[so+3]
			rA[gx] = float32(a)
			if a != 255 {
				allOpaque = false
			}

			masked := false
			if inY {
				x := gx0 + gx
				if x >= minX && x <= maxX {
					if fullRect {
						masked = true
					} else {
						mi := mRow + (x - minX)
						masked = mi >= 0 && mi < maskLen && mask[mi] != 0
					}
				}
			}
			if masked {
				rK[gx] = 1
				unknownCount++
				if runStart < 0 {
					runStart = gx
				}
			} else if runStart >= 0 {
				sc.allRuns = append(sc.allRuns, inpaintRun{gy: gy, x0: runStart, x1: gx})
				runStart = -1
			}
		}
		if runStart >= 0 {
			sc.allRuns = append(sc.allRuns, inpaintRun{gy: gy, x0: runStart, x1: gw})
		}
	}
	if unknownCount == 0 {
		return
	}

	// Partition runs into interior (all 4 cardinal neighbors strictly inside [0,gw)x[0,gh)) vs border points.
	for _, run := range sc.allRuns {
		if run.gy == 0 || run.gy == gh-1 {
			for gx := run.x0; gx < run.x1; gx++ {
				sc.edgePts = append(sc.edgePts, inpaintPt{gx: int32(gx), gy: int32(run.gy)})
			}
			continue
		}
		ix0, ix1 := run.x0, run.x1
		if ix0 == 0 {
			sc.edgePts = append(sc.edgePts, inpaintPt{gx: 0, gy: int32(run.gy)})
			ix0 = 1
		}
		if ix1 == gw {
			sc.edgePts = append(sc.edgePts, inpaintPt{gx: int32(gw - 1), gy: int32(run.gy)})
			ix1 = gw - 1
		}
		if ix0 < ix1 {
			sc.interiorRuns = append(sc.interiorRuns, inpaintRun{gy: run.gy, x0: ix0, x1: ix1})
		}
	}

	dx8 := [8]int{-1, 0, 1, -1, 1, -1, 0, 1}
	dy8 := [8]int{-1, -1, -1, 0, 0, 1, 1, 1}
	w8 := [8]float32{0.707, 1.0, 0.707, 1.0, 1.0, 0.707, 1.0, 0.707}

	// Seed initial BFS frontier: unknown pixels (known==1) touching at least one known pixel (known==0).
	frontierA := sc.frontierA
	frontierB := sc.frontierB
	for _, run := range sc.allRuns {
		gy := run.gy
		rowBase := gy * gw
		for gx := run.x0; gx < run.x1; gx++ {
			touch := false
			if gx > 0 && gx+1 < gw && gy > 0 && gy+1 < gh {
				// Fast interior neighbor check (zero bounds branches).
				gi := rowBase + gx
				touch = known[gi-1] == 0 || known[gi+1] == 0 || known[gi-gw] == 0 || known[gi+gw] == 0 ||
					known[gi-gw-1] == 0 || known[gi-gw+1] == 0 || known[gi+gw-1] == 0 || known[gi+gw+1] == 0
			} else {
				for k := 0; k < 8; k++ {
					nx, ny := gx+dx8[k], gy+dy8[k]
					if nx >= 0 && nx < gw && ny >= 0 && ny < gh && known[ny*gw+nx] == 0 {
						touch = true
						break
					}
				}
			}
			if touch {
				known[rowBase+gx] = 2
				frontierA = append(frontierA, inpaintPt{gx: int32(gx), gy: int32(gy)})
			}
		}
	}

	// O(unknownCount) layer-by-layer onion peel without any integer division.
	for len(frontierA) > 0 {
		frontierB = frontierB[:0]
		for _, pt := range frontierA {
			gx, gy := int(pt.gx), int(pt.gy)
			gi := gy*gw + gx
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
					if !allOpaque {
						sa += bufA[ni] * w
					}
					sw += w
				}
			}
			if sw > 0 {
				invW := 1.0 / sw
				bufR[gi] = sr * invW
				bufG[gi] = sg * invW
				bufB[gi] = sb * invW
				if !allOpaque {
					bufA[gi] = sa * invW
				}
			}
		}
		for _, pt := range frontierA {
			known[int(pt.gy)*gw+int(pt.gx)] = 0
		}
		for _, pt := range frontierA {
			gx, gy := int(pt.gx), int(pt.gy)
			for k := 0; k < 8; k++ {
				nx, ny := gx+dx8[k], gy+dy8[k]
				if nx < 0 || nx >= gw || ny < 0 || ny >= gh {
					continue
				}
				ni := ny*gw + nx
				if known[ni] == 1 {
					known[ni] = 2
					frontierB = append(frontierB, inpaintPt{gx: int32(nx), gy: int32(ny)})
				}
			}
		}
		frontierA, frontierB = frontierB, frontierA
	}
	sc.frontierA = frontierA[:0]
	sc.frontierB = frontierB[:0]

	// Sparse row-run harmonic SOR Gauss-Seidel relaxation (stride-1 sequential, BCE-friendly).
	span := max(maxX-minX+1, maxY-minY+1)
	iters := clampI(span/2, 8, 28)
	const (
		omega         = float32(1.45)
		oneMinusOmega = float32(1.0 - 1.45)
		quarterOmega  = float32(0.25 * 1.45)
	)
	interiorRuns := sc.interiorRuns
	edgePts := sc.edgePts
	for it := 0; it < iters; it++ {
		if allOpaque {
			for _, run := range interiorRuns {
				row := run.gy * gw
				x0, x1 := run.x0, run.x1
				rCur := bufR[row : row+gw]
				rUp := bufR[row-gw : row]
				rDn := bufR[row+gw : row+2*gw]
				gCur := bufG[row : row+gw]
				gUp := bufG[row-gw : row]
				gDn := bufG[row+gw : row+2*gw]
				bCur := bufB[row : row+gw]
				bUp := bufB[row-gw : row]
				bDn := bufB[row+gw : row+2*gw]
				_, _, _ = rCur[x1], gCur[x1], bCur[x1]
				_, _, _ = rUp[x1-1], gUp[x1-1], bUp[x1-1]
				_, _, _ = rDn[x1-1], gDn[x1-1], bDn[x1-1]
				for x := x0; x < x1; x++ {
					rCur[x] = rCur[x]*oneMinusOmega + (rCur[x-1]+rCur[x+1]+rUp[x]+rDn[x])*quarterOmega
					gCur[x] = gCur[x]*oneMinusOmega + (gCur[x-1]+gCur[x+1]+gUp[x]+gDn[x])*quarterOmega
					bCur[x] = bCur[x]*oneMinusOmega + (bCur[x-1]+bCur[x+1]+bUp[x]+bDn[x])*quarterOmega
				}
			}
		} else {
			for _, run := range interiorRuns {
				row := run.gy * gw
				x0, x1 := run.x0, run.x1
				rCur, rUp, rDn := bufR[row:row+gw], bufR[row-gw:row], bufR[row+gw:row+2*gw]
				gCur, gUp, gDn := bufG[row:row+gw], bufG[row-gw:row], bufG[row+gw:row+2*gw]
				bCur, bUp, bDn := bufB[row:row+gw], bufB[row-gw:row], bufB[row+gw:row+2*gw]
				aCur, aUp, aDn := bufA[row:row+gw], bufA[row-gw:row], bufA[row+gw:row+2*gw]
				_, _, _, _ = rCur[x1], gCur[x1], bCur[x1], aCur[x1]
				_, _, _, _ = rUp[x1-1], gUp[x1-1], bUp[x1-1], aUp[x1-1]
				_, _, _, _ = rDn[x1-1], gDn[x1-1], bDn[x1-1], aDn[x1-1]
				for x := x0; x < x1; x++ {
					rCur[x] = rCur[x]*oneMinusOmega + (rCur[x-1]+rCur[x+1]+rUp[x]+rDn[x])*quarterOmega
					gCur[x] = gCur[x]*oneMinusOmega + (gCur[x-1]+gCur[x+1]+gUp[x]+gDn[x])*quarterOmega
					bCur[x] = bCur[x]*oneMinusOmega + (bCur[x-1]+bCur[x+1]+bUp[x]+bDn[x])*quarterOmega
					aCur[x] = aCur[x]*oneMinusOmega + (aCur[x-1]+aCur[x+1]+aUp[x]+aDn[x])*quarterOmega
				}
			}
		}
		for _, pt := range edgePts {
			gx, gy := int(pt.gx), int(pt.gy)
			gi := gy*gw + gx
			var sr, sg, sb, sa, cnt float32
			if gx > 0 {
				ni := gi - 1
				sr += bufR[ni]
				sg += bufG[ni]
				sb += bufB[ni]
				if !allOpaque {
					sa += bufA[ni]
				}
				cnt++
			}
			if gx+1 < gw {
				ni := gi + 1
				sr += bufR[ni]
				sg += bufG[ni]
				sb += bufB[ni]
				if !allOpaque {
					sa += bufA[ni]
				}
				cnt++
			}
			if gy > 0 {
				ni := gi - gw
				sr += bufR[ni]
				sg += bufG[ni]
				sb += bufB[ni]
				if !allOpaque {
					sa += bufA[ni]
				}
				cnt++
			}
			if gy+1 < gh {
				ni := gi + gw
				sr += bufR[ni]
				sg += bufG[ni]
				sb += bufB[ni]
				if !allOpaque {
					sa += bufA[ni]
				}
				cnt++
			}
			if cnt > 0 {
				inv := omega / cnt
				bufR[gi] = bufR[gi]*oneMinusOmega + sr*inv
				bufG[gi] = bufG[gi]*oneMinusOmega + sg*inv
				bufB[gi] = bufB[gi]*oneMinusOmega + sb*inv
				if !allOpaque {
					bufA[gi] = bufA[gi]*oneMinusOmega + sa*inv
				}
			}
		}
	}

	// Sparse row-run writeback.
	for _, run := range sc.allRuns {
		rowBase := run.gy * gw
		pixRow := (gy0 + run.gy - bMinY) * stride
		rR := bufR[rowBase : rowBase+gw]
		rG := bufG[rowBase : rowBase+gw]
		rB := bufB[rowBase : rowBase+gw]
		rA := bufA[rowBase : rowBase+gw]
		for gx := run.x0; gx < run.x1; gx++ {
			off := pixRow + (gx0+gx-bMinX)*4
			pix[off+0] = clampF32Byte(rR[gx])
			pix[off+1] = clampF32Byte(rG[gx])
			pix[off+2] = clampF32Byte(rB[gx])
			if allOpaque {
				pix[off+3] = 255
			} else {
				pix[off+3] = clampF32Byte(rA[gx])
			}
		}
	}
}

func clampF32Byte(v float32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}
