# Lane outcomes / quality audit DB (layer 3) — 2026-12-21

Branch: `fix/lane-outcomes-quality-db-20261221`  
Marker: `LANE-OUTCOMES-QUALITY-DB-DONE`  
Base: `origin/main` @ `53f7c508`  
Upstream settled legs merged into this branch:
`fix/lane-outcome-verify-gate-20261221` (7512, `db7bb3a8`) and
`fix/audit-machine-gate2-20261221` (7573, `60f5be5a`).

## Gate0 (must verify first)

- Host: `hostname=a99b560c60f8` (not control-plane `hcss-ecs-47d5`; the 12-hex
  name is recorded only as a hint, not as sandbox proof).
- `/work` exists; target repo `/work/bridge` is a git repository. This lane
  worked only in the isolated clone `/tmp/lane-outcomes-2003/bridge`; no
  writes to `/work/bridge` or other lanes' checkouts.
- Global `insteadOf` rewrites GitHub (`https://github.com/`,
  `git@github.com:`) and CNB to `https://code.stickland.top/v1/cred/...`
  broker. Clone/fetch used only the broker-resolved remote; no anonymous direct
  `github.com` private access, no credential values printed/stored/copied.
- Disk: overlay `/tmp` 108G total, 103G available.
- No forbidden git flags (`--no-filter`, `--unshallow`, `--find-object`,
  bulk blob comparison) were used; no whole-repo/whole-large-file dump.

## Deliverable: one terminal row per lane in `bridge.db`

Existing `bridge.db` schema was inspected before allocating anything:
legacy migrations end at `laneEventsSchemaVersion=13` (`CurrentSchemaVersion`
was 13); upstream 7512's stale "V9" was supply-watermark on main. To avoid
integer-slot collisions with parallel branches, the new objects use the
timestamp migration mechanism instead of a new integer V9:

- Migration ID `20261221124500_lane_outcomes_quality_audits`
  (`internal/bridgedb/migration_20261221124500_lane_outcomes_quality.go`):
  creates `lane_outcomes` (7512 terminal outcome ledger) and
  `lane_quality_audits` (layer-3 terminal quality row, PK `lane_id`) in the
  same `bridge.db`; no new DB file.
- `CurrentSchemaVersion = 14`; timestamp migration is allocated the next free
  compatibility slot by `migration_ledger.go` (`legacyMax` + 1), so fresh
  migrate ends at 14 and old binaries see `schema_newer` instead of silently
  colliding. `schema_verify.go` fail-closed requirements cover both tables and
  their indexes.

`lane_quality_audits` fields cover the requested facts: model, task class,
machine gate (`PASS|SHADOW|RED|UNKNOWN`), gate mode (`shadow|strict`), shadow
expiry, spot-check (抽核 checked/verdict/note), rating (`A-D`), `fake_done` /
reason, `returned` / reason, `landed` / evidence, outcome/remote evidence,
audited/created/updated timestamps. CHECK constraints enforce `landed=0 OR
length(landed_evidence)>0`, terminal state sanity, and audit timestamp > 0.

### Writer / reader / reconciliation (same batch)

Implementation: `internal/lanelledger/quality.go` (reuses existing ledger
store, outcome/evaluation types and SQLite `bridge.db`):

- **Writer**: `Ledger.RecordQualityAudit` derives fail-closed facts from the
  lane + outcome + evaluation + explicit gate/sampling input, then upserts the
  single terminal row (`SaveQualityAudit`, `ON CONFLICT(lane_id) DO UPDATE`).
  Missing/unverified outcome on a held DONE state becomes `fake_done` with
  reason and rating capped at `D`; `landed` without evidence is rejected with
  `ErrInvalid`.
- **Reader**: `GetQualityAudit`, `ListQualityAudits` (filters outcome, gate,
  model, task class, limit) read directly from `bridge.db`.
- **Reconciler**: `ReconcileQualityAudits` scans terminal lanes only
  (`settled|merged|deployed|abandoned`), writes missing rows, reports
  written/unchanged/errors, and is idempotent when semantic fields did not
  change. The existing `ReconcileLanes` flow now invokes it in the same pass
  (`quality_audit` section in the reconcile result; can be disabled only by
  explicit option for callers that need the old shape).
- **Weekly report**: `WeeklyQualityReport` executes real SQL over
  `lane_quality_audits` for false-DONE rate, return rate, shadow total /
  overdue rate (`gate_mode='shadow' AND gate_expires_at <= now`), landing rate,
  machine-gate and rating distributions, plus per model/task-class groups.

CLI wiring (`cmd/bridge/lanelledger.go`):

```text
bridge lane-ledger -db <bridge.db> quality-audit <lane_id> \
  [-machine-gate PASS|SHADOW|RED|UNKNOWN] [-gate-mode shadow|strict] \
  [-gate-expires TIME] [-sampling-checked] [-sampling-verdict pass|fail|unknown] \
  [-sampling-note TEXT] [-rating A|B|C|D] [-fake-done] [-fake-done-reason TEXT] \
  [-returned] [-return-reason TEXT] [-landed -landed-evidence TEXT] [-json]
bridge lane-ledger -db <bridge.db> quality-audits [-outcome CLASS] [-machine-gate G] \
  [-model M] [-task-class C] [-limit N] [-json]
bridge lane-ledger -db <bridge.db> quality-reconcile [-json]
bridge lane-ledger -db <bridge.db> quality-report [-since 168h] [-report-now RFC3339] [-json]
```

Shadow exit: shadow rows carry `gate_expires_at`; the weekly report counts
overdue shadow gates (`shadow_overdue`). Missing/expired expiry is treated as
overdue/UNKNOWN (fail-closed), never PASS. Promote/exit requires explicit
shadow review; no shadow row is silently treated as active/strict.

## Red fixtures first

- `internal/branchcleanup/precheck_head_test.go`:
  `TestPrecheckHeadRejectsZeroUniqueCommitBranch` (branch with zero unique
  commits is blocked), `TestPrecheckHeadMissingRefIsErrorNotPass` (missing ref
  is error, never pass).
- `cmd/bridge/laneq_enqueue_head_test.go`:
  `TestLaneqEnqueueHeadRejectsZeroUniqueBranch` builds and runs the real
  `bridge` binary: `laneq ... enqueue ... -head-ref fix/zero-unique -base-ref
  main -json` exits 3, JSON reports `"status": "blocked"` and
  `"unique_commits": 0`, and the queue DB file is not created. A branch with
  one unique commit exits 0 and creates the DB.
- `PrecheckHead` lives in `internal/branchcleanup/precheck_head.go` and reuses
  the existing `Runner`/`GitRunner` abstraction; related existing merge-source
  fixtures continue to pass.

## 冒烟测试（模块 + 确切命令 + 原文 rc）

模块：`internal/lanelledger` 质量审计 writer/reader/reconcile/weekly SQL +
`cmd/bridge` 真实 `lane-ledger` CLI + `bridge.db` timestamp migration；真实
启动并使用临时隔离 `bridge.db`（非生产 DB、非新持久 DB）。

```text
$ cd /tmp/lane-outcomes-2003/bridge
$ go test ./internal/lanelledger -count=1
ok  github.com/stickland1101/bridge/internal/lanelledger  13.060s
rc=0
$ go test ./internal/bridgedb ./internal/branchcleanup -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  23.466s
ok  github.com/stickland1101/bridge/internal/branchcleanup  4.180s
rc=0

$ go build -o /tmp/lane-outcomes-2003/bridge-bin ./cmd/bridge
BUILD_RC=0

$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    register -lane-id smoke-verified -state merged -model model-a -task-class code \
    -branch fix/smoke-verified -head 1111111111111111111111111111111111111111 -json
REG1_RC=0
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    outcome smoke-verified -skip-remote -json
OUT1_RC=0
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    quality-audit smoke-verified -machine-gate SHADOW -gate-mode shadow \
    -gate-expires 2020-01-01T00:00:00Z -sampling-checked -sampling-verdict fail \
    -sampling-note "smoke spot-check" -returned -return-reason "smoke return" \
    -landed -landed-evidence "merge commit 1111111" -json
QA1_RC=0
  output fields: terminal=true, model=model-a, task_class=code,
  machine_gate=SHADOW, gate_mode=shadow, sampling_checked=true,
  sampling_verdict=fail, rating=D, fake_done=true, returned=true, landed=true,
  landed_evidence="merge commit 1111111", audited_at=1797857407170
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    register -lane-id smoke-abandoned -state abandoned -model model-b -task-class test \
    -branch fix/smoke-abandoned -json
REG2_RC=0
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    outcome smoke-abandoned -skip-remote -json
OUT2_RC=0
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    quality-reconcile -json
RECONCILE_RC=0
  {"scanned":2,"written":2,"unchanged":0}
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    quality-audits -limit 10 -json
LIST_RC=0
$ /tmp/lane-outcomes-2003/bridge-bin lane-ledger -db /tmp/lane-outcomes-2003/smoke/bridge.db \
    quality-report -since 168h -json
REPORT_RC=0
  {"total_terminal":2,"false_done":1,"false_done_rate":0.5,
   "returned":2,"return_rate":1,"shadow_total":2,"shadow_overdue":2,
   "shadow_overdue_rate":1,"landed":1,"landed_rate":0.5}
```

Red-fixture CLI smoke (raw output captured by the test):

```text
$ go test ./internal/branchcleanup -run 'TestPrecheckHead' -count=1
ok  github.com/stickland1101/bridge/internal/branchcleanup  0.699s
rc=0
$ go test ./cmd/bridge -run 'TestLaneqEnqueueHeadRejectsZeroUniqueBranch' -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  30.302s
rc=0
```

Settlement machine gate (run against committed branch head after push):

```text
$ python3 scripts/settlement-gate.py --repo . --base 53f7c508 --head HEAD --strict --json
SETTLEMENT_GATE=PASS
rc=0
# Note: isolated clone has no origin/main ref; baseline commit 53f7c508 is
# present locally and passed all four shadow rules plus enqueue-head.
```

## New problems (reported via lane_notify)

1. **Parallel schema slot collision risk remains for other branches**:
   main/beta still have legacy integer migrations at 13; this branch's
   timestamp migration claims compatibility slot 14. Other in-flight branches
   that add their own integer version 14 or hard-code `CurrentSchemaVersion`
   assumptions must use the timestamp migration mechanism and re-check
   `MAX(version)` before claiming a slot, otherwise schema verification will
   reject (`schema_newer`) rather than silently merge.
2. **Machine gate / spot-check facts are not yet auto-fed from dispatch and
   independent audit pipelines**: `quality-audit` accepts explicit gate,
   sampling and rating facts, and `quality-reconcile` derives outcome/eval
   facts, but the dispatcher/audit runners do not yet call this writer
   automatically. Until wired, rows created only by reconcile stay
   `UNKNOWN`/shadow and fail closed in reports.
3. **Legacy lanes may lack model/task_class/branch metadata**: missing fields
   are grouped as `(unknown)` and remain `UNKNOWN`/shadow rather than guessed;
   backfill from dispatcher records is a PLAN debt.
4. **`enqueue-head` is wired into the `laneq enqueue` CLI path when
   `-head-ref` is provided (runs before opening the queue DB, fail-closed for
   missing git refs / zero unique commits), but other dispatch/server entry
   points and existing scripts that omit `-head-ref` still bypass it**;
   server-side/CI enforcement and promoting the shadow rules remains debt from
   7573.
5. **Shadow expiry defaults**: rows without an explicit `gate_expires_at` are
   counted as overdue (fail-closed). This is intentional but noisy for
   historical/abandoned rows; a shadow registration must set a bounded expiry
   or explicitly exempt via audit evidence, otherwise `shadow_overdue` will
   stay elevated.
6. **Deployment/backpressure/canary state is UNKNOWN**: this branch did not
   merge `beta`/`main`, deploy or restart services; production resident state
   and canary/backpressure behavior remain UNKNOWN, not PASS.

## Full process (touched resources / what-if-missing / PLAN debts)

### Touched resources

| Resource | Action | If missing / rollback |
|---|---|---|
| `internal/bridgedb/migration_20261221124500_lane_outcomes_quality.go` | timestamp migration creating `lane_outcomes` + `lane_quality_audits` in `bridge.db` | missing migration => `schema_verify.go` fail-closed; rollback = new migration, never edit history |
| `internal/bridgedb/schema_verify.go`, `store.go`, `migration_ledger.go` | fail-closed requirements + legacyMax timestamp allocation / version 14 | missing requirements rejected at open; no silent schema mismatch |
| `internal/lanelledger/quality.go`, `quality_test.go`, `reconcile.go` | writer/reader/reconciler/weekly SQL + tests | missing table returns empty reads (fail-closed reports); reconcile records error, never invents PASS |
| `cmd/bridge/lanelledger.go` | real CLI flags/subcommands for audit/list/report/reconcile | invalid/missing lane/flag errors non-zero; no write on invalid landed evidence |
| `internal/branchcleanup/precheck_head.go` + test | enqueue-head fail-closed git precheck | missing directory/ref/git => error exit 1, zero unique => blocked exit 3 |
| `cmd/bridge/laneq.go`, `laneq_enqueue_head_test.go` | pre-DB-open enqueue-head gate + real CLI red fixture | gate runs before queue DB open; rejected enqueue leaves no DB file |
| `reports/lane-outcomes-quality-db-20261221.md` | this settlement report | — |
| `/tmp/lane-outcomes-2003/*`, `/tmp/lane-outcomes-2003/smoke/*` | isolated clone, built binary, smoke temp DB/logs only | temp-only; no production DB/queue/deploy state touched; safe to delete |

### What-if-missing / failure handling

- Missing/ambiguous host or `/work` => Gate0 would report BLOCKED and stop
  writes; not triggered here. Missing broker rewrite => would add
  GitHub→broker rewrite and verify isolated clone, or stop BLOCKED; present.
- Missing `bridge.db`/tables => schema migration/verify creates only in existing
  DB path under transaction; missing requirements or newer schema returns
  `schema_newer`/error instead of writing.
- Missing outcome/evaluation/gate/sampling evidence => derived as
  `UNKNOWN`/`fake_done`/`D`, never assumed pass; missing landed evidence is
  rejected with `ErrInvalid`.
- Missing git ref in enqueue-head => error exit 1; zero unique/equal baseline
  => blocked exit 3; both before opening/creating queue DB.
- `quality-reconcile` errors are collected per lane and reported, not hidden.

### PLAN debts (recorded for follow-up)

1. Wire `RecordQualityAudit` / `quality-audit` into dispatch completion,
   independent audit runner, and weekly report automation; feed real machine
   gate (`PASS/SHADOW/RED/UNKNOWN`) and spot-check results instead of manual
   flags. Wire `enqueue-head` into all dispatch/server entry points and
   existing smoke scripts (do not rely on optional `-head-ref` forever), then
   promote 7573 shadow registry rows to `strict` only after a green baseline.
2. Backfill model/task_class/branch/head metadata for historical lanes and
   define a bounded shadow expiry policy (explicit expiry or documented
   exemption evidence) so `shadow_overdue` is actionable, with an explicit
   shadow exit review date.
3. Reconcile the timestamp-migration compatibility slot with other in-flight
   schema branches (check `MAX(version)` before any new migration) and keep
   legacy migrations contiguous.
4. Add deployment/resident/canary/backpressure evidence after merge; current
   production state and canary behavior stay UNKNOWN. Do not merge to
   `beta`/`main` or deploy from this lane.

Marker: `LANE-OUTCOMES-QUALITY-DB-DONE`
