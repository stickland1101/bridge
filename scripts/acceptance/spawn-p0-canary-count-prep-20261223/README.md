# spawn P0 canary count prep (20261223)

Read-only, fail-first counter for the spawn P0 canary: 20 consecutive
post-deploy spawns with **zero cancelled** and **zero missing `external_id`**,
including OA-shaped paths (`artifact_failed`, `checkout_not_ready`,
`agent_probe_failed`, `artifact` exit=3 / `oa-*` backend).

## Files

- `canary_count.py` — counter CLI; exits `0` PASS, `1` FAIL, `2` UNKNOWN/setup.
- `run.sh` — thin wrapper around `canary_count.py`.

## Usage

```sh
scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since 2026-12-22T20:10:00Z \
  --tasks /home/collin/.local/state/bridge/tasks.jsonl \
  --decisions /home/collin/.local/state/bridge/dispatch-decision.log \
  [--codeg-db /home/collin/.local/share/codeg/codeg.db] \
  [--sessions /home/collin/.local/state/bridge/sessions.jsonl] \
  [--count 20] [--json]
```

`--since` is required and intentionally never guessed from deploy state (the
state file has no deploy timestamp). Inputs are opened read-only.

Sources:
- `tasks.jsonl` (streamed, only `kind=acp`): attempts (`phase=start`), terminal
  ends, external ids, error codes, OA-shaped error text.
- `dispatch-decision.log` (streamed): spawn `select` (attempt fallback when no
  start row), `fatal`/terminal `fail`, candidate failover/OA error codes.
- optional `--sessions`: read-only `sessions.jsonl` liveness evidence (`external_id`/`sid`, last `ts`). A session external id finalizes the trace (spawn established) even if tasks.jsonl has no end/migrate row yet, and recent session activity keeps a trace out of `stale_unfinished`. This closes the false positive where a long-running live spawn looks stale because tasks.jsonl only records external ids on end/migrate rows.
- optional `--codeg-db`: read-only `conversation` cross-check (`status`,
  `external_id`, `created_at`), with active statuses excluded and settle grace.

A trace is finalized only on an external id, terminal decision/error, explicit
cancellation, a zero-exit end row, or a decision-only terminal trace past
grace. A candidate-level `end` without external id (e.g. `mcp_tunnel_failed`)
followed by failover in the same trace is pending, not a missing-external
failure. If `--codeg-db` supplies a complete terminal window it can satisfy the
sample check; otherwise log-mode requires `--count` finalized traces.

Fewer than `--count` finalized post-deploy traces, missing/unreadable source,
or zero source rows => UNKNOWN (exit 2), never a vacuous PASS. Unfinished
post-deploy traces with no activity for longer than `--stall-seconds` (default 1800) => FAIL.

## Self-test

```sh
TMPDIR=/tmp/spawn-canary-test \
  scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --self-test
```

Self-test invokes this same CLI as a real subprocess on fixture files for:
clean 20 with OA shapes/failover => PASS (rc 0); 5 in-flight => UNKNOWN (rc 2);
OA final missing external => FAIL (rc 1); cancelled with external => FAIL;
codeg cancelled with external => FAIL; live session evidence is not stale and finalizes on external_id => UNKNOWN (not PASS); missing source => UNKNOWN (rc 2).
