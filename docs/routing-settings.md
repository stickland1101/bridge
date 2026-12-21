# 分流策略与设置页

`sched.json` 的 `routing` 段决定“新建/接续会话时，在多个执行端之间怎么分流”；
面板的“设置”页（`/api/settings`）可以改它、改 `backends.json`，改完热重载，
不用重启 dash（部署/重启仍由用户另定窗口）。

## 两个模式

| 模式 | 语义 |
| --- | --- |
| `priority`（默认） | 执行端优先：按 `order` 分层，组内再按余量/负载打分（`candidateScore` / `router.score`：`ratio - 10*load + priority/1000`）。 |
| `balance` | 负载均衡：不分层，全体在线后端按 `balance_metric` 打分。 |

`order`：优先顺序，如 `["agent","colab","local"]`；`nil`/空表示按 `backends.json`
的 `priority` 排序（等价于当前 `agent > colab > local`，全部后端参与）。
**`order` 非空时即为候选集全集：未列出的后端不参与派发（也不参与排队）**——
不再是旧的“未列出排最后”。`order` 为空时保留旧行为：`PreferStable` 的常驻/临时两层
（Colab 是溢出层）+ 层内打分。改动原因：设置页的“可用执行器”多选以 `order`
表达候选集，未勾选的后端必须真的不参与，否则复选框会撒谎；名字写错一个
就会把后端滤掉，所以保存时服务端校验 `order` 里的名字必须在
`backends.json` 中（未知名字直接拒绝并点名）。

`balance_metric` 三种口径（只在 `balance` 模式下生效，`priority` 下忽略）：

- `score`（默认）：沿用综合分 `ratio - 10*load`。
- `sessions`：会话占用率（`sessions/max_sessions`）最低者优先。
- `load`：每核负载（`Load1/CPU`）最低者优先。

`include_local`：`balance` 模式下是否把 `local` 纳入均衡，默认 `false`
（本地只做兜底，不参与均衡；`priority` 模式下本地仍是 `Home/Spill` 语义的一部分）。
设置页里没有单独的 `include_local` 开关：**“可用执行器”列表里 local
的复选框就是它**——balance 下勾选=本地参与均衡，priority 下勾选=本地进入
优先顺序；保存时 `include_local` 恒等于 local 复选框的状态。

per-agent 的 `Home/Spill`（`sched.json` 的 `agents` 段）与全局 `order` 正交：
`Home/Spill` 决定“本地优先还是远端优先”，`order` 只决定“远端候选之间的先后”。
`local` 本身不是 `rankCandidates` 的候选（`fallback()` 里单独决策），不受
`order` 过滤；affinity 与 pin（`placement.json`）走直取，也不经过 `order`。

## 设置页的派发方案

“设置”页的“分流策略”面板（保存走 `POST /api/settings` 的 `save_routing`，
不新开接口；`order` 本来就是数组）：

- **派发方案（单选）**：`执行器优先`（`mode=priority`）/ `负载均衡`（`mode=balance`）。
  选 `balance` 时才显示“均衡口径”三选一（`score` / `sessions` / `load`）；
  选 `priority` 时才强调顺序（上表即顺序）。
- **可用执行器（多选 + 上下移动）**：`agent` / `colab` / `local` 三个复选框，
  勾选的后端按表内顺序组成 `order`；未勾选的后端不进 `order`、不参与派发。
  `↑`/`↓` 调整顺序。至少保留一个可用执行器（全不勾时前端拒绝保存；
  服务端仍接受空 `order`，含义是“默认顺序、全部参与”，供直接调 API 的用户）。
- **其余字段**：`failover_on_drop`（恢复时亲和后端离线立即换端）、
  `affinity_wait_s`（亲和等待秒数）留在同一区；`max_load_per_cpu`（负载门）
  仍在“后端”面板，不重复。
- **保存与回显**：保存后前端重新 `GET /api/settings` 重渲染，单选/多选/口径
  与保存值一致；刷新页面后状态不变（同一份 GET 回显）。

## 在线集合的真相源

`backends.json` 只列候选。真正决定“谁在线”的是两件事：

1. 执行端是否挂载（relay 反向隧道：挂载即在线、掉线即空载）；
2. 每次选路前的现探测（`router.healthy` / `sched` 候选准入）。

掉线的后端在选路时会被滤掉，分流策略永远不会把会话送给一个已掉线的执行端。
如果执行器掉线，启动前的新会话自动换到下一个在线后端；恢复/重连时看
`failover_on_drop`（下节）。

## 故障转移：failover_on_drop

- `false`（默认）：恢复时 affinity 后端离线，排队等它重连（`affinity_wait_s`
  覆盖默认等待上限；`0` 表示用 `affinity.wait_s`，默认 15s）。
- `true`：恢复时 affinity 后端离线，立即忘掉 affinity、回默认选路重选下一个
  在线后端（并把新落点写回租约/affinity，避免下次又回到死后端）。

范围是**启动前 + 恢复时**。运行中的会话掉线**不切换**：换后端会丢上下文，
语义未定，本期不做。

## 失败冷却（通用，不只 Colab 有）

`backends.json` 顶层 `failure_threshold`（默认 2）/ `failure_cooldown_s`
（默认 300s）：某后端连续失败达到阈值后，冷却期内直接判不健康、跳过探测，
冷却到期自动恢复；成功一次即清零。冷却期的拒绝原因仍带原始错误
（如 `503 … (failure cooldown until …)`），便于排障。

`preflight.Wait`（带超时的显式等容量循环）每轮会清失败计数：它本来每轮就清
健康缓存重探，冷却不应把它堵死。冷却只约束一次性选路决策。

## 负载门是硬门槛：打分绕不过它

`router.resourceFits` 先做准入、再打分；`preflight.Choose` 与 `sched`
的 `candidateAdmission`/`remoteFits` 同样先过门再排序。所以无论
`priority` 还是 `balance`、无论哪种 `balance_metric`，过不了负载门的后端
都不会出现在候选里——均衡只是在“能接的后端里挑最闲的”，不是“把活压给
过载的后端”。

### Colab 拒收真根因（2026-11-24 查实）

那天 Colab 拒收新会话时，内存（8930MB 可用）、槽位、cgroup 上限、压力
`full10=0` 全都通过，唯一触发的是负载门：

```
Load1 > CPU × MaxLoadPerCPU
```

`MaxLoadPerCPU` 取的是 **`backends.json` 顶层**的 `max_load_per_cpu`
（没有该键时默认 `1.0`）。2 核 Colab 的线就是 `Load1 > 2.0`。
实测：17:35:15 一个会话成功落上 Colab，10 秒后下一个就被拒——负载在
2.0 上下抖动，门一开一合；新会话自身的启动又会把负载顶过线。

**容易混淆的两套阈值**（这是当时排查走偏的原因）：

| 阈值 | 位置 | 谁用 |
| --- | --- | --- |
| `max_load_per_cpu`（默认 1.0） | `backends.json` 顶层 | `router` / `preflight`：新会话/一次性任务的准入门 |
| `remote.max_load_per_cpu` / `colab.max_load_per_cpu` | `sched.json` | `sched` manager：shim 的 `Decide` 准入 |

`preflight` 根本不读 `sched.json`，所以 `bridge sched why` 说 ready 时，
`preflight` 仍可因负载门拒收。改 `sched.json` 的阈值不影响 `preflight`；
要放宽 preflight 的门，改 `backends.json` 顶层的 `max_load_per_cpu`
（设置页“后端”面板里可调，保存后新会话立即生效）。

## 热重载语义

- `sched.json`：短命进程（shim / `acp-remote` / `bridge exec`）每次启动现读，
  dash 的 `collectSched` 每次采集重读——本来就是热的，保存后新会话立即生效，
  无需新代码、不用重启。
- `backends.json`：唯一 stale 的是 dash 进程内的 `Router`。保存成功后服务端
  调 `Router.Reload()`：换掉配置、清空健康缓存、失败冷却计数与复用的 HTTP
  客户端（token 改了也要生效）。`Collector` 持有 `*Router` 指针，不用重建。
- 两个 dash 实例（8765/8767）各持一份 `Router` 拷贝：**只 reload 本实例**。
  另一实例需各自保存/重启才一致（跨实例一致性不在本期范围）。
- `save_backends` 的 `Reload` 失败时会回滚文件并报错，内存里的旧 `Router` 不动。

## 保存、备份与回滚

- 三个写操作：`save_sched`（全量改 `sched.json`，含 `routing` 段）、
  `save_routing`（只改 `sched.json` 的 `routing` 段，其余字段原样保留）、
  `save_backends`（全量改 `backends.json`，按 `name` 合并；请求里没出现的
  磁盘后端视为删除）。
- 服务端先校验再落盘：`sched` 走 `sched.LoadPolicy` 解析一遍（结构 +
  normalize）；`backends` 走 `router.Load` 解析一遍。`routing.mode` /
  `balance_metric` 非法值直接拒绝（不静默回落）；`routing.order` 含
  `backends.json` 里没有的名字直接拒绝（点名）；`max_load_per_cpu <= 0`
  拒绝。校验失败拒绝落盘并返回错误，磁盘文件不变。
- 落盘前写 `.bak-<时间戳>` 备份（仓库已有 `.bak-*` 人工备份先例）；
  落盘用临时文件 + rename，`0600`。
- `Token` 绝不回显：GET 只给 `has_token` 与 `token_file` / `token_env`。
  POST 保存时前端没传 `token`，必须保留磁盘原值，不能用空覆盖。

## 接口

`GET /api/settings` → `{ok, backends, sched, routing, max_load_per_cpu,
paths:{backends, sched}}`（只读、脱敏，不要求 admin；面板本身的认证仍在）。

`POST /api/settings`：要求 admin + `X-Bridge-Dash: 1` 头，写操作记审计；
请求体按 `op` 分发（`save_sched` / `save_backends` / `save_routing`），
返回新快照供前端重渲染。

## 动态执行端路由（`routing.dynamic`）

默认 `false`：完全走上面的旧逻辑（`order` 非空即候选集白名单、固定优先级表）。
打开后（`routing.dynamic=true`，或环境变量 `BRIDGE_ROUTING_DYNAMIC=1` 显式覆盖；
`=0` 是逃生开关，立即回到旧逻辑）：

- **候选集来自当前真实接入的执行端**：`backends.json` 列出 + 健康探测在线即可
  入候选；新执行端接入、旧执行端下线都不需要改 `routing.order`。`order` 与
  `priority` 只作打分权重（`priority/1000`、order 每档 `-0.05`），不再排除谁。
- **显式 `-backend NAME` 是软偏好**，不是白名单：动态模式下仍评估全部在线
  执行端，NAME（或其类别）只加 `+0.35` 权重；`-fallback` 语义不变。
- **打分只用实测/自报字段**：内存总量与可用、cgroup 余量、核数、`load1`、
  在跑会话/上限、uptime、租约剩余寿命与排空、连续失败与冷却、最近 spawn 成功率、
  OS/路径能力。资源大、稳定、空闲的优先；租约临期/排空/冷却降权。
  常驻机器靠“resident 稳定性权重”自然胜出，而不是写死第一名。
- **缺字段 = UNKNOWN，降权不排除**：不会把没上报当成 0 资源，也不会猜一个数字；
  决策行里 `unknown=[...]` 明列缺口，`downweight=[...]` 明列降权原因。
- **不设固定槽位帽**：执行端报 `max_sessions=0` 表示不限；只有实测失败
  （连续失败阈值 + 冷却）才熔断退避。
- **决策日志**：每台一行 `DYN-ROUTE candidate=... score=... resource=...
  stability=... ... inputs=[...] unknown=[...] downweight=[...]`，并附
  `DYN-SHADOW old=[...] new=[...] changed=...` 与旧决策逐条对比，灰度期可直接回放。

动态模式不改 `backends.json` 的在线真相源：掉线后端仍在选路时被现探测滤掉。
