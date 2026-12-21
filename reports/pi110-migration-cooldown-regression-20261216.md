# PI-110 迁移冷却回归修复（attempts=0 吃满预算）— 20261216

- Lane: `lane-pi1101933`
- Branch: `fix/pi-110-migration-regression-20261216`
- Base: `origin/beta` @ `439c465`
- Fix commit: `45f731b`
- Marker: `PI-110-MIGRATION-1933-DONE`

## 结论

`migrationTargetLedger` 在 attempts=0 时仍可能把整段迁移预算睡在冷却上。根因不是
0019 的「等不起」判断本身，而是**喂给它的 coolWait 不一定属于可迁移候选**：

1. 健康账本里的所有后端冷却都被取最短值，包括**源租约自己**的冷却。源租约已被
   tried-set 排除，等它的冷却没有任何意义。
2. `targets` 非空但全部已试过/已死时，账本里**无关后端**的冷却仍会驱动
   30s 分段长睡；attempts 一直是 0，预算却被睡光。
3. 同一来源的冷却被其他失败会话反复刷新时，解冻点不断后移。0019 只比较
   「当前剩余冷却 + 余量 vs 预算」，只要冷却每次都滚到略低于预算，就永远不会
   触发终止，最终仍是 attempts=0、cooldown≈整段预算、wall=整段预算。

pi 1.10.0 的租约启动/健康失败让冷却更容易被刷新，因而把这个既有缺口放大成回归。

## 代码改动（bridge 侧迁移/冷却逻辑）

- `migrationHealthCooldowns(now, exclude)`：排除源租约别名（`Backend.Name`、
  `Lease.Backend`）的冷却；源租约 generation 翻新时清除排除，避免误伤同名新租约。
- 只有 `targets == 0`（预检把冷却候选全部过滤掉）时才用健康账本冷却驱动等待。
  `targets` 非空但都不可选时落回 recheck，不再等无关后端的冷却。
- `cooldownProgress`：记录当前冷却来源的**绝对解冻点**。正常冷却只会随时间缩短；
  同一来源在等待后解冻点反而后移，说明冷却被持续刷新，立即按明细终止
  （`冷却没有随等待缩短: ... 解冻点反而后移到剩余 ...；继续等只会吃满预算`），
  不再把剩余预算滚完。
- 0018/0019 的既有语义保持不变：冷却能留下有效尝试窗口时仍分段等待；等不起时
  仍 fail-fast；候选都已试过时仍走 recheck 而不是按无关冷却提前判死。

## 回归测试与基线反证

新增 `cmd/acp-remote/migrate_pi110_regression_test.go`（虚拟时钟，确定性）：

| 用例 | 修复前 | 修复后 |
| --- | --- | --- |
| `TestMigCoolSourceCooldownDoesNotDriveWait` | 源租约 9m50s 冷却驱动长睡 | PASS（不记冷却等待，单次 ≤ recheck） |
| `TestMigCoolUnrelatedCooldownDoesNotDriveRecheckWait` | FAIL：`attempts=0 ... cooldown_waits=4 cooldown=1m55s` | PASS（0 冷却等待，单次 ≤ recheck） |
| `TestMigCoolRollingCooldownStopsBeforeEatingBudget` | FAIL：`attempts=0(round=0/3) retries=0 cooldown_waits=299 cooldown=9m58s wall=0s/10m0s` | PASS（等待 2s 后带 `colab-x` 明细终止） |

修复前的最坏用例就是任务描述的现象：10m 预算、attempts=0、冷却 9m58s、wall 10m。
修复后同一用例在第一次 2s 等待后就发现 `colab-x` 的解冻点从 T+2s 后移到 T+4s 并终止。

## 验证命令

- `go test ./cmd/acp-remote/ -count=1` → `ok ... 81.265s`
- `go test ./internal/sched/ ./internal/preflight/ -count=1` → `ok 3.531s` / `ok 18.876s`
- `go test ./cmd/acp-remote/ -run 'TestMigCool' -count=1` → `ok ... 3.278s`

## pi 1.10.0 证据

- **本租约不是 1.10.0**：`pi --version` → `1.8.0`（`/usr/local/bin/pi`；
  `/work/.executor/state.json` 也是 `installed:1.8.0`、`default_model: pi/1.8.0`）。
  本会话无法取得新的 1.10.0 租约，故没有「新租约上 pi --version 1.10.0」的线上证据。
- 可取得的隔离证据：在会话专属 `/tmp/lane-pi1101933/` 里
  `npm install @earendil-works/pi-coding-agent@1.10.0`，随后
  `/tmp/lane-pi1101933/node_modules/.bin/pi --version` → `1.10.0`（Node v22.23.5）。
  这证明 1.10.0 CLI 可运行，但不是租约安装，也没有改动本机 `/usr/local/bin/pi`。
- 因此本分支没有改 `internal/dash/executor_install.go` 里的 `pi/1.8.0` 镜像快照：
  它必须跟 colab-lab 的真实 pin 一致，而本租约实测仍是 1.8.0，不能由 bridge 侧带头升级。

## 迁移回测说明

回测直接驱动生产同款 `migrationTargetLedger`，用 `r.nowFn/r.sleepFn` 虚拟时钟复现
10m 预算与冷却账本，不依赖真实墙钟或外部租约：

- 源租约用例：源 `colab-src` 冷却 9m50s，tried-set 由 `newMigrationTried(source)`
  排除它；断言 0 冷却等待。
- 无关后端用例：`targets=[colab-a]` 已试过，账本里 `colab-other` 冷却 9m59s；
  断言只走 recheck。
- 滚动冷却用例：`colab-x` 每次 sleep 后被另一个失败会话再推后 2s；修复前累计
  299 次等待 ≈9m58s，修复后一次等待即识别「解冻点后移」并终止。

没有做真实 pi 1.10.0 ACP 会话的端到端迁移，因为本租约只有 pi 1.8.0；上述单元
回测覆盖的是预算/冷却决策本身，迁移执行路径仍由既有全量 `cmd/acp-remote` 测试覆盖。

## 环境与 Gate0

- 本轮是会话迁移后的新租约：hostname `7a9c62afe98c`，非 `hcss-ecs-47d5`，`/work`
  存在，磁盘 107G 可用（>20G），未 BLOCKED。
- 旧租约磁盘已不可见；按「以磁盘现状为准」从 `/work/bridge/repo` 本地克隆到
  `/work/bridge-pi110-1933`，origin 已核实为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。

## 新问题

无。
