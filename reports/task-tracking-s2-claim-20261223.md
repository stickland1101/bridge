TASK-S2-CLAIM-20261223

# 任务追踪 S2 准入 claim 机器化切片结算

- 分支：`feat/task-tracking-s2-claim-20261223`
- 实现 commit：`a7a0a15`（checkpoint `2e6a732`）
- 基线：`02af4fc`（`main`，S1 shadow-diff 之后）
- 隔离工作区：`/work/bridge-s2claim-0548-29438`；会话临时目录 `/tmp/bridge-s2claim-0548-29438`
- 未改动共享 checkout `/work/bridge`

## 交付内容

本切片只做 S2 的下一跳，不重开 S1 schema-shadow、状态机或 S1 shadow-diff。

1. **迁移** `20261223055436_task_admission_claim`：新增
   `task_admission_rounds`（round key 唯一、append-only 触发器、hash 链）与
   `task_admission_head`（单行链头，CAS 推进）。
2. **ready 集** `internal/bridgedb/task_admission.go`：
   - filter：`queued` + `authority`，排除 blocked、未到 `ready_at`、依赖未 done、
     非法 metadata/category；
   - score：`priority*10000 + 类别权重(cred 3000 / infra 2000 / project 1000)
     + 老化(<=240) + SLA 紧迫度(<=480)`；
   - 构成：`cred > infrastructure > project`；有基础设施候选时，选中集合的
     基础设施数 `>= ceil(n/2)`，必要时把批次缩到 `2*infra_available` 以保证配额
     可满足。
3. **claim CAS + fencing token**：`AdmitTasks` 单事务内按
   `state='queued' AND epoch=? AND claim_token_hash='' AND executor_role='authority'`
   更新，写 `claim_token_hash/owner/expires_at`、`epoch=epoch+1`，并追加
   `task_events(kind=claimed, source=task-admission)`。token 明文只返回调用方，
   决策日志只落 hash 与 fence epoch。
4. **shadow 模式**：默认模式，只写 decision log，不改 task 状态、claim 字段或 epoch。
5. **decision log 可回放**：`round_key` 幂等；每轮 `inputs_json` 快照 +
   `decision_json` + `prev_hash` + `round_hash`；`admit-replay` 重算 filter/score/
   构成、校验链头与 claim 的 fence/token 内部一致性。篡改行可检出。
6. **对 keeper 人工派发 diff**：`admit-diff` 将 admission 决策（shadow 与真实
   claim）与 `task_events.claimed` 中非 admission 来源的 claim 对齐，输出
   `agree / admission_only / manual_only / epoch_mismatch`。
7. **CLI**：`bridge tasks db admit|admit-log|admit-replay|admit-diff`；create 支持
   `-category -priority -ready-at -depends-on -blocked -metadata -state`。
8. **生命周期登记**：`docs/lifecycle-registry.md` 行
   `task-admission-claim-shadow`，owner `tasks`，shadow 到期 `2026-12-28`，
   出口为接入 dispatch 并经 keeper 复核，或删除 shadow 行。

## fail-first 验收

验收脚本：`scripts/acceptance/task-tracking-s2-claim-20261223/`
（`run.sh` + `acceptance.py` + `README.md`），驱动真实 `bridge tasks db` CLI，
使用一次性 SQLite DB。

基线二进制（`02af4fc`，未实现）：

```text
$ python3 scripts/acceptance/task-tracking-s2-claim-20261223/acceptance.py \
    --bin /tmp/bridge-s2claim-0548-29438/bridge-red --kill-rounds 2
...
SUMMARY pass=5 fail=44 skip=0 overall=FAIL
rc=1
```

实现后（连续 3 次）：

```text
$ python3 scripts/acceptance/task-tracking-s2-claim-20261223/acceptance.py \
    --bin /tmp/bridge-s2claim-0548-29438/bridge --kill-rounds 8
run1 rc=0 SUMMARY pass=47 fail=0 skip=0 overall=PASS
run2 rc=0 SUMMARY pass=47 fail=0 skip=0 overall=PASS
run3 rc=0 SUMMARY pass=47 fail=0 skip=0 overall=PASS
```

覆盖的关键断言：

- 8 个进程并发 claim 同一 task：恰好 1 个 winner，1 个 owner，1 条 claimed
  事件，double dispatch = 0；
- shadow 与 claim 轮次各注入多次 `kill -9` 后重跑同一 key：每个 key 恰好 1 轮，
  decision 中 claimed 数与 DB 实际 claim 数一致，重复 claim 事件为 0；
- race/kill DB 的 hash 链 replay 均为 `ok=true`；
- 拷贝 DB 后篡改 decision 行，`admit-replay` 返回 rc=1 并报告 hash/构成不匹配；
- shadow 预测后被 keeper 人工 claim 的任务进入 `agree`，未被预测的人工 claim
  进入 `manual_only`。

脚本在实现后只做过一处语义修正，未放松门槛：初稿用“人工 claim”与“机器 claim
同一 task”比较 agreement，而状态机下同一 task 不可能双 claim，永远为 0；最终改为
shadow 预测 → keeper 人工 claim 的重叠断言，并保留 manual-only 断言。记录在
acceptance README。

## 冒烟与整树门（确切命令 + rc）

```text
$ go build -o /tmp/bridge-s2claim-0548-29438/bridge ./cmd/bridge
rc=0

$ go test ./internal/bridgedb ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  18.322s
ok  github.com/stickland1101/bridge/cmd/bridge         71.376s
rc=0

$ go vet ./internal/bridgedb ./cmd/bridge
rc=0（无输出）

$ go test -race ./internal/bridgedb -run 'TaskAdmission' -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  2.889s
rc=0

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=112 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=16 workaround=8
rc=0
```

## 已知限制 / 后续

- claim 模式的 token 交付与既有 `ClaimTask` 一样是 at-most-once：若进程在事务
  提交后、打印 token 前被杀，claim 仍在但明文 token 丢失，只能等租约过期 reap；
  不会重复派发。kill 验收断言的是 decision↔claim 原子一致与无重复事件，不是
  明文 token 可恢复。若需要可恢复 token，应另立切片设计（派生 token 或受控重签）。
- `admit-diff` 目前把所有非 admission 来源的 claimed 事件视为“人工”；keeper 与
  其他自动化的区分需要后续在事件 payload/source 上补语义。
- 仓内未见 PLAN §0 定版文档；本切片按 S0 冻结契约
  `docs/investigations/20261222/task-tracking-s0.md` 与 S1 状态机结算报告实施，
  未自造定版文档。

## 新问题

无。
