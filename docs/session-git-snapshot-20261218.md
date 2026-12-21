# 会话未提交 diff 周期快照（P0-b / 2026-12-18）

## 问题

`acp-remote` 的 `sessionSyncer.gitSync` 以前只调用
`captureGit(r.cfg.localCwd)`。生产派发 `-cwd` 常是 `/tmp` 占位符，控制面
本地不是 git 仓库，所以永远返回 `nil`；`~/.local/state/bridge/session-git`
只剩 12-09 的旧文件。真正的工作区在租约隔离目录（`/tmp/lane-*`、
`/work/*-*`），租约被回收（`kernel_dead_404`）后未提交 diff 和未跟踪文件
会不可恢复地丢失。

## 方案

`cmd/acp-remote/session_git_snapshot.go` 在每个会话同步周期内，经租约
executor API 抓取**本会话隔离目录**的 git 现场，原子落到控制面
`~/.local/state/bridge/session-git`：

- **周期**：默认 **90s**（落在要求的 60–120s 区间）。可通过
  `BRIDGE_SESSION_GIT_INTERVAL`（或兼容名
  `BRIDGE_SESSION_GIT_SNAPSHOT_INTERVAL`）调整，支持 Go duration
  （`75s`）或纯秒数（`45`）。首轮同步立即抓一次。
- **发现规则**：直接复用 `migrate_preserve_source.go` 的
  `isolationDiscoveryScript` + `selectIsolationDirs`：
  `/tmp/lane-*`、`/work/lane-*`、`/work/bridge-*`、`/work/*-*`，外加显式 `BRIDGE_PRESERVE_DIRS`；按显式声明 > trace 名命中 > 会话时间窗
  过滤，最多 4 个目录、每目录 4 个仓库，**不会抓别的 lane**。
- **抓取内容**：每个仓库的 `HEAD`、分支、`git status`；`git diff HEAD`
  （同时覆盖已暂存/未暂存改动）；未跟踪文件清单与文本内容；`skipped`
  元数据记录被跳过路径/原因/大小。
- **体积上限**（与既有迁移口径衔接，自定理由见括号）：
  - diff：单仓库 **256KiB**（沿用 `gitSnapshotMaxDiff`，与
    `migrate_preserve_source.go` 的 256KiB patch 口径一致），超限截断并
    在 `skipped` 记录 `diff_truncated_at_256KiB_cap` / `diff_truncated=true`；
  - 未跟踪内容：单文件 **2MiB**、单会话总量 **32MiB**、条数沿用
    **512**（迁移整目录 tar 是 128MiB 瞬时暂存，周期快照落控制面持久盘
    且按会话保留多份，必须更保守）。
- **跳过规则（不静默）**：凭据（`.env*`/`lane.env`、路径含
  `credential`/`secret`、`*.pem`/`*.key`/`.p12`/`.pfx`、`id_rsa`/
  `id_ed25519`、`.netrc`/`.git-credentials`/`.gitconfig`/`.git/config`
  等）、生成物（`node_modules`/`dist`/`build`/`target`/`__pycache__`/
  `*.pyc`/`*.min.js`/`*.map` 等）、二进制后缀或内容含 NUL/非 UTF-8、
  超大文件；**凭据只记录路径，绝不读/存内容**。所有跳过项都写入
  快照 `skipped[]`。
- **落盘与保留**：
  - 最新快照：`session-git/<trace>.json`（trace 为空退回 `<sid>.json`），
    兼容旧读取路径；
  - 每会话历史：`session-git/<sid>/snapshot-<unixnano>.json`，保留最近
    **8 份**，自动清理更旧文件；
  - 全部临时文件 + rename 原子写，目录 0700 / 文件 0600。
- **失败隔离**：抓取/落盘错误只记 `SESSION-GIT-REMOTE-ERR` 日志，不向
  会话文件同步或会话主流程抛错。

## 迁移恢复接线

- 源租约**可达**：仍优先走原有 `harvestIsolation` 现捞（整目录 tar /
  超限 patch 降级），行为不变。
- 源租约**不可达**：`migrate.go` 用 `recoveryGitSnapshot()` 读该会话
  控制面最新快照，调用 `restoreGitSnapshotIsolation` 恢复；复用
  `preserveGitWork` 的「patch/HEAD 一致才 apply」逻辑：
  - HEAD 一致且 diff 未截断：apply patch，并把未跟踪内容写回同路径；
  - HEAD 不一致 / diff 截断 / 目标无 `.git`：不强制 apply，把
    `work.patch`、`untracked.txt`、manifest 与未跟踪内容保留在
    `<repo>/.bridge-preserve/<trace>/`，并产出明确告警；
  - `restoreIsolationWork` 在 `Unreachable` 时也会优先读控制面快照。
- `resume.note` / continue prompt 会带上：快照时间、快照文件、恢复路径、
  是否已 apply/降级原因、跳过清单（只列路径与原因）、告警；degraded
  空会话重建分支也会追加该 note。

## 边界

本方案只在控制面保存快照，**不向 GitHub 推 checkpoint ref**，不迁移
进程/内存，不重放 in-flight tool。隔离目录仍按原规则随迁移恢复到同名
绝对路径。

## 测试与冒烟

- `cmd/acp-remote/session_git_snapshot_test.go`：
  - `TestRemoteGitSnapshotCaptureAndStore`：合成 git 仓未提交 diff +
    未跟踪内容 + HEAD/分支；验证凭据内容不落盘、跳过清单完整、原子写
    与历史保留 8 份；
  - `TestRemoteGitSnapshotDiffCap`：256KiB diff 截断与 `skipped` 记录；
  - `TestRemoteGitSnapshotDoesNotGrabOtherLane`：时间窗排除其它 lane；
  - `TestSessionSyncerGitSyncRemoteSnapshotPeriodic`：经真实 HTTP
    executor client 验证 `gitSync` 周期落盘与下周期刷新；
  - `TestRestoreGitSnapshotIsolation` / `TestRestoreGitSnapshotHeadMismatchDegrades`：
    源消失后用控制面快照恢复 dirty 态；HEAD 不一致降级保留 patch 与提示；
  - `TestSmokeSessionGitSnapshotAndRestore`：真实 `/tmp/lane-*` 发现 +
    快照落盘 + 源删除 + 同 HEAD 新目录恢复 + 原始 `git status`。
