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
	"strconv"
	"strings"
)

const ProtocolVersion = "2024-11-05"

type ToolResult struct {
	Text        string `json:"text,omitempty"`
	ImageBase64 string `json:"image_base64,omitempty"`
	ImageMIME   string `json:"image_mime,omitempty"`
}

type ToolDispatcher func(ctx context.Context, name string, args json.RawMessage) (ToolResult, error)

type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func BuiltInTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "capture_region",
			Description: "Capture a screen region (or full virtual screen when width/height omitted) to PNG and optional base64.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":              map[string]any{"type": "integer", "description": "Left screen pixel"},
					"y":              map[string]any{"type": "integer", "description": "Top screen pixel"},
					"width":          map[string]any{"type": "integer", "description": "Region width in pixels"},
					"height":         map[string]any{"type": "integer", "description": "Region height in pixels"},
					"include_base64": map[string]any{"type": "boolean", "description": "Include inline base64 PNG image content"},
				},
			},
		},
		{
			Name:        "capture_window",
			Description: "Capture the monitor under the active cursor to PNG and optional base64.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"include_base64": map[string]any{"type": "boolean", "description": "Include inline base64 PNG image content"},
				},
			},
		},
		{
			Name:        "ocr_image",
			Description: "Run SnipGlyph offline OneOCR on a local image file or a screen region and return extracted text and lines.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string", "description": "Path to a local image file; if empty, captures screen region"},
					"x":         map[string]any{"type": "integer"},
					"y":         map[string]any{"type": "integer"},
					"width":     map[string]any{"type": "integer"},
					"height":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "clipboard_search",
			Description: "Search SnipGlyph FTS5 clipboard history (matches copied text, screenshot OCR text, and user notes).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search keyword (empty returns most recent items)"},
					"limit": map[string]any{"type": "integer", "description": "Maximum results (1..50, default 15)"},
				},
			},
		},
		{
			Name:        "pin_content",
			Description: "Pin text/Markdown, a LaTeX formula, or an image file as a floating desktop window.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":      map[string]any{"type": "string", "enum": []string{"text", "formula", "image", "file"}},
					"text":      map[string]any{"type": "string", "description": "Plain text or LaTeX source"},
					"html":      map[string]any{"type": "string", "description": "Optional HTML body for rich text pins"},
					"file_path": map[string]any{"type": "string", "description": "Local file path when kind is image or file"},
				},
				"required": []string{"kind"},
			},
		},
		{
			Name:        "search_files",
			Description: "Query SnipGlyph instant local file search (NTFS MFT/USN index when online, or fallback folders).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Filename or path search query"},
					"limit": map[string]any{"type": "integer", "description": "Maximum results (1..100, default 25)"},
				},
				"required": []string{"query"},
			},
		},
	}
}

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

func RunStdio(r io.Reader, w io.Writer, version string, dispatch ToolDispatcher) error {
	if version == "" {
		version = "dev"
	}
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
		resp := handleRequest(context.Background(), req, version, dispatch)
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

func handleRequest(ctx context.Context, req rpcRequest, version string, dispatch ToolDispatcher) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "snipglyph",
					"version": version,
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": BuiltInTools(),
			},
		}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid tools/call params"}}
		}
		if dispatch == nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: "tool dispatcher unavailable"}}
		}
		tr, err := dispatch(ctx, p.Name, p.Arguments)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		var content []map[string]any
		if tr.Text != "" {
			content = append(content, map[string]any{"type": "text", "text": tr.Text})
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
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": content,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}
