package history

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, limit int) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "h.db"), limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func add(t *testing.T, s *Store, src, tr string) int64 {
	t.Helper()
	id, err := s.Add(context.Background(), Entry{Kind: Selection, Source: src, Translation: tr, Engine: "百度翻译"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func ids(es []Entry) []int64 {
	var out []int64
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

func TestSearch(t *testing.T) {
	s := open(t, 0)
	ctx := context.Background()
	hello := add(t, s, "Hello, World", "你好，世界")
	weather := add(t, s, "The weather is lovely today.", "今天天气很好。")
	ocr := add(t, s, "识别出的中文文本：光学字符识别", "")
	pct := add(t, s, "100% sure_thing", "")

	for _, tc := range []struct {
		query string
		want  []int64
	}{
		{"", []int64{pct, ocr, weather, hello}},
		{"world", []int64{hello}},           // trigram, case-insensitive
		{"WEATHER today", []int64{weather}}, // every term must match
		{"天气", []int64{weather}},            // two characters: LIKE fallback
		{"光学字符", []int64{ocr}},              // Chinese substring through the index
		{"世", []int64{hello}},               // one character
		{"lovely 世界", nil},                  // terms in different entries
		{"%", []int64{pct}},                 // LIKE wildcards are literal
		{"_t", []int64{pct}},
		{`"quoted"`, nil}, // quotes do not break the FTS query
		{"   ", []int64{pct, ocr, weather, hello}},
	} {
		got, err := s.Search(ctx, tc.query, 100)
		if err != nil {
			t.Fatalf("Search(%q): %v", tc.query, err)
		}
		if !slices.Equal(ids(got), tc.want) {
			t.Errorf("Search(%q) = %v, want %v", tc.query, ids(got), tc.want)
		}
	}

	got, _ := s.Search(ctx, "", 2)
	if !slices.Equal(ids(got), []int64{pct, ocr}) {
		t.Errorf("max 2 = %v", ids(got))
	}
	e := got[1]
	if e.Kind != Selection || e.Engine != "百度翻译" || e.Source != "识别出的中文文本：光学字符识别" || time.Since(e.Time) > time.Minute {
		t.Errorf("entry = %+v", e)
	}
}

func TestUpdateReindexes(t *testing.T) {
	s := open(t, 0)
	ctx := context.Background()
	id := add(t, s, "draft text", "")
	if err := s.Update(ctx, Entry{ID: id, Source: "final text", Translation: "最终文本", Engine: "百度翻译"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Search(ctx, "draft", 10); len(got) != 0 {
		t.Errorf("old text still found: %v", ids(got))
	}
	got, _ := s.Search(ctx, "最终文本", 10)
	if !slices.Equal(ids(got), []int64{id}) || got[0].Kind != Selection {
		t.Errorf("updated entry: %+v", got)
	}
	if err := s.Update(ctx, Entry{ID: id + 100, Source: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of a missing entry: %v", err)
	}
}

func TestLimitDropsOldest(t *testing.T) {
	s := open(t, 3)
	ctx := context.Background()
	var all []int64
	for _, src := range []string{"one entry", "two entry", "three entry", "four entry", "five entry"} {
		all = append(all, add(t, s, src, ""))
	}
	if n, _ := s.Count(ctx); n != 3 {
		t.Fatalf("count = %d, want 3", n)
	}
	got, _ := s.Search(ctx, "entry", 10)
	if want := []int64{all[4], all[3], all[2]}; !slices.Equal(ids(got), want) {
		t.Errorf("kept %v, want %v", ids(got), want)
	}
}

func TestDeleteAndClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	s, err := Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a := add(t, s, "keep this one", "")
	b := add(t, s, "delete this one", "")
	if err := s.Delete(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Search(ctx, "this one", 10); !slices.Equal(ids(got), []int64{a}) {
		t.Errorf("after delete: %v", ids(got))
	}
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Count(ctx); n != 0 {
		t.Errorf("count after clear = %d", n)
	}
	// Ids keep growing after a clear, and the database reopens.
	c := add(t, s, "after clear", "")
	if c <= b {
		t.Errorf("id %d reused (last was %d)", c, b)
	}
	s.Close()
	s, err = Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Search(ctx, "after", 10); !slices.Equal(ids(got), []int64{c}) {
		t.Errorf("after reopen: %v", ids(got))
	}
}

func TestFormatHistoryExport(t *testing.T) {
	entries := []Entry{
		{
			ID:          1,
			Time:        time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC),
			Kind:        Selection,
			Source:      "hello world",
			Translation: "你好世界",
			Engine:      "AI (gpt-4o-mini)",
		},
	}
	md := FormatMarkdown(entries)
	if !strings.Contains(md, "hello world") || !strings.Contains(md, "你好世界") || !strings.Contains(md, "AI (gpt-4o-mini)") {
		t.Fatalf("unexpected markdown:\n%s", md)
	}
	js, err := FormatJSON(entries)
	if err != nil || !strings.Contains(string(js), "你好世界") {
		t.Fatalf("unexpected json: err=%v body=%s", err, string(js))
	}
}

func TestRestoreAfterDelete(t *testing.T) {
	s := open(t, 0)
	ctx := context.Background()
	a := add(t, s, "first entry", "第一条")
	b := add(t, s, "second entry", "第二条")
	got, _ := s.Search(ctx, "", 10)
	var e Entry
	for _, x := range got {
		if x.ID == a {
			e = x
		}
	}
	if err := s.Delete(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(ctx, e); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Search(ctx, "", 10)
	if !slices.Equal(ids(got), []int64{b, a}) {
		t.Fatalf("after restore: %v, want [%d %d] (the old id and place)", ids(got), b, a)
	}
	if r, _ := s.Search(ctx, "第一条", 10); !slices.Equal(ids(r), []int64{a}) || r[0].Translation != "第一条" || !r[0].Time.Equal(e.Time) {
		t.Errorf("restored entry not searchable or changed: %+v", r)
	}
}

func TestPruneOlderThan(t *testing.T) {
	s := open(t, 0)
	ctx := context.Background()

	now := time.Now().Truncate(time.Millisecond)
	oldID, err := s.Add(ctx, Entry{Time: now.Add(-12 * time.Hour), Kind: OCR, Source: "old ocr text"})
	if err != nil {
		t.Fatal(err)
	}
	keepID, err := s.Add(ctx, Entry{Time: now.Add(-2 * time.Hour), Kind: Screenshot, Source: "fresh ocr text", Translation: "新翻译"})
	if err != nil {
		t.Fatal(err)
	}
	_ = oldID

	if c, err := s.CountOlderThan(ctx, now.Add(-6*time.Hour)); err != nil || c != 1 {
		t.Fatalf("CountOlderThan = (%d, %v), want (1, nil)", c, err)
	}
	n, err := s.PruneOlderThan(ctx, now.Add(-6*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("PruneOlderThan deleted %d, want 1", n)
	}
	got, err := s.Search(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(got), []int64{keepID}) {
		t.Fatalf("remaining entries = %v, want [%d]", ids(got), keepID)
	}
	if r, _ := s.Search(ctx, "old ocr", 10); len(r) != 0 {
		t.Fatalf("pruned entry still in FTS: %+v", r)
	}
}
