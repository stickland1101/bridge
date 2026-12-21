# laneq status + isolated shadow evidence (2026-12-19)

- Branch: `fix/laneq-status-shadow-evidence-20261219`
- Baseline: `fix/laneq-cutover-unknown-resolve-20261219` @ `1099872`
- Commits: `f47b4ee` (status + shadow evidence runner), `a9add45` (end-to-end loopback shadow sink in runner)
- Settlement: **settled, pending merge** (no push to `main`/`beta`, no merge)
- Marker: `LANEQ-STATUS-SHADOW-EVIDENCE-DONE`

## Gate0

Positively verified before writing in the isolated checkout `/work/bridge-laneq1033-r2`:

- `origin` = broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` covers `https://github.com/` and `git@github.com:`
- `git ls-remote` through broker succeeded; lease/capability env present (values not logged)
- `df` on `/work` ≈ 107G available (>= 20G)
- isolated directory under `/work` plus session temp scratch; production state paths never touched

## Fail-first -> green

### `bridge laneq status`

Baseline `1099872` binary, exact command:

```
/tmp/laneq1033-r2.7LAxeL/bridge-baseline laneq status
```

Output (first line, rc=2; followed by old usage without `status`):

```
未知 laneq 子命令 "status"
```

After implementation, missing files still fail non-zero with explicit `no_data` (rc=1, no files created):

```
status: no_data
queue: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-queue.db total=0 queued=0 granted=0 dispatched=0 completed=0 cancelled=0 expired=0 failed=0 unknown=0 depth=0 max_depth=26 paused=false pause_reason=- refill_pending=false refill_requested_at_ms=0 last_refill_at_ms=0
dispatch_ledger: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-dispatch.jsonl lines=0 malformed=0 started=0 accepted=0 settled=0 abandoned=0 receipt=0 duplicate=0 open_started=0 violations=0
sink_ledger: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-sink.jsonl records=0 malformed=0 non_shadow=0 shadow_ok=0 lock_acquired=0
```

rc=1, `missing_paths_created=false`.

### `scripts/laneq-shadow-cutover-acceptance.sh` without isolated evidence

Baseline script on explicit non-provisioned isolated paths:

```
PASS    gate0                            host=23cf33e1fc8d root=/work/bridge-laneq1033-r2 base=/work/bridge lease=set broker_host=code.stickland.top insteadof_github=yes avail_work_kb=106318724 (>=20971520)
PASS    contract.serve_wiring            compose profile laneq + entrypoint + Dockerfile + systemd shadow/loopback wiring present
PASS    contract.serve_fail_closed       shadow guards + loopback-only + token-env + dispatcher Check before SQLite Open
PASS    contract.single_instance         serve holds <queue>.serve.lock with flock and exits 2 on a second owner
PASS    contract.pause_rollback          persisted Pause/Resume + tick-level and per-claim pause recheck + rollback tests
PASS    contract.health_shutdown         sink/serve health exposed and parsed; owner/serve/sink emit shutdown markers
PASS    contract.regression_tests        isolation/health/pause/deploy regression tests present
PASS    runtime.queue_isolation          isolated queue path=/tmp/laneq1033-r2.7LAxeL/missing-queue.db
UNKNOWN runtime.keeper_backup_tickets    queue DB not provisioned: /tmp/laneq1033-r2.7LAxeL/missing-queue.db
UNKNOWN runtime.pause_rolled_back        queue DB not provisioned: /tmp/laneq1033-r2.7LAxeL/missing-queue.db
UNKNOWN runtime.refill_within_1min       queue DB not provisioned: /tmp/laneq1033-r2.7LAxeL/missing-queue.db
PASS    runtime.ledger_isolation         isolated dispatch ledger path=/tmp/laneq1033-r2.7LAxeL/missing-dispatches.jsonl
UNKNOWN runtime.double_dispatch_zero     dispatch ledger not provisioned: /tmp/laneq1033-r2.7LAxeL/missing-dispatches.jsonl
PASS    runtime.sink_isolation           isolated sink ledger path=/tmp/laneq1033-r2.7LAxeL/missing-sink.jsonl
UNKNOWN runtime.shadow_sink_evidence     sink ledger not provisioned: /tmp/laneq1033-r2.7LAxeL/missing-sink.jsonl

SUMMARY pass=10 fail=0 unknown=5
DECISION: NO-GO (fail=0 unknown=5)
```

rc=2.

After implementation, with real isolated synthetic shadow evidence:

```
SUMMARY pass=15 fail=0 unknown=0
DECISION: GO (pass=15 fail=0 unknown=0)
```

rc=0.

## Implementation

- `bridge laneq status` (`cmd/bridge/laneq_status.go`, `cmd/bridge/laneq.go`): read-only CLI; flags `-db`, `-ledger`, `-sink-ledger`, `-json`; statuses `ok` / `no_data` / `invalid`; missing data exits 1 without creating files. Added to usage/help and subcommand dispatch.
- `internal/lanequeue/status.go`: read-only SQLite (`mode=ro`) queue stats, pause state and refill pending/requested/last timestamps; missing database returns `no_data` without creating it.
- `internal/dispatch/status.go`: read-only rotated (`.1`) + current dispatch JSONL scan; counts started/accepted/settled/abandoned/receipt/duplicate, open starts, malformed lines and duplicate-open/external-id violations.
- `internal/laneqsink/status.go`: read-only sink JSONL accounting; counts shadow-ok, non-shadow, malformed and lock-acquired records; missing/empty ledger returns `no_data`.
- `internal/laneqshadow/runner.go` + `cmd/laneq-shadow-evidence`: isolated synthetic runner under `os.TempDir()` only (refuses non-temp and production/shared prefixes, symlinks, existing non-dir):
  - synthetic queue/ledger/sink, model bindings, prompt root, lock root and HTTP sink bound to ephemeral `127.0.0.1:0`, closed before return; never starts `serve`;
  - enqueues 2 flow tickets; capacity=1 dispatches A only; pause + complete A marks refill pending; paused tick dispatches zero; resume rolls back pause; delayed `Refill` dispatches B exactly once with latency <= 60s;
  - sends synthetic dispatches through the real loopback shadow sink; duplicate claim probe and duplicate HTTP POST with same dispatch id replay memoized result with no extra started row or sink record;
  - leaves >= `MinBackup` (default 6) ready standby queued tickets (first depends on completed A).
- `scripts/laneq-shadow-evidence-run.sh`: creates session temp dir, runs runner, then runs cutover acceptance against explicit isolated `BRIDGE_LANE_QUEUE` / `BRIDGE_DISPATCH_LEDGER` / `BRIDGE_LANE_SINK_LEDGER` with `BRIDGE_LANE_SINK_MODE=shadow` and unsets production/unified/real-mode env.
- Tests: `internal/laneqshadow/runner_test.go`, `cmd/bridge/laneq_status_test.go`.

## Tests

All commands run in `/work/bridge-laneq1033-r2`:

- `go test ./internal/lanequeue ./internal/laneqsink ./internal/dispatch ./internal/laneqshadow -count=1` -> PASS, rc=0
- `go test ./cmd/bridge -count=1` -> PASS (`ok github.com/stickland1101/bridge/cmd/bridge 57.738s`), rc=0
- `python3 deploy/test_laneq_deploy_owner.py -v` -> `Ran 11 tests ... OK`, rc=0
- `bash -n scripts/laneq-shadow-evidence-run.sh scripts/laneq-shadow-cutover-acceptance.sh` -> rc=0
- `git diff --check` -> rc=0

## Smoke (real binary + acceptance script)

Module / entry points: `cmd/bridge` (`bridge laneq help`, `bridge laneq status`), `cmd/laneq-shadow-evidence` (isolated runner), `scripts/laneq-shadow-evidence-run.sh` -> `scripts/laneq-shadow-cutover-acceptance.sh`.

Exact commands (run in `/work/bridge-laneq1033-r2`, smoke dir `/tmp/laneq1033-r2.7LAxeL/smoke`):

```
go build -o /tmp/laneq1033-r2.7LAxeL/smoke/bridge ./cmd/bridge
/tmp/laneq1033-r2.7LAxeL/smoke/bridge laneq help
/tmp/laneq1033-r2.7LAxeL/smoke/bridge laneq status -db /tmp/laneq1033-r2.7LAxeL/smoke/missing-queue.db -ledger /tmp/laneq1033-r2.7LAxeL/smoke/missing-dispatch.jsonl -sink-ledger /tmp/laneq1033-r2.7LAxeL/smoke/missing-sink.jsonl
KEEP=1 bash scripts/laneq-shadow-evidence-run.sh
/tmp/laneq1033-r2.7LAxeL/smoke/bridge laneq status -db <isolated-evidence>/queue.db -ledger <isolated-evidence>/dispatches.jsonl -sink-ledger <isolated-evidence>/sink.jsonl
```

`laneq help` rc=0 (full output):

```
用法: bridge laneq <enqueue|list|cancel|complete|pause|resume|status|serve|inbox-wake|sink|sink-log> [flags]

enqueue  -dispatch-id ID -agent TYPE -dir DIR [-prompt TEXT|-prompt-file F|-prompt-ref REF]
         [-env-tier prod|staging|backtest] [-lane-id ID]
         [-model M] [-priority N] [-est-mb N] [-backend NAME] [-ttl 45m] [-deadline RFC3339]
		 [-task-class CLASS] [-depends-on ID[,ID...]]
list     [-state STATE] [-limit 30] [-json]
cancel   <ticket_id|dispatch_id> [-reason TEXT] [-json]
complete <ticket_id|dispatch_id> [-detail TEXT] [-json]
pause    [-pause-reason TEXT] [-json]
resume   [-resume-reason TEXT] [-json]
status   [-db FILE] [-ledger FILE] [-sink-ledger FILE] [-json]
         只读汇总队列/暂停/补位/dispatch账本/sink shadow证据；缺失数据报 no_data 并非零退出
serve    [-once] [-interval 3s] [-dispatch-url URL] [-dispatch-token-env ENV]
         [-config backends.json] [-max-depth 26] [-max-backtest-depth 4]
         [-max-batch 64] [-dispatched-ttl 45m] [-json] [-quiet]
         [-inbox-root DIR] [-inbox-watermark FILE] [-inbox-debounce 60s]
         [-settle=true] [-settle-transcripts DIR]
         [-settle-after 10m] [-settle-zombie-after 90m]
         [-settle-spawn-after 15m] [-settle-blocked-grace 60m]
         [-settle-tail-bytes 262144] [-settle-max-tickets 64]
inbox-wake [-poll] [-json] [-inbox-root DIR] [-inbox-watermark FILE] [-inbox-debounce 60s]
         只读查看 lane inbox 唤醒状态（水位/最近事件/待唤醒）；-poll 执行一次轮询并落盘水位
serve 的 -settle 在每次 tick 用 inbox+转录证据自动终结 dispatched 票据；pause 只停派发不停结算。
sink     [-sink-listen 127.0.0.1:8791] [-sink-mode shadow|real] [-sink-paused]
         [-sink-ledger FILE] [-sink-models FILE] [-sink-token-env ENV]
         [-sink-codeg-base-url URL] [-sink-codeg-token-env ENV]
         [-sink-settings P1,P2] [-sink-prompt-root DIR] [-sink-lock-root DIR]
         内嵌 lane 派发接收端；默认 shadow 不碰设置/不调 codeg；real 必须显式 -sink-mode real
sink-log [-sink-ledger FILE] [-sink-log-limit 30] [-json]
         查询 sink 记账（不打印 token/任务全文，只显示 dispatch_id/前 80 字/字节数）

默认文件: /tmp/.local/state/bridge/lane-queue.db
派发 token 只从环境变量读取，不落盘、不打印。serve 默认 fail-closed：
没有端点或 token 时拒绝启动。队列满时 enqueue 以退出码 3 表示 429 语义。
```

Missing-status smoke rc=1:

```
status: no_data
queue: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-queue.db total=0 queued=0 granted=0 dispatched=0 completed=0 cancelled=0 expired=0 failed=0 unknown=0 depth=0 max_depth=26 paused=false pause_reason=- refill_pending=false refill_requested_at_ms=0 last_refill_at_ms=0
dispatch_ledger: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-dispatch.jsonl lines=0 malformed=0 started=0 accepted=0 settled=0 abandoned=0 receipt=0 duplicate=0 open_started=0 violations=0
sink_ledger: status=no_data path=/tmp/laneq1033-r2.7LAxeL/smoke/missing-sink.jsonl records=0 malformed=0 non_shadow=0 shadow_ok=0 lock_acquired=0
```

Acceptance smoke `KEEP=1 bash scripts/laneq-shadow-evidence-run.sh` rc=0 (verbatim; synthetic-only paths/tokens, no real credentials):

```
shadow_evidence_dir=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X
SHADOW_EVIDENCE_OK dir=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X
paths queue=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/queue.db dispatch_ledger=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/dispatches.jsonl sink_ledger=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/sink.jsonl
tickets ready_standby=6 queued_standby=6 dispatched=2 min_backup=6
pause pause_ticks_blocked=1 pause_rolled_back=true
refill triggered=true latency_ms=53
dispatch_ledger lines=6 open_started=1 duplicate_claims_blocked=1
sink records=2 shadow_ok=2 duplicate_posts=1 duplicate_records=0
PASS    gate0                            host=23cf33e1fc8d root=/work/bridge-laneq1033-r2 base=/work/bridge lease=set broker_host=code.stickland.top insteadof_github=yes avail_work_kb=106443032 (>=20971520)
PASS    contract.serve_wiring            compose profile laneq + entrypoint + Dockerfile + systemd shadow/loopback wiring present
PASS    contract.serve_fail_closed       shadow guards + loopback-only + token-env + dispatcher Check before SQLite Open
PASS    contract.single_instance         serve holds <queue>.serve.lock with flock and exits 2 on a second owner
PASS    contract.pause_rollback          persisted Pause/Resume + tick-level and per-claim pause recheck + rollback tests
PASS    contract.health_shutdown         sink/serve health exposed and parsed; owner/serve/sink emit shutdown markers
PASS    contract.regression_tests        isolation/health/pause/deploy regression tests present
PASS    runtime.queue_isolation          isolated queue path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/queue.db
PASS    runtime.keeper_backup_tickets    ready standby tickets=6 want>=6
PASS    runtime.pause_rolled_back        queue_paused=0
PASS    runtime.refill_within_1min       latest refill latency_ms=53 limit_ms=60000 last_refill_age_ms=346
PASS    runtime.ledger_isolation         isolated dispatch ledger path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/dispatches.jsonl
PASS    runtime.double_dispatch_zero     lines=6 malformed=0 violations=0 open_started=1
PASS    runtime.sink_isolation           isolated sink ledger path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/sink.jsonl
PASS    runtime.shadow_sink_evidence     records=2 shadow_ok=2 want>=1 non_shadow=0 malformed=0

SUMMARY pass=15 fail=0 unknown=0
DECISION: GO (pass=15 fail=0 unknown=0)
shadow_evidence_acceptance_rc=0
KEEP=1 evidence_dir=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X
```

Real binary `laneq status` against the generated isolated evidence rc=0:

```
status: ok
queue: status=ok path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/queue.db total=8 queued=6 granted=0 dispatched=1 completed=1 cancelled=0 expired=0 failed=0 unknown=0 depth=6 max_depth=64 paused=false pause_reason=- refill_pending=false refill_requested_at_ms=1797650584748 last_refill_at_ms=1797650584801
dispatch_ledger: status=ok path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/dispatches.jsonl lines=6 malformed=0 started=2 accepted=2 settled=1 abandoned=0 receipt=0 duplicate=1 open_started=1 violations=0
sink_ledger: status=ok path=/tmp/.pi/agent/sessions/tmp/laneq-shadow-evidence.CJPp9X/sink.jsonl records=2 malformed=0 non_shadow=0 shadow_ok=2 lock_acquired=2
```

`-json` variant also exited rc=0 with `"ok": true, "status": "ok"` and the same queue/pause/refill/ledger/sink values.

## New issues

No new blocking issues found. Existing non-blocking follow-ups unchanged: `serve` single-instance currently has static contract coverage rather than a Go-level process test; paused healthcheck vs autoheal operational policy remains for deploy owners. No real credential/token was logged or written by the runner or smoke.

LANEQ-STATUS-SHADOW-EVIDENCE-DONE
