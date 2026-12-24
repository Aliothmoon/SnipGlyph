//go:build windows

package filesearch

import (
	"container/heap"
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type fallbackEntry struct {
	name      string
	nameLower string
	dirPath   string
	dirLower  string
	size      uint64
	mtime     uint32
	flags     uint8
	volume    byte
}

// FallbackIndex is a non-privileged, portable directory index used automatically
// when the SnipGlyphIndex Windows service is not installed or for non-NTFS folders.
type FallbackIndex struct {
	closed atomic.Bool

	mu      sync.RWMutex
	folders []string
	gen     int // counts folder changes
	entries []fallbackEntry
	scanned time.Time     // zero until entries are complete
	done    chan struct{} // closed when the running scan ends; nil without one
	release *time.Timer
}

const (
	maxFallbackEntries = 250_000

	// A search refreshes an index older than fallbackMaxAge in the background, and an
	// index unused for fallbackKeep is freed.
	fallbackMaxAge = 5 * time.Minute
	fallbackKeep   = 20 * time.Minute
	// How long a search waits for the first scan before answering without it.
	fallbackWait = 4 * time.Second
)

var fallbackSkipDirs = map[string]struct{}{
	".git":                      {},
	"node_modules":              {},
	"$recycle.bin":              {},
	"system volume information": {},
	"__pycache__":               {},
	".cache":                    {},
	"target":                    {},
}

func defaultFallbackFolders() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	candidates := []string{
		filepath.Join(home, "Desktop"),
		filepath.Join(home, "Documents"),
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "Pictures"),
		filepath.Join(home, "Videos"),
	}
	var out []string
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

func NewFallbackIndex(folders []string) *FallbackIndex {
	if len(folders) == 0 {
		folders = defaultFallbackFolders()
	}
	return &FallbackIndex{folders: append([]string(nil), folders...)}
}

func (f *FallbackIndex) Close() {
	f.closed.Store(true)
}

// Clear frees the entries; the next search scans again.
func (f *FallbackIndex) Clear() {
	f.mu.Lock()
	f.entries, f.scanned = nil, time.Time{}
	f.mu.Unlock()
}

// SetFolders changes the folders to search; the next search scans them.
func (f *FallbackIndex) SetFolders(folders []string) {
	if len(folders) == 0 {
		folders = defaultFallbackFolders()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Equal(f.folders, folders) {
		return
	}
	f.folders = slices.Clone(folders)
	f.gen++
	f.entries, f.scanned = nil, time.Time{}
}

// Ready prepares the index for a search: the first one waits for the folders to be
// scanned, later ones refresh an aged index in the background.
func (f *FallbackIndex) Ready(ctx context.Context) {
	if f.closed.Load() {
		return
	}
	f.mu.Lock()
	if f.release == nil {
		f.release = time.AfterFunc(fallbackKeep, f.Clear)
	} else {
		f.release.Reset(fallbackKeep)
	}
	first := f.scanned.IsZero()
	if f.done == nil && time.Since(f.scanned) > fallbackMaxAge {
		f.done = make(chan struct{})
		go f.scan()
	}
	done := f.done
	f.mu.Unlock()
	if !first {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fallbackWait)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// scan runs until the entries match the current folders, then closes f.done.
func (f *FallbackIndex) scan() {
	for {
		f.ScanNow()
		f.mu.Lock()
		if f.closed.Load() || !f.scanned.IsZero() {
			close(f.done)
			f.done = nil
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
	}
}

// ScanNow synchronously walks configured folders into the in-memory index.
func (f *FallbackIndex) ScanNow() {
	f.mu.RLock()
	roots, gen := f.folders, f.gen
	f.mu.RUnlock()

	found := make([][]fallbackEntry, len(roots))
	var wg sync.WaitGroup
	var count atomic.Int32

	for i, root := range roots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local []fallbackEntry
			var walk func(dir string, depth int)
			walk = func(dir string, depth int) {
				if f.closed.Load() || depth > 10 || int(count.Load()) >= maxFallbackEntries {
					return
				}
				dents, err := os.ReadDir(dir)
				if err != nil {
					return
				}
				dirLower := strings.ToLower(dir)
				var vol byte = 'C'
				if len(dir) >= 2 && dir[1] == ':' {
					v := dir[0]
					if v >= 'a' && v <= 'z' {
						v -= 32
					}
					vol = v
				}
				for _, de := range dents {
					if f.closed.Load() || int(count.Load()) >= maxFallbackEntries {
						return
					}
					name := de.Name()
					nl := strings.ToLower(name)
					isDir := de.IsDir()
					if isDir {
						if _, skip := fallbackSkipDirs[nl]; skip {
							continue
						}
					}
					var sz uint64
					var mt uint32
					var fl uint8
					if isDir {
						fl |= FlagIsDir | FlagSizeKnown
					}
					if info, ierr := de.Info(); ierr == nil {
						if !isDir {
							sz = uint64(max(0, info.Size()))
							fl |= FlagSizeKnown
						}
						if sec := info.ModTime().Unix(); sec > 0 {
							mt = uint32(sec)
						}
					}
					local = append(local, fallbackEntry{
						name:      name,
						nameLower: nl,
						dirPath:   dir,
						dirLower:  dirLower,
						size:      sz,
						mtime:     mt,
						flags:     fl,
						volume:    vol,
					})
					count.Add(1)
					if isDir {
						walk(filepath.Join(dir, name), depth+1)
					}
				}
			}
			walk(root, 0)
			found[i] = local
		}()
	}
	wg.Wait()

	if f.closed.Load() {
		return
	}
	entries := slices.Concat(found...)
	f.mu.Lock()
	if f.gen == gen {
		f.entries, f.scanned = entries, time.Now()
	}
	f.mu.Unlock()
}

func (f *FallbackIndex) Stats() (entries int, scanning bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.entries), f.done != nil
}

type fbCand struct {
	entry *fallbackEntry
	score uint32
}

// fbBetter reports whether a ranks STRICTLY BETTER than b under (sortField, sortAsc).
// Enforces strict weak ordering (fbBetter(x, x) == false) for all fields including ties!
func fbBetter(a, b fbCand, field SortField, asc bool) bool {
	if field == SortRelevance {
		if a.score != b.score {
			return a.score > b.score
		}
		if len(a.entry.nameLower) != len(b.entry.nameLower) {
			return len(a.entry.nameLower) < len(b.entry.nameLower)
		}
		if a.entry.mtime != b.entry.mtime {
			return a.entry.mtime > b.entry.mtime
		}
		return a.entry.nameLower < b.entry.nameLower
	}
	var cmp int
	switch field {
	case SortName:
		cmp = strings.Compare(a.entry.nameLower, b.entry.nameLower)
		if cmp == 0 {
			cmp = strings.Compare(a.entry.dirLower, b.entry.dirLower)
		}
	case SortPath:
		cmp = strings.Compare(a.entry.dirLower, b.entry.dirLower)
		if cmp == 0 {
			cmp = strings.Compare(a.entry.nameLower, b.entry.nameLower)
		}
	case SortSize:
		if a.entry.size < b.entry.size {
			cmp = -1
		} else if a.entry.size > b.entry.size {
			cmp = 1
		} else {
			cmp = strings.Compare(a.entry.nameLower, b.entry.nameLower)
		}
	case SortMtime:
		if a.entry.mtime < b.entry.mtime {
			cmp = -1
		} else if a.entry.mtime > b.entry.mtime {
			cmp = 1
		} else {
			cmp = strings.Compare(a.entry.nameLower, b.entry.nameLower)
		}
	}
	if asc {
		return cmp < 0
	}
	return cmp > 0
}

// fbTopKHeap is a min-heap whose root (index 0) is the WORST candidate among the Top-K.
type fbTopKHeap struct {
	items []fbCand
	field SortField
	asc   bool
}

func (h *fbTopKHeap) Len() int { return len(h.items) }
func (h *fbTopKHeap) Less(i, j int) bool {
	// Root = worst candidate: i is "less" (closer to root) when j is BETTER than i.
	return fbBetter(h.items[j], h.items[i], h.field, h.asc)
}
func (h *fbTopKHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *fbTopKHeap) Push(x any)    { h.items = append(h.items, x.(fbCand)) }
func (h *fbTopKHeap) Pop() any {
	n := len(h.items)
	v := h.items[n-1]
	h.items = h.items[:n-1]
	return v
}

// Search evaluates Everything-style filters over the fallback index using a bounded Top-K heap
// (zero per-comparison lowercase allocations and never pins a 250K backing array).
func (f *FallbackIndex) Search(req SearchReq) SearchResp {
	t0 := time.Now()
	terms := parseFallbackTerms(req.Query)

	f.mu.RLock()
	entries, building := f.entries, f.done != nil
	f.mu.RUnlock()

	limit := int(req.Limit)
	if limit <= 0 {
		limit = 50
	}
	offset := int(req.Offset)
	if offset < 0 {
		offset = 0
	}
	targetK := offset + limit
	if targetK > 5000 {
		targetK = 5000
	}

	var primary, primaryPath string
	for _, g := range terms {
		if len(g) == 1 && !g[0].neg && g[0].kind == fbSubstr {
			if !g[0].matchPath {
				if len(g[0].val) > len(primary) {
					primary = g[0].val
				}
			} else if strings.Trim(g[0].val, `\`) != "" {
				if len(g[0].val) > len(primaryPath) {
					primaryPath = g[0].val
				}
			}
		}
	}

	h := &fbTopKHeap{
		items: make([]fbCand, 0, min(targetK+1, 256)),
		field: req.SortField,
		asc:   req.SortAsc,
	}
	var total uint32
	for i := range entries {
		e := &entries[i]
		if !matchFallbackGroups(e, terms) {
			continue
		}
		total++
		var sc uint32
		if req.SortField == SortRelevance {
			switch {
			case primary != "":
				sc = scoreFallback(e.nameLower, primary, e.flags&FlagIsDir != 0)
			case primaryPath != "":
				sc = scoreFallbackPath(e.dirLower, e.nameLower, primaryPath, e.flags&FlagIsDir != 0)
			default:
				sc = e.mtime
			}
		}
		cand := fbCand{entry: e, score: sc}
		if len(h.items) < targetK {
			heap.Push(h, cand)
		} else if len(h.items) > 0 && fbBetter(cand, h.items[0], req.SortField, req.SortAsc) {
			h.items[0] = cand
			heap.Fix(h, 0)
		}
	}

	// Sort only the bounded Top-K slice (typically <= 300 items).
	sort.Slice(h.items, func(i, j int) bool {
		return fbBetter(h.items[i], h.items[j], req.SortField, req.SortAsc)
	})

	start := min(offset, len(h.items))
	end := min(start+limit, len(h.items))
	out := make([]SearchHit, 0, end-start)
	for _, c := range h.items[start:end] {
		e := c.entry
		out = append(out, SearchHit{
			Flags:   e.flags,
			Volume:  e.volume,
			Size:    e.size,
			Mtime:   e.mtime,
			Score:   c.score,
			Name:    e.name,
			DirPath: e.dirPath,
		})
	}

	state := SyncInSync
	if building {
		state = SyncBuilding
	}
	return SearchResp{
		TotalHits: total,
		SyncState: state,
		ElapsedUs: uint32(time.Since(t0).Microseconds()),
		Items:     out,
	}
}

type fbKind uint8

const (
	fbSubstr fbKind = iota
	fbWildcard
	fbExt
	fbFileOnly
	fbFolderOnly
	fbSizeMin
	fbSizeMax
	fbMtimeRange
	fbParent
)

type fbAtom struct {
	neg       bool
	kind      fbKind
	matchPath bool
	val       string
	exts      []string
	sizeBound uint64
	mtimeLo   uint32
	mtimeHi   uint32
}

// tokenizeFallback splits by whitespace while preserving `"quoted phrases with spaces"`.
func tokenizeFallback(q string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for _, r := range q {
		switch {
		case r == '"':
			inQuote = !inQuote
		case (r == ' ' || r == '\t' || r == '\n' || r == '\r') && !inQuote:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func parseFallbackTerms(q string) [][]fbAtom {
	fields := tokenizeFallback(q)
	var groups [][]fbAtom
	for _, tok := range fields {
		parts := strings.Split(tok, "|")
		var grp []fbAtom
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			var a fbAtom
			if strings.HasPrefix(p, "!") && len(p) > 1 {
				a.neg = true
				p = p[1:]
			}
			pl := strings.ToLower(p)
			switch {
			case pl == "file:":
				a.kind = fbFileOnly
			case pl == "folder:" || pl == "dir:":
				a.kind = fbFolderOnly
			case strings.HasPrefix(pl, "ext:"):
				a.kind = fbExt
				for _, e := range strings.FieldsFunc(pl[4:], func(r rune) bool { return r == ';' || r == ',' }) {
					e = strings.TrimPrefix(strings.TrimSpace(e), ".")
					if e != "" {
						a.exts = append(a.exts, "."+e)
					}
				}
			case strings.HasPrefix(pl, "parent:"):
				a.kind = fbParent
				a.val = strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(pl[7:]), "/", `\`), `\`)
			case strings.HasPrefix(pl, "path:"):
				v := strings.ReplaceAll(pl[5:], "/", `\`)
				a.matchPath = true
				a.val = v
				if strings.ContainsAny(v, "*?") {
					a.kind = fbWildcard
				} else {
					a.kind = fbSubstr
				}
			case strings.HasPrefix(pl, "dm:") || strings.HasPrefix(pl, "dc:"):
				if lo, hi, ok := parseFallbackDateRange(pl[3:]); ok {
					a.kind = fbMtimeRange
					a.mtimeLo = lo
					a.mtimeHi = hi
				} else {
					continue
				}
			case strings.HasPrefix(pl, "size:>"):
				if sz, ok := parseSimpleSize(pl[6:]); ok {
					a.kind = fbSizeMin
					a.sizeBound = sz
				} else {
					continue
				}
			case strings.HasPrefix(pl, "size:<"):
				if sz, ok := parseSimpleSize(pl[6:]); ok {
					a.kind = fbSizeMax
					a.sizeBound = sz
				} else {
					continue
				}
			default:
				v := pl
				if strings.ContainsAny(v, `\/`) {
					a.matchPath = true
					v = strings.ReplaceAll(v, "/", `\`)
				}
				a.val = v
				if strings.ContainsAny(v, "*?") {
					a.kind = fbWildcard
				} else {
					a.kind = fbSubstr
				}
			}
			grp = append(grp, a)
		}
		if len(grp) > 0 {
			groups = append(groups, grp)
		}
	}
	return groups
}

func parseFallbackDateRange(raw string) (lo, hi uint32, ok bool) {
	now := time.Now()
	nowU := uint32(max(0, now.Unix()))
	s := strings.TrimSpace(strings.ToLower(raw))
	localMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch s {
	case "today":
		return uint32(max(0, localMidnight.Unix())), 0, true
	case "yesterday":
		yest := localMidnight.Add(-24 * time.Hour)
		return uint32(max(0, yest.Unix())), uint32(max(0, localMidnight.Unix())), true
	case "thisweek", "7d", "lastweek":
		return nowU - min(nowU, 7*86400), 0, true
	case "thismonth", "30d", "lastmonth":
		return nowU - min(nowU, 30*86400), 0, true
	case "thisyear", "365d":
		return nowU - min(nowU, 365*86400), 0, true
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.ParseUint(strings.TrimSuffix(s, "d"), 10, 32); err == nil {
			d := uint32(n) * 86400
			return nowU - min(nowU, d), 0, true
		}
	}
	if strings.HasSuffix(s, "h") {
		if n, err := strconv.ParseUint(strings.TrimSuffix(s, "h"), 10, 32); err == nil {
			d := uint32(n) * 3600
			return nowU - min(nowU, d), 0, true
		}
	}
	return 0, 0, false
}

func parseSimpleSize(s string) (uint64, bool) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "="))
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(s[:i], 10, 64)
	if err != nil {
		return 0, false
	}
	switch strings.TrimSpace(s[i:]) {
	case "", "b":
		return n, true
	case "k", "kb":
		return n * 1024, true
	case "m", "mb":
		return n * 1024 * 1024, true
	case "g", "gb":
		return n * 1024 * 1024 * 1024, true
	}
	return 0, false
}

func wildcardMatchRunes(pat, text string) bool {
	pr := []rune(pat)
	tr := []rune(text)
	pi, ti := 0, 0
	starP, starT := -1, 0
	for ti < len(tr) {
		if pi < len(pr) && (pr[pi] == '?' || pr[pi] == tr[ti]) {
			pi++
			ti++
		} else if pi < len(pr) && pr[pi] == '*' {
			starP = pi
			pi++
			starT = ti
		} else if starP >= 0 {
			pi = starP + 1
			starT++
			ti = starT
		} else {
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

func matchFallbackGroups(e *fallbackEntry, groups [][]fbAtom) bool {
	for _, g := range groups {
		ok := false
		for _, a := range g {
			m := evalFallbackAtom(e, &a)
			if a.neg {
				m = !m
			}
			if m {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func evalFallbackAtom(e *fallbackEntry, a *fbAtom) bool {
	switch a.kind {
	case fbFileOnly:
		return e.flags&FlagIsDir == 0
	case fbFolderOnly:
		return e.flags&FlagIsDir != 0
	case fbExt:
		for _, ext := range a.exts {
			if strings.HasSuffix(e.nameLower, ext) {
				return true
			}
		}
		return false
	case fbParent:
		return strings.TrimRight(e.dirLower, `\`) == a.val
	case fbSizeMin:
		return e.flags&FlagIsDir == 0 && e.size >= a.sizeBound
	case fbSizeMax:
		return e.flags&FlagIsDir == 0 && e.size <= a.sizeBound
	case fbMtimeRange:
		if a.mtimeLo > 0 && e.mtime < a.mtimeLo {
			return false
		}
		if a.mtimeHi > 0 && e.mtime > a.mtimeHi {
			return false
		}
		return true
	case fbWildcard:
		if a.matchPath {
			return wildcardMatchRunes(a.val, joinFallbackPath(e.dirLower, e.nameLower))
		}
		return wildcardMatchRunes(a.val, e.nameLower)
	default:
		if a.matchPath {
			return fallbackPathContains(e.dirLower, e.nameLower, a.val)
		}
		return strings.Contains(e.nameLower, a.val)
	}
}

func scoreFallback(nameLower, primary string, isDir bool) uint32 {
	if primary == "" {
		if isDir {
			return 550
		}
		return 500
	}
	var sc uint32 = 500
	switch {
	case nameLower == primary:
		sc = 1000
	case strings.HasPrefix(nameLower, primary):
		sc = 850
	default:
		if idx := strings.Index(nameLower, primary); idx >= 0 {
			sc = 650 - uint32(min(idx, 100))
		}
	}
	sc -= uint32(min(len(nameLower), 80) / 2)
	if isDir {
		sc += 15
	}
	return sc
}

func joinFallbackPath(dir, name string) string {
	if strings.HasSuffix(dir, `\`) {
		return dir + name
	}
	return dir + `\` + name
}

// fallbackPathContains is a zero-allocation exact equivalent of
// strings.Contains(joinFallbackPath(dirLower, nameLower), needle).
func fallbackPathContains(dirLower, nameLower, needle string) bool {
	dirTrim := strings.TrimRight(dirLower, `\`)
	if lastSep := strings.LastIndexByte(needle, '\\'); lastSep >= 0 {
		prefixDir := needle[:lastSep]
		suffixName := needle[lastSep+1:]
		return (strings.HasSuffix(dirTrim, prefixDir) && strings.HasPrefix(nameLower, suffixName)) ||
			strings.Contains(dirTrim, needle)
	}
	return strings.Contains(nameLower, needle) || strings.Contains(dirTrim, needle)
}

// scoreFallbackPath mirrors Rust score_path so exact folder/file path queries rank #1,
// followed by relative-path suffix matches, direct children, and shallower descendants.
func scoreFallbackPath(dirLower, nameLower, needle string, isDir bool) uint32 {
	var dirBonus uint32
	if isDir {
		dirBonus = 15
	}
	needleEndsSlash := strings.HasSuffix(needle, `\`)
	needleTrim := strings.TrimRight(needle, `\`)
	dirTrim := strings.TrimRight(dirLower, `\`)
	full := joinFallbackPath(dirLower, nameLower)

	if !needleEndsSlash && full == needle {
		return 2000 + dirBonus
	}
	if needleTrim != "" && dirTrim == needleTrim {
		lenPen := uint32(min(len(nameLower), 80) / 2)
		return 1200 - lenPen + dirBonus
	}
	fullSlashes := uint32(strings.Count(full, `\`))
	if !needleEndsSlash && len(full) > len(needle) && strings.HasSuffix(full, needle) && full[len(full)-len(needle)-1] == '\\' {
		depthPen := min(fullSlashes*20, 200)
		lenPen := uint32(min(len(full), 120) / 2)
		return 1600 - depthPen - lenPen + dirBonus
	}
	if needleTrim != "" && len(dirTrim) > len(needleTrim) && strings.HasSuffix(dirTrim, needleTrim) && dirTrim[len(dirTrim)-len(needleTrim)-1] == '\\' {
		depthPen := min(fullSlashes*15, 150)
		lenPen := uint32(min(len(nameLower), 80) / 2)
		return 1050 - depthPen - lenPen + dirBonus
	}
	if strings.HasPrefix(full, needle) {
		extraDepth := uint32(strings.Count(full[len(needle):], `\`))
		depthPen := min(extraDepth*60, 420)
		lenPen := uint32(min(len(full), 160) / 2)
		return 900 - depthPen - lenPen + dirBonus
	}
	if pos := strings.Index(full, needle); pos >= 0 {
		boundary := pos == 0 || full[pos-1] == '\\'
		extraDepth := uint32(strings.Count(full[pos+len(needle):], `\`))
		lenPen := uint32(min(len(full), 160) / 2)
		if boundary {
			return 750 - min(extraDepth*50, 300) - lenPen + dirBonus
		}
		return 600 - min(extraDepth*50, 250) - lenPen + dirBonus
	}
	return 400 + dirBonus
}
