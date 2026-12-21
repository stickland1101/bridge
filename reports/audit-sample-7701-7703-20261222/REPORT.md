# Independent Audit Report — samples 7701 / 7702 / 7698 / 7703

- Audit lane branch: `fix/audit-sample-7701-7703-20261222` (report only)
- Marker: `AUDIT-SAMPLE-7701-7703-DONE`
- Audit date: 2026-12-21/22 UTC
- Repo: `bridge`; cross-repo targets: `colab-lab` (7698), `newapi` (7703)
- Scope: Gate0, remote head/unique-commit verification, source/diff review, independent reruns, DONE/debt verification, shadow/debt registration.
- Write scope: this audit branch only. No beta/main push, no deploy, no credential values in logs/reports/commits.

## 1. Verdict summary

| Route | Target | Verdict | Basis |
|---|---|---|---|
| **7701** merge batch0 | beta `9ac21124`; report branch `c1abaee1` (5 unique over `47def9e9`) | **PASS** | 7688+7693 merged into beta; tree builds/vets; credbroker 7/7 + deploy_agent 19/19 + spec check + CLI deploy smoke all green. Report-branch WIP churn and deploy debts recorded below. |
| **7702** queue-bindings realrows | `8562fc3c` (2 unique over main `2fc3e39c`) | **PASS** | Real-binary cold-start fixture produces real `lane_queue`/`lane_bindings` rows; restart idempotent; race/entrypoint/laneq/deploy smokes and pytest/go tests all green. |
| **7698** colab-lab colab-merge-thin3b | beta `d6f88f8` | **UNKNOWN** | Broker 403 on `ls-remote`; local repo lacks `d6f88f8`; cannot verify head/unique/report/diff/smoke. `UNKNOWN` is never `PASS`. |
| **7703** newapi newapi-upstream-gap | `c5c4073` | **UNKNOWN** | Broker 403 on `ls-remote`; local repo lacks `c5c4073`; cannot verify head/unique/report/diff/smoke. `UNKNOWN` is never `PASS`. |

- **False DONE check:** none found. Both DONE-marked lanes disclose their major caveats/debts in their reports (7701: systemd unit missing, `PIPELINE_ENABLED` prod unverified, Docker shimmed; 7702: no deploy/prod canary, `legacy_mirror`/fallback lease/`laneq` compatibility debts).
- **Counts:** PASS 2; B- 0; 退回 0; D 0; UNKNOWN 2.

## 2. Gate0 (PASS)

Raw: `evidence/gate0.txt`.

- hostname `cf3a990c1785` != control-plane `hcss-ecs-47d5`; `/work` exists; `/work/bridge` is a git repo.
- Origin rewrites via `insteadOf` to `https://code.stickland.top/v1/cred/v1/git/git/github/...`; `credential.helper=!cred-git-helper`.
- `df /work`: 107G available (2% used).
- Audit work confined to audit branch, `/tmp` worktrees/fixtures, evidence under this report dir.
- Note: `/work/bridge/.pi/mcp.json` is an untracked local file and was never added/copied/committed.

## 3. 7701 — bridge merge batch0 (`merge-pipeline-batch0`)

### 3.1 Machine gate

- Expected beta `9ac2112455ae60b1da8d15db8310f7d35cc045ec`; baseline old beta `47def9e9c0c848ca440365cfcbebc3263e521db4`; main `2fc3e39c` untouched at audit start.
- Report branch `fix/merge-pipeline-batch0-20261222@c1abaee10a38da9ba8dd9b586e7ac2b419876bbd`:
  - `git rev-list --count 47def9e9..c1abaee1` = **5** unique commits: `31412494`, `1999c676`, `4d1137c9`, `921002be`, `c1abaee1`.
  - `git diff --stat 47def9e9 c1abaee1` = only `reports/merge-pipeline-batch0-20261222.md` (+111).
  - Marker `MERGE-PIPELINE-BATCH0-DONE` present at report lines 8 and 111.
- Beta merge content: `git diff --stat 47def9e9 9ac21124` = 8 files, +5713/-1:
  - `deploy/deploy_agent.py`, `deploy/docker/containers.spec.json`, `deploy/generate_container_spec.py`, `deploy/test_deploy_agent.py`
  - `internal/credbroker/delete_merged.go`, `internal/credbroker/delete_merged_test.go`, modified `internal/credbroker/server.go`
  - `reports/pipeline-batch0-delete-merged-20261222.md`
- Merge commits: `d7e90a7b` (7688 delete-merged, parents `47def9e9` + `0776e34a`), `9ac21124` (7693 deploy-agent, parents `d7e90a7b` + `a3d54c43`). Both merged cleanly.
- Source branch deletion confirmed: `git ls-remote origin 'refs/heads/fix/pipeline-batch0*'` is empty (rc 0).
- **Pure-report note:** report branch is not a code carrier; merged code lives on beta `9ac21124` (it does not contain merge commits `d7e90a7b`/`9ac21124` as ancestors). Tree diff between report branch and beta is the 7 merged code/spec/test files + 2 reports (beta's delete-merged report added, merge report absent on beta). `git merge-tree --write-tree c1abaee1 9ac21124` clean (`1135a75e...`).
- **Remote drift observed during audit:** `origin/beta` advanced `9ac21124 -> 176a35c2306f5471f85a649a5bd854db14a2e241` by another lane merging 7702. `9ac21124` is an ancestor of `176a35c2` (`merge-base --is-ancestor` rc 0); no audit action on betamain.

### 3.2 Source review (real issues checked)

- `delete_merged.go`: admin-only unix-socket route `POST /v1/delete-merged`; repo whitelist `stickland1101/bridge -> git/github`; trusted loopback/admin caller; `BRIDGE_CRED_DELETE_MERGED` fail-closed switch; auto mode always denied (no trains table); manual mode requires repo + ref/branch + non-zero `expected_head`; live `ls-remote` + ancestry proof to main/beta before mutation; audit row written before delete; exact one-ref non-force delete; post-delete absence verification; transient upstream failure backoff.
- `deploy_agent.py`: reuses `advisory_locks`/`idempotency_keys`/`receipts`; single-writer lock `bridge-deploy-agent`; idem scopes `deploy_agent`/`deploy_ready`; `PIPELINE_ENABLED=0` disables auto-claim; pre-deploy gates disk/mem/cred/drain; tri-state layer-1 (PASS/FAIL/UNKNOWN, UNKNOWN never rolls back); single canary rollback + barred SHA; escape hatch audited; subcommands version/status/trigger/request/drain/undrain/restore-db.
- `deploy/docker/entrypoint-reconciler-owner.sh`: `BRIDGE_RECONCILER_ENABLED` default 1, invalid value dies.

### 3.3 Independent reruns (all on beta tree `9ac21124` unless noted)

Raw logs: `evidence/7701-*.log`, `evidence/rerun-summary.txt`, `evidence/branch-verification.txt`, `evidence/systemd-wiring.txt`.

| Command | rc / result |
|---|---|
| `cd /tmp/audit-7701-wt && go build ./...` | **0** |
| `go vet ./...` | **0** |
| `go test ./internal/credbroker -run TestDeleteMerged -count=1 -v` | **0**; 7/7 PASS; `ok internal/credbroker 9.101s` |
| `python3 -m unittest -v deploy.test_deploy_agent` | **0**; 19 tests OK |
| `python3 deploy/generate_container_spec.py --check` | **0**; `container spec up to date: 13 services` |
| Deploy-agent CLI smoke (version/drain/trigger refused/escape trigger/undrain/request/serve hold) | **0** for all PASS/hold steps; refused trigger **1** with real gate reasons; escape trigger status `PASS`, layer1 `PASS`, create `["a2a-server"]`, receipt=1; `PIPELINE_ENABLED=0 serve --once` held request `DEPLOY_READY` with `auto_claim=False` |

Independent CLI smoke notes:
- `docker` binary is absent in this audit environment (`docker version` rc 127), so CLI smoke used a throwaway `/tmp/audit-7701-smoke4/shim-docker` shim (outside repo). The real Python CLI, SQLite schema/state/lock/idempotency, ACP sync subprocess with backup/manifest, and layer-1 logic ran for real; **real Docker engine smoke remains a debt** (the lane's own report also disclosed this).
- Refusal check produced both expected real reasons: missing cred window `UNKNOWN` and active drain. Escape hatch bypassed and audited; no false PASS on missing credential window.

### 3.4 Findings / debt verification (7701)

- Verified absent in merged tree: `deploy/systemd/bridge-deploy-agent.service` does **not** exist in `9ac21124`; `rg`/`git grep` finds deploy-agent/PIPELINE_ENABLED references only in `deploy/deploy_agent.py` (and tests), so systemd unit + prod `PIPELINE_ENABLED` config + real Docker smoke are correctly registered debts. The lane report already lists all three.
- History debt: report branch contains disposable WIP/probe commits (`31412494` 2367 files / 538115 deletions, restored by `921002be` 538121 insertions; `1999c676`/`4d1137c9` 1-line report probes). Net tree clean; not merged to beta; noted as ledger noise.
- False DONE assessment: **PASS with registered debts**, not D. No undeclared gap found in the merged beta content.

## 4. 7702 — bridge queue-bindings realrows

### 4.1 Machine gate

- Branch `fix/queue-bindings-realrows-20261222@8562fc3c6704e8993d36f97e82ac0f8c4c0e5b0a` based on main `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`.
- Unique commits over base = **2**: `7d6fe700` (failing cold-start fixture) + `8562fc3c` (implementation, 9 files + report/script = +923/-4).
- Marker `QUEUE-BINDINGS-REALROWS-DONE` present at report lines 5 and 236.
- Observed during audit: another lane merged `8562fc3c` to beta as `176a35c2`; diff `9ac21124..176a35c2` = 10 files, +1043/-4, exactly this lane's files + report/merge additions.

### 4.2 Source review / root cause confirmed

- Root-cause chain verified in source: `ReconcileLanes` only mirrored existing rows; `EnqueueLane`/`mailbox.BindLane` had no production callers; prior race smoke pre-seeded `lane_queue`/`lane_bindings`, masking the missing writer.
- New `internal/lanelledger/materialize.go` reads legacy queue/dispatch ledger/lane snapshot, mirrors to `bridgedb.UpsertLaneTicket` (`legacy_mirror` authority), and writes per-lane `BindLane`/`LookupBinding` with stable fallback lease `reconciler-owner:<lane>`. `UpsertLaneTicket` SQL `ON CONFLICT` authority guard prevents clobbering native rows.
- Owner default-on materialization (`-materialize-queue-bindings` / `BRIDGE_OWNER_MATERIALIZE`, escape `=0` or flag false); `ReconcileOptions.MaterializeQueueBindings` opt-in; entrypoint comment updated; race smoke seed changed to `INSERT OR REPLACE` (test fixture only).

### 4.3 Independent reruns (real binary + real cold-start DB)

Raw logs: `evidence/7702-*.log`, `evidence/rerun-summary.txt`.

| Command | rc / result |
|---|---|
| `CGO_ENABLED=0 go build -o /tmp/audit-7702-bridge ./cmd/bridge` | **0** |
| `BRIDGE_BIN=/tmp/audit-7702-bridge bash scripts/queue-bindings-realrows-coldstart-smoke.sh` | **0**; `RESULT=PASS queue_bindings_realrows_coldstart`; absent DB -> round1 counts lanes=1 lane_events=1 dynconc_ticks=1 lane_queue=1 lane_bindings=1; round2 restart idempotent counts same, `lane_bindings` lease_epoch remains 1 |
| `python3 -m pytest -q deploy/test_reconciler_owner_deploy.py` | **0**; 11 passed + 5 subtests |
| `go test ./internal/lanelledger ./internal/mailbox ./internal/bridgedb ./internal/lanequeue -count=1` | **0** |
| `BRIDGE_BIN=/tmp/audit-7702-bridge bash scripts/owner-entrypoint-race-a-smoke.sh` | **0**; `SMOKE_PASS`; second owner single-writer lock refused rc 1; `restart_idempotent=PASS`; disabled once rc 0 |
| `BRIDGE_BIN=/tmp/audit-7702-bridge bash scripts/laneq-deploy-owner-smoke.sh` | **0**; `SMOKE_OK` |

The entrypoint deployment form was actually started on an absent DB and a second round, proving real row creation and restart idempotency (not just unit mocks).

### 4.4 Findings / debts (7702)

- Disclosed test-harness conflict: race smoke assumed empty tables before seeding; fixed in-branch via `INSERT OR REPLACE` (test fixture only), reverified.
- Registered debts carried to PLAN: (1) materializer uses `legacy_mirror` via `UpsertLaneTicket`, later cutover to native `EnqueueLane`; (2) fallback lease is owner-derived `reconciler-owner:<lane>` rather than real dispatcher lease/session; (3) no deploy/production canary performed — prod canary **UNKNOWN**; (4) `laneq` still legacy SQLite + shadow mirror, compatibility bridge removable only after native writes verified.
- False DONE assessment: **PASS with registered debts**, not D.

## 5. Cross-repo 7698 (colab-lab) and 7703 (newapi)

Raw: `evidence/cross-repo-403.txt`.

| Route | Command | Result |
|---|---|---|
| 7698 | `git -C /work/colab-lab ls-remote origin` | rc **128**, stdout empty, `stderr: ...403`; local HEAD `9af8612`; `cat-file -e d6f88f8^{commit}` rc 128 |
| 7703 | `git -C /work/newapi ls-remote origin` | rc **128**, stdout empty, `stderr: ...403`; local HEAD `c0b357a`; `cat-file -e c5c4073^{commit}` rc 128 |

No remote head verification, unique-commit count, report/diff review, or smoke possible. Both verdicts are **UNKNOWN, not PASS**. Broker access for these repos needs separate capability/provisioning; not bypassed.

## 6. All-phases: touched resources / absent behavior / debts into PLAN

| Resource | Phase / audit action | What if nonexistent / missing | Debt -> PLAN |
|---|---|---|---|
| Audit branch `fix/audit-sample-7701-7703-20261222` + `reports/audit-sample-7701-7703-20261222/*` | Report/evidence/checkpoints pushed to audit branch only | Missing branch => audit settlement lost; branch recreated from main and report reapplied | None; keep broker HTTP 400 workaround documented |
| `/tmp/audit-7701-wt`, `/tmp/audit-7701-rep`, `/tmp/audit-7702-wt`, `/tmp/audit-7702-red`, `/tmp/audit-7702-bridge` | Local worktrees + built binary for independent reruns | Missing => re-clone/fetch refs and rebuild; all refs already on remote | None (temp artifacts outside repo) |
| `/tmp/audit-7701-smoke4/*`, `/tmp/audit-7701-smoke*` | Fake-docker CLI smoke DB/state/cache/shim | Missing => recreate throwaway DB/state/cache/shim; no production dependency | Real Docker smoke debt (7701) |
| `deploy/systemd/bridge-deploy-agent.service` | Expected deploy wiring; verified **absent** in `9ac21124` | Absent => deploy agent cannot be installed as a service from repo | Add/wire systemd user unit before deploy |
| `PIPELINE_ENABLED` production config | Expected deploy gate/escape config; not provisioned/verified on host | Unset => auto-claim safe-off behavior; prod intent unverified | Provision/verify prod value and service env |
| Real Docker engine | Audit host has no `docker` (`rc 127`) | Missing => cannot run image pull/extract/container/port canary for real | Run real Docker smoke at keeper canary |
| `7702` owner materializer (`materialize.go`, owner flags, tests, smokes) | Real cold-start and deploy-form entrypoint started and re-run | Legacy/dispatch sources missing degrade to 0/UNKNOWN; missing bridge DB is created/migrated | (1) cutover legacy_mirror -> native EnqueueLane; (2) use real dispatcher lease/session; (3) prod canary verifies; (4) remove laneq compatibility bridge after native writes verified |
| 7698/7703 repos | Cross-repo checks could not run | Broker 403 / absent local commit means no verification | Provision/request repo capability; keep verdict UNKNOWN until rerun |

## 7. New-issue section

1. **Broker rejects git's empty receive-pack auth probe with HTTP 400.** Reported by 7701 merge lane and independently noted in evidence: git sends a 4-byte `0000` probe POST to `git-receive-pack`; broker relay returns HTTP 400 (`CodeBadRequest` for empty command list). Workaround used: `git -c http.postBuffer=268435456 push ...` (single self-contained POST). Broker-side fix recommended (handle/ignore empty command-list POST).
2. **7701 report branch history noise / pure-report divergence.** Report branch carries 5 unique commits over `47def9e9`, including disposable WIP/probe churn (`31412494` 2367 files / 538115 deletions restored by `921002be`; `1999c676`, `4d1137c9` report probes). Net tree is old beta + merge report only; merged code is on beta `9ac21124`. This is report-only overhead/noise, not a code regression.
3. **7702 landed on beta during audit.** `origin/beta` advanced `9ac21124 -> 176a35c2` (merge of 7702) while this audit was running. Original 7701 target `9ac21124` remains an ancestor; recorded for lineage clarity, not a fault of 7701/7702.
4. **Cross-repo broker 403 for colab-lab/newapi.** Both `ls-remote` calls return 403; recorded raw, no anonymous bypass attempted, verdicts stay UNKNOWN.

## 8. Evidence index

- `evidence/gate0.txt` — Gate0 raw
- `evidence/rerun-summary.txt` — all independent commands/rc summary
- `evidence/7701-build.log`, `7701-vet.log`, `7701-credtest.log`, `7701-unittest.log`
- `evidence/7702-coldstart.log`, `7702-pytest.log`, `7702-gotest.log`, `7702-race.log`, `7702-laneq.log`
- `evidence/branch-verification.txt` — 7701/7702 ancestry/tree/diff checks
- `evidence/systemd-wiring.txt` — systemd/docker absence checks
- `evidence/cross-repo-403.txt` — raw 403 + local object checks

AUDIT-SAMPLE-7701-7703-DONE
