//go:build windows

package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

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
	if p.engine == nil {
		return nil, filesearch.SearchResult{}, nil
	}
	res, err := p.engine.Search(ctx, filesearch.SearchReq{
		Query:     query,
		SortField: sortField,
		SortAsc:   sortAsc,
		Offset:    0,
		Limit:     limit,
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
		ProviderID:   "files",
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

// BuildFilePreview loads lightweight on-demand preview metadata/content when user presses Ctrl+P.
func BuildFilePreview(fullPath string, isDir bool, size uint64, mtime uint32) *Preview {
	meta := [][2]string{
		{"路径", filepath.Dir(fullPath)},
		{"类型", "文件"},
	}
	if isDir {
		meta[1][1] = "文件夹"
	} else {
		meta = append(meta, [2]string{"大小", formatFileSize(size)})
	}
	if mtime > 0 {
		meta = append(meta, [2]string{"修改时间", time.Unix(int64(mtime), 0).Format("2006-01-02 15:04:05")})
	}

	if !isDir && isPreviewableImage(fullPath) {
		return &Preview{
			Kind:      PreviewImage,
			Title:     filepath.Base(fullPath),
			Subtitle:  formatFileSize(size),
			ImagePath: fullPath,
			Meta:      meta,
		}
	}
	if !isDir && isPreviewableText(fullPath) && size <= 4*1024*1024 {
		if body, ok := readTextSnippet(fullPath, 16*1024); ok {
			return &Preview{
				Kind:     PreviewCode,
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
	if !utf8.Valid(buf) {
		// Trim possible split UTF-8 rune at buffer tail
		for len(buf) > 0 && !utf8.Valid(buf) && len(buf) > n-4 {
			buf = buf[:len(buf)-1]
		}
		if !utf8.Valid(buf) {
			return "", false
		}
	}
	s := strings.ReplaceAll(string(buf), "\r\n", "\n")
	if n == maxBytes {
		s += "\n… (已截断)"
	}
	return s, true
}

func isPreviewableImage(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".ico", ".avif", ".jxl", ".tif", ".tiff", ".qoi":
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
