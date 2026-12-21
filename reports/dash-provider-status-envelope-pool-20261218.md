# dash provider_status 聚合信封缺池（5929）

- 分支：`fix/dash-provider-status-envelope-pool-20261218`
- 基线：beta `385d5b56af65169f3060c2e27af9aa2690d6ba0e`（ls-remote 核）
- 代码提交：`8baacd964744862bbb857546987b0fde9752725b`
- 隔离目录：`/work/bridge-lane-dashpool-f4add6`

## 基线核对（不重复 ef211d0）

`git ls-remote origin refs/heads/beta` 返回 `385d5b56af65169f3060c2e27af9aa2690d6ba0e`。
beta 头已包含 `internal/dash/provider_status_envelope_test.go` 与
`buildDataSources` 的期望池降级逻辑（ef211d0 信封工作已合 beta），因此未重复
实现该修复。

普通场景已在 beta 上用真 dash `/api/state` 复核：`provider-status/colab.json`
缺失、仅 `kaggle.json` 时，聚合为 `provider_status=no_data`（`missing=colab`），
并有 `provider_status.colab=no_data`，概览 Colab 池 `sessions_status=no_data`、
`data_source_missing=true`。

## 本次剩余缺口与修复

- 现象：当某个期望池只是通过其它 provider 文件（例如 `kaggle.json`）里的
  backend 归属命中时，聚合可以因真实观测为 `ok`，但明细只有
  `provider_status.kaggle`，没有规范的 `provider_status.colab` 条目。
- 修复：`buildDataSources` 对期望池固定输出规范条目。命中时输出 `ok` 并带
  真实年龄；未命中时维持 `no_data`。聚合缺池降级逻辑不变。
- 失败先行：新增
  `TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend`，修复前
  失败（`缺数据源信封 "provider_status.colab"`），修复后通过。

## 测试（真跑）

| 命令 | 结果 |
|---|---|
| `go test ./internal/dash -run '^TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend$' -count=1 -v -timeout 120s` | 修复前 `--- FAIL`（rc=1，缺 `provider_status.colab`）；修复后 `--- PASS`，`ok ... 1.475s` |
| `go test ./internal/dash -run 'TestProviderStatusEnvelope\|TestRefreshDataSource\|TestDataSourceEnvelope' -count=1 -timeout 180s` | `ok github.com/stickland1101/bridge/internal/dash 13.714s`（rc=0） |
| `go test ./internal/dash -count=1 -timeout 360s` | `FAIL`：`TestTwoPassiveDashboardsLeaveStateUntouched`。该失败在干净 beta 基线（stash 本改动后）同样复现，非本改动引入；见“新问题”。 |

## 冒烟（模块 dash，真启动 + 真接口）

统一命令模板（`$ROOT=/tmp/lane-dashpool-f4add6`，每次都真启动 `bridge dash`，
等待后请求 `/api/state?full=1`，再杀进程）：

```bash
HOME=$S/home $BIN dash -listen 127.0.0.1:$PORT -interval 1 -history 5 \
 -config $S/backends.json -provider-status-dir $S/provider-status \
 -colab-lease $S/colab-lease.json -kaggle-lease "" -modelscope-lease "" -modelscope-cn-lease "" -modelscope-ai-lease "" \
 -sched "" -leases "" -colab-control "" -colab-health "" \
 -queue-state "" -tasks "" -exec-queue "" -lane-queue "" \
 -bridge-db "" -lane-ledger-db "" -relay-control "" -relay-status "" \
 -executors "" -executor-dead "" -proxy-status "" -placement "" \
 -events-file "" -logs-file "" -admin-file "" -state "" \
 -device-state "" -enroll-store "" -executor-config "" -agents=false \
 -bridge-db-socket "" -executor-telemetry-db "" \
 -snapshot-state-dir $S/home/state -snapshot-inbox $S/home/inbox -snapshot-transcripts $S/home/transcripts
curl -s -o $S/state.json -w 'HTTP %{http_code}\n' "http://127.0.0.1:$PORT/api/state?full=1"
```

1. 普通缺失场景（`BIN=bridge`，`S=smoke-plain-fixed`，`PORT=18768`，
   `provider-status/` 只有正常 `kaggle.json`）：`HTTP 200`；原文摘要：
   `provider_status=no_data observed=true age_s=60 detail="providers=kaggle backends=1 missing=colab"`；
   `provider_status.kaggle=ok`；
   `provider_status.colab=no_data observed=false age_s=absent detail="provider-status/colab.json 不存在（缺失=No Data，不按 0；...)"`；
   概览 `colab: sessions_status=no_data data_source_missing=true`，`kaggle: ok`。
2. 相邻缺口修复前（`BIN=bridge-prefix`，`S=smoke-edge-prefix`，`PORT=18766`，
   `kaggle.json` 内 backend 名为 `colab-a`）：`HTTP 200`；只有
   `provider_status=ok`、`provider_status.kaggle=ok`，**无** `provider_status.colab`。
3. 相邻缺口修复后（`BIN=bridge`，`S=smoke-edge-fixed`，`PORT=18767`，同 2 的夹具）：
   `HTTP 200`；新增
   `provider_status.colab=ok observed=true age_s=60 detail="provider-status 池 colab 经 provider/文件/backend 归属观测（缺失=No Data，不按 0）"`。

## 新问题

- 全量 `internal/dash` 测试中的 `TestTwoPassiveDashboardsLeaveStateUntouched`
  在 beta 基线也失败：Relay 执行端源为 `Stale`，独立观测对账因此
  `Degraded`。证据：`go test ./internal/dash -run '^TestTwoPassiveDashboardsLeaveStateUntouched$' -count=1 -timeout 150s`
  → `--- FAIL`（本改动 stash 后仍失败，rc=1）。影响：全量包测试非绿，与本
  lane 信封改动无关。建议：单独 lane 检查 relay-status 新鲜度/夹具时序。
- 无其它新问题。

`DASH-PROVIDER-STATUS-ENVELOPE-POOL-DONE`
