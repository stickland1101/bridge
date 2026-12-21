# DB 僵尸会话 5663/5699 官方 API 收口（rebase 任务 6125）

- Lane：`fix/zombie-session-close-rebase-20261218`（任务 6125）
- Marker：`ZOMBIE-SESSION-CLOSE-REBASE-DONE`
- 源分支：`fix/zombie-session-close-20261218b@d56395c`
- 当前基线：`main@b4ce142`（`ls-remote` 实测；账本原记 `3cc0ea3`，main 已前进）
- rebase 后提交：`8ed8ace`（internal/sched）、`bcdce52`（cmd/bridge + docs）、
  `049c06b`（原 B 报告）、`b0163d9`（源分支删除 403 记录）+ 本报告更新提交
- 上游原提交对应：`94dc952` → `8ed8ace`，`522fcd9` → `bcdce52`，
  `78e1bb6` → `049c06b`，`d56395c` → `b0163d9`
- 审计依据：`fix/zombie-session-audit-20261218@4d86ff5`
  `reports/zombie-session-audit-20261218.md`（5663/5699 为真僵尸，非 length 静默；
  给出官方 API fail-closed 方案）
- 范围：按审计方案复用旧实现，rebase 到当前 main；不直接改 SQLite，不触碰
  5663/5699 线上状态。

## Gate0 与隔离目录

- 本轮复核：`hostname=c158420dc3e3`（非 `hcss-ecs-47d5`；12 位 hex 主机名不单独
  判沙箱，按正面条件放行）；`/work` 存在且可写；`df -h /work` 可用约 106G（>=20G）。
- `git config --get-regexp insteadof` 已存在 broker rewrite（GitHub/CNB → 
  `code.stickland.top/v1/cred/v1/git/git/...`），隔离 clone 直接经 broker。
- 唯一隔离目录：`/work/bridge-zombie2248`；会话专属临时目录：
  `/tmp/lane-zombie2248`；未共享 `/work/bridge` checkout，未直连 github.com。
- 基线复现使用独立 detached worktree `/tmp/lane-zombie2248/main-baseline` 构建
  `bridge-main`；分支验证构建 `bridge-branch`。

## 判定与安全收口实现（沿用审计方案）

- `internal/sched/zombieclose.go`：`CloseZombieSessions` 必须同时满足：
  1. conversation 仍为 `in_progress`；
  2. `updated_at` 停长 >= 阈值（默认 6h，安全下限 1h）；
  3. 转录文件存在且 mtime 停长 >= 同一阈值；
  4. 间隔 `SampleWindow`（默认 30s，下限 1s）两次 stat，size 与 mtime 不变
     （增长即跳过）；
  5. 无活 ACP 连接绑定；连接列表/快照/会话列表任一读失败即 fail-closed 跳过。
- 收口走官方 `POST /api/update_conversation_status`
  `{"conversationId": <int>, "status": "cancelled"}`；默认 dry-run，单次最多 5 条、
  最旧优先，更新后回读校验 `cancelled`，写 `zombie-closeout.jsonl` 审计。
- `internal/sched/codegapi.go` 增加 `ListAllConversations` /
  `UpdateConversationStatus`，`null`/非法响应按错误 fail-closed。
- `cmd/bridge/sched_zombieclose.go` 接入 `bridge sched close-zombies`，默认 dry-run，
  `-apply` 才调用更新端点。全程不直接改 DB。

## FAIL_TO_PASS：main 基线复现无收口能力 → rebase 分支转绿

夹具（`/tmp/lane-zombie2248/fixture_smoke.py`）：Python 标准库 fake codeg HTTP server，
dummy Bearer token；5663 为停长 36h + 转录不增长的僵尸；5699 停长 38h，在首个
`acp_list_connections` 后 0.45s 向转录追加一行，触发双快照增长；无活连接。
两只会话均只在 fixture 内存态，未接触生产 DB/codeg。

main 基线（真实二进制 `bridge-main`，同一夹具同一命令）：

```text
$ python3 /tmp/lane-zombie2248/fixture_smoke.py baseline /tmp/lane-zombie2248/bridge-main
FIXTURE=baseline BIN=/tmp/lane-zombie2248/bridge-main
CMD=/tmp/lane-zombie2248/bridge-main sched close-zombies -apply -sample-window 1s
RC=2 ELAPSED=0.03s
STDOUT=''
STDERR='flag provided but not defined: -apply\nUsage of sched close-zombies:\n  -agent string\n ...'
FAKE_UPDATES=[]
FAKE_STATE={"5699":"in_progress","5663":"in_progress"}
FAKE_GROWTH=[]
AUDIT_RECORDS=0
ASSERT_BASELINE=PASS
```

rebase 分支（真实二进制 `bridge-branch`，同一夹具同一命令）：

```text
$ python3 /tmp/lane-zombie2248/fixture_smoke.py branch /tmp/lane-zombie2248/bridge-branch
FIXTURE=branch BIN=/tmp/lane-zombie2248/bridge-branch
CMD=/tmp/lane-zombie2248/bridge-branch sched close-zombies -apply -sample-window 1s
RC=0 ELAPSED=2.25s
STDOUT='zombie-close: candidates=2 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=1 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0\n  skipped_growing conversation=5699 status=in_progress-> age=136800s agent=custom:pi-remote branch=fix/growing-5699 transcript_bytes=37 reason=transcript grew between two snapshots\n  cancelled conversation=5663 status=in_progress->cancelled age=129600s agent=custom:pi-remote branch=fix/zombie-5663 transcript_bytes=20 reason=zombie: stalled + transcript non-growing + no live connection\n'
STDERR=''
FAKE_UPDATES=[{"conversationId":5663,"status":"cancelled"}]
FAKE_STATE={"5699":"in_progress","5663":"cancelled"}
FAKE_GROWTH=[{"size":37,"at":1797607034.1653717}]
AUDIT_RECORDS=1
AUDIT_BRIEF={"dry_run":false,"candidates":2,"closed":1,"verified":1,"skipped_growing":1,"actions":[{"conversation_id":5699,"result":"skipped_growing","reason":"transcript grew between two snapshots"},{"conversation_id":5663,"result":"cancelled","reason":"zombie: stalled + transcript non-growing + no live connection"}]}
ASSERT_BRANCH=PASS
```

结论：5663 仅通过官方 `update_conversation_status` 收口一次；5699 因双快照间
转录增长被拒，无 update 调用，仍保持 `in_progress`。

验收测试 `TestZombieSessionClosedViaOfficialAPI`（真实 bridge 二进制 + fake
codeg HTTP server）亦转绿：

```text
$ cd /work/bridge-zombie2248 && go test ./cmd/bridge -run TestZombieSessionClosedViaOfficialAPI -count=1 -v
=== RUN   TestZombieSessionClosedViaOfficialAPI
    sched_zombieclose_accept_test.go:144: CLI output: zombie-close: candidates=1 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
          cancelled conversation=5663 status=in_progress->cancelled age=129615s agent=custom:pi-remote branch=fix/fixture transcript_bytes=15 reason=zombie: stalled + transcript non-growing + no live connection
--- PASS: TestZombieSessionClosedViaOfficialAPI (15.94s)
PASS
ok  	github.com/stickland1101/bridge/cmd/bridge	16.025s
ACCEPT_TEST_RC=0
```

## PASS_TO_PASS：相关测试、构建与 bridge 真启动探活

```text
$ cd /work/bridge-zombie2248 && go test ./internal/sched -count=1
ok  	github.com/stickland1101/bridge/internal/sched	6.585s
SCHED_TEST_RC=0

$ cd /work/bridge-zombie2248 && go test ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	50.252s
CMD_BRIDGE_TEST_RC=0

$ cd /work/bridge-zombie2248 && go build ./...
BUILD_ALL_RC=0
$ cd /work/bridge-zombie2248 && go vet ./internal/sched ./cmd/bridge
VET_RC=0
```

bridge 真启动探活（真实 `bridge-branch` 启动 `mcp-bridge`，监听随机 loopback
端口，临时 dummy secret 文件，真实 HTTP 请求 `/healthz`；随后 SIGTERM）：

```text
$ python3 /tmp/lane-zombie2248/startup_probe.py
CMD=/tmp/lane-zombie2248/bridge-branch mcp-bridge -listen 127.0.0.1:58725 -secret-file /tmp/lane-zombie2248/startup-5yz5pk5i/mcp.secret -target 127.0.0.1:1
HEALTH_HTTP=200 BODY='ok' LAST_ERR=None
PROC_RC_AFTER_TERM=-15
STDERR='2026/12/18 15:21:53 mcp-bridge: generated secret /tmp/lane-zombie2248/startup-5yz5pk5i/mcp.secret\n2026/12/18 15:21:53 mcp-bridge listen=127.0.0.1:58725 target=127.0.0.1:1 secret=/tmp/lane-zombie2248/startup-5yz5pk5i/mcp.secret\n'
STARTUP_PROBE=PASS
PROBE_RC=0

$ env -i PATH="$PATH" HOME=/tmp/lane-zombie2248/probe-home /tmp/lane-zombie2248/bridge-branch sched status
SCHED_STATUS_RC=0
```

## 冒烟（修改模块 + 确切命令 + 原文/状态码）

修改模块：`internal/sched`（会话判定/官方 API 客户端）与 `cmd/bridge`
（`sched close-zombies` CLI/审计）。使用真实构建二进制 + 本地 fake codeg HTTP
server + 夹具转录；无生产写入、无 DB 直改。

- `internal/sched`：`go test ./internal/sched -count=1` → `ok`、`SCHED_TEST_RC=0`；
  并经由真实 `bridge-branch` 触发 API 调用，fake server 实际收到 401 鉴权校验后
  的合法请求并记录 `FAKE_UPDATES=[{"conversationId":5663,"status":"cancelled"}]`。
- `cmd/bridge`：`python3 /tmp/lane-zombie2248/fixture_smoke.py branch ...` 原文见上，
  `RC=0`、`ASSERT_BRANCH=PASS`；5699 输出 `skipped_growing` 且 `FAKE_STATE` 保持
  `in_progress`，5663 输出 `cancelled`、`verified=1`、审计 JSONL 1 行。
- bridge 真启动探活：`mcp-bridge` `/healthz` → `HEALTH_HTTP=200 BODY='ok'`，
  `STARTUP_PROBE=PASS`；`bridge sched status` → `SCHED_STATUS_RC=0`。

## 新问题

无（本轮 rebase 与复测未发现新问题）。

历史注记（非本轮新增）：旧源分支 `fix/zombie-session-close-20261218` 删除一次被
broker 返回 HTTP 403，已如实记录未重试；需有权限方清理，不影响本分支实现/验收。

## 分支推送与线上收口边界

- 仅推送本任务分支 `fix/zombie-session-close-rebase-20261218`，不直推 main/beta。
- 未部署、未在控制面线上 codeg 或 5663/5699 上实际执行；线上收口仍由主会话按
  `docs/zombie-session-closeout.md` 先 dry-run 核对再 `-apply`。

ZOMBIE-SESSION-CLOSE-REBASE-DONE
