package forkupdate

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStable(t *testing.T) {
	for _, tc := range []struct {
		next, current string
		ok            bool
	}{
		{"v1.0.2-custom.1", "v1.0.2-custom.preview.3", true},
		{"v1.0.2-custom.10", "v1.0.2-custom.9", true},
		{"v1.0.2-custom.1", "v1.0.2-custom.1", false},
		{"v1.0.2-custom.2", "v1.0.3-custom.1", false},
		{"v1.0.2-custom.2", "invalid", false},
		{"v1.0.2-custom.preview.3", "v1.0.2-custom.1", false},
		{"v1.0.2", "v1.0.2-custom.1", false},
	} {
		if Newer(tc.next, tc.current) != tc.ok {
			t.Errorf("%+v", tc)
		}
	}
}

func TestVerify(t *testing.T) {
	dir := t.TempDir()
	item := Image{Tag: "v1.0.2-custom.1", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte("test")))}
	path := filepath.Join(dir, item.Tag)
	if err := os.WriteFile(path, []byte("test"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := item.verify(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := item.verify(dir); err == nil {
		t.Fatal("invalid checksum accepted")
	}
	item.Tag = "../wrong"
	if _, err := item.verify(dir); err == nil {
		t.Fatal("invalid path accepted")
	}
}
