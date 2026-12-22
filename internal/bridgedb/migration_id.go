package bridgedb

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// TimestampMigrationIDLayout is the UTC second-resolution prefix of a new
// migration identity. The full identity is "<timestamp>_<slug>".
const TimestampMigrationIDLayout = "20060102150405"

// LegacyMigrationIDPrefix namespaces applied rows that predate timestamp ids.
// The legacy integer versions are frozen; this prefix only exists so the
// applied set has one string key for every row.
const LegacyMigrationIDPrefix = "legacy:"

var (
	timestampMigrationIDRe = regexp.MustCompile(`^(\d{14})_([a-z0-9][a-z0-9_-]{0,63})$`)
	slugRe                 = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// LegacyMigrationID is the applied-set identity of a pre-reform integer
// migration.
func LegacyMigrationID(version int) string {
	return fmt.Sprintf("%s%d", LegacyMigrationIDPrefix, version)
}

// Identity is the stable key used for the applied set. Legacy migrations use
// their frozen integer version; timestamp migrations use their full id.
func (m migration) Identity() string {
	if m.ID != "" {
		return m.ID
	}
	return LegacyMigrationID(m.Version)
}

// ParseTimestampMigrationID validates a new-style id and returns its UTC
// timestamp and slug. The timestamp must be YYYYMMDDHHMMSS in UTC.
func ParseTimestampMigrationID(id string) (time.Time, string, error) {
	m := timestampMigrationIDRe.FindStringSubmatch(id)
	if m == nil {
		return time.Time{}, "", fmt.Errorf("%w: migration id %q must be YYYYMMDDHHMMSS_slug (lowercase slug)", ErrInvalid, id)
	}
	ts, err := time.ParseInLocation(TimestampMigrationIDLayout, m[1], time.UTC)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: migration id %q timestamp: %v", ErrInvalid, id, err)
	}
	if ts.Format(TimestampMigrationIDLayout) != m[1] {
		return time.Time{}, "", fmt.Errorf("%w: migration id %q timestamp is not canonical UTC", ErrInvalid, id)
	}
	return ts, m[2], nil
}

// IsTimestampMigrationID reports whether name is a valid new-style id. Legacy
// migration names are snake_case and never match this shape.
func IsTimestampMigrationID(id string) bool {
	_, _, err := ParseTimestampMigrationID(id)
	return err == nil
}

// NormalizeMigrationSlug accepts the human part of a new migration id. The
// numeric part is never supplied by a human.
func NormalizeMigrationSlug(slug string) (string, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	slug = strings.ReplaceAll(slug, " ", "-")
	if !slugRe.MatchString(slug) {
		return "", fmt.Errorf("%w: slug %q must match [a-z0-9][a-z0-9_-]{0,63}", ErrInvalid, slug)
	}
	return slug, nil
}

// NextTimestampVersion returns the UTC YYYYMMDDHHMMSS prefix for a new
// migration. If any existing id already uses this exact second, it advances
// one second at a time so a local generator never reuses a second. Two
// parallel branches that cannot see each other may still pick the same second;
// that is safe because the full id includes the slug and the executor keys the
// applied set by the full id, not by this prefix.
func NextTimestampVersion(now time.Time, existingIDs []string) string {
	t := now.UTC().Truncate(time.Second)
	used := make(map[string]bool, len(existingIDs))
	for _, id := range existingIDs {
		if ts, _, err := ParseTimestampMigrationID(id); err == nil {
			used[ts.Format(TimestampMigrationIDLayout)] = true
		}
	}
	for used[t.Format(TimestampMigrationIDLayout)] {
		t = t.Add(time.Second)
	}
	return t.Format(TimestampMigrationIDLayout)
}

// compatibilityHighWater is the ledger high-water a registry can produce:
// frozen legacy migrations are contiguous from 1..maxLegacy, and each
// timestamp migration is allocated exactly one version above that. Deriving it
// from the registry means a merge never hand-picks the next number.
func compatibilityHighWater(list []migration) int {
	maxLegacy, timestamp := 0, 0
	for _, m := range list {
		if m.ID != "" {
			timestamp++
			continue
		}
		if m.Version > maxLegacy {
			maxLegacy = m.Version
		}
	}
	return maxLegacy + timestamp
}

// registerTimestampMigration appends a generated timestamp migration to the
// same registry the legacy migrations use. Generated files call this from
// init, so adding a file needs no hand-edited registry list.
func registerTimestampMigration(id, name, sqlText string) {
	migrations = append(migrations, migration{ID: id, Name: name, SQL: sqlText})
	CurrentSchemaVersion = compatibilityHighWater(migrations)
}
