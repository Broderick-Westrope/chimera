package ratchet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// copyDir holds the module's base copy and its lock.
func (p *plan) copyDir(cacheDir string) string {
	sum := sha256.Sum256([]byte(p.moduleDir))
	return filepath.Join(cacheDir, "chimera", hex.EncodeToString(sum[:8]))
}

// lock takes the exclusive lock on a copy directory, waiting for another
// run on the same module to finish with the copy, so neither resyncs it
// while the other checks or runs it.
func lock(ctx context.Context, dir string, log io.Writer) (func(), error) {
	f, err := openLock(dir)
	if err != nil {
		return nil, err
	}
	waiting := false
	for {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() { f.Close() }, nil
		}
		if !waiting {
			waiting = true
			fmt.Fprintf(log, "chimera: ratchet: waiting for another run on this module to finish with %s\n", dir)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// openLock opens a copy directory's lock file, creating both if needed.
func openLock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the base copy's lock: %w", err)
	}
	return f, nil
}

// tryLock takes the exclusive lock on an open lock file, and reports false
// when another run holds it. Closing the file releases it.
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return false, nil
	}
	return false, fmt.Errorf("lock the base copy: %w", err)
}

// prune removes base copies whose module directory no longer exists, or
// that don't say which module they copy. A copy another run holds the lock
// on is left alone, and so is the rest of its directory (the last-run
// cache).
func prune(cacheDir string, log io.Writer) {
	dirs, _ := filepath.Glob(filepath.Join(cacheDir, "chimera", "*"))
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "base")); err != nil {
			continue
		}
		module, err := os.ReadFile(filepath.Join(dir, "module"))
		if err == nil {
			if _, err := os.Stat(string(module)); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		f, err := openLock(dir)
		if err != nil {
			continue
		}
		ok, err := tryLock(f)
		if err != nil || !ok {
			f.Close()
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, "base")); err != nil {
			fmt.Fprintf(log, "chimera: warning: ratchet: could not remove the stale copy %s: %v\n", dir, err)
		}
		_ = os.Remove(filepath.Join(dir, "module"))
		f.Close()
	}
}
