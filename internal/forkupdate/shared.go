package forkupdate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

// Source opens one download of a specific public asset. Closing its context
// must cancel both connection establishment and reads.
type Source func(context.Context) (io.ReadCloser, error)

func copyVerified(out io.Writer, src io.Reader, im Image) error {
	if im.Size <= 0 || im.Size >= maxSize || !digestPattern.MatchString(im.Digest) {
		return invalid
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(src, im.Size+1))
	if err != nil {
		return fmt.Errorf("transfer interrupted at %d of %d bytes: %w", n, im.Size, err)
	}
	if n != im.Size {
		return fmt.Errorf("received %d of %d bytes", n, im.Size)
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != im.Digest {
		return errors.Error("release SHA-256 mismatch")
	}
	return nil
}

func download(ctx context.Context, dir string, im Image, source Source) (*os.File, error) {
	body, err := source(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	f, err := transferFile(dir)
	if err != nil {
		return nil, err
	}
	err = copyVerified(f, body, im)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// FirstVerified staggers attempts so a fast source normally downloads only
// once. A slow source cannot prevent another node from completing first.
func FirstVerified(ctx context.Context, dir string, im Image, sources []Source) (*os.File, int, error) {
	return firstVerified(ctx, dir, im, sources, 3*time.Second)
}

func firstVerified(ctx context.Context, dir string, im Image, sources []Source, delay time.Duration) (*os.File, int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan downloadResult)
	if len(sources) == 0 {
		return nil, -1, errors.Error("no package sources")
	}
	next, active := 0, 0
	timer := time.NewTimer(delay)
	defer timer.Stop()
	launch := func() {
		i := next
		next++
		active++
		timer.Reset(delay)
		go tryDownload(ctx, dir, im, sources[i], i, results)
	}
	launch()
	var last error
	for active > 0 {
		select {
		case <-ctx.Done():
			return nil, -1, ctx.Err()
		case <-timer.C:
			if next < len(sources) {
				launch()
			}
		case r := <-results:
			active--
			if r.err == nil {
				return r.file, r.index, nil
			}
			last = r.err
			if next < len(sources) {
				launch()
			}
		}
	}
	return nil, -1, fmt.Errorf("all %d sources failed: %w", len(sources), last)
}

type downloadResult struct {
	file  *os.File
	index int
	err   error
}

func tryDownload(ctx context.Context, dir string, im Image, source Source, i int, results chan<- downloadResult) {
	f, err := download(ctx, dir, im, source)
	select {
	case results <- downloadResult{f, i, err}:
	case <-ctx.Done():
		if f != nil {
			_ = f.Close()
		}
	}
}
