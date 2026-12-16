package credtools

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestAcquireWatchLockRefusesSecondWatcher is the cred-lease watch
// single-instance guard: a duplicate `watch` for the same lease (double
// container start, manual second invocation) must fail before bootstrap —
// not delete the first watcher's env/token files and not burn MaxRenews
// with rival renewals. After release a new watcher may claim the lock.
func TestAcquireWatchLockRefusesSecondWatcher(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "env.watch.lock")
	release, err := acquireWatchLock(lock, "lease-1/lane-1")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := acquireWatchLock(lock, "lease-1/lane-1"); err == nil {
		release()
		t.Fatal("second concurrent watcher acquired the lock; duplicate renewals would burn MaxRenews")
	} else if !strings.Contains(err.Error(), "another cred-lease watcher") {
		t.Fatalf("second acquire error = %v, want clear duplicate-watcher message", err)
	}
	release()
	release2, err := acquireWatchLock(lock, "lease-1/lane-1")
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release2()
}

func TestWatchLockPaths(t *testing.T) {
	got := watchLockPaths("/a/env", "/a/token", "/a/spec")
	want := []string{"/a/env.watch.lock", "/a/spec.watch.lock", "/a/token.watch.lock"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("all owned paths locked (sorted): got %v want %v", got, want)
	}
	if got := watchLockPaths("", "/a/token", "/a/spec"); strings.Join(got, ",") != "/a/spec.watch.lock,/a/token.watch.lock" {
		t.Fatalf("empty env skipped: got %v", got)
	}
	if got := watchLockPaths("", "", "/a/spec"); strings.Join(got, ",") != "/a/spec.watch.lock" {
		t.Fatalf("spec fallback: got %v", got)
	}
	if got := watchLockPaths("", "", ""); len(got) != 0 {
		t.Fatalf("all empty: got %v, want none (no-op lock)", got)
	}
	if got := watchLockPaths("/a/env", "/a/env", ""); strings.Join(got, ",") != "/a/env.watch.lock" {
		t.Fatalf("deduplicated: got %v", got)
	}
}

// TestAcquireWatchLocksRefusesSharedTokenPath pins the partial-overlap hole:
// a duplicate watcher with a different env file but the same token file must
// be refused before it can scrub the owner's token.
func TestAcquireWatchLocksRefusesSharedTokenPath(t *testing.T) {
	dir := t.TempDir()
	env1 := filepath.Join(dir, "one.env")
	env2 := filepath.Join(dir, "two.env")
	token := filepath.Join(dir, "lease.token")
	release, err := acquireWatchLocks(watchLockPaths(env1, token, ""), "lease-1/lane-1")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := acquireWatchLocks(watchLockPaths(env2, token, ""), "lease-1/lane-1"); err == nil {
		release()
		t.Fatal("duplicate sharing the token path acquired its locks; it would scrub the owner's token")
	} else if !strings.Contains(err.Error(), "another cred-lease watcher") {
		t.Fatalf("error = %v, want duplicate-watcher message", err)
	}
	// The failed acquire released its partial set: env2 is free again.
	release2, err := acquireWatchLocks(watchLockPaths(env2, "", ""), "lease-2/lane-2")
	if err != nil {
		t.Fatalf("env2 stayed locked after the refused multi-lock: %v", err)
	}
	release2()
	release()
}
