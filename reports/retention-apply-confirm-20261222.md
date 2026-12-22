# Retention apply 确认与 enable 包（2026-12-22）

- Lane/branch: `fix/retention-apply-confirm-20261222`
- Marker: `RETENTION-APPLY-CONFIRM-DONE`
- Repo: `bridge`; base `origin/beta @ d025e693`
- Scope: 只读核查生产 retention 现状、定位 expiry 矛盾、给出 enable 确切步骤并做 shadow dry-run 真跑；
  **不真删生产数据、不改生产配置、不部署、不合并 beta/main**。

## 0. Gate0

- `hostname` = `33ee565762f4`，不是控制面 `hcss-ecs-47d5`。
- `/work` 存在；`/work/bridge` 是 git 仓；隔离 worktree `/work/retention-apply-confirm-20261222`。
- `origin` = broker URL；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof`
  覆盖 `https://github.com/` 与 `git@github.com:`。未匿名直连 github.com。
- `df -h /work`：overlay 108G，Avail 103G（5%），充足。
- 未读取/输出任何凭据值。

## 1. 生产现状（控制面只读核查 via workspace MCP）

控制面 workspace root `/home/collin`，只读访问，未写入。

| 项 | 观测 | 结论 |
|---|---|---|
| `disk-retention-heartbeat.json` | FileNotFoundError | 无执行心跳 |
| `disk-retention-shadow.json` | FileNotFoundError | 无 shadow 清单 |
| `disk-retention-state.json` | 未发现 | 无状态 |
| `disk-retention.log` | FileNotFoundError | 无执行日志 |
| `~/.config/systemd/user/` | FileNotFoundError | 无 systemd user 单元 |
| `~/.config/bridge/acp-remote*.env` 中 retention 开关 | 无 `BRIDGE_DISK*`/`RETENTION*` 行 | 无 env 覆盖 |
| `~/.local/state/bridge/` | 无任何 `disk-*` 文件 | 统一 retention 从未落地运行 |

结论：**生产 unified retention 未启用，且没有 dry-run 运行证据**。
`/etc/cron.d` 与系统级 unit 不在 workspace root 内，无法只读确认，标 UNKNOWN，不当作 PASS。

## 2. 三源占用（控制面）

| 源 | 观测 | 结论 |
|---|---|---|
| df | 无 statvfs 执行面 | **UNKNOWN**；需 keeper 在控制面跑 `df -h /` |
| transcripts | `/home/collin/.pi`、`/home/collin/.local/share` 不存在 | 策略默认 root 缺失；实际转录位置 UNKNOWN |
| session-git | 存在，1406 个 session 目录 + 1417 个 json 条目 | 结构存在；字节数需 `du`，UNKNOWN |
| session-backups | `~/.local/state/colab-lab/session-backups` 不存在 | 策略默认 root 缺失 |
| bridge.db | `455032832` B + WAL `5768032` B；另有 3 个 bak 共约 1.1GB | 实测字节（目录 listing） |

## 3. Expiry 矛盾定位

- 历史矛盾：`policy.shadow.exit_date=2026-12-29` vs registry hard expiry `2026-12-28`
  （历史报告原文保留，不修改）。
- 当前 `origin/beta d025e693`（含 `483c5fbc merge(beta): fix/disk-retention-rebase-20261222 (7875)`）：
  `deploy/disk-retention-policy.json:141` = `2026-12-28`，
  `deploy/disk-retention.py:1341` 缺省 = `2026-12-28`，
  `docs/disk-retention.md:26` = `2026-12-28`，
  `docs/lifecycle-registry.md:82` Expires = `2026-12-28`。
- 全树 `2026-12-29` 仅剩：`reports/` 不可变历史 + `deploy/test_disk_retention_apply_gate.py`
  的负向断言/docstring。无运行时或文档现行值。
- 结论：**现行 expiry 单一真相已一致（2026-12-28）**；历史报告不是现行配置。
  残余：`exit_date` 只是元数据，代码没有到期后强制停机；列为 PLAN 欠账（UNKNOWN 面）。

## 4. Enable 包（控制面 keeper 执行）

前置：beta 已含 7875；生产 checkout `/home/collin/bridge` 必须在预期提交上。
第 1 步先审 shadow，再切 apply；`--enable` 不带 `--apply` 永远是 dry-run 预览。

（确切命令、shadow dry-run 真跑输出与冒烟 rc 原文在后续提交补齐。）
