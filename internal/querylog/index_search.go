package querylog

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/AdguardTeam/AdGuardHome/internal/filtering"
)

var errScanJSON = errors.New("use JSON scanner")

// Use only the modern unrestricted search API. Legacy clients depend on a
// cursor after a bounded scan, including when a page has no matches.
func (l *queryLog) searchIndex(ctx context.Context, p *searchParams, cache clientCache) (out []*logEntry, ok bool) {
	x := l.index
	if x == nil || p.maxFileScanEntries != 0 || len(p.searchCriteria) == 0 || !l.conf.FileEnabled {
		return nil, false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	for i, s := range x.slots {
		path := x.source(i)
		f, err := newQLogFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, false
		}
		if s == nil || s.invalid.Load() {
			f.Close()
			return nil, false
		}
		err = l.readIndexed(ctx, s, f, p, cache, &out)
		f.Close()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, errScanJSON) {
				s.invalid.Store(true)
				x.notify()
			}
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
	limit := p.offset + p.limit
	// Only read complete lines after the transaction's end offset. This
	// includes the latest batch while the asynchronous indexer catches up.
	f.position = info.Size() - 1
	for f.position >= s.end {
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
		if len(*out) == limit {
			return nil
		}
	}
	sql, args, err := l.indexSQL(ctx, s, p, cache)
	if err != nil || sql == "" {
		return err
	}
	buf := make([]byte, maxEntrySize+1)
	for len(*out) < limit {
		count := min(512, max(32, 2*(limit-len(*out))))
		rows, err := s.db.QueryContext(ctx, sql, append(args, count)...)
		if err != nil {
			return err
		}
		seen := 0
		previous := args[0].(int64)
		err = func() error {
			defer rows.Close()
			for rows.Next() {
				seen++
				var pos, n int64
				if err = rows.Scan(&pos, &n); err != nil {
					return err
				}
				if pos == previous {
					continue
				}
				if pos > previous || pos < 0 || n <= 0 || n > maxEntrySize || pos > s.end-n-1 {
					return errSource
				}
				previous = pos
				if _, err = f.file.ReadAt(buf[:n+1], pos); err != nil || buf[n] != '\n' {
					return errSource
				}
				entry, _, e := l.matchLine(ctx, string(buf[:n]), p, cache)
				if e != nil {
					return e
				}
				if entry != nil {
					*out = append(*out, entry)
				}
				if len(*out) == limit {
					break
				}
			}
			return rows.Err()
		}()
		if err != nil || seen < count {
			return err
		}
		args[0] = previous
	}
	return nil
}

// Match the same domain, ID, IP and live client name as the JSON path.
// Client names and ignore flags are intentionally never persisted here.
func (l *queryLog) indexSQL(ctx context.Context, s *indexFile, p *searchParams, cache clientCache) (string, []any, error) {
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
					return "", nil, errScanJSON
				}
				reasons = append(reasons, int64(code))
			}
		default:
			return "", nil, errScanJSON
		}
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
	} else {
		if term.value == "" || len(s.hosts) > maxHosts || len(s.clients) > maxClients {
			return "", nil, errScanJSON
		}
		match := ctDomainOrClientCaseNonStrict
		if term.strict {
			match = ctDomainOrClientCaseStrict
		}
		for name, id := range s.hosts {
			if match(term.value, term.asciiVal, "", "", name, "") {
				add("h", id)
			}
			if len(parts) > 64 {
				return "", nil, errScanJSON
			}
		}
		for key, id := range s.clients {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			cli, err := l.client(key.clientID, key.ip, cache)
			if err != nil {
				return "", nil, errScanJSON
			}
			name := ""
			if cli != nil {
				name = cli.Name
			}
			if match(term.value, term.asciiVal, key.clientID, name, "", key.ip) {
				add("c", id)
			}
			if len(parts) > 64 {
				return "", nil, errScanJSON
			}
		}
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	return strings.Join(parts, " UNION ALL ") + " ORDER BY pos DESC LIMIT ?", args, nil
}
