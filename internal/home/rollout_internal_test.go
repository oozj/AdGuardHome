package home

import (
	"errors"
	"github.com/AdguardTeam/AdGuardHome/internal/cluster"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRolloutOrder(t *testing.T) {
	nodes := []cluster.Node{{ID: "local"}, {ID: "one"}, {ID: "two"}}
	for _, tc := range []struct {
		target, fail string
		want         []string
	}{
		{"all", "", []string{"one", "two", "local"}},
		{"one", "", []string{"one"}},
		{"local", "", []string{"local"}},
		{"all", "one", []string{"one"}},
		{"all", "two", []string{"one", "two"}},
		{"unknown", "", nil},
	} {
		var seen []string
		err := inOrder(nodes, tc.target, func(n cluster.Node) error {
			seen = append(seen, n.ID)
			if n.ID == tc.fail {
				return errors.New("failed")
			}
			return nil
		})
		require.Equal(t, tc.want, seen)
		require.Equal(t, tc.fail != "" || tc.target == "unknown", err != nil)
	}
}
