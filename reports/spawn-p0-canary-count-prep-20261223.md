# spawn P0 canary counting prep — 20261223

Status: **settled pending merge** (branch `fix/spawn-p0-canary-count-prep-20261223`,
marker `SPAWN-P0-CANARY-COUNT-PREP-DONE`). Read-only deliverable; no production
state, deploy, scheduler, DB, or settings were modified.

## 1. Gate0

| Check | Evidence | Result |
|---|---|---|
| lease | host `6e0505822068`; control_host `hcss-ecs-47d5`; executor `/work/bridge`; remote_home `/tmp` | PASS |
| git repo | isolated clone `/work/bridge-spawncanary-20261222201335-91110` (`--depth 200 --branch main`); temp `/tmp/bridge-spawncanary-20261222201335-91110` | PASS |
| remote rewrite | global `insteadOf` `https://github.com/` and `git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`; raw origin URL resolves via insteadOf | PASS |
| disk | `df -h /work` overlay 108G, ~104G avail | PASS |
| refs | `origin/main=493e7246` (PR#68 merge), `origin/beta=402746d5`; deployed `/tmp/bridge-deploy-state.json` new=`493e724`, old=`12e8121` | recorded |
| no shared checkout | `/work/bridge` read-only for config/refs; all edits in isolated clone | PASS |

Shallow fetch of `fix/spawn-verdict-table-20261220` previously hit a concurrent
`shallow file has changed` race; not needed for this deliverable.

## 2. Deliverable

- `scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py`
- `scripts/acceptance/spawn-p0-canary-count-prep-20261223/run.sh`
- `scripts/acceptance/spawn-p0-canary-count-prep-20261223/README.md`

Command:

```sh
canary_count.py --since 2026-12-22T20:10:00Z \
  --tasks <tasks.jsonl> --decisions <dispatch-decision.log> [--json]
```

Definition matching `reports/spawn-rootfix-deploy-precheck-20261221.md` §6:
most recent 20 finalized spawn traces started at/after `--since`; PASS requires
`cancelled=0`, `missing_external=0`, `terminal_failures=0`, stale unfinished=0,
sample >= 20. Missing/empty source or <20 finalized => **UNKNOWN** (exit 2).
`--since` is required and never guessed because `/tmp/bridge-deploy-state.json`
has no deploy timestamp.

OA-shaped paths are first-class: `artifact_failed`, `checkout_not_ready`,
`agent_probe_failed`, `artifact` exit=3 and `oa-*` backend are detected from
decision/task error fields, kept in the denominator, and checked for missing
external/cancellation/terminal failure. A candidate-level task `end` without
external id (e.g. `mcp_tunnel_failed`) followed by same-trace failover is
treated as pending, not as a missing-external failure; finalization requires
an external_id, terminal decision/error, explicit cancellation, exit=0, or
decision-only terminal past grace.

## 3. Tests / smoke (real CLI runs)

Module: `scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py`.
Pure prep script: no Go module build changed; smoke is actual CLI runs.

### 3.1 Self-test (fixtures, fail-first)

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py --self-test
```

Raw result (redacted, rc included):

```text
SELFTEST clean20_with_oa PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST insufficient_5 PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=5 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST oa_missing_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=1 oa_shaped=4
SELFTEST cancelled_with_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=0 oa_shaped=3
SELFTEST codeg_cancelled_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST missing_source_unknown PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=0 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST_SUMMARY cases=6 failed=0
SELFTEST_RC=0
```

### 3.2 Production read-only snapshot

Read via MCP `workspace_read` from `/home/collin/.local/state/bridge/` (no
writes): `/tmp/bridge-deploy-state.json` new=`493e724`, old=`12e8121`, deploy
log `/tmp/deploy-493e724.log` broker up at 20:11:38Z; `--since` chose
`2026-12-22T20:10:00Z`. Local read-only snapshot (13 task rows, 205 decision
lines covering 19:13Z–20:29Z) kept outside repo in lane tmp dir.

```sh
canary_count.py --since 2026-12-22T20:10:00Z \
  --tasks <snapshot>/tasks.jsonl --decisions <snapshot>/dispatch-decision.log --json
```

Raw result (`rc=2`, UNKNOWN):

```text
CANARY since=2026-12-22T20:10:00Z count=20 mode=read-only
CHECK source_tasks PASS rows=13 malformed=0
CHECK source_decisions PASS rows=204 malformed=0
CHECK post_deploy_attempts PASS attempts=9 completed=0 pending=9
CHECK canary_sample UNKNOWN tasks_completed=0 codeg_terminal=- required=20 window=0
CHECK stale_unfinished PASS count=0 threshold_s=1800
CHECK no_missing_external_id PASS missing=0 window=0 traces=-
CHECK zero_cancelled PASS cancelled=0 window=0 traces=-
CHECK zero_terminal_spawn_failures PASS terminal=0 traces=-
CHECK oa_shaped_included PASS oa_shaped=0 bad=0 reasons=-
SUMMARY verdict=UNKNOWN count=20 attempts=9 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
PROD_RUN_RC=2
```

Honest result: **UNKNOWN** post-deploy (9 attempts observed, 0 finalized
external_id/terminal traces yet, 0 tracked OA-shaped spawns in snapshot; 3 of
the attempts hit candidate-level `mcp_tunnel_failed` failover and remain
pending). No PASS is claimed; production was not mutated.

## 4. Registry surface list

- **none** — no production code, config, env var, registry, dual-write,
  conflict surface, or schema changed. Deliverable is a read-only acceptance
  script + docs only; `scripts/.../canary_count.py` only opens inputs read-only.

## 5. New issues / gaps

1. `/tmp/bridge-deploy-state.json` has no deploy timestamp; `--since` must be
   supplied by operator/deploy journal. Script errors UNKNOWN if omitted.
2. Production `tasks.jsonl` writes candidate-level `phase=end` rows without
   `external_id` (e.g. trace `3d33d3d9`, `3453368c`: `mcp_tunnel_failed`) before
   same-trace failover. Counter finalizes only on external/terminal evidence;
   operators must not count these candidate ends as missing-external failures.
3. No 8049/8108 ticket IDs appear in beta tree/logs; correlation is by
   trace/external_id only. Production snapshot had 9 post-deploy attempts,
   0 finalized at capture, so canary remains UNKNOWN pending real sample.
4. Executor container cannot see `/home/collin`; production evidence snapshot
   is via MCP read-only or operator-supplied paths/env on control host.
