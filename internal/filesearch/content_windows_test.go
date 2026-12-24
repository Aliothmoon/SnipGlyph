package filesearch

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSplitContentTerms(t *testing.T) {
	rest, needles := splitContentTerms(`ext:txt content:"hello world" report CONTENT:abc`)
	if rest != "ext:txt report" || !slices.Equal(needles, []string{"hello world", "abc"}) {
		t.Fatalf("got %q %q", rest, needles)
	}
}

func utf16LE(s string) []byte {
	var b []byte
	for _, c := range utf16.Encode([]rune(s)) {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

func TestContentScannerUTF8AndUTF16(t *testing.T) {
	far := strings.Repeat("x", 2*contentChunkBytes)
	for _, c := range []struct {
		needles []string
		data    []byte
		want    bool
	}{
		{[]string{"Hello", "wörld"}, []byte("say HELLO to the WÖRLD"), true},
		{[]string{"Hello", "wörld"}, []byte("hello only"), false},
		{[]string{"Hello", "wörld"}, utf16LE("xx HeLLo wörld"), true},
		{[]string{"hello"}, append([]byte{0}, utf16LE("hello")...), false},
		{[]string{"hello", "z[@"}, []byte("HELLO" + far + "Z[@"), true},
		{[]string{"z[@"}, []byte("z{`"), false},
		{[]string{"文件夹"}, []byte(far + "新建文件夹"), true},
		{[]string{"文件夹"}, utf16LE(far + "新建文件夹"), true},
		{[]string{"䅂"}, utf16LE("䅂"), true},
		{[]string{"䅂"}, utf16LE("慢"), false},
		{[]string{"a"}, nil, false},
	} {
		if got := newContentScanner(c.needles).match(t.Context(), bytes.NewReader(c.data)); got != c.want {
			t.Errorf("%q in %.40q = %v", c.needles, c.data, got)
		}
	}
}

func TestContentScannerFindsMatchesAcrossChunks(t *testing.T) {
	for _, text := range []string{"NeedLE", "找到它"} {
		s := newContentScanner([]string{text})
		for _, enc := range [][]byte{[]byte(text), utf16LE(text)} {
			for at := contentChunkBytes - 32; at < contentChunkBytes+s.overlap+32; at += 2 {
				data := make([]byte, at+len(enc)+7)
				copy(data[at:], enc)
				if !s.match(t.Context(), bytes.NewReader(data)) {
					t.Fatalf("%q at %d not found", text, at)
				}
			}
		}
	}
}

func BenchmarkContentScan(b *testing.B) {
	data := bytes.Repeat([]byte("The Quick brown fox jumps over 那只懒狗. "), 200_000)
	s := newContentScanner([]string{"needle in a haystack"})
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if s.match(b.Context(), bytes.NewReader(data)) {
			b.Fatal("unexpected match")
		}
	}
}

func TestEngineFollowsFolderChanges(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(first, "one.txt"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(second, "two.txt"), nil, 0o644)
	e := NewEngine("", []string{first})
	e.SetUseService(false)
	defer e.Close()
	for _, c := range []struct{ dir, want string }{{first, "one.txt"}, {second, "two.txt"}} {
		e.UpdateFallbackFolders([]string{c.dir})
		res, err := e.Search(t.Context(), SearchReq{Query: "ext:txt", Limit: 10})
		if err != nil || len(res.Items) != 1 || res.Items[0].Name != c.want {
			t.Fatalf("searching %s: %+v, %v", c.dir, res.Items, err)
		}
	}
}

func TestEngineContentSearchUsesFallbackNames(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("the quick brown fox"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("lazy dog"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "c.md"), []byte("Quick notes"), 0o644)
	e := NewEngine("", []string{dir})
	e.SetUseService(false)
	defer e.Close()
	res, err := e.Search(t.Context(), SearchReq{Query: "content:quick", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range res.Items {
		names = append(names, h.Name)
	}
	slices.Sort(names)
	if res.TotalHits != 2 || !slices.Equal(names, []string{"a.txt", "c.md"}) {
		t.Fatalf("got %d %v", res.TotalHits, names)
	}
}
