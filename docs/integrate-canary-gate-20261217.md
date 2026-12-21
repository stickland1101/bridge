# Integrate deploy canary gate A into main (2026-12-17)

marker `INTEGRATE-CANARY-GATE-DONE`

- Branch: `fix/integrate-canary-gate-20261217` from `main` @ `4c29f40`
- Source merged: `feat/deploy-canary-gate-20261217` @ `a1be662bf6bcaf5bb04229fe020ff3f5a84f3f4b`
  (source marker `DEPLOY-CANARY-GATE-DONE` and its doc are preserved unchanged)
- Merge was clean (`ort`, no textual conflicts). Source metadata/doc marker is intact.

## Integration changes (semantic)

1. **Tri-state verdict / UNKNOWN stop**
   - `pass`: advance, exit 0, no rollback.
   - `fail`: definite failed probe -> one rollback attempt + alarm, exit 1.
   - `unknown`: probe cannot be judged (probe command exits `75` / `EX_TEMPFAIL`, or an
     optional shape probe is indeterminate) -> **stop: no advance, no rollback**,
     exit 3; alarm is informational only. Definite failure takes precedence over unknown.
   - Result JSON now carries `decision: {action: advance|rollback|stop, advance, rollback}`.
   - Unified DB schema v5 `overall` accepts `pass|fail|unknown`; unknown rows require at
     least one `unknown` check, no definite failed check and no rollback attempt.
2. **Optional delete-branch / merge-protected shape probes**
   - Added interface `--capability-delete-cmd` / `DEPLOY_CANARY_CAPABILITY_DELETE_CMD`
     and `--capability-merge-cmd` / `DEPLOY_CANARY_CAPABILITY_MERGE_CMD`, folded into
     `capability_exact_repo` (keeps the four-check contract). A shape probe passes only
     when it is denied with a denial class; exit 0 is a scope violation; exit 75 is unknown.
   - When unset, pass reason explicitly records
     `shape-probes=absent(delete-branch,merge-protected): gap` (named gap, never pretended).
3. **Existing probes kept separate and fail-closed**: spawn / capability_exact_repo /
   four_repo_read / insteadOf behavior and source tests remain intact; insteadOf
   verifies the effective broker rewrite (read-only when already correct; v2
   auto-injects once when missing/wrong); four-repo uses per-repo commands
   (bridge capability not reused).

## Migration / conflict note for later merge batches

- Main is schema v4. This branch adds **v5 `deploy_canary_results`** and
  `CurrentSchemaVersion = 5`, consistent with current main.
- In-flight branches also claim **v5**: `feat/executor-telemetry-20261217`
  (`executor_memory_telemetry`) and `feat/lane-ledger-20261217`
  (`lane_ledger_evaluations`). Only one v5 can be applied to a DB; whichever merges
  next must renumber the other to v6/v7 in its own migration list, update
  `CurrentSchemaVersion`, and preserve table creation. This branch only guarantees
  consistency with main and does not touch telemetry/ledger migrations.

## FAIL_TO_PASS evidence

Before integration on `main` @ `4c29f40`:

```
$ test -f deploy/deploy_canary_gate.py && echo EXISTS || echo MISSING
MISSING
$ python3 deploy/deploy_canary_gate.py --help
python3: can't open file '.../deploy/deploy_canary_gate.py': [Errno 2] No such file or directory
EXIT=2
$ test -f deploy/test_deploy_canary_gate.py && echo EXISTS || echo MISSING
MISSING
```

With no gate entry/test, injected bad-combination runs are not caught on main.

After integration (hermetic acceptance):

```
cd <repo>
export TMPDIR=$(mktemp -d)
python3 deploy/test_deploy_canary_gate.py
go test ./internal/bridgedb ./internal/stateowner ./cmd/bridge
go build ./...
```

Expected: Python `Ran 17 tests ... OK`; Go package tests pass; full build exit 0.
The Python suite proves: normal four-probe pass (exit 0, no rollback/alarm), each bad
combination (placeholder/no-growth spawn, scope violation, unclassified other-repo
failure, one repo failure, missing/wrong insteadOf) -> `fail` + one rollback attempt
+ alarm + DB record; rollback failure recorded truthfully; timeouts fail closed once;
UNKNOWN stops with `decision=stop`, no rollback request/log and exit 3; definite
failure beats UNKNOWN; delete/merge shape denial, absent-gap naming and violations.

PASS_TO_PASS checks also run (all pass):
```
python3 deploy/test_lane_notify_inbox.py
go test ./internal/credgate ./internal/server ./internal/credtools ./internal/branchcleanup
```

## Deployment / merge sync checklist (control-plane wrapper is outside repo)

1. Merge this branch through main-session PR; do not merge beta/main from the lane.
2. Resolve the v5 migration number collision with telemetry/ledger in the batch merge
   order above before building/deploying a combined binary.
3. Back up unified DB, build/deploy control image with the new bridge binary, run
   `bridge db migrate -db <path>` explicitly with the new binary, start single writer
   `bridge db serve -db <path> -socket <sock>`, export `BRIDGE_DB_SOCKET`.
4. Provide rollback artifact: merge `fix/deploy-acpbin-sync-20261217@2547eb6` (or pass
   equivalent `--rollback-cmd`), and a pre-deploy manifest covering old/new image ID
   plus the full acp-remote cache binary set (`--rollback-manifest`).
5. Set `DEPLOY_CANARY_SPAWN_CMD`, four per-repo commands
   (`--repo-cmd NAME=CMD` / `DEPLOY_CANARY_FOUR_REPO_CMD_*`), capability commands,
   optional delete/merge shape commands, and alarm (`DEPLOY_CANARY_ALARM_CMD` or
   `WEBHOOK_URL`). Ensure global `insteadOf` is correct (probe reads it when
   correct and auto-injects once when missing/wrong).
6. Invoke `deploy/deploy_canary_gate.py --tag ... --sha256 ... --image-before ...
   --image-after ...` after switch. Handle exit status in wrapper:
   `0` advance; `1` rollback already attempted; `3` UNKNOWN stop (do not advance or
   rollback; inspect/re-run with fresh run_id). Verify row:
   `bridge db deploy-canary-list -db <path> -json`.

### Escape switch (outside-repo wrapper) test method

The repo has no deployment wrapper (`deploy-bridge-with-acpbin` lives on control plane).
Add/verify one explicit wrapper escape, e.g. `DEPLOY_CANARY_GATE=off` (default `on`)
around the gate call; when off, log `deploy-canary gate=off` and continue without
running the gate or rollback. Test it hermetically in the wrapper's test harness:

1. Build a fake bad run (placeholder spawn / failing probe) with a stub
   `--rollback-cmd` that appends `attempt` to a temp log and `--alarm-cmd` stub.
2. Gate `on`: expect exit 1 (or gate returns 1), rollback log line count = 1, alarm fired.
3. Gate `off`: expect wrapper exit 0, rollback log absent/0, log contains
   `deploy-canary gate=off`.
4. UNKNOWN drill: probe command exits 75 with gate `on`; expect gate exit 3,
   `decision=stop`, rollback log absent, no promote/advance marker; never treat as pass.

## New issues

- v5 migration number collides with `feat/executor-telemetry-20261217` and
  `feat/lane-ledger-20261217`; renumber in subsequent batch merge.
- Default automatic rollback still depends on `deploy/sync-acp-remote-from-image.py`
  from `fix/deploy-acpbin-sync-20261217@2547eb6` (absent on main until merged).
- Deployment orchestration/wrapper and its escape switch live outside repo; wire
  exit 0/1/3 contract explicitly.
- Optional delete/merge shape probes are interfaces only; production commands must be
  supplied by the operator. When absent the gate names the gap.
- UNKNOWN requires probe commands to use exit 75 (EX_TEMPFAIL); existing timeout /
  unclassified failure cases stay fail-closed with rollback per source tests.
- G (scheduled probe/cooldown) and C (manifest generator) remain design-only.
