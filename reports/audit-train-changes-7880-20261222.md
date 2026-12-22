# Audit 7880: train_changes rootfix (read-only deep check)

Status: CHECKPOINT (audit in progress; final marker only after all gates)
Audit branch: `fix/audit-train-changes-7880-20261222`
Target: `fix/train-changes-rootfix2-20261222@db854401`

## Target resolution note

`db85440127cb0a18b064564a987a782762af132a` exists on origin as
`refs/heads/fix/train-changes-rootfix-20261222` (no `rootfix2` ref was found in
this repo). The commit matches the task's `db854401`, so this audit targets that
commit and records the branch-name discrepancy as a new problem rather than
silently treating it as equal.

## Gate0 (this run)

- hostname `ef1f981e39ce` != control plane `hcss-ecs-47d5` (PASS; 12-hex alone is
  not treated as sandbox proof).
- `/work` exists; `/work/bridge` and the audit worktrees are real git worktrees.
- origin goes through `insteadOf` to
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`.
- `df -h /work`: 108G total, 105G available.
- No direct anonymous github.com access; no credential values read or copied.

## Confirmed so far (raw rc)

1. Fail-first RED on the pre-fix checkpoint `1ec9c19c` (repro script byte-identical
   between `1ec9c19c` and `db854401`; `git diff --stat` empty):
   `bash scripts/train-changes-rootfix-repro-20261222.sh` -> `RED_SCRIPT_RC=1`,
   output `empty_train_changes_table_count=0` and
   `FAIL[empty]: train_changes table missing`.
2. GREEN on `db854401`:
   `bash scripts/train-changes-rootfix-repro-20261222.sh` ->
   `REPRO_SCRIPT_RC=0`, `REPRO_RESULT=PASS`.
   - empty DB: owner rc=0, `train_changes=1` in tick,
     `empty_train_changes_rows=1 real=1 linked=1 orphan=0`,
     status rc=0 `empty_status_train_changes_count=1`.
   - v14 production-shaped DB (train_changes dropped + ledger row deleted):
     owner upgrade rc=0, `prodshape_train_changes_rows=1 real=1 linked=1 orphan=0`,
     status rc=0 `prodshape_status_train_changes_count=1`.
3. Acceptance script self-test:
   `python3 scripts/acceptance-next-train-20261222.py --self-test` -> rc=0,
   `SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=1`.
4. `go test ./internal/bridgedb -run 'TestPipeline|TestTrainChanges' -count=1`
   -> `BRIDGEDB_TEST_RC=0` (`ok ... 5.060s`).
5. `go test ./internal/lanelledger -count=1` -> `LANELLEDGER_TEST_RC=0`
   (`ok ... 17.132s`).
6. `go test ./cmd/bridge -run 'TestReconcilerOwner' -count=1` ->
   `CMDBRIDGE_OWNER_TEST_RC=0` (`ok ... 198.564s`).

## Pending before final verdict

- Whole-tree build/vet gate.
- Registration-surface cross-check (healthcheck, cold-start smoke scripts,
  deploy fixture, design doc, env example).
- Full-flow section and final rating.
