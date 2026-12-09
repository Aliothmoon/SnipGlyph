package launcher

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
)

// CustomShortcut represents a user-registered quick-launch item with trigger keywords.
type CustomShortcut struct {
	ID       string
	Name     string
	Keywords []string
	Target   string
	Args     string
	WorkDir  string
	IconPath string
}

// ShortcutsProvider matches user-registered custom shortcuts by exact keyword,
// prefix keyword, parameterized "{query}" trigger, or Pinyin/fuzzy name.
type ShortcutsProvider struct {
	mu        sync.RWMutex
	shortcuts []CustomShortcut
}

func NewShortcutsProvider(list []CustomShortcut) *ShortcutsProvider {
	p := &ShortcutsProvider{}
	p.SetShortcuts(list)
	return p
}

func (p *ShortcutsProvider) ID() string { return "shortcut" }

func (p *ShortcutsProvider) SetShortcuts(list []CustomShortcut) {
	cp := make([]CustomShortcut, len(list))
	copy(cp, list)
	p.mu.Lock()
	p.shortcuts = cp
	p.mu.Unlock()
}

func (p *ShortcutsProvider) ByID(id string) (CustomShortcut, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, sc := range p.shortcuts {
		if sc.ID == id {
			return sc, true
		}
	}
	return CustomShortcut{}, false
}

func (p *ShortcutsProvider) AllItems() []Item {
	p.mu.RLock()
	list := append([]CustomShortcut(nil), p.shortcuts...)
	p.mu.RUnlock()
	out := make([]Item, 0, len(list))
	for _, sc := range list {
		out = append(out, p.shortcutToItem(sc, "", 910, nil))
	}
	return out
}

func (p *ShortcutsProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	qLower := strings.ToLower(q)

	p.mu.RLock()
	list := append([]CustomShortcut(nil), p.shortcuts...)
	p.mu.RUnlock()

	var items []Item
	for _, sc := range list {
		hasParam := strings.Contains(sc.Target, "{query}") || strings.Contains(sc.Args, "{query}")
		bestScore := 0
		var bestIdx []int
		paramVal := ""

		// 1. Check parameterized keyword prefix: `<kw> <argument>`
		if hasParam {
			for _, kw := range sc.Keywords {
				kwL := strings.ToLower(strings.TrimSpace(kw))
				if kwL == "" {
					continue
				}
				if strings.HasPrefix(qLower, kwL+" ") {
					arg := strings.TrimSpace(q[len(kwL):])
					if arg != "" {
						bestScore = 1450
						paramVal = arg
						break
					}
				}
			}
		}

		// 2. Exact or prefix match on keywords
		if bestScore == 0 {
			for _, kw := range sc.Keywords {
				kwL := strings.ToLower(strings.TrimSpace(kw))
				if kwL == "" {
					continue
				}
				if qLower == kwL {
					bestScore = 1380
					break
				}
				if strings.HasPrefix(kwL, qLower) && bestScore < 1120 {
					bestScore = 1120
				}
			}
		}

		// 3. Name / keywords Pinyin & fuzzy match
		if bestScore == 0 {
			if ok, scScore, idx := MatchAny(q, sc.Name, sc.Keywords...); ok {
				bestScore = scScore + 120
				bestIdx = idx
			}
		}

		if bestScore > 0 {
			items = append(items, p.shortcutToItem(sc, paramVal, bestScore, bestIdx))
		}
	}

	// Built-in quick command to open inline shortcut registration form
	if ok, scScore, idx := MatchAny(q, "注册快捷启动项", "add", "reg", "register", "shortcut", "zhuce", "zc", "kuaijie", "kj"); ok {
		items = append(items, Item{
			Key:          "shortcut:action:register",
			ProviderID:   "shortcut",
			Title:        "注册快捷启动项…",
			Subtitle:     "绑定自定义关键字到任意程序、文件夹、文件或网址（也支持直接拖入文件）",
			Badge:        "注册",
			IconKind:     IconSnip,
			MatchIndices: idx,
			Score:        scScore + 30,
			Primary: func() ActionResult {
				return ActionResult{OpenShortcutReg: &ShortcutDraft{}}
			},
		})
	}

	return items
}

func (p *ShortcutsProvider) shortcutToItem(sc CustomShortcut, paramVal string, score int, matchIdx []int) Item {
	target := sc.Target
	args := sc.Args
	isURL := isURLTarget(target)

	if paramVal != "" {
		if isURL {
			target = strings.ReplaceAll(target, "{query}", url.QueryEscape(paramVal))
		} else {
			target = strings.ReplaceAll(target, "{query}", paramVal)
		}
		args = strings.ReplaceAll(args, "{query}", paramVal)
	}

	title := sc.Name
	if paramVal != "" {
		title = fmt.Sprintf("%s：%s", sc.Name, paramVal)
	}
	sub := target
	if len(sc.Keywords) > 0 {
		sub = fmt.Sprintf("关键字: %s  ·  %s", strings.Join(sc.Keywords, ", "), target)
	}

	kind := IconApp
	iconPath := sc.IconPath
	if isURL {
		kind = IconWeb
		iconPath = ""
	} else if iconPath == "" {
		iconPath = sc.Target
	}

	badge := "快捷"
	if len(sc.Keywords) > 0 && len([]rune(sc.Keywords[0])) <= 10 {
		badge = sc.Keywords[0]
	}

	workDir := sc.WorkDir
	runTarget, runArgs, runWorkDir := target, args, workDir
	scID := sc.ID

	openFn := func() ActionResult {
		ShellOpenTarget(runTarget, runArgs, runWorkDir)
		return ActionResult{Hide: true}
	}
	editFn := func() ActionResult {
		return ActionResult{EditShortcutID: scID}
	}
	delFn := func() ActionResult {
		return ActionResult{DeleteShortcutID: scID}
	}

	actions := []Action{
		{ID: "open", Label: "打开 / 启动", Shortcut: "Enter", Run: openFn},
		{ID: "edit", Label: "编辑快捷启动项…", Shortcut: "Ctrl+E", Run: editFn},
	}
	var secondary func() ActionResult
	if !isURL {
		secondary = func() ActionResult {
			ShellRevealInExplorer(sc.Target)
			return ActionResult{Hide: true}
		}
		ext := strings.ToLower(filepath.Ext(sc.Target))
		if ext == ".exe" || ext == ".bat" || ext == ".cmd" || ext == ".lnk" {
			actions = append(actions, Action{
				ID:    "admin",
				Label: "以管理员身份运行",
				Run: func() ActionResult {
					ShellOpenAdmin(sc.Target)
					return ActionResult{Hide: true}
				},
			})
		}
		actions = append(actions, Action{
			ID:       "reveal",
			Label:    "在资源管理器中显示",
			Shortcut: "Ctrl+Enter",
			Run:      secondary,
		})
	}
	actions = append(actions, Action{
		ID:     "delete",
		Label:  "删除此快捷启动项",
		Danger: true,
		Run:    delFn,
	})

	return Item{
		Key:           "shortcut:" + sc.ID,
		ProviderID:    "shortcut",
		Title:         title,
		Subtitle:      sub,
		Badge:         badge,
		IconKind:      kind,
		IconPath:      iconPath,
		MatchIndices:  matchIdx,
		Score:         score,
		LaunchTarget:  target,
		LaunchArgs:    args,
		LaunchWorkDir: workDir,
		CopyText:      target,
		Primary:       openFn,
		Secondary:     secondary,
		Actions:       actions,
	}
}

func isURLTarget(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") ||
		strings.HasPrefix(l, "ms-settings:") || strings.HasPrefix(l, "mailto:") ||
		strings.HasPrefix(l, "shell:")
}

// ParseKeywords splits user-entered keyword strings separated by spaces, commas, Chinese commas, or semicolons.
func ParseKeywords(raw string) []string {
	f := func(r rune) bool {
		return r == ' ' || r == ',' || r == '，' || r == ';' || r == '；' || r == '\t' || r == '\n'
	}
	parts := strings.FieldsFunc(raw, f)
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		k := strings.TrimSpace(p)
		kl := strings.ToLower(k)
		if k == "" {
			continue
		}
		if _, dup := seen[kl]; dup {
			continue
		}
		seen[kl] = struct{}{}
		out = append(out, k)
	}
	return out
}
