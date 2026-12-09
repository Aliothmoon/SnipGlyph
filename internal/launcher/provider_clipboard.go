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

func (p *ClipboardProvider) ID() string { return "clipboard" }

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
		sub := "剪贴板历史 · 回车自动粘贴"
		if entry.Source != "" {
			sub = fmt.Sprintf("来自 %s · 回车自动粘贴 · Ctrl+C 仅复制", entry.Source)
		}
		if entry.Pinned {
			sub = "★ 置顶 · " + sub
		}
		badge := "剪贴板"
		if entry.Kind == "image" {
			badge = "图片"
		} else if entry.Kind == "files" {
			badge = "文件"
		}
		var prev *Preview
		if entry.Kind == "text" && entry.Full != "" {
			body := entry.Full
			if len(body) > 8192 {
				body = body[:8192] + "\n..."
			}
			prev = &Preview{Kind: PreviewText, Title: "剪贴板文本", Subtitle: entry.Source, Body: body}
		}
		items = append(items, Item{
			Key:        fmt.Sprintf("clip:%d", entry.ID),
			ProviderID: "clipboard",
			Title:      title,
			Subtitle:   sub,
			Badge:      badge,
			IconKind:   IconClipboard,
			Score:      1000 - i*5,
			CopyText:   entry.Full,
			Preview:    prev,
			Primary: func() ActionResult {
				if p.hooks.Paste != nil {
					if err := p.hooks.Paste(entry.ID); err != nil {
						return ActionResult{Err: err}
					}
				}
				return ActionResult{Hide: true}
			},
			Secondary: func() ActionResult {
				if p.hooks.Copy != nil {
					if err := p.hooks.Copy(entry.ID); err != nil {
						return ActionResult{Err: err}
					}
				}
				return ActionResult{Hide: true, Toast: "已写回剪贴板"}
			},
		})
	}
	return items
}
