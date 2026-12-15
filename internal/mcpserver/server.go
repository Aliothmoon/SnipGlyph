// Package mcpserver implements a zero-port Model Context Protocol (MCP) JSON-RPC 2.0
// server over stdio, forwarding tool calls to the running SnipGlyph desktop instance
// via current-user-only local IPC without binding any TCP port.
package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// ProtocolVersions are the MCP revisions this server speaks, newest first.
var ProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// Instructions tell the model how the tools fit together.
const Instructions = `SnipGlyph is a Windows desktop app on this machine for screenshots, offline OCR, clipboard history, file search and translation.
Screen coordinates are physical pixels in the Windows virtual screen; they can be negative on multi-monitor setups. Call get_screen_info first to learn the monitor layout.
capture_screen returns a downscaled image plus the full-resolution PNG path; map image pixels back with screen = region origin + image pixel / scale.
The user can turn tool groups off in SnipGlyph Settings; such calls return an error that says so.`

type ToolDispatcher func(ctx context.Context, name string, args json.RawMessage) (ToolResult, error)

func ClientConfigJSON(exePath string) string {
	if strings.TrimSpace(exePath) == "" {
		exePath = "snipglyph.exe"
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"snipglyph": map[string]any{
				"command": exePath,
				"args":    []string{"--mcp-server"},
			},
		},
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	return string(raw)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// session is the state of one client connection.
type session struct {
	version  string // negotiated protocol version
	appVer   string
	dispatch ToolDispatcher
}

func RunStdio(r io.Reader, w io.Writer, version string, dispatch ToolDispatcher) error {
	if version == "" {
		version = "dev"
	}
	s := &session{version: ProtocolVersions[len(ProtocolVersions)-1], appVer: version, dispatch: dispatch}
	br := bufio.NewReaderSize(r, 256*1024)
	bw := bufio.NewWriterSize(w, 256*1024)

	for {
		payload, framed, err := readRPCMessage(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var req rpcRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = writeRPCMessage(bw, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			}, framed)
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		resp := s.handle(context.Background(), req)
		if err := writeRPCMessage(bw, resp, framed); err != nil {
			return err
		}
	}
}

func readRPCMessage(br *bufio.Reader) (payload []byte, framed bool, err error) {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && strings.TrimSpace(line) != "" {
				return []byte(strings.TrimSpace(line)), false, nil
			}
			return nil, false, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			val := strings.TrimSpace(trimmed[len("content-length:"):])
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n < 0 || n > 16*1024*1024 {
				return nil, true, fmt.Errorf("invalid Content-Length: %q", val)
			}
			for {
				h, hErr := br.ReadString('\n')
				if hErr != nil {
					return nil, true, hErr
				}
				if strings.TrimSpace(h) == "" {
					break
				}
			}
			body := make([]byte, n)
			if _, err := io.ReadFull(br, body); err != nil {
				return nil, true, err
			}
			return body, true, nil
		}
		return []byte(trimmed), false, nil
	}
}

func writeRPCMessage(bw *bufio.Writer, resp rpcResponse, framed bool) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	if framed {
		if _, err := fmt.Fprintf(bw, "Content-Length: %d\r\n\r\n", len(raw)); err != nil {
			return err
		}
		if _, err := bw.Write(raw); err != nil {
			return err
		}
	} else {
		if _, err := bw.Write(raw); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// negotiate picks the protocol version: the client's when supported, otherwise the newest.
func negotiate(requested string) string {
	if slices.Contains(ProtocolVersions, requested) {
		return requested
	}
	return ProtocolVersions[0]
}

func (s *session) handle(ctx context.Context, req rpcRequest) rpcResponse {
	ok := func(result any) rpcResponse { return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result} }
	fail := func(code int, msg string) rpcResponse {
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: msg}}
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		s.version = negotiate(p.ProtocolVersion)
		return ok(map[string]any{
			"protocolVersion": s.version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "snipglyph", "title": "SnipGlyph", "version": s.appVer},
			"instructions":    Instructions,
		})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		tools := make([]map[string]any, 0, len(builtInTools))
		for _, t := range builtInTools {
			tools = append(tools, t.wire(s.version))
		}
		return ok(map[string]any{"tools": tools})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			return fail(-32602, "invalid tools/call params")
		}
		tool, found := LookupTool(p.Name)
		if !found {
			return fail(-32602, fmt.Sprintf("unknown tool: %s", p.Name))
		}
		// Bad arguments are reported as a tool error so the model can correct its call.
		if err := tool.ValidateArgs(p.Arguments); err != nil {
			return ok(errorResult(err))
		}
		if s.dispatch == nil {
			return fail(-32603, "tool dispatcher unavailable")
		}
		tr, err := s.dispatch(ctx, p.Name, p.Arguments)
		if err != nil {
			return ok(errorResult(err))
		}
		return ok(s.callResult(tr))
	default:
		return fail(-32601, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func errorResult(err error) map[string]any {
	return map[string]any{
		"isError": true,
		"content": []map[string]any{{"type": "text", "text": err.Error()}},
	}
}

// callResult renders a tool result for the session's protocol version. Structured results
// are also sent as JSON text, which is what clients before 2025-06-18 show the model.
func (s *session) callResult(tr ToolResult) map[string]any {
	var content []map[string]any
	text := tr.Text
	if len(tr.Structured) > 0 && text == "" {
		text = string(tr.Structured)
	}
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	if tr.ImageBase64 != "" {
		mime := tr.ImageMIME
		if mime == "" {
			mime = "image/png"
		}
		content = append(content, map[string]any{"type": "image", "data": tr.ImageBase64, "mimeType": mime})
	}
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": "ok"})
	}
	res := map[string]any{"content": content}
	if len(tr.Structured) > 0 && s.version >= "2025-06-18" {
		res["structuredContent"] = tr.Structured
	}
	return res
}
