# bridge 存量重复代码盘点 + 模块化分批方案

- 分支: `fix/bridge-dedup-inventory-20261221`
- 基线: `beta` @ `e7ce9f6363b4f52dbc1f25ea5dc19583cb436829`（clone 时 ls-remote 实核）
- 盘点时线上 beta: 先 `080e4719e7c6ba822ff49d3392ce705bdbf3a30d`，最后一次证据重跑时 `478f2bd89727a8cfd1ef6c27ba47f370cc996dd8`（见 §0 漂移说明）
- 线上锚点: bridge `sha-f3d9634` = `main` `f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 性质: **纯调查/文档报告，不改产品代码，无冒烟**（`go test` 全量未跑；见 §5）
- 证据脚本: `reports/dedup-inventory-20261221/inventory.sh`（只读 rg 索引）
- 证据输出: `reports/dedup-inventory-20261221/inventory-output.txt`（1265 行，脱敏后为路径/计数）

---

## 0. 假设与证据口径（①）

| # | 假设 | 依据 | 置信 |
|---|------|------|------|
| A1 | 盘点基线是 beta 头 `e7ce9f6` | `git ls-remote origin refs/heads/beta` 后 `git clone --branch beta --single-branch --filter=blob:none`；报告分支 `e24e399` 只比它多 `reports/` | 高 |
| A2 | `main` 头 `f3d9634` 与线上锚点一致 | `ls-remote refs/heads/main` 实核；本报告不碰 main | 高 |
| A3 | 任务给出的在飞项 7454/7455/7446/7413/7414 不属于本次盘点 | 任务给定；只在 ls-remote 观察，不读其 diff | 中 |
| A4 | 7413/7414 的探活改动未落到基线树 | `rg '7413|7414'`（排除 reports/docs）在 beta 树 0 命中 | 高 |
| A5 | “重复”按行为判定，不按同名判定 | 任务要求；同名不同义的单列反例（§5） | - |
| A6 | 计数是下界，不是完备集 | `rg` 只覆盖直接写法；接口调用、生成代码、build tag 分支可能漏 | 高 |
| A7 | 非测试代码与测试夹具分开计数 | 测试占 606/1089 个 Go 文件，混在一起会夸大“产品重复” | 高 |
| A8 | 未读任何凭据内容 | 只读源码/文档；报告不含 token、密钥、环境转储 | 高 |

### 0.1 beta 漂移（必须跟结论一起读）

- 盘点基于 `e7ce9f6` 的树。盘点期间 beta 先前进到 `080e4719`：
  `Merge feat/lane-tracking-reconciler-20261221 into beta (schema lane_events v13)`；最后一次证据重跑时又看到 `478f2bd8`（未分析内容）。beta 在盘点期间持续移动。
- 相对基线：28 个文件、+1835/−40。新增主体是 `internal/lanelledger/reconcile.go`（747 行）及 events/export/store，另动到 `dispatch/ledger.go`、`lanequeue/settle.go`、`dashcollect/collect.go`、`sessionlog`。
- 这属于在飞工作（任务里的 7455 “reconciler 合 beta”），**本盘点不计入、不给它做重复设计**；它的文件只在 §5 标为未审。
- 结论对 `e7ce9f6` 有效；读报告时若 beta 又动了，以本节的头为准，不要假设结论自动覆盖新提交。

### 0.2 在飞项单列

| 项 | 状态（盘点时） | 本报告处理 |
|---|---|---|
| 7455 reconciler → beta | 盘点期间已合入 `080e4719` | 单列，不计入重复量，不设计 |
| 7413/7414 探活 | 基线树 0 命中，未合 | 单列，不做重复设计 |
| 7454 de-cap18 | 分支名未解析，未读 diff | 单列，未知 |
| 7446 merge-FJ | 分支名未解析，未读 diff | 单列，未知 |

### 0.3 可复跑证据

```sh
# 在 repo 根目录，隔离 TMPDIR
TMPDIR=/tmp/lane-dedup-bridge-1245 bash reports/dedup-inventory-20261221/inventory.sh \
  > reports/dedup-inventory-20261221/inventory-output.txt 2>&1
echo $?   # rc=0
```

- `rc=0`，输出 1265 行，已随报告提交。
- 输出第 1 段是 `git rev-parse --short=12 HEAD` = `e24e399ac24a`（报告分支；产品树 = `e7ce9f6` + `reports/`）与现场 `ls-remote beta` = `478f2bd8…`。
- 脚本只读：`rg -c` / `rg -l` / `wc -l` / `git rev-parse` / `git ls-remote`，不写产品文件。
- 脚本按 Go 文件统计；正文的非测试数字是在同一 regex 上再加 `!*_test.go` 过滤。个别数字的口径若不同，正文会注明。

### 0.4 仓库规模（同一基线）

| 指标 | 值 |
|---|---|
| Go 文件 | 1089（非测试 483，测试 606） |
| Go 行数 | 326,391 |
| Go 包 | 100 |
| 最大包 | `cmd/acp-remote` 41,474；`internal/dash` 37,845；`cmd/bridge` 28,285；`internal/credbroker` 27,112；`internal/sched` 26,412 |

排除口径：`.git/`、`vendor/`、`node_modules/`、`reports/` 历史归档（本目录除外）、`docs/` 说明、生成物、二进制、`go.sum`。不整读大文件，全部用 `rg -n` 定位 + 小段上下文。

---

## 1. 逐族量化（②）

每个族给：重复点、位置、规模、**真同 / 表面相似** 判定。LOC 是“可删的重复行”粗估，不是精确 diff。

### F1 git 操作 / 凭据 git 执行

| 项 | 数 | 位置 |
|---|---|---|
| `exec(..., git...)` 全仓 | 51 | 含测试 |
| 非测试 git exec 调用点 | 14 / 10 文件 | `credbroker/bundle.go:686`、`gitrelay.go:1149,1275`、`credtools/githelper.go:315,329,345`、`doctor.go:598`、`credgate/gate.go:459`、`acp-remote/main.go:1098`、`cred_repo_binding.go:270`、`session_sync.go:432`、`lanelledger/settle.go:296,301`、`dash/executor_install_import.go:595` |
| 重复 `runGit` 实现 | 2 | `credbroker/bundle.go:685-704`、`gitrelay.go:1261-1296` |
| 测试用 git helper | 4 近同 + 2 变体 | `branchcleanup_test.go:608`、`lanelledger/settle_branch_test.go:13`、`cmd/bridge/branch_precheck_test.go:13`、`cmd/acp-remote/session_git_snapshot_test.go:60`；`test/a2a` 两个 apply helper |
| `ls-remote` 出现 | 14 文件 | 多为一行 `exec.Command(...).Output()`，不足以单独成模块 |

**判定**：
- `runGit` 核心是**真同**（约 25 行：设置 dir/env/stdin/stdout/stderr/error），但错误语义不同：`bundle.runGit` 失败时把 stderr 拼进返回字节、错误文本只有 `git %s: %w`；`gitrelay.runGitTimeout` 只返回 stdout，错误文本带 trim 后的 stderr，并有 per-op timeout。合并必须显式保留这两个开关。
- 测试 git helper 是**真同骨架 + 参数差异**（`GIT_CONFIG_NOSYSTEM`、作者身份、是否 `-C`、是否 `TrimSpace`），适合一个显式参数的 `testutil.RunGit`。
- `ls-remote`/`clone` 是单点惯用法，**不值得**为它造抽象；它们应复用同一个 git exec 原语。

### F2 cred capability 校验 / 签发

| 项 | 数 | 位置 |
|---|---|---|
| `Capability` 类型定义 | 1 | `credbroker/capability.go:191`（`Grant` 在 :150） |
| binding 校验 | 1 | `credbroker/binding.go` |
| 校验结果类型 | 2 | `dispatch/ledger.go:428`（Failure）、`:455`（Check） |
| `BRIDGE_CRED_CAPABILITY_ONLY` 字面量 | 13 处 / 5 非测试文件 | `credtools/lease.go`、`install.go`、`doctor.go`、`credgate/gate.go`、`acp-remote/cred_dispatch.go` |
| capability-only on/off 解析器 | 4 变体 | `credtools/lease.go:62`、`acp-remote/cred_dispatch.go:325,337`、`credgate/gate.go:394`、`config/config.go:494`；另有 `acp-remote/cred_refresh.go:76` 的 `envOnValue` 与 `noalt_suspend.go:34` 的 `envOff` |

**判定**：数据类型**已经共享**（单一 `Capability`），不是重复。重复的是环境开关的**解析策略**：真值表相同（`1/true/yes/on`、`0/false/no/off`），差异在空串（有的当 false、有的报错、有的走默认）和错误文案（英文/中文）。属于**表面相似、可参数化**，不是可以无脑替换。约 30 行。
- 反例细节：`envOff` 还接受 `disable/disabled`，比通用 false 集合多两个词；无参数合并会改变行为。

### F3 probe 探活

| 项 | 数 | 位置 |
|---|---|---|
| 网络探活 owner | 8 | 见下 |
| 复用 `client.Health` | 5 | `preflight/preflight.go:1139`、`router/router.go:360`、`dash/executors.go:332`、`cmd/bridge/shim.go:540`、`cmd/acp-remote/session_sync.go:568` |
| 手写 HTTP 探活 | 3 | `executor/onboard.go:639`（`GET /v1/health` + sessions）、`credtools/doctor.go:676`（broker `healthz`）、`channelhealth/probe.go:405,483`（模型 API 分类） |
| 其它 probe 语义 | 多 | `mcp_ready.go`（MCP 握手）、`sched/warm_pool.go`（checkout）、`deploymanifest/probe.go`（制品）、`keepersnap`（flock） |

**判定**：
- 8 个 owner 里 **5 个已经共享** `client.Health`，共享率比“五六个互不共享”的担心要好。
- **唯一真同**：`executor.probeSessions` 与 `client.Health` 是同一个 `GET /v1/health`、同一个 `sessions` 字段、同样 2s 超时；约 25 行。
- `credtools.probeBroker` 打的是 broker `healthz`，不是执行端 `/v1/health`；`channelhealth` 要区分 401/429/5xx/超时等模型 API 语义。这两个是**表面相似、行为不同**，合并会丢分类信息。
- `probe_tier.go` 等是探活后的分层/去重策略，不是另一个探活实现。

### F4 SQLite 打开 / DSN / migration

| 项 | 数 | 位置 |
|---|---|---|
| `sql.Open` | 16 / 7 包 | `bridgedb/store.go:234,243,274`、`lanequeue/store.go:294,2258`、`status.go:78`、`export.go:39`、`credevents/schema.go:220,229`、`query.go:46`、`lanelledger/queue.go:67`、`backfill.go:102`、`dynconc/demand.go:158`、`supplyread/supplyread.go:130`、`laneqsink/spawn.go:158,175` |
| `SetMaxOpenConns(1)` | 13 | 同上各包 |
| `sqliteDSN` 实现 | 4 | `bridgedb/store.go:292`、`lanequeue/store.go:325`、`credevents/schema.go:175`、`laneqsink/spawn.go:57`（只读版） |
| 其它手写 DSN | 4 | `lanelledger/queue.go:67`、`backfill.go:102`、`dynconc/demand.go:156`、`supplyread/supplyread.go:122` |
| migration runner | 2 | `bridgedb/store.go:309-363`、`credevents/schema.go:404-466` |
| migration 表 DDL | 2 | `bridgedb/schema.go:1117`、`credevents/schema.go:247`（除表名外相同） |

**判定**：**真同结构、不同 profile**。
- pragma 集合并不能统一成一套：`bridgedb` = WAL/NORMAL/foreign_keys/cache_size(−4096)/txlock immediate；`credevents` = 再加 `mmap_size(0)`；`lanequeue` = `synchronous(FULL)`（代码注释说明：接收端 latch 丢提交会重新打开 latch）；`supplyread` = `mode=ro&immutable=1`（被动观察，不能产生 `-wal/-shm`）；`laneqsink` 只读 busy_timeout 1000；`dynconc` 只读 2000；`lanelledger` 甚至没有 busy_timeout。
- migration 算法几乎逐行相同：建表 → 读 max → 检查 too-new → `BeginTx` → 再建表 → 再读 max → 逐条 sha256 校验/跳过/执行/记录 → 可选 `user_version` 播种 → commit。差异只在表名、错误前缀、checksum 错误类型、`user_version` 播种。
- 这是**最值得抽原语、最不能抽策略**的一族：抽 `DSN(path, Profile)` + `Open` + `Migration Runner`，profile 仍由各域显式选择。

### F5 HTTP 辅助

| 项 | 数 | 位置/备注 |
|---|---|---|
| `http.NewRequest` | 79 / 44 文件 | 含测试 |
| `http.Client{}` 字面量 | 31 / 25 文件 | 含测试；非测试 24 |
| 有界读 `io.LimitReader((resp|r).Body, …)` | 59 / 33 文件 | `client/client.go` 17 处最集中 |
| `writeJSON*` 定义 | 12 / 11 文件 | 8 个非原子 `writeJSON*`（7 文件，含 status 变体与 `io.Writer` 版）+ 4 个 `writeJSONAtomic` |
| `writeJSONAtomic` | 4 | `relayctl/relayctl.go:327`（0644+sync）、`execstate/reporter.go:289`（0644+sync）、`acp-remote/session_git_snapshot.go:657`（0600，无 sync）、`executor/apply.go:505`（0600，无 sync，pid 临时名） |
| JSON 错误 writer | 3 | `credbroker/airelay.go`、`apirelay.go`、`server.go` |

**判定**：
- 请求构造/客户端字面量大多是**表面相似**：超时、Transport、认证、重定向策略各不相同，统一成一个 client 会改行为。
- `writeJSON` 变体差异是真实的：`dash` 带 `charset` + `Cache-Control: no-store`，`server` 什么都不设，`stateowner` 只设 `application/json`，`credbroker` 还写 status，`cmd/bridge/tasks.go` 收的是 `io.Writer` 不是 HTTP。**只有编码/头/状态码的骨架可参数化**，不能合成一个函数。
- `writeJSONAtomic` 是**骨架真同、策略不同**（mode 与 sync 是安全语义，不是风格）。
- 有界读是低风险小原语（`httpx.ReadBounded`），但不是高收益项。

### F6 重试退避 / AIMD / 熔断

| 项 | 数 | 位置 |
|---|---|---|
| full-jitter 实现 | 2+ | `session/backoff.go:13,37`（单流状态机）、`executorlink/executorlink.go:334`（每 backend attempt map） |
| breaker 文件 | 2 | `cmd/acp-remote/spawn_breaker.go`（533 行）、`artifact_breaker.go`（207 行） |
| 归一化后完全相同的非注释行 | 171 | artifact 的 182 行里绝大多数是 spawn 的子集（见 §3 B4） |
| AIMD | 9 文件/38 处（非测试） | 主要在 `dynconc/policy.go`（18）、`controller.go`（8）、`dispatch/ledger.go`（5） |
| half-open | 11 文件/36 处（非测试） | 主要在 `channelhealth`、`sched/overflow`、`preflight`；`dynconc` 只用 2 处 |

**判定**：
- full-jitter 的数学是**真同**（约 10 行），但状态所有权不同（单流 vs per-backend），只抽纯函数。
- breaker 的**状态文件读写/prune 是真同**（171 行），策略不是：spawn 有 `Failures`、`Code`、retry backoff、deterministic code 过滤；artifact 只有短 TTL 短路。抽 store，不抽策略。
- AIMD/half-open 是不同域的状态机（调度并发 vs 渠道健康），**不是重复**，不要合并。

### F7 日志

| 项 | 数 |
|---|---|
| `logx` 导入者 | 7（3 个非测试 + 4 个测试） |
| 标准库 `log` 导入 | 18 文件 |
| `log.Printf/Println/Fatalf` | 131 处 / 18 文件 |
| `log/slog` | 9 文件（含 `logx` 自身） |

**判定**：这是**已知的、有意分阶段**的迁移，不是没人发现。`internal/logx/logx.go:3-8` 的包注释明确写了“全仓库约 60 处 log.Printf……迁移策略是新代码走 slog、旧调用点逐步迁”，并指向 `docs/observability-and-security-tradeoffs.md`。本次不把它算作新的重复问题，也不建议在去重 lane 里顺手大改日志（高 churn、低行为收益）。注：注释说“约 60 处”，我数到 131 处（含测试），说明注释是旧快照，不是 60 这个数有约束力。

### F8 配置加载（env / JSON / settings）

| 项 | 数 |
|---|---|
| `os.Getenv`/`LookupEnv` | 322 / 137 文件（含测试） |
| `internal/config` 导入者 | 2（`cmd/bridge/configcheck.go`、`internal/agents/config.go`） |
| 本地 env 辅助 | `cmd/bridge/serve.go:273-310` 的 `envInt64/envBool/envFloat64/envDuration`；`acp-remote/cred_dispatch.go:434` 的 `envSeconds` |
| on/off 解析器 | 4（见 F2） |
| JSON config loader | 3 个包级 `LoadConfig`（router/credbroker/channelhealth）+ 2 个调用方 loader |

**判定**：
- `internal/config` 的文档说自己是“唯一的 env 解析入口”，但实际只有 2 个导入者，主服务 `cmd/bridge/serve.go` 反而用本地 helper。这是**文档与使用现状的落差**，属于结构性问题，不是单纯重复。
- 真正可立即共享的是小解析原语（on/off、带默认值的 env int/bool/duration），约 40 行；把 322 个 env 读取全部迁进 config 是另一个大工程，风险高，不应混进去重批次。

### F9 派发 / 队列 / reconciler 共用判定

| 项 | 数 | 备注 |
|---|---|---|
| live/alive/stale/zombie/silent 命名函数 | 303 / 147 文件 | 大量是测试与不同域，不能当重复数 |
| PID starttime 相关 | 32 / 8 文件 | 两套真实实现：`sched/probe.go:323-390`、`taskqueue/taskqueue.go:332-365` |
| claim/lease 状态迁移 | 94 / 24 文件 | 已由 `execmodel/state.go`、`dispatch/ledger.go` 表达，多为调用点 |
| reconciler 入口 | 43 / 16 文件 | 含在飞 `lanelledger/reconcile.go`（未审） |
| stale prune 函数 | 15 / 10 文件 | `dispatch.ExpireStale`、`lanequeue.RecoverStale`、`execstate.PruneStale`、`relayctl.PruneStale` 等 |

**判定**：
- 唯一**真同**是 PID starttime 存活判断（约 50 行，含 `/proc/<pid>/stat` 解析）。`procutil.Alive` 只有 kill(0)，不能替代 starttime 校验（PID 复用）。
- 其余是**同名不同域**：`ExpireStale` 管 dispatch JSONL，`RecoverStale` 管 lanequeue SQLite grant，`PruneStale` 管 execstate 死亡标记，`relayctl.PruneStale` 管 relay 控制项。它们共享“读-判-写”的骨架，但锁、存储、判定条件都不同；只适合共享底层文件原语，不适合合成一个 reconciler。

### F10 冒烟 / 测试夹具

| 项 | 数 |
|---|---|
| `httptest.NewServer` | 273 / 125 Go 文件（另有 10 处在 `scripts/acceptance/*.fixture`） |
| `t.TempDir()` | 1252 / 374 Go 文件（另有 17 处 fixture） |
| fixture/store helper 命名函数 | 46 / 37 Go 文件（另有 5 处 fixture） |
| fake backend/exec/lease/session server | 32 / 10 Go 文件（另有 17 处 fixture） |

**判定**：
- `/v1/health` 的假服务器至少 8 处重复（`router_test.go:21`、`dash/dash_test.go:38`、`cmd/acp-remote/main_test.go:159`、`resume_state_test.go:133`、`preflight` 3 处、`server` 2 处等），骨架都是“httptest + 路径判断 + JSON 回包”。
- 4 个 git test helper 近同（见 F1）。
- 但每个 fake 返回的字段是包特有的，**不能合并成一个万能 fake**；只能先加 `internal/testutil` 的小工具，再只迁移逐字相同的部分。风险低，churn 大。

### F11 dash 前后端辅助

| 项 | 数 |
|---|---|
| `page.go` 内联 JS 函数 | 141（两个 `<script>` 块：17-27、1655-4599） |
| `DataSourceEnvelope` 相关 | 51 处（42 非测试），全部在 `internal/dash` |
| `dash` 与 `dashcollect` 同名函数 | 0（除方法 `Run`） |

**判定**：
- 我抽查了 `render`、`renderGrid`、`renderTaskRows`、`pageSlice`、`decorateTables`、`offlineGroupHtml`，在 `page.go` 内**各只有 1 个定义**；之前 `rg -o` 看到的“×2”来自 `deploy/docker/pi-acp-mcp-patched-dist.js`（87 个函数）和测试文件，不是同一份前端里的重复。**没有证据支持“dash 内联 JS 有大量重复函数”**，不要据此合并。
- `DataSourceEnvelope` 是 dash 内部的数据源信封，没有跨包副本；`dashcollect` 是写侧快照，`dash` 是读侧展示，同名语义不同的 lease 状态函数（`dashcollect.leaseState` vs `dash.leaseLifecycleState`）属于**表面相似**。
- 唯一小重复是 `writeJSON`/`writeJSONStatus` 的头部两行，收益很低。

### F12 补充族：原子文件写（不在原 11 族里，但量最大）

| 项 | 数 |
|---|---|
| 同时含 `os.CreateTemp` 与 `os.Rename` 的文件 | **44** |
| 其中 `Chmod + Sync + Rename` 全有 | 24 |
| 有 `Chmod` 无 `Sync` | 16 |
| 无 `Chmod` | 4 |
| `os.CreateTemp` / `os.Rename` 全仓 | 49 / 71 文件（52 / 77 处，含测试与脚本） |

**判定**：这是**真同度最高的原语**：同一套“同目录临时文件 → chmod → write → fsync → close → rename → 出错清理”。差异是显式策略：mode（0600/0644）、是否 fsync、目录权限（0700/0755）、临时名前缀、是否 fsync 目录。典型：
`relayctl/relayctl.go:327`、`execstate/reporter.go:289`、`executor/apply.go:505`、`acp-remote/session_git_snapshot.go:657`、`sched/policy.go:545`、`sched/lease.go:185-213`、`sched/affinity.go:391-419`、`placement/placement.go:192-227`、`providerstatus/providerstatus.go:220-246`、`taskqueue/taskqueue.go:301-322`、`spawn_breaker.go:68-99`、`artifact_breaker.go:63-94`。
**不该合并的反例**：`a2a/artifact.go`（流式大对象，临时路径生命周期不同）、`archive/tar.go`（目录/归档解包，不是单文件 JSON）。

---

## 2. 已有共享模块清单与未复用原因（③）

| 模块 | 现有能力 | 采用情况 | 为什么没被复用（证据） | 可补的接口 |
|---|---|---|---|---|
| `internal/client` | `Health`、Exec、会话、签名 | 38 个非测试导入者；`Health` 5 处调用 | 不是“没人用”：`executor/onboard.go:639` 是唯一真重复却手写了 GET；`credtools` 打 broker `healthz`、`channelhealth` 要模型 API 分类，不能用同一个 Health | 把 `Health` 的超时/错误分类暴露到 executor 足够用的程度；不要加万能 probe |
| `internal/bridgedb` | 统一 DB Store、schema、migration | 32 个非测试导入者 | `sqliteDSN` 和 `init` 都是**未导出**（`store.go:292,309`），外部包只能复制；migration 表名/错误类型也写死 | 导出 DSN profile / 通用 migration runner（§3 B2/B3） |
| `internal/procutil` | `Alive`、信号、进程组、Windows job | 14 个非测试导入者 | `Alive`（`procutil.go:82`）只做 kill(0)，没有 starttime API；`sched`/`taskqueue` 要防 PID 复用只能各写一套 | `StartTicks` / `AliveWithStart`（B5） |
| `internal/session` | `Backoff` full-jitter 状态机 | 4 个非测试导入者 | 它是 session 域的状态机，带自己的 attempt 和 RNG；`executorlink` 需要 per-backend attempt map，不能直接持有同一个对象 | 导出纯 `FullJitter(attempt, base, cap, factor, rng)`（B7） |
| `internal/logx` | JSON slog 安装/构造 | 7 个导入者 | **有意分阶段**：包注释 `logx.go:3-8` 明说旧 `log.Printf` 逐步迁，不在一次改动里全换 | 暂无；不在本批做 |
| `internal/config` | env schema、范围校验、`Load` | 2 个导入者 | 覆盖面只到 bridge 主配置；`serve.go` 仍用本地 `envInt64/envBool/envDuration`，`acp-remote`/`credgate` 各有 switch 解析 | 抽出中立的 on/off 与 env 基础类型（B8） |
| `internal/fslock` | 跨进程文件锁、SQLite writer lock | 27 个非测试导入者 | **已经成功共享**，不是问题；它缺的是配套的原子写原语 | 与 `fsutil` 组合（B1） |
| `internal/credbroker` | `Capability`/`Grant`/binding/audit 类型 | 14 个非测试导入者 | 类型已单一来源；env 开关解析在包外各写一份 | `credenv`（B8） |
| `internal/lanequeue` | lane 队列 SQLite store | `bridgedb`/`dash`/`dynconc` 等读 | 与 `bridgedb` 是**不同 DB / 不同写者**，不应合并 store；只共享 DSN/打开原语 | B2 |
| `internal/credtools` | git helper、lease、doctor | 10 个非测试导入者 | git helper 与 credbroker 的内部 `runGit` 是不同层（前者面向 lane 配置，后者面向 broker relay） | 先共享底层 git exec（B6） |
| `internal/envsep` | 路径列表分隔 | 5 个导入者 | 已共享，不重复 | - |
| `internal/dash` 的 `DataSourceEnvelope` | dash 数据源信封 | 仅 dash | 无跨包副本，不需要抽 | - |

**小结**：仓库不是“没有共享模块”，而是**共享模块的导出面不够**（bridgedb 的 DSN/migration、procutil 的 starttime、session 的纯退避公式），加上**策略性差异被误当成重复**（SQLite pragma、writeJSON 头、probe 分类）。

---

## 3. 模块化分批（④）

排序口径：`收益 ≈ 可删重复行 × 复用点`，`风险 ≈ 数据安全 × 回归面`，按收益/风险从高到低。每批都是**独立可回滚的小批**，不与 P0 混做，不做 big-bang。

| 序 | 批次 | 目标 | 点数 | 粗估删除/新增 | 风险 |
|---|---|---|---|---|---|
| 1 | B1 原子文件写 | `internal/fsutil` | 44 文件（首批 12） | ~500-700 / ~100 | 中 |
| 2 | B2 SQLite DSN/Open | `internal/sqliteutil` | 16 open + 4 DSN + 4 手写 | ~150 / ~80 | 中高 |
| 3 | B3 migration runner | `internal/dbschema` | 2 runner + 2 DDL | ~45 / ~70 | 中高 |
| 4 | B4 breaker 状态文件 | `internal/breakerfile` | 2 文件 / 171 公共行 | ~120 / ~70 | 中 |
| 5 | B5 PID starttime 存活 | `internal/procstat`（或 procutil） | 2 实现 | ~50 / ~45 | 中 |
| 6 | B6 credbroker git exec + audit deny | `credbroker/gitexec.go`、`audit_event.go` | 2 runGit + 3 auditAllow + 4 deny | ~80 / ~50 | 中 |
| 7 | B7 full-jitter 纯函数 | `internal/backoff` | 2 调用者 | ~10 / ~10 | 低 |
| 8 | B8 cred env 开关 | `internal/credenv` | 5 处 / 4 解析器 | ~30 / ~15 | 低 |
| 9 | B9 executor probe 复用 client.Health | `internal/executor` | 1 | ~25 / ~5 | 低 |
| 10 | B10 测试夹具工具 | `internal/testutil` | 4 git + ~8 health fake | ~100 / ~40 | 低（churn 大） |
| 11 | B11 微工具 / 日志（延后） | `internal/strutil` 等 | 5+4+4+2 | ~40 / ~20 | 低 |

### B1 原子文件写

- **范围文件**：首批 12 个代表点：`relayctl/relayctl.go:327-360`、`execstate/reporter.go:289-323`、`executor/apply.go:505-520`、`acp-remote/session_git_snapshot.go:657-680`、`acp-remote/spawn_breaker.go:68-99`、`acp-remote/artifact_breaker.go:63-94`、`sched/policy.go:545+`、`sched/lease.go:185-213`、`sched/affinity.go:391-419`、`placement/placement.go:192-227`、`providerstatus/providerstatus.go:220-246`、`taskqueue/taskqueue.go:301-322`。其余 32 个按同一模式逐批迁。
- **目标模块/接口草案**：
  ```go
  package fsutil
  type AtomicOptions struct {
      Mode        fs.FileMode // 必填：0600 / 0644
      Sync        bool        // fsync 文件后再 rename
      SyncDir     bool        // rename 后 fsync 父目录
      DirMode     fs.FileMode // 0 = 不创建目录
      TempPattern string      // 空 = ".<base>-*"
  }
  func WriteFileAtomic(path string, data []byte, opt AtomicOptions) error
  func WriteJSONAtomic(path string, v any, opt AtomicOptions) error // MarshalIndent + "\n"
  ```
- **行为不变量**：最终字节逐字相同；最终 mode 相同；临时文件必须在同目录（rename 原子）；任何错误路径都删除临时文件；`write → chmod → sync → close → rename` 的顺序不变；不吞 rename 错误；不改变调用方的目录权限策略；不加新的 fsync 到原本不 fsync 的调用者（反过来也不行）。
- **可执行验收**：表驱动等价测试，固定 `{mode:0600/0644, sync:true/false, dir:存在/不存在, write 失败}`，分别用旧函数和新函数写同一 fixture，比较 `bytes`、`stat.Mode()`、目录内残留临时文件；failing-first 用例：`relayctl` 期望 0644，若 helper 默认 0600 必须失败（证明 mode 是显式策略）。
- **冒烟/回归**：`go test ./internal/fsutil ./internal/relayctl ./internal/execstate ./internal/executor ./internal/sched ./internal/placement ./internal/providerstatus ./internal/taskqueue ./cmd/acp-remote`；再加 breaker/relayctl 的 round-trip 单测。
- **风险**：中。mode 错会让状态文件不可读或泄露；漏 sync 会在掉电时回滚。缓解：一次一个调用点，先做“字节+mode+sync 全等价”的测试，再换实现。
- **规模**：44 个点全做约删 500-700 行、加 100 行 helper + 150 行测试；首批 12 点约删 180 行。

### B2 SQLite DSN / Open

- **范围文件**：`bridgedb/store.go:234-306`、`lanequeue/store.go:294,325,2258`、`lanequeue/status.go:78`、`lanequeue/export.go:39`、`credevents/schema.go:175-233`、`credevents/query.go:46`、`lanelledger/queue.go:67`、`lanelledger/backfill.go:102`、`dynconc/demand.go:156`、`supplyread/supplyread.go:122-135`、`laneqsink/spawn.go:57,158,175`。
- **目标模块/接口草案**：
  ```go
  package sqliteutil
  type Profile struct {
      ReadOnly, Immutable bool
      BusyTimeout         time.Duration
      Synchronous         string // "NORMAL" / "FULL"
      CacheSizeKB         int    // 负数表示 KiB
      MmapSize            int64
      ForeignKeys         bool
      TxLockImmediate     bool
  }
  var (
      BridgeWriter     = Profile{BusyTimeout: 5 * time.Second, Synchronous: "NORMAL", CacheSizeKB: -4096, ForeignKeys: true, TxLockImmediate: true}
      LaneQueueWriter  = Profile{BusyTimeout: 5 * time.Second, Synchronous: "FULL", ForeignKeys: true, TxLockImmediate: true}
      CredEventsWriter = Profile{BusyTimeout: 5 * time.Second, Synchronous: "NORMAL", CacheSizeKB: -4096, MmapSize: 0, ForeignKeys: true, TxLockImmediate: true}
      Reader           = Profile{ReadOnly: true, BusyTimeout: 5 * time.Second}
      PassiveReader    = Profile{ReadOnly: true, Immutable: true}
  )
  func DSN(path string, p Profile) string
  func Open(path string, p Profile) (*sql.DB, error) // 内部 SetMaxOpenConns(1)
  ```
- **行为不变量**：每个调用点的 pragma 多重集逐项不变（尤其 `lanequeue` 的 `synchronous(FULL)`、`credevents` 的 `mmap_size(0)`、`bridgedb` 的 `cache_size(-4096)`、`supplyread` 的 `immutable=1`）；只读仍是 `mode=ro`；URL 转义等价且差异显式（`lanelledger/queue.go:67` 手写 `?`→`%3f`，同包 `backfill.go:102` 却没转义，含 `?` 的路径现在行为不同；统一后要么两处都转义作为**单独声明的行为修复**，要么保留各自现状，不能静默改变）；`Open` 返回的连接数上限仍是 1；不额外 ping、不额外建 sidecar；错误原样返回，由调用方加前缀。
- **可执行验收**：对 9 个 profile 做 golden DSN 表（旧字面量 vs 新 `DSN`）；用临时 DB 打开后断言 `PRAGMA journal_mode/synchronous/busy_timeout/foreign_keys/cache_size/mmap_size`；failing-first：断言 `lanequeue` 的 `synchronous` 是 FULL（2）而不是 NORMAL（1）；被动读者测试：打开后目录中不出现 `-wal/-shm`。
- **冒烟/回归**：`go test ./internal/bridgedb ./internal/lanequeue ./internal/credevents ./internal/laneqsink ./internal/lanelledger ./internal/supplyread ./internal/dynconc ./cmd/bridge`；再用临时库跑一次 `bridge db health`（若该子命令在基线可用）。
- **风险**：中高。pragma 改变会影响持久性、并发和被动读副作用；`docs/bridge-unified-db-design.md` 明确写了 writer 的期望参数与“`mode=ro` 也可能建 WAL/SHM”。缓解：profile 作为数据逐项 golden，先不改任何 profile。
- **规模**：约删 150 行（16 个 open 块 + 4 个 DSN 函数），加 ~80 行 helper + ~200 行测试。

### B3 migration runner

- **范围文件**：`bridgedb/store.go:309-363`、`bridgedb/schema.go:1117`、`credevents/schema.go:247-254,404-466`。
- **目标模块/接口草案**：
  ```go
  package dbschema
  type Migration struct { Version int; Name, SQL string }
  type Runner struct {
      DB             *sql.DB
      Table          string
      CurrentVersion int
      NowMS          func() int64
      AppliedBy      string
      ErrorPrefix    string
      ErrTooNew      error
      ErrChanged     error
      After          func(ctx context.Context, tx *sql.Tx) error // 可选
  }
  func (r *Runner) Apply(ctx context.Context) error
  ```
- **行为不变量**：SQL 语句顺序与事务边界完全一致（表外建表 → 读 max → too-new → `BeginTx` → 表内建表 → 再读 max → too-new → 逐条 checksum/跳过/执行/插入 → `After` → commit）；checksum 是 `sha256` 的 `%x`；迁移按声明顺序；表名保持 `schema_migrations` / `cred_schema_migrations`；错误前缀与错误类型保持（`bridgedb.ErrMigrationChanged` vs `credevents.ErrInvalid`）；`credevents` 的 `user_version` 只在值为 0 时播种，`bridgedb` 不播种。
- **可执行验收**：等价 harness：用同一组 3 条 fixture migration，分别跑旧 runner 与新 runner 到两个临时 DB，比较所有表的行、`schema_migrations` 内容、`PRAGMA user_version`、以及错误文本；场景覆盖：空库、已应用 2 条、checksum 被改、schema too new、两个 runner 并发。failing-first：checksum 被改时必须返回对应的错误类型。
- **冒烟/回归**：`go test ./internal/bridgedb ./internal/credevents ./cmd/bridge -run 'DB|Schema|Migrat|Canary'`；若 CLI 可用，跑 `bridge db canary`（见 `cmd/bridge/db_canary.go`）。
- **风险**：中高。migration 错会损坏共享 `bridge.db` 或让旧二进制误开新 schema。缓解：不改变算法，只参数化；在临时库上双跑对比；永不自动 downgrade。
- **规模**：约删 45 行，加 ~70 行 + ~180 行测试。

### B4 breaker 状态文件

- **范围文件**：`cmd/acp-remote/spawn_breaker.go:43-128,213-257`、`cmd/acp-remote/artifact_breaker.go:38-120,161-175`。
- **目标模块/接口草案**：
  ```go
  package breakerfile
  type Entry interface{ BreakerUntilUnix() int64 } // acp-remote 的两个 entry 各加一个方法
  type State[T Entry] struct {
      Version  int               `json:"version"`
      Backends map[string]T      `json:"backends"`
  }
  type Store[T Entry] struct { Path string; Version int }
  func (s Store[T]) Load() State[T]
  func (s Store[T]) Open(backend string, now time.Time) (T, bool) // 保持现状：读不加锁
  func (s Store[T]) Update(now time.Time, fn func(*State[T]) error) error // 加锁 → prune → fn → 原子写
  ```
- **行为不变量**：磁盘 JSON 的字段名与每个 entry 的字段集不变（用泛型 `T` 原样序列化，不能用统一 entry 丢字段）；`Version` 仍被强制；文件 0600、目录 0755；锁文件是 `<path>.lock`（0600，独占）；`Open` 仍是**不加锁读**（现状如此，本批不改）；prune 条件仍是 `UntilUnix <= now.Unix()`；空/损坏文件仍回初始化 map；写仍是 temp+sync+rename；`BRIDGE_SPAWN_BREAKER` / `BRIDGE_ARTIFACT_BREAKER` 的环境变量解析留在 acp-remote。
- **可执行验收**：用旧实现生成 golden 状态文件（spawn 含 `failures`/`error_code`，artifact 最小字段），新实现读→改→写后比较语义 JSON 相等、字段集相等、mode 相等；并发两个 goroutine `Update` 不丢条目；failing-first：artifact 的 2 分钟 TTL 和 spawn 的 `spawnBreakerTTL = artifactBreakerTTL` 必须各自保留。
- **冒烟/回归**：`go test ./cmd/acp-remote -run 'Breaker|Spawn|Artifact'`；相关 acceptance fixture 如 `scripts/acceptance/okx-spawn-rootfix*` 若可离线跑。
- **风险**：中。breaker 影响失败转移；状态文件读错会导致重复打坏后端。缓解：泛型 entry 不改字段，先双写/双读测试。
- **规模**：约删 120 行，加 ~70 行 + ~120 行测试。

### B5 PID starttime 存活

- **范围文件**：`internal/sched/probe.go:323-390`、`internal/taskqueue/taskqueue.go:326-365`、`internal/procutil/procutil.go:82`。
- **目标模块/接口草案**（可放 procutil 的新文件，Linux 实现 + 非 Linux 回退）：
  ```go
  func StartTicks(pid int) (uint64, bool)
  func StartTicksAt(procRoot string, pid int) (uint64, bool)
  func AliveWithStart(pid int, startTicks uint64) bool
  ```
- **行为不变量**：`pid <= 0` 返回 false；`ticks == 0` 只检查存活；解析从最后一个 `)` 之后开始，`starttime` 是第 22 字段（`fields[19]`）；文件缺失/短行/非数字返回 false；`sched.procAgeSeconds` 仍用 `/proc/uptime` 与 USER_HZ=100；`taskqueue.SelfStartTicks` 与 `sched.SelfStartTicks` 结果一致。
- **可执行验收**：用合成 `/proc/<pid>/stat` 表驱动：正常、comm 含空格、comm 含 `)`、短行、非数字 starttime、文件不存在；旧实现与新实现结果逐个相等；再加 `StartTicks(os.Getpid()) == SelfStartTicks()`。failing-first：comm 为 `a)b` 时按第一个 `)` 切会错，必须用最后一个 `)`。
- **冒烟/回归**：`go test ./internal/sched ./internal/taskqueue ./internal/procutil ./cmd/acp-remote ./internal/server`。
- **风险**：中。误判活/死会导致重复派发或误杀租约。缓解：只搬解析，不改调用方的超时与阈值。
- **规模**：约删 50 行，加 ~45 行 + ~100 行测试。

### B6 credbroker git exec + audit deny

- **范围文件**：`credbroker/bundle.go:685-704,708-745`、`credbroker/gitrelay.go:1261-1296,1299-1360`、`credbroker/apirelay.go:347-380`、`credbroker/airelay.go:393-405`、`credbroker/server.go:549-565`（错误 writer）、`credbroker/audit.go:46`（已有 `AuditSink`）。
- **目标模块/接口草案**（留在 credbroker 包内，避免把 `Denial` 类型外移）：
  ```go
  type gitExec struct {
      Bin, Dir string
      Env      []string
      Stdin    io.Reader
      Timeout  time.Duration
      StderrInError  bool // gitrelay: error 带 stderr
      StderrInOutput bool // bundle: 返回字节含 stderr
  }
  func (g gitExec) Run(ctx context.Context, args ...string) ([]byte, error)

  type denySpec struct {
      kind    string                                  // "" 或 KindAPI
      detail  func(*http.Request) string
      respond func(http.ResponseWriter, *Denial)
      enrich  func(*Event, *Denial, *http.Request)     // 各 relay 的字段差异放这里
  }
  func writeDenyEvent(audit AuditSink, cap *Capability, d *Denial, r *http.Request, spec denySpec)
  func auditAllowOrDeny(audit AuditSink, ev Event, entry, op string) *Denial
  ```
- **行为不变量**：git 默认 env 仍是 `os.Environ() + GIT_TERMINAL_PROMPT=0 + GIT_ASKPASS=`；`bundle` 失败返回 `stdout+stderr`、错误文本 `git %s: %w`；`gitrelay` 失败只返回 stdout、错误文本含 trim 后的 stderr；`gitrelay` 的 timeout 仍由 ctx 派生；audit row 的字段按 relay 分别保持（API 才设 `Kind=KindAPI`，git push 才设 `TargetRef/GrantType`）；deny 的 audit 写失败仍被忽略、仍返回拒绝；allow 的 audit 失败仍 fail-closed；响应的 `writeDenial`/`writeAPIError`/`writeAIError` 与 status 映射不变。
- **可执行验收**：用假 git 脚本（成功、exit 1 带 stderr、sleep 超时）比较旧/新返回字节与 `err.Error()` 全串；用内存 audit writer 捕获 4 条 deny 与 3 条 allow 的 `Event` 结构体，逐字段比较。failing-first：bundle 的输出必须含 stderr，gitrelay 的输出必须不含 stderr。
- **冒烟/回归**：`go test ./internal/credbroker -run 'Git|Bundle|Deny|Audit|Relay|Capability'`。
- **风险**：中。这是凭据与审计路径；字段漏写会造成不可审计的 allow。缓解：先只抽 git exec（行为可 diff），audit 合并单独一小步。
- **规模**：约删 80 行，加 ~50 行 + ~120 行测试。

### B7 full-jitter 纯函数

- **范围文件**：`internal/session/backoff.go:37-56`、`internal/executorlink/executorlink.go:334-352`。
- **目标模块/接口草案**：
  ```go
  package backoff
  func FullJitter(attempt int, base, max time.Duration, factor float64, randInt63n func(int64) int64) time.Duration
  ```
- **行为不变量**：`bound = base * factor^attempt`；`bound > max` 或 `+Inf` 时取 max；`bound <= 0` 返回 0 且**不调用** RNG；否则恰好调用一次 `randInt63n(int64(bound))`；attempt 的递增仍留在调用方（session 的 `Next` 与 executorlink 的 per-backend map 不变）。
- **可执行验收**：用固定 seed 的 `rand.New` 对旧/新各跑 10,000 次，逐次比较 duration；failing-first：`bound` 溢出为 `+Inf` 时必须等于 max。
- **冒烟/回归**：`go test ./internal/session ./internal/executorlink ./internal/sessionclient ./cmd/acp-remote`。
- **风险**：低。只抽纯数学，不搬状态。
- **规模**：约删 10 行，加 ~10 行 + ~40 行测试。

### B8 cred env 开关

- **范围文件**：`credtools/lease.go:50-76`、`credtools/install.go:355`、`credtools/doctor.go:752`、`credgate/gate.go:394`、`acp-remote/cred_dispatch.go:62,325,337,410`、`config/config.go:494`。`acp-remote` 的 `envOnValue`/`envOff` 只作对照，不并入本批（`envOff` 有额外词表）。
- **目标模块/接口草案**：
  ```go
  package credenv
  const EnvCapabilityOnly = "BRIDGE_CRED_CAPABILITY_ONLY"
  // 返回 value、是否出现；空串时 set=false，由调用方决定默认值。
  func ParseOnOff(raw string, onInvalid func(string) error) (value, set bool, err error)
  ```
- **行为不变量**：真值表不变（`1/true/yes/on`，`0/false/no/off`，大小写与首尾空白不敏感）；空串的三种策略由调用方保留（false / 默认 / 报错）；错误文案由 `onInvalid` 保留原文（英文或中文）；常量字符串只留一处。
- **可执行验收**：对 `{"", "on", "OFF", "yes", "2", " true "}` × 4 个旧解析器，比较 `(bool, err.Error())` 与新 wrapper 的组合结果。failing-first：空串在 `parseCapabilityOnly` 与 `parseOnOff` 下必须仍是不同结果。
- **冒烟/回归**：`go test ./internal/credtools ./internal/credgate ./internal/config ./cmd/acp-remote ./cmd/cred-lease`。
- **风险**：低。只改解析入口，不改默认值。
- **规模**：约删 30 行，加 ~15 行 + ~60 行测试。

### B9 executor probe 复用 `client.Health`

- **范围文件**：`internal/executor/onboard.go:639-665`。
- **目标模块/接口草案**：不新建包；`probeSessions` 改为 `client.New(client.Backend{Name: "executor", URL: strings.TrimRight(backendURL, "/")}).Health(ctx)`，外层 `context.WithTimeout(ctx, 2*time.Second)`。
- **行为不变量**：2 秒超时；传输错误 / 非 200 / JSON 解码失败 → `(0, false)`；HTTP 200 即使 `ok:false` 也返回 `(h.Sessions, true)`（现状不检查 `ok`）；末尾 `/` 归一化；不引入签名头（`Health` 本身不签名）。
- **可执行验收**：httptest 矩阵：200 合法、200 非法 JSON、200 `ok:false`、500、慢响应 >2s；旧/新返回值逐个相等。failing-first：`backendURL` 带尾 `/` 时不能请求到 `//v1/health`。
- **冒烟/回归**：`go test ./internal/executor -run 'Probe|Session|Onboard'`。
- **风险**：低。唯一真重复的探活点。
- **规模**：约删 25 行，加 ~5 行 + ~40 行测试。

### B10 测试夹具工具

- **范围文件**：`branchcleanup/branchcleanup_test.go:608`、`lanelledger/settle_branch_test.go:13`、`cmd/bridge/branch_precheck_test.go:13`、`cmd/acp-remote/session_git_snapshot_test.go:60`；`router_test.go:21`、`dash/dash_test.go:38`、`cmd/acp-remote/main_test.go:159`、`resume_state_test.go:133`、`preflight/*_test.go`、`server/*_test.go` 中的 `/v1/health` fake。
- **目标模块/接口草案**：
  ```go
  package testutil
  func RunGit(t *testing.T, dir string, env []string, trim bool, args ...string) string
  func HealthServer(t *testing.T, handler http.HandlerFunc) *httptest.Server
  ```
- **行为不变量**：每个 helper 的 git 身份 env、`GIT_CONFIG_NOSYSTEM`、`-C` vs `Dir`、是否 `TrimSpace` 都通过显式参数保留；fake server 的路径/字段/状态码由 handler 决定，helper 只负责 httptest 生命周期。
- **可执行验收**：等价验收 = 迁移前后同一批测试全绿：`go test ./internal/branchcleanup ./internal/lanelledger ./cmd/bridge ./cmd/acp-remote ./internal/dash ./internal/router ./internal/preflight ./internal/server`；另加一个 helper 自身的表驱动测试（trim 真/假、env 合并）。
- **冒烟/回归**：同上。
- **风险**：低（只动测试），但 churn 大、容易碰在飞测试文件。缓解：只迁逐字相同的 helper，按包分批。
- **规模**：约删 100 行，加 ~40 行 + ~60 行测试。

### B11 微工具 / 日志（延后）

- **范围文件**：`firstNonEmpty` 5 处（`cmd/bridge/sched.go:620`、`credgate/gate.go:412`、`acp-remote/cred_refresh.go:84`、`sched/overflow.go:43`、`a2aacp/acp.go:653`）、`containsString` 4 处、`expandHome` 4 处、`fresh` 2 处（`supplyread:279`、`bridgedb/supply_watermark.go:418`）。
- **目标模块/接口草案**：
  ```go
  package strutil
  func FirstNonEmpty(trim bool, vals ...string) string
  func Contains(list []string, want string) bool
  func ExpandHome(p string) string
  package freshness
  func Fresh(atMS, nowMS, maxAgeMS int64) bool
  ```
- **行为不变量**：`firstNonEmpty` 有 3 种语义（返回原值、返回 trim 值、只判非空不 trim），必须用 `trim` 参数显式保留；`expandHome` 4 份实现要先逐份对比再合并；`fresh` 的 `-60s` 未来偏移保护必须保留（`dynconc.freshness` 是另一种语义，不并）。
- **可执行验收**：每组表驱动（含 `"  "`、`" x "`、空列表）比较旧/新；`fresh` 用边界 `age = maxAge, maxAge+1, -60s, -60s-1`。
- **冒烟/回归**：对应包 `go test`。
- **风险**：低，收益也低。**建议延后**，不与前 10 批混做。
- **规模**：约删 40 行，加 ~20 行 + ~80 行测试。

---

## 4. 不该合并的反例（⑤）

| 对象 | 为什么不能合并 |
|---|---|
| `events` 表：`bridgedb/schema.go:383` vs `lanequeue/store.go:388` | 同名不同义：前者是 bridge 事件日志（event_id/source/level/trace/session…），后者是 lane 票事件（ticket_id/dispatch_id/kind/ts_ms）。分属两个 DB，列没有一项语义相同。 |
| `credbroker.Capability`（`capability.go:191`） vs `dispatch.CapabilityCheck/Failure`（`ledger.go:428,455`） | 同一个词，不同概念：前者是“这张凭据能做什么”的授权声明；后者是“后端能力/预算校验”的结果。合并会混淆凭据与调度容量。 |
| `firstNonEmpty` 5 份 | 看似逐字相同，实际 3 种语义：返回原值（`cmd/bridge/sched.go`、`sched/overflow.go`）、返回 trim 值（`credgate`、`acp-remote`）、只判 `v != ""` 不 trim（`a2aacp`）。无参数合并会改空白行为。 |
| `supplyread.fresh` vs `bridgedb.supplyFresh` vs `dynconc.freshness` | 前两者是真同（4 行，含 `-60s` 未来偏移保护）；`dynconc.freshness` 把负年龄 clamp 到 0、秒粒度、阈值语义也不同。三者不能并成一个。 |
| `channelhealth.runProbe` vs `client.Health` | channelhealth 要区分模型 API 的 401/429/5xx/超时/内容错误并驱动 half-open；`client.Health` 只理解执行端 health JSON。合并会丢掉失败分类。 |
| `credtools.probeBroker` vs `client.Health` | 前者打 broker `healthz`，后者打执行端 `/v1/health`；前者还通过 `DoctorOptions.HTTPGet` 注入测试。端点与可测性都不同。 |
| `dash.leaseLifecycleState` vs `dashcollect.leaseState` | 前者是展示层的租约/执行端状态与中文文案；后者是写入快照时的持久化状态归一。输入类型和输出去向都不同。 |
| `writeJSON` 8 份（7 文件） | header/status 差异是契约：dash 要 `no-store` 与 `charset`，server 什么都不设，credbroker 写 status，`cmd/bridge/tasks.go` 收 `io.Writer`。只能抽可参数化骨架，不能合成一个默认。 |
| `writeJSONAtomic` 4 份 | mode 0600 vs 0644、sync vs 不 sync、临时名策略都不同。统一默认值会要么泄露（0600→0644）要么丢持久性（sync→不 sync）。 |
| `session.Backoff` vs `executorlink.nextBackoff` | 数学同，但状态所有权不同：单流 attempt vs per-backend map + 可注入 RNG。只共享纯函数。 |
| `spawnBreaker` vs `artifactBreaker` | 状态文件骨架同，但策略不同：spawn 有 failures/error code/deterministic 过滤/retry backoff；artifact 只有 2 分钟短 TTL。只共享 store。 |
| `procutil.Alive` vs starttime 存活 | `Alive` 只回答“这个 PID 现在存在”，不回答“还是同一个进程”。用它替换 starttime 校验会重新引入 PID 复用误判。 |
| `a2a/artifact.go` / `archive/tar.go` 的 rename | 不是单文件 JSON 原子写：前者是流式大对象生命周期，后者是归档/目录解包。套用 `WriteFileAtomic` 会破坏流式语义。 |
| `page.go` 内联 JS vs `deploy/docker/pi-acp-mcp-patched-dist.js` | 不同 bundle；`page.go` 内抽查的函数名各只有 1 个定义。没有证据就合并会制造假重复。 |

---

## 5. UNKNOWN（⑥，缺失 ≠ 0）

- **beta 继续漂移**：盘点后 beta 已过 `478f2bd8`；本报告不覆盖之后的提交。
- **7454 / 7446 的分支名与 diff**：任务只给了短号；ls-remote 未解析出对应分支，未读 diff，可能包含与本盘点重叠的改动。
- **7455 reconciler**：`080e4719` 的 747 行 `reconcile.go` 未审；它可能自带新的重复（也可能正是去重的产物），本次不下结论。
- **7413/7414**：基线树 0 命中，但其实际探活改动未读；不能断言它们不会与本报告的 probe 批次冲突。
- **rg 下界**：接口/方法调用、反射、生成代码、build tag 分支（如 Windows 文件）可能漏计；数字不是完备集。
- **Windows 侧**：本机是 Linux；`procutil_windows.go`、`dash/*_windows.go` 的重复与行为未验证。
- **测试未跑**：本 lane 是纯文档，没有执行 `go test`；因此“合并后测试仍绿”是计划，不是已证事实。已知基线上有 `cmd/acp-remote` 的 `TestDeferredSessionNewFrameIsSingleLineNDJSON` 清理失败（见 `docs/bridge-unified-db-design.md` 的 verification receipt），将来跑测试时要先区分基线失败。
- **性能**：合并后对热路径（每次派发/每次 dash 刷新）的影响未测量。
- **44 个原子写点**：是静态计数；其中哪些在真实路径上、哪些已被淘汰，未逐个确认。
- **SQLite pragma 的实测效果**：`immutable=1` 不建 sidecar、`synchronous(FULL)` 的持久性收益，只依据代码注释与设计文档，本 lane 未做实验。
- **文档与实现的落差**：`internal/config` 声称唯一 env 入口，但实际 2 个导入者；这是结构性观察，不代表有 bug。

---

## 6. 结算

- 分支：`fix/bridge-dedup-inventory-20261221`（只推自己的报告分支；未推 main/beta）。
- 交付物：本报告、`inventory.sh`、`inventory-output.txt`。
- 新问题：**无阻塞/事故级新问题**。盘点发现的结构性问题已记在本报告（config 采用面不足、共享模块导出面不足、原子写/DSN 重复），不属于需要打断主线的故障，未发 `blocked` 通知；推送后发 `done`（branch + commit + marker）。
- 未做：不改产品代码、不做大重构、不部署、不直接推 main/beta、不做 bulk blob compare。
- marker：`BRIDGE-DEDUP-INVENTORY-DONE`
