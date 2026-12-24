# Storage DB Events (2026-12-24)

## Summary
- `lane_events` illegal_transition / activity_after_terminal rows are now upserted
  on `(lane_id, kind, from_state, to_state)` with `count`, first/last seen
  timestamps and last reason. Repeated reconcile triggers increment `count`
  instead of appending duplicate rows.
- `cred_events` redundant prefix indexes `idx_cred_events_repo` and
  `idx_cred_events_lane` dropped (covered by `idx_cred_events_repo_ref` and
  `idx_cred_events_lane_decision`).
- New databases default to `auto_vacuum=INCREMENTAL`. Existing databases use
  opt-in `MigrateAutoVacuum` / `cmd/bridge-db-autovacuum` /
  `scripts/migrate-storage-db-events-autovacuum.sh` (VACUUM INTO + integrity_check).

## Verification
- `go test ./internal/lanelledger/ ./internal/bridgedb/ ./internal/credevents/` passes.
- Migration script on temp db reports `integrity_check ok`.
