package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"sort"
)

// This file reforms the migration ledger without replacing the executor. The
// existing schema_migrations table stays authoritative:
//   - legacy rows: version is the frozen integer identity, name is historical
//   - timestamp rows: name is the full YYYYMMDDHHMMSS_slug identity, while
//     version is a compatibility high-water allocated at apply time (never
//     chosen by a human). Older binaries still see MAX(version) > 13 and open
//     read-only schema_newer instead of guessing.
//
// Pending work is decided by the applied set (identity -> checksum), never by
// MAX(version), so parallel branches can merge in any order.

type migrationLedgerRow struct {
	Version  int64
	Name     string
	Checksum string
}

func (r migrationLedgerRow) Identity() string {
	if IsTimestampMigrationID(r.Name) {
		return r.Name
	}
	return LegacyMigrationID(int(r.Version))
}

func migrationChecksum(m migration) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
}

// validateMigrations rejects ambiguous registries before any SQL runs.
func validateMigrations(list []migration) error {
	versions := map[int]string{}
	ids := map[string]migration{}
	for _, m := range list {
		if m.SQL == "" {
			return fmt.Errorf("%w: migration %q has empty SQL", ErrInvalid, m.Identity())
		}
		if m.ID != "" {
			if m.Version != 0 {
				return fmt.Errorf("%w: timestamp migration %q must not carry legacy version %d", ErrInvalid, m.ID, m.Version)
			}
			if _, _, err := ParseTimestampMigrationID(m.ID); err != nil {
				return err
			}
		} else {
			if m.Version <= 0 {
				return fmt.Errorf("%w: legacy migration %q has invalid version %d", ErrInvalid, m.Name, m.Version)
			}
			if IsTimestampMigrationID(m.Name) {
				return fmt.Errorf("%w: legacy migration name %q looks like a timestamp id", ErrInvalid, m.Name)
			}
			if prev, ok := versions[m.Version]; ok {
				return fmt.Errorf("%w: duplicate legacy migration version %d (%q and %q)", ErrInvalid, m.Version, prev, m.Name)
			}
			versions[m.Version] = m.Name
		}
		id := m.Identity()
		if prev, ok := ids[id]; ok {
			return fmt.Errorf("%w: duplicate migration id %q (%q and %q)", ErrInvalid, id, prev.Name, m.Name)
		}
		ids[id] = m
	}
	return nil
}

// orderedMigrations applies frozen legacy steps first, then timestamp steps in
// id (chronological) order. Application order is not a dependency mechanism:
// expand steps must be independent, and contract steps are gated by deploy
// order after every writer/reader understands the new shape.
func orderedMigrations(list []migration) []migration {
	out := append([]migration(nil), list...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		aLegacy, bLegacy := a.Version > 0, b.Version > 0
		if aLegacy != bLegacy {
			return aLegacy
		}
		if aLegacy {
			return a.Version < b.Version
		}
		return a.ID < b.ID
	})
	return out
}

func loadMigrationLedgerTx(ctx context.Context, tx *sql.Tx) ([]migrationLedgerRow, error) {
	return scanMigrationLedger(tx.QueryContext(ctx, `SELECT version,name,checksum FROM schema_migrations ORDER BY version`))
}

func loadMigrationLedgerDB(ctx context.Context, db *sql.DB) ([]migrationLedgerRow, error) {
	return scanMigrationLedger(db.QueryContext(ctx, `SELECT version,name,checksum FROM schema_migrations ORDER BY version`))
}

func scanMigrationLedger(rows *sql.Rows, err error) ([]migrationLedgerRow, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []migrationLedgerRow
	for rows.Next() {
		var r migrationLedgerRow
		if err := rows.Scan(&r.Version, &r.Name, &r.Checksum); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func registryByID(list []migration) map[string]migration {
	out := make(map[string]migration, len(list))
	for _, m := range list {
		out[m.Identity()] = m
	}
	return out
}

// applyMigrations runs inside BEGIN IMMEDIATE. It first proves every applied
// row is known to this binary, then applies only identities missing from the
// applied set and verifies checksums for the rest.
func (s *Store) applyMigrations(ctx context.Context, tx *sql.Tx, list []migration) error {
	rows, err := loadMigrationLedgerTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("bridgedb: read schema version: %w", err)
	}
	registry := registryByID(list)
	applied := make(map[string]migrationLedgerRow, len(rows))
	byVersion := make(map[int64]string, len(rows))
	for _, row := range rows {
		id := row.Identity()
		if prev, ok := applied[id]; ok {
			return fmt.Errorf("%w: duplicate applied migration id %q (versions %d and %d)", ErrSchemaTooNew, id, prev.Version, row.Version)
		}
		if _, ok := registry[id]; !ok {
			return fmt.Errorf("%w: applied migration %q (version %d) is not known to this binary", ErrSchemaTooNew, id, row.Version)
		}
		if prev, ok := byVersion[row.Version]; ok && prev != id {
			return fmt.Errorf("%w: ledger version %d is shared by %q and %q", ErrSchemaTooNew, row.Version, prev, id)
		}
		applied[id] = row
		byVersion[row.Version] = id
	}
	compatVersions := schemaCompatVersions(list)
	legacyMax := int64(0)
	timestampCount := 0
	for _, candidate := range list {
		if int64(candidate.Version) > legacyMax {
			legacyMax = int64(candidate.Version)
		}
		if candidate.ID != "" {
			timestampCount++
		}
	}
	for _, m := range orderedMigrations(list) {
		id := m.Identity()
		sum := migrationChecksum(m)
		if row, ok := applied[id]; ok {
			if row.Checksum != sum {
				return fmt.Errorf("%w: %s (%s)", ErrMigrationChanged, id, m.Name)
			}
			continue
		}
		if m.Version > 0 {
			if other, ok := byVersion[int64(m.Version)]; ok {
				return fmt.Errorf("%w: legacy migration version %d (%s) is already occupied by applied migration %q", ErrInvalid, m.Version, m.Name, other)
			}
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("bridgedb: apply migration %s (%s): %w", id, m.Name, err)
		}
		version := int64(m.Version)
		if m.ID != "" {
			// Prefer the deterministic chronological slot so repairing a
			// missing middle timestamp migration does not push the ledger
			// high-water above CurrentSchemaVersion. If that slot was
			// already claimed by an older branch merge, take the lowest
			// free compatibility slot above the legacy high-water; only
			// fall back to MAX+1 if the canonical range is exhausted.
			if canonical := int64(compatVersions[id]); canonical > legacyMax {
				if _, used := byVersion[canonical]; !used {
					version = canonical
				}
			}
			if version == 0 {
				maxSlot := legacyMax + int64(timestampCount)
				for candidate := legacyMax + 1; candidate <= maxSlot; candidate++ {
					if _, used := byVersion[candidate]; !used {
						version = candidate
						break
					}
				}
			}
			if version == 0 {
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM schema_migrations`).Scan(&version); err != nil {
					return fmt.Errorf("bridgedb: allocate compatibility version for %s: %w", id, err)
				}
				if version <= legacyMax {
					version = legacyMax + 1
				}
			}
			if version <= 0 {
				return fmt.Errorf("%w: compatibility version overflow for %s", ErrInvalid, id)
			}
		}
		name := m.Name
		if m.ID != "" {
			name = m.ID
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by) VALUES(?,?,?,?,?)`,
			version, name, sum, s.nowMS(), s.opts.Role); err != nil {
			return fmt.Errorf("bridgedb: record migration %s: %w", id, err)
		}
		applied[id] = migrationLedgerRow{Version: version, Name: name, Checksum: sum}
		byVersion[version] = id
	}
	return nil
}

// readOnlyLedgerStatus classifies an existing ledger without writing. It is
// used by read-only handles, where a migration unknown to this binary means
// schema_newer rather than permission to run pending SQL out of order.
func readOnlyLedgerStatus(ctx context.Context, db *sql.DB, list []migration) (maxVersion int64, schemaNewer, preAuthority bool, err error) {
	rows, err := loadMigrationLedgerDB(ctx, db)
	if err != nil {
		return 0, false, false, err
	}
	registry := registryByID(list)
	preAuthority = true
	for _, row := range rows {
		if row.Version > maxVersion {
			maxVersion = row.Version
		}
		if _, ok := registry[row.Identity()]; !ok {
			schemaNewer = true
		}
		if row.Identity() == LegacyMigrationID(laneAuthoritySchemaVersion) {
			preAuthority = false
		}
	}
	return maxVersion, schemaNewer, preAuthority, nil
}

// AppliedMigration is one row of the migration ledger, with the identity the
// executor used (timestamp id or legacy:<version>).
type AppliedMigration struct {
	Version   int64  `json:"version"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Checksum  string `json:"checksum"`
	AppliedAt int64  `json:"applied_at"`
	AppliedBy string `json:"applied_by"`
}

// AppliedMigrations lists the applied set in compatibility-version order.
func (s *Store) AppliedMigrations(ctx context.Context) ([]AppliedMigration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT version,name,checksum,applied_at,applied_by FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppliedMigration
	for rows.Next() {
		var row migrationLedgerRow
		var appliedAt int64
		var appliedBy string
		if err := rows.Scan(&row.Version, &row.Name, &row.Checksum, &appliedAt, &appliedBy); err != nil {
			return nil, err
		}
		out = append(out, AppliedMigration{
			Version: row.Version, ID: row.Identity(), Name: row.Name,
			Checksum: row.Checksum, AppliedAt: appliedAt, AppliedBy: appliedBy,
		})
	}
	return out, rows.Err()
}
