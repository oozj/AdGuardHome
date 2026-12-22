//go:build linux || darwin

package forkupdate

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AdguardTeam/golibs/errors"
)

const (
	childKey    = "AGH_FORK_WORKER"
	RestartCode = 77
)

func Managed() bool { return os.Getenv(childKey) == "1" }

// ReportReady is called only once, after HTTP and the DNS listener are live.
func ReportReady() {
	if !Managed() || os.Getenv("AGH_UPDATE_PROBE") != "1" {
		return
	}
	f := os.NewFile(3, "ready")
	if f != nil {
		_, _ = f.Write([]byte{1})
		_ = f.Close()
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
	defer func() { _ = r.Close() }()
	cmd := exec.Command(path, os.Args[1:]...)
	cmd.Env = append(os.Environ(), childKey+"=1", "AGH_UPDATE_PROBE=0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if probe {
		cmd.Env = append(cmd.Env, "AGH_UPDATE_PROBE=1")
		cmd.ExtraFiles = []*os.File{w}
	}
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		return false, 1
	}
	var ok chan bool
	var timeout <-chan time.Time
	if probe {
		ok = make(chan bool, 1)
		timeout = time.After(60 * time.Second)
		go probeWorker(r, ok)
	}
	return waitWorker(cmd, signals, ok, timeout, commit)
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
	l := launcher{
		dir: dir, path: path, base: base, current: current, config: config, signals: signals,
		pending: filepath.Join(dir, "pending.json"), backup: filepath.Join(dir, "previous.yaml"), attempt: filepath.Join(dir, "trying"),
	}
	if err = l.recoverAttempt(); err != nil {
		return 1
	}
	return l.run()
}

func probeWorker(r *os.File, ch chan<- bool) {
	var buf [1]byte
	n, err := r.Read(buf[:])
	ch <- err == nil && n == 1 && buf[0] == 1
}

func waitWorker(cmd *exec.Cmd, signals <-chan os.Signal, ok <-chan bool, timeout <-chan time.Time, commit func() error) (ready bool, code int) {
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	ready = ok == nil
	for {
		select {
		case sig := <-signals:
			_ = cmd.Process.Signal(sig)
			if stopping(sig) {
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

func stopping(sig os.Signal) bool { return sig == syscall.SIGTERM || sig == os.Interrupt }

type launcher struct {
	dir, path, base, current, config string
	pending, backup, attempt         string
	signals                          <-chan os.Signal
}

func (l *launcher) restore() error {
	b, err := os.ReadFile(l.backup)
	if err != nil {
		return err
	}
	if err = atomicFile(l.config, b); err != nil {
		return err
	}
	return os.Remove(l.attempt)
}

func (l *launcher) recoverAttempt() error {
	raw, err := os.ReadFile(l.attempt)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case string(raw) == l.current:
		return os.Remove(l.attempt)
	default:
		return l.restore()
	}
}

func (l *launcher) commit() error {
	if err := os.Rename(l.pending, filepath.Join(l.dir, "active.json")); err != nil {
		return err
	}
	_ = os.Remove(l.attempt)
	if l.path != l.base {
		_ = os.Remove(l.path)
	}
	return nil
}

func (l *launcher) prepare(tag string) error {
	conf, err := os.ReadFile(l.config)
	if err != nil {
		return err
	}
	if err = atomicFile(l.backup, conf); err != nil {
		return err
	}
	return atomicFile(l.attempt, []byte(tag))
}

func (l *launcher) run() int {
	for {
		ready, code := child(l.path, false, l.signals, nil)
		if !ready || code != RestartCode {
			return code
		}
		for code == RestartCode {
			im, next, err := readImage(l.dir, "pending.json")
			if err != nil || !Newer(im.Tag, l.current) || l.prepare(im.Tag) != nil {
				break
			}
			ready, code = child(next, true, l.signals, l.commit)
			if !ready {
				code = l.rollback(next, code)
				break
			}
			l.path, l.current = next, im.Tag
		}
		if code != RestartCode {
			return code
		}
	}
}

func (l *launcher) rollback(next string, code int) int {
	fmt.Fprintln(os.Stderr, "update failed health check, restoring previous version")
	if l.restore() != nil {
		return 1
	}
	_ = os.Remove(next)
	_ = os.Remove(l.pending)
	if code == 0 {
		return 0
	}
	return RestartCode
}
