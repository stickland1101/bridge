# 迁移保留隔离 worktree / 未提交改动 V3 根因与修复 — 20261216

- lane_id: `lane-migwork1248`
- 分支: `fix/migration-worktree-preserve-v3-20261216`（仅推本分支并合入 `beta`）
- 隔离工作区: `/work/bridge-migwork1248-uniq`
- 临时/日志: `/tmp/lane-migwork1248/`
- marker: `MIG-WORKTREE-PRESERVE-V3-1248-DONE`
- 基线: `beta` @ `ce5feeb`（克隆时）；合并前 `ls-remote` 复核 `beta` 已前进到
  `dc272ca12471dc0aa1ff464d6cacc485b2d44091`，已 fetch 并合入本分支后复测
- 约束：不直推 `main`、不 force、不部署/不重启/不改生产配置

## Gate0 实核

- 当前容器 hostname: `c35789470049`（12 位 hex，未单独当作沙箱证明）
- 正面核验：`pwd` = `/work/bridge-migwork1248-uniq`，`/work` 存在可写；
  `origin` = capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`[tree:0]` partial clone，凭据走
  `cred-git-helper`，无匿名克隆、无全量 lazy fetch
- 磁盘：`df -h /work` = 108G 总 / 105G 可用（used 3.3G / 4%），远高于 20G 阈值
- 环境：`go1.27.5 linux/amd64`、`git 2.43.0`

## 根因定位

1. **不是“修复未部署”**：`0a083af` / `ffd8f6b` 等迁移保留提交已在 beta 链上。
   背景中的 PLAN `5370 ee84a3d` 在 bridge 仓搜不到，属于 colab-lab 调度侧文档；
   bridge 仓自身没有该提交。
2. **bridge 侧真实缺陷是覆盖盲区和恢复失效**（`cmd/acp-remote/migrate_preserve_source.go`）：
   - 发现脚本只扫 `/tmp/lane-*`、`/work/lane-*`，而本仓 lane 模板实际创建的隔离
     目录是 `/work/bridge-<lane>-uniq`（以及模板化的 `/work/*-*`）。这些目录在
     迁移前根本不会被列入 harvest，旧租约消失后既无 tar 也无 `.bridge-preserve`
     恢复包/告警——对应 11:45 迁移后 `/work/bridge-migwork1248-uniq` 整目录丢失。
   - linked git worktree 的 `.git` 是**文件**，且对象库/元数据在主仓
     `.git/worktrees/`；服务端 `archive.TarGz` 的 `SkipDirs` 固定跳过 `.git`
     （`internal/archive/tar.go` `SkipDirs` / `walk`），所以即使把 worktree 目录
     tar 到新租约，恢复后 git 也无法识别 worktree，恢复核对 `git status` 失效却
     没有明确恢复指引或恢复包。
   - `migrate_preserve.go` 的 `remoteCwd` `.git` 探测只认目录 `[ -d ]`，不认
     linked worktree 的 `.git` 文件。
3. **colab-lab 侧职责边界（只读审计，未改其仓）**：
   - 会话/租约轮换由 `harness/executor_lease.py`、
     `harness/rotation_controller.py`、`harness/provider_lifecycle.py`
     （`migration_confirm` 门）驱动，`harness/provider_status.py` 发布迁移事件；
   - 迁移保留逻辑在 bridge 侧（`migrateSessionRound` / harvest + restore），
     colab-lab 不接触执行端工作区文件，故本次根因修复落在 bridge。
   - 未根治边界：迁移瞬间若源租约执行端 API 已不可达，bridge 无法从源端 harvest
     `/work` 目录；因此必须靠任务书模板的 WIP checkpoint（提交/推送分支）与显式
     `BRIDGE_PRESERVE_DIRS` 兜底（见下）。

## 本分支修复

- `cmd/acp-remote/migrate_preserve_source.go`
  - 发现范围扩为 `/tmp/lane-*`、`/work/lane-*`、`/work/bridge-*`、`/work/*-*`
    （去重 `seen`），并保留显式 `BRIDGE_PRESERVE_DIRS`。
  - 仓库发现脚本输出 `REPO\tpath\tkind`，`parseIsoRepoOutput` 采集
    `@GITDIR` 并识别 linked worktree（`IsWorktree` / `GitDir`）。
  - 恢复阶段 `restoreIsolationWork`：同名路径恢复后探针核对 git
    `rev-parse --is-inside-work-tree` / `status` 条数；worktree/.git 元数据缺失或
    条数不符时 fail-loud 告警并写入 `<dir>/.bridge-preserve/<trace>/`
    恢复包（`work-*.patch`、`untracked-*.txt`、`iso-manifest.json`、
    `recovery.txt`），mode = `restored-wip-checkpoint`；resume note 与
    `preserve-isolation-warn` 带明确恢复指引。无候选/全干净时仍保持零动作零事件。
  - `unreachableIsoNote` / `unreachableIsoWarning` 文案补充 `/work/*-*`、worktree
    与旧主机同名路径排查指引。
- `cmd/acp-remote/migrate_preserve.go`
  - `remoteCwd` 仓库探测同时接受 `.git` 目录与 `.git` 文件（linked worktree）。
- 文档防护（任务书模板 WIP checkpoint 入仓）：
  - `docs/executor-guides/execution-path-template.md` §3.1：小步
    `git add -A && git commit -m "wip: <step> (lane checkpoint)" &&
    git push -u origin <fix-branch>`，或显式设 `BRIDGE_PRESERVE_DIRS=/abs/...`；
    说明默认覆盖目录、worktree tar 不带 `.git` 元数据、恢复包位置与
    `preserve-isolation-warn`、验收前 `git ls-remote origin refs/heads/<fix-branch>`。
  - `docs/executor-guides/README.md` 第 3 条补同一约定。
- 回归测试：
  - `cmd/acp-remote/migrate_preserve_source_test.go` 新增
    `TestIsolationDiscoveryCoversBridgeWorktreeDirs`、
    `TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint`（fake git 探针失败，
    断言 warning/Note/bundle 四件套/manifest mode）。
  - 新文件 `cmd/acp-remote/migrate_worktree_preserve_test.go`（290 行，真实 git）：
    `TestSimulatedMigrationLosesLinkedWorktreeFilesAndCheckpoint` 建主仓 +
    `git worktree add -b fix/sim-wt`，制造未提交修改/未跟踪文件，harvest 后
    `RemoveAll` 主仓与 worktree 模拟旧租约消失，再用 `archive.TarGz` 恢复，断言
    未提交/未跟踪文件恢复、worktree 告警、恢复指引、恢复包与
    `restored-wip-checkpoint`；`TestArchiveTarGzSkipsWorktreeGitFile` 固定 tar
    跳过 `.git` 的盲区。

## 验收与回测

修前红（临时回退两源文件，保留测试与文档；输出存
`/tmp/lane-migwork1248/baseline-red.log`）：

```text
go test ./cmd/acp-remote -run 'TestIsolationDiscoveryCoversBridgeWorktreeDirs|TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint|TestSimulatedMigrationLosesLinkedWorktreeFilesAndCheckpoint' -count=1
--- FAIL: TestIsolationDiscoveryCoversBridgeWorktreeDirs ... discovery script must scan /work/bridge-* and /work/*-*
--- FAIL: TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint ... resume note must include recovery guidance
--- FAIL: TestSimulatedMigrationLosesLinkedWorktreeFilesAndCheckpoint ... missing worktree fail-loud warning
FAIL github.com/stickland1101/bridge/cmd/acp-remote 0.485s
BASELINE_EXIT=1
```

修后绿（重新 `git apply` 补丁）：

```text
go test ./cmd/acp-remote -run '...4 个新用例...' -count=1
ok github.com/stickland1101/bridge/cmd/acp-remote 0.859s

go test ./cmd/acp-remote/... -count=1
ok github.com/stickland1101/bridge/cmd/acp-remote 112.912s

go test ./internal/archive/... ./internal/client/... ./internal/server/... -count=1
ok github.com/stickland1101/bridge/internal/archive 0.375s
ok github.com/stickland1101/bridge/internal/client 5.584s
ok github.com/stickland1101/bridge/internal/server 36.785s

go vet ./cmd/acp-remote/...
(无输出，exit 0)
```

## 推送与合入 beta

- 只提交本分支变更（源码、测试、docs、本报告），不提交 `/work/bridge` 的
  `.pi/mcp.json` 等无关文件。
- 推送 `fix/migration-worktree-preserve-v3-20261216` 后用
  `git ls-remote origin refs/heads/fix/migration-worktree-preserve-v3-20261216`
  核对分支头；随后把 `origin/beta` fetch 到本分支 `git merge origin/beta`，
  在合入最新 beta 的基础上复测相关包并 fast-forward 推 `beta`，不 force、
  不直接推 `main`。最终 ls-remote 头由结算消息记录（报告无法内嵌自身提交 SHA）。
- 未部署、未重启任何服务；生产生效需按既有发布流程部署包含本分支的镜像。

## 新问题

- **本轮真实复现迁移丢失（进入新问题节并已立即 lane_notify）**：执行本任务期间
  网关错误触发会话迁移到新租约，`/work` 不在 `remoteCwd`（`/tmp`）同步范围，
  旧租约上的隔离工作区 `/work/bridge-migwork1248-uniq` 及其未提交的 V3 修复和
  回归测试再次整目录消失。已从迁移后 session transcript
  （`/tmp/.pi/agent/sessions/--tmp--/1797397224222_...jsonl`）重放改动并重新按
  `--filter=tree:0 --single-branch --branch beta` 克隆恢复，重跑测试全绿。
  该现象本身证明：即便 bridge 侧已扩大发现规则到 `/work/*-*`，迁移瞬间若源租约
  执行端 API 不可达仍无从 harvest；**WIP checkpoint 推分支 / 显式
  `BRIDGE_PRESERVE_DIRS` 必须成为任务书硬约束**，不能只依赖 bridge 自动保留。
- colab-lab 侧建议（非本仓改动）：在 `harness/executor_lease.py` /
  `harness/rotation_controller.py` 的迁移流程中，或在
  `harness/provider_lifecycle.py` 的 `migration_confirm` 门，读取 bridge 最近
  一次 `preserve-failed` / `preserve-isolation-warn` 事件作为迁移确认条件，
  并把“先 checkpoint 再允许旧租约销毁”写入任务书模板。
- 环境备注：当前执行容器的 MCP `lane_notify` 工具未出现在工具清单中；本次按
  仓内 `deploy/codeg-mcp-workspace.py::lane_notify` 同构实现写固定控制面 inbox
  `/tmp/.local/state/bridge/lane-inbox/lane-migwork1248/` 留痕
  （新问题 milestone 已发送；收尾 done 仅在分支推送 + marker 后发送）。
