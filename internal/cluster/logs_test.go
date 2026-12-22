package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMerge(t *testing.T) {
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	row := func() Row { return Row{"time": stamp} }
	nodes := []Node{{ID: "local"}, {ID: "peer"}, {ID: "offline"}}
	fetch := func(_ context.Context, n Node, q Request) (Reply, error) {
		if n.ID == "offline" {
			return Reply{}, http.ErrServerClosed
		}
		return Reply{Rows: []Row{row(), row()}[q.Skip:]}, nil
	}
	req := Request{Limit: 1}
	for _, id := range []string{"local", "local", "peer", "peer"} {
		res, err := Merge(context.Background(), nodes, req, fetch)
		if err != nil || len(res.Data) != 1 || res.Data[0]["source_node"] != id || len(res.Missing) != 1 {
			t.Fatalf("%+v %v", res, err)
		}
		req.Cursor = res.Oldest
	}
	if req.Cursor != "" {
		t.Fatal("unexpected continuation")
	}
}

func TestPrivateRead(t *testing.T) {
	const key = "01234567890123456789012345678901"
	calls := 0
	handler := Receiver(func() string { return key }, func(_ context.Context, q Request) (Reply, error) {
		calls++
		return Reply{Version: "trial"}, nil
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	n := Node{URL: server.URL, Key: key}
	got, err := Read(context.Background(), server.Client(), n, Request{})
	if err != nil || got.Version != "trial" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", key + "invalid"} {
		n.Key = bad
		if _, err = Read(context.Background(), server.Client(), n, Request{}); err == nil {
			t.Error("accepted invalid key")
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	b, _ := json.Marshal(n)
	if string(b) != "{\"id\":\"\"}" {
		t.Fatal("private fields exposed")
	}
}

func TestReplayCache(t *testing.T) {
	c := replayCache{entries: make(map[[32]byte]time.Time), limit: 1}
	first, second := [32]byte{1}, [32]byte{2}
	until := time.Now().Add(time.Minute)
	if !c.accept(first, until) || c.accept(first, until) || c.accept(second, until) {
		t.Fatal("expected only the first request to be admitted")
	}
	c.entries[first] = time.Now().Add(-time.Minute)
	if !c.accept(second, until) {
		t.Fatal("expired entry kept consuming capacity")
	}
}
