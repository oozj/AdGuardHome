package home

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/configsync"
	"github.com/AdguardTeam/AdGuardHome/internal/forkupdate"
	"github.com/AdguardTeam/AdGuardHome/internal/version"
	"github.com/miekg/dns"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

var (
	instanceID                                            = rand.Text()
	updateRestart, updateReady, installing, installFailed atomic.Bool
	unavailable                                           = errors.New("node unavailable")
)

func probeAddr(addr netip.AddrPort) string {
	if addr.Addr().IsUnspecified() {
		host := netip.MustParseAddr("127.0.0.1")
		if addr.Addr().Is6() {
			host = netip.IPv6Loopback()
		}
		addr = netip.AddrPortFrom(host, addr.Port())
	}
	return addr.String()
}

// Confirm that the local web endpoint accepts requests and DNS answers a
// query before allowing the launcher to promote a downloaded executable.
func checkUpdateReadiness(c *configuration) {
	c.RLock()
	web := probeAddr(c.HTTPConfig.Address)
	var server string
	if c.DNS.ServePlainDNS && c.DNS.Port > 0 && len(c.DNS.BindHosts) > 0 {
		server = probeAddr(netip.AddrPortFrom(c.DNS.BindHosts[0], c.DNS.Port))
	}
	c.RUnlock()
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i := 0; i < 60; i++ {
		time.Sleep(500 * time.Millisecond)
		if !isRunning() {
			continue
		}
		resp, err := client.Get("http://" + web + "/control/status")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			continue
		}
		if server != "" {
			m := new(dns.Msg).SetQuestion("localhost.", dns.TypeA)
			a, _, e := (&dns.Client{Timeout: time.Second}).Exchange(m, server)
			if e != nil || a == nil || !a.Response || a.Rcode == dns.RcodeServerFailure {
				continue
			}
		}
		updateReady.Store(true)
		forkupdate.ReportReady()
		return
	}
}

type rolloutProgress struct {
	Target string `json:"target"`
	Node   string `json:"node"`
	State  string `json:"state"`
}
type rolloutState struct {
	mu       sync.Mutex
	progress rolloutProgress
}

func (s *configSyncService) rolling() bool {
	s.rollout.mu.Lock()
	defer s.rollout.mu.Unlock()
	return s.rollout.progress.State == "running"
}

func inOrder(nodes []cluster.Node, id string, step func(cluster.Node) error) error {
	if len(nodes) == 0 || nodes[0].ID != "local" {
		return unavailable
	}
	if id != "all" {
		for _, n := range nodes {
			if n.ID == id {
				return step(n)
			}
		}
		return unavailable
	}
	for _, n := range nodes[1:] {
		if err := step(n); err != nil {
			return err
		}
	}
	return step(nodes[0])
}

func (s *configSyncService) handleLatest(w http.ResponseWriter, r *http.Request) {
	_, role := s.nodes()
	if role != configsync.RolePrimary {
		w.WriteHeader(409)
		return
	}
	im, err := forkupdate.Latest(r.Context())
	if err != nil {
		http.Error(w, "Release unavailable", 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"version": im.Tag})
}

func (s *configSyncService) progressFile() string {
	return filepath.Join(s.workDir, ".agh-rollout.json")
}
func (s *configSyncService) handleRolloutStatus(w http.ResponseWriter, _ *http.Request) {
	s.rollout.mu.Lock()
	defer s.rollout.mu.Unlock()
	p := s.rollout.progress
	if p.State == "" {
		if b, e := os.ReadFile(s.progressFile()); e == nil && json.Unmarshal(b, &p) == nil {
			if p.Target != version.Version() {
				p.State = "failed"
			} else if updateReady.Load() {
				p.State = "done"
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}

func (s *configSyncService) handleRollout(w http.ResponseWriter, r *http.Request) {
	var req rolloutProgress
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Node == "" || req.Target == "" {
		w.WriteHeader(400)
		return
	}
	nodes, role := s.nodes()
	s.conf.RLock()
	// initUsers transfers the account list to the authentication service.
	// Require a real session or Basic Auth identity, including on userless installations.
	user, signedIn := webUserFromContext(r.Context())
	allowed := signedIn && user != nil && len(nodes) == len(s.conf.ConfigSync.Peers)+1
	s.conf.RUnlock()
	if !allowed || role != configsync.RolePrimary || !forkupdate.Managed() || !updateReady.Load() || s.rolling() || installing.Load() {
		w.WriteHeader(409)
		return
	}
	if inOrder(nodes, req.Node, func(cluster.Node) error { return nil }) != nil {
		w.WriteHeader(400)
		return
	}
	target, err := forkupdate.Latest(r.Context())
	if err != nil || target.Tag != req.Target {
		http.Error(w, "Release unavailable or changed", 409)
		return
	}
	if !s.syncMu.TryLock() {
		http.Error(w, "Sync in progress", 409)
		return
	}
	s.rollout.mu.Lock()
	s.rollout.progress = rolloutProgress{Target: target.Tag, State: "running", Node: req.Node}
	s.rollout.mu.Unlock()
	os.Remove(s.progressFile())
	go func() {
		defer s.syncMu.Unlock()
		err := inOrder(nodes, req.Node, func(n cluster.Node) error {
			s.rollout.mu.Lock()
			s.rollout.progress.Node = n.ID
			s.rollout.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			return s.updateOne(ctx, n, target.Tag)
		})
		s.rollout.mu.Lock()
		defer s.rollout.mu.Unlock()
		if err != nil {
			s.logger.Error("stopped release rollout", "node", s.rollout.progress.Node, "err", err)
			s.rollout.progress.State = "failed"
		} else if !updateRestart.Load() {
			s.rollout.progress.State = "done"
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"state": "running"})
}

func (s *configSyncService) updateOne(ctx context.Context, n cluster.Node, target string) error {
	res, err := s.readNode(ctx, n, cluster.Request{})
	if err != nil || !res.Healthy || res.Instance == "" {
		return unavailable
	}
	if res.Version == target {
		return nil
	}
	if !forkupdate.Newer(target, res.Version) {
		return errors.New("incompatible version")
	}
	if n.ID == "local" {
		if !installing.CompareAndSwap(false, true) {
			return unavailable
		}
		p := rolloutProgress{Target: target, Node: n.ID, State: "running"}
		b, _ := json.Marshal(p)
		if err = os.WriteFile(s.progressFile(), b, 0600); err != nil {
			installing.Store(false)
			return err
		}
		if err = s.install(ctx, target); err != nil {
			os.Remove(s.progressFile())
		}
		return err
	}
	_, err = cluster.Install(ctx, s.httpClient, n, cluster.Request{Target: target, Instance: res.Instance})
	if err != nil {
		return err
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			next, e := s.readNode(ctx, n, cluster.Request{})
			if e != nil {
				continue
			}
			if next.Failed || next.Instance != res.Instance && next.Version != target {
				return errors.New("installation failed or rolled back")
			}
			if next.Version == target && next.Instance != res.Instance && next.Healthy {
				return nil
			}
		}
	}
}

func (s *configSyncService) acceptInstall(_ context.Context, q cluster.Request) (cluster.Reply, error) {
	if !forkupdate.Managed() || !updateReady.Load() || q.Instance != instanceID || !forkupdate.Newer(q.Target, version.Version()) || !installing.CompareAndSwap(false, true) {
		return cluster.Reply{}, unavailable
	}
	installFailed.Store(false)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := s.install(ctx, q.Target); err != nil {
			s.logger.Error("installing release", "err", err)
		}
	}()
	return cluster.Reply{Version: version.Version()}, nil
}

func (s *configSyncService) install(ctx context.Context, target string) error {
	err := forkupdate.Stage(ctx, s.workDir, s.confPath, version.Version(), target)
	if err != nil {
		installFailed.Store(true)
		installing.Store(false)
		return fmt.Errorf("staging release: %w", err)
	}
	updateRestart.Store(true)
	scheduleConfigSyncRestart()
	return nil
}
