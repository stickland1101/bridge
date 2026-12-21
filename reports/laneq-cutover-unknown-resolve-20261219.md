# laneq cutover 三项 UNKNOWN 复核与 shadow 上线前置（2026-12-19）

- 分支：`fix/laneq-cutover-unknown-resolve-20261219`
- Marker：`LANEQ-CUTOVER-UNKNOWN-RESOLVE-DONE`
- Repo：`bridge`；基线 `origin/beta` = `d5fdd31`（`merge(beta): batch BG batchbf`）
- 隔离工作树：`/work/bridge-laneq1018`；会话 tmp：`/tmp/laneq1018-5b3db927/`
- 本支只新增报告与只读先失败验收脚本；**未启用/启动 `serve`、未改生产配置、未写生产状态、未推 `main`/`beta`**。

## 1. 结论（先看）

| 6424 UNKNOWN / 事项 | 在 beta `d5fdd31` 的结论 |
|---|---|
| `serve` 常驻 wiring 是否可用 | **PASS（契约/接线）**：compose profile + systemd + entrypoint + Dockerfile + healthcheck 齐全；`95040d9` 后这些运行文件零 diff；此前 deploy-owner 真跑 owner/health 冒烟记录 `healthcheck-laneq: OK`；新脚本静态两检均 PASS |
| 单实例行为 | **PASS（实现/既有真跑）**：`cmd/bridge/laneq.go` 持 `<queue>.serve.lock` + `fslock.TryLock`，第二实例 `rc=2`；`95040d9` 后实现零 diff，既有真跑记录第二实例被拒；残余缺口是无独立 Go 回归测试 |
| pause / rollback | **PASS（实现/测试/既有真跑）**：`Pause`/`Resume` 持久化 `queue_paused`，dispatcher tick 与逐 claim 均重查暂停；pause 停新派发但不停自动结算；相关 Go 测试重跑通过；既有真跑 pause 后无新派发、resume 恢复 |
| shadow 双跑验收判据 | **已定义并落成先失败脚本**：`scripts/laneq-shadow-cutover-acceptance.sh`，当前无真实隔离数据 → `rc=2`、`pass=7 fail=0 unknown=6`，判定 **NO-GO** |
| shadow 双跑切流本身 | **NO-GO（数据/环境 UNKNOWN，不是代码 FAIL）**：需真实隔离 shadow queue/ledger/sink 证据满足 §4 判据后再 GO |
| 6424 其余两项 | `6384`（shadow fix `ca2b17b`）已确认是 `d5fdd31` 祖先；`6408` deploy-owner 核验提交 `95040d9` 已确认是 `d5fdd31` 祖先，已并入 beta |

**总判定：常驻 wiring / 单实例 / pause-rollback 可判 GO；shadow 双跑切流仍为 NO-GO，待真实证据。**
本支只推报告分支，**尚未合并 beta/main；settlement 待合并后完成**。

## 2. 基线、祖先与隔离事实

```text
HEAD = origin/beta = d5fdd31dd389fb63f231ddb4956f15bf7f985bce
ca2b17b ancestor_of_HEAD = YES
95040d9 ancestor_of_HEAD = YES
a61844e ancestor_of_HEAD = YES
2e76226 ancestor_of_HEAD = YES
afd52b5 ancestor_of_HEAD = YES
a5f85ba ancestor_of_HEAD = YES
5f3e9c0 ancestor_of_HEAD = YES
```

- `ca2b17b..d5fdd31` 的 laneq 运行路径（`cmd/bridge/laneq*.go`、`internal/lanequeue`、
  `internal/laneqsink`、`deploy/docker`、`deploy/systemd`）与 `95040d9` 相比 **零 diff**；
  期间只有其他模块、文档/示例、测试与 preflight 脚本变更。
- Gate0：cwd 在 `/work/bridge-laneq1018`；git root 为该隔离工作树；`/work/bridge` 是
  git worktree 且与隔离 clone 不同；`BRIDGE_CRED_LEASE` set；`/work/bridge` 与隔离 clone
  origin 均为 `code.stickland.top` broker，`insteadOf` 含 GitHub rewrite；`df -Pk /work`
  可用约 `1.05e8 KB`（>20GiB）。凭据值未记录。
- 环境：`BRIDGE_LANE_QUEUE` / `BRIDGE_DISPATCH_LEDGER` / `BRIDGE_LANE_SINK_LEDGER`
  均未设置；未启动任何 `bridge laneq serve`/`sink`。

## 3. 四项代码现状复核与缺口

1. **serve wiring（PASS）**
   - `deploy/docker/compose.control.yml` 的 `laneq` profile 使用
     `entrypoint-laneq-owner.sh`；Dockerfile 安装 owner entrypoint 与
     `healthcheck-laneq.sh`；systemd `bridge-laneq-owner.service` 调 `laneq serve`，
     `bridge-laneq-sink.service` 调 `laneq sink -sink-mode shadow`。
   - `cmd/bridge/laneq.go` 启动前调用 `ValidateShadowQueueIsolation` /
     `ValidateShadowSinkIsolation`，且在 `lanequeue.Open` 之前执行 `disp.Check()`。
   - entrypoint 对 shadow 三路径（`BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、
     `BRIDGE_LANE_SINK_LEDGER`）与 truthy `BRIDGE_LANE_SINK_MODE=real` fail-closed，
     并校验 sink/health 监听仅 loopback；owner 进程组用 `wait -n` 同生共死。

2. **单实例（PASS，测试缺口低风险）**
   - `cmd/bridge/laneq.go:549-562`：`lockPath := store.Path() + ".serve.lock"`，
     `fslock.TryLock(lockFile, true)`，失败打印
     `bridge laneq serve: 已有进程持有单实例锁 <path>` 并 `os.Exit(2)`。
   - 缺口：仓库内**无独立 Go 自动化测试**覆盖第二个 `laneq serve` 的 `rc=2` 拒绝；
     当前证据来自代码静态契约 + `reports/laneq-deploy-owner-verify-20261219.md`
     既有真跑冒烟（`rc=2`）。建议后续补 CLI 集成回归。

3. **pause / rollback（PASS，运行注意事项）**
   - `internal/lanequeue/control.go` 持久化 `queue_paused` / `pause_reason` /
     `pause_at_ms` 与 `queue_paused` / `queue_resumed` 事件；`dispatcher.go` 首段读
     `Store.Paused(ctx)`，并在逐 claim 循环中再次读 `pauseNow`，防止 tick 中途 pause
     后继续领票；自动结算在 pause 下仍运行，因此 pause 仅停新派发。
   - 测试重跑：`TestPauseBlocksDispatchAndResumeRollsBack`、
     `TestPauseLandingMidTickStopsNewDispatch` 等全通过。
   - 运行注意事项（沿用既有缺口）：`deploy/docker/healthcheck-laneq.sh` 要求
     `paused=false`，所以人工 pause 期间 healthcheck 必然非 healthy；执行 pause 演练前
     必须确认外层编排器不会按 unhealthy 自动重启，否则用 `laneq pause` 后容器可能被重启拉回。
   - rollback 应使用 `bridge laneq resume` 恢复派发；先修根因，再按 §4 验收重跑。

4. **shadow 双跑判据与验收脚本**
   - 新脚本 `scripts/laneq-shadow-cutover-acceptance.sh`（只读，退出码：0 GO /
     1 NO-GO 有 FAIL / 2 NO-GO 只有 UNKNOWN / 3 Gate0 BLOCKED）。
   - 静态 6 项：`contract.serve_wiring`、`contract.serve_fail_closed`、
     `contract.single_instance`、`contract.pause_rollback`、`contract.health_shutdown`、
     `contract.regression_tests`；加 `gate0` 共 7 PASS。
   - 运行证据项（详见 §4）：队列隔离、`ready` 备票 ≥6、未处于 paused、最近补位延迟
     ≤1min 且无卡住 pending、dispatch ledger 执行级零双派、sink ledger 有
     `mode=shadow/outcome=shadow/http_status=200` 记录且零非 shadow。
   - 与既有 `scripts/laneq-cutover-preflight.sh` 关系：旧脚本继续负责 keeper standby
     ≥6 / 双派零 / 补位 ≤1min 的常规检查；新脚本补齐 shadow 专属隔离路径强制、队列
     pause 残留、执行级 `accepted external_id` 变更、sink 模式证据与静态 wiring 回归，
     适合作为 shadow 上线先失败门禁。

## 4. shadow 双跑验收判据与上线前置清单

### 4.1 判定判据（必须同时满足）

1. **隔离三路径显式且非生产**：`BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、
   `BRIDGE_LANE_SINK_LEDGER` 均显式指向专用隔离路径，不得位于
   `/home/{collin,bridge}/.local/state/bridge`、`/root/.local/state/bridge`、
   `/tmp/bridge-state`；任一生产/共享路径立即 FAIL。
2. **keeper standby 备票**：隔离 queue 中 `state='queued'`、未过 deadline、可尝试、且
   依赖已完成（或非终态）的票 ≥ `LANEQ_CUTOVER_MIN_BACKUP`（默认 6）。
3. **pause 已回滚**：`meta.queue_paused != 1`；若为 1，须先 `bridge laneq resume`，
   否则 FAIL。
4. **补位时延 ≤1min**：`refill_pending=0`、`refill_requested_at_ms>0`、
   `last_refill_at_ms>=refill_requested_at_ms`，且
   `last_refill_at_ms - refill_requested_at_ms <= LANEQ_CUTOVER_REFILL_LIMIT_MS`
   （默认 60000）；`refill_pending=1` 超过预算 FAIL，未超预算或无证据 UNKNOWN。
5. **执行级零双派**：dispatch ledger（含 `.1` 轮转）按执行生命周期检查：同一
   `dispatch_id` 的 `started` 未遇终态前不得出现第二个 `started`；`accepted` 的
   `external_id` 在同一 open 执行内不得变化；`receipt`/`abandoned`/`settled` 关闭执行；
   `unknown` 不关闭执行（保持 fail-closed）。
6. **shadow sink 实跑证据**：sink ledger 至少 `LANEQ_CUTOVER_MIN_SHADOW_RECORDS`
   （默认 1）条 `mode=shadow && outcome=shadow && http_status=200` 记录；零非 shadow
   记录、零 malformed；若存在 `mode=real` 立即 FAIL。

### 4.2 shadow 上线前置清单（逐项打勾，全部满足才可切流）

- [ ] 部署前确认代码基线包含 `ca2b17b` 与 `95040d9`，且工作树为干净发布 commit。
- [ ] `BRIDGE_LANE_SINK_MODE=shadow` 显式设置；绝不设置 `BRIDGE_LANE_ALLOW_REAL=1`。
- [ ] 三个隔离路径显式写入 env，且路径不在生产前缀下；shadow sink ledger 为独立文件。
- [ ] `deploy/docker/laneq.env.example` / systemd env 示例已按实际路径填写，未复用生产 queue。
- [ ] 仅启用一个 owner/sink 组合（compose `laneq` profile 或 systemd 二选一，不同时启双份）。
- [ ] token 只经 `BRIDGE_LANE_DISPATCH_TOKEN` env 注入，不出现在命令行/日志；entrypoint 已校验。
- [ ] sink 与 health 监听地址仅为 loopback（`127.0.0.1:8790/8791` 或等价）。
- [ ] 确认外层编排器对 `paused=false` healthcheck 的 autoheal/restart 策略；人工 pause 演练
      前暂停 autoheal，避免 pause 被重启打断。
- [ ] 预置隔离 queue 的 keeper standby 备票 ≥6，并确认依赖已满足、未过期。
- [ ] 执行 `bridge laneq pause` 演练后已用 `bridge laneq resume` 回滚，复查
      `/healthz` 为 `paused=false`、sink `mode=shadow`、`healthcheck-laneq: OK`。
- [ ] 启动后真跑一次单实例检查：同 queue 再开第二个 `laneq serve` 必须 stderr 命中
      `已有进程持有单实例锁` 且 `rc=2`，不得只依赖代码阅读。
- [ ] 真跑 `bridge laneq help`（期望 rc=0）；`status` 当前不存在（见 §6），改用
      `bridge laneq list -json` 与 serve/sink `/healthz` 观察状态。
- [ ] 产生真实 shadow 记录后，以显式三路径运行
      `bash scripts/laneq-shadow-cutover-acceptance.sh`，必须 `rc=0`、`fail=0 unknown=0`
      才可 GO。
- [ ] 留存输出、`/healthz` JSON、ledger 行数与时间戳、执行人/时间；若任一项 FAIL，保持
      NO-GO，不切换 real、不启 `BRIDGE_LANE_ALLOW_REAL`。

### 4.3 回滚步骤（shadow 阶段）

1. 需要停止双跑时先 `bridge laneq pause`（停新派发，结算继续）；记录 pause reason/time。
2. 保留隔离 queue/ledger/sink ledger 原文用于复核；不要清空或指向生产路径。
3. 根因修复后按 §4.2 重跑验收；通过后用 `bridge laneq resume` 恢复并复查 `/healthz`
   与 ledger；不要直接改 meta 绕过。

## 5. 这次实际执行的先失败验收

```text
$ cd /work/bridge-laneq1018
$ bash -n scripts/laneq-shadow-cutover-acceptance.sh
script_syntax_rc=0

$ env -u BRIDGE_LANE_QUEUE -u BRIDGE_DISPATCH_LEDGER -u BRIDGE_LANE_SINK_LEDGER \
    bash scripts/laneq-shadow-cutover-acceptance.sh
PASS    gate0
PASS    contract.serve_wiring
PASS    contract.serve_fail_closed
PASS    contract.single_instance
PASS    contract.pause_rollback
PASS    contract.health_shutdown
PASS    contract.regression_tests
UNKNOWN runtime.queue_isolation
UNKNOWN runtime.keeper_backup_tickets
UNKNOWN runtime.pause_rolled_back
UNKNOWN runtime.refill_within_1min
UNKNOWN runtime.double_dispatch_zero
UNKNOWN runtime.shadow_sink_evidence

SUMMARY pass=7 fail=0 unknown=6
rc=2
DECISION: NO-GO (fail=0 unknown=6)
```

- 6 个 UNKNOWN 全部是“未提供真实隔离 queue/ledger/sink 证据”，未伪造成 PASS；无 FAIL，
  所以当前退出码为 2（NO-GO/待证据），不是 1。
- 合成夹具自测（**仅验证脚本逻辑，不是真实双跑证据**）：临时 SQLite queue（6 张 ready
  票、未暂停、最近 refill 4s）+ 合法 ledger + 3 条 shadow sink 记录 → `rc=0`、
  `pass=15 fail=0 unknown=0`；同夹具插入同一 `dispatch_id` 第二个未闭合 `started` →
  `rc=1`、`runtime.double_dispatch_zero FAIL violations=1`。

## 6. 真实 laneq CLI 冒烟（verbatim）

二进制由当前 `d5fdd31` 构建：`go build -o /tmp/laneq1018-5b3db927/bridge ./cmd/bridge`
（`build_rc=0`）。在隔离 `HOME`、未设置 `BRIDGE_LANE_QUEUE` / `BRIDGE_DISPATCH_LEDGER` /
`BRIDGE_LANE_SINK_MODE` / `BRIDGE_LANE_SINK_LEDGER` 下真跑：

```text
$ bridge laneq help
rc=0  stdout_bytes=2328  stderr_bytes=0
首行: 用法: bridge laneq <enqueue|list|cancel|complete|pause|resume|serve|inbox-wake|sink|sink-log> [flags]

$ bridge laneq status
rc=2  stdout_bytes=0  stderr_bytes=2360
stdout: (空)
stderr 原样开头:
未知 laneq 子命令 "status"
用法: bridge laneq <enqueue|list|cancel|complete|pause|resume|serve|inbox-wake|sink|sink-log> [flags]
...
```

结论：`help` 正常（rc=0）；**`laneq status` 子命令在 beta `d5fdd31` 不存在**（rc=2，
stderr 为未知子命令 + 用法），不是环境/参数错误。当前替代观测：
`bridge laneq list -json` 与 serve/sink `/healthz`/`healthcheck-laneq.sh`；建议后续单独
加 `status` 别名并补回归，但本轮按要求只做报告/脚本，不修改 CLI。

## 7. 测试与验证记录

全部在隔离 checkout 重跑：

```text
go test ./internal/lanequeue ./internal/laneqsink ./cmd/bridge ./internal/dispatch -count=1
  ok internal/lanequeue
  ok internal/laneqsink
  ok cmd/bridge
  ok internal/dispatch
  go_test_rc=0

python3 deploy/test_laneq_deploy_owner.py -v
  Ran 11 tests ... OK
  deploy_test_rc=0

bash -n scripts/laneq-shadow-cutover-acceptance.sh
  script_syntax_rc=0
```

未启动 `serve`/`sink` 生产或临时常驻服务；未写生产 DB/记账文件/部署配置。既有
`reports/laneq-deploy-owner-verify-20261219.md` 的 owner/health 真跑与第二实例 rc=2
记录继续作为历史实测证据引用，本报告未将其冒充为本次重新启动服务的结果。

## 8. 新问题与剩余行动

1. **shadow 双跑无真实数据（主要 NO-GO）**：需要按 §4.2 在隔离环境实际跑出 ≥6 备票、
   零双派、补位 ≤1min、shadow sink 多条成功记录后再执行脚本取得 rc=0；本轮未启用
   `serve`，故明确保持 UNKNOWN/NO-GO。
2. **`laneq status` 缺失**：help 列出 10 个子命令不含 status；真跑 rc=2。用 `list`/
   `/healthz` 替代，或后续补 status 子命令。
3. **单实例无独立 Go 回归**：实现与既有真跑证据成立，建议补 second-serve CLI 测试锁定
   rc=2 与 stderr 文案。
4. **pause 期间 healthcheck 与 autoheal 冲突**：healthcheck 要求 `paused=false`，人工 pause
   会被判 unhealthy；上线前必须编排层面禁 autoheal 或在演练窗口处理，不能误判为服务故障。
5. **settlement 待合并**：本支仅推报告分支；待审阅合并后再完成 beta settlement，未推
   `beta`/`main`，未删分支。

## 9. 推送与远端自核

- 报告与脚本提交在本支 `fix/laneq-cutover-unknown-resolve-20261219`，只推该报告分支。
- 推送后运行 `git ls-remote origin refs/heads/fix/laneq-cutover-unknown-resolve-20261219`
  与本地 `git rev-parse HEAD` 核对远端 head 一致；最终提交 hash 记录在任务交付摘要
  （报告无法在内容中写入自身最终 commit hash 而不改变该 hash）。
- 合并前状态：**分支已推送、远端 head 已自核；尚未合并 beta/main，settlement 待合并。**

LANEQ-CUTOVER-UNKNOWN-RESOLVE-DONE
