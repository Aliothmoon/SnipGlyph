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
	RecentItems   []Item
	RecentTotal   int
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
	shortcuts     *ShortcutsProvider
	snip          *SnipGlyphProvider
	system        *SystemProvider

	mu          sync.Mutex
	seq         atomic.Uint64
	cancelAsync context.CancelFunc
	sortField   filesearch.SortField
	sortAsc     bool
}

type EngineOptions struct {
	Files      *filesearch.Engine
	FileHooks  FileActionHooks
	FrecencyDB string
	SnipCmds   []SnipGlyphCmd
	Shortcuts  []CustomShortcut
	ClipHooks  ClipboardHooks
	WebEngines []WebEngine
	OpenURL    func(string)
	OpenPath   func(string)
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
	shortcuts := NewShortcutsProvider(opts.Shortcuts)
	snip := NewSnipGlyphProvider(opts.SnipCmds)
	sys := NewSystemProvider(opts.WebEngines)
	files := NewFilesProvider(opts.Files, opts.FileHooks)

	e := &Engine{
		syncProviders: []Provider{
			NewSmartProvider(openURL, openPath),
			NewDevToolsProvider(),
			shortcuts,
			snip,
			apps,
			NewWindowsProvider(),
			NewClipboardProvider(opts.ClipHooks),
			sys,
		},
		files:     files,
		frecency:  frec,
		apps:      apps,
		shortcuts: shortcuts,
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

// SearchFiles executes a direct file search for the dedicated secondary File Search window.
func (e *Engine) SearchFiles(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, limit uint32) ([]Item, filesearch.SearchResult, error) {
	if e.files == nil {
		return nil, filesearch.SearchResult{}, nil
	}
	return e.files.Search(ctx, query, sortField, sortAsc, limit)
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

func (e *Engine) UpdateShortcuts(list []CustomShortcut) {
	if e.shortcuts != nil {
		e.shortcuts.SetShortcuts(list)
	}
}

func (e *Engine) ShortcutByID(id string) (CustomShortcut, bool) {
	if e.shortcuts == nil {
		return CustomShortcut{}, false
	}
	return e.shortcuts.ByID(id)
}

func (e *Engine) RecentItems(limit int) ([]Item, int) {
	if e.frecency == nil {
		return nil, 0
	}
	recs, _ := e.frecency.RecentItems(0)
	items := make([]Item, 0, len(recs))
	for _, rec := range recs {
		if it, ok := e.recentRecordToItem(rec); ok {
			items = append(items, it)
		}
	}
	total := len(items)
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, total
}

func (e *Engine) RemoveRecent(key string) {
	if e.frecency != nil {
		e.frecency.RemoveRecent(key)
	}
}

func (e *Engine) TogglePinRecent(key string) bool {
	if e.frecency == nil {
		return false
	}
	return e.frecency.TogglePinRecent(key)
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
		recents, total := e.RecentItems(48)
		return QueryResponse{
			Seq:         seq,
			RawQuery:    raw,
			Mode:        ModeAll,
			Items:       e.emptyStateItems(),
			RecentItems: recents,
			RecentTotal: total,
		}
	}

	// Privacy-first: ModeFiles opens the dedicated secondary File Search window
	// instead of exposing private disk files inline in the compact launcher bar.
	if mode == ModeFiles {
		q := inner
		title := "本地文件搜索"
		if q != "" {
			title = "文件搜索：" + truncateSuggestion(q, 44)
		}
		openItem := Item{
			Key:        "action:open_filesearch",
			ProviderID: "files",
			Title:      title,
			Subtitle:   "",
			Badge:      "文件搜索",
			IconKind:   IconSearch,
			Score:      1500,
			Primary: func() ActionResult {
				return ActionResult{Hide: true, OpenFileSearch: q, OpenFileSearchEmpty: q == ""}
			},
		}
		return QueryResponse{
			Seq:      seq,
			RawQuery: raw,
			Mode:     mode,
			Items:    []Item{openItem},
		}
	}

	ctx := context.Background()
	var items []Item
	for _, p := range e.syncProviders {
		items = append(items, p.Query(ctx, inner, mode)...)
	}

	if mode == ModeAll {
		items = append(items, e.buildSmartSuggestions(inner, items)...)
	}

	e.applyRanking(raw, items)
	if len(items) > 40 {
		items = items[:40]
	}

	// Never auto-run background disk search inside the compact ModeAll launcher bar (privacy first!).
	return QueryResponse{
		Seq:          seq,
		RawQuery:     raw,
		Mode:         mode,
		Items:        items,
		FilesLoading: false,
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

// isRecentEligibleProvider restricts "最近使用" strictly to apps, built-in tools,
// custom shortcuts, and system entries — never disk files, clipboard snippets, or windows.
func isRecentEligibleProvider(providerID string) bool {
	switch providerID {
	case "apps", "snipglyph", "shortcut", "system":
		return true
	default:
		return false
	}
}

func (e *Engine) RecordSelection(rawQuery string, item Item) {
	if e.frecency == nil || item.Key == "" {
		return
	}
	if item.ProviderID == "files" || item.ProviderID == "suggest" ||
		strings.HasPrefix(item.Key, "file:") || strings.HasPrefix(item.Key, "smart:") ||
		strings.HasPrefix(item.Key, "dev:") || strings.HasPrefix(item.Key, "web:") ||
		strings.HasPrefix(item.Key, "hint:") || strings.HasPrefix(item.Key, "clip:") ||
		strings.HasPrefix(item.Key, "win:") || strings.HasPrefix(item.Key, "suggest:") ||
		item.Key == "shortcut:action:register" || item.Key == "action:open_filesearch" {
		return
	}
	e.frecency.Record(rawQuery, item.Key)

	if !isRecentEligibleProvider(item.ProviderID) {
		return
	}

	// Record launchable metadata for the uTools-style "最近使用" grid.
	target := item.LaunchTarget
	if target == "" {
		target = item.CopyFilePath
	}
	if target == "" && (item.ProviderID == "apps" || item.ProviderID == "shortcut") {
		target = item.CopyText
	}
	if item.ProviderID == "snipglyph" || target != "" {
		e.frecency.RecordRecent(RecentRecord{
			Key:        item.Key,
			ProviderID: item.ProviderID,
			Title:      item.Title,
			Subtitle:   item.Subtitle,
			Target:     target,
			Args:       item.LaunchArgs,
			WorkDir:    item.LaunchWorkDir,
			IconPath:   item.IconPath,
			IconKind:   item.IconKind,
			IsDir:      item.IsDir,
		})
	}
}

func (e *Engine) recentRecordToItem(rec RecentRecord) (Item, bool) {
	if !isRecentEligibleProvider(rec.ProviderID) {
		return Item{}, false
	}
	// Resolve live SnipGlyph command
	if strings.HasPrefix(rec.Key, "snip:") && e.snip != nil {
		id := strings.TrimPrefix(rec.Key, "snip:")
		if it, ok := e.snip.FindByID(id); ok {
			it.Pinned = rec.Pinned
			it.Actions = e.wrapRecentActions(rec, it.Primary, it.Actions)
			return it, true
		}
		return Item{}, false
	}
	// Resolve live custom shortcut
	if strings.HasPrefix(rec.Key, "shortcut:") && e.shortcuts != nil {
		id := strings.TrimPrefix(rec.Key, "shortcut:")
		if sc, ok := e.shortcuts.ByID(id); ok {
			it := e.shortcuts.shortcutToItem(sc, "", 900, nil)
			it.Pinned = rec.Pinned
			it.Actions = e.wrapRecentActions(rec, it.Primary, it.Actions)
			return it, true
		}
		// Deleted shortcut -> skip cleanly
		return Item{}, false
	}
	if rec.Target == "" {
		return Item{}, false
	}

	target, args, workDir := rec.Target, rec.Args, rec.WorkDir
	openFn := func() ActionResult {
		ShellOpenTarget(target, args, workDir)
		return ActionResult{Hide: true}
	}
	baseActions := []Action{
		{ID: "open", Label: "打开", Shortcut: "Enter", Run: openFn},
	}
	if !strings.HasPrefix(strings.ToLower(target), "http://") &&
		!strings.HasPrefix(strings.ToLower(target), "https://") &&
		!strings.HasPrefix(strings.ToLower(target), "ms-settings:") {
		baseActions = append(baseActions,
			Action{ID: "reveal", Label: "在资源管理器中显示", Shortcut: "Ctrl+Enter", Run: func() ActionResult {
				ShellRevealInExplorer(target)
				return ActionResult{Hide: true}
			}},
			Action{ID: "register_shortcut", Label: "注册为快捷启动项…", Run: func() ActionResult {
				return ActionResult{OpenShortcutReg: &ShortcutDraft{Name: rec.Title, Target: target, IconPath: rec.IconPath}}
			}},
		)
	}

	it := Item{
		Key:           rec.Key,
		ProviderID:    rec.ProviderID,
		Title:         rec.Title,
		Subtitle:      rec.Subtitle,
		IconKind:      rec.IconKind,
		IconPath:      rec.IconPath,
		IsDir:         rec.IsDir,
		Pinned:        rec.Pinned,
		LaunchTarget:  target,
		LaunchArgs:    args,
		LaunchWorkDir: workDir,
		CopyText:      target,
		Primary:       openFn,
		Actions:       e.wrapRecentActions(rec, openFn, baseActions),
	}
	if rec.ProviderID == "files" {
		it.CopyFilePath = target
	}
	return it, true
}

func (e *Engine) wrapRecentActions(rec RecentRecord, openFn func() ActionResult, existing []Action) []Action {
	out := append([]Action(nil), existing...)
	if len(out) == 0 && openFn != nil {
		out = append(out, Action{ID: "open", Label: "打开", Shortcut: "Enter", Run: openFn})
	}
	pinLabel := "固定在最近使用顶部"
	if rec.Pinned {
		pinLabel = "取消固定"
	}
	key := rec.Key
	out = append(out,
		Action{
			ID:    "toggle_pin_recent",
			Label: pinLabel,
			Run: func() ActionResult {
				e.TogglePinRecent(key)
				return ActionResult{RefreshQuery: true}
			},
		},
		Action{
			ID:     "remove_recent",
			Label:  "从最近使用移除",
			Danger: true,
			Run: func() ActionResult {
				e.RemoveRecent(key)
				return ActionResult{RefreshQuery: true}
			},
		},
	)
	return out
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

func truncateSuggestion(s string, maxRunes int) string {
	oneLine := strings.Join(strings.Fields(s), " ")
	rs := []rune(oneLine)
	if len(rs) <= maxRunes {
		return oneLine
	}
	return string(rs[:maxRunes]) + "…"
}

// buildSmartSuggestions recommends SnipGlyph Translate, Secondary File Search,
// and Web Search when the user types/pastes a long string, multi-word phrase,
// filename-like text, or text with no direct local app match.
func (e *Engine) buildSmartSuggestions(raw string, existing []Item) []Item {
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	// Do not clutter explicit URL or math calculator results unless long multi-word text.
	if isURLTarget(q) {
		return nil
	}

	runes := []rune(q)
	runeLen := len(runes)
	hasSpace := strings.ContainsAny(q, " \t\n\r")
	hasPunct := strings.ContainsAny(q, ",.!?;:，。！？；：()（）\"'“”")
	looksLikeFile := !hasSpace && strings.ContainsAny(q, ".\\/_-") && runeLen >= 3
	isLongText := runeLen >= 8 || hasSpace || hasPunct

	topExisting := 0
	for _, it := range existing {
		if it.Score > topExisting {
			topExisting = it.Score
		}
	}
	hasStrongLocal := topExisting >= 900
	preview := truncateSuggestion(q, 38)

	var out []Item

	// 1. Recommend Translation for long text, phrases, sentences, or unmatched words (>= 2 runes).
	if isLongText || (!hasStrongLocal && runeLen >= 2) {
		trScore := 260
		if !hasStrongLocal {
			if isLongText && !looksLikeFile {
				trScore = 940
			} else if len(existing) == 0 {
				trScore = 760
			} else {
				trScore = 420
			}
		}
		textFull := q
		out = append(out, Item{
			Key:        "suggest:translate",
			ProviderID: "suggest",
			Title:      "输入翻译",
			Subtitle:   preview,
			Badge:      "翻译",
			IconKind:   IconTranslate,
			Score:      trScore,
			CopyText:   textFull,
			Primary: func() ActionResult {
				return ActionResult{Hide: true, TranslateText: textFull}
			},
		})
	}

	// 2. Recommend Secondary File Search window (privacy-safe: opens dedicated 2-pane window with preview).
	if runeLen >= 2 {
		fsScore := 230
		if !hasStrongLocal {
			if looksLikeFile {
				fsScore = 960
			} else if isLongText {
				fsScore = 880
			} else if len(existing) == 0 {
				fsScore = 720
			} else {
				fsScore = 380
			}
		}
		fileQ := q
		out = append(out, Item{
			Key:        "suggest:filesearch",
			ProviderID: "suggest",
			Title:      "文件搜索",
			Subtitle:   preview,
			Badge:      "文件搜索",
			IconKind:   IconSearch,
			Score:      fsScore,
			Primary: func() ActionResult {
				return ActionResult{Hide: true, OpenFileSearch: fileQ}
			},
		})
	}

	// 3. Fallback Web Search cleanly underneath when no strong local hit or long text.
	if (len(existing) == 0 || isLongText) && e.system != nil {
		web := e.system.FallbackWebItem(q)
		web.Score = 180
		out = append(out, web)
	}

	return out
}
func hasExclusiveSmartHit(items []Item) bool {
	if len(items) == 0 {
		return false
	}
	return items[0].ProviderID == "devtools" || items[0].ProviderID == "web"
}

func (e *Engine) emptyStateItems() []Item {
	// Clean empty state: user custom shortcuts + top SnipGlyph quick tools (no redundant tutorial hints).
	var items []Item
	if e.shortcuts != nil {
		for i, sc := range e.shortcuts.AllItems() {
			sc.Score = 920 - i*3
			items = append(items, sc)
		}
	}
	if e.snip != nil {
		for i, c := range e.snip.QuickItems(8) {
			c.Score = 900 - i*5
			items = append(items, c)
		}
	}
	return items
}
