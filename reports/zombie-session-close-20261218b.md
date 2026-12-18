# DB 僵尸会话 5663/5699 官方 API 收口实现（B）

- Lane：`fix/zombie-session-close-20261218b`
- Marker：`ZOMBIE-SESSION-CLOSE-B-DONE`
- 基线：`main@3cc0ea3`
- 实现提交：`94dc952`（internal/sched）、`522fcd9`（cmd/bridge + docs）+ 本报告提交
- 审计依据：`fix/zombie-session-audit-20261218@4d86ff5`
  `reports/zombie-session-audit-20261218.md`（5663/5699 为真僵尸，非 length 静默；
  给出官方 API fail-closed 方案）
- 范围：按审计方案复用 6034 旧实现，补到当前 main；不直接改 SQLite，不触碰
  5663/5699 线上状态。

## Gate0 与会话迁移说明

- 新租约上重新核对：`hostname=2eb2fddd80b3`，`/work` 存在，`df /work` 可用约
  106G；`/work/bridge` 为 git 仓，`url.*.insteadOf` 指向 broker
  `code.stickland.top`。隔离目录 `/work/bridge-lane-zombie18b`、`/tmp/lane-zombie18b`。
- 上一个 turn 因网关错误/会话迁移中断；迁移后核对发现旧主机上的
  `/work/bridge-lane-zombie18b` 与 `/tmp/lane-zombie18b` 已不存在。本轮以磁盘现状
  为准，在新隔离目录重新 clone、重新应用已审阅的旧实现提交并重新跑测试与冒烟，
  未声称旧中间产物仍在。

## 与旧分支 `fix/zombie-session-close-20261218@fb8ad61` 的关系与取舍

- `ls-remote` 核对旧分支头仍为 `fb8ad61`，审计报告支头为 `4d86ff5`。
- 旧分支从旧 `beta@c46b0ce` 分出，diff 范围含大量与僵尸收口无关的 beta 合并历史
  （254 文件、3 万+ 行）；直接在其上续会带着旧 beta 分叉，不利于合入当前 main。
- 旧分支真正相关改动仅 3 个提交：
  - `793def3` `internal/sched`（官方 API 客户端扩展 + `CloseZombieSessions` + 单测）
  - `0c27e11` `cmd/bridge sched close-zombies` CLI + 验收测试 + 文档
  - `fb8ad61` 旧结算报告
- 审计报告明确“建议复用/合入该实现，而不是在审计 lane 重写”。因此本轮不重复
  实现，**将 `793def3`、`0c27e11` 精确 cherry-pick 到当前 main**（对应 `94dc952`、
  `522fcd9`），保留其验收测试原样（未改验收脚本）；旧报告不复制，改为本 B 结算报告。

## 实现要点（沿用审计方案）

- 新增 `internal/sched/zombieclose.go`：`CloseZombieSessions` 必须同时满足：
  1. conversation 仍为 `in_progress`；
  2. `updated_at` 停长 >= 阈值（默认 6h，安全下限 1h）；
  3. 转录文件存在且 mtime 停长 >= 同一阈值；
  4. 间隔 `SampleWindow`（默认 30s，下限 1s）两次 stat，size 与 mtime 不变；
  5. 无活 ACP 连接绑定；连接列表/快照/会话列表任一读失败即 fail-closed 跳过。
- 收口走官方 `POST /api/update_conversation_status`
  `{"conversationId": <int>, "status": "cancelled"}`；默认 dry-run，单次最多 5 条、
  最旧优先，更新后回读校验 `cancelled`，写 `zombie-closeout.jsonl` 审计。
- `internal/sched/codegapi.go` 增加 `ListAllConversations` /
  `UpdateConversationStatus`，`null`/非法响应按错误 fail-closed。
- `cmd/bridge/sched_zombieclose.go` 接入 `bridge sched close-zombies`，默认 dry-run，
  `-apply` 才调用更新端点。全程不直接改 DB。

## FAIL_TO_PASS / 验收测试

旧分支报告记录基线失败为 `bridge sched close-zombies` 落入通用 flag 解析
（`flag provided but not defined: -apply`，exit 2）。本轮 cherry-pick 后原验收脚本
`cmd/bridge/sched_zombieclose_accept_test.go::TestZombieSessionClosedViaOfficialAPI`
（构建真实 bridge 二进制 + fake codeg HTTP server，fixture 5663）真跑通过：

```text
$ TMPDIR=/tmp/lane-zombie18b go test ./cmd/bridge -run TestZombieSessionClosedViaOfficialAPI -count=1 -v
=== RUN   TestZombieSessionClosedViaOfficialAPI
    sched_zombieclose_accept_test.go:144: CLI output: zombie-close: candidates=1 closed=1 would_close=0 verified=1 dry_run=false ... 
          cancelled conversation=5663 status=in_progress->cancelled ... reason=zombie: stalled + transcript non-growing + no live connection
--- PASS: TestZombieSessionClosedViaOfficialAPI (2.64s)
PASS
ok  	github.com/stickland1101/bridge/cmd/bridge	2.661s
ACCEPT_RC=0
```

## 相关包测试与构建

```text
$ TMPDIR=/tmp/lane-zombie18b go test ./internal/sched -count=1
ok  	github.com/stickland1101/bridge/internal/sched	3.030s
SCHED_RC=0

$ TMPDIR=/tmp/lane-zombie18b go test ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	35.159s
CMD_BRIDGE_RC=0

$ go build ./...
BUILD_RC=0

$ go vet ./internal/sched ./cmd/bridge
VET_RC=0
```

现有单测覆盖：停长僵尸收口、活连接跳过、转录增长跳过、转录最近写入跳过、会话
太新/缺转录跳过、dry-run、连接/快照/列表错误 fail-closed、非 in_progress 跳过、
`max-close` 上限与最旧优先、update 报错降级 warning、鉴权与 `null` 响应拒绝等。

## 冒烟（固定段：真实启动 bridge 二进制 + 真实调用收口接口 fixture）

修改模块：`internal/sched`（会话判定/官方 API 客户端）与 `cmd/bridge`
（`sched close-zombies` CLI/审计）。使用本地 Python 标准库 fake codeg HTTP server
（要求 dummy Bearer token，实现 `list_all_conversations`、`acp_list_connections`、
`acp_get_session_snapshot`、`update_conversation_status`）与夹具转录；无生产写入，
不连接线上 codeg。

命令：

```bash
$ cd /work/bridge-lane-zombie18b
$ TMPDIR=/tmp/lane-zombie18b go build -o /tmp/lane-zombie18b/bridge-smoke ./cmd/bridge
BUILD_RC=0
$ python3 /tmp/lane-zombie18b/smoke.py
```

输出原文（脱敏，dummy token 未写入）：

```text
--- dry-run zombie 5663 ---
CMD: bridge sched close-zombies -sample-window 1s
RC: 0
STDOUT: zombie-close: candidates=1 closed=0 would_close=1 verified=0 dry_run=true skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  dry-run conversation=5663 status=in_progress->cancelled age=129600s agent=custom:pi-remote branch=smoke/fixture transcript_bytes=15 reason=all zombie criteria met; would cancel via /api/update_conversation_status
--- apply zombie 5663 ---
CMD: bridge sched close-zombies -apply -sample-window 1s
RC: 0
STDOUT: zombie-close: candidates=1 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  cancelled conversation=5663 status=in_progress->cancelled age=129601s agent=custom:pi-remote branch=smoke/fixture transcript_bytes=15 reason=zombie: stalled + transcript non-growing + no live connection
FAKE_STATE_ZOMBIE: {"status": "cancelled", "updates": [{"conversationId": 5663, "status": "cancelled"}]}
--- apply live transcript growth 5699 ---
CMD: bridge sched close-zombies -apply -sample-window 1s
RC: 0
STDOUT: zombie-close: candidates=1 closed=0 would_close=0 verified=0 dry_run=false skipped_live=0 skipped_growing=1 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  skipped_growing conversation=5699 status=in_progress-> age=129602s agent=custom:pi-remote branch=smoke/fixture transcript_bytes=29 reason=transcript grew between two snapshots
FAKE_STATE_LIVE: {"status": "in_progress", "updates": []}
SMOKE_RC=0
```

审计 JSONL 产生 dry-run/apply/活会话拒绝三行，均含 `event:"zombie-close"`、
`conversation_id`、`result`；活会话行 `skipped_growing` 且无 update 调用，证明
transcript 增长时绝不误关。

## PASS_TO_PASS

- 未修改 spawn / lane_notify / 四仓读相关路径；仅新增 sched 僵尸收口文件与
  `sched.go` 子命令分派。
- 活会话（转录两次 stat 间增长）在冒烟中实际被拒：`skipped_growing=1`、无
  `/api/update_conversation_status` 调用、状态保持 `in_progress`。

## 新问题

- 迁移后旧主机隔离目录不可达，本轮已在当前主机隔离目录重新落盘并复测；此前
  未推分支，无远端中间状态丢失。未发现新的功能性问题。
- 尝试删除旧源分支 `fix/zombie-session-close-20261218` 一次被 broker 返回 HTTP 403，
  已如实记录且未重试，需有权限方清理该旧分支（不影响新分支实现/验收）。

## 分支推送与源分支清理

- 已推送 `fix/zombie-session-close-20261218b`（不推 beta/main）。
- 未部署、未在控制面线上 codeg 或 5663/5699 上实际执行；线上收口仍由主会话按审计
  报告步骤 dry-run 核对后再 `-apply`。
- 源分支清理尝试一次：`git push origin --delete fix/zombie-session-close-20261218`
  返回 `HTTP 403`（`DELETE_RC=1`），未重试；`ls-remote` 复核旧源分支仍为
  `fb8ad61`，新分支头已推送。

ZOMBIE-SESSION-CLOSE-B-DONE
