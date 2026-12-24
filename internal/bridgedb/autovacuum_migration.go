package bridgedb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// AutoVacuumMigrationEnabled reports whether the one-time auto_vacuum
// migration is explicitly enabled. It defaults to false so production
// databases are never rewritten unless an operator opts in.
func AutoVacuumMigrationEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_DB_AUTOVACUUM_MIGRATE"))) {
	case "1", "true", "yes", "on", "apply":
		return true
	}
	return false
}

// MigrateAutoVacuum rewrites srcPath into an incremental-auto_vacuum database
// using VACUUM INTO, verifies integrity_check on both sides, and switches the
// new file into place (keeping a .pre-autovacuum backup). It does not run
// automatically; callers must gate it behind AutoVacuumMigrationEnabled or an
// explicit --apply flag.
func MigrateAutoVacuum(ctx context.Context, srcPath string) error {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return fmt.Errorf("%w: source db path empty", ErrInvalid)
	}
	abs, err := filepath.Abs(srcPath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(abs); err != nil {
		return err
	}
	tmp := abs + ".autovacuum.new"
	backup := abs + ".pre-autovacuum"
	_ = os.Remove(tmp)
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	// checkpoint any WAL frames into the main file first.
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	var before string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&before); err != nil || before != "ok" {
		db.Close()
		return fmt.Errorf("source integrity_check=%q err=%v", before, err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA auto_vacuum=INCREMENTAL`); err != nil {
		db.Close()
		return fmt.Errorf("set auto_vacuum: %w", err)
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		db.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("vacuum into: %w", err)
	}
	db.Close()

	// verify destination
	d, err := sql.Open("sqlite", "file:"+filepath.ToSlash(tmp))
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	var after string
	if err := d.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&after); err != nil || after != "ok" {
		d.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("destination integrity_check=%q err=%v", after, err)
	}
	var av int
	_ = d.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&av)
	d.Close()
	if av != 2 {
		_ = os.Remove(tmp)
		return fmt.Errorf("destination auto_vacuum=%d, want 2 (INCREMENTAL)", av)
	}

	// switch files
	if _, err := os.Stat(backup); err == nil {
		// keep existing backup; remove stale
		_ = os.Remove(backup + ".old")
		_ = os.Rename(backup, backup+".old")
	}
	if err := os.Rename(abs, backup); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup original: %w", err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		// attempt restore
		_ = os.Rename(backup, abs)
		return fmt.Errorf("switch new db: %w", err)
	}
	_ = os.Chmod(abs, 0o600)
	return nil
}
