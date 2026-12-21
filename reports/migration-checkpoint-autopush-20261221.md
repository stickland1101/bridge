# Migration checkpoint 自动推支与恢复：P0 池塌竞速 B 根治切面

- 结论标记：`MIGRATION-CHECKPOINT-AUTOPUSH-DONE`
- 隔离工作区：`/tmp/lane-migcp-1948/work/`
- 交付分支：`fix/migration-checkpoint-autopush-20261221`（仅推送此分支）
- 基线：`beta=402346e627d1f36a06bb71e3b1a52b61c66a3d58`；红夹具提交 `93871e0a29fb342756a53620b51ffedce85ab001`；实现提交 `6033f238e25c4cc0c40b0ed4f874742536ef2977`（本报告在其后追加）
- 本次未部署、未直推 `main`、未匿名克隆；共享 `/work/bridge` 未被修改。
- 部署/发布绑定：**UNKNOWN**；canary 与 backpressure 验收：**UNKNOWN**（本分支不部署，未推 `beta`/`main`）。
- 流程约束：未使用 `--no-filter`、`--unshallow`、`--find-object` 或批量 blob 比对；checkpoint 分支在 15 分钟内首推，此后按周期复推；全程走 capability broker remote 改写，未触碰任何凭据值。

## 0. Gate0 正面校验

| 检查项 | 结果 | 证据 |
|---|---|---|
| 主机不是控制面 `hcss-ecs-47d5` | PASS（仅证明非该控制面主机，不单独证明沙箱） | `hostname` = `a99b560c60f8`；12 位十六进制不单独作为沙箱证明，结合 remote 经 `insteadOf` 指向 `code.stickland.top` broker 且 clone 成功 |
| `/work` 存在且可写 | PASS | `test -d /work && test -w /work` rc=0 |
| 目标仓库是 git 仓库 | PASS（只读检查） | `/work/bridge/.git` 存在；本次未改共享 `/work/bridge` |
| remote 经 `insteadOf` 指向 broker | PASS | `git config --get-regexp 'url\..*\.insteadof'` 将 `github.com`/`cnb.cool` 改写到 `https://code.stickland.top/v1/cred/v1/git/...` |
| 磁盘空间充足 | PASS | `df` 可用约 104G |

Gate0 全部通过后继续；隔离 clone 位于 `/tmp/lane-migcp-1948/work`（`--filter=blob:none --branch fix/migration-checkpoint-autopush-20261221`）。

## 1. 结论与假设

根因切面已按任务书三部分落地：周期 checkpoint 自动推支（可配置间隔、`0` 关闭）、迁移收获隔离目录全覆盖（含 `/tmp/lane-*/work` 与 `/tmp/lane-*` 段级 trace 匹配）、恢复路径优先从 checkpoint ref 取回内容。

| 假设 | 证据 | 判定 |
|---|---|---|
| H1：基线缺少 dirty 工作区的周期远端 checkpoint 推送，租约死亡后未提交改动丢失 | 基线只有手工约定 `docs/executor-guides/wip-checkpoint-template.md` 与 prompt 约定；新增 F2P 夹具在未实现基线上 FAIL：`FAIL_TO_PASS: no checkpoint ref refs/heads/wip/lane-ckpt-red pushed to origin after dirty lane workspace sync; unpushed changes would be lost on lease death`（`go test ./cmd/acp-remote -run TestF2PCheckpointAutoPushSurvivesLeaseDeath -count=1 -v`，rc=1） | **已证实** |
| H2：迁移收获遗漏 `/tmp/lane-*/work` 等带隔离后缀目录，且 trace 只在 basename 匹配会漏掉父目录含 trace 的隔离目录 | 旧 discovery 脚本仅有 `/tmp/lane-* /work/lane-* /work/bridge-* /work/*-* /work/*`；`selectIsolationDirs` 原用 `path.Base` 匹配。新测试覆盖 `/tmp/lane-*/work` 与段级 trace 匹配 | **已证实并修复** |
| H3：恢复时只依赖控制面快照，缺失时无法从远端 checkpoint 取回 | 新实现：控制面快照缺失且源租约不可达时走 `restoreCheckpointOnRecovery`；控制面快照存在但 payload 丢失时 `restoreSnapshotRepo` 在 fingerprint 匹配后优先尝试 checkpoint ref | **已证实并修复** |
| H4：生产现网已部署/已接线本切面 | 本沙箱无生产部署证据；本分支未部署、未合并 `beta`/`main` | **UNKNOWN（不得写成 PASS）** |

## 2. 最小改动

- 新增 `cmd/acp-remote/session_checkpoint.go`
  - `BRIDGE_CHECKPOINT_PUSH_INTERVAL`：默认 `10m`；`0/off/false/disabled/none` 关闭；支持 Go duration 或纯秒数，非法回退默认。
  - 复用现有 lane 约定 ref `refs/heads/wip/<lane-id>`（身份顺序 `BRIDGE_LANE_ID` > `BRIDGE_LANE` > `CODEG_LANE_ID` > trace > sid，经 `sanitizeCheckpointRefPart`）。
  - push 内容严格复用 `classifySnapshotPath` 过滤后的 `diffPaths` + 安全未跟踪内容，`.env`/凭据/二进制/大文件/生成物不会进入 checkpoint commit；使用临时 `GIT_INDEX_FILE` + `commit-tree` + `--no-verify --porcelain` 推送；以 `Bridge-Base: <head>` trailer 记录基线；有旧远端 ref 时以旧 checkpoint 为 parent 做 fast-forward 链，不 force-push、不改写历史。
  - `->sessionSyncer.maybePushCheckpoint` 仅在 dirty 且间隔届满时推送；fails 只记日志不阻断快照；全失败时不推进节流时间。
  - `restoreCheckpointRefOnTarget` / `restoreCheckpointIsolation` / `restoreCheckpointOnRecovery`：仅当目标 HEAD 等于 `Bridge-Base` 且工作区干净才 `diff --binary ... | git apply`，绝不移动 HEAD/分支；不恢复 `.env`。
- 修改 `cmd/acp-remote/session_sync.go`：`sessionSyncer` 增加 checkpoint 节流状态；`gitSync` 在 dirty 快照落盘前调用 `maybePushCheckpoint`，周期从整轮完成后起算；`recordGitSnapshot` 通过 `carryCheckpointMetadata` 在内容未变时保留 checkpoint 定位信息。
- 修改 `cmd/acp-remote/session_git_snapshot.go`：`snapshotRepo`/`gitSnapshot` 记录 `CheckpointRef/CheckpointCommit/CheckpointAt/CheckpointFingerprint`；恢复时 fingerprint 与当前快照一致才优先用 checkpoint，防止节流窗口内旧内容覆盖新快照；兼容旧快照无 fingerprint。
- 修改 `cmd/acp-remote/migrate_preserve_source.go`：discovery 脚本增加 `/tmp/lane-*/work`、`/work/lane-*/work`，保留既有 `/work/*;` 片段；新增 `isolationPathHasTrace` 按路径段匹配并处理反斜杠。
- 修改 `cmd/acp-remote/migrate.go`：源租约不可达且无控制面快照时调用 `restoreCheckpointOnRecovery`，记录 `MIGRATE-PRESERVE-CHECKPOINT` 日志；有控制面快照仍走既有 `restoreGitSnapshotIsolation`（内部优先 checkpoint）。
- 测试：保留并修复 `session_checkpoint_autopush_f2p_test.go` 红夹具；新增 `session_checkpoint_test.go` 覆盖间隔配置、ref 清洗、fingerprint、disabled/节流/fast-forward 链、无控制面快照恢复、payload 丢失恢复、发现 `/tmp/lane-*/work` 与段级 trace。
- Shadow 登记出口：`docs/lifecycle-registry.md` 新增 `acp-checkpoint-autopush-shadow`（shadow，Found 2026-12-21，Expires 2026-12-28）；显式退出/清理路径：7 天后若被 SOP 采纳则收敛旧手工约定并保留 `BRIDGE_CHECKPOINT_PUSH_INTERVAL=0` kill switch，否则删除自动推支；`scripts/validate-lifecycle-registry.py` rc=0。

## 3. 验证（红→绿与回归）

### 3.1 红夹具与修复后

- 红夹具命令：`go test ./cmd/acp-remote -run TestF2PCheckpointAutoPushSurvivesLeaseDeath -count=1 -v`
  - 实现前：rc=1，`FAIL_TO_PASS: no checkpoint ref refs/heads/wip/lane-ckpt-red pushed to origin after dirty lane workspace sync; unpushed changes would be lost on lease death`
  - 实现后：rc=0，`--- PASS: TestF2PCheckpointAutoPushSurvivesLeaseDeath`；模拟租约删除后从 origin clone 并 fetch `refs/heads/wip/lane-ckpt-red`，确认 commit ≠ base、`.env` 不在树中、dirty 文件内容可取回、HEAD 未改动、`git apply` 可恢复。
- 新增定向测试：
  `go test ./cmd/acp-remote -run 'TestF2PCheckpoint|TestCheckpoint|TestRestoreSnapshotUsesCheckpoint|TestIsolationDiscoveryCoversTmpLaneWorkSuffix' -count=1 -v -timeout 180s`
  → `PASS`，`ok github.com/stickland1101/bridge/cmd/acp-remote 10.6s`，rc=0。
- 相关既有回归：
  `go test ./cmd/acp-remote -run 'TestSessionGitSnapshot|TestRestoreGitSnapshot|TestSmokeSessionGitSnapshot|TestIsolationDiscovery|TestLiveShapeClone|TestF2PRemoteGitSnapshotLandsInPeriod|TestF2PCheckpoint|TestCheckpoint|TestRestoreSnapshotUsesCheckpoint' -count=1 -timeout 240s`
  → `ok ... 27.681s`，rc=0。
- 全包回归（解除宿主注入 `BRIDGE_SESSION_TMP`）：
  `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -count=1 -timeout 300s`
  → `ok github.com/stickland1101/bridge/cmd/acp-remote 156.168s`，rc=0。
- 二进制构建与启动：`go build -o /tmp/lane-migcp-1948/acp-remote ./cmd/acp-remote` rc=0；`/tmp/lane-migcp-1948/acp-remote -h` rc=0（真实二进制启动）。
- 校验脚本：`python3 scripts/validate-lifecycle-registry.py` rc=0（`GREEN registry=docs/lifecycle-registry.md rows=84 ... shadow=10`）；`python3 scripts/validate-wip-checkpoint-template.py` rc=0（PASS）。

### 3.2 三态真实冒烟（模块：`cmd/acp-remote`；关键路径真实 git + 执行接口调用）

| 状态 | 精确命令 | 结果原文 / 原始 rc |
|---|---|---|
| 关闭态（`BRIDGE_CHECKPOINT_PUSH_INTERVAL=0`） | `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run '^TestF2PCheckpointPushDisabledAtZero$' -count=1 -v -timeout 120s` | `--- PASS: TestF2PCheckpointPushDisabledAtZero (1.03s)`；`PASS`；`ok github.com/stickland1101/bridge/cmd/acp-remote 1.055s`；`DISABLED_RC=0` |
| 开启态（dirty 快照自动推 `refs/heads/wip/<lane>` + 节流/fast-forward 链；含真实 HTTP executor 接口调用） | `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run '^(TestF2PCheckpointAutoPushSurvivesLeaseDeath|TestF2PCheckpointPushThrottledAndFastForwardChained)$' -count=1 -v -timeout 120s` | `--- PASS: TestF2PCheckpointAutoPushSurvivesLeaseDeath (0.38s)`；`--- PASS: TestF2PCheckpointPushThrottledAndFastForwardChained (1.45s)`；`PASS`；`ok ... 1.842s`；`ENABLED_RC=0` |
| 恢复态（删除原租约目录后从 checkpoint ref 取回；含控制面 payload 丢失回退） | `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run '^(TestF2PRestoreCheckpointWithoutControlPlaneSnapshot|TestRestoreSnapshotUsesCheckpointWhenPayloadLost)$' -count=1 -v -timeout 120s` | `--- PASS: TestF2PRestoreCheckpointWithoutControlPlaneSnapshot (0.81s)`；`--- PASS: TestRestoreSnapshotUsesCheckpointWhenPayloadLost (0.98s)`；`PASS`；`ok ... 1.804s`；`RECOVERY_RC=0` |

## 4. 全流程（资源、缺失处置、欠账）

- 触碰的资源：隔离 clone `/tmp/lane-migcp-1948/work`；远端分支 `fix/migration-checkpoint-autopush-20261221`；测试在 `t.TempDir()` 下创建临时 bare origin/工作区，未触碰共享 `/work/bridge`；未推 `beta`/`main`，未部署，未使用或复制任何凭据值。
- 若资源不存在/不可达：源租约不可达且无控制面快照时 `restoreCheckpointOnRecovery` 扫描显式目录，未找到可恢复 checkpoint 时保留 `unreachableIsoNote()` 警告并输出原因（不伪造成功）；checkpoint push 失败只记录 `SESSION-CHECKPOINT-ERR`，不阻断控制面快照，下一周期重试；目标 HEAD 不匹配或工作区不干净时拒绝 apply（`head_mismatch`/`dirty_target`），不移动 HEAD。
- 欠账入 PLAN（显式保留，不写成 PASS）：
  1. 生产部署/发布/接线：UNKNOWN；需后续正式集成到 `beta`/`main` 流程并做 canary 与 backpressure 验证，本分支仅交付代码与测试。
  2. Shadow 观察窗口：`docs/lifecycle-registry.md` 已登记 2026-12-28 复核出口；到期前确认是否收敛旧手工 WIP 约定或删除自动推支。
  3. 异构环境测试隔离：宿主若预置 `BRIDGE_SESSION_TMP` 会影响既有 `TestEnvPairsForSessionTmpFallback`；本次未改该测试，全包验证通过 `env -u BRIDGE_SESSION_TMP` 复现绿；建议后续测试显式清理该环境变量。
  4. 生产运行态观测（`SESSION-CHECKPOINT-PUSH/SKIP/ERR` 与远端 `wip/<lane>` 比率、push 延迟）尚无线上数据，UNKNOWN。

## 5. 新问题（New issues）

- **新增运行时问题：无已证实的新缺陷**；定向、全包与三态冒烟均通过。
- **发现的环境耦合（非本次引入）**：宿主环境预置 `BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp` 时，既有 `TestEnvPairsForSessionTmpFallback` 会失败（期望回退 envPairs，实际带上 `BRIDGE_SESSION_TMP`）；`env -u BRIDGE_SESSION_TMP` 后通过。已在第 4 节欠账登记，未改测试语义。
- **既有 AutoPush 未混用**：`bridge` 原有 `AutoPush` 是远端目录缺失时的一次性同步，与本次周期 checkpoint 推支不同；本实现复用现有 session git snapshot/隔离目录执行通道，未复制一套采集逻辑。
- **部署/线上状态仍为 UNKNOWN**：主机名为 12 位十六进制，未单独据此断言沙箱；已用 broker remote 改写与 clone 成功作为 Gate0 正面证据。共享 `/work/bridge` 未修改，未匿名直连 `github.com`。
