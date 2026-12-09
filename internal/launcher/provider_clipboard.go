package launcher

import (
	"context"
	"fmt"
	"strings"
)

// ClipboardEntry is a lightweight projection of cliphist.Summary so launcher stays decoupled.
type ClipboardEntry struct {
	ID      int64
	Kind    string // "text", "image", "files"
	Preview string
	Full    string
	Source  string
	Pinned  bool
	Width   int
	Height  int
}

// ClipboardHooks bridges SnipGlyph's existing cliphist.Store into the quick launcher.
type ClipboardHooks struct {
	Search func(ctx context.Context, query string, limit int) []ClipboardEntry
	Paste  func(id int64) error
	Copy   func(id int64) error
}

// ClipboardProvider handles `cb <query>` / `v <query>` quick clipboard search & paste.
type ClipboardProvider struct {
	hooks ClipboardHooks
}

func NewClipboardProvider(hooks ClipboardHooks) *ClipboardProvider {
	return &ClipboardProvider{hooks: hooks}
}

func (p *ClipboardProvider) ID() string { return ProviderClipboard }

func (p *ClipboardProvider) Query(ctx context.Context, raw string, mode Mode) []Item {
	if p.hooks.Search == nil || mode != ModeClipboard {
		return nil
	}
	entries := p.hooks.Search(ctx, strings.TrimSpace(raw), 30)
	items := make([]Item, 0, len(entries))
	for i, e := range entries {
		entry := e
		title := entry.Preview
		if title == "" {
			switch entry.Kind {
			case "image":
				title = fmt.Sprintf("[图片] %d × %d", entry.Width, entry.Height)
			case "files":
				title = "[文件列表]"
			default:
				title = "(空内容)"
			}
		}
		sub := entry.Source
		if entry.Pinned {
			if sub != "" {
				sub = "★ " + sub
			} else {
				sub = "★ 置顶"
			}
		}
		badge := "剪贴板"
		if entry.Kind == "image" {
			badge = "图片"
		} else if entry.Kind == "files" {
			badge = "文件"
		}
		fullBody := entry.Full
		if fullBody == "" {
			fullBody = entry.Preview
		}
		var prev *Preview
		if entry.Kind == "text" && fullBody != "" {
			body := fullBody
			if len(body) > 16384 {
				body = body[:16384] + "\n..."
			}
			prev = &Preview{Kind: PreviewText, Title: "剪贴板文本", Subtitle: entry.Source, Body: body}
		} else if entry.Kind == "image" {
			prev = &Preview{
				Kind:     PreviewFileMeta,
				Title:    title,
				Subtitle: entry.Source,
				Meta: [][2]string{
					{"类型", "剪贴板图片"},
					{"尺寸", fmt.Sprintf("%d × %d", entry.Width, entry.Height)},
				},
			}
		}
		pasteFn := func() ActionResult {
			if p.hooks.Paste != nil {
				if err := p.hooks.Paste(entry.ID); err != nil {
					return ActionResult{Err: err}
				}
			}
			return ActionResult{Hide: true}
		}
		copyFn := func() ActionResult {
			if p.hooks.Copy != nil {
				if err := p.hooks.Copy(entry.ID); err != nil {
					return ActionResult{Err: err}
				}
			}
			return ActionResult{Hide: true, Toast: "已写回剪贴板"}
		}
		actions := []Action{
			{ID: "paste", Label: "粘贴到前一个窗口", Shortcut: "Enter", Run: pasteFn},
			{ID: "copy", Label: "写回剪贴板", Shortcut: "Ctrl+C", Run: copyFn},
		}
		items = append(items, Item{
			Key:        fmt.Sprintf("clip:%d", entry.ID),
			ProviderID: ProviderClipboard,
			Title:      title,
			Subtitle:   sub,
			Badge:      badge,
			IconKind:   IconClipboard,
			Score:      1000 - i*5,
			CopyText:   fullBody,
			Preview:    prev,
			Primary:    pasteFn,
			Secondary:  copyFn,
			Actions:    actions,
		})
	}
	return items
}
