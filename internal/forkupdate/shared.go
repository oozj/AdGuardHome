package forkupdate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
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
		return errors.New("release SHA-256 mismatch")
	}
	return nil
}

func download(ctx context.Context, dir string, im Image, source Source) (*os.File, error) {
	body, err := source(ctx)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	f, err := os.CreateTemp(dir, ".agh-transfer-*")
	if err != nil {
		return nil, err
	}
	// Supported platforms permit removing the name while the file is open.
	// A crash or a cancelled download cannot leave a stale executable behind.
	if err = os.Remove(f.Name()); err == nil {
		err = copyVerified(f, body, im)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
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
	type result struct {
		file  *os.File
		index int
		err   error
	}
	results := make(chan result)
	if len(sources) == 0 {
		return nil, -1, errors.New("no package sources")
	}
	next, active := 0, 0
	timer := time.NewTimer(delay)
	defer timer.Stop()
	launch := func() {
		i := next
		next++
		active++
		timer.Reset(delay)
		go func() {
			f, err := download(ctx, dir, im, sources[i])
			select {
			case results <- result{f, i, err}:
			case <-ctx.Done():
				if f != nil {
					f.Close()
				}
			}
		}()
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
