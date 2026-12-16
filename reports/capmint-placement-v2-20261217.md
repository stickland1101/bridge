# Capability placement v2（2026-12-17）

目标：同一任务的首次放置、重试和迁移都使用目标仓的 exact-repo capability；每次签发仍绑定所选放置租约。此 lane 不部署、不重启、不修改 insteadOf/refresh 注入。

## 起点证据

- 执行端 `1027dd293406`，`/.dockerenv` 和 `/work` overlay 均存在；约 106 GiB 可用。`/work/bridge/.git` 与 GitHub `insteadOf` 均缺失。使用仅此会话的 broker rewrite 和隔离 partial clone，基线 `a25c80792c9c1c192459c2d7d9f36fec0c833e28`。
- 修复前，同一已派发 capability 经 broker 查询 `refs/heads/main`：`bridge` 返回 `a25c807`，`colab-lab`、`one-agent`、`newapi` 均返回 HTTP 403（Git rc=128）。没有在这三个仓执行写入。

## 新问题

- 基线共享默认 ref policy 含 `investigate/*`，lease 的空 grants 会继承父权限；该路径不能作为这次 dispatch 的安全默认值。
- 正常远端启动先放置并签发，再收到 ACP `session/new`；若进程 `-cwd` 只是占位，启动时不能依赖稍后才到的 `params.cwd` 作目标仓证明。
- 签名路由前，通用代理按连接换租，健康快照和 sticky trace 不能保证 PUT、checkout 探针和 WebSocket 落在同一租约。旧 gate 还在签发/上传私有 env 前探测 origin，workspace 归档又不含 `.git`。影响是下发丢失或误判认证；runner 应使用同一签名落点，先下发本次票，再做受认证的 origin 探针，缺 checkout 时保留明确的就绪失败。
- 网关中断、租约迁移后，未提交的 runner 草稿和旧隔离目录未保留。当前 `65075eb6c129` 有容器标记，`/work`、`/tmp` 均为 overlay（107 GiB 可用），无 `/work/bridge/.git`、无 GitHub rewrite；认证 `/v1/capability/self` 返回 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。隔离树由认证远端恢复，不把丢失的草稿算作交付。后续按块推 checkpoint。
- `lane_notify blocked` 未送达：`/tmp/.pi/mcp.json` 的 `/usr/local/bin/codeg-mcp` 启动报 `ENOENT`。影响是本轮无新的 inbox 回执；按 `docs/lane-notify-inbox.md` 在此记录，请 keeper 核查迁移后的 wrapper 下发。最后已知回执为 seq 9 `CAPMINT-V2-0349-TRANSPORT-VERIFIED`（`milestone`）。

## 已恢复的检查点

- Broker：`178579487a5cacc9b84060ba423b68c57d77f951`（exact repo 和落点签发）。历史实跑 `go test ./internal/credbroker -run 'Placement' -count=1` 通过。
- Transport：`e41a88996639b8d9dde3740ef4c19f356f978eb2`（签名 backend/lease 约束）。本轮通过认证 `git ls-remote` 从该头恢复。历史测试日志有 `internal/server` `ok`；摘录没有完整命令，本轮会重新回归。
- 现网仍只实证旧 `bridge` 票；另三仓曾返回 `repo-not-allowed`。此记录不表示新票的四仓 clone、`fix/*` push 或迁移已经验收。
