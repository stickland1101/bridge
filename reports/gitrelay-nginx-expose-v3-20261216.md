# gitrelay nginx 443 暴露结算报告（GITRELAY-NGINX-EXPOSE-V3-DONE）

- lane_id: `lane-gitrelay1736`
- 分支: `fix/gitrelay-nginx-expose-v3-20261216`
- 目标: `beta`（merge_ref）
- marker: `GITRELAY-NGINX-EXPOSE-V3-DONE`
- 基线 beta: `5e7daa33caee2ed50500a3c39bbfb2ff5e662ac5`
- 代码/测试/文档 head（本报告提交前）: `542a815`
- 隔离目录: `/tmp/lane-gitrelay1736/bridge`（会话专属）
- 约束: 未部署、未重启、未改控制面配置；未直推 `main`；未匿名克隆私仓；未打印 token。

## Gate0

- hostname: `e16d48fb777f`（12 位 hex，**不单独作为沙箱证明**）。
- 正面证据: `/work` 存在且可写，`df /work` 可用约 `108G`（>= 20G），root 运行。
- 本次会话中途发生网关错误/会话迁移，迁移后的 `/tmp` 是新的，之前的 lane
  worktree 不在磁盘上。按“以磁盘现状为准”重新核验环境并重建工作目录。
- `/work/bridge` 不存在（无 `.git`），按空仓 fallback：**不**直接 blocked，
  在 `/tmp/lane-gitrelay1736/` 内经 `cred-git-helper` 通路克隆目标仓 `beta`；
  未匿名直连 GitHub、未 fresh clone 到 `/work` 冒充预置。
- 克隆方式: `git init` + broker-form origin
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  + `git fetch --filter=tree:0 --no-tags origin '+refs/heads/beta:refs/remotes/origin/beta'`
  + 从 `origin/beta` 建分支。`beta` 实测 `5e7daa3`。

## 审计结论

- `internal/credbroker/gitrelay.go` 已实现 smart-HTTP（`info/refs`、
  `git-upload-pack`、`git-receive-pack`），capability 鉴权在 broker 内：Bearer
  或 Basic（密码为 `cbt_...`），按 repo/op/ref_allow 授权，上游密钥只在出站 hop
  注入。
- `internal/credbroker/server.go` 的数据面同时接受 `/v1/git/...` 和
  `/v1/cred/v1/git/...`（后者先剥 `DataPathPrefix`）。
- 缺口在边缘：`deploy/watchdog/canonical/code.stickland.top` 原来只有
  `/v1/cred/` location，没有独立的 `/v1/git/` location。broker 本身已支持该前缀，
  所以这是纯 ingress 配置修复，无需改 broker 二进制或下发密钥。

## 本分支变更

| 文件 | 变更 |
|---|---|
| `deploy/watchdog/canonical/code.stickland.top` | `:80`/`:1443` 各增加 `/v1/git` 308 与 `/v1/git/` → `127.0.0.1:18996`；独立 `git_data`/`git_conn` 限流（429）；流式、3600s 超时；CF ingress 注释同步为 `^/v1/(?:cred|git)(?:/.*)?$` |
| `deploy/test_cred_ingress_config.py` | 契约测试同时校验两种前缀、限流 zone、429、流式、无 `Authorization` 改写；新增缺 git 路由/缺限流/鉴权改写 mutation |
| `internal/credbroker/server.go` | 命名常量 `GitPathPrefix = "/v1/git/"`，mux 与测试共用 |
| `internal/credbroker/ingress_test.go` | 真实 git `ls-remote` 走 `/v1/git/` 与 `/v1/cred/v1/git/`；Bearer + Basic；转义 entry + 多段 entry；无 token 两种前缀均 401 + Basic challenge |
| `docs/gitrelay-nginx-expose-v3-20261216.md` | 路由/鉴权设计、部署顺序、fresh 租约回测、回滚 |

## 路由与鉴权设计

- 边缘两条别名都指向 loopback broker，路径原样转发（无 URI 的
  `proxy_pass`），保留 `%2F` entry 分隔：
  - `https://code.stickland.top/v1/git/<entry>/<owner>/<repo>.git`
  - `https://code.stickland.top/v1/cred/v1/git/<entry>/<owner>/<repo>.git`（兼容）
- nginx 不添加/不改写/不记录 `Authorization`；capability 由 broker 判定。
- 无/坏 token → broker `401`（`WWW-Authenticate: Basic`）；策略拒绝 → `403`。
- 1443 仍只绑 `127.0.0.1`，443 由 stream 层持有；本次不碰绑定与控制面。

## 测试结果

环境: `go1.27.5 linux/amd64`，`GOTOOLCHAIN=local`。

### 1. nginx ingress 契约（Python）

```bash
python3 deploy/test_cred_ingress_config.py
```

结果: `Ran 6 tests ... OK`（含 canonical contract 与全部 mutation）。

### 2. 目标 Go 用例

```bash
go test ./internal/credbroker \
  -run 'TestDataPlaneIngressPrefix|TestGitDataPlanePrefixes' -count=1 -v -timeout 600s
```

结果（rc=0）:

```text
--- PASS: TestDataPlaneIngressPrefix (0.08s)
--- PASS: TestGitDataPlanePrefixes (0.15s)
    --- PASS: TestGitDataPlanePrefixes/direct_escaped_bearer
    --- PASS: TestGitDataPlanePrefixes/prefixed_escaped_basic
    --- PASS: TestGitDataPlanePrefixes/direct_multi-segment_bearer
ok  github.com/stickland1101/bridge/internal/credbroker
```

### 3. 相关包全测 + build

```bash
go test ./internal/credbroker ./internal/credtools ./internal/credgate ./cmd/bridge \
  -count=1 -timeout 900s
go build ./...
```

结果（rc=0）:

```text
ok  github.com/stickland1101/bridge/internal/credbroker  88.198s
ok  github.com/stickland1101/bridge/internal/credtools    0.117s
ok  github.com/stickland1101/bridge/internal/credgate     0.024s
ok  github.com/stickland1101/bridge/cmd/bridge           30.221s
BUILD_OK
```

## 部署后 fresh 租约 clone beta 回测

完整步骤见 `docs/gitrelay-nginx-expose-v3-20261216.md` §6；最短路径：

1. 控制面先部署本分支的 nginx canonical（三处 byte-for-byte）并 `nginx -t` +
   reload；本报告不执行。
2. 无 token 请求
   `/v1/git/git%2Fgithub/stickland1101/bridge.git/info/refs?service=git-upload-pack`
   必须 `401` + Basic challenge（不是 404/302/CF 登录页）。
3. 新租约内用 helper 单分支显式 refspec、`tree:0` fetch `beta`：
   `git fetch --filter=tree:0 --no-tags origin '+refs/heads/beta:refs/remotes/origin/beta'`，
   核对 `HEAD` == `git ls-remote origin refs/heads/beta`。
4. 对 `/v1/cred/v1/git/...` 只做 `ls-remote`，确认两种前缀返回同一 `beta` OID。
5. 核对 broker audit/nginx log 有 allow/deny 记录且无 token；失败时按 404
   （nginx 未部署）、401（token/helper）、403（repo/ref 策略）分层定位。

## 推送与核验

- 计划: 推送本分支到 `refs/heads/fix/gitrelay-nginx-expose-v3-20261216`，再以
  fast-forward 合入 `refs/heads/beta`（capability 的 `merge_ref` 允许）。
- 推送后必须用 `git ls-remote` 复核远端分支 head 与本报告 marker；最终 head 与
  beta 合入结果在 `lane_notify done` 中给出（若工具可用）。

## 新问题

1. **会话迁移丢失旧 `/tmp` 工作区（已恢复）**：前一轮网关错误后会话迁到新容器，
   `/tmp/lane-gitrelay1736` 消失，之前未提交的编辑不在磁盘。已按磁盘现状重新克隆
   `beta` 并重做全部变更；最终内容以本分支提交为准。影响仅为本轮重复劳动，无代码
   遗留。建议 executor：迁移后先核验 `/tmp` 与 `/work` 现状，再继续。
2. **lane_notify MCP 工具在迁移后的会话不可用**：当前工具集只有文件/bash/edit/write，
   没有 `mcp__codeg_mcp__lane_notify`，`bridge` CLI 也没有 notify 子命令。因此无法按
   规则发 blocked/milestone/done 消息；本报告与分支 marker 作为结算载体。建议控制面
   重新挂载 codeg MCP 或提供 CLI 通知入口。
3. **生产 nginx 是否已同步 canonical 未在本 lane 验证**：本 lane 不允许改控制面配置；
   仓库 canonical 已含 `/v1/cred` 与 `/v1/git`，但线上是否 byte-for-byte 一致需部署时
   核对。这不是代码缺陷，是部署步骤。
4. 除上述外，无其他新问题。
