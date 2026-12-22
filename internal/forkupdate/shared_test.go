package forkupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVerifiedSource(t *testing.T) {
	data := []byte("good")
	im := Image{Tag: "v1.0.2-custom.3", Digest: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))}
	bad := func(ctx context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("oops")), nil }
	good := func(ctx context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	slow := func(ctx context.Context) (io.ReadCloser, error) { <-ctx.Done(); return nil, ctx.Err() }
	for _, tc := range []struct {
		name    string
		sources []Source
		ok      bool
	}{
		{"offline primary", []Source{slow, good}, true},
		{"corrupt then healthy", []Source{bad, good}, true},
		{"none verified", []Source{bad}, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			f, _, err := firstVerified(ctx, dir, im, tc.sources, 10*time.Millisecond)
			if (err == nil) != tc.ok {
				t.Fatalf("got %v", err)
			}
			if f != nil {
				b, e := io.ReadAll(f)
				if e != nil || !bytes.Equal(b, data) {
					t.Fatal("wrong data")
				}
				_ = f.Close()
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatal("leftover downloads")
			}
		})
	}
}

func TestStageSharedOffline(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires executable working directory")
	}
	t.Setenv("AGH_FORK_WORKER", "1")
	const target = "v1.0.2-custom.3"
	const current = "v1.0.2-custom.2"
	// This synthetic candidate supports only the two preflight commands.
	candidate := []byte("#!/bin/sh\ncase \"$1\" in\n--version) echo 'AdGuard Home, version " + target + "' ;;\n--check-config) test -s \"$3\" ;;\n*) exit 1 ;;\nesac\n")
	im := Image{Tag: target, Size: int64(len(candidate)), Digest: fmt.Sprintf("%x", sha256.Sum256(candidate))}
	work := t.TempDir()
	config := filepath.Join(work, "settings.yaml")
	if err := os.WriteFile(config, []byte("schema_version: 35\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{candidate[:2], bytes.Repeat([]byte("x"), len(candidate)), append(append([]byte{}, candidate...), 1)} {
		if err := StageStream(t.Context(), work, config, current, im, bytes.NewReader(body)); err == nil {
			t.Fatal("accepted corrupt input")
		}
		files, err := os.ReadDir(directory(work))
		require.NoError(t, err)
		if len(files) != 0 {
			t.Fatal("failed transfer left files behind")
		}
	}
	if err := StageStream(t.Context(), work, config, current, im, bytes.NewReader(candidate)); err != nil {
		t.Fatal(err)
	}
	if _, err := im.verify(directory(work)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory(work), "pending.json")); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogPlatformIsolation(t *testing.T) {
	const tag = "v1.0.2-custom.3"
	entry := func(platform string) string {
		return fmt.Sprintf(`{"name":"AdGuardHome-%s","size":42,"state":"uploaded","digest":"sha256:%s","browser_download_url":"%s"}`, platform, strings.Repeat("a", 64), assetURL(tag, platform))
	}
	raw := fmt.Sprintf(`{"tag_name":"%s","assets":[%s,%s]}`, tag, entry("linux-arm64"), entry("linux-amd64"))
	rel, err := decodeCatalog(strings.NewReader(raw))
	if err != nil || len(rel.Assets) != 2 {
		t.Fatal("missing assets")
	}
	for _, bad := range []string{strings.ReplaceAll(raw, "github.com", "example.org"), strings.ReplaceAll(raw, "linux-arm64", "linux-amd64"), strings.Replace(raw, "{", `{"prerelease":true,`, 1)} {
		if _, badErr := decodeCatalog(strings.NewReader(bad)); badErr == nil {
			t.Fatal("unsafe catalog")
		}
	}
}
