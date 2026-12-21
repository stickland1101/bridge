# bridge agent status 远程 503：逐后端降级（lane bridge-agent-status-20261214）

- 分支：`fix/bridge-agent-status-20261214`（基于 `origin/beta` = `c8d0092`，只推分支，不合入）
- Marker：`BRIDGE-AGENT-STATUS-20261214-DONE`
- 隔离目录：`/work/bridge-agent-status-a89883`；临时目录：`/tmp/lane-bridge-agent-status/`
- 实现提交：`14d15a5`（下方“新头”以 origin 分支实际头为准）

## Gate0（通过）

| 检查 | 事实 | 结论 |
| --- | --- | --- |
| 租约宿主 | `hostname` = `756510241fd7`，非控制面 `hcss-ecs-47d5`（12 位 hex 只作辅助，不作为判据） | PASS |
| `/work` | 存在，隔离目录 `/work/bridge-agent-status-a89883` | PASS |
| staged 凭据 | `/work/gitcred-stage/.git-credentials`（0600）存在，clone 用 `credential.helper='store --file=...'` | PASS |
| 磁盘预检 | `df /work` → 98G 可用（≥20G） | PASS |

零写风险项：未使用 `--no-filter` / `--unshallow` / force push / 匿名 clone。

## 1. 缺陷核实（修复前仍然存在）

聚合路径只有一条：`cmd/bridge/agent.go` 的 `defaultRemoteVerify`，被
`bridge agent status` / `bridge agent load` / `bridge agent reconcile` 共用。

修复前实现（`origin/beta`）：

```go
plan, err := preflight.Choose(ctx, rt, mgr, opts)   // RemoteOnly
if len(plan.Ordered) == 0 {
    return nil, fmt.Errorf("没有可用的远端后端：%s", plan.RejectedText())
}
for _, target := range plan.Ordered { c.Stat(ctx, adapter) } // 顺序、无单后端超时
out, firstErr := verifyAdapters(...)                          // 第一个错当整表错
```

三个系统性成因：

1. `preflight.Choose` 是“派活”逻辑：`!row.OK`（含 relay 503 空载、超时、拒连）
   的后端被 `reject` 掉，**不会进 `Ordered`**。展示用它做枚举，必然让不可达
   后端从表里消失。
2. 全部后端都被剔除时直接返回一个总错误。`bridge agent status` 的 JSON 于是把
   整个 `remote` 字段写成 `"error: 没有可用的远端后端：…503…"`，即“一个 503
   拖垮整表”。
3. `client.Stat` 无按后端超时（`http.Client.Timeout=0`），顺序探测，一个挂死后端
   会阻塞整条 status；且 `verifyAdapters` 把首错返回给调用方，reconcile 遇到它就
   `continue`，连逐后端行都不写回状态文件。

### 对照实验（同一场景，beta vs 本分支）

用 httptest 起两个后端（`good` 正常 / `empty` 回最小 503），在临时 worktree
（`/tmp/lane-bridge-agent-status/evidence-beta`，detach 到 `origin/beta`）跑同一
组用例：

```
A) good+empty: rows=1 err=<nil> rows=[{Backend:good Exists:true}]
B) all-503:    rows=0 err=没有可用的远端后端：empty1: resident unhealthy: relay 健康探活未通过 (http 503); empty2: ... (http 503)
```

- A：503 后端**整行消失**，只剩一个 “ok” 行——面板/CLI 看不到 `empty` 有问题。
- B：**零行 + 一条总错误**，正是报告的“远程 503 拖垮整体”；且耗时约 8s
  （健康去抖 3 次 × 4s 超时）。

修复后同一场景（临时证据用例，未入库）：

```
A) good+empty: rows=2 err=<nil>
   [{good Exists:true} {empty Error:"503 Service Unavailable" Failure:http StatusCode:503}]
B) all-503:    rows=2 err=<nil>        // 每个后端各一行，各自标 503
```

结论：缺陷仍在，已修复；不是重复修改。

## 2. 修复方案（逐后端降级）

- `defaultRemoteVerify` 不再用 `preflight.Choose` 枚举，改为
  `configuredRemoteBackends(rt.Config(), -backend)`：**配置里的全部远端后端**
  （跳过 `local`，保持配置顺序），`-backend` 收窄；未知/本机后端只报配置层错误。
  预检继续服务于派活路径（`defaultRemoteCheck` / artifacts ensure 等），行为未变。
- `probeRemoteAdapters`：逐后端**并发**探测，每后端独立 `remoteProbeTimeout=8s`，
  失败只写自己那行；函数对“单个/部分/全部后端失败”都返回 `nil` error。
  → 行数恒等于配置的远端后端数，整体不再 503/退化成一条错误。
- 失败分类：`agents.RemoteStatus` 新增 `failure`（`http`/`timeout`/`refused`/
  `unreachable`/`decode`，与 `client.Health.Failure` 同值）与 `status_code`；
  超时在文案前加“探测超时: ”，503 带 `status_code=503`。
- `internal/client`：`Stat` 非 200 返回 `*HTTPStatusError{Status,Code,Body}`
  （`Error()` 文案与旧格式一致），新增 `client.FailureOf(err)` 复用既有
  `classifyConnFailure`，杜绝字符串猜状态码。
- 调用方逐后端降级：
  - `bridge agent status`：`remote` 永远是完整行数组，另有
    `remoteTotal/Present/Failed/Missing`；只有配置层错误才写 `error:`。
  - `bridge agent reconcile`：逐后端打印 `REMOTE DEGRADED backend: 原因`，
    可达后端照常 `REMOTE ok（x/y 个后端）`；**部分不可达不再计入 problems**
    （只在状态文件/面板标注），仅“一个可用后端都没有”才算失败。resident agent
    也写回展示用 remote 行（按 adapter 记忆化，只读探测、不 ensure）。
  - `bridge agent load`：由“每个后端都必须有 adapter”放宽为“至少一个可达后端
    有即可装载”，不可达/缺装后端逐条告警，不再被无关后端的 503 卡死。
  - dash Agents 表新增「远端」列：每个后端一枚徽标（ok / 503 / 超时 / 缺，
    hover 显示 `error`），数据来自状态文件里的逐后端行。

## 3. 改动/合入

| 文件 | 内容 |
| --- | --- |
| `cmd/bridge/agent.go` | 枚举+并发逐后端探测、单后端超时、调用方降级、reconcile 记忆化 |
| `internal/agents/status.go` | `RemoteStatus.Failure` / `StatusCode` |
| `internal/client/client.go` | `HTTPStatusError`、`FailureOf`、`Stat` 用类型化错误 |
| `internal/dash/page.go` | Agents 表「远端」列（逐后端徽标） |
| `cmd/bridge/agent_timeout_test.go` | 原 `verifyAdapters` 测试改为逐后端降级回归（含 e2e 503 不塌表） |
| `internal/dash/agents_test.go` | `/api/agents` 在远端 503/超时时仍 200 且透出逐后端字段 |
| `reports/bridge-agent-status-20261214.md` | 本报告 |

只推分支，不合 main/不部署；未触碰 cred-broker POC 分支
（`fix/cred-broker-poc-20261214`）的文件范围（其改动全在 `internal/credbroker`、
`cmd/cred-broker`、`cmd/cred-git-helper`、`deploy/cred-broker*`、`docs/cred-broker-poc*`），
本分支改的 6 个文件与它零交集。

## 4. 回测证据

工具链：本 lane 私有 `/tmp/lane-bridge-agent-status/toolchain/go`（go1.27.5），
`GOMODCACHE`/`GOCACHE` 均在本 lane 临时目录，`GOPROXY=off`（离线，零网络依赖）。

- `gofmt -l`：无输出；`go vet ./...`：无输出。
- 相关包：`go test ./cmd/bridge/ ./internal/agents/ ./internal/client/
  ./internal/dash/ ./internal/preflight/ ./internal/router/` → 全部 ok。
- **全量：`go test ./...` → exit 0，49 个包 ok，0 失败**
  （日志 `/tmp/lane-bridge-agent-status/full_test3.log`；上游 beta 基线同样的
  49 包全绿）。
- 新增/改写的回归用例：
  - `TestProbeRemoteAdaptersPerBackendDegrades`：ok / 503 / 超时 / 拒连 四后端
    同表各标各的（超时用例通过缩短 `remoteProbeTimeout` 控制）。
  - `TestProbeRemoteAdaptersAllFailStillReturnsRows`：全失败仍出满行。
  - `TestProbeRemoteAdaptersMissingIsNotFailure`：缺装 ≠ 探测失败。
  - `TestRemoteSummary` / `TestConfiguredRemoteBackends`：汇总与枚举语义。
  - `TestDefaultRemoteVerify503DoesNotCollapseWholeView`：e2e（真 httptest+真
    backends.json）good/503/拒连 三后端 → 3 行、err=nil、`failure=http/
    status_code=503`、`failure=refused`。
  - `TestAgentsViewKeepsPerBackendRemoteErrors`：`/api/agents` 200 且
    `remote` 三个后端（ok/503/timeout）原样透出。

旧 `TestVerifyAdaptersAggregates` 随 `verifyAdapters`（首错即整表错）一起删除：
其语义正是本次要修掉的缺陷，已由上面更严格的逐后端用例替代。

## 5. 剩余风险 / 备注

- 探测从“健康探活的派活视图”改成“直连 `/v1/fs/stat` 的展示视图”；预检的
  能力/租约/pin 过滤不再参与展示（这正是修复点）。派活路径未改动。
- `agent load` 由“全后端必须有”放宽为“任一可达后端有”，属有意的降级语义；
  若需保持“所有健康后端都必须有”，可在后续 lane 加 `-strict-remote` 开关。
- 逐后端并发会同时向 N 个 relay 发一次 stat（N=配置的远端后端数），只读、
  无副作用；最坏等待由上界 8s 封顶（此前单挂死后端可无限等待）。
- `Failure/StatusCode` 是新增 JSON 字段，旧读者忽略即可；旧状态文件无这些字段
  时仍按 `exists/error` 正常显示。

新头（推分支后）：见 `git rev-parse origin/fix/bridge-agent-status-20261214`。

BRIDGE-AGENT-STATUS-20261214-DONE
