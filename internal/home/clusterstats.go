package home

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/configsync"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
)

type nodeReader func(context.Context, cluster.Node, cluster.Request) (cluster.Reply, error)

// Bound connection setup for all-node views without shortening the allowed
// search time for servers which are already connected. Direct requests keep
// their full timeout.
func (s *configSyncService) queryReader(all bool) nodeReader {
	if !all {
		return s.readNode
	}
	return func(ctx context.Context, n cluster.Node, q cluster.Request) (cluster.Reply, error) {
		if n.ID == "local" {
			return s.readNode(ctx, n, q)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		timer := time.AfterFunc(800*time.Millisecond, cancel)
		defer timer.Stop()
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { timer.Stop() }}
		return s.readNode(httptrace.WithClientTrace(ctx, trace), n, q)
	}
}

type dashboardStats struct {
	Data     *stats.StatsResp `json:"data"`
	Included []string         `json:"included"`
	Missing  []string         `json:"missing"`
}

func (s *configSyncService) handleClusterStats(w http.ResponseWriter, r *http.Request) {
	nodes, role := s.nodes()
	if role != configsync.RolePrimary {
		w.WriteHeader(http.StatusConflict)
		return
	}
	q := r.URL.Query()
	id := q.Get("node")
	if id != "all" {
		i := slices.IndexFunc(nodes, func(n cluster.Node) bool { return n.ID == id })
		if i < 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		nodes = nodes[i : i+1]
	}
	recent, err := strconv.ParseInt(q.Get("recent"), 10, 64)
	const hour = int64(time.Hour / time.Millisecond)
	if err != nil || recent < hour || recent%hour != 0 || recent > 365*24*hour {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	resp := collectStats(r.Context(), nodes, int(recent/hour), s.queryReader(id == "all"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}

func collectStats(ctx context.Context, nodes []cluster.Node, hours int, read nodeReader) dashboardStats {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	results := make([]*stats.Snapshot, len(nodes))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			reply, err := read(ctx, n, cluster.Request{StatsHours: hours})
			if err == nil && ctx.Err() == nil {
				results[i] = reply.Stats
			}
		})
	}
	wg.Wait()
	return combineStats(nodes, results, hours)
}

func combineStats(nodes []cluster.Node, results []*stats.Snapshot, hours int) dashboardStats {
	out := dashboardStats{Included: []string{}, Missing: []string{}}
	var valid []*stats.Snapshot
	hour := uint32(time.Now().Unix() / 3600)
	for i, snapshot := range results {

		if !snapshot.Valid(hours, hour) {
			out.Missing = append(out.Missing, nodes[i].ID)
			continue
		}
		valid = append(valid, snapshot)
		out.Included = append(out.Included, nodes[i].ID)
	}
	out.Data = stats.Aggregate(valid)
	return out
}
