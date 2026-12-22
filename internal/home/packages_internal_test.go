package home

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/AdguardTeam/AdGuardHome/internal/forkupdate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPackageKey = "01234567890123456789012345678901"

func packageServer(t *testing.T, h func(http.ResponseWriter, *http.Request, cluster.Package)) cluster.Node {
	t.Helper()
	handler := cluster.Packages(func() string { return testPackageKey }, h)
	server := httptest.NewServer(limitRequestBody(handler))
	t.Cleanup(server.Close)
	return cluster.Node{ID: server.URL, URL: server.URL, Key: testPackageKey}
}

func TestPackagesOneReachablePeer(t *testing.T) {
	const tag = "v1.0.2-custom.3"
	src := map[string][]byte{"linux-arm64": bytes.Repeat([]byte("a"), 5<<20), "linux-amd64": []byte("amd")}
	rel := forkupdate.Release{Tag: tag, Assets: map[string]forkupdate.Image{}}
	for platform, b := range src {
		rel.Assets[platform] = forkupdate.Image{Tag: tag, Digest: fmt.Sprintf("%x", sha256.Sum256(b)), Size: int64(len(b))}
	}
	var goodReads, stages atomic.Int32
	bad := packageServer(t, func(w http.ResponseWriter, r *http.Request, q cluster.Package) { w.WriteHeader(502) })
	good := packageServer(t, func(w http.ResponseWriter, r *http.Request, q cluster.Package) {
		if q.Action != cluster.Fetch || q.Tag != tag {
			w.WriteHeader(400)
			return
		}
		goodReads.Add(1)
		_, _ = w.Write(src[q.Platform])
	})
	target := packageServer(t, func(w http.ResponseWriter, r *http.Request, q cluster.Package) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if q.Action != cluster.Stage || q.Instance != "peer-id" || q.Tag != tag || !bytes.Equal(data, src[q.Platform]) || q.Digest != rel.Assets[q.Platform].Digest {
			t.Error("wrong package or target")
			w.WriteHeader(400)
			return
		}
		stages.Add(1)
	})
	p := &rolloutPackages{nodes: []cluster.Node{bad, good}, release: rel, files: make(map[string]*os.File)}
	defer p.close()
	s := &configSyncService{workDir: t.TempDir(), httpClient: http.DefaultClient, logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	for _, platform := range []string{"linux-arm64", "linux-arm64", "linux-amd64"} {
		im, file, err := p.get(t.Context(), s, platform)
		require.NoError(t, err)
		require.NoError(t, s.pushPackage(t.Context(), target, cluster.Reply{Instance: "peer-id", Platform: platform}, im, file))
	}
	require.Equal(t, int32(2), goodReads.Load())
	require.Equal(t, int32(3), stages.Load())
	_, _, err := p.get(t.Context(), s, "linux-unknown")
	require.Error(t, err)
	p.close()
	files, err := os.ReadDir(s.workDir)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestGitHubReleaseThroughSecondary(t *testing.T) {
	if os.Getenv("AGH_TEST_GITHUB") != "1" {
		t.Skip("requires access to the public release API")
	}
	s := &configSyncService{workDir: t.TempDir(), httpClient: http.DefaultClient, logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	n := packageServer(t, s.servePackage)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tr := cluster.IndexTransport(ctx, http.DefaultClient, n)
	defer tr.CloseIdleConnections()
	rel, err := forkupdate.Catalog(ctx, tr)
	require.NoError(t, err)
	t.Log("verified via paired server", rel.Tag)
	require.Contains(t, rel.Assets, "linux-amd64")
	p := &rolloutPackages{nodes: []cluster.Node{n}, release: rel, files: make(map[string]*os.File)}
	defer p.close()
	ctx2, stop := context.WithTimeout(t.Context(), 2*time.Minute)
	defer stop()
	im, file, err := p.get(ctx2, s, "linux-amd64")
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	require.Equal(t, im.Size, info.Size())
	t.Log("relayed bytes", im.Size)
}
