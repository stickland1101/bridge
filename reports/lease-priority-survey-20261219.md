# 租约优先级调查（只调查，不实现）

- 分支：`fix/lease-priority-survey-20261219`（隔离仓库 `/work/bridge-priority-2303`）
- 调查日：2026-12-19；基线 `d8dbf4c`（与 `origin/main` 同点）
- 交付：假设表、真实 probe 证据（含原始 rc）、应先失败的验收脚本草稿、不变式清单、UNKNOWN、新问题节
- 结论摘要：现状把 **priority（每后端旋钮）** 与 **RuntimeTier（resident > colab > kaggle > other 硬编码分级）** 混在同一选路链；默认 `priority` 是 10（executor 侧还各有 50/100 默认），不是 3/2/1/−1；负数 priority 能落盘且仍被派发；硬编码 tier 排序会压过显式 priority。满额/熔断溢出到次级后端基本已具备（T6 PASS）。

## 1. Gate0 与环境

- cwd `/work/bridge-priority-2303`；`git branch --show-current` = `fix/lease-priority-survey-20261219`；HEAD `d8dbf4c`。
- `df -h .`：overlay 108G 总量、105G 可用（≥20G）。
- remote 经 `insteadOf` 落到 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（凭据经 broker，不入日志/报告）。
- 仅操作本隔离仓库与本会话 `/tmp/.pi/agent/sessions/tmp/lease-pri-probe`；未动 `/work/bridge`。
- 环境限制：当前容器主机名为 12 位十六进制；只能证明本会话工作区/仓库/分支隔离，不能仅凭主机名证明物理宿主机身份（见 UNKNOWN）。

## 2. 当前真实调度链假设表（每行附源码/探针证据）

| # | 假设 | 现状与证据 | 与目标语义关系 |
|---|---|---|---|
| H1 | priority 方向 | `internal/router/router.go:240,313` 载入时补默认；`internal/taskqueue/taskqueue.go:240-244`、`internal/lanequeue/store.go:1305,1309,1352` 均 `priority` 降序；“越大越优先”方向一致 | 方向一致，可直接沿用 |
| H2 | 默认 priority | `router.go:240`：`if b.Priority == 0 { b.Priority = 10 }`。`entrypoint` / dash 实测 GET 全部 10。`internal/executor/policy.go:574-579`：临时 runtime 默认 50、常驻 10；`internal/executor/onboard.go:160` 默认 100；`internal/dash/executors.go:976` 继承配置 | **缺口**：目标为云电脑/云服务器 3、Kaggle 2、Colab 1、本地 −1；当前 0 自动变 10，且 executor 各层默认不一致 |
| H3 | 类型分级与排序 | `internal/sched/decide.go:262-294`：`RuntimeTierOfKind` 归一 resident/colab/kaggle/other，`RuntimeTierRank` 硬编码 resident=0、colab=1、kaggle=2、other=3。`rankCandidates`（`decide.go:1505` 起）最后调用 `orderByRuntimeTier`（`decide.go:1584-1601`）；候选任一带 `RuntimeTier` 才生效，旧执行端保持原 score/order | **缺口/冲突**：目标默认 order 是 3/2/1，即 Kaggle 2 > Colab 1；现状硬编码 Colab > Kaggle，且 `orderByRuntimeTier` 是稳定末层但作用在整个切片的全局排序上（会跨 Order/balance 层/组重排） |
| H4 | 打分公式与 order/balance | `decide.go:1631-1663` default priority 模式：`ratio - 10*load + priority/1000`；`balanceLess` 在 `decide.go:1614-1628` 按 score/sessions/load，之后同样 `orderByRuntimeTier`。`Order` 非空先过滤未列后端，再按 order 位置分层、同层 score。`include_local` 与本地复选框绑定 | priority 只是总分的 0.001 权重，不能保证高 priority 压过低负载/高 ratio 的次级后端；与“优先级统一语义”需产品定主次（UNKNOWN） |
| H5 | 负数 priority | 全仓 grep 未发现 priority<0 的拒绝/禁用逻辑；`router.go:240` 只在 ==0 时补 10；`dash/settings.go:412-413` 原样写入。实测 POST `save_backends` 接受 −5/−1 并原样落盘；`exec -why` auto 和显式 `-backend` 都选中 −5 后端并返回 0 | **缺口**：目标“负数不派发”，当前负值仍可派发；需在控制面/路由层统一禁用并说明显式 `-backend`、pin 的行为 |
| H6 | placement / pin | `cmd/bridge/shim.go:500-538`：placement pin 直取目标；不可用直接写 `placement backend unavailable` 退出码 1，明确“不回落本地”；placement 注释不迁移运行中进程 | placement 是硬约束，不走 priority 候选排序；目标“placement 遵循同一语义”若指 pin 也受 priority/负数影响，现状**未满足**（pin 不受 priority 约束；负数 pin 仍会进入） |
| H7 | auto | `cmd/bridge/exec.go:882-885` `isAutoBackend` 认空/auto；`execTargets` 走 preflight `Choose` 合并全部候选（resident>colab>kaggle），显式后端取 `chosen.Target`，`-fallback` 再按 `alt.Ordered` 补选 | auto 已复用同一 rankCandidates；受 H2–H5 影响 |
| H8 | 满额/熔断溢出 | preflight 对资源/load/容量/连续失败等逐候选过滤并继续下一候选（“溢出”见 `internal/sched/overflow.go`：连续溢出计数、阈值降级、证据文本）；T6 实测主后端 slot 满（active=sessions=max=4）时 auto 选次级 `idle`，`order=idle`，RC=0 | **基本满足**自动溢出；显式 `-backend` 是否自动溢出、pin 是否溢出见 H6（UNKNOWN） |
| H9 | 迁移/换端 | `cmd/acp-remote/migrate.go:762-785` 与 `main.go:2691` 注入同一 `Routing`/`PinMode`/`queuePriority`，调用同一 `Choose`；`migrate` 不在本会话真联调（仅源码核对） | 代码路径同源；真实迁移探针缺失，见 UNKNOWN |
| H10 | max_sessions / max_jobs 自报与旧 exe=2 | `internal/server/capacity.go:290-293` `effectiveMaxSessions` 唯一入口；`internal/server/server.go` 与 capacity 单测：`MaxSessions<=0` 表示不设上限，`session-mem-mb` 动态派生容量；`bridge serve -h` rc=0 显示 `-max-jobs/-max-sessions 0 表示不设上限`、`-session-mem-ceiling 0 不设上限`。当前 `deploy/windows/install-bridge.ps1:288-289,392-396` 分开传 `-max-jobs {MaxJobs} -max-sessions {maxConcurrent}` 并附 `-session-mem-mb`。历史 `1df98b9`（2026-12-19 08:10）删除 `if ($maxConcurrent -le 0) { $maxConcurrent = 2 }`；该提交前安装器还把同一 `$maxConcurrent` 同时写入 `-max-jobs {6} -max-sessions {6}` | **根因假设**：unicom 上旧 exe/旧启动脚本来自 `1df98b9` 前，默认/回退 `$maxConcurrent=2` 同时成为 max-jobs/max-sessions 自报上限；节点上真实产物未直接检查（UNKNOWN） |
| H11 | 槽位上限 | 当前源码/help 为 0=不设上限，容量由内存动态推导；未在本次实现新增槽位上限 | 与“不引入槽位上限”一致；需保持 `max_concurrent=0` 原样语义（T3/T7 PASS） |
| H12 | probe 分级耦合 | `internal/dash/probe_tier.go:126-136`：默认 priority>=20 关键 5s、10..19 普通 15s、<10 低 30s；`router.go:240` 对 0 补 10。改默认 priority 会改变探活频率 | **副作用必写**：迁移到 3/2/1/−1 后，若不调整 probe 分档阈值，几乎所有后端都会落入 low 30s 档 |
| H13 | 带外队列 | `internal/taskqueue/taskqueue.go`、`internal/lanequeue/store.go` 既有 priority 降序队列语义 | 保留；目标语义应统一，但不要破坏同优先先到先得 |

## 3. Probe 证据（本次真实执行，脱敏原文 rc）

### 3.1 现有单测（只读运行）

```text
$ go test ./internal/preflight -run 'TestAutoMergesCandidatesAndOrdersResidentColabKaggle|TestCandidateAndTargetExposeRuntimeTier' -count=1 -v
PASS
ok github.com/stickland1101/bridge/internal/preflight 0.077s

$ go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./cmd/bridge -run 'Priority|Routing|Order|Tier|Settings|Overflow' -count=1
ok internal/sched 0.197s
ok internal/router 0.059s
ok internal/preflight 0.179s
ok internal/dash 0.395s
ok cmd/bridge 0.043s
RC=0

$ go test ./internal/server -run 'Capacity|MaxSessions' -count=1 -v
PASS
ok github.com/stickland1101/bridge/internal/server 0.044s
（含 TestMaxSessionsDefaultUnlimited、TestHealthReportsDynamicCapacity、TestCapacity*）
```

### 3.2 CLI 真实冒烟：`exec -why`

隔离配置中启动 loopback 假健康端点（resident/kaggle/colab，健康、slots 0/4、mem 6144MB）。

```text
=== 缺省 priority（全部未配置）===
[bridge] DISPATCH-DECISION trace=5d0c3671 decision=selected backend=cloud-pc tier=resident reason="resident ready: relay 健康探活通过，slots 0/4 jobs，load1 0.10，mem_avail 6144MB" ... overflow_state=none overflow_failures=0/2 overflow_evidence=-
trace=5d0c3671 backend=cloud-pc tier=resident reason=resident ready: ...
order=cloud-pc,cloud-srv,colab,kaggle
rejected=local: control plane excluded (local backend) [code=control_plane_excluded]
RC=0

=== priority: resident=3, kaggle=2, colab=1 ===
trace=... backend=res tier=resident ...
order=res,colab,kaggle          <-- 期望 res,kaggle,colab
RC=0

=== 仅 negative priority 后端（priority=-5）===
trace=... backend=res-neg tier=resident ...
order=res-neg
RC=0                             <-- 期望不派发（非 0 或无候选）

=== 显式 -backend res-neg（priority=-5）===
trace=... backend=res-neg tier=resident ...
order=res-neg
RC=0                             <-- 期望拒绝
```

### 3.3 API 真实冒烟：dash `/api/settings`

隔离 HOME、临时 Basic 账号、临时端口 127.0.0.1:18765。

```text
GET /api/settings → HTTP 200
routing {"mode": "priority", "order": [], "include_local": false, "balance_metric": "score", "failover_on_drop": false, "affinity_wait_s": 0}
backends [
  {"name":"cloud","kind":"resident","priority":10,"max_concurrent":0,"local":false},
  {"name":"kaggle","kind":"kaggle","priority":10,"max_concurrent":0,"local":false},
  {"name":"colab","kind":"colab","priority":10,"max_concurrent":0,"local":false},
  {"name":"local","kind":"","priority":10,"max_concurrent":0,"local":true}
]

POST /api/settings {"op":"save_backends", backends=[cloud prio=-5, local prio=-1]}
HTTP 200 ok=True
回显/落盘：[('cloud', -5), ('local', -1)]   <-- 负值被接受并持久化
```

### 3.4 `serve -h`（真实 CLI 冒烟）

```text
$ bridge serve -h | rg 'max-jobs|max-sessions|session-mem-mb'
SERVE_HELP_RC=0
  -max-jobs int
    	并发任务上限；0 表示不设上限
  -max-sessions int
    	并发会话上限；0 表示不设上限
  -session-mem-mb int
    	动态会话容量：单会话预估内存 MB；0 表示关闭
  -session-mem-ceiling int
    	动态容量的绝对安全上限；0 不设上限
$ bridge dash -h  (DASH_HELP_RC=0)
$ bridge executor onboard -h (ONBOARD_HELP_RC=0)
$ bridge exec -h (EXEC_HELP_RC=0)
```

说明：本轮没有拉起完整 `bridge serve` 进程做 relay 端到端联调（仅 `serve -h` + server 单测 + 源码核对）；周知不把该缺口当已验证。

## 4. 应先失败的验收脚本草稿（已实际运行）

脚本：`scripts/acceptance-lease-priority-20261219.sh`（本次新增；只读、loopback、临时目录、结束清理）。

本次在当前 HEAD 运行结果（预期失败）：

```text
FAIL  T1 type-default priorities from GET /api/settings: HTTP=200 got={'cloud': 10, 'kaggle': 10, 'colab': 10, 'local': 10} want={'cloud': 3, 'kaggle': 2, 'colab': 1, 'local': -1}
FAIL  T2 per-type default editable via dash and persisted: POST HTTP=200 ok=True GET.kind_defaults=None
PASS  T3/T7 explicit priority overrides persist and max_concurrent=0 stays 0: HTTP=200 got={'cloud': (9, 0), 'kaggle': (6, 0), 'local': (-7, 0)}
FAIL  T5 priority 3>2>1 orders cloud>kaggle>colab (type tier must not override): RC=0 order=cloud,colab,kaggle selected=cloud
FAIL  T4a negative priority backend is not dispatchable: RC=0 order=neg selected=neg
FAIL  T4b explicit negative-priority backend is rejected: RC=0
PASS  T6 full primary overflows to secondary backend: RC=0 order=idle selected=idle

SUMMARY pass=2 fail=5 failed=['T1 ...', 'T2 ...', 'T5 ...', 'T4a ...', 'T4b ...']
SCRIPT_RC=1
```

- T2 的 `kind_defaults` 字段名是**待产品确认的草案契约**（见 UNKNOWN）；当前 `validateRouting` 不认该字段，POST 成功但 GET 丢弃，正是“dash 不能修改类型默认值”的失败证据。
- 实施后脚本应为 `SCRIPT_RC=0` 且 7 项全 PASS；T6 可防回归（满额/熔断自动溢出不得被 priority 改动破坏）。

## 5. 不变式清单（必须保持）

1. 方向性：所有队列/路由/placement/迁移/面板展示均为 **priority 越大越优先**；同优先级保持稳定/先到先得（`taskqueue.go:243-244`、`lanequeue/store.go:1305-1309`）。
2. `max_sessions<=0`、`max_concurrent<=0` 仍是“不设上限”，不得重新引入固定 2/6 等自设槽位上限；动态容量仍由 `-session-mem-mb` 推导并保留 `effectiveMaxSessions` 唯一入口（`capacity.go:290-293`）。
3. 当前 `RuntimeTier` 仅兼容旧执行端（无 `runtime_kind` 保持原 score/order）；若按目标改用 priority 默认值，必须明确 tier 与 priority 的唯一主键关系，禁止静默双轨覆盖。
4. `Routing.Order` 的“候选全集”语义、通用类别名接棒具名租约（`LiveRebindLease` / `IsGenericLeaseName`）、`include_local` 与本地复选框绑定、`balance_metric` 三口径均不得悄悄破坏。
5. placement pin 是硬约束：pin 缺失/不可用必须失败退出（code 1），不得回落 local；若要求 pin 也受负数禁用，需显式改契约（当前未实现）。
6. dash `save_routing` 必须继续严格校验（未知 order 名 400）；`save_backends` 的 token 保留、0600 落盘、GET 脱敏、CSRF+admin 门禁保持。
7. `priority` 同时供 `probe_tier.go` 分档：改动默认值/语义时必须同步调整探活分档，避免所有后端掉到 30s low 档；状态输出 `intervals_s` 可观测。
8. overflow/熔断状态与连续失败计数保留实例隔离；溢出证据脱敏；主后端满额/熔断时 auto 必须能选到次级健康后端（T6）。
9. 复用 `preflight.Choose` 的所有入口（`exec` auto、`acp-remote` 注入、`migrate`、dash 展示）保持同一决策语义，禁止各自复制排序逻辑。
10. 不引入槽位上限、不直连 github.com、不动 main/beta；仅本 fix 分支可推送。

## 6. UNKNOWN（明确标注为不可依赖，不得在实现/验收中当事实）

- **UNKNOWN-U1（unicom 旧 exe 产物）**：未在 unicom VM 上直接检查旧 `bridge.exe` 版本/启动脚本。`1df98b9^` 删除 `if ($maxConcurrent -le 0) { $maxConcurrent = 2 }` 且旧脚本同值传 `-max-jobs {6} -max-sessions {6}` 是强源码解释，但“unicom 自报 max_sessions=2 正是该产物”仍是待核假设。
- **UNKNOWN-U2（类型默认值配置契约）**：目标只说“dash 可以修改类型默认值，也支持按单后端覆盖”，未定义字段名/作用域/合并顺序/是否影响既有 executor 默认（50/10/100）。脚本 T2 使用草案 `routing.kind_defaults`，不可当已定接口。
- **UNKNOWN-U3（负数禁用边界）**：目标是“负数不派发”；显式 `-backend`、placement pin、affinity 直取（`findCandidate` 不经 `rankCandidates`）是否也一律拒绝，需确认。验收草案按“auto 和显式都拒绝”检查。
- **UNKNOWN-U4（priority 与 score/order 的主次）**：目标默认 3/2/1/−1 是否意味着 priority 应压过 `ratio - 10*load` 与显式 `Order`，还是仅在类型/同分场景做分层？当前 `candidateScore` 把 priority 当 0.001 权重，`orderByRuntimeTier` 又是全局末层，二者都不是目标语义的直接实现。
- **UNKNOWN-U5（满额/熔断与显式后端/pin）**：目标“满额或熔断时溢出到次级后端”是否只针对 auto；显式 `-backend` 与 `-fallback`、pin 是否也允许溢出，现状 pin 明确不回落。
- **UNKNOWN-U6（迁移真探针）**：`migrate.go`/`acp-remote` 仅源码核对，未做真实迁移/换端联调；迁移是否保留每后端 priority 与类型默认，需独立测试。
- **UNKNOWN-U7（物理宿主身份）**：容器主机名 12 位十六进制不足以证明物理宿主机；Gate0 仅能证明工作区/仓库/网络凭据路径，不证明宿主归属。
- **UNKNOWN-U8（完整 serve/relay 端到端）**：本轮未拉 relay 联调，`max_sessions` 动态容量仅单位测试 + CLI help + 源码；真实部署上报值需在目标执行端采一次 `/v1/health` 脱敏快照确认。

## 7. 新问题节（调查中发现，未实现）

1. **负 priority 可被 dash 接受并继续派发**：`save_backends` HTTP 200 落盘 −5/−1；`exec -why` auto/显式均 RC=0 选中负值后端（§3.2、§3.3）。影响：无法用负数下线/禁用后端，与目标语义冲突；建议在共享候选准入（含显式选择/affinity/pin 契约）统一拒绝并补 T4。
2. **硬编码 RuntimeTier 覆盖显式 priority**：`orderByRuntimeTier`（`decide.go:1584-1601`）在 score/`Order`/`balance` 之后对整个切片按 resident>colab>kaggle 全局稳定排序；实测 priority 3/2/1 输出 `res,colab,kaggle` 而非 `res,kaggle,colab`（§3.2）。且函数注释称“不推翻 Order/balance 组内已有顺序”，实际跨组重排，是注释/实现不一致。影响：显式 priority、Routing.Order、balance 都可能被类别 tier 颠倒；建议先裁决唯一主语义并修正排序层次/测试（含 order=[kaggle,colab] 回归）。
3. **priority 默认值多套且被 probe 分档复用**：router 0→10、executor 临时 50/常驻 10、onboard 100；`probe_tier.go:126-136` 又用 10/20 阈值决定 5s/15s/30s。影响：改目标默认 3/2/1/−1 会同时改探活节奏，需一并设计阈值迁移与兼容。
4. **旧安装器同值上限根因已移除但旧节点可能残留**：`1df98b9` 删除 fallback 2；当前脚本已分离 `-max-jobs {MaxJobs} -max-sessions {maxConcurrent}` 且 0=无上限。影响：unicom 旧 exe/旧 wrapper 仍可能自报 `max_sessions=2`，需升级/重装并采健康快照确认（UNKNOWN-U1）。

## 8. 边界声明

- 本分支为纯调查报告分支，**未改实现代码**；新增文件仅调查报告与本验收脚本草稿。
- 本轮完成了真实 CLI（`exec -why`、`serve -h` 等）与 dash `/api/settings` 冒烟；没有做完整 serve/relay 联调与迁移探针，已在 UNKNOWN 明示。
- 完成定义：分支推送、远端 `ls-remote` 自核、发出 `LEASE-PRIORITY-SURVEY-DONE` 标记；合并前不算完成，结算仅为待合。
