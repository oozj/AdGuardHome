package home

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/stretchr/testify/require"
)

func TestCollectStats(t *testing.T) {
	now := uint32(time.Now().Unix() / 3600)
	nodes := []cluster.Node{{ID: "bad"}, {ID: "local"}, {ID: "new"}, {ID: "legacy"}, {ID: "offline"}, {ID: "wrong-hour"}}
	fetch := func(_ context.Context, n cluster.Node, q cluster.Request) (cluster.Reply, error) {
		if q.StatsHours != 1 || q.Limit != 0 {
			t.Error("invalid stats request")
		}
		switch n.ID {
		case "bad":
			return cluster.Reply{Stats: &stats.Snapshot{Hour: now - 1}}, nil
		case "legacy":
			return cluster.Reply{Version: "old"}, nil
		case "offline":
			return cluster.Reply{}, http.ErrServerClosed
		case "wrong-hour":
			return cluster.Reply{Stats: &stats.Snapshot{Hour: 6, Series: []stats.Hour{{Total: 1500}}}}, nil
		}
		return cluster.Reply{Stats: &stats.Snapshot{Hour: now, Series: []stats.Hour{{Total: 25}}}}, nil
	}
	all := collectStats(t.Context(), nodes, 1, fetch)
	require.Equal(t, []string{"local", "new"}, all.Included)
	require.Equal(t, []string{"bad", "legacy", "offline", "wrong-hour"}, all.Missing)
	require.Equal(t, uint64(50), all.Data.NumDNSQueries)
	single := collectStats(t.Context(), nodes[2:3], 1, fetch)
	require.Equal(t, uint64(25), single.Data.NumDNSQueries)
	empty := collectStats(t.Context(), nodes[3:5], 1, fetch)
	require.Nil(t, empty.Data)
	require.Len(t, empty.Missing, 2)
}

func TestStatsPairedRead(t *testing.T) {
	key := strings.Repeat("x", 32)
	server := httptest.NewServer(cluster.Receiver(func() string { return key }, func(ctx context.Context, q cluster.Request) (cluster.Reply, error) {
		return cluster.Reply{Stats: &stats.Snapshot{Hour: uint32(time.Now().Unix() / 3600), Series: make([]stats.Hour, q.StatsHours), Domains: map[string]uint64{"domain.test": 42}}}, nil
	}))
	defer server.Close()
	s := &configSyncService{httpClient: server.Client()}
	nodes := []cluster.Node{{ID: "paired", URL: server.URL, Key: key}, {ID: "unpaired", URL: server.URL, Key: strings.Repeat("y", 32)}}
	out := collectStats(t.Context(), nodes, 24, s.queryReader(true))
	require.Equal(t, []string{"unpaired"}, out.Missing)
	require.Equal(t, []string{"paired"}, out.Included)
	require.NotNil(t, out.Data)
	require.Len(t, out.Data.DNSQueries, 24)
	require.Equal(t, uint64(42), out.Data.TopQueried[0]["domain.test"])
}
