//go:build !windows

package credtools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// acquireWatchLock takes an exclusive non-blocking flock on lockPath for the
// lifetime of one watch process. A second watcher for the same lease (the
// duplicate-container / double-start failure behind the 2026-12-15
// renew-too-soon incident) fails here before it can bootstrap a rival
// capability or start renewing: duplicate successful renewals would burn
// the lease's MaxRenews budget and overwrite the first watcher's env/token
// files. The lock file itself is intentionally not unlinked on release —
// unlinking a locked file races a successor creating a fresh inode — the
// flock, not the directory entry, is the mutex.
func acquireWatchLock(lockPath, owner string) (func(), error) {
	if strings.TrimSpace(lockPath) == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("cred-lease: watch lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cred-lease: watch lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another cred-lease watcher already owns this lease (lock %s: %v); refusing duplicate watcher so successful renewals do not burn MaxRenews twice as fast", lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "pid=%d owner=%s\n", os.Getpid(), owner)
	release := func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return release, nil
}
