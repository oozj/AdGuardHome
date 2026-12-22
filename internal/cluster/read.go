package cluster

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

const (
	ReadPath    = "/control/config_sync/read"
	UpdatePath  = "/control/config_sync/install"
	maxResponse = 8 << 20
)

var denied = errors.Error("paired node unavailable")

func channel(token string) (cipher.AEAD, error) {
	if len(token) < 32 {
		return nil, denied
	}
	k := sha256.Sum256([]byte("agh/paired-read/v1/" + token))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

type envelope struct {
	Sent    time.Time
	Request Request
}

// Read never follows redirects or passes credentials in the URL. The reply is
// bound to the randomized ciphertext of this specific request.
func Read(ctx context.Context, client *http.Client, n Node, q Request) (res Reply, err error) {
	return exchange(ctx, client, n, q, ReadPath)
}

func Install(ctx context.Context, client *http.Client, n Node, q Request) (Reply, error) {
	return exchange(ctx, client, n, q, UpdatePath)
}

func exchange(ctx context.Context, client *http.Client, n Node, q Request, path string) (res Reply, err error) {
	a, err := channel(n.Key)
	if err != nil {
		return res, err
	}
	raw, err := json.Marshal(envelope{time.Now(), q})
	if err != nil {
		return res, err
	}
	body := a.Seal(nil, nil, raw, []byte(path))
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL+path, bytes.NewReader(body))
	if err != nil {
		return res, denied
	}
	r.Header.Set("Content-Type", "application/octet-stream")
	c := &http.Client{Transport: client.Transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	if err != nil {
		return res, denied
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return res, denied
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return res, denied
	}
	digest := sha256.Sum256(body)
	plain, err := a.Open(nil, nil, data, digest[:])
	if err != nil {
		return res, denied
	}
	err = json.Unmarshal(plain, &res)
	return res, err
}

// Receiver exposes only local reads. Allow for clock drift between sites,
// rejecting duplicate requests throughout the accepted time window.
func Receiver(token func() string, local func(context.Context, Request) (Reply, error)) http.Handler {
	return receiver(token, local, ReadPath)
}

func InstallReceiver(token func() string, local func(context.Context, Request) (Reply, error)) http.Handler {
	return receiver(token, local, UpdatePath)
}

func receiver(token func() string, local func(context.Context, Request) (Reply, error), path string) http.Handler {
	recent := replayCache{limit: 8192, entries: make(map[[32]byte]time.Time)}
	const window = 30 * time.Minute
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, err := channel(token())
		if err != nil || r.Method != http.MethodPost {
			w.WriteHeader(403)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		raw, err := a.Open(nil, nil, data, []byte(path))
		var msg envelope
		if err != nil || json.Unmarshal(raw, &msg) != nil || time.Since(msg.Sent).Abs() > window {
			w.WriteHeader(403)
			return
		}
		digest := sha256.Sum256(data)
		if !recent.accept(digest, msg.Sent.Add(window)) {
			w.WriteHeader(429)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		reply, err := local(ctx, msg.Request)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		writeReply(w, a, digest, reply)
	})
}

type replayCache struct {
	mu      sync.Mutex
	entries map[[32]byte]time.Time
	limit   int
}

func (c *replayCache) accept(key [32]byte, expiry time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.entries) >= c.limit {
		for id, expires := range c.entries {
			if expires.Before(now) {
				delete(c.entries, id)
			}
		}
	}
	if expires, seen := c.entries[key]; (seen && !expires.Before(now)) || len(c.entries) >= c.limit {
		return false
	}
	c.entries[key] = expiry
	return true
}

func writeReply(w http.ResponseWriter, a cipher.AEAD, digest [32]byte, reply Reply) {
	reply.Now = time.Now()
	plain, err := json.Marshal(reply)
	if err != nil || len(plain)+a.Overhead() > maxResponse {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(a.Seal(nil, nil, plain, digest[:]))
}
