//go:build windows

package credtools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// acquireWatchLock is the Windows counterpart of the unix flock in
// watchlock_unix.go: an exclusive non-blocking byte-range lock held for the
// lifetime of one watch process, so a duplicate watcher fails before it can
// bootstrap a rival capability or burn MaxRenews with duplicate renewals.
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
	h := windows.Handle(f.Fd())
	ov := &windows.Overlapped{}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ov); err != nil {
		f.Close()
		return nil, fmt.Errorf("another cred-lease watcher already owns this lease (lock %s: %v); refusing duplicate watcher so successful renewals do not burn MaxRenews twice as fast", lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "pid=%d owner=%s\n", os.Getpid(), owner)
	release := func() {
		_ = windows.UnlockFileEx(h, 0, 1, 0, ov)
		_ = f.Close()
	}
	return release, nil
}
