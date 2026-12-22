# dash 采集数据获取不全修复（PLAN 行 113）

- lane: `d4f237a5`
- worktree: `/work/bridge-dash-collect-incomplete-20261222-d4f237a5`
- branch: `fix/dash-collect-incomplete-20261222`
- tmp: `/tmp/dash-collect-incomplete-20261222-d4f237a5`
- marker: `DASH-COLLECT-INCOMPLETE-DONE`

## Gate0

| 检查 | 取证 | 结论 |
|---|---|---|
| 租约落点 | `HOST=680cc6b40cab`、`TASK/LANE=d4f237a5`、`LEASE=lease-cred-prod-20261214`；`/work/bridge-dash-collect-incomplete-20261222-d4f237a5` 位于 `/work` | PASS |
| 目标仓 remote | `git remote get-url origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| 隔离 | 独立 worktree + 独立分支 + `/tmp/dash-collect-incomplete-20261222-d4f237a5`；未写共享 `/work/bridge` 与其他 lane 的 worktree/分支 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，Avail 104G（开工/收尾均有余量） | PASS |
| 基线 `ls-remote`（开工） | `beta=cec4f8de24b6230154a155206e754dbb1725b6db`；`main=0de6d2bce5f1d8269c5f0a3917db0638d08abcbc`；本分支远端不存在 | 已记录 |
| 结算 `ls-remote`（报告入库前） | `beta=cec4f8de24b6230154a155206e754dbb1725b6db`；`main=7b63ea2e804f7cd33510cf14e390472ca5de5f3f`；`fix/dash-collect-incomplete-20261222=92f11f83ea6efe6e0e8935377e5ccdcb8516093d` | 已记录 |

## 缺口定位

PLAN 行 113 对应“bridge-dash 采集数据获取不全”。对照既有 `reports/dash-collect-readside-verify-20261220.md` 缺口 1（unified components 替换丢弃动态卡）在基线 `cec4f8d` 源码复现：

- 位置：`internal/dash/dash.go` `Collector.Refresh` 末尾。岗位先追加 `colabCards`、`serverCards`、`providerCards` 到 `out.Backends`，随后在 `BRIDGE_DB_READ` 包含 `components` 且 active 时执行 `out.Backends = append([]Backend{}, dbSources.backends...)`，把整组动态卡直接丢弃。
- 后果：真请求 `/api/state?full=1` / 概览只能看到 `backends` 表里的 legacy 卡；租约卡（colab/kaggle/modelscope）、服务器执行卡、provider discovery 卡全部缺席，表现为“采集数据获取不全”。
- 先失败测试：新增 `internal/dash/unified_components_merge_test.go::TestUnifiedComponentsKeepDynamicCards`，修前输出 `unified_components_merge_test.go:79: missing card "acme-a"; got [{Name:colab-a ...}]`。

## 最小修复

- `internal/dash/dash.go`：追加动态卡前记录 `legacyCardCount := len(out.Backends)`；`components` 启用时只取动态尾段 `dynamicCards`，改为 `out.Backends = mergeUnifiedComponentCards(dbSources.backends, dynamicCards)`。
- `internal/dash/unified_sources.go`：新增 `mergeUnifiedComponentCards(componentCards, dynamicCards []Backend) []Backend`：`components` 表对 legacy 卡继续权威；动态卡按名去重后保留，同名时以动态卡（来自 leases/relay/provider 独立权威源）为最新事实，不重复出卡。
- `internal/dash/unified_components_merge_test.go`：端到端单测覆盖 `components,leases` 同开时 legacy `local` + 租约卡 `colab-a` + provider discovery 卡 `acme-a` 三卡齐全且 `colab-a` 不再丢失。
- 未改 env/schema/写入方；无新增配置项。

## 登记面清单

| 面 | 核对结果 | 说明 |
|---|---|---|
| registry | 无 | 未新增/修改 registry 项、lane 注册、provider 注册表；仅 dashboard 读侧合并已有内存卡。 |
| env | 无 | 未新增 env；仅沿用既有 `BRIDGE_DB_READ=components,leases` / `BRIDGE_DB` 读开关。 |
| 双写 | 无 | 未新增写路径/双写；`dashcollect` 对 `components`/`leases` 的采集与观测快照未改，修复只发生在读侧快照拼装。 |
| schema | 无 | 未改 SQLite schema、迁移或表结构；continued 使用既有 `backends`/`leases` 表。 |
| 冲突面 | 已核 | 与并发 lane `fix/dash-bypool-empty-20261222` 等无文件重叠；本路仅改 `internal/dash/dash.go`、`internal/dash/unified_sources.go` 并新增单测/报告。基线 `beta` 未变；`main` 在 lane 期间由 `0de6d2b` 前进到 `7b63ea2`，本支由 `origin/beta@cec4f8de` 建支，不合并 main。 |

## 冒烟核验（真请求）

全部在临时目录 `/tmp/dash-collect-incomplete-20261222-d4f237a5` 执行；未触碰共享 `/work/bridge` 或生产 DB。

| 模块/路径 | 命令 | rc / 结果 |
|---|---|---|
| 全量编译 | `timeout 300 go build ./...` | rc=0 |
| 全量静态检查 | `timeout 300 go vet ./...` | rc=0 |
| dash 采集层单测 | `timeout 240 go test ./internal/dashcollect -count=1` | rc=0 (`ok`) |
| dash 单测（除既有并发抖动项） | `timeout 180 go test ./internal/dash -skip '^TestTwoPassiveDashboardsLeaveStateUntouched$' -count=1` | rc=0 (`ok`，32.0s) |
| 既有抖动项隔离复跑 | `timeout 120 go test ./internal/dash -run '^TestTwoPassiveDashboardsLeaveStateUntouched$' -count=1` | rc=0 (`ok`，29.6s)；全包并发跑时该项因宿主机高负载曾 30.6s 超时失败，隔离复跑通过 |
| 定向回归 | `go test ./internal/dash -run 'TestUnifiedComponentsKeepDynamicCards\|TestUnifiedDashSourcesObservedAndMissingNoData\|TestUnifiedDashSourcesNeverObservedIsNoData' -count=1 -v` | rc=0，三项 PASS |
| 真采集写入 | 临时 fixture 调 `bridge db collect-dash -once -json -db ... -backends ... -leases ... -colab-lease ...` | rc=0；`ok=true`，`components.rows=1`（local），`leases.rows=1`、`live_rows=1`（colab-a），DB 实查 `backends=1`、`leases=1` |
| 真 HTTP 请求读侧 | `BRIDGE_DB=... BRIDGE_DB_READ=components,leases bridge dash -listen 127.0.0.1:<port> ... -legacy-sqlite-reads`，请求 `GET /api/state?full=1` | HTTP 200；`backends=3`：`local` + `colab-a(kind=colab)` + `acme-a(kind=provider)`；`overview.pools`：`local total/online=1/1`、`colab=1/0`、`device=1/1`、`kaggle=0/0`；数据源信封 `backends_probe=ok detail="unified rows=3"`、`components=ok rows=1`、`leases=ok rows=1`；脚本断言 `SMOKE_ASSERT=PASS`，`smoke_rc=0` |

冒烟脚本：`/tmp/dash-collect-incomplete-20261222-d4f237a5/smoke.sh`；
输出：`/tmp/dash-collect-incomplete-20261222-d4f237a5/smoke.out`。
说明：colab pool `online=0` 是该临时 fixture 未提供 relay/provider colab 健康文件时的预期结果；本冒烟只证明“租约/动态卡未被 components 替换丢弃且数据进入响应”。

## 生产数值口径

- 本 lane 内无生产 `bridge.db` / relay-status 可达样本，故生产环境卡数、池在线数、真实采集缺口行数均判 **UNKNOWN**，不按 0 估算。
- 已有报告的历史生产基线不复制为新数值；本报告只声明修复后的代码行为与可复现冒烟结果。

## 新问题（未在本 lane 扩大修复，留给后续/对应 lane）

1. **读侧池内“无注册表仍可显示 ok/sessions=0”缺口未修**（`dash-collect-readside-verify-20261220.md` 缺口 2）：`session_registry` 不可用或未观测时，池内只要有在线卡仍可能给出 `sessions=0/ok`；建议明确区分“已观测为零”与“未观测”。
2. **7799 cron `--ensure` 缺点仍在**（`audit-train1230-20261222.md` 退回理由）：安装失败可能被吞成 rc=0/“已确保”，live crontab 双写欠账无显式判定；需独立收敛并在可观测宿主复核。
3. **provider 组件卡字段缺省**：`backendFromComponent` / provider discovery 卡在 `sessions` 等元数据缺失时可能安 0 且 `Fresh=true`，存在“有卡但数据缺”风险；本轮只保证不丢卡，未改该字段口径。
4. **信封 detail 文案观察**：unified components 分支 `backends_probe` 的 `detail="unified rows=3"` 表示合并后快照卡数（components 1 + 动态 2），与 `components rows=1` 口径不同但均真实；若后续需要机器解析，建议在文案中显式区分 components 行数与动态卡数。

## 结算

- 仅推送分支 `fix/dash-collect-incomplete-20261222`，未合 `beta`/`main`，未删分支。
- 代码提交：`92f11f83ea6efe6e0e8935377e5ccdcb8516093d`（修复 + 回归测试）；本报告随结算提交追加。
- 结算标记：`DASH-COLLECT-INCOMPLETE-DONE`
