// Package cluster implements authenticated operations between paired DNS servers.
package cluster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/stats"
)

type Node struct {
	ID  string `json:"id"`
	URL string `json:"-"`
	Key string `json:"-"`
}

type Row = map[string]any

type Request struct {
	StatsHours int      `json:"stats_hours,omitempty"`
	Target     string   `json:"target,omitempty"`
	Instance   string   `json:"instance,omitempty"`
	Limit      int      `json:"limit"`
	Search     string   `json:"search,omitempty"`
	Reason     []string `json:"reason,omitempty"`
	Cursor     string   `json:"cursor,omitempty"`
	Before     string   `json:"before,omitempty"`
	Skip       int      `json:"skip,omitempty"`
}

type Reply struct {
	Stats    *stats.Snapshot `json:"stats,omitempty"`
	Platform string          `json:"package_platform,omitempty"`
	Instance string          `json:"instance,omitempty"`
	Healthy  bool            `json:"healthy,omitempty"`
	Failed   bool            `json:"failed,omitempty"`
	Rows     []Row           `json:"rows,omitempty"`
	Version  string          `json:"version,omitempty"`
	Now      time.Time       `json:"now"`
}

type Page struct {
	Data    []Row    `json:"data"`
	Missing []string `json:"missing"`
	Oldest  string   `json:"oldest"`
}

type position struct {
	Last  time.Time
	Count int
	Done  bool
	Delta time.Duration
}

type item struct {
	index int
	at    time.Time
	row   Row
}

// Merge advances each server only by the records actually returned to the UI.
// Timestamp ties use configured node order, then native log order.
func Merge(ctx context.Context, nodes []Node, q Request, fetch func(context.Context, Node, Request) (Reply, error)) (Page, error) {
	p := Page{Data: []Row{}, Missing: []string{}}
	if q.Limit < 1 || q.Limit > 100 || len(q.Cursor) > 16384 {
		return p, errors.New("bad page")
	}
	positions := map[string]position{}
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(b, &positions) != nil || positions == nil {
			return p, errors.New("bad cursor")
		}
	}
	var wg sync.WaitGroup
	results := make([][]item, len(nodes))
	states := make([]position, len(nodes))
	failed := make([]bool, len(nodes))
	slots := make(chan struct{}, 8)
	for i, n := range nodes {
		pos := positions[n.ID]
		states[i] = pos
		if pos.Done {
			continue
		}
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				failed[i] = true
				return
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			req := Request{Search: q.Search, Reason: q.Reason, Limit: q.Limit + 1, Skip: pos.Count}
			if !pos.Last.IsZero() {
				req.Before = pos.Last.Format(time.RFC3339Nano)
			}
			res, err := fetch(ctx, n, req)
			if err != nil || ctx.Err() != nil || len(res.Rows) > req.Limit {
				failed[i] = true
				return
			}
			if q.Cursor == "" && !res.Now.IsZero() {
				d := time.Since(res.Now).Round(time.Second)
				if d.Abs() > 30*time.Second {
					states[i].Delta = d
				}
			}
			for _, row := range res.Rows {
				raw, _ := row["time"].(string)
				at, err := time.Parse(time.RFC3339Nano, raw)
				if err != nil {
					failed[i] = true
					return
				}
				row["source_node"] = n.ID
				if states[i].Delta != 0 {
					row["source_time"] = raw
					row["time"] = at.Add(states[i].Delta).Format(time.RFC3339Nano)
				}
				results[i] = append(results[i], item{i, at, row})
			}
		})
	}
	wg.Wait()
	var rows []item
	for i, n := range nodes {
		if failed[i] {
			p.Missing = append(p.Missing, n.ID)
			continue
		}
		rows = append(rows, results[i]...)
	}
	slices.SortStableFunc(rows, func(a, b item) int {
		return b.at.Add(states[b.index].Delta).Compare(a.at.Add(states[a.index].Delta))
	})
	used := make([]int, len(nodes))
	for _, r := range rows[:min(len(rows), q.Limit)] {
		used[r.index]++
		p.Data = append(p.Data, r.row)
	}
	more := false
	next := map[string]position{}
	for i, n := range nodes {
		if failed[i] {
			next[n.ID] = states[i]
			continue
		}
		// Native file seeking requires an exact record timestamp.  If a
		// timestamp spans pages, retain the prior boundary and skip the
		// consumed prefix instead of discarding rows sharing that time.
		k := used[i]
		states[i].Done = k == len(results[i])
		if k > 0 && !states[i].Done {
			last := results[i][k-1].at
			if results[i][k].at.Equal(last) {
				states[i].Count += k
			} else {
				states[i].Last = last
				states[i].Count = 0
			}
		}
		more = more || used[i] < len(results[i])
		next[n.ID] = states[i]
	}
	if more {
		b, err := json.Marshal(next)
		if err != nil {
			return p, err
		}
		p.Oldest = base64.RawURLEncoding.EncodeToString(b)
	}
	return p, nil
}
