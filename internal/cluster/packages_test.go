package cluster

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPackageAuth(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef"
	count := 0
	var replay *http.Request
	handle := Packages(func() string { return secret }, func(w http.ResponseWriter, r *http.Request, q Package) {
		count++
		replay = r.Clone(context.Background())
		if q.Action != Fetch || q.Tag != "v1.0.2-custom.3" {
			t.Error("descriptor lost")
		}
		_, _ = io.WriteString(w, "public package")
	})
	server := httptest.NewServer(handle)
	defer server.Close()
	n := Node{URL: server.URL, Key: secret}
	req := Package{Action: Fetch, Tag: "v1.0.2-custom.3"}
	b, err := Transfer(t.Context(), server.Client(), n, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(b)
	_ = b.Close()
	if string(data) != "public package" || strings.Contains(replay.Header.Get(packageHeader), secret) {
		t.Fatal("transfer")
	}
	rec := httptest.NewRecorder()
	handle.ServeHTTP(rec, replay)
	if rec.Code == 200 {
		t.Fatal("accepted replay")
	}
	n.Key += "bad"
	if _, err = Transfer(t.Context(), server.Client(), n, req, nil); err == nil || count != 1 {
		t.Fatal("accepted wrong key")
	}
}
