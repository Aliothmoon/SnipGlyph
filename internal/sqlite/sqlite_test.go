//go:build windows && cgo

package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func openTemp(t *testing.T) *sql.DB {
	t.Helper()
	return open(t, filepath.Join(t.TempDir(), "数据.db"))
}

func exec(t *testing.T, db interface {
	Exec(string, ...any) (sql.Result, error)
}, query string, args ...any) sql.Result {
	t.Helper()
	res, err := db.Exec(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return res
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestPragmasFromDSN(t *testing.T) {
	db := openTemp(t)
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
}

func TestValuesRoundTrip(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `CREATE TABLE v (id INTEGER PRIMARY KEY, x)`)
	long := strings.Repeat("长文本", 5000)
	blob := bytes.Repeat([]byte{0, 1, 2, 255}, 300_000)
	for i, c := range []struct{ in, want any }{
		{nil, nil},
		{int64(-1 << 62), int64(-1 << 62)},
		{1.5, 1.5},
		{true, int64(1)},
		{false, int64(0)},
		{"", ""},
		{"a\x00b", "a\x00b"},
		{long, long},
		{[]byte(nil), nil},
		{[]byte{}, []byte{}},
		{[]byte{0, 9}, []byte{0, 9}},
		{blob, blob},
	} {
		res := exec(t, db, `INSERT INTO v (x) VALUES (?)`, c.in)
		if id, _ := res.LastInsertId(); id != int64(i+1) {
			t.Fatalf("case %d: LastInsertId = %d", i, id)
		}
		var got any
		if err := db.QueryRow(`SELECT x FROM v WHERE id = ?`, i+1).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want, isBlob := c.want.([]byte)
		if !isBlob {
			if got != c.want {
				t.Fatalf("case %d: got %.40v, want %.40v", i, got, c.want)
			}
			continue
		}
		if b, ok := got.([]byte); !ok || b == nil || !bytes.Equal(b, want) {
			t.Fatalf("case %d: blob of %d bytes came back as %T", i, len(want), got)
		}
	}
}

func TestExecRunsEveryStatement(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `
		CREATE TABLE a (x); -- first
		CREATE TABLE b (x);
		INSERT INTO a VALUES (1), (2);
		/* last */
	`)
	res := exec(t, db, `UPDATE a SET x = x + 1`)
	if n, _ := res.RowsAffected(); n != 2 {
		t.Fatalf("RowsAffected = %d", n)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM b`); n != 0 {
		t.Fatalf("b has %d rows", n)
	}
	if _, err := db.Exec(`INSERT INTO a VALUES (?)`); err == nil {
		t.Fatal("a missing argument must fail")
	}
	if _, err := db.Exec(`INSERT INTO nope VALUES (1)`); err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("err = %v", err)
	}
}

func TestConstraintError(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `CREATE TABLE u (k TEXT UNIQUE); INSERT INTO u VALUES ('a')`)
	_, err := db.Exec(`INSERT INTO u VALUES ('a')`)
	var e *Error
	if !errors.As(err, &e) || e.Code != 2067 || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("err = %v", err)
	}
	exec(t, db, `INSERT INTO u VALUES ('b')`)
}

func TestCachedStatementSeesSchemaChange(t *testing.T) {
	db := openTemp(t)
	db.SetMaxOpenConns(1)
	exec(t, db, `CREATE TABLE s (a); INSERT INTO s VALUES (1)`)
	columns := func() []string {
		rows, err := db.Query(`SELECT * FROM s`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		names, _ := rows.Columns()
		if !rows.Next() {
			t.Fatal("no row")
		}
		return names
	}
	if got := columns(); len(got) != 1 {
		t.Fatalf("columns = %v", got)
	}
	exec(t, db, `ALTER TABLE s ADD COLUMN b DEFAULT 7`)
	if got := columns(); len(got) != 2 || got[1] != "b" {
		t.Fatalf("columns after ALTER = %v", got)
	}
}

func TestSameQueryNestedInItself(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `CREATE TABLE n (x); INSERT INTO n VALUES (1), (2), (3)`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const query = `SELECT x FROM n ORDER BY x`
	outer, err := tx.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	sum := 0
	for outer.Next() {
		var a, b int
		if err := outer.Scan(&a); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(query).Scan(&b); err != nil {
			t.Fatal(err)
		}
		sum += a*10 + b
	}
	if err := outer.Err(); err != nil || sum != 63 {
		t.Fatalf("sum = %d, err = %v", sum, err)
	}
}

func TestTransactions(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `CREATE TABLE t (x)`)
	for _, commit := range []bool{false, true} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		exec(t, tx, `INSERT INTO t VALUES (1)`)
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, `SELECT COUNT(*) FROM t`); n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

func TestCancelStopsRunningQuery(t *testing.T) {
	db := openTemp(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	var n int
	err := db.QueryRowContext(ctx, `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT COUNT(*) FROM c`).Scan(&n)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("canceled after %v", d)
	}
	if n := count(t, db, `SELECT 42`); n != 42 {
		t.Fatal("the connection must stay usable")
	}
}

func TestBusyWaitsForTheOtherWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	a, b := open(t, path), open(t, path)
	exec(t, a, `CREATE TABLE w (x)`)
	exec(t, b, `INSERT INTO w VALUES (0)`)
	hold := func() *sql.Tx {
		tx, err := a.Begin()
		if err != nil {
			t.Fatal(err)
		}
		exec(t, tx, `INSERT INTO w VALUES (1)`)
		return tx
	}

	tx := hold()
	go func() {
		time.Sleep(150 * time.Millisecond)
		tx.Commit()
	}()
	exec(t, b, `INSERT INTO w VALUES (2)`)

	tx = hold()
	defer tx.Rollback()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := b.ExecContext(ctx, `INSERT INTO w VALUES (3)`); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a canceled wait took %v", d)
	}
}

func TestFTS5Trigram(t *testing.T) {
	db := openTemp(t)
	exec(t, db, `CREATE VIRTUAL TABLE f USING fts5(body, tokenize='trigram')`)
	exec(t, db, `INSERT INTO f VALUES (?), (?)`, "截图与贴图工具", "clipboard")
	if n := count(t, db, `SELECT COUNT(*) FROM f WHERE f MATCH ?`, `"贴图工"`); n != 1 {
		t.Fatalf("matches = %d", n)
	}
}

func BenchmarkInsert(b *testing.B) {
	db, err := sql.Open("sqlite", filepath.Join(b.TempDir(), "b.db")+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT, n INTEGER)`); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := db.Exec(`INSERT INTO t (a, n) VALUES (?, ?)`, "hello world", 7); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScan1000Rows(b *testing.B) {
	db, err := sql.Open("sqlite", filepath.Join(b.TempDir(), "b.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT, n INTEGER);
		WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000)
		INSERT INTO t (a, n) SELECT 'row number ' || x, x FROM c`); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		rows, err := db.Query(`SELECT id, a, n FROM t`)
		if err != nil {
			b.Fatal(err)
		}
		var id, n int64
		var a string
		for rows.Next() {
			if err := rows.Scan(&id, &a, &n); err != nil {
				b.Fatal(err)
			}
		}
		rows.Close()
	}
}
