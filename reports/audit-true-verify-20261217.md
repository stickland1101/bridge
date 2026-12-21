# audit true-verify sweep (lane-audit-true-verify-20261217)

Scope: audit/health/verify fake-OK sites in the credential + checkout family.
Rule: an audit must read the target state (exists + content matches); missing or
unreadable target must fail, never default OK.

## Fix set (<=5, failing tests first)
1. `internal/credtools/doctor.go` helpers check trusted `LookPath` only (no
   content/version read). `DoctorOptions.ReadFile` existed but was unused.
2. `internal/credtools/install.go` `SelfInstallWith` "already-ok" trusted
   `Find()` non-empty only; stale generated shim pointing at an old bridge was
   left in place.
3. `internal/credgate/gate.go` `refreshLeaseLocked` set `ShimsOK=true` from
   `FindTool` non-empty only; mismatched shim content was audited as refreshed.
4. `internal/server/server.go` `/v1/health` advertised `cred_helper`/`cred_lease`
   from `FindTool != ""` only; now reads/verifies shim content.

Shared verifier: `internal/credtools/shimverify.go` (generated shim must match
the expected bridge/subcommand and target must exist executable; foreign shell
scripts fail; real standalone binaries still count).

Checks that deliberately allow (not fixed, PASS_TO_PASS guardrail):
- `internal/sched/checkout.go` `ConfirmedDamageReason()` returns "" without
  `HasEntries` evidence (intentional downgrade; do not quarantine healthy
  leases).
- `cmd/acp-remote/main.go` `ensureCheckoutReady` real probe + sync-source-skip
  allow path; `verifyRemoteWorkspace` is a true content read reference.

## Settlement list (found, NOT fixed in this lane)
- `internal/credbroker/server.go` static `/healthz` `{"ok":true}` (liveness only,
  comment states no entry data; probe does not test credential path).
- `internal/server/server.go` `handleHealth` unconditional `"ok": true`
  (liveness semantic kept; `cred_helper`/`cred_lease` fixed above).
- `internal/credtools/doctor.go` `probeBroker` only checks HTTP 2xx /healthz.
- `internal/mode/verify.go` nil returns on skipped checks.
- `cmd/bridge` status/config drift helpers, `internal/dash` health source,
  `internal/relay/health_view.go` (UI/status aggregation, not dispatch gates).

## Pre-fix failure evidence (sanitized)
- Doctor: `stale shim falsely reported OK: check={Name:helpers OK:true ... Detail:helper+lease present} ready=true`; `unreadable helper falsely reported OK`.
- SelfInstall: `SelfInstall kept stale generated shim: logs=[CRED-SELF-INSTALL already-ok ...]`.
- credgate: `stale shim reported refreshed OK: audit={... ShimsOK:true ... Result:ok}`.
- server health: `stale shims advertised ready: helper=true lease=true`.
- Post-fix: targeted + package suites green (`go test ./internal/credtools/... ./internal/credgate/... ./internal/server/... ./internal/sched/... ./cmd/acp-remote/...`).
- Full `go test ./...` retried for cmd/acp-remote: unrelated tmp-dir cleanup flake `TestDeferredSessionNewFrameIsSingleLineNDJSON` passed in isolation (`-run ... -count=1`).

LANE-AUDIT-TRUE-VERIFY-DONE
