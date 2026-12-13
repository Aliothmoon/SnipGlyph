//go:build windows

package filesearch

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestProtocolWireRoundtrip(t *testing.T) {
	req := SearchReq{
		Query:      "ext:go launcher",
		SortField:  SortMtime,
		SortAsc:    false,
		Offset:     5,
		Limit:      50,
		VolumeMask: 1 << 5,
		Flags:      SearchHideHidden | SearchPinyin,
		ListID:     3,
		Exclude:    []string{`C:\Windows\WinSxS`},
		MinSeq:     1_765_000_000_000_123,
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, MsgSearchReq, 0, 77, req.Encode()); err != nil {
		t.Fatal(err)
	}
	hdr, payload, err := ReadFrame(&buf, MaxReqBytes)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.MsgType != MsgSearchReq || hdr.ReqID != 77 {
		t.Fatalf("unexpected header: %+v", hdr)
	}
	if binary.LittleEndian.Uint32(payload[6:10]) != 50 {
		t.Fatalf("limit mismatch")
	}
	// Option tail: flags u32, list id u32, exclude count u16, (u16 len, bytes) each, min seq u64.
	tail := payload[18+len(req.Query):]
	ex := `C:\Windows\WinSxS`
	if binary.LittleEndian.Uint32(tail[0:4]) != SearchHideHidden|SearchPinyin ||
		binary.LittleEndian.Uint32(tail[4:8]) != 3 ||
		binary.LittleEndian.Uint16(tail[8:10]) != 1 ||
		string(tail[12:12+len(ex)]) != ex ||
		binary.LittleEndian.Uint64(tail[12+len(ex):]) != req.MinSeq {
		t.Fatalf("option tail mismatch: %v", tail)
	}
	watch := WatchReq{Since: 41, TimeoutMs: 25000, Search: req}.Encode()
	if binary.LittleEndian.Uint64(watch[0:8]) != 41 || binary.LittleEndian.Uint32(watch[8:12]) != 25000 ||
		!bytes.Equal(watch[12:], req.Encode()) {
		t.Fatalf("watch request mismatch: %v", watch[:12])
	}
	wr, err := DecodeWatchResp(append(binary.LittleEndian.AppendUint64(nil, 42), 1, 0, 0, 0))
	if err != nil || wr != (WatchResp{Seq: 42, Changed: true}) {
		t.Fatalf("DecodeWatchResp = %+v, %v", wr, err)
	}

	// Build a binary SearchResp payload matching Rust SearchResp::encode byte-for-byte.
	var rpay bytes.Buffer
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(12))  // total_hits
	rpay.Write([]byte{byte(SyncInSync), 0, 9, 0})             // reserved, list_id = 9
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(450)) // elapsed_us
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(1))   // count
	name := "main.go"
	dir := `F:\Project\SnipGlyph`
	rpay.Write([]byte{FlagSizeKnown, 'F'})
	_ = binary.Write(&rpay, binary.LittleEndian, uint16(len(name)))
	_ = binary.Write(&rpay, binary.LittleEndian, uint16(len(dir)))
	rpay.Write([]byte{0, 0})
	_ = binary.Write(&rpay, binary.LittleEndian, uint64(4096))
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(1790000000))
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(920))
	rpay.WriteString(name)
	rpay.WriteString(dir)

	// Responses of older services end at the items.
	if old, err := DecodeSearchResp(rpay.Bytes()); err != nil || old.ChangeSeq != 0 {
		t.Fatalf("old response: %+v, %v", old, err)
	}
	_ = binary.Write(&rpay, binary.LittleEndian, uint64(777)) // change_seq
	resp, err := DecodeSearchResp(rpay.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if resp.TotalHits != 12 || resp.SyncState != SyncInSync || resp.ListID != 9 || len(resp.Items) != 1 ||
		resp.ChangeSeq != 777 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if got := resp.Items[0].FullPath(); got != `F:\Project\SnipGlyph\main.go` {
		t.Fatalf("FullPath = %q", got)
	}
}

func TestFallbackIndexSearch(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "Reports")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sub, "Q4_Report.pdf"), make([]byte, 2048), 0o644)
	_ = os.WriteFile(filepath.Join(sub, "notes.md"), []byte("hello"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "snipglyph.exe"), make([]byte, 512), 0o644)

	idx := NewFallbackIndex([]string{dir})
	idx.ScanNow()
	cnt, _ := idx.Stats()
	if cnt < 4 {
		t.Fatalf("expected >=4 indexed entries, got %d", cnt)
	}

	r1 := idx.Search(SearchReq{Query: "ext:pdf report", Limit: 10})
	if len(r1.Items) != 1 || r1.Items[0].Name != "Q4_Report.pdf" {
		t.Fatalf("ext:pdf query got %+v", r1.Items)
	}
	r2 := idx.Search(SearchReq{Query: "size:>1kb file:", Limit: 10})
	if len(r2.Items) != 1 || r2.Items[0].Name != "Q4_Report.pdf" {
		t.Fatalf("size:>1kb query got %+v", r2.Items)
	}
	r3 := idx.Search(SearchReq{Query: "folder: rep", Limit: 10})
	if len(r3.Items) != 1 || r3.Items[0].Name != "Reports" || !r3.Items[0].IsDir() {
		t.Fatalf("folder query got %+v", r3.Items)
	}
	r4 := idx.Search(SearchReq{Query: "ext:pdf|ext:md !notes", Limit: 10})
	if len(r4.Items) != 1 || r4.Items[0].Name != "Q4_Report.pdf" {
		t.Fatalf("OR + NOT query got %+v", r4.Items)
	}
}

func TestFallbackStrictWeakOrderingAndTopK(t *testing.T) {
	fb := NewFallbackIndex(nil)
	fb.mu.Lock()
	fb.entries = []fallbackEntry{
		{name: "b.txt", nameLower: "b.txt", dirPath: `C:\dirA`, dirLower: `c:\dira`, size: 100, mtime: 500},
		{name: "a.txt", nameLower: "a.txt", dirPath: `C:\dirB`, dirLower: `c:\dirb`, size: 100, mtime: 500},
		{name: "c.txt", nameLower: "c.txt", dirPath: `C:\dirA`, dirLower: `c:\dira`, size: 100, mtime: 500},
		{name: "my report 2026.pdf", nameLower: "my report 2026.pdf", dirPath: `C:\Docs`, dirLower: `c:\docs`, size: 5000, mtime: 900},
	}
	fb.mu.Unlock()

	// Descending sort with equal sizes & mtimes must preserve strict weak ordering and deterministic tie-breaks.
	for _, sf := range []SortField{SortName, SortPath, SortSize, SortMtime} {
		for _, asc := range []bool{true, false} {
			resp := fb.Search(SearchReq{Query: "", SortField: sf, SortAsc: asc, Limit: 2})
			if resp.TotalHits != 4 || len(resp.Items) != 2 {
				t.Fatalf("sort=%d asc=%v: got total=%d len=%d", sf, asc, resp.TotalHits, len(resp.Items))
			}
		}
	}

	// Quoted phrase with spaces
	resp := fb.Search(SearchReq{Query: `"my report" ext:pdf`, Limit: 10})
	if resp.TotalHits != 1 || resp.Items[0].Name != "my report 2026.pdf" {
		t.Fatalf("quoted phrase failed: %+v", resp.Items)
	}

	// Wildcards `*` and `?`
	respW := fb.Search(SearchReq{Query: `?.txt`, Limit: 10})
	if respW.TotalHits != 3 {
		t.Fatalf("wildcard ?.txt = %d, want 3", respW.TotalHits)
	}

	// parent: filter
	respP := fb.Search(SearchReq{Query: `parent:C:\Docs`, Limit: 10})
	if respP.TotalHits != 1 || respP.Items[0].Name != "my report 2026.pdf" {
		t.Fatalf("parent: filter failed: %+v", respP.Items)
	}

	// Clear frees fallback memory cleanly
	fb.Clear()
	if cnt, _ := fb.Stats(); cnt != 0 {
		t.Fatalf("expected Clear() to empty entries, got %d", cnt)
	}
}

func TestFallbackPathQueryRanksExactFolderFirst(t *testing.T) {
	idx := NewFallbackIndex(nil)
	idx.entries = []fallbackEntry{
		{name: "SnipGlyph", nameLower: "snipglyph", dirPath: `F:\Project\Golang`, dirLower: `f:\project\golang`, mtime: 100, flags: FlagIsDir | FlagSizeKnown, volume: 'F'},
		{name: "cmd", nameLower: "cmd", dirPath: `F:\Project\Golang\SnipGlyph`, dirLower: `f:\project\golang\snipglyph`, mtime: 200, flags: FlagIsDir | FlagSizeKnown, volume: 'F'},
		{name: "go.mod", nameLower: "go.mod", dirPath: `F:\Project\Golang\SnipGlyph`, dirLower: `f:\project\golang\snipglyph`, mtime: 500, flags: FlagSizeKnown, volume: 'F'},
		{name: "app.go", nameLower: "app.go", dirPath: `F:\Project\Golang\SnipGlyph\internal\app`, dirLower: `f:\project\golang\snipglyph\internal\app`, mtime: 999999, flags: FlagSizeKnown, volume: 'F'},
		{name: "SnipGlyph-bak", nameLower: "snipglyph-bak", dirPath: `F:\Project\Golang`, dirLower: `f:\project\golang`, mtime: 888888, flags: FlagIsDir | FlagSizeKnown, volume: 'F'},
	}

	// Exact fixed folder path must rank the folder itself #1 even though descendants have much newer mtime.
	resp := idx.Search(SearchReq{Query: `F:\Project\Golang\SnipGlyph`, SortField: SortRelevance, Limit: 20})
	if len(resp.Items) < 4 {
		t.Fatalf("expected >=4 hits, got %d", len(resp.Items))
	}
	if got := resp.Items[0].FullPath(); got != `F:\Project\Golang\SnipGlyph` {
		t.Fatalf("first hit = %q (score=%d), want F:\\Project\\Golang\\SnipGlyph", got, resp.Items[0].Score)
	}
	// Direct children rank ahead of deeply nested app.go despite app.go having the newest mtime.
	appIdx, cmdIdx := -1, -1
	for i, it := range resp.Items {
		switch it.FullPath() {
		case `F:\Project\Golang\SnipGlyph\cmd`:
			cmdIdx = i
		case `F:\Project\Golang\SnipGlyph\internal\app\app.go`:
			appIdx = i
		}
	}
	if cmdIdx <= 0 || appIdx <= cmdIdx {
		t.Fatalf("expected direct child cmd (%d) ahead of nested app.go (%d)", cmdIdx, appIdx)
	}

	// Relative folder path query (`Golang\SnipGlyph`) also ranks the folder #1.
	rel := idx.Search(SearchReq{Query: `Golang\SnipGlyph`, SortField: SortRelevance, Limit: 20})
	if len(rel.Items) == 0 || rel.Items[0].FullPath() != `F:\Project\Golang\SnipGlyph` {
		t.Fatalf("relative path query first hit = %+v, want F:\\Project\\Golang\\SnipGlyph", rel.Items)
	}

	// Trailing backslash lists direct children ahead of deeper files.
	inside := idx.Search(SearchReq{Query: `F:\Project\Golang\SnipGlyph\`, SortField: SortRelevance, Limit: 20})
	if len(inside.Items) < 3 {
		t.Fatalf("expected >=3 children, got %d", len(inside.Items))
	}
	if inside.Items[0].DirPath != `F:\Project\Golang\SnipGlyph` {
		t.Fatalf("trailing-slash first hit = %q, want direct child of SnipGlyph", inside.Items[0].FullPath())
	}
}
