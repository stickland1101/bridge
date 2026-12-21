package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// errOwnerLeaderBusy means another resident owner (either the standalone
// reconciler-owner CLI or an embedded dash owner) already holds the single
// writer lock for this unified DB.
var errOwnerLeaderBusy = errors.New("owner leader lock busy")

// ownerLeaderLock is a cooperative flock protecting the reconciler-owner
// single-writer role across containers/processes sharing one state volume.
// The lock file lives beside bridge.db and is never unlinked: unlinking would
// let another process lock a different inode while the first still runs.
type ownerLeaderLock struct {
	file *os.File
	path string
}

func ownerLeaderLockPath(db string) (string, error) {
	db = strings.TrimSpace(db)
	if db == "" {
		db = defaultUnifiedDBPath()
	}
	abs, err := filepath.Abs(db)
	if err != nil {
		return "", fmt.Errorf("resolve owner db path: %w", err)
	}
	return abs + ".owner-leader.lock", nil
}

// tryAcquireOwnerLeader acquires the exclusive owner-leader lock without
// waiting. It returns errOwnerLeaderBusy when a live owner already holds it.
func tryAcquireOwnerLeader(db, role string) (*ownerLeaderLock, error) {
	path, err := ownerLeaderLockPath(db)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create owner leader lock dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open owner leader lock %s: %w", path, err)
	}
	ok, err := fslock.TryLock(f, true)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock owner leader %s: %w", path, err)
	}
	if !ok {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s", errOwnerLeaderBusy, path)
	}
	// Best-effort observability metadata; never a credential.
	if role == "" {
		role = "owner"
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("pid=%d\nrole=%s\nat=%s\n",
		os.Getpid(), role, time.Now().UTC().Format(time.RFC3339Nano))), 0)
	return &ownerLeaderLock{file: f, path: path}, nil
}

func (l *ownerLeaderLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	_ = fslock.Unlock(l.file)
	err := l.file.Close()
	l.file = nil
	return err
}
