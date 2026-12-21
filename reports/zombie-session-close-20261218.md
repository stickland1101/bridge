# 僵尸会话安全收口（5663/5699 路径）报告

- 分支：`fix/zombie-session-close-20261218`
- 基线：`beta@c46b0ce`（`ls-remote` 核对 beta head `c46b0ce75927663b4f2e11351170de2f578a732d`）
- Marker：`ZOMBIE-SESSION-CLOSE-DONE`
- 提交：`793def3`（internal/sched）+ `0c27e11`（cmd/bridge + docs）+ 本报告提交
- 范围：为 "停在 `in_progress`、转录双快照不增长、无活连接" 的 codeg 僵尸会话提供
  官方 HTTP API 收口路径 + 审计；不直接改 SQLite；不误杀增长中的会话。

## Gate0 与会话迁移说明

- `hostname=25617ab8bd82`（12 位 hex 不作为沙箱通过依据）；已正向确认 `/work` 存在、
  本 lane 为 `/work/bridge-lane-zombie-cf50be` 独立 clone（`beta` shallow clone 后切
  `fix/zombie-session-close-20261218`），`df /work` 可用约 107G（>20G）。
- Git 凭据走既有 broker rewrite（`credential.helper=!cred-git-helper`，insteadOf
  `code.stickland.top`）；未在报告中写入任何凭据值。
- **上一轮租约中断说明**：上一轮因 gateway error/会话迁移中断，旧 lease 的
  `/tmp/lane-*`、`/work/bridge-lane-p-d31d8a83` 及未提交内容均不可验证；本轮没有
  假设旧工作保留，也没有声称旧产物存在。本报告所有提交/测试/smoke 均为本轮在
  `/work/bridge-lane-zombie-cf50be` 实际重新落盘并运行的结果。

## 根因与方案

- 旧 `sched reap` 的 zombie 分支只处理仍在 `acp_list_connections` 里的连接
  （`DisconnectConnection` / `acp_disconnect` 逻辑断开）；对 5663/5699 这种
  **conversation 行仍是 `in_progress`、但连接已消失** 的僵尸够不着；
  `codeg_sessions.py` 也没有 cancel 子命令。
- 安全路径：使用 codeg 官方 HTTP API
  `POST /api/update_conversation_status`
  `{"conversationId": <int>, "status": "cancelled"}`；不直接改 SQLite。
- 候选枚举：`POST /api/list_all_conversations`（`status:"in_progress"`,
  `includeChildren:true`）+ `POST /api/acp_list_connections` +
  `POST /api/acp_get_session_snapshot`。
- 新增 `internal/sched/zombieclose.go`：`CloseZombieSessions` 必须同时满足：
  1. status 仍为 `in_progress`；
  2. `updated_at` 停长 >= `StalledMinAge`（默认 6h，下限 1h）；
  3. 转录文件存在且 mtime 停长 >= 阈值（最近仍写入则跳过，防 DB 行旧但 agent 仍活跃）；
  4. 间隔 `SampleWindow`（默认 30s，下限 1s）的两次 stat 大小与 mtime 完全不变；
  5. 无任何活 ACP 连接绑定到该 conversation；连接/快照/列表任一读失败均 fail-closed。
  默认 dry-run；单次最多 `MaxClose=5` 条（按最旧优先）；更新后回读 `cancelled` 校验；
  每次运行写 `zombie-closeout.jsonl` 审计（默认 `$BRIDGE_STATE_DIR` 或
  `~/.local/state/bridge`），含 `event:"zombie-close"`、`conversation_id`、`result` 等。
- 转录路径按 codeg 布局 `<acp-transcripts>/<registry-id>/<external_id>.jsonl`
  （`CODEG_ACP_TRANSCRIPTS` 可覆盖；custom agent 目录名为 `custom:` 后段），
  首选路径不存在时仅在根目录下扫一层目录同名文件，不做递归全盘扫描。
- `internal/sched/codegapi.go`：新增 `CodegHTTPAPI.ListAllConversations` 与
  `UpdateConversationStatus`；沿用 Bearer `CODEG_TOKEN`、`CODEG_PORT`（默认 3080）、
  `CODEG_HOST`（`0.0.0.0` 时回落 loopback）。`null` 列表响应按错误 fail-closed。
- `cmd/bridge/sched.go`：在 `reap` 同级分派 `close-zombies`。
- `cmd/bridge/sched_zombieclose.go`：`bridge sched close-zombies [-apply]
  [-stalled-min-age 6h] [-sample-window 30s] [-max-close 5] [-json] ...`，
  默认 dry-run；阈值低于安全下限时钳制并提示；审计写入复用 `appendRotatingLog`。
- `docs/zombie-session-closeout.md`：操作手册与安全条件说明。

## FAIL_TO_PASS（修前失败原文，已脱敏）

基线 `c46b0ce` 上先写验收测试
`cmd/bridge/sched_zombieclose_accept_test.go::TestZombieSessionClosedViaOfficialAPI`：
构建真实 `bridge` 二进制，指向 httptest 假 codeg HTTP server（只接受带 Bearer
token 的 POST；实现 list_all_conversations / acp_list_connections /
acp_get_session_snapshot / update_conversation_status），夹具 session 5663 为
`in_progress`、`custom:pi-remote`、36h 未更新、转录 36h 未写入、无连接；运行
`bridge sched close-zombies -apply -allow-short-window -sample-window 100ms`。

```text
--- FAIL: TestZombieSessionClosedViaOfficialAPI (6.24s)
    sched_zombieclose_accept_test.go:142: bridge sched close-zombies failed: exit status 2
        flag provided but not defined: -apply
        Usage of sched close-zombies:
          -agent string
            	agent 类型 (default "claude")
          -config string
            	后端配置文件
          ...
FAIL
FAIL	github.com/stickland1101/bridge/cmd/bridge	6.255s
```

（首轮命令尚未实现 `close-zombies` 分派，落入通用 sched flag 解析；修后通过见下。）

## 修后 PASS 与相关测试

```text
$ go test ./cmd/bridge -run TestZombieSessionClosedViaOfficialAPI -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	2.017s
EXIT=0

$ go test ./internal/sched -count=1
ok  	github.com/stickland1101/bridge/internal/sched	3.149s
EXIT=0

$ go test ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	37.189s
EXIT=0

$ go build ./...
EXIT=0

$ go vet ./internal/sched ./cmd/bridge
EXIT=0
```

新增单测覆盖（`internal/sched/zombieclose_test.go` 11 个、`codegapi_zombie_test.go` 3 个）：
收口停长僵尸、活连接跳过、转录增长跳过、转录最近写入跳过、conversation 太新跳过、
转录缺失跳过、dry-run 不改状态、连接列表/快照错误 fail-closed、非 in_progress 跳过、
`max-close` 上限与最旧优先、update 报错降级 warning、`ListAllConversations` 鉴权与
camelCase 请求体/`null` 拒绝/`UpdateConversationStatus` 错误传播。

## 冒烟（真实运行修改后的模块与接口）

按 2026-12-18 冒烟要求，两个修改模块（`internal/sched` + `cmd/bridge`）均通过
`bridge` 真实二进制启动并跑关键路径，使用本地 httptest/fixture 替身（控制面
codeg-server 不在本 executor 可达范围），无生产写入。

- 模块：`internal/sched`（`CloseZombieSessions`/`CodegHTTPAPI`）+ `cmd/bridge`
  （`sched close-zombies` CLI/审计写入）
- 环境：临时 `HOME`，夹具转录
  `.../acp-transcripts/pi-remote/smoke-ext-5663.jsonl`（mtime 2026-12-16 23:37:46Z）；
  Python 标准库假 codeg server 监听 `127.0.0.1:38663`，要求 dummy Bearer token。
- 精确命令（dummy token，非真实凭据）：

```bash
$ go build -o /tmp/lane-zombie/bridge-smoke ./cmd/bridge
$ HOME=/tmp/lane-zombie/smoke-home CODEG_TOKEN=<dummy> CODEG_HOST=127.0.0.1 \
  CODEG_PORT=38663 BRIDGE_STATE_DIR=/tmp/lane-zombie/smoke-home/.local/state/bridge \
  /tmp/lane-zombie/bridge-smoke sched close-zombies \
  -allow-short-window -sample-window 100ms
$ HOME=/tmp/lane-zombie/smoke-home CODEG_TOKEN=<dummy> CODEG_HOST=127.0.0.1 \
  CODEG_PORT=38663 BRIDGE_STATE_DIR=/tmp/lane-zombie/smoke-home/.local/state/bridge \
  /tmp/lane-zombie/bridge-smoke sched close-zombies -apply \
  -allow-short-window -sample-window 100ms
```

- 去标识化原始结果：

```text
--- dry-run ---
zombie-close: candidates=1 closed=0 would_close=1 verified=0 dry_run=true skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  dry-run conversation=5663 status=in_progress->cancelled age=108907s agent=custom:pi-remote branch=smoke/fixture transcript_bytes=45 reason=all zombie criteria met; would cancel via /api/update_conversation_status
DRY_RC=0
--- apply ---
zombie-close: candidates=1 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  cancelled conversation=5663 status=in_progress->cancelled age=108907s agent=custom:pi-remote branch=smoke/fixture transcript_bytes=45 reason=zombie: stalled + transcript non-growing + no live connection
APPLY_RC=0
--- fake server state ---
{"updates": [{"conversationId": 5663, "status": "cancelled"}], "status": "cancelled"}
```

- 审计文件 `.../zombie-closeout.jsonl` 产生两行（dry-run 与 apply），均含
  `"event":"zombie-close"`、`"conversation_id":5663`；apply 行含
  `"result":"cancelled"`、`"status_before":"in_progress"`、`"status_after":"cancelled"`。

## 5663 / 5699 当前处置

**截至 2026-12-18 04:22 UTC 控制面旧审计产物（`/tmp/p5.out`）的只读证据：**

| id | folder | status | agent | branch | transcript bytes | last update | stale | 备注 |
|----|--------|--------|-------|--------|------------------|-------------|-------|------|
| 5663 | 74 | `in_progress` | `custom:pi-remote` | `fix/cred-multirepo-gpt62sol-20261216` | 14,600,894 | 2026-12-16 23:37:46 | 2204.5m | STALE 清单，`toolInc=28`；旧审计无活连接 |
| 5699 | 74 | `in_progress` | `custom:pi-remote` | `fix/capmint-acp-remote-placement-20261216` | 8,037,088 | 2026-12-16 23:33:54 | 2208.4m | STALE 清单，`toolInc=11`；旧审计无活连接 |

- 本 lane **未改 5663/5699 的线上状态，也未直接改 DB**：控制面 shell 工具
  (`workspace_control_bash`) 不在本 lane `tools/list` 中，且 codeg-server 不在本
  executor 运行，无法从本环境调用控制面 codeg API 做实时复核。
- 因此本报告的处置是：**收口能力已完成并验证，线上 5663/5699 的最终 cancelled
  状态留给主会话按下列精确步骤执行/核验**。

主会话在控制面部署本分支二进制（`/usr/local/bin/bridge` 或对应发布流程）后：

```bash
# 1) 只读 dry-run，核对 5663/5699 是否仍是 zombie 候选（不写状态）
bridge sched close-zombies -json

# 2) 检查 zombie-closeout.jsonl 中 conversation_id=5663/5699 的 action 为 dry-run
#    （status in_progress、age>=6h、transcript 双快照不增长、无活连接）
tail -n 5 ~/.local/state/bridge/zombie-closeout.jsonl

# 3) 确认后再真正收口（默认单次最多 5 条；更新后自动回读 cancelled 校验）
bridge sched close-zombies -apply -json

# 4) 复核：再次 dry-run 应不再把二者列为候选；审计 JSONL 应出现
#    event=zombie-close、conversation_id=5663/5699、result=cancelled、verified>=1
bridge sched close-zombies -json
```

- 预期成功结果（dry-run 见 5663/5699 actions；apply 见
  `closed=2`、`verified=2`，或若只剩 1 条则为 `closed=1`、`verified=1`）。
- 失败处理：若线上 codeg 版本无 `/api/update_conversation_status` 端点，命令会
  fail-closed 报 HTTP 404/4xx，不会改任何状态；此时需主会话确认并升级 codeg 或
  提供端点版本，再重跑步骤 1-4。若列表/连接快照读失败或会话仍增长/有活连接，命令
  会跳过并记 warning，不会误杀。
- 鉴权：`NewCodegAPI` 优先环境变量 `CODEG_TOKEN`，其次
  `<home>/codeg/.env` 或 `/home/collin/codeg/.env`；`CODEG_HOST/CODEG_PORT`
  默认 `127.0.0.1:3080`。

## 新问题

无。

## 未部署/未回测声明

本分支仅推送自身 `fix/zombie-session-close-20261218`，未合并 main/beta、未部署；
以上 PASS 与冒烟结果均为本 lane 隔离 worktree + 本地 fixture/fake codeg 的结果，
不声称已在线上 codeg 或 5663/5699 上回测。

ZOMBIE-SESSION-CLOSE-DONE
