package cliphist

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/winclip"
)

// writePictures writes n PNG files to a temporary folder, as a chat app does when several
// pictures are copied.
func writePictures(t *testing.T, n int) []string {
	t.Helper()
	dir := systemTempDir(t)
	var paths []string
	for i := range n {
		p := filepath.Join(dir, string(rune('a'+i))+".png")
		if err := os.WriteFile(p, pngOf(picture(40+i, 30)), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

func TestSeveralPicturesBecomeAnImageSet(t *testing.T) {
	paths := writePictures(t, 5)
	it, err := Snapshot{Files: paths, Source: "QQ.exe"}.Item()
	if err != nil {
		t.Fatal(err)
	}
	if !it.IsImageSet() || it.Source != "QQ.exe" {
		t.Fatalf("kind %q, image set %v, source %q", it.Kind, it.IsImageSet(), it.Source)
	}
	if wantW := SetStripTiles*setTilePx + (SetStripTiles-1)*setGapPx; it.Width != wantW || it.Height != setTilePx {
		t.Errorf("strip is %dx%d, want %dx%d", it.Width, it.Height, wantW, setTilePx)
	}
	imgs := it.SetImages()
	if len(imgs) != 5 {
		t.Fatalf("%d pictures, want 5", len(imgs))
	}
	for i, si := range imgs {
		want, _ := os.ReadFile(paths[i])
		if si.Path != paths[i] || !bytes.Equal(si.Data, want) {
			t.Errorf("picture %d: path %q, kept %d bytes; want %q with its %d bytes", i, si.Path, len(si.Data), paths[i], len(want))
		}
	}

	// A file that is no picture keeps the list a plain file list.
	notes := filepath.Join(filepath.Dir(paths[0]), "notes.txt")
	os.WriteFile(notes, []byte("hi"), 0o644)
	plain, err := Snapshot{Files: []string{paths[0], notes}}.Item()
	if err != nil || plain.IsImageSet() || plain.Kind != Files || len(plain.PNG) != 0 {
		t.Errorf("picture + text file: kind %q, image set %v, %d kept bytes (%v)", plain.Kind, plain.IsImageSet(), len(plain.PNG), err)
	}
	// So does a single picture file.
	if one, _ := (Snapshot{Files: paths[:1]}).Item(); one.IsImageSet() {
		t.Error("a single file became an image set")
	}
}

func TestImageSetStoresListsAndPastesAfterFilesAreGone(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()
	paths := writePictures(t, 3)
	want := make([][]byte, len(paths))
	for i, p := range paths {
		want[i], _ = os.ReadFile(p)
	}
	set, err := Snapshot{Files: paths}.Item()
	if err != nil {
		t.Fatal(err)
	}
	id := record(t, s, set)
	record(t, s, textItem("later"))

	images, err := s.ListFiltered(ctx, DefaultTab, "", Filter{Kind: Image}, 10)
	if err != nil || len(images) != 1 || images[0].ID != id || !images[0].IsImageSet() || images[0].Count != 3 {
		t.Fatalf("image filter listed %+v (%v)", images, err)
	}

	// The chat app cleans up its temporary files; pasting writes the kept pictures back.
	for _, p := range paths {
		os.Remove(p)
	}
	it, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	formats, err := Formats(it, false)
	if err != nil {
		t.Fatal(err)
	}
	var pasted []string
	for _, f := range formats {
		if f.Format == winclip.CFHDrop {
			pasted, _ = winclip.DecodeDrop(f.Data)
		}
	}
	if len(pasted) != 3 {
		t.Fatalf("pasted %v, want 3 files", pasted)
	}
	for i, p := range pasted {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want[i]) || filepath.Base(p) != filepath.Base(paths[i]) {
			t.Errorf("pasted file %d %q differs from %q (%v)", i, p, paths[i], err)
		}
	}
}

func TestUnpackImageSetRejectsDamagedBlobs(t *testing.T) {
	packed := packImageSet([][]byte{[]byte("one"), {}, []byte("three")})
	got := unpackImageSet(packed)
	if len(got) != 3 || string(got[0]) != "one" || len(got[1]) != 0 || string(got[2]) != "three" {
		t.Fatalf("unpacked %q", got)
	}
	for _, bad := range [][]byte{nil, []byte("PNG..."), packed[:len(packed)-1], packed[:len(imageSetMagic)+2]} {
		if got := unpackImageSet(bad); got != nil {
			t.Errorf("unpacked %q from a damaged blob", got)
		}
	}
}

// systemTempDir makes a folder under the system temp directory, which is what marks copied
// files as a chat app's temporary ones. t.TempDir is not enough: with GOTMPDIR set (as
// build.py does) it lives elsewhere.
func systemTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "sg-imageset-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
