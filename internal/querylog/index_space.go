//go:build (linux || darwin) && (amd64 || arm64)

package querylog

import (
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

const indexSupported = true

func freeIndexBytes(dir string) (uint64, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return 0, err
	}
	return uint64(fs.Bavail) * uint64(fs.Bsize), nil
}
