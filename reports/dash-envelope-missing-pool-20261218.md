# dash provider_status 聚合信封缺池核验（DASH-ENVELOPE-MISSING-POOL-DONE）

- Lane: `fix/dash-envelope-missing-pool-20261218`
- 基线/当前 beta: `origin/beta` = `65208da21688f136c16b04a421bf3e0fc0005288`（`git ls-remote` 自核）
- 隔离目录: `/tmp/lane-dash-envelope-missing-pool-20261218`
- 结论: beta 现头已包含本项聚合信封层修复，未重复修改业务代码；本分支只提交核验/取证报告。
- 迁移说明: 本 lane 经历多次网关会话迁移；旧主机 `/tmp` 隔离目录和未提交产物无法确认保留。已先将 checkpoint 分支推到远端 `65208da`；文内测试/冒烟是在同一 beta 提交 `65208da` 上真实执行后记录（迁移前执行，结果原文在此保留）。

## 1. beta 已含修复核对（不重复实现）

命令与结果：

```
git merge-base --is-ancestor ef211d0 HEAD   # rc=0
git merge-base --is-ancestor 8baacd9 HEAD   # rc=0
git log -1 --oneline ef211d0  # ef211d0 fix(dash): degrade provider_status envelope when expected pool missing
git log -1 --oneline 8baacd9  # 8baacd9 fix(dash): always emit canonical provider_status pool entries
```

`internal/dash/data_envelope.go` 的 `buildDataSources` 已实现：
- 期望池固定为 `colab`/`kaggle`，任一缺失时聚合 `provider_status` 信封降级为 `no_data`，`detail` 带 `missing=<pool>`；
- 为期望池固定输出规范 `provider_status.<pool>` 明细条目，缺失池为 `expected=true / observed=false / status=no_data / age_s=null`；
- 已观测源保留 `updated_at`/`age_s` 真实新鲜度口径。

本分支未修改任何业务代码，`git diff --stat origin/beta` 仅有本报告文件。

## 2. 缺文件 fixture 先失败（修复前基线）

在隔离 worktree `/tmp/lane-dash-envelope-missing-pool-20261218-prefix` 检出 `ef211d0^`（`4ec3e6c`），拷入现行 fixture 测试 `internal/dash/provider_status_envelope_test.go` 后执行：

```
go test ./internal/dash -run '^TestProviderStatusEnvelopeMissingColabPoolNotOK$' -count=1 -v -timeout 120s
```

结果原文（脱敏，rc=1）：

```
=== RUN   TestProviderStatusEnvelopeMissingColabPoolNotOK
    provider_status_envelope_test.go:61: 缺 colab 池时 provider_status 聚合不得为 ok: {Source:provider_status Label:provider 状态发现 Expected:true Observed:true Status:ok ... Scope:provider-status/<provider>.json 冻结契约：backends 是当前态、events 是历史流；缺失=No Data，不按 0 Detail:providers=kaggle backends=1}
--- FAIL: TestProviderStatusEnvelopeMissingColabPoolNotOK (0.01s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/dash	0.021s
FAIL
```

## 3. 修复后转绿（beta@65208da）

```
go test ./internal/dash -run 'TestProviderStatusEnvelope' -count=1 -v -timeout 180s
```

结果原文（rc=0）：

```
=== RUN   TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend
--- PASS: TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend (0.04s)
=== RUN   TestProviderStatusEnvelopeMissingColabPoolNotOK
--- PASS: TestProviderStatusEnvelopeMissingColabPoolNotOK (0.04s)
=== RUN   TestProviderStatusEnvelopeAllPoolsPresentOK
--- PASS: TestProviderStatusEnvelopeAllPoolsPresentOK (0.04s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.166s
```

## 4. 冒烟（模块 dash，真启动 + 真调用 /api/state）

构建：

```
go build -o /tmp/lane-dash-envelope-missing-pool-20261218/bin/bridge ./cmd/bridge
# build_rc=0
```

Fixture：`provider-status/` 仅写 `kaggle.json`（`updated_at=now-60`），**故意缺 `colab.json`**；`colab-lease.json` 含 active 租约；其余状态全部隔离在会话临时目录。真启动后请求 `/api/state?full=1`。

真启动/请求命令（隔离目录内 `./run-smoke.sh` 执行的主命令，脱敏）：

```
HOME="$S/home" "$BIN" dash -listen 127.0.0.1:18769 -interval 1 -history 5 \
 -procs 0 -state "" -queue-state "" -config "$S/backends.json" \
 -admin-file "" -auth "" -audit-file "$S/audit.jsonl" -logs-file "$S/logsources.json" \
 -events-file "" -placement "" -sched "$S/sched.json" -leases "$S/leases.json" \
 -colab-lease "$S/colab-lease.json" -colab-control "" -colab-health "" \
 -kaggle-lease "" -modelscope-lease "" -modelscope-cn-lease "" -modelscope-ai-lease "" \
 -lease-params "" -tasks "" -exec-queue "" -lane-queue "" \
 -bridge-db "" -lane-ledger-db "" -executor-telemetry-db "" \
 -bridge-db-socket "" -relay-control "" -relay-status "" \
 -executors "" -executor-dead "" -proxy-status "" \
 -provider-status-dir "$S/provider-status" \
 -enroll-store "" -device-state "" -executor-config "" \
 -snapshot-transcripts "$S/transcripts" -snapshot-disk / -snapshot-meminfo /proc/meminfo \
 -snapshot-state-dir "$S/state" -snapshot-inbox "$S/inbox" &
curl -sS -o "$S/state.json" -w '%{http_code}' "http://127.0.0.1:18769/api/state?full=1"
```

结果原文（脱敏，整体 `smoke_rc=0`）：

```
bridge dash 已启动: http://127.0.0.1:18769/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
state_http=200
provider_status_envelopes:
{"source": "provider_status", "status": "no_data", "observed": true, "expected": true, "updated_at": 1797602153, "age_s": 98, "detail": "providers=kaggle backends=1 missing=colab", "scope": "provider-status/<provider>.json 冻结契约：backends 是当前态、events 是历史流；期望池 colab/kaggle 齐全才算 ok，任一缺失=No Data，不按 0"}
{"source": "provider_status.kaggle", "status": "ok", "observed": true, "expected": true, "updated_at": 1797602153, "age_s": 98, "detail": "kind=leased backends=1 events=0 path=/tmp/lane-dash-envelope-missing-pool-20261218/smoke/provider-status/kaggle.json", "scope": "provider-status 单 provider 当前态（backends 去重按 instance_id，events 为历史不参与当前态）"}
{"source": "provider_status.colab", "status": "no_data", "observed": false, "expected": true, "updated_at": null, "age_s": null, "detail": "provider-status/colab.json 不存在（缺失=No Data，不按 0；目录: /tmp/lane-dash-envelope-missing-pool-20261218/smoke/provider-status）", "scope": "provider-status 单 provider 当前态（backends 去重按 instance_id，events 为历史不参与当前态）"}
overview_sessions_status= no_data
overview_data_source_missing_pools= ['colab']
pool colab {"sessions": 0, "sessions_status": "no_data", "sessions_age_s": 0, "data_source_missing": true, "sessions_error": "provider-status/colab.json 不存在，Colab 会话数未知"}
pool kaggle {"sessions": 0, "sessions_status": "ok", "sessions_age_s": 98, "data_source_missing": null, "sessions_error": null}
```

判定：缺 `colab.json` 时聚合信封 `status=no_data`（不得 `ok`）、显式存在 `provider_status.colab`（`no_data`/`observed=false`/`age_s=null`，不伪造 0/年龄）、已观测 `kaggle` 保留真实 `updated_at`/`age_s`；概览 Colab 池显式 `no_data` + `data_source_missing=true`。

## 5. 新问题

无新增阻塞或新发现问题。既有 `reports/dash-provider-status-envelope-pool-20261218.md` 记录的全量包 `TestTwoPassiveDashboardsLeaveStateUntouched` 基线失败非本 lane 引入；本 lane 未改业务代码，本次定向测试与真启动 `/api/state` 冒烟均通过。

`DASH-ENVELOPE-MISSING-POOL-DONE`
