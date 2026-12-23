# Retention apply production lane (2026-12-23)

- Lane/branch: `fix/retention-apply-prod-20261223`
- Marker: `RETENTION-APPLY-PROD-DONE`
- Repo: `bridge`; base `origin/main @ 3bd5903` (`origin/beta @ 65f01cae`)
- Isolation dir: `/work/bridge-retention-20261223-60046a67`
- Session tmp: `/tmp/retention-60046a67`
- Executor host: `7dece4dca8f9` (not control plane `hcss-ecs-47d5`)

## 0. Gate0

- `/work/bridge` is a git repo; remote is the broker URL and
  `git config --get-regexp insteadOf` rewrites `https://github.com/` and
  `git@github.com:` to the broker; credential helper `!cred-git-helper`;
  no anonymous github.com access and no credential value logged.
- `df -BG /work`: overlay 108G total, 106G avail (3% used) >= 20G.
- Isolated clone was created and used; shared `/work/bridge` was never
  modified. `origin/main=3bd5903`, `origin/beta=65f01cae`; both `614f6f4e`
  and `92d1dcaf` are `origin/main` ancestors.
- Control-plane evidence reviewed from fetched lane reports:
  `origin/fix/retention-apply-confirm-20261222 @ e1571fce` (report
  `reports/retention-apply-confirm-20261222.md`) and
  `origin/fix/disk-retention-prod-verify-20261222 @ 990f320a`.
- Executor limits confirmed again this lane: MCP `workspace_control_bash`
  is blocked by lane toolset (relay default block list) and native bash is
  the lease host; production control-plane `~/.local/state/bridge`,
  `/etc/cron.d`, systemd state and Docker are not visible here. Per the
  confirm report: production unified retention is **not active** (no
  heartbeat/shadow/state/log), no prior dry-run evidence exists, and
  `/etc/cron.d`/systemd/df values are UNKNOWN from that lane. None of these
  UNKNOWNs are treated as PASS.

## 1. 变更摘要（本 lane 真实缺口）

1. **session-git 增长源：每会话历史字节预算**
   - 根因：`cmd/acp-remote/session_git_snapshot.go` 的
     `pruneSnapshotHistory(dir, keep=8)` 只按份数裁剪；单份快照未跟踪内容
     上限 32MiB，单会话最多可长期占 ~256MiB；生产控制面只读观测已有 15MB
     级大快照。
   - Go 侧：新增 `pruneSnapshotHistoryBudget(dir, keep, maxBytes)`，按时间
     从新到旧连续保留最多 `keep` 份且合计不超过字节预算；默认
     `gitSnapshotHistoryMaxBytes=64MiB`（与 policy 对齐），环境变量
     `BRIDGE_SESSION_GIT_HISTORY_MAX_BYTES` 可调（0 关闭字节上限）；最新
     一份即使单份超预算也永不删除；`keep<=0` 保持原语义不裁剪。
   - Policy/工具侧：`deploy/disk-retention-policy.json` 的
     `session_git` 增加 `history_max_bytes: 67108864`；
     `deploy/disk-retention.py` 的 `_plan_session_git` 按同一从新到旧连续
     保留规则计算 protected 集合（最多 `keep_per_session` 且不超字节预算，
     最新一份始终保护），超出的已结算/已合入快照可回收；summary
     `retention.session_git.history_max_bytes` 体现生效值。
   - 文档：`docs/disk-retention.md` 的 session-git 策略/增长源/估算说明同步。

2. **生产 apply/enable wrapper：`deploy/retention-apply-prod.py`**
   - 默认 dry-run；`--apply` 必须带 policy `apply_gate.ack`
     （`--apply-ack` 或 `BRIDGE_DISK_RETENTION_APPLY_ACK`）。缺 ack、错
     ack、policy 缺失/无效、或 `--apply` 与 `--image-inventory` 同用均
     rc=2 且在锁/state/heartbeat/evidence/树写入之前拒绝（零写入）。
   - 逃生：`BRIDGE_RETENTION_APPLY_DISABLED=1`（以及 policy escape env /
     `BRIDGE_DISK_RETENTION_DISABLED`）全停：rc=0，不建锁/state/
     heartbeat/evidence，不启动 disk/image 子进程，不调用 docker。
   - 证据：每次运行记录 `df` 前后可用字节与差值和各步 rc/子命令 summary
     到原子写入的 0600 JSON（`--evidence FILE`）；`delta_free_bytes` 如实
     记录，可为负（并发宿主 I/O），不伪造。
   - 真删链：子进程真调 `deploy/disk-retention.py`（转录轮转+过期归档
     删除+备份/ session-git 回收）与 `deploy/image-retention.py`（live
     docker 优先 + 最新 2 回滚，旧镜像真 `docker image rm`）；显式
     `--skip-images` 可跳过镜像段；`BRIDGE_IMAGE_RETENTION_DISABLED=1`
     只停镜像删除，不影响磁盘保留。
   - enable 包：`--install-schedule` 调 `deploy/disk-retention-cron/install.sh
     --enable`（默认安装 dry-run 预览行；只有 wrapper `--apply` 才渲染带
     ack+heartbeat 的活跃 apply 行）；`--converge` 可调
     `deploy/retention-converge.sh` 退役旧双写手。
   - Makefile 增加 `test-retention-apply-prod`；`docs/disk-retention.md`
     增补包装器说明。

3. **先失败夹具**
   - `cmd/acp-remote/session_git_snapshot_test.go`：新增
     `TestPruneSnapshotHistoryByteBudget`；实现前 `go test` 明确
     build failed `undefined: pruneSnapshotHistoryBudget`。
   - `deploy/test_retention_apply_prod.py`：实现前 7 个 fixture 全部 FAIL
     （byte budget 无候选；wrapper 不存在导致 gate/escape/密度/真删/
     enable/refuse 全失败）。实现后补入 missing-policy fail-closed 用例，
     最终 8/8 OK。

## 2. 验收测试（逐文件，rc 原文脱敏）

在隔离 clone、修改后重跑：

| 命令 | 结果原文 | rc |
|---|---|---|
| `python3 deploy/test_retention_apply_prod.py` | `Ran 8 tests in 11.843s OK` | 0 |
| `python3 deploy/test_disk_retention.py` | `Ran 19 tests in 15.906s OK` | 0 |
| `python3 deploy/test_disk_retention_cron_install.py` | `Ran 12 tests in 3.559s OK` | 0 |
| `python3 deploy/test_disk_retention_wiring.py` | `Ran 4 tests in 2.159s OK` | 0 |
| `python3 deploy/test_disk_retention_apply_gate.py` | `Ran 5 tests in 0.371s OK` | 0 |
| `python3 deploy/test_image_retention.py` | `Ran 5 tests in 0.327s OK` | 0 |
| `python3 deploy/test_transcript_retention.py` | `Ran 16 tests in 0.048s OK` | 0 |
| `python3 deploy/test_session_backups_retention.py` | `Ran 12 tests in 0.287s OK` | 0 |
| `python3 deploy/test_session_archive_retention.py` | `Ran 5 tests in 0.047s OK` | 0 |
| `python3 deploy/test_disk_watermark_governor.py` | `Ran 10 tests in 0.186s OK` | 0 |
| `python3 deploy/test_provider_status_retention.py` | `Ran 15 tests in 0.078s OK` | 0 |
| `python3 deploy/test_tmp_build_artifact_retention.py` | `Ran 3 tests in 0.016s OK` | 0 |

整树构建与 vet：

- `go build ./...` -> rc=0
- `go vet ./...` -> rc=0

## 3. 冒烟节（真启动/真调 CLI，脱敏 rc 原文）

所有冒烟仅在 `/tmp/retention-60046a67/smoke` 夹具中执行，未触碰生产。
夹具含：一个已结算旧转录（应归档+校验后删原）、一个在飞转录（保留）、
一个已过保留期且索引/gzip 可验证的 `.jsonl.gz`（critical 应删）、5 个备份
目录（保最新 3）、10 个 merged session-git 快照（保最新 8）、fake docker
（live + 2 回滚 + 1 旧 bridge 镜像 + 1 非 bridge 镜像）。测试环境
`$HOME=/tmp`，因此告警/状态落在会话临时目录而非生产。

### 3.1 wrapper dry-run / 门禁 / 逃生 / apply 真删

命令（共同参数 `--config deploy/disk-retention-policy.json --root
/tmp/retention-60046a67/smoke/work/tree --index
.../archive-index.jsonl --lock .../disk-retention.lock --state
.../disk-retention-state.json --heartbeat .../disk-retention-heartbeat.json
--lane-inbox-root .../lane-inbox --df-path /tmp/retention-60046a67/smoke
--disk-free-gib 8.0 --now 1797964340.0139632`，PATH 前置 fake docker）：

- dry-run：`python3 deploy/retention-apply-prod.py ... --evidence
  /tmp/retention-60046a67/smoke/evidence-dry.json` -> **rc=0**；子 summary
  `mode=dry-run tier=critical reclaimed_bytes=11866`；images summary
  `mode=dry-run candidates=1 deleted=0`；evidence 0600。
- 缺 ack apply：`... --apply --evidence .../evidence-blocked.json` ->
  **rc=2**；输出 `{"apply_gate":"blocked","reason":"missing-ack",...}` 与
  wrapper summary `halted=true,writes=0,reclaimed_bytes=0`；未生成 evidence。
- 错 ack apply：`... --apply --apply-ack wrong-ack ...` -> **rc=2**；输出
  `ack-mismatch` 零写入；evidence 未生成。
- 逃生：`BRIDGE_RETENTION_APPLY_DISABLED=1 ... --apply --apply-ack
  keeper-reviewed-dryrun --evidence .../evidence-escape.json` -> **rc=0**；
  输出 `event=escape,escape=on` + summary `halted=true,writes=0`；evidence
  未生成（单测还断言 lock/state/heartbeat/idx/树摘要均未变且未调用 fake
  docker）。
- apply：`... --apply --apply-ack keeper-reviewed-dryrun --evidence
  .../evidence-apply.json` -> **rc=0**；disk summary
  `mode=apply apply_gate=passed reclaimed_bytes=11866`；images summary
  `mode=apply candidates=1 deleted=1`；fake docker 删除记录仅
  `sha256:old1`；`df` 证据 before/after 均为整数（本次 before
  `112223113216`、after `112202416128`、delta `-20697088`，因并发系统 I/O
  为负，如实记录）；steps 均 `rc=0`；heartbeat 已写；evidence 0600。
  树复验：在飞转录保留；旧转录已变 `.jsonl.gz` 且内容一致；过期
  `.jsonl.gz` 已删；备份仅剩最新 3 个目录；session-git 仅剩最新 8 份
  （`snapshot-...002` 至 `...009`）。
- 幂等第二轮（单测）：`reclaimed_bytes=0`、`deleted=0`、fake docker 无新增删除。

### 3.2 image-retention 冒烟

- `python3 deploy/image-retention.py --inventory .../inventory.json` ->
  **rc=0**；summary
  `mode=dry-run ... candidates=0 deleted=0 ... inventory=.../inventory.json`。
- `python3 deploy/image-retention.py --inventory .../inventory.json --apply`
  -> **rc=2**；stderr 原文：
  `error: --apply is refused with --inventory; inventory mode is audit-only
  (use live docker mode to apply)`。

### 3.3 enable 包冒烟（install.sh 真跑）

- apply 安装：
  `bash deploy/disk-retention-cron/install.sh --enable --apply --apply-ack
  keeper-reviewed-dryrun --cron-file .../cron-apply --log
  .../disk-retention.log --policy deploy/disk-retention-policy.json
  --no-smoke` -> **rc=0**；输出含
  `已安装（幂等覆盖，不会重复）：.../cron-apply（模式 apply）`，活跃行含
  `--apply --apply-ack keeper-reviewed-dryrun --heartbeat`（且只有一条活跃
  调度行）。
- apply 校验+新鲜心跳+smoke：
  `bash deploy/disk-retention-cron/install.sh --check --apply --apply-ack
  keeper-reviewed-dryrun --cron-file .../cron-apply --log
  .../disk-retention.log --policy deploy/disk-retention-policy.json
  --heartbeat .../disk-retention-heartbeat.json --require-fresh` -> **rc=0**；
  原文含 `installed: .../cron-apply（apply 模式；ack 已核对）`、
  `heartbeat fresh: ... age=6s`、
  `dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)`。
- 默认 dry-run 安装/校验：`install.sh --enable --cron-file .../cron-dry
  --log .../disk-retention.log --policy ... --no-smoke` -> **rc=0**；
  `--check` 同目标 -> **rc=0**；活跃行无 `--apply`（含 `--shadow-records`）。
- 旧双写手收敛脚本演练：
  `SUDO=true RETENTION_CRON_DIR=.../cron-dir bash deploy/retention-converge.sh`
  -> **rc=0**，输出
  `legacy retention schedules retired; deploy/disk-retention.py is the sole destructive writer`。
  说明：`SUDO=true` 为无宿主改动的语法/路径冒烟，不代表生产已执行收敛；
  生产收敛仍需控制面/部署脚本执行。

### 3.4 Go 真冒烟

- `go test ./cmd/acp-remote -run 'Snapshot|PruneSnapshotHistory' -count=1`
  -> **rc=0**，输出 `ok github.com/stickland1101/bridge/cmd/acp-remote 14.827s`
  （包含 `TestSmokeSessionGitSnapshotAndRestore` 真快照写出/恢复与
  `TestPruneSnapshotHistoryByteBudget`）。

## 4. 新问题节

1. **生产 unified retention 仍未启用（需控制面 keeper 执行）**：
   现象/证据：confirm 报告 `origin/fix/retention-apply-confirm-20261222`
   只读核查 `~/.local/state/bridge` 无 heartbeat/shadow/state/disk-*，无
   dry-run 证据；本 lane 执行器仍无法访问控制面 bash/docker/systemd/
   `/etc/cron.d`，无法代替控制面启用或真实 apply。影响：生产当前仍无
   统一保留 writer 的运行/新鲜度证据，不能宣称生产已 apply。建议
   executor/keeper：在控制面钉住干净已审阅 checkout 后执行本 lane 的
   `retention-apply-prod.py --converge --install-schedule --apply
   --apply-ack keeper-reviewed-dryrun --evidence ...`（或等价
   `install.sh --enable --apply --apply-ack ...`），随后执行
   `install.sh --check --apply --apply-ack ... --require-fresh` 并复核
   evidence/heartbeat。
2. **控制面 checkout 状态未钉住**：confirm 报告记录控制面
   `/work/bridge` 当时在 `fix/merge-bridge-batch-20261222-1648` 且有未提交
   改动，映射是否等同 cron 使用的 `/home/collin/bridge` 为 UNKNOWN。
   影响：直接安装 apply 调度可能跑在非目标提交/脏 checkout 上。建议启用
   前由 keeper 核对分支/干净状态并钉住。
3. **生产默认持久化 root 缺失与首轮裁量 UNKNOWN**（沿用 confirm 报告，
   本 lane 执行器不可观测）：`~/.pi/agent/sessions` 与
   `~/.local/share` 不存在、transcripts/backups 默认 root 缺失风险、
   `bridge.db` 备份合计 `1099554816` B > 1GiB（首轮 apply 预计裁掉一个）、
   控制面 df/session-git/lane-inbox 字节数、当前 crontab/systemd 状态均
   UNKNOWN。影响：不能把缺失 root 当 0 字节 PASS；首轮 apply 前需按
   confirm 报告先 dry-run 审阅 shadow/告警并由 keeper 接受缺根语义。
4. **本执行器测试告警写到 `$HOME=/tmp`**：本会话 HOME 为 `/tmp`，测试会
   在 `/tmp/.local/state/bridge/lane-inbox/disk-watermark-alerts/` 产生
   隔离的 blocked/done JSON（host `7dece4dca8f9`, trace `60046a67`），
   这些不是生产数据；后续清理/报告时勿混入生产证据。

## 5. 结算

- 分支：本 lane 只推 `fix/retention-apply-prod-20261223`；未推 main/beta，
  未删任何分支。
- 生产变更：本执行器零生产变更（仅 `/tmp` 夹具与隔离 clone）；生产
  enable/apply 未执行，待控制面 keeper 按上节落地。
- 合规：已按先失败夹具、逐文件测试、整树 build+vet、真 CLI 冒烟与 df
  前后证据完成交付；当前状态为**已结算待合**。

RETENTION-APPLY-PROD-DONE
