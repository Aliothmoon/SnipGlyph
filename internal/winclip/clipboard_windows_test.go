package winclip

import (
	"bytes"
	"context"
	"image"
	"os"
	"testing"
	"time"
)

func findItem(items []Item, f uint32) []byte {
	for _, it := range items {
		if it.Format == f {
			return it.Data
		}
	}
	return nil
}

// TestClipboardRoundTrip goes through the real clipboard, so it only runs
// with SNIPGLYPH_CLIPBOARD_TESTS set. It puts the clipboard back as it was,
// using the code under test; writes are kept out of clipboard history.
func TestClipboardRoundTrip(t *testing.T) {
	if os.Getenv("SNIPGLYPH_CLIPBOARD_TESTS") == "" {
		t.Skip("set SNIPGLYPH_CLIPBOARD_TESTS=1 to use the real clipboard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	original, err := Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	originalText, _ := Text(ctx)
	defer func() {
		if err := Restore(ctx, original); err != nil {
			t.Errorf("put the original clipboard back: %v", err)
		}
		if got, _ := Text(ctx); got != originalText {
			t.Errorf("original clipboard text not restored: %q", got)
		}
	}()

	custom := RegisterFormat("SnipGlyphTestFormat")
	blob := []byte{1, 2, 3, 0, 255}
	if err := Restore(ctx, []Item{
		{CFUnicodeText, UTF16("原文 test")},
		{custom, blob},
	}); err != nil {
		t.Fatal(err)
	}

	saved, err := Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := findItem(saved, custom); !bytes.HasPrefix(got, blob) {
		t.Fatalf("custom format saved as %v", got)
	}

	if err := Restore(ctx, []Item{{CFUnicodeText, UTF16("other")}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := Text(ctx); got != "other" {
		t.Fatalf("overwrite: %q", got)
	}

	if err := Restore(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if got, _ := Text(ctx); got != "原文 test" {
		t.Errorf("restored text %q", got)
	}
	again, err := Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := findItem(again, custom); !bytes.HasPrefix(got, blob) {
		t.Errorf("custom format restored as %v", got)
	}
}

func TestUTF16StopsAtNUL(t *testing.T) {
	if got, want := UTF16("ab\x00cd"), UTF16("ab"); !bytes.Equal(got, want) {
		t.Fatalf("UTF16 = %v, want %v", got, want)
	}
	if got := UTF16(""); !bytes.Equal(got, []byte{0, 0}) {
		t.Fatalf("UTF16(\"\") = %v", got)
	}
}

// TestSetTextReplacesPicture copies text over a copied screenshot: no
// picture may stay behind for programs that prefer one to paste. Real
// clipboard: SNIPGLYPH_CLIPBOARD_TESTS.
func TestSetTextReplacesPicture(t *testing.T) {
	if os.Getenv("SNIPGLYPH_CLIPBOARD_TESTS") == "" {
		t.Skip("set SNIPGLYPH_CLIPBOARD_TESTS=1 to use the real clipboard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	original, err := Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := Restore(rctx, original); err != nil {
			t.Errorf("put the original clipboard back: %v", err)
		}
	}()

	png := RegisterFormat("PNG")
	picture := []Item{{CFDIB, EncodeDIB(image.NewNRGBA(image.Rect(0, 0, 2, 2)))}, {png, []byte("png")}}
	if err := Restore(ctx, picture); err != nil {
		t.Fatal(err)
	}
	if err := SetText(ctx, "识别结果", WriteOptions{Hidden: true}); err != nil {
		t.Fatal(err)
	}

	c, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	formats := c.Formats()
	text, _ := c.Text()
	c.Close()
	for _, f := range formats {
		switch f {
		case CFBitmap, CFDIB, CFDIBV5, png:
			t.Errorf("picture format %d left on the clipboard", f)
		}
	}
	if text != "识别结果" {
		t.Errorf("text %q", text)
	}
}

// TestWatch sees its own write. Real clipboard: SNIPGLYPH_CLIPBOARD_TESTS.
func TestWatch(t *testing.T) {
	if os.Getenv("SNIPGLYPH_CLIPBOARD_TESTS") == "" {
		t.Skip("set SNIPGLYPH_CLIPBOARD_TESTS=1 to use the real clipboard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	original, err := Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer Restore(context.Background(), original)

	changed := make(chan uint32, 8)
	wctx, stop := context.WithCancel(ctx)
	defer stop()
	if err := Watch(wctx, func() { changed <- Sequence() }); err != nil {
		t.Fatal(err)
	}
	before := Sequence()
	if err := Write(ctx, []Item{{CFUnicodeText, UTF16("watched")}}, WriteOptions{Hidden: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case seq := <-changed:
		if seq == before {
			t.Errorf("notified without a change (sequence %d)", seq)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no change notification")
	}
}
