package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRunStdioNewlineAndFramed(t *testing.T) {
	dispatcher := func(_ context.Context, name string, args json.RawMessage) (ToolResult, error) {
		switch name {
		case "clipboard_search":
			return ToolResult{Text: `[{"id":1,"preview":"hello"}]`}, nil
		case "fail_tool":
			return ToolResult{}, errors.New("boom")
		default:
			return ToolResult{Text: "ok:" + name}, nil
		}
	}

	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"clipboard_search","arguments":{"query":"hello"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fail_tool","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := RunStdio(strings.NewReader(in), &out, "0.4.0", dispatcher); err != nil {
		t.Fatalf("RunStdio newline: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2024-11-05"`) || !strings.Contains(lines[0], `"name":"snipglyph"`) {
		t.Fatalf("unexpected initialize reply: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"capture_region"`) || !strings.Contains(lines[1], `"search_files"`) {
		t.Fatalf("unexpected tools/list reply: %s", lines[1])
	}
	if !strings.Contains(lines[2], `hello`) {
		t.Fatalf("unexpected tools/call reply: %s", lines[2])
	}
	if !strings.Contains(lines[3], `"isError":true`) {
		t.Fatalf("expected isError=true on failing tool: %s", lines[3])
	}

	reqBody := `{"jsonrpc":"2.0","id":9,"method":"ping"}`
	framedIn := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	var framedOut bytes.Buffer
	if err := RunStdio(strings.NewReader(framedIn), &framedOut, "0.4.0", dispatcher); err != nil {
		t.Fatalf("RunStdio framed: %v", err)
	}
	if !strings.HasPrefix(framedOut.String(), "Content-Length:") || !strings.Contains(framedOut.String(), `"id":9`) {
		t.Fatalf("unexpected framed reply: %q", framedOut.String())
	}
}

func TestClientConfigJSONZeroPort(t *testing.T) {
	s := ClientConfigJSON(`C:\Apps\SnipGlyph\snipglyph.exe`)
	if !strings.Contains(s, `"--mcp-server"`) || strings.Contains(s, "http://") || strings.Contains(s, "localhost:") {
		t.Fatalf("ClientConfigJSON must be zero-port stdio, got:\n%s", s)
	}
}
