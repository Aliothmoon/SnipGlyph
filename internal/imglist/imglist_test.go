//go:build windows

package imglist

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func writeTinyPNG(t *testing.T, path string, r uint8) {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			im.SetNRGBA(x, y, color.NRGBA{R: r, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestNaturalSortStrCmpLogicalW(t *testing.T) {
	entries := []Entry{
		{Title: "img10.png"},
		{Title: "img2.png"},
		{Title: "img1.png"},
		{Title: "img20.png"},
	}
	SortEntries(entries, SortName, false)
	want := []string{"img1.png", "img2.png", "img10.png", "img20.png"}
	for i, w := range want {
		if entries[i].Title != w {
			t.Fatalf("pos %d: got %q want %q", i, entries[i].Title, w)
		}
	}
}

func TestCollectionFirstFrameAndSpiralPreload(t *testing.T) {
	dir := t.TempDir()
	names := []string{"a1.png", "a2.png", "a10.png", "a11.png", "a12.png"}
	for i, n := range names {
		writeTinyPNG(t, filepath.Join(dir, n), uint8(i*40))
	}

	col := NewCollection(SortName, false)
	done := make(chan int, 1)
	col.OpenPath(filepath.Join(dir, "a10.png"), func(_ string, count int) {
		done <- count
	})
	// Immediately after OpenPath (before dir scan finishes!), target is available at index 0!
	cur, idx, total, ok := col.Current()
	if !ok || cur.Title != "a10.png" || idx != 0 || total < 1 {
		t.Fatalf("immediate first frame failed: %+v idx=%d total=%d ok=%v", cur, idx, total, ok)
	}

	select {
	case cnt := <-done:
		if cnt != 5 {
			t.Fatalf("expected 5 scanned files, got %d", cnt)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for background directory scan")
	}

	cur, idx, total, ok = col.Current()
	if !ok || cur.Title != "a10.png" || idx != 2 || total != 5 {
		t.Fatalf("after scan expected a10.png at idx=2/5, got %q idx=%d/%d", cur.Title, idx, total)
	}

	// Verify spiral ordering around index 2 in 5-item list: +1(3), -1(1), +2(4), -2(0)
	sp := GenerateSpiralOrder(2, 5, 2, false)
	wantSp := []int{3, 1, 4, 0}
	for i, w := range wantSp {
		if sp[i] != w {
			t.Fatalf("spiral[%d]=%d want %d", i, sp[i], w)
		}
	}

	// Verify preloader populates neighbors cleanly
	pre := NewSpiralPreloader(64)
	pre.ScheduleAround(col, 2, false)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cnt, _ := pre.Stats()
		if cnt >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cnt, _ := pre.Stats()
	if cnt < 2 {
		t.Fatalf("expected spiral preloader to cache neighbors, got %d", cnt)
	}
	pre.Clear()
}

func TestDirWatcherDebouncedModifyAndCleanClose(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "watch.png")
	writeTinyPNG(t, f, 10)

	var hits atomic.Int32
	w, err := NewDirWatcher(dir, func(ev DirEvent) {
		hits.Add(1)
	})
	if err != nil {
		t.Fatalf("NewDirWatcher: %v", err)
	}
	defer w.Close()

	t.Logf("watching dir=%s", dir)
	time.Sleep(80 * time.Millisecond)
	writeTinyPNG(t, f, 200)
	writeTinyPNG(t, filepath.Join(dir, "added.png"), 220)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hits.Load() > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if hits.Load() == 0 {
		t.Fatalf("expected DirWatcher to fire on file modification")
	}
}
