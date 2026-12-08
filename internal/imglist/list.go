//go:build windows

package imglist

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/imgcodec"
)

// Entry represents either a disk image file or an in-memory lazy-loaded gallery item
// (e.g., from Clipboard History, Formula preview, or Stitch Workbench).
type Entry struct {
	Key     string // stable unique key (normalized lowercase path for disk files, or synthetic ID)
	Path    string // non-empty for disk files
	Title   string // display filename / title
	Size    int64
	ModTime time.Time

	// Optional in-memory loaders when Path == ""
	Load    func() (*imgcodec.DecodedImage, error)
	LoadRaw func() ([]byte, error)
}

func (e Entry) IsDisk() bool { return e.Path != "" }

func normKey(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	return strings.ToLower(filepath.Clean(p))
}

func diskEntryFromInfo(fullPath string, name string, size int64, modTime time.Time) Entry {
	return Entry{
		Key:     normKey(fullPath),
		Path:    fullPath,
		Title:   name,
		Size:    size,
		ModTime: modTime,
	}
}

// Collection manages the ordered list of images, active index, sort order,
// and first-frame-first concurrent directory scanning.
type Collection struct {
	mu       sync.RWMutex
	entries  []Entry
	index    int
	dir      string // watched containing directory (empty for pure in-memory or multi-folder lists)
	sortBy   SortField
	sortDesc bool
	scanGen  uint64
}

func NewCollection(sortBy SortField, sortDesc bool) *Collection {
	return &Collection{sortBy: sortBy, sortDesc: sortDesc}
}

// OpenPath immediately seeds the collection with targetPath at index 0 (0ms blocking so the viewer
// decodes and paints frame 0 instantly!), then enumerates and sorts sibling images concurrently.
func (c *Collection) OpenPath(targetPath string, onDirReady func(dir string, count int)) {
	abs, err := filepath.Abs(strings.TrimSpace(targetPath))
	if err != nil {
		abs = targetPath
	}
	st, statErr := os.Stat(abs)
	if statErr == nil && st.IsDir() {
		c.openDirectoryAsync(abs, "", onDirReady)
		return
	}

	dir := filepath.Dir(abs)
	name := filepath.Base(abs)
	var sz int64
	var mt time.Time
	if statErr == nil {
		sz = st.Size()
		mt = st.ModTime()
	}

	c.mu.Lock()
	c.scanGen++
	gen := c.scanGen
	c.dir = dir
	c.entries = []Entry{diskEntryFromInfo(abs, name, sz, mt)}
	c.index = 0
	sortBy, sortDesc := c.sortBy, c.sortDesc
	c.mu.Unlock()

	targetKey := normKey(abs)
	go func() {
		scanned := scanDirectory(dir, sortBy, sortDesc)
		if len(scanned) == 0 {
			return
		}
		foundIdx := -1
		for i, e := range scanned {
			if e.Key == targetKey {
				foundIdx = i
				break
			}
		}
		if foundIdx < 0 {
			// Target might have an exotic extension not in IsSupportedPath yet; preserve it at index 0.
			scanned = append([]Entry{diskEntryFromInfo(abs, name, sz, mt)}, scanned...)
			foundIdx = 0
		}
		c.mu.Lock()
		if c.scanGen != gen {
			c.mu.Unlock()
			return
		}
		c.entries = scanned
		c.index = foundIdx
		count := len(scanned)
		c.mu.Unlock()

		if onDirReady != nil {
			onDirReady(dir, count)
		}
	}()
}

func (c *Collection) openDirectoryAsync(dir, selectKey string, onDirReady func(dir string, count int)) {
	c.mu.Lock()
	c.scanGen++
	gen := c.scanGen
	c.dir = dir
	c.entries = nil
	c.index = 0
	sortBy, sortDesc := c.sortBy, c.sortDesc
	c.mu.Unlock()

	go func() {
		scanned := scanDirectory(dir, sortBy, sortDesc)
		idx := 0
		if selectKey != "" {
			for i, e := range scanned {
				if e.Key == selectKey {
					idx = i
					break
				}
			}
		}
		c.mu.Lock()
		if c.scanGen != gen {
			c.mu.Unlock()
			return
		}
		c.entries = scanned
		c.index = idx
		count := len(scanned)
		c.mu.Unlock()

		if onDirReady != nil {
			onDirReady(dir, count)
		}
	}()
}

// OpenFiles loads one or more dropped/CLI file paths (a single file scans its containing folder).
func (c *Collection) OpenFiles(paths []string, onDirReady func(dir string, count int)) {
	var valid []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p != "" {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return
	}
	if len(valid) == 1 {
		c.OpenPath(valid[0], onDirReady)
		return
	}
	entries := make([]Entry, 0, len(valid))
	for _, p := range valid {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		st, err := os.Stat(abs)
		if err != nil || st.IsDir() {
			continue
		}
		entries = append(entries, diskEntryFromInfo(abs, filepath.Base(abs), st.Size(), st.ModTime()))
	}
	c.mu.Lock()
	c.scanGen++
	c.dir = ""
	c.entries = entries
	c.index = 0
	c.mu.Unlock()
	if onDirReady != nil {
		onDirReady("", len(entries))
	}
}

// OpenMemory loads an in-memory lazy gallery (Clipboard History / Formula / Stitch).
func (c *Collection) OpenMemory(entries []Entry, initialIdx int) {
	cp := make([]Entry, len(entries))
	copy(cp, entries)
	for i := range cp {
		if cp[i].Key == "" {
			if cp[i].Path != "" {
				cp[i].Key = normKey(cp[i].Path)
			} else {
				cp[i].Key = "mem:" + cp[i].Title + ":" + string(rune('0'+i%10))
			}
		}
	}
	if initialIdx < 0 || initialIdx >= len(cp) {
		initialIdx = 0
	}
	c.mu.Lock()
	c.scanGen++
	c.dir = ""
	c.entries = cp
	c.index = initialIdx
	c.mu.Unlock()
}

// RefreshDir re-scans the active watched directory while keeping the current image selected if it still exists.
func (c *Collection) RefreshDir(onDone func(changed bool, activeDeleted bool)) {
	c.mu.RLock()
	dir := c.dir
	sortBy, sortDesc := c.sortBy, c.sortDesc
	var curKey string
	oldIdx := c.index
	oldLen := len(c.entries)
	if oldIdx >= 0 && oldIdx < oldLen {
		curKey = c.entries[oldIdx].Key
	}
	gen := c.scanGen
	c.mu.RUnlock()

	if dir == "" {
		return
	}
	go func() {
		scanned := scanDirectory(dir, sortBy, sortDesc)
		newIdx := -1
		if curKey != "" {
			for i, e := range scanned {
				if e.Key == curKey {
					newIdx = i
					break
				}
			}
		}
		activeDeleted := curKey != "" && newIdx < 0
		if newIdx < 0 {
			if len(scanned) == 0 {
				newIdx = 0
			} else if oldIdx >= len(scanned) {
				newIdx = len(scanned) - 1
			} else {
				newIdx = oldIdx
			}
		}
		c.mu.Lock()
		if c.scanGen != gen || c.dir != dir {
			c.mu.Unlock()
			return
		}
		c.entries = scanned
		c.index = newIdx
		c.mu.Unlock()
		if onDone != nil {
			onDone(true, activeDeleted)
		}
	}()
}

func scanDirectory(dir string, sortBy SortField, sortDesc bool) []Entry {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !imgcodec.IsSupportedPath(name) {
			continue
		}
		var sz int64
		var mt time.Time
		if sortBy == SortSize || sortBy == SortDateModified {
			if fi, err := de.Info(); err == nil {
				sz = fi.Size()
				mt = fi.ModTime()
			}
		}
		out = append(out, diskEntryFromInfo(filepath.Join(dir, name), name, sz, mt))
	}
	SortEntries(out, sortBy, sortDesc)
	return out
}

func (c *Collection) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

func (c *Collection) Index() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.index
}

func (c *Collection) Dir() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dir
}

func (c *Collection) Current() (Entry, int, int, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := len(c.entries)
	if n == 0 || c.index < 0 || c.index >= n {
		return Entry{}, 0, n, false
	}
	return c.entries[c.index], c.index, n, true
}

func (c *Collection) At(idx int) (Entry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if idx < 0 || idx >= len(c.entries) {
		return Entry{}, false
	}
	return c.entries[idx], true
}

func (c *Collection) Snapshot() ([]Entry, int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cp := make([]Entry, len(c.entries))
	copy(cp, c.entries)
	return cp, c.index
}

// SliceRange copies entries in [start, end) into dst (reusing its backing array) and returns
// (slice, activeIndex, totalLen) under a single RLock with zero per-frame allocations.
func (c *Collection) SliceRange(start, end int, dst []Entry) ([]Entry, int, int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := len(c.entries)
	if start < 0 {
		start = 0
	}
	if end > n {
		end = n
	}
	if start >= end {
		return dst[:0], c.index, n
	}
	need := end - start
	if cap(dst) < need {
		dst = make([]Entry, need)
	} else {
		dst = dst[:need]
	}
	copy(dst, c.entries[start:end])
	return dst, c.index, n
}

// Move advances active index by delta with wrap-around (returns false if len <= 1).
func (c *Collection) Move(delta int) (Entry, int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.entries)
	if n <= 1 {
		if n == 1 {
			return c.entries[0], 0, false
		}
		return Entry{}, 0, false
	}
	next := ((c.index + delta) % n + n) % n
	if next == c.index {
		return c.entries[c.index], c.index, false
	}
	c.index = next
	return c.entries[next], next, true
}

func (c *Collection) SetIndex(idx int) (Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.entries)
	if n == 0 {
		return Entry{}, false
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	c.index = idx
	return c.entries[idx], true
}

func (c *Collection) SetSort(field SortField, desc bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sortBy = field
	c.sortDesc = desc
	if len(c.entries) <= 1 {
		return
	}
	curKey := c.entries[c.index].Key
	// Populate metadata lazily if sorting by size/date
	if field == SortSize || field == SortDateModified {
		for i := range c.entries {
			if c.entries[i].Path != "" && c.entries[i].ModTime.IsZero() {
				if fi, err := os.Stat(c.entries[i].Path); err == nil {
					c.entries[i].Size = fi.Size()
					c.entries[i].ModTime = fi.ModTime()
				}
			}
		}
	}
	SortEntries(c.entries, field, desc)
	for i, e := range c.entries {
		if e.Key == curKey {
			c.index = i
			break
		}
	}
}

// RemoveAt deletes an entry (e.g. after Recycle Bin delete) and keeps index clamped cleanly.
func (c *Collection) RemoveAt(idx int) (Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.entries)
	if idx < 0 || idx >= n {
		return Entry{}, false
	}
	c.entries = append(c.entries[:idx], c.entries[idx+1:]...)
	if len(c.entries) == 0 {
		c.index = 0
		return Entry{}, false
	}
	if c.index >= len(c.entries) {
		c.index = len(c.entries) - 1
	}
	return c.entries[c.index], true
}

// RemoveByPath removes the entry matching path (case-insensitive) and keeps the active index valid.
func (c *Collection) RemoveByPath(path string) bool {
	k := normKey(path)
	if k == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.Key == k {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			if len(c.entries) == 0 {
				c.index = 0
			} else if c.index >= len(c.entries) {
				c.index = len(c.entries) - 1
			} else if i < c.index {
				c.index--
			}
			return true
		}
	}
	return false
}

// RenameAt updates an entry's path & title in place after F2 rename.
func (c *Collection) RenameAt(idx int, newPath string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx < 0 || idx >= len(c.entries) {
		return
	}
	c.entries[idx].Path = newPath
	c.entries[idx].Title = filepath.Base(newPath)
	c.entries[idx].Key = normKey(newPath)
}
