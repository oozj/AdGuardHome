package querylog

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/aghnet"
	"github.com/AdguardTeam/AdGuardHome/internal/filtering"
	"github.com/stretchr/testify/require"
)

func indexTestLog(t *testing.T) *queryLog {
	t.Helper()
	if !indexSupported {
		t.Skip("sqlite index disabled on this platform")
	}
	l, err := newQueryLog(Config{Logger: testLogger, Enabled: true, FileEnabled: true, RotationIvl: 24 * time.Hour, MemSize: 1000, BaseDir: t.TempDir(), Anonymizer: aghnet.NewIPMut(nil)})
	require.NoError(t, err)
	t.Cleanup(func() { l.index.close() })
	return l
}

func seedIndexLog(t *testing.T, l *queryLog, host string, r filtering.Reason) {
	t.Helper()
	addTestEntry(l, host, testAnswerIPv4, testClientIPv4, r)
	require.NoError(t, l.flushLogBuffer(t.Context()))
}

func buildIndex(t *testing.T, l *queryLog) {
	t.Helper()
	for i := 0; i < 100; i++ {
		more, err := l.index.step(t.Context())
		require.NoError(t, err)
		if !more {
			return
		}
	}
	t.Fatal("index did not catch up")
}

func TestIndexSearchParity(t *testing.T) {
	l := indexTestLog(t)
	ctx := t.Context()
	seedIndexLog(t, l, "old.example", filtering.FilteredBlockList)
	require.NoError(t, l.rotate(ctx))
	seedIndexLog(t, l, "xn--bcher-kva.example", filtering.Rewritten)
	seedIndexLog(t, l, "ads.example", filtering.FilteredBlockList)
	l.findClient = func([]string) (*Client, error) { return &Client{Name: "Living Room"}, nil }
	type query struct {
		term    string
		reasons []string
		skip    int
	}
	qs := []query{{"EXAM", nil, 0}, {`"ads.example"`, nil, 0}, {"bücher", nil, 0}, {"bücher.example", nil, 0}, {"living", nil, 0}, {`"192.0.2.1"`, nil, 0}, {"absent", nil, 0}, {"", []string{"FilteredBlackList", "Rewrite"}, 0}, {"ex", []string{"FilteredBlackList"}, 1}}
	read := func() [][]map[string]any {
		var result [][]map[string]any
		for _, q := range qs {
			page, err := l.ReadPage(ctx, q.term, q.reasons, "", 20, q.skip)
			require.NoError(t, err)
			result = append(result, page)
		}
		return result
	}
	want := read()
	require.Len(t, want[0], 3)
	require.Len(t, want[1], 1)
	buildIndex(t, l)
	require.Equal(t, want, read())
	require.GreaterOrEqual(t, l.index.hits.Load(), uint64(len(qs)))
	l.findClient = func([]string) (*Client, error) { return &Client{Name: "Bedroom"}, nil }
	page, err := l.ReadPage(ctx, "living", nil, "", 20, 0)
	require.NoError(t, err)
	require.Empty(t, page)
}

func TestIndexTailRotationAndClear(t *testing.T) {
	l := indexTestLog(t)
	ctx := t.Context()
	seedIndexLog(t, l, "first.example", filtering.FilteredBlockList)
	buildIndex(t, l)
	seedIndexLog(t, l, "tail.example", filtering.Rewritten)
	addTestEntry(l, "memory.example", testAnswerIPv4, testClientIPv4, filtering.Rewritten)
	page, err := l.ReadPage(ctx, "example", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 3)
	require.NoError(t, l.flushLogBuffer(ctx))
	buildIndex(t, l)
	require.NoError(t, l.rotate(ctx))
	require.NoFileExists(t, l.index.path(0)+"-wal")
	require.NoFileExists(t, l.index.path(0)+"-shm")
	l.index.close()
	l.index = newLogIndex(l.logFile, l.logger)
	seedIndexLog(t, l, "second.example", filtering.Rewritten)
	buildIndex(t, l)
	page, err = l.ReadPage(ctx, "example", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 4)
	require.NoError(t, l.rotate(ctx))
	buildIndex(t, l)
	page, err = l.ReadPage(ctx, "example", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 1)
	l.clear(ctx)
	page, err = l.ReadPage(ctx, "example", nil, "", 20, 0)
	require.NoError(t, err)
	require.Empty(t, page)
	files, _ := os.ReadDir(l.index.dir)
	require.Empty(t, files)
}

func TestIndexRecovery(t *testing.T) {
	l := indexTestLog(t)
	seedIndexLog(t, l, "before.example", filtering.Rewritten)
	buildIndex(t, l)
	l.index.close()
	path := l.index.path(0)
	require.NoError(t, os.WriteFile(path, []byte("invalid sqlite"), 0o600))
	l.index = newLogIndex(l.logFile, l.logger)
	_, _ = l.index.step(t.Context())
	page, err := l.ReadPage(t.Context(), "before", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 1)
	buildIndex(t, l)
	before, err := os.ReadFile(l.logFile)
	require.NoError(t, err)
	l.index.close()
	l.index = newLogIndex(l.logFile, l.logger)
	buildIndex(t, l)
	after, err := os.ReadFile(l.logFile)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestIndexBackground(t *testing.T) {
	l := indexTestLog(t)
	seedIndexLog(t, l, "initial.example", filtering.Rewritten)
	require.NoError(t, l.Start(t.Context()))
	defer func() { require.NoError(t, l.Shutdown(context.Background())) }()
	require.Eventually(t, func() bool {
		page, err := l.ReadPage(t.Context(), "initial", nil, "", 20, 0)
		return err == nil && len(page) == 1 && l.index.hits.Load() > 0
	}, 5*time.Second, 20*time.Millisecond)
}

func TestIndexBatchContinuation(t *testing.T) {
	l := indexTestLog(t)
	l.findClient = func([]string) (*Client, error) { return &Client{Name: "shared"}, nil }
	for i := range 400 {
		r := filtering.Rewritten
		if i%10 == 0 {
			r = filtering.FilteredBlockList
		}
		addTestEntry(l, fmt.Sprintf("shared-%d.example", i%3), testAnswerIPv4, testClientIPv4, r)
	}
	require.NoError(t, l.flushLogBuffer(t.Context()))
	read := func() []map[string]any {
		page, err := l.ReadPage(t.Context(), "shared", []string{"FilteredBlackList"}, "", 20, 7)
		require.NoError(t, err)
		return page
	}
	want := read()
	require.Len(t, want, 20)
	buildIndex(t, l)
	require.Equal(t, want, read())
	require.Equal(t, uint64(1), l.index.hits.Load())
}

func TestIndexBudget(t *testing.T) {
	l := indexTestLog(t)
	seedIndexLog(t, l, "first.example", filtering.Rewritten)
	buildIndex(t, l)
	l.index.free = func(string) (uint64, error) { return reserveBytes - 1, nil }
	_, err := l.index.step(t.Context())
	require.ErrorIs(t, err, errSpace)
	require.NoFileExists(t, l.index.path(0))
	page, err := l.ReadPage(t.Context(), "first", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 1)
	l.index.free = freeIndexBytes
	buildIndex(t, l)
	clear(l.index.slots[0].clients)
	for i := range maxClients {
		l.index.slots[0].clients[clientCacheKey{clientID: fmt.Sprint(i)}] = int64(i)
	}
	seedIndexLog(t, l, "second.example", filtering.Rewritten)
	_, err = l.index.step(t.Context())
	require.ErrorIs(t, err, errUnindexable)
	buildIndex(t, l)
	require.NoFileExists(t, l.index.path(0))
	page, err = l.ReadPage(t.Context(), "example", nil, "", 20, 0)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.NoError(t, l.rotate(t.Context()))
	seedIndexLog(t, l, "third.example", filtering.Rewritten)
	buildIndex(t, l)
	require.FileExists(t, l.index.path(0))
	require.NoFileExists(t, l.index.path(1))
}

func TestIndexOlderThan(t *testing.T) {
	l := indexTestLog(t)
	for range 8 {
		addTestEntry(l, "cursor.example", testAnswerIPv4, testClientIPv4, filtering.Rewritten)
	}
	require.NoError(t, l.flushLogBuffer(t.Context()))
	between := time.Now().Format(time.RFC3339Nano)
	for range 9 {
		addTestEntry(l, "cursor.example", testAnswerIPv4, testClientIPv4, filtering.Rewritten)
	}
	require.NoError(t, l.flushLogBuffer(t.Context()))
	first, err := l.ReadPage(t.Context(), "cursor", nil, "", 9, 0)
	require.NoError(t, err)
	require.Len(t, first, 9)
	cutoff := first[8]["time"].(string)
	want, err := l.ReadPage(t.Context(), "cursor", nil, cutoff, 20, 0)
	require.NoError(t, err)
	require.Len(t, want, 8)
	buildIndex(t, l)
	got, err := l.ReadPage(t.Context(), "cursor", nil, cutoff, 20, 0)
	require.NoError(t, err)
	require.Equal(t, want, got)
	got, err = l.ReadPage(t.Context(), "cursor", nil, between, 20, 0)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, uint64(2), l.index.hits.Load())
}
