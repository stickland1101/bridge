# session-backups retention 限份数补齐（20261218）

- lane_id: `lane-session-backups-retention-20261218`
- 分支: `fix/session-backups-retention-20261218`
- marker: `SESSION-BACKUPS-RETENTION-DONE`
- 隔离 clone: `/tmp/lane-session-backups-retention-20261218/repo`
- 基线: `origin/beta` @ `b0a70491d83cb8017b6041ba2f5c72719a4ae202`
- 约束：仅推本分支、不合/不直推 `main`、不 force、不部署/不改生产配置

## Gate0（修正版实核）

- hostname `fa2a629923d6`（不是 `hcss-ecs-47d5`，不触发 BLOCKED）
- `/work/bridge` 只有 `.pi`、无 `.git`，按修正版 Gate0 视为现网预期，未因此早退
- `df -h /work /tmp`：overlay 108G 总 / 107G 可用（>=20G）
- `git config --global --get-regexp insteadOf` 已有 broker rewrite：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
- 隔离 `git clone https://github.com/stickland1101/bridge.git` 成功走 broker；
  `git ls-remote origin beta` 读到 `b0a70491... refs/heads/beta`，Gate0 PASS，
  已 `lane_notify start`。

## 既有 governor 核查与缺口

- `fix/session-backups-retention-20261217` @ `19eb31c` **不在** `origin/beta`
  （`git merge-base --is-ancestor 19eb31c origin/beta` 返回非 0）；远端同名旧分支保持不动。
- 以 `origin/beta` 新建本分支后 cherry-pick `19eb31c`（新提交 `ec86c9a`），不重写原实现。
- 已有能力：限份数（默认 6）、限龄（默认 24h）、总字节（默认 1GiB）、最新与
  `latest` 目标保护、只处理根下 `YYYYMMDD-HHMMSS` 真实目录、删除前 realpath/inode
  校验、dry-run 默认、单行汇总日志、9 个单测。
- 核对任务清单后唯一缺口：**已结算会话迁移门**缺失（此前无门禁即可 `--apply` 删除）。
  本次只补该缺口及对应测试/文档/接线说明，未重写 governor 原有逻辑。

## 本次修改

- `deploy/session-backups-retention.py`
  - 新增 fail-closed 的已结算会话迁移门：`--apply` 前要求
    `<root>/SETTLED-SESSIONS-MIGRATED`（或 `--migration-gate PATH` /
    `BRIDGE_SESSION_BACKUPS_MIGRATION_GATE`）为非空普通文件；缺失、空、非普通文件、
    symlink 均判 `gate=blocked`。
  - dry-run 仍零写入并报告 `gate=blocked`/候选 `would_delete`（rc 0）；门关闭时
    `--apply` 零删除、只输出一行汇总并返回 rc 3（stderr 说明原因）。
  - 汇总行新增 `gate=`、`gate_reason=`；门文件是外名文件，不会成为删除候选。
- `deploy/test_session_backups_retention.py`：新增 3 个门禁用例（关闸 apply 零删、
  关闸 dry-run 只报候选、默认根门缺失/空/symlink 拒绝及打开后真删、CLI rc 3 ->
  开门 rc 0 单行日志），共 12 例。
- `docs/session-backups-retention.md`、`deploy/cron/bridge-session-backups-retention.cron`、
  `deploy/systemd/bridge-session-backups-retention.service`：补充迁移门策略与部署顺序
  （先 dry-run，核实已结算会话已迁移/归档后再写 marker 开门）。
- `Makefile`：新增 `test-session-backups-retention` 目标。

## 验收测试

```text
$ python3 -m py_compile deploy/session-backups-retention.py deploy/test_session_backups_retention.py
$ make test-session-backups-retention
python3 deploy/test_session_backups_retention.py
.........refusing bad --root: '/' (must be an existing directory, not / or a symlink)
refusing bad --root: '/tmp/.pi/agent/sessions/tmp/tmp80dciqgv/root-link' (must be an existing directory, not / or a symlink)
...
----------------------------------------------------------------------
Ran 12 tests in 0.545s

OK
```

相关保留治理回归：

```text
$ python3 deploy/test_transcript_retention.py
...
Ran 16 tests in 0.079s
OK
```

`git diff --check` 无输出（exit 0）。未改 Go 代码，无需 Go 构建。

## 冒烟

模块：`deploy/session-backups-retention.py`（真调用 CLI，非仅单测/编译）。
临时 fixture：`/tmp/lane-session-backups-retention-20261218/smoke-fixture`，
内含过期 `20261215-000000`（mtime 72h 前，12B）与最新 `20261218-000000`（mtime 1min 前）。

确切命令（输出日志落在 fixture 外 `smoke-logs/`）：

```sh
SM=/tmp/lane-session-backups-retention-20261218/smoke-fixture
mkdir -p "$SM/20261215-000000" "$SM/20261218-000000"
printf 'old fixture\n' > "$SM/20261215-000000/state.txt"
printf 'new fixture\n' > "$SM/20261218-000000/state.txt"
touch -d '72 hours ago' "$SM/20261215-000000" "$SM/20261215-000000/state.txt"
touch -d '1 minute ago' "$SM/20261218-000000" "$SM/20261218-000000/state.txt"

# 1) dry-run（门关闭）
python3 deploy/session-backups-retention.py --root "$SM" --max-age-hours 24
# 2) 门关闭时 --apply 拒绝
python3 deploy/session-backups-retention.py --root "$SM" --max-age-hours 24 --apply
# 3) 写非空 marker 开门后 --apply 真删过期 fixture
printf 'settled-sessions-migrated: smoke fixture\n' > "$SM/SETTLED-SESSIONS-MIGRATED"
python3 deploy/session-backups-retention.py --root "$SM" --max-age-hours 24 --apply
```

结果原文（脱敏后关键行）：

```text
=== DRY-RUN (gate closed) ===
rc=0
session-backups-retention mode=dry-run root=/tmp/lane-session-backups-retention-20261218/smoke-fixture gate=blocked gate_reason=gate-missing backups=2 kept=1 deleted=0 would_delete=1 deleted_by_age=1 deleted_by_count=0 deleted_by_bytes=0 skipped=0 deleted_bytes=0 remaining_bytes=12 max_count=6 max_age_hours=24 max_total_bytes=1073741824 deleted_paths=/tmp/lane-session-backups-retention-20261218/smoke-fixture/20261215-000000
dirs=20261215-000000 20261218-000000

=== APPLY WITHOUT GATE ===
rc=3
session-backups-retention mode=apply root=/tmp/lane-session-backups-retention-20261218/smoke-fixture gate=blocked gate_reason=gate-missing backups=2 kept=2 deleted=0 would_delete=1 deleted_by_age=0 deleted_by_count=0 deleted_by_bytes=0 skipped=0 deleted_bytes=0 remaining_bytes=24 max_count=6 max_age_hours=24 max_total_bytes=1073741824 deleted_paths=-
refusing --apply: settled-session migration gate closed (gate-missing); no snapshots deleted. After confirming settled sessions are migrated/archived elsewhere, write a non-empty marker at the gate path and rerun.
dirs=20261215-000000 20261218-000000

=== OPEN GATE + APPLY (real delete expired fixture) ===
rc=0
session-backups-retention mode=apply root=/tmp/lane-session-backups-retention-20261218/smoke-fixture gate=open gate_reason=open backups=2 kept=1 deleted=1 would_delete=1 deleted_by_age=1 deleted_by_count=0 deleted_by_bytes=0 skipped=1 deleted_bytes=12 remaining_bytes=12 max_count=6 max_age_hours=24 max_total_bytes=1073741824 deleted_paths=/tmp/lane-session-backups-retention-20261218/smoke-fixture/20261215-000000
dirs=20261218-000000
marker_exists=yes
old_exists=no new_exists=yes
```

## beta 合入前置与推送

- 推送分支前 `origin/beta` 前进到 `094f646`（仅新增无关报告
  `reports/dash-overview-colab-backtest-20261218.md`）；将 `origin/beta` 合入本分支
  无冲突，合并后复跑 `make test-session-backups-retention` 仍 12 例 OK。
- 仅推本分支并 fast-forward 合入 `beta`，不 force、不直推 `main`。

## 部署提示

控制面部署后先跑 dry-run（门关闭也安全，只报候选）；确认已结算会话已迁移/归档后，
在真实 root 写入非空 `SETTLED-SESSIONS-MIGRATED` 再启用 cron/systemd 的 `--apply`。
本 lane 未触碰真实 root/未安装 cron/systemd。

## 新问题

无。
