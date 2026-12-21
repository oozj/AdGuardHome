// Package forkupdate installs stable binaries from this fork's GitHub releases.
package forkupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
)

const (
	repo    = "oozj/AdGuardHome"
	index   = "https://api.github.com/repos/" + repo + "/releases/latest"
	maxSize = 100 << 20
)

var (
	tagPattern    = regexp.MustCompile(`^v([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})-custom\.(preview\.)?([0-9]{1,8})$`)
	digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
	invalid       = errors.New("invalid release or checksum")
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

func get(ctx context.Context, url string, asset bool) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, invalid
	}
	req.Header.Set("User-Agent", "AdGuardHome-fork-updater")
	c := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if !asset || len(via) > 3 || r.URL.Scheme != "https" || r.URL.User != nil ||
			(r.URL.Host != "release-assets.githubusercontent.com" && r.URL.Host != "objects.githubusercontent.com") {
			return invalid
		}
		return nil
	}}
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.New("GitHub connection failed")
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func assetName() string { return "AdGuardHome-" + runtime.GOOS + "-" + runtime.GOARCH }
func assetURL(tag string) string {
	return "https://github.com/" + repo + "/releases/download/" + tag + "/" + assetName()
}

// Latest trusts only GitHub's HTTPS metadata for this repository.  Never
// accept a download URL or digest supplied by a peer or the web client.
func Latest(ctx context.Context) (Image, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	body, err := get(ctx, index, false)
	if err != nil {
		return Image{}, err
	}
	defer body.Close()
	var r struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Assets            []struct {
			Name, Digest, State string
			Size                int64
			URL                 string `json:"browser_download_url"`
		}
	}
	if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&r) != nil || r.Draft || r.Prerelease || parts(r.Tag, true) == nil {
		return Image{}, invalid
	}
	for _, a := range r.Assets {
		digest, ok := strings.CutPrefix(a.Digest, "sha256:")
		if a.Name == assetName() && a.URL == assetURL(r.Tag) && a.State == "uploaded" && a.Size > 0 && a.Size < maxSize && ok && digestPattern.MatchString(digest) {
			return Image{Tag: r.Tag, Digest: digest, Size: a.Size}, nil
		}
	}
	return Image{}, invalid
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
	defer f.Close()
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
	defer os.Remove(f.Name())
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
	dir := directory(work)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe update directory")
	}
	body, err := get(ctx, assetURL(target), true)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, im.Size+1))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || n != im.Size || fmt.Sprintf("%x", hash.Sum(nil)) != im.Digest {
		return invalid
	}
	if err = os.Chmod(f.Name(), 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, im.Tag)
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	staged := false
	defer func() {
		if !staged {
			os.Remove(path)
		}
	}()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "AdGuard Home, version "+target {
		return invalid
	}
	conf, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	temp := filepath.Join(dir, "check.yaml")
	defer os.Remove(temp)
	if err = atomicFile(temp, conf); err != nil {
		return err
	}
	if err = exec.CommandContext(ctx, path, "--check-config", "-c", temp, "-w", work, "--no-check-update").Run(); err != nil {
		return errors.New("configuration validation failed")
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
