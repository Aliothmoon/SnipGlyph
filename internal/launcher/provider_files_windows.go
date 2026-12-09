//go:build windows

package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/save"
)

// FileActionHooks connects file results to SnipGlyph's built-in image viewer, pin, and OCR.
type FileActionHooks struct {
	ViewImage func(path string)
	PinImage  func(path string)
}

// FilesProvider queries filesearch.Engine (Rust NTFS service or non-admin fallback).
type FilesProvider struct {
	engine *filesearch.Engine
	hooks  FileActionHooks
}

func NewFilesProvider(engine *filesearch.Engine, hooks FileActionHooks) *FilesProvider {
	return &FilesProvider{engine: engine, hooks: hooks}
}

func (p *FilesProvider) Engine() *filesearch.Engine { return p.engine }

func (p *FilesProvider) Search(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, limit uint32) ([]Item, filesearch.SearchResult, error) {
	return p.SearchOffset(ctx, query, sortField, sortAsc, 0, limit, 0, 0)
}

// Watch waits until an entry matching the query's results changes after since.
func (p *FilesProvider) Watch(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, since uint64, timeout time.Duration) (filesearch.WatchResp, error) {
	if p.engine == nil {
		return filesearch.WatchResp{}, filesearch.ErrWatchUnsupported
	}
	return p.engine.Watch(ctx, filesearch.SearchReq{Query: query, SortField: sortField, SortAsc: sortAsc}, since, timeout)
}

func (p *FilesProvider) SearchOffset(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, offset, limit, listID uint32, minSeq uint64) ([]Item, filesearch.SearchResult, error) {
	if p.engine == nil {
		return nil, filesearch.SearchResult{}, nil
	}
	res, err := p.engine.Search(ctx, filesearch.SearchReq{
		Query:     query,
		SortField: sortField,
		SortAsc:   sortAsc,
		Offset:    offset,
		Limit:     limit,
		ListID:    listID,
		MinSeq:    minSeq,
	})
	if err != nil {
		return nil, res, err
	}
	items := make([]Item, 0, len(res.Items))
	for _, h := range res.Items {
		items = append(items, p.hitToItem(h))
	}
	return items, res, nil
}

func (p *FilesProvider) hitToItem(h filesearch.SearchHit) Item {
	full := h.FullPath()
	isDir := h.IsDir()
	kind := IconFile
	badge := formatFileSize(h.Size)
	if isDir {
		kind = IconFolder
		badge = "文件夹"
	}
	sub := h.DirPath
	if h.Mtime > 0 {
		sub = fmt.Sprintf("%s  ·  %s", h.DirPath, time.Unix(int64(h.Mtime), 0).Format("2006-01-02 15:04"))
	}

	openFn := func() ActionResult {
		ShellOpenPath(full)
		return ActionResult{Hide: true}
	}
	revealFn := func() ActionResult {
		ShellRevealInExplorer(full)
		return ActionResult{Hide: true}
	}
	termDir := full
	if !isDir {
		termDir = h.DirPath
	}

	actions := []Action{
		{ID: "open", Label: "打开", Shortcut: "Enter", Run: openFn},
		{ID: "reveal", Label: "在资源管理器中显示", Shortcut: "Ctrl+Enter", Run: revealFn},
		{ID: "copy_file", Label: "复制文件", Shortcut: "Ctrl+C", Run: func() ActionResult { return ActionResult{Hide: true, CopyFile: full, Toast: "已复制文件"} }},
		{ID: "copy_path", Label: "复制完整路径", Shortcut: "Ctrl+Shift+C", Run: func() ActionResult { return ActionResult{Hide: true, CopyText: full, Toast: "已复制路径"} }},
		{ID: "terminal", Label: "在此目录打开终端", Run: func() ActionResult { ShellOpenTerminalAt(termDir); return ActionResult{Hide: true} }},
		{ID: "properties", Label: "属性", Shortcut: "Alt+Enter", Run: func() ActionResult { ShellShowProperties(full); return ActionResult{Hide: false} }},
	}

	isImg := !isDir && isPreviewableImage(h.Name)
	if isImg && p.hooks.ViewImage != nil {
		actions = append(actions, Action{
			ID:    "snip_view",
			Label: "用 SnipGlyph 看图打开",
			Run: func() ActionResult {
				p.hooks.ViewImage(full)
				return ActionResult{Hide: true}
			},
		})
	}
	if isImg && p.hooks.PinImage != nil {
		actions = append(actions, Action{
			ID:    "snip_pin",
			Label: "用 SnipGlyph 贴图",
			Run: func() ActionResult {
				p.hooks.PinImage(full)
				return ActionResult{Hide: true}
			},
		})
	}
	actions = append(actions, Action{
		ID:    "register_shortcut",
		Label: "注册为快捷启动项…",
		Run: func() ActionResult {
			base := strings.TrimSuffix(h.Name, filepath.Ext(h.Name))
			if isDir || base == "" {
				base = h.Name
			}
			return ActionResult{OpenShortcutReg: &ShortcutDraft{Name: base, Target: full, IconPath: full}}
		},
	})
	actions = append(actions, Action{
		ID:     "recycle",
		Label:  "移入回收站",
		Danger: true,
		Run: func() ActionResult {
			if err := save.RecycleFile(full); err != nil {
				return ActionResult{Err: err}
			}
			return ActionResult{Hide: false, Toast: "已移入回收站: " + h.Name}
		},
	})

	return Item{
		Key:          "file:" + strings.ToLower(full),
		ProviderID:   ProviderFiles,
		Title:        h.Name,
		Subtitle:     sub,
		Badge:        badge,
		IconKind:     kind,
		IconPath:     full,
		Score:        int(h.Score),
		FileSize:     h.Size,
		FileMtime:    h.Mtime,
		IsDir:        isDir,
		LaunchTarget: full,
		CopyText:     full,
		CopyFilePath: full,
		Primary:      openFn,
		Secondary:    revealFn,
		Actions:      actions,
	}
}

// BuildFilePreview loads lightweight on-demand preview metadata/content for the file search window.
func BuildFilePreview(fullPath string, isDir bool, size uint64, mtime uint32) *Preview {
	ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(fullPath), "."))
	typeLabel := "文件"
	if isDir {
		typeLabel = "文件夹"
	} else if ext != "" {
		typeLabel = ext + " 文件"
	}
	meta := [][2]string{
		{"类型", typeLabel},
		{"路径", filepath.Dir(fullPath)},
	}
	if !isDir {
		meta = append(meta, [2]string{"大小", formatFileSize(size)})
	}
	if mtime > 0 {
		meta = append(meta, [2]string{"修改时间", time.Unix(int64(mtime), 0).Format("2006-01-02 15:04:05")})
	}

	if isDir {
		body, childCount := readDirSnippet(fullPath, 18)
		if childCount >= 0 {
			meta = append(meta, [2]string{"包含项目", fmt.Sprintf("%d 项", childCount)})
		}
		return &Preview{
			Kind:     PreviewText,
			Title:    filepath.Base(fullPath),
			Subtitle: filepath.Dir(fullPath),
			Body:     body,
			Meta:     meta,
		}
	}

	if isPreviewableImage(fullPath) {
		return &Preview{
			Kind:      PreviewImage,
			Title:     filepath.Base(fullPath),
			Subtitle:  formatFileSize(size),
			ImagePath: fullPath,
			Meta:      meta,
		}
	}
	if (isPreviewableText(fullPath) && size <= 8*1024*1024) || (size > 0 && size <= 256*1024 && !isKnownBinaryExt(fullPath)) {
		if body, ok := readTextSnippet(fullPath, 16*1024); ok {
			kind := PreviewCode
			if strings.EqualFold(filepath.Ext(fullPath), ".txt") || strings.EqualFold(filepath.Ext(fullPath), ".md") {
				kind = PreviewText
			}
			return &Preview{
				Kind:     kind,
				Title:    filepath.Base(fullPath),
				Subtitle: formatFileSize(size),
				Body:     body,
				Meta:     meta,
			}
		}
	}
	return &Preview{
		Kind:     PreviewFileMeta,
		Title:    filepath.Base(fullPath),
		Subtitle: filepath.Dir(fullPath),
		Meta:     meta,
	}
}

func readDirSnippet(dir string, maxEntries int) (string, int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "(无法读取目录内容)", -1
	}
	if len(entries) == 0 {
		return "(空文件夹)", 0
	}
	var b strings.Builder
	limit := min(len(entries), maxEntries)
	for i := range limit {
		de := entries[i]
		if de.IsDir() {
			b.WriteString("[目录] ")
			b.WriteString(de.Name())
		} else {
			b.WriteString("[文件] ")
			b.WriteString(de.Name())
			if info, err := de.Info(); err == nil {
				b.WriteString("  (")
				b.WriteString(formatFileSize(uint64(max(0, info.Size()))))
				b.WriteByte(')')
			}
		}
		if i < limit-1 {
			b.WriteByte('\n')
		}
	}
	if len(entries) > limit {
		fmt.Fprintf(&b, "\n… 还有 %d 项", len(entries)-limit)
	}
	return b.String(), len(entries)
}

func isKnownBinaryExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".exe", ".dll", ".sys", ".msi", ".zip", ".7z", ".rar", ".gz", ".tar", ".xz",
		".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx",
		".mp4", ".mkv", ".avi", ".mov", ".webm", ".mp3", ".flac", ".wav", ".ogg",
		".db", ".sqlite", ".bin", ".dat", ".iso", ".lnk", ".ttf", ".otf", ".woff", ".woff2":
		return true
	}
	return false
}

func readTextSnippet(path string, maxBytes int) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	buf := make([]byte, maxBytes)
	n, _ := f.Read(buf)
	if n == 0 {
		return "(空文件)", true
	}
	buf = buf[:n]

	var decoded string
	switch {
	case len(buf) >= 3 && buf[0] == 0xEF && buf[1] == 0xBB && buf[2] == 0xBF:
		b := trimUTF8Tail(buf[3:])
		if !utf8.Valid(b) {
			return "", false
		}
		decoded = string(b)
	case len(buf) >= 2 && buf[0] == 0xFF && buf[1] == 0xFE:
		decoded = decodeUTF16(buf[2:], true)
	case len(buf) >= 2 && buf[0] == 0xFE && buf[1] == 0xFF:
		decoded = decodeUTF16(buf[2:], false)
	case looksLikeUTF16NoBOM(buf):
		decoded = decodeUTF16(buf, buf[1] == 0)
	default:
		for _, b := range buf {
			if b == 0 {
				return "", false // binary file
			}
		}
		trimmed := trimUTF8Tail(buf)
		if utf8.Valid(trimmed) {
			decoded = string(trimmed)
		} else {
			dec, err := simplifiedchinese.GB18030.NewDecoder().Bytes(buf)
			if err != nil || !utf8.Valid(dec) || hasHighControlRatio(dec) {
				return "", false
			}
			decoded = string(dec)
		}
	}

	s := strings.ReplaceAll(decoded, "\r\n", "\n")
	if n == maxBytes {
		s += "\n… (已截断)"
	}
	return s, true
}

func trimUTF8Tail(b []byte) []byte {
	origLen := len(b)
	for len(b) > 0 && !utf8.Valid(b) && len(b) > origLen-4 {
		b = b[:len(b)-1]
	}
	return b
}

func looksLikeUTF16NoBOM(b []byte) bool {
	if len(b) < 6 {
		return false
	}
	limit := min(len(b)&^1, 256)
	evenZero, oddZero := 0, 0
	for i := 0; i < limit; i += 2 {
		if b[i] == 0 && b[i+1] != 0 {
			evenZero++
		} else if b[i+1] == 0 && b[i] != 0 {
			oddZero++
		}
	}
	pairs := limit / 2
	return pairs > 0 && (oddZero*10 >= pairs*6 || evenZero*10 >= pairs*6)
}

func decodeUTF16(b []byte, littleEndian bool) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	if littleEndian {
		for i := range n {
			u16[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		}
	} else {
		for i := range n {
			u16[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		}
	}
	return string(utf16.Decode(u16))
}

func hasHighControlRatio(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	bad := 0
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			bad++
		}
	}
	return bad*20 > len(b)
}

func isPreviewableImage(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".ico", ".avif", ".jxl", ".tif", ".tiff", ".qoi", ".svg":
		return true
	}
	return false
}

func isPreviewableText(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".md", ".go", ".rs", ".py", ".js", ".ts", ".tsx", ".jsx", ".json", ".yaml", ".yml",
		".toml", ".xml", ".html", ".css", ".scss", ".c", ".h", ".cpp", ".hpp", ".java", ".kt", ".cs",
		".sh", ".ps1", ".bat", ".cmd", ".sql", ".log", ".ini", ".cfg", ".conf", ".env", ".csv", ".gitignore":
		return true
	}
	return false
}

func formatFileSize(sz uint64) string {
	switch {
	case sz >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(sz)/float64(1<<30))
	case sz >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(sz)/float64(1<<20))
	case sz >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(sz)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", sz)
	}
}
