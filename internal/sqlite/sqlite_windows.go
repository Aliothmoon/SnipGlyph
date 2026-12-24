//go:build windows && cgo

// Package sqlite registers the "sqlite" database/sql driver on top of the C SQLite linked into
// libsnipglyph_native.a.
package sqlite

/*
#cgo LDFLAGS: ${SRCDIR}/../../native/snipglyph_native/target/link/libsnipglyph_native.a -lapi-ms-win-core-synch-l1-2-0 -lunwind -lbcrypt -ladvapi32 -lkernel32 -lntdll -luserenv -lws2_32 -ldbghelp
#include <stdint.h>
#include <stdlib.h>
#include <windows.h>

typedef struct sqlite3 sqlite3;
typedef struct sqlite3_stmt sqlite3_stmt;

extern int sqlite3_open_v2(const char*, sqlite3**, int, const char*);
extern int sqlite3_close_v2(sqlite3*);
extern int sqlite3_extended_result_codes(sqlite3*, int);
extern int sqlite3_extended_errcode(sqlite3*);
extern const char *sqlite3_errmsg(sqlite3*);
extern const char *sqlite3_errstr(int);
extern int sqlite3_busy_handler(sqlite3*, int(*)(void*,int), void*);
extern void sqlite3_interrupt(sqlite3*);
extern int sqlite3_get_autocommit(sqlite3*);
extern int64_t sqlite3_last_insert_rowid(sqlite3*);
extern int64_t sqlite3_changes64(sqlite3*);
extern int sqlite3_prepare_v3(sqlite3*, const char*, int, unsigned int, sqlite3_stmt**, const char**);
extern int sqlite3_finalize(sqlite3_stmt*);
extern int sqlite3_reset(sqlite3_stmt*);
extern int sqlite3_clear_bindings(sqlite3_stmt*);
extern int sqlite3_step(sqlite3_stmt*);
extern int sqlite3_stmt_status(sqlite3_stmt*, int, int);
extern int sqlite3_bind_parameter_count(sqlite3_stmt*);
extern int sqlite3_bind_null(sqlite3_stmt*, int);
extern int sqlite3_bind_int64(sqlite3_stmt*, int, int64_t);
extern int sqlite3_bind_double(sqlite3_stmt*, int, double);
extern int sqlite3_bind_text(sqlite3_stmt*, int, const char*, int, void(*)(void*));
extern int sqlite3_bind_blob(sqlite3_stmt*, int, const void*, int, void(*)(void*));
extern int sqlite3_column_count(sqlite3_stmt*);
extern const char *sqlite3_column_name(sqlite3_stmt*, int);
extern int sqlite3_column_type(sqlite3_stmt*, int);
extern int sqlite3_column_bytes(sqlite3_stmt*, int);
extern int64_t sqlite3_column_int64(sqlite3_stmt*, int);
extern double sqlite3_column_double(sqlite3_stmt*, int);
extern const unsigned char *sqlite3_column_text(sqlite3_stmt*, int);
extern const void *sqlite3_column_blob(sqlite3_stmt*, int);

typedef struct { volatile LONG canceled; int timeout_ms; } sg_busy;
typedef struct { int64_t i; double d; const void *p; int32_t n; int32_t type; } sg_col;

static int sg_on_busy(void *arg, int count) {
	static const unsigned char delays[] = {1, 2, 5, 10, 15, 20, 25, 25, 25, 50, 50, 100};
	sg_busy *b = arg;
	int waited = 0, delay = 100, n = sizeof delays;
	for (int i = 0; i < count; i++) waited += i < n ? delays[i] : 100;
	if (count < n) delay = delays[count];
	if (b->canceled || waited >= b->timeout_ms) return 0;
	if (delay > b->timeout_ms - waited) delay = b->timeout_ms - waited;
	Sleep(delay);
	return 1;
}

static void sg_set_busy(sqlite3 *db, sg_busy *b, int ms) {
	b->timeout_ms = ms;
	sqlite3_busy_handler(db, sg_on_busy, b);
}

static int sg_prepare(sqlite3 *db, const char *sql, int n, unsigned flags, sqlite3_stmt **out, int *used) {
	const char *tail = sql;
	int rc = sqlite3_prepare_v3(db, sql, n, flags, out, &tail);
	*used = (int)(tail - sql);
	return rc;
}

static int sg_exec(sqlite3 *db, sqlite3_stmt *s, int64_t *rowid, int64_t *changes) {
	int rc;
	while ((rc = sqlite3_step(s)) == 100) {}
	if (rc == 101) {
		*rowid = sqlite3_last_insert_rowid(db);
		*changes = sqlite3_changes64(db);
	}
	return rc;
}

static int sg_step(sqlite3_stmt *s, sg_col *cols, int n, int *reprepared) {
	int rc = sqlite3_step(s);
	*reprepared = sqlite3_stmt_status(s, 5, 0);
	if (rc != 100) return rc;
	int have = sqlite3_column_count(s);
	for (int i = 0; i < n && i < have; i++) {
		sg_col *c = &cols[i];
		c->type = sqlite3_column_type(s, i);
		switch (c->type) {
		case 1: c->i = sqlite3_column_int64(s, i); break;
		case 2: c->d = sqlite3_column_double(s, i); break;
		case 3: c->p = sqlite3_column_text(s, i); c->n = sqlite3_column_bytes(s, i); break;
		case 4: c->p = sqlite3_column_blob(s, i); c->n = sqlite3_column_bytes(s, i); break;
		}
	}
	return rc;
}

static int sg_bind_bytes(sqlite3_stmt *s, int i, const void *p, int n, int text, int copy) {
	void (*del)(void*) = copy ? (void(*)(void*))-1 : 0;
	if (n == 0) p = "";
	return text ? sqlite3_bind_text(s, i, p, n, del) : sqlite3_bind_blob(s, i, p, n, del);
}
*/
import "C"

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

const (
	rcOK   = 0
	rcRow  = 100
	rcDone = 101

	typeInteger = 1
	typeFloat   = 2
	typeText    = 3
	typeBlob    = 4

	openReadWrite = 0x2
	openCreate    = 0x4
	openURI       = 0x40
	openNoMutex   = 0x8000

	preparePersistent = 0x1

	// Longer values are pinned and read in place, shorter ones cost less to copy.
	pinThreshold = 4096
	maxCached    = 48
	maxCachedSQL = 4096
)

func init() { sql.Register("sqlite", sqliteDriver{}) }

// Error is a failed SQLite call with its extended result code.
type Error struct {
	Code int
	msg  string
}

func (e *Error) Error() string { return e.msg }

type sqliteDriver struct{}

type conn struct {
	db    *C.sqlite3
	busy  *C.sg_busy
	cache map[string]*stmt

	mu     sync.Mutex // guards interrupting db against Close
	closed bool
}

// Open opens the database at the path before the first "?", then runs every _pragma parameter
// after it on the new connection, busy_timeout first.
func (sqliteDriver) Open(dsn string) (driver.Conn, error) {
	path, query, _ := strings.Cut(dsn, "?")
	params, err := url.ParseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("sqlite: bad DSN parameters: %w", err)
	}
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	c := &conn{
		busy:  (*C.sg_busy)(C.calloc(1, C.size_t(unsafe.Sizeof(C.sg_busy{})))),
		cache: make(map[string]*stmt),
	}
	rc := C.sqlite3_open_v2(cPath, &c.db, openReadWrite|openCreate|openURI|openNoMutex, nil)
	if rc != rcOK {
		err := c.failure(rc)
		c.Close()
		return nil, err
	}
	C.sqlite3_extended_result_codes(c.db, 1)

	var pragmas []string
	for _, p := range params["_pragma"] {
		if ms, ok := busyTimeout(p); ok {
			C.sg_set_busy(c.db, c.busy, C.int(ms))
			continue
		}
		pragmas = append(pragmas, p)
	}
	for _, p := range pragmas {
		if _, err := c.ExecContext(context.Background(), "PRAGMA "+p, nil); err != nil {
			c.Close()
			return nil, err
		}
	}
	return c, nil
}

func busyTimeout(pragma string) (int, bool) {
	rest, ok := strings.CutPrefix(pragma, "busy_timeout(")
	if !ok {
		return 0, false
	}
	ms, err := strconv.Atoi(strings.TrimSuffix(rest, ")"))
	return ms, err == nil
}

func (c *conn) failure(rc C.int) error {
	text := C.GoString(C.sqlite3_errstr(rc))
	if c.db != nil {
		if detail := C.GoString(C.sqlite3_errmsg(c.db)); detail != text {
			text += ": " + detail
		}
	}
	return &Error{Code: int(rc), msg: fmt.Sprintf("%s (%d)", text, int(rc))}
}

// watch interrupts the connection when ctx ends, until the returned stop is called. stop turns the
// failure of an interrupted call into the context's error.
func (c *conn) watch(ctx context.Context) (stop func(error) error, err error) {
	if ctx.Done() == nil {
		return func(err error) error { return err }, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stopped, fired := false, false
	canceled := (*int32)(unsafe.Pointer(&c.busy.canceled))
	cancel := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if stopped || c.closed {
			return
		}
		fired = true
		atomic.StoreInt32(canceled, 1)
		C.sqlite3_interrupt(c.db)
	})
	return func(err error) error {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if fired && !stopped && !c.closed {
			atomic.StoreInt32(canceled, 0)
		}
		stopped = true
		if err != nil && fired {
			return ctx.Err()
		}
		return err
	}, nil
}

type stmt struct {
	c          *conn
	sql        string
	p          *C.sqlite3_stmt
	params     int
	cacheable  bool
	columns    []string
	reprepared C.int
	pins       runtime.Pinner
}

// prepare compiles the first statement of query and returns what follows it. The statement is nil
// when only blanks and comments were left.
func (c *conn) prepare(query string) (*stmt, string, error) {
	if s := c.cache[query]; s != nil {
		delete(c.cache, query)
		return s, "", nil
	}
	if len(query) == 0 {
		return nil, "", nil
	}
	if len(query) > math.MaxInt32 {
		return nil, "", errors.New("sqlite: statement too long")
	}
	var p *C.sqlite3_stmt
	var used C.int
	flags := C.uint(0)
	if len(query) <= maxCachedSQL {
		flags = preparePersistent
	}
	rc := C.sg_prepare(c.db, (*C.char)(unsafe.Pointer(unsafe.StringData(query))), C.int(len(query)), flags, &p, &used)
	if rc != rcOK {
		return nil, "", c.failure(rc)
	}
	tail := strings.TrimSpace(query[used:])
	if p == nil {
		return nil, tail, nil
	}
	s := &stmt{c: c, sql: query, p: p, params: int(C.sqlite3_bind_parameter_count(p))}
	s.cacheable = tail == "" && len(query) <= maxCachedSQL
	return s, tail, nil
}

// release resets the statement and keeps it for the next use of the same SQL.
func (s *stmt) release() {
	c := s.c
	if !s.cacheable || c.closed {
		C.sqlite3_finalize(s.p)
		s.pins.Unpin()
		return
	}
	C.sqlite3_reset(s.p)
	if s.params > 0 {
		C.sqlite3_clear_bindings(s.p)
	}
	s.pins.Unpin()
	if c.cache[s.sql] != nil {
		C.sqlite3_finalize(s.p)
		return
	}
	if len(c.cache) >= maxCached {
		for k, old := range c.cache {
			C.sqlite3_finalize(old.p)
			delete(c.cache, k)
			break
		}
	}
	c.cache[s.sql] = s
}

func (s *stmt) bind(args []driver.NamedValue) error {
	if len(args) < s.params {
		return fmt.Errorf("sqlite: statement needs %d arguments, got %d", s.params, len(args))
	}
	for i := range s.params {
		if rc, err := s.bindOne(C.int(i+1), args[i].Value); err != nil {
			return err
		} else if rc != rcOK {
			return s.c.failure(rc)
		}
	}
	return nil
}

func (s *stmt) bindOne(i C.int, value driver.Value) (C.int, error) {
	switch v := value.(type) {
	case nil:
		return C.sqlite3_bind_null(s.p, i), nil
	case int64:
		return C.sqlite3_bind_int64(s.p, i, C.int64_t(v)), nil
	case float64:
		return C.sqlite3_bind_double(s.p, i, C.double(v)), nil
	case bool:
		n := C.int64_t(0)
		if v {
			n = 1
		}
		return C.sqlite3_bind_int64(s.p, i, n), nil
	case string:
		return s.bindBytes(i, unsafe.StringData(v), len(v), 1)
	case []byte:
		if v == nil {
			return C.sqlite3_bind_null(s.p, i), nil
		}
		return s.bindBytes(i, unsafe.SliceData(v), len(v), 0)
	}
	return 0, fmt.Errorf("sqlite: unsupported argument type %T", value)
}

func (s *stmt) bindBytes(i C.int, p *byte, n int, text C.int) (C.int, error) {
	if n > math.MaxInt32 {
		return 0, errors.New("sqlite: value too large")
	}
	copied := C.int(1)
	if n >= pinThreshold {
		s.pins.Pin(p)
		copied = 0
	}
	return C.sg_bind_bytes(s.p, i, unsafe.Pointer(p), C.int(n), text, copied), nil
}

type result struct{ rowid, changes int64 }

func (r result) LastInsertId() (int64, error) { return r.rowid, nil }
func (r result) RowsAffected() (int64, error) { return r.changes, nil }

// ExecContext runs every statement in query. Each one binds args from the first.
func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.closed {
		return nil, driver.ErrBadConn
	}
	stop, err := c.watch(ctx)
	if err != nil {
		return nil, err
	}
	res, err := c.exec(query, args)
	if err = stop(err); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *conn) exec(query string, args []driver.NamedValue) (res result, err error) {
	for query != "" {
		var s *stmt
		if s, query, err = c.prepare(query); err != nil {
			return res, err
		}
		if s == nil {
			continue
		}
		if err = s.bind(args); err == nil {
			var rowid, changes C.int64_t
			if rc := C.sg_exec(c.db, s.p, &rowid, &changes); rc != rcDone {
				err = c.failure(rc)
			}
			res = result{int64(rowid), int64(changes)}
		}
		s.release()
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

// QueryContext runs query and returns the rows of its last statement.
func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.closed {
		return nil, driver.ErrBadConn
	}
	stop, err := c.watch(ctx)
	if err != nil {
		return nil, err
	}
	for {
		s, tail, err := c.prepare(query)
		if err != nil {
			return nil, stop(err)
		}
		if s == nil && tail == "" {
			stop(nil)
			return &rows{done: true}, nil
		}
		if s == nil {
			query = tail
			continue
		}
		r := &rows{s: s, stop: stop}
		if err := s.bind(args); err != nil {
			s.release()
			return nil, stop(err)
		}
		if err := r.first(); err != nil {
			s.release()
			return nil, stop(err)
		}
		if tail == "" {
			return r, nil
		}
		for !r.done {
			if err := r.step(); err != nil {
				s.release()
				return nil, stop(err)
			}
		}
		s.release()
		query = tail
	}
}

type rows struct {
	s       *stmt
	cols    []C.sg_col
	pending bool // the row in cols has not been handed out yet
	done    bool
	stop    func(error) error
}

func (r *rows) first() error {
	s := r.s
	if s.columns == nil {
		s.loadColumns()
	}
	before := s.reprepared
	r.cols = make([]C.sg_col, len(s.columns))
	if err := r.step(); err != nil {
		return err
	}
	if s.reprepared != before {
		s.loadColumns()
		if len(s.columns) != len(r.cols) {
			r.cols = make([]C.sg_col, len(s.columns))
			C.sqlite3_reset(s.p)
			r.done = false
			return r.step()
		}
	}
	return nil
}

func (s *stmt) loadColumns() {
	s.columns = make([]string, C.sqlite3_column_count(s.p))
	for i := range s.columns {
		s.columns[i] = C.GoString(C.sqlite3_column_name(s.p, C.int(i)))
	}
}

func (r *rows) step() error {
	rc := C.sg_step(r.s.p, unsafe.SliceData(r.cols), C.int(len(r.cols)), &r.s.reprepared)
	switch rc {
	case rcRow:
		r.pending = true
	case rcDone:
		r.done = true
	default:
		return r.s.c.failure(rc)
	}
	return nil
}

func (r *rows) Columns() []string {
	if r.s == nil {
		return nil
	}
	return r.s.columns
}

func (r *rows) Close() error {
	if r.s == nil {
		return nil
	}
	r.s.release()
	r.s = nil
	r.done = true
	return r.stop(nil)
}

func (r *rows) Next(dest []driver.Value) error {
	if !r.pending && !r.done {
		if err := r.step(); err != nil {
			return r.interrupted(err)
		}
	}
	if !r.pending {
		return io.EOF
	}
	r.pending = false
	for i := range dest {
		dest[i] = columnValue(&r.cols[i])
	}
	return nil
}

func (r *rows) interrupted(err error) error {
	r.done = true
	return r.stop(err)
}

func columnValue(c *C.sg_col) driver.Value {
	switch c._type {
	case typeInteger:
		return int64(c.i)
	case typeFloat:
		return float64(c.d)
	case typeText:
		return C.GoStringN((*C.char)(c.p), C.int(c.n))
	case typeBlob:
		if c.n == 0 {
			return []byte{}
		}
		return C.GoBytes(c.p, C.int(c.n))
	}
	return nil
}

type tx struct {
	c   *conn
	ctx context.Context
}

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	if _, err := c.ExecContext(ctx, "BEGIN", nil); err != nil {
		return nil, err
	}
	return tx{c, ctx}, nil
}

// Commit rolls back when it fails with the transaction still open, as database/sql hands the
// connection to the next caller.
func (t tx) Commit() error {
	_, err := t.c.ExecContext(t.ctx, "COMMIT", nil)
	if err != nil {
		_ = t.Rollback()
	}
	return err
}

func (t tx) Rollback() error {
	if t.c.closed || C.sqlite3_get_autocommit(t.c.db) != 0 {
		return nil
	}
	_, err := t.c.ExecContext(context.Background(), "ROLLBACK", nil)
	return err
}

func (c *conn) ResetSession(context.Context) error {
	if c.closed {
		return driver.ErrBadConn
	}
	return nil
}

func (c *conn) IsValid() bool { return !c.closed }

func (c *conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	for _, s := range c.cache {
		C.sqlite3_finalize(s.p)
	}
	c.cache = nil
	rc := C.sqlite3_close_v2(c.db)
	C.free(unsafe.Pointer(c.busy))
	if rc != rcOK {
		return fmt.Errorf("sqlite: close failed (%d)", int(rc))
	}
	return nil
}

type preparedStmt struct {
	c     *conn
	query string
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(_ context.Context, query string) (driver.Stmt, error) {
	if c.closed {
		return nil, driver.ErrBadConn
	}
	s, _, err := c.prepare(query)
	if err != nil {
		return nil, err
	}
	if s != nil {
		s.release()
	}
	return preparedStmt{c, query}, nil
}

func (preparedStmt) Close() error  { return nil }
func (preparedStmt) NumInput() int { return -1 }

func (p preparedStmt) Exec(args []driver.Value) (driver.Result, error) {
	return p.c.ExecContext(context.Background(), p.query, named(args))
}

func (p preparedStmt) Query(args []driver.Value) (driver.Rows, error) {
	return p.c.QueryContext(context.Background(), p.query, named(args))
}

func (p preparedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return p.c.ExecContext(ctx, p.query, args)
}

func (p preparedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return p.c.QueryContext(ctx, p.query, args)
}

func named(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}
