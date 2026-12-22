package cluster

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

const (
	PackagePath   = "/control/config_sync/package"
	packageHeader = "X-AGH-Package"
	Fetch         = "fetch"
	Stage         = "stage"
	Index         = "index"
	MaxPackage    = 100 << 20
)

// Package contains only fixed release coordinates, never a caller-supplied URL.
// The public file is streamed separately; the authenticated header binds its
// digest and size to the target process and version.
type Package struct {
	Action   string
	Instance string
	Tag      string
	Platform string
	Size     int64
	Digest   string
	Sent     time.Time
}

func Transfer(ctx context.Context, client *http.Client, node Node, q Package, body io.Reader) (io.ReadCloser, error) {
	a, err := channel(node.Key)
	if err != nil {
		return nil, err
	}
	q.Sent = time.Now()
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	header := a.Seal(nil, nil, raw, []byte(PackagePath))
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, node.URL+PackagePath, body)
	if err != nil {
		return nil, denied
	}
	if q.Action == Stage {
		r.ContentLength = q.Size
	}
	r.Header.Set(packageHeader, base64.RawURLEncoding.EncodeToString(header))
	r.Header.Set("Content-Type", "application/octet-stream")
	c := &http.Client{Transport: client.Transport, Timeout: 4 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(r)
	if err != nil {
		return nil, denied
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: HTTP %d", denied, res.StatusCode)
	}
	return res.Body, nil
}

func Packages(token func() string, serve func(http.ResponseWriter, *http.Request, Package)) http.Handler {
	recent := replayCache{limit: 1024, entries: make(map[[32]byte]time.Time)}
	slots := make(chan struct{}, 3)
	const window = 30 * time.Minute
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, b, ok := parsePackage(r, token())
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key := sha256.Sum256(b)
		if !recent.accept(key, q.Sent.Add(window)) {
			w.WriteHeader(409)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.WriteHeader(429)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/octet-stream")
		serve(w, r, q)
	})
}

// IndexTransport changes only the route to GitHub. The primary performs the
// TLS handshake itself, so a peer cannot substitute its own release metadata.
func IndexTransport(ctx context.Context, client *http.Client, n Node) *http.Transport {
	return &http.Transport{DisableKeepAlives: true, DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "api.github.com:443" {
			return nil, denied
		}
		left, right := net.Pipe()
		go func() {
			defer func() { _ = right.Close() }()
			resp, err := Transfer(ctx, client, n, Package{Action: Index}, right)
			if err != nil {
				return
			}
			defer func() { _ = resp.Close() }()
			_, _ = io.Copy(right, io.LimitReader(resp, 2<<20))
		}()
		return left, nil
	}}
}

// ServeIndex relays a short, size-bounded TLS session to the fixed GitHub API
// host only. The stream contains no access token or user configuration.
func ServeIndex(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.WriteHeader(502)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 6 * time.Second}).DialContext(ctx, "tcp", "api.github.com:443")
	if err != nil {
		w.WriteHeader(502)
		return
	}
	defer func() { _ = conn.Close() }()
	serveStream(w, r, conn)
}

func serveStream(w http.ResponseWriter, r *http.Request, conn net.Conn) {
	rc := http.NewResponseController(w)
	until := time.Now().Add(15 * time.Second)
	_ = rc.SetReadDeadline(until)
	_ = conn.SetDeadline(until)
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(conn, io.LimitReader(r.Body, 64<<10))
		_ = conn.SetReadDeadline(time.Now())
	}()
	defer func() { _ = rc.SetReadDeadline(time.Now()); _ = r.Body.Close(); <-done }()
	reader := io.LimitReader(conn, 2<<20)
	buf := make([]byte, 32<<10)
	for {
		n, e := reader.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
		if e != nil {
			return
		}
	}
}

func parsePackage(r *http.Request, token string) (q Package, b []byte, ok bool) {
	a, err := channel(token)
	h := r.Header.Get(packageHeader)
	if err != nil || r.Method != http.MethodPost || len(h) > 2048 || len(h) == 0 {
		return q, nil, false
	}
	b, err = base64.RawURLEncoding.DecodeString(h)
	if err != nil {
		return q, nil, false
	}
	raw, err := a.Open(nil, nil, b, []byte(PackagePath))

	if err != nil || json.Unmarshal(raw, &q) != nil || time.Since(q.Sent).Abs() > 30*time.Minute {
		return q, nil, false
	}
	return q, b, true
}
