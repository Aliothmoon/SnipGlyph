//go:build windows

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // clipboard history keeps animated GIFs as GIF bytes
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	xdraw "golang.org/x/image/draw"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/mcpserver"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/recog"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/script"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winclip"
)

const (
	// mcpDefaultMaxEdge suits vision models: larger images are downscaled by the client anyway.
	mcpDefaultMaxEdge = 1568
	// mcpMaxInlineBytes keeps an inline image well inside the 8 MiB pipe reply.
	mcpMaxInlineBytes = 3 << 20
	mcpTempMaxAge     = 24 * time.Hour
)

// errMCPStarting: the pipe opens before file search and the other services exist.
var errMCPStarting = errors.New("SnipGlyph is still starting, try again in a moment")

func (a *App) handleMCPRequest(req script.IPCRequest) script.IPCResponse {
	if a.ready != nil {
		select {
		case <-a.ready:
		case <-time.After(20 * time.Second):
			return script.IPCResponse{Error: errMCPStarting.Error()}
		}
	}
	tool, ok := mcpserver.LookupTool(req.MCPTool)
	if !ok {
		return script.IPCResponse{Error: fmt.Sprintf("unknown MCP tool %q", req.MCPTool)}
	}
	settings := a.configSnapshot().Suite.MCP
	if !settings.Enabled {
		return script.IPCResponse{Error: "The SnipGlyph MCP server is turned off. The user can turn it on in SnipGlyph Settings › AI & Migration › Local MCP Server."}
	}
	if tool.Permission != mcpserver.PermScreen || mcpReadsScreen(tool.Name, req.MCPArgs) {
		if err := mcpPermit(settings, tool.Permission); err != nil {
			return script.IPCResponse{Error: err.Error()}
		}
	}
	a.mcpCalls.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), mcpTimeout(tool.Name))
	defer cancel()

	res, err := a.dispatchMCPTool(ctx, tool.Name, req.MCPArgs)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%s timed out after %s", tool.Name, mcpTimeout(tool.Name))
		}
		return script.IPCResponse{Error: err.Error()}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return script.IPCResponse{Error: err.Error()}
	}
	return script.IPCResponse{OK: true, Output: string(raw)}
}

// mcpTimeout bounds one call. Translation waits on online engines and content: file
// searches read files.
func mcpTimeout(tool string) time.Duration {
	switch tool {
	case "translate_text", "search_files":
		return 90 * time.Second
	}
	return 20 * time.Second
}

// mcpReadsScreen reports whether a screen tool call reads the screen: ocr_image and
// scan_barcode given a file_path read only that file.
func mcpReadsScreen(tool string, raw json.RawMessage) bool {
	if tool != "ocr_image" && tool != "scan_barcode" {
		return true
	}
	var p struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(raw, &p)
	return strings.TrimSpace(p.FilePath) == ""
}

func mcpPermit(s config.MCPSettings, p mcpserver.Permission) error {
	allowed, what := true, ""
	switch p {
	case mcpserver.PermScreen:
		allowed, what = s.AllowScreen, "screen access"
	case mcpserver.PermClipboard:
		allowed, what = s.AllowClipboard, "clipboard history"
	case mcpserver.PermFiles:
		allowed, what = s.AllowFiles, "file search"
	case mcpserver.PermTranslate:
		allowed, what = s.AllowTranslate, "translation"
	case mcpserver.PermPin:
		allowed, what = s.AllowPin, "pinning"
	}
	if !allowed {
		return fmt.Errorf("the user turned off %s for MCP clients in SnipGlyph Settings", what)
	}
	return nil
}

func (a *App) dispatchMCPTool(ctx context.Context, name string, raw json.RawMessage) (mcpserver.ToolResult, error) {
	switch name {
	case "get_screen_info":
		return mcpScreenInfo()
	case "capture_screen":
		return a.mcpCaptureScreen(raw)
	case "ocr_image":
		return a.mcpOCRImage(ctx, raw)
	case "scan_barcode":
		return a.mcpScanBarcode(ctx, raw)
	case "clipboard_search":
		return a.mcpClipboardSearch(ctx, raw)
	case "clipboard_get":
		return a.mcpClipboardGet(ctx, raw)
	case "search_files":
		return a.mcpSearchFiles(ctx, raw)
	case "translate_text":
		return a.mcpTranslate(ctx, raw)
	case "translation_history_search":
		return a.mcpTranslationHistory(ctx, raw)
	case "pin_content":
		return a.mcpPin(raw)
	}
	return mcpserver.ToolResult{}, fmt.Errorf("unknown MCP tool %q", name)
}

func mcpScreenInfo() (mcpserver.ToolResult, error) {
	mons := capture.ListMonitors()
	pt := host.CursorPos()
	out := mcpserver.ScreenInfoResult{
		VirtualScreen: mcpRect(capture.VirtualScreen()),
		Monitors:      make([]mcpserver.Monitor, 0, len(mons)),
		Cursor:        mcpserver.Point{X: pt.X, Y: pt.Y},
		CursorMonitor: capture.MonitorIndexAt(mons, pt.X, pt.Y),
	}
	for i, m := range mons {
		out.Monitors = append(out.Monitors, mcpserver.Monitor{
			Index:    i,
			Primary:  m.Primary,
			Bounds:   mcpRect(m.Bounds),
			WorkArea: mcpRect(m.WorkArea),
			DPI:      m.DPI,
			Scale:    math.Round(float64(m.DPI)/96*100) / 100,
		})
	}
	if w, ok := capture.ForegroundWindow(); ok {
		out.ActiveWindow = &mcpserver.WindowInfo{Title: w.Title, Process: w.Process, Bounds: mcpRect(w.Bounds)}
	}
	return mcpserver.StructuredResult(out)
}

// mcpScreenRect resolves a screen target to an area of the virtual screen.
func mcpScreenRect(t mcpserver.ScreenTarget) (capture.Rect, error) {
	vs := capture.VirtualScreen()
	var r capture.Rect
	switch t.ResolvedTarget() {
	case mcpserver.TargetRegion:
		if t.Width <= 0 || t.Height <= 0 {
			return r, errors.New("target=region needs width and height")
		}
		r = capture.Rect{Left: t.X, Top: t.Y, Right: t.X + t.Width, Bottom: t.Y + t.Height}
	case mcpserver.TargetVirtualScreen:
		r = vs
	case mcpserver.TargetActiveWindow:
		w, ok := capture.ForegroundWindow()
		if !ok {
			return r, errors.New("there is no foreground window")
		}
		r = w.Bounds
	case mcpserver.TargetWindowUnderCursor:
		pt := host.CursorPos()
		w, ok := capture.WindowAt(pt.X, pt.Y)
		if !ok {
			return r, errors.New("there is no window under the mouse cursor")
		}
		r = w.Bounds
	default:
		mons := capture.ListMonitors()
		if len(mons) == 0 {
			r = vs
			break
		}
		idx := 0
		if t.Monitor != nil {
			idx = *t.Monitor
			if idx >= len(mons) {
				return r, fmt.Errorf("monitor %d does not exist; there are %d monitors (see get_screen_info)", idx, len(mons))
			}
		} else {
			pt := host.CursorPos()
			idx = max(0, capture.MonitorIndexAt(mons, pt.X, pt.Y))
		}
		r = mons[idx].Bounds
	}
	r = r.Intersect(vs)
	if r.Empty() {
		return r, errors.New("the area is empty or outside the screen")
	}
	return r, nil
}

// mcpGrab captures a screen area. Screen grabs and OCR run one at a time.
func (a *App) mcpGrab(r capture.Rect) (*image.NRGBA, error) {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	img, _, err := capture.DirectGrab(r, false)
	if err == nil && img == nil {
		err = errors.New("no image")
	}
	if err != nil {
		return nil, fmt.Errorf("screen capture failed: %w", err)
	}
	return img, nil
}

func (a *App) mcpCaptureScreen(raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.CaptureScreenArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	r, err := mcpScreenRect(args.ScreenTarget)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	img, err := a.mcpGrab(r)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	pngBytes, err := save.Encode(img, save.FormatPNG, save.EncodeOptions{})
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	path, err := writeMCPTemp("capture", ".png", pngBytes)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	out := mcpserver.CaptureScreenResult{FilePath: path, Region: mcpRect(r)}
	var inline mcpInline
	if args.IncludeImage == nil || *args.IncludeImage {
		if inline, err = mcpInlineImage(img, args.MaxEdge); err != nil {
			return mcpserver.ToolResult{}, err
		}
		out.ImageWidth, out.ImageHeight, out.Scale = inline.width, inline.height, inline.scale
	}
	res, err := mcpserver.StructuredResult(out)
	res.ImageBase64, res.ImageMIME = inline.data, inline.mime
	return res, err
}

// mcpSourceImage loads filePath, or captures the screen target when it is empty. region is
// set for screen captures.
func (a *App) mcpSourceImage(ctx context.Context, filePath string, t mcpserver.ScreenTarget) (img *image.NRGBA, region *capture.Rect, err error) {
	if p := strings.TrimSpace(filePath); p != "" {
		if _, err := os.Stat(p); err != nil {
			return nil, nil, fmt.Errorf("cannot read %q: %w", p, err)
		}
		dec, err := imgcodec.DecodeFile(ctx, p, imgcodec.DecodeOptions{})
		if err == nil && dec == nil {
			err = errors.New("no image")
		}
		if err != nil {
			return nil, nil, fmt.Errorf("decode image %q: %w", p, err)
		}
		return dec.ToNRGBA(), nil, nil
	}
	r, err := mcpScreenRect(t)
	if err != nil {
		return nil, nil, err
	}
	if img, err = a.mcpGrab(r); err != nil {
		return nil, nil, err
	}
	return img, &r, nil
}

func (a *App) mcpOCRImage(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.OCRImageArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.ocr == nil {
		return mcpserver.ToolResult{}, errors.New("offline OCR is unavailable")
	}
	img, region, err := a.mcpSourceImage(ctx, args.FilePath, args.ScreenTarget)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	a.mcpMu.Lock()
	res, err := a.ocr.Recognize(ctx, ocr.FromImage(img))
	a.mcpMu.Unlock()
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	text, _ := recog.FormatOCR(res, recog.FormatOptions{ParaMode: recog.ParaSmart, FilterWatermarks: true})
	out := mcpserver.OCRImageResult{Text: text}
	var dx, dy int
	if region != nil {
		rr := mcpRect(*region)
		out.Region = &rr
		dx, dy = region.Left, region.Top
	}
	if args.IncludeBoxes {
		out.Lines = make([]mcpserver.OCRLine, 0, len(res.Lines))
		for _, ln := range res.Lines {
			pts := make([][2]float32, 0, 4)
			for _, p := range ln.Box {
				pts = append(pts, [2]float32{p.X, p.Y})
			}
			out.Lines = append(out.Lines, mcpserver.OCRLine{
				Text:       ln.Text,
				Box:        boundsOf(pts, dx, dy),
				Confidence: math.Round(float64(ln.Confidence())*1000) / 1000,
			})
		}
	}
	return mcpserver.StructuredResult(out)
}

func (a *App) mcpScanBarcode(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.ScanBarcodeArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if !native.Available() {
		return mcpserver.ToolResult{}, errors.New("barcode scanning is not available in this build of SnipGlyph")
	}
	img, region, err := a.mcpSourceImage(ctx, args.FilePath, args.ScreenTarget)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	a.mcpMu.Lock()
	hits, err := native.DecodeBarcodesBGRA(capture.NRGBAToBGRA(img), img.Bounds().Dx(), img.Bounds().Dy(), false)
	a.mcpMu.Unlock()
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	out := mcpserver.ScanBarcodeResult{Codes: make([]mcpserver.Barcode, 0, len(hits))}
	var dx, dy int
	if region != nil {
		rr := mcpRect(*region)
		out.Region = &rr
		dx, dy = region.Left, region.Top
	}
	for _, h := range hits {
		out.Codes = append(out.Codes, mcpserver.Barcode{Format: h.Format, Text: h.Text, Box: boundsOf(h.Points, dx, dy)})
	}
	return mcpserver.StructuredResult(out)
}

func (a *App) mcpClipboardSearch(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.ClipboardSearchArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.clip == nil {
		return mcpserver.ToolResult{}, errors.New("clipboard history is unavailable")
	}
	limit := args.Limit
	if limit == 0 {
		limit = 15
	}
	filter := cliphist.Filter{
		Kind:     cliphist.Kind(args.Kind),
		LinkOnly: args.LinkOnly,
		Source:   args.Source,
		AllTabs:  args.AllTabs,
		Offset:   args.Offset,
	}
	items, err := a.clip.ListFiltered(ctx, cliphist.DefaultTab, strings.TrimSpace(args.Query), filter, limit+1)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	out := mcpserver.ClipboardSearchResult{Items: make([]mcpserver.ClipboardEntry, 0, min(len(items), limit))}
	if len(items) > limit {
		items, out.HasMore = items[:limit], true
	}
	for _, it := range items {
		out.Items = append(out.Items, mcpserver.ClipboardEntry{
			ID:        it.ID,
			Kind:      string(it.Kind),
			Preview:   it.Preview,
			Note:      it.Note,
			Source:    it.Source,
			UsedAt:    it.Used.Format(time.RFC3339),
			Pinned:    it.Pinned,
			Width:     it.Width,
			Height:    it.Height,
			FileCount: it.Count,
		})
	}
	return mcpserver.StructuredResult(out)
}

func (a *App) mcpClipboardGet(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.ClipboardGetArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.clip == nil {
		return mcpserver.ToolResult{}, errors.New("clipboard history is unavailable")
	}
	it, err := a.clip.Get(ctx, args.ID)
	if errors.Is(err, cliphist.ErrNotFound) {
		return mcpserver.ToolResult{}, fmt.Errorf("there is no clipboard item with id %d", args.ID)
	}
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	maxChars := args.MaxChars
	if maxChars == 0 {
		maxChars = 20000
	}
	out := mcpserver.ClipboardItem{
		ID:     it.ID,
		Kind:   string(it.Kind),
		Source: it.Source,
		UsedAt: it.Used.Format(time.RFC3339),
		Pinned: it.Pinned,
		Width:  it.Width,
		Height: it.Height,
	}
	if it.Kind == cliphist.Files {
		for _, p := range strings.Split(it.Text, "\n") {
			if p = strings.TrimSpace(p); p != "" {
				out.Files = append(out.Files, p)
			}
		}
	} else {
		runes := []rune(it.Text)
		start := min(args.Offset, len(runes))
		end := min(start+maxChars, len(runes))
		out.Text, out.TotalChars = string(runes[start:end]), len(runes)
		if end < len(runes) {
			out.NextOffset = end
		}
	}
	if args.IncludeHTML && len(it.HTML) > 0 {
		html := []rune(winclip.HTMLFragment(string(it.HTML)))
		out.HTML = string(html[:min(len(html), maxChars)])
	}
	var inline mcpInline
	if it.Kind == cliphist.Image && len(it.PNG) > 0 {
		ext := ".png"
		if bytes.HasPrefix(it.PNG, []byte("GIF8")) {
			ext = ".gif"
		}
		if out.ImagePath, err = writeMCPTemp("clip", ext, it.PNG); err != nil {
			return mcpserver.ToolResult{}, err
		}
		if args.IncludeImage == nil || *args.IncludeImage {
			img, _, err := image.Decode(bytes.NewReader(it.PNG))
			if err != nil {
				return mcpserver.ToolResult{}, fmt.Errorf("decode clipboard image: %w", err)
			}
			if inline, err = mcpInlineImage(img, 0); err != nil {
				return mcpserver.ToolResult{}, err
			}
		}
	}
	res, err := mcpserver.StructuredResult(out)
	res.ImageBase64, res.ImageMIME = inline.data, inline.mime
	return res, err
}

func (a *App) mcpSearchFiles(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.SearchFilesArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.fileSearch == nil {
		return mcpserver.ToolResult{}, errors.New("file search is unavailable")
	}
	limit := args.Limit
	if limit == 0 {
		limit = 25
	}
	req := filesearch.SearchReq{
		Query:     strings.TrimSpace(args.Query),
		Limit:     uint32(limit),
		Offset:    uint32(args.Offset),
		SortField: filesearch.SortRelevance,
		SortAsc:   true,
	}
	switch args.Sort {
	case "name":
		req.SortField = filesearch.SortName
	case "path":
		req.SortField = filesearch.SortPath
	case "size":
		req.SortField, req.SortAsc = filesearch.SortSize, false
	case "modified":
		req.SortField, req.SortAsc = filesearch.SortMtime, false
	}
	if args.Order != "" {
		req.SortAsc = args.Order == "asc"
	}
	res, err := a.fileSearch.Search(ctx, req)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	out := mcpserver.SearchFilesResult{
		Total:      int(res.TotalHits),
		IndexState: syncStateName(res.SyncState),
		Fallback:   res.UsingFallback,
		Results:    make([]mcpserver.FileHit, 0, len(res.Items)),
	}
	for _, h := range res.Items {
		hit := mcpserver.FileHit{Path: h.FullPath(), IsDir: h.IsDir()}
		if !hit.IsDir {
			hit.Size = h.Size
		}
		if h.Mtime > 0 {
			hit.Modified = time.Unix(int64(h.Mtime), 0).Format(time.RFC3339)
		}
		out.Results = append(out.Results, hit)
	}
	return mcpserver.StructuredResult(out)
}

func syncStateName(s filesearch.SyncState) string {
	switch s {
	case filesearch.SyncBuilding:
		return "building"
	case filesearch.SyncCatchingUp:
		return "catching_up"
	case filesearch.SyncDegraded:
		return "degraded"
	}
	return "in_sync"
}

func (a *App) mcpTranslate(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.TranslateTextArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	text := strings.TrimSpace(args.Text)
	if text == "" {
		return mcpserver.ToolResult{}, errors.New("text is empty")
	}
	type pick struct {
		eng    translate.Engine
		id     string
		ids    []string
		target string
	}
	// The engines belong to the UI thread.
	p, err := onUIWithin(5*time.Second, func() (p pick) {
		p.ids = append([]string(nil), a.engineIDs...)
		p.target = a.cfg.Translate.TargetLang
		idx := a.defaultEngine
		if want := strings.TrimSpace(args.Engine); want != "" {
			idx = -1
			for i, id := range a.engineIDs {
				if i < len(a.engines) && (strings.EqualFold(id, want) || strings.EqualFold(a.engines[i].Name(), want)) {
					idx = i
					break
				}
			}
		}
		if idx >= 0 && idx < len(a.engines) && idx < len(a.engineIDs) {
			p.eng, p.id = a.engines[idx], a.engineIDs[idx]
		}
		return p
	})
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if p.eng == nil {
		if len(p.ids) == 0 {
			return mcpserver.ToolResult{}, errors.New("no translation engine is set up in SnipGlyph")
		}
		return mcpserver.ToolResult{}, fmt.Errorf("engine %q is not set up in SnipGlyph; available: %s", args.Engine, strings.Join(p.ids, ", "))
	}
	to := translate.Lang(strings.TrimSpace(args.TargetLang))
	if to == "" {
		_, to = translate.Direction(text, translate.Lang(p.target))
	}
	res, err := p.eng.Translate(ctx, translate.Request{Text: text, From: translate.Auto, To: to}, nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return mcpserver.ToolResult{}, err
		}
		return mcpserver.ToolResult{}, fmt.Errorf("%s: %w", p.eng.Name(), err)
	}
	src := res.From
	if src == "" {
		src = translate.Auto
	}
	return mcpserver.StructuredResult(mcpserver.TranslateTextResult{
		Text:       res.Text,
		SourceLang: string(src),
		TargetLang: string(to),
		Engine:     p.id,
	})
}

func (a *App) mcpTranslationHistory(ctx context.Context, raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.TranslationHistoryArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.hist == nil {
		return mcpserver.ToolResult{}, errors.New("translation history is unavailable")
	}
	limit := args.Limit
	if limit == 0 {
		limit = 15
	}
	entries, err := a.hist.Search(ctx, strings.TrimSpace(args.Query), limit)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	out := mcpserver.TranslationHistoryResult{Entries: make([]mcpserver.TranslationEntry, 0, len(entries))}
	for _, e := range entries {
		out.Entries = append(out.Entries, mcpserver.TranslationEntry{
			ID:          e.ID,
			Time:        e.Time.Format(time.RFC3339),
			Kind:        string(e.Kind),
			Source:      e.Source,
			Translation: e.Translation,
			Engine:      e.Engine,
		})
	}
	return mcpserver.StructuredResult(out)
}

func (a *App) mcpPin(raw json.RawMessage) (mcpserver.ToolResult, error) {
	args, err := mcpserver.DecodeArgs[mcpserver.PinContentArgs](raw)
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	if a.pinMgr == nil {
		return mcpserver.ToolResult{}, errors.New("pinning is unavailable")
	}
	path := strings.TrimSpace(args.FilePath)
	switch args.Kind {
	case "text":
		if strings.TrimSpace(args.Text) == "" && strings.TrimSpace(args.HTML) == "" {
			return mcpserver.ToolResult{}, errors.New("kind=text needs text or html")
		}
	case "formula":
		if strings.TrimSpace(args.Text) == "" {
			return mcpserver.ToolResult{}, errors.New("kind=formula needs the LaTeX source in text")
		}
	default:
		if path == "" {
			return mcpserver.ToolResult{}, fmt.Errorf("kind=%s needs file_path", args.Kind)
		}
		if _, err := os.Stat(path); err != nil {
			return mcpserver.ToolResult{}, fmt.Errorf("cannot read %q: %w", path, err)
		}
	}
	pinErr, err := onUIWithin(15*time.Second, func() error {
		switch args.Kind {
		case "text":
			return a.pinMgr.PinText(args.Text, args.HTML)
		case "formula":
			return a.pinMgr.PinFormula(args.Text)
		}
		return a.pinMgr.PinPathsAuto([]string{path})
	})
	if err == nil {
		err = pinErr
	}
	if err != nil {
		return mcpserver.ToolResult{}, err
	}
	return mcpserver.StructuredResult(mcpserver.PinContentResult{Pinned: true})
}

func mcpRect(r capture.Rect) mcpserver.Rect {
	return mcpserver.Rect{X: r.Left, Y: r.Top, Width: r.Dx(), Height: r.Dy()}
}

// boundsOf is the axis-aligned box around pts, moved by (dx, dy).
func boundsOf(pts [][2]float32, dx, dy int) mcpserver.Rect {
	if len(pts) == 0 {
		return mcpserver.Rect{X: dx, Y: dy}
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, p := range pts {
		x, y := float64(p[0]), float64(p[1])
		minX, minY = math.Min(minX, x), math.Min(minY, y)
		maxX, maxY = math.Max(maxX, x), math.Max(maxY, y)
	}
	x0, y0 := int(math.Floor(minX)), int(math.Floor(minY))
	return mcpserver.Rect{
		X:      x0 + dx,
		Y:      y0 + dy,
		Width:  int(math.Ceil(maxX)) - x0,
		Height: int(math.Ceil(maxY)) - y0,
	}
}

type mcpInline struct {
	data, mime    string
	width, height int
	scale         float64
}

// mcpInlineImage downscales img so its longest edge is at most maxEdge (0 = default) and
// encodes it for an MCP image block: PNG, or JPEG when the PNG would be too large.
func mcpInlineImage(img image.Image, maxEdge int) (mcpInline, error) {
	if maxEdge <= 0 {
		maxEdge = mcpDefaultMaxEdge
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return mcpInline{}, errors.New("empty image")
	}
	scale := 1.0
	if long := max(w, h); long > maxEdge {
		scale = float64(maxEdge) / float64(long)
		dst := image.NewNRGBA(image.Rect(0, 0, max(1, int(math.Round(float64(w)*scale))), max(1, int(math.Round(float64(h)*scale)))))
		xdraw.CatmullRom.Scale(dst, dst.Rect, img, b, xdraw.Src, nil)
		img = dst
	}
	out := mcpInline{width: img.Bounds().Dx(), height: img.Bounds().Dy(), scale: math.Round(scale*10000) / 10000}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return mcpInline{}, err
	}
	out.mime = "image/png"
	if buf.Len() > mcpMaxInlineBytes {
		// JPEG has no alpha: flatten onto white first.
		flat := image.NewRGBA(img.Bounds())
		draw.Draw(flat, flat.Rect, image.White, image.Point{}, draw.Src)
		draw.Draw(flat, flat.Rect, img, img.Bounds().Min, draw.Over)
		buf.Reset()
		if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: 85}); err != nil {
			return mcpInline{}, err
		}
		out.mime = "image/jpeg"
	}
	out.data = base64.StdEncoding.EncodeToString(buf.Bytes())
	return out, nil
}

// writeMCPTemp saves data to the MCP temp folder, first removing files older than a day.
func writeMCPTemp(prefix, ext string, data []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "SnipGlyphMCP")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		cutoff := time.Now().Add(-mcpTempMaxAge)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && !e.IsDir() && info.ModTime().Before(cutoff) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	dst := filepath.Join(dir, fmt.Sprintf("%s_%d%s", prefix, time.Now().UnixNano(), ext))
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
