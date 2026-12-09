package launcher

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type usageRec struct {
	count    int
	lastUsed int64
}

// RecentRecord persists a launchable snapshot of a recently used item in SQLite.
type RecentRecord struct {
	Key        string
	ProviderID string
	Title      string
	Subtitle   string
	Target     string
	Args       string
	WorkDir    string
	IconPath   string
	IconKind   IconKind
	IsDir      bool
	Pinned     bool
	LastUsed   int64
	UseCount   int
}

// FrecencyStore tracks item usage frequency+recency (7-day half-life) and
// query-prefix muscle memory ("ch" -> Chrome) in SQLite, backed by an in-memory
// read cache so typing never touches disk.
const maxUnpinnedRecent = 64

type FrecencyStore struct {
	db     *sql.DB
	mu     sync.RWMutex
	usage  map[string]usageRec
	prefix map[string]map[string]usageRec // normQuery -> itemKey -> usageRec
	recent map[string]RecentRecord        // itemKey -> RecentRecord

	writeMu   sync.Mutex
	writeCh   chan func(*sql.Tx)
	writeDone chan struct{}
	closed    bool
}

func OpenFrecencyStore(path string) (*FrecencyStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA synchronous=NORMAL;
		CREATE TABLE IF NOT EXISTS usage (
			item_key TEXT PRIMARY KEY,
			count INTEGER NOT NULL,
			last_used INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS prefix_bind (
			prefix TEXT NOT NULL,
			item_key TEXT NOT NULL,
			count INTEGER NOT NULL,
			last_used INTEGER NOT NULL,
			PRIMARY KEY (prefix, item_key)
		);
		CREATE TABLE IF NOT EXISTS recent_items (
			item_key TEXT PRIMARY KEY,
			provider_id TEXT NOT NULL,
			title TEXT NOT NULL,
			subtitle TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '',
			args TEXT NOT NULL DEFAULT '',
			work_dir TEXT NOT NULL DEFAULT '',
			icon_path TEXT NOT NULL DEFAULT '',
			icon_kind INTEGER NOT NULL DEFAULT 0,
			is_dir INTEGER NOT NULL DEFAULT 0,
			pinned INTEGER NOT NULL DEFAULT 0,
			last_used INTEGER NOT NULL,
			use_count INTEGER NOT NULL DEFAULT 1
		);
	`); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &FrecencyStore{
		db:        db,
		usage:     make(map[string]usageRec, 256),
		prefix:    make(map[string]map[string]usageRec, 128),
		recent:    make(map[string]RecentRecord, 64),
		writeCh:   make(chan func(*sql.Tx), 256),
		writeDone: make(chan struct{}),
	}
	// Purge any legacy disk-file/transient records from recent_items; Recently Used is for apps & tools only.
	_, _ = db.Exec("DELETE FROM recent_items WHERE provider_id NOT IN (?, ?, ?, ?)",
		ProviderApps, ProviderSnipGlyph, ProviderShortcuts, ProviderSystem)
	s.loadCache()
	go s.writeLoop()
	return s, nil
}

func (s *FrecencyStore) writeLoop() {
	defer close(s.writeDone)
	for op := range s.writeCh {
		batch := []func(*sql.Tx){op}
	drain:
		for len(batch) < 64 {
			select {
			case next, ok := <-s.writeCh:
				if !ok {
					break drain
				}
				batch = append(batch, next)
			default:
				break drain
			}
		}
		if s.db == nil {
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			continue
		}
		for _, fn := range batch {
			fn(tx)
		}
		_ = tx.Commit()
	}
}

func (s *FrecencyStore) enqueueWrite(fn func(*sql.Tx)) {
	if s == nil || s.db == nil || fn == nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return
	}
	s.writeCh <- fn
}

func (s *FrecencyStore) Close() {
	if s == nil {
		return
	}
	s.writeMu.Lock()
	if !s.closed {
		s.closed = true
		if s.writeCh != nil {
			close(s.writeCh)
		}
	}
	s.writeMu.Unlock()
	if s.writeDone != nil {
		<-s.writeDone
	}
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
}

func (s *FrecencyStore) loadCache() {
	rows, err := s.db.Query(`SELECT item_key, count, last_used FROM usage`)
	if err == nil {
		for rows.Next() {
			var k string
			var r usageRec
			if rows.Scan(&k, &r.count, &r.lastUsed) == nil {
				s.usage[k] = r
			}
		}
		_ = rows.Close()
	}
	rows2, err := s.db.Query(`SELECT prefix, item_key, count, last_used FROM prefix_bind`)
	if err == nil {
		for rows2.Next() {
			var p, k string
			var r usageRec
			if rows2.Scan(&p, &k, &r.count, &r.lastUsed) == nil {
				m := s.prefix[p]
				if m == nil {
					m = make(map[string]usageRec, 4)
					s.prefix[p] = m
				}
				m[k] = r
			}
		}
		_ = rows2.Close()
	}
	rows3, err := s.db.Query(`SELECT item_key, provider_id, title, subtitle, target, args, work_dir, icon_path, icon_kind, is_dir, pinned, last_used, use_count FROM recent_items`)
	if err == nil {
		for rows3.Next() {
			var r RecentRecord
			var iconKind, isDir, pinned int
			if rows3.Scan(&r.Key, &r.ProviderID, &r.Title, &r.Subtitle, &r.Target, &r.Args, &r.WorkDir, &r.IconPath, &iconKind, &isDir, &pinned, &r.LastUsed, &r.UseCount) == nil {
				r.IconKind = IconKind(iconKind)
				r.IsDir = isDir != 0
				r.Pinned = pinned != 0
				s.recent[r.Key] = r
			}
		}
		_ = rows3.Close()
	}
}

// Record records a user selection for itemKey under the raw query string.
func (s *FrecencyStore) Record(rawQuery, itemKey string) {
	if s == nil || itemKey == "" {
		return
	}
	now := time.Now().Unix()
	normQ := normalizePrefix(rawQuery)

	s.mu.Lock()
	u := s.usage[itemKey]
	u.count++
	u.lastUsed = now
	s.usage[itemKey] = u

	if normQ != "" {
		m := s.prefix[normQ]
		if m == nil {
			m = make(map[string]usageRec, 2)
			s.prefix[normQ] = m
		}
		pr := m[itemKey]
		pr.count++
		pr.lastUsed = now
		m[itemKey] = pr
	}
	s.mu.Unlock()

	s.enqueueWrite(func(tx *sql.Tx) {
		_, _ = tx.Exec(
			`INSERT INTO usage(item_key, count, last_used) VALUES(?, 1, ?)
			 ON CONFLICT(item_key) DO UPDATE SET count = count + 1, last_used = excluded.last_used`,
			itemKey, now,
		)
		if normQ != "" {
			_, _ = tx.Exec(
				`INSERT INTO prefix_bind(prefix, item_key, count, last_used) VALUES(?, ?, 1, ?)
				 ON CONFLICT(prefix, item_key) DO UPDATE SET count = count + 1, last_used = excluded.last_used`,
				normQ, itemKey, now,
			)
		}
	})
}

// Bonus returns the combined Frecency (0..400) + Query-Prefix Binding (0..600) score boost.
func (s *FrecencyStore) Bonus(rawQuery, itemKey string) int {
	if s == nil || itemKey == "" {
		return 0
	}
	now := float64(time.Now().Unix())
	normQ := normalizePrefix(rawQuery)

	s.mu.RLock()
	u, hasU := s.usage[itemKey]
	var pr usageRec
	var hasP bool
	if normQ != "" {
		if m := s.prefix[normQ]; m != nil {
			pr, hasP = m[itemKey]
		}
	}
	s.mu.RUnlock()

	bonus := 0
	if hasU && u.count > 0 {
		days := math.Max(0, (now-float64(u.lastUsed))/86400.0)
		decay := math.Pow(0.5, days/7.0)
		frec := 80.0 * math.Log(1.0+float64(u.count)) * decay
		if frec > 400 {
			frec = 400
		}
		bonus += int(frec)
	}
	if hasP && pr.count > 0 {
		if pr.count >= 2 {
			bonus += 600
		} else {
			bonus += 300
		}
	}
	return bonus
}

// TopRecentKeys returns up to limit recently/frequently used item keys for empty-state suggestions.
func (s *FrecencyStore) TopRecentKeys(limit int) []string {
	if s == nil || limit <= 0 {
		return nil
	}
	now := float64(time.Now().Unix())
	type scored struct {
		key string
		val float64
	}
	s.mu.RLock()
	arr := make([]scored, 0, len(s.usage))
	for k, u := range s.usage {
		days := math.Max(0, (now-float64(u.lastUsed))/86400.0)
		val := float64(u.count) * math.Pow(0.5, days/7.0)
		arr = append(arr, scored{key: k, val: val})
	}
	s.mu.RUnlock()

	// Partial selection sort for tiny limit (<= 16)
	for i := 0; i < len(arr) && i < limit; i++ {
		best := i
		for j := i + 1; j < len(arr); j++ {
			if arr[j].val > arr[best].val {
				best = j
			}
		}
		arr[i], arr[best] = arr[best], arr[i]
	}
	if len(arr) > limit {
		arr = arr[:limit]
	}
	out := make([]string, len(arr))
	for i, a := range arr {
		out[i] = a.key
	}
	return out
}

// RecordRecent persists a launchable item snapshot into the Recent Items table.
func (s *FrecencyStore) RecordRecent(rec RecentRecord) {
	if s == nil || rec.Key == "" || rec.Title == "" {
		return
	}
	now := rec.LastUsed
	if now <= 0 {
		now = time.Now().Unix()
	}

	s.mu.Lock()
	prev, exists := s.recent[rec.Key]
	if exists {
		rec.Pinned = prev.Pinned
		rec.UseCount = prev.UseCount + 1
	} else if rec.UseCount <= 0 {
		rec.UseCount = 1
	}
	rec.LastUsed = now
	s.recent[rec.Key] = rec
	var evicted []string
	// Keep all pinned entries plus at most maxUnpinnedRecent unpinned entries so empty-query
	// sorting and SQLite storage stay O(1) bounded forever.
	if len(s.recent) > maxUnpinnedRecent {
		type unpinned struct {
			key      string
			lastUsed int64
			useCount int
		}
		var list []unpinned
		for k, v := range s.recent {
			if !v.Pinned {
				list = append(list, unpinned{key: k, lastUsed: v.LastUsed, useCount: v.UseCount})
			}
		}
		if len(list) > maxUnpinnedRecent {
			sort.Slice(list, func(i, j int) bool {
				if list[i].lastUsed != list[j].lastUsed {
					return list[i].lastUsed > list[j].lastUsed
				}
				return list[i].useCount > list[j].useCount
			})
			for _, drop := range list[maxUnpinnedRecent:] {
				delete(s.recent, drop.key)
				evicted = append(evicted, drop.key)
			}
		}
	}
	s.mu.Unlock()

	recCopy := rec
	isDirInt := 0
	if recCopy.IsDir {
		isDirInt = 1
	}
	pinnedInt := 0
	if recCopy.Pinned {
		pinnedInt = 1
	}
	s.enqueueWrite(func(tx *sql.Tx) {
		_, _ = tx.Exec(`
			INSERT INTO recent_items(item_key, provider_id, title, subtitle, target, args, work_dir, icon_path, icon_kind, is_dir, pinned, last_used, use_count)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(item_key) DO UPDATE SET
				provider_id = excluded.provider_id,
				title = excluded.title,
				subtitle = excluded.subtitle,
				target = excluded.target,
				args = excluded.args,
				work_dir = excluded.work_dir,
				icon_path = excluded.icon_path,
				icon_kind = excluded.icon_kind,
				is_dir = excluded.is_dir,
				last_used = excluded.last_used,
				use_count = recent_items.use_count + 1
		`, recCopy.Key, recCopy.ProviderID, recCopy.Title, recCopy.Subtitle, recCopy.Target, recCopy.Args, recCopy.WorkDir, recCopy.IconPath, int(recCopy.IconKind), isDirInt, pinnedInt, recCopy.LastUsed, recCopy.UseCount)
		for _, k := range evicted {
			_, _ = tx.Exec(`DELETE FROM recent_items WHERE item_key = ?`, k)
		}
	})
}

// RecentItems returns up to limit recent items sorted by Pinned DESC, LastUsed DESC,
// along with the total number of stored recent entries.
func (s *FrecencyStore) RecentItems(limit int) ([]RecentRecord, int) {
	if s == nil {
		return nil, 0
	}
	s.mu.RLock()
	total := len(s.recent)
	arr := make([]RecentRecord, 0, total)
	for _, r := range s.recent {
		arr = append(arr, r)
	}
	s.mu.RUnlock()

	sort.Slice(arr, func(i, j int) bool {
		if arr[i].Pinned != arr[j].Pinned {
			return arr[i].Pinned
		}
		if arr[i].LastUsed != arr[j].LastUsed {
			return arr[i].LastUsed > arr[j].LastUsed
		}
		return arr[i].UseCount > arr[j].UseCount
	})
	if limit > 0 && len(arr) > limit {
		arr = arr[:limit]
	}
	return arr, total
}

// TogglePinRecent flips the pinned state of a recent item and returns the new state.
func (s *FrecencyStore) TogglePinRecent(itemKey string) bool {
	if s == nil || itemKey == "" {
		return false
	}
	s.mu.Lock()
	rec, ok := s.recent[itemKey]
	if !ok {
		s.mu.Unlock()
		return false
	}
	rec.Pinned = !rec.Pinned
	s.recent[itemKey] = rec
	pinned := rec.Pinned
	s.mu.Unlock()

	pInt := 0
	if pinned {
		pInt = 1
	}
	s.enqueueWrite(func(tx *sql.Tx) {
		_, _ = tx.Exec(`UPDATE recent_items SET pinned = ? WHERE item_key = ?`, pInt, itemKey)
	})
	return pinned
}

// RemoveRecent deletes an entry from the Recent Items list.
func (s *FrecencyStore) RemoveRecent(itemKey string) {
	if s == nil || itemKey == "" {
		return
	}
	s.mu.Lock()
	delete(s.recent, itemKey)
	s.mu.Unlock()
	s.enqueueWrite(func(tx *sql.Tx) {
		_, _ = tx.Exec(`DELETE FROM recent_items WHERE item_key = ?`, itemKey)
	})
}

// PruneMissingLocalTargets drops stale local .lnk/.exe entries from recent_items
// when the underlying file has been uninstalled or deleted. Safe to run off the UI thread.
func (s *FrecencyStore) PruneMissingLocalTargets() {
	if s == nil {
		return
	}
	s.mu.RLock()
	candidates := make([]RecentRecord, 0, len(s.recent))
	for _, r := range s.recent {
		if r.ProviderID == ProviderApps || r.ProviderID == ProviderShortcuts {
			if r.Target != "" && !IsURLLikeTarget(r.Target) && isSafeLocalPath(r.Target) {
				candidates = append(candidates, r)
			}
		}
	}
	s.mu.RUnlock()

	var missing []string
	for _, r := range candidates {
		if _, err := os.Stat(r.Target); os.IsNotExist(err) {
			missing = append(missing, r.Key)
		}
	}
	if len(missing) == 0 {
		return
	}
	s.mu.Lock()
	for _, k := range missing {
		delete(s.recent, k)
	}
	s.mu.Unlock()
	s.enqueueWrite(func(tx *sql.Tx) {
		for _, k := range missing {
			_, _ = tx.Exec(`DELETE FROM recent_items WHERE item_key = ?`, k)
		}
	})
}

func normalizePrefix(q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if len(q) == 0 || len(q) > 24 {
		return ""
	}
	return q
}
