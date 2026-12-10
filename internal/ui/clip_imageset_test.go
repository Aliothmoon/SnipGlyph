//go:build windows

package ui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
)

func TestClipboardImageSetGPU(t *testing.T) {
	requireUITests(t)
	st, err := cliphist.Open(filepath.Join(t.TempDir(), "c.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	// Five pictures copied together from a chat, left in the system temp folder (t.TempDir
	// moves under GOTMPDIR when that is set, where they would not count as a chat's).
	dir, err := os.MkdirTemp(os.TempDir(), "sg-imageset-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	var files []string
	for i, c := range []color.NRGBA{{230, 80, 70, 255}, {70, 160, 230, 255}, {90, 190, 110, 255}, {240, 190, 60, 255}, {160, 100, 220, 255}} {
		w, h := 320+i*60, 240
		pic := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				f := uint8(x * 255 / w / 3)
				pic.SetNRGBA(x, y, color.NRGBA{c.R - min(c.R, f), c.G, c.B, 255})
			}
		}
		var b bytes.Buffer
		png.Encode(&b, pic)
		p := filepath.Join(dir, string(rune('a'+i))+".png")
		if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	set, err := cliphist.Snapshot{Files: files, Source: "QQ.exe"}.Item()
	if err != nil || !set.IsImageSet() {
		t.Fatalf("image set: %v (%v)", set.IsImageSet(), err)
	}
	if _, err := st.Record(ctx, cliphist.Item{Kind: cliphist.Text, Text: "an older text item", Hash: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	setID, err := st.Record(ctx, set)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:       st,
			ClipRecording:   true,
			PasteClip:       func(int64, bool) {},
			CopyClip:        func(int64) {},
			Engines:         func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig:   func() config.Config { return cfg },
			AutostartStatus: func() bool { return false },
			SaveSettings:    func(c config.Config, _ bool) ([]string, error) { return nil, nil },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenQuickClip()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })

	time.Sleep(400 * time.Millisecond)
	var first cliphist.Summary
	var previewable bool
	Do(func() {
		if len(ws.clipP.items) > 0 {
			first = ws.clipP.items[0]
		}
		previewable = ws.clipP.isItemPreviewableImage(first)
		ws.clipP.setSel(0, false)
	})
	if first.ID != setID || !first.IsImageSet() || first.Count != 5 || !previewable {
		t.Fatalf("first row %+v (previewable %v), want the 5-picture set %d", first, previewable, setID)
	}
	time.Sleep(700 * time.Millisecond)
	var sheetW, sheetH int
	var entries []ImageViewerEntry
	Do(func() {
		sheetW, sheetH = ws.clipP.detailW, ws.clipP.detailH
		snapWindowIfRequested(t, ws.win, "clip_imageset.png")
		entries = ws.clipP.setViewerEntries(first)
	})
	if sheetW == 0 || sheetH == 0 {
		t.Errorf("the detail pane shows no contact sheet")
	}
	if len(entries) != 5 {
		t.Fatalf("viewer lists %d pictures, want 5", len(entries))
	}
	// The chat app deletes its temporary files; the kept pictures still show.
	for _, f := range files {
		os.Remove(f)
	}
	im, err := entries[4].Load()
	if err != nil || im == nil || im.Rect.Dx() != 320+4*60 {
		var got image.Rectangle
		if im != nil {
			got = im.Bounds()
		}
		t.Errorf("fifth picture: %v (%v)", got, err)
	}
}
