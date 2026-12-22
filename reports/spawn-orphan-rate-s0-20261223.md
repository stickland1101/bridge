# Spawn orphan / accounting / skip-no-followup S0 (three-rate stop-bleed)

- 日期：2026-12-23
- 分支：`fix/spawn-orphan-rate-s0-20261223`
- Marker：`SPAWN-ORPHAN-RATE-S0-DONE`
- 状态：**已结算待合 (settled, pending merge)**
- 隔离目录：`/work/bridge-orphan-s0-20261223-r2`（会话迁移后重建，唯一后缀）
- 会话专属临时目录：`/tmp/spawn-orphan-s0-20261223-r2`
- 基线：broker origin 的 `main=12e8121`（depth=1 clone；grafted/shallow，不做全历史比对）

## Gate0

| 条件 | 证据 | 结果 |
| --- | --- | --- |
| 落租约宿主 | 本机 hostname `2d5ac45c732e`；workspace_info 显示 control `/home/collin/bridge`、executor `/work/bridge` | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` → `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`insteadOf` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/` | PASS |
| df >= 20G | `df -h /work` → `overlay 108G ... Avail 107G` | PASS |
| 隔离目录唯一、非共享 checkout | depth=1 clone 自 broker origin 到 `/work/bridge-orphan-s0-20261223-r2`；未使用 `/work/bridge` 工作树 | PASS |

12 位 hex hostname 只作记录，不单独作为沙箱证明；上述 workspace 映射与 clone 路径才是依据。凭据由 capability broker 提供，未写入日志或本报告。

## 范围与交付

S0 验收契约（纯新增文件，不改生产代码）：

`scripts/acceptance/spawn-orphan-rate-s0-20261223/`

- `three_rates.py`：从统一 `bridge.db` 的真实行计算三率，并断言“真行判据”。
- `run.sh`：wrapper（`BRIDGE_BIN` 复用已构建二进制）。
- `README.md`：口径、判据、运行方式、登记面。

### 三率口径（单位 = 一条 `lane_queue(queue_kind='lane')` 票据）

| 率 | 分子 | 分母 | S0 目标 |
| --- | --- | --- | --- |
| 孤儿率 `orphan_rate` | spawn attempt 中 `lane_id` 为空或无 `lanes` 行 | 超过 grace 的 spawn attempt | `<= 0.02` |
| 入账率 `accounting_rate` | spawn attempt 的 `lanes` 行带真实证据 | 同上 | `>= 0.95` |
| 跳过无下文率 `skip_no_followup_rate` | 跳过票据中零后续行 | 超过 grace 的跳过票据 | `<= 0.05` |

- spawn attempt：`granted_at>0` 或 `dispatched_at>0` 或状态为 `dispatched/completed`；`cancelled/expired` 但从未 grant 的票据不算 spawn。
- 入账证据：`external_id`/`dispatch_id`/`session_id`/`transcript_path` 非空、已交付终态、`lane_events` 行、或按 `lane_id` join 到的 `sessions` 行。**存在但为空的 `lanes` 行不算入账。**
- 孤儿：`sessions` 行只是线索不是账，不能把孤儿救成非孤儿。
- 跳过后的后续：同身份的更晚 `queued/granted/dispatched` 票据、`lane_events`、`lane_inbox`、accepted/receipt/turn_end dispatch、session start/heartbeat、或移动到 `running/settled/merged/deployed` 的 `lanes` 行。
- 零分母/缺表 = `UNKNOWN` 并 FAIL，绝不渲染成 0%。

### 真行判据

1. `criterion.spawn_identity`：每条 spawn attempt 必须带非空 `lane_id`；unjoinable 行计数并显示，不静默丢弃。
2. `criterion.orphan_no_lane`：每个孤儿确实没有 `lanes` 行。
3. `criterion.accounted_evidence`：每个入账行确实带证据（空 `lanes` 行不算）。
4. `criterion.skip_followup`：每个“无下文”跳过在 6 个后续来源上确实全为 0。
5. `criterion.*_exact`（fixture 模式）：精确集合断言，用 decoy（空 `lanes` 行、带一条后续事件的跳过、带后续 queued 票据的跳过、lane 已移动的跳过）证明判据非空转。

## 真跑证据（原文脱敏，附 rc）

### 1. fail-first：当前坏形态

```
BRIDGE_BIN=/tmp/spawn-orphan-s0-20261223-r2/bridge \
  ./scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --self-test
PASS  setup.migrate                                real bridge db migrate rc=0 db=.../bridge.db
PASS  rows.spawn_denominator                       spawn attempts=11
PASS  rows.skip_denominator                        skipped tickets=5
FAIL  criterion.spawn_identity                     spawn attempts with empty lane_id=1 first=st-unjoinable
PASS  criterion.orphan_no_lane                     orphans=3 all have no lanes row
PASS  criterion.accounted_evidence                 accounted=6 all carry evidence
PASS  criterion.skip_followup                      skips=5 no_followup=2 verified across 6 sources
PASS  criterion.orphan_exact                       rows=3 exact
PASS  criterion.accounted_exact                    rows=6 exact
PASS  criterion.skip_no_followup_exact             rows=2 exact
FAIL  rate.orphan                                  3/11 rate=0.2727 target <= 0.02
FAIL  rate.accounting                              6/11 rate=0.5455 target >= 0.95
FAIL  rate.skip_no_followup                        2/5 rate=0.4000 target <= 0.05
SUMMARY pass=9 fail=4 unknown=0 overall=FAIL rc=1
```

`rc=1`。判据集合全部精确命中，失败只落在三率与 unjoinable 缺陷上，不是脚本空转。

### 2. target 形态（契约可满足）

```
BRIDGE_BIN=/tmp/spawn-orphan-s0-20261223-r2/bridge \
  ./scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --target
...
PASS  rate.orphan                                  0/10 rate=0.0000 target <= 0.02
PASS  rate.accounting                              10/10 rate=1.0000 target >= 0.95
PASS  rate.skip_no_followup                        0/5 rate=0.0000 target <= 0.05
SUMMARY pass=13 fail=0 unknown=0 overall=PASS rc=0
```

`rc=0`。

### 3. 只读真实查询（不 seed，`--db`）

```
./scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh \
  --db /tmp/.pi/agent/sessions/tmp/spawn-orphan-rate-s0-tw34zrcj/bridge.db
PASS  db.schema                                    tables present at .../bridge.db
...
FAIL  rate.orphan                                  3/11 rate=0.2727 target <= 0.02
FAIL  rate.accounting                              6/11 rate=0.5455 target >= 0.95
FAIL  rate.skip_no_followup                        2/5 rate=0.4000 target <= 0.05
SUMMARY pass=6 fail=4 unknown=0 overall=FAIL rc=1
```

`rc=1`。同一 DB 的 `--json` 输出可机读：

```json
{"rates": {"orphan": 0.2727, "accounting": 0.5455, "skip_no_followup": 0.4},
 "counts": {"spawn": 11, "orphan": 3, "accounted": 6, "skipped": 5, "skip_no_followup": 2},
 "overall": "FAIL", "rc": 1}
```

### 4. 空库必须 UNKNOWN，不得 0%

```
./scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh \
  --db /tmp/spawn-orphan-s0-20261223-r2/empty/bridge.db
UNKNOWN rows.spawn_denominator                       no spawn attempts in window
UNKNOWN rate.orphan                                  0/0 denominator=0 (missing source, not 0%)
...
SUMMARY pass=5 fail=0 unknown=5 overall=FAIL rc=1
```

`rc=1`。

## 冒烟

- 模块：`scripts/acceptance/spawn-orphan-rate-s0-20261223`（真实 `cmd/bridge` 二进制、真实 `bridge db migrate`、真实统一 schema、真实只读 SQL）。
- 确切命令：见上 1/2/3/4；二进制 `/tmp/spawn-orphan-s0-20261223-r2/bridge` 由本 checkout `go build ./cmd/bridge` 生成（`rc=0`）。
- 结果原文（脱敏）：`--self-test` → `SUMMARY ... overall=FAIL rc=1`；`--target` → `SUMMARY pass=13 fail=0 ... rc=0`；`--db` 只读 → `rc=1` 且三率非零；空库 → `UNKNOWN ... rc=1`。
- 关键路径是真启动 CLI + 真建库 + 真 SQL 查询；单独 build/unit 不作为冒烟。
- 相关测试：`GOCACHE=... GOMODCACHE=... go test ./internal/lanelledger -count=1` → `ok  github.com/stickland1101/bridge/internal/lanelledger  16.492s`，`rc=0`（未改该包，仅证明率口径所依赖的 reconciler 语义基线为绿）。

## 登记面清单

- **registry**：无。未新增生产命令、路由或指标注册项；这是 S0 验收包。
- **env**：无。`BRIDGE_BIN` 是既有测试 wrapper 约定，不是新运行时开关。
- **双写面**：无。测量恒以只读方式打开 DB；fixture 只写一次性 temp DB。
- **冲突面**：无。全部文件是 `scripts/acceptance/spawn-orphan-rate-s0-20261223/` 下的新文件加本报告；未改共享文件，也不与 8063/8072 支预期文件重叠。
- **schema**：无。只读消费现有统一 schema（`lanes`、`lane_queue`、`lane_events`、`lane_inbox`、`sessions`、`dispatches`），不加迁移。

## 新问题

- 会话迁移（旧租约传输中断）时，本会话的 `/tmp/spawn-orphan-s0-20261223` 与会话 checkout 的 `.git` 被清掉，恢复 bundle 的 `work.patch`/`untracked.txt` 为空（当时尚未写代码）。已按磁盘现状重建到 `-r2`。建议迁移保留 `.git` 与 tmp 目录，或在清单中明确“必须从远端 checkpoint 重建”。
- 其他：无。

## 自检

- 只推了 `fix/spawn-orphan-rate-s0-20261223`；未推 `main`/`beta`，未删分支，未部署。
- push 后 `git ls-remote origin refs/heads/fix/spawn-orphan-rate-s0-20261223` 自核头（最终头见末次推送记录）。
- 未使用 `--no-filter`/`--unshallow`/`--find-object` 全量比对。

SPAWN-ORPHAN-RATE-S0-DONE
