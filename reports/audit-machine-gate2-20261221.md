# Independent audit + machine-gate 2 codification (2026-12-21)

Branch: `fix/audit-machine-gate2-20261221`
Base / baseline: `origin/main` @ `53f7c50853d79db53b334b8c034315c16dfea26e`
Method: independent auditor (not author); read-only diff + re-run smoke;
settlement prose was not trusted. Working clone:
`/tmp/lane-audit2-1933/bridge` (isolated clone through the capability broker).

## Gate0 (before any work)

- Host: `hostname=19e0763c53ca`, not control-plane `hcss-ecs-47d5`; 12-hex
  hostname recorded only as a hint, not sandbox proof.
- `/work` exists; `/work/bridge` is a git repo; `df` sufficient (100+ GiB).
- Broker rewrites present: `insteadOf` maps `github.com`/`git@github.com:` to
  `https://code.stickland.top/v1/cred/v1/git/git/github/`; credentials only via
  broker and never printed/stored in this report/commit. `BRIDGE_CRED_*` values
  were never read into output; only key-existence checks were used.
- Isolated clone remote resolves through broker; `origin/main=53f7c508`,
  `origin/beta=402346e6`, ~177 remote heads fetched. No `beta`/`main` pushes,
  no deploy, no forbidden git flags (`--no-filter`, `--unshallow`,
  `--find-object`, bulk blob comparison) were used.

## Per-lane verdicts (7540 / 7544 / 7554 / 7563)

Verdict scale: `PASS` = reproduced + all gate criteria met; `B-` = verified
implementation with explicit registration/deploy/unknown debt; `退回` = branch
violates settlement requirements; `D` = evidence insufficient to identify or
judge the lane (UNKNOWN is never PASS).

| Ticket | Mapping evidence | Verdict | Independent evidence / reasoning |
|---|---|---|---|
| 7540 | Only hit in repo refs: `reports/bridge-canary-owner-acceptance-20261221.md` names 7540 = `fix/reconciler-owner-wiring2-20261221` @ `25067a60` (marker `RECONCILER-OWNER-WIRING2-DONE`). Not in `beta` (`git merge-base --is-ancestor 25067a60 origin/beta` rc=1). | **B-** | Diff: 4 files, +545 (`cmd/bridge/main.go` +3, `cmd/bridge/reconciler_owner.go` +281, test +92, report +169). Re-ran from clean worktree: `go test ./cmd/bridge -run TestReconcilerOwnerColdStartTickWritesRealRows -count=1` rc=0; `go build` rc=0; real binary cold-start `serve -once` rc=0 and `status` rc=0 with fresh shadow tick; SQLite counts `lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4`, DB absent precondition held. Code reuses `lanelledger.ReconcileLanes` + `dynconc.RunTick`, shadow has explicit exit policy. Deduction: no shadow registration row in `docs/lifecycle-registry.md` or the new gate registry, and deploy/systemd/compose wiring is explicitly deferred, so production resident state remains UNKNOWN. |
| 7544 | No reference to `7544` in any origin ref (reports/docs/commits grep), `/work`, or `/tmp`; no API/ticket mapping available on executor. | **D** | Cannot name branch/head/commit for the ticket. Recording `UNKNOWN`, not PASS and not silently mapped to a lookalike branch. Candidate payload audit below is reported separately and explicitly not claimed as 7544. |
| 7554 | No reference to `7554` in any origin ref, `/work`, or `/tmp`; mapping absent. | **D** | Same evidence gap as 7544. Cannot run the lane smoke against an unidentified head. |
| 7563 | No reference to `7563` in any origin ref, `/work`, or `/tmp`; mapping absent. | **D** | Same evidence gap as 7544. |

Task-ID archaeology commands used: `git log --all --oneline --grep='<id>'` for
each id (empty for 7544/7554/7563), `git grep -n '<id>' <all origin refs> --
reports docs` (only 7540 hit), plus `find`/`grep` over `/work` and `/tmp`
(no `bridge.db`, `tasks.jsonl`, `dispatches.jsonl`, or lane-inbox state on this
executor). The environment task id `7a130dc4` does not encode these numeric
ticket ids.

## Candidate payload audit (not asserted as 7544/7554/7563)

Because the four target numbers except 7540 have no traceable branch, the
recent unmerged 2026-12-21 code/config branches were independently audited so
the incident class is still covered without fabricating a mapping.

| Branch @ head | Diff | Independent smoke (module + exact command + raw rc) | Verdict |
|---|---|---|---|
| `fix/reconciler-owner-wiring2-20261221` @ `25067a60` | 4 files +545 | `go test ./cmd/bridge -run TestReconcilerOwnerColdStartTickWritesRealRows -count=1` rc=0; cold-start `bridge reconciler-owner serve -once` rc=0; `status` rc=0; DB counts verified | **B-** (mapped 7540) |
| `fix/retention-enable-dryrun-20261221` @ `eaa6eb2b` | 10 files +1029/-13 | `python3 deploy/test_disk_retention.py` rc=0 (10 tests, 37.1s); `python3 deploy/test_disk_retention_cron_install.py` rc=0 (8 tests, 3.6s); report has `## 4. 冒烟测试` with exact commands + `MAKE_TEST_*_RC=0`, `SMOKE_SCRIPT_RC=0`, `install_default_dryrun_rc=0` | **PASS** (candidate; dry-run default, zero-delete evidence) |
| `fix/unicom-canary-prep-20261221` @ `53a740e8` | 11 files +2456 | `bash -n scripts/acceptance-unicom-canary-prep-20261221.sh` rc=0; real fixture run `bash scripts/acceptance-unicom-canary-prep-20261221.sh` rc=0, `ACCEPTANCE SUMMARY pass=62 fail=0`; token sentinel never printed; report has smoke section + raw rc table | **PASS** (candidate; real child processes, honest UNKNOWN for unreachable unicom-win) |
| `fix/bridge-canary-owner-acceptance-20261221` @ `1e37ecad` | 2 files +1048 | `bash -n scripts/acceptance-bridge-canary-owner-20261221.sh` rc=0; re-ran full script in `/work` worktree -> `ACCEPT_SCRIPT_RC=2`, `SUMMARY pass=5 fail=0 unknown=9 overall=UNKNOWN` (missing production DB/inbox/spawn/delete evidence, not fake PASS; matches report) | **B-** (candidate; implementation/UNKNOWN behavior reproduced, production canary remains UNKNOWN) |
| `fix/nightly-postsubmit-20261221` @ `5bc940d5` | 1 file +459, **no report/docs** | `bash -n scripts/shadow-nightly-postsubmit-20261221.sh` rc=0; missing expected-run `--deadman-check` rc=3 (`DEADMAN MISSING`, honest classification), but `git diff --name-only` shows zero `reports/`/`docs/` files | **退回** (candidate; violates smoke-section: no settlement report/smoke section/full-process/new-issues on the branch) |
| `fix/resource-profiles-record4-20261221` @ `298aa354` | 1 report +19 | Report-only skeleton <100 changed lines, no smoke section | **退回** under `empty-settlement-lt100` (WIP skeleton; recorded as new issue, not asserted as target ticket) |
| `fix/merge-rehearsal-b-20261221` @ `68902d2c` | 1 report +29 | Report-only skeleton <100 changed lines, no smoke section | **退回** under `empty-settlement-lt100` (WIP skeleton; recorded as new issue, not asserted as target ticket) |

## Machine-gate codification (five criteria)

Implemented in `scripts/settlement-gate.py` (single source for rule IDs and
logic), registered in `docs/machine-gate-registry.md` (shadow, expiry
2026-12-28), documented in `docs/machine-gate2-20261221.md`, and callable via
`Makefile` targets `settlement-gate` / `test-settlement-gate`.

| Rule ID | Codified behavior | Red / UNKNOWN semantics |
|---|---|---|
| `enqueue-head` | `git rev-parse` base/head + `git rev-list --count base..head`; requires head != baseline and unique commits > 0 | red on equal head / 0 unique; git failure UNKNOWN rc=2 |
| `smoke-section` | changed report must have `#.. smoke|冒烟` section with module/pure-report + command and raw rc (or reference an earlier raw-rc table); pure-report lane must explicitly say pure-report/no module smoke | red if no changed report, no heading, or no command+raw-rc |
| `shadow-registration` | parse `docs/machine-gate-registry.md` table; every `RULES` id needs valid Mode/Found/Expires/Evidence/Signal, no expiry in past | red on missing/invalid/expired row |
| `single-source-lint` | registry names must exactly match the single `RULES` catalog (unique, no unknown, no missing); no parallel `docs/*gate*registry*.md`; canonical script must exist | red on duplicate/unknown/missing row or parallel registry |
| `empty-settlement-lt100` | compute changed lines from `git diff --numstat`; if no non-report/non-docs payload files and total <100 lines, red | red on thin/stub report-only settlement |

Exit semantics: `--strict` (or a strict registry row) => RED exit 1; default
shadow => `SETTLEMENT_GATE=SHADOW` exit 0 for shadow-red; environment/git
failure => UNKNOWN exit 2 (never PASS); usage/config => exit 3. The gate does
not duplicate `scripts/merge-gate.sh` build/vet or `scripts/check.sh` baseline;
`docs/machine-gate-registry.md` is the only registry for these five rules.

## 冒烟测试（模块 + 确切命令 + 原文 rc）

模块：`scripts/settlement-gate.py`（含内置 fixture 矩阵）、`Makefile` 目标、与现有 `merge-gate.sh` 的共存。

```text
$ cd /tmp/lane-audit2-1933/bridge
$ python3 scripts/settlement-gate.py --self-test
PASS enqueue-head: head!=base unique>0
PASS smoke-section: command+raw-rc and pure-report cases
PASS shadow-registration: missing row red, complete shadow registry green
PASS single-source-lint: duplicate/missing catalog rows red
PASS empty-settlement-lt100: thin (<100) red, >=100 green
PASS cli-modes: shadow rc=0 SHADOW, strict rc=1 RED
SETTLEMENT_GATE_SELFTEST=PASS
rc=0

$ make test-settlement-gate
python3 scripts/settlement-gate.py --self-test
...
SETTLEMENT_GATE_SELFTEST=PASS
rc=0

$ python3 scripts/settlement-gate.py --repo . --base origin/main --head HEAD --strict --json
{ ... "red": [], "strict_red": false ... }
SETTLEMENT_GATE=PASS
rc=0
```

Audited-lane smoke (independent re-runs, raw rc):

```text
# 7540 (mapped lane, clean worktree at 25067a60)
$ go test ./cmd/bridge -run TestReconcilerOwnerColdStartTickWritesRealRows -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  32.433s
TEST_RC=0   BUILD_RC=0
$ bridge reconciler-owner serve -once -db /tmp/lane-audit2-1933/smoke-7540/bridge.db ...
reconciler-owner shadow tick: ... lanes=1 lane_events=1 ... mode=shadow
SERVE_RC=0   STATUS_RC=0
lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4  COUNTS_RC=0

# candidate retention (independent worktree)
$ python3 deploy/test_disk_retention.py        -> Ran 10 tests OK   RET_UNIT_RC=0
$ python3 deploy/test_disk_retention_cron_install.py -> Ran 8 tests OK RET_CRON_RC=0

# candidate unicom
$ bash -n scripts/acceptance-unicom-canary-prep-20261221.sh -> BASH_N_RC=0
$ bash scripts/acceptance-unicom-canary-prep-20261221.sh -> ACCEPTANCE SUMMARY pass=62 fail=0; ACCEPT_RC=0

# candidate canary-owner-acceptance
$ bash -n scripts/acceptance-bridge-canary-owner-20261221.sh -> BASH_N_RC=0
$ bash scripts/acceptance-bridge-canary-owner-20261221.sh -> overall=UNKNOWN; ACCEPT_SCRIPT_RC=2

# candidate nightly
$ bash -n scripts/shadow-nightly-postsubmit-20261221.sh -> BASH_N_RC=0
$ ... --deadman-check (missing expected-run) -> DEADMAN MISSING; DEADMAN_RC=3
```

## New issues (reported via lane_notify)

1. **Ticket-to-branch mapping is not a queryable single source of truth**:
   `7544`, `7554`, `7563` have zero repo/ref/filesystem footprint while
   `7540` appears only inside another lane's report. Dispatcher should record
   the numeric ticket id in branch metadata or settlement evidence so audits do
   not have to guess; otherwise these lanes must stay `D`/UNKNOWN.
2. **`fix/nightly-postsubmit-20261221` has no settlement report/docs at all**
   (only a 459-line shell script). It would be blocked by `smoke-section`; the
   script's missing-prerequisite rc=3 behavior is honest, but a branch without
   a report cannot be merged as a lane settlement.
3. **Two WIP branches are thin report-only skeletons**:
   `fix/resource-profiles-record4-20261221` (+19) and
   `fix/merge-rehearsal-b-20261221` (+29) fail `empty-settlement-lt100`.
   If they are checkpoints, final settlement must expand the report past the
   100-line floor and include smoke + full-process sections.
4. **7540 has no shadow registration row and no deploy hookup**:
   `reconciler-owner serve` is proven on a cold-start DB, but resident
   compose/systemd/entrypoint wiring and `BRIDGE_DB_*` production config remain
   unset; current production state is UNKNOWN. Also the existing unmerged
   `fix/check-sh-entry-20261221` (`scripts/check.sh`) is not on `main`/`beta`,
   so gate surfaces remain fragmented across branches.
5. **Unmerged payloads are vulnerable to the pool-collapse/re-dispatch class**:
   all audited branches are unmerged relative to `beta`/`main`; without the
   enqueue head/unique check and settlement gate wired into dispatch, tickets
   can be re-dispatched from stale baselines.

## Full process (touched resources / what-if-missing / PLAN debts)

### Touched resources

| Resource | Action | Rollback / boundary |
|---|---|---|
| `scripts/settlement-gate.py` | new executable gate + self-test | remove file; no external state |
| `docs/machine-gate-registry.md` | new shadow registry (5 rows, expires 2026-12-28) | remove file; no production effect |
| `docs/machine-gate2-20261221.md` | new design/usage doc | remove file |
| `Makefile` | add `settlement-gate` / `test-settlement-gate` targets | revert hunk |
| `reports/audit-machine-gate2-20261221.md` | this audit report | remove file |
| `/tmp/lane-audit2-1933/*`, `/work/lane-audit2-1933/wt-canaryacc` | isolated clone/worktrees/smoke temp DBs/logs only; no production DB/queue/deploy state touched | delete temp dirs after audit; no repo history rewrite |

### What if missing / failure behavior

- Missing registry file -> `shadow-registration` and `single-source-lint` red;
  never silently PASS.
- Missing git ref/base/merge-base -> UNKNOWN exit 2; never treated as clean.
- Missing changed report -> `smoke-section` red; nightly candidate is the live
  example.
- Report-only branch under 100 lines/no payload -> `empty-settlement-lt100`
  red; thin WIP skeletons are the live examples.
- Missing production DB/inbox/spawn evidence -> acceptance scripts return
  UNKNOWN (rc=2/3), explicitly recorded rather than collapsed to PASS.

### PLAN debts

1. Wire `enqueue-head` into the dispatch/enqueue path (and record numeric task
   id in branch/lane metadata) before the shadow review date 2026-12-28; then
   promote registry rows to `strict` only with a green baseline.
2. Wire settlement report/smoke/empty checks into merge-lane/CNB precheck in
   coordination with `scripts/check.sh` and `scripts/merge-gate.sh` owners,
   without duplicating build/vet or check baselines.
3. Add deploy/resident unit wiring and production DB/env evidence for 7540's
   `reconciler-owner`; keep shadow exit explicit until that rollout is proven.
4. Resolve the 7544/7554/7563 ticket-to-branch mapping in dispatcher records and
   re-audit those exact heads when identified; current verdicts stay `D`.
5. Ensure WIP skeleton branches expand report + smoke + full-process sections
   before merge; keep checkpoints clearly marked and never merge a stub.

Marker: `AUDIT-MACHINE-GATE2-DONE`
