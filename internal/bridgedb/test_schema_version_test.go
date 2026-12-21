package bridgedb

// expectedSchemaMaxVersion is the compatibility high-water a fresh database
// reaches after the current registry applies: legacy versions first, then one
// allocated slot per applied timestamp migration.
func expectedSchemaMaxVersion() int64 {
	var v int64
	for _, m := range orderedMigrations(migrations) {
		if m.Version > 0 {
			if int64(m.Version) > v {
				v = int64(m.Version)
			}
			continue
		}
		v++
		if v <= int64(CurrentSchemaVersion) {
			v = int64(CurrentSchemaVersion) + 1
		}
	}
	return v
}

func countLegacyMigrations() int {
	n := 0
	for _, m := range migrations {
		if m.Version > 0 {
			n++
		}
	}
	return n
}
