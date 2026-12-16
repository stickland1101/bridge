# dash 首次构建部署后回测：Colab 数据源/会话数与实活 lane 对账（2026-12-16）

分支：`fix/dash-firstbuild-backtest-20261216`
标记：`DASH-FIRSTBUILD-BACKTEST-0900-DONE`
lane：`lane-dashbacktest0900`
回测基线：`beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`
（`git ls-remote` 复核；任务背景中的 main 为 `ad49480`，beta 在回测启动时已从
`ad49480` 前进到 `f8607c2`；相对上一回测基线 `86a7669`，`f8607c2` 只新增合并报告，
不改代码）

> 本 lane 只读核对控制面 dash 的概览/provider-status 数据源，并用隔离克隆回放
> 聚合逻辑；只推送本报告分支，**不部署、不重启、不改生产配置，不推送 beta/main**。
> 回测发现 1 个确定的会话计数缺陷并已在分支内小修；当前线上仍运行旧代码，
> 部署后需按本文“上线后复核”再确认 UI 数字。

## Gate0 / 隔离与落点

- 执行端容器 hostname `c7f73a69c8ba`（12 位 hex 仅作辅助），**正面核验** `/work`
  存在且可写、目标仓可经 capability 凭据访问后放行；执行端不是控制面
  `hcss-ecs-47d5`，控制面文件通过既有 workspace 只读视图取证。
- 隔离目录：`/tmp/lane-dashbacktest0900/repo`；临时文件仅写
  `/tmp/lane-dashbacktest0900/`。`/work/bridge` 不是 git 仓，未在其内做任何写操作。
- 磁盘预检：`df` 显示可用约 `108G`（>= 20G 门槛）。
- 凭据：使用 capability broker / `cred-git-helper`；`bridge cred doctor -json`
  返回 `ok/ready`，未在报告或命令输出中暴露 token。首次 clone 因会话迁移丢失
  工作目录后，按单分支显式 `beta` refspec 重新 clone（`--filter=blob:none`），
  HEAD 为 `f8607c2`，未抓 beta/main 之外的 ref。
- 回测开始时 `refs/heads/fix/dash-firstbuild-backtest-20261216` 远端不存在；
  `refs/heads/main` 仍为 `ad49480697706b20f1150f2c763bb04e6232259e`。

## 回测口径与证据

### 数据源

1. **dash 概览（服务端聚合）**：按任务背景首次构建部署后，控制面运行代码与
   beta/ad49480 同源。`/dash/api/state` 从执行端直连返回 401 Basic
   （`load.stickland.top/dash/`，realm `Bridge Dash`），本 lane 不绕过认证；
   因此用控制面状态文件的同一时刻快照回放 `internal/dash` 的聚合路径，数字按
   运行代码应显示的值记录。
   - 会话权威源：`sessions.jsonl` 按 SID/trace 归并后的 live registry
     （`internal/dash/session_registry.go:24`，概览在
     `internal/dash/overview.go:224` 用 `Registry.LiveByPool` 覆盖卡片求和）。
   - 卡片/池在线与槽位：Colab 租约 + `provider-status/colab.json` overlay
     （`internal/dash/executors.go`、`colab_provider_merge.go:14`）。
2. **provider-status**：`/home/collin/.config/bridge/provider-status/colab.json`
   在 `updated_at=1797383952`（2026-12-16 01:19:12 UTC）的快照；
   `backends` 原始 200 条同名历史行，经 `dedupeProviderBackends`
   （`internal/dash/provider_status.go:348`）留 10 个名字：
   8 个 active backend + `colab`（stopped）+ `colab-f`（failed）两条历史幽灵。
3. **实活 lane（转录增长为准）**：`/home/collin/.local/state/bridge/sessions.jsonl`
   的尾部窗口。快照 `ts=1797384324`（2026-12-16 01:25:24 UTC）覆盖 500 个事件、
   38 个 SID（ts 1797382336–1797384324）；只有最近 90s 内仍有 heartbeat/转录增长
   的 SID 算实活，和 `StaleAfter=90s`（`internal/sessionlog/sessionlog.go:337`）
   及 shim 存活检查口径一致。
4. **relay/在线 lane**：`/home/collin/.local/state/bridge/relay-status.json`
   `updated=1797384126`（01:22:06 UTC），18881 组 `agents=8`，active backends
   `colab-a`…`colab-i`（8 个）均为 listen；与控制面 `colab-lease.json` 的
   cozzy1141/1148 租约及执行端自报一致。

> 说明：控制面 `/proc` 不在执行端可见范围，无法在本容器直接调用真实的
> `sessionlog.ShimAlive`。回放用“同一 shim ID 的最后事件 ≤90s”近似实活；
> 代码路径仍是生产用的 `LiveSessionsAt` + `ShimAlive`，缺陷与修复不依赖近似值。

### 三方对账（Colab 池）

| 口径 | 数字（同一快照） | 证据/说明 |
|---|---|---|
| 概览数（修复前运行代码回放） | 会话 **11 / 319**；在线 **8 / 10**；`incomplete=true` | 8 个真实在线 backend + `colab`/`colab-f` 历史离线卡；11 中有 3 条是 START 已滚出 tail 窗口、只剩旧心跳的 SID |
| 概览数（本分支修复后回放） | 会话 **8 / 319**；在线 **8 / 10**；`incomplete=true` | 11-3=8；8 与实活 lane 对齐；`incomplete` 仍来自两条历史幽灵卡（见“新问题”） |
| 分池/provider-status | 槽位 **77 / 319**（8 个 active backend） | colab-a 1/43、colab-b 0/28、colab-c 13/49、colab-d 10/47、colab-e 10/53、colab-g 0/28、colab-h 43/43、colab-i 0/28；`sessions.active` 是执行端保留/可恢复会话槽（45m idle 内保留），不是在跑连接 |
| 实活 lane | **8** | 8 个 SID 在 90s 内仍有 heartbeat/转录增长：`01a27c55` 8s、`01a27c58` 68s、`01a27c59` 52s、`01a27c5a` 0s、`01a27c61` 22s、`01a27c62` 6s、`01a27c65` 14s、`01a27c73` 14s；均为 colab backend，转录行数持续增长（159/119/269/14/288/157/397/157） |
| 实际在线 lane | **8** | relay-status 18881 `agents=8`；provider-status 8 个 active backend；数量与实活 SID 8 一致（事件中的 backend 字段是池名 colab，不据此推断每台恰好一条） |

> provider-status 相邻两个快照的 active 为 75→77、max 稳定 319；active 会随执行端
> 保留槽位增减漂移，进一步说明它不能直接当作当前 live 连接数。

**结论**：修复前后真正不一致的是“概览 live 会话数 11 vs 实活 8”，差 3 全部来自
heartbeat-only 旧 SID；修复后概览 8 = 实活 8 = 在线 active backend 8。
provider-status 的 77 不是同一个口径：它是执行端保留的会话槽占用，242 个空闲槽
（319-77）与 8 条正在跑的连接可以同时成立，不能用 77 直接和 live 8 判错。
但 UI 把两者都叫“会话”，容易误读，列入“新问题”。

## 发现的缺陷与修复

### 缺陷：tail 窗口从会话中段截断时，旧心跳永不淘汰

`internal/sessionlog/live.go` 的 `LiveSessionsAt` 以 `ReadTail` 截断后的事件流计算
连接态。旧实现只在第一次看到某 SID/trace 时创建 accumulator，且默认
`live=false`；之后若没有 START/ROUTE/CONNECT/RESUME/PLACE，acc 的 `live` 永远
不会置真，末尾的 `StaleAfter + alive` 检查就被跳过。状态字段初始值仍是
`running`，于是这类会话被永久计入 live。

触发条件正好是本次回测的线上形态：`sessions.jsonl` > 7.9MB，`ReadTail` 只取尾部
64KB；3 个早于窗口开始的会话只剩 HEARTBEAT，但旧代码仍算 running：

- `01a27c31`（colab-e）最后活跃距今 1706s
- `01a27c4e`（colab）898s
- `01a27c53`（colab）1827s

因此旧代码的 registry 为 11；按 90s 阈值/shims 实际存活应为 8。v2 的
“registry 权威”修复解决的是同名/旧 SID 归并，没有覆盖“窗口内首事件即 heartbeat”
这条路径。

### 修复（`internal/sessionlog/live.go`）

1. 创建 accumulator 时置 `live: true`：若窗口首事件是 HEARTBEAT，视为窗口前已活跃，
   让它参与末尾的 `StaleAfter` + `alive(procID)` 判定；若首事件是
   DISCONNECT/RETRY/MIGRATE/END，原有状态机仍会立刻改成 stale/ended，不会被误复活。
2. 输出前 `a.s.ID = a.startID`，保证 `LiveSession.ID` 对 heartbeat-only 会话也记录
   shim 进程 ID（此前只对含 START 的会话稳定）。
3. 回归测试 `internal/sessionlog/live_test.go:75`：
   - `TestLiveSessionsAtHeartbeatOnlyUsesAliveCheck`：修复前失败，断言旧心跳在
     alive=false 时标 `lost`，且只对超时会话调用 alive；同时校验 ID 写入。
   - `TestLiveSessionsAtHeartbeatOnlyAliveStaysRunning`：alive=true 时保持 running。

修复前测试失败证据（本 lane 同目录旧日志）：

```text
--- FAIL: TestLiveSessionsAtHeartbeatOnlyUsesAliveCheck
    旧心跳无 START 时应按 alive=false 标 lost，实际 {Key:sid:sid-old ... State:running}
```

## 验证（隔离 Go 环境，实际命令与结果）

```text
$ cd /tmp/lane-dashbacktest0900/repo
$ go test ./internal/sessionlog ./internal/dash
ok  github.com/stickland1101/bridge/internal/sessionlog  0.648s
ok  github.com/stickland1101/bridge/internal/dash        14.316s

$ go test ./internal/sessionlog -run TestLiveSessionsAt -count=1 -v
=== RUN   TestLiveSessionsAtExcludesStaleSIDs
--- PASS: TestLiveSessionsAtExcludesStaleSIDs (0.00s)
=== RUN   TestLiveSessionsAtHeartbeatOnlyUsesAliveCheck
--- PASS: TestLiveSessionsAtHeartbeatOnlyUsesAliveCheck (0.00s)
=== RUN   TestLiveSessionsAtHeartbeatOnlyAliveStaysRunning
--- PASS: TestLiveSessionsAtHeartbeatOnlyAliveStaysRunning (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/sessionlog  0.007s
```

回放结果（同一 500 事件快照、`alive` 用尾部事件近似）：

- 修复前：registry `Known=true Live=11 Stale=0 LiveByPool{colab:11}`；
  池 `online=8 offline=2 total=10 sessions=11 max=319 incomplete=true`。
- 修复后：registry `Known=true Live=8 Stale=0 LiveByPool{colab:8}
  LiveByBackend{colab:8}`；8 个 running 的年龄 0–68s 且均带 shim ID；
  池 `online=8 offline=2 total=10 sessions=8 max=319 incomplete=true`。
- provider 管线：原始 200 条 backend → 去重 10 条；active 求和 77、max 求和 319；
  `providerCards` 生成 10 张卡，其中 8 张 active 卡在线，`colab`/`colab-f`
  历史卡离线。

## 提交与推送

本分支在 beta `f8607c2` 之上：

```text
ce19ea1 fix(sessionlog): age out heartbeat-only sessions outside tail window
8986f24 docs: record dash first-build backtest
```

推送后以 `git ls-remote` 核对 `refs/heads/fix/dash-firstbuild-backtest-20261216`
的头；本 lane 不推送 beta/main，不合并、不部署、不重启。

## 上线后复核（本分支尚未部署，不能宣称线上已修复）

1. 部署后打开 `/dash/`（或带认证的内部只读状态接口），确认 Colab 池会话数随
   registry live 变化；构造“tail 从会话中段截断 + 旧 heartbeat”场景，确认 90s
   后旧 SID 从 live 消失，`overview.sessions` 不虚高。
2. 对账 8 个在线 backend 的实活连接数与概览 `sessions`；允许采集间隔内 1 个
   刷新的过渡，稳定后差值应为 0。
3. 核对 provider-status 的 `sessions.active/max` 仅作为“槽位”展示，不并入
   `overview.sessions`；确认 UI 文案能区分“活跃会话槽”和“在线会话”。
4. 观察 `overview.incomplete`：当前两条历史幽灵卡会让 Colab 池一直提示“数据不完整”，
   应在发布端修剪或另立修复后再验收为全绿。

## 新问题（本 lane 观察到，均未在生产改动）

1. **dash HTTP 状态接口从执行端不可达/需 Basic**：`load.stickland.top/dash/api/state`
   返回 401（realm `Bridge Dash`），`code.stickland.top/dash/api/state` 返回 Next.js
   HTML 200，执行端本机 8765/8767 拒绝连接。影响：无法直接抓线上 JSON 做自动对账；
   本报告用控制面状态文件 + 同版本代码回放。建议提供受控的只读内部接口或由控制面
   lane 代采，避免绕过认证。
2. **provider-status 保留 200 条同名历史行**：`colab.json` 的 `backends` 混有大量
   `lost/stopped/failed` 历史；去重后仍留下 `colab`/`colab-f` 两张离线幽灵卡，
   使概览 `incomplete=true`、提示“探活失败 2 张卡（数值未计入）”，而实际 8 条
   active lane 全部在线。建议发布端只写当前 backend，或 dash 对“只有终态历史”的
   名字做隐藏/降级（需产品确认是否要展示已退役 backend）。
3. **“会话槽”与“在线会话”口径混用**：provider-status 77/319 是执行端保留槽位
   （45m idle 内可恢复），dash registry 8 是当前 running SID；UI 的 `Sess` 事实和
   池 chip 都写“会话”，容易把 77 当成 77 条在跑连接。建议拆分文案/字段
   （如“保留槽位” vs “活跃连接”）。
4. **Colab 凭据能力告警**：`/home/collin/.config/bridge/colab-lease.json` 的
   `git_credentials_capability_missing` 告警 `failures_1h=9`，缺少
   `BRIDGE_CRED_*`/`lane.env`（`/home/colab/.local/state/bridge/cred-broker/lane.env`
   与控制面均未找到）。影响 colab lane 内 git 凭据签发；建议补齐 lane 环境绑定并
   观察失败率。
5. **executors 注册表为空**：`/home/collin/.local/state/bridge/executors.json` 为
   `{"version":1,...,"executors":{}}`，而 relay 18881 同时报 8 个 agent / 10 个成员；
   两处执行端视图不一致，建议核对发布器/清理逻辑。
6. **Colab 健康与迁移抖动**：`colab-health.json` 有连续 1006 异常关闭与 cooldown；
   `sessions.jsonl` 在 ts=1797381243 记录
   `migrate phase=done from=colab-h to=colab-c result=resumed` 后紧接
   `fail:true phase=died ... transport_abnormal_close`。虽未造成本次 live 计数错，
   但会增加会话迁移/重连噪声，建议单独跟踪。
