package querylog

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

// Each retained JSON file has an independent disposable database. Offsets
// always refer to the original bytes, never to a re-encoded DNS response.
const (
	indexBatch   = 1000
	reserveBytes = 128 << 20
	maxHosts     = 100000
	maxClients   = 8192
)

var (
	errUnindexable = errors.Error("log generation not indexable")
	errSpace       = errors.Error("insufficient space for log index")
	errSource      = errors.Error("query log changed")
)

type logIndex struct {
	logger   *slog.Logger
	slots    [2]*indexFile
	wake     chan struct{}
	free     func(string) (uint64, error)
	skipped  [2]os.FileInfo
	retry    [2]time.Time
	log, dir string
	mu       sync.RWMutex
	hits     atomic.Uint64
}

type indexFile struct {
	db      *sql.DB
	source  os.FileInfo
	hosts   map[string]int64
	clients map[clientCacheKey]int64
	end     int64
	invalid atomic.Bool
}

func newLogIndex(log string, logger *slog.Logger) *logIndex {
	return &logIndex{log: log, dir: log + ".index-v1", logger: logger, wake: make(chan struct{}, 1), free: freeIndexBytes}
}

func (x *logIndex) path(i int) string {
	return filepath.Join(x.dir, [2]string{"current.sqlite", "previous.sqlite"}[i])
}

func (x *logIndex) source(i int) string {
	if i == 1 {
		return x.log + ".1"
	}
	return x.log
}

func (x *logIndex) notify() {
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

func (x *logIndex) detach(i int) {
	if s := x.slots[i]; s != nil {
		_ = s.db.Close()
		x.slots[i] = nil
	}
}

func (x *logIndex) close() {
	x.mu.Lock()
	defer x.mu.Unlock()
	for i := range x.slots {
		x.detach(i)
	}
}

func (x *logIndex) privateDir() bool {
	fi, err := os.Lstat(x.dir)
	return err == nil && fi.IsDir() && fi.Mode().Perm()&0o077 == 0
}

// reset removes only files owned by the index, including SQLite side files.
// The caller holds mu for writing.
func (x *logIndex) reset(i int) {
	x.detach(i)
	x.skipped[i] = nil
	x.retry[i] = time.Time{}
	if !x.privateDir() {
		return
	}
	for _, s := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Remove(x.path(i) + s); err != nil && !os.IsNotExist(err) {
			x.logger.Warn("removing log index", "err", err)
		}
	}
}

func (x *logIndex) rotated() {
	x.reset(1)
	// Never move a database whose commits might still be in the WAL.
	if s := x.slots[0]; s != nil && !s.invalid.Load() && x.privateDir() {
		var busy, pages, checkpointed int
		err := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &checkpointed)
		x.detach(0)
		if err == nil && busy == 0 && pages == checkpointed {
			if err = os.Rename(x.path(0), x.path(1)); err != nil {
				x.logger.Warn("moving query log index", "err", err)
			}
		}
	}
	skipped := x.skipped[0]
	x.reset(0)
	x.skipped[1] = skipped
	x.notify()
}

func (x *logIndex) run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-x.wake:
		}

		more, err := x.step(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			x.logger.WarnContext(ctx, "query log index unavailable, using JSON", "err", err)
		}
		if more {
			timer.Reset(8 * time.Millisecond)
		} else {
			timer.Reset(time.Minute)
		}
	}
}

// step performs bounded work on each generation, so a busy current log
// cannot starve the older one. DNS writes only signal the worker.
func (x *logIndex) step(ctx context.Context) (more bool, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	space, e := x.availableSpace()
	if e != nil {
		return false, e
	}
	for i := range x.slots {
		if time.Now().Before(x.retry[i]) {
			continue
		}
		pending, advanceErr := x.advance(ctx, i, space)
		if advanceErr != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			x.deferGeneration(i, advanceErr)
			err = advanceErr
		}
		more = more || pending
	}
	return more, err
}

func (x *logIndex) advance(ctx context.Context, i int, space uint64) (bool, error) {
	f, err := os.Open(x.source(i))
	if os.IsNotExist(err) {
		x.reset(i)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errSource
	}
	if !x.shouldIndex(i, info) {
		return false, nil
	}
	s, err := x.generation(ctx, i, space, f, info)
	if err != nil {
		return false, err
	}
	if info.Size() == s.end {
		return false, nil
	}
	if err = s.append(ctx, f, info); err != nil {
		return false, err
	}
	return info.Size() > s.end, nil
}

func (s *indexFile) same(info os.FileInfo) bool {
	return os.SameFile(s.source, info) && info.Size() >= s.end &&
		(info.Size() > s.source.Size() || info.ModTime().Equal(s.source.ModTime()))
}

// Fingerprint the boundaries of the committed prefix. Reopening after a
// restart must not confuse a rotated or truncated file with its predecessor.
func fingerprint(f *os.File, end int64) ([]byte, error) {
	n := min(end, 4096)
	if n < 0 {
		return nil, errSource
	}
	b := make([]byte, 2*n)
	if _, err := f.ReadAt(b[:n], 0); err != nil {
		return nil, err
	}
	if _, err := f.ReadAt(b[n:], end-n); err != nil {
		return nil, err
	}
	h := sha256.Sum256(b)
	return h[:], nil
}

const indexSchema = `
CREATE TABLE IF NOT EXISTS meta(k INTEGER PRIMARY KEY CHECK(k=1), pos INTEGER, stamp INTEGER, sig BLOB);
CREATE TABLE IF NOT EXISTS hosts(id INTEGER PRIMARY KEY, host TEXT NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS clients(id INTEGER PRIMARY KEY, cid TEXT NOT NULL, ip TEXT NOT NULL, UNIQUE(cid,ip));
CREATE TABLE IF NOT EXISTS queries(pos INTEGER PRIMARY KEY, len INTEGER NOT NULL, ts INTEGER NOT NULL, h INTEGER NOT NULL, c INTEGER NOT NULL, reason INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS by_host ON queries(h);
CREATE INDEX IF NOT EXISTS by_client ON queries(c);
CREATE INDEX IF NOT EXISTS by_reason ON queries(reason);
CREATE INDEX IF NOT EXISTS by_time ON queries(ts);`

func (x *logIndex) open(ctx context.Context, i int, f *os.File, info os.FileInfo) (idx *indexFile, err error) {
	db, err := x.openDatabase(i)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	if _, err = db.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA cache_size=-4096; PRAGMA wal_autocheckpoint=512; PRAGMA temp_store=MEMORY;"+indexSchema); err != nil {
		return nil, err
	}
	s := &indexFile{db: db, source: info, hosts: make(map[string]int64), clients: make(map[clientCacheKey]int64)}
	if err = s.verifyPrefix(ctx, f, info); err != nil {
		return nil, err
	}
	if err = s.loadDictionaries(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *indexFile) loadDictionaries(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT id,host FROM hosts LIMIT ?", maxHosts+1)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var name string
		if err = rows.Scan(&id, &name); err != nil {
			_ = rows.Close()
			return err
		}
		s.hosts[name] = id
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows, err = s.db.QueryContext(ctx, "SELECT id,cid,ip FROM clients LIMIT ?", maxClients+1)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var k clientCacheKey
		if err = rows.Scan(&id, &k.clientID, &k.ip); err != nil {
			return err
		}
		s.clients[k] = id
	}
	return rows.Err()
}

func (s *indexFile) append(ctx context.Context, f *os.File, info os.FileInfo) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ins, err := tx.PrepareContext(ctx, "INSERT INTO queries VALUES(?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer func() { _ = ins.Close() }()
	r := bufio.NewReaderSize(io.NewSectionReader(f, s.end, info.Size()-s.end), maxEntrySize+1)
	pos := s.end
	pos, err = s.appendBatch(ctx, r, tx, ins, pos)
	if err != nil {
		return err
	}
	sig, err := fingerprint(f, pos)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO meta VALUES(1,?,?,?)", pos, info.ModTime().UnixNano(), sig); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.end, s.source = pos, info
	return nil
}

// Table and column names are compile-time constants. All log values are bound.
func dictID(ctx context.Context, tx *sql.Tx, table string, values ...any) (id int64, err error) {
	sqlInsert, sqlFind := "INSERT OR IGNORE INTO hosts(host) VALUES(?)", "SELECT id FROM hosts WHERE host=?"
	if table == "clients" {
		sqlInsert, sqlFind = "INSERT OR IGNORE INTO clients(cid,ip) VALUES(?,?)", "SELECT id FROM clients WHERE cid=? AND ip=?"
	}
	if _, err = tx.ExecContext(ctx, sqlInsert, values...); err != nil {
		return 0, err
	}
	err = tx.QueryRowContext(ctx, sqlFind, values...).Scan(&id)
	return id, err
}

func (x *logIndex) deferGeneration(i int, err error) {
	if errors.Is(err, errUnindexable) {
		info := x.slots[i].source
		x.reset(i)
		x.skipped[i] = info
		return
	}
	if !errors.Is(err, errSpace) {
		x.reset(i)
	}
	x.retry[i] = time.Now().Add(time.Minute)
}

func (x *logIndex) shouldIndex(i int, info os.FileInfo) bool {
	if info.Size() == 0 {
		x.reset(i)
		return false
	}
	if prev := x.skipped[i]; prev != nil {
		if os.SameFile(prev, info) && info.Size() >= prev.Size() {
			return false
		}
		x.reset(i)
	}
	if s := x.slots[i]; s != nil && (s.invalid.Load() || !s.same(info)) {
		x.reset(i)
	}
	return true
}

func (x *logIndex) generation(ctx context.Context, i int, space uint64, f *os.File, info os.FileInfo) (*indexFile, error) {
	if s := x.slots[i]; s != nil {
		return s, nil
	}
	if _, e := os.Stat(x.path(i)); os.IsNotExist(e) && space < reserveBytes+uint64(info.Size()/4)+(4<<20) {
		return nil, errSpace
	}
	s, err := x.open(ctx, i, f, info)
	if err != nil && ctx.Err() == nil && x.privateDir() {
		x.reset(i)
		s, err = x.open(ctx, i, f, info)
	}
	if err == nil {
		x.slots[i] = s
	}
	return s, err
}

func (x *logIndex) openDatabase(i int) (*sql.DB, error) {
	if e := os.Mkdir(x.dir, 0o700); e != nil && !os.IsExist(e) {
		return nil, e
	}
	if !x.privateDir() {
		return nil, errors.Error("unsafe query log index directory")
	}
	path := x.path(i)
	if st, e := os.Lstat(path); e == nil && (!st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0) {
		return nil, errors.Error("unsafe index path")
	}
	fd, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if e != nil {
		return nil, e
	}
	if e = fd.Close(); e != nil {
		return nil, e
	}
	path, e = filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	u := url.URL{Scheme: "file", Path: path}
	return sql.Open("sqlite", u.String())
}

func (s *indexFile) verifyPrefix(ctx context.Context, f *os.File, info os.FileInfo) error {
	db := s.db
	var sig []byte
	var stamp int64
	err := db.QueryRowContext(ctx, "SELECT pos,stamp,sig FROM meta WHERE k=1").Scan(&s.end, &stamp, &sig)
	if errors.Is(err, sql.ErrNoRows) {
		var count int
		if e := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM queries)").Scan(&count); e != nil || count != 0 {
			return errSource
		}
		return nil
	}
	if err != nil {
		return err
	}

	return s.checkPrefix(ctx, f, info, stamp, sig)
}

func (s *indexFile) checkPrefix(ctx context.Context, f *os.File, info os.FileInfo, stamp int64, sig []byte) error {
	if s.end <= 0 || s.end > info.Size() || s.end == info.Size() && stamp != info.ModTime().UnixNano() {
		return errSource
	}
	got, e := fingerprint(f, s.end)
	if e != nil || string(got) != string(sig) {
		return errSource
	}
	var check string
	if err := s.db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil || check != "ok" {
		return errors.Error("invalid log index")
	}
	return nil
}

func (s *indexFile) appendBatch(ctx context.Context, r *bufio.Reader, tx *sql.Tx, ins *sql.Stmt, pos int64) (int64, error) {
	for range indexBatch {
		line, e := r.ReadSlice('\n')
		if e == io.EOF && len(line) == 0 {
			break
		}
		if e == io.EOF {
			return 0, fmt.Errorf("partial final record at %d: %w", pos, e)
		}
		if e != nil {
			return 0, fmt.Errorf("%w: incomplete record at offset %d: %w", errUnindexable, pos, e)
		}

		if err := s.insertRecord(ctx, tx, ins, pos, line); err != nil {
			return 0, err
		}
		pos += int64(len(line))
	}
	return pos, nil
}

func (s *indexFile) insertRecord(ctx context.Context, tx *sql.Tx, ins *sql.Stmt, pos int64, line []byte) error {
	var row struct {
		T           time.Time
		QH, IP, CID string
		Result      struct{ Reason int }
	}
	if json.Unmarshal(line, &row) != nil || row.T.IsZero() {
		return fmt.Errorf("%w: invalid record at offset %d", errUnindexable, pos)
	}

	h, err := cachedID(s.hosts, row.QH, maxHosts, func() (int64, error) { return dictID(ctx, tx, "hosts", row.QH) })
	if err != nil {
		return err
	}
	key := clientCacheKey{clientID: row.CID, ip: row.IP}
	c, err := cachedID(s.clients, key, maxClients, func() (int64, error) { return dictID(ctx, tx, "clients", row.CID, row.IP) })
	if err != nil {
		return err
	}
	_, err = ins.ExecContext(ctx, pos, len(line)-1, row.T.UnixNano(), h, c, row.Result.Reason)
	return err
}

func cachedID[K comparable](cache map[K]int64, key K, limit int, lookup func() (int64, error)) (int64, error) {
	if id, ok := cache[key]; ok {
		return id, nil
	}
	if len(cache) >= limit {
		return 0, errUnindexable
	}
	id, err := lookup()
	if err == nil {
		cache[key] = id
	}
	return id, err
}

func (x *logIndex) availableSpace() (uint64, error) {
	space, e := x.free(filepath.Dir(x.log))
	if e != nil {
		return 0, e
	}
	if space < reserveBytes {
		for i := range x.slots {
			x.reset(i)
		}
		return 0, errSpace
	}
	return space, nil
}
