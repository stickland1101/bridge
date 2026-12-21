# SCHED-TELEMETRY-POLICY 结算（2026-12-20）

分支：`fix/sched-telemetry-policy-20261220`（基于 beta `4ac4ec7bcb476edab768b8ad571af33a31c6d1c4`）
标记：`SCHED-TELEMETRY-POLICY-DONE`

状态：已结算待合（分支已推并自核远端头；等待合入 beta，未声明已合并）。

## 变更

- **V10 迁移（`internal/bridgedb/schema.go`）**：beta 基线 V9 已用于
  `pool_supply_watermark`，期0按既有迁移机制追加
  `schedTelemetrySchemaVersion=10`（`sched_telemetry_policy`），不修改 V1..V9
  的 SQL/checksum。新增两张只读观测表：
  - `sched_lease_lifecycle`：`lease_id` 主键、kind/source/backend/role/state、
    `life_state`（alive/dead）、`born_at_ms`、`died_at_ms`、`death_reason`、
    `censored`、`censor_reason`、首末观测时间、generation；CHECK 保证 alive 行必为
    右删失且带 `censor_reason`，dead 行必带死亡时间/原因且不删失。
  - `sched_replenish_observations`：`observation_key` 主键（
    `drain|death:<kind>:<lease_id>`）、trigger/ready 时间、`duration_ms`、
    `status`（completed/in_progress/censored）、`censor_reason`、
    `replacement_lease_id`；未完成样本的 `duration_ms` 为 NULL，完成后不可被迟到的
    in_progress 样本回退。
- **collect 口径（`internal/dashcollect`、`internal/bridgedb`、`internal/stateowner`）**：
  - 复用 `collect-dash` 单写者路径，一次 collect 快照内新增可选 `telemetry` 域
    （`DashSnapshot.TelemetryPresent/Telemetry`、`DashSyncResult.Telemetry`，
    socket 响应同样校验一致性；无其他源时 telemetry 为空态）。
  - 租约生死/删失判定沿用 `internal/sched/colab.go` 语义：终态 lost/stopped 记
    dead 并带 `death_reason`，其余存活记 alive + `right_censored_alive_at_collect`；
    来源完整的一轮里从源中消失的 alive 租约标为 dead
    （`disappeared_from_source`），来源不完整（缺文件）时不误杀。
  - 为保留同后端历史 dead/expired 记录，新增只读
    `sched.LoadColabLeaseRecordsFromSources`，仅用于观测口径；现有 dash lease
    汇总与调度行为不变。
  - 补齐耗时观测：drain（`draining_since`/updated）或 death（lost/stopped 时间）
    触发，按同 kind 找新于触发时间且在世的替换租约（偏好 warm/active 角色及就绪
    状态），完成时 `duration_ms=ready_at_ms-trigger_at_ms`；无替补或替补未 ready
    时输出 in_progress + 删失原因。观测行不参与任何 Decide/Admission。
- **policy 骨架（`internal/sched/policy.go`、`cmd/bridge`）**：
  - 新增向后兼容 `dynamic: {capacity, breaker:{enabled,window_s,min_samples,failure_ratio,cooldown_s}}`，
    指针 + `omitempty`：未配置时 `json.Marshal` 不输出 `dynamic` 段（旧 sched.json
    兼容），`EffectiveDynamic()` 返回默认 `capacity=0`（不限）+ 实测熔断默认参数
    （window 300s / min_samples 10 / failure_ratio 0.5 / cooldown 300s / enabled）。
  - `dynamic.capacity` 为 0 时不进入选路/准入；熔断仅配置骨架，期0不改变行为。
  - 新增 `bridge sched policy [-config PATH] [-json]`：输出生效 policy（含默认
    dynamic 或显式 override）。
  - 新增只读 `bridge db sched-telemetry [-db PATH] [-json]`：读取 V10 两表；
    缺失 DB 返回空态 JSON/`no-db` 且不建库（对齐 `db supply`）。
- 更新 V9 冻结测试 `internal/bridgedb/schema_v9_test.go`：从 v8 夹具迁移到当前
  版本，校验 V9 checksum 名不变，再按 V10→V9→v8 逆序回滚并重放到当前版本。
- 新增回归：`internal/bridgedb/sched_telemetry_test.go`、
  `internal/sched/plateau_test.go` 的 dynamic 缺省/覆盖断言、
  `test/sched_telemetry_policy_acceptance.sh`。

## 假设表验收

假设表：`reports/sched-telemetry-policy-hypotheses-20261220.md`
（H1 租约生死/删失、H2 补齐耗时、H3 policy 骨架、H4 不改现网行为）。

- 先失败（实现前，现网 beta 形态）：
  `test/sched_telemetry_policy_acceptance.sh` → `PRE_RC=2`；stderr 原文（脱敏）：
  `未知 db 子命令 "sched-telemetry"` + `bridge db` 子命令用法行（无
  `sched-telemetry`）。
- 实现后转绿：
  命令 `test/sched_telemetry_policy_acceptance.sh`
  → `rc=0`，stdout：
  `ACCEPTANCE_OK lifecycle=6 replenish=3 schema=10 capacity=0`
  断言覆盖：collect 两轮 `ok=true` 且 `telemetry.present=true/rows>=8`；
  `sched-telemetry` 输出 `schema_version==10`，k1/cl-drain/cl-warm/cl-repl
  alive+censored+censor_reason，cl-dead dead+died_at_ms+death_reason；
  `drain:colab:cl-drain` completed duration 110000 replacement cl-warm；
  `death:colab:cl-dead` completed duration 20000 replacement cl-repl；
  `drain:kaggle:kg-drain` in_progress、duration null、有 censor_reason；
  旧 sched.json 输出默认 `capacity=0` 与正数 breaker 参数，新配置覆盖
  `capacity=7/window=60/min_samples=5/failure_ratio=0.6`。

## 冒烟（真实二进制 + 真实 collect 一轮 + CLI 查询）

隔离临时目录 `/tmp/sched-telemetry-2248`，fixture 为 `backends.json`、
`leases.json`、`colab-lease.json`（cl-dead lost、cl-repl active、cl-drain
draining、cl-warm warm、kg-drain kaggle draining）、空 kaggle/modelscope lease、
`sessions.jsonl`、`old-sched.json`、`new-sched.json`。

| 模块 | 确切命令（脱敏） | rc / 结果原文 |
| --- | --- | --- |
| build | `go build -o /tmp/sched-telemetry-2248/bridge ./cmd/bridge` | rc=0 |
| collect 冒烟 | `bridge db collect-dash -db /tmp/sched-telemetry-2248/smoke2.db -backends .../backends.json -leases .../leases.json -colab-lease .../colab-lease.json -kaggle-lease .../kaggle-lease.json -modelscope-lease .../modelscope-lease.json -sessions .../sessions.jsonl -once -json` | `COLLECT_RC=0`；`{"ok":true,...,"telemetry":{"present":true,"rows":9}}` |
| 读新表 | `bridge db sched-telemetry -db /tmp/sched-telemetry-2248/smoke2.db -json` | `TELEMETRY_RC=0`；`ok=True schema_version=10 lifecycle=6 replenish=3`；lifecycle `[('cl-dead','dead',False),('cl-drain','alive',True),('cl-repl','alive',True),('cl-warm','alive',True),('k1','alive',True),('kg-drain','alive',True)]`；replenish `[('death:colab:cl-dead','completed',20000,'cl-repl'),('drain:colab:cl-drain','completed',110000,'cl-warm'),('drain:kaggle:kg-drain','in_progress',None,'')]` |
| 旧配置 policy | `bridge sched policy -config .../old-sched.json -json` | `POLICY_OLD_RC=0`；`dynamic {'capacity':0,'breaker':{'enabled':True,'window_s':300,'min_samples':10,'failure_ratio':0.5,'cooldown_s':300}}` |
| 新配置 policy | `bridge sched policy -config .../new-sched.json -json` | `POLICY_NEW_RC=0`；`dynamic {'capacity':7,'breaker':{'enabled':True,'window_s':60,'min_samples':5,'failure_ratio':0.6,'cooldown_s':120}}` |

## 测试

| 模块 | 确切命令 | 结果 |
| --- | --- | --- |
| 受影响包 | `go test ./internal/bridgedb ./internal/dashcollect ./internal/sched ./internal/stateowner ./cmd/bridge -count=1` | rc=0；五包全 `ok` |
| 全仓 | `go test ./... -count=1` | rc=1；仅既有环境/基线失败，见下；其余包（含 bridgedb/dashcollect/sched/stateowner/cmd/bridge）ok |
| 回归 | `test/placement_regress.sh` | rc=0；`放置回测: 通过 12 / 失败 0` |
| 回归 | `test/sched_regress.sh` | rc=1；既有断言过时，见下 |

## 新问题

1. **`cmd/acp-remote` 既有环境依赖失败**：`go test ./...` 中
   `TestEnvPairsForSessionTmpFallback` 在 harness 预设
   `TMPDIR=/tmp/.pi/agent/sessions/tmp`、`BRIDGE_SESSION_TMP=...` 时期望
   `TMPDIR=/tmp` 而失败；`env -u TMPDIR -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run TestEnvPairsForSessionTmpFallback -count=1` rc=0。与既有报告
   `reports/unicom-codeg-auto-20261220.md` 记录的同一既有问题一致，与本次改动无关。
2. **`test/sched_regress.sh` [3] 既有断言过时**：脚本期望 `sched status` 含
   `max_local_cli=1`，但 beta 基线 `DefaultPolicy` 已在 `wip(no-self-limits)`
   （`423bf36`）移除该预设，实际输出 `max_local_cli=0`；本分支未改
   `Local`/名额逻辑（`git diff internal/sched/policy.go` 仅新增 dynamic 段），
   故为既有回归脚本滞后，不影响本次功能；建议另起小修更新断言。
3. **broker/git push 兼容性（本次推送时发现）**：隔离目录内普通
   `git push origin HEAD:refs/heads/fix/sched-telemetry-policy-20261220` 连续失败：
   `error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400` +
   `send-pack: unexpected disconnect while reading sideband packet`。以凭据
   helper 换取凭据后复现，broker 响应原文（已脱敏）：
   `{"code":"bad-request","entry":"git/github","hint":"empty receive-pack command list","op":"push","scope":""}`；
   Git 2.43 remote-curl 在 POST receive-pack 前会发一个 4 字节空命令探针，
   本 broker 将其判 400（`HTTP/1.1` 与 HTTP/2 均复现，ls-remote/GET 正常）。
   已改用同一凭据 helper 的认证 stateless `git-receive-pack` POST（非空命令
   + pack）完成推送，响应 `unpack ok / ok refs/heads/...`，随后 `ls-remote`
   自核远端头与本地一致；凭据未写入日志或报告。影响：其他 lane 用普通
   `git push` 也可能失败。建议：broker 对空 receive-pack 探针返回正常
   advertisement/flush 或 200，兼容标准 Git 客户端；复验后再推广。
   已知环境边界重试时遇 broker 522，短重试后成功。
