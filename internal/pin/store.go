package pin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgio"
	_ "SnipGlyph/internal/sqlite" // registers the "sqlite" driver
)

// FileName is the SQLite database file inside SnipGlyph's data directory.
const FileName = "pins.db"

// Store persists pin groups, unclosed pins, closed history, and internal media blobs.
type Store struct {
	mu      sync.Mutex
	db      *sql.DB
	blobDir string
	blobSeq atomic.Int64
	maxHist int      // per-group closed pin cap (default 100; 0 disables history)
	writing sync.Map // blob path -> chan struct{}, closed when SaveImage has written it
}

// OpenStore opens or creates pins.db and its adjacent pin_blobs directory.
func OpenStore(dbPath string, maxHistoryPerGroup int) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, err
	}
	blobDir := filepath.Join(filepath.Dir(dbPath), "pin_blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(33554432)&_pragma=cache_size(-4000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	schema := `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS pin_groups (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	color_hex TEXT NOT NULL DEFAULT '#0485F7',
	sort_order INTEGER NOT NULL DEFAULT 0,
	is_default INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS pins (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	group_id INTEGER NOT NULL,
	kind TEXT NOT NULL,
	state TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 100,
	y INTEGER NOT NULL DEFAULT 100,
	width INTEGER NOT NULL DEFAULT 300,
	height INTEGER NOT NULL DEFAULT 200,
	zoom REAL NOT NULL DEFAULT 1.0,
	opacity REAL NOT NULL DEFAULT 1.0,
	topmost INTEGER NOT NULL DEFAULT 1,
	locked INTEGER NOT NULL DEFAULT 0,
	shadow INTEGER NOT NULL DEFAULT 1,
	ignore_fmt INTEGER NOT NULL DEFAULT 0,
	alpha_mode INTEGER NOT NULL DEFAULT 0,
	transform_json TEXT NOT NULL DEFAULT '{}',
	text_body TEXT NOT NULL DEFAULT '',
	html_body TEXT NOT NULL DEFAULT '',
	blob_path TEXT NOT NULL DEFAULT '',
	annot_json TEXT NOT NULL DEFAULT '',
	files_json TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL,
	closed_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_pins_group_state ON pins(group_id, state, closed_at DESC);
CREATE INDEX IF NOT EXISTS idx_pins_group_state_created ON pins(group_id, state, created_at DESC);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init pin schema: %w", err)
	}
	// Seamless migration for pre-existing pins.db created before annot_json was added.
	_, _ = db.Exec(`ALTER TABLE pins ADD COLUMN annot_json TEXT NOT NULL DEFAULT ''`)

	if maxHistoryPerGroup < 0 {
		maxHistoryPerGroup = 100
	}
	st := &Store{db: db, blobDir: blobDir, maxHist: maxHistoryPerGroup}
	if err := st.ensureDefaultGroup(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.writing.Range(func(path, _ any) bool {
		s.waitBlob(path.(string))
		return true
	})
	return s.db.Close()
}

func (s *Store) BlobDir() string { return s.blobDir }

func (s *Store) ensureDefaultGroup() error {
	var cnt int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pin_groups WHERE is_default = 1`).Scan(&cnt); err != nil {
		return err
	}
	if cnt > 0 {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO pin_groups(name, color_hex, sort_order, is_default, created_at) VALUES(?, ?, 0, 1, ?)`, i18n.Tr("默认分组"), "#0485F7", time.Now().UnixMilli(),
	)
	return err
}

// SetMaxHistory updates the per-group closed history cap and immediately purges excess old records.

// SaveBlob writes binary payload bytes into the internal pin_blobs folder (so dynamic pins survive source deletion).
func (s *Store) SaveBlob(ext string, data []byte) (string, error) {
	if ext == "" {
		ext = ".bin"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	p := s.newBlobPath(ext)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

func (s *Store) newBlobPath(ext string) string {
	// The sequence number keeps names apart within one tick of Windows' clock.
	return filepath.Join(s.blobDir, fmt.Sprintf("pin_%d%s", time.Now().UnixNano()+s.blobSeq.Add(1), ext))
}

// SaveImage returns the path of a new PNG blob, which it writes in the background.
func (s *Store) SaveImage(img *image.NRGBA) string {
	path := s.newBlobPath(".png")
	done := make(chan struct{})
	s.writing.Store(path, done)
	go func() {
		defer close(done)
		defer s.writing.Delete(path)
		data, err := imgio.EncodePNG(img, imgio.Fast)
		if err == nil {
			err = os.WriteFile(path, data, 0o644)
		}
		if err != nil {
			slog.Warn("pin image not saved", "path", path, "err", err)
		}
	}()
	return path
}

// LoadImage reads an image blob, once it is written.
func (s *Store) LoadImage(path string) (*image.NRGBA, error) {
	s.waitBlob(path)
	return loadImageFile(path)
}

// RemoveBlob deletes a blob, once it is written.
func (s *Store) RemoveBlob(path string) {
	s.waitBlob(path)
	_ = os.Remove(path)
}

func (s *Store) waitBlob(path string) {
	if done, ok := s.writing.Load(path); ok {
		<-done.(chan struct{})
	}
}

func loadImageFile(path string) (*image.NRGBA, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return imgio.Decode(data)
}

// Groups returns all pin groups ordered by sortMode with live unclosed/total counts (X/Y badge).
func (s *Store) Groups(sortMode string) ([]PinGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orderBy := "sort_order ASC, id ASC"
	switch sortMode {
	case "created_asc":
		orderBy = "created_at ASC"
	case "created_desc":
		orderBy = "created_at DESC"
	case "name_asc":
		orderBy = "name COLLATE NOCASE ASC"
	case "name_desc":
		orderBy = "name COLLATE NOCASE DESC"
	}
	q := fmt.Sprintf(`
SELECT g.id, g.name, g.color_hex, g.sort_order, g.is_default, g.created_at,
  (SELECT COUNT(*) FROM pins p WHERE p.group_id = g.id AND p.state IN ('open','hidden')) AS unclosed,
  (SELECT COUNT(*) FROM pins p WHERE p.group_id = g.id AND p.state IN ('open','hidden','closed')) AS total
FROM pin_groups g ORDER BY %s`, orderBy)
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PinGroup
	for rows.Next() {
		var g PinGroup
		var isDef int
		var createdMs int64
		if err := rows.Scan(&g.ID, &g.Name, &g.ColorHex, &g.SortOrder, &isDef, &createdMs, &g.UnclosedCount, &g.TotalCount); err != nil {
			return nil, err
		}
		g.IsDefault = isDef != 0
		g.CreatedAt = time.UnixMilli(createdMs)
		out = append(out, g)
	}
	return out, rows.Err()
}

// DefaultGroupID returns the ID of the built-in default group.
func (s *Store) DefaultGroupID() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	_ = s.db.QueryRow(`SELECT id FROM pin_groups WHERE is_default = 1 LIMIT 1`).Scan(&id)
	return id
}

// CreateGroup adds a new unique-named pin group.
func (s *Store) CreateGroup(name, colorHex string) (PinGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return PinGroup{}, errors.New("group name cannot be empty")
	}
	if colorHex == "" {
		colorHex = "#0485F7"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxOrd int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM pin_groups`).Scan(&maxOrd)
	now := time.Now()
	res, err := s.db.Exec(
		`INSERT INTO pin_groups(name, color_hex, sort_order, is_default, created_at) VALUES(?, ?, ?, 0, ?)`,
		name, colorHex, maxOrd+1, now.UnixMilli(),
	)
	if err != nil {
		return PinGroup{}, err
	}
	id, _ := res.LastInsertId()
	return PinGroup{ID: id, Name: name, ColorHex: colorHex, SortOrder: maxOrd + 1, CreatedAt: now}, nil
}

// UpdateGroup renames/recolors a pin group (works on default group too).

// ReorderGroups persists manual drag order of group IDs.

// ClearGroup deletes all active and closed pins in groupID while preserving the group itself.

// DeleteGroup removes a non-default group. If migrateToID > 0, migrates BOTH unclosed pins
// AND closed history to migrateToID; otherwise deletes them permanently.
func (s *Store) DeleteGroup(groupID, migrateToID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var isDef int
	if err := s.db.QueryRow(`SELECT is_default FROM pin_groups WHERE id = ?`, groupID).Scan(&isDef); err != nil {
		return err
	}
	if isDef != 0 {
		return errors.New("cannot delete default pin group")
	}
	if migrateToID > 0 && migrateToID != groupID {
		if _, err := s.db.Exec(`UPDATE pins SET group_id = ? WHERE group_id = ?`, migrateToID, groupID); err != nil {
			return err
		}
		s.pruneClosedLocked(migrateToID)
	} else {
		s.deleteBlobsForQueryLocked(`SELECT blob_path FROM pins WHERE group_id = ?`, groupID)
		if _, err := s.db.Exec(`DELETE FROM pins WHERE group_id = ?`, groupID); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`DELETE FROM pin_groups WHERE id = ?`, groupID)
	return err
}

// SavePin inserts or updates a pin record. Window pins are intentionally NOT persisted.
func (s *Store) SavePin(rec *PinRecord) error {
	if rec == nil || rec.Kind == KindWindow {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.GroupID == 0 {
		_ = s.db.QueryRow(`SELECT id FROM pin_groups WHERE is_default = 1 LIMIT 1`).Scan(&rec.GroupID)
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}
	trJSON, _ := json.Marshal(rec.Transform)
	filesJSON, _ := json.Marshal(rec.Files)
	var closedMs int64
	if !rec.ClosedAt.IsZero() {
		closedMs = rec.ClosedAt.UnixMilli()
	}

	if rec.ID == 0 {
		res, err := s.db.Exec(`
INSERT INTO pins(group_id, kind, state, title, x, y, width, height, zoom, opacity, topmost, locked, shadow, ignore_fmt, alpha_mode, transform_json, text_body, html_body, blob_path, annot_json, files_json, created_at, closed_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			rec.GroupID, string(rec.Kind), string(rec.State), rec.Title,
			rec.X, rec.Y, rec.Width, rec.Height, rec.Zoom, rec.Opacity,
			b2i(rec.TopMost), b2i(rec.Locked), b2i(rec.Shadow), b2i(rec.IgnoreFmt),
			int(rec.AlphaMode), string(trJSON), rec.TextBody, rec.HTMLBody, rec.BlobPath, rec.AnnotJSON, string(filesJSON),
			rec.CreatedAt.UnixMilli(), closedMs,
		)
		if err != nil {
			return err
		}
		rec.ID, _ = res.LastInsertId()
	} else {
		_, err := s.db.Exec(`
UPDATE pins SET group_id=?, state=?, title=?, x=?, y=?, width=?, height=?, zoom=?, opacity=?,
  topmost=?, locked=?, shadow=?, ignore_fmt=?, alpha_mode=?, transform_json=?, text_body=?, html_body=?, blob_path=?, annot_json=?, files_json=?, closed_at=?
WHERE id=?`,
			rec.GroupID, string(rec.State), rec.Title,
			rec.X, rec.Y, rec.Width, rec.Height, rec.Zoom, rec.Opacity,
			b2i(rec.TopMost), b2i(rec.Locked), b2i(rec.Shadow), b2i(rec.IgnoreFmt),
			int(rec.AlphaMode), string(trJSON), rec.TextBody, rec.HTMLBody, rec.BlobPath, rec.AnnotJSON, string(filesJSON), closedMs, rec.ID,
		)
		if err != nil {
			return err
		}
	}
	if rec.State == StateClosed {
		s.pruneClosedLocked(rec.GroupID)
	}
	return nil
}

// DestroyPin permanently removes pin id and its blob from disk.
func (s *Store) DestroyPin(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteBlobsForQueryLocked(`SELECT blob_path FROM pins WHERE id = ?`, id)
	_, err := s.db.Exec(`DELETE FROM pins WHERE id = ?`, id)
	return err
}

// ListUnclosed returns all open/hidden pins in groupID.
func (s *Store) ListUnclosed(groupID int64) ([]PinRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryPinsLocked(`SELECT id, group_id, kind, state, title, x, y, width, height, zoom, opacity, topmost, locked, shadow, ignore_fmt, alpha_mode, transform_json, text_body, html_body, blob_path, annot_json, files_json, created_at, closed_at FROM pins WHERE group_id = ? AND state IN ('open','hidden') ORDER BY id ASC`, groupID)
}

// PopLastClosed retrieves and re-opens the next closed pin in groupID according to restoreByCreated.
func (s *Store) PopLastClosed(groupID int64, restoreByCreated bool) (PinRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	order := "closed_at DESC, id DESC"
	if restoreByCreated {
		order = "created_at DESC, id DESC"
	}
	list, err := s.queryPinsLocked(fmt.Sprintf(`SELECT id, group_id, kind, state, title, x, y, width, height, zoom, opacity, topmost, locked, shadow, ignore_fmt, alpha_mode, transform_json, text_body, html_body, blob_path, annot_json, files_json, created_at, closed_at FROM pins WHERE group_id = ? AND state = 'closed' ORDER BY %s LIMIT 1`, order), groupID)
	if err != nil || len(list) == 0 {
		return PinRecord{}, false, err
	}
	rec := list[0]
	rec.State = StateOpen
	rec.ClosedAt = time.Time{}
	_, err = s.db.Exec(`UPDATE pins SET state = 'open', closed_at = 0 WHERE id = ?`, rec.ID)
	return rec, true, err
}

// TransitionUnclosedToClosed runs on startup when "启动时恢复未关闭的贴图" is OFF.
func (s *Store) TransitionUnclosedToClosed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE pins SET state = 'closed', closed_at = ? WHERE state IN ('open','hidden')`, time.Now().UnixMilli())
	return err
}

// ClearAllClosedHistory purges closed pin history across ALL groups (Tray -> 清除记录).

func (s *Store) pruneClosedLocked(groupID int64) {
	if s.maxHist == 0 {
		s.deleteBlobsForQueryLocked(`SELECT blob_path FROM pins WHERE group_id = ? AND state = 'closed'`, groupID)
		_, _ = s.db.Exec(`DELETE FROM pins WHERE group_id = ? AND state = 'closed'`, groupID)
		return
	}
	// Eviction ALWAYS deletes earliest-closed items regardless of restore order.
	rows, err := s.db.Query(`SELECT id, blob_path FROM pins WHERE group_id = ? AND state = 'closed' ORDER BY closed_at DESC, id DESC LIMIT -1 OFFSET ?`, groupID, s.maxHist)
	if err != nil {
		return
	}
	type victim struct {
		id   int64
		blob string
	}
	var victims []victim
	for rows.Next() {
		var v victim
		if rows.Scan(&v.id, &v.blob) == nil {
			victims = append(victims, v)
		}
	}
	_ = rows.Close()
	for _, v := range victims {
		if v.blob != "" {
			s.RemoveBlob(v.blob)
		}
		_, _ = s.db.Exec(`DELETE FROM pins WHERE id = ?`, v.id)
	}
}

func (s *Store) deleteBlobsForQueryLocked(query string, args ...any) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return
	}
	var paths []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil && p != "" {
			paths = append(paths, p)
		}
	}
	_ = rows.Close()
	for _, p := range paths {
		s.RemoveBlob(p)
	}
}

func (s *Store) queryPinsLocked(query string, args ...any) ([]PinRecord, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PinRecord
	for rows.Next() {
		var rec PinRecord
		var kindStr, stateStr, trJSON, filesJSON string
		var top, lock, shad, ign, alphaMode int
		var createdMs, closedMs int64
		if err := rows.Scan(
			&rec.ID, &rec.GroupID, &kindStr, &stateStr, &rec.Title,
			&rec.X, &rec.Y, &rec.Width, &rec.Height, &rec.Zoom, &rec.Opacity,
			&top, &lock, &shad, &ign, &alphaMode,
			&trJSON, &rec.TextBody, &rec.HTMLBody, &rec.BlobPath, &rec.AnnotJSON, &filesJSON,
			&createdMs, &closedMs,
		); err != nil {
			return nil, err
		}
		rec.Kind = PinKind(kindStr)
		rec.State = PinState(stateStr)
		rec.TopMost = top != 0
		rec.Locked = lock != 0
		rec.Shadow = shad != 0
		rec.IgnoreFmt = ign != 0
		rec.AlphaMode = AlphaMode(alphaMode)
		_ = json.Unmarshal([]byte(trJSON), &rec.Transform)
		_ = json.Unmarshal([]byte(filesJSON), &rec.Files)
		rec.CreatedAt = time.UnixMilli(createdMs)
		if closedMs > 0 {
			rec.ClosedAt = time.UnixMilli(closedMs)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
