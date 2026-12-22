# Pipeline auto-claim drill prep — fail-first slice (2026-12-23 lane)

- Marker: `PIPELINE-AUTOCLAIM-DRILL-PREP-DONE`
- Lane: `fix/pipeline-autoclaim-drill-prep-20261223`
- Baseline: `main @ 493e724629e2f02c3265e2dbcece36e639317e60`
- Status: settled pending merge (fix branch only; no direct main/beta push, no branch deletion)
- Scope: single fail-first slice for bad-image rollback drill prep:
  1. `DEPLOY_READY` claim gate (default-deny / auto-claim off)
  2. `UNKNOWN` observation holds without rollback
  3. escape switch audited bypass (never bypasses hard refusals)

## Gate0 / isolation

- Current lease host: `85b9a96b6098`.
- Gate0 positives rechecked after session migration: `/work/bridge` is a git repo
  (`main @ 493e724`), origin is the capability-broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`,
  `insteadOf` rewrites for `github.com`/`git@github.com:` and `cnb.cool` are
  present, `/work` has 107G available (>=20G).
- Work was done only in unique-suffix isolated clone
  `/work/bridge-drillprep-20261223-gWgZj0` with a session-specific temp subdir;
  `/work/bridge` shared checkout was not modified. No credentials were printed
  or written to reports/logs.

## Deliverables

- `scripts/pipeline-autoclaim-drill-prep-20261223.py` (executable, self-contained
  disposable fail-first drill; 44 checks).
- `deploy/test_pipeline_autoclaim_drill_prep.py` (regression entrypoint that
  runs the drill script).
- `reports/pipeline-autoclaim-drill-prep-20261223.smoke.log` (raw smoke output).
- No production code/config changes were needed: the checked-out `deploy_agent.py`
  already implements default-deny auto-claim, `UNKNOWN_HOLD` without rollback,
  and audited escape bypass. This slice pins those contracts against regressions.

### What the 44 checks pin

1. **Claim gate (`serve --once`, real CLI + real temp SQLite DB)**
   - `PIPELINE_ENABLED=0` + `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=1`:
     `pipeline_enabled=false`, `auto_claim=false`, `claimed=null`,
     request remains `DEPLOY_READY`, zero docker calls.
   - Both env keys unset (default):
     `pipeline_enabled=true`, `auto_claim=false`, `claimed=null`,
     request remains `DEPLOY_READY`, zero docker calls.
   - Positive control (`PIPELINE_ENABLED=1` + `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=1`):
     claims the SHA through real `serve --once`, marks request `CLAIMED`, and
     enters the real deploy path (observed fail-safe `pre_switch_inspect` UNKNOWN).
2. **`UNKNOWN` observation never rolls back**
   - Real `trigger` against a seeded previous deployment and fake-docker runtime;
     after switch (`stop`/`rename`/`run`), inspect returns a simulated daemon
     error (tri-state `UNKNOWN`).
   - Asserts rc=2, report `status=UNKNOWN`, `rolled_back=false`,
     state `phase=UNKNOWN_HOLD`, active run `unknown_hold`,
     `rollback_attempted=false`, `rolled_back_shas={}`, current pointer still
     the old SHA/image id, request `UNKNOWN`, meta `last_status=UNKNOWN`.
   - Asserts no `stop`/`rm`/`rename`/`start` after the new `run`, no cleanup
     command, and both the new live container and the old renamed `-bak-`
     container remain present (old stopped, new running) — no rollback occurred.
3. **Escape switch is audited and bounded**
   - Gate refusal without escape: rc=1 `REFUSED`, zero docker side effects,
     no `escape_hatch_used` audit, gate refusal recorded.
   - `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH=1` + forced gate failure: rc=0 `PASS`,
     report `escape_hatch.used=true` with `bypassed` including the `df free`
     reason and `recorded_at`, meta `escape_hatch=true` and
     `escape_hatch_used == bypassed`, pointer advanced to deployed SHA.
   - A later refused run without escape preserves `meta.escape_hatch_used`
     while setting `escape_hatch=false` and leaving the pointer unmoved.
   - CLI `--escape-hatch` also bypasses and records `meta.escape_hatch_used`.
   - Escape never bypasses `MIN_AGENT_VERSION` (rc=1 `REFUSED`, refusal code
     `MIN_AGENT_VERSION`, no docker calls) nor `ROLLED_BACK_SHA`
     (rc=1 `REFUSED`, refusal code `ROLLED_BACK_SHA`, no docker calls).

Harness boundary: the disposable drill uses a temp SQLite DB/state dir, a temp
fake repo root with an ACP sync stub, and a fake docker executable that models
only the inspect/pull/tag/stop/rename/run/rm/start commands used by the agent.
It does not start real Docker containers, does not use real credentials, and
does not touch production DB/state/containers. Real production two-shift
bad-image rollback behavior remains `UNKNOWN` and is not claimed by this slice.

## Tests

All run from the isolated clone on `fix/pipeline-autoclaim-drill-prep-20261223`:

- `python3 deploy/test_pipeline_enabled_wiring.py`
  - `Ran 4 tests ... OK`, rc=0
- `python3 deploy/test_deploy_agent.py Layer1AndRollbackTest.test_unknown_observation_holds_without_rollback Layer1AndRollbackTest.test_escape_hatch_bypasses_gate_with_audit`
  - `Ran 2 tests ... OK`, rc=0
- `python3 deploy/test_deploy_agent_wiring.py`
  - `Ran 3 tests ... OK`, rc=0
- `python3 deploy/test_install_deploy_agent.py`
  - `Ran 4 tests ... OK`, rc=0
- `python3 deploy/test_pipeline_autoclaim_drill_prep.py`
  - `Ran 1 test ... OK`, rc=0

## Smoke (mandatory section)

- Module: `scripts/pipeline-autoclaim-drill-prep-20261223.py` (real
  `deploy/deploy_agent.py` CLI `serve --once` + `trigger`; disposable temp DB,
  state dir, fake repo ACP stub/fake docker executable; no production writes).
- Exact command:

```sh
python3 -B scripts/pipeline-autoclaim-drill-prep-20261223.py --repo-root "$PWD" --work-dir "$BRIDGE_SESSION_TMP"
```

- Raw result (desensitized; full log in
  `reports/pipeline-autoclaim-drill-prep-20261223.smoke.log`):

```text
PASS claim_gate.off.rc0
PASS claim_gate.off.pipeline_disabled
PASS claim_gate.off.no_claim
PASS claim_gate.off.preserves_deploy_ready
PASS claim_gate.off.no_docker_side_effects
PASS claim_gate.unset.rc0
PASS claim_gate.unset.default_deny
PASS claim_gate.unset.preserves_deploy_ready
PASS claim_gate.unset.no_docker_side_effects
PASS claim_gate.on.claims_sha
PASS claim_gate.on.request_marked_claimed
PASS claim_gate.on.entered_real_deploy_path
PASS unknown.rc2
PASS unknown.report_status
PASS unknown.state_hold
PASS unknown.active_run_hold
PASS unknown.no_rolled_back_shas
PASS unknown.pointer_unmoved
PASS unknown.request_marked_unknown
PASS unknown.meta_unknown
PASS unknown.had_switch_before_observation
PASS unknown.no_rollback_after_unknown
PASS unknown.no_cleanup_on_unknown
PASS unknown.live_and_bak_not_rolled_back
PASS escape.refused.rc1
PASS escape.refused.status
PASS escape.refused.no_docker_side_effects
PASS escape.refused.no_escape_audit
PASS escape.refused.gate_recorded
PASS escape.env.rc0_pass
PASS escape.env.report_audit
PASS escape.env.meta_audit
PASS escape.env.deployed_pointer
PASS escape.audit_survives_later_refusal
PASS escape.later_refusal_pointer_unmoved
PASS escape.flag.rc0_pass
PASS escape.flag.meta_audit
PASS escape.min_version.rc1_refused
PASS escape.min_version.not_bypassed
PASS escape.rolled_back.rc1_refused
PASS escape.rolled_back.not_bypassed
PASS registration.registry_rows
PASS registration.env_example_defaults_off
PASS registration.systemd_defaults_off
PIPELINE-AUTOCLAIM-DRILL-PREP=PASS checks=44/44 passed=44 failed=0
SMOKE_RC=0
```

Smoke rc: `0`.

## Registration face (mandatory section)

- **Registry**: no changes needed; existing registration verified in
  `docs/lifecycle-registry.md`:
  - env rows at lines 35-37 for `PIPELINE_ENABLED`,
    `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM`, `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH`;
  - kill-switch rows at lines 210 (`deploy-agent-escape-hatch`) and 212
    (`deploy-pipeline-enabled-off`), including monthly drill entries.
- **Env / systemd**: no changes needed; defaults verified:
  - `deploy/systemd/deploy-agent.env.example:7-11` has
    `PIPELINE_ENABLED=0`, `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`,
    `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH=0`;
  - `deploy/systemd/bridge-deploy-agent.service:12-13` has
    `Environment=PIPELINE_ENABLED=0`,
    `Environment=BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`.
- **Dual-write face**: none. No production config/DB/state writes; the drill
  creates only disposable temp SQLite DBs and temp state directories.
- **Conflict face**: none. Only new files added on this lane's isolated branch;
  no changes to shared checkout, production config, or the in-flight branches
  `fix/pipeline-autodeploy-wiring-check-20261223`,
  `fix/pipeline-events-retention-gate-20261223`,
  `fix/pipeline-deploy-drill-r2-20261223`,
  `fix/cred-direct-flag-rollback-drill-20261223`.
- **Schema**: none. No production schema/migration change; temp DB includes the
  existing `receipts`, `idempotency_keys`, `advisory_locks`, and
  `schema_migrations` tables so the real CLI's `check_db_opens` path runs.

## New issues

- None in this slice.
- Production auto-claim remains disabled; real production two-shift bad-image
  rollback drill remains `UNKNOWN` / not executed; 8163 train list untouched.
