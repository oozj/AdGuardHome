package stats

import (
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

// Hour is one UTC bucket in an authenticated statistics snapshot.
type Hour struct {
	Total    uint64
	Blocked  uint64
	Safe     uint64
	Search   uint64
	Parental uint64
}

// Snapshot keeps the time series independent of query-log retention. It
// contains counts, not raw queries, settings or credentials.
type Snapshot struct {
	Domains, Blocked, Clients, Responses, UpstreamUS map[string]uint64
	Series                                           []Hour
	ProcessingUS                                     float64
	Hour                                             uint32
}

// Valid rejects mismatched time frames instead of shifting a server's series.
func (s *Snapshot) Valid(hours int, end uint32) bool {
	return s != nil && hours > 0 && len(s.Series) == hours && s.Hour == end
}

// ReadSnapshot reads only statistics already collected on this server.
func ReadSnapshot(source Interface, hours int) (*Snapshot, error) {
	s, ok := source.(*StatsCtx)
	if !ok || s == nil || hours < 1 || hours > 24*365 {
		return nil, errors.Error("invalid statistics interval")
	}
	s.confMu.RLock()
	allowed := s.enabled && time.Duration(hours)*time.Hour <= s.limit
	view := &StatsCtx{ignored: s.ignored, shouldCountClient: s.shouldCountClient}
	s.confMu.RUnlock()
	if !allowed {
		return nil, errors.Error("statistics unavailable for interval")
	}
	units, id := s.loadUnits(uint32(hours))
	if len(units) != hours {
		return nil, errors.Error("statistics unavailable")
	}
	return view.snapshot(units, id), nil
}

func (s *StatsCtx) snapshot(units []*unitDB, id uint32) *Snapshot {
	snap := &Snapshot{Hour: id, Series: make([]Hour, len(units)), Domains: topAddrs{}, Blocked: topAddrs{}, Clients: topAddrs{}, Responses: topAddrs{}, UpstreamUS: topAddrs{}}
	clients := topClientPairs(s)
	for i, u := range units {
		snap.Series[i] = Hour{Total: u.NTotal, Blocked: u.NResult[RFiltered], Safe: u.NResult[RSafeBrowsing], Search: u.NResult[RSafeSearch], Parental: u.NResult[RParental]}
		// Stored hourly averages are integral microseconds.
		snap.ProcessingUS += float64(u.TimeAvg) * float64(u.NTotal)
		s.addDomainCounts(snap.Domains, u.Domains)
		s.addDomainCounts(snap.Blocked, u.BlockedDomains)
		for _, p := range clients(u) {
			snap.Clients[p.Name] += p.Count
		}
		for _, p := range u.UpstreamsResponses {
			snap.Responses[p.Name] += p.Count
		}
		for _, p := range u.UpstreamsTimeSum {
			snap.UpstreamUS[p.Name] += p.Count
		}
	}
	return snap
}

func addCounts(dst, src topAddrs) {
	for k, v := range src {
		dst[k] += v
	}
}

// Aggregate combines equal-length, aligned snapshots and ranks the merged
// keys. Hourly top lists are already bounded in the original bbolt data.
func Aggregate(snapshots []*Snapshot) *StatsResp {
	if len(snapshots) == 0 {
		return nil
	}
	first := snapshots[0]
	units := make([]*unitDB, len(first.Series))
	for i := range units {
		units[i] = &unitDB{NResult: make([]uint64, resultLast)}
	}
	domains, blocked, clients := topAddrs{}, topAddrs{}, topAddrs{}
	responses, upstream := topAddrs{}, topAddrs{}
	var totalUS float64
	resp := &StatsResp{}
	for _, snap := range snapshots {
		if !snap.Valid(len(units), first.Hour) {
			return nil
		}
		totalUS += snap.ProcessingUS
		for i, h := range snap.Series {
			u := units[i]
			u.NTotal += h.Total
			u.NResult[RFiltered] += h.Blocked
			u.NResult[RSafeBrowsing] += h.Safe
			u.NResult[RSafeSearch] += h.Search
			u.NResult[RParental] += h.Parental
			resp.NumDNSQueries += h.Total
			resp.NumBlockedFiltering += h.Blocked
			resp.NumReplacedSafebrowsing += h.Safe
			resp.NumReplacedSafesearch += h.Search
			resp.NumReplacedParental += h.Parental
		}
		addCounts(domains, snap.Domains)
		addCounts(blocked, snap.Blocked)
		addCounts(clients, snap.Clients)
		addCounts(responses, snap.Responses)
		addCounts(upstream, snap.UpstreamUS)
	}
	if resp.NumDNSQueries > 0 {
		resp.AvgProcessingTime = microsecondsToSeconds(totalUS / float64(resp.NumDNSQueries))
	}
	resp.TopQueried = convertTopSlice(convertMapToSlice(domains, maxDomains))
	resp.TopBlocked = convertTopSlice(convertMapToSlice(blocked, maxDomains))
	resp.TopClients = convertTopSlice(convertMapToSlice(clients, maxClients))
	resp.TopUpstreamsResponses = convertTopSlice(convertMapToSlice(responses, maxUpstreams))
	resp.TopUpstreamsAvgTime = mergedAverages(responses, upstream)
	(&StatsCtx{}).fillCollectedStats(resp, units, first.Hour)
	return resp
}

func (s *StatsCtx) addDomainCounts(dst topAddrs, pairs []countPair) {
	for _, p := range pairs {
		if !s.ignored.Has(p.Name) {
			dst[p.Name] += p.Count
		}
	}
}

func mergedAverages(responses, upstream topAddrs) []topAddrsFloat {
	averages := topAddrsFloat{}
	for k, n := range responses {
		if n > 0 && upstream[k] > 0 {
			averages[k] = microsecondsToSeconds(float64(upstream[k]) / float64(n))
		}
	}
	return prepareTopUpstreamsAvgTime(averages)
}
