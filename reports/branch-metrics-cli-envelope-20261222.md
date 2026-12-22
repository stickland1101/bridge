# Branch metrics CLI envelope: 403 失败仓不得显示 remote=fresh

BRANCH-METRICS-CLI-ENVELOPE-DONE

- repo: `bridge`
- branch: `fix/branch-metrics-cli-envelope-20261222`
- base: `fix/branch-metrics-dash-r2-20261222` @ `c09b0846`
- audit: 7874 退回，修复项 7932
- status: 已结算，待合并（未合并前不算完成）

## 现象与根因

`bridge branch metrics reconcile/show` 对 `ls-remote` 返回 HTTP 403 的仓库仍显示
`remote=fresh`。两条路径叠加：

1. `Evaluate` 在本次观察失败时沿用上一行计数，却用上一行的时间戳重新算成
   `fresh`（最近成功过就会“复活”）。
2. `Refresh` 只按 `remote_observed_at_ms > 0` 重算，丢掉已存的失败状态；CLI
   `show` 和 dash 都走这条读路径。

## 失败夹具（先写，后修）

先加 403 现网形态夹具：

- `internal/branchmetrics/model_test.go: TestFailedReobserveWithRecentRowIsNeverFresh`
- `internal/branchmetrics/service_test.go: TestReconcile403DoesNotStoreFreshRemoteEnvelope`
- `cmd/bridge/branch_metrics_test.go: TestBranchMetricsShowKeepsFailedRemoteUnknown`

403 原文形态（broker 拒绝，git 退出 128）：

```
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git/': The requested URL returned error: 403
```

修复前夹具原始失败输出：

```
--- FAIL: TestFailedReobserveWithRecentRowIsNeverFresh (0.00s)
    model_test.go:155: failed 403 reobserve reported fresh remote: {Source:ls-remote Status:fresh ObservedAtMS:0x... AgeS:0x... MaxAgeS:300}
FAIL
FAIL	github.com/stickland1101/bridge/internal/branchmetrics
```

## 修复

- 失败重观察：`RemoteFreshness` 固定为 `UNKNOWN`，不再按旧时间戳算 fresh；
  保留最后成功观察的时间戳/age 供排障，计数仍沿用 last-known，不写成 0。
- `Refresh`：已记录为 `UNKNOWN` 的信封只更新 age，不会被时间戳升级回 `fresh`。
- manifest 读失败同一处理；manifest 读成功时仍保持 live freshness（不改变
  FIX1 的意图）。
- `detail_json` 保留 `observed=false` 与 `ls_remote_error`（含 403 原文）。

## 登记面清单

| 面 | 位置 | 修复后行为 |
| --- | --- | --- |
| CLI 文本 | `bridge branch metrics show` | 403 仓 `remote=unknown`，计数保留 |
| CLI reconcile JSON | `Result.metrics[].remote_freshness` | `status=unknown`；`errors[]` 保留 403 |
| CLI show JSON | `repos[].remote_freshness` | `status=unknown`，`observed_at_ms` 为最后成功时间 |
| 持久行 | `branch_metrics.remote_freshness` / `remote_observed_at_ms` | 存 `unknown` + 最后成功时间戳，不存伪 fresh |
| dash | `internal/dash/branch_metrics.go` | 同一 `MetricsFromRow -> Refresh` 路径，不再复活 fresh |
| keeper | `keeperFields` | 未新增 pointer；UNKNOWN 不产生虚假 keeper 告警 |
| 测试 | model/service/cmd bridge | 403 夹具、DB 往返、CLI 文本与 JSON 信封 |

## 冒烟

模块：`internal/branchmetrics`、`internal/bridgedb`、`internal/dash`、`cmd/bridge`。

```
$ go test ./internal/branchmetrics ./internal/bridgedb ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/branchmetrics	0.175s
ok  	github.com/stickland1101/bridge/internal/bridgedb	9.197s
ok  	github.com/stickland1101/bridge/internal/dash	15.910s
rc=0

$ go test ./cmd/bridge -run TestBranchMetricsShowKeepsFailedRemoteUnknown -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	0.106s
rc=0
```

真 CLI：同一 checkout 先成功观察一次，再把 origin 换成返回 403 的 broker 仓，
跑真实二进制（不是 unit/build 代替关键路径）。

```
$ go build -o /tmp/bm-smoke-364e790d/bridge ./cmd/bridge
rc=0

$ /tmp/bm-smoke-364e790d/bridge branch metrics reconcile -db smoke.db -repos "bridge=/tmp/bm-smoke-364e790d/repo" -every 0 -json
# 第一次 origin 指向本地 bare 仓：rc=0，remote_freshness.status=fresh

# 第二次 origin 改为 https://code.stickland.top/.../bridge-does-not-exist-364e790d.git
$ /tmp/bm-smoke-364e790d/bridge branch metrics reconcile -db smoke.db -repos "bridge=/tmp/bm-smoke-364e790d/repo" -every 0 -json
rc=0
  "errors": [
    "bridge: ls-remote: fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-does-not-exist-364e790d.git/': The requested URL returned error: 403"
  ],
  "remote_freshness": {"source":"ls-remote","status":"unknown","observed_at_ms":1797943855024,"age_s":7,"max_age_s":300}

$ /tmp/bm-smoke-364e790d/bridge branch metrics show -db smoke.db -repos bridge -json
rc=0
  "remote_freshness": {"source":"ls-remote","status":"unknown","observed_at_ms":1797943855024,"age_s":8,"max_age_s":300}

$ /tmp/bm-smoke-364e790d/bridge branch metrics show -db smoke.db -repos bridge
rc=0
bridge remote=unknown manifest=fresh total=1 in_flight=0 pending_merge=0 oldest=UNKNOWN merged_not_deleted=0 orphans=0 over_sla=0 recreate=0 keeper="" pointer=""
```

## 新问题

无。

## 结论

403 失败仓在 reconcile 结果、CLI show、dash 读路径均为 `UNKNOWN`，失败原文保留
在 `detail_json`/`errors`；不再以旧时间戳伪装 `fresh`。分支已推 fix 支，待合并。
