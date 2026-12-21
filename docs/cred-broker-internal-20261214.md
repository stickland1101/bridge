# 统一动态凭据 broker（cred-broker）内部设计（2026-12-14）

分支：`fix/cred-broker-internal-20261214`（合入目标 `beta`）。本文是**纯设计**：
不改代码、不合入、不部署、不重启；只回答"该建成什么样、改哪里、怎么验证、多少工作量"。

- 前置文档（本文直接建立在它们的取证之上，不复述测量）：
  - `docs/lane-gitcred-internal-20261214.md` —— 现状：控制面一份长期明文 PAT 落到临时租约，
    P0/P1/P2 排序，CredentialGuard 已实现但生产未开。
  - `docs/lane-gitcred-oss-20261214.md` —— 开源横向：Daytona 等把 secret 注入执行端，
    属于"把真凭据放进不可信端"，与我们方向相反。
- **凭据铁律**：本文不出现任何凭据值、前后缀、长度以外的形态特征。所有涉及凭据的
  观测只有 `stat` 元数据和代码里的路径字符串。设计里出现的 `cbt_…` 都是**格式示意**，
  不是真票。
- 术语：**lane** = 一次派发在某个执行端（Colab/Kaggle/ModelScope/SSH）上的活跃会话；
  **能力票**（capability token）= lane 唯一持有的东西；**条目**（entry）= 真凭据在
  broker 里的一条记录；**broker** = 本文设计的控制面服务。

---

## 0. 结论（先看这里）

**一句话架构**：控制面新增常驻服务 `cred-broker`，把真凭据收进现有 `Vault`
（AES-256-GCM，逐条 AAD）；每次派发由 `acp-remote` 在**租约已绑定、adapter 启动之前**
用 loopback/Unix socket 申请一张**短命能力票**（默认 30–60 分钟，滑动续期，硬顶 4h/8h），
票里只有"允许对哪些条目做哪些操作"的声明；lane 通过 Cloudflare 隧道连 broker 的
**数据面**（git 代理 / AI 虚拟 key / API 注入代理 / 网站会话代理）换取"代理执行"，
真凭据永不离开控制面；管理面（增删条目、看明文、放宽策略）只存在于 Unix socket，
lane 在结构上无法抵达。

五条主决策：

| # | 决策 | 备选与放弃理由 |
|---|---|---|
| D1 | 密钥库沿用 `colab-lab/harness/cred.py` 的 `Vault`（vault.json + master.key 0600 + AES-GCM 逐条 AAD），**不引入** OpenBao/Vault/SOPS | 单控制面、单管理员；OpenBao 要 HA/解封/运维，收益是动态引擎而我们自己做代理；SOPS/age 无 CRUD、无审计、无逐条轮换 |
| D2 | 能力票用**不透明随机票**（32B）+ 服务端记录（sha256 at rest）+ 即时吊销，**不用**自包含 JWT | 与 `claim.py`、newapi `key_hash`、relay `TokenSourceFromFile` 的既有形态一致；能即时吊销；无需分发验签公钥；票内不携带策略（避免泄露拓扑） |
| D3 | 数据面 = HTTPS 反代（`/v1/{git,ai,api,site}/…`），**不做**"发真凭据给 lane" | 只有"代理执行"形态对提示注入/内存窃取免疫（注入者拿不到票据，只能通过代理做策略内的事） |
| D4 | 策略语义 = **预授权即放行**（default-allow over pre-authorized set），运行时**没有**人工审批回路 | 预授权集合来自派发声明（task book / 派发参数）；集合外一律 fail-closed。人工审批会把"无人值守 lane"变成"等人" |
| D5 | 票绑定 `(token_id, session_id, trace, backend, lease_id, repo, entries[], scopes)`，TTL 默认 30–60min，硬顶 4h，滑动续期上限 8h；**用户提的 24h 不建议** | 24h 的票在效果上等于长期口令（Colab/Kaggle 租约本身寿命常 <12h），一次性泄露的窗口等于整个工作日报 |

被明确否掉的方案（见 §4.1、§4.6、§7.4）：把 PAT 换成"更细的 PAT"、把 secret 注入执行端后
"用完删"、靠 agent 自觉不 `cat`、把票写进 `.git/config`。

---

## 1. 可复用面盘点

判定口径：**复用** = 不改代码/只加配置就能承担 broker 的一块职责；**需改** = 要在
本仓或 colab-lab 里改代码，有明确落点；**不可动** = 改了会打断活跃会话或超范围。

| # | 面 | 现状（证据） | 判定 | broker 里承担什么 |
|---|---|---|---|---|
| S1 | bridge relay 注册/租约 | `internal/relay/relay.go:1156` `handleRegister`：HMAC + nonce 防重放 + `execution_ref` 去重窗口（2min）+ `RequireLease`/`verifyLease`（`:763`）+ 栅栏票 `newFence`（generation+random）；`TokenSourceFromFile`（`:985`）热轮换 | **复用（不改）** | 提供"租约 = 唯一可信执行身份"的既有语义；broker 不自己发明租约核验，只用它的结论 |
| S2 | 执行端死亡信号 | `internal/relay/death.go:53` `DeathSink`；`internal/execstate/execstate.go:47` `executor-dead.json`（relay 写、别人读） | **复用（不改）** | 租约死亡 → 该 backend 上所有票**批量吊销**的触发源 |
| S3 | MCP relay 派发侧策略 | `deploy/codeg-mcp-relay.py:45` `BLOCKED_TOOLS`、`:59` 声明注入、`:118` `tool_policy`、`:184` `credential_fingerprint`、`:276` `_register_lane`、`:286` `filter_client_line`；`internal/relay/policy.go:30` `Declaration`、`:38` `SandboxFailure`（`tool-not-declared`/`domain-not-declared`/`declaration-missing`） | **需改（增量）** | ① 声明里加 `credentials[]`（entry+scope），让"这个 lane 该拿什么票"有派发侧来源；② 拒绝原因不只在 MCP 响应里，同时写 lane_notify（§3.4） |
| S4 | CredentialGuard 指纹对账 | `internal/relay/policy.go:144` `CredentialFingerprint`、`:178` `VerifyStagedCredential`、`:208` `NewCredentialGuard`、`:213` `Use`（fail-closed）、`:224` `Verified`；仓内/compose **无 env 接线**（生产是否已开未核实，见 §7.4-11） | **复用，改语义** | 从"核对 staged PAT 指纹"改为两个用途：(a) 核对 broker 侧条目版本指纹；(b) 租约侧断言"真凭据文件不存在"（负面断言） |
| S5 | colab-lab 一次性 claim 通道 | `harness/claim.py:51` `DEFAULT_TTL_S=600`、`:54` `MAX_TTL_S=32400`、`:74` `NonceStore`（只存 sha256、flock、原子替换）、`:184` `issue`；`harness/admin_app.py:4021` `_route_executor_claim`（限流）+ `:289` `claim_store` | **复用（不改）** | 票的**引导通道**（首次把票送到无入站端口的执行端）；也是 Kaggle 唯一可行的送达方式 |
| S6 | colab-lab 管理面 | `harness/admin_auth.py`：scrypt 口令、HMAC 会话 Cookie、4h 绝对/45min 空闲、CSRF 头；`admin_app.py:455` `audit()` | **复用（不改）** | 条目增删改、策略编辑、一次性 reveal 的管理入口（不发新认证栈） |
| S7 | 密钥库本体 | `harness/cred.py:142` `Vault`、`:109` `_aad(name)`、`:221` AESGCM 加密、`:241` 解密、`:276-306` `rotate()` + `.rotate.bak`；`vault_backup.py`：只备份 vault.json，master.key/`.rotate.bak` 拒传，先传后验 sha256 | **复用（不改）** | 条目存储 + 主密钥轮换 + 异地加密备份 |
| S8 | codeg 派发时序 | `cmd/acp-remote/main.go:2197` `loadAcpConfig` → `:2207` `collectAcpEnv`（**早于**选目标）→ `:2225` `remoteTargets` → `:2243` `dispatchPlan` → `:2566` `ensureMCPTunnel` → `:2593` `envPairsForSessionTmp` → `:2594` `buildArgv`（env 落 `/tmp/.acp-env/acp-<trace>.env` 0600，`:3517` 清理） | **需改（小而关键）** | 票的唯一正确发放点：`:2593` 之前（已绑定 target/lease、还没上传 env）；同时把 broker URL/票注入 env，并在 `cleanupEnvFile` 后不留痕 |
| S9 | lane_notify 收件箱 | `deploy/lane_inbox.py` + `deploy/codeg-mcp-workspace.py:343` `lane_notify`：kind ∈ {start,milestone,done,blocked}、按 `(lane,external,seq)` 幂等、路径包含校验、限流 | **复用（不改）** | 策略拒绝/越界/续期失败的事件出口（用 `milestone` + marker，不污染 lane 生命周期语义） |
| S10 | Cloudflare 隧道入口 | `docs/mcp-tunnel.md`：`colab.uglycat.cc/v1/mcp` → 18995；`deploy_cf.py` `build_ingress` 只对 `/v1/tunnel/register` 做 path 规则特判，`existing_ingress` 读失败直接 abort | **需改（小）** | 给 broker 数据面开 `colab.uglycat.cc/v1/cred/*`（同 host 加 path，避免新域名/新 zone）；`build_ingress` 需泛化 path 路由 |
| S11 | newapi 网关 | `newapi-gap-fe-be-20261214`：`tokens` 表 `key_hash`/`key_prefix`/`expired_time`/`remain_quota`/`model_limits`/`allow_ips`/`key_full`(AES-GCM)/软删；每请求校验过期+额度+IP（index.js 鉴权段）；`admin_audit`；`cron_tasks.js cleanupExpiredCredentials` 把过期翻 status=3 | **复用（不改）** | AI 类条目的"真凭据"就是 newapi 的 per-lane 虚拟 key：broker 只负责**创建/吊销**，流量本身走 newapi，不过 broker（省一跳、省带宽） |
| S12 | 控制面到租约的文件通道 | `cmd/acp-remote/main.go:542` `ensureMCPTunnel`：`fs/put` 写 `/tmp/.bridge-mcp.{secret,url}` 0600 + `chmodRemote`；`/v1/fs` 走 HMAC | **复用（不改）** | POC 阶段票的备用送达方式（比 env 更可控，见 §4.2 选项 B） |
| S13 | codeg 本体 | 宿主 3080，不在 compose 里；`_meta` 不带 laneId，`LANES` 为空（见 `docs/lane-notify-inbox.md`） | **不可动** | 不在派发协议里加字段；broker 的 lane 身份**不依赖** codeg |
| S14 | Colab 代理/粘性路由 | `harness/colab_proxy.py`：按 `X-Bridge-Sticky: <trace>` 把同一 trace 的两次连接粘到同一租约（pin TTL 600s） | **可复用（模式）** | "一条 lane 的票只服务它的租约"在传输层已有先例；broker 的软 IP 绑定沿用同一思路 |
| S15 | 执行端租约制备 | `harness/executor_lease.py:173-178`（源/落点/helper）、`:205` staging 审计（只 stat+rc）、`:2266` `_sync_git_credentials` 失败非致命 | **需改（删减）** | 迁移完成后**删掉**真凭据同步；保留 helper 配置但改成"问 broker"（§5.1） |

### 1.1 为什么 S1/S2 是复用的核心

"这张票属于哪条 lane"必须有可信答案。仓内已有的可信答案只有一个：**relay 注册时
核验过的租约**——HMAC（密钥 0600）、nonce 防重放、`ExecutionRef` 去重窗口、栅栏票
防脑裂。broker 不去重复实现，而是把"租约活着"当作外部事实：

- 发放侧：`acp-remote` 是唯一调用者（loopback/UDS），它**自己**就是刚注册成功的那个
  进程，把 `backend + lease_id + trace` 一起提交；broker 记录但不重算。
- 吊销侧：`executor-dead.json` 由 relay 写、别人读，broker 只需读它（与 relayctl 同源），
  某 backend 判死 → 该 backend 名下所有票立即失效。**不需要** broker 持有 relay 密钥。

这条边界让 broker 可以独立部署/重启，不会把凭据路径和转发路径绑死在一起。

### 1.2 为什么 S8 的时序决定了票的形态

`main.go` 的顺序是硬约束（这也是"为什么不能一开始就把票塞进 `-env`"）：

```
loadAcpConfig(2197)          # 只有 trace / 本地配置
collectAcpEnv(2207)          # ← 此时还不知道后端/租约/会话
remoteTargets(2225)          # 预检 + 选址
dispatchPlan(2243)           # 可准入过滤
ensureMCPTunnel(2566)        # 已连上租约（fs/put 生效）
envPairsForSessionTmp(2593)  # ← 票在这里注入：target.Health 已知
buildArgv(2594)              # 上传 env（0600），启动 adapter
```

所以票**不能**是"派发前就定好、含全部策略的长票"；正确形态是
**"派发中申请、绑定刚确定的租约"的短票**。这也解释了为什么 §4.2 选"一次申请"
而不是"两次申请（预占 + 绑定）"：`:2593` 这个点已经同时知道 lease 和 policy，
再拆两步只是多一个中间态要清理。

### 1.3 为什么 S13 不可动、且不需要动

codeg 不传 lane_id（`_meta` 只有 trace 级信息），要让它传就得改 codeg 宿主配置并重启
活跃会话——越界且收益低。broker 的绑定主键用**控制面自己造的** `trace`
（`acp-remote` 生成、`BRIDGE_TRACE_ID` 下发）+ **codeg 给的 session_id**（`session/new`
响应里出现，`dispatchExternalID` 就是它）。这两者都不是 lane 能伪造的（lane 只能读到，
不能改写别人的）。人可读的 lane_id 只作标签，用于通知/审计展示，**不参与授权判定**。

---

## 2. 动态 key store：条目模型、加密、审计、管理入口

### 2.1 条目模型

引入一种"带类型的条目"（type + payload + policy 引用），落在现有 `Vault` 里，
名字空间 `cred/<type>/<slug>`：

| 字段 | 位置 | 说明 |
|---|---|---|
| `name` | vault key | `cred/git/github`、`cred/ai/newapi-admin`、`cred/api/stripe`、`cred/site/example`、`cred/ssh/gh-deploy` |
| `type` | meta（明文） | `git_pat` \| `git_app` \| `ai_key` \| `api_key` \| `site_account` \| `ssh_key` \| `oauth_refresh` |
| `secret` | 密文 | 类型相关的小 JSON（见下表）；**永不**写日志、永不回显 |
| `meta` | 明文 | `owner`、`created_at`、`rotated_at`、`version`、`labels[]`、`fingerprint`(sha256 前 12)、`upstream`（AI 的 base、API 的 base_url、site 的 host）、`max_scope` |
| `history` | 密文 | `history/<name>@<version>` 保留上一版密文（回滚窗口 N 天，默认 7） |
| `policy` | 独立文件 | `~/.local/state/bridge/cred/policies/<name>.json` 0600，见 §3。**不**和密文混在一起：策略要能被人读、能进审计，密文不能 |

payload 形态（只为说明结构，不含真值）：

| type | secret 字段 | 用途 | 谁在用 |
|---|---|---|---|
| `git_pat` | `username`, `token` | 过渡期：GitHub PAT（fine-grained，1 仓 1 权） | git relay 上游 |
| `git_app` | `app_id`, `install_id`, `private_key`(PEM) | 目标态：installation token（1h，仓白名单） | git relay 上游（现签现用） |
| `ai_key` | `newapi_token_id`, `key_full`, `key_prefix` | per-lane 虚拟 key 的管理凭据 | broker → newapi API |
| `api_key` | `header` 或 `query`, `value` | 通用 API（Stripe/CF/自建） | api relay 注入 |
| `site_account` | `username`, `password`, `totp_seed`(可选), `login_url` | 网站账号 | site relay 登录 |
| `ssh_key` | `private_key`, `known_hosts` | 目标态：git over SSH 的备选 | 暂不实现（P5 之后） |
| `oauth_refresh` | `client_id`, `client_secret`, `refresh_token` | 云盘/Drive（现有 `drive/oauth` 已在此形态） | 备份/同步 |

**硬约束**：`meta` 是明文，所以 `meta` 里禁止任何"能反推秘密"的东西（不许存 token
前缀超过 8 字符、不许存密码提示、不许存 `Authorization` 头原文）。`fingerprint`
只能是 `sha256(secret)` 的前 12 hex，用于"这条还是不是原来那条"的对账。

### 2.2 加密与密钥保管

沿用 `cred.py`，不新造密码学：

- 逐条 `AESGCM`，nonce 随机，**AAD = `colab-lab/v1/<name>`**（`cred.py:109`）。效果：
  密文搬家到别的条目名下会解密失败（防"把 A 的密文塞进 B"）。
- 主密钥：`~/.config/colab-lab/master.key` 0600（或 `COLAB_LAB_PASS` + scrypt，
  连密钥文件都不落盘）。密钥不进容器、不进 git、不进 Drive。
- 写入：`Vault.put` 走 flock + 临时文件 + 原子替换；轮换走 `rotate()`，先写
  `.rotate.bak`，逐条解密验证通过才替换。
- 备份：`vault_backup.py backup` 只传密文（rclone crypt 再套一层，crypt 口令离线另存）。
  **缺口**：master.key 的丢失 = 全库丢失。设计要求：主密钥**离线封存**一份
  （纸质/离线 U 盘，与 crypt 口令分开存放），并在 `docs/` 里写一条恢复演练步骤。
  这是当前 Vault 方案唯一的运维硬要求。

为什么不上 OpenBao（记录取舍，避免以后重复讨论）：它的动态 secret 引擎（DB creds、
PKI）对我们没用——我们的"动态"是**代理执行**，不需要上游支持临时账号；而 HA/解封/
审计后端/升级是持续成本，且会把单控制面变成"必须有 OpenBao 才能 push"。

### 2.3 版本、轮换、回滚

| 动作 | 语义 | 消费者何时看到 |
|---|---|---|
| 改条目值 | version+1，旧值进 `history/` | 下一次代理请求（broker 每次现读，不缓存明文超过一个请求） |
| 主密钥轮换 | `Vault.rotate()` | broker 重启后（内存里的旧 key 不再用）；轮换期间 `.rotate.bak` 是回滚点 |
| 条目回滚 | `history/<name>@<v>` 解出 → 写成 version+1 | 下一次请求 |
| 条目删除 | 软删（`status=disabled`）→ 保留密文 N 天 → 硬删 | 立即拒绝新票；已发的票在 TTL 内也被拒（票引用的是 entry id，broker 现查 status） |

关键点：**票里不存凭据值，也不存凭据版本**。broker 每次代理请求时按 `entry_id`
现查当前版本，所以"轮换后旧票还能不能用"这个问题消失——票只授权"对 entry 做 op"，
值永远是最新的。这也让轮换不需要通知任何执行端。

### 2.4 审计

一份 append-only JSONL：`~/.local/state/bridge/cred/audit.jsonl`（0600，按大小轮转，
与 `admin.jsonl` 同风格）。每行一条，字段固定：

| 字段 | 例 | 说明 |
|---|---|---|
| `ts` | ISO8601 | |
| `actor` | `admin` \| `acp-remote` \| `lane` \| `watchdog` | 谁触发 |
| `event` | `entry.put` `entry.disable` `cap.issue` `cap.renew` `cap.revoke` `use.git` `use.ai` `use.api` `use.site` `deny` | |
| `entry` | `git/github` | 条目名（不是值） |
| `token_id` | `cbt_9f2a…` 的 **sha256 前 12** | 票的散列前缀，可对账不可复用 |
| `trace` / `session` / `backend` / `lease` | 字符串 | 定位 lane |
| `op` / `scope` | `push` / `refs/heads/fix/*` | 判定依据 |
| `decision` | `allow` \| `deny` | |
| `code` | `protected-ref` `non-fast-forward` `op-not-authorized` `token-expired` `token-revoked` `upstream-error` | 拒绝码（§5.5） |
| `result` | `ok` \| `denied` \| `error` | |
| `detail` | 短字符串 | 例如 `repo=stickland1101/bridge ref=refs/heads/fix/x`；**不含** header/body |

**禁止写入审计**：任何 secret 值、票明文、`Authorization`/`Cookie` 头、网站登录
表单、git 请求体的 pack 内容。审计里的"证据"只到"谁、对哪条、做什么、结果"。

写失败怎么办：**audit 写不进去 → 拒绝**（fail-closed）。这条和 relay 的 dedupe 不
一样：转发可以 fail-open，凭据使用不能没有账。

### 2.5 管理入口

| 入口 | 能做什么 | 认证 | 可达性 |
|---|---|---|---|
| colab-lab admin UI（现有） | 增/改/禁用条目、编辑 policy、看 `fingerprint`/`prefix`、轮换、看审计 | 口令 + HMAC 会话 + CSRF（`admin_auth.py`），**新增**二次确认（改口令/看一次性明文前重输口令） | 公网（现有入口），带限流 |
| `cred-broker` 管理 API | 同上，程序化 | **Unix socket 0600**（`~/.local/state/bridge/cred/admin.sock`），无 TCP 监听 | 只有控制面本机进程 |
| lane 数据面 | 只能用票换代理执行 | 票（`Authorization: Bearer cbt_…`） | `colab.uglycat.cc/v1/cred/*` |

三条结构性保证（不是靠"记得校验")：

1. **lane 在结构上到不了管理面**：管理面没有 TCP 端口，只有 0600 socket；租约容器
   里没有控制面文件系统。
2. **票没有管理员 audience**：票记录里 `aud=lane`，broker 对 `/admin/*` 只接受 socket
   且不看 `Authorization`；即使有人把票塞进 `Authorization` 打公网，路由也不存在
   → 404 + 审计一行。
3. **明文只能"一次性 reveal"**：创建条目时的响应里回一次明文（供人抄进目标系统），
   之后只有 `fingerprint`。要再看明文必须 admin 重新认证 + 明确"这是最后一次"的
   step-up，且写审计。理由是：任何"可反复读明文"的接口都会变成第二个泄露面。

---

## 3. 策略模型：entry × operation × scope

### 3.1 三维

一条策略 = `(entry, operations[], scope)`。判定顺序固定：**条目 → 操作 → 范围**，
任何一维不匹配即拒绝，拒绝码指到具体维度（与 `SandboxFailure` 的
`code/field/value` 风格一致）。

| type | operations | scope 语法 | 示例 |
|---|---|---|---|
| `git_pat`/`git_app` | `fetch` `push` `refs` | `repos[]`（`owner/repo` 精确或 `owner/*`）、`refs_allow[]`、`refs_deny[]`、`force: bool`、`delete: bool` | `push` 仅 `stickland1101/bridge` + `refs/heads/fix/*`，`refs_deny=[beta,main]`，`force=false` |
| `ai_key` | `chat` `models` | `models[]`、`quota_tokens`、`group` | `chat` 仅 `deepseek-flash`、额度 200k |
| `api_key` | `GET` `POST` …（按条目白名单） | `paths[]`（前缀/精确）、`body_max` | `POST /v1/charges` |
| `site_account` | `read` `write` `action:<name>` | `pages[]`、`actions[]` | `read /orders`，`action=refund` 禁止 |
| `ssh_key` | `git` | 同 git 的 scope | 暂不实现 |

### 3.2 预授权 = default allow

"默认放行"在本文里只有一个含义：**对派发时已声明的 (entry, op, scope) 集合，
broker 不再逐次询问人，直接放行**。这不是"默认允许一切"。

预授权集合的三个来源，优先级从高到低：

1. **派发声明**（首选）：任务书/派发参数里写 `credentials: [{entry, ops, scope}]`，
   通过 `acp-remote -set BRIDGE_LANE_CREDENTIALS=<json>` 或 MCP 声明的
   `credentials[]`（§1 S3 的增量）传下来。它们是**人写的**，所以是"预授权"。
2. **条目默认**：条目 `policy.default` 字段（例如 `git/github` 默认
   `fetch` + `repo = cwd 的 origin`，`push` **不**默认给）。
3. **兜底安全默认**（声明缺失时）：**只读 + 只限 cwd 对应仓 + 只限声明过的模型**。
   绝不因"没声明"而放行写操作。

因此两种常见情形有确定答案：

- 声明了但越界 → 拒绝 + 通知（§3.4），lane 可以继续用允许的部分。
- 没声明 → 走兜底，只读；写入请求得到 `op-not-authorized`，并提示"需要派发侧声明"。

### 3.3 谁能放宽策略

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（colab-lab admin，step-up） | 改条目 `max_scope`；改 `policy.default`；为某 trace **追加**一次性范围 | 不能改已发票的 scope（只能吊销重发）；不能绕过审计 |
| 派发者（写任务书的人） | 在 `max_scope` 内**收窄或等于**地声明 | 不能超过 `max_scope`（超了 → 拒绝发票，`scope-exceeds-entry`） |
| broker 自己 | 只做判定与拒绝 | 没有任何"自己放宽"的路径 |
| lane / agent | 只能请求（被拒就记审计） | 不能改策略、不能申请新条目、不能读条目列表 |

单管理员场景下，"谁能放宽"实质是"人 + 二次确认"。这也意味着一件事必须写进运维文档：
**放宽是显式动作，会留痕**；不存在"agent 说服 broker 放行"的接口。

### 3.4 拒绝与越界反馈

拒绝必须**可行动**，否则 lane 会开始乱试（乱试本身就是探测信号）。

- 数据面返回 `403` + 小 JSON：`{"code":"protected-ref","entry":"git/github","op":"push","scope":"refs/heads/beta","hint":"refs_deny 包含 beta"}`。
- 同时写 lane_notify：`kind=milestone`，`marker=CRED-DENY-<code>`，summary 一行
  （不带 URL、不带 repo 以外的细节）。用 `milestone` 而不是 `blocked`：lane 没被
  卡死，只是这个动作被拒。
- 同一 trace 在 N 分钟（默认 10）内同一 `(entry,op)` 被拒 ≥ 5 次 → 审计标
  `abuse=suspected` + 通知升级；不自动吊销（避免"agent 手滑"误杀长任务），但
  管理员能看到。

---

## 4. 能力票（capability token）

### 4.1 格式选型

| 方案 | 形态 | 优点 | 缺点 | 结论 |
|---|---|---|---|---|
| A 不透明随机 | `cbt_<32B base64url>`，服务端存 sha256 | 即时吊销；无需验签密钥分发；票内不泄露策略；与 `claim.py`/newapi 一致 | 每次请求一次查表（本机文件，量级够） | **选它** |
| B 自包含签名（JWT/PASETO） | 头部.payload.sig | 无状态校验、可离线验 | 吊销要黑名单（等于还是要查表）；票内带策略 = 泄露拓扑；换密钥要全量作废 | 否 |
| C 混合（不透明 id + 签名 claims） | `cbt_<id>.<claims>.<sig>` | 可路由、可降级校验 | 复杂度换不到收益（单 broker） | 否 |

存储：`~/.local/state/bridge/cred/capabilities.json`（0600，flock + 原子替换，
与 `claim.py` 的 NonceStore 同款），每条只存 `token_sha256`，**不存明文票**。
明文票只在发放响应里出现一次（`claim.py` 的既有纪律）。

### 4.2 发放时序

唯一调用者：`acp-remote`（控制面进程）。通道：Unix socket。

```
:2593 envPairs := r.envPairsForSessionTmp(...)      ← 已知 target.Health / lease
      ↓  broker 调用（UDS，超时 2s，失败不阻断会话）
POST /v1/capability
  { trace, session_id, backend, lease_id, repo, credentials[], ttl_s }
      ↓  返回 { token, expires_at, renew_before, base_url }
      ↓  追加 envPairs: BRIDGE_CRED_URL / BRIDGE_CRED_TOKEN / BRIDGE_CRED_EXPIRES
:2594 buildArgv(...)   ← env 文件 0600 /tmp/.acp-env/acp-<trace>.env
```

三个细节：

1. **失败不阻断**：broker 挂了 → 只是没有票（`git push` 会 403），会话照跑。
   与 `ensureMCPTunnel` 的"失败继续"一致。
2. **env 不是唯一通道**：env 会被 adapter 的所有子进程继承（这正是 git helper 要的），
   但 `/tmp/.acp-env/*.env` 是 0600 且退出时删（`:3517`）。若某后端出现"env 文件被
   别的用户读到"的问题，退回 S12 的 `fs/put` 到 `/tmp/.bridge-cred.token` 0600。
3. **session_id 可能还没到**：`session/new` 在 adapter 启动之后。所以发放时
   `session_id` 允许为空，票先绑 `(trace, backend, lease)`；`session/new` 完成后
   调一次 `POST /v1/capability/bind {token, session_id}` 补齐（依然是 UDS）。
   补齐前票可用（它已被 trace+lease 限定），补齐后绑定更紧。这是"两步但只有一次
   申请"的最小妥协，避免为拿 session_id 而延后 adapter 启动。

### 4.3 字段与绑定

| 字段 | 是否绑定 | 作用 |
|---|---|---|
| `token_sha256` | 主键 | 查表 |
| `trace` | 是 | 派发身份（控制面生成，128bit） |
| `session_id` | 是（可后补） | codeg 会话（`dispatchExternalID` 同源） |
| `backend` / `lease_id` | 是 | 执行端 + 租约，死信号按此批量吊销 |
| `repo` | 是 | `cwd` 推出来的 `owner/repo`，限制 git 范围 |
| `entries[]` + `scopes` | 是 | 预授权集合（§3.2），票里存**引用**不是值 |
| `iat` / `exp` / `max_exp` | 是 | 生命周期 |
| `renew_count` / `last_renew` | 是 | 续期审计 + 上限 |
| `aud` | 是 | 固定 `lane`（管理面无票面） |
| `status` | 是 | `active`/`revoked`/`expired`/`superseded` |
| `ip_first_seen` | 软绑定 | 首次使用时的来源 IP/ASN，用于检测转移（§4.6） |

显式**不**绑定：user-agent、进程名、adapter 版本（都能伪造，绑了只增加误杀）。

### 4.4 生命周期与续期

| 参数 | 默认 | 上限 | 理由 |
|---|---|---|---|
| 首发票 TTL | 30min（git 写）/ 60min（长任务） | 4h | 覆盖一次"改代码→跑测试→push"的完整回合 |
| 滑动续期 | 每次成功使用后延到 `min(now+TTL, max_exp)` | `max_exp = iat + 8h` | 覆盖一夜长跑；硬顶防"越续越长" |
| 续期触发 | `acp-remote` 心跳（已有会话保活）或 broker 在票用到 50% 时要求续 | — | 无状态续期会被"只在最后一刻用一次"绕过 |
| 空闲过期 | 20min 未使用即过期 | — | 死 lane 的票不该活着 |
| 24h | **不建议** | — | 见 §0 D5；若确有需求，用"多张 4h 票顺序续"实现同一效果且可被随时掐断 |

续期接口 `POST /v1/capability/renew`：只允许**同一 trace+lease**（UDS 或数据面带票
两者都可以，优先 UDS），拒绝时给 `renew-limit`。续期不改变 scope：要改 scope 必须
吊销重发（否则"先小后大"就成了提权路径）。

### 4.5 吊销

| 触发 | 延迟 | 实现 |
|---|---|---|
| 回合结束（dispatch ledger `turn_end`） | 立即 | 监听 ledger 事件 → 该 trace 的票 `status=revoked` |
| `session/cancel` 或 adapter 退出 | 立即（`cleanupEnvFile` 时顺带调 revoke） | acp-remote 显式吊销；进程被杀时靠下一条 |
| 租约死亡（`executor-dead.json`） | ≤ 5s（watchdog 轮询） | 按 backend 批量吊销 |
| 管理员手动 | 立即 | admin API |
| 条目禁用/删除 | 立即（票引用 entry id，判定时现查 status） | 不需要遍历票 |
| 检测到转移（§4.6） | 立即 | 自动吊销 + 通知 |

已吊销的票在数据面得到 `401 token-revoked`（不是 403：语义是"这张票不存在了"，
避免 lane 误以为是策略问题去重试）。

### 4.6 抗重放与防转移：能做到什么、做不到什么

先说做不到的：**bearer 票一旦进入不可信端，就能被读走**。Colab/Kaggle 上
`/proc/<pid>/environ`、`env`、`ps e` 都能看到它。所以设计目标不是"票不可窃取"，
而是"窃取后的收益被压到最小 + 窃取行为可见"。

| 控制 | 做什么 | 强度 |
|---|---|---|
| 票只在内存/env，不落盘 | helper 用 env 读票；`.git/config` 只放 `insteadOf` + helper 命令（无票） | 强（消除持久化泄露面） |
| 短 TTL + 硬顶 | 30–60min，8h 上限 | 强（时间窗） |
| 条目/范围限定 | 票只对 1 个 repo 的 `fix/*` 有效 | 强（半径） |
| 软 IP/ASN 绑定 | 首次使用记 `ip_first_seen`；后续来源 IP 变化**不立即拒**，而是标 `ip_changed` + 通知；同票在 2 个 ASN 并发 → 自动吊销 | 中（Colab NAT 会变，硬绑会误杀） |
| 传输 | 只走 TLS；票在 `Authorization` 头，**绝不**出现在 URL/query（避免进 CF 日志、git remote） | 强 |
| 一次性引导 | claim nonce（S5）只用于"送票"，用完即废；票本身与 nonce 无绑定关系 | 中 |
| 重放检测 | 已吊销票再次出现 → 审计 `replay` + 通知升级 | 中（只能事后） |

明确不做的：mTLS 客户端证书、设备指纹、进程 attestation——执行端不可信，
这些都能被同进程伪造，只增加运维复杂度。

### 4.7 爆炸半径（票被偷后能做什么）

| 能 | 不能 |
|---|---|
| 在允许的 repo 的 `fix/*` 上 push | 读 broker 的条目列表/明文 |
| 读到允许的 repo（git fetch 全量，含历史） | mint 新票 / 续期到超出上限 |
| 烧掉 AI 额度（限模型、限 quota） | 用别的 entry（`cred/api/stripe` 等） |
| 通过 api relay 调允许的 path | 推 `beta`/`main`、force push、删分支 |
| 通过 site relay 做允许的动作 | 拿到网站密码/会话 Cookie 原文（在 broker 侧） |
| 在 8h 内反复用（直到硬顶） | 在租约死亡后继续用（≤5s 失效） |

---

## 5. 四类 relay

统一外壳：`cmd/cred-broker`（新），子包 `internal/credbroker/{tokens,policy,audit,
gitrelay,airelay,apirelay,siterelay}`。监听：

- `127.0.0.1:18996` 数据面（经 CF 隧道暴露为 `colab.uglycat.cc/v1/cred/*`；同 host
  加 path，避免新域名/新 zone/DNS 记录）；
- `~/.local/state/bridge/cred/admin.sock` 管理面（0600，无 TCP）。

统一错误码（§2.4 的 `code` 列）：`token-missing` `token-expired` `token-revoked`
`entry-disabled` `op-not-authorized` `scope-exceeded` `protected-ref`
`non-fast-forward` `repo-not-allowed` `upstream-error` `rate-limited` `bad-request`。

### 5.1 git relay

**形态选择**：smart HTTP 反代，不用 bundle 推送。

| 方案 | 优点 | 缺点 | 结论 |
|---|---|---|---|
| H1 smart HTTP 反代（`info/refs`、`git-upload-pack`、`git-receive-pack`） | 原生体验：`clone/fetch/push/pull/submodule/partial clone` 全都对；能逐 ref 判定 | 要转发 v2 协议头；要读 receive-pack 的 pkt-line 才能拦 force/删分支 | **主方案** |
| H2 bundle 生成 + 上传 | 不解析协议 | 每次都要全量/增量打包，延迟大；不能 push；partial clone 失效 | 仅作降级（POC 第 0 天验证 H1 通不通） |

**透明改写**（lane 侧零配置、零代码）：

```
git config --global url."https://cred.uglycat.cc/v1/git/git%2Fgithub/".insteadOf "https://github.com/"
git config --global credential.https://cred.uglycat.cc.helper ""   # 明确不让别的 helper 参与
```

- `insteadOf` 让 `git clone https://github.com/stickland1101/bridge.git` 实际打到 broker；
  lane 上不会出现"绕过 broker 直连 GitHub"的默认路径（SSH 形态 `git@github.com:` 不
  被改写，但执行端没有 SSH 私钥，直连会失败——这条要在回测里显式验证）。
- 票不进 `.git/config`：helper 用 `!f(){ printf 'username=x-access-token\npassword=%s\n' "$BRIDGE_CRED_TOKEN"; }; f`
  （票在 env）。**禁止**把票写进 remote URL（会进 `.git/config`、`ps`、reflog）。
- 上游认证：`git_pat` → Basic `username:token`；`git_app` → 现签 installation token，
  Basic `x-access-token:<token>`（1h，到期前 5min 重签，broker 内存缓存）。

**ref 策略怎么落地**（receive-pack）：

1. 请求进来先校验票 + entry + `repo`（票里的 repo 必须等于路径里的 `owner/repo`）。
2. `POST …/git-receive-pack` 的 body 是 pkt-line（每行 `<4hex len><payload>`）：
   顺序读出命令直到 flush（`0000`），每条形如
   `<old-sha> <new-sha> <refname>\0<caps>`：
   - `new-sha = 0{40}` → **删除**，`delete=false` 时拒（`protected-ref`）；
   - `refname` 命中 `refs_deny`（默认 `refs/heads/beta`、`refs/heads/main`）→ 拒；
   - `refname` 不在 `refs_allow`（默认 `refs/heads/fix/*`、`refs/heads/feat/*`）→ 拒；
   - `old-sha != 当前上游 tip` → 这是 force/或基于旧提交的推；`force=false` 时拒
     （`non-fast-forward`）。"当前上游 tip"用一次上游 `info/refs?service=git-receive-pack`
    拿，成本一次 RTT，不需要本地仓库对象。
3. 校验通过后，把**已读出的字节原样**接回 body（`io.MultiReader`），再用 `Authorization`
   注入上游，流式转发（不缓冲 pack）。实现要点：`httputil.ReverseProxy` 默认不改 body，
   用自定义 `RoundTripper` 在 `Transport` 前挂 `io.TeeReader` 只嗅探前 64KB，
   嗅探完把 buffer 拼回去。
4. 必须原样转发的头：`Git-Protocol`（v2）、`Accept`、`Content-Type`、
   `Content-Encoding`（`gzip` 的 push body 要**先解压再嗅探**，否则 pkt-line 读不出来——
   这是最容易踩的坑，回测里单独一条）。`Authorization`/`Cookie` 从客户端来的必须剥掉。
5. 响应侧：`WWW-Authenticate` 剥掉，避免 git 弹交互式口令；拒绝返回 `403` + JSON，
   git 会直接报错而不是重试。

**带宽/体积**：CF 免费档请求体上限 100MB（未核实，见 §7.4）；`git push` 超过就失败。
缓解：`http.postBuffer` 提示、大仓要求分多次小 push、必要时走 H2 降级。控制面出站到
GitHub 的连通性/PAT 已在用（现状就是从控制面 push），但 broker 是新出口进程，
需要实测（§7.2 有一行专测）。

**并发与幂等**：同一票的并发 push 用 per-token 互斥（同一时刻只允许 1 个
receive-pack），避免两个分支更新交错导致的上游 5xx。

### 5.2 AI relay：per-lane 虚拟 key

这一条**不经过 broker 转发流量**（省一跳、省带宽、省 100MB 限制）：broker 只做
"创建/吊销/额度"，lane 直接打 newapi。

```
POST /v1/ai/keys   （UDS，acp-remote 或 broker 内部）
  → newapi: POST /api/token/  { name: "lane-<trace>", expired_time: now+TTL,
                                remain_quota: <scope.quota>, model_limits: <models>,
                                group: <group>, unlimited_quota: false }
  → 返回 key（明文只回一次）
  → 写 vault: cred/ai/lane-<trace> = { token_id, key_full, key_prefix }
  → 注入 lane env: OPENAI_API_KEY=<key>, OPENAI_BASE_URL=https://newapi.stickland.top/v1
吊销：DELETE /api/token/<id>（或 status=2 软删）+ vault 条目标 disabled
```

要点：

- 真凭据是 **newapi 的 per-lane key**，不是我方上游 provider 的 key；上游 key 只在
  newapi 的 channel 配置里。所以即使 lane 把 key 读走，损失被 `expired_time` +
  `remain_quota` + `model_limits` 三重限死（newapi 每请求校验，见 S11）。
- broker 需要一张 newapi 管理凭据（`Bearer pat-…`）→ 存 `cred/ai/newapi-admin`，
  权限只到 token CRUD。这是**新的高价值凭据**，必须：只存 vault、只由 broker 读、
  轮换有记录、并在 newapi 侧审计（`admin_audit`）。
- 纪要与 AI 用量对账：newapi 的 `used_quota`/`admin_audit` + broker 的 `cap.issue`
  两边都有 trace，可交叉验证"这张票只用了这么多"。
- 已核实的一个缺口（来自前置调研）：newapi 的只读鉴权（`TokenAuthReadOnly`）**不**
  校验过期/额度，只有转发路径校验。broker 只用转发路径，故不受影响；但"用只读接口
  验证 key 是否还有效"不可靠，不要拿它当探活。

### 5.3 通用 API relay：注入代理 + 反 SSRF

```
lane:  curl https://cred.uglycat.cc/v1/api/api%2Fstripe/v1/charges -d ...
broker: 查票 → 条目 api/stripe（upstream=https://api.stripe.com）
        → 剥掉 lane 的 Authorization/Cookie/Host
        → 注入 X-Api-Key: <secret>（按条目 meta 指定的 header/query 名）
        → 校验 method ∈ 白名单、path ∈ paths[]、body ≤ body_max
        → 转发，流式返回
```

反 SSRF（这一条是"注入代理"能否安全存在的关键）：

| 风险 | 控制 |
|---|---|
| 上游被改成内网 | `upstream` 只能是条目 meta 里的**固定值**；请求路径**不能**改 host（不做 `?url=` 形态） |
| 重定向到内网 | 不跟随重定向（`CheckRedirect: ErrUseLastResponse`），3xx 原样返回 |
| DNS rebinding | 自定义 `DialContext`：解析后校验目标 IP 不是 RFC1918/loopback/link-local/元数据地址（`169.254.169.254` 等），并用已校验 IP 拨号（pin） |
| 代理链 | 禁用 `HTTP_PROXY` 环境继承（`Transport.Proxy=nil`） |
| 无限流 | per-token 速率 + 并发上限 |
| 大响应打爆内存 | 流式 + 响应体上限（默认 32MB） |

`paths[]` 用"精确或前缀"匹配，不用正则（正则容易被 `..`、编码绕过；
路径先做 `path.Clean` + 百分号解码一次，再匹配）。

### 5.4 网站账号 / 口令：broker 侧登录 + 会话托管

这一类风险最高（一个网站账号往往是"全权限"），所以设计上**不给口令**、也尽量
**不给 Cookie**：

| 方案 | 形态 | 评价 |
|---|---|---|
| W1 给口令 | lane 拿 username/password 自己登 | **否**：等于把真凭据放进不可信端（账号可改密码/改邮箱 = 永久失守） |
| W2 给会话 Cookie | broker 登录，把 Cookie 交给 lane | 否：Cookie = 账号，且无法逐动作限制 |
| W3 broker 侧动作 API | lane 调 `/v1/site/<entry>/<action>`，broker 用 Playwright 执行 | **选它**（P5 POC 范围） |

W3 的实现边界：

- 每个站点一个**适配器模块**（`internal/credbroker/siterelay/sites/<name>.go`）：
  定义 `login()`、`actions()`（`read_orders`、`download_invoice`…）、以及"哪些页面/
  按钮允许"。没有适配器的站点**不支持**（不做通用 DOM 自动化——那样等于给 agent
  一个万能浏览器）。
- 会话 Cookie 只存在 broker 内存 + vault（`cred/site/session/<entry>`，短 TTL），
  过期/空闲 30min 重登。
- 登录遇 2FA/CAPTCHA → `409 challenge` + lane_notify（`kind=milestone`,
  `marker=CRED-CHALLENGE`），人在 admin UI 里完成一次；这是"唯一需要人的地方"，
  且只影响新会话，不影响已建立的短会话。
- 出口 IP：网站侧的"异常登录"是真实风险（控制面 IP 变化会触发风控）。缓解：
  固定出口（现有控制面出口）、登录告警、必要时人工确认一次。这条列进 §7.4 未核实。

### 5.5 横切

- **限流**：per-token（QPS/并发）、per-IP、全局；超限 `429 rate-limited`。
- **请求体积**：git push 100MB（CF 限制）、api/site 32MB。
- **审计必须写**（§2.4 fail-closed）。
- **不缓存明文**：进程内只在单次请求生命周期持有 secret；不做"解密后放 map"。
- **日志脱敏**：所有 URL 记录时去掉 userinfo；所有 header 记录时只记名字不记值。
- **健康检查**：`/healthz` 只报"进程活着 + vault 可读"，不报条目数/名字。

---

## 6. 迁移路径（从 staged PAT 到现在）

目标：**任何时刻都有可回滚点**，且"删掉真凭据文件"是最后一步而不是第一步。

| 阶段 | 动作 | 完成判据 | 回滚 |
|---|---|---|---|
| M0 现状冻结 | 不改任何东西；把 `docs/lane-gitcred-internal-20261214.md` 的 P0 项（helper 收窄、单一副本、scrub、开指纹对账）作为**并行**项先做掉 | 现有 lane 仍能 push；staged 文件指纹对账已开 | 无（不改路径） |
| M1 条目入库（读路径不变） | 把 `newapi/.secrets/git-credentials` 的内容**由人**录入 vault `cred/git/github`（录入动作在控制面，不经 lane）；写 `policy`（fetch 允许，push 未声明） | `cred.py get` 能取到（人工核对一次，只看 fingerprint）；staged 文件仍在用 | 删条目 |
| M2 git 只读代理 | 上线 `cred-broker` + git relay（只有 fetch）；lane 侧加 `insteadOf` 但**保留** staged 文件；CM 通过声明拿到 fetch 票 | 新 lane `clone/fetch/partial clone` 全通；`git ls-remote` 走 broker（broker 审计有行）；staged 文件仍未删 | 去掉 `insteadOf` |
| M3 git 写代理 | 打开 `push`（仅 `fix/*`、仅声明 repo）；双轨：声明了的 lane 走代理，没声明的仍走 staged | 声明 lane 的 push 出现在 origin；`beta`/force/删除被拒（§7.2）；staged lane 未受影响 | 关 push 白名单 |
| M4 停发真凭据 | `executor_lease._sync_git_credentials` 改为 no-op（保留函数与日志字段，便于回切）；`LEASE_STAGING_AUDIT_CODE` 改成"断言不存在"；删 `/work/gitcred-stage/.git-credentials` 与 `newapi/.secrets/git-credentials` | 新租约上 `find / -name '.git-credentials'` 为空；所有 lane 的 git 操作走 broker；失败率不升 | 恢复同步（一次部署） |
| M5 AI 虚拟 key | 接入 §5.2；lane 的 `OPENAI_*` 由 broker 注入；旧共享 key 停用 | 每 lane 一个 newapi token（可按 trace 查到）；额度/模型限制生效 | 恢复旧 key |
| M6 通用 API + 网站 POC | 按需接入（先 1 个 API、1 个站点） | §7.2 对应用例通过 | 条目 disabled |

M0–M4 是"必须做完"的路径（它们直接消灭"真凭据在临时租约上"这个事实）；
M5/M6 是"按需扩展"。

**GitHub App 的位置**（P1 → M3 之后的下一步）：`git_app` 条目 + 现签
installation token（1h、repo 白名单、可推 protected branch 受 ruleset 约束）。
它比 PAT 好在"上游凭据本身也是短命的"，但它**不解决**"lane 上有真凭据"的问题——
那个问题由 broker 的代理形态解决。所以 App 是纵深，不是替代。

---

## 7. POC 阶段、回测、工作量、风险

### 7.1 阶段

| 阶段 | 内容 | 产出 | 依赖 |
|---|---|---|---|
| P0 骨架（3–4d） | `cmd/cred-broker` + UDS 管理面 + vault 条目 CRUD + 审计 + admin UI 一个页面 | 能增删条目、审计可读；无任何转发 | 无 |
| P1 票（3–4d） | token 发放/续期/吊销 + `acp-remote` 注入（env + 清理）+ ledger/dead 监听 | 票可见、可过期、可吊销 | P0 |
| P2 git 只读（3–4d） | `info/refs`/`upload-pack` 反代 + v2/partial clone + insteadOf | 新 lane 零凭据 clone/fetch | P1 |
| P3 git 写（5–7d） | receive-pack 嗅探 + ref 策略 + 上游注入 + 错误码 | push 白名单生效；越界被拒 | P2 |
| P4 AI（2–3d） | newapi token CRUD + 注入 + 吊销 | 每 lane 一 key | P1 |
| P5 通用 API（4–5d） | 注入代理 + 反 SSRF + paths 策略 | 1 个真实 API 通 | P1 |
| P6 网站 POC（5–8d） | Playwright + 1 站点适配器 + challenge 流程 | 1 个站点的只读动作 | P1 |
| P7 收尾（3–4d） | 迁移（M4）、运维手册、恢复演练、回测全跑 | 可交接 | P0–P3 |

### 7.2 回测标准（每条都有可判定命令/断言）

| # | 断言 | 测法 | 通过判据 |
|---|---|---|---|
| B1 | 租约上没有真凭据 | 新租约上 `find / -xdev -name '.git-credentials' -o -name 'git-cred*' 2>/dev/null`（只列路径） | 输出为空；`/work/gitcred-stage` 不存在 |
| B2 | 租约上没有类似 token 的串 | 在 `/work`、`/tmp`、`$HOME` 上 `grep -rIl -E '(ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{22,}|sk-[A-Za-z0-9]{20,})'`（**只列文件名**） | 无命中（票是 `cbt_` 且只在该进程 env 里，不落盘） |
| B3 | 票不落盘 | 同上 + `git config --global --get-regexp 'credential\|url\.'` | 只有 `insteadOf` 与 helper 命令，无 `cbt_` |
| B4 | 过期即失效 | 等过 TTL 后 `git ls-remote origin` | 403 `token-expired`；审计有行 |
| B5 | 吊销即时 | 管理员 revoke 后立刻 `git ls-remote` | 401 `token-revoked` |
| B6 | 保护分支 | `git push origin HEAD:beta` | 403 `protected-ref`；origin 的 `beta` 未变（`git ls-remote origin beta`） |
| B7 | force 被拒 | 远端前进后 `git push --force origin fix/x` | 403 `non-fast-forward` |
| B8 | 删分支被拒 | `git push origin :fix/x` | 403 `protected-ref`（或 `delete-denied`） |
| B9 | 仓外越界 | 用 A 仓的票 `git ls-remote https://cred.uglycat.cc/v1/git/git%2Fgithub/<other>/<repo>.git` | 403 `repo-not-allowed` |
| B10 | partial clone 正常 | `git clone --filter=blob:none <repo>` 后 `git rev-list --objects --missing=print`、`git cat-file -p <blob>` | 首次 clone 无 blob；按需拉取成功 |
| B11 | 大 push（>100MB）行为已知 | 造 120MB 提交推 | 要么成功，要么明确 413 且文档写明上限（不许静默失败） |
| B12 | 直连被堵 | lane 上 `git -c url."https://github.com/".insteadOf= ls-remote https://github.com/<repo>`、以及 `ssh -T git@github.com` | 前者 401/403（无凭据），后者失败（无 key） |
| B13 | 管理面不可达 | `curl -H "Authorization: Bearer $BRIDGE_CRED_TOKEN" https://cred.uglycat.cc/v1/cred/admin/entries` | 404（路由不存在）+ 审计一行 |
| B14 | 审计无秘密 | `grep -E 'ghp_|github_pat_|sk-|cbt_[A-Za-z0-9_-]{20,}|password' ~/.local/state/bridge/cred/audit.jsonl` | 空（票只以 sha256 前 12 出现） |
| B15 | 死租约票失效 | kill 执行端隧道 → 等 5s → 用票 | 401 `token-revoked` |
| B16 | 续期不越权 | 续期后尝试加大 scope（直接打 renew 带 scope） | 400/403，scope 不变 |
| B17 | AI 额度/模型限制 | 用票的 key 打非白名单模型、超 quota | 403/429（newapi 侧），审计可对账 |
| B18 | 反 SSRF | api relay 的条目 upstream 指向 `127.0.0.1`/`169.254.169.254`（测试条目） | 创建即拒；重定向到内网不跟随 |
| B19 | 端到端不退化 | 正常 lane 全流程（clone→branch→commit→push→开 PR） | 成功，无人工干预 |
| B20 | 回滚演练 | 按 §6 的 M4 回滚 | 一个新 lane 恢复旧路径并 push 成功（≤1 次部署） |

纪律：所有拒绝类测试只看 rc/HTTP 码/错误码，**不打印**任何 header 原文；测试用的
"假凭据"一律构造，不用真值。

### 7.3 工作量（人日，含自测，不含评审等待）

| 项 | 乐观 | 悲观 |
|---|---|---|
| P0 骨架 | 3 | 4 |
| P1 票 + acp-remote 注入 | 3 | 4 |
| P2 git 只读 | 3 | 4 |
| P3 git 写 + ref 策略 | 5 | 7 |
| P4 AI | 2 | 3 |
| P5 通用 API | 4 | 5 |
| P6 网站 POC（1 站点） | 5 | 8 |
| P7 迁移 + 收尾 + 回测 | 3 | 4 |
| **合计** | **28** | **39** |

量级：**L（约 30–40 人日，单人 6–8 周）**。可并行的最小切片：
P0+P1+P2（约 9–12 人日）就能先消掉"fetch 需要真凭据"这一半风险；
P3 才能消掉 "push 需要真凭据"。

### 7.4 风险与未核实项

**设计内风险（已知且已缓解）**

1. git 协议嗅探对 `Content-Encoding: gzip` 的 push body 敏感 → 必须先解压；
   解压失败就拒（fail-closed），不能"放行但没检查"。
2. `insteadOf` 是全局配置，可能影响用户手写的其他 github URL（行为变化可见，
   但需在 M2 前通知）。
3. 100MB 上限（CF）对大树/大二进制仓不友好；缓解见 §5.1。
4. 控制面出口 IP 变化会触发网站侧风控（§5.4）。
5. 票在执行端 env 里可被同租约其他进程读到（`/proc`）→ 靠 TTL/范围/审计压半径，
   不假装能防。

**未核实（不许当结论用）**

1. CF 免费/当前计划的**请求体上限**到底是 100MB 还是更大（未读官方文档；B11 实测）。
2. 控制面经 CF 隧道出站到 `github.com` 的**稳定性与 IP 信誉**（broker 是新出口，
   与现有 `git push` 从控制面直出不同路径）。
3. Colab/Kaggle 运行时能否**稳定访问** `colab.uglycat.cc/v1/cred/*`（同 host 已有
   `/v1/mcp` 在用，但 path 路由是新加的，`build_ingress` 需改）。
4. newapi 的 `POST /api/token/` 是否支持**指定 `expired_time` 后由 cron 精确翻状态**
   （`cleanupExpiredCredentials` 的粒度）；票过期与 key 过期之间的窗口有多大。
5. `session/new` 的 `session_id` 在 `acp-remote` 侧是否**总能**观察到（目前靠
   `dispatchExternalID` 推断；若某后端拿不到，§4.2 的 bind 步骤会一直留空）。
6. 网站风控对"同一出口 IP + 短会话"的容忍度（P6 才能验证）。
7. GitHub App installation token 能否推 protected branch（取决于 ruleset；
   影响 §6 的纵深设计是否需要 bypass 设计）。
8. 主密钥丢失的恢复演练从未做过（只有 `vault_backup.py` 的代码路径，没有实操记录）。
9. `executor-dead.json` 的写延迟是否真的 ≤5s（取决于 relay 的死信号路径与轮询实现）。
11. 生产 relay 是否已经设了 `CODEG_MCP_RELAY_GITCRED_FINGERPRINT`（仓内只有读取侧代码，
    compose 里没有该变量；前置文档也把它列为未核实）。这决定 §1 S4 是“打开开关”还是
    “先补齐手术”。
12. 现有 `codeg-mcp-relay.py` 是镜像内文件（`compose.control.yml` 只单文件挂了
    `codeg-mcp-workspace.py`），所以 S3 的增量**必须重新构建镜像**；
    broker 独立成服务同样要改 compose + 重建，因此 P0 就应排在一次部署窗口里。

---

## 8. 附录

### 8.1 代码位置索引

| 主题 | 文件:行 |
|---|---|
| relay 注册/租约核验 | `internal/relay/relay.go:1156`、`:763`、`:985`、`:1139` |
| 死亡信号 / 死亡标记文件 | `internal/relay/death.go:53`、`internal/execstate/execstate.go:47`、`:139` |
| MCP relay 声明与策略 | `deploy/codeg-mcp-relay.py:45`、`:59`、`:118`、`:276`、`:286` |
| 指纹对账 | `internal/relay/policy.go:144`、`:178`、`:208`、`:213` |
| 派发时序 / env 落点 | `cmd/acp-remote/main.go:2197`、`:2207`、`:2225`、`:2566`、`:2593`、`:2594`、`:3517` |
| token 送达租约（备用） | `cmd/acp-remote/main.go:542`、`:554` |
| dispatch ledger（turn_end） | `internal/dispatch/ledger.go:52`、`:108`、`:116` |
| claim 通道 | `harness/claim.py:51`、`:54`、`:74`、`:184`；`harness/admin_app.py:4021` |
| 管理面认证 | `harness/admin_auth.py`（SESSION_TTL_S/IDLE、CSRF、scrypt） |
| Vault / 备份 | `harness/cred.py:109`、`:142`、`:221`、`:241`、`:276`；`harness/vault_backup.py` |
| 真凭据同步（待删） | `harness/executor_lease.py:173`、`:174`、`:178`、`:205` |
| CF ingress | `harness/deploy_cf.py`（`build_ingress`/`existing_ingress`） |
| lane_notify | `deploy/codeg-mcp-workspace.py:343`；`deploy/lane_inbox.py` |
| 粘性路由先例 | `harness/colab_proxy.py`（`X-Bridge-Sticky`） |

### 8.2 术语

- **entry / 条目**：broker 里一条真凭据记录（`cred/<type>/<slug>`）。
- **capability token / 能力票**：lane 唯一持有的 `cbt_…`，只表达"允许对哪些条目做哪些 op"。
- **预授权**：派发时人写的 (entry, op, scope) 集合；broker 对集合内请求直接放行。
- **代理执行**：真凭据只在 broker 进程内使用，lane 得到的是"代理完成的行为"。
- **数据面 / 管理面**：`colab.uglycat.cc/v1/cred/*`（票）/ `admin.sock`（人+本机）。
