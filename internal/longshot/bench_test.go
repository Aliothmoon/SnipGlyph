package longshot

import (
	"image"
	"testing"
)

func makeScrollFrames(totalW, totalH, vpW, vpH, step, count int, horiz bool) []*image.NRGBA {
	big := image.NewNRGBA(image.Rect(0, 0, totalW, totalH))
	for y := 0; y < totalH; y++ {
		row := big.Pix[y*big.Stride:]
		band := (y / 28) * 37
		for x := 0; x < totalW; x++ {
			colBand := (x / 32) * 53
			o := x * 4
			v := byte((band + colBand + (x*3 ^ y*5)) & 0xFF)
			row[o] = v
			row[o+1] = byte((int(v)*3 + y) & 0xFF)
			row[o+2] = byte((int(v)*7 + x) & 0xFF)
			row[o+3] = 255
		}
	}
	frames := make([]*image.NRGBA, count)
	for i := 0; i < count; i++ {
		f := image.NewNRGBA(image.Rect(0, 0, vpW, vpH))
		ox, oy := 0, i*step
		if horiz {
			ox, oy = i*step, 0
		}
		for y := 0; y < vpH; y++ {
			so := (oy+y)*big.Stride + ox*4
			copy(f.Pix[y*f.Stride:y*f.Stride+vpW*4], big.Pix[so:so+vpW*4])
		}
		frames[i] = f
	}
	return frames
}

func BenchmarkStitcherFeedVertical(b *testing.B) {
	const vpW, vpH, step, nFrames = 800, 900, 260, 14
	frames := makeScrollFrames(vpW, vpH+step*nFrames+100, vpW, vpH, step, nFrames, false)
	cfg := DefaultConfig()
	cfg.Direction = DirVertical
	s := NewStitcher(cfg)
	defer s.Close()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Reset()
		for _, fr := range frames {
			res := s.Feed(fr)
			if !res.Matched {
				b.Fatalf("vertical frame failed to match")
			}
		}
	}
}

func BenchmarkStitcherFeedHorizontal(b *testing.B) {
	const vpW, vpH, step, nFrames = 900, 700, 260, 14
	frames := makeScrollFrames(vpW+step*nFrames+100, vpH, vpW, vpH, step, nFrames, true)
	cfg := DefaultConfig()
	cfg.Direction = DirHorizontal
	s := NewStitcher(cfg)
	defer s.Close()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Reset()
		for _, fr := range frames {
			res := s.Feed(fr)
			if !res.Matched {
				b.Fatalf("horizontal frame failed to match")
			}
		}
		if _, err := s.ExportImage(); err != nil {
			b.Fatal(err)
		}
	}
}
