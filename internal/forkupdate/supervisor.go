//go:build linux || darwin

package forkupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const childKey = "AGH_FORK_WORKER"
const RestartCode = 77

func Managed() bool { return os.Getenv(childKey) == "1" }

// ReportReady is called only once, after HTTP and the DNS listener are live.
func ReportReady() {
	if !Managed() || os.Getenv("AGH_UPDATE_PROBE") != "1" {
		return
	}
	f := os.NewFile(3, "ready")
	if f != nil {
		_, _ = f.Write([]byte{1})
		f.Close()
	}
}

func readImage(dir, name string) (im Image, path string, err error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return im, "", err
	}
	if json.Unmarshal(raw, &im) != nil {
		return im, "", invalid
	}
	path, err = im.verify(dir)
	return im, path, err
}

func child(path string, probe bool, signals <-chan os.Signal, commit func() error) (ready bool, code int) {
	r, w, err := os.Pipe()
	if err != nil {
		return false, 1
	}
	defer r.Close()
	cmd := exec.Command(path, os.Args[1:]...)
	cmd.Env = append(os.Environ(), childKey+"=1", "AGH_UPDATE_PROBE=0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if probe {
		cmd.Env = append(cmd.Env, "AGH_UPDATE_PROBE=1")
		cmd.ExtraFiles = []*os.File{w}
	}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return false, 1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ready = !probe
	var ok chan bool
	var timeout <-chan time.Time
	if probe {
		ok = make(chan bool, 1)
		timeout = time.After(60 * time.Second)
		ch := ok
		go func() { var buf [1]byte; n, e := r.Read(buf[:]); ch <- e == nil && n == 1 && buf[0] == 1 }()
	}
	for {
		select {
		case sig := <-signals:
			_ = cmd.Process.Signal(sig)
			if sig == syscall.SIGTERM || sig == os.Interrupt {
				<-done
				return ready, 0
			}
		case <-done:
			return ready, cmd.ProcessState.ExitCode()
		case good := <-ok:
			if !good || commit() != nil {
				_ = cmd.Process.Kill()
				<-done
				return false, 1
			}
			ok = nil
			timeout = nil
			ready = true
		case <-timeout:
			_ = cmd.Process.Kill()
			<-done
			return false, 1
		}
	}
}

// Supervise keeps the original executable as the launcher. On the next boot
// a verified newer binary in the persistent work directory takes precedence.
func Supervise(work, config, baseVersion string) int {
	dir := directory(work)
	base, err := os.Executable()
	if err != nil {
		return 1
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	path, current := base, baseVersion
	if im, active, e := readImage(dir, "active.json"); e == nil && Newer(im.Tag, current) {
		path, current = active, im.Tag
	}
	pending := filepath.Join(dir, "pending.json")
	backup := filepath.Join(dir, "previous.yaml")
	attempt := filepath.Join(dir, "trying")
	restore := func() error {
		b, e := os.ReadFile(backup)
		if e != nil {
			return e
		}
		if e = atomicFile(config, b); e != nil {
			return e
		}
		return os.Remove(attempt)
	}
	if raw, e := os.ReadFile(attempt); e == nil {
		if string(raw) == current {
			os.Remove(attempt)
		} else if restore() != nil {
			return 1
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return 1
	}
	for {
		ready, code := child(path, false, signals, nil)
		if !ready || code != RestartCode {
			return code
		}
		for code == RestartCode {
			im, next, e := readImage(dir, "pending.json")
			if e != nil || !Newer(im.Tag, current) {
				break
			}
			conf, e := os.ReadFile(config)
			if e != nil || atomicFile(backup, conf) != nil || atomicFile(attempt, []byte(im.Tag)) != nil {
				break
			}
			ready, code = child(next, true, signals, func() error {
				if e := os.Rename(pending, filepath.Join(dir, "active.json")); e != nil {
					return e
				}
				os.Remove(attempt)
				if path != base {
					os.Remove(path)
				}
				return nil
			})
			if !ready {
				fmt.Fprintln(os.Stderr, "update failed health check, restoring previous version")
				if restore() != nil {
					return 1
				}
				os.Remove(next)
				os.Remove(pending)
				if code == 0 {
					return 0
				}
				break
			}
			path, current = next, im.Tag
			if code != RestartCode {
				return code
			}
		}
	}
}
