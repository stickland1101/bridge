# dash cutover timer + applied/diff 接线固化 (2026-12-23)

- Branch: `fix/dash-cutover-timer-solidify-20261223`
- Base checkout: `1c077e5819b7bc2c796fd80d2f8e8a8ecae4cd55` (checkpoint importing collect timer solidification; branch tip before this settle)
- Marker: `DASH-CUTOVER-TIMER-SOLIDIFY-DONE`
- Isolated checkout: `/work/bridge-dashtimer`; session tmp `/tmp/dashtimer-resume`
- Status: **settled, awaiting merge**; production host scheduler/activation state remains UNKNOWN (lease has no systemd bus), never reported as PASS.

## Gate0 / scope

- Lease hostnames observed across resume points differed (`56674d5190d4`, `da625bbbfe5f`, `80231f41fe9e`, recorded only, not proof); disk state was authoritative.
- `/work` free space ~105G (>=20G); `/work/bridge` clean-read reference repo on `main` `493e7246`; isolated clone `/work/bridge-dashtimer` rebuilt after checkout loss, origin routed via `code.stickland.top` broker `insteadOf`.
- Only own branch pushed; no direct `main`/`beta` pushes, no branch deletions, no shared `/work/bridge` writes, no forbidden git flags.

## Fail-first RED evidence (before fix, recorded logs)

1. `verify-dash-cutover-applied.sh` (prebuilt binary) -> rc=1:
   - `shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3`
   - `GAP applied=False want true after explicit cutover enable; marker_exists=False`
2. `verify-dash-shadow-diff-convergence.sh` -> rc=1:
   - `snapshot_status=UNKNOWN`, all pools `UNKNOWN`
   - `window_stats=ABSENT (single snapshot only)`
   - ledger flag attempt exited rc=2: `flag provided but not defined: -dash-db-read-shadow-ledger`
3. `verify-collect-dash-timer-solidify.sh` -> rc=1:
   - `unknown argument: --systemd-dir` / `postdeploy_timer_rc=64`
   - freshness verifier `unrecognized arguments: --systemd-dir ...` / `freshness_timer_rc=2`
   - `GAP timer form installed in isolation but postdeploy verification path is incomplete`

## Changes (minimal fix)

- New `internal/dash/db_read_cutover.go`:
  - explicit cutover wiring: `applied=true` only when `BRIDGE_DASH_DB_READ_ENABLE`/`-dash-db-read-enable`, review date `>= 2026-12-28` (`DASH_DB_READ_NOW_DATE=YYYY-MM-DD` override, invalid fail-closed), and atomic 0600 persisted marker (`BRIDGE_DASH_DB_READ_MARKER`/`-dash-db-read-marker`) all succeed; any marker error keeps `applied=false`.
  - rollback (`BRIDGE_DASH_DB_READ_DISABLED=1`) wins and clears marker applied string; missing marker is not created while disabled; malformed or group/world-readable existing marker fails closed untouched; `flock` sidecar + temp/fsync/rename + chmod 0600.
  - optional append-only JSONL ledger (`BRIDGE_DASH_DB_READ_SHADOW_LEDGER`/`-dash-db-read-shadow-ledger`) written under flock with monotonic `ts`; rows always `applied=false`, `read_only=true`, carry status/pools/freshness, never borrow authority from live flag.
- `internal/dash/dash.go`, `internal/dash/db_read_enable.go`, `internal/dash/db_read_shadow.go`, `cmd/bridge/dash.go`: wire marker/ledger/date override, report real applied state, update log/comments/summary flag.
- New tests `internal/dash/db_read_cutover_test.go`: date gate, marker 0600, rollback clear, malformed fail-closed, ledger monotonic/observe-only, Refresh integration, invalid date fail-closed.
- Scripts:
  - `scripts/lib/dash_cutover_fixture.sh`: fresh observed-empty provider-status + events input so legacy side is observed zero (not missing UNKNOWN); waits for ledger row after `/healthz`.
  - `scripts/verify-dash-cutover-applied.sh`: simulate review date `2026-12-28` for fixture dash; expects applied=true + marker integrity OK.
  - `scripts/verify-dash-shadow-diff-convergence.sh`: prints ledger-backed `window_stats`.
  - `scripts/acceptance-dash-collect-postdeploy-20261221.sh`: adds `--systemd-dir DIR` to compare service/timer byte-for-byte with `deploy/systemd/` and report `systemd.<unit>` PASS/FAIL/UNKNOWN.
  - `scripts/verify-collect-cron-freshness.py`: adds `--systemd-dir DIR` (`scheduler=systemd`, both units checked, no `cron` key) while preserving cron behavior.
  - `scripts/verify-collect-dash-timer-solidify.sh`: contract wording updated (still requires timer form verifiers accept `--systemd-dir`).
- Docs: `docs/dash-db-read-shadow-20261221.md` cutover evidence wiring section; `docs/lifecycle-registry.md` register new env vars and update shadow row refs/evidence.

## Verification / smoke (real module, real startup, real rows)

### Module smoke: collect-dash real rows + dash real startup + marker/ledger

Exact commands (isolated fixture, binary built by `GOMAXPROCS=4 go build -o /tmp/dashtimer-resume/bridge-final ./cmd/bridge`, build rc=0):

```sh
bash /tmp/dashtimer-resume/smoke.sh
# inside:
/tmp/dashtimer-resume/bridge-final db collect-dash -once -json -db "$fixture/bridge.db" \
  -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
  -sessions "$fixture/sessions.jsonl"
# then dash:
HOME=... BRIDGE_STATE_DIR=... BRIDGE_DASH_DB_READ_ENABLE=1 DASH_DB_READ_NOW_DATE=2026-12-28 \
  /tmp/dashtimer-resume/bridge-final dash -listen 127.0.0.1:$port ... \
  -provider-status-dir "$fixture/provider-status" -events-file "$fixture/sessions.jsonl" \
  -bridge-db "$fixture/bridge.db" -legacy-sqlite-reads \
  -dash-db-read-shadow-ledger "$ledger"
curl -fsS "http://127.0.0.1:$port/api/state?full=1"
```

Verbatim result (secrets redacted: none present), **rc=0**:

```text
collect_rc=0 stdout={..."ok": true, "leases": {"present": true, "rows": 5, "live_rows": 5, ...}}
table_rows dash_snapshots=1
table_rows source_observations=4
table_rows pool_watermark=4
table_rows leases=5
dash_pid=68222 port=49415
api_state_db_read_shadow applied=True read_only=True status=match pools={'colab': 'match', 'kaggle': 'match', 'local': 'match'}
marker path=/tmp/dashtimer-resume/smoke/home/.local/state/bridge/dash-db-read-applied.json mode=0600 exists=True
marker applied=True reason=enabled version=1
ledger path=/tmp/dashtimer-resume/smoke/dash-db-read-shadow.jsonl mode=0600 rows=2 last_applied=False last_read_only=True last_status=match
dash_log_line=dash: db-read-shadow applied=true status=match colab=match fresh=ok kaggle=match fresh=ok local=match fresh=ok
```

### Verifier scripts (GREEN, all rc=0)

```sh
BRIDGE_BIN=/tmp/dashtimer-resume/bridge-final bash scripts/verify-dash-cutover-applied.sh
BRIDGE_BIN=/tmp/dashtimer-resume/bridge-final bash scripts/verify-dash-shadow-diff-convergence.sh
BRIDGE_BIN=/tmp/dashtimer-resume/bridge-final bash scripts/verify-collect-dash-timer-solidify.sh
```

Results (verbatim key lines):

```text
verify-dash-cutover-applied.sh rc=0:
  shadow_integrity=OK applied=True read_only=True status=match pools=3
  marker_integrity=OK applied=True reason=enabled
  PASS applied=true and marker present
  APPLIED_VERIFY_RC=0

verify-dash-shadow-diff-convergence.sh rc=0:
  shadow_integrity=OK applied=False read_only=True status=match pools=3
  snapshot_status=match pools={"colab": "match", "kaggle": "match", "local": "match"}
  ledger_integrity=OK rows=1
  window_stats rows=1 ts_first=1797975961021 ts_last=1797975961021 statuses=['match'] all_match=True
  PASS shadow converged to match
  DIFF_VERIFY_RC=0

verify-collect-dash-timer-solidify.sh rc=0:
  unit_integrity=OK timer_keys=6 service_ExecStart_single=1
  PASS systemd.bridge-collect-dash.service bridge-collect-dash.service matches repo source
  PASS systemd.bridge-collect-dash.timer bridge-collect-dash.timer matches repo source
  production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
  TIMER_VERIFY_RC=0
```

### Timer form freshness on real collected rows (GREEN)

```sh
bash deploy/collect-dash-cron/install.sh --ensure --systemd-dir /tmp/dashtimer-resume/smoke/systemd --log /tmp/dashtimer-resume/smoke/collect.log --no-activate
python3 scripts/verify-collect-cron-freshness.py --systemd-dir /tmp/dashtimer-resume/smoke/systemd --db /tmp/dashtimer-resume/smoke/fixture/bridge.db --max-age 900
```

Result **rc=0** (`install_rc=0`, `freshness_systemd_rc=0`):

```text
systemd: installed path=/tmp/dashtimer-resume/smoke/systemd bridge-collect-dash.service=installed bridge-collect-dash.timer=installed
db: ok path=/tmp/dashtimer-resume/smoke/fixture/bridge.db
components: ok rows=0 observed_rows=0 revision=1 age=10.096s
leases: ok rows=5 observed_rows=5 revision=1 age=10.096s
sessions: ok rows=0 observed_rows=0 revision=1 age=10.096s
events: ok rows=0 observed_rows=0 revision=1 age=10.096s
supply(keeper): ok table=pool_watermark rows=4 age=10.095s
RESULT: PASS
```

### Tests / checks (all rc=0)

- `GOMAXPROCS=4 go test ./internal/dash ./internal/fslock -count=1` -> ok
- `GOMAXPROCS=4 go test ./cmd/bridge -count=1` -> ok
- `GOMAXPROCS=4 go vet ./internal/dash ./cmd/bridge` -> ok
- `python3 deploy/test_collect_dash_cron_install.py` -> Ran 21 tests OK
- `python3 scripts/validate-lifecycle-registry.py` -> `GREEN ... rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8`
- `bash -n` on modified shell scripts + `python3 -m py_compile scripts/verify-collect-cron-freshness.py` -> ok

## Registration sidecar checklist

- **registry**: updated — `docs/lifecycle-registry.md` adds `BRIDGE_DASH_DB_READ_MARKER`, `BRIDGE_DASH_DB_READ_SHADOW_LEDGER`, `DASH_DB_READ_NOW_DATE`; updates `dash-db-read-shadow` row (marker/ledger/verifier refs, applied semantics).
- **env**: added 3 env surfaces above plus existing CLI flags `-dash-db-read-marker`, `-dash-db-read-shadow-ledger`; no compose env changes needed (both optional, ledger off by default, marker default path, date override fail-closed; none are deployment-required).
- **dual-write**: marker uses atomic temp+fsync+rename+chmod 0600 under flock; ledger appends JSONL under flock with monotonic ts and always `applied=false/read_only=true`; shadow report remains observe-only while explicit unified-switch path is unchanged; no second DB writer and no SQLite dual-write.
- **conflict**: none — new files `internal/dash/db_read_cutover{,_test}.go`; registry edits additive on latest base; earlier cherry-pick registry conflict resolved additively; `git diff --check` clean.
- **schema**: none — no SQLite schema/migration/table change; new persistence is sidecar marker JSON + optional JSONL ledger only.

## New issues

None new requiring `lane_notify`. Known sandbox limitation (not new): production host scheduler activation state is UNKNOWN because the lease has no systemd bus; verified via isolated unit install + real verifier acceptance on real rows instead. No PASS is claimed for production scheduler activation.

DASH-CUTOVER-TIMER-SOLIDIFY-DONE
