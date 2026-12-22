package querylog

import (
	"context"
	"database/sql"
	"os"
	"strings"

	"github.com/AdguardTeam/AdGuardHome/internal/filtering"
	"github.com/AdguardTeam/golibs/errors"
)

var errScanJSON = errors.Error("use JSON scanner")

// Use only the modern unrestricted search API. Legacy clients depend on a
// cursor after a bounded scan, including when a page has no matches.
func (l *queryLog) searchIndex(ctx context.Context, p *searchParams, cache clientCache) (out []*logEntry, ok bool) {
	x := l.index
	if x == nil || p.maxFileScanEntries != 0 || len(p.searchCriteria) == 0 || !l.conf.FileEnabled {
		return nil, false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	for i := range x.slots {
		if !l.searchGeneration(ctx, i, p, cache, &out) {
			return nil, false
		}
		if len(out) >= p.limit+p.offset {
			break
		}
	}
	x.hits.Add(1)
	return out, true
}

func (l *queryLog) readIndexed(ctx context.Context, s *indexFile, f *qLogFile, p *searchParams, cache clientCache, out *[]*logEntry) error {
	info, err := f.file.Stat()
	if err != nil || !s.same(info) {
		return errSource
	}
	if info.Size()-s.end > 4<<20 {
		return errScanJSON
	}
	f.position = info.Size() - 1
	if err = l.readTail(ctx, s, f, p, cache, out); err != nil || len(*out) >= p.limit+p.offset {
		return err
	}
	sql, args, err := l.indexSQL(ctx, s, p, cache)
	if err != nil || sql == "" {
		return err
	}
	q := indexPage{log: l, file: f, params: p, cache: cache, buf: make([]byte, maxEntrySize+1), end: s.end, entries: *out}
	if err = q.load(ctx, s.db, sql, args); err != nil {
		return err
	}
	*out = q.entries
	return nil
}

type indexPage struct {
	log     *queryLog
	file    *qLogFile
	params  *searchParams
	cache   clientCache
	buf     []byte
	entries []*logEntry
	end     int64
}

func (q *indexPage) consume(ctx context.Context, rows *sql.Rows, previous int64) (seen int, last int64, err error) {
	defer func() { _ = rows.Close() }()
	for len(q.entries) < q.params.limit+q.params.offset && rows.Next() {
		seen++
		var pos, n int64
		if err = rows.Scan(&pos, &n); err != nil {
			return 0, 0, err
		}
		if pos == previous {
			continue
		}
		if pos > previous {
			return 0, 0, errSource
		}
		previous = pos
		if err = q.readAt(ctx, pos, n); err != nil {
			return 0, 0, err
		}
	}
	return seen, previous, rows.Err()
}

func (q *indexPage) readAt(ctx context.Context, pos, n int64) error {
	if pos < 0 || n <= 0 || n > maxEntrySize || pos > q.end-n-1 {
		return errSource
	}
	if _, err := q.file.file.ReadAt(q.buf[:n+1], pos); err != nil || q.buf[n] != '\n' {
		return errSource
	}
	entry, _, err := q.log.matchLine(ctx, string(q.buf[:n]), q.params, q.cache)
	if err != nil {
		return err
	}
	if entry != nil {
		q.entries = append(q.entries, entry)
	}
	return nil
}

// Match the same domain, ID, IP and live client name as the JSON path.
// Client names and ignore flags are intentionally never persisted here.
func (l *queryLog) indexSQL(ctx context.Context, s *indexFile, p *searchParams, cache clientCache) (string, []any, error) {
	term, reasons, err := indexCriteria(p)
	if err != nil {
		return "", nil, err
	}
	// Each branch can walk a narrow index in reverse physical log order.
	// The merge handles records matching both a hostname and a client.
	var parts []string
	args := []any{s.end}
	add := func(column string, id int64) {
		q := "SELECT pos,len FROM queries WHERE pos<?1 AND " + column + "=?"
		args = append(args, id)
		if !p.olderThan.IsZero() {
			q += " AND ts<?"
			args = append(args, p.olderThan.UnixNano())
		}
		parts = append(parts, q)
	}
	if term == nil {
		for _, r := range reasons {
			add("reason", r)
		}
	} else if err = l.addTermMatches(ctx, s, term, cache, add); err != nil {
		return "", nil, err
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	return strings.Join(parts, " UNION ALL ") + " ORDER BY pos DESC LIMIT ?", args, nil
}

func (l *queryLog) searchGeneration(ctx context.Context, i int, p *searchParams, cache clientCache, out *[]*logEntry) bool {
	x := l.index
	f, err := newQLogFile(x.source(i))
	if err != nil {
		return os.IsNotExist(err)
	}
	defer func() { _ = f.Close() }()
	s := x.slots[i]
	if s == nil || s.invalid.Load() {
		return false
	}
	err = l.readIndexed(ctx, s, f, p, cache, out)
	if err != nil && ctx.Err() == nil && !errors.Is(err, errScanJSON) {
		s.invalid.Store(true)
		x.notify()
	}
	return err == nil
}

func (l *queryLog) readTail(ctx context.Context, s *indexFile, f *qLogFile, p *searchParams, cache clientCache, out *[]*logEntry) error {
	limit := p.offset + p.limit
	// Only read complete lines after the transaction's end offset. This
	// includes the latest batch while the asynchronous indexer catches up.
	for len(*out) < limit && f.position >= s.end {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, e := f.ReadNext()
		if e != nil {
			return e
		}
		entry, _, e := l.matchLine(ctx, line, p, cache)
		if e != nil {
			return e
		}
		if entry != nil {
			*out = append(*out, entry)
		}
	}
	return nil
}

func indexCriteria(p *searchParams) (*searchCriterion, []int64, error) {
	var term *searchCriterion
	var reasons []int64
	for i := range p.searchCriteria {
		c := &p.searchCriteria[i]
		switch c.criterionType {
		case ctTerm:
			term = c
		case ctReason:
			for _, name := range c.values {
				code, ok := filtering.ReasonByName[name]
				if !ok {
					return nil, nil, errScanJSON
				}
				reasons = append(reasons, int64(code))
			}
		default:
			return nil, nil, errScanJSON
		}
	}
	return term, reasons, nil
}

func (l *queryLog) addTermMatches(ctx context.Context, s *indexFile, term *searchCriterion, cache clientCache, add func(string, int64)) error {
	if term.value == "" || len(s.hosts) > maxHosts || len(s.clients) > maxClients {
		return errScanJSON
	}
	match := ctDomainOrClientCaseNonStrict
	if term.strict {
		match = ctDomainOrClientCaseStrict
	}
	count := 0
	for name, id := range s.hosts {
		if match(term.value, term.asciiVal, "", "", name, "") {
			add("h", id)
			count++
		}
		if count > 64 {
			return errScanJSON
		}
	}
	return l.addClientMatches(ctx, s, term, cache, add, count)
}

func (l *queryLog) addClientMatches(ctx context.Context, s *indexFile, term *searchCriterion, cache clientCache, add func(string, int64), count int) error {
	match := ctDomainOrClientCaseNonStrict
	if term.strict {
		match = ctDomainOrClientCaseStrict
	}
	for key, id := range s.clients {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name, err := l.indexClientName(key, cache)
		if err != nil {
			return err
		}
		if match(term.value, term.asciiVal, key.clientID, name, "", key.ip) {
			add("c", id)
			count++
		}
		if count > 64 {
			return errScanJSON
		}
	}
	return nil
}

func (q *indexPage) load(ctx context.Context, db *sql.DB, query string, args []any) error {
	limit := q.params.limit + q.params.offset
	for len(q.entries) < limit {
		count := min(512, max(32, 2*(limit-len(q.entries))))
		rows, queryErr := db.QueryContext(ctx, query, append(args, count)...)
		if queryErr != nil {
			return queryErr
		}
		seen, last, readErr := q.consume(ctx, rows, args[0].(int64))
		if readErr != nil {
			return readErr
		}
		if seen < count {
			break
		}
		args[0] = last
	}

	return nil
}

func (l *queryLog) indexClientName(key clientCacheKey, cache clientCache) (string, error) {
	cli, err := l.client(key.clientID, key.ip, cache)
	if err != nil {
		return "", errScanJSON
	}
	if cli == nil {
		return "", nil
	}
	return cli.Name, nil
}
