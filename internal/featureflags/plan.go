// Package featureflags wires the trunk flag registry into intake, runtime,
// cleanup planning, deployment snapshots and reconciliation.
package featureflags

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/fslock"
)

// CleanupMarker is the stable PLAN pointer for one flag. Re-registering the
// same flag is idempotent because the marker already exists.
func CleanupMarker(key string) string { return "<!-- flag-cleanup:" + key + " -->" }

// CleanupPointer is the value stored in flags.cleanup_pointer.
func CleanupPointer(key string) string { return "PLAN#flag-cleanup:" + key }

// CleanupLine is the keeper-readable PLAN task. It deliberately does not
// dispatch anything: the keeper owns lane dispatch.
func CleanupLine(f bridgedb.Flag) string {
	expires := f.ExpiresAt()
	if expires == "" {
		expires = "MISSING"
	}
	return fmt.Sprintf("- [ ] flag-cleanup `%s` owner=%s expires=%s lane=%s %s\n",
		f.Key, f.Owner, expires, orDefault(f.CleanupLane, "flag-cleanup"), CleanupMarker(f.Key))
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func withPlanLock(planPath string, fn func() error) error {
	if strings.TrimSpace(planPath) == "" {
		return errors.New("featureflags: PLAN path is required")
	}
	if err := os.MkdirAll(filepath.Dir(planPath), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(planPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer func() { _ = fslock.Unlock(lock) }()
	return fn()
}

func writePlanAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// EnsureCleanupTask appends the cleanup task to PLAN exactly once. It returns
// the stored pointer and whether this call appended a new line.
func EnsureCleanupTask(planPath string, f bridgedb.Flag) (pointer string, appended bool, err error) {
	pointer = CleanupPointer(f.Key)
	err = withPlanLock(planPath, func() error {
		raw, readErr := os.ReadFile(planPath)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		content := string(raw)
		if strings.Contains(content, CleanupMarker(f.Key)) {
			return nil
		}
		if content == "" {
			content = "# PLAN\n\n"
		} else if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		content += CleanupLine(f)
		appended = true
		return writePlanAtomic(planPath, content)
	})
	return pointer, appended, err
}

// RemoveCleanupTask is the compensating action when registration fails after
// the PLAN line was appended.
func RemoveCleanupTask(planPath, key string) (bool, error) {
	removed := false
	err := withPlanLock(planPath, func() error {
		raw, err := os.ReadFile(planPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		lines := strings.SplitAfter(string(raw), "\n")
		out := lines[:0]
		for _, line := range lines {
			if strings.Contains(line, CleanupMarker(key)) {
				removed = true
				continue
			}
			out = append(out, line)
		}
		if !removed {
			return nil
		}
		return writePlanAtomic(planPath, strings.Join(out, ""))
	})
	return removed, err
}

// RegisterWithCleanup writes the PLAN pointer first, then the registry row.
// If the DB write fails, the freshly appended PLAN line is removed again.
func RegisterWithCleanup(ctx context.Context, store *bridgedb.Store, in bridgedb.FlagRegisterInput, planPath string) (bridgedb.Flag, bridgedb.FlagEvent, error) {
	if in.ExpiresAtMS <= 0 {
		return bridgedb.Flag{}, bridgedb.FlagEvent{}, bridgedb.ErrFlagExpiryRequired
	}
	provisional := bridgedb.Flag{Key: in.Key, Owner: in.Owner, ExpiresAtMS: in.ExpiresAtMS, CleanupLane: in.CleanupLane}
	pointer, appended, err := EnsureCleanupTask(planPath, provisional)
	if err != nil {
		return bridgedb.Flag{}, bridgedb.FlagEvent{}, fmt.Errorf("cleanup PLAN: %w", err)
	}
	in.CleanupPointer = pointer
	f, ev, err := store.RegisterFlag(ctx, in)
	if err != nil && appended {
		_, _ = RemoveCleanupTask(planPath, in.Key)
	}
	return f, ev, err
}
