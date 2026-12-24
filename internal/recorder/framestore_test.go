package recorder

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

func noiseFrame(w, h int, seed uint64) *image.NRGBA {
	rng := rand.New(rand.NewPCG(seed, 1))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint32())
	}
	return img
}

func TestFramesSurviveRandomAccess(t *testing.T) {
	for _, size := range [][2]int{{37, 1}, {48, 64}, {33, 65}, {200, 150}, {64, 300}} {
		w, h := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			arch, err := CreateArchive(t.TempDir(), w, h, 30)
			if err != nil {
				t.Fatal(err)
			}
			defer arch.Cleanup()

			rng := rand.New(rand.NewPCG(uint64(w), uint64(h)))
			cur := noiseFrame(w, h, 1)
			var want [][]byte
			for i := range 24 {
				if i%4 != 0 {
					o := rng.IntN(w*h) * 4
					cur.Pix[o]++
				}
				want = append(want, bytes.Clone(cur.Pix))
				if err := arch.AppendFrame(int64(i*33), cur); err != nil {
					t.Fatal(err)
				}
			}
			if err := arch.SaveManifest(); err != nil {
				t.Fatal(err)
			}
			if err := arch.Close(); err != nil {
				t.Fatal(err)
			}

			reopened, err := OpenArchive(arch.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := reopened.PinReader(); err != nil {
				t.Fatal(err)
			}
			defer reopened.UnpinReader()
			var buf *image.NRGBA
			for range 60 {
				i := rng.IntN(len(want))
				buf, _, err = reopened.ReadFrameInto(i, buf)
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if !bytes.Equal(buf.Pix, want[i]) {
					t.Fatalf("frame %d changed on disk", i)
				}
				clear(buf.Pix)
			}
		})
	}
}

func TestOnlyChangedStripsAreStored(t *testing.T) {
	arch, err := CreateArchive(t.TempDir(), 64, 640, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer arch.Cleanup()
	img := noiseFrame(64, 640, 7)
	if err := arch.AppendFrame(0, img); err != nil {
		t.Fatal(err)
	}
	img.Pix[300*img.Stride]++
	if err := arch.AppendFrame(33, img); err != nil {
		t.Fatal(err)
	}
	full, delta := arch.Manifest.Frames[0].Length, arch.Manifest.Frames[1].Length
	if delta*8 > full {
		t.Fatalf("one changed row stored %d bytes, the whole frame %d", delta, full)
	}
}

func TestReadsFramesOfOlderVersions(t *testing.T) {
	const w, h = 50, 200
	dir := t.TempDir()
	img := noiseFrame(w, h, 3)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write(img.Pix)
	_ = zw.Close()
	if err := os.WriteFile(filepath.Join(dir, "frames.zbin"), z.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	arch := &SessionArchive{Dir: dir, Manifest: SessionManifest{
		Width: w, Height: h, Frames: []FrameIndexEntry{{Length: int64(z.Len())}},
	}}
	got, _, err := arch.ReadFrame(0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Pix, img.Pix) {
		t.Fatal("pixels differ")
	}
}

func TestDamagedFrameIsReported(t *testing.T) {
	arch, err := CreateArchive(t.TempDir(), 64, 128, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer arch.Cleanup()
	if err := arch.AppendFrame(0, noiseFrame(64, 128, 5)); err != nil {
		t.Fatal(err)
	}
	for _, off := range []int64{4, stripHeadSize + 8, stripHeadSize + 2*stripRefSize + 40} {
		var b [2]byte
		if _, err := arch.frameFile.ReadAt(b[:], off); err != nil {
			t.Fatal(err)
		}
		if _, err := arch.frameFile.WriteAt([]byte{^b[0], ^b[1]}, off); err != nil {
			t.Fatal(err)
		}
		arch.reader = frameReader{}
		if _, _, err := arch.ReadFrame(0); err == nil {
			t.Errorf("damage at byte %d went unnoticed", off)
		}
		if _, err := arch.frameFile.WriteAt(b[:], off); err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkArchiveAppend_1080p(b *testing.B) {
	arch, err := CreateArchive(b.TempDir(), 1920, 1080, 30)
	if err != nil {
		b.Fatal(err)
	}
	defer arch.Cleanup()
	frames := []*image.NRGBA{makeBenchFrame(1920, 1080, 7), makeBenchFrame(1920, 1080, 90)}
	b.SetBytes(int64(len(frames[0].Pix)))
	for i := 0; b.Loop(); i++ {
		if err := arch.AppendFrame(int64(i*33), frames[i%2]); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(arch.Manifest.Frames[0].Length), "bytes/frame")
}

func BenchmarkArchiveAppendSmallChange_1080p(b *testing.B) {
	arch, err := CreateArchive(b.TempDir(), 1920, 1080, 30)
	if err != nil {
		b.Fatal(err)
	}
	defer arch.Cleanup()
	img := makeBenchFrame(1920, 1080, 7)
	for i := 0; b.Loop(); i++ {
		img.Pix[500*img.Stride+400]++
		if err := arch.AppendFrame(int64(i*33), img); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkArchiveRead_1080p(b *testing.B) {
	arch, err := CreateArchive(b.TempDir(), 1920, 1080, 30)
	if err != nil {
		b.Fatal(err)
	}
	defer arch.Cleanup()
	for i := range 2 {
		if err := arch.AppendFrame(int64(i*33), makeBenchFrame(1920, 1080, 7+i*83)); err != nil {
			b.Fatal(err)
		}
	}
	var buf *image.NRGBA
	for i := 0; b.Loop(); i++ {
		if buf, _, err = arch.ReadFrameInto(i%2, buf); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAnimatedWebP_1080p(b *testing.B) {
	const w, h = 1920, 1080
	frames := make([][]byte, 12)
	for i := range frames {
		frames[i] = makeBenchFrame(w, h, i*9).Pix
	}
	for b.Loop() {
		enc, err := NewAnimatedWebPEncoder(w, h, 85, 0)
		if err != nil {
			b.Fatal(err)
		}
		for _, f := range frames {
			if err := enc.AddFrameBGRA(f, 33); err != nil {
				b.Fatal(err)
			}
		}
		if _, err := enc.Finish(); err != nil {
			b.Fatal(err)
		}
	}
}
