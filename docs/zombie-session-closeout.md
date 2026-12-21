# 僵尸会话安全收口（`bridge sched close-zombies`）

2026-12-18：PLAN DB 中 `5663` / `5699` 停在 `in_progress` 约 36 小时，转录双快照
不增长，且 `acp_list_connections` 没有任何活连接；`codeg_sessions` 没有 cancel
子命令。旧的 `sched reap` 只处理仍在连接表里的连接，对这类"会话行还在
`in_progress`、连接早已消失"的僵尸够不着。

本命令通过 codeg **官方 HTTP API** `POST /api/update_conversation_status`
（`{"conversationId": <id>, "status": "cancelled"}`）收口，**不直接改 SQLite**。

## 判定条件（全部满足才收口）

1. `conversation.status == "in_progress"`；
2. `updated_at` 已停长 `>= -stalled-min-age`（默认 6h，下限 1h）；
3. 转录文件存在（`<codeg acp-transcripts>/<registry-id>/<external_id>.jsonl`），
   且 mtime 也已停长 `>= -stalled-min-age`（最近还在写说明 agent 可能只是 DB 行旧，
   跳过）；
4. 间隔 `-sample-window`（默认 30s，下限 1s）的两次 `stat` 中，文件大小与 mtime
   完全不变（双快照未增长；增长即跳过）；
5. `acp_list_connections` 中没有任何连接绑定到该 conversation（无活连接）；
   任何连接快照读失败都整体 fail-closed，不进入收口。

任一信息缺失（API 错误、转录缺失/不可读、时间缺失）都跳过并记 warning。
默认 **dry-run**；单次最多收口 `-max-close`（默认 0=不限，可显式设正整数上限）条；更新后回读 `cancelled`
校验；每次运行写审计 JSONL（默认 `<BRIDGE_STATE_DIR|~/.local/state/bridge>/zombie-closeout.jsonl`）。

## 用法

```bash
# 1) 只读盘点（默认 dry-run，不调用 update）
bridge sched close-zombies

# 2) 确认 actions 中 5663/5699 为 dry-run 后再实际收口
bridge sched close-zombies -apply

# 3) 机器可读 + 自定义参数（测试/夹具可用 -allow-short-* 放宽下限）
bridge sched close-zombies -apply -json             # 默认不限条数
bridge sched close-zombies -apply -json -max-close 5 # 可选显式上限
```

codeg 鉴权沿用现有 `sched.NewCodegAPI`：优先 `CODEG_TOKEN`，其次
`<home>/codeg/.env` 或 `/home/collin/codeg/.env`；`CODEG_HOST` / `CODEG_PORT`
（默认 `127.0.0.1:3080`）。若线上 codeg 版本没有
`/api/update_conversation_status` 端点，命令会 fail-closed 报 HTTP 404，不会改库。

## 截至 2026-12-18 04:22 UTC 审计快照（控制面旧产物 `/tmp/p5.out`）

| id | folder | status | agent | branch | transcript bytes | last update | stale | live conn |
|----|--------|--------|-------|--------|------------------|-------------|-------|-----------|
| 5663 | 74 | in_progress | custom:pi-remote | fix/cred-multirepo-gpt62sol-20261216 | 14,600,894 | 2026-12-16 23:37:46 | 2204.5m | 未发现（旧审计无活连接；现网需再跑 dry-run 复核） |
| 5699 | 74 | in_progress | custom:pi-remote | fix/capmint-acp-remote-placement-20261216 | 8,037,088 | 2026-12-16 23:33:54 | 2208.4m | 同上 |

本分支未部署到控制面，且本 lane 无法访问控制面 codeg API；5663/5699 的**现网
收口尚未执行**。主会话部署/携带新二进制后，按上面 1→2 步先 dry-run 核对再 `-apply`，
以 dry-run/apply 的审计行作为最终处置凭据。
