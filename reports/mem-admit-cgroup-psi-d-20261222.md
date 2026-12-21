# mem-admit-cgroup-psi-d-20261222 结算报告

结论：DONE（仅本分支已提交并推送；未合并 beta/main，未部署）。
最终 marker: `MEM-ADMIT-CGROUP-PSI-D-DONE`

## Gate0（结算时实测）

| 检查 | 结果 |
|---|---|
| hostname ≠ 控制面 `hcss-ecs-47d5` | `7387b249ed67`（通过） |
| `/work` 存在且 `/work/bridge` 是 git 仓库 | 通过（worktree `/work/bridge-memadmit-d`） |
| remote 经 `insteadOf` 走 `code.stickland.top` 凭据代理 | 通过；4 条 `url.https://code.stickland.top/v1/cred/v1/git/git/{github,cnb}/.insteadof` |
| 磁盘空间 | `df -h /work`：`105G` 可用（通过） |
| 操作边界 | 只推 `fix/mem-admit-cgroup-psi-d-20261222`；未登录匿名 github；未记录任何凭据值 |

## 基线四条逐条核验与补齐

基线：`beta 176a35c2` + checkpoint `37dff2c8`。已有部分不改写：cgroup-first 内存帧与
`instance_id+boot_id` 去重（`internal/sched/mem_account.go:8,25,57,69`）、平台期账本/headroom/token
bucket（`internal/sched/plateau.go:240,275`、`internal/sched/plateau_bucket.go`）。

1. **加权 MB 预算（非个数）+ CPU 核预算 —— 基线缺失，已补**
   - `internal/sched/policy.go:53-63` 新增 `MaxLocalMB/AgentWeightMB/MaxLocalCPUCores/AgentCPUCores/AdapterCPUCores`；`normalize()` `policy.go:600-625` 负值钳到 0（0=不限），maps 初始化。
   - `internal/sched/decide.go:1334` `localBudgetCheck`：按 agent 权重（`AgentWeightMB`→`AgentCostMB`→`localCost`）汇总在租本地 lease + agent 请求 MB；CPU 核按 `AgentCPUCores`（缺省 1）+ `AdapterCPUCores * adapterCount`；超限复用 `WaitReasonResourcePressureMem/CPU`（`decide.go:27,29,1378,1381`）。
   - `decide.go:694-702,926` 将预算结果接入 `localFits`/`localGate.BudgetCode`，不会跳过后续内存 headroom 检查。
   - 保持 `no_self_limits_test.go` 约束：新字段默认 0，旧 `MaxLocalCLI/MaxLocalAdapters` 默认仍为 0（`TestLocalBudgetDefaultsUnlimited` 验证 2 个 CLI 不排队）。

2. **zombie `waiting_token` 豁免 + wait/exec 分段 —— 基线全仓无命中，已补**
   - `internal/sched/codegapi.go:30-39` `CodegConnection.WaitingToken/WaitPhase`。
   - `internal/sched/reap.go:1036-1055` `WaitPhaseToken/WaitPhaseExec/WaitPhaseExecuting` + `ClassifyWaitPhase`（显式 phase 优先，`Status=waiting_token` 兼容）。
   - `reap.go:1114-1116` 僵尸回收对 `waiting_token` 直接豁免；`reap.go:1225-1230` 排队超时对 `waiting_token` 豁免、`executing` 不按 idle 回收、`waiting_exec` 正常可回收并分段。
   - `reap.go:185-186,1306-1324` 每条连接经 `notePhase` 去重计数，输出 `WaitToken/WaitExec/Executing/WaitTokenExempt`，避免僵尸+排队路径重复计数。

3. **fail-open 记账 —— 基线只放行不记账，已补**
   - `internal/sched/plateau.go:234-237` `AdmitResult.FailOpen/FailOpenReason`；`plateau.go:570-572,603-604` 未知内存或账本失败时标记。
   - `plateau.go:631-643` `recordFailOpen` 单调计数 + last reason + 结构化日志 `sched_admission_fail_open`（带 `fail_open_count/reason`）。
   - `plateau.go:669-671,699-701` `AdmissionStatus.FailOpenCount/LastFailOpenMS/LastFailOpenReason`。
   - `plateau_bucket.go:173,180,233` 新增 `reserveAndConsumeAccounted`（状态不可用原因 `state_unavailable: <err>` 透出），保留 7 返回值 `reserveAndConsume` 包装以稳定既有测试签名。

4. **嵌套 env 继承 —— 基线 `Hello` 无 env、shim 无白名单，已补**
   - `internal/proto/resume.go:44,114-127` `Hello.Env string` + `EncodeHelloEnv/DecodeHelloEnv`（用 JSON 字符串保持 `Hello` 可比）。
   - `internal/sessionclient/pump.go:51,1289` `Config.Env`，仅在首次创建分支随 Hello 发送。
   - `internal/server/session.go:1186` 解析 `hello.Env`；`session.go:826,897-948` `mergeSessionEnv/sanitizeSessionEnv`：仅合法变量名/无 NUL，≤64 键且 ≤32KB；会话专属 `TMP/TEMP/TMPDIR` 优先，调用方不可覆盖。
   - `cmd/bridge/nested_env.go:5-45` 显式白名单 `BRIDGE_NESTED_ENV`（逗号分隔，非法名/空值丢弃，≤64）；`cmd/bridge/shim.go:643` 传入 `nestedEnvFrom(os.Getenv)`。不隐式全量继承，不覆盖用户/后端已设 `NODE_EXTRA_CA_CERTS`/`SSL_CERT_FILE`。

## 附加审计项

- **覆盖率**：仓库无 mem-admit 专用覆盖率遥测；现有 coverage/watermark 概念在 DB/dash 源水位（`internal/bridgedb/dash_sources.go:28`、`cmd/bridge/laneq.go:276-281`）。本次用 Go 语句覆盖率实测（命令见下）：sched 79.2%、proto 63.3%、server 86.3%、sessionclient 83.3%、lanequeue 73.0%、cmd/bridge 40.3%。已补关键新分支夹具（默认不限、XL、adapter CPU、phase 优先级、env wire、P0 队首）。
- **XL 独占**：基线无 XL/独占概念（全仓仅 fslock/独占端口/独占目录命中）。通过加权 MB 预算权重=整机预算实现独占语义，`TestLocalWeightedMBExclusiveXL` 验证 XL 后第二个本地请求排队 `resource_pressure_mem`；未新建独立 XL 类型/字段，避免重复造概念。
- **P0 队首**：`internal/lanequeue/store.go:379,1372,1489,1531,1567` 队列按 `priority DESC, enqueued_at_ms ASC, ticket_id ASC` 排序；`internal/taskqueue/taskqueue.go:241-250` 同样 Priority 降序、FIFO。`channelhealth.TaskP0="p0"`（`internal/channelhealth/types.go:17`）并由 `cmd/bridge/channelhealth.go:210` 校验。新增 `TestP0PriorityStaysAtQueueHead`：后入队高优先级票 Position=1、PeekNext/ReadView/Claim 都先取 P0。说明：channelhealth 到 lanequeue 的 priority 数值映射仍由调用方提供，未统一常量。
- **影子出口**：未新增 shadow 行为（新预算默认 0=不限，显式配置才生效）。既有 shadow 均登记出口/到期：`docs/lifecycle-registry.md:33`（reconciler-owner，2026-12-28 停止/删除）、`:40`（sched providerWeightShadow，启用或删除）、`:41-43`；`internal/sched/costdispatch.go:1,26,128-131,315` 默认关不影响现行排序；`internal/lanequeue/unified.go:5,140-174` 显式 `ReadUnifiedView` 观测出口。`python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=92 cap=41 dead-code=7 dual-write=10 kill-switch=13 shadow=13 workaround=8`，`RC=0`。

## 红→绿证据

基线红（临时 detached worktree `37dff2c8`，拷入新夹具后运行）：
`go test ./internal/sched ./internal/proto ./internal/server ./internal/lanequeue ./cmd/bridge -run 'TestLocalWeightedMB|TestLocalCPUCore|TestReapWaitingToken|TestAdmissionFailOpen|TestNestedEnv|TestSanitizeSessionEnv|TestHelloEnv|TestP0Priority' -count=1`
→ `RED_RC=1`。关键缺口原文：
- `unknown field Env in struct literal of type Hello` / `undefined: EncodeHelloEnv` / `DecodeHelloEnv`
- `p.Local.AgentWeightMB undefined` / `MaxLocalMB undefined` / `MaxLocalCPUCores undefined`
- `unknown field WaitingToken in struct literal of type CodegConnection` / `undefined: WaitPhaseExec`
- `undefined: sanitizeSessionEnv` / `nestedEnvFrom`
（P0 队首夹具在基线已绿，属既有能力回归保护。）

实现过程红→绿（修复前实测）：
- 加权 MB 夹具失败：`claude 300 + pi weight 400 > 600 must queue by weighted MB: mode=local`（原逻辑只看个数/默认成本，改为按 agent 权重计 `localBudgetCheck`）。
- zombie/queued phase 双计数失败：`waiting_exec should be segmented and reclaimed: WaitExec:2`、`waiting_token queued must be exempt: WaitToken:2 WaitTokenExempt:2`、`executing must not be reclaimed as queued idle: Executing:2`（加 `notePhase/phaseSeen` 去重）。
- fail-open 状态失败夹具：`updateJSON` 会 `os.MkdirAll` 父目录，缺父目录不报错；改用“已存在目录路径”制造真实写失败，验证 `FailOpenCount=1` + `state_unavailable` reason。

绿（最终提交 `65c0d1bd` 后）：
- `go test ./internal/sched ./internal/proto ./internal/server ./internal/sessionclient ./cmd/bridge ./internal/lanequeue -count=1` → 全部 `ok`，`RC=0`（含既有 admit `PASS_TO_PASS`：`TestMemAdmissionUsesCgroupHardLimit`、`TestMemAdmissionKaggleCgroupNoRegression`、`TestMemAdmissionUnknownDoesNotReject`、`TestMemAdmissionStaleDoesNotReject`、`TestMemAdmissionMissingAvailDoesNotReject`、`TestPoolAdmissionEvaluatesAliasOnce`、`TestDedupeCandidatesByInstanceAndBoot`，以及 `internal/sched/no_self_limits_test.go`）。
- `go build ./...` → `BUILD_RC=0`；`go vet ./...` → `VET_RC=0`。
- `go test -cover ./internal/sched ./internal/proto ./internal/server ./internal/sessionclient ./internal/lanequeue ./cmd/bridge -count=1` → `COVER_RC=0`（覆盖率见上）。

## 真实冒烟（模块/命令/原文 rc）

模块：`internal/sysprobe`（cgroup/meminfo 内存帧、disk UNKNOWN）+ `internal/sched`（候选去重/内存准入/加权预算/waiting_token/fail-open）+ `internal/proto/server/sessionclient/cmd/bridge/lanequeue`（嵌套 env、P0 队首）+ 真实编译 `./cmd/bridge` 调 `sched policy -json`、`sched why`（真实 Decide 路径）。

命令：
`bash scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh`

结果原文末段：
```
CLI_POLICY_RC=0
CLI_WHY_RC=0
SMOKE_RC=0
```
进程退出码：`0`。脚本内真实二进制校验了 `max_local_mb`/`max_local_cpu_cores` 配置读入，并以 `max_local_mb=1, agent_weight_mb.claude=300` 令 `sched why` 输出 `wait_reason: resource_pressure_mem`。

## 新问题（new problems）

- 无 P0 新阻塞、无凭据泄漏、无数据丢失。
- 发现两个非阻塞缺口已记入下方 PLAN：① `channelhealth.TaskP0` 与 `lanequeue.Priority` 无共享映射常量，调用方各自传值；② mem-admit 无独立覆盖率遥测，当前只有测试覆盖率和 DB 源水位。

## 全流程（资源/缺失影响/债务入 PLAN）

- **改动模块**：`internal/sched`（policy/decide/reap/plateau/plateau_bucket + 新夹具）、`internal/proto`（Hello.Env + 夹具）、`internal/server`（session env + 夹具）、`internal/sessionclient`（Config.Env 透传）、`cmd/bridge`（nested_env/shim + 夹具）、`internal/lanequeue`（P0 队首夹具）、验收 smoke 脚本与报告。
- **若缺失的影响**：
  - 缺加权 MB/CPU 预算：本地准入只能按 CLI 个数/单次内存估算，无法阻止多个中等会话叠加超预算或 XL 与其它会话共置。
  - 缺 `waiting_token` 豁免/分段：等待模型令牌的存活连接会被当僵尸/空闲排队回收，造成会话抖动与误杀。
  - 缺 fail-open 记账：内存未知或账本写失败时虽然放行，但运维不可见、无法告警与复盘。
  - 缺嵌套 env：子会话无法按显式白名单继承必要环境，或若直接用全量 env 会污染/覆盖会话隔离 TMP 与 CA 配置。
- **测试夹具资源**：全部在 `t.TempDir()` 或 smoke `mktemp -d` 临时目录，结束自动清理；未改生产状态、未写 lease。
- **债务入 PLAN**：
  1. `PLAN`: 统一 `channelhealth.TaskP0/TaskNormal/TaskVolume` 到 `lanequeue.Priority` 的映射常量（避免调用方魔法数）。
  2. `PLAN`: 为 mem-admit 增加运行时覆盖率遥测（unknown/stale/cgroup/meminfo 命中率、fail-open 率）并对接 dash。
  3. `PLAN`: 为 XL 独占建立显式策略权重预设/文档，避免各配置手填整机 MB。
  4. `PLAN`: 现有 shadow 条目按生命周期注册表到期日（2026-12-28 等）执行启用或删除评估。

## 提交与自检

- 分支：`fix/mem-admit-cgroup-psi-d-20261222`
- 提交：`203ba594`（实现）、`65c0d1bd`（补测 + smoke CLI）
- `git ls-remote origin refs/heads/fix/mem-admit-cgroup-psi-d-20261222` → `65c0d1bdc2458bd9115e48771b31ea08ecfad915`，相对基线 `37dff2c8` 唯一提交 2 条，头 ≠ beta/checkpoint。
- 未合并 beta/main，未部署。

MEM-ADMIT-CGROUP-PSI-D-DONE
