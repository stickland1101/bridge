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

## v3 去重 + zstd（2026-12-24，默认关）

开关 `BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD`：

- 空 / `off` / `0` / `false` / 任何未知值 = **off（默认）**：完全沿用旧明文 JSON
  写入路径，不建对象目录。
- `shadow`：落盘仍是旧明文；额外计算候选字节账并打印真实日志行
  `SESSION-GIT-DEDUP-SHADOW trace=... sid=... raw_bytes=... zstd_bytes=...
  legacy_write_bytes=... projected_write_bytes=... saved_bytes=... saved_pct=...
  dedup_hit=... mode=shadow`。`dedup_hit` 只在已有 v3 对象时为 true。
- `on`：写 v3 格式；任何压缩/落盘错误回退旧明文并记
  `SESSION-GIT-DEDUP-ZSTD-FALLBACK`。
- **逃生开关**：改回 `off` 即可立即停止新格式写入。reader 同时认 v2 明文和
  v3 引用，回退不丢恢复点；旧对象在后续 prune 时按引用回收。

v3 格式：

- `<sid>/objects/<sha256>.json.zst`：canonical 快照 JSON（易变的 `at` 清 0 后
  序列化）经 zstd 压缩，按内容 hash 命名；相同内容只存一份。
- `<trace>.json` 与 `<sid>/snapshot-<unixnano>.json`：明文引用
  `{v:3,enc:"zstd",ref,at,raw_bytes,stored_bytes,trace,sid}`。
- 每次写入后按 `keep=8`/字节预算 prune 引用，再删除未被 latest 或历史引用
  指到的对象；重复快照只增加两个小引用文件。

切流条件（keeper/主会话决定，本路不开启）：

1. shadow 至少 7 天且 ≥500 次写入；无 decode/fallback 错误；
2. `saved_pct` 中位数 ≥30%，且对象数始终 ≤ 引用数；
3. `deploy/disk-retention.py` 已能识别 v3 引用并安全回收（当前版本会把它
   当作 uncertain 保守保留：不误删，但也不回收）；未完成前不得在生产开启；
4. 控制面 `df` 余量 >20G，且已演练 `off` 回退一轮。

观察期与拆旧：

- 开启后观察 **14 天**：检查无 `SESSION-GIT-DEDUP-ZSTD-FALLBACK`、恢复路径
  成功、对象目录不随历史无限增长；异常立即 `off`。
- 最早 **2027-03-31** 拆旧（删除明文 writer 与 v3 对象全量清扫），前提是全部
  主机 on 状态 ≥30 天且无 v2 reader。未满足则重新登记新日期，不开放式拖延。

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
