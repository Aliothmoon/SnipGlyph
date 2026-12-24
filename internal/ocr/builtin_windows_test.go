package ocr

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var testBuiltin = sync.OnceValues(func() (*builtin, error) { return openBuiltin() })

// openTestBuiltin needs the Rust engine; it skips in CGO_ENABLED=0 builds.
func openTestBuiltin(t testing.TB) *builtin {
	t.Helper()
	if BuiltinVersion() == "" {
		t.Skip("built-in OCR engine not linked (CGO_ENABLED=0)")
	}
	b, err := testBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuiltinMixedText(t *testing.T) {
	b := openTestBuiltin(t)
	res, err := b.Recognize(loadPNG(t, "testdata/mixed.png"))
	if err != nil {
		t.Fatal(err)
	}
	got := res.Text()
	t.Logf("recognised:\n%s", got)
	for _, want := range []string{"The quick brown fox", "你好", "12:30", "1,000"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if len(res.Lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(res.Lines))
	}
	for i, l := range res.Lines {
		if len(l.Words) == 0 {
			t.Errorf("line %d %q has no words", i, l.Text)
		}
		if c := l.Confidence(); c < 0.8 {
			t.Errorf("line %d confidence %v, want >= 0.8", i, c)
		}
	}
}

func TestBuiltinThinImage(t *testing.T) {
	b := openTestBuiltin(t)
	img := loadPNG(t, "testdata/thin.png")
	res, err := b.Recognize(img)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) != 1 || !strings.Contains(res.Lines[0].Text, "thin line") {
		t.Fatalf("got %q", res.Text())
	}
	for _, p := range res.Lines[0].Box {
		if p.Y < -2 || p.Y > float32(img.Height)+2 || p.X < -2 || p.X > float32(img.Width)+2 {
			t.Errorf("box corner %v outside the %dx%d image", p, img.Width, img.Height)
		}
	}
}

func TestBuiltinRejectsBadImage(t *testing.T) {
	b := openTestBuiltin(t)
	if _, err := b.Recognize(Image{Width: 10, Height: 10, Pix: make([]byte, 10)}); err == nil {
		t.Fatal("want an error for a short pixel buffer")
	}
}

func TestBuiltinSelfTest(t *testing.T) {
	if err := selfTest(openTestBuiltin(t)); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkBuiltin(b *testing.B) {
	engine := openTestBuiltin(b)
	b.Run("open", func(b *testing.B) {
		for b.Loop() {
			e, err := openBuiltin()
			if err != nil {
				b.Fatal(err)
			}
			if err := e.e.Close(); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, path := range []string{"testdata/mixed.png", "../../docs/images/workspace.png"} {
		img := loadPNG(b, path)
		b.Run(filepath.Base(path), func(b *testing.B) {
			for b.Loop() {
				if _, err := engine.Recognize(img); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestOpenRecognizerFallsBackToBuiltin(t *testing.T) {
	openTestBuiltin(t)
	missing := t.TempDir() // a configured OneOCR folder with nothing in it
	r, h, err := openRecognizer(WorkerOptions{CustomDir: missing, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if h.Source != SourceBuiltin || h.Version != BuiltinVersion() {
		t.Fatalf("hello = %+v, want the built-in engine", h)
	}

	_, _, err = openRecognizer(WorkerOptions{CustomDir: missing, CacheDir: t.TempDir(), Engine: EngineOneOCR})
	if err == nil {
		t.Fatal("engine oneocr with no OneOCR files: want an error, not the built-in engine")
	}
}

func TestNormalizeEngine(t *testing.T) {
	for in, want := range map[string]string{
		"": EngineAuto, "auto": EngineAuto, "bogus": EngineAuto,
		"oneocr": EngineOneOCR, " OneOCR ": EngineOneOCR, "BUILTIN": EngineBuiltin,
	} {
		if got := NormalizeEngine(in); got != want {
			t.Errorf("NormalizeEngine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSHMFrameRoundTrip(t *testing.T) {
	// Verify shared-memory create/map/unmap round-trip for a >= shmThreshold buffer.
	pix := make([]byte, shmThreshold+4096)
	for i := range pix {
		pix[i] = byte(i*31 + 7)
	}
	shm, err := createFrameSHM(pix, windows.CurrentProcess())
	if err != nil {
		t.Fatalf("createFrameSHM: %v", err)
	}
	defer shm.close()

	got, cleanup, err := mapFrameSHM(windows.Handle(shm.remote), len(pix))
	if err != nil {
		t.Fatalf("mapFrameSHM: %v", err)
	}
	defer cleanup()
	if len(got) != len(pix) {
		t.Fatalf("mapped len = %d, want %d", len(got), len(pix))
	}
	for i := range pix {
		if got[i] != pix[i] {
			t.Fatalf("byte %d = %d, want %d", i, got[i], pix[i])
		}
	}
}

func TestClientCloseAsyncNonBlocking(t *testing.T) {
	c := NewClient(workerCmd("slow_serve"), time.Minute)
	defer c.Close()

	// Start a slow request so reqSem is held; CloseAsync must return immediately without blocking UI thread.
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, _ = c.Recognize(ctx, Image{Width: 1, Height: 1, Pix: make([]byte, 4)})
	}()
	time.Sleep(40 * time.Millisecond)

	t0 := time.Now()
	c.CloseAsync()
	if elapsed := time.Since(t0); elapsed > 50*time.Millisecond {
		t.Fatalf("CloseAsync blocked for %v (must be non-blocking for UI thread)", elapsed)
	}
	<-done
}
