//go:build !windows

package forkupdate

import "os"

// Unlink immediately so a cancelled transfer cannot leave a cached executable.
func transferFile(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".agh-transfer-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
