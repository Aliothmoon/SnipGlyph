package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// call runs one session over newline-delimited stdio and returns the decoded replies.
func call(t *testing.T, dispatch ToolDispatcher, reqs ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := RunStdio(strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out, "0.4.0", dispatch); err != nil {
		t.Fatalf("RunStdio: %v", err)
	}
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("reply is not JSON: %v\n%s", err, line)
		}
		replies = append(replies, m)
	}
	return replies
}

func initReq(version string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`, version)
}

func result(t *testing.T, reply map[string]any) map[string]any {
	t.Helper()
	r, ok := reply["result"].(map[string]any)
	if !ok {
		t.Fatalf("reply has no result: %v", reply)
	}
	return r
}

func TestRunStdioNewlineAndFramed(t *testing.T) {
	dispatcher := func(_ context.Context, name string, args json.RawMessage) (ToolResult, error) {
		switch name {
		case "clipboard_search":
			return StructuredResult(ClipboardSearchResult{Items: []ClipboardEntry{{ID: 1, Kind: "text", Preview: "hello"}}})
		case "search_files":
			return ToolResult{}, errors.New("boom")
		}
		return ToolResult{Text: "ok:" + name}, nil
	}
	replies := call(t, dispatcher,
		initReq("2024-11-05"),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"clipboard_search","arguments":{"query":"hello"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_files","arguments":{"query":"x"}}}`,
	)
	if len(replies) != 4 {
		t.Fatalf("expected 4 replies (notification skipped), got %d", len(replies))
	}
	if v := result(t, replies[0])["protocolVersion"]; v != "2024-11-05" {
		t.Fatalf("protocolVersion = %v", v)
	}
	tools := result(t, replies[1])["tools"].([]any)
	if len(tools) != len(BuiltInTools()) {
		t.Fatalf("listed %d tools, want %d", len(tools), len(BuiltInTools()))
	}
	text := result(t, replies[2])["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"preview":"hello"`) {
		t.Fatalf("structured result not sent as text: %s", text)
	}
	if result(t, replies[3])["isError"] != true {
		t.Fatalf("expected isError on failing tool: %v", replies[3])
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

func TestNegotiateVersion(t *testing.T) {
	for req, want := range map[string]string{
		"2024-11-05": "2024-11-05",
		"2025-06-18": "2025-06-18",
		"2099-01-01": ProtocolVersions[0],
		"":           ProtocolVersions[0],
	} {
		r := result(t, call(t, nil, initReq(req))[0])
		if r["protocolVersion"] != want {
			t.Errorf("client %q: protocolVersion = %v, want %s", req, r["protocolVersion"], want)
		}
		if r["instructions"] == "" {
			t.Errorf("client %q: no instructions", req)
		}
	}
}

func TestVersionGatedFields(t *testing.T) {
	dispatch := func(context.Context, string, json.RawMessage) (ToolResult, error) {
		return StructuredResult(PinContentResult{Pinned: true})
	}
	for _, tc := range []struct {
		version                    string
		annotations, outputSchemas bool
	}{
		{"2024-11-05", false, false},
		{"2025-03-26", true, false},
		{"2025-06-18", true, true},
		{"2025-11-25", true, true},
	} {
		replies := call(t, dispatch,
			initReq(tc.version),
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pin_content","arguments":{"kind":"text","text":"x"}}}`,
		)
		for _, raw := range result(t, replies[1])["tools"].([]any) {
			tool := raw.(map[string]any)
			_, hasAnn := tool["annotations"]
			_, hasOut := tool["outputSchema"]
			if hasAnn != tc.annotations || hasOut != tc.outputSchemas {
				t.Errorf("%s %s: annotations=%v outputSchema=%v", tc.version, tool["name"], hasAnn, hasOut)
			}
		}
		_, hasStructured := result(t, replies[2])["structuredContent"]
		if hasStructured != tc.outputSchemas {
			t.Errorf("%s: structuredContent=%v", tc.version, hasStructured)
		}
	}
}

func TestInvalidArgumentsAreToolErrors(t *testing.T) {
	called := false
	dispatch := func(context.Context, string, json.RawMessage) (ToolResult, error) {
		called = true
		return ToolResult{Text: "ok"}, nil
	}
	cases := map[string]string{
		`{"name":"capture_screen","arguments":{"width":"100"}}`:               `"width" must be an integer`,
		`{"name":"capture_screen","arguments":{"target":"desk"}}`:             `"target" must be one of`,
		`{"name":"capture_screen","arguments":{"max_edge":10}}`:               `"max_edge" must be at least 256`,
		`{"name":"clipboard_search","arguments":{"limit":500}}`:               `"limit" must be at most 50`,
		`{"name":"search_files","arguments":{}}`:                              `"query" is required`,
		`{"name":"search_files","arguments":{"query":"a","max_results":3}}`:   `unknown field "max_results"`,
		`{"name":"clipboard_get","arguments":[1]}`:                            `arguments must be a JSON object`,
		`{"name":"pin_content","arguments":{"kind":"text","text":"x","z":1}}`: `allowed: kind, text, html, file_path`,
	}
	for params, want := range cases {
		replies := call(t, dispatch, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":`+params+`}`)
		r := result(t, replies[0])
		text := r["content"].([]any)[0].(map[string]any)["text"].(string)
		if r["isError"] != true || !strings.Contains(text, want) {
			t.Errorf("%s: got %q, want error containing %q", params, text, want)
		}
	}
	if called {
		t.Fatal("dispatched a call with invalid arguments")
	}

	replies := call(t, dispatch, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"capture_region","arguments":{}}}`)
	if e, ok := replies[0]["error"].(map[string]any); !ok || e["code"] != float64(-32602) {
		t.Fatalf("unknown tool should be a protocol error: %v", replies[0])
	}
}

func TestDecodeArgsDefaultsAndEmbedding(t *testing.T) {
	args, err := DecodeArgs[OCRImageArgs](json.RawMessage(`{"x":-1920,"y":10,"width":300,"height":200,"include_boxes":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if args.X != -1920 || args.Width != 300 || !args.IncludeBoxes || args.ResolvedTarget() != TargetRegion {
		t.Fatalf("decoded %+v", args)
	}
	empty, err := DecodeArgs[CaptureScreenArgs](nil)
	if err != nil || empty.ResolvedTarget() != TargetMonitor || empty.IncludeImage != nil {
		t.Fatalf("empty arguments: %+v, %v", empty, err)
	}
}

// TestOutputsMatchSchemas checks every result type, as StructuredResult encodes its zero
// value, against the output schema advertised for it.
func TestOutputsMatchSchemas(t *testing.T) {
	for _, tool := range BuiltInTools() {
		in := inputSchema(tool.in)
		if in["type"] != "object" || in["additionalProperties"] != false {
			t.Errorf("%s: input schema %v", tool.Name, in)
		}
		res, err := StructuredResult(reflect.New(tool.out).Elem().Interface())
		if err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		var doc any
		if err := json.Unmarshal(res.Structured, &doc); err != nil {
			t.Fatal(err)
		}
		// Round-trip the schema through JSON so it has the types a client sees.
		schemaJSON, _ := json.Marshal(outputSchema(tool.out))
		var schema map[string]any
		_ = json.Unmarshal(schemaJSON, &schema)
		if err := conforms(doc, schema, tool.Name); err != nil {
			t.Errorf("%v\nresult: %s", err, res.Structured)
		}
	}
}

func conforms(v any, s map[string]any, path string) error {
	switch s["type"] {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want object, got %T", path, v)
		}
		if req, ok := s["required"].([]any); ok {
			for _, k := range req {
				if _, ok := obj[k.(string)]; !ok {
					return fmt.Errorf("%s: missing required %q", path, k)
				}
			}
		}
		props, _ := s["properties"].(map[string]any)
		for k, val := range obj {
			ps, ok := props[k].(map[string]any)
			if !ok {
				return fmt.Errorf("%s: property %q not in schema", path, k)
			}
			if err := conforms(val, ps, path+"."+k); err != nil {
				return err
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: want array, got %T", path, v)
		}
		for i, el := range arr {
			if err := conforms(el, s["items"].(map[string]any), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case "string":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s: want string, got %T", path, v)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: want boolean, got %T", path, v)
		}
	case "integer", "number":
		f, ok := v.(float64)
		if !ok || s["type"] == "integer" && f != float64(int64(f)) {
			return fmt.Errorf("%s: want %s, got %v", path, s["type"], v)
		}
	default:
		return fmt.Errorf("%s: unknown schema type %v", path, s["type"])
	}
	return nil
}

func TestStructuredResultFillsNilSlices(t *testing.T) {
	res, err := StructuredResult(ScanBarcodeResult{})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Structured) != `{"codes":[]}` {
		t.Fatalf("got %s", res.Structured)
	}
	res, _ = StructuredResult(OCRImageResult{Text: "a"})
	if strings.Contains(string(res.Structured), "lines") {
		t.Fatalf("omitempty slice should stay omitted: %s", res.Structured)
	}
}
