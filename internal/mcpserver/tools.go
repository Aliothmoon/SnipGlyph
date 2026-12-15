package mcpserver

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// Permission is the SnipGlyph Settings switch that gates a tool.
type Permission string

const (
	PermScreen    Permission = "screen"
	PermClipboard Permission = "clipboard"
	PermFiles     Permission = "files"
	PermTranslate Permission = "translate"
	PermPin       Permission = "pin"
)

// Tool is one MCP tool: its contract (argument and result types) and how clients may treat it.
type Tool struct {
	Name        string
	Title       string
	Description string
	Permission  Permission
	ReadOnly    bool // does not change the user's environment
	OpenWorld   bool // talks to services outside this machine
	in, out     reflect.Type
}

func def[In, Out any](name, title, desc string, perm Permission, readOnly, openWorld bool) Tool {
	return Tool{
		Name: name, Title: title, Description: desc, Permission: perm,
		ReadOnly: readOnly, OpenWorld: openWorld,
		in: reflect.TypeFor[In](), out: reflect.TypeFor[Out](),
	}
}

// Rect is an area in physical pixels. Screen areas use virtual-screen coordinates, which
// can be negative left of or above the primary monitor.
type Rect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Screen targets accepted by ScreenTarget.Target.
const (
	TargetMonitor           = "monitor"
	TargetVirtualScreen     = "virtual_screen"
	TargetActiveWindow      = "active_window"
	TargetWindowUnderCursor = "window_under_cursor"
	TargetRegion            = "region"
)

// ScreenTarget picks the screen area read by capture_screen, ocr_image and scan_barcode.
type ScreenTarget struct {
	Target  string `json:"target,omitempty" enum:"monitor,virtual_screen,active_window,window_under_cursor,region" desc:"Screen area: monitor (the monitor under the mouse cursor, or the one given by monitor), virtual_screen (all monitors), active_window (the foreground window), window_under_cursor, or region (x/y/width/height). Defaults to region when width and height are given, otherwise monitor."`
	Monitor *int   `json:"monitor,omitempty" min:"0" desc:"Monitor index from get_screen_info, for target=monitor"`
	X       int    `json:"x,omitempty" desc:"Region left edge, virtual-screen pixels (target=region)"`
	Y       int    `json:"y,omitempty" desc:"Region top edge, virtual-screen pixels (target=region)"`
	Width   int    `json:"width,omitempty" min:"1" desc:"Region width in pixels (target=region)"`
	Height  int    `json:"height,omitempty" min:"1" desc:"Region height in pixels (target=region)"`
}

// ResolvedTarget is Target with its default applied.
func (s ScreenTarget) ResolvedTarget() string {
	if s.Target != "" {
		return s.Target
	}
	if s.Width > 0 && s.Height > 0 {
		return TargetRegion
	}
	return TargetMonitor
}

type GetScreenInfoArgs struct{}

type Monitor struct {
	Index    int     `json:"index"`
	Primary  bool    `json:"primary"`
	Bounds   Rect    `json:"bounds"`
	WorkArea Rect    `json:"work_area" desc:"Bounds without the taskbar"`
	DPI      int     `json:"dpi"`
	Scale    float64 `json:"scale" desc:"Display scaling, 1.5 = 150%"`
}

type WindowInfo struct {
	Title   string `json:"title"`
	Process string `json:"process,omitempty" desc:"Executable name"`
	Bounds  Rect   `json:"bounds"`
}

type ScreenInfoResult struct {
	VirtualScreen Rect        `json:"virtual_screen" desc:"Bounding box of all monitors"`
	Monitors      []Monitor   `json:"monitors"`
	Cursor        Point       `json:"cursor"`
	CursorMonitor int         `json:"cursor_monitor" desc:"Index of the monitor under the cursor, -1 if none"`
	ActiveWindow  *WindowInfo `json:"active_window,omitempty" desc:"The foreground window"`
}

type CaptureScreenArgs struct {
	ScreenTarget
	MaxEdge      int   `json:"max_edge,omitempty" min:"256" max:"4096" desc:"Longest edge in pixels of the inline image (default 1568). The saved PNG keeps full resolution."`
	IncludeImage *bool `json:"include_image,omitempty" desc:"Return the image inline (default true); false returns only the file path"`
}

type CaptureScreenResult struct {
	FilePath    string  `json:"file_path" desc:"Full-resolution PNG"`
	Region      Rect    `json:"region" desc:"Captured area in virtual-screen pixels"`
	ImageWidth  int     `json:"image_width,omitempty" desc:"Inline image width"`
	ImageHeight int     `json:"image_height,omitempty" desc:"Inline image height"`
	Scale       float64 `json:"scale,omitempty" desc:"Inline image pixels per screen pixel: screen_x = region.x + image_x / scale"`
}

type OCRImageArgs struct {
	FilePath string `json:"file_path,omitempty" desc:"Local image file to read; when empty, the screen area chosen by target is captured"`
	ScreenTarget
	IncludeBoxes bool `json:"include_boxes,omitempty" desc:"Also return every line with its bounding box and confidence"`
}

type OCRLine struct {
	Text       string  `json:"text"`
	Box        Rect    `json:"box" desc:"Virtual-screen pixels for screen captures, image pixels for files"`
	Confidence float64 `json:"confidence" desc:"Lowest word confidence, 0 to 1"`
}

type OCRImageResult struct {
	Text   string    `json:"text" desc:"Recognized text, lines merged into paragraphs"`
	Region *Rect     `json:"region,omitempty" desc:"Captured area, when the screen was read"`
	Lines  []OCRLine `json:"lines,omitempty"`
}

type ScanBarcodeArgs struct {
	FilePath string `json:"file_path,omitempty" desc:"Local image file to scan; when empty, the screen area chosen by target is captured"`
	ScreenTarget
}

type Barcode struct {
	Format string `json:"format" desc:"Symbology, e.g. QR_CODE, EAN_13"`
	Text   string `json:"text"`
	Box    Rect   `json:"box" desc:"Virtual-screen pixels for screen captures, image pixels for files"`
}

type ScanBarcodeResult struct {
	Codes  []Barcode `json:"codes"`
	Region *Rect     `json:"region,omitempty" desc:"Captured area, when the screen was read"`
}

type ClipboardSearchArgs struct {
	Query    string `json:"query,omitempty" desc:"Full-text search over copied text, text recognized in copied images, and notes; empty lists the most recent items"`
	Kind     string `json:"kind,omitempty" enum:"text,image,files"`
	Source   string `json:"source,omitempty" desc:"Only items copied from this program, e.g. chrome.exe"`
	LinkOnly bool   `json:"link_only,omitempty" desc:"Only text containing http(s) links"`
	AllTabs  bool   `json:"all_tabs,omitempty" desc:"Search every clipboard tab, not only the main history"`
	Limit    int    `json:"limit,omitempty" min:"1" max:"50" desc:"Maximum results (default 15)"`
	Offset   int    `json:"offset,omitempty" min:"0" desc:"Results to skip, for paging"`
}

type ClipboardEntry struct {
	ID        int64  `json:"id" desc:"Pass to clipboard_get for the full content"`
	Kind      string `json:"kind"`
	Preview   string `json:"preview"`
	Note      string `json:"note,omitempty"`
	Source    string `json:"source,omitempty" desc:"Program that copied it"`
	UsedAt    string `json:"used_at" desc:"Last copied, RFC 3339"`
	Pinned    bool   `json:"pinned,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	FileCount int    `json:"file_count,omitempty"`
}

type ClipboardSearchResult struct {
	Items   []ClipboardEntry `json:"items"`
	HasMore bool             `json:"has_more"`
}

type ClipboardGetArgs struct {
	ID           int64 `json:"id" req:"1" min:"1" desc:"Item id from clipboard_search"`
	Offset       int   `json:"offset,omitempty" min:"0" desc:"First character of text to return, for paging long text"`
	MaxChars     int   `json:"max_chars,omitempty" min:"1" max:"200000" desc:"Maximum characters of text and HTML returned (default 20000)"`
	IncludeHTML  bool  `json:"include_html,omitempty" desc:"Also return the copied HTML, when there is any"`
	IncludeImage *bool `json:"include_image,omitempty" desc:"Return image items inline (default true)"`
}

type ClipboardItem struct {
	ID         int64    `json:"id"`
	Kind       string   `json:"kind"`
	Source     string   `json:"source,omitempty"`
	UsedAt     string   `json:"used_at"`
	Pinned     bool     `json:"pinned,omitempty"`
	Text       string   `json:"text,omitempty" desc:"Text items: the text; image items: recognized text"`
	TotalChars int      `json:"total_chars,omitempty"`
	NextOffset int      `json:"next_offset,omitempty" desc:"Set when the text continues; pass as offset to read more"`
	HTML       string   `json:"html,omitempty"`
	Files      []string `json:"files,omitempty"`
	ImagePath  string   `json:"image_path,omitempty" desc:"Image items: the full image saved to a file"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
}

type SearchFilesArgs struct {
	Query  string `json:"query" req:"1" desc:"Everything-style query: space = AND, | = OR, ! = NOT, * and ? wildcards, \"quoted phrases\"; filters ext:pdf;docx, path:, parent:, folder:, file:, size:>10mb, dm:today / dm:7d / dm:>=2026-01-01, regex:, case:, content:text (scans file contents, slow)"`
	Limit  int    `json:"limit,omitempty" min:"1" max:"100" desc:"Maximum results (default 25)"`
	Offset int    `json:"offset,omitempty" min:"0" desc:"Results to skip, for paging"`
	Sort   string `json:"sort,omitempty" enum:"relevance,name,path,size,modified" desc:"Default relevance"`
	Order  string `json:"order,omitempty" enum:"asc,desc" desc:"Default asc for name and path, desc for size and modified"`
}

type FileHit struct {
	Path     string `json:"path"`
	IsDir    bool   `json:"is_dir,omitempty"`
	Size     uint64 `json:"size,omitempty"`
	Modified string `json:"modified,omitempty" desc:"RFC 3339"`
}

type SearchFilesResult struct {
	Total      int       `json:"total"`
	IndexState string    `json:"index_state" desc:"in_sync, building, catching_up or degraded; results can be incomplete unless in_sync"`
	Fallback   bool      `json:"fallback,omitempty" desc:"The NTFS index service is offline, so only the fallback folders were searched"`
	Results    []FileHit `json:"results"`
}

type TranslateTextArgs struct {
	Text       string `json:"text" req:"1"`
	TargetLang string `json:"target_lang,omitempty" desc:"Language tag such as en, zh-Hans, zh-Hant, ja, ko, fr, de, es, ru (default: the target language set in SnipGlyph; Chinese text then goes to English)"`
	Engine     string `json:"engine,omitempty" desc:"Engine configured in SnipGlyph: index, google, baidu, youdao or ai (default: the default engine)"`
}

type TranslateTextResult struct {
	Text       string `json:"text"`
	SourceLang string `json:"source_lang" desc:"Detected source language, or auto"`
	TargetLang string `json:"target_lang"`
	Engine     string `json:"engine"`
}

type TranslationHistoryArgs struct {
	Query string `json:"query,omitempty" desc:"Search source text and translations; empty lists the most recent"`
	Limit int    `json:"limit,omitempty" min:"1" max:"50" desc:"Maximum results (default 15)"`
}

type TranslationEntry struct {
	ID          int64  `json:"id"`
	Time        string `json:"time" desc:"RFC 3339"`
	Kind        string `json:"kind" desc:"How the text was captured: ocr (screenshot OCR), screenshot (screenshot translation), selection or input"`
	Source      string `json:"source"`
	Translation string `json:"translation,omitempty"`
	Engine      string `json:"engine,omitempty"`
}

type TranslationHistoryResult struct {
	Entries []TranslationEntry `json:"entries"`
}

type PinContentArgs struct {
	Kind     string `json:"kind" req:"1" enum:"text,formula,image,file" desc:"text: plain text or Markdown in text; formula: LaTeX in text; image or file: a local file in file_path"`
	Text     string `json:"text,omitempty"`
	HTML     string `json:"html,omitempty" desc:"Optional HTML body for a rich text pin"`
	FilePath string `json:"file_path,omitempty"`
}

type PinContentResult struct {
	Pinned bool `json:"pinned"`
}

var builtInTools = []Tool{
	def[GetScreenInfoArgs, ScreenInfoResult]("get_screen_info", "Screen layout",
		"List the monitors (bounds, work area, DPI scaling), the virtual screen, the mouse cursor position and the foreground window. Call this before using screen coordinates.",
		PermScreen, true, false),
	def[CaptureScreenArgs, CaptureScreenResult]("capture_screen", "Capture screen",
		"Take a screenshot of a monitor, window or region. Returns the image inline (downscaled to max_edge) and saves the full-resolution PNG to file_path.",
		PermScreen, true, false),
	def[OCRImageArgs, OCRImageResult]("ocr_image", "Recognize text",
		"Read text with SnipGlyph's offline OCR from a local image file or from the screen.",
		PermScreen, true, false),
	def[ScanBarcodeArgs, ScanBarcodeResult]("scan_barcode", "Scan QR codes and barcodes",
		"Decode QR codes and barcodes from a local image file or from the screen.",
		PermScreen, true, false),
	def[ClipboardSearchArgs, ClipboardSearchResult]("clipboard_search", "Search clipboard history",
		"Search the user's clipboard history. Returns previews; use clipboard_get for the full content.",
		PermClipboard, true, false),
	def[ClipboardGetArgs, ClipboardItem]("clipboard_get", "Get clipboard item",
		"Get one clipboard history item in full: its text (paged), HTML, file paths or image.",
		PermClipboard, true, false),
	def[SearchFilesArgs, SearchFilesResult]("search_files", "Search files",
		"Find files and folders on local drives by name or path with SnipGlyph's instant NTFS index.",
		PermFiles, true, false),
	def[TranslateTextArgs, TranslateTextResult]("translate_text", "Translate text",
		"Translate text with the engines the user configured in SnipGlyph. The text is sent to that engine's online service.",
		PermTranslate, true, true),
	def[TranslationHistoryArgs, TranslationHistoryResult]("translation_history_search", "Search translation history",
		"Search texts the user translated with SnipGlyph and their translations.",
		PermTranslate, true, false),
	def[PinContentArgs, PinContentResult]("pin_content", "Pin to desktop",
		"Show text, Markdown, a LaTeX formula, an image or a file as an always-on-top floating window on the user's desktop.",
		PermPin, false, false),
}

// BuiltInTools lists every tool SnipGlyph offers.
func BuiltInTools() []Tool { return builtInTools }

// LookupTool finds a tool by name.
func LookupTool(name string) (Tool, bool) {
	for _, t := range builtInTools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// DecodeArgs strictly decodes and checks the arguments of a call to the tool taking T.
func DecodeArgs[T any](raw json.RawMessage) (T, error) {
	v, err := decodeArgs(reflect.TypeFor[T](), raw)
	if err != nil {
		var zero T
		return zero, fmt.Errorf("invalid arguments: %w", err)
	}
	return *v.Interface().(*T), nil
}

// ValidateArgs checks raw arguments against the tool's contract.
func (t Tool) ValidateArgs(raw json.RawMessage) error {
	if _, err := decodeArgs(t.in, raw); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// wire is the tool as listed to a client speaking protocol version v.
func (t Tool) wire(v string) map[string]any {
	m := map[string]any{
		"name":        t.Name,
		"description": t.Description,
		"inputSchema": inputSchema(t.in),
	}
	if v >= "2025-03-26" {
		ann := map[string]any{
			"title":         t.Title,
			"readOnlyHint":  t.ReadOnly,
			"openWorldHint": t.OpenWorld,
		}
		if !t.ReadOnly {
			ann["destructiveHint"] = false
			ann["idempotentHint"] = false
		}
		m["annotations"] = ann
	}
	if v >= "2025-06-18" {
		m["title"] = t.Title
		m["outputSchema"] = outputSchema(t.out)
	}
	return m
}

// ToolResult is what the running app returns for a call; it travels over the Named Pipe.
type ToolResult struct {
	// Structured is the result object matching the tool's output type.
	Structured  json.RawMessage `json:"structured,omitempty"`
	Text        string          `json:"text,omitempty"`
	ImageBase64 string          `json:"image_base64,omitempty"`
	ImageMIME   string          `json:"image_mime,omitempty"`
}

// StructuredResult wraps a tool's result object. Nil slices in fields without omitempty
// become empty arrays, as the output schema requires.
func StructuredResult(v any) (ToolResult, error) {
	rv := reflect.New(reflect.TypeOf(v))
	rv.Elem().Set(reflect.ValueOf(v))
	fillNilSlices(rv.Elem())
	raw, err := json.Marshal(rv.Interface())
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Structured: raw}, nil
}

func fillNilSlices(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			fillNilSlices(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			fillNilSlices(v.Index(i))
		}
	case reflect.Struct:
		for _, fi := range structFields(v.Type()) {
			f := v.FieldByIndex(fi.index)
			if f.Kind() == reflect.Slice && f.IsNil() && !fi.omitempty {
				f.Set(reflect.MakeSlice(f.Type(), 0, 0))
			}
			fillNilSlices(f)
		}
	}
}
