# Next-train canary acceptance script (2026-12-22)

Lane/branch: `fix/canary-next-train-acceptance-20261222`
Marker: `CANARY-NEXT-TRAIN-ACCEPTANCE-DONE`
Base: `main@2fc3e39` (beta `176a35c2` remains frozen; this branch does not
merge into beta/main and does not deploy).

## 1. Gate0 positive check

```
$ hostname
cb7081a1a437                    # != control-plane hcss-ecs-47d5
$ test -d /work && git -C /work/bridge rev-parse --show-toplevel
/work/bridge
$ git ls-remote --get-url origin
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
$ git config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
$ df -h /work | tail -1
overlay 108G 3.1G 105G 3% /
```

The 12-hex hostname alone is not treated as sandbox proof: the script also
requires `/work` + a git repo + the broker insteadOf rewrite + disk headroom.
The script exits 3 (BLOCKED, zero writes) on `hcss-ecs-47d5`, missing
`/work`/repo, a non-broker origin, or disk below the governor's run watermark.

## 2. Deliverable

`scripts/acceptance-next-train-20261222.py` (new, re-runnable, read-only).
It reuses existing modules instead of copying them:

- `deploy/deploy_canary_gate.py`: `Redactor`, command runner and the real
  external-spawn / semantic-transcript-growth probe.
- `deploy/docker/healthcheck-reconciler-owner.sh`: owner health (fresh shadow
  tick + real rows), invoked with `BRIDGE_BIN`/`BRIDGE_DB`.
- `deploy/disk-watermark-governor.py`: disk policy (`resolve_config`,
  `read_disk_free`, 9.5 GiB run / 8.5 GiB alert defaults).

Stable check ids and judgment:

| Check | PASS | FAIL | UNKNOWN |
|---|---|---|---|
| `pipeline.changes/trains/pipeline_events` | table exists, rows>0, at least one non-NULL real row | missing table or 0/placeholder rows (raw SQLite text + `probe_rc`) | DB unreadable |
| `bridge.lane_queue/lane_bindings/relay_agents` | same real-row rule | missing/0/placeholder | DB unreadable |
| `bridge.lanes.growth`, `bridge.lane_events.growth` | current > `--baseline` | equal (no growth) or regressed | no baseline |
| `owner.healthy` | healthcheck rc=0 | healthcheck rc!=0 | healthcheck/binary missing |
| `spawn.external_growth` | external spawn rc=0 + semantic JSONL growth | spawn failed/no real growth | no spawn command/dir |
| `owner.pipeline_escape` | `BRIDGE_OWNER_PIPELINE` explicitly 0 | non-zero/invalid | unset |
| `zero_writes` | main DB stat, WAL/journal sizes and table counts unchanged | any change | — |
| `gate0.*` | host/repo/broker/disk positive | BLOCKED rc=3 | — |

Exit: 0 PASS, 1 any FAIL, 2 UNKNOWN only, 3 Gate0 BLOCKED.
`--snapshot FILE` captures the pre-deploy lanes/lane_events baseline.

## 3. Acceptance-first RED → real-row GREEN (raw rc)

```
$ cd /work/bridge && python3 scripts/acceptance-next-train-20261222.py --self-test
self-test: built current bridge binary /tmp/.pi/agent/sessions/tmp/next-train-acceptance._z3n9zrf/bridge
self-test work=/tmp/.pi/agent/sessions/tmp/next-train-acceptance._z3n9zrf
PASS    gate0.host                   hostname=cb7081a1a437 (not control plane)
PASS    gate0.repo                   /work/bridge git-top=/work/bridge
PASS    gate0.broker                 effective_origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
PASS    gate0.disk                   free=104.46GiB >= 9.50GiB at /work/bridge
PASS    db.file                      /tmp/.pi/agent/sessions/tmp/next-train-acceptance._z3n9zrf/current-shape.db
FAIL    pipeline.changes             OperationalError: no such table: changes (probe_rc=1)
FAIL    pipeline.trains              OperationalError: no such table: trains (probe_rc=1)
FAIL    pipeline.pipeline_events     OperationalError: no such table: pipeline_events (probe_rc=1)
FAIL    bridge.lane_queue            rows=0 real=0 (want rows>0; 0 != PASS) (probe_rc=0)
FAIL    bridge.lane_bindings         rows=0 real=0 (want rows>0; 0 != PASS) (probe_rc=0)
FAIL    bridge.relay_agents          rows=0 real=0 (want rows>0; 0 != PASS) (probe_rc=0)
UNKNOWN bridge.lanes.growth          current=0; no --baseline (growth cannot be judged)
UNKNOWN bridge.lane_events.growth    current=0; no --baseline (growth cannot be judged)
FAIL    owner.healthy                healthcheck rc=1 healthcheck-reconciler-owner: fresh=False (want true); latest_tick is empty; lanes rows=0 (want >=1); lane_events rows=0 (want >=1); dynconc_ticks rows=0 (want >=1); dynconc_state rows=0 (want >=1); dynconc_metrics rows=0 (want >=1)
UNKNOWN spawn.external_growth        no --spawn-cmd/DEPLOY_CANARY_SPAWN_CMD (gap, not PASS)
UNKNOWN owner.pipeline_escape        BRIDGE_OWNER_PIPELINE unset (missing != 0 != PASS)
PASS    zero_writes                  4 data-write signatures unchanged (counts+walsize+main stat)
SUMMARY pass=6 fail=7 unknown=4 overall=FAIL rc=1
CHILD_RC=1
SHAPE_A_CURRENT_PRODUCTION_RC=1
PASS    gate0.host                   hostname=cb7081a1a437 (not control plane)
PASS    gate0.repo                   /work/bridge git-top=/work/bridge
PASS    gate0.broker                 effective_origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
PASS    gate0.disk                   free=104.45GiB >= 9.50GiB at /work/bridge
PASS    db.file                      /tmp/.pi/agent/sessions/tmp/next-train-acceptance._z3n9zrf/real-rows.db
PASS    pipeline.changes             rows=1 real=1
PASS    pipeline.trains              rows=1 real=1
PASS    pipeline.pipeline_events     rows=1 real=1
PASS    bridge.lane_queue            rows=1 real=1
PASS    bridge.lane_bindings         rows=1 real=1
PASS    bridge.relay_agents          rows=1 real=1
PASS    bridge.lanes.growth          current=2 > baseline=1 (grew 1)
PASS    bridge.lane_events.growth    current=2 > baseline=1 (grew 1)
PASS    owner.healthy                healthcheck rc=0
PASS    spawn.external_growth        external spawn exit=0; transcripts=1 grew_bytes=57 real=1
PASS    owner.pipeline_escape        BRIDGE_OWNER_PIPELINE=0
PASS    zero_writes                  4 data-write signatures unchanged (counts+walsize+main stat)
SUMMARY pass=17 fail=0 unknown=0 overall=PASS rc=0
CHILD_RC=0
SHAPE_B_REAL_ROWS_RC=0
SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0
```

Shape A is today's production shape (bridge schema only, zero
queue/bindings/relay_agents, no pipeline tables): it must FAIL, and it does
(rc=1), with the original SQLite text kept. Shape B has real rows in every
required table plus baseline growth, a real external spawn process with semantic
transcript growth, a real owner healthcheck and an explicit escape 0: rc=0.
`UNKNOWN != 0 != PASS` throughout.

## 4. Module real smoke

| Module | Real start / critical path / real call | Exact command | rc |
|---|---|---|---|
| `scripts/acceptance-next-train-20261222.py` | Two real child processes: current-shape SQLite fixture judged FAIL, real-row fixture judged PASS; real `bridge` owner status, real healthcheck shell, real external spawn writing JSONL | `python3 scripts/acceptance-next-train-20261222.py --self-test` | `0` |
| whole tree | No Go source changed; build gate | `go build ./...` | `0` |
| syntax/diff | Python compile + whitespace gate | `python3 -m py_compile scripts/acceptance-next-train-20261222.py && git diff --check` | `0` |

No unit/build-only claim is made for the script: the smoke really runs both
judgment shapes and the subprocesses above. No Go module was modified.

## 5. New problems

1. `changes` / `trains` / `pipeline_events` are still absent from this
   repository's schema at this base, `BRIDGE_OWNER_PIPELINE` does not occur in
   this tree, and the referenced pipeline commit `1db40fb` is not a valid git
   object in this checkout (`git cat-file -t 1db40fb` -> `fatal: Not a valid
   object name`). The script is path/env driven (`--pipeline-db`,
   `BRIDGE_OWNER_PIPELINE`) and judges missing tables as FAIL, so the debt is
   visible rather than silently green. Recorded as PLAN debt below.
2. The installed `/usr/local/bin/bridge` (`4c29f40`) predates this checkout and
   has no `reconciler-owner` command, so the self test builds the current binary
   from source. A production run must pass the deployed binary via
   `--bridge-bin`/`BRIDGE_BIN`.
3. No production `bridge.db` exists in this executor. The real production run
   of the script is therefore UNKNOWN until the next train is deployed;
   `UNKNOWN != PASS`. The self test only proves the two judgment shapes.

## 6. Full-process: resources, absence behavior, PLAN debts

| Resource | Touched? | If nonexistent/missing | PLAN debt |
|---|---|---|---|
| `scripts/acceptance-next-train-20261222.py` | new file only | script itself is the entrypoint; no production write | keep in the next-train merge/deploy acceptance batch |
| `reports/next-train-canary-acceptance-20261222.md` | new report | settlement incomplete without it | none |
| bridge DB (`--db`, `$BRIDGE_DB`) | read-only probes | missing/unreadable => UNKNOWN, never 0/PASS | run against deployed DB after next train |
| pipeline DB (`--pipeline-db`, `$BRIDGE_PIPELINE_DB`) | read-only probes | defaults to bridge DB; missing table => FAIL with raw SQLite text | pipeline schema/materialization (`changes`/`trains`/`pipeline_events`) in the pipeline batch |
| growth baseline (`--baseline`) | input JSON only | missing => growth UNKNOWN | capture with `--snapshot` before deploy |
| spawn command/transcripts | external process + JSONL read | missing command/dir => UNKNOWN | wire `DEPLOY_CANARY_SPAWN_CMD`/transcript root in deploy env |
| owner health | read-only `bridge reconciler-owner status` via existing healthcheck | missing binary/healthcheck => UNKNOWN | pass the deployed binary at acceptance time |
| `BRIDGE_OWNER_PIPELINE` | environment read only | unset => UNKNOWN | wire/document explicit 0 in the owner pipeline deploy env |
| git config / credentials | not written, not read | broker rewrite missing => Gate0 BLOCKED, zero writes | none |

PLAN debts carried forward (no root PLAN file exists at this base):

1. Add `changes`/`trains`/`pipeline_events` schema and materialization in the
   pipeline batch; then point `--pipeline-db` at the real producer DB.
2. Wire an explicit `BRIDGE_OWNER_PIPELINE=0` in the owner pipeline deploy
   environment (and document its non-zero escape meaning).
3. After the next train is deployed, run the script against the real
   `bridge.db` with a pre-deploy baseline and the deployed `--bridge-bin`, and
   attach the raw rc to the deploy settlement. Until then production is
   UNKNOWN, not PASS.
4. Optionally add the script to the deploy acceptance chain once the pipeline
   tables exist.

CANARY-NEXT-TRAIN-ACCEPTANCE-DONE
