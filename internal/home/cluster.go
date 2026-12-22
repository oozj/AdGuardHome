package home

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/AdguardTeam/AdGuardHome/internal/aghhttp"
	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/configsync"
	"github.com/AdguardTeam/AdGuardHome/internal/forkupdate"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/AdguardTeam/AdGuardHome/internal/version"
)

func (s *configSyncService) registerCluster(reg aghhttp.Registrar, mux *http.ServeMux) {
	reg.Register(http.MethodGet, "/control/cluster/nodes", s.handleNodes)
	reg.Register(http.MethodGet, "/control/cluster/logs", s.handleMergedLogs)
	reg.Register(http.MethodGet, "/control/cluster/stats", s.handleClusterStats)
	reg.Register(http.MethodGet, "/control/cluster/latest", s.handleLatest)
	reg.Register(http.MethodGet, "/control/cluster/progress", s.handleRolloutStatus)
	reg.Register(http.MethodPost, "/control/cluster/rollout", s.handleRollout)
	token := func() string {
		s.conf.RLock()
		defer s.conf.RUnlock()
		if s.conf.ConfigSync.Role != configsync.RoleSecondary {
			return ""
		}
		return s.conf.ConfigSync.Token
	}
	mux.Handle(cluster.ReadPath, cluster.Receiver(token, readLocalPage))
	mux.Handle(cluster.UpdatePath, cluster.InstallReceiver(token, s.acceptInstall))
	mux.Handle(cluster.PackagePath, cluster.Packages(token, s.servePackage))
}

func readLocalPage(ctx context.Context, q cluster.Request) (cluster.Reply, error) {
	res := cluster.Reply{Version: version.Version()}
	if q.StatsHours != 0 {
		snapshot, err := stats.ReadSnapshot(globalContext.stats, q.StatsHours)
		res.Stats = snapshot
		return res, err
	}
	if q.Limit == 0 {
		res.Platform = forkupdate.Platform()
		res.Healthy = updateReady.Load() && isRunning()
		res.Instance = instanceID
		res.Failed = installFailed.Load()
		return res, nil
	}
	var err error
	res.Rows, err = globalContext.queryLog.ReadPage(ctx, q.Search, q.Reason, q.Before, q.Limit, q.Skip)
	return res, err
}

func (s *configSyncService) nodes() ([]cluster.Node, configsync.Role) {
	s.conf.RLock()
	defer s.conf.RUnlock()
	cfg := s.conf.ConfigSync
	nodes := []cluster.Node{{ID: "local"}}
	if cfg.Role == configsync.RolePrimary {
		for _, peer := range cfg.Peers {
			u, err := url.Parse(peer.Endpoint)
			if err != nil || !validEndpoint(u) {
				continue
			}
			id := u.Scheme + "://" + u.Host
			if slices.ContainsFunc(nodes, func(n cluster.Node) bool { return n.ID == id }) {
				continue
			}
			nodes = append(nodes, cluster.Node{ID: id, URL: id, Key: peer.Token})
		}
	}
	return nodes, cfg.Role
}

func (s *configSyncService) readNode(ctx context.Context, n cluster.Node, q cluster.Request) (cluster.Reply, error) {
	if n.ID == "local" {
		return readLocalPage(ctx, q)
	}
	return cluster.Read(ctx, s.httpClient, n, q)
}

func (s *configSyncService) handleNodes(w http.ResponseWriter, r *http.Request) {
	nodes, role := s.nodes()
	type status struct {
		ID      string `json:"id"`
		Version string `json:"version,omitempty"`
	}
	list := make([]status, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		list[i].ID = n.ID
		if r.URL.Query().Get("versions") == "true" {
			wg.Go(func() {
				reply, err := s.readNode(r.Context(), n, cluster.Request{})
				if err == nil {
					list[i].Version = reply.Version
				}
			})
		}
	}
	wg.Wait()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"nodes": list, "role": role})
}

func (s *configSyncService) handleMergedLogs(w http.ResponseWriter, r *http.Request) {
	nodes, role := s.nodes()
	if role != configsync.RolePrimary {
		w.WriteHeader(http.StatusConflict)
		return
	}
	q := r.URL.Query()
	if id := q.Get("node"); id != "all" {
		idx := slices.IndexFunc(nodes, func(n cluster.Node) bool { return n.ID == id })
		if idx < 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		nodes = nodes[idx : idx+1]
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := cluster.Merge(r.Context(), nodes, cluster.Request{
		Search: q.Get("search"), Reason: q["reason"], Cursor: q.Get("cursor"), Limit: limit,
	}, s.queryReader(q.Get("node") == "all"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(page)
}

func validEndpoint(u *url.URL) bool {
	return u.Host != "" && u.User == nil && u.Path == configsync.ReceivePath && (u.Scheme == "http" || u.Scheme == "https")
}
