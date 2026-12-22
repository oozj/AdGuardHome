package stats

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAggregateStats(t *testing.T) {
	a := &Snapshot{
		Hour: 300, Series: []Hour{{Total: 90, Blocked: 9}, {Total: 10, Safe: 1}}, ProcessingUS: 100000,
		Domains: map[string]uint64{"same.test": 20, "only-a.test": 30}, Clients: map[string]uint64{"shared": 8},
		Responses: map[string]uint64{"server": 100}, UpstreamUS: map[string]uint64{"server": 200000},
	}
	b := &Snapshot{
		Hour: 300, Series: []Hour{{Total: 10, Blocked: 1}, {Total: 90, Parental: 3}, {Total: 200, Search: 7}}, ProcessingUS: 1500000,
		Domains: map[string]uint64{"same.test": 15}, Clients: map[string]uint64{"shared": 9},
		Responses: map[string]uint64{"server": 300}, UpstreamUS: map[string]uint64{"server": 3000000},
	}
	require.False(t, b.Valid(2, 300))
	b.Series = []Hour{{Total: 100, Blocked: 1, Parental: 3}, {Total: 200, Search: 7}}
	require.True(t, b.Valid(2, 300))
	require.False(t, b.Valid(2, 301))
	sum := Aggregate([]*Snapshot{a, b})
	require.Equal(t, []uint64{190, 210}, sum.DNSQueries)
	require.Equal(t, uint64(400), sum.NumDNSQueries)
	require.Equal(t, uint64(10), sum.NumBlockedFiltering)
	require.Equal(t, uint64(7), sum.NumReplacedSafesearch)
	require.Equal(t, uint64(3), sum.NumReplacedParental)
	require.InDelta(t, 0.004, sum.AvgProcessingTime, 1e-9)
	require.InDelta(t, 0.008, sum.TopUpstreamsAvgTime[0]["server"], 1e-9)
	require.Equal(t, uint64(35), sum.TopQueried[0]["same.test"])
	require.Equal(t, uint64(17), sum.TopClients[0]["shared"])
}

func TestSnapshotWeightedByRequest(t *testing.T) {
	s := &StatsCtx{shouldCountClient: func([]string) bool { return true }}
	a := &unitDB{NTotal: 90, TimeAvg: 1000, NResult: make([]uint64, resultLast)}
	b := &unitDB{NTotal: 10, TimeAvg: 9000, NResult: make([]uint64, resultLast)}
	snap := s.snapshot([]*unitDB{a, b}, 800)
	require.InDelta(t, 0.0018, Aggregate([]*Snapshot{snap}).AvgProcessingTime, 1e-9)
}

func TestSnapshotFromStatsStore(t *testing.T) {
	s := newTestStatsCtx(t, Config{Enabled: true, Limit: 30 * 24 * time.Hour})
	s.Start()
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	for range 13 {
		s.Update(&Entry{Domain: "example.test", Client: "client", Result: RFiltered, ProcessingTime: 3 * time.Millisecond})
	}
	for _, hours := range []int{24, 168, 720} {
		snapshot, err := ReadSnapshot(s, hours)
		require.NoError(t, err)
		want, ok := s.getData(uint32(hours))
		require.True(t, ok)
		got := Aggregate([]*Snapshot{snapshot})
		require.Equal(t, uint64(13), got.NumDNSQueries)
		require.Equal(t, want.NumBlockedFiltering, got.NumBlockedFiltering)
		require.Equal(t, want.DNSQueries, got.DNSQueries)
		require.Equal(t, want.TopBlocked, got.TopBlocked)
		require.Equal(t, want.TopClients, got.TopClients)
	}
	_, err := ReadSnapshot(s, 721)
	require.Error(t, err)
}
