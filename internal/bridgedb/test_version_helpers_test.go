package bridgedb

// latestSchemaVersionForRegistry mirrors apply-time compatibility version
// allocation: legacy migrations keep their frozen version, and each timestamp
// migration receives MAX(version)+1 floored above the legacy CurrentSchemaVersion.
func latestSchemaVersionForRegistry(list []migration) int {
	max := 0
	for _, m := range list {
		if m.ID == "" && m.Version > max {
			max = m.Version
		}
	}
	for _, m := range orderedMigrations(list) {
		if m.ID == "" {
			continue
		}
		if max < CurrentSchemaVersion {
			max = CurrentSchemaVersion
		}
		max++
	}
	return max
}

func latestSchemaVersionForCurrentBinary() int {
	return latestSchemaVersionForRegistry(migrations)
}
