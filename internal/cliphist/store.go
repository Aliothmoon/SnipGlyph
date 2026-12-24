package cliphist

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "SnipGlyph/internal/sqlite" // registers the "sqlite" driver
	"SnipGlyph/internal/winclip"
)

// FileName is the database inside the local app directory.
const FileName = "clipboard.db"

// DefaultTab collects new copies and is the only tab trimmed to a limit.
const DefaultTab int64 = 1

// DefaultLimit is how many unpinned items the default tab keeps.
const DefaultLimit = 20000

// Tab is a named list of items.
type Tab struct {
	ID   int64
	Name string
}

// Summary is an item as listed: its text cut short and no image data.
type Summary struct {
	ID       int64
	Kind     Kind
	Preview  string // the start of the text
	Width    int
	Height   int
	Source   string
	Pinned   bool
	Rich     bool // has HTML or RTF besides the text
	Count    int  // of paths, for Files
	Used     time.Time
	HasThumb bool
	Animated bool   // animated/GIF item
	Note     string // the user's memo; searchable like the text
}

var (
	// ErrNotFound means the item or tab no longer exists.
	ErrNotFound = errors.New("not found")
	// ErrTabExists means another tab has that name.
	ErrTabExists = errors.New("a tab with that name already exists")
)

// Store is an open clipboard database. It is safe for concurrent use.
type Store struct {
	db    *sql.DB
	mu    sync.Mutex
	limit int
}

// Vertical partitioning (v2):
//   - `items` holds ONLY compact fixed/inline metadata + plain search text (~80-160 bytes/row)
//     and composite secondary indexes (`items_order`, `items_used`, `items_hash`, `items_kind`),
//     so `List()`, `Touch()`, `SetPinned()`, and `MoveTo()` never touch multi-megabyte BLOB pages.
//   - `item_blobs` holds variable-size heavy payloads (`thumb`, `html`, `rtf`, `png`) keyed 1:1
//     by `item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE`, with `thumb` placed
//     ahead of `html`/`rtf`/`png` so thumbnail lookups never walk full-image overflow chains.
const schemaV2 = `
CREATE TABLE tabs (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	name     TEXT NOT NULL UNIQUE,
	position INTEGER NOT NULL
);
INSERT INTO tabs (id, name, position) VALUES (1, '剪贴板', 0);

CREATE TABLE items (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	tab       INTEGER NOT NULL REFERENCES tabs(id) ON DELETE CASCADE,
	kind      TEXT NOT NULL,
	width     INTEGER NOT NULL DEFAULT 0,
	height    INTEGER NOT NULL DEFAULT 0,
	source    TEXT NOT NULL DEFAULT '',
	hash      BLOB NOT NULL,
	pinned    INTEGER NOT NULL DEFAULT 0,
	has_rich  INTEGER NOT NULL DEFAULT 0,
	has_thumb INTEGER NOT NULL DEFAULT 0,
	is_gif    INTEGER NOT NULL DEFAULT 0,
	created   INTEGER NOT NULL, -- Unix milliseconds
	used      INTEGER NOT NULL, -- last copied: the list order
	text      TEXT NOT NULL DEFAULT '',
	note      TEXT NOT NULL DEFAULT '' -- the user's memo (v3)
);
CREATE INDEX items_order ON items(tab, pinned DESC, used DESC, id DESC);
CREATE INDEX items_used  ON items(used DESC);
CREATE INDEX items_hash   ON items(tab, hash);
CREATE INDEX items_kind   ON items(tab, kind, is_gif);
CREATE INDEX items_source ON items(tab, source);

CREATE TABLE item_blobs (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	thumb   BLOB,
	html    BLOB,
	rtf     BLOB,
	png     BLOB
);
` + noteFTS + `
PRAGMA user_version = 3;
`

// noteFTS indexes the text and the note of every item (v3); search matches either.
const noteFTS = `
CREATE VIRTUAL TABLE items_fts USING fts5(
	text, note, content='items', content_rowid='id', tokenize='trigram'
);
CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
	INSERT INTO items_fts(rowid, text, note) VALUES (new.id, new.text, new.note);
END;
CREATE TRIGGER items_ad AFTER DELETE ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, text, note) VALUES ('delete', old.id, old.text, old.note);
END;
CREATE TRIGGER items_au AFTER UPDATE OF text, note ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, text, note) VALUES ('delete', old.id, old.text, old.note);
	INSERT INTO items_fts(rowid, text, note) VALUES (new.id, new.text, new.note);
END;
`

// migrateV2ToV3 adds the note column and rebuilds the full-text index over text and note.
func (s *Store) migrateV2ToV3() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
ALTER TABLE items ADD COLUMN note TEXT NOT NULL DEFAULT '';
DROP TRIGGER IF EXISTS items_ai;
DROP TRIGGER IF EXISTS items_ad;
DROP TRIGGER IF EXISTS items_au;
DROP TABLE IF EXISTS items_fts;
` + noteFTS + `
INSERT INTO items_fts(items_fts) VALUES('rebuild');
PRAGMA user_version = 3;
`); err != nil {
		return err
	}
	return tx.Commit()
}

func sqliteDSN(path string) string {
	q := url.Values{}
	for _, p := range []string{
		"busy_timeout(5000)",
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"foreign_keys(1)",
		"temp_store(MEMORY)",
		"mmap_size(134217728)",
		"cache_size(-16000)",
	} {
		q.Add("_pragma", p)
	}
	return path + "?" + q.Encode()
}

func openRawSQLiteForTest(path string) (*sql.DB, error) {
	return sql.Open("sqlite", sqliteDSN(path))
}

// trimTrailingPostVacuumPages reclaims physical EOF bytes past SQLite's logical `page_count * page_size`
// before `mmap_size` maps the database file (for example after an online VACUUM ran while another process
// held a Windows CreateFileMapping view that prevented SetEndOfFile). Normal startups pay only a 32-byte header peek.
func trimTrailingPostVacuumPages(path string) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() <= 4096 {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	var hdr [32]byte
	_, err = io.ReadFull(f, hdr[:])
	f.Close()
	if err != nil || string(hdr[:16]) != "SQLite format 3\x00" {
		return
	}
	ps := int64(binary.BigEndian.Uint16(hdr[16:18]))
	if ps == 1 {
		ps = 65536
	}
	pc := int64(binary.BigEndian.Uint32(hdr[28:32]))
	if ps < 512 || pc <= 0 || fi.Size() <= pc*ps {
		return
	}

	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(1500)&_pragma=mmap_size(0)")
	if err != nil {
		return
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return
	}
	defer conn.Close()

	var busy, logFrames, ckpted int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &ckpted); err != nil {
		return
	}
	if busy != 0 || logFrames != ckpted {
		return
	}
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		return
	}
	var curPC, curPS int64
	if err := conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&curPC); err == nil {
		if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&curPS); err == nil && curPC > 0 && curPS >= 512 {
			logical := curPC * curPS
			if curFi, sErr := os.Stat(path); sErr == nil && curFi.Size() > logical {
				if tErr := os.Truncate(path, logical); tErr == nil {
					slog.Info("trimmed post-vacuum trailing database bytes",
						"before_mib", curFi.Size()>>20, "after_mib", logical>>20)
				}
			}
		}
	}
	_, _ = conn.ExecContext(ctx, "COMMIT")
}

// Open opens or creates the database at path; the default tab keeps at
// most limit unpinned items (DefaultLimit when limit <= 0).
func Open(path string, limit int) (*Store, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	trimTrailingPostVacuumPages(path)
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, limit: limit}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open clipboard history %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schemaV2); err != nil {
			return err
		}
		return tx.Commit()
	case 1:
		if err := s.migrateV1ToV2(); err != nil {
			return err
		}
		return s.migrateV2ToV3()
	case 2:
		if _, err := s.db.Exec("CREATE INDEX IF NOT EXISTS items_source ON items(tab, source)"); err != nil {
			return err
		}
		return s.migrateV2ToV3()
	case 3:
		return nil
	}
	return fmt.Errorf("database version %d is newer than this program", version)
}

// migrateV1ToV2 splits heavy BLOB columns (thumb, html, rtf, png) out of the monolithic v1
// `items` table into `item_blobs` on a single pinned SQLite connection following SQLite's
// official foreign-key-safe table rebuild sequence.
func (s *Store) migrateV1ToV2() error {
	t0 := time.Now()
	slog.Info("migrating clipboard database to split blob table (v1 -> v2)")

	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Must disable foreign_keys outside the transaction before dropping/renaming `items`.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var prevSeq sql.NullInt64
	_ = tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'items'`).Scan(&prevSeq)

	const splitSQL = `
CREATE TABLE items_v2 (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	tab       INTEGER NOT NULL REFERENCES tabs(id) ON DELETE CASCADE,
	kind      TEXT NOT NULL,
	width     INTEGER NOT NULL DEFAULT 0,
	height    INTEGER NOT NULL DEFAULT 0,
	source    TEXT NOT NULL DEFAULT '',
	hash      BLOB NOT NULL,
	pinned    INTEGER NOT NULL DEFAULT 0,
	has_rich  INTEGER NOT NULL DEFAULT 0,
	has_thumb INTEGER NOT NULL DEFAULT 0,
	is_gif    INTEGER NOT NULL DEFAULT 0,
	created   INTEGER NOT NULL,
	used      INTEGER NOT NULL,
	text      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE item_blobs (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	thumb   BLOB,
	html    BLOB,
	rtf     BLOB,
	png     BLOB
);

INSERT INTO items_v2 (id, tab, kind, width, height, source, hash, pinned, has_rich, has_thumb, is_gif, created, used, text)
SELECT id, tab, kind, width, height, source, hash, pinned,
	CASE WHEN typeof(html) <> 'null' OR typeof(rtf) <> 'null' THEN 1 ELSE 0 END,
	CASE WHEN typeof(thumb) <> 'null' THEN 1 ELSE 0 END,
	CASE
		WHEN kind = 'image' AND text = 'GIF' THEN 1
		WHEN kind = 'files' AND instr(text, char(10)) = 0 AND lower(substr(trim(text), -4)) = '.gif' THEN 1
		ELSE 0
	END,
	created, used, text
FROM items;

INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
SELECT id, thumb, html, rtf, png
FROM items
WHERE typeof(thumb) <> 'null' OR typeof(html) <> 'null' OR typeof(rtf) <> 'null' OR typeof(png) <> 'null';

DROP TRIGGER IF EXISTS items_ai;
DROP TRIGGER IF EXISTS items_ad;
DROP TRIGGER IF EXISTS items_au;
DROP TABLE IF EXISTS items_fts;
DROP TABLE items;
ALTER TABLE items_v2 RENAME TO items;

CREATE INDEX items_order ON items(tab, pinned DESC, used DESC, id DESC);
CREATE INDEX items_used  ON items(used DESC);
CREATE INDEX items_hash   ON items(tab, hash);
CREATE INDEX items_kind   ON items(tab, kind, is_gif);
CREATE INDEX items_source ON items(tab, source);

CREATE VIRTUAL TABLE items_fts USING fts5(
	text, content='items', content_rowid='id', tokenize='trigram'
);
INSERT INTO items_fts(items_fts) VALUES('rebuild');

CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
	INSERT INTO items_fts(rowid, text) VALUES (new.id, new.text);
END;
CREATE TRIGGER items_ad AFTER DELETE ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;
CREATE TRIGGER items_au AFTER UPDATE OF text ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, text) VALUES ('delete', old.id, old.text);
	INSERT INTO items_fts(rowid, text) VALUES (new.id, new.text);
END;

PRAGMA user_version = 2;
`
	if _, err := tx.ExecContext(ctx, splitSQL); err != nil {
		return err
	}
	if prevSeq.Valid {
		_, _ = tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = max(seq, ?) WHERE name = 'items'`, prevSeq.Int64)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return err
	}
	_, _ = conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	slog.Info("clipboard database migrated to v2", "took", time.Since(t0).Round(time.Millisecond))
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// nextUsed is the order stamp for an item going to the top: the time,
// nudged past the newest stamp so two copies in one millisecond still
// keep their order.
func nextUsed(ctx context.Context, q querier) int64 {
	t := time.Now().UnixMilli()
	var newest sql.NullInt64
	q.QueryRowContext(ctx, `SELECT max(used) FROM items`).Scan(&newest)
	return max(t, newest.Int64+1)
}

func itemMetaFlags(it Item) (hasRich, hasThumb, isGIF, hasBlobs bool) {
	hasRich = len(it.HTML) > 0 || len(it.RTF) > 0
	hasThumb = len(it.Thumb) > 0
	switch it.Kind {
	case Image:
		isGIF = it.Text == "GIF" || winclip.IsGIFBytes(it.PNG)
	case Files:
		paths := it.Paths()
		if len(paths) == 1 {
			isGIF = strings.EqualFold(filepath.Ext(paths[0]), ".gif") || winclip.IsGIFFile(paths[0])
		}
	}
	hasBlobs = hasThumb || hasRich || len(it.PNG) > 0
	return
}

// Record files a new copy in the default tab. When the tab already holds
// the same content, that item moves to the top and takes the new formats
// instead. Unpinned items beyond the limit are dropped.
func (s *Store) Record(ctx context.Context, it Item) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	hasRich, hasThumb, isGIF, hasBlobs := itemMetaFlags(it)
	if it.Kind == Image && isGIF && it.Text == "" {
		it.Text = "GIF"
	}

	var id int64
	inserted := false
	err = tx.QueryRowContext(ctx, `SELECT id FROM items WHERE tab = ? AND hash = ? LIMIT 1`, DefaultTab, it.Hash).Scan(&id)
	switch {
	case err == nil:
		// Preserve previously indexed OCR text on Image items when re-copied with empty text.
		if it.Kind == Image && it.Text == "" {
			_, err = tx.ExecContext(ctx,
				`UPDATE items SET width = ?, height = ?, source = ?, has_rich = ?, has_thumb = ?, is_gif = ?, used = ? WHERE id = ?`,
				it.Width, it.Height, it.Source, hasRich, hasThumb, isGIF, nextUsed(ctx, tx), id)
		} else {
			_, err = tx.ExecContext(ctx,
				`UPDATE items SET text = ?, width = ?, height = ?, source = ?, has_rich = ?, has_thumb = ?, is_gif = ?, used = ? WHERE id = ?`,
				it.Text, it.Width, it.Height, it.Source, hasRich, hasThumb, isGIF, nextUsed(ctx, tx), id)
		}
		if err == nil {
			if hasBlobs {
				_, err = tx.ExecContext(ctx, `INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
					VALUES (?, ?, ?, ?, ?)
					ON CONFLICT(item_id) DO UPDATE SET
						thumb = excluded.thumb,
						html  = excluded.html,
						rtf   = excluded.rtf,
						png   = excluded.png`,
					id, it.Thumb, it.HTML, it.RTF, it.PNG)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM item_blobs WHERE item_id = ?`, id)
			}
		}
	case errors.Is(err, sql.ErrNoRows):
		id, err = insert(ctx, tx, DefaultTab, it, hasRich, hasThumb, isGIF, hasBlobs)
		inserted = true
	}
	if err != nil {
		return 0, err
	}
	if inserted {
		if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id IN (
			SELECT id FROM items WHERE tab = ? AND pinned = 0 ORDER BY used DESC, id DESC LIMIT -1 OFFSET ?)`,
			DefaultTab, s.currentLimit()); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) currentLimit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

func insert(ctx context.Context, tx *sql.Tx, tab int64, it Item, hasRich, hasThumb, isGIF, hasBlobs bool) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO items
		(tab, kind, text, width, height, source, hash, pinned, has_rich, has_thumb, is_gif, created, used)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tab, string(it.Kind), it.Text, it.Width, it.Height, it.Source, it.Hash, it.Pinned,
		hasRich, hasThumb, isGIF, time.Now().UnixMilli(), nextUsed(ctx, tx))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if hasBlobs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
			VALUES (?, ?, ?, ?, ?)`,
			id, it.Thumb, it.HTML, it.RTF, it.PNG); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// Filter narrows ListFiltered and ExportRecords results by kind, link pattern, source app, scope, and page offset.
type Filter struct {
	Kind     Kind   // "", Text, Image, Files
	LinkOnly bool   // only text items containing http:// or https://
	Source   string // source process name (case-insensitive)
	AllTabs  bool   // search/list across all clipboard tabs instead of only `tab`
	Offset   int    // pagination offset for ListFiltered (0 = from top)
}

// ExportRecord is a lightweight, blob-free record used for Markdown/JSON export.
type ExportRecord struct {
	ID     int64     `json:"id"`
	Kind   Kind      `json:"kind"`
	Text   string    `json:"text,omitempty"`
	Width  int       `json:"width,omitempty"`
	Height int       `json:"height,omitempty"`
	Source string    `json:"source,omitempty"`
	Pinned bool      `json:"pinned,omitempty"`
	Used   time.Time `json:"used"`
	Note   string    `json:"note,omitempty"`
}

// List returns up to limit items of a tab, pinned first, then the most
// recently copied, keeping those whose text contains every term of query.
// It queries ONLY the compact `items` metadata table (never `item_blobs`).
func (s *Store) List(ctx context.Context, tab int64, query string, limit int) ([]Summary, error) {
	return s.ListFiltered(ctx, tab, query, Filter{}, limit)
}

func buildFilterWhere(tab int64, query string, f Filter) (string, []any) {
	var conds []string
	var args []any
	if !f.AllTabs {
		conds = append(conds, "tab = ?")
		args = append(args, tab)
	}
	if f.LinkOnly {
		conds = append(conds, `kind = 'text' AND (lower(text) LIKE '%http://%' OR lower(text) LIKE '%https://%')`)
	} else if f.Kind == Image {
		// Image sets are file lists with a thumbnail strip.
		conds = append(conds, `(kind = 'image' OR (kind = 'files' AND has_thumb <> 0))`)
	} else if f.Kind != "" {
		conds = append(conds, `kind = ?`)
		args = append(args, string(f.Kind))
	}
	if src := strings.TrimSpace(f.Source); src != "" {
		conds = append(conds, `lower(source) = lower(?)`)
		args = append(args, src)
	}
	if where, qArgs := searchFilter(query); where != "" {
		conds = append(conds, where)
		args = append(args, qArgs...)
	}
	if len(conds) == 0 {
		return "1 = 1", args
	}
	return strings.Join(conds, " AND "), args
}

// ListFiltered returns up to limit items matching tab, query, and filter criteria.
func (s *Store) ListFiltered(ctx context.Context, tab int64, query string, f Filter, limit int) ([]Summary, error) {
	where, args := buildFilterWhere(tab, query, f)
	q := `SELECT id, kind, substr(text, 1, 400), width, height, source, pinned,
		has_rich <> 0, used, has_thumb <> 0,
		CASE kind WHEN 'files' THEN length(text) - length(replace(text, char(10), '')) + 1 ELSE 0 END,
		is_gif <> 0, note
		FROM items WHERE ` + where + ` ORDER BY pinned DESC, used DESC, id DESC LIMIT ?`
	args = append(args, limit)
	if f.Offset > 0 {
		q += ` OFFSET ?`
		args = append(args, f.Offset)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var sm Summary
		var kind string
		var used int64
		if err := rows.Scan(&sm.ID, &kind, &sm.Preview, &sm.Width, &sm.Height, &sm.Source, &sm.Pinned, &sm.Rich, &used, &sm.HasThumb, &sm.Count, &sm.Animated, &sm.Note); err != nil {
			return nil, err
		}
		sm.Kind, sm.Used = Kind(kind), time.UnixMilli(used)
		out = append(out, sm)
	}
	return out, rows.Err()
}

// Sources returns distinct non-empty source process names present in a tab
// (or across all tabs when tab <= 0), sorted case-insensitively.
func (s *Store) Sources(ctx context.Context, tab int64) ([]string, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if tab <= 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT DISTINCT source FROM items WHERE source <> '' ORDER BY lower(source) ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT DISTINCT source FROM items WHERE tab = ? AND source <> '' ORDER BY lower(source) ASC`, tab)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var src string
		if err := rows.Scan(&src); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// UpdateOCRText stores background-recognized OCR text on an image item so the
// existing FTS5 trigram index makes screenshots searchable by their text.
func (s *Store) UpdateOCRText(ctx context.Context, id int64, ocrText string) error {
	ocrText = strings.TrimSpace(ocrText)
	return s.exec(ctx, `UPDATE items SET text = ? WHERE id = ? AND kind = ?`, ocrText, id, string(Image))
}

// UpgradeToGIF replaces a recorded static browser-copy snapshot (id) with the fetched animated
// GIF bytes in place. If the same tab already holds an item with the identical GIF hash, the
// existing entry is bumped and refreshed while the transient static duplicate is removed.
// Returns the surviving item ID (or 0 if id is no longer a non-GIF image).
func (s *Store) UpgradeToGIF(ctx context.Context, id int64, gifData []byte) (int64, error) {
	if id <= 0 || !winclip.IsGIFBytes(gifData) {
		return 0, nil
	}
	gifIt, err := gifItem(gifData)
	if err != nil {
		return 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var tab int64
	var kind, source, curText string
	var curUsed int64
	var curIsGIF int
	err = tx.QueryRowContext(ctx,
		`SELECT tab, kind, source, text, used, is_gif FROM items WHERE id = ?`, id).
		Scan(&tab, &kind, &source, &curText, &curUsed, &curIsGIF)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if Kind(kind) != Image || curIsGIF != 0 {
		return 0, nil
	}

	var curHTML []byte
	_ = tx.QueryRowContext(ctx, `SELECT html FROM item_blobs WHERE item_id = ?`, id).Scan(&curHTML)

	// Deduplicate if the exact same animated GIF already exists in this tab.
	var existingID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM items WHERE tab = ? AND hash = ? AND id <> ? LIMIT 1`,
		tab, gifIt.Hash, id).Scan(&existingID)
	if err == nil && existingID > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE items SET width = ?, height = ?, source = CASE WHEN ? <> '' THEN ? ELSE source END,
				has_thumb = 1, is_gif = 1, used = max(used, ?)
			 WHERE id = ?`,
			gifIt.Width, gifIt.Height, source, source, curUsed, existingID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
			VALUES (?, ?, ?, NULL, ?)
			ON CONFLICT(item_id) DO UPDATE SET
				thumb = excluded.thumb,
				html  = COALESCE(excluded.html, item_blobs.html),
				png   = excluded.png`,
			existingID, gifIt.Thumb, curHTML, gifData); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id); err != nil {
			return 0, err
		}
		return existingID, tx.Commit()
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	nextText := curText
	if strings.TrimSpace(nextText) == "" {
		nextText = "GIF"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE items SET text = ?, width = ?, height = ?, hash = ?, has_thumb = 1, is_gif = 1 WHERE id = ?`,
		nextText, gifIt.Width, gifIt.Height, gifIt.Hash, id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
		VALUES (?, ?, ?, NULL, ?)
		ON CONFLICT(item_id) DO UPDATE SET
			thumb = excluded.thumb,
			png   = excluded.png`,
		id, gifIt.Thumb, curHTML, gifData); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ExportRecords queries full text/metadata rows (without binary image blobs) matching the current filter.
func (s *Store) ExportRecords(ctx context.Context, tab int64, query string, f Filter, limit int) ([]ExportRecord, error) {
	if limit <= 0 {
		limit = DefaultLimit + 500
	}
	where, args := buildFilterWhere(tab, query, f)
	q := `SELECT id, kind, text, width, height, source, pinned, used, note
		FROM items WHERE ` + where + ` ORDER BY pinned DESC, used DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExportRecord
	for rows.Next() {
		var rec ExportRecord
		var kind string
		var used int64
		if err := rows.Scan(&rec.ID, &kind, &rec.Text, &rec.Width, &rec.Height, &rec.Source, &rec.Pinned, &used, &rec.Note); err != nil {
			return nil, err
		}
		rec.Kind, rec.Used = Kind(kind), time.UnixMilli(used)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// FormatMarkdown renders exported clipboard records into a clean Markdown document.
func FormatMarkdown(records []ExportRecord) string {
	var b strings.Builder
	b.WriteString("# SnipGlyph 剪贴板导出\n\n")
	for i, r := range records {
		title := fmt.Sprintf("## %d. [%s] %s", i+1, r.Kind, r.Used.Format("2006-01-02 15:04:05"))
		if r.Source != "" {
			title += " · " + r.Source
		}
		if r.Pinned {
			title += " ★"
		}
		b.WriteString(title + "\n\n")
		if r.Note != "" {
			b.WriteString("> 备注：" + r.Note + "\n\n")
		}
		switch r.Kind {
		case Image:
			fmt.Fprintf(&b, "- 图片尺寸：%d × %d\n", r.Width, r.Height)
			if strings.TrimSpace(r.Text) != "" {
				b.WriteString("\n```text\n")
				b.WriteString(strings.TrimSpace(r.Text))
				b.WriteString("\n```\n")
			}
		case Files:
			for _, line := range strings.Split(strings.TrimSpace(r.Text), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					b.WriteString("- `" + line + "`\n")
				}
			}
		default:
			b.WriteString("```text\n")
			b.WriteString(r.Text)
			if !strings.HasSuffix(r.Text, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("```\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// FormatJSON renders exported clipboard records as pretty-printed UTF-8 JSON.
func FormatJSON(records []ExportRecord) ([]byte, error) {
	return json.MarshalIndent(records, "", "  ")
}

// searchFilter matches terms of three or more characters through the
// trigram index and shorter ones with LIKE, which the index cannot serve.
func searchFilter(query string) (string, []any) {
	var phrases, conds []string
	var args []any
	for _, term := range strings.Fields(query) {
		if utf8.RuneCountInString(term) >= 3 {
			phrases = append(phrases, `"`+strings.ReplaceAll(term, `"`, `""`)+`"`)
			continue
		}
		conds = append(conds, `(text LIKE ? ESCAPE '\' OR note LIKE ? ESCAPE '\')`)
		pat := "%" + likeEscaper.Replace(term) + "%"
		args = append(args, pat, pat)
	}
	if len(phrases) > 0 {
		conds = append([]string{`id IN (SELECT rowid FROM items_fts WHERE items_fts MATCH ?)`}, conds...)
		args = append([]any{strings.Join(phrases, " ")}, args...)
	}
	return strings.Join(conds, " AND "), args
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Get returns an item with all its metadata and BLOB payloads via primary-key lookup.
func (s *Store) Get(ctx context.Context, id int64) (Item, error) {
	var it Item
	var kind string
	var used int64
	err := s.db.QueryRowContext(ctx, `SELECT i.id, i.tab, i.kind, i.text, b.html, b.rtf, b.png, b.thumb,
		i.width, i.height, i.source, i.pinned, i.hash, i.used
		FROM items i
		LEFT JOIN item_blobs b ON b.item_id = i.id
		WHERE i.id = ?`, id).Scan(&it.ID, &it.Tab, &kind, &it.Text, &it.HTML, &it.RTF, &it.PNG, &it.Thumb,
		&it.Width, &it.Height, &it.Source, &it.Pinned, &it.Hash, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return it, ErrNotFound
	}
	it.Kind, it.Used = Kind(kind), time.UnixMilli(used)
	return it, err
}

// Thumb returns an image item's thumbnail PNG directly from `item_blobs`
// (where `thumb` is stored ahead of `html`, `rtf`, and `png`).
func (s *Store) Thumb(ctx context.Context, id int64) ([]byte, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT thumb FROM item_blobs WHERE item_id = ?`, id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		var exists int
		if e2 := s.db.QueryRowContext(ctx, `SELECT 1 FROM items WHERE id = ?`, id).Scan(&exists); errors.Is(e2, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, nil
	}
	return b, err
}

// GetText returns the full stored text column for an item without loading image/HTML BLOBs.
func (s *Store) GetText(ctx context.Context, id int64) (string, error) {
	var txt string
	err := s.db.QueryRowContext(ctx, `SELECT text FROM items WHERE id = ?`, id).Scan(&txt)
	return txt, err
}

func (s *Store) exec(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// SetPinned pins an item to the top of its tab, where the limit does not
// reach it, or unpins it. Updates only the compact `items` row.
func (s *Store) SetPinned(ctx context.Context, id int64, pinned bool) error {
	if pinned {
		return s.exec(ctx, `UPDATE items SET pinned = 1 WHERE id = ?`, id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE items SET pinned = 0 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id IN (
		SELECT id FROM items WHERE tab = ? AND pinned = 0 ORDER BY used DESC, id DESC LIMIT -1 OFFSET ?)`,
		DefaultTab, s.currentLimit()); err != nil {
		return err
	}
	return tx.Commit()
}

// SetText replaces a text item's text. Its HTML and RTF no longer match
// and are dropped from `item_blobs`.
func (s *Store) SetText(ctx context.Context, id int64, text string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE items SET text = ?, has_rich = 0, hash = ? WHERE id = ? AND kind = ?`,
		text, hash(Text, []byte(text)), id, string(Text))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM item_blobs WHERE item_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete removes an item (and cascades to `item_blobs`).
func (s *Store) Delete(ctx context.Context, id int64) error {
	return s.exec(ctx, `DELETE FROM items WHERE id = ?`, id)
}

// Removed is a deleted item held in memory so that Restore can put it back.
type Removed struct {
	ID    int64
	item  storedRow
	blobs storedRow // empty when the item had no heavy payloads
}

// storedRow is one table row as column names and raw values.
type storedRow struct {
	cols []string
	vals []any
}

func (r storedRow) value(col string) any {
	for i, c := range r.cols {
		if c == col {
			return r.vals[i]
		}
	}
	return nil
}

// readRow reads the single row q selects; sql.ErrNoRows when there is none.
func readRow(ctx context.Context, tx *sql.Tx, q string, args ...any) (storedRow, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return storedRow{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return storedRow{}, err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return storedRow{}, err
		}
		return storedRow{}, sql.ErrNoRows
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i] // database/sql copies []byte into *any
	}
	if err := rows.Scan(ptrs...); err != nil {
		return storedRow{}, err
	}
	return storedRow{cols: cols, vals: vals}, rows.Err()
}

func insertRow(ctx context.Context, tx *sql.Tx, table string, r storedRow) error {
	quoted := make([]string, len(r.cols))
	marks := make([]string, len(r.cols))
	for i, c := range r.cols {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
		marks[i] = "?"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (`+strings.Join(quoted, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`)`, r.vals...)
	return err
}

// Remove deletes an item like Delete and returns what Restore needs to undo it.
func (s *Store) Remove(ctx context.Context, id int64) (Removed, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Removed{}, err
	}
	defer tx.Rollback()
	item, err := readRow(ctx, tx, `SELECT * FROM items WHERE id = ?`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Removed{}, ErrNotFound
	}
	if err != nil {
		return Removed{}, err
	}
	blobs, err := readRow(ctx, tx, `SELECT * FROM item_blobs WHERE item_id = ?`, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Removed{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id); err != nil {
		return Removed{}, err
	}
	return Removed{ID: id, item: item, blobs: blobs}, tx.Commit()
}

// Restore puts a removed item back with its id, pin and place in the order. An item whose
// tab has since been deleted returns to the default tab. When the same content was copied
// again in the meantime, that copy stays and Restore returns its id instead.
func (s *Store) Restore(ctx context.Context, r Removed) (int64, error) {
	if len(r.item.cols) == 0 {
		return 0, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	item := storedRow{cols: r.item.cols, vals: slices.Clone(r.item.vals)}
	tab := item.value("tab")
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tabs WHERE id = ?`, tab).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		tab = DefaultTab
		item.vals[slices.Index(item.cols, "tab")] = tab
	} else if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM items WHERE tab = ? AND hash = ? LIMIT 1`, tab, item.value("hash")).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err := insertRow(ctx, tx, "items", item); err != nil {
		return 0, err
	}
	if len(r.blobs.cols) > 0 {
		if err := insertRow(ctx, tx, "item_blobs", r.blobs); err != nil {
			return 0, err
		}
	}
	return r.ID, tx.Commit()
}

// MaxNoteLen caps a note, in characters.
const MaxNoteLen = 200

// SetNote sets an item's memo; an empty note removes it. Notes are searched like the text.
func (s *Store) SetNote(ctx context.Context, id int64, note string) error {
	note = strings.Join(strings.Fields(note), " ") // one line
	if r := []rune(note); len(r) > MaxNoteLen {
		note = string(r[:MaxNoteLen])
	}
	return s.exec(ctx, `UPDATE items SET note = ? WHERE id = ?`, note, id)
}

// Touch moves an item to the top of its tab, as when it is used again.
// Updates only the compact `items` row without rewriting any BLOBs.
func (s *Store) Touch(ctx context.Context, id int64) error {
	return s.exec(ctx, `UPDATE items SET used = ? WHERE id = ?`, nextUsed(ctx, s.db), id)
}

// SetLimit changes how many unpinned items the default tab keeps, from
// the next Record on.
func (s *Store) SetLimit(limit int) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	s.mu.Lock()
	s.limit = limit
	s.mu.Unlock()
}

// MoveTo puts an item in another tab, at the top.
func (s *Store) MoveTo(ctx context.Context, id, tab int64) error {
	if tab != DefaultTab {
		return s.exec(ctx, `UPDATE items SET tab = ?, used = ? WHERE id = ?`, tab, nextUsed(ctx, s.db), id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE items SET tab = ?, used = ? WHERE id = ?`, tab, nextUsed(ctx, tx), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id IN (
		SELECT id FROM items WHERE tab = ? AND pinned = 0 ORDER BY used DESC, id DESC LIMIT -1 OFFSET ?)`,
		DefaultTab, s.currentLimit()); err != nil {
		return err
	}
	return tx.Commit()
}

// CopyTo adds a copy of an item (and its `item_blobs` row, if any) to another tab, at the top.
func (s *Store) CopyTo(ctx context.Context, id, tab int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT INTO items
		(tab, kind, text, width, height, source, hash, pinned, has_rich, has_thumb, is_gif, created, used, note)
		SELECT ?, kind, text, width, height, source, hash, 0, has_rich, has_thumb, is_gif, ?, ?, note
		FROM items WHERE id = ?`,
		tab, time.Now().UnixMilli(), nextUsed(ctx, tx), id)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO item_blobs (item_id, thumb, html, rtf, png)
		SELECT ?, thumb, html, rtf, png FROM item_blobs WHERE item_id = ?`,
		newID, id); err != nil {
		return 0, err
	}
	if tab == DefaultTab {
		if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id IN (
			SELECT id FROM items WHERE tab = ? AND pinned = 0 ORDER BY used DESC, id DESC LIMIT -1 OFFSET ?)`,
			DefaultTab, s.currentLimit()); err != nil {
			return 0, err
		}
	}
	return newID, tx.Commit()
}

// ClearUnpinned deletes every unpinned item in the default tab, keeping pinned
// items and items in user-created tabs untouched.
func (s *Store) ClearUnpinned(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM items WHERE tab = ? AND pinned = 0`, DefaultTab)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	}
	return n, nil
}

// PruneOlderThan deletes unpinned items in the default tab whose last-used
// timestamp is strictly earlier than cutoff, keeping pinned items and custom
// tabs untouched.
func (s *Store) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM items WHERE tab = ? AND pinned = 0 AND used < ?`,
		DefaultTab, cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	}
	return n, nil
}

// CountOlderThan reports how many items PruneOlderThan(ctx, cutoff) would delete.
func (s *Store) CountOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM items WHERE tab = ? AND pinned = 0 AND used < ?`,
		DefaultTab, cutoff.UnixMilli()).Scan(&n)
	return n, err
}

// Count returns how many items a tab holds.
func (s *Store) Count(ctx context.Context, tab int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM items WHERE tab = ?`, tab).Scan(&n)
	return n, err
}

// Tabs lists the tabs in order; the default tab comes first.
func (s *Store) Tabs(ctx context.Context) ([]Tab, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM tabs ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tab
	for rows.Next() {
		var t Tab
		if err := rows.Scan(&t.ID, &t.Name); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func checkTabName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("tab name is empty")
	}
	return name, nil
}

func tabErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrTabExists
	}
	return err
}

// AddTab appends a tab.
func (s *Store) AddTab(ctx context.Context, name string) (Tab, error) {
	name, err := checkTabName(name)
	if err != nil {
		return Tab{}, err
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO tabs (name, position) VALUES (?, (SELECT coalesce(max(position), 0) + 1 FROM tabs))`, name)
	if err != nil {
		return Tab{}, tabErr(err)
	}
	id, err := res.LastInsertId()
	return Tab{ID: id, Name: name}, err
}

// RenameTab renames a tab.
func (s *Store) RenameTab(ctx context.Context, id int64, name string) error {
	name, err := checkTabName(name)
	if err != nil {
		return err
	}
	return tabErr(s.exec(ctx, `UPDATE tabs SET name = ? WHERE id = ?`, name, id))
}

// DeleteTab removes a tab and its items (cascading to `item_blobs`). The default tab cannot go.
func (s *Store) DeleteTab(ctx context.Context, id int64) error {
	if id == DefaultTab {
		return errors.New("the default tab cannot be deleted")
	}
	return s.exec(ctx, `DELETE FROM tabs WHERE id = ?`, id)
}
