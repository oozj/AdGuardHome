package home

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/forkupdate"
	"github.com/AdguardTeam/AdGuardHome/internal/version"
	"github.com/AdguardTeam/golibs/errors"
)

// releaseCatalog uses the primary's own TLS verification even when a peer
// supplies the route. No node is trusted to advertise its own download URL.
func (s *configSyncService) releaseCatalog(ctx context.Context, nodes []cluster.Node) (forkupdate.Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	type result struct {
		release forkupdate.Release
		err     error
	}
	ready := make(chan result, len(nodes))
	for i, n := range nodes {
		go func() { rel, err := s.catalogVia(ctx, n, i == 0); ready <- result{rel, err} }()
	}
	for range nodes {
		select {
		case <-ctx.Done():
			return forkupdate.Release{}, ctx.Err()
		case r := <-ready:
			if _, ok := r.release.Assets[forkupdate.Platform()]; r.err == nil && ok {
				return r.release, nil
			}
		}
	}
	return forkupdate.Release{}, errors.Error("could not verify release metadata over any route")
}

// rolloutPackages belongs to one serial rollout. A verified file survives
// restarts of the selected source and is reused by every compatible target.
type rolloutPackages struct {
	nodes   []cluster.Node
	release forkupdate.Release
	files   map[string]*os.File
}

func (p *rolloutPackages) close() {
	for platform, f := range p.files {
		_ = f.Close()
		delete(p.files, platform)
	}
}

func openPackage(ctx context.Context, q cluster.Package) (io.ReadCloser, error) {
	if q.Platform == forkupdate.Platform() && q.Tag == version.Version() {
		if file, err := runningPackage(q.Size); err == nil {
			return file, nil
		}
	}
	return forkupdate.OpenAsset(ctx, q.Tag, q.Platform)
}

func (p *rolloutPackages) get(ctx context.Context, s *configSyncService, platform string) (forkupdate.Image, *os.File, error) {
	im, ok := p.release.Assets[platform]
	if !ok || im.Tag != p.release.Tag || !forkupdate.ValidPlatform(platform) {
		return im, nil, errors.Error("missing platform asset")
	}
	if file := p.files[platform]; file != nil {
		return im, file, nil
	}
	q := cluster.Package{Action: cluster.Fetch, Platform: platform, Tag: im.Tag, Size: im.Size, Digest: im.Digest}
	sources := make([]forkupdate.Source, 0, len(p.nodes))
	for _, n := range p.nodes {
		sources = append(sources, func(ctx context.Context) (io.ReadCloser, error) {
			if n.ID == "local" {
				return openPackage(ctx, q)
			}
			return cluster.Transfer(ctx, s.httpClient, n, q, nil)
		})
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	file, i, err := forkupdate.FirstVerified(fetchCtx, s.workDir, im, sources)
	if err != nil {
		return im, nil, err
	}
	p.files[platform] = file
	s.logger.InfoContext(ctx, "verified shared release package", "source", p.nodes[i].ID, "version", im.Tag, "platform", platform)
	return im, file, nil
}

func (s *configSyncService) pushPackage(ctx context.Context, n cluster.Node, status cluster.Reply, im forkupdate.Image, file *os.File) error {
	q := cluster.Package{Action: cluster.Stage, Platform: status.Platform, Instance: status.Instance, Tag: im.Tag, Size: im.Size, Digest: im.Digest}
	body, err := cluster.Transfer(ctx, s.httpClient, n, q, io.NewSectionReader(file, 0, im.Size))
	if err != nil {
		return fmt.Errorf("sending shared package: %w", err)
	}
	_ = body.Close()
	return nil
}

func (s *configSyncService) stageShared(ctx context.Context, im forkupdate.Image, body io.Reader) error {
	return s.finishStage(forkupdate.StageStream(ctx, s.workDir, s.confPath, version.Version(), im, body))
}

func (s *configSyncService) servePackage(w http.ResponseWriter, r *http.Request, q cluster.Package) {
	if q.Action == cluster.Index {
		cluster.ServeIndex(w, r)
		return
	}
	if q.Size < 1 || q.Size >= cluster.MaxPackage || !forkupdate.ValidPlatform(q.Platform) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	switch q.Action {
	case cluster.Fetch:
		s.serveFetch(ctx, w, r, q)
	case cluster.Stage:
		s.serveStage(ctx, w, r, q)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *configSyncService) catalogVia(ctx context.Context, n cluster.Node, local bool) (forkupdate.Release, error) {
	if local {
		return forkupdate.Catalog(ctx, nil)
	}
	select {
	case <-ctx.Done():
		return forkupdate.Release{}, ctx.Err()
	case <-time.After(2 * time.Second):
	}
	tr := cluster.IndexTransport(ctx, s.httpClient, n)
	defer tr.CloseIdleConnections()
	return forkupdate.Catalog(ctx, tr)
}

func runningPackage(size int64) (*os.File, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != size {
		return nil, unavailable
	}
	return os.Open(path)
}

func (s *configSyncService) serveFetch(ctx context.Context, w http.ResponseWriter, r *http.Request, q cluster.Package) {
	if r.ContentLength != 0 {
		w.WriteHeader(400)
		return
	}
	body, err := openPackage(ctx, q)
	if err != nil {
		s.logger.WarnContext(ctx, "release source unavailable", "error", err)
		w.WriteHeader(502)
		return
	}
	defer func() { _ = body.Close() }()
	// The public bytes are never executed here. The primary checks them
	// against its own authenticated release information before distribution.
	_, _ = io.Copy(w, io.LimitReader(body, q.Size+1))
}

func (s *configSyncService) serveStage(ctx context.Context, w http.ResponseWriter, r *http.Request, q cluster.Package) {
	if r.ContentLength != q.Size || q.Instance != instanceID || q.Platform != forkupdate.Platform() ||
		!forkupdate.Managed() || !updateReady.Load() || !forkupdate.Newer(q.Tag, version.Version()) || !installing.CompareAndSwap(false, true) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	installFailed.Store(false)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(3 * time.Minute))
	im := forkupdate.Image{Tag: q.Tag, Digest: q.Digest, Size: q.Size}
	if err := s.stageShared(ctx, im, r.Body); err != nil {
		s.logger.ErrorContext(ctx, "shared package rejected", "err", err)
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	w.WriteHeader(http.StatusOK)
}
