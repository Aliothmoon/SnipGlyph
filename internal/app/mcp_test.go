//go:build windows

package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/mcpserver"
	"SnipGlyph/internal/script"
)

func newMCPTestApp(t *testing.T, texts ...string) *App {
	t.Helper()
	cfg := config.Default()
	cfg.Suite.MCP.Enabled = true
	st, err := cliphist.Open(filepath.Join(t.TempDir(), "clipboard.db"), 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, s := range texts {
		it, _ := cliphist.Snapshot{Text: s}.Item()
		if _, err := st.Record(context.Background(), it); err != nil {
			t.Fatal(err)
		}
	}
	return &App{cfg: cfg, clip: st}
}

// mcpCall runs a tool through the Named Pipe handler and decodes its structured result.
func mcpCall[T any](t *testing.T, a *App, tool, args string) (T, string) {
	t.Helper()
	var out T
	resp := a.handleMCPRequest(script.IPCRequest{MCPTool: tool, MCPArgs: json.RawMessage(args)})
	if !resp.OK {
		return out, resp.Error
	}
	var tr mcpserver.ToolResult
	if err := json.Unmarshal([]byte(resp.Output), &tr); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(tr.Structured, &out); err != nil {
		t.Fatalf("%s: %v\n%s", tool, err, resp.Output)
	}
	return out, ""
}

func TestMCPClipboardSearchListsMainHistory(t *testing.T) {
	a := newMCPTestApp(t, "alpha one", "bravo two", "charlie three")

	res, errMsg := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{}`)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if len(res.Items) != 3 || res.HasMore {
		t.Fatalf("empty query: %+v", res)
	}
	if res.Items[0].Preview != "charlie three" || res.Items[0].UsedAt == "" {
		t.Fatalf("newest first with a time: %+v", res.Items[0])
	}

	res, _ = mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{"query":"bravo"}`)
	if len(res.Items) != 1 || res.Items[0].Preview != "bravo two" {
		t.Fatalf("query bravo: %+v", res)
	}

	page1, _ := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{"limit":2}`)
	page2, _ := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{"limit":2,"offset":2}`)
	if len(page1.Items) != 2 || !page1.HasMore || len(page2.Items) != 1 || page2.HasMore {
		t.Fatalf("paging: %+v / %+v", page1, page2)
	}
}

func TestMCPClipboardGetPagesText(t *testing.T) {
	long := strings.Repeat("一二三四五", 10)
	a := newMCPTestApp(t, long)
	list, _ := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{}`)
	id := list.Items[0].ID

	item, errMsg := mcpCall[mcpserver.ClipboardItem](t, a, "clipboard_get", `{"id":`+jsonInt(id)+`,"max_chars":20}`)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if item.Text != string([]rune(long)[:20]) || item.TotalChars != 50 || item.NextOffset != 20 {
		t.Fatalf("first page: %+v", item)
	}
	item, _ = mcpCall[mcpserver.ClipboardItem](t, a, "clipboard_get", `{"id":`+jsonInt(id)+`,"offset":40,"max_chars":20}`)
	if item.Text != string([]rune(long)[40:]) || item.NextOffset != 0 {
		t.Fatalf("last page: %+v", item)
	}

	if _, errMsg := mcpCall[mcpserver.ClipboardItem](t, a, "clipboard_get", `{"id":999}`); !strings.Contains(errMsg, "no clipboard item") {
		t.Fatalf("missing item: %q", errMsg)
	}
}

func TestMCPSettingsGateTools(t *testing.T) {
	a := newMCPTestApp(t, "secret")

	a.cfg.Suite.MCP.Enabled = false
	if _, errMsg := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{}`); !strings.Contains(errMsg, "turned off") {
		t.Fatalf("server off: %q", errMsg)
	}

	a.cfg.Suite.MCP = config.DefaultMCPSettings()
	a.cfg.Suite.MCP.Enabled = true
	a.cfg.Suite.MCP.AllowClipboard = false
	if _, errMsg := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{}`); !strings.Contains(errMsg, "clipboard history") {
		t.Fatalf("clipboard off: %q", errMsg)
	}

	// Without screen access, OCR of the screen is refused but OCR of a file is not.
	a.cfg.Suite.MCP.AllowScreen = false
	if _, errMsg := mcpCall[mcpserver.OCRImageResult](t, a, "ocr_image", `{}`); !strings.Contains(errMsg, "screen access") {
		t.Fatalf("ocr of the screen: %q", errMsg)
	}
	if _, errMsg := mcpCall[mcpserver.OCRImageResult](t, a, "ocr_image", `{"file_path":"C:/missing.png"}`); !strings.Contains(errMsg, "OCR is unavailable") {
		t.Fatalf("ocr of a file: %q", errMsg)
	}
	if _, errMsg := mcpCall[mcpserver.ScanBarcodeResult](t, a, "scan_barcode", `{"target":"virtual_screen"}`); !strings.Contains(errMsg, "screen access") {
		t.Fatalf("barcode of the screen: %q", errMsg)
	}
	if _, errMsg := mcpCall[mcpserver.CaptureScreenResult](t, a, "capture_screen", `{}`); !strings.Contains(errMsg, "screen access") {
		t.Fatalf("capture: %q", errMsg)
	}

	if _, errMsg := mcpCall[mcpserver.ClipboardSearchResult](t, a, "capture_region", `{}`); !strings.Contains(errMsg, "unknown MCP tool") {
		t.Fatalf("removed tool: %q", errMsg)
	}
}

func TestMCPRejectsInvalidArguments(t *testing.T) {
	a := newMCPTestApp(t)
	if _, errMsg := mcpCall[mcpserver.ClipboardSearchResult](t, a, "clipboard_search", `{"kind":"video"}`); !strings.Contains(errMsg, "invalid arguments") {
		t.Fatalf("bad enum: %q", errMsg)
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
