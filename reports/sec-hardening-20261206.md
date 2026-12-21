# bridge 安全加固 lane（2148 重派·实施）— 2026-12-06

状态：**PARTIAL**（仓库/分支侧 4/4 完成并回归通过；宿主部署侧 3 项按既有约定留给监督轮，
详见 §5/§6。终稿 marker 在文末。）

- 远端（**显式给定，不从租约文件推断**）：`https://github.com/stickland1101/bridge.git`
- 分支：`sec-hardening-20261206`（基于 `origin/main`；**不合入 main**）
- 基线：`origin/main = f0f697a`（Gate0 时为 `18e733aa…`；开工后并行 MEM-1 lane
  合入 main，本分支已 clean rebase 到新 main，见 §0/§3）
- 前序 lane：`sec-hardening-20261202`（tip `ca94836`，已随合并提交 `931e7c6` 进入 main）
- 参考报告：`reports/security-hardening-lane-20261202.md`

## 0. Gate0（凭据 + 连通性，硬门）

| # | 动作 | 结果 |
| --- | --- | --- |
| 1 | `mkdir -p ~/.config/git` + 复制 `/work/credstage/.git-credentials` → `~/.config/git/credentials` | rc=0，权限 600（值未输出） |
| 1b | 同源复制到 `~/.git-credentials` + `chmod 600`；`credential.helper=store` | rc=0 |
| 2 | `git ls-remote https://github.com/stickland1101/bridge.git HEAD` | rc=0 → `18e733aa77b5119161bb50398da8369ce505f7e2	HEAD` |
| 2b | 开工后复验远端 main | 并行 MEM-1 lane 已推进到 `f0f697a`；`git rebase origin/main` clean（3/3），本分支最终基线 `f0f697a` |
| 3 | `git checkout -B sec-hardening-20261206 origin/main` | rc=0 |
| 4 | 远端/租约核对 | 远端只取显式 URL；**未读取任何 lease 文件**，也未据此推断远端 |

Gate0 verdict: **PASS**。

复验：并行 MEM-1 lane 在开工后合入 main（`18e733a..f0f697a`，12 文件），
本分支 3 个提交 `git rebase origin/main` 无冲突（3/3），最终基于 `f0f697a`；
下文源提交祖先检查与全量测试均在 rebase 后的树上复跑。

**关键核实（避免重复造轮子）**：2026-12-02 lane 的四项代码提交
`e9831b5 / af3ec59 / fbf73d5 / f98aeb3` **全部已是 `origin/main` 的祖先**
（rebase 后对 `f0f697a` 复验亦为 YES）
（`git merge-base --is-ancestor <c> origin/main` 四次均 rc=0）。因此本次“落地”
不是重写这四项，而是：① 逐项定向复核当前 main 是否仍保持加固；② 修掉前序报告
未覆盖的同源残留；③ 补可重复的部署脚本与回归断言；④ 双侧对账。

## 1. 定向复核 + 残留处置（四个遗留项）

### 1.1 删除 SSH 反向隧道 tunnel 服务

- 源提交：`e9831b5 sec(compose): 删除已下线执行端的 SSH 反向隧道 tunnel 服务` → 祖先 YES。
- 现状复核：`deploy/docker/compose.control.yml` 无 `tunnel:` service，无
  `depends_on: tunnel`；`services` 为 a2a-server/dash/dash-tasks/mcp-bridge/
  mcp-relay/path-mirror/relay/transcript-sync/ui-proxy。
- **本次修掉的残留**：`deploy/offload-keepalive.sh` 仍在 cron 里启动同一条
  `ssh -N -R 127.0.0.1:18991:127.0.0.1:18990 -R 127.0.0.1:18996:127.0.0.1:18995
  root@8.219.203.228`。compose service 删了，但宿主 cron 的等价隧道还在。
  - 删除 tunnel 保活块与 `remote_tcp_open()`（只被该块使用），保留 mcp-relay /
    transcript-sync / exec-path-mirror 保活。
  - 头注释明确：执行端已下线；以后恢复执行端必须重新评估 `-R`，不要照抄旧转发。
- 同源清理：control 镜像不再安装 `autossh`（无使用方）；Dockerfile、
  `deploy/docker/README.control-compose.md`、README 的 tunnel 描述同步更新。
- 回归：`test/sec_hardening_regress.sh` 断言 compose 无 tunnel service、
  keepalive 无 `-R 18991/18996`、无 `mcp-tunnel.pid`。

### 1.2 compose `.ssh` 挂载只读

- 源提交：`af3ec59 sec(compose): transcript-sync/path-mirror 的 .ssh 改只读 +
  known_hosts 单文件 rw` → 祖先 YES。
- 现状复核（`deploy/docker/compose.control.yml`）：
  - transcript-sync：`/home/collin/.ssh:/home/bridge/.ssh:ro` +
    `/home/collin/.ssh/known_hosts:/home/bridge/.ssh/known_hosts:rw`；
  - path-mirror：同样一对。
- 断言：`.ssh` 目录 `:rw` 挂载数 = 0；目录 `:ro` 挂载数 = 2；known_hosts
  单文件 `:rw` 挂载数 = 2。脚本 ssh 只原地 append known_hosts，不 rename，
  单文件挂载 inode 不会失联（前序报告已用 OpenSSH 9.6 实测）。

### 1.3 local 后端 allowed_roots 白名单

- 源提交：`fbf73d5 sec(local): local 后端 cwd 收进 allowed_roots 白名单` → 祖先 YES。
- 现状复核：
  - `internal/router/router.go:759 func (r *Router) CwdFits(...)`，与 AdapterFits
    共用 `resolveExistingPath` + `pathWithin`（按路径组件、拒绝字符串前缀陷阱）；
  - `cmd/bridge/exec.go:362` 本地分支执行前 `s.rt.CwdFits(b, s.localCwd)`，
    白名单外拒绝并退出 1；远端分支不变；
  - 单元测试 `internal/router/cwd_test.go`（含线上 7 条白名单与 `/home/collin/bridgex`
    前缀陷阱）、`internal/dash/settings_test.go`（保存 backends 不清空 allowed_roots）。
- **本次补的落地件**：`deploy/security/apply-allowed-roots.py`
  - 只改 `allowed_roots[<backend>]`，其它键原样保留；
  - 写前 `backends.json.bak.<unix-ts>` 备份；同目录临时文件 + `fsync` + `os.replace`
    原子替换；保留 0600；
  - `--dry-run` 不落盘；已一致时输出 `already up to date` 且不写（幂等）；
  - 默认白名单即前序报告第 4 节 7 条：`/home/collin/bridge`、`colab-lab`、`newapi`、
    `okx`、`one-agent`、`management`、`/tmp`。
- **双侧对账（控制面 live 数据，未写）**：`~/.config/bridge/backends.json`
  权限 0600，`allowed_roots = null`，`local` 后端存在；目标 7 条与之不相等。
  按既有分工，**数据写入由监督轮在部署窗口执行**（脚本已就绪）：
  `deploy/security/apply-allowed-roots.py --dry-run` → 确认后去掉 `--dry-run`。
- 风险说明：写入前仍是 fail-open（与加固前一致）；写入后 `bridge exec` 每次新建
  Router 即时生效，dash 长驻 Router 走 Reload。

### 1.4 relay 注册绑定活跃租约

- 源提交：`f98aeb3 sec(relay): colab 组注册绑定活跃租约，agent 组注册告警` → 祖先 YES。
- 现状复核（并被后续 `ef691d6` 泛化，**不是回退**）：
  - 协议：`registerMsg.Lease string json:"lease,omitempty"`，不进 HMAC（旧 relay 兼容）；
  - 执行端：`cmd/bridge/serve.go:360` 调 `relay.DialWithLease`；`-lease-id`
    缺省回落 `BRIDGE_RUNTIME_ID`；空 lease 与旧行为一致；
  - relay：`internal/relay/relay.go:527 verifyLease`，`RequireLease` 为真时在
    replay 防护之后、签发 OK 之前拒绝（缺 lease / 无活跃租约 / 标识不符 / 过期）；
  - group 接线：`cmd/bridge/relaygroups.go:99 RequireLease: pols[0].IsLeasedRuntime()`，
    `LeaseFiles` 覆盖同组 kaggle/modelscope 多个租约文件；agent 组只验 token +
    `WARN REGISTER agent 组注册成功`；
  - 回归：`internal/relay/relay_lease_test.go` 覆盖合法/缺失/不符/无活跃/过期/
    grace/agent 告警/多租约文件。
- 兼容顺序不变：**先执行端后 relay**；过渡窗口可用
  `BRIDGE_RELAY_LEASE_GRACE=1`（仅放行缺省 lease，标识不符仍拒绝）。

## 2. 额外收紧：config-guard / canonical 的 1443 回归路径（前序 #6）

前序报告 #6 因控制面 MCP 断连未落库，仓库 canonical 仍是 `listen 443 ssl;`，
而宿主已改为 stream 层持 443、http 层监听 `127.0.0.1:1443 ssl proxy_protocol`。
若直接拿旧仓库副本部署，会覆盖正确配置并把它判成漂移→回滚（2026-12-02 事故回归路径）。
本次在仓库侧先修掉：

- `deploy/watchdog/canonical/code.stickland.top`：
  `listen 443 ssl;` → `listen 127.0.0.1:1443 ssl proxy_protocol;`，并加入
  “http 层严禁 `listen 443 ssl`”的告警注释。
- `deploy/watchdog/config-guard.sh`：校验串改为
  `listen 127.0.0.1:1443 ssl proxy_protocol`，DRIFT 日志改为 1443。
- `test/watchdog_regress.sh`：黄金副本 fixture 与断言同步 1443。
- 局限：本环境控制面**没有** `/opt/canonical` 与 `/etc/nginx/sites-available`
  （见 §4），无法做“仓库 / 宿主黄金副本 / 宿主生效配置”三方逐字节比对；
  因此 #6 只完成仓库侧，宿主部署仍需监督轮先 `cmp` 再覆盖。

## 3. 双侧对账

### 3.1 源 lane ↔ 当前 main（四提交均为祖先）

| 项 | 源提交 | `--is-ancestor origin/main` | 当前 main 形态 |
| --- | --- | --- | --- |
| tunnel 服务 | `e9831b5` | YES | compose 已无 tunnel；keepalive 残留由本分支清除 |
| .ssh 只读 | `af3ec59` | YES | ro 目录 + known_hosts 单文件 rw |
| allowed_roots | `fbf73d5` | YES | `CwdFits` + exec 接线 + 两个测试 |
| relay 租约 | `f98aeb3` | YES | 被 `ef691d6` 泛化为多租约文件（超集） |

### 3.2 分支 ↔ main（本分支只增不减）

| 文件 | 变化 |
| --- | --- |
| `deploy/offload-keepalive.sh` | 删除 SSH -R tunnel 保活块 |
| `deploy/docker/Dockerfile` | 移除 autossh，更新 tunnel 注释/描述 |
| `deploy/docker/README.control-compose.md` | 移除 tunnel 行，更新 keepalive 说明 |
| `README.md` | transparent 模式不再声称依赖 SSH -R |
| `deploy/watchdog/canonical/code.stickland.top` | 443 → 1443 proxy_protocol + 告警 |
| `deploy/watchdog/config-guard.sh` | 校验 1443 proxy_protocol |
| `test/watchdog_regress.sh` | fixture/断言同步 1443 |
| `deploy/security/apply-allowed-roots.py` | 新增（幂等、备份、原子写） |
| `test/sec_hardening_regress.sh` | 新增（22 条结构断言） |
| `Makefile` | 新增 `sec-check` 目标 |

### 3.3 控制面 live ↔ 仓库目标

| 检查 | live（控制面） | 目标 | 结论 |
| --- | --- | --- | --- |
| `~/.config/bridge/backends.json` 权限 | 0600 | 0600 | 一致 |
| `allowed_roots.local` | `null` | 7 条白名单 | **未落地**（部署动作，脚本待监督轮执行） |
| `/opt/canonical` | 不存在 | 应由宿主提供 | 本环境不可比 |
| `~/colab/docker-compose.yml` | 不存在 | 删除 `.ssh` 挂载行 | 本环境不可比（#3） |

## 4. 验证证据

| 命令 | 结果 |
| --- | --- |
| `go build ./...` | rc=0 |
| `go test -count=1 ./...`（rebase 后复跑） | **47 包 ok / 0 FAIL**（含 `cmd/acp-remote` 83s、`internal/server` 34s） |
| `go test -count=1 ./internal/router/ ./internal/relay/ ./internal/dash/ ./cmd/bridge/` | 全 ok |
| `gofmt -l`（改动相关 Go 目录） | 无输出 |
| `go vet ./internal/router/ ./internal/relay/ ./cmd/bridge/` | rc=0 |
| `go vet ./internal/dash/` | 基线已有失败：`three_pool.go:377 struct field Generation repeats json tag "generation"`（本分支未改该文件，属既有问题，未掩盖） |
| `bash test/sec_hardening_regress.sh` | **PASS=22 FAIL=0** |
| `bash test/watchdog_regress.sh` | **PASS=11 FAIL=0** |
| `bash -n`（offload/config-guard/两个测试） | rc=0 |

## 5. 部署清单（本 lane 不部署、不重启、不合 main）

顺序关键：**先执行端后 relay**。

1. GitHub Actions 从本分支（合并审查后）构建 bridge control/relay 与 colab 执行端镜像。
2. colab 执行端先重建（`BRIDGE_RUNTIME_ID = lease_id` 自动带 lease）。
3. relay 后滚；过渡窗口可临时 `BRIDGE_RELAY_LEASE_GRACE=1`，确认后移除。
4. control compose 对 `transcript-sync` / `path-mirror` 用
   `docker compose up -d --force-recreate` 应用新 `.ssh` 挂载。
5. 控制面数据：`deploy/security/apply-allowed-roots.py`（先 `--dry-run`）。
6. config-guard：**先**在宿主对
   `deploy/watchdog/canonical/code.stickland.top` 与 `/opt/canonical/code.stickland.top`
   做 `cmp`，一致后再部署 guard/canonical；本环境无宿主文件，未执行。
7. #3 colab `.ssh` 挂载行删除：宿主 `~/colab/docker-compose.yml` 在本环境不存在，
   未执行；文件出现后按前序报告第 3 节删除 `:/home/colab/.ssh` 行并 recreate。
8. 旧 cron：若仍启用 `offload-keepalive.sh`，更新后的脚本不再建立 SSH -R；
   可用 `crontab -l` 复核。

## 6. 残留风险 / 为何 PARTIAL

- **allowed_roots 未写 live**：`backends.json` 仍是 `null`，写入前本地 cwd 仍
  fail-open；脚本已就绪，属部署窗口动作。
- **#3 colab `.ssh` 挂载行**：宿主 compose 文件不在本环境，无法执行/验证；
  执行端已下线，且前序报告已核实容器内无使用方。
- **#6 宿主逐字节一致性**：仓库侧已改 1443，但本环境没有 `/opt/canonical` 与
  生效 nginx，无法 `cmp`；部署前必须由监督轮完成三方比对。
- **agent 组仅告警**：18880 组只验 token + WARN；本应无执行端，硬拒需另评估。
- **租约 grace 窗口**：仅在显式设置 `BRIDGE_RELAY_LEASE_GRACE=1` 时生效，应尽快关闭。
- **offload-keepalive 的 mcp-relay 仍走宿主 cron**：本 lane 只删隧道；容器化迁移
  仍以 `run-control-compose.sh` 为准。

SEC-HARDEN-PARTIAL
