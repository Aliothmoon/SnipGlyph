package launcher

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type usageRec struct {
	count    int
	lastUsed int64
}

// FrecencyStore tracks item usage frequency+recency (7-day half-life) and
// query-prefix muscle memory ("ch" -> Chrome) in SQLite, backed by an in-memory
// read cache so typing never touches disk.
type FrecencyStore struct {
	db     *sql.DB
	mu     sync.RWMutex
	usage  map[string]usageRec
	prefix map[string]map[string]usageRec // normQuery -> itemKey -> usageRec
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
	`); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &FrecencyStore{
		db:     db,
		usage:  make(map[string]usageRec, 256),
		prefix: make(map[string]map[string]usageRec, 128),
	}
	s.loadCache()
	return s, nil
}

func (s *FrecencyStore) Close() {
	if s != nil && s.db != nil {
		_ = s.db.Close()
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

	if s.db != nil {
		_, _ = s.db.Exec(
			`INSERT INTO usage(item_key, count, last_used) VALUES(?, 1, ?)
			 ON CONFLICT(item_key) DO UPDATE SET count = count + 1, last_used = excluded.last_used`,
			itemKey, now,
		)
		if normQ != "" {
			_, _ = s.db.Exec(
				`INSERT INTO prefix_bind(prefix, item_key, count, last_used) VALUES(?, ?, 1, ?)
				 ON CONFLICT(prefix, item_key) DO UPDATE SET count = count + 1, last_used = excluded.last_used`,
				normQ, itemKey, now,
			)
		}
	}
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

func normalizePrefix(q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if len(q) == 0 || len(q) > 24 {
		return ""
	}
	return q
}
