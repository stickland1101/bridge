// Command bridge-schema is the migration authoring/replay tool for bridgedb.
//
// It never contains a second executor: replay opens the database through
// bridgedb.Open, the same registry/ledger path every bridge process uses.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

const usage = `bridge-schema - timestamp migration generator and empty-DB replay

usage:
  bridge-schema gen      --slug <slug> [--sql <sql>|--sql-file <path>] [--out <file>] [--scan-dir <dir>] [--now <RFC3339>] [--json]
  bridge-schema replay   --db <file> [--runs N] [--json]
  bridge-schema manifest [--json]
  bridge-schema verify   --db <file> [--json]

gen writes a Go file in package bridgedb that registers a new timestamp
migration through init(), so no human picks a version number.
replay opens an empty/existing DB through bridgedb.Open (all migrations), then
re-runs to prove idempotency.
manifest prints the single schema registry projection (derived versions plus
per-identity table/index requirements) used by derived acceptance assertions.
verify opens an existing DB read-only through bridgedb.Open and runs the
schema verifier plus applied-identity/checksum checks.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bridge-schema:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("missing subcommand")
	}
	switch args[0] {
	case "gen":
		return cmdGen(args[1:])
	case "replay":
		return cmdReplay(args[1:])
	case "manifest":
		return cmdManifest(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

var timestampIDScanRe = regexp.MustCompile(`\b\d{14}_[a-z0-9][a-z0-9_-]{0,63}\b`)

func collectTimestampIDs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for _, candidate := range timestampIDScanRe.FindAllString(string(raw), -1) {
			if bridgedb.IsTimestampMigrationID(candidate) {
				ids = append(ids, candidate)
			}
		}
	}
	return ids, nil
}

func cmdGen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	slugFlag := fs.String("slug", "", "human slug, lowercase [a-z0-9_-]")
	out := fs.String("out", "", "output Go file (default <scan-dir>/migration_<id>.go)")
	scanDir := fs.String("scan-dir", filepath.Join("internal", "bridgedb"), "package directory scanned for existing timestamp ids")
	sqlFlag := fs.String("sql", "", "migration SQL (default: safe no-op expand template)")
	sqlFile := fs.String("sql-file", "", "read migration SQL from this file")
	nowFlag := fs.String("now", "", "override clock (RFC3339, tests/determinism)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("gen: unexpected arguments %v", fs.Args())
	}
	slug, err := bridgedb.NormalizeMigrationSlug(*slugFlag)
	if err != nil {
		return err
	}
	if *sqlFlag != "" && *sqlFile != "" {
		return errors.New("gen: --sql and --sql-file are mutually exclusive")
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return fmt.Errorf("gen: --now: %w", err)
		}
		now = parsed.UTC()
	}
	existing, err := collectTimestampIDs(*scanDir)
	if err != nil {
		return fmt.Errorf("gen: scan %s: %w", *scanDir, err)
	}
	id := bridgedb.NextTimestampVersion(now, existing) + "_" + slug
	if !bridgedb.IsTimestampMigrationID(id) {
		return fmt.Errorf("gen: generated id %q is invalid", id)
	}
	sqlText := ""
	switch {
	case *sqlFile != "":
		raw, err := os.ReadFile(*sqlFile)
		if err != nil {
			return fmt.Errorf("gen: read --sql-file: %w", err)
		}
		sqlText = string(raw)
	case *sqlFlag != "":
		sqlText = *sqlFlag
	default:
		sqlText = fmt.Sprintf(`-- EXPAND step for %s: additive only, old binaries must keep working.
-- Add CREATE TABLE/INDEX or ALTER TABLE ... ADD COLUMN here.
-- Do not drop, rename, rebuild, or backfill in this migration. Ship the
-- CONTRACT step separately only after every writer and reader is upgraded.
SELECT 1;
`, id)
	}
	if strings.TrimSpace(sqlText) == "" {
		return errors.New("gen: empty migration SQL")
	}
	path := *out
	if path == "" {
		path = filepath.Join(*scanDir, "migration_"+id+".go")
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("gen: refusing to overwrite %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	content := fmt.Sprintf(`// Code generated by bridge-schema gen at %s; DO NOT EDIT the migration id.
// The id is tool-assigned UTC YYYYMMDDHHMMSS_slug; never hand-pick a number.
package bridgedb

func init() {
	registerTimestampMigration(
		%s,
		%s,
		%s,
	)
}
`, now.Format(time.RFC3339), strconv.Quote(id), strconv.Quote(slug), goLiteral(sqlText))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	if *jsonOut {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok": true, "migration_id": id, "slug": slug, "path": path,
		})
	}
	fmt.Printf("generated: %s\nmigration_id: %s\n", path, id)
	return nil
}

func goLiteral(s string) string {
	if !strings.Contains(s, "`") {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}

func cmdReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	dbPath := fs.String("db", "", "SQLite DB path (created when empty)")
	runs := fs.Int("runs", 1, "open/apply cycles; >1 proves idempotency")
	jsonOut := fs.Bool("json", false, "print JSON lines")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("replay: unexpected arguments %v", fs.Args())
	}
	if *dbPath == "" {
		return errors.New("replay: --db is required")
	}
	if *runs < 1 {
		return errors.New("replay: --runs must be >= 1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var first int
	for i := 1; i <= *runs; i++ {
		applied, h, err := replayOnce(ctx, *dbPath)
		if err != nil {
			return fmt.Errorf("replay run %d: %w", i, err)
		}
		if h.Status != "ok" {
			return fmt.Errorf("replay run %d: health status=%s degraded=%s", i, h.Status, h.DegradedReason)
		}
		if i > 1 && applied != first {
			return fmt.Errorf("replay run %d: applied=%d, first run=%d (not idempotent)", i, applied, first)
		}
		first = applied
		if *jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"ok": true, "run": i, "applied": applied,
				"schema_version": h.SchemaVersion, "binary_schema_version": h.BinarySchemaVersion,
				"status": h.Status,
			})
		} else {
			fmt.Printf("replay run %d: applied=%d schema=%d binary=%d status=%s\n",
				i, applied, h.SchemaVersion, h.BinarySchemaVersion, h.Status)
		}
	}
	return nil
}

func replayOnce(ctx context.Context, path string) (int, bridgedb.Health, error) {
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, Role: "schema-replay", NoRegister: true})
	if err != nil {
		return 0, bridgedb.Health{}, err
	}
	defer st.Close()
	h := st.Health(ctx)
	rows, err := st.AppliedMigrations(ctx)
	if err != nil {
		return 0, h, err
	}
	return len(rows), h, nil
}

func cmdManifest(args []string) error {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	jsonOut := fs.Bool("json", true, "print JSON manifest (always JSON)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("manifest: unexpected arguments %v", fs.Args())
	}
	_ = jsonOut
	return json.NewEncoder(os.Stdout).Encode(bridgedb.SchemaManifestSnapshot())
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	dbPath := fs.String("db", "", "existing SQLite DB path (opened read-only, no migrations)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("verify: unexpected arguments %v", fs.Args())
	}
	if *dbPath == "" {
		return errors.New("verify: --db is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	st, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: *dbPath, Role: "schema-verify", NoRegister: true, ReadOnly: true,
	})
	if err != nil {
		return fmt.Errorf("verify schema: %w", err)
	}
	defer st.Close()
	health := st.Health(ctx)
	rows, err := st.AppliedMigrations(ctx)
	if err != nil {
		return fmt.Errorf("verify applied migrations: %w", err)
	}
	manifest := bridgedb.SchemaManifestSnapshot()
	upToDate := health.Status == "ok" && health.SchemaVersion == manifest.CurrentVersion
	ok := upToDate
	if !*jsonOut {
		fmt.Printf("schema verify: status=%s schema=%d binary=%d applied=%d registry=%d current=%v\n",
			health.Status, health.SchemaVersion, health.BinarySchemaVersion, len(rows), len(manifest.Migrations), upToDate)
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok": ok, "up_to_date": upToDate, "health": health,
			"applied": rows, "registry_migrations": len(manifest.Migrations),
			"manifest_current_version": manifest.CurrentVersion,
		})
	}
	if !upToDate {
		return fmt.Errorf("schema verify: status=%s degraded=%s schema=%d current=%d",
			health.Status, health.DegradedReason, health.SchemaVersion, manifest.CurrentVersion)
	}
	return nil
}
