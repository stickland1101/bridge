package bridgedb

// schema_registry.go is the single source of truth for schema version
// registration and derived assertions. Legacy migrations keep their frozen
// integer identities; timestamp migrations are ordered by their tool-assigned
// ID and receive compatibility versions by position after the legacy
// high-water. No branch declares its own CurrentSchemaVersion constant.

// SchemaMigrationInfo is the manifest view of one registered migration. It is
// exported so tests, the schema-verify script and bridge-schema all derive
// layer assertions from the same registry the executor runs.
type SchemaMigrationInfo struct {
	Version   int      `json:"version"`
	Identity  string   `json:"identity"`
	Name      string   `json:"name"`
	Legacy    bool     `json:"legacy"`
	Timestamp bool     `json:"timestamp"`
	Checksum  string   `json:"checksum"`
	Tables    []string `json:"tables,omitempty"`
	Indexes   []string `json:"indexes,omitempty"`
}

// SchemaManifest is the read-only projection of the in-binary migration
// registry. Tables/indexes are the verification requirements attached to each
// migration identity, not a separate hand-maintained layer list.
type SchemaManifest struct {
	CurrentVersion  int                   `json:"current_version"`
	LegacyHighWater int                   `json:"legacy_high_water"`
	Migrations      []SchemaMigrationInfo `json:"migrations"`
}

// schemaCompatVersions returns the compatibility version each registered
// migration identity receives on a fresh database: frozen legacy integers are
// preserved, and timestamp migrations take sequential slots above the legacy
// high-water in chronological ID order.
func schemaCompatVersions(list []migration) map[string]int {
	ordered := orderedMigrations(list)
	legacyHigh := 0
	for _, m := range ordered {
		if m.ID == "" && m.Version > legacyHigh {
			legacyHigh = m.Version
		}
	}
	out := make(map[string]int, len(ordered))
	next := legacyHigh
	for _, m := range ordered {
		if m.ID == "" {
			out[m.Identity()] = m.Version
			continue
		}
		next++
		out[m.Identity()] = next
	}
	return out
}

// schemaHighWater is the largest compatibility version in the registry. The
// binary's BinarySchemaVersion is derived from this, never hand-picked.
func schemaHighWater(list []migration) int {
	versions := schemaCompatVersions(list)
	max := 0
	for _, v := range versions {
		if v > max {
			max = v
		}
	}
	return max
}

// legacyHighWater is the frozen integer ceiling of the registry.
func legacyHighWater(list []migration) int {
	max := 0
	for _, m := range list {
		if m.ID == "" && m.Version > max {
			max = m.Version
		}
	}
	return max
}

// SchemaVersionForMigration resolves the derived compatibility version of a
// registered migration identity.
func SchemaVersionForMigration(identity string) (int, bool) {
	v, ok := schemaCompatVersions(migrations)[identity]
	return v, ok
}

func refreshCurrentSchemaVersion() {
	CurrentSchemaVersion = schemaHighWater(migrations)
}

// SchemaManifestSnapshot returns a deterministic manifest of the live
// registry, including verification requirements keyed by migration identity.
func SchemaManifestSnapshot() SchemaManifest {
	versions := schemaCompatVersions(migrations)
	tables := map[string][]string{}
	for _, req := range requiredSchemaTables {
		id := req.identity()
		tables[id] = append(tables[id], req.Name)
	}
	indexes := map[string][]string{}
	for _, req := range requiredSchemaIndexes {
		id := req.identity()
		indexes[id] = append(indexes[id], req.Name)
	}
	out := SchemaManifest{
		CurrentVersion:  schemaHighWater(migrations),
		LegacyHighWater: legacyHighWater(migrations),
		Migrations:      make([]SchemaMigrationInfo, 0, len(migrations)),
	}
	for _, m := range orderedMigrations(migrations) {
		id := m.Identity()
		out.Migrations = append(out.Migrations, SchemaMigrationInfo{
			Version:   versions[id],
			Identity:  id,
			Name:      m.Name,
			Legacy:    m.ID == "",
			Timestamp: m.ID != "",
			Checksum:  migrationChecksum(m),
			Tables:    tables[id],
			Indexes:   indexes[id],
		})
	}
	return out
}
