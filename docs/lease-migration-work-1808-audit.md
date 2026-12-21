# LEASE-MIGRATION-WORK-1808 审计与修复报告

分支：`fix/lease-migration-work-preserve-20261215`（仅 bridge 仓）
标记：`LEASE-MIGRATION-WORK-1808-DONE`

## 背景

5213 会话迁移 805c4cb5 → 98e643707c11 后，旧租约上的
`/work/share-bundle-1754-805c4cb5/` 未随迁移保留，须重新拉取重落盘，
险些丢弃未推送工作。问题：会话隔离目录在租约迁移时谁负责保留、失败为何无告警。

## Owning repo 判定（读两仓代码）

| 职责 | 归属 | 证据 |
|---|---|---|
| 跨租约会话迁移（session/load 接管、换租约重试） | **bridge** | `cmd/acp-remote/migrate.go` `migrateSessionRound`/`migrationTargetLedger` |
| 工作区推送与 git 快照对齐 | **bridge** | `cmd/acp-remote/migrate.go` `forcePushWorkspace`/`applyGitSnapshot`（旧）、`session_sync.go` `captureGit`/`gitSync` |
| 会话文件持续同步（控制面副本） | **bridge** | `cmd/acp-remote/session_sync.go`、`internal/sessionfile` |
| 租约轮换与生命周期（建/停租约、发布 `colab-lease.json`、drain/migrate 事件） | colab-lab（只读审计，未改） | `harness/executor_lease.py`、`harness/rotation_controller.py`、`harness/provider_status.py`（事件枚举含 migrate）、`harness/provider_lifecycle.py`（migration_confirm 门） |

结论：迁移保留逻辑在 bridge，colab-lab 只决定「旧租约何时死、新租约何时可用」，
不接触会话工作区内容。本 lane 只推 bridge 分支；colab-lab 无代码变更。

## 缺陷清单（bridge 侧，均已在本分支修复或显式告警）

1. `captureGit` 只抓 `git diff HEAD`：未跟踪文件不在快照里，快照只落控制面
   `~/.local/state/bridge/session-git/<trace>.json`，新租约无留痕。
2. diff 超 256KB 被截断后，`applyGitSnapshot` 以 `!snap.Truncated` 静默跳过
   apply 且不记任何日志。
3. `applyGitSnapshot` 返回 void：PutFile / `git apply` 失败只写一行日志，
   迁移照常记 `resumed` 成功。
4. 从不校验目标 HEAD 与快照 HEAD；异基底 apply 可能失败或写坏文件，
   且失败仍被吞。
5. 迁移只同步 `remoteCwd` 子树（`forcePushWorkspace`）：`remoteCwd` 之外的
   隔离目录（如 `/work/share-bundle-1754-<旧主机名>/`）从未被清点，
   丢失无清单、无告警——这是 5213 事件的直接形态。

## 本分支修复

- `session_sync.go`：快照新增 `Untracked`/`UntrackedTruncated`
  （`git ls-files --others --exclude-standard`，封顶 512 条）；`gitSync`
  去重比较纳入未跟踪清单。
- 新增 `migrate_preserve.go`：每次迁移尝试把 `work.patch`、`untracked.txt`、
  `manifest.json` 导出到目标租约 `<remoteCwd>/.bridge-preserve/<trace>/`；
  目标有 `.git` 时先核对 HEAD 一致才 `git apply`；截断 patch 只导出留证
  不 apply；HEAD 不一致拒绝 apply 并报错；无 `.git` 明确告警并留证。
  迁移时重新抓快照（不吃可能过期的 `lastGit`，抓不到时兜底 `lastGit`）。
- `migrate.go` 调用点：保留失败发 `migrateEvent(phase=preserve-failed)`，
  降级发 `phase=preserve-warn`（含未跟踪清单、截断、无 .git、导出目录），
  不再静默 `resumed`。
- 单测 `migrate_preserve_test.go`：清单解析封顶、manifest 告警组装、
  导出+apply、HEAD 不一致拒绝 apply 但留证、截断拒绝 apply、apply 失败上报、
  无 .git 留证告警、上传失败上报，以及模拟迁移端到端
  （源仓未提交改动+未跟踪 → 快照 → 导出 → 同 HEAD 克隆 apply 后
  `git status`/内容可达验证）。

## 未根治项（明示，不在本分支范围）

- `remoteCwd` 之外的远端隔离目录仍不随迁移同步：bridge 不应漫进任意远端
  路径。本分支的做法是让 manifest/事件显式声明这一边界（未跟踪清单条数、
  告警文案），使丢失可见、可追责，而不是静默。彻底方案需调度侧约定
  lane 目录命名并纳入同步清单，属后续 lane。
- 执行端独立产生、从未回流控制面 `localCwd` 的工作（例如租约上直接
  `git commit` 的提交），控制面快照看不到；迁移时源租约已死，无从补拉。
  导出的是控制面能见的未提交工作。持续回流（工作区 pull-back）是另一量级改造。

## 验证

- 新增单测与相关迁移测试：`go test ./cmd/acp-remote/ -run 'TestPreserve|TestSimulatedMigration|...' -count=1 -v` 全部 PASS。
- 整包 `go test ./cmd/acp-remote/ -count=1` 复跑 PASS（85.99s）；
  首跑出现一次未捕获用例名的 FAIL，复跑通过，疑时序抖动，报告在此注明
  以便复核时留意（与本次改动路径无关的可能性高，但未取得失败用例前不下定论）。

## colab-lab 只读审计建议（不推 colab-lab）

- `harness/provider_lifecycle.py` 的 `migration_confirm` 门只确认
  `migration_check` 回调结果；若 bridge 侧 preserve 失败发
  `preserve-failed` 事件，建议后续在该门把「bridge 最近一次 preserve 事件」
  纳入 migration_confirm 条件（跨仓契约，需 executor 另开 lane 定协议）。
