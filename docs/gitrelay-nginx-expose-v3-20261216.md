# gitrelay 经 nginx 443 暴露：`/v1/git/` + capability 鉴权

- Lane: `lane-gitrelay1736`
- Branch: `fix/gitrelay-nginx-expose-v3-20261216`
- Marker: `GITRELAY-NGINX-EXPOSE-V3-DONE`
- 基线: `beta` @ `5e7daa33caee2ed50500a3c39bbfb2ff5e662ac5`
- 约束: 本分支只改仓库内代码/配置/测试/文档；不部署、不重启、不改控制面。

## 1. 审计结论

broker 的 git smart-HTTP 数据面在 `internal/credbroker/gitrelay.go`，由
`internal/credbroker/server.go` 挂到数据面 mux：

| 路径 | 处理 |
|---|---|
| `/v1/git/<entry>/<owner>/<repo>.git/...` | `GitRelay`（直接前缀） |
| `/v1/cred/v1/git/<entry>/<owner>/<repo>.git/...` | 同一 `GitRelay`（兼容别名；`DataPathPrefix` 先被剥掉） |

`/v1/git/` 在 broker 里**本来就有**，缺的是公网 443 边缘的这一跳：仓库 canonical
nginx 只写了 `/v1/cred/`，没有独立的 `/v1/git/` location。因此本修复是纯 ingress
配置 + 契约测试，不需要改 broker 二进制，也不需要把真实上游密钥下发到 lane。

## 2. 路由设计

`deploy/watchdog/canonical/code.stickland.top` 的 `:80` 与 `:1443` 两个 server block
现在各有两组数据面 location：

```text
https://code.stickland.top/v1/cred/...  -> 127.0.0.1:18996   (凭据签发 + 兼容 git 路径)
https://code.stickland.top/v1/git/...   -> 127.0.0.1:18996   (git smart-HTTP 专用)
https://code.stickland.top/v1/git       -> 308 /v1/git/
https://code.stickland.top/v1/cred      -> 308 /v1/cred/
```

要点：

- `proxy_pass http://127.0.0.1:18996;` **不带 URI 部分**：路径原样转发，保留 git 的
  `%2F` entry 分隔（例如 `git%2Fgithub`），也保留 nginx 已规范化的路径。
- 不 strip 前缀。broker 的 `stripDataPrefix` 只处理 `/v1/cred`；`/v1/git` 由数据面
  mux 直接匹配。两种拼写最终进同一个 `GitRelay`。
- `proxy_request_buffering off` + `proxy_buffering off`：大 push / packfile 流式转发。
- 超时 3600s，允许长 clone/fetch；独立 `git_data` / `git_conn` 限流（50r/s，
  burst 120，40 连接，超限 429），避免 git 流量挤占凭据签发。
- 443 仍由 nginx stream 层持有；http 层只监听 `127.0.0.1:1443 ssl proxy_protocol`。
  本修复不碰 1443 绑定，也不改控制面。

外网 Cloudflare ingress 的等价 path 已同步为 `^/v1/(?:cred|git)(?:/.*)?$`，仍指向
`http://127.0.0.1:18996`，不 rewrite。

## 3. 鉴权设计

鉴权不在 nginx 做，仍在 broker 的 capability 层：

1. git 客户端带 capability token（`cbt_...`）：
   - `Authorization: Bearer cbt_...`，或
   - HTTP Basic，用户名任意、密码为 `cbt_...`（git credential helper 的形态）。
2. `GitRelay.tokenFromRequest` 提取 token，broker 查 capability：repo 绑定、op
   （fetch/push）、`ref_allow`、过期/撤销状态都在这里判定。
3. 上游 GitHub/CNB 凭据只由 broker 在出站 hop 注入；lane 只拿到 capability token，
   nginx 不添加、不记录、不改写 `Authorization`。
4. 无 token/坏 token → broker 自己回 `401`（`WWW-Authenticate: Basic`）；策略拒绝 →
   `403`。不要把 Cloudflare Access 放在这条路径上，否则 git 会收到登录页而不是
   401/403。

## 4. 变更清单

| 文件 | 变更 |
|---|---|
| `deploy/watchdog/canonical/code.stickland.top` | 两个 server block 增加 `/v1/git` 308 与 `/v1/git/` 数据面 location；新增 git 限流 zone；同步 CF ingress 注释 |
| `deploy/test_cred_ingress_config.py` | 契约测试覆盖两种前缀、两组 zone、429、流式、无 Authorization 改写；新增缺 git 路由/缺限流/鉴权改写 mutation |
| `internal/credbroker/server.go` | 命名常量 `GitPathPrefix = "/v1/git/"`，mux 与测试共用同一拼写 |
| `internal/credbroker/ingress_test.go` | 真实 git `ls-remote` 经 `/v1/git/` 与 `/v1/cred/v1/git/` 两种前缀；Bearer + Basic；转义 entry 与多段 entry；无 token 均 401 |

## 5. 部署顺序（由控制面执行，不在本 lane）

1. 先同步 nginx：把本分支的 `deploy/watchdog/canonical/code.stickland.top` 放到
   控制面的 canonical 三处（仓库、`/opt/canonical/`、`/etc/nginx/sites-available/`；
   config-guard 会按 byte-for-byte 比较），`nginx -t` 后 reload。
2. broker 不需要为新前缀升级；生产 broker 已有的 `/v1/git/` 路由即可被 nginx 转发。
3. 如需让 helper 直接生成 `/v1/git/...` 形式的 insteadOf，可把 lane 的
   `BRIDGE_CRED_URL` 设为裸源（`https://code.stickland.top`）；保持
   `https://code.stickland.top/v1/cred` 时 helper 继续生成兼容的
   `/v1/cred/v1/git/...`。两种形式都应可达。

## 6. 部署后 fresh 租约 clone beta 回测

在一个**新签发**的 lane 租约里按顺序执行（不打印 token）：

```bash
# 0) 只读确认：无 token 必须 401，且 challenge 是 Basic
curl -sS -o /dev/null -w '%{http_code}\n' \
  'https://code.stickland.top/v1/git/git%2Fgithub/stickland1101/bridge.git/info/refs?service=git-upload-pack'
# 期望 401（不是 404/302/200）

# 1) 直接 /v1/git 前缀，单分支显式 refspec，tree:0
cd /tmp/lane-<lane_id>
git init -q backtest && cd backtest
git remote add origin \
  'https://code.stickland.top/v1/git/git%2Fgithub/stickland1101/bridge.git'
git fetch --filter=tree:0 --no-tags origin \
  '+refs/heads/beta:refs/remotes/origin/beta'
git checkout -q -b backtest-beta refs/remotes/origin/beta
git rev-parse HEAD
git ls-remote origin refs/heads/beta

# 2) 兼容别名应与上一步同一 head（只做 ls-remote，不再 clone）
git ls-remote \
  'https://code.stickland.top/v1/cred/v1/git/git%2Fgithub/stickland1101/bridge.git' \
  refs/heads/beta

# 3) 失败面：不带 capability 的 clone 必须在 info/refs 就被 401 拒绝，
#    不能重定向到 GitHub，也不能要求 CF 登录。
```

通过标准：

- 步骤 0 为 `401`，响应头含 `WWW-Authenticate: Basic`；
- 步骤 1 fetch/clone 成功，`HEAD` 与 `ls-remote` 的 `beta` 一致；
- 步骤 2 两种前缀返回同一 `beta` OID；
- broker audit 有对应 allow/deny 记录，日志与 nginx access log 不出现 token；
- 若步骤 1 失败：先看 nginx 是否 404（location 未部署）或 401（token/helper），
  再看 broker 403（repo/ref 策略），不要把 CF Access 放到路径上。

## 7. 回滚

只需回滚 nginx canonical 并 reload；broker 与 lane 二进制未改。旧的
`/v1/cred/v1/git/...` 路径在回滚后仍可用。
