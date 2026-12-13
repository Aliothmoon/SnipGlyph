package launcher

import (
	"context"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/filesearch"
)

// QueryResponse is delivered synchronously by instant local launcher providers.
type QueryResponse struct {
	Seq         uint64
	RawQuery    string
	Mode        Mode
	Items       []Item
	RecentItems []Item
	RecentTotal int
}

// Engine coordinates all built-in providers, Frecency ranking, mode routing,
// and direct Everything file search for the secondary File Search window.
type Engine struct {
	syncProviders []Provider
	files         *FilesProvider
	frecency      *FrecencyStore
	apps          *AppsProvider
	shortcuts     *ShortcutsProvider
	snip          *SnipGlyphProvider
	system        *SystemProvider

	seq atomic.Uint64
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
	if e.frecency != nil {
		go e.frecency.PruneMissingLocalTargets()
	}
}

// RefreshAppsIfStale triggers a non-blocking refresh of Start Menu, Registry, and UWP apps
// when the cached list is older than maxAge so newly installed apps show up without restarting.
func (e *Engine) RefreshAppsIfStale(maxAge time.Duration) {
	if e != nil && e.apps != nil {
		e.apps.RefreshIfStale(maxAge)
	}
}

func (e *Engine) Close() {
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
	return e.SearchFilesOffset(ctx, query, sortField, sortAsc, 0, limit)
}

// SearchFilesOffset executes a paginated direct file search starting at offset.
func (e *Engine) SearchFilesOffset(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, offset, limit uint32) ([]Item, filesearch.SearchResult, error) {
	return e.SearchFilesPage(ctx, query, sortField, sortAsc, offset, limit, 0, 0)
}

// SearchFilesPage fetches one page of the result list listID (0 = start a new list),
// reflecting at least change minSeq (0 = cached results of any age).
func (e *Engine) SearchFilesPage(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, offset, limit, listID uint32, minSeq uint64) ([]Item, filesearch.SearchResult, error) {
	if e == nil || e.files == nil {
		return nil, filesearch.SearchResult{}, nil
	}
	return e.files.SearchOffset(ctx, query, sortField, sortAsc, offset, limit, listID, minSeq)
}

// WatchFiles waits until an entry matching the query's results changes after since
// (a SearchResult.ChangeSeq), or the timeout passes.
func (e *Engine) WatchFiles(ctx context.Context, query string, sortField filesearch.SortField, sortAsc bool, since uint64, timeout time.Duration) (filesearch.WatchResp, error) {
	if e == nil || e.files == nil {
		return filesearch.WatchResp{}, filesearch.ErrWatchUnsupported
	}
	return e.files.Watch(ctx, query, sortField, sortAsc, since, timeout)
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
		if len(s) == 2 || s[2] == ' ' || s[2] == '\\' {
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
			ProviderID: ProviderFiles,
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
		Seq:      seq,
		RawQuery: raw,
		Mode:     mode,
		Items:    items,
	}
}

// QueryAsync runs QuerySync immediately and, when applicable, dispatches a cancellable
// Everything file search on a background goroutine that invokes onUpdate with merged items.

func (e *Engine) RecordSelection(rawQuery string, item Item) {
	if e.frecency == nil || item.Key == "" {
		return
	}
	if !IsRecentEligibleProvider(item.ProviderID) || item.Key == "shortcut:action:register" {
		return
	}
	e.frecency.Record(rawQuery, item.Key)

	// Record launchable metadata for the uTools-style "最近使用" grid.
	target := item.LaunchTarget
	if target == "" {
		target = item.CopyFilePath
	}
	if target == "" && (item.ProviderID == ProviderApps || item.ProviderID == ProviderShortcuts) {
		target = item.CopyText
	}
	if item.ProviderID == ProviderSnipGlyph || target != "" {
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
	if !IsRecentEligibleProvider(rec.ProviderID) {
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
	if !IsURLLikeTarget(target) {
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

	iconPath := rec.IconPath
	if iconPath == "" && len(target) > len(appsFolderPrefix) && strings.EqualFold(target[:len(appsFolderPrefix)], appsFolderPrefix) {
		// Store apps recorded before they had icons: the shell draws the logo from the target.
		iconPath = target
	}
	it := Item{
		Key:           rec.Key,
		ProviderID:    rec.ProviderID,
		Title:         rec.Title,
		Subtitle:      rec.Subtitle,
		IconKind:      rec.IconKind,
		IconPath:      iconPath,
		IsDir:         rec.IsDir,
		Pinned:        rec.Pinned,
		LaunchTarget:  target,
		LaunchArgs:    args,
		LaunchWorkDir: workDir,
		CopyText:      target,
		Primary:       openFn,
		Actions:       e.wrapRecentActions(rec, openFn, baseActions),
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

const (
	// instantAnswerScore marks computed answers (calculator, conversions, the file search
	// action), which stay above recently used items.
	instantAnswerScore = 1100

	// appsFolderPrefix starts a Store app's launch target: shell:AppsFolder\<AUMID>.
	appsFolderPrefix = `shell:AppsFolder\`
)

// Ranking tiers, best first.
const (
	tierInstant = iota // computed answers and custom shortcuts whose keyword was typed
	tierPicked         // picked before after typing this exact query, last picked first
	tierExact          // the whole name (or its full Pinyin) was typed
	tierRecent         // Recent Items matched from a word start, most recently used first
	tierRest           // everything else, by match score plus usage frequency
)

// applyRanking orders the best matches by tier. Usage history only lifts a match that
// starts where people start typing a name: typing "and" puts Android Studio ahead of a
// recently used GoLand, while "land" or "gl" still find GoLand first. Within the last tier
// usage reorders matches, but never lifts one from inside a word above one from a word
// start; picking an item after typing a query is what teaches it to win that query.
func (e *Engine) applyRanking(raw string, items []Item) {
	tier := make([]int, len(items))
	used := make([]int64, len(items))
	for i := range items {
		tier[i], used[i] = e.tierOf(raw, &items[i])
		items[i].Score += e.frecency.UsageBonus(items[i].Key)
	}

	// Rank weak matches (inside a word, or scattered) just under the weakest word-start
	// match of the last tier however often they were used; their own score still orders them.
	rank := make([]int, len(items))
	floor := math.MaxInt
	for i := range items {
		rank[i] = items[i].Score
		if tier[i] == tierRest && items[i].Quality >= MatchWordStart {
			floor = min(floor, items[i].Score)
		}
	}
	for i := range items {
		if q := items[i].Quality; tier[i] == tierRest && (q == MatchInfix || q == MatchFuzzy) {
			rank[i] = min(rank[i], floor-1)
		}
	}

	order := make([]int, len(items))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		i, j := order[a], order[b]
		if tier[i] != tier[j] {
			return tier[i] < tier[j]
		}
		if used[i] != used[j] {
			return used[i] > used[j]
		}
		if rank[i] != rank[j] {
			return rank[i] > rank[j]
		}
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return len(items[i].Title) < len(items[j].Title)
	})
	sorted := make([]Item, len(items))
	for k, i := range order {
		sorted[k] = items[i]
	}
	copy(items, sorted)
}

// tierOf places one match in a ranking tier, with the use time that orders the tier.
func (e *Engine) tierOf(raw string, it *Item) (int, int64) {
	eligible := IsRecentEligibleProvider(it.ProviderID)
	keywordHit := it.ProviderID == ProviderShortcuts && it.Score >= shortcutKeywordScore
	switch {
	case !eligible && it.Score >= instantAnswerScore || keywordHit:
		return tierInstant, 0
	case !eligible: // not tracked by usage history
		return tierRest, 0
	}
	if t, ok := e.frecency.QueryPickedAt(raw, it.Key); ok {
		return tierPicked, t
	}
	if it.Quality == MatchExact {
		return tierExact, 0
	}
	if t, ok := e.frecency.RecentLastUsed(it.Key); ok && it.Quality >= MatchWordStart {
		return tierRecent, t
	}
	return tierRest, 0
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
	if IsURLLikeTarget(q) {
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
			ProviderID: ProviderSuggest,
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
			ProviderID: ProviderSuggest,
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
