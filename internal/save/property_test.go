package save

import (
	"image"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestPropertySaveInvariants covers commits 98b721e, b1ccf1e, 5ff476e
// and Counterexamples #5 (path traversal / reserved DOS device names in ExpandTemplate)
// and #6 (TOCTOU concurrent double-save in AutoSaver.MaybeSave).
func TestPropertySaveInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 9))

	// Property 1 (Counterexample #5): Adversarial WindowTitle / ProcessName can NEVER escape baseDir
	// or produce Windows reserved device names (CON, PRN, AUX, NUL, COM1..9, LPT1..9).
	baseDir := t.TempDir()
	adversarial := []string{
		"..", ".", "...", "..\\..\\evil", "../../evil", "https://github.com/org/repo:8080",
		"CON", "PRN", "AUX", "NUL", "COM1", "COM9", "LPT1", "LPT9",
		"con.txt", "nul.png", "foo...", "bar   ", "a\x00b\x01c", `a|b<c>d*e?f"g`,
	}
	reserved := map[string]bool{
		"CON": true, "PRN": true, "AUX": true, "NUL": true,
		"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
		"COM6": true, "COM7": true, "COM8": true, "COM9": true,
		"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
		"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	}
	for _, bad := range adversarial {
		for _, tmpl := range []string{
			filepath.Join(baseDir, "%title%.png"),
			filepath.Join(baseDir, "%title%", "shot.png"),
			filepath.Join(baseDir, "%process%_%title%.png"),
		} {
			got := ExpandTemplate(tmpl, Meta{WindowTitle: bad, ProcessName: bad, Now: time.Now()}, true)
			cleanGot := filepath.Clean(got)
			rel, err := filepath.Rel(baseDir, cleanGot)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				t.Fatalf("Counterexample #5 regression: %q in %q escaped baseDir -> %q (rel=%q)", bad, tmpl, cleanGot, rel)
			}
			base := filepath.Base(cleanGot)
			stem := base
			if dot := strings.IndexByte(stem, '.'); dot >= 0 {
				stem = stem[:dot]
			}
			if reserved[strings.ToUpper(stem)] {
				t.Fatalf("Counterexample #5 regression: %q yielded Windows reserved device %q", bad, cleanGot)
			}
		}
	}

	// Property 2 (Counterexample #6): Concurrent MaybeSave with identical sessionID writes AT MOST ONCE!
	asDir := t.TempDir()
	as := NewAutoSaver()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	cfg := AutoSaveConfig{
		Enabled:      true,
		PathTemplate: filepath.Join(asDir, "shot_$yyyy-MM-dd_HH-mm-ss$.png"),
		Conflict:     ConflictSuffix,
	}
	const goroutines = 12
	paths := make([]string, goroutines)
	errs := make([]error, goroutines)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(idx int) {
			defer wg.Done()
			<-start
			paths[idx], errs[idx] = as.MaybeSave("shared-session-42", TriggerCopy, img, Meta{Now: time.Now()}, cfg)
		}(g)
	}
	close(start)
	wg.Wait()

	for g := 0; g < goroutines; g++ {
		if errs[g] != nil {
			t.Fatalf("goroutine %d error: %v", g, errs[g])
		}
		if paths[g] == "" || paths[g] != paths[0] {
			t.Fatalf("Counterexample #6 regression: goroutine %d got path %q != %q", g, paths[g], paths[0])
		}
	}
	entries, err := os.ReadDir(asDir)
	if err != nil {
		t.Fatal(err)
	}
	pngCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".png") {
			pngCount++
		}
	}
	if pngCount != 1 {
		t.Fatalf("Counterexample #6 regression: expected 1 saved PNG for shared session, found %d", pngCount)
	}

	// Property 3 (5ff476e): flattenOverWhite always outputs alpha==255, maps alpha==0 to white,
	// preserves alpha==255 verbatim, and matches float over-white within <= 1 LSB.
	for i := 0; i < 60; i++ {
		w, h := 1+rng.IntN(32), 1+rng.IntN(24)
		src := image.NewNRGBA(image.Rect(0, 0, w, h))
		for p := 0; p < len(src.Pix); p += 4 {
			src.Pix[p] = byte(rng.IntN(256))
			src.Pix[p+1] = byte(rng.IntN(256))
			src.Pix[p+2] = byte(rng.IntN(256))
			switch rng.IntN(4) {
			case 0:
				src.Pix[p+3] = 0
			case 1:
				src.Pix[p+3] = 255
			default:
				src.Pix[p+3] = byte(1 + rng.IntN(254))
			}
		}
		flat := flattenOverWhite(src)
		for p := 0; p < len(flat.Pix); p += 4 {
			if flat.Pix[p+3] != 255 {
				t.Fatalf("flattenOverWhite alpha=%d != 255", flat.Pix[p+3])
			}
			sa := src.Pix[p+3]
			if sa == 0 {
				if flat.Pix[p] != 255 || flat.Pix[p+1] != 255 || flat.Pix[p+2] != 255 {
					t.Fatalf("transparent pixel flattened to (%d,%d,%d), want white", flat.Pix[p], flat.Pix[p+1], flat.Pix[p+2])
				}
			} else if sa == 255 {
				if flat.Pix[p] != src.Pix[p] || flat.Pix[p+1] != src.Pix[p+1] || flat.Pix[p+2] != src.Pix[p+2] {
					t.Fatalf("opaque pixel altered")
				}
			} else {
				af := float64(sa) / 255.0
				for c := 0; c < 3; c++ {
					want := math.Round(float64(src.Pix[p+c])*af + 255.0*(1.0-af))
					if math.Abs(float64(flat.Pix[p+c])-want) > 1.0 {
						t.Fatalf("channel %d: got=%d want=%.0f", c, flat.Pix[p+c], want)
					}
				}
			}
		}
	}

	// Property 4 (98b721e, 5ff476e): CleanupOlderFilesTree removes expired tracked files across
	// nested subdirs & extensions while NEVER touching untracked user files.
	treeRoot := t.TempDir()
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	subDirs := []string{treeRoot, filepath.Join(treeRoot, "2026", "01"), filepath.Join(treeRoot, "2026", "02")}
	var userFiles, trackedOld []string
	for idx, d := range subDirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, ext := range []string{".png", ".jpg", ".webp"} {
			tf := filepath.Join(d, "auto_"+ext[1:]+ext)
			if err := os.WriteFile(tf, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(tf, oldTime, oldTime)
			_ = recordAutoSavedFile(tf, oldTime)
			trackedOld = append(trackedOld, tf)
		}
		uf := filepath.Join(d, "user_important_"+string(rune('a'+idx))+".png")
		if err := os.WriteFile(uf, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(uf, oldTime, oldTime)
		userFiles = append(userFiles, uf)
	}
	if err := CleanupOlderFilesTree(treeRoot, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tf := range trackedOld {
		if _, err := os.Stat(tf); !os.IsNotExist(err) {
			t.Fatalf("expired tracked file not cleaned: %s", tf)
		}
	}
	for _, uf := range userFiles {
		if _, err := os.Stat(uf); err != nil {
			t.Fatalf("UNTRACKED user file was deleted or damaged: %s (%v)", uf, err)
		}
	}
}

func FuzzSaveExpandTemplate(f *testing.F) {
	for _, s := range []string{"..", ".", "CON", "NUL.png", "../../pwn", "https://a/b:c", "普通标题"} {
		f.Add(s)
	}
	baseDir := f.TempDir()
	f.Fuzz(func(t *testing.T, title string) {
		got := ExpandTemplate(filepath.Join(baseDir, "%title%.png"), Meta{WindowTitle: title, Now: time.Now()}, true)
		rel, err := filepath.Rel(baseDir, filepath.Clean(got))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("ExpandTemplate(%q) escaped baseDir: %q", title, got)
		}
	})
}
