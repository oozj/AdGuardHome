//go:build linux || darwin

package forkupdate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLauncherRecovery(t *testing.T) {
	dir := t.TempDir()
	l := launcher{
		dir: dir, current: "current", config: filepath.Join(dir, "config.yaml"),
		backup: filepath.Join(dir, "previous.yaml"), attempt: filepath.Join(dir, "trying"), pending: filepath.Join(dir, "pending.json"),
	}
	require.NoError(t, l.recoverAttempt())
	require.NoError(t, os.WriteFile(l.config, []byte("original"), 0o600))
	require.NoError(t, l.prepare("next"))
	require.NoError(t, os.WriteFile(l.config, []byte("changed"), 0o600))
	require.NoError(t, l.recoverAttempt())
	data, err := os.ReadFile(l.config)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
	require.NoFileExists(t, l.attempt)
	require.NoError(t, l.prepare(l.current))
	require.NoError(t, os.WriteFile(l.config, []byte("committed"), 0o600))
	require.NoError(t, l.recoverAttempt())
	data, err = os.ReadFile(l.config)
	require.NoError(t, err)
	require.Equal(t, "committed", string(data))
	require.NoFileExists(t, l.attempt)
}
