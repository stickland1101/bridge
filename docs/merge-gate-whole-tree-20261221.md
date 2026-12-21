# 整树合并门（build+vet）2026-12-21

状态：已实现 `scripts/merge-gate.sh`（单真相源）与 `scripts/test-merge-gate.sh`
（夹具矩阵），并接进 CNB 现有 PR 流水线的 `go-test-pr` 阶段。merge lane 侧仍是
任务书调用，不是服务端强制；边界见下文。

## 根因与基线

- 基线（2026-12-21 实核）：`beta=080e4719e7c6ba822ff49d3392ce705bdbf3a30d`（领先
  `main=f3d96344f2c4161f9efa5454f066d4bbc948657c` 约 192 个提交）。
- merge-tree 干净但整树 `go build ./...` 红（zombie-freeze 混包）：merge lane 冒烟只跑
  相关包，CNB 只构建镜像，整树红仍能合入 beta；整提预检 7451 因此 HOLD。
- 本路只加门，不修 7446 载荷；门在当前 beta 头实跑为 PASS（见「验收」）。

## 入口盘点与假设表

| # | 入口 | 位置 | 现在强制什么 | 能拦整树红？ | 结论 |
|---|---|---|---|---|---|
| 1 | merge lane 入队预检 | `cmd/bridge/laneq.go:95`、`docs/merge-branch-cleanup-20261216.md:118` | 只 `ls-remote` 证明源支存在；缺失则记账不派发 | 否 | 保留为派发前预检，不做整树门 |
| 2 | merge lane 任务书（agent 执行 merge+push+删源支） | `docs/merge-branch-cleanup-20261216.md:10` | 协议步骤，无仓内 merge 二进制 | 只有调用门才行 | 任务书固定段调用门；非机器强制 |
| 3 | CNB PR 流水线 `go-test-pr` | `.cnb.yml:175`（`pull_request`）、`.cnb.yml:258` | 只 `go build ./...` + `go test ./internal/executorlink/...`；无 vet、无红包清单 | 部分 | **选定的接线点**：改为调用门 |
| 4 | CNB main push 镜像构建 | `.cnb.yml:23` | 只 build/push Docker 镜像 | 否（合入后才跑） | 太晚，不能阻止合入 beta |
| 5 | CNB `feat/**` push | `.cnb.yml:426` | 同 3 的 build+相关包测试 | 部分（源支，不是目标树） | 本次不改，避免第二处接线 |
| 6 | CNB beta push | `.cnb.yml` 顶层键只有 `main`/`v*`/`windows-v*`/`feat/**`/`$`/分支专属 | **无 beta 流水线** | 否 | 服务端缺口，如实记录 |
| 7 | Makefile | `Makefile:32`（build）、`Makefile:35`（vet） | 开发便利目标 | 仅手动 | 不接；门脚本可被两者复用 |
| 8 | cred broker / push 路径 | `origin` 经 `insteadOf` 指向 broker；capability 管 ref 范围/保护 ref | 不管提交内容能否 build | 否 | 不能作为构建门 |
| 9 | 合入后删源支 `bridge branch cleanup` | `docs/merge-branch-cleanup-20261216.md:10` | 合入推送后删除源支 | 否（事后） | 不接 |

假设：CNB PR 事件是现网唯一的整提预检入口。`.cnb.yml` 顶部既有注释已写明
「PR 事件检出源分支还是合并结果未实测核实」；本路不改变这个 UNKNOWN。

## 强制层（不假装已强制）

| 层 | 是否机器强制 | 说明 |
|---|---|---|
| CNB PR `go-test-pr` | 有条件机器强制 | 当 CNB 真的对该仓 PR 事件跑流水线时，门失败即非零退出。CNB 是否消费本仓 GitHub PR、是否检出合并结果：**UNKNOWN**（本次只本地解析 YAML，不能运行 CNB）。 |
| merge lane 合入 beta | **非机器强制** | 无 beta push 流水线；靠任务书调用。固定段命令一行： |

```sh
bash scripts/merge-gate.sh -C <merge-checkout> || exit $?
```

逃生开关仅主会话定版可用，且必须显式带原因（日志留 timestamp/tree/原因，
输出 `MERGE_GATE=ESCAPED`，绝不打印 PASS）：

```sh
MERGE_GATE_ESCAPE=1 MERGE_GATE_ESCAPE_REASON='<why>' bash scripts/merge-gate.sh -C <merge-checkout>
```

## 门语义

- 在目标树（merge lane 即合入后的树）整树执行 `go build ./...`，再 `go vet ./...`；
  build 超时则跳过 vet（避免第二个超时窗口）。任一 RED -> exit 1。
- 只拦 build/vet 红；不跑 gofmt/golangci-lint/覆盖率/全量 `go test ./...`（相关包测试
  仍是 merge lane 的职责）。
- RED 输出红包清单（`# pkg`、`found packages ... in <dir>`、`no Go files in <dir>`、
  vet 的 `file.go:line:col` 归类到目录）和每个阶段的原文尾（40 行）。
- 退出码：`0` PASS（或已留痕的 ESCAPED）、`1` RED、`2` UNKNOWN（环境/工具链/超时）、
  `3` 用法/配置错误。环境失败一律 UNKNOWN，绝不 PASS。
- 缓存会话隔离：`GOCACHE=$TMPDIR/bridge-merge-gate/gocache`、
  `GOTMPDIR=$TMPDIR/bridge-merge-gate/gotmp`（可用 `MERGE_GATE_CACHE_DIR` /
  `MERGE_GATE_TMPDIR` 覆盖）。`GOMODCACHE` 默认继承（内容寻址、基本只读的模块缓存），
  需要时用 `MERGE_GATE_GOMODCACHE` 覆盖。
- 超时：每阶段 `MERGE_GATE_TIMEOUT`（默认 30m）；超时=UNKNOWN。CNB PR 阶段 timeout
  调到 45m，给门自己的 30m 分类留余量。

## 验收（真跑）

```sh
TMPDIR=/tmp/lane-mergegate-1252 bash scripts/test-merge-gate.sh
# MERGE_GATE_SELFTEST=PASS

TMPDIR=/tmp/lane-mergegate-1252 MERGE_GATE_TIMEOUT=30m \
  bash scripts/merge-gate.sh -C <beta-worktree-at-080e4719>
# MERGE_GATE_BUILD_RC=0 MERGE_GATE_VET_RC=0
# MERGE_GATE=PASS   (rc=0, 575s)
```

夹具矩阵全部真跑通过：

| 用例 | 命令 | rc | 结果 |
|---|---|---:|---|
| 干净树 | `merge-gate.sh -C clean` | 0 | `MERGE_GATE=PASS` |
| 风格（gofmt 未格式化，可编译、vet 干净） | `merge-gate.sh -C style` | 0 | 不拦风格 |
| 混包（旧口径相关包测试绿） | `go test ./internal/okpkg/...` | 0 | 复现旧口径盲区 |
| 混包（新门） | `merge-gate.sh -C mixed` | 1 | `MERGE_GATE=RED`，`RED_PACKET: dir:internal/zombie` |
| vet 红（build 先绿） | `go build ./...` 后 `merge-gate.sh -C vet` | 0 后 1 | `MERGE_GATE=RED`，`RED_PACKET: dir:internal/vetred` |
| 缺 go | `PATH=/usr/bin:/bin merge-gate.sh -C clean` | 2 | `MERGE_GATE=UNKNOWN` |
| 超时 | `MERGE_GATE_TIMEOUT=1s` + 慢 go | 2 | `MERGE_GATE=UNKNOWN` |
| 逃生无原因 | `MERGE_GATE_ESCAPE=1 ...` | 3 | 拒绝，非 PASS |
| 逃生带原因 | `MERGE_GATE_ESCAPE=1 MERGE_GATE_ESCAPE_REASON=...` | 0 | `MERGE_GATE=ESCAPED` + 日志 |

## 复用/新建

- 复用：CNB 既有 `go-test-pr` 阶段与其 `go build ./...` 槽位；既有的 merge-source
  预检协议文档；Makefile 的 build/vet 语义。
- 新建：`scripts/merge-gate.sh`、`scripts/test-merge-gate.sh`、本文档。
- 未改任何 Go 生产代码/包布局，未碰在飞载荷（zombie 混包本体 7446、reconciler 7455、
  dynconc 帽 7454、sched dynamic:null 7447）。

## UNKNOWN 边界

- CNB 是否消费本仓 PR 事件、PR 检出的是源支还是合并结果：UNKNOWN（沿用既有注释）。
- CNB 是否真的加载本文件改动：本次只做本地 YAML 解析（PyYAML 可解析），未在 CNB
  消费者上真跑。
- 无 beta push 流水线：合入 beta 时的整树门仍靠 merge lane 任务书；若要机器强制，
  需另加 beta push 流水线（本次不做，避免第二处接线）。
