package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// TestSchemaV12IncompleteFailsClosed pins that an applied v12 ledger row is not
// enough: missing v12 tables or indexes must fail both writable and read-only
// opens without changing the migration ledger.
func TestSchemaV12IncompleteFailsClosed(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		ddl  string
	}{
		{name: "missing_table", ddl: `DROP TABLE dynconc_metrics`},
		{name: "missing_index", ddl: `DROP INDEX idx_dynconc_ticks_at`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "half-v12.db")
			st, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("open fresh: %v", err)
			}
			if err := st.SaveDynconcPolicy(ctx, DynconcPolicyRecord{
				Revision: 1, UpdatedAtMS: 1000, PolicyJSON: `{"baseline":13}`,
			}); err != nil {
				t.Fatalf("seed dynconc policy: %v", err)
			}
			if _, err := st.db.Exec(tc.ddl); err != nil {
				t.Fatalf("damage fixture %s: %v", tc.name, err)
			}
			_ = st.Close()

			if _, err := Open(ctx, Options{Path: path, NoRegister: true}); !errors.Is(err, ErrSchemaIncomplete) {
				t.Fatalf("writable open err=%v want ErrSchemaIncomplete", err)
			}
			if _, err := Open(ctx, Options{Path: path, ReadOnly: true, NoRegister: true}); !errors.Is(err, ErrSchemaIncomplete) {
				t.Fatalf("read-only open err=%v want ErrSchemaIncomplete", err)
			}

			raw, err := sql.Open("sqlite", sqliteDSN(path, true))
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			var maxVersion, applied int
			if err := raw.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil || maxVersion != latestSchemaVersionForCurrentBinary() {
				t.Fatalf("max version=%d err=%v want %d", maxVersion, err, latestSchemaVersionForCurrentBinary())
			}
			if err := raw.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
				t.Fatalf("applied=%d err=%v want %d", applied, err, len(migrations))
			}
			var revision int
			if err := raw.QueryRow(`SELECT revision FROM dynconc_policy WHERE id=1`).Scan(&revision); err != nil || revision != 1 {
				t.Fatalf("dynconc policy revision=%d err=%v want 1", revision, err)
			}
		})
	}
}

func TestSchemaV12LedgerDriftReadOnlyFailsClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		ddl  string
		want error
	}{
		{
			name: "missing_row",
			ddl:  `DELETE FROM schema_migrations WHERE version=12`,
			want: ErrSchemaIncomplete,
		},
		{
			name: "checksum_drift",
			ddl:  `UPDATE schema_migrations SET checksum='deadbeef' WHERE version=12`,
			want: ErrMigrationChanged,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger-v12.db")
			st, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("open fresh: %v", err)
			}
			if _, err := st.db.Exec(tc.ddl); err != nil {
				t.Fatalf("damage ledger %s: %v", tc.name, err)
			}
			_ = st.Close()
			if _, err := Open(ctx, Options{Path: path, ReadOnly: true, NoRegister: true}); !errors.Is(err, tc.want) {
				t.Fatalf("read-only open err=%v want %v", err, tc.want)
			}
		})
	}
}
