# session-git 最小上线切片：有界 source-gone 回收 + dry-run 计数（2026-12-23）

- Lane：`fix/disk-session-git-next-1118-20261223`；marker `DISK-SESSION-GIT-NEXT-1118-DONE`
- 仓库：`bridge`；基线 `origin/main @ 02af4fc3`（隔离 clone，broker insteadOf + cred helper）
- 范围：只改 session-git 规划/策略/文档/验收。**未在控制面删任何数据，未手删 session-git，
  未启用生产 apply，未合入/推送 main 或 beta。** 生产 apply 仍待部署 canary。

## 0. Gate0

- 执行器 `hostname` 为容器 id（不是控制面 `hcss-ecs-47d5`），`/work` 存在；`df -h /work`
  `overlay 108G 3.2G 105G 3%`，高于 20G 租约预检线。
- 控制面 `hcss-ecs-47d5` 的 `~/.local/state/bridge/session-git` 仅通过 workspace MCP
  只读访问（`workspace_list/workspace_read`）。

## 1. 现状与缺口

`deploy/disk-retention.py` 已覆盖“repo 可见、分支已合/已推”的 session-git 历史，但生产形态
是快照记录的执行器 worktree 已随租约消失：旧分类器对每个文件返回
`uncertain-repo-missing`，于是 writer 每 90s 写、每会话 8 份/64MiB 的帽永远落不到磁盘。
控制面实样（只读）：

- `00797649.json`：`repos[0].path=/work/okx-validate-bs-2218`，`dirty=false`；
- `01a28d25-.../snapshot-...json`：mtime 2026-12-19，`dirty=true`，repo 指向执行器目录。

这些路径在控制面不存在，旧逻辑全部保留；目录只增不减。

## 2. 最小切片

单一真相源仍是 `deploy/disk-retention-policy.json`，新增可选键：

| 键 | 默认 | 作用 |
|---|---|---|
| `source_gone_after_hours` | 168 | 所有 repo path 都不存在且快照干净时，超过该年龄的历史才可回收 |
| `source_gone_keep_per_session` | 1 | source-gone 会话永远保留的最新恢复点份数（最小 1） |
| `session_max_age_hours` | 720 | 会话整体空闲超过该年龄，才可连最新恢复点一起回收 |

判定保持 fail-closed：dirty/畸形/缺 repo 元数据 → 保留；可见 repo 继续走
`merge-base --is-ancestor` / remote contains；source-gone 在宽限期内
`uncertain-source-gone-grace`；只有 low/critical 的 `reclaim_session_git` 动作生效。
逃生开关 `BRIDGE_DISK_RETENTION_DISABLED`、flock、2GiB 单轮 cap、apply-ack 门和
2026-12-28 shadow 硬到期均未改。

summary 新增 `session_git` 计数块（每次运行都输出，冷启无状态也输出）：
`files/bytes`、`protected_files/bytes`、`candidate_files/bytes`、`deferred_files`、
`source_gone_files/bytes`、`source_gone_candidate_files/bytes`、`skip_reasons` 及上述门值。
apply 前复验 inode/regular/symlink 的逻辑未改。

## 3. 红先行验收

脚本：`deploy/test_session_git_next_acceptance.py`（`make test-session-git-next`）。
生产形态夹具：所有 repo path 已消失、8 份多日历史 + 根级 latest、冷启（每次全新
lock/state/heartbeat/index/shadow）。

- **先红（基线 02af4fc + 仅验收脚本）**：
  `python3 deploy/test_session_git_next_acceptance.py` → rc=1，
  `FAILED (failures=4, skipped=1)`；
  关键断言原文：`AssertionError: 0 not greater than or equal to 8 : {}`
  （旧 summary 无 `session_git` 计数，source-gone 历史零候选）。
- **后绿（本支）**：rc=0，`Ran 6 tests ... OK (skipped=1)`。
- **真行证据路径**（只读拷贝两条真实快照，设置 `SG_REAL_ROOT`）：
  `SG_REAL_ROOT=/tmp/lane-1118-realrows python3 deploy/test_session_git_next_acceptance.py`
  → rc=0；
  `REAL_ROWS_EVIDENCE {"bytes": 23665, "candidate_bytes": 0, "candidate_files": 0, "files": 2, "reclaimed_bytes": 0, "root": "/tmp/lane-1118-realrows", "source_gone_files": 1, "tree_unchanged": true}`。
  实样年龄约 3-4 天，仍在 168h 宽限内，因此候选为 0 是预期；路径本身已证明冷启可读、
  有计数且零写入。是否在 canary 后把宽限调低到 72h，应由 keeper 按现场清单决定。

## 4. 冒烟（真启动/真调用）

| 调用 | 命令 | rc / 关键输出 |
|---|---|---|
| 新验收（真 CLI dry-run + 隔离树 apply） | `make test-session-git-next` | rc=0；`Ran 6 tests in 1.190s`；`OK (skipped=1)` |
| 基线先红 | 见 §3 | rc=1；`FAILED (failures=4, skipped=1)` |
| 真行只读路径 | `SG_REAL_ROOT=... python3 deploy/test_session_git_next_acceptance.py` | rc=0；`REAL_ROWS_EVIDENCE {... "tree_unchanged": true}` |
| 统一 retention 回归 | `python3 deploy/test_disk_retention.py` | rc=0；`Ran 19 tests in 194.200s`；`OK` |
| 冷启接线回归 | `python3 deploy/test_disk_retention_wiring.py` | rc=0；`Ran 4 tests in 2.593s`；`OK` |
| apply gate 合同 | `python3 deploy/test_disk_retention_apply_gate.py` | rc=0；`Ran 5 tests in 0.899s`；`OK` |
| 语法 | `python3 -m py_compile deploy/disk-retention.py deploy/test_session_git_next_acceptance.py` | rc=0 |

## 5. 登记面清单

| 面 | 结论 |
|---|---|
| registry/env | 无新增 env 或 registry 行。新增仅为 policy 内可选键；逃生仍用既有 `BRIDGE_DISK_RETENTION_DISABLED`，shadow/cap/lane 告警登记不变。理由：同一工具、同一生命周期对象，无新资源。 |
| 双写面 | 无新增。Go writer 写快照、Python retention 只删旧文件，是生产者/消费者，不是双写；未新增第二套 writer。 |
| 冲突面 | 与在飞的 `fix/disk-session-git-prune-0903-20261223`、`fix/disk-p0-next-1018-20261223` 可能同改 `deploy/disk-retention.py`。本支只碰 session-git 分类/规划、summary 计数、policy、docs、验收与 Makefile，未 fetch/改其分支；合入前需一次 merge/rebase 实测。 |
| schema/表 | 无 DB schema/表变更，无迁移。快照 JSON 仍按 `version=2` 只读既有字段；policy 仍是 `bridge-disk-retention-policy/v1`，只加可选键。 |

## 6. 全流程/READINESS

| 资源 | 现状 | 不存在/空/旧版时 |
|---|---|---|
| broker insteadOf / origin | 全局 rewrite 存在，origin 为 `code.stickland.top` | 缺失时按配方先补 rewrite 再 clone，不匿名直连 |
| `/work` + bridge checkout | 存在；本支在隔离 `/tmp/lane-1118-.../repo` 工作 | 无 `/work` 即 Gate0 BLOCKED；clone 失败则 zero-write |
| 控制面 `session-git/` | 存在；MCP 只读实样可用 | 缺失 → `missing_roots` 计数、rc=0；空 → 零候选；畸形 → uncertain 保留 |
| repo path / integration refs | 生产多为已消失；可见时走既有合入/推送判定 | 不可验证 → 保留，不联网、不输出凭据 |
| shadow / heartbeat / apply 接线 | 本支未读生产产物；生产 apply 状态 UNKNOWN | 冷启 dry-run 无状态也能计数并写 shadow；apply 缺 ack → rc=2 零写 |
| 生产整树门 | 验收对 dry-run/真行/逃生均做 tree digest 前后相等；apply 只在一次性临时树 | 生产树从未被本支修改 |

未执行项：控制面生产 apply/canary、部署与定时器切换——按任务要求留给部署 canary 和
keeper；`UNKNOWN` 不当 PASS。

## 7. 新问题

无。
