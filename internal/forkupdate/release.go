// Package forkupdate installs stable binaries from this fork's GitHub releases.
package forkupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

const (
	repo    = "oozj/AdGuardHome"
	index   = "https://api.github.com/repos/" + repo + "/releases/latest"
	maxSize = 100 << 20
)

var (
	tagPattern    = regexp.MustCompile(`^v([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})-custom\.(preview\.)?([0-9]{1,8})$`)
	digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
	invalid       = errors.Error("invalid release or checksum")
)

func parts(v string, stable bool) []int {
	m := tagPattern.FindStringSubmatch(v)
	if m == nil || stable && m[4] != "" {
		return nil
	}
	out := make([]int, 5)
	for _, i := range []int{1, 2, 3, 5} {
		out[i-1], _ = strconv.Atoi(m[i])
	}
	if m[4] == "" {
		out[3] = 1
	}
	return out
}

// Newer accepts only numbered, stable custom releases.
func Newer(next, current string) bool {
	a, b := parts(next, true), parts(current, false)
	return a != nil && b != nil && slices.Compare(a, b) > 0
}

func Supported() bool {
	return runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") ||
		runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"
}

type Image struct {
	Tag    string
	Digest string
	Size   int64
}

func get(ctx context.Context, url string, asset bool, transport http.RoundTripper) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, invalid
	}
	req.Header.Set("User-Agent", "AdGuardHome-fork-updater")
	c := &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if !asset || len(via) > 3 || r.URL.Scheme != "https" || r.URL.User != nil ||
			(r.URL.Host != "release-assets.githubusercontent.com" && r.URL.Host != "objects.githubusercontent.com") {
			return invalid
		}
		return nil
	}}
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.Error("GitHub connection failed")
	}
	if resp.StatusCode != 200 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func Platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

func ValidPlatform(platform string) bool {
	switch platform {
	case "linux-amd64", "linux-arm64", "darwin-arm64":
		return true
	}
	return false
}

func assetURL(tag, platform string) string {
	return "https://github.com/" + repo + "/releases/download/" + tag + "/AdGuardHome-" + platform
}

// OpenAsset accepts no external URL. A node may fetch for another platform.
func OpenAsset(ctx context.Context, tag, platform string) (io.ReadCloser, error) {
	if parts(tag, true) == nil || !ValidPlatform(platform) {
		return nil, invalid
	}
	return get(ctx, assetURL(tag, platform), true, nil)
}

type Release struct {
	Tag    string
	Assets map[string]Image
}

func Latest(ctx context.Context) (Image, error) {
	rel, err := Catalog(ctx, nil)
	if err != nil {
		return Image{}, err
	}
	im, ok := rel.Assets[Platform()]
	if !ok {
		return Image{}, invalid
	}
	return im, nil
}

// Catalog always checks github.com over HTTPS. A custom transport may
// change the network path, never the URL or certificate verification.
func Catalog(ctx context.Context, transport http.RoundTripper) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	body, err := get(ctx, index, false, transport)
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = body.Close() }()
	return decodeCatalog(body)
}

func decodeCatalog(body io.Reader) (Release, error) {
	var r struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Assets            []releaseAsset
	}
	if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&r) != nil || r.Draft || r.Prerelease || parts(r.Tag, true) == nil {
		return Release{}, invalid
	}
	rel := Release{Tag: r.Tag, Assets: make(map[string]Image)}
	for _, a := range r.Assets {
		platform := strings.TrimPrefix(a.Name, "AdGuardHome-")
		if !a.supports(platform) {
			continue
		}
		im, err := a.image(r.Tag, platform)
		if err != nil {
			return Release{}, err
		}
		if _, duplicate := rel.Assets[platform]; duplicate {
			return Release{}, invalid
		}
		rel.Assets[platform] = im
	}
	if len(rel.Assets) == 0 {
		return Release{}, invalid
	}
	return rel, nil
}

func (im Image) verify(dir string) (string, error) {
	if parts(im.Tag, true) == nil || !digestPattern.MatchString(im.Digest) {
		return "", invalid
	}
	path := filepath.Join(dir, im.Tag)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return "", invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	if _, err = io.Copy(hash, io.LimitReader(f, maxSize+1)); err != nil || fmt.Sprintf("%x", hash.Sum(nil)) != im.Digest {
		return "", invalid
	}
	return path, nil
}

func directory(work string) string { return filepath.Join(work, ".agh-updates") }

func atomicFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer func(path string) { _ = os.Remove(path) }(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// Stage validates the digest, the embedded version, and a disposable copy of
// the current configuration before requesting a graceful supervised restart.
func Stage(ctx context.Context, work, config, current, target string) error {
	if !Managed() || !Newer(target, current) {
		return invalid
	}
	im, err := Latest(ctx)
	if err != nil {
		return err
	}
	if im.Tag != target {
		return invalid
	}
	body, err := OpenAsset(ctx, target, Platform())
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return StageStream(ctx, work, config, current, im, body)
}

// StageStream receives a package authorized by the primary. Check the exact
// bytes against its authenticated descriptor before executing anything.
func StageStream(ctx context.Context, work, config, current string, im Image, body io.Reader) error {
	target := im.Tag
	if !Managed() || !Newer(target, current) {
		return invalid
	}
	dir := directory(work)
	if err := prepareDirectory(dir); err != nil {
		return err
	}
	if err := im.save(dir, body); err != nil {
		return err
	}
	path := filepath.Join(dir, im.Tag)
	staged := false
	defer func() {
		if !staged {
			_ = os.Remove(path)
		}
	}()
	if err := checkCandidate(ctx, path, target, work, config, dir); err != nil {
		return err
	}
	data, err := json.Marshal(im)
	if err != nil {
		return err
	}
	if err = atomicFile(filepath.Join(dir, "pending.json"), data); err != nil {
		return err
	}
	staged = true
	return nil
}

type releaseAsset struct {
	Name, Digest, State string
	Size                int64
	URL                 string `json:"browser_download_url"`
}

func (a releaseAsset) image(tag, platform string) (Image, error) {
	digest, ok := strings.CutPrefix(a.Digest, "sha256:")
	if a.URL != assetURL(tag, platform) || a.State != "uploaded" || a.Size <= 0 || a.Size >= maxSize || !ok || !digestPattern.MatchString(digest) {
		return Image{}, invalid
	}
	return Image{Tag: tag, Digest: digest, Size: a.Size}, nil
}

func prepareDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return errors.Error("unsafe update directory")
	}
	return nil
}

func (im Image) save(dir string, body io.Reader) error {
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return err
	}
	defer func(path string) { _ = os.Remove(path) }(f.Name())
	err = copyVerified(f, body, im)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Chmod(f.Name(), 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, im.Tag)
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return nil
}

func checkCandidate(ctx context.Context, path, target, work, config, dir string) error {
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return fmt.Errorf("starting candidate: %w", err)
	}
	if strings.TrimSpace(string(out)) != "AdGuard Home, version "+target {
		return errors.Error("unexpected embedded release version")
	}
	conf, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	temp := filepath.Join(dir, "check.yaml")
	defer func(path string) { _ = os.Remove(path) }(temp)
	if err = atomicFile(temp, conf); err != nil {
		return err
	}
	if err = exec.CommandContext(ctx, path, "--check-config", "-c", temp, "-w", work, "--no-check-update").Run(); err != nil {
		return errors.Error("configuration validation failed")
	}
	return nil
}

func (a releaseAsset) supports(platform string) bool {
	return a.Name != platform && ValidPlatform(platform)
}
