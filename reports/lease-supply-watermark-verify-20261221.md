# Lease supply watermark 端到端复核（2026-12-21 批次）

- 分支：`fix/lease-supply-watermark-verify-20261221`
- 基线：`beta@f0cc59a`（开工时；复核期间 beta 已前进到 `93a635c`）
- marker：`LEASE-SUPPLY-WATERMARK-VERIFY-DONE`
- 结论：7073 已结算进 beta；三池 relay-agents 口径用真实 relay + 真实 executor 注册复核通过；变薄告警用真实采样链路冒烟通过；发现并小修了一个“phase-1 relay 镜像没有 observation 时被永久当作新鲜”的 freshness gap。

## 0. Gate0 / 环境

- `hostname` 为 12-hex（`1da10b127e75`），单凭它不能证明沙箱；另做正向核验：
  - `workspace_info`：`control_host=hcss-ecs-47d5`，`remote_root=/work`，`remote_cwd=/work/bridge`；
  - `/work` 真实存在且有 `bridge`/`newapi`/`one-agent` 等 checkout；
  - 当前仓库 `/work/bridge` 的 `git remote`/credential 配置可读。
- 磁盘：`df -h /work` → 105G avail，远大于 20G 门槛。
- 隔离工作区：`/work/bridge-lease-supply-verify-20261221`（不是共享 checkout）；会话临时目录：`/tmp/lane-lease-supply-verify-20261221`。
- 凭据：`credential.helper=!cred-git-helper`；`github.com`/`git@github.com` 的 insteadOf 已指向 broker。未匿名克隆私仓，未打印 token。

## 1. 7073 水位是否已结算进 beta

在 `origin beta`（复核时 `93a635c`）上逐条做 `git merge-base --is-ancestor`：

| commit | 内容 | 在 beta |
|---|---|---|
| `9074cb0` | sample relay supply watermark and derive low-supply alerts | YES |
| `b75415c` | wire into periodic collect + keeper snapshot | YES |
| `6e6c478` | dash overview per-pool reconcile + keeper snapshot | YES |
| `e0a5d61` | per-pool reconcile, no synthetic 0 | YES |
| `c4e8ec1` | 7073 report | YES |
| `2035983` | 7073 report | YES |

仓库内既有报告 `reports/bridge-beta-promote-verify2303-20261220.md` 也记录 `7073/7137` 只在 beta、不在 main。**结论：7073 已结算进 beta。**

补充：本分支基于 `f0cc59a`，复核期间 beta 前进到 `93a635c`；`git diff --stat f0cc59a 93a635c -- <supply 相关文件>` 为空，说明这段 beta 前进没有改动 supply 代码。

## 2. 三池 relay agents 口径真查（colab / kaggle / 常驻）

本沙箱没有生产 relay 进程，也没有 `relay-status.json`；`https://colab.uglycat.cc/v1/agents` 即使带 bridge token 也返回 401（`{"error":"未登录"}`）。**因此生产上的实际台数在本环境记为 UNKNOWN，不编造。**

作为替代，起了**真实 relay 进程**（`bridge executor relay -all`，三组：28880/28881/28882），并起了**真实 executor**（`bridge serve -connect ws://127.0.0.1:<port>/v1/tunnel/register`）各一台，直接请求真实 `/v1/agents`：

| 组 | 端口 | 真实 `/v1/agents` |
|---|---|---|
| 常驻 agent | 28880 | `count=1 names=['agent']` |
| colab | 28881 | `count=1 names=['colab-a']` |
| kaggle | 28882 | `count=1 names=['kaggle-a']` |

把这份真实 relay-status 通过 `bridge db import-relay` 写入统一 DB，再跑真实 `bridge db collect-dash -once` 与 `bridge db supply`，得到：

```
pools: colab relay_agents=1 relay_observed=true
       kaggle relay_agents=1 relay_observed=true
       resident relay_agents=1 relay_observed=true
```

**结论：三池口径按 relay 实际接受的 agents 计数，colab/kaggle/常驻各自对账，未把 provider-active 当 supply，也未合成缺失池的 0。生产实际台数因接口不可达仍未观测。**

## 3. 变薄告警冒烟（真跑采样链路）

用上面的真实 relay 与真实统一 DB，不等 10 分钟，只在冒烟轮用 env 压缩持续窗口：

```
BRIDGE_SUPPLY_POOL_AGENTS_LOW=1 BRIDGE_SUPPLY_POOL_FOR_MS=1000 \
BRIDGE_SUPPLY_TOTAL_AGENTS_LOW=0 BRIDGE_SUPPLY_ACTIVE_GAP=99
```

每轮都真实执行：`bridge db import-relay` → `bridge db collect-dash -once` → `bridge db supply -json`。

| 轮次 | 真实 relay 状态 | supply 结果 |
|---|---|---|
| T0 | 1/1/1 | `colab=1 kaggle=1 resident=1`，`open=[]` |
| T1 | kill colab executor → colab=0 | `colab=0`，`open=['pool_agents_low:colab']` |
| T2 | colab 仍 0 | 同一 dedupe key，未重复开新行 |
| T3 | 重启 colab executor → colab=1 | `open=[]`，`supply_alerts` 历史中该 key 只有 1 行 closed |

另外 `go test ./internal/dashcollect -run TestSupplyWatermarkReplay -v` 通过；该 replay 覆盖默认阈值下的 01:00 变薄、09:18 active/agents 假阳性、恢复自动关闭与去重。

## 4. 发现的 gap 与小修

**gap：phase-1 relay 镜像的 freshness 被绕过。**

- `import-relay` / relay 镜像走 `bridgedb.SyncRelayGroups`，而该函数会**主动删除** `source_observations` 里的 relay 行（设计上：phase-1 partial mirror 不能冒充完整 owner watermark）。
- `loadRelayForWatermarkTx` 在没有 observation 行、但 `relay_groups` 非空时，把 relay 直接当作 observed；因此只要曾经导入过 relay-status，之后即使 relay 已死、status 文件不再更新，supply 也会永远认为 relay 新鲜，5 分钟过期保护失效。
- 这会让“陈旧的 agents 数”继续参与水位/告警判断，属于真实的端到端 gap。

**小修：**

- `internal/bridgedb/supply_watermark.go`：`loadRelayForWatermarkTx` 读取 `relay_groups.updated_at`，在**没有 owner observation 行**时用最大 `updated_at` 作为 observation 时间；这样 phase-1 镜像仍可用，但会重新受 `RelayMaxAgeMS`（默认 5 分钟）约束。
- `internal/bridgedb/supply_watermark_test.go`：新增 `TestSupplyRelayFreshnessFromImportedGroupUpdatedAt`，覆盖“旧 group → relay_observed=false 且不告警；新 group → relay_observed=true 且告警”。

## 5. 冒烟证据（module + 命令 + sanitized rc）

`$ROOT=/tmp/lane-lease-supply-verify-20261221`，`$BIN=$ROOT/bin/bridge`。

| module | 命令（节选） | rc / 结果 |
|---|---|---|
| relay 三组 | `$BIN executor relay -all -dir $ROOT/relay/executors -config $ROOT/relay/backends.json -status $ROOT/relay/state/relay-status.json ...` | rc=0；28880/28881/28882 均 `ok:true` |
| 真实 agents | `curl -s http://127.0.0.1:28880/v1/agents`（28881/28882 同） | rc=0；count=1/1/1 |
| DB import | `$BIN db import-relay -db $ROOT/relay/db/thinning-smoke.db -relay-status $ROOT/relay/state/relay-status.json -json` | rc=0；`imported_groups=3` |
| 采样 | `BRIDGE_SUPPLY_... $BIN db collect-dash -db ... -once -backends ... -leases ... -colab-lease ... -kaggle-lease ... -sessions ... -json` | 每轮 rc=0；`ok=true` |
| 水位/告警 | `$BIN db supply -db ... -json` | rc=0；T0/T1/T2/T3 结果见 §3 |
| freshness 修复 | 旧 status（`updated=now-1h`）import + collect + supply → `relay_observed=false`（三池），`open=[]`；再 import 新鲜 status → `colab=1 kaggle=1 resident=1`，`relay_observed=true`，告警打开 | 全部 rc=0 |
| 单测 | `go test ./internal/bridgedb -run TestSupply -v` | PASS（含新增用例） |
| 单测 | `go test ./internal/dashcollect -run TestSupplyWatermarkReplay -v` | PASS |
| 单测 | `go test ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap` | 全部 ok |
| dash supply | `go test ./internal/dash -run Supply -v` | 5 个 supply 用例 PASS |

说明：完整 `go test ./internal/dash` 在本沙箱有 1 个与本 lane 无关的基线失败 `TestTwoPassiveDashboardsLeaveStateUntouched`（它的 relay 源读不到 fixture，显示 stale/degraded）；本分支没有改 `internal/dash` 的任何文件。

## 6. 新问题 / 限制

- 无新增生产问题。
- 限制：生产 relay 的 `/v1/agents` 在本沙箱不可达（401），生产三池实际台数未观测；本报告只验证口径与采样/告警链路。
- 限制：完整 dash 包的一个 passive acceptance 用例在本环境基线失败，原因见 §5；与 supply 改动无关。

## 7. 交付

- 代码：`internal/bridgedb/supply_watermark.go`、`internal/bridgedb/supply_watermark_test.go`
- 报告：本文件
- 只推 `fix/lease-supply-watermark-verify-20261221`，不推 `main`；合并目标是 `beta`。

LEASE-SUPPLY-WATERMARK-VERIFY-DONE
