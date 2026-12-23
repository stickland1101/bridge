# Relay supply R6：水位读数与 max-age 告警判据不再把缺失当 0（2026-12-23）

- Lane：`fix/relay-supply-r6-20261223`
- Marker：`RELAY-SUPPLY-R6-0818-DONE`
- Repo：`bridge`；基线 `origin/main` @ `493e724`
- 隔离目录：`/work/bridge-relaysup0818`
- 会话专属临时目录：`/tmp/relay-supply-r6-0818-1797985718-42757`（`TMPDIR`）
- 状态：**已结算待合**（merge 后才算完成；本 lane 未合 main/beta、未部署、未改生产配置）

## 1. Gate0（正面条件）

| 条件 | 实测 | 结论 |
| --- | --- | --- |
| 落租约宿主 | `hostname=ca56b1c46ba0`；`workspace_info` control_host=`hcss-ecs-47d5`，remote_root=`/work/bridge`，path_map `/home/collin -> /work` | 通过（12 位 hex 只作一项，不单独证明沙箱） |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge status` 正常；`main...origin/main` | 通过 |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` | 通过 |
| `df >= 20G` | `df -h /work` → overlay 108G，可用 105G | 通过 |
| 隔离目录 | 从 `/work/bridge` 本地 clone 到 `/work/bridge-relaysup0818`；唯一 lane 目录，未共享 checkout | 通过 |
| 会话专属 /tmp | 上述 `TMPDIR`；冒烟和测试均用它 | 通过 |
| 凭据 | `credential.helper=!cred-git-helper`；只从 capability broker 取，日志/报告/提交不含 token | 通过 |

## 2. 本路范围：只做一个切面

只做 **keeper 侧供给水位读数 + `bridge db supply -max-age` 告警判据**：

- `pool_watermark` 有真实行且 `relay_observed=1` 才显示数字；没有行或 relay 未观测时显式 `UNKNOWN`，绝不把存储的默认 0 当成测量值。
- `-max-age` 除了检查每行年龄，还要求三个默认池（colab/kaggle/resident）在最新 epoch 都有行且有 relay 证据；缺池或 relay 未观测都判 stale（rc=1）。可选池（如配了 modelscope 源但 relay 未报）只查年龄，不因 relay 未报而误伤默认池门。
- 未改生产配置、未改 schema、未改采集写入口径。

### 与 R5 的关系（防双修）

先取 broker 上的 `fix/relay-supply-r5-20261223` 核对：head `4da24193`，报告 `RELAY-SUPPLY-R5-DONE`，代码 checkpoint `2edb3b6`，修的是 `evaluateSupplyStaleTx` 的 stale checkpoint/hold 锚点状态机。本 lane 改的是 `cmd/bridge/db_supply.go` 的读数/gate 与 `RequiredSupplyPools` 单一真相源，不碰 R5 那几个函数，也未合并 R5。8201 disk-growth / 8199 channel-health 在飞，未触碰。

## 3. 先失败夹具（fail-first）

在基线 `493e724` 先加测试、未改实现时运行：

```text
$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go test ./cmd/bridge -run 'TestDBSupplyTextUnknownNotZero|TestSupplyStaleDetailRequiresEveryDefaultPool|TestSupplyStaleDetailUnobservedRelayIsUnknown' -count=1
--- FAIL: TestDBSupplyTextUnknownNotZero (0.27s)
    db_supply_test.go:62: unobserved relay rendered as zero: "supply ts=2026-12-23T00:31:16Z kaggle=0 open=0\n"
--- FAIL: TestSupplyStaleDetailRequiresEveryDefaultPool (0.00s)
    db_supply_test.go:82: a missing default pool must be stale, not silently fresh: ""
--- FAIL: TestSupplyStaleDetailUnobservedRelayIsUnknown (0.00s)
    db_supply_test.go:95: an unobserved relay row is UNKNOWN and must be stale: ""
FAIL
FAIL	github.com/stickland1101/bridge/cmd/bridge	0.344s
FAIL
rc=1
```

## 4. 修复内容

- `internal/bridgedb/supply_watermark.go`：新增 `RequiredSupplyPools()`（colab/kaggle/resident），并让 `supplyPools` 复用它，避免 CLI 与采集各写一份三池清单。
- `cmd/bridge/db_supply.go`：
  - 文本行改为 `writeSupplyPools`：默认池永远出现；无行或 `relay_observed=0` → `UNKNOWN`；额外池（modelscope）同样有行才显示数字。
  - `supplyStaleDetail`：保留逐行年龄检查；新增默认池行存在性 + relay 观测检查。可选池只查年龄。
- 没有新增阈值、环境变量、表或迁移；没有改 `relay_agents` 采样口径。

## 5. 测试（相关面）

```text
$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go test ./cmd/bridge -run 'TestSupply|TestDBSupply' -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	0.107s
rc=0

$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go test ./internal/bridgedb ./internal/supplyread ./internal/keepersnap ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/internal/bridgedb	21.661s
ok  	github.com/stickland1101/bridge/internal/supplyread	0.471s
ok  	github.com/stickland1101/bridge/internal/keepersnap	0.365s
ok  	github.com/stickland1101/bridge/cmd/bridge	75.361s
rc=0

$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go test ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/dash	19.622s
rc=0

$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go vet ./cmd/bridge ./internal/bridgedb
rc=0

$ TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
    go build ./cmd/bridge ./internal/bridgedb
rc=0
```

## 6. 冒烟节

- **模块/路径**：`cmd/bridge/db_supply.go` 的 keeper 读数与 max-age gate；由真实 CLI
  `bridge db collect-dash -once` 写真 `pool_watermark`，再真调用 `bridge db supply`
  （文本与 `-max-age`），不是只跑 unit/build。
- **确切命令**：

```bash
TMPDIR=/tmp/relay-supply-r6-0818-1797985718-42757 \
  bash scripts/acceptance/relay-supply-r6-20261223/smoke.sh
```

- **结果原文（脱敏；无 token/凭据），rc=0**：

```text
== build ==
build_rc=0
== real collect-dash writes a real watermark row ==
collect_rc=0
supply ts=2026-12-23T00:38:59Z colab=3 kaggle=3 resident=3 modelscope=UNKNOWN open=0
fresh_max_age_rc=0
== unobserved relay is UNKNOWN, not zero ==
supply ts=2026-12-23T00:38:59Z colab=3 kaggle=UNKNOWN resident=3 modelscope=UNKNOWN open=0
supply ts=2026-12-23T00:38:59Z colab=3 kaggle=UNKNOWN resident=3 modelscope=UNKNOWN open=0
bridge db supply: stale: pool kaggle relay unobserved (UNKNOWN)
unobserved_max_age_rc=1
== a missing pool row is stale, not omitted ==
supply ts=2026-12-23T00:38:59Z colab=3 kaggle=UNKNOWN resident=3 modelscope=UNKNOWN open=0
supply ts=2026-12-23T00:38:59Z colab=3 kaggle=UNKNOWN resident=3 modelscope=UNKNOWN open=0
bridge db supply: stale: pool kaggle has no row in the latest watermark
missing_max_age_rc=1
SMOKE_RC=0
rc=0
```

冒烟里的 3/3/3 是隔离夹具值，不是生产台数。生产 08:21 的 `relay_agents=5`（colab2/kaggle2/常驻1）在本执行端不可见，判 UNKNOWN，不伪造 PASS。

## 7. 登记面清单

| 面 | 结果 |
| --- | --- |
| registry | **无**。没有新增 provider/account/port/pool/zone、CLI 子命令或 lifecycle registry 条目；`RequiredSupplyPools` 只是既有三池的单一真相源。 |
| env | **无**。没有新增/修改环境变量；冒烟只用既有 CLI 参数。 |
| 双写面 | **无**。只读渲染和 stale gate，没有新增持久化写入点；`pool_watermark`/`supply_alerts` 仍由原 writer 写。 |
| 冲突面 | **无**。不写 account map、proxy control、`relay-status.json` 或生产 DB；只读 `bridge.db`。 |
| schema | **不变**。无新表/新列/迁移；`pool_watermark`、`supply_alerts` 定义未动。 |

## 8. 新问题

1. **dash 并发跑 flake（不归因本 lane）**：五包并行跑时
   `TestTwoPassiveDashboardsLeaveStateUntouched` 报
   `independent observed zeros should reconcile`，其中
   `relay_agents Status=stale ... groups=0 agents=0 stale=true`，对账为 degraded。
   证据：同次五包跑 `internal/dash` FAIL；随后 `go test ./internal/dash -count=1`
   整包 PASS（19.622s），单测重跑也 PASS（5.278s）。本 lane 未改 dash。
   影响：CI 噪声，可能掩盖真实回归。建议：排查该被动验收的 relay 新鲜度/时序夹具，
   或把共享状态隔离到会话目录。
2. **`SupplySummary`/`supplyread.Read` 仍只取全局最新 epoch**：某池停止写入时，
   该池会从摘要里消失而不是带旧时间戳出现。本 lane 的 `db supply` 已把缺失显式
   渲染为 `UNKNOWN` 且 `-max-age` 会失败，dash 的 `View` 也已是 `no_data`；但任何
   新消费者仍必须遵守“缺失 != 0”。建议后续评估是否改成 per-pool 最新行以保留
   last-known 诊断。
3. **生产值 UNKNOWN**：生产 `relay_agents` 台数、实际 relay 覆盖与告警投递不在本
   执行端可见；不把夹具值或 08:21 口头值当作生产验收。

## 9. 全流程节

- **资源**：`/work/bridge-relaysup0818` 隔离 clone、上述会话 `/tmp`、broker remote；
  未碰生产目录、`main`/`beta`、docker、生产数据库。
- **缺失怎么办**：DB 缺失 → 冒烟先用真实 `collect-dash` 建库；池行缺失 →
  `UNKNOWN` + `-max-age` stale；relay 未观测 → `UNKNOWN`，不 close/不伪造 0；
  可选池 relay 未报 → 文本 `UNKNOWN`，但不误伤默认池 gate。
- **欠账（PLAN）**：① 稳定 dash 被动验收 flake；② 评估 per-pool 最新行摘要；
  ③ 合并后在生产用 `bridge db supply -max-age` 加 keeper 告警做 30min 验收。

## 10. 结算

- Base：`origin/main` @ `493e724`。
- 只推 `fix/relay-supply-r6-20261223`；未直推 main/beta，未删分支，未部署/重启。
- 过程记录：首次 `git push` 误用了 clone 的 `origin`（`/work/bridge`），只在共享
  checkout 新增同名本地分支 ref，未改其 HEAD/工作树；按“绝不删分支”未删除该 ref。
  随后按 broker URL 推送，并用 `ls-remote` 自核。
- 代码与本报告同一提交；最终 head 见 `lane_notify done` 的 commit 字段，推送后
  `git ls-remote --heads <broker> fix/relay-supply-r6-20261223` 自核。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`；未整读大文件或 reports。
- **已结算待合**：需要 keeper 合并后才算完成。

RELAY-SUPPLY-R6-0818-DONE
