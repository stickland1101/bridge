# Lane 中断根治 S0 调查报告（验收脚本先行）

- 日期：2026-12-22
- lane / task / trace：`08494d17`
- 隔离工作区：`/work/bridge-interrupt-s0-08494d17-r2`
- fix 分支：`fix/lane-interrupt-s0-acceptance-20261222`
- 基线 HEAD：`5cdc51b0760569949f5a375f2e514a3a2217725a`
- 范围：**仅验收脚本 + 脱敏夹具 + 本调查报告入仓**。新设计冻结至 2026-12-24，本 lane 不派实现、不改守护/续跑逻辑。
- 验收入口：`scripts/acceptance/lane-interrupt-rootfix-20261222/run.sh`

## 1. 结论摘要

现网中断不是一个单点 bug，而是“分类缺失 + 处置缺失 + 统一账本未闭环”的组合：

1. 现有统一账本 `internal/lanelledger/reconcile.go` 只能给出
   `no_external`、`silent_length`、`zombie`、`live`、`unknown` 等粗粒度结果；
   七类中断里只有 `silent_length` 能被现有实现命中（夹具运行 1 PASS）。
2. 其余六类（`spawn_no_ext`、`repetition`、`stall_zombie`、
   `lease_migration_terminal`、`gateway_504_429`、`oversize`）在现代码上
   均落为 `no_external`/`zombie`/`unknown`，与冻结分类不一致。
3. “停长必有处置事件”没有落库：reconcile 行无 `disposition`，`lane_events`
   无 `kind='disposition'` 事件。
4. `spawn_no_ext` 当前被标成 `no_external` 后没有自动 requeue 到统一
   `lane_queue`，导致瞬时能力探测失败直接终局化（见 7331 基线）。
5. 同一 lane 的第二路 claim 没有可断言的 409 语义（`lane-ledger claim`
   子命令当前不存在）。
6. dash `/api/lane-ledger` 只有聚合列表（`counts/evaluations/lanes/...`），
   没有 `interrupt_reconciliation` 对账字段（候选/实活/中断率/处置时延）。

因此先冻结可失败验收，后续实现只需让本脚本从 `pass=1 fail=13` 收敛到
全 PASS，不允许为了绿改断言。

## 2. 现网证据基线（脱敏）

- 近 4 小时：`cancelled 12 / 88`。
- lane `7896`：网关流中断。
- lane `7902 / 7904 / 7906`：`spawn_no_ext`（无 external id）。
- lane `7860 / 7876`：停长未被及时处置。
- lane `7834`：转录 `20.4MB`（`oversize`）。
- relay 实例 `9 → 6`（中断后实活下降）。
- lane `7331`（`fix/newapi-gap60-20261221`，trace `b0e6fb14`）：
  - 控制面 brief：`dispatch_repo_probe_failed class=transient attempts=4
    dur_ms=72636 repo=stickland1101/newapi.git`，detail 为
    `probe transport Get ..., context deadline exceeded`。
  - 候选 `colab-a / colab-f / colab-b / colab-c` 依次 refresh_ok，但每候选
    probe 超时换下一个，4 候选共 72s 耗尽。
  - 终局 `cancelled` 且无 `external_id`。
  - 关键判定：这是 **`probe_failed (transient transport timeout)`**，
    不是 `capability_revoked`，也不是后端选择失败；正确语义应进入
    `spawn_no_ext` 自动 requeue，而不是终局取消。
  - 历史报告：`reports/spawn-noext-postdeploy-20261221.md`
    （marker `SPAWN-NOEXT-POSTDEPLOY-DONE`，基线 `f71f9ec2`）。

## 3. 七分类与脱敏夹具

夹具目录：`scripts/acceptance/lane-interrupt-rootfix-20261222/fixtures/`。
所有样本均为脱敏合成内容，无真实凭据/仓库/会话标识。

| 冻结分类 | 夹具 | 形态 | 现代码实际结果 |
| --- | --- | --- | --- |
| `spawn_no_ext` | `lane-spawn-no-ext`（无转录，dispatching >10m） | 无 external/transcript | `no_external`（FAIL，且未 requeue） |
| `silent_length` | `end_turn_tool_zero_text.jsonl` | `turn_end` + `end_turn`，末 tool 后 0 agent 文本 | `silent_length`（现有唯一 PASS） |
| `repetition` | `repetition_tool_loop.jsonl` | 同一 tool call 重复 16 次 | `unknown`（FAIL） |
| `stall_zombie` | `static_snapshot.jsonl` | 双快照零增长 >30m | `zombie`（FAIL，类名/处置未对齐） |
| `lease_migration_terminal` | `lease_migration_terminal.event.json` | inbox blocked `MIGRATE-EXHAUSTED` 终局迁移失败 | `unknown`（FAIL） |
| `gateway_504_429` | `turn_end_upstream_interrupted.jsonl` | `turn_end` `stopReason=rejected`，`error=upstream_interrupted`（504/429） | `unknown`（FAIL） |
| `oversize` | 脚本生成 | 转录 >10MiB（当前实测 >10,485,760 bytes） | `unknown`（FAIL） |

补充核查：`rg -n 'upstream_interrupted' cmd internal deploy docs` 在现代码中
无命中，说明网关流中断尚未进入分类器词表；`docs/keeper-integration-mapping-20261216.md`
提到 `deploy/transcript-retention.py`，但当前账本 reconcile 没有把
“转录 >10MB”归入 `oversize`。

## 4. 处置 SLA 断言与先失败证据

### 4.1 停长必有处置事件

对 `silent_length`、`repetition`、`stall_zombie` 三类停长 fixture，断言：

- reconcile 行有 `disposition ∈ {resume, split_race, abandon}` 且
  `disposition_at_ms > 0`
- `bridge.db.lane_events` 存在 `kind='disposition'` 且 payload `action`
  与行一致的落库事件

现代码结果：三行 `action=None`、`at=None`、`events=0`，全部 FAIL。

### 4.2 `spawn_no_ext` 自动 requeue

断言 reconcile 后 `bridge.db.lane_queue` 存在
`lane_id='lane-spawn-no-ext' AND state='queued'` 的 row。

现代码结果：无 queued row，FAIL。与 7331 的“probe transient 后直接
cancelled”一致，说明缺少可重试队列语义。

### 4.3 claim 防双跑（第二路 409）

断言：

```bash
bridge lane-ledger claim -db DB -lane-id lane-claim -owner owner-A -json
bridge lane-ledger claim -db DB -lane-id lane-claim -owner owner-B -json
```

第一路 JSON `http_status=200` 且有 claim token；第二路 `http_status=409`。

现代码结果：`lane-ledger` 无 `claim` 子命令，`-owner` flag 不存在，两次均
`rc=2`，FAIL。统一 DB 已有 `ClaimLane` / epoch fencing 基础
（`internal/bridgedb/store.go`），但没有暴露为可验收的 lane-level claim
契约；实现时需在同一状态机内复用，不能另起外部锁脚本。

### 4.4 dash 对账

断言 `GET /api/lane-ledger` 返回 `interrupt_reconciliation`，包含：

- `candidates`（统一 DB 非终态 lane 数）
- `live`（夹具期望 1）
- `interrupted`（夹具期望 7）
- `interrupt_rate = interrupted / candidates`
- `disposition_latency_ms {count, p50, p95, max}`（count 等于 interrupted）
- `reconciled=true`

现代码结果：返回 JSON 键只有
`by_model/by_task_class/counts/evaluations/generated_at/lanes/path`，
缺 `interrupt_reconciliation`，FAIL。dash 当前仍为只读聚合面板
（`internal/dash/lane_ledger.go`、`cmd/bridge/dash.go`），实现后应由统一
账本读模型提供该字段，而不是面板临时推算第二套口径。

## 5. 先失败运行记录

在未修改任何实现代码的基线 `5cdc51b0` 上真实运行：

```bash
python3 scripts/acceptance/lane-interrupt-rootfix-20261222/acceptance.py \
  --bin /tmp/bridge-interrupt-s0-08494d17-r2/bridge \
  --keep-tmp
```

真实结果（脱敏 rc 原文）：

```text
== prepare sanitized fixtures ==
== register fixture lanes ==
== reconcile-lanes ==
FAIL  class.spawn_no_ext      lane=lane-spawn-no-ext expected=spawn_no_ext got='no_external' reason=no external id/transcript after 10m0s
PASS  class.silent_length     lane=lane-silent-length class=silent_length
FAIL  class.repetition        lane=lane-repetition expected=repetition got='unknown' reason=no decisive evidence
FAIL  class.stall_zombie      lane=lane-stall-zombie expected=stall_zombie got='zombie' reason=no transcript/heartbeat for 2h0m0.314s (zombie>=30m0s)
FAIL  class.lease_migration_terminal lane=lane-lease-migration expected=lease_migration_terminal got='unknown' reason=no decisive evidence
FAIL  class.gateway_504_429   lane=lane-gateway expected=gateway_504_429 got='unknown' reason=no decisive evidence
FAIL  class.oversize          lane=lane-oversize expected=oversize got='unknown' reason=no decisive evidence
FAIL  disposition.silent_length lane=lane-silent-length expected persisted disposition in ['abandon', 'resume', 'split_race'] row.action=None row.at=None events=0 payload_action=None err=
FAIL  disposition.repetition  lane=lane-repetition expected persisted disposition in ['abandon', 'resume', 'split_race'] row.action=None row.at=None events=0 payload_action=None err=
FAIL  disposition.stall_zombie lane=lane-stall-zombie expected persisted disposition in ['abandon', 'resume', 'split_race'] row.action=None row.at=None events=0 payload_action=None err=
FAIL  requeue.spawn_no_ext    no queued lane_queue row for lane-spawn-no-ext err=
FAIL  claim.first             rc=2 expected http_status=200 claimed; out='' err='flag provided but not defined: -owner ...'
FAIL  claim.second_409        rc=2 expected http_status=409; out='' err='flag provided but not defined: -owner ...'
== dash /api/lane-ledger reconciliation ==
FAIL  dash.interrupt_reconciliation missing interrupt_reconciliation in snapshot keys=['by_model', 'by_task_class', 'counts', 'evaluations', 'generated_at', 'lanes', 'path']
SUMMARY pass=1 fail=13 overall=FAIL rc=1
```

失败项清单：七分类中 6 项 FAIL（仅 `silent_length` PASS）、停长处置 3 项
FAIL、`spawn_no_ext` requeue 1 项 FAIL、claim 2 项 FAIL、dash 对账 1 项
FAIL；合计 `pass=1 fail=13`，进程退出码 `1`。

## 6. 设计对齐（冻结方向）

后续实现必须对齐既有 bridge 统一 DB 状态机、claim 与停长 SLA，**不另起
外部脚本或第二套状态库**：

- 单一事实源：`bridge.db` 的 `lanes` / `lane_queue` / `lane_events`；
  `lane-queue.db` 仅作为 deprecated 只读兼容源。
- 分类器落在统一账本 reconcile（`internal/lanelledger`），复用
  `internal/lanequeue/settle.go` 已有的 `turnEvidence`、`readTranscriptTail`
  和 `silent_length` 语义，补齐 `upstream_interrupted`、重复工具循环、
  超长转录、迁移终局等证据。
- 处置事件写入 `lane_events`（`kind='disposition'`，动作
  `resume|split_race|abandon`），并同步行上的 `disposition/disposition_at_ms`。
- `spawn_no_ext` 复用统一 `lane_queue` 的 requeue 幂等语义与
  `internal/laneqsink` 的 `Idempotency-Key`/dispatch_id 约束；瞬时 probe
  失败应重排而不是终局 cancelled。
- claim 复用 `internal/bridgedb` 的 authority/epoch fencing；第二路 claim
  以 409 表达冲突，禁止增加进程外锁。
- dash 由统一账本读模型提供 `interrupt_reconciliation`，与 reconcile 同口径。

## 7. 已知边界 / 未做事项

- 本 lane 未实现任何分类器、处置、claim 或 dash 字段；按冻结要求留给后续
  实现 lane，本脚本即验收门。
- 新设计冻结至 2026-12-24；如后续出现新失败类型，应新增夹具/断言并保持
  失败优先，不回退既有断言。
- 相关测试/冒烟：本 lane 仅新增脚本与文档，无 Go 模块改动；冒烟为真实运行
  上述验收脚本，rc=1 与失败清单已记录在本文第 5 节。

LANE-INTERRUPT-S0-DONE
