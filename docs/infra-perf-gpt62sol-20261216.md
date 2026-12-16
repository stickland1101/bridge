# Bridge 基础设施性能调查 · 2026-12-16

**先做第二次部署的版本对账与小流量验收，不要重写已在 `beta` 的修复。** 初查 `beta` 比 `main` 多 204 个提交，迁移续跑后重核为 **237 个**；这不是线上的版本差。第一批验收有两个硬前置：新租约用本仓授权的 Git 通路完成 checkout（写任务还需核目标 ref），候选镜像在旧服务停止前通过冒烟。与此同时，优先移除 dash 读队列时的写入；这是仍在 `beta` 的缺陷，不是调慢采样就能修好。

## 1. 证据边界

- **远端实测（2026-12-16 UTC）**：通过 broker 前缀及 `cred-git-helper` 查到 `main=ad49480697706b20f1150f2c763bb04e6232259e`；fresh clone 时 `beta=9e564220fa60e50066f6f67654f2e70d86bca578`，`git rev-list --left-right --count origin/main...origin/beta` 为 `0 204`。11:57 UTC 推送被拒后重核 `beta=68c937f2f4116e309d42c0ce179b84f45fec340c`，分叉计数 `0 224`；迁移后取回 `beta=d0c7bcb798cecfa2538e6d5a3a8fcd27ca47d3fa`，分叉计数 `0 237`，再核 13 个新增提交，主要影响下文 cred 结论。本报告以最后一次取回的 SHA 为父提交。旧快照 `3ea885d6` 是祖先，仅用于解释历史缺陷。
- **执行环境**：首次 `7a9c62afe98c`，续跑 `ef1c9831de22`，两次 Gate0 均 PASS（非 `hcss-ecs-47d5` 且 `/work` 存在）；`/work/bridge` 只有 `.pi`，分别在会话唯一后缀目录克隆。新租约未挂载旧 `/tmp` 工作树，按迁移会话中成功的写入和修改回执恢复最后一版报告，只补新 `beta` 的差异。原执行端 `bridge version` 为 `6e3c366`，不能证明线上版本。未做生产部署、重启、压测或配置变更。
- **任务书/同轮调研基线（非本次线上采样）**：控制面总内存约 1.8 GB，常驻栈约 1.2–1.4 GB，`MemAvailable` 215–378 MB、swap 已用约 630 MB；`codeg` 容器约 509 MB、`acp-remote` 约 16 MB/路。06:37 同轮样本另报 MCP relay 84 MB、colab-lab 72 MB、relay 40 MB、dash-tasks 32 MB、cred-broker 31 MB、dash 24 MB，及 `MemAvailable` 低于约 100 MB 时暂停派发的观察，不是全局配置常量。keeper 7–16 min/轮、周期 15 min；mtime 曾报 20–31 路而实活为 5 路；空仓 11 个 lane 共 23 次 blocked；4 h 日志有 916 条 `STREAM-DROP`、48 条 `too many connections`，均只是日志行数。现场仍需对齐采样时段、服务版本与 workload。

## 2. 瓶颈排序

`优先分 = 影响面 I × 发生频率 F × 修复成本权重 (6−C)`，不是收益百分比。同分先按影响面排序。I：1 单指标、2 局部路径、3 单服务/相关客户端、4 多 lane 或多个服务、5 阻断发布/整批派发或共享宿主。F：1 单例/未知、2 偶发、3 日级或条件性、4 近期反复（小时窗口或多批）、5 持续门槛或至少每 15 min 一次。C：1 ≤半人日、2 约 1–2 人日、3 约 3–5 人日、4 约 1–2 周、5 跨系统重构；为表中**首个可验收修复**的相对成本，包含测试/小流量验收，不含排期等待与后续重构。部署未知的项目按报告基线/代码频率记分并在验收前复核。

| 排名 | 瓶颈 | I × F × (6−C) | 打分依据 |
|---:|---|---:|---|
| 1 | 第二次部署未完成、仓库/镜像/配置不同步 | 5×5×4 = **100** | 影响所有后续修复；缺版本验收时持续存在；已有构建与 smoke 基座 |
| 2 | `sched`/执行端 Git checkout 不就绪 | 5×4×4 = **80** | 冷启动能阻塞整批 merge；23 次/11 lane；先部署已有门，再补目标仓/ref 与 bootstrap |
| 3 | 控制面内存压力与派发 headroom | 5×5×3 = **75** | 所有同机服务争用；常态占用且有暂停派发报告；需分服务调优和压力回测 |
| 4 | dash 读取 `exec-queue` 触发写和回收 | 3×5×5 = **75** | 单源轮询持续产生写事务；跨 PID namespace 时有误回收风险；先拆纯读接口 |
| 5 | `cred` 健康与 Git 可用性脱节、repo 绑错 | 4×4×4 = **64** | 新租约/多仓工作受影响，已有 403 与本轮路径误判；复用 `beta` 的 ingress/绑定修复 |
| 6 | keeper 长轮询、实活误算与补位延迟 | 4×5×3 = **60** | 每 15 min 一轮，最慢跨周期；需接快照、回执和仓外 keeper |
| 7 | dash 每轮重扫并重排任务日志 | 3×5×4 = **60** | 默认每 10 s 每 collector 重做；增量读取可在单包落地 |
| 8 | relay 流错误与历史关流噪声混算 | 4×4×3 = **48** | 一条隧道掉线可连带多流；916 行/4 h 未分类；双端版本/故障回测有成本 |
| 9 | MCP relay 准入/回收与每连接进程成本 | 3×4×4 = **48** | 48 行/4 h；先部署验证现有计槽与回收，而非直接做池化 |

## 3. 根因、改动位置、收益估算与验收

### 1 · 发布：不可变候选先验收，再切换

- `.github/workflows/docker.yml` 对 `main`/版本 tag 构建发布，`lane` 只构建不发布；`beta` 有修复不意味着任何宿主已换镜像。`deploy/docker/run-control-compose.sh` 的现行路径虽在停机前静态检查 MCP override，但随后先停旧进程、改 cron，才执行 `docker build` 和 `compose up`。构建失败会把原本可避免的窗口变成故障。`BRIDGE_VERSION` 默认可为 `dev`，只看端口或该字符串也不足以证明代码一致。
- 把 `run-control-compose.sh` 拆成准备/切换/验证/回退；复用 Docker workflow/Dockerfile 和 `deploy/docker/smoke-test-{control-cred,lane}.sh`，让候选 SHA → OCI revision/digest → 服务或租约身份可核对。发布清单同时登记运行中的 nginx 配置版本、挂载脚本版本、控制面和执行端版本/能力；准备阶段构建、`compose config` 校验、隔离 smoke 和低内存预算确认，**通过才**允许停旧版本。先切一套控制面候选和一组新租约，验证 relay 会话、MCP 工具可用、真实 Git fetch/checkout 与回执，保留旧 digest/配置并按活跃会话排空切换；任一硬门失败停止推广并回滚对应服务。不要把 237 个提交盲合进 `main` 当发布动作。
- **收益**：旧路径成功停机窗口含构建时间 `B` 和切换/验证时间 `T`，改造后约只剩 `T`，每次切换少 `B`；候选构建失败时，旧服务因本次切换而停机的次数从 **1 → 0**。尚无生产 `B/T`，记录 `build`, `ready`, `cutover_start`, `first_success` 时间再量化。验收是候选批 **100%** 有可查 digest/配置和 smoke 结果、关键链路无未解释版本漂移，不是用提交差推算吞吐提升。

### 2 · 放置：把 repo/ref/工作树验证放在派发接受之前

- 历史 `workspace_sync` 只推 HOME、不推 `/work` 是任务书记录，该工具已退役。初查 [`internal/preflight/preflight.go`](../internal/preflight/preflight.go) `Choose` 不验证目标 checkout。**收尾 `beta` 已含两道门**：`3f7e92c`（合入 `ab042e8`）在 `cmd/acp-remote/main.go:ensureCheckoutReady` 绑定前探 `.git`/HEAD/origin 可达性、最多重推一次随后隔离坏租约；`4f00ddc`（合入 `205dea9`）在 `internal/sched/warm_pool.go` 检查 `/work` 根、worktree、可选 branch/head，预热、获取、reset 均据此判定。暖池尚是可选组件，未见生产接线证据。
- **剩余缺口**：ACP 的 `workspaceNeedsSync`/`verifyRemoteWorkspace` 只校验文件清单，重推 manifest 不含 `.git`，修不了真的空仓；`probeCheckout` 只测某个非空 origin 可达、未验证是声明仓或要求的 ref，且一次 reachability 远程探针可占约 10 s。用既有门作最终验收，在 `cmd/acp-remote`/`internal/lanequeue/dispatcher.go` 的派发契约携带是否需 Git、repo、base ref/OID、目标根；先用 #5 的正确 repo 权限在租约预热时显式 fetch/checkout，在接单前核对规范化 repo、对应 ref、实际工作树、租约代次和目录隔离（merge/write lane 另核对写权）。缓存按租约代次和目标 repo/ref 复用准备结果，最终仍要本地复核；不把 401/403 当空仓而重推。需保留用户改动则用 `migrate_preserve.go`，不得静默覆盖。仅对未接受票据换端；非 Git 工作不要求 clone。
- **收益**：历史约 **2.1 次 block/受影响 lane**（23÷11），其中由空仓导致、且有健康候选的次数才可从启动后失败变为接单前修复；理论最多是那批 **23 次误放置重试**，不是新增 23 路。记录 `assigned→checkout_ready→accepted` 及失败原因，重放空目录/错仓/陈旧代次/有效 worktree 四类；目标是 Git lane 已接受后 `checkout_missing=0`、同一确定性错误不循环，另报 clone P95 和确实无合格租约的等待数。

### 3 · 内存与派发：先收敛共享宿主的压力，不放宽资源门

- `beta` 已有 `3768650`/`08ec17f`：`cmd/bridge/main.go` 与 `cmd/acp-remote/main.go` 经 `internal/memtune` 默认用 96/64 MiB `GOMEMLIMIT`、`GOGC=75`（可覆盖），`deploy/docker/compose.control.yml` 有分服务 cgroup 上限（如 dash 512 MiB、dash-tasks 384 MiB、MCP relay 默认 2 GiB），relay `/metrics` 有 memory 快照。MCP relay 的默认限额甚至超过任务书所报宿主总量；Go 软内存预算不是 RSS 硬上限，容器 cap 也不是预留内存；`codeg` 约 509 MB 不能算进 Bridge Go GC 的收益。`internal/sched/{probe,plateau}.go` 和 `internal/router/router.go` 已使用宿主 `MemAvailable`、reserve、cgroup headroom/在途预算；ACP 容量复查默认 15 s，不宜靠提高并发或缩短轮询解决共享内存压力。
- 先启用并校准已合的设置；关联 `internal/metrics` 的 Go heap/GC、cgroup `memory.current/events`、容器 PSS、宿主 swap-in/out/PSI 和 `sched` admit/defer 原因，按同负载对比。用 lane 类 P90 加在途预留做准入，分开报告宿主/租约瓶颈和 `unknown`，把重型工作优先放到有余量的池；不降 reserve、不移除 18 硬顶。进一步的内存削减优先消除 dash 重复工作（#4、#7）；MCP 池化见 #9；小容器如要共享采集器，保持鉴权与故障域隔离，不把 broker admin 合入公网进程。
- **收益**：同轮估计 GC/cgroup 调整回收 **40–80 MB**，约相当于 **2–5 条** `acp-remote` 自身的常驻预算（按 16 MB/路向下取整），**不是** 2–5 个可用槽，不含 agent、页缓存、MCP 子进程与余量；单设 cap 不会凭空省内存。池化的 40–60 MB、合并小容器的 30–60 MB 都是假设，可能与该项重叠，不能相加。验收看同并发/同流量下 P10 `MemAvailable`、低余量分钟数、OOM、swap-in/out、GC CPU、队列等待 P95；若节省被 GC/回收抖动或请求延迟吃掉，单项撤销。

### 4 · dash：查看 FIFO 不能修改 FIFO

- `internal/dash/dash.go:1065–1074` 调 `internal/taskqueue/taskqueue.go:156–258` 的 `Snapshot → update → reap`：独占 flock、按 PID/start ticks 清理、序列化、临时文件 `Sync`、rename，即使没变也写。Compose 两个面板都挂同一状态目录；主 dash 的 `-queue-state=` 关闭的是另一数据源，`cmd/bridge/dash.go` 默认仍启用 `-exec-queue`；dash-tasks 显式开启且没共享宿主 PID namespace。若写票 PID 对读者不可见，dash 可能把活票判死并提交；**线上是否发生未核验**。
- 增加 `taskqueue.ReadView`（按原子 rename 读完整代，不建锁/目录、不 reap、不写）；dash 改调用并显示年龄/错误，调度者在票据 owner 的 PID 域回收，跨域则分队列或显式标记 owner/不可验证，不用给面板开 `pid: host` 绕过。保留 CLI/调度 `Head` 的更新语义；可另对不变的 `Head` 跳过写入。测缺文件不创建、损坏不清空、并发 rename、外域 PID 不误删。
- **收益**：默认 10 s，单面板每小时约 **360** 次读取，成功时同量写事务；两面板共享默认路径时最多约 **720/h → 0/h** dash 诱发的写事务（5 s 为单面板约 720/h，不含启动刷新），调度者自身的写不变。验收分别记录 reader/write/fsync 计数与 queue lock wait P95；先证实两个实例的路径、刷新周期和 namespace。

### 5 · cred：测真实 Git 通路，按实际目标仓发票

- 原租约旧版 `bridge cred doctor` 为 ready、broker health 200，但 canonical GitHub 直连用 helper 不接受该票；裸 `/v1/git/…/info/refs` 返回 `200 text/html`，clone 退出 128。**同租约加 `/v1/cred` 数据面前缀后，`ls-remote` 与 beta clone 成功**。`internal/credbroker/server.go` `DataHandler/stripDataPrefix` 已支持兼容前缀；`internal/credbroker/gitrelay.go` 已做 Smart HTTP、repo/op/ref 核验。`beta` 的 `542a815`（合入 `1977153`）补了 `deploy/watchdog/canonical/code.stickland.top` 裸路由，部署与否不能只看 source。历史 Bridge 票 clone colab-lab 的 403 是仓作用域；本报告分支 push 的 403 则在 broker 审计中明确为目标 ref `scope-exceeded`。两者也不同于 200 HTML、401 或续期失败。`beta` 中 `2a23300` 已按 lease/lane 去重，`9bf9682`/`00680bd` 已接 session heartbeat 限频续期、隔离重复 watcher 的清理；先核部署和续期次数，不重做重试逻辑，跨宿主重复 watcher 仍需单独计量。
- 在 `internal/credtools/{githelper,doctor}.go` 复用 `BrokerRemotePrefix`，传播有效 `BRIDGE_CRED_URL`（实测 Git remote：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`），给 doctor/部署 smoke 增加带明确 repo/ref 和时限的真实 `ls-remote` 检查，不以 `/healthz` 或 HTTP 200 代替。分类 route/非 Git 响应、401 helper/token、403 scope、上游和缺 ref；对 scope/route 不盲重试。`cmd/acp-remote/cred_dispatch.go:issueDispatchCredentialHandle` 已有按目标仓绑定和 `checkLaneCredPlane`（如 `85bbe68`），接上派发的显式 repo 元数据和每仓授权/租约票，先确定工作仓再 clone，实际 checkout 后二次核对。多仓用独立 scoped 票；不放宽 broker ref/repo 检查，不向执行端下发上游密钥。
- **发布新增前置**：`b296976` 已统一 `internal/credbroker/capability.go:DefaultLaneRefAllow` 的默认规则，`keystore.go:ValidateLaneRefSync` 会在入口 ceiling 不满足规则时阻止新 broker 启动。切流前由运维核对已批准的 entry policy、父租约与 lane 声明三层，暂不兼容就保持旧服务；候选用自己的 capability self 验目标 repo、operation、exact ref，再做 Git smoke。配置源一致也不会自动补发旧租约的权限；本次只读核验，不改策略。
- **收益**：本次同租约发现 **1 条可用的 Git 读路由替代 1 条失败路由**，不能外推成功率，也不证明有写权。对新租约的授权目标，验收样本（如每池每仓 10 次 fresh clone）目标 **10/10 成功**；越界 repo/ref 仍须拒绝，正确作用域任务因票签错而发生的重试目标 **0**。对写任务由授权方按派发目标 ref 核对 `ref_allow`；若做写 smoke，只用预授权、专用 smoke ref。生产减多少 403 要等按 `repo + op + reason + dispatch_id` 分组，不能与 #2 的 23 次重复计入。

### 6 · keeper / sched：轻量对账与回执补位，从长计划轮次中拆开

- `beta` 已有 `cmd/bridge/snapshot.go` + `internal/keepersnap.Collect`（`2bdbe46`），单次本地只读采磁盘/内存/锁及 transcript/inbox 元数据，无 watch、无网络、不读约 3.3 GB 转录正文；频繁递归 `stat` 仍非免费。`internal/dash/session_reconcile.go` 已有 registry/transcript/codeg UUID 对账；relay agent 不是活跃会话，只做存在性对账。`internal/taskqueue` 的 PID 等待票与 `internal/lanequeue` 的持久 SQLite 派发队列不同。后者已有 `d3cfe69` 的 13/8–18 slot policy、pause、done refill 和 30 s 合并窗；`9e56422` 含 backfill 假时钟验收，**不证明真实端点或自动回执已接线**。`cmd/bridge/laneq.go` 的 `serve` 需有效派发端点才启动；默认 tick 3 s。
- 复用 `keepersnap` 补 `active/queued/inflight`、来源/年龄/`unknown`，用会话 ID、真实 lease/receipt 与心跳计数，mtime 仅作线索，不能拿 `20–31` 当容量。`deploy/lane_inbox.py` 事件只做唤醒；在仓外 keeper 层接按 lane 游标去重的事件流，定期扫快照补漏；`done` 仍核验分支/commit/receipt 后才完成票。用 `internal/lanequeue/{control,dispatcher,store}.go` 接 verified receipt → fenced `complete` → refill，保留 `depends_on`、pause、真实容量和 18 上限。先 shadow 对比再接单写 owner/受控端点；`docs/dispatch-idempotency.md` 旧账本写入 fail-open 的情况要演练，自动补位路径无可靠接收/状态凭证时停止，accepted/unknown 不自动重发。keeper 长计划、低频扫描、只读分支头短 TTL 缓存可独立进行；最终结算和 broker 授权不可用缓存代替实时判定。
- **收益**：原 7–16 min 在 15 min 周期里占 **47–107%**，最长超过周期 **1 min**；轻量快照设 **P95 ≤30 s** 预算（若达到，P95 占周期 ≤3.3%，**不代表**计划本身从 16 min 降到 30 s）。若 60 s 的独立 SSH 唤醒轮询改为事件+5 min 兜底，固定探测 **60→12 次/h**（减 80%，不计事件重连）。有健康空槽时，补位等待预算约 **30+3 s** 加传输/核验时间，生产验收 verified done→dispatch **P95 <60 s**；只有旧路径仅靠 cron 时，才可用 `900 s` 最坏等待或均匀到达均值 `450 s` 作对照。有现存唤醒则按实际差分。分别量 `snapshot/plan/queue/provider` 耗时、源对账差、coalesced/timeout；重复派发与 slot 超卖均须为 0，等待需区分无空槽、依赖未满足与补位慢。

### 7 · dash：增量维护任务日志视图，而不是调低刷新频率

- `internal/dash/dash.go:1049–1063` 每次 `Collector.Refresh` 调 `internal/tasklog/tasklog.go:130–180` `Read`；即使只要默认 50 条，也全读当前段、JSON 解析、按 trace 合并再排序。`internal/dash/event_push.go:stateResponse` 的 rev/心跳只省响应，不省 Refresh。主面板默认 `-tasks` 非空；Compose 和 `entrypoint-dash-tasks.sh` 默认共读同一个 `tasks.jsonl`，`3768650` 已将默认轮询从 5 s 放慢到 10 s。
- 在 `internal/tasklog` 增加按路径的 reader/index：跟踪 dev/inode、offset 和不完整行，同一段只合并新增记录；无增量直接用快照，仅变化时更新 top N。轮转/截断或段失配时重建（仅比较 inode/size 不足以识别两轮之间的同 inode 截断并回长，需核对 offset 前锚点或段代号）；保留仅看当前段、start/end/重试与稳定排序语义，不盲拼 `.1`。限制索引和坏行大小，保留定期核对/退回全读；最后可让两个 HTTP 进程读同一份只读快照，但仍保留各自鉴权。对 append、坏行、rename、同 inode 截断、重启重建和交错 retry 用全读结果校验。
- **收益**：近 8 MiB 轮转阈值时，`8 MiB × 360 ≈ 2.81 GiB/h` **每 collector** 的逻辑输入；默认两面板约 **5.63 GiB/h**，单面板 5 s 时也约 5.63 GiB/h。不是磁盘实读。若一小时由 7 MiB 追加 ≤1 MiB 且不轮转，重扫至少 `7×360=2520 MiB`，增量含一次冷启动最多约 `8+1=9 MiB`（该情景 **>99.6%** 少读）；高写入/轮转按实测重新核算。沙箱合成当前段 8,388,534 B、18,157 trace、每 trace 一 start/一 end，`Read(50)` 在 Go 1.27.5、`GOMAXPROCS=2` 下 5 次平均约 **195.5 ms、47.4 MiB 分配/次**（`go test -benchmem -benchtime=5x` 临时 overlay）。不是生产 P95、存量 RSS 或改后实测。验收看 read/parse bytes、Refresh wall/alloc、GC、轮转后结果与全读一致。

### 8 · relay / tunnel：分别处理真实掉线、旧端关流、回压

- `internal/relay/relay.go:retireAgent` 的同名替换已导流并等旧流自然排空；`streamDropClass` 和 `/metrics` 已区分旧端 `remote-rst`（可含正常关流）、`tunnel-closed`、`local-overflow` 等，新端正常 FIN 不进 drop。`internal/tunnel/tunnel.go` 已有 v2 256 KiB 默认接收窗、每流有界写队列、优先心跳；`cmd/bridge/serve.go` 已有退避。继续无差别增大窗口或限频真异常会掩蔽故障。
- 双端部署并回放 `internal/relay/relay_{reregister_storm,stream_drop_class,backtest1433}_test.go` + tunnel 写队列测试。给 relay 指标按 backend/版本/终止类和打开流分母分层（含旧代 drain 活跃数/年龄、重启分段），另用 dispatch/receipt 区分用户面已恢复与中断。仅在样本证明需要时：对 `pong timeout` 与写队列/CPU 压力关联处理，慢流在 `internal/tunnel` 修公平性/回压而非加全局缓存；对强关型中断在 rollout drain/健康门修复，不回收仍有活跃请求的旧代；物理断连用已有 resume 语义，不重发 accepted 工作。
- **收益**：历史 **229 行/h**（916÷4）不能直接换算失败率。如果其中 30% 是迁移完即可消失的正常旧端 RST，例算约 **275 行/4 h** 的噪声减少，不是救回 275 个会话；实际比例未知。验收同名健康替换压测真实 drop **0**、正常 FIN 误计 **0**；真中断用 `tunnel-closed`/overflow 每千打开流及 accepted→unknown/P95 恢复时长衡量。没有按类基线前不承诺真中断改善百分比。

### 9 · MCP relay：先核计槽/回收生效，再按实测决定是否池化

- 旧 `3ea885d6` 的 `deploy/codeg-mcp-relay.py` 以 `threading.active_count() > MAX_CONN+2` 代理连接数，`MAX_CONN=24`。仅主线程+每连接 handler/pump 时，13 条占 27 线程，**第 14 条**稳态连接即拒，不是第 25 条；额外线程会更早。`beta` 的 `e26bfab`/`bc76a00` 已改显式 `ConnLimiter`（默认 64）、有界 header/首帧/闲置/退出回收和分原因统计；该缺陷不应再次开发。收尾 `68c937f` 还合入 `279276b` 等聚合器降级修复：委派 socket 缺失时保留 lane_notify/工作区工具，broker 调用仍报错，不能当成反馈通路已恢复。新端仍是经 lazy spawn 后每活动 MCP 连接各自 `Popen` 子进程，连接上限不是内存承诺。
- 按 #1 验证已运行的脚本和 Compose env，观察 `active/peak/denied/reclaimed` 分原因计数、子进程 PSS 与 cgroup 总量。若 18 个 lane 各有 1–2 条连接（含迁移重叠），需求模型 **18–36**，与 64 的计槽上限比较是 **28 槽**峰值余量，不代表宿主能同时承载 64 个子进程。先启用当前回收和设置压力保护，而非继续加上限；若唯一子进程的私有内存占比和复用率足够，再在 `deploy/codeg-mcp-{relay,workspace}.py` 把无状态本地调用提成有界 worker，按上下文保留单独的委派/授权与请求状态，不复用不相容 lane 的 stdio 会话；须证明取消、重连、隔离和故障回收。
- **收益**：若历史 **48 行/4 h** 都是旧计槽/泄漏且新实际峰值低于配置上限，该类拒绝可趋近 **0**；否则按原因调查，不能按日志行数算恢复 lane。验收固定 18 路加重连、慢握手/异常 EOF 回归，24 h 对比拒绝率、槽回到 active 基线且无新 OOM/P95 初始化退化。池化 **40–60 MB** 只是同轮估算，需按可少驻留的 worker 数 × 私有/PSS 边际成本 − 共享池成本复核，不与 #3 相加。

## 4. 实施顺序与依赖

1. **版本与基线（#1）**：发布负责人先登记线上 digest/配置、跑一轮同负载基线，隔离构建 smoke；候选须核对 beta 已有的 memory、relay/MCP、keeper snapshot/laneq、cred、checkout gate 修复。先并行准备入口 smoke 与 checkout 验证（#5 → #2）；**entry 启动校验或 fresh lease Git/readiness 不过，不停旧服务、不扩第二部署**。保留旧镜像与配置，回滚不需要重新构建。
2. **保护已有派发（#4、#5、#2）**：dash 队列 view 是低耦合快修，可在第一批带入；若确认有跨域队列且修复尚未上线，先由部署方临时禁用该面板 `-exec-queue` 采集而非停调度。先验证有效 broker 路径和现有目标 repo/ref 授权，再验现有 checkout gate、补 bootstrap；上线用真实 lease 与允许/不允许的仓/ref 测试，未知不视为 ready。
3. **第二部署小流量验证（#3、#8、#9）**：滚动更新服务和执行端，先核已有计数、终止原因、退避/回收和内存设置实际生效。以匹配负载的 4 h 桶作差分，至少跨一个 24 h 窗口看 OOM、拒绝、reset、恢复和新租约成功率；不同时改内存、连接上限和窗大小，否则无法归因。发生 accepted 重发、错仓授票、真实中断或 OOM 增长立即停止扩量，回滚变更项。
4. **去掉轮询的重复工作（#7 → #6 接线）**：可并行开发 tasklog 增量、keeper 基础快照和只读 shadow；接入高频事件/快照前，先消掉全扫与读取写入。keeper 先对齐 UUID/实活及队列 owner，再接 verified done/refill，确认派发端点、幂等和保底对账；最后关旧轮询派发，不能两处同时写。若验证后宿主仍缺余量，再试 MCP 池化/采集器合并，单项 A/B，不把估算叠加。

## 5. 本次验证与相关证据

- 执行端通过 `cred-git-helper` 对 broker 前缀做 `ls-remote`、fresh clone `beta`，同通路取 `main`，未向 GitHub 直接递交其他凭据。比较快照与 `beta` 后复核报告内各个代码路径、Compose 默认和已有提交。
- 沙箱 `9e56422`：`go test` 的 `internal/{tasklog,taskqueue,keepersnap,sched,relay,tunnel,credtools,lanequeue}` 八包、dash 的 keeper 快照/会话对账与 broker 的双 Git 前缀定向测试通过；Python MCP 准入/生命周期和 cred ingress 三套测试通过。重核 `68c937f`：`internal/sched` 的隔离/暖池、`cmd/acp-remote` 的 checkout/MCP gate、`internal/credbroker` 的 watcher 单飞定向测试与 `deploy/test_codeg_mcp_workspace_degraded.py` 两项均通过（Go 用 1.27.5 离线缓存）。续跑 `d0c7bcb` 的 broker ref policy、ACP heartbeat、credtools watcher 锁的定向 Go 测试均通过。任务日志微基准不是生产数据，本分支不含实现代码。
- 相关基线/独立验证：[Git ingress](../reports/gitrelay-nginx-expose-v3-20261216.md)、[MCP 上限](../reports/mcp-relay-conn-limit-20261216.md)、[checkout gate](../reports/checkout-readiness-gate-v2-20261216.md)、[暖池 gate](../reports/lease-warm-pool-v2-1757-20261216.md)、[keeper 映射](keeper-integration-mapping-20261216.md)（旧 beta 结论以本次重核为准）、[laneq 现状](lane-queue-mvp-20261216.md)、[补位测试](../reports/lanequeue-backfill-backtest-20261216.md)、[broker 策略同步](../reports/lane-brokerpolsync1918-20261216.md)、[续期接线](../reports/cred-renew-heartbeat-20261216.md)。待控制面补采：运行中的服务/脚本 SHA、两个 dash 的实际状态路径与写者 PID 域、4 h 的原始原因分布、keeper 每阶段耗时、真实派发端点和 receipt 完整率。

## 6. 新问题

| 发现 | 证据、状态与交接 |
|---|---|
| Git health 绿但 discovery 不可用 | 同租约裸路径 `200 text/html`，带 `/v1/cred` 路径成功；checkout 阻塞已恢复，裸入口修复已在 beta，线上配置待核。`lane_notify` seq 1、5、6。 |
| MCP 线程数误作连接数 | `3ea885d6` 静态确认；`beta` 已修，线上运行 SHA/拒绝归因待核。seq 2、6。 |
| dash 双面板反复读取同一任务段 | `beta` 10 s（更正快照的 5 s），两面板配置均启用；合成基准确认重复解析有成本，不是生产盘流量。seq 3、6、8。 |
| dash 读队列有写副作用 | `beta` 源码确认；跨 PID namespace 误删是条件性风险，先加纯读并核对真实 writer namespace。seq 4、6、8。 |
| 切换脚本先停后构建 | `beta` 源码确认，构建失败可让系统留在已停状态；按 #1 分阶段，未执行线上切换。seq 7。 |
| 会话反馈 broker 不可达 | `check_user_feedback` 返回 `No such file or directory (os error 2)`，同租约 `lane_notify` 正常落盘；`68c937f` 已合入聚合器降级，不能修复不存在的反馈 socket，部署/委派生命周期待核。 |
| 空仓门仍不能自行重建 Git | `68c937f` 已补原先缺失的 ACP/暖池门；ACP 一次文件重推仍不含 `.git`，origin 可达也不等于声明仓/ref 正确。上线先用真实 fresh lease 验证，再补 scoped bootstrap，勿重写门。收尾版本变化见 seq 9。 |
| 调查分支发布被现有 ref 作用域拒绝 | 首次普通 push 至 `refs/heads/investigate/infra-perf-gpt62sol-20261216` 返回 HTTP 403，随后 `ls-remote --exit-code` 为 2（无匹配 ref）。broker audit `2026-12-16T11:57:07Z` 同 trace、`op=push`、同目标 ref，`code=scope-exceeded`（seq 9）。迁移后自己的 capability self 返回 HTTP 200：repo 匹配、push op 存在，但目标 ref 不获准；未重试写入。由已有该 ref 写权的发布者接手；不改推其他 ref、不扩大策略。 |
| 旧租约中断后报告工作树未迁移 | 新执行端的 `/tmp` 未找到旧目录；按原会话中一次成功写入及两次成功修改的回执恢复，不重跑调查。任务结算不能仅凭本地 commit；应在远端 SHA 已独立核对或有可交接制品之后登记状态。 |

通知 lane：`infra-perf-gpt62sol-20261216`，trace `37ab38c8`。本次报告为调查分支的单一文档提交，未合并 `main`/`beta`，未部署、未重启。
