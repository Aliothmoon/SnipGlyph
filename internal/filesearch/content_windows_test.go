package filesearch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf16"
)

func TestSplitContentTerms(t *testing.T) {
	rest, needles := splitContentTerms(`ext:txt content:"hello world" report CONTENT:abc`)
	if rest != "ext:txt report" || !slices.Equal(needles, []string{"hello world", "abc"}) {
		t.Fatalf("got %q %q", rest, needles)
	}
}

func TestContentMatcherUTF8AndUTF16(t *testing.T) {
	m := newContentMatcher([]string{"Hello", "wörld"})
	if !m.match([]byte("say HELLO to the wörld")) {
		t.Fatal("utf-8 match")
	}
	if m.match([]byte("hello only")) {
		t.Fatal("all needles are required")
	}
	u := utf16.Encode([]rune("xx HeLLo wörld"))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	if !m.match(b) {
		t.Fatal("utf-16le match")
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
	e.fallback.ScanNow()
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
