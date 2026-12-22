# relay fenceReject 丢计数竞态结算（2026-12-22）

- 任务分支：`fix/relay-fencereject-race-20261222`
- 基线：`beta` `cec4f8de24b6230154a155206e754dbb1725b6db`
- 完成标记：`RELAY-FENCEREJECT-RACE-DONE`
- 结论：**基线已包含该竞态修复，本分支未重复改生产代码**；新增了跨窗口并发放行/计数守恒回归夹具，完成整树 build/vet、相关包 race 测试、真实 relay 关键路径 smoke 与登记面核查。不合并 main，不部署。

## 1. Gate0 正向核查

| 检查项 | 实测 |
|---|---|
| hostname 不是控制面 `hcss-ecs-47d5` | `hostname` → `680cc6b40cab` |
| `/work` 存在且目标任务仓库存在 | `/work` 存在；`/work/bridge` 为 Git 仓库，目标 worktree 为 `/work/bridge-relay-fencereject-race-20261222` |
| remote 经 `insteadOf` 指向 `code.stickland.top` broker | `/tmp/.gitconfig` 中 `https://github.com/`、`git@github.com:` 均改写为 `https://code.stickland.top/v1/cred/v1/git/git/github/`；远端配置经此代理 |
| `df` 空间充足 | `df` 显示可用约 `105G` |

说明：未读取/复制 `.pi/mcp.json`，未将任何凭证写入日志、报告或提交。

## 2. 代码核查与修复判定

- `internal/relay/fencing.go:214`：`fenceReject` 通过 `fenceRejectLog`（`sync.Map`）取到 `*rateLog`，调用 `rl.allow(time.Now().Unix(), fenceRejectLogWindow())`。
- `internal/relay/relay.go:2460-2487`：基线 `cec4f8de` 的 `rateLog.allow` **已在同一把 `rl.mu` 锁内**完成“判定窗口 → 记 `last` → `skipped.Swap(0)` 取走注记计数”，并继续保留 `last/skipped` 原子字段。即单写者锁序列化已存在，`allow` 的放行与清空计数不存在跨窗口并发交错。
- 旁证：`reports/merge-bridge-beta16-161303-20261216.md:34` 记录 `fix/fence-reject-race-20261216` 已合入，合并结果 `38d097c`，该修复已进入当前 `beta` 基线。
- 因此本分支对生产代码的 diff 为空。若强行在 `cec4f8de` 上写“失败夹具”，只能测到已经修好的实现，无法在基线复现丢数。临时 worktree 中移除 `allow` 锁做变异运行时本次调度未稳定触发失败（`OLD_IMPL_RC=0`），故不作为失败证据；历史失败证据仍以 `reports/relay-streamdrop-rootcause-20261216.md` 新问题 #4（`want 1599 got 49`）及上述合并记录为准。

### 新增回归夹具

`internal/relay/relay_fencing_test.go:381` `TestRateLogConcurrentRolloverConservesCount`：

- 32 goroutine × 每窗口 50 次，跨 4 个窗口并发调用 `rateLog.allow`；
- 断言每个窗口只放行 1 次；
- 断言各窗口注记带出的“未记录次数”加最终 `skipped` 恰好等于全部被抑制调用数（跨窗口滚动不丢数、不串窗、不重复计）。

### 变更清单

```text
 internal/relay/relay_fencing_test.go | 57 ++++++++++++++++++++++++++++++++++++
 reports/relay-fencereject-race-20261222.md | 结算报告
```

## 3. 命令与 verbatim rc

### 3.1 目标夹具与 fence 限频测试

```text
$ timeout 120 go test -race ./internal/relay -run 'TestFenceRejectLog|TestRateLogConcurrentRolloverConservesCount' -count=20
ok  	github.com/stickland1101/bridge/internal/relay	10.221s
FENCE_TARGETED_RC=0
```

### 3.2 整树 build / vet

```text
$ timeout 600 go build ./...
BUILD_RC=0
real	0m58.121s
```

（首次以 `timeout 300` 运行时冷编译未完成，`BUILD_RC=124`；放宽到 600s 重跑通过。）

```text
$ timeout 300 go vet ./...
VET_RC=0
```

### 3.3 相关包 `-race`

逐个包顺序运行（避免包间并发抢占导致既有测试抖动）：

```text
$ timeout 120 go test -race ./internal/relay -count=1
ok  	github.com/stickland1101/bridge/internal/relay	23.995s
RELAY_RACE_RERUN_RC=0

$ timeout 120 go test -race ./internal/tunnel -count=1
ok  	github.com/stickland1101/bridge/internal/tunnel	12.160s
TUNNEL_RACE_RC=0

$ timeout 120 go test -race ./internal/router -count=1
ok  	github.com/stickland1101/bridge/internal/router	10.838s
ROUTER_RACE_RC=0
```

已如实记录的失败/未决观察见“新问题”节：全包并发跑或偶发调度下，`internal/relay` 既有测试存在竞态/时序失败；`internal/dash -race` 未在 300s/180s 内完成测试执行（超时 rc=124，未计入通过）。本分支改动仅在 `internal/relay/relay_fencing_test.go`。

### 3.4 真实 relay 关键路径 smoke

使用 `go build -o /tmp/lane-relay-fencereject-race-20261222/bridge ./cmd/bridge` 构建的真实二进制，启动真实 `bridge relay` 与 `bridge serve`（本地回环随机高位端口，环境变量传递合成测试 token，不在报告/日志中写值）：

```text
RELAY_TOKEN=<redacted> bridge relay -listen 127.0.0.1:28180 \
  -token-env RELAY_TOKEN -backend agent=127.0.0.1:28181
BRIDGE_TOKEN=<redacted> bridge serve \
  -connect ws://127.0.0.1:28180/v1/tunnel/register \
  -name agent -roots /tmp/lane-relay-fencereject-race-20261222/root
curl -s -o ... -w '%{http_code}' http://127.0.0.1:28181/v1/health
```

实测结果（verbatim 关键输出）：

```text
EMPTY_HEALTH_HTTP=503
REGISTERED_HEALTH_HTTP=200
HEALTH_BODY={"accelerator":"","active":0,"boot_id":"dba60c0e-f160-4d66-aec0-e3f0cc1ad1b9","bridge_version":"dev",...}
2026/12/22 05:50:02 BACKEND agent 空载（无执行端挂载），拒绝连接
2026/12/22 05:50:02 REGISTER OK name=agent remote=127.0.0.1:49186 mux=v2 close_fin=true
{"ts":1797918602,"level":"info","provider":"","backend":"agent","kind":"resident","event":"register","msg":"tunnel registered from 127.0.0.1:49186 mux=v2"}
{"time":"2026-12-22T05:50:02.609354886Z","level":"INFO","msg":"reverse: connected name=agent relay=ws://127.0.0.1:28180/v1/tunnel/register mux=v2"}
RELAY_SMOKE_RC=0
```

覆盖：空载后端拒绝（503）→ `serve` 逆向注册 → relay 后端端口经隧道转发 `/v1/health` 得 200，验证真实 relay 注册/转发关键路径可用。

## 4. 登记面清单

| 面 | 结论 | 核查依据 |
|---|---|---|
| registry | 无需新增/修改行 | `docs/lifecycle-registry.md` 检索 `fence|rateLog|FENCE-REJECT` 无命中；`python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8`，`REGISTRY_VALIDATE_RC=0`。本分支无新 shadow/workaround/双写/开关/能力声明 |
| env | 无新增 | 未改生产代码；未新增环境变量声明/读取 |
| dual-write | 无 | 无状态存储/双写路径变更 |
| conflict face/file | 已核对，零文件重叠 | 拉取并比较并行支 `fix/relay-agents-true-rows-20261222` `f0cfe50`、`fix/relay-detach-stream-20261222` `7ae987d`、`fix/relay-keepersnap-union-20261222` `002e546`；`git diff --name-only cec4f8de <branch> -- internal/relay` 均无输出。远端未发现以 `7818/7819/7820` 直接命名的分支，任务编号到分支的映射：**UNKNOWN（未验证）**；本分支只新增独立测试函数与报告，不与上述三支冲突 |
| schema | 无 | 无 DB/配置 schema 变更 |

## 5. 全流程

- **资源触达**：
  - 工作树 `/work/bridge-relay-fencereject-race-20261222`（分支 `fix/relay-fencereject-race-20261222`，基线 `cec4f8de`）；
  - 新增/修改：`internal/relay/relay_fencing_test.go`、`reports/relay-fencereject-race-20261222.md`；
  - 远端只推本分支 `origin/fix/relay-fencereject-race-20261222`，未合并 main、未部署、未动其他分支；
  - 临时资源：`/tmp/bridge-relay-oldrace-check` 变异 worktree 已移除；`/tmp/lane-relay-fencereject-race-20261222` 放 smoke 二进制与本地日志（非仓库、非凭证）。
- **若某资源缺失/不存在**：
  - 仓库内未找到名为 `PLAN.md` 的任务计划文件；`PLAN §3` 仅按任务文本与既有报告定位，因此 PLAN 债务记入本报告“PLAN 债务”节而不是改不存在的文件；
  - registry/env/schema 均无需变更，未做空改动；
  - 无新增生产代码修复可落，因为基线已含锁序列化修复；保留既有代码不动，避免制造冲突面。
- **未越界**：未使用 `--no-filter`、`--unshallow`、`--find-object`、批量 blob 对比、匿名 GitHub 私网访问；未在日志/报告/提交记录凭证。

## 6. 新问题

1. **重复派单（基线已修）**：`beta cec4f8de` 已通过 `rateLog.mu` + 原子字段修复 `fenceReject` 丢计数竞态（见 `internal/relay/relay.go:2460-2487` 与 `reports/merge-bridge-beta16-161303-20261216.md:34`），本任务目标在基线无法复现失败。建议调度侧核对计划状态，避免对同一问题重复开 lane。
2. **`internal/relay` 既有测试竞态/时序抖动**：一次全包 `go test -race ./internal/relay -count=1` 暴露既有测试全局变量竞态：
   - 写：`internal/relay/relay_stream_drop_class_test.go:266` `TestStreamDropHalfOpenUpWaitTimeout` 无同步改包级 `streamUpWaitTimeout`；
   - 读：`internal/relay/relay.go:2328` `handleConn` 读取 `streamUpWaitTimeout`。
   该文件与 `relay.go` 相对基线均无改动（`git diff cec4f8de --` 为空），属基线既有测试隔离问题；另一次并发多包运行时出现 `TestForwardHTTPAndWebSocket`（3MiB 回显字节不足）与 `TestStreamDropTunnelClosedPerStream`（等待日志超时）。单独重跑 relay 全包已通过（`23.995s`，rc=0），目标夹具 `-count=20` 稳定通过。
3. **`internal/tunnel` 既有 v1 storm 抖动**：多包并发 race 运行时 `TestV1ReferenceReallyStorms` 报“v1↔v1 空闲 400ms 拨号端写了 449 帧”；单独重跑 `internal/tunnel -race` 通过（`12.160s`，rc=0），与本次测试改动无关。
4. **`internal/dash -race` 超时未决**：两次单独 `go test -race ./internal/dash`（180s / 300s 窗口）均在测试阶段超时 `rc=124`，未取得通过结论；本分支未改 dash，也未将其计为通过。
5. **编号映射缺失**：并行冲突核查要求中的 `7818/7819/7820` 在远端分支名中无直接命中，已核对三支 20261222 relay 并行支零文件重叠；编号到分支对应关系仍为 UNKNOWN。

## 7. 推分支自核

- 首个检查点已推：`f2160ea62d045a5c8f776178b912338337f46207`（`test(relay): lock fenceReject rateLog rollover count under concurrency`），远端 `origin/fix/relay-fencereject-race-20261222` 已存在。
- 结算提交后再次用 `git ls-remote --heads origin refs/heads/fix/relay-fencereject-race-20261222` 自核：远端头 ≠ 基线 `cec4f8de`，且基线之后独有提交数 > 0；以最终回复中的 push 后自核输出为准。

## 8. PLAN 债务

1. 将本项（relay `fenceReject` 丢计数竞态）标为“基线已修/关闭”，避免重复派单；记录合并来源 `fix/fence-reject-race-20261216` → `38d097c` → 现基线。
2. 将既有测试隔离竞态 `streamUpWaitTimeout`（测试无同步写包级变量，`relay_stream_drop_class_test.go:266` vs `relay.go:2328`）登记为后续修复项。
3. 将多包并发 race 下 relay/tunnel 既有偶发抖动（3MiB 回显、tunnel-closed 日志、v1 storm 帧数）登记为测试稳定性债务，必要时单独 lane 处理。
4. 将 `internal/dash -race` 超时未能完成测试的问题登记为待查项（先确认是否环境/资源问题，再决定是否修）。
5. 登记任务编号 `7818/7819/7820` 与并行分支映射缺失，调度侧补充可机器核对的映射来源。

`RELAY-FENCEREJECT-RACE-DONE`
