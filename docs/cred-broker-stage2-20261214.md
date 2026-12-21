# cred-broker Stage2：AI 虚拟密钥（lane-cred-broker-stage2-20261214）

Stage2 把 **AI API 虚拟密钥（virtual key）并入 POC 已有的签发 / 校验 / 撤销面**。lane
拿到的仍然只是一张「能力票」：它绑定 lane、模型白名单、配额、有效期，可即时撤销；
票里没有、也不可能有上游真实密钥。broker 在 AI 数据面上重新判权、记账、注入上游凭据。

对应文档：

- `docs/cred-broker-internal-20261214.md`（内部形态、租约绑定、撤销语义）
- `docs/cred-broker-oss-20261214.md`（OSS 形态、反代而非 bundle、预授权默认拒绝）
- `docs/cred-broker-poc-v2-20261214.md`（POC v2：能力票 + git smart-HTTP 反代）
- `docs/lane-gitcred-internal-20261214.md` / `docs/lane-gitcred-oss-20261214.md`（现状与
  staged 凭据对账）

## 0. 基线

| 项 | 值 |
| --- | --- |
| 仓库 | `github.com/stickland1101/bridge` |
| 分支 | `fix/cred-broker-stage2-20261214`（只推送分支，不合并 `beta`/`main`，不部署生产） |
| 基线（最终） | **`40242beccc7b5b501a8d9e9a236644f2c35c23cd`（`origin/beta`，已合并 POC v2）** |
| 基线过程 | 开始时 `origin/beta` = `c8d0092`，POC tip `0097bdc` 不是其祖先，按规则回退到 POC tip 起分支；随后 `origin/beta` 前移到 `40242be`（把 POC 合入 beta 的 merge commit，工作树与 `0097bdc` 相同），已把唯一提交 rebase 到 `40242be`，最终分支 = beta + 1 commit。 |
| 隔离目录 | `/work/bridge-cred-broker-stage2` |
| 临时目录 | `/tmp/lane-cred-broker-stage2/`（`GOCACHE`/`GOMODCACHE`/构建产物/证据） |

Gate0（与 POC 同口径）：执行主机 `756510241fd7`（非控制面 `hcss-ecs-47d5`），`/work`
存在且 `df` 余量 > 20G，`/work/gitcred-stage/.git-credentials` 存在（`0600 root`）。
**生产 staged PAT / newapi / gpt-load 真实密钥：未读取、未修改、未复制。**

## 1. 设计

### 1.1 一张票，两个平面

同一种能力票，两种数据平面：

| | git 平面（POC） | AI 平面（Stage2） |
| --- | --- | --- |
| 票前缀 | `cbt_` | `cbk_` |
| grant op | `fetch` / `push` | `chat` / `models` |
| 数据面路由 | `/v1/git/<entry>/...` | `/v1/ai/<entry>/v1/chat/completions`、`/v1/ai/<entry>/v1/models` |
| 上游凭据注入 | Basic（`x-access-token:<token>`） | `Authorization: Bearer <secret>` |
| 判权维度 | entry + op + ref 集合 + fast-forward | entry + op + **模型白名单** + **lane 绑定** + **配额** |
| 签发/查询/撤销 | `/v1/capability`（unix socket） | 同一 `/v1/capability`；另有 `/v1/ai/key` 便捷入口 |

`Kind`（`git`/`ai`）是票的一等字段，签发时校验，且由 grant op 反推，二者不一致直接
拒绝——不能签发一张「自称 git、实际能 chat」的票。跨平面使用一律失败：AI 票打 git
平面 → `entry-not-authorized`；git entry 出现在 AI 路由 → `400`（避免把 git 上游
token 当 Bearer 发给任意 HTTP 上游）。AI 票不能同时带 push 字段，git 票不能带
`models`/配额字段（`validateGrant`）。

### 1.2 数据模型

`Grant` 新增：

| 字段 | 语义 |
| --- | --- |
| `models []string` | 模型白名单，支持 `*` glob（`gpt-4o-mini`、`text-embedding-3-*`）。空 = 拒绝签发。 |
| `quota_requests int` | 请求数上限；0 = 本维度不限额 |
| `quota_tokens int64` | token 上限；0 = 本维度不限额 |

`Capability` 新增 `kind`、`requests_used`、`tokens_used`、`tokens_reserved`。两条配额
至少一条 > 0，否则拒绝签发（无配额的虚拟密钥等于无限上游额度）。

### 1.3 判权顺序（AI 平面）

在**任何**上游请求之前，按固定顺序判定，任一步失败即拒绝，不消耗配额、不触达上游：

1. 路由：entry 存在、`kind=ai`、路径在白名单（`v1/chat/completions` / `v1/models`）
2. 取票：`Authorization: Bearer cbk_...`、Basic（密码位以 `cbk_` 开头）、或 `X-Api-Key`
3. 查票：未知/伪造/篡改 → `token-invalid`（401）
4. 撤销 → `token-revoked`（401）
5. 过期（`expires_at`，以及 `max_expires_at` 硬上限）→ `token-expired`（401）
6. op 是否在 grant 里 → `op-not-authorized`（403）
7. entry 是否在 grant 里 → `entry-not-authorized`（403）
8. lane 绑定：`X-Bridge-Lane` 必须等于票的 `lane`；票有 lane 而请求没带也拒绝 →
   `lane-mismatch`（403）
9. 模型白名单（glob）→ `model-not-allowed`（403）
10. 配额 → `quota-exceeded`（429）
11. 写审计 `use.ai allow`（**写失败即失败关闭**，`audit-unavailable` 502）
12. 注入上游密钥、转发、结算用量、写 `ai.usage`

判权复用 POC 的 `Capability.Authorize*`，只是增加 AI 维度：git 平面行为不变。

### 1.4 配额记账（并发安全）

仅「转发完成后扣减」会在并发下超发：N 个请求同时读到余额充足，然后都打上游。因此
AI 平面用**预留 + 结算**两步：

1. `ReserveAI(token, entry, model, lane, estimate)`：在 store 的同一把锁内完成
   「判权 → 检查 `requests_used` 与 `tokens_used + tokens_reserved` → 同时占用一个
   请求名额和 `min(estimate, 剩余预算)` 个 token」。并发请求必然排队，超出的当场
   `quota-exceeded`，不会触达上游。
2. 转发成功后 `SettleAI(token, res, actualTokens)`：释放预留、`requests_used++`、
   `tokens_used += actual`。上游没给 usage（或流式没有 usage 块）时按预留量计费，
   宁可多算不可少算。
3. 上游失败/审计失败 `ReleaseAI`：退回预留，请求名额不消耗（请求没有成功）。

`estimate` 取 `max_tokens` / `max_completion_tokens`，缺省 512，并被剩余预算截断，
所以一个声明 `max_tokens: 100000` 的请求不可能一次吃掉全部额度再被结算成 3 token。
结算实际值大于预留时（上游不守 `max_tokens`）以实际值入账，配额只会更严不会更松。

`/v1/models` 是发现性调用，只判权不记账（`AuthorizeAIKey`），不消耗 chat 配额，
并按白名单过滤上游模型列表，避免 lane 据此探测未授权模型。

### 1.5 上游注入与隔离

- 真实密钥只存在于 broker 进程的 entry 配置（`token_env` / `token_file`，禁止内联）。
  `config.Validate` 保持 POC 约束：数据面只监听回环，entry 只能引用文件/环境变量。
- 出站请求头白名单：`Content-Type` / `Accept` / `OpenAI-Beta` + broker 生成的
  `Authorization: Bearer <secret>` + 固定 `User-Agent`。lane 的 `Authorization`、
  `X-Bridge-Lane`、cookie 一律不转发。
- 出站 `Transport.Proxy = nil`（不吃环境变量代理），`CheckRedirect` 返回
  `ErrUseLastResponse`（不跟随重定向，避免密钥被带到别的主机）。
- 回程剥掉 `WWW-Authenticate`、`Set-Cookie`、`Connection`、`Content-Length`、
  `Transfer-Encoding`，只回传上游状态码、内容类型和白名单头。
- 请求/响应体上限 8MiB / 32MiB；错误响应是 OpenAI 兼容 envelope
  （`type=cred_denied`、`code`、`entry`、`op`、`scope`、`hint`），`hint` 不含密钥。
- 上游密钥在审计 logger 里注册为精确擦除项（`AddSecret`），即使某个上游回显也会被
  替换成 `[redacted]`。

### 1.6 审计

追加式 JSONL、`0600`（目录 `0700`），每行只有标量：

```
ts actor event token_id kind lane trace session backend lease entry op model
decision code result scope detail
```

事件：`cap.issue`（签发，`kind=ai`，含 entry/models/配额/ttl）、`use.ai`（判权通过，
转发前写，失败关闭）、`ai.usage`（结算：tokens、reserved、stream、upstream_status）、
`deny`（所有拒绝码）、`cap.revoke`。**没有**密钥明文、上游密钥、请求体、响应体。

AI 票的 `token_id` 是**独立随机 12 hex**，不是 `sha256(token)` 的前缀：审计行里没有
任何可由密钥推导出的材料，无法用来确认猜中的 key。store 落盘仍然只存
`sha256(token)`（校验所需，`0600`），这是 POC 既有设计，未改动。

## 2. 实现

| 文件 | 变更 |
| --- | --- |
| `internal/credbroker/capability.go` | `OpChat`/`OpModels`、`KindGit`/`KindAI`、`cbk_`、拒绝码 `token-invalid`/`model-not-allowed`/`quota-exceeded`/`lane-mismatch`、`Grant.Models/QuotaRequests/QuotaTokens`、`Capability.Kind/RequestsUsed/TokensUsed/TokensReserved`、`AuthorizeAI`、glob 匹配、`randomID` |
| `internal/credbroker/store.go` | `IssueInput.Kind`、按 kind 推断与校验 grant 形状、AI 必须绑定 lane、AI 票随机 id；`ReserveAI`/`SettleAI`/`ReleaseAI`/`AIUsage`/`AuthorizeAIKey` |
| `internal/credbroker/airelay.go` | **新增**：AI 数据面反代（chat/models）、判权、预留结算、上游注入、错误 envelope、流式 usage 解析、模型列表过滤 |
| `internal/credbroker/audit.go` | 擦除规则加入 `cbk_`；`AddSecret` 去重；`Event.Kind` |
| `internal/credbroker/config.go` | entry `kind`（`git`/`ai`），非法值拒绝 |
| `internal/credbroker/server.go` | 数据面挂 `/v1/ai/`；管理面 `POST /v1/ai/key`、`GET /v1/ai/usage`；issue 事件带 kind |
| `internal/credbroker/ai_test.go` | **新增**：mock OpenAI 上游 + 签发/正常路径/拒绝矩阵/并发/审计/隔离测试 |
| `cmd/cred-ai-mock` | **新增**：回环 mock OpenAI 上游（仅回测用，非生产组件） |
| `deploy/cred-broker.example.json` | 新增 `ai/test`（占位上游）与 `ai/newapi`（`token_file`）条目 |

管理面（unix socket，`0600`，ACL 同 POC）：

```
POST /v1/ai/key
{"lane":"lane-1","trace":"...","entry":"ai/newapi","models":["gpt-4o-mini"],
 "quota_requests":100,"quota_tokens":200000,"ttl_s":3600}
→ {"key":"cbk_...","id":"afce85389618","expires_at":"...","max_expires_at":"..."}
```

明文 key 只在响应里出现一次，不落盘、不入审计。`GET /v1/ai/usage` 返回每个 key 的
`id/lane/trace/entries/quota/used/reserved/expiry/status`，不含 key 或 hash。

## 3. 接入说明（lane 侧 / 真实上游）

### 3.1 lane 侧

lane 与 POC 的 git 票同构：**只持有一张 `cbk_` 票**，不写任何凭据文件。

```bash
# 由 acp-remote 在 turn 开始时签发（管理面 unix socket），下发给 lane 进程环境
export BRIDGE_AI_KEY='cbk_...'
export OPENAI_BASE_URL='http://127.0.0.1:18996/v1/ai/ai%2Fnewapi/v1'
export OPENAI_API_KEY="$BRIDGE_AI_KEY"
```

- entry 名里若含 `/`，路径里写成 `%2F`（broker 按最长前缀匹配的 entry 名做
  `PathUnescape`），或直接使用不含 `/` 的 entry 名。
- 每个请求要带 `X-Bridge-Lane: <lane>`（OpenAI SDK 用 `default_headers`）；缺失即
  `lane-mismatch`。这个头只是「申明」，真正的绑定在票里，伪造无用。
- turn 结束撤销：`POST /v1/capability/revoke {"token":"cbk_..."}`；也可按
  `trace`/`lease` 批量撤销（POC 既有接口），Stage2 未改其语义。
- 支持三种取票头：`Authorization: Bearer cbk_...`、`X-Api-Key: cbk_...`、
  Basic（密码位 `cbk_...`），方便现有 SDK 不改代码。
- 流式（`stream: true`）原样透传 SSE；若客户端带 `stream_options.include_usage`，
  按 usage 结算，否则按预留量结算。

### 3.2 真实上游（newapi / gpt-load）

1. 在 broker 侧创建 AI entry，`kind: "ai"`，`upstream` 指向内网 OpenAI 兼容地址，
   密钥用 `token_file`（`0600`，root 可读）或 `token_env`，**不要**写进 JSON。
2. broker 与上游之间建议走内网 + mTLS/防火墙白名单；broker 不跟随重定向、不走代理。
3. 上游模型名必须与票里的白名单一致（broker 不重写 `model`，只做匹配）。模型别名
   要么在上游侧统一，要么在签发时把别名都写进白名单。
4. 配额语义以 broker 为准：上游自己的额度是第二道闸，两边都要配，broker 的
   `quota_requests/quota_tokens` 是 lane 级的硬上限。
5. 多副本部署时 store 仍是单进程内存 + 单文件（POC 约束），需要换成共享存储/DB 后
   才能水平扩展；配额与撤销的强一致依赖这一点。

**明确未做（留给用户的生产凭据操作）**：

- 生产部署、DNS/TLS、systemd/容器编排、监控告警：未做。
- 真实 newapi / gpt-load 密钥的读取、注入、轮换：未做（回测全部用占位值）。
- 生产 entry（`ai/newapi`）的启用与联调：未做，示例配置里是 `example.invalid`。
- 多副本共享状态、配额持久化到数据库、按 token 计费的账单对账：未做。
- lane 侧 acp-remote 的自动签发/撤销接线（策略、额度默认值）：未做，仅提供管理面
  接口与文档。

## 4. 回测

全部通过（证据见第 5 节）。`go test ./...` 全绿；`internal/credbroker` 的
`go test -race` 绿。

| 项 | 结果 |
| --- | --- |
| 正常路径：签发 → chat 成功 → 配额递减 | HTTP 200，`usage.total_tokens=15`；两次调用后 `requests_used=2 tokens_used=30` |
| 模型不在白名单 | 403 `model-not-allowed`，配额不变 |
| 配额耗尽（请求数） | 第 4 次 429 `quota-exceeded`，上游命中次数不再增长 |
| 配额耗尽（token） | 429 `quota-exceeded` |
| 过期 | 401 `token-expired`（短 TTL 票等到期后） |
| 已撤销 | 401 `token-revoked` |
| lane 绑定不匹配 | 403 `lane-mismatch` |
| 伪造/篡改 key | 401 `token-invalid` |
| 并发配额精确性 | 40 并发 / 预算 10 → 恰好 `10×200 + 30×429`，`requests_used=10`、`tokens_used=150`，上游命中 10 次 |
| 模型列表过滤 | 上游 3 个模型，票白名单只放行 `gpt-4o-mini` |
| 上游隔离 | 上游只看到 `Bearer <占位上游密钥>`；未收到 lane 票，也未收到 `X-Bridge-Lane` |
| 审计 | `0600`；无 key 明文、无上游密钥、无 `cbk_`/`sk-` 形状；AI id 为随机 12 hex |
| lane 侧 | `$HOME/.git-credentials` 不存在；state 目录只有 `capabilities.json` + `audit.jsonl`（均 `0600`） |
| `go test ./...` | 全绿 |
| `go test -race ./internal/credbroker/` | 绿 |

## 5. 证据（可复现）

驱动脚本：`/tmp/lane-cred-broker-stage2/run-demo.sh`（真实 `cred-broker` 二进制 +
`cmd/cred-ai-mock` + 管理面 unix socket；虚拟 key 只在 shell 变量里，不落盘）。
证据目录：`/tmp/lane-cred-broker-stage2/demo/evidence/`。

| 文件 | 内容 |
| --- | --- |
| `driver.log` | 全流程摘要（每步结果） |
| `02-healthz.json` | broker 存活 |
| `03-issue.json` | 签发响应（已删 `key` 字段） |
| `04-chat-ok.json` | 正常路径上游响应（含 usage） |
| `05-usage-after-2.json` | 两次调用后的配额 |
| `06-models-filtered.json` | 白名单过滤后的模型列表 |
| `07..13-deny-*.json` | 各拒绝路径的错误 envelope |
| `14-concurrency.txt` | 40 并发 → `10 200 / 30 429` |
| `15-concurrency-usage.json` | 并发后的计数 |
| `16-audit-mode.txt` | 审计文件 `600` |
| `17-audit-events.txt` | 事件计数 |
| `18-leak-check.txt` | 明文/形状泄漏检查（全部 none/0） |
| `19-lane-side.txt` | lane 侧文件视图 |

## 6. 已知限制

- 单进程 store，配额与撤销只在单副本内强一致（POC 约束，未在 Stage2 扩大）。
- token 估算对不声明 `max_tokens` 的请求用 512 的保守值；结算以实际 usage 为准，
  因此「预留偏大」只影响并发吞吐，不影响正确性。
- 流式响应在客户端未要求 usage 时按预留量计费（宁可多算）。
- 模型匹配是 `*` glob，不是正则；大小写敏感，与上游模型名一致。
- 只代理 `chat/completions` 与 `models` 两个端点；embeddings、images、responses
  等需要时按同一模式扩展（判权 + 预留 + 注入 + 审计），未在本次范围。

## 7. 结算与联合回测（20261214）

### 7.1 Gate0

| 项 | 结果 |
| --- | --- |
| 宿主 | 租约宿主 `63f6b3cca5a8`（有 `/work`，非控制面 `hcss-ecs-47d5`） |
| `/work` 可用 | 103G（阈值 20G，通过） |
| staged 凭据 | `/work/gitcred-stage/.git-credentials` 存在，`0600`（通过） |
| clone | `git -c credential.helper='store --file=/work/gitcred-stage/.git-credentials' clone …`，未用匿名 clone、未 `--unshallow`、未做全量 blob 对比 |
| 隔离目录 | `/work/bridge-cred-stage2-63f6b3cc`（分支检查）、`/work/bridge-cred-stage2-63f6b3cc-beta`（联合验收 worktree） |
| 临时目录 | 仅 `/tmp/lane-cred-stage2/` |

### 7.2 基线与分支现状（重要）

POC 结算于 `0097bdc`，其后 `origin/beta` 仍无 `internal/credbroker`；本阶段按指示以
`0097bdc` 为基线叠加，先推骨架分支，骨架内容为

- 通用 header 注入代理：`KindHTTP` 条目 + `/v1/http/<entry>/…`（条目/方法/路径/过期/撤销
  双层判权，出站注入真实 header，剥 lane 凭据头，不跟随重定向，反 SSRF）；
- AI 虚拟 key：`vk_` 签发（只存 sha256+前缀）+ `/v1/ai/<entry>/…`（条目/模型/额度/
  过期/撤销，注入真实上游 key，SSE 透传与记账）。

该骨架（`0cdd3dc`）在会话迁移期间被同一 stage2 目标上的并行实现取代，远端
`fix/cred-broker-stage2-20261214` 现指向 `cef6eb1`（AI 虚拟 key 面，`/v1/ai`、`cbk_`）。
通用 header 注入面随后作为 stage3 落地（`d10b9a5`，`/v1/api`、`cba_`、`KindAPI` +
`Entry.Headers`）。两条都已合入 beta：

| 提交 | 内容 |
| --- | --- |
| `cef6eb1` | stage2：per-lane AI 虚拟 key（本条分支 head） |
| `d10b9a5` | stage3：通用 header 注入代理 |
| `662fe44` / `c80c70f` | stage2 / stage3 合入 beta |
| `d0faa6f` | beta 当前 head（已含 stage4），本次联合验收对象 |

因此本报告的验收口径是「分支 head + beta 联合」：两项要求分别由 stage2（AI 虚拟 key）
与 stage3（通用 header 注入）实现，未重复实现第二套代理，也未改写已合并行为。

### 7.3 自动化测试

```
# 分支 head（cef6eb1）
go test ./internal/credbroker/ -count=1        ok  15.083s
go test ./internal/credbroker/ -race -count=1  ok  17.593s

# beta d0faa6f（stage2 + stage3 同时在位）
go test ./internal/credbroker/ -count=1        ok  17.179s
go test ./internal/credbroker/ -race -count=1  ok  21.159s
```

工具链 `go1.27.5`（`GOTOOLCHAIN`），`go vet` 无告警；未改动 lane 现有凭据路径。

### 7.4 端到端回测（本地假上游，54 项全过）

驱动：`/tmp/lane-cred-stage2/demo/run_backtest.sh`（真实 `cred-broker` 二进制 + 管理面
unix socket + 两个本地假上游 `:18898` / `:18897`）。密钥全部为构造假值，只放在 shell
变量与上游子进程环境里；上游证据日志只记布尔事实（「收到的 Authorization 是否等于本假
上游期望值」），从不记凭据值。证据：`/tmp/lane-cred-stage2/evidence/`。

| 组 | 覆盖 | 结果 |
| --- | --- | --- |
| A1 | `/v1/api` 注入：上游收到真实 `Authorization`/`X-Api-Key`/`Cookie` 注入值；lane 的 `cba_` 票、`Cookie`、`X-Bridge-*` 均未被转发；上游 `Set-Cookie` 被剥离 | PASS |
| A2/A3 | 无票 `401 token-missing`；伪造票 `401 token-invalid` | PASS |
| A4/A5/A6/A7 | 换 lane `403 lane-mismatch`；越权路径 `403 path-not-allowed`；越权方法 `403 method-not-allowed`；越权上游 `403 host-not-allowed` | PASS |
| A8/A9 | 过期 `401 token-expired`（最短合法 TTL 60s，计时到期）；撤销后立即 `401 token-revoked` | PASS |
| A10 | 上游 302 指向授权外主机：3xx 原样回给 lane，注入凭据未随行（对端零命中） | PASS |
| B1 | `/v1/ai` 注入：上游收到真实 AI key，未收到 `cbk_` 虚拟 key；`usage` 透传 | PASS |
| B2 | SSE 流式透传：4 个 chunk 间隔 0.400/0.405/0.401s 陆续到达（非缓冲），`[DONE]` 透传 | PASS |
| B3 | 无 key `401`；换 lane `403 lane-mismatch`；越权模型 `403 model-not-allowed`；超额 `429 quota-exceeded`；撤销 `401 token-revoked`；被拒调用零上游命中 | PASS |
| C | 审计 `0600`；审计内无构造密钥值、无任何 `cba_`/`cbk_`/`cbt_`；lane 环境/工作树/近 60 提交补丁/all refs 提交信息/上游证据日志均无凭据命中；上游从未收到 `cba_`/`cbk_` 票 | PASS |

审计摘要（该次运行）：35 行，其中 `deny=13`；`use.api`/`use.ai` allow 行只含
`entry/token_id/lane/op/scope`，不含密钥、查询串、请求体或响应体。

### 7.5 已知限制（沿用设计文档，未扩大）

- `/v1/api` 响应按设计整体缓冲（上限 32 MiB）后再回 lane；流式透传由 `/v1/ai` 面承担，
  本次以 SSE 实测（B2）。若通用面也需要流式，需按 stage3 文档单列改动。
- 单进程 store：配额/撤销在单副本内强一致（POC 约束）。
- 未触达生产：未部署、未读任何真实凭据值、未改生产 staged PAT。

CRED-BROKER-STAGE2-20261214-DONE
