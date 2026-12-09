package launcher

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/filesearch"
)

// QueryResponse is delivered synchronously (instant providers) and updated
// asynchronously when the Everything file search finishes.
type QueryResponse struct {
	Seq           uint64
	RawQuery      string
	Mode          Mode
	Items         []Item
	FileTotalHits uint32
	FileElapsedUs uint32
	FileSyncState filesearch.SyncState
	UsingFallback bool
	FilesLoading  bool
}

// Engine coordinates all built-in providers, Frecency ranking, mode routing,
// and cancellable asynchronous Everything file search.
type Engine struct {
	syncProviders []Provider
	files         *FilesProvider
	frecency      *FrecencyStore
	apps          *AppsProvider
	snip          *SnipGlyphProvider
	system        *SystemProvider

	mu          sync.Mutex
	seq         atomic.Uint64
	cancelAsync context.CancelFunc
	sortField   filesearch.SortField
	sortAsc     bool
}

type EngineOptions struct {
	Files       *filesearch.Engine
	FileHooks   FileActionHooks
	FrecencyDB  string
	SnipCmds    []SnipGlyphCmd
	ClipHooks   ClipboardHooks
	WebEngines  []WebEngine
	OpenURL     func(string)
	OpenPath    func(string)
}

func NewEngine(opts EngineOptions) *Engine {
	openURL := opts.OpenURL
	if openURL == nil {
		openURL = ShellOpenURL
	}
	openPath := opts.OpenPath
	if openPath == nil {
		openPath = ShellOpenPath
	}

	var frec *FrecencyStore
	if opts.FrecencyDB != "" {
		frec, _ = OpenFrecencyStore(opts.FrecencyDB)
	}

	apps := NewAppsProvider()
	snip := NewSnipGlyphProvider(opts.SnipCmds)
	sys := NewSystemProvider(opts.WebEngines)
	files := NewFilesProvider(opts.Files, opts.FileHooks)

	e := &Engine{
		syncProviders: []Provider{
			NewSmartProvider(openURL, openPath),
			NewDevToolsProvider(),
			snip,
			apps,
			NewWindowsProvider(),
			NewClipboardProvider(opts.ClipHooks),
			sys,
		},
		files:     files,
		frecency:  frec,
		apps:      apps,
		snip:      snip,
		system:    sys,
		sortField: filesearch.SortRelevance,
		sortAsc:   true,
	}
	return e
}

func (e *Engine) StartAsync() {
	if e.apps != nil {
		e.apps.StartAsync()
	}
	if e.files != nil && e.files.Engine() != nil {
		e.files.Engine().StartAsync()
	}
}

func (e *Engine) Close() {
	e.mu.Lock()
	if e.cancelAsync != nil {
		e.cancelAsync()
		e.cancelAsync = nil
	}
	e.mu.Unlock()
	if e.frecency != nil {
		e.frecency.Close()
	}
}

func (e *Engine) FilesEngine() *filesearch.Engine {
	if e.files == nil {
		return nil
	}
	return e.files.Engine()
}

func (e *Engine) UpdateWebEngines(engines []WebEngine) {
	if e.system != nil {
		e.system.SetWebEngines(engines)
	}
}

func (e *Engine) UpdateSnipCmds(cmds []SnipGlyphCmd) {
	if e.snip != nil {
		e.snip.SetCmds(cmds)
	}
}

func (e *Engine) SetFileSort(field filesearch.SortField, asc bool) {
	e.mu.Lock()
	e.sortField = field
	e.sortAsc = asc
	e.mu.Unlock()
}

func (e *Engine) FileSort() (filesearch.SortField, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sortField, e.sortAsc
}

// DetectMode parses prefix shortcuts (`f `, `cb `, `v `, `w `, or Everything syntax)
// into a target Mode and the effective inner query.
func DetectMode(raw string) (Mode, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ModeAll, ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "f" || strings.HasPrefix(lower, "f "):
		return ModeFiles, strings.TrimSpace(trimmed[min(len(trimmed), 2):])
	case strings.HasPrefix(trimmed, "/"):
		return ModeFiles, strings.TrimSpace(trimmed[1:])
	case lower == "cb" || strings.HasPrefix(lower, "cb "):
		return ModeClipboard, strings.TrimSpace(trimmed[min(len(trimmed), 3):])
	case lower == "v" || strings.HasPrefix(lower, "v "):
		return ModeClipboard, strings.TrimSpace(trimmed[min(len(trimmed), 2):])
	case lower == "w" || strings.HasPrefix(lower, "w "):
		return ModeWindows, strings.TrimSpace(trimmed[min(len(trimmed), 2):])
	}
	if looksLikeEverythingQuery(trimmed) {
		return ModeFiles, trimmed
	}
	return ModeAll, trimmed
}

func looksLikeEverythingQuery(s string) bool {
	sl := strings.ToLower(s)
	// Explicit Everything filters
	for _, kw := range []string{"ext:", "size:", "dm:", "path:", "parent:", "regex:", "file:", "folder:", "dir:", "case:"} {
		if strings.Contains(sl, kw) {
			return true
		}
	}
	// Starts with backslash or drive letter + space/backslash (`c: `, `f:\`)
	if strings.HasPrefix(s, `\`) {
		return true
	}
	if len(s) >= 2 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' {
		if len(s) == 2 || s[2] == ' ' {
			return true
		}
	}
	return false
}

// QuerySync evaluates all instant local providers synchronously (sub-millisecond).
func (e *Engine) QuerySync(raw string) QueryResponse {
	seq := e.seq.Add(1)
	mode, inner := DetectMode(raw)

	if strings.TrimSpace(raw) == "" {
		return QueryResponse{
			Seq:      seq,
			RawQuery: raw,
			Mode:     ModeAll,
			Items:    e.emptyStateItems(),
		}
	}

	ctx := context.Background()
	var items []Item
	for _, p := range e.syncProviders {
		items = append(items, p.Query(ctx, inner, mode)...)
	}

	e.applyRanking(raw, items)
	if len(items) > 40 {
		items = items[:40]
	}

	// If no local match in ModeAll, add fallback web search item at bottom.
	if mode == ModeAll && len(items) == 0 && e.system != nil {
		items = append(items, e.system.FallbackWebItem(inner))
	}

	wantFiles := e.files != nil && e.files.Engine() != nil &&
		(mode == ModeFiles || (mode == ModeAll && len([]rune(inner)) >= 2 && !hasExclusiveSmartHit(items)))

	return QueryResponse{
		Seq:          seq,
		RawQuery:     raw,
		Mode:         mode,
		Items:        items,
		FilesLoading: wantFiles,
	}
}

// QueryAsync runs QuerySync immediately and, when applicable, dispatches a cancellable
// Everything file search on a background goroutine that invokes onUpdate with merged items.
func (e *Engine) QueryAsync(raw string, onUpdate func(QueryResponse)) QueryResponse {
	e.mu.Lock()
	if e.cancelAsync != nil {
		e.cancelAsync()
		e.cancelAsync = nil
	}
	e.mu.Unlock()

	syncResp := e.QuerySync(raw)
	if !syncResp.FilesLoading || onUpdate == nil {
		return syncResp
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	e.mu.Lock()
	e.cancelAsync = cancel
	sf, sa := e.sortField, e.sortAsc
	e.mu.Unlock()

	mode, inner := DetectMode(raw)
	seq := syncResp.Seq
	baseItems := append([]Item(nil), syncResp.Items...)

	go func() {
		defer cancel()
		limit := uint32(5)
		sortField := filesearch.SortRelevance
		sortAsc := true
		if mode == ModeFiles {
			limit = 150
			sortField = sf
			sortAsc = sa
		}
		fileItems, meta, err := e.files.Search(ctx, inner, sortField, sortAsc, limit)
		if err != nil || ctx.Err() != nil || e.seq.Load() != seq {
			return
		}

		var merged []Item
		if mode == ModeFiles {
			merged = fileItems
		} else {
			// Drop pure fallback web item when files are found
			for _, it := range baseItems {
				if it.Key == "web:fallback" && len(fileItems) > 0 {
					continue
				}
				merged = append(merged, it)
			}
			for i := range fileItems {
				if e.frecency != nil {
					fileItems[i].Score += e.frecency.Bonus(raw, fileItems[i].Key)
				}
			}
			merged = append(merged, fileItems...)
			sort.SliceStable(merged, func(i, j int) bool {
				return merged[i].Score > merged[j].Score
			})
			if len(merged) > 30 {
				merged = merged[:30]
			}
		}

		onUpdate(QueryResponse{
			Seq:           seq,
			RawQuery:      raw,
			Mode:          mode,
			Items:         merged,
			FileTotalHits: meta.TotalHits,
			FileElapsedUs: meta.ElapsedUs,
			FileSyncState: meta.SyncState,
			UsingFallback: meta.UsingFallback,
			FilesLoading:  false,
		})
	}()

	return syncResp
}

// RecordSelection persists usage + prefix-binding for muscle-memory ranking.
func (e *Engine) RecordSelection(rawQuery string, item Item) {
	if e.frecency == nil || item.Key == "" {
		return
	}
	if strings.HasPrefix(item.Key, "smart:") || strings.HasPrefix(item.Key, "dev:") || strings.HasPrefix(item.Key, "web:") {
		return
	}
	e.frecency.Record(rawQuery, item.Key)
}

func (e *Engine) applyRanking(raw string, items []Item) {
	for i := range items {
		if e.frecency != nil {
			items[i].Score += e.frecency.Bonus(raw, items[i].Key)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return len(items[i].Title) < len(items[j].Title)
	})
}

func hasExclusiveSmartHit(items []Item) bool {
	if len(items) == 0 {
		return false
	}
	return items[0].ProviderID == "devtools" || items[0].ProviderID == "web"
}

func (e *Engine) emptyStateItems() []Item {
	// Show quick-start mode hints + top SnipGlyph actions when input is empty.
	var items []Item
	items = append(items,
		Item{
			Key:        "hint:files",
			ProviderID: "hint",
			Title:      "全盘文件秒搜  (输入 f 关键字 或直接输入文件名)",
			Subtitle:   "支持 Everything 语法：ext:pdf · size:>10mb · dm:today · \\目录",
			Badge:      "文件",
			IconKind:   IconFile,
			Score:      950,
			Primary:    func() ActionResult { return ActionResult{SetQuery: "f "} },
		},
		Item{
			Key:        "hint:clip",
			ProviderID: "hint",
			Title:      "剪贴板历史快搜  (输入 cb 或 v)",
			Subtitle:   "检索已复制的文本、图片、文件并一键粘贴",
			Badge:      "剪贴板",
			IconKind:   IconClipboard,
			Score:      940,
			Primary:    func() ActionResult { return ActionResult{SetQuery: "cb "} },
		},
		Item{
			Key:        "hint:win",
			ProviderID: "hint",
			Title:      "切换已打开窗口  (输入 w)",
			Subtitle:   "拼音或标题秒切任意后台窗口到前台",
			Badge:      "窗口",
			IconKind:   IconWindow,
			Score:      930,
			Primary:    func() ActionResult { return ActionResult{SetQuery: "w "} },
		},
	)
	if e.snip != nil {
		for i, c := range e.snip.QuickItems(5) {
			c.Score = 900 - i*5
			items = append(items, c)
		}
	}
	return items
}
