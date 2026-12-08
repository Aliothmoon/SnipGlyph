package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestLiveRotatingLogCapsSizeAndPreservesBackup(t *testing.T) {
	dir := t.TempDir()
	const capBytes = 4096
	lg, err := OpenRotatingWithMax(dir, "snipglyph.log", capBytes)
	if err != nil {
		t.Fatalf("OpenRotatingWithMax: %v", err)
	}
	defer lg.Close()

	line := append(bytes.Repeat([]byte("A"), 240), '\n')
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if _, wErr := lg.Write(line); wErr != nil {
					t.Errorf("Write failed: %v", wErr)
					return
				}
			}
		}()
	}
	wg.Wait()

	curInfo, err := os.Stat(filepath.Join(dir, "snipglyph.log"))
	if err != nil {
		t.Fatalf("stat active log: %v", err)
	}
	if curInfo.Size() > capBytes {
		t.Fatalf("active log exceeded cap: %d > %d", curInfo.Size(), capBytes)
	}
	bakInfo, err := os.Stat(filepath.Join(dir, "snipglyph.log.1"))
	if err != nil {
		t.Fatalf("expected rotated backup snipglyph.log.1: %v", err)
	}
	if bakInfo.Size() == 0 || bakInfo.Size() > capBytes {
		t.Fatalf("unexpected backup size %d (cap=%d)", bakInfo.Size(), capBytes)
	}
}
