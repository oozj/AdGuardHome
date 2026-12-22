//go:build (!linux && !darwin) || (!amd64 && !arm64)

package querylog

const indexSupported = false

func freeIndexBytes(string) (uint64, error) { return 0, nil }
