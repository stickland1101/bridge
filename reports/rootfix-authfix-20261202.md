# ROOTFIX-AUTHFIX：dash 鉴权口令改走文件注入（2026-12-02）

- 分支：`rootfix-authfix-20261202`
- 基线：`c36dcf0`（origin/main，动手前 `git ls-remote` 核实 HEAD 与本地一致）
- 部署：**未部署、未拉镜像、未重启任何容器**；由监督按新方式重新部署并核实进程参数面。

## 问题

`bridge-dash-tasks` 容器的 entrypoint 把凭据文件内容拼进命令行：

```sh
set -- "$@" -auth "$(cat "$auth_file")"
```

于是口令明文出现在 `ps` / `docker top` 的进程参数里（同一 uid 可见）。
`mcp-bridge`（`-secret-file`）、`a2a-server`（`-bearer-token-file`）早已是文件注入，
dash 是唯一例外。

## 代码改动

`cmd/bridge/dash.go`

- 新增 `-auth-file PATH`：文件内容 `user:pass`（去首尾空白），权限必须 0600；
  组/其他位有任何权限（0644/0640/0604 …）直接拒绝启动，错误信息只含路径与权限位。
- `-auth` 保留兼容，help 标注已废弃；显式使用时 stderr 告警“口令会出现在 ps/argv”。
- 两者同时给出：`-auth-file` 优先，stderr 提示覆盖（不回显任何值）。
- 文件缺失/是目录/为空/无冒号：`参数非法: …` 后 exit 2。
- 生效凭据统一进 `dash.Options.Auth` / `col.Handler()` / 管理员回退单账号，行为不变。
- 新增 `resolveDashAuth(inline, file)`，参数校验与读取集中在一处。

`cmd/bridge/main.go`：usage 的 `bridge dash` 一行改为 `[-auth-file PATH]`。

## 部署面改动

| 文件 | 改动 |
|---|---|
| `deploy/docker/entrypoint-dash-tasks.sh` | 只传 `-auth-file "$auth_file"`；文件缺失时告警并以无认证（仅回环）启动；权限非 0600 先告警（dash 随后拒绝）；支持 `BRIDGE_BIN`/`BRIDGE_STATE_DIR`/`BRIDGE_CONFIG` 覆盖以便测试 |
| `deploy/dash-tasks-keepalive.sh` | 启动参数由 `-auth "$(cat …)"` 改为 `-auth-file "$AUTH_FILE"`；`status` 探测不再用 `curl -u "$(cat …)"`（会进 argv），改为经 stdin 传 `curl -K -` 配置 |
| `deploy/docker/compose.control.yml` | 仅注释：说明 dash-tasks 凭据由 entrypoint 以 `-auth-file` 注入、口令不进 argv；dash-tasks 服务本体不变（仍走 entrypoint，无内联口令） |
| `deploy/docker/README.control-compose.md` | 密钥章节补充 `-auth-file` 约定、0600 拒绝规则与轮换命令 |
| `deploy/systemd/bridge-dash.service` | 注释改为优先 `-auth-file`，说明 `-auth` 已废弃 |
| `README.md` | dash 用法改为 `-auth-file`；运维段补充凭据只传路径与轮换命令 |

## 消费方结论：人手输（不轮换）

- 仓库内没有任何客户端消费 `dash-tasks.auth`：`ui-proxy` 只代理 codeg 3080，
  其自身凭据走 `BRIDGE_UI_AUTH` 环境变量，与 dash 的 8767 无关；没有脚本/服务
  自动向 8767 注入 Authorization。
- 控制面实测（2026-12-02）：`127.0.0.1:8767` 无任何 established 连接；
  无凭据访问返回 `401`，带文件里的凭据访问 `/api/tasks` 返回 `200`（值未打印）。
- 对外入口 `https://bridge-dash.uglycat.cc/` 的 401 响应头是
  `WWW-Authenticate: Basic realm="bridge dash"`，即**由 dash 自己发起挑战**，
  边缘层（Cloudflare/nginx）不自带 basic auth、也不代填凭据；凭据由人在浏览器输入。
- 因此本次**保持现值、不轮换**，只改注入方式（文件 → 仅传路径）。
- 轮换方法（用户自取，值只落文件，勿贴聊天/工单；面板重启后生效）：
  ```bash
  umask 077
  python3 -c 'import secrets; print("collin:" + secrets.token_urlsafe(24))' \
    > ~/.local/state/bridge/dash-tasks.auth
  chmod 0600 ~/.local/state/bridge/dash-tasks.auth
  # compose 部署：
  sudo docker compose -f deploy/docker/compose.control.yml up -d --no-deps dash-tasks
  # 宿主 keepalive 部署：
  deploy/dash-tasks-keepalive.sh stop && deploy/dash-tasks-keepalive.sh
  ```
  文件路径：`~/.local/state/bridge/dash-tasks.auth`（容器内同路径，经 state volume 挂入）。

## 清扫清单（部署脚本 / compose 中以命令行参数传密钥的模式）

控制面 `ps` 全量核对（本机无 docker CLI / docker socket，ps 与 docker top 看到的是
同一参数面）：仅 `bridge-dash-tasks` 进程带 `-auth <值>`，其余无口令参数。
未打印任何值。

| 位置 | 模式 | 处置 |
|---|---|---|
| `deploy/docker/entrypoint-dash-tasks.sh` | `-auth "$(cat …)"` | **已改** `-auth-file` |
| `deploy/dash-tasks-keepalive.sh` | `-auth "$(cat …)"`；`curl -u "$(cat …)"` | **已改** `-auth-file` + `curl -K -`（stdin） |
| `deploy/docker/compose.control.yml` dash-tasks | 无内联口令（走 entrypoint） | 保留，补注释 |
| `mcp-bridge`（compose） | `-secret-file` | 已是文件注入，保留 |
| `a2a-server`（compose + entrypoint） | `-bearer-token-file`；entrypoint 对 `-bearer-token` 明文给告警 | 已是文件注入，保留 |
| `executor/relay`（entrypoint-*.sh、colab-relay.sh、policy json） | `-token-env NAME` / 策略 `token_file` | 只传环境变量名/文件路径，保留（值在 env 或文件，不在 argv） |
| `ui-proxy`（entrypoint-ui-proxy.sh、ui-proxy-keepalive.sh） | `BRIDGE_UI_AUTH` 环境变量（读 0600 文件） | 不在 argv；保留。同 uid 可读 `/proc/<pid>/environ`，如需彻底消除可后续给 ui-proxy 加 `-auth-file`（本次文件域外，未改） |
| `deploy/install-binary.sh --token` | 安装时一次性参数 | 保留：仅安装瞬间出现在调用者 argv，落盘到 `/opt/bridge/bridge.env`（0600），不进 unit/常驻进程参数 |
| `deploy/probe/workspace-mcp-probe.py --token` | 固定占位串 | 保留：非真实密钥 |
| `codeg-mcp` / `codeg-mcp-workspace` 的 `--token` | 外部 codeg 协议要求（由 codeg-mcp-relay 拉起） | 保留：非本仓库部署面密钥（每会话 delegation token）；relay 日志已做 `<redacted>` |
| `*.env.example` | `RELAY_TOKEN=` / `BRIDGE_TOKEN=` 占位符 | 保留：示例占位，非真实值 |

## 测试

```
go test ./...    # go1.27.4，全绿；TestNewRelayGroupErrors 本次未出现失败
```

新增用例：

- `cmd/bridge/dash_auth_test.go`：文件读取/去空白、`-auth-file` 优先于 `-auth`、
  `-auth` 回退、缺失/目录/空/无冒号、0644/0640/0604 权限拒绝、错误信息不泄漏口令、
  符号链接按目标权限拒绝。
- `cmd/bridge/dash_deploy_test.go`：entrypoint 只传路径且 argv/日志无口令、
  0644 时告警、缺文件时降级无认证、启动与 status 脚本不再内联凭据、
  compose 的 dash-tasks 仍由 entrypoint 启动且不内联 `-auth`。

## 部署提醒（监督执行）

1. 重建 control 镜像（含新 `bridge` 二进制）后 `up -d --no-deps dash-tasks`；
2. 核实 `ps` / `docker top` 只见 `-auth-file /home/bridge/.local/state/bridge/dash-tasks.auth`；
3. 浏览器带原凭据访问 8767 应仍为 200；`dash-tasks-keepalive.sh status` 应 `api=ok`。
