package fslock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrSQLiteWriterBusy means a direct writer already owns a shared lock or
// the socket service owns the exclusive writer lock for this database.
var ErrSQLiteWriterBusy = errors.New("sqlite writer ownership conflict")

// SQLiteWriter is a cooperative lock shared by bridgedb and credevents.
// Hold it until all SQLite connections have closed. Never unlink the lock
// file: another process may already have the inode open. Database writers
// must use the same canonical path (no hard-link or bind-mount aliases).
//
// Lock contention fails immediately. Callers that can safely wait (for
// example a collector retrying after a short-lived writer) should use
// SQLiteWriterTimeout instead.
func SQLiteWriter(path string, exclusive bool) (canonical string, lock *os.File, err error) {
	return SQLiteWriterTimeout(path, exclusive, 0)
}

// SQLiteWriterTimeout is SQLiteWriter with a bounded wait for lock
// contention. timeout <= 0 keeps the non-blocking behavior. Expiry of a
// timeout reports ErrSQLiteWriterBusy. flock locks are released by the kernel
// when the last holder exits, so a retry also takes over a lock left behind by
// a dead process; the lock file itself must never be deleted or replaced.
func SQLiteWriterTimeout(path string, exclusive bool, timeout time.Duration) (canonical string, lock *os.File, err error) {
	canonical, err = filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		// The DB may not exist yet, but the caller has created its directory.
		// A dangling symlink is not a not-yet-created ordinary DB path.
		if _, lerr := os.Lstat(path); !errors.Is(lerr, os.ErrNotExist) {
			return "", nil, fmt.Errorf("resolve sqlite writer path %s: %w", path, err)
		}
		dir, dirErr := filepath.EvalSymlinks(filepath.Dir(path))
		if dirErr != nil {
			return "", nil, dirErr
		}
		canonical = filepath.Join(dir, filepath.Base(path))
	} else if err != nil {
		return "", nil, err
	}
	f, err := os.OpenFile(canonical+".writer.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, err
	}
	if timeout > 0 {
		err = LockTimeout(f, exclusive, timeout)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			err = ErrSQLiteWriterBusy
		}
	} else {
		var ok bool
		ok, err = TryLock(f, exclusive)
		if err == nil && !ok {
			err = ErrSQLiteWriterBusy
		}
	}
	if err != nil {
		_ = f.Close()
		return "", nil, fmt.Errorf("%s: %w", canonical, err)
	}
	return canonical, f, nil
}
