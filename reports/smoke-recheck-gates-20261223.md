# Smoke recheck gates (2026-12-23)

- Lane / branch: `fix/smoke-recheck-gates-20261223`
- Marker: `SMOKE-RECHECK-GATES-DONE`
- Base: `origin/main` = `12e812104f1e00832acfe241538cec5ff22c8363`
- Isolated checkout: `/work/bridge-smokerecheck-eae86dbb` (unique suffix; no shared checkout)
- Session temp dir: `/tmp/smokerecheck-eae86dbb`
- Scope: recheck the smoke sections of the three branches identified by the
  infrastructure commits `8087@adadf3f / 8088@d17d28b / 8078@62013b6`, rerun the
  module smoke where the report tail was not self-evident, and give a per-branch
  PASS/退回 verdict. **No audited branch code was modified**; each branch was
  checked out detached in its own worktree and all three worktrees were clean
  after the runs.

## Gate0 (positive evidence)

| Check | Evidence | Result |
|---|---|---|
| `/work` present, `/work/bridge` is a git repo | `git rev-parse --is-inside-work-tree` = `true` | PASS |
| Remote goes through broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| `insteadOf` rewrite present | `git config --get-regexp insteadOf` = 4 entries (GitHub HTTPS/SSH, CNB HTTPS/SSH) | PASS |
| Disk | `df -h /work` = 108G total, 106G available (103.85 GiB free seen by the gate) | PASS (>=20G) |
| Lease env | `BRIDGE_CRED_LEASE` present (value not printed) | PASS |

Hostname was `6e0505822068` (12 hex chars); per the task rule this is **not**
used as proof of a sandbox. The positive evidence is the lease env plus the
broker-rewritten remote and the isolated workspace above. Credentials were
never printed; clone/fetch went through the broker URL.

## Recheck subjects and verdicts

| # | Branch | Head | Prior smoke section | Recheck | Verdict |
|---|---|---|---|---|---|
| 1 | `fix/cred-single-window-e2e-gate-20261223` | `adadf3fdb5f21bb4ee9c01eaacbc485e26727cb8` | Full raw gate lines present, ending `GATE_RESULT FAIL` / `GATE_RC=1` | Reran the gate: same stages, same `FAIL`, exit `rc=1` | **PASS** (fail-first gate deliverable; not a feature PASS) |
| 2 | `fix/cred-secrets-db-merge-gate-20261223` | `d17d28b47b2b79674b902c166f28820e88633f6f` | Real-process gate, Go backtest gate and package tests, all `rc=0` | Reran the real-process gate (`rc=0`) and the targeted backtest (`rc=0`); ancestry claims rechecked (`rc=0`) | **PASS** |
| 3 | `fix/instabox-executor-shadow-20261223` | `62013b6cee055d5f097e91aa616e697daf91a0b2` | Table of commands/rcs, no raw output tail | Reran `--local-only` acceptance (`rc=0`), fail-closed acceptance (`rc=2`), registry validator (`rc=0`), and the onboard dry-run JSON directly | **PASS** (checkpoint scope; real-lane canary remains UNKNOWN) |

No branch was退回 on smoke-section evidence. Branch 1 intentionally ships a
failing gate plus a gap list instead of the manifest-window implementation;
branch 3 intentionally ships a checkpoint/spec with the real InstaBox canary
blocked on an external account/network path. Neither claims a canary PASS.

## Smoke section (module / exact command / raw result, redacted)

All runs used `TMPDIR=/tmp/smokerecheck-eae86dbb`,
`GOCACHE=/tmp/smokerecheck-eae86dbb/gocache`, `GOTOOLCHAIN=local`,
`GOMAXPROCS=2`. No secret value appears below.

### 1. `fix/cred-single-window-e2e-gate-20261223` — gate script

- Module: `cmd/cred-key` + `cmd/cred-broker` + `cmd/bridge dash` + fail-first
  gate `scripts/acceptance-cred-single-window-e2e-20261223.py` against a
  loopback mock GitHub API.
- Exact command:
  ```
  cd /work/bridge-smokerecheck-eae86dbb-worktrees/credwindow
  python3 scripts/acceptance-cred-single-window-e2e-20261223.py \
    --repo-root "$PWD" \
    --temp-dir /tmp/smokerecheck-eae86dbb/credwindow \
    --summary-out /tmp/smokerecheck-eae86dbb/credwindow/gate-summary.json
  ```
- Raw result (key stage lines; pipe rc was `1`):
  ```
  GATE_CHECK {..., "result": "PASS", "stage": "gate0_env"}
  GATE_CHECK {..., "result": "PASS", "stage": "build_bins"}
  GATE_CHECK {..., "result": "PASS", "stage": "broker_dash_start"}
  GATE_CHECK {..., "result": "FAIL", "stage": "step1_button_github_confirm"}
  GATE_CHECK {..., "result": "FAIL", "stage": "step2_privkey_keystore_memory"}
  GATE_CHECK {..., "result": "FAIL", "stage": "step3_repo_select_install"}
  GATE_CHECK {..., "result": "FAIL", "stage": "step4_discover_config_broker"}
  GATE_CHECK {..., "result": "FAIL", "stage": "step5_canary"}
  GATE_FAILED step1_button_github_confirm,step2_privkey_keystore_memory,step3_repo_select_install,step4_discover_config_broker,step5_canary
  GATE_RESULT FAIL
  GATE_RC=1
  ```
- `rc=1` is the documented expected baseline: Gate0/build/real broker+dash
  startup PASS, then the chain fails because the manifest-window surface is
  absent. This reproduces the branch report, not a new failure.

### 2. `fix/cred-secrets-db-merge-gate-20261223` — real process gate + backtest

- Module: `cmd/cred-key`, `cmd/cred-broker`, temp SQLite `bridge.db`
  (`cred_secrets`/`cred_events`), plus `internal/credbroker` backtest.
- Exact commands and rc:
  ```
  bash scripts/acceptance/cred-secrets-db-merge-gate-20261223/run.sh
  # rc=0

  go test ./internal/credbroker -run 'TestCredSecretsDBBacktestGate' -count=1 -v
  # rc=0
  ```
- Raw result tail (gate):
  ```
  PASS: built real cred-key and cred-broker binaries
  PASS: init-key mode=0600 decoded_bytes=32
  PASS: real broker startup + admin issue + API injection via DB-imported entry (import counts 1/0/1)
  PASS: dual-read DB wins over stale keys.json value; import reconciliation total=2 existing=1 imported=1 names=[api/extra]
  PASS: DB-only cold start (keys.json removed) decrypts/injects from bridge.db ciphertext
  PASS: cred_secrets rows=2 cipher=aes-256-gcm enc_version=1 nonce=12B atomic import events=2, no plaintext
  PASS: cold-start DB outage falls back to keys.json; real API injection succeeds; no DB writes
  PASS: escape switch -keystore-source keys_json serves keys.json and leaves DB cred_secrets unchanged
  PASS: plaintext secrets and raw/hex master key absent from bridge.db family, keys.json, audit, logs, config
  GATE PASS rc=0
  ```
- Raw result tail (backtest):
  ```
  --- PASS: TestCredSecretsDBBacktestGateCiphertextInDBMasterKeyAbsent (0.07s)
  --- PASS: TestCredSecretsDBBacktestGateDualReadDBWinsAndFallback (0.07s)
  --- PASS: TestCredSecretsDBBacktestGateImportCountsAndCorruptAbort (0.19s)
  --- PASS: TestCredSecretsDBBacktestGateEscapeSwitch (0.07s)
  PASS
  ok   github.com/stickland1101/bridge/internal/credbroker 0.425s
  ```
- Ancestry claims rechecked in the isolated clone: payload `10e13dc4` and
  implementation `15f4dfd` are ancestors of both `origin/main` and
  `origin/beta` (`merge-base --is-ancestor` = `rc=0` each).

### 3. `fix/instabox-executor-shadow-20261223` — local acceptance

- Module: real `cmd/bridge` binary + `executor onboard` CLI + targeted
  executorlink/serve/sched/acp-remote/executor tests.
- Exact commands and rc:
  ```
  bash scripts/acceptance-instabox-executor-shadow-20261223.sh --local-only
  # rc=0

  bash scripts/acceptance-instabox-executor-shadow-20261223.sh --skip-go
  # rc=2 (fail-closed: real-lane evidence absent)

  python3 scripts/validate-lifecycle-registry.py
  # rc=0
  ```
- Raw result tail (local):
  ```
  PASS: bootstrap/executor-onboard rc=0
  == bootstrap/onboard-CLI-dry-run ==
  ONBOARD_DRY_RUN=instabox-free provider=instabox kind=resident register=/v1/tunnel/register-instabox files_written=0
  PASS: onboard-ib-dry-run rc=0
  UNKNOWN: real-lane canary blocked: missing approved InstaBox account/network path and --real-evidence file (hidden_files/instabox-lease-investigation-20261223.md absent)
  LOCAL_ONLY=1 real_lane_canary=UNKNOWN acceptance_rc=0
  ```
- Raw result tail (fail-closed):
  ```
  UNKNOWN: real-lane canary blocked: missing approved InstaBox account/network path and --real-evidence file (hidden_files/instabox-lease-investigation-20261223.md absent)
  real_lane_canary=UNKNOWN acceptance_rc=2
  ```
- Registry validator: `GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8` (`rc=0`).
- Direct onboard dry-run JSON check: `dry_run=true`,
  `plan.policy.provider=instabox`, `plan.policy.kind=resident`,
  `plan.policy.bootstrap.profile=vm-systemd`,
  `plan.register_path=/v1/tunnel/register-instabox`,
  `plan.steps` = 6, `plan.verify_checklist` = 6, stderr 0 bytes, no files
  written outside the supplied temp HOME/state.

## 登记面清单 (registry surface)

| Surface | Finding |
|---|---|
| Registry | Branch 3 did not modify `docs/lifecycle-registry.md`; validator GREEN (rows=110). Branch 2's report records existing rows 167/168 for the keystore/audit dual-write and flags the missing `BRIDGE_CRED_SECRETS_SOURCE`/`DUALWRITE` env rows as gap G4 (not a new registration by this recheck). Branch 1: none - acceptance script/report/gap list only. |
| Env | No new production env var added by any audited branch. Branch 2 reuses `BRIDGE_CRED_SECRETS_SOURCE`/`BRIDGE_CRED_SECRETS_DUALWRITE` already wired in deploy compose/spec; the gate consumes `BRIDGE_CRED_LEASE` presence only. Branch 1/3 reuse existing flags/env. |
| Dual-write surface | Branch 2 exercises the existing `cred_secrets`/`cred_events` DB + `keys.json` mirror/escape path in a throwaway temp DB; no shared DB or production state touched. Branch 1/3: none (loopback broker/dash or dry-run only). |
| Conflict surface | None added. Each branch was read in its own detached worktree under `/work/bridge-smokerecheck-eae86dbb-worktrees/`; no other lane's checkout was shared or modified. |
| Schema | None changed. Branch 2's gate uses the existing `CredSchemaVersion=4` temp DB schema; branch 1/3 add no DDL. |

## 新问题 (new issues)

None found by this recheck. The known gaps are already in the branch reports:
the manifest-window chain is absent (branch 1 gap list), offline `cred-key`
reconciliation / degraded healthz / registry env docs (branch 2 G1-G4), and the
blocked real InstaBox canary plus resident-only onboard (branch 3 new issues).
One environmental note, not a branch defect: a cold Go cache made the first
branch-2 gate build hit its internal 180s build timeout; after warming the
cache the gate passed unchanged in 6s.

## Boundary and settlement

- Only `fix/smoke-recheck-gates-20261223` is pushed; `main`/`beta` untouched and
  no branch was deleted.
- Audited branches were not modified; their worktrees are clean at
  `adadf3fd`, `d17d28b4`, `62013b6c`.
- 已结算待合 (settled pending merge): this report is complete only after the
  branch is merged through the merge lane.

SMOKE-RECHECK-GATES-DONE
