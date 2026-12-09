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

	// Build a binary SearchResp payload matching Rust SearchResp::encode byte-for-byte.
	var rpay bytes.Buffer
	_ = binary.Write(&rpay, binary.LittleEndian, uint32(12)) // total_hits
	rpay.Write([]byte{byte(SyncInSync), 0, 0, 0})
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

	resp, err := DecodeSearchResp(rpay.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if resp.TotalHits != 12 || resp.SyncState != SyncInSync || len(resp.Items) != 1 {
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
