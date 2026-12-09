//go:build windows

package filesearch

import (
	"os"
	"path/filepath"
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
	mu       sync.RWMutex
	folders  []string
	entries  []fallbackEntry
	scanning atomic.Bool
	lastScan time.Time
}

const maxFallbackEntries = 250_000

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

func (f *FallbackIndex) SetFolders(folders []string) {
	f.mu.Lock()
	if len(folders) == 0 {
		f.folders = defaultFallbackFolders()
	} else {
		f.folders = append([]string(nil), folders...)
	}
	f.mu.Unlock()
}

func (f *FallbackIndex) StartAsync() {
	if !f.scanning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer f.scanning.Store(false)
		f.ScanNow()
	}()
}

// ScanNow synchronously walks configured folders into the in-memory index.
func (f *FallbackIndex) ScanNow() {
	f.mu.RLock()
	roots := append([]string(nil), f.folders...)
	f.mu.RUnlock()

	var collected []fallbackEntry
	var mu sync.Mutex
	var wg sync.WaitGroup
	var count atomic.Int32

	for _, root := range roots {
		root := root
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local []fallbackEntry
			var walk func(dir string, depth int)
			walk = func(dir string, depth int) {
				if depth > 10 || int(count.Load()) >= maxFallbackEntries {
					return
				}
				dents, err := os.ReadDir(dir)
				if err != nil {
					return
				}
				dirLower := strings.ToLower(dir)
				var vol byte
				if len(dir) >= 2 && dir[1] == ':' {
					vol = strings.ToUpper(dir[:1])[0]
				}
				for _, de := range dents {
					if int(count.Load()) >= maxFallbackEntries {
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
						fl |= FlagIsDir
					}
					if info, ierr := de.Info(); ierr == nil {
						if !isDir && info.Size() > 0 {
							sz = uint64(info.Size())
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
			mu.Lock()
			collected = append(collected, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()

	f.mu.Lock()
	f.entries = collected
	f.lastScan = time.Now()
	f.mu.Unlock()
}

func (f *FallbackIndex) Stats() (entries int, scanning bool) {
	f.mu.RLock()
	entries = len(f.entries)
	f.mu.RUnlock()
	return entries, f.scanning.Load()
}

// Search evaluates core Everything-style filters over the fallback index.
func (f *FallbackIndex) Search(req SearchReq) SearchResp {
	t0 := time.Now()
	terms := parseFallbackTerms(req.Query)

	f.mu.RLock()
	entries := f.entries
	f.mu.RUnlock()

	limit := int(req.Limit)
	if limit <= 0 {
		limit = 50
	}
	maxCollect := int(req.Offset) + limit*4
	if maxCollect < 200 {
		maxCollect = 200
	}
	if maxCollect > 4000 {
		maxCollect = 4000
	}

	var primary string
	for _, g := range terms {
		if len(g) == 1 && !g[0].neg && g[0].kind == fbSubstr && !g[0].matchPath {
			if len(g[0].val) > len(primary) {
				primary = g[0].val
			}
		}
	}

	hits := make([]SearchHit, 0, min(maxCollect, 128))
	var total uint32
	for i := range entries {
		e := &entries[i]
		if !matchFallbackGroups(e, terms) {
			continue
		}
		total++
		if len(hits) < maxCollect {
			hits = append(hits, SearchHit{
				Flags:   e.flags,
				Volume:  e.volume,
				Size:    e.size,
				Mtime:   e.mtime,
				Score:   scoreFallback(e.nameLower, primary, e.flags&FlagIsDir != 0),
				Name:    e.name,
				DirPath: e.dirPath,
			})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		a, b := &hits[i], &hits[j]
		var less bool
		switch req.SortField {
		case SortName:
			less = strings.ToLower(a.Name) < strings.ToLower(b.Name)
		case SortPath:
			less = strings.ToLower(a.DirPath) < strings.ToLower(b.DirPath)
		case SortSize:
			less = a.Size < b.Size
		case SortMtime:
			less = a.Mtime < b.Mtime
		default:
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			return len(a.Name) < len(b.Name)
		}
		if req.SortAsc {
			return less
		}
		return !less
	})

	start := int(req.Offset)
	if start > len(hits) {
		start = len(hits)
	}
	end := start + limit
	if end > len(hits) {
		end = len(hits)
	}
	state := SyncInSync
	if f.scanning.Load() {
		state = SyncBuilding
	}
	return SearchResp{
		TotalHits: total,
		SyncState: state,
		ElapsedUs: uint32(time.Since(t0).Microseconds()),
		Items:     hits[start:end],
	}
}

type fbKind uint8

const (
	fbSubstr fbKind = iota
	fbExt
	fbFileOnly
	fbFolderOnly
	fbSizeMin
	fbSizeMax
)

type fbAtom struct {
	neg       bool
	kind      fbKind
	matchPath bool
	val       string
	exts      []string
	sizeBound uint64
}

func parseFallbackTerms(q string) [][]fbAtom {
	fields := strings.Fields(q)
	var groups [][]fbAtom
	for _, tok := range fields {
		parts := strings.Split(tok, "|")
		var grp []fbAtom
		for _, p := range parts {
			p = strings.TrimSpace(strings.ReplaceAll(p, `"`, ""))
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
			case strings.HasPrefix(pl, "path:"):
				a.kind = fbSubstr
				a.matchPath = true
				a.val = strings.ReplaceAll(pl[5:], "/", `\`)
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
				a.kind = fbSubstr
				if strings.ContainsAny(pl, `\/`) {
					a.matchPath = true
					a.val = strings.ReplaceAll(pl, "/", `\`)
				} else {
					a.val = pl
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
	case fbSizeMin:
		return e.flags&FlagIsDir == 0 && e.size >= a.sizeBound
	case fbSizeMax:
		return e.flags&FlagIsDir == 0 && e.size <= a.sizeBound
	default:
		if a.matchPath {
			return strings.Contains(e.dirLower+`\`+e.nameLower, a.val)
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
