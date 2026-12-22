# 独立审计 7746：池塌迁移终局 P0（最终）

- marker: `AUDIT-MIGRATION-TERMINAL-7746-DONE`
- 结论: **B-**（三个点名问题均真解且红→绿；但 `suspendCap` 仍有残余压塌口，且与 beta `176a35c` 试合 5 文件冲突。必须 rebase 后采用 beta 的附加挂起窗口语义再合，不得按当前形态直接合入。）
- audit branch: `fix/audit-migration-terminal-7746-20261222`
- audited: `fix/migration-exhausted-terminal-20261222@1be08e26`（`1be08e26d9d491559488e74425452c61e522c5d4`）
- baseline: `2fc3e39c`（origin/main；与 origin/beta 的 merge-base）
- beta trial-merge: `176a35c2`（origin/beta）
- auditor: subq（DS 作者，独立复核）
- date: 2026-12-22

## Gate0

- hostname `d1785448cde5`（12 位 hex 仅记录，不单独证明沙箱；不是控制面 `hcss-ecs-47d5`）。
- `/work` 存在，`/work/bridge` 为 git 仓；origin 经 `url.*.insteadOf`（github/cnb → `code.stickland.top` broker）访问，未匿名直连 github.com。
- `df -h /work`：overlay 108G，可用 106G。
- 未读取、记录或复制任何凭据值。

## 分支事实

- HEAD `1be08e26`；相对 baseline 11 个提交，31 文件，`+2516/-134`。
- 与 `origin/main`（2fc3e39c）及 `origin/beta`（176a35c2）的 merge-base 均为 `2fc3e39c`。
- diff 覆盖 `cmd/acp-remote/`（migrate、noalt_suspend、migration_classification、migration_alert、session_checkpoint、session_git_snapshot、cred_repo_probe 等）、`internal/sched/colab_pool.go`、`docs/lifecycle-registry.md`、reports 与 acceptance 脚本。

## 验收：先红后绿（真复现）

- 基线红：`/work/audit-7746-base`（2fc3e39c + 分支 acceptance 脚本）`scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh` → F2P-1/2/3 fail、PROBE-1/2 pass，`BASE_ACCEPT_RC=0`（脚本按“预期红”返回 0）。
- 修复绿：`/work/audit-7746`（1be08e26）`acceptance.sh --expect-pass` → 全 5 项 pass，`FIX_ACCEPT_RC=0`。
- 追加单元级红证：把红测提交 `81cc5b60` 的 `migrate_exhausted_terminal3_test.go` 临时放进 baseline 跑
  `go test ./cmd/acp-remote -run '^TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled$' -count=1`
  → FAIL（`BASE_RED_TEST_RC=1`），失败原文含
  `migration_exhausted_recoverable ... SESSION-END error_code=migration_exhausted_recoverable exit=1`
  与终局帧 `{"error":{"code":-32000,...,"recoverable":true,"stop_reason":"migration_exhausted_recoverable"}}`；
  同一测试在修复支 PASS（2.69s）。
- F2P-1 的真实形状：`SUSPEND_TTL` 缺省 + `MIGRATE_BUDGET=10m` 时，基线把挂起上限压成 10m，`suspendDeadline == attemptDeadline`，挂起放宽恒假。

## 整树门与全包 test（真跑）

- `go build ./...` → RC=0。
- `go vet ./...` → RC=0。
- `go test ./cmd/acp-remote -count=1` → `ok github.com/stickland1101/bridge/cmd/acp-remote 123.402s`，`PKG_TEST_RC=0`。
- 定向复跑（7 项）：
  `TestMigrationTerminalCooldownBacksOffAndResumes`、`TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled`、
  `TestFIExhaustionRedrivesOncePendingPrompt`、`TestMigrationNoAltWaitsForReplacementAndResumes`、
  `TestNoAltSuspendEnvMappingAndCapRegistry`、`TestMigrationSameCauseCountsAndAlertsAtThreshold`、
  `TestClassifyMigrationFailureSingleSource` → 全 PASS，`TARGETED_RC=0`。

## 二进制冷启冒烟 + 逃生开关（真跑）

- 构建 `/tmp/acp-remote-smoke-audit-7746`；
  `SMOKE_ACP_BIN=/tmp/acp-remote-smoke-audit-7746 BRIDGE_COLDSTART=on go test ./cmd/acp-remote -run TestSmokeRealBinarySpawnBudgetF1`
  → `SMOKE-BINARY-F1-OK ... exit=0`；
  `TestSmokeSessionGitSessionSnapshotAndRestore` → PASS（1.14s；credential 跳过、控制面快照恢复 dirty 态）。
- 逃生开关：
  `BRIDGE_SESSION_NOALT_SUSPEND=off go test ./cmd/acp-remote -run '^(TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationConfigEnv)$' -count=1`
  → 全 PASS，`ESCAPE_RC=0`。`cooldown_terminal_resume_test.go`、`migrate_fi_20261206_retry_test.go`、
  `migrate_noalt_recovery_test.go` 也显式设置 `off` 并断言结构化 blocked（非 `auth_required`、非 `recoverable:true`）。
- 注：`/tmp` 产物在会话租约迁移后已丢失，上列为迁移前实测记录；代码未变，未重跑。

## 深核结论

### F1. FI recoverable 分类：真解

- `migration_classification.go:26 classifyMigrationFailure(reason, code)` 成为单一真相源；
  `reasonRetryable`、`loadFailureRetryable`、`credRepoProbeFailure.transient()` 全部复用，探针类
  `transient/missing/denied/invalid` 与永久 needle 统一判定。
- `migrate.go:1555`：`recoverable := transient && nowDone.Before(deadline)`；只有非 recoverable 才
  `noteMigrationBlocked`。耗尽挂起期间 deadline 已放宽到挂起窗口，租约恢复后可续跑。
- 证据：`TestClassifyMigrationFailureSingleSource`、`TestFIExhaustionRedrivesOncePendingPrompt` PASS；
  baseline 红测确实回终局 `migration_exhausted_recoverable`。
- 语义注意（非缺陷）：未知原因默认 transient，是有意的 P0 契约；永久判定依赖已知 needle/类，
  新永久错误若不在表内会先挂起而非终局。UNKNOWN 未被当作 PASS。

### F2. noalt-wait `suspendActive`：真解

- `MIGRATE-NOALT-WAIT` 的 `suspend=%v` 改为真实 `suspendActive`，不再硬编码 true；
  逃生开关关闭时 `suspendActive` 保持 false，日志如实反映。
- 证据：逃生开关下相关测试全 PASS（见上）。**测试缺口**：没有单元测试直接断言
  `suspend=false` 这条日志（现有测试只断言挂起路径的 `suspend=true`），该分支目前是代码审读 +
  逃生实测的组合证据，不是日志断言。

### F3. checkpoint `dirty_target` 误报：真解

- `restoreCheckpointRefOnTarget` 的脏检查为
  `git status --porcelain -- . ':(exclude).bridge-preserve' ':(exclude).bridge-workspace-manifest.json'`。
- 独立 shell 探针（临时 git 仓）：仅 bridge 元数据时输出为空；加入真实 tracked 修改与未跟踪文件后
  仍能列出；根级 `.bridge-preserve` 被排除（嵌套 repo 的同类目录不被排除，但 bridge 元数据写在
  repo 根）。
- 扩展后的端到端测试（控制面快照丢失、仅剩 checkpoint 定位信息、目标为 clean clone + 元数据）
  PASS，`restored=1`，tracked/untracked 内容均正确恢复，`.env` 未恢复。
- **测试缺口**：没有单测覆盖“目标真有脏改动 → 仍拒绝（exit 12）”，目前靠上述 pathspec 探针证明
  排除范围没有过宽。

### N1. 新问题（P1）：`suspendCap` 仍会被压塌到 attempt total

- `noalt_suspend.go:57` 仍把 `BRIDGE_DISPATCH_WAIT`（正值）映射为挂起 TTL；
  `migrate.go:193-196` 在 `suspendCap < total` 时把它 clamp 成 `total`。
- 在 1be08e26 上实测（临时探针，已删除）：

  ```
  short-ttl:     total=10m0s suspendCap=10m0s collapsed=true   # SUSPEND_TTL=5m, BUDGET=10m
  dispatch-wait: total=10m0s suspendCap=10m0s collapsed=true   # DISPATCH_WAIT=10m, BUDGET=10m
  ```

  `suspendDeadline == attemptDeadline` 时挂起放宽是 no-op，正是本 P0 要消灭的终局形状。
- beta 已修复（37578574/c4d7ab95）：`noAltSuspendTTL` 只认 `SUSPEND_TTL`，且配置值 `<= total` 时
  `suspendCap = total + suspendCap`（附加窗口），不是 clamp。
- 影响：显式短 TTL 或 `DISPATCH_WAIT == BUDGET` 时，挂起路径静默失效；F2P-1 只覆盖了默认 2h，
  没有覆盖这两个入口。

### N2. 新问题（P2）：checkpoint 路径截断未进入 fingerprint

- `session_git_snapshot.go:497` 把 `checkpointPaths` 截到 `maxCheckpointPaths=1200`；
  `session_checkpoint.go:214` 的 fingerprint 只哈希 head/stat/trunc/diff/untracked contents，
  不含 `checkpointPaths` 数量或截断标记。
- 后果：安全改动 >1200 个路径时，checkpoint 分支只含前 1200 个；恢复端 fingerprint 仍匹配，
  会“成功”返回而不走 preserve 兜底 → 控制面快照丢失时静默部分恢复。路径数虽罕见，但属于静默数据丢失面。
- 建议：截断时不要写 checkpoint 元数据（或把截断标记纳入 fingerprint，使恢复端拒绝）；
  更彻底的是用 `git add --pathspec-from-file=-`（NUL 分隔）分批写入，取消 1200 上限。

### N3. 新问题（P3）：同一 lane 的多 repo 共用一个 checkpoint ref

- `session_checkpoint.go:229 maybePushCheckpoint` 对 `snap.Repos` 逐 repo 推送同一个
  `refs/heads/wip/<lane>`（`:250`）。后推的 repo 覆盖前一个 ref；恢复时前一个 repo 会
  `base_mismatch`。`restoreSnapshotRepo` 随后仍会走 preserve 兜底，因此不是数据丢失，
  但 checkpoint 续跑在多 repo 工作区实际只对最后一个 repo 生效。
- 建议：ref 加 repo 身份后缀（如路径哈希），或按 repo path 分别存 checkpoint 元数据；补多 repo 测试。

### 其他核对

- 告警：按 `(code, backend/subject)` 同因计数；`<BRIDGE_STATE_DIR>/migration-alerts.json`
  flock + 0600 原子写；默认 15m/阈值 3；0/off 可禁用；窗口过期重置。测试 PASS。
- 池轮转：`LastSelected` 与 inflight 预留同文件同 flock，300s 窗口内 0.9 惩罚，双写登记；
  与预留非原子（已在 registry 标注）。年龄偏好移除是对既有策略的有意变更，旧单测同步更新，
  F2P-2 覆盖“新鲜空闲租约不被稳定偏好饿死”；shadow 已登记，churn 风险由观察期兜底。
- `BRIDGE_SUSPEND_MAX_SESSIONS` 默认 0=不限是 baseline 既有值，本支只修注释，不是行为变更。

## shadow / 双写登记

- `python3 scripts/validate-lifecycle-registry.py` → RC=0，原文：
  `GREEN registry=docs/lifecycle-registry.md rows=91 cap=40 dead-code=7 dual-write=10 kill-switch=13 shadow=13 workaround=8`
- 本支新增两条 shadow：`acp-checkpoint-autopush-shadow`、`colab-pool-last-selected-rotation`，
  均含出口/观察期；checkpoint push 的 kill switch 为 `BRIDGE_CHECKPOINT_PUSH_INTERVAL=0`。

## 与 beta `176a35c` 试合冲突预判（只核 7746 一支，不跑全载荷）

- `git merge-tree --write-tree 1be08e26 176a35c2` → RC=1，结果树 `195594dbe4fe0591daa8e13eabcfa3067c552195`
  （迁移后重新执行，树哈希与冲突集完全一致）。
- 冲突 5 文件：`cmd/acp-remote/migrate.go`（3 处）、`cmd/acp-remote/noalt_suspend.go`（3 处）、
  `cmd/acp-remote/migrate_noalt_suspend_test.go`（1 处）、
  `cmd/acp-remote/migrate_exhausted_terminal3_test.go`（add/add）、`docs/lifecycle-registry.md`（3 处）。
- 不是纯文本冲突：beta 已带 7746 早期提交的变体（`e8e749d0 e7cca154 f27998cf 61faa814 f40f5232`）
  加 colaba 残余修复（`37578574 c4d7ab95`）。关键语义分歧：
  - `noalt_suspend.go`：7746 保留 `DISPATCH_WAIT` 映射；beta 只认 `SUSPEND_TTL`。
  - `migrate.go`：7746 clamp 到 `total`；beta 用 `total + suspendCap` 的附加窗口。
  - `enterSuspend` 的分类 guard 与同因告警只存在于 7746。
- 未对合并树跑测试（任务要求：7760 试合在飞，不重复全载荷），合并后行为记为 **UNKNOWN**。
- 建议：rebase 7746 到 beta（或等 7760 试合落定后 merge），冲突处保留 beta 的 TTL/附加窗口语义，
  叠加 7746 的分类、告警、checkpoint；registry 取并集。

## 全流程节

- 触碰的资源：
  - broker 上的 `bridge` refs（只 fetch：审计支、被审支、beta），未匿名直连 github.com。
  - `/work/bridge`（主仓，只读 + fetch，未改工作树）。
  - `/work/audit-7746`（审计 worktree，只推本审计支）。
  - `/work/audit-7746-base`（baseline worktree，用于先红验收）。
  - `/tmp` 下的冒烟二进制、merge-tree 输出、临时探针（会话租约迁移后 `/tmp` 已清空）。
  - 本审计支 `fix/audit-migration-terminal-7746-20261222`（推送报告）。
- 不存在/丢失时怎么办：
  - `/work` 或目标仓缺失：先查 `insteadOf`，用 broker 隔离 clone 重建；仍不通则 `lane_notify blocked`
    并零写停，不自建替代仓。
  - 分支对象缺失：只从 origin 正常 fetch 对应 ref，禁止 `--unshallow/--find-object` 或全仓 blob 比对；
    ref 不存在则如实 blocked。
  - 恢复 bundle：本次租约迁移把两个 worktree 目录替换成 `.bridge-preserve/28ce643c`（空 patch；
    base 侧只有可再生的 acceptance 未跟踪文件）。审计支已先推 origin，最终报告据此恢复；
    旧 bundle 保留在 `/work/audit-7746-preserve-28ce643c` 与 `/work/audit-7746-base/.bridge-preserve/28ce643c`，
    未删除、未当作已完成工作。
- 欠账（入 PLAN）：
  1. N1：rebase 后采用 beta 的 `total + suspendCap`，删除 `DISPATCH_WAIT` 映射，补短 TTL / DISPATCH_WAIT 的 F2P。
  2. N2：checkpoint 截断纳入 fingerprint 或改分批 pathspec，补 >1200 路径测试。
  3. N3：多 repo checkpoint ref 分离，补多 repo 恢复测试。
  4. 测试缺口：`dirty_target` 真脏拒绝、`suspend=false` 日志断言。
  5. 合并树的全量验收待 7760 试合落定后再跑（本轮按任务书不重复）。

## 确切修复路径

1. `git rebase origin/beta`（或等 7760 试合落定后 merge beta），不要按当前形态直接合入。
2. `noalt_suspend.go`/`migrate.go` 冲突取 beta 语义：`noAltSuspendTTL` 只认 `BRIDGE_SESSION_SUSPEND_TTL`
   （默认 2h，0=不限），`suspendCap = total + suspendCap`（当配置值 <= total），确保 `suspendDeadline > attemptDeadline`。
3. 保留 7746 独有改动：统一 `classifyMigrationFailure`、`enterSuspend` 的 transient guard、
   `recoverable := transient && nowDone.Before(deadline)`、同因告警、checkpoint autopush。
4. 更新 `migrate_noalt_suspend_test.go` 冲突断言为 beta 语义，并新增“短 TTL 不压塌”“DISPATCH_WAIT 不影响挂起”回归。
5. 另开小修：checkpoint 截断标记/分批路径、多 repo ref 分离、`dirty_target` 真脏拒绝测试、`suspend=false` 断言。
6. rebase 后重跑：acceptance（红→绿）、`go build ./...`、`go vet ./...`、`go test ./cmd/acp-remote -count=1`、
   二进制冷启冒烟、逃生开关，再申请合入。

## 复现命令（关键）

```sh
# 分支与基线
git -C /work/bridge rev-parse 1be08e26 2fc3e39c 176a35c2
git -C /work/bridge merge-base 1be08e26 176a35c2

# 先红后绿（baseline worktree 需带分支 acceptance 脚本）
/work/audit-7746-base/scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh
/work/audit-7746/scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass

# 整树门
go build ./... && go vet ./...
go test ./cmd/acp-remote -count=1

# 逃生开关
BRIDGE_SESSION_NOALT_SUSPEND=off go test ./cmd/acp-remote -run '^(TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationConfigEnv)$' -count=1

# shadow/双写登记
python3 scripts/validate-lifecycle-registry.py

# beta 试合冲突预判（不落工作树、不跑测试）
git merge-tree --write-tree 1be08e26 176a35c2
```

## 限制与未核

- 未部署、未合 beta/main、未改被审支；只推本审计支。
- 合并树未跑测试（任务书明示不重复全载荷）→ 合并后行为 UNKNOWN。
- 生产环境是否显式设置 `BRIDGE_DISPATCH_WAIT` 未核；N1 的触发条件取决于该 env。
- 二进制冒烟与 `/tmp` 探针产物在租约迁移后丢失，结果为迁移前实测记录；代码未变。
