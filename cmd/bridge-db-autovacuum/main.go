package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func main() {
	dbPath := flag.String("db", "", "path to bridge.db")
	apply := flag.Bool("apply", false, "apply migration (default: dry-run unless BRIDGE_DB_AUTOVACUUM_MIGRATE is set)")
	flag.Parse()
	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: bridge-db-autovacuum --db <path> [--apply]")
		os.Exit(2)
	}
	if !*apply && !bridgedb.AutoVacuumMigrationEnabled() {
		fmt.Println("auto_vacuum migration disabled (set --apply or BRIDGE_DB_AUTOVACUUM_MIGRATE=1); no changes")
		return
	}
	if err := bridgedb.MigrateAutoVacuum(context.Background(), *dbPath); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	fmt.Println("integrity_check ok; auto_vacuum=INCREMENTAL migrated")
}
