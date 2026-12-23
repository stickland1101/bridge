# Task tracking S1: shadow-diff slice (r2, one facet)

Date: 2026-12-23
Branch: `fix/task-tracking-s1-shadow-diff-r2-0803-20261223`
Marker: `TASK-TRACKING-S1-SHADOW-DIFF-R2-0803-DONE`
Status: **已结算待合 (settled, pending merge)**. Only this fix branch was
pushed; no merge, no deploy, no branch deletion.

## 0. Gate0 / isolated environment

| Check | Evidence | Result |
| --- | --- | --- |
| lease host | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`, `BRIDGE_CRED_LANE=bdfc9030`, `BRIDGE_TASK_ID=BRIDGE_TRACE_ID=bdfc9030`; hostname `ca56b1c46ba0` is only an extra signal, not used as sole sandbox proof | PASS |
| `/work/bridge` is a git repo | `git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge`; `main@493e724` | PASS |
| broker rewrite | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `insteadOf` covers `https://github.com/`, `git@github.com:`, cnb | PASS |
| disk | `df -h /work` -> `overlay 108G ... 106G ... 2%` (>= 20G) | PASS |
| isolated checkout | fresh `git clone --no-hardlinks /work/bridge /work/bridge-tts1diff0803`; session temp `/tmp/tts1diff0803`; the shared `/work/bridge` working tree was not used for changes | PASS |
| forbidden git modes | no `--no-filter`, `--unshallow`, `--find-object`; no anonymous github.com access; broker credential never written to a log/report | PASS |

## 1. Attribution of the predecessor tasks (先核归因/防双修)

| Task | What was checked | Attribution |
| --- | --- | --- |
| 8185 `s1-shadow-diff` | no matching branch on `origin`; no task record or transcript is accessible in this environment (`tasks.jsonl` absent, only unrelated lane sessions present) | **UNKNOWN** -- cancelled without marker, no work reused, not inferred |
| 8093 `s1-schema-shadow` | `git ls-remote` head = `0509916b0ebd1a8986ec10a4097fd38d43e28ee8`; report marker `TASK-TRACKING-S1-SCHEMA-SHADOW-DONE` present | settled, left untouched |
| 8063 `state-machine` | `git ls-remote` head = `f67929ad34bf1ee3a6ea8dfead8d11e09ddfc694`; report marker `TASK-TRACKING-STATE-MACHINE-DONE` present | settled, left untouched |

The transcription tail for 8185 is not available, so its work is explicitly
UNKNOWN; nothing from it was assumed or re-used. The two settled branches were
read for cross-check only and were not modified.

## 2. The one slice

`scripts/acceptance/task-tracking-s1-shadow-diff-20261223/` (fail-first):

1. `s1.shadow.plan_projection` -- `task_plan_export` projects every authority
   row exactly once with `state`/`attempts`/`epoch`; it is the PLAN export
   source.
2. `s1.shadow.diff_criteria` -- the shadow diff compares exactly the PLAN
   lifecycle fields `state`, `attempts`, `epoch`, and its authority side reads
   the PLAN projection (no parallel recomputation, no narrower subset).
3. `s1.shadow.real_or_unknown` -- every latest observation is a real `tasks`
   row or an explicit `UNKNOWN` row with a declared reason; no inner-join
   drops, no non-UNKNOWN row without a real task, every `MATCH` agrees.
4. `s1.shadow.exit_declared` -- `task_shadow_exit` is blocked by `DIFF`,
   `UNKNOWN` or `STALE` and opens only when all are zero.
5. `s1.shadow.no_dual_write` -- plan/diff/exit are views; no trigger writes
   between `tasks` and `task_observations`.
6. `s1.shadow.plan_export_real` (`--plan`) -- every real PLAN line maps to a
   real row with matching state/epoch/checkbox and no secret.

Shadow exit is written down in the README and encoded in the exit view:
diff=0, unknown=0, stale=0, no dual write. An absent shadow surface is
reported as `UNKNOWN`, never as a zero diff.

## 3. Fail-first self-test (raw)

```text
$ ./scripts/acceptance/task-tracking-s1-shadow-diff-20261223/run.sh --self-test
== phase 1: current shape (fail-first expected)
FAIL s1.shadow.plan_projection: UNKNOWN: task_plan_export view missing
FAIL s1.shadow.diff_criteria: UNKNOWN: task_shadow_diff view missing
FAIL s1.shadow.real_or_unknown: UNKNOWN: task_shadow_diff view missing
FAIL s1.shadow.exit_declared: UNKNOWN: task_shadow_exit view missing (shadow has no exit)
FAIL s1.shadow.no_dual_write: UNKNOWN: task_observations table missing
SKIP s1.shadow.plan_export_real: no --plan file (UNKNOWN, not inferred)
SUMMARY[current] pass=0 fail=5 skip=1 overall=FAIL
== phase 2: shadow target fixture (green expected)
PASS s1.shadow.plan_projection: ...
PASS s1.shadow.diff_criteria: ...
PASS s1.shadow.real_or_unknown: ...
PASS s1.shadow.exit_declared: ...
PASS s1.shadow.no_dual_write: ...
PASS s1.shadow.plan_export_real: 4 PLAN line(s) map to real rows with matching state/epoch, no secrets
SUMMARY[target] pass=6 fail=0 skip=0 overall=PASS
SELF-TEST current_fail=5 target_fail=0 RESULT=PASS
rc=0
```

## 4. Smoke (real CLI, exact commands, raw rc)

Workdir `/tmp/tts1diff0803`. Tokens are redacted; no credential appears here.

### 4.1 Current main binary and a real migrated DB

```text
$ go build -o /tmp/tts1diff0803/bridge-main ./cmd/bridge        # rc=0
$ /tmp/tts1diff0803/bridge-main db migrate -db /tmp/tts1diff0803/main.db -json
{"health":{"status":"ok","schema_version":18,"binary_schema_version":18,...},"ok":true}   # rc=0
$ ./scripts/acceptance/task-tracking-s1-shadow-diff-20261223/run.sh --db /tmp/tts1diff0803/main.db
FAIL ... UNKNOWN: task_plan_export view missing
FAIL ... UNKNOWN: task_shadow_diff view missing
FAIL ... UNKNOWN: task_shadow_diff view missing
FAIL ... UNKNOWN: task_shadow_exit view missing (shadow has no exit)
FAIL ... UNKNOWN: task_observations table missing
SKIP s1.shadow.plan_export_real: no --plan file (UNKNOWN, not inferred)
SUMMARY[db] pass=0 fail=5 skip=1 overall=FAIL                    # rc=1
```

### 4.2 Settled state-machine branch, real CLI rows and real PLAN export

Built from `f67929a` in a detached temporary worktree (read-only cross-check;
the branch was not modified):

```text
$ git worktree add -q --detach /tmp/tts1diff0803/sm f67929a
$ go build -o /tmp/tts1diff0803/bridge-sm ./cmd/bridge          # rc=0
$ ./bridge-sm db migrate -db sm.db -json                        # rc=0; schema 19 binary 19 ok=true
$ ./bridge-sm tasks db create shadow-a -title "shadow a" -db sm.db   # rc=0
$ ./bridge-sm tasks db create shadow-b -title "shadow b" -db sm.db   # rc=0
$ ./bridge-sm tasks db claim shadow-a -owner lane0803 -ttl 30m -db sm.db   # rc=0 (token redacted)
$ ./bridge-sm tasks db plan -db sm.db -out plan.md              # rc=0
$ cat plan.md
- [ ] shadow a — state=claimed task_id=shadow-a epoch=1 owner=lane0803
- [ ] shadow b — state=queued task_id=shadow-b epoch=0
$ ./bridge-sm tasks db reconcile -db sm.db
ok=true tasks=2 events=3 active_claims=1 expired=0 sla_overdue=0 running_without_claim=0 missing_events=0 state_mismatches=0 orphan_events=0 missing_lane_tasks=0 lane_mismatches=0 invalid_states=0 errors=0   # rc=0
$ ./scripts/acceptance/task-tracking-s1-shadow-diff-20261223/run.sh --db /tmp/tts1diff0803/sm.db --plan /tmp/tts1diff0803/plan.md
FAIL ... UNKNOWN: task_plan_export view missing
FAIL ... UNKNOWN: task_shadow_diff view missing
FAIL ... UNKNOWN: task_shadow_diff view missing
FAIL ... UNKNOWN: task_shadow_exit view missing (shadow has no exit)
FAIL ... UNKNOWN: task_observations table missing
PASS s1.shadow.plan_export_real: 2 PLAN line(s) map to real rows with matching state/epoch, no secrets
SUMMARY[db] pass=1 fail=5 skip=0 overall=FAIL                     # rc=1
```

### 4.3 Target shape and a negative PLAN control

```text
$ ./run.sh --db /tmp/tts1diff0803/target.db --plan .../fixtures/target_plan.md
SUMMARY[db] pass=6 fail=0 skip=0 overall=PASS                     # rc=0
$ ./run.sh --db /tmp/tts1diff0803/sm.db --plan /tmp/tts1diff0803/badplan.md
FAIL s1.shadow.plan_export_real: PLAN line for ghost is not a real task row (UNKNOWN task)   # rc=1
```

The negative control proves the PLAN cross-check is not vacuous. No Go
production code was changed by this lane, so there is no modified Go module to
unit-test; the acceptance script and the real CLI paths above are the smoke.

## 5. Registration surface

| Surface | This lane |
| --- | --- |
| registry | 无 -- no lifecycle row, service or flag registration; script + report only |
| env | 无 -- no runtime switch; modes are CLI flags (`--db`, `--plan`, `--self-test`) |
| dual-write | 无 -- and `s1.shadow.no_dual_write` asserts no authority/observation cross-write |
| conflict surface | `tasks` authority vs `task_observations`; PLAN export vs diff criteria; explicit `UNKNOWN` vs inner-join drop; exit gate vs diff |
| schema | 无 production DDL -- the target shape exists only in `fixtures/shadow_target.sql` |

## 6. New problems

1. **8185 transcription tail is unavailable (UNKNOWN).** No branch, task record
   or transcript is accessible; the cancelled task has no marker. Impact: its
   work cannot be attributed or re-used. Suggestion: the task system should
   retain the transcript/task row for cancelled work, or state UNKNOWN
   explicitly (done here).
2. **The settled 8093 target fixture drops orphan observations.** In
   `unified_target.sql` the diff iterates `FROM tasks t` with correlated
   subqueries; an observation whose `task_id` has no authority row is invisible,
   so a non-zero shadow can look like diff=0. Impact: cutover could be allowed
   while executor-only work is unreconciled. Suggestion: union the observation
   side and label it `UNKNOWN`/`orphan_observation` (this lane's target fixture
   does exactly that). The 8093 branch was not modified.
3. **The settled state-machine branch has no observation ledger or shadow
   exit.** `materializeTasks` calls `RecordTaskObservation`, which writes
   directly into `tasks`/`task_events`; there is no separate observation to
   diff against, and `ReconcileTasks` checks only authority internals. Impact:
   the shadow diff cannot be computed and the owner is a direct authority
   writer. Suggestion: add the observation ledger + exit gate before cutover,
   or declare this projection an intentional one-way authority writer and
   document its exit. The `f67929a` branch was not modified.
4. **PLAN export omits `attempts`.** `ExportTaskPlan` emits state/epoch/owner/
   SLA/demoted but not attempts, while the shadow diff criterion includes
   attempts. Impact: the PLAN alone cannot witness attempts agreement.
   Suggestion: export attempts (or explicitly remove it from the diff
   criteria with a written rationale).
5. **Observations have no append-only guard in the target contract.**
   `task_observations` can be deleted/truncated, so past shadow decisions are
   not auditable. Suggestion: make the observation ledger append-only, or
   retain decision receipts before allowing the exit test to mutate it.

## 7. Self-check

- Only `fix/task-tracking-s1-shadow-diff-r2-0803-20261223` was pushed.
- Remote head verified with `git ls-remote origin
  refs/heads/fix/task-tracking-s1-shadow-diff-r2-0803-20261223`.
- No merge to `main`/`beta`, no branch deletion, no deploy, no production
  config or DDL change.
- This settlement is pending merge; completion requires the merge lane.

TASK-TRACKING-S1-SHADOW-DIFF-R2-0803-DONE
