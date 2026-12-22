# spawn P0 canary smoke recheck (20261223)

Status: **settled pending merge** (branch `fix/spawn-p0-canary-smoke-recheck-20261223`,
marker `SPAWN-P0-CANARY-SMOKE-RECHECK-DONE`). Read-only production evidence; no
production writes. Merge alone is completion.

Input: `8113@7037e1e` (base branch `fix/spawn-p0-canary-count-prep-20261223`).
Purpose: the base was graded C for a missing smoke tail. This lane really runs
the canary counting critical path and checks the marker, then applies the
minimal fix for the gap the real run exposed.

## Gate0

| condition | evidence | result |
|---|---|---|
| leased host | lane inbox `host=hcss-ecs-47d5`; workspace_info control_host `hcss-ecs-47d5`, remote_root `/work/bridge`, remote_home `/tmp`; executor hostname `da625bbbfe5f`, later migrated to `80231f41fe9e` (12-hex name alone is not used as proof) | PASS |
| `/work/bridge` is a git repo | worktree at `493e724` (main), origin `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| remote via `insteadOf` -> broker | `git config --get-regexp insteadOf` shows github.com / git@github.com / cnb.cool rewrites to `code.stickland.top` | PASS |
| disk >= 20G | `df -h /work`: 108G total, 105G available | PASS |
| isolated checkout | `/work/bridge-spawncanary-smokerecheck-20261223` (unique suffix) cloned from the broker URL, session `TMPDIR=/tmp/bridge-spawncanary-smokerecheck-20261223`; no shared checkout | PASS |

Note: a session/lease migration during the lane lost the first isolated checkout
and session tmp dir; they were recreated on the new lease from the broker (no
work was redone from the old checkout, and no credentials are recorded here).

## Marker check (base lane)

Commands (isolated clone):

```sh
git ls-remote origin refs/heads/fix/spawn-p0-canary-count-prep-20261223
git show 7037e1e:reports/spawn-p0-canary-count-prep-20261223.md | rg -n -m3 'marker|Status'
```

Observed:

- `ls-remote`: `7037e1eb2f0c8c5da27f4d76fb693a85857b8e65 refs/heads/fix/spawn-p0-canary-count-prep-20261223`
- lane inbox `1-done-20261222T203427Z.json`: `kind=done`, `seq=1`, `trace=af6937c4`,
  `host=hcss-ecs-47d5`, `branch=fix/spawn-p0-canary-count-prep-20261223`,
  `commit=7037e1eb2f0c8c5da27f4d76fb693a85857b8e65`,
  `marker=SPAWN-P0-CANARY-COUNT-PREP-DONE`, `ts=2026-12-22T20:34:27Z`
- base report: `Status: settled pending merge ... marker SPAWN-P0-CANARY-COUNT-PREP-DONE`

Result: **PASS** - marker, branch and commit agree with the pushed head; the
inbox claim is not stale.

## Smoke

Module: `scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py`
(read-only counter; no production mutation).

### 1. Self-test (real subprocess CLI on fixtures)

```sh
TMPDIR=/tmp/bridge-spawncanary-smokerecheck-20261223 \
  python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py --self-test
```

```text
SELFTEST clean20_with_oa PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST insufficient_5 PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=5 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST oa_missing_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=1 oa_shaped=4
SELFTEST cancelled_with_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=0 oa_shaped=3
SELFTEST codeg_cancelled_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST missing_source_unknown PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=0 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST live_session_not_stale PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=2 completed=1 window=1 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST_SUMMARY cases=7 failed=0
SELFTEST_RC=0
```

### 2. Production read-only snapshot

Sources (read via the codeg workspace MCP, read-only; no writes):
`/home/collin/.local/state/bridge/tasks.jsonl`,
`dispatch-decision.log`, `sessions.jsonl`. Window `--since 2026-12-22T20:10:00Z`
(deploy cutoff used by the base report), captured 2026-12-22T21:40Z. The task
snapshot is complete for the canary window: every row of a post-`since` trace
carries its original `started_at` >= `since`; the remaining file tail is
pre-`since` migrate rows that the counter excludes by design.

Run A - tasks/decisions only (2026-12-22T21:44:44Z):

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since 2026-12-22T20:10:00Z --tasks <snapshot>/tasks.jsonl \
  --decisions <snapshot>/dispatch-decision.log
```

```text
CANARY since=2026-12-22T20:10:00Z count=20 mode=read-only
CHECK source_tasks PASS rows=200 malformed=0
CHECK source_decisions PASS rows=188 malformed=0
CHECK post_deploy_attempts PASS attempts=28 completed=21 pending=7
CHECK canary_sample PASS tasks_completed=21 codeg_terminal=- required=20 window=20
CHECK stale_unfinished FAIL count=2 threshold_s=1800
CHECK no_missing_external_id PASS missing=0 window=20 traces=-
CHECK zero_cancelled PASS cancelled=0 window=20 traces=-
CHECK zero_terminal_spawn_failures PASS terminal=0 traces=-
CHECK oa_shaped_included PASS oa_shaped=2 bad=0 reasons=checkout_not_ready
SUMMARY verdict=FAIL count=20 attempts=28 completed=21 window=20 cancelled=0 missing_external=0 oa_shaped=2
```

rc=1. The only FAIL is `stale_unfinished` for `9d80ad0a` and `6e09841b`.

Run B - same snapshot plus session liveness evidence (2026-12-22T21:44:44Z):

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since 2026-12-22T20:10:00Z --tasks <snapshot>/tasks.jsonl \
  --decisions <snapshot>/dispatch-decision.log \
  --sessions <snapshot>/sessions-live.jsonl
```

```text
CANARY since=2026-12-22T20:10:00Z count=20 mode=read-only
CHECK source_tasks PASS rows=200 malformed=0
CHECK source_decisions PASS rows=188 malformed=0
CHECK source_sessions PASS rows=2 malformed=0
CHECK post_deploy_attempts PASS attempts=28 completed=23 pending=5
CHECK canary_sample PASS tasks_completed=23 codeg_terminal=- required=20 window=20
CHECK stale_unfinished PASS count=0 threshold_s=1800
CHECK no_missing_external_id PASS missing=0 window=20 traces=-
CHECK zero_cancelled PASS cancelled=0 window=20 traces=-
CHECK zero_terminal_spawn_failures PASS terminal=0 traces=-
CHECK oa_shaped_included PASS oa_shaped=2 bad=0 reasons=checkout_not_ready
SUMMARY verdict=PASS count=20 attempts=28 completed=23 window=20 cancelled=0 missing_external=0 oa_shaped=2
```

rc=0.

Why run A's stale is a false positive: `tasks.jsonl` only records
`external_id` on end/migrate rows, so a live spawn looks unfinished. The two
traces have live sessions in `sessions.jsonl` (read-only, latest rows at capture):

```json
{"ts":1797975564,"id":"1797972826975327430-3466","kind":"HEARTBEAT","backend":"colab-g","cwd":"/tmp","reason":"git head e11d84b45d16","ms":2737977,"sid":"01a29f88-7ec0-72d6-a376-0104d48a0dbd","trace":"9d80ad0a","external_id":"01a29f88-7ec0-72d6-a376-0104d48a0dbd"}
{"ts":1797975625,"id":"1797972892770462115-3486","kind":"HEARTBEAT","backend":"colab-g","cwd":"/tmp","reason":"git head e11d84b45d16","ms":2732951,"sid":"01a29f89-60c7-716c-822e-fa74f26afa67","trace":"6e09841b","external_id":"01a29f89-60c7-716c-822e-fa74f26afa67"}
```

Both spawned successfully and were active at 21:39:24Z / 21:40:25Z - not
stale. A full `sessions.jsonl` snapshot exceeds the read-only workspace read
limits, so run B supplies only those two liveness lines; the tasks/decisions
snapshot is the full window.

## Conclusion

**PASS** for the canary sample with session liveness evidence: the most recent
20 finalized post-deploy spawns have 0 cancelled, 0 missing `external_id`, 0
terminal spawn failures, and the 2 OA-shaped traces are included and clean.
Without the sessions input the same data prints FAIL solely from the stale
false positive described above. No PASS is claimed for an empty window, and no
production process was started or called for the canary beyond the read-only
counter CLI.

## Minimal fix (gap found by the real run)

`canary_count.py` could not see liveness evidence that exists in
`sessions.jsonl`, so live long-running spawns were counted as stale.

Changed files (acceptance tooling only):

```text
 .../spawn-p0-canary-count-prep-20261223/README.md  |  6 +-
 .../canary_count.py                                | 72 +++++++++++++++++++++-
 2 files changed, 74 insertions(+), 4 deletions(-)
```

- new optional read-only `--sessions` input: collects `external_id`/`sid` and
  `ts` per trace; a session external id finalizes the trace (spawn established)
  and recent activity updates the trace's last-activity clock;
- `stale_unfinished` now uses last activity instead of the attempt start;
- new self-test case `live_session_not_stale` (live external id finalizes;
  recent CONNECT without external id is not stale);
- README updated (source, stall semantics, self-test list).

## Registration surface

None. Reason: the change is confined to `scripts/acceptance/...` and its
README/report - no runtime registry, environment variable, dual-write surface,
conflict surface, or schema/migration is touched. The new `--sessions` flag is
an optional CLI argument of an acceptance-only script with no deployment
surface.

## New issues

- Fixed in this lane: canary stale false positive for live sessions (see above).
- Observed, not fixed (production instability, outside this branch's scope):
  `transport_abnormal_close` (ws 1006) migration storms and `mcp_tunnel_failed`
  (503 busy) during the window. Evidence: run A/B source rows and the 21:15Z
  migration batch. Impact: migrations churn and can lose isolation dirs; the
  canary window is currently clean of terminal spawn failures, so this recheck
  is not blocked. Suggestion: keep monitoring; no code change in this branch.
