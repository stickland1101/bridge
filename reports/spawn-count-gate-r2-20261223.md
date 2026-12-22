# spawn count gate R2 (20261223)

Status: **settled pending merge** (branch `fix/spawn-count-gate-r2-20261223`,
marker `SPAWN-COUNT-GATE-R2-DONE`). Acceptance tooling only; no production
config or runtime change. Merge alone is completion.

Base: `9f4cf56` (`fix/spawn-p0-canary-smoke-recheck-20261223`), stacked on
`7037e1e` (`fix/spawn-p0-canary-count-prep-20261223`, the in-flight 8145 count
lane). The in-flight branch was checked first: it counts the most recent
`--count` **completed** traces and lets a codeg conversation status classify a
spawn as cancelled. This R2 slice changes only the counting gate:

- the run is the last `--count` spawn attempts in start order; a newer pending
  attempt is part of the run and breaks it (no completed-only window);
- codeg status is diagnostic (`codeg_diagnostic INFO`, `gating=no`), never a
  sample source and never a cancelled classification.

## Gate0

| condition | evidence | result |
|---|---|---|
| leased host | workspace MCP `control_host=hcss-ecs-47d5`; executor hostname `c9dd51f89371` (12-hex name is a hint only, not proof) | PASS |
| `/work/bridge` is a git repo | shared checkout is a real git worktree, origin `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| remote via `insteadOf` -> broker | `git config --get-regexp insteadOf`: github.com / git@github.com / cnb.cool / git@cnb.cool all rewrite to the `code.stickland.top` broker | PASS |
| disk >= 20G | `df -h /work`: 108G total, 106G available | PASS |
| isolated checkout | `/work/bridge-spawncnt2`, cloned from the broker URL at base `9f4cf56`; session `TMPDIR=/tmp/spawncnt2-43040528`; no shared-checkout writes | PASS |

## Fail-first

The unchanged base self-test was green (7/7). Two regression expectations were
then added/changed and really failed on the unchanged base:

```text
SELFTEST codeg_cancelled_external_not_classified FAIL got_rc=1 want_rc=0 SUMMARY verdict=FAIL count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST pending_breaks_consecutive FAIL got_rc=0 want_rc=2 SUMMARY verdict=PASS count=20 attempts=21 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST_SUMMARY cases=8 failed=2
```

After the minimal fix (same base, isolated clone):

```text
SELFTEST clean20_with_oa PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST insufficient_5 PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=5 completed=0 window=5 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST oa_missing_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=1 oa_shaped=4
SELFTEST cancelled_with_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=0 oa_shaped=3
SELFTEST codeg_cancelled_external_not_classified PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST missing_source_unknown PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=0 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST live_session_not_stale PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=2 completed=1 window=2 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST pending_breaks_consecutive PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=21 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST_SUMMARY cases=8 failed=0
```

## Smoke

Module: `scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py`
(read-only counter CLI; disposable fixture files, no production mutation).

Exact self-test command:

```sh
TMPDIR=/tmp/spawncnt2-43040528 \
  python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py --self-test
```

Result: `SELFTEST_SUMMARY cases=8 failed=0`, rc=0 (real subprocess CLI on
disposable fixtures, including the two fail-first regressions above).

Disposable gate runs on fixtures kept from that self-test:

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since 2026-12-20T20:10:00Z \
  --tasks "$TMP/pending_breaks_consecutive/tasks.jsonl" \
  --decisions "$TMP/pending_breaks_consecutive/dispatch-decision.log" \
  --stall-seconds 999999999
```

```text
CHECK canary_sample UNKNOWN attempt_window=20 completed_in_window=19 required=20
CHECK zero_cancelled PASS cancelled=0 window=20 traces=-
SUMMARY verdict=UNKNOWN count=20 attempts=21 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
```

rc=2. The newer pending spawn is now inside the run, so the 20 older
completions cannot produce a vacuous PASS.

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since 2026-12-20T20:10:00Z \
  --tasks "$TMP/codeg_cancelled_external_not_classified/tasks.jsonl" \
  --decisions "$TMP/codeg_cancelled_external_not_classified/dispatch-decision.log" \
  --codeg-db "$TMP/codeg.db"
```

```text
CHECK codeg_diagnostic INFO rows=20 terminal_window=20 cancelled=1 missing_external=0 gating=no reason=external_conversation_status_not_spawn_evidence
SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
```

rc=0. The external codeg status is printed but does not gate or classify the
spawn.

## Registration surface

None. Reason: the change is confined to `scripts/acceptance/...`, its README
and this report. No runtime registry entry, environment variable, dual-write
surface, conflict surface, or schema/migration is touched. `--codeg-db`
remains an optional CLI input of an acceptance-only script and is now
diagnostic-only; no new env or production config is introduced.

## New issues

None from this slice. The known session/lease migration churn (isolated clone
lost and recreated from the broker) was observed again and is unchanged; it is
outside this branch and no code change is made for it here.
