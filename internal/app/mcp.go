//go:build windows

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/mcpserver"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/script"
	"SnipGlyph/internal/ui"
)

func (a *App) handleMCPRequest(req script.IPCRequest) script.IPCResponse {
	if !a.configSnapshot().Suite.MCP.Enabled {
		return script.IPCResponse{OK: false, Error: "local MCP server is disabled in SnipGlyph Settings"}
	}
	a.mcpCalls.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()

	res, err := a.dispatchMCPTool(ctx, req.MCPTool, req.MCPArgs)
	if err != nil {
		return script.IPCResponse{OK: false, Error: err.Error()}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return script.IPCResponse{OK: false, Error: err.Error()}
	}
	return script.IPCResponse{OK: true, Output: string(raw)}
}

func (a *App) dispatchMCPTool(ctx context.Context, name string, rawArgs json.RawMessage) (mcpserver.ToolResult, error) {
	switch name {
	case "capture_region":
		var args struct {
			X             int  `json:"x"`
			Y             int  `json:"y"`
			Width         int  `json:"width"`
			Height        int  `json:"height"`
			IncludeBase64 bool `json:"include_base64"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		vs := capture.VirtualScreen()
		rect := vs
		if args.Width > 0 && args.Height > 0 {
			rect = capture.Rect{Left: args.X, Top: args.Y, Right: args.X + args.Width, Bottom: args.Y + args.Height}.Intersect(vs)
		}
		if rect.Empty() {
			return mcpserver.ToolResult{}, fmt.Errorf("capture region is empty or outside virtual screen")
		}
		img, _, err := capture.DirectGrab(rect, false)
		if err != nil || img == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("screen capture failed: %v", err)
		}
		pngBytes, err := save.Encode(img, save.FormatPNG, save.EncodeOptions{})
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		outPath, err := writeMCPTempPNG("capture", pngBytes)
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		meta, _ := json.Marshal(map[string]any{
			"file_path": outPath,
			"width":     img.Bounds().Dx(),
			"height":    img.Bounds().Dy(),
		})
		res := mcpserver.ToolResult{Text: string(meta)}
		if args.IncludeBase64 && len(pngBytes) <= 4*1024*1024 {
			res.ImageBase64 = base64.StdEncoding.EncodeToString(pngBytes)
			res.ImageMIME = "image/png"
		}
		return res, nil

	case "capture_window":
		var args struct {
			IncludeBase64 bool `json:"include_base64"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		mon := capture.MonitorUnderCursorRect()
		img, _, err := capture.DirectGrab(mon, false)
		if err != nil || img == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("window capture failed: %v", err)
		}
		pngBytes, err := save.Encode(img, save.FormatPNG, save.EncodeOptions{})
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		outPath, err := writeMCPTempPNG("window", pngBytes)
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		meta, _ := json.Marshal(map[string]any{
			"file_path": outPath,
			"width":     img.Bounds().Dx(),
			"height":    img.Bounds().Dy(),
		})
		res := mcpserver.ToolResult{Text: string(meta)}
		if args.IncludeBase64 && len(pngBytes) <= 4*1024*1024 {
			res.ImageBase64 = base64.StdEncoding.EncodeToString(pngBytes)
			res.ImageMIME = "image/png"
		}
		return res, nil

	case "ocr_image":
		var args struct {
			FilePath string `json:"file_path"`
			X        int    `json:"x"`
			Y        int    `json:"y"`
			Width    int    `json:"width"`
			Height   int    `json:"height"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if a.ocr == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("offline OneOCR client unavailable")
		}
		var img *image.NRGBA
		if strings.TrimSpace(args.FilePath) != "" {
			dec, err := imgcodec.DecodeFile(ctx, args.FilePath, imgcodec.DecodeOptions{})
			if err != nil || dec == nil {
				return mcpserver.ToolResult{}, fmt.Errorf("decode image %q: %v", args.FilePath, err)
			}
			img = dec.ToNRGBA()
		} else {
			rect := capture.MonitorUnderCursorRect()
			if args.Width > 0 && args.Height > 0 {
				rect = capture.Rect{Left: args.X, Top: args.Y, Right: args.X + args.Width, Bottom: args.Y + args.Height}.Intersect(capture.VirtualScreen())
			}
			var err error
			img, _, err = capture.DirectGrab(rect, false)
			if err != nil || img == nil {
				return mcpserver.ToolResult{}, fmt.Errorf("capture for OCR failed: %v", err)
			}
		}
		ocrRes, err := a.ocr.Recognize(ctx, ocr.FromImage(img))
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		lines := make([]string, 0, len(ocrRes.Lines))
		for _, ln := range ocrRes.Lines {
			lines = append(lines, ln.Text)
		}
		payload, _ := json.Marshal(map[string]any{
			"text":  ocrRes.Text(),
			"lines": lines,
		})
		return mcpserver.ToolResult{Text: string(payload)}, nil

	case "clipboard_search":
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if a.clip == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("clipboard history store unavailable")
		}
		lim := args.Limit
		if lim <= 0 || lim > 50 {
			lim = 15
		}
		items, err := a.clip.List(ctx, 0, strings.TrimSpace(args.Query), lim)
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		type clipEntry struct {
			ID      int64  `json:"id"`
			Kind    string `json:"kind"`
			Preview string `json:"preview"`
			Note    string `json:"note,omitempty"`
			Source  string `json:"source,omitempty"`
		}
		out := make([]clipEntry, 0, len(items))
		for _, it := range items {
			out = append(out, clipEntry{
				ID:      it.ID,
				Kind:    string(it.Kind),
				Preview: it.Preview,
				Note:    it.Note,
				Source:  it.Source,
			})
		}
		raw, _ := json.Marshal(out)
		return mcpserver.ToolResult{Text: string(raw)}, nil

	case "pin_content":
		var args struct {
			Kind     string `json:"kind"`
			Text     string `json:"text"`
			HTML     string `json:"html"`
			FilePath string `json:"file_path"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if a.pinMgr == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("pin manager unavailable")
		}
		pinErr, waitErr := onUIWithin(15*time.Second, func() error {
			switch strings.ToLower(strings.TrimSpace(args.Kind)) {
			case "formula", "latex":
				return a.pinMgr.PinFormula(args.Text)
			case "file", "image":
				if strings.TrimSpace(args.FilePath) != "" {
					return a.pinMgr.PinPathsAuto([]string{args.FilePath})
				}
				return fmt.Errorf("file_path is required for kind=%q", args.Kind)
			default:
				return a.pinMgr.PinText(args.Text, args.HTML)
			}
		})
		if waitErr != nil {
			pinErr = waitErr
		}
		if pinErr != nil {
			return mcpserver.ToolResult{}, pinErr
		}
		return mcpserver.ToolResult{Text: `{"pinned":true}`}, nil

	case "search_files":
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if a.fileSearch == nil {
			return mcpserver.ToolResult{}, fmt.Errorf("file search engine unavailable")
		}
		lim := args.Limit
		if lim <= 0 || lim > 100 {
			lim = 25
		}
		res, err := a.fileSearch.Search(ctx, filesearch.SearchReq{
			Query: strings.TrimSpace(args.Query),
			Limit: uint32(lim),
		})
		if err != nil {
			return mcpserver.ToolResult{}, err
		}
		type fileEntry struct {
			Path  string `json:"path"`
			IsDir bool   `json:"is_dir,omitempty"`
			Size  uint64 `json:"size,omitempty"`
		}
		out := make([]fileEntry, 0, len(res.Items))
		for _, h := range res.Items {
			out = append(out, fileEntry{
				Path:  filepath.Join(h.DirPath, h.Name),
				IsDir: h.Flags&filesearch.FlagIsDir != 0,
				Size:  h.Size,
			})
		}
		raw, _ := json.Marshal(map[string]any{
			"total":   res.TotalHits,
			"results": out,
		})
		return mcpserver.ToolResult{Text: string(raw)}, nil

	default:
		return mcpserver.ToolResult{}, fmt.Errorf("unknown MCP tool %q", name)
	}
}

func writeMCPTempPNG(prefix string, data []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "SnipGlyphMCP")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, fmt.Sprintf("%s_%d.png", prefix, time.Now().UnixNano()))
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

// errUIBusy: the UI thread did not get to a request from another process in time.
var errUIBusy = errors.New("SnipGlyph is busy, try again")

// onUIWithin runs f on the UI thread and waits at most timeout for its result, so a request
// from another process cannot hang on a stuck UI thread. After a timeout f may still run;
// its result is then dropped.
func onUIWithin[T any](timeout time.Duration, f func() T) (T, error) {
	ch := make(chan T, 1)
	ui.Post(func() { ch <- f() })
	select {
	case v := <-ch:
		return v, nil
	case <-time.After(timeout):
		var zero T
		return zero, errUIBusy
	}
}
