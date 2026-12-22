# relay_agents 真实行（台数水位真行）— 2026-12-22

- Branch: `fix/relay-agents-true-rows-20261222`
- Base: `beta` frozen at `176a35c2306f5471f85a649a5bd854db14a2e241` (no merge, no deploy)
- Code commits: `380f5cf6` (failing fixture first), `c909025d` (writer + readers + retention + smoke)
- Marker: `RELAY-AGENTS-TRUE-ROWS-DONE`
- Host Gate0: `bac56fae86d7` (not control-plane `hcss-ecs-47d5`), `/work/bridge` git repo, `insteadOf` broker rewrite present, `df` sufficient, broker `ls-remote` works. No credential values read/logged.

## 1. Problem and pre-fix location of truth

`bridge.db` had schema `relay_agents` but 0 rows in production, so real 台数 was UNKNOWN
while `relay_groups`, `pool_watermark`, `lanes`, `lane_events`, and `dynconc` had real rows.

Where relay agent data lived before this lane:

- Authoritative current observation remains `relay-status.json` (`groups[].id/enabled/agents/members/backends/updated`), produced by relay status writers (`internal/relayctl`).
- The 7073 supply-watermark feature reads that JSON/relay snapshot and writes `pool_supply_watermark` / `pool_watermark`; its payload is per-pool accepted-agent counts + `supply_alerts` (e.g. `colab=2 kaggle=1 resident=2`, `pool_agents_low:kaggle`). It does **not** write `relay_agents`.
- `internal/dynconc/supply.go` already reads `SELECT * FROM relay_agents` for relay-unknown accounting, so a reader existed while the production writer was absent.
- Owner snapshot path (`PublishRelaySnapshot`) and direct path (`SyncRelayGroups`) only wrote `relay_groups`; `relay_agents` stayed schema-only.

## 2. Failing-first fixture (before implementation)

Added `scripts/relay-agents-realrows-coldstart-smoke.sh` in commit `380f5cf6` before code changes.
It runs the deploy form: absent DB + `relay-status.json` -> one real `bridge db collect-dash -once`
round, then inspects rows and calls the real keeper interface `bridge snapshot`.

Baseline command / result (existing untouched baseline binary):

```text
BRIDGE_BIN=/tmp/bridge-relay-agents-baseline bash scripts/relay-agents-realrows-coldstart-smoke.sh
BASELINE_FIXTURE_RC=1
db_before=ABSENT
collect_round_1_rc=0
count relay_groups=3
count relay_agents=0
count pool_watermark=3
FAIL: relay_agents has 0 rows after one collect round on empty DB (want 5 observed agents)
```

This proves `relay_agents` had no production writer/reader path on cold start.

## 3. Minimal wiring implemented

- **Single writer** (`internal/bridgedb/relay_agents.go`, called inside the existing write transaction):
  - Hooked into both existing relay mirror paths: `PublishRelaySnapshot` (`internal/bridgedb/relay_snapshot.go:149`) and `SyncRelayGroups` (`internal/bridgedb/relay.go:157`). No duplicate parallel writer.
  - Materializes one row per relay-accepted agent (named members + anonymous remainder when `agents > len(members)`), deterministic IDs, `state=online|offline`, `last_seen_at`/`connected_at` from observation heartbeat, metadata `{pool,by_pool,observed_at_ms,freshness}`.
  - Pool classification reuses existing supply classifier (`SupplyPoolFor`/lease+backend mapping; fallback resident), so colab/kaggle/resident match the 7073 watermark.
  - Never stores tokens/enrollment codes/remote addresses; metadata bounded small JSON.
  - Heartbeat refreshes `last_seen_at` even when group shape is unchanged.
  - Idempotent across collect rounds/restarts (`ON CONFLICT(relay_group_id,name)`), verified by fixture.
- **Passive reader** (`internal/supplyread/supplyread.go:116`):
  - `ReadRelayAgents(ctx, dbPath, nowMS, maxAgeMS)` read-only (`mode=ro&immutable=1`), no active probing, no writes.
  - Fresh -> `status=ok` + `by_pool={colab,kaggle,resident}` + total; stale -> `status=stale`, **no `by_pool`/counts (UNKNOWN)**; missing DB/table/0 rows -> `status=no_data` (never synthetic zero).
  - Wired into keeper snapshot top-level `relay_agents` (`internal/keepersnap/keepersnap.go:110`) and dash snapshot (`internal/dash/dash.go:300`).
- **Retention / expiry exit**:
  - Writer prunes rows absent from current observation after 60s (same guard as `relay_groups`).
  - Explicit `Store.PruneRelayAgents` + CLI `bridge db prune-relay-agents [-max-age-minutes N] [-dry-run] [-json]` (default 5m; missing DB reports `missing_db=true` and does not create a DB).
  - Registered dual-write/retention row `relay-status-json-vs-relay-agents-db` in `docs/lifecycle-registry.md` with exact date/evidence/exit; validator green.

## 4. 全流程

### Resources touched

- Source: `internal/bridgedb/relay_agents.go`, `internal/bridgedb/relay.go`, `internal/bridgedb/relay_snapshot.go`, `internal/supplyread/supplyread.go`, `internal/keepersnap/keepersnap.go`, `internal/dash/dash.go`, `cmd/bridge/db.go`.
- Tests/fixtures: `internal/bridgedb/relay_agents_test.go`, `internal/supplyread/relay_agents_test.go`, `internal/dash/relay_agents_test.go`, `scripts/relay-agents-realrows-coldstart-smoke.sh`.
- Registry: `docs/lifecycle-registry.md` (row `relay-status-json-vs-relay-agents-db`).
- Runtime acceptance artifacts (temp only): `/tmp/bridge-relay-agents-new`, fixture work dirs `/tmp/.pi/agent/sessions/tmp/relay-agents-realrows.*`, logs `/tmp/relay-baseline.log`, `/tmp/relay-new2.log`, `/tmp/relay-build.log`, `/tmp/relay-vet.log`, `/tmp/relay-tests.log`.
- Remote: pushed only `fix/relay-agents-true-rows-20261222`; `beta` remains `176a35c2`, `main` remains `2fc3e39c`. No deploy, no merge, no beta/main push.

### What happens if a resource is missing

- Missing DB file at reader/keeper/dash: `relay_agents.status=no_data`, no `by_pool`, no DB created.
- Missing DB at `db prune-relay-agents`: JSON `missing_db=true`, `deleted=0`, DB not created (fixture asserts file absent).
- DB exists but old schema / no `relay_agents` table: `status=no_data`, no error/no write.
- Missing relay-status or unknown backends/leases/sessions during `collect-dash`: existing collector skip behavior (`skipped=...`) keeps rc=0 and does not fabricate observed zero; no agent rows when no observation agents exist.
- Missing/invalid `relay_agents` rows metadata pool: reader falls back to name classification (colab/kaggle/modelscope else resident), still freshness-gated.
- Missing owner socket: collect path remains its existing direct-writer/f lock behavior in fixture (deploy cron form uses `bridge db collect-dash -once`); not changed by this lane.
- Missing retention maintenance: rows become stale -> readers report UNKNOWN, never current counts; explicit prune remains available. Lifecycle registry row documents exit.

### Debts into PLAN

1. **WAL visibility vs passive reader**: `immutable=1` passive reads do not see uncheckpointed WAL frames while a long-lived writer keeps the DB open (observed in unit test before closing the writer). Deploy cron closes per round so fixture is green, but long-lived owner/dash read freshness can lag until checkpoint. Plan: add an owner read API or periodic checkpoint-safe passive read contract (same debt applies to existing `supplyread.Read`).
2. **Anonymous agent identities**: when relay reports `agents > len(members)`, rows are deterministically synthesized (`anonymous-001...`) and distributed by backend pool weights. Plan: relay should expose stable accepted member aliases per group so real rows carry true identity and no inference.
3. **Retention defaults estimated**: 60s absent prune and 5m explicit retention are consistent with existing relay freshness/group guards but not production-measured. Plan: measure relay heartbeat/disconnect behavior and adjust or make operator-configured.
4. **Deploy/merge pending by task constraint**: this lane stops at branch push + marker; production `beta` and deployment acceptance (`DONE = merged + deployed + wired + real rows`) remain pending a separate authorized merge/deploy step.

## 5. Acceptance evidence (raw rc)

Full-tree build and vet:

```text
$ cd /work/bridge && go build ./...
BUILD_RC=0
(stderr only module download lines; no compile errors)

$ go vet ./...
VET_RC=0
(no output)
```

Targeted tests, lifecycle validator, diff check:

```text
$ go test ./internal/bridgedb ./internal/supplyread ./internal/keepersnap ./internal/dash ./internal/relayctl ./internal/dashcollect ./cmd/bridge
TEST_RC=0
ok .../internal/bridgedb
ok .../internal/supplyread
ok .../internal/keepersnap
ok .../internal/dash
ok .../internal/relayctl
ok .../internal/dashcollect
ok .../cmd/bridge

$ python3 scripts/validate-lifecycle-registry.py
LIFECYCLE_RC=0
GREEN registry=docs/lifecycle-registry.md rows=93 cap=41 dead-code=7 dual-write=11 kill-switch=13 shadow=13 workaround=8

$ git diff --check
DIFF_CHECK_RC=0
```

Cold-start empty-DB true-row smoke (real service entrypoint `db collect-dash -once`, real reader interface `bridge snapshot`, plus prune CLI):

```text
$ BRIDGE_BIN=/tmp/bridge-relay-agents-new bash scripts/relay-agents-realrows-coldstart-smoke.sh
FIXTURE_RC=0
db_before=ABSENT
collect_round_1_rc=0
count relay_groups=3
count relay_agents=5
count pool_watermark=3
relay_agents_by_pool={"colab": 2, "kaggle": 1, "resident": 2}
reader relay_agents={"age_s": 0, "by_pool": {"colab": 2, "kaggle": 1, "resident": 2}, ..., "status": "ok", "total": 5}
collect_round_2_rc=0
count_after_restart relay_groups=3
count_after_restart relay_agents=5
stale_reader relay_agents={"age_s": 1800, ..., "status": "stale"}   # no by_pool
prune_dry={"matched": 5, "deleted": 5, "remaining": 5, "dry_run": true, ...}
prune_real={"matched": 5, "deleted": 5, "remaining": 0, ...}
post_prune_reader={"status": "no_data"}
missing_prune_db=true
RESULT=PASS relay_agents_realrows_coldstart
```

### ls-remote self-check (code head push)

```text
$ git ls-remote origin refs/heads/fix/relay-agents-true-rows-20261222 refs/heads/beta refs/heads/main
176a35c2306f5471f85a649a5bd854db14a2e241	refs/heads/beta
c909025d93c6d97c309ce57fca6e3508d3cdb3e0	refs/heads/fix/relay-agents-true-rows-20261222
2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21	refs/heads/main
```

- Branch head `c909025d...` != baseline `176a35c2...`; unique commits on branch = 2 code commits (plus this report commit).
- Only branch pushed; no merge to beta/main; no deploy.

## 6. 新问题

1. **Passive immutable reader ignores uncheckpointed WAL** while a writer process stays open. Discovered during dash snapshot unit setup; fixed test/acceptance by reading after collect round closes (production cron `collect-dash -once` path). This is a real read-freshness debt for long-lived owner writers and is recorded in 全流程 debts into PLAN. Not blocking this branch because required cold-start deploy path checkpoints per round and fixture/dash/keeper acceptance is green.
2. No other new production failures observed; full-tree build/vet rc=0, targeted tests rc=0.

RELAY-AGENTS-TRUE-ROWS-DONE
