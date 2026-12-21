# Cold-start canary 答卷（2026-12-21）

- Lane: `fix/coldstart-canary-20261221`，marker `COLDSTART-CANARY-DONE`
- 隔离目录: `/work/bridge-coldstart-1317`；会话临时目录 `/tmp/lane-coldstart-1317`（`TMPDIR`）
- 基线（ls-remote 实核，2026-12-21）：`beta=080e4719e7c6ba822ff49d3392ce705bdbf3a30d`，`main=f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 本路分支从 `origin/beta` 的 `080e4719` 起；未直推 main/beta。
- READINESS 规范: 2026-12-21 定版（任何起点收敛到可用态；空目录首跑必测）。
- 原始矩阵: [`reports/coldstart-canary-20261221-matrix.tsv`](coldstart-canary-20261221-matrix.tsv)（128 行，含每行 log 摘要）
- 可复用脚本: [`scripts/coldstart-canary`](../scripts/coldstart-canary)

## 0. Gate0 与隔离

| 检查 | 实测 | 结果 |
|---|---|---|
| hostname 非控制面 | `d0a5c64f0dbd`（12 hex 不单独当沙箱证明） | OK |
| `/work` 存在 | 存在，目标仓为 git 仓 | OK |
| remote 走 broker | `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/` | OK |
| 磁盘 | `overlay 108G 16G 92G 15% /` | OK |
| 共享 checkout | 未使用；隔离 clone 到 `/work/bridge-coldstart-1317` | OK |

所有探针都在 `TMPDIR` 下的临时 cell 内：`HOME`、`TMPDIR`、`XDG_*`、`BRIDGE_STATE_DIR` 全部重定向；`env -i` 清空环境，零凭据注入；端口用 `-listen/-addr` 改到 28000+ 的 loopback 备用端口；每次运行有 timeout 并回收整个 cell 的残留进程。未连接控制面生产、真租约或真 broker。

## 1. 组件盘点（以仓实况为准）

`cmd/` 下 15 个可执行入口：

`a2a-server`, `acp-remote`, `audit-redact`, `bridge`, `cred-ai-mock`, `cred-api-mock`, `cred-broker`, `cred-git-helper`, `cred-key`, `cred-lease`, `deploy-manifest`, `deploy-order`, `laneq-shadow-evidence`, `laneq-shadow-seed`, `wscheck`

`bridge` 单二进制内的等价入口（本路实际探到）：

`serve`, `relay`, `dash`, `mcp-bridge`, `laneq list`, `laneq serve`, `db migrate`, `db collect-dash`, `status`, `sched status`, `dynconc status`, `session list`, `snapshot`, `queue list`, `tasks list`, `config check`, `channel-health status`, `cred doctor`

未探/只入清单：`cred-git-helper`（需要 git smart-HTTP 客户端协议，UNKNOWN，夹具见 §5）；`shim/exec/dispatch/agent/executor/enroll/backtest/branch/ui-proxy/admin` 等需要外部 adapter、token 或控制面对象，本路不碰真对象，UNKNOWN。

## 2. 怎么复跑

```sh
# 1) 构建（写入临时根，不写仓）
cd /work/bridge-coldstart-1317
TMPDIR=/tmp/lane-coldstart-1317 go build -o /tmp/lane-coldstart-1317/bin/ ./cmd/...

# 2) 全组件跑一轮
TMPDIR=/tmp/lane-coldstart-1317 scripts/coldstart-canary \
  -b /tmp/lane-coldstart-1317/bin -t 5

# 3) 只跑某组件 / 列组件
TMPDIR=/tmp/lane-coldstart-1317 scripts/coldstart-canary -b ... -c bridge-dash,cred-broker
scripts/coldstart-canary -l
```

脚本输出 TSV：`component  cell  verdict  boot  rc  created  log`。`boot` 为 `OK|ALIVE|EXPLICIT|CRASH|HANG|UNKNOWN`；`verdict` 为 `PASS|FAIL|UNKNOWN`。`EXPLICIT` 表示进程以点名错误退出（fail-closed），不是无声挂起。

## 3. 组件 × 起点矩阵（判定摘要）

完整行见矩阵 TSV。`PASS/EXPLICIT` = 明确点名拒绝；`PASS/ALIVE` = 守护进程存活到 timeout 后被有界回收；`PASS/OK` = 一次性命令 rc=0。

| 组件 | 起点格（cell=verdict/boot） |
|---|---|
| bridge-serve | fresh=PASS/EXPLICIT, empty=PASS/EXPLICIT, restart=PASS/EXPLICIT, bad=PASS/EXPLICIT |
| bridge-relay | fresh=PASS/EXPLICIT, empty=PASS/EXPLICIT, restart=PASS/EXPLICIT, bad=PASS/EXPLICIT |
| bridge-dash | fresh=**FAIL**/EXPLICIT, empty=PASS/EXPLICIT, emptyobj=PASS/ALIVE, restart=**FAIL**/EXPLICIT, bad=PASS/EXPLICIT |
| bridge-mcp | fresh=PASS/ALIVE, empty=PASS/EXPLICIT, restart=PASS/ALIVE, bad=PASS/EXPLICIT |
| bridge-laneq | fresh=PASS/OK, empty=PASS/OK, restart=PASS/OK, bad=PASS/EXPLICIT |
| bridge-laneq-serve | fresh=PASS/EXPLICIT, empty=PASS/EXPLICIT, restart=PASS/EXPLICIT, bad=PASS/EXPLICIT, valid=PASS/OK |
| bridge-db | fresh=PASS/OK, empty=PASS/OK, restart=PASS/OK, bad=PASS/EXPLICIT |
| bridge-collect | fresh=PASS/OK, empty=PASS/OK, restart=PASS/OK, bad=PASS/EXPLICIT |
| bridge-status | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-sched | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-dynconc | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-session | fresh=**FAIL**/EXPLICIT, empty=UNKNOWN, restart=**FAIL**/EXPLICIT, bad=UNKNOWN |
| bridge-snapshot | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-queue | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-tasks | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-config | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| bridge-channel-health | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| bridge-cred | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| cred-broker | fresh=PASS/EXPLICIT, empty=PASS/EXPLICIT, restart=PASS/EXPLICIT, bad=PASS/EXPLICIT, valid=PASS/ALIVE |
| a2a-server | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| acp-remote | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| cred-key | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| cred-lease | fresh=PASS/OK, empty=UNKNOWN, restart=PASS/OK, bad=UNKNOWN |
| wscheck | fresh=**FAIL**/CRASH, empty=UNKNOWN, restart=**FAIL**/CRASH, bad=UNKNOWN |
| audit-redact | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| deploy-manifest | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| deploy-order | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| laneq-shadow-seed | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| laneq-shadow-evidence | fresh=PASS/OK, empty=UNKNOWN, restart=**FAIL**/EXPLICIT, bad=UNKNOWN |
| cred-ai-mock | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |
| cred-api-mock | fresh=PASS/EXPLICIT, empty=UNKNOWN, restart=PASS/EXPLICIT, bad=UNKNOWN |

汇总（两次全量跑一致）：`PASS=76, UNKNOWN=44, FAIL=7`。7 个 FAIL 是：bridge-dash fresh/restart、bridge-session fresh/restart、wscheck fresh/restart（panic）、laneq-shadow-evidence restart。

## 4. 关键起点的原文答案（脱敏摘录）

### 4.1 不存在（空目录）

- `bridge-dash`：`加载配置 <CELL>/home/.config/bridge/backends.json 失败: open ...: no such file or directory`，rc=1。对照 `bridge-status` 同样缺文件却 rc=0 并输出 `status: no backends configured`，行为不一致。
- `bridge-session`：同一个 `backends.json` 缺失错误，rc=1。
- `bridge-db migrate`：`migrated: <CELL>/data/bridge.db` / `schema: 13 (binary 13)` / `status: ok`，rc=0，创建 `bridge.db` + `bridge.db.writer.lock`。
- `bridge-laneq list`：rc=0，创建 `laneq.db` 并输出 `"ok": true`。
- `bridge-collect`：`{"ok": true, "target": "<CELL>/data/bridge.db"...}`，rc=0，自建 DB。
- `bridge-mcp`：自建 `state/mcp.secret`（0600），打印 `mcp-bridge listen=127.0.0.1:... target=...`，存活到 timeout。
- `cred-broker`：无 `-config` 时 `cred-broker: -config is required`，rc=2；给出最小合法配置后 `data plane on 127.0.0.1:...`、`admin plane on unix:...`，存活，并创建 `state/bridge.db`、`audit.jsonl`、`admin.sock`。
- `wscheck`：无参数直接 `panic: runtime error: index out of range [1] with length 1`，rc=2。

### 4.2 空（0 字节库/空配置）

- `bridge-db` / `bridge-laneq` / `bridge-collect`：0 字节 SQLite 被当作空库初始化，rc=0，schema=13（DB）。
- `bridge-dash -config empty.json`：`加载配置 ... 失败: unexpected end of JSON input`，rc=1。
- `cred-broker -config empty.json`：`cred-broker: parse config: unexpected end of JSON input`，rc=2。
- `bridge-serve -token-file empty.token`：`-token-file ... 为空：拒绝在无密钥状态下启动（fail-closed）`，rc=1。
- `bridge-mcp -secret-file empty.secret`：`密钥太短（至少 16 字符）`，rc=1。

### 4.3 二次启动幂等

- `bridge-db`、`bridge-laneq`、`bridge-collect`、`bridge-mcp`、`bridge-laneq-serve valid`：重跑均 PASS，未重复创建新文件。
- `bridge-dash`：重跑仍在同一个 `backends.json` 缺失处 FAIL（与 fresh 相同，不是状态损坏）。
- `laneq-shadow-evidence`：第二次在同一 shadow root 上运行报 `laneqshadow: initial tick dispatched=[ev-standby-01] errors=[]; want ev-flow-a only`，rc=1。非幂等。

### 4.4 坏配置/坏库

- `bridge-dash -config bad.json`：`invalid character 'n' looking for beginning of object key string`，rc=1；坏文件 sha256 前后一致（未被覆盖）。
- `cred-broker -config bad.json`：`parse config: invalid character ...`，rc=2；坏文件 sha256 前后一致。
- `bridge-db` / `bridge-laneq` / `bridge-collect` 对非 SQLite 文件：`file is not a database (26)`，rc=1，点名明确；同时留下 `<bad>.writer.lock`（DB 路径旁边）。
- 权限错：**UNKNOWN**。当前以 root 运行，chmod 不能构成权限拒绝；夹具规格见 §5。

## 5. UNKNOWN 与夹具规格（没有假装覆盖）

| 起点 | 状态 | 夹具规格（最小可复现） |
|---|---|---|
| 旧版/半完成 | UNKNOWN | 用前一 beta 建 schema 12 的 `bridge.db`，再跑当前 `db migrate` 与 `collect-dash`；断言升级成功或点名拒绝，且不丢旧表。 |
| 盘满 | UNKNOWN | 小 tmpfs 挂到 cell 的 `data/`（或 `ulimit -f`），跑 `db migrate`/`laneq list`；断言点名 ENOSPC、无半截库、无死锁。 |
| 权限错 | UNKNOWN | 非 root uid（`setpriv --reuid=nobody`）或只读 bind mount 指向 cell；断言点名 permission denied，且不覆盖 last-known-good。 |
| 并发启动 | UNKNOWN | 同一 cell 同时起两个 `bridge dash`/`mcp-bridge` 同端口；断言第二个点名 `bind: address already in use`，第一个不受影响。 |
| last-known-good | UNKNOWN | 起 `bridge relay -backends-file`（合法表）→ 改成坏 JSON → 断言进程不退、旧表仍服务、日志只记一次“保留旧表”。 |
| cred-git-helper | UNKNOWN | 用本地 `git http-backend` + 假 upstream，不接 broker；断言 helper 只从能力文件取占位符，不读真凭据。 |
| retention (19) | UNKNOWN | 预置 91 天前 cred event 与 1000001 行，跑 `db prune-cred-events`；断言按默认帽裁剪且输出计数。 |
| 默认帽 (6) | UNKNOWN | 不设任何 cap env，检查 `session`/`dynconc`/`laneq` 的默认上限来源与可覆盖性。 |

## 6. 先失败夹具 → 修后转绿（canary 自身）

第一次跑 `bridge-mcp` 时，restart 格失败：fresh 守护进程没被回收，第二个实例撞端口。

```
bridge-mcp  restart  FAIL  EXPLICIT  1  -
  mcp-bridge listen=127.0.0.1:28331 ...
  mcp-bridge: listen tcp 127.0.0.1:28331: bind: address already in use
```

原因在 canary 脚本：`setsid` 在启动者已是 process-group leader 时会 fork，记录的 pid 不是真正 daemon。修法：每次运行后按 cell 唯一路径回收残留进程（先 TERM 再 KILL），并且只在非“守护进程正常 timeout”场景记 leftover。

修后同一 cell：

```
bridge-mcp  restart  PASS  ALIVE  124  -
  mcp-bridge listen=127.0.0.1:28331 target=127.0.0.1:28332 secret=<CELL>/state/mcp.secret
```

复现证据：`/tmp/lane-coldstart-1317/prefix-mcp.log`（修前）与 `fixed-mcp.log`（修后；临时文件，不提交）。

## 7. PASS_TO_PASS（逐条真跑）

| # | 断言 | 命令 | 结果 |
|---|---|---|---|
| 1 | 路径守卫拒绝临时根之外 | `TMPDIR=/tmp/lane-coldstart-1317 scripts/coldstart-canary -w /work/forbidden-canary -c bridge-serve -b ...` | rc=2，`REFUSE: target /work/forbidden-canary ... outside temporary root /tmp/lane-coldstart-1317` |
| 2 | 超时组件被杀、无残留 | 全量跑后 `ps -eo pid,args \| grep '[c]oldstart-canary/runs/'` | 两次全量跑后均为 `NO_LEFTOVERS` |
| 3 | 可重跑幂等 | 同一 workdir 连跑两次，比较 TSV 前 6 列 | `diff` 无输出，`IDENTICAL`；两次均 `PASS=76 UNKNOWN=44 FAIL=7` |
| 4 | 坏配置不覆盖 | dash/cred-broker 坏 JSON 前后 sha256 | `dash-bad rc=1 unchanged=yes`；`broker-bad rc=2 unchanged=yes` |
| 5 | 脚本语法 | `sh -n scripts/coldstart-canary` | rc=0 |

## 8. 缺口清单（映射 READINESS 项号 + 最小修复规格）

READINESS 项号按本路任务口径：2 不存在 / 3 冷启 / 5 人手 / 6 默认帽 / 7 配置 / 10 writer-reader / 13 失败显形 / 15 降级 / 17 观测 / 19 retention。

| # | 缺口（证据） | READINESS | 最小修复规格（一句） |
|---|---|---|---|
| G1 | `bridge dash` 缺 `~/.config/bridge/backends.json` 即 rc=1，空目录起不来；同机 `bridge status` 却能降级输出 | 2,3,5,7,15 | configLoad 对“默认路径不存在”返回空后端表而不是错误，dash 以只读空面板启动并显式标注 no backends；不要隐式创建文件。 |
| G2 | `bridge session list` 同样因 `backends.json` 缺失 rc=1 | 2,3,5,7 | 与 G1 共用 configLoad 语义；session 在无后端时输出空列表 + 点名提示。 |
| G3 | 0 字节 `-config` 被当成 JSON EOF 错误（dash rc=1，cred-broker rc=2） | 7 | 空文件按“空配置/默认值”处理（或点名 “empty config, using defaults”），不要报 JSON 解析错误。 |
| G4 | `laneq serve` 空目录必须先显式给 `BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_DB`、`backends.json`、dispatch token env 才能跑一个 tick | 2,5,7 | 增加一个 `-root DIR`（或从 `-db` 推导）一次性隔离 queue/ledger/unified DB，并让 `-config` 缺省为空后端表；只在路径与共享默认重合时拒绝。 |
| G5 | `cred-broker` 无默认配置，必须手写 `-config`；但合法配置能自举 DB/audit/socket | 2,5,7 | 提供 `cred-broker init -state-dir DIR` 生成 0600 最小配置（loopback 随机/指定端口 + unix socket），或允许 `-state-dir` 直接启动。 |
| G6 | `wscheck` 无参数 panic（index out of range） | 3,13 | `main` 先判 `len(os.Args) < 4`，打印 usage 并 `os.Exit(2)`。 |
| G7 | `laneq-shadow-evidence` 在已有 shadow root 上二次运行非幂等，报 “want ev-flow-a only” | 3,10,13 | 启动时检测已有 queue/watermark：要么从水位续跑，要么点名 “already initialized; use -reset/-keep” 退出，不要断言初始空态。 |
| G8 | `bridge config check` 硬读 `/etc/bridge/relay.env`、`/etc/nginx/...`，与隔离 cell 无关，且缺 env-file 时只报 DRIFT | 5,7,17 | 增加 `-root`/`BRIDGE_CONFIG_ROOT` 前缀（默认不变），让 canary/CI 指向 cell；env-file 缺失给单独可操作提示。 |
| G9 | 坏 DB 初始化会在 DB 旁留下 `<bad>.writer.lock` | 10,13 | ensureDB 失败路径清理本轮创建的 lock（或把 lock 放到 state 目录并带 owner 元数据）。 |
| G10 | `a2a-server` 空目录必须先给 bearer token 与 `-acp-command`，无任何自举/默认 | 5,7 | `-print-card` 应在无 token/无 adapter 时可用；serve 模式给最小自检错误并列出两个必填项。 |
| G11 | `collect-dash` 能跑，但 cron/unit 仍需人手安装（仓内有 `deploy/collect-dash-cron`） | 5 | 提供幂等的 `bridge deploy install-collect-cron`（检测已装则 no-op），或在首跑时显式打印“未安装 cron”的缺口。 |
| G12 | `cred-lease` 无配置时 rc=0 只打印 `disabled (BRIDGE_CRED_LEASE_BOOTSTRAP is off)` | 15,17 | 区分 `disabled`（显式关闭）与 `misconfigured`（想开但缺 env/file）；后者非零并点名缺项。 |
| G13 | retention 默认帽未实测 | 19 | 用 §5 的 91 天/百万行夹具跑 `db prune-cred-events`，断言默认 90 天/1000000 行与 `-max-age-days/-max-rows` 覆盖。 |
| G14 | 默认并发/内存帽未实测 | 6 | 用 §5 的 cap 夹具检查 `session`/`dynconc`/`laneq` 默认值来源，确认没有自设估算帽。 |

非缺口（PASS 记录）：`bridge serve`/`relay` 无参数均 fail-closed 点名；`bridge mcp-bridge` 首次自建 0600 secret 且二次启动幂等；`bridge db migrate`/`laneq list`/`collect-dash` 对空库和坏库都能给出明确结果；`cred-broker` 合法配置可自举。未发现“端口写死不可改”的组件：探到的监听入口均有 `-listen`/`-addr` 或配置覆盖。

## 9. 共享模块批优先级建议

1. **configLoad（先做）**：G1/G2/G3/G4 都指向同一个语义分裂——“缺文件/空文件”在不同入口分别被当成 fatal、空表和 JSON 错误。先统一成“缺失=空配置，空文件=空配置，坏内容=点名拒绝且不覆盖”，可一次解掉 dash/session/laneq 三类冷启失败，收益最大。
2. **ensureDB（其次）**：本路证据显示 0 字节库能初始化、坏库能点名、二次 migrate 幂等，writer-reader 没有复现事故；剩余是失败路径留 lock（G9）和旧版升级/last-known-good 未测（§5）。等 configLoad 落地后补旧 schema 夹具。
3. **atomicWrite（最后）**：坏配置未被覆盖，本路没有复现写坏事故；但 last-known-good（relay 热加载）与盘满半写仍 UNKNOWN。先补 §5 的 relay 坏文件夹具，再决定是否需要改 atomicWrite。

## 10. 冒烟节（本路交付物自身）

本路是“纯探针 + 脚本 + 报告”，冒烟对象就是 canary 脚本本身：

- 模块：`scripts/coldstart-canary`
- 确切命令：`TMPDIR=/tmp/lane-coldstart-1317 scripts/coldstart-canary -b /tmp/lane-coldstart-1317/bin -t 5`
- rc：0（连续两次）
- 结果：31 个组件入口 × 各自的起点格 = 127 个 cell；两次 `PASS=76 UNKNOWN=44 FAIL=7`，TSV 前 6 列 diff 为空；跑后无残留进程。
- 失败夹具：见 §6（mcp restart 修前 FAIL → 修后 PASS）。

## 11. 复用与新建

- 复用：仓内既有的 `scripts/acceptance-*` / `scripts/probe-l5r5-item4-coldstart.sh` 的冷启意图与 shell 约定；没有找到可直接扩展的“通用冷启 canary”脚本。
- 新建：`scripts/coldstart-canary`（参数化组件/目录/超时、结构化 TSV、路径守卫、进程组回收、幂等重跑）。没有另起第二套平行测试框架。
- 未改任何组件代码、未碰 7446/7455/7454/7461/7464/7465/7470 载荷、未做存量重构；只新增脚本与报告文件。

## 12. 新问题

本路新发现（均已入 §8）：dash/session 缺省配置不可冷启、0 字节配置解析错误、laneq serve 隔离参数过多、cred-broker 无默认配置、wscheck 无参 panic、laneq-shadow-evidence 非幂等、config check 读绝对系统路径、坏 DB 留 writer.lock。未发现需要立即停线的阻塞问题；按要求先落报告与脚本，等 merge 批核验后再合入。
