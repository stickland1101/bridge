# 凭据代理（cred-broker）开源横向调研：补充类目与细节深挖（CRED-BROKER-OSS-20261214）

- 分支：`fix/cred-broker-oss-20261214`（从 `beta@da49e09` 切出）
- 隔离目录：`/work/bridge-cred-broker-oss`（仓库在 `repo/`）；临时目录：`/tmp/lane-cred-broker-oss/`
- 核验时间：2026-12-13 16:58–17:20 UTC（宿主 `0db2d6397dcc`，`/work` 剩余 105G）
- 性质：**只调研**。未改任何代码、未动部署、未重启、未推 CNB；只新增本文档并推本分支。
- 方法：官方文档站 HTML 抽正文（`extract.py`）、官方 Markdown 源（`docs.litellm.ai/*.md`）、仓库内 README/SPEC、论文 PDF 抽文本；每条结论后给源 URL。取不到原文的记入 §9，不写推测。
- 凭据红线：全程未读任何凭据文件内容（`.git-credentials`、`auth.json`、`.env`、`*credentials*`、`*secret*`、`*.pem`、`*.key`）。`/work/gitcred-stage/.git-credentials` 仅作为 git 凭据 helper 的**路径**被 clone 使用，从未 `cat`。

> 与 lane 4731（`docs/lane-gitcred-oss-20261214.md`）的分工：4731 已覆盖「CI 短命 token / 平台 secrets 注入 / Vault AppRole+wrapping / git credential helper / SOPS / Sealed Secrets」15 项。**本文不重复其结论**，只做两件事：(a) 补 4731 未覆盖的 4 个类目——git HTTP 代理、API 网关虚拟 key、capability token、浏览器会话/密码库代填；(b) 对 Daytona、GitHub App、Vault、CyberArk、SOPS 只写 4731 没写的**字段级/边界级**事实（文中标「加深」）。

---

## 0. 结论先行（TL;DR）

1. **「host allowlist = 出站管控」是错的。** Daytona v2 文档原文：allowlist「decides only whether the placeholder is replaced and **blocks no traffic**」。allowlist 只决定「替换不替换」，不决定「流量出不出得去」。真正阻断必须另有网络策略（Deny egress / 只放行代理）。
2. **通用 header 注入代理对 git 是「能做但不安全」**：它按 host 放行，凭据可以出现在该 host 的**任意**请求里（路径/方法不受限），形成「允许域内的混淆代理」。git 需要的是**协议感知**的中转（只接受 smart HTTP 的 `git-upload-pack`/`git-receive-pack`，并钉死 repo+ref），不是通用代理。
3. **push 的 ref 级管控只有服务端原语可靠**：`git http-backend` 只负责 CGI 与「认证后才开 receive-pack」；真正逐 ref 拒绝的是 `update` hook（拿到 ref 名 + old/new oid，非零退出即拒）。GitHub/GitLab 的 protected branch 是同一语义的产品化。
4. **1 小时是 GitHub App token 的硬上限，不可续**（文档原文 `will expire after 1 hour`），且可用 `DELETE /installation/token` 立即吊销当前 token（204）。所以 24h lane 的 git 侧只能是「按需铸造 + 用后即吊销」，不能「发一次用一天」。
5. **能力令牌（macaroons/Biscuit）解决的是「离线衰减 + 去中心校验」，不是「撤销」**：撤销仍要靠短 TTL、吊销列表或第三方 caveat/revocation id 检查。单控制面 + 在线校验的我们，**不需要**为此引入 Datalog；只需借用「签发时把 scope 固化进 token、只能收紧不能放宽」这一条。
6. **浏览器/网站账号是唯一不能靠「代理注入」解决的类目**：cookie/密码一旦进 lane 就等于泄露；可行形态是「控制面跑浏览器，lane 只发意图」，且 CAPTCHA/2FA/IP 绑定必须由控制面（含人工）承担。Playwright `storageState`、Steel、browser-use 都只解决「怎么自动登录」，**不解决「谁来持有会话」**。
7. **策略预授权（默认同意）的正确形态是「启动前判定 + 请求时零人工」，不是「无策略」**。可抄的三件套：GitHub App 的 `permissions`/`repositories` 子集（签发时不可能超出）、Vault 的「最具体路径优先 + 显式 deny 优先 + `allowed_parameters`」、LiteLLM 的 `upperbound_key_generate_params` + `custom_key_policy`（**generate 和 update 都要过策略**，否则可先合规创建再改成不合规）。
8. **审计不能绑死可用性**：Vault 的语义是「所有 audit device 都写不进去就拒绝服务请求」。单机控制面照抄这条会把「磁盘满」升级成「broker 全挂」；应改成「审计写失败 → 拒绝签发新凭据，但已签发的不切断」或本地落盘兜底。

---

## 1. 清单与分工

| # | 类目 | 机制/项目 | 关键来源（本次实际取到） | 与 4731 关系 |
|---|------|-----------|--------------------------|--------------|
| 1 | 无密代理 | Daytona Secrets v2 | `https://daytona.com/docs/secrets`（另核 v1：`https://www.daytona.io/docs/en/secrets/`） | 加深（v1 只写 header 置换；v2 多了 request line/body、1MiB、h2、端口、CA 路径） |
| 2 | 无密代理 | CyberArk Secretless Broker | `https://github.com/cyberark/secretless-broker`（README） | 加深（连接级 vs 请求级、无客户端认证、DB pinning 边界） |
| 3 | 动态凭据 | HashiCorp Vault（+ OpenBao） | `https://developer.hashicorp.com/vault/docs/concepts/lease`、`/concepts/response-wrapping`、`/concepts/policies`、`/docs/audit`、`/docs/secrets/databases`、`/docs/configuration/storage/raft`、`https://github.com/openbao/openbao` | 加深（lease 续期锚点、revoke-prefix、策略优先级、审计可用性耦合） |
| 4 | git token | GitHub App installation token | `https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app`、`.../generating-a-json-web-token-jwt-for-a-github-app`、`https://docs.github.com/en/rest/apps/installations` | 加深（`DELETE /installation/token`、权限子集语义、500 仓上限、JWT 10 分钟、stateless 新格式） |
| 5 | git HTTP 代理 | FINOS GitProxy | `https://github.com/finos/git-proxy`、`https://git-proxy.finos.org/docs/architecture` | **新增类目** |
| 6 | git 原语 | `git http-backend` / `update` hook / `git bundle` | `https://git-scm.com/docs/git-http-backend`、`https://git-scm.com/docs/githooks`、`https://git-scm.com/docs/git-bundle` | **新增类目** |
| 7 | API 网关虚拟 key | LiteLLM（+ 本地 newapi 源码对照） | `https://docs.litellm.ai/docs/proxy/virtual_keys.md`、`/work/newapi-upstream-gap-20261214/model/token.go` | **新增类目** |
| 8 | capability token | macaroons + Biscuit | `https://theory.stanford.edu/~ataly/Papers/macaroons.pdf`、`https://github.com/rescrv/libmacaroons`、`https://doc.biscuitsec.org/`、`https://github.com/biscuit-auth/biscuit/blob/main/SPECIFICATIONS.md` | **新增类目** |
| 9 | 浏览器/会话 | Playwright `storageState`、Steel、browser-use、Bitwarden CLI、Vaultwarden | `https://playwright.dev/docs/auth`、`https://github.com/steel-dev/steel-browser`、`https://github.com/browser-use/browser-use`、`https://bitwarden.com/help/cli/`、`https://github.com/dani-garcia/vaultwarden` | **新增类目** |
| 10 | 静态加密 | SOPS + age | `https://getsops.io/docs/`、`https://getsops.io/docs/security/`、`https://github.com/FiloSottile/age` | 加深（key groups/rotate 顺序、威胁模型、只防静态） |
| 11 | 通用注入载体 | mitmproxy | `https://docs.mitmproxy.org/stable/addons/overview/`、`/concepts/certificates/`、`/howto/transparent/` | **新增（作为 #1 的实现载体）** |

> 说明：任务要求 6–10 项。上表 11 项中，#11 只作为 #1 的「自建代理」实现载体被核实，不计入主调研；主调研为 #1–#10 共 10 项，#3 内含 OpenBao 对照。

---

## 2. 逐项：机制、可借点、不可借点

### 2.1 Daytona Secrets v2：占位符 + 出站 TLS 代理（类目 1）

**来源**：`https://daytona.com/docs/secrets`（v2，2026-12-13 取）；`https://www.daytona.io/docs/en/secrets/`（v1，仍在线，内容更旧）；`https://github.com/daytonaio/daytona`（README 声明仓库不再维护，核心已转私有）。

**核实到的机制（v2 新增/4731 未写的部分）**

1. **占位符形态**：`dtn_secret_<random>`；secret 以「名字 + 值 + host allowlist」创建，sandbox 只拿到占位符。API 创建后不再返回值（`The API does not return a value after creation`）。
2. **替换范围（v2 比 v1 大）**：`The proxy replaces placeholders in the request line, every header, and the body`。v1 页面只写 headers——**同一产品两版文档不一致**，照抄时必须以目标版本为准。
3. **替换是「被发现才替换」，不是「代理加 header」**：`The proxy replaces placeholders only in the request the code sends and never adds a header, so the code sets the header that carries the secret.` 即客户端必须自己发 `Authorization: Bearer dtn_secret_x`，代理不会替你补。替换是**字面替换**：工具若把占位符先做了编码（例如自己 base64 了它），就匹配不上。
4. **allowlist 的真实语义**：`It decides only whether the placeholder is replaced and blocks no traffic`；且「一旦某个 sandbox 挂了 secret，它到**所有** host 的 80/443 都走代理，不只 allowlist 里的 host」——`its traffic on ports 80 and 443 to every host passes through the proxy, not only traffic to the allowed hosts of its secrets`。**这条直接推翻「allowlist 当出站白名单」的用法。**
5. **覆盖不到的地方**：非 80/443 端口不代理（占位符原样带出）；HTTP/2 不支持（只 ALPN h1；只提供 h2 的 gRPC 客户端握手失败）；certificate pinning 客户端握手失败；ECH 不支持；HTTP/3 需回退到 TCP；body 超过 1 MiB 的部分不替换；明文 HTTP 原样转发（不替换）。
6. **TLS 终结是硬要求**：代理必须为每个 HTTPS 目的出示自己的证书，所以 sandbox 必须信任代理 CA。文档给了 CA 路径：`/etc/rlp/ca.pem`（代理 CA）、`/etc/rlp/ca-bundle.pem`（系统根 + 代理 CA），以及 `SSL_CERT_FILE`/`REQUESTS_CA_BUNDLE`/`CURL_CA_BUNDLE`/`NODE_EXTRA_CA_CERTS` 的对应值；「Never disable certificate verification to work around it」。
7. **响应侧回填**：上游把 key 回显时，代理把值换回占位符（含 base64/hex 编码形态），避免「回显泄露」。
8. **git over HTTPS 被明确支持，但姿势和直觉相反**：Basic Auth 的做法是把 `username:token` **先 base64**，把**整个 base64 串**作为 secret 值；lane 里把占位符直接当「整段 Basic 凭证」发出去（`Authorization: Basic $GIT_AUTH`），代理做**字面替换**成那段 base64。代理**不解码**，也不会替换「被工具二次编码过的占位符」。也就是说 **Daytona 形态可以直接承载 git push**。
9. **审计粒度**：按 secret **名字**记录 create/update/delete/attach/detach，不记录值；挂载/查看需要 project 级 `secrets read` + sandbox 权限。
10. **生效时延**：attach/detach「within seconds」；轮换值「takes effect in all sandboxes ... within 30 seconds」，删除 secret 后 30 秒内停止解析；轮换不改占位符，agent 无感。

**可借点（映射层）**

- L4 通用 API 中转：占位符 + 「只替换、不加 header」的语义；响应回填；Basic Auth 用「整段 base64 值」当 secret 的姿势。
- L1 密钥库：值只在代理进程内存/上游请求里，lane 无值。
- L5 审计：按名字记事件、不记值；挂载/解绑也记。
- L2 策略：allowlist 作为「替换范围」而不是「网络范围」——这与我们「预授权」其实同构：**授权的是「这次替换允许发生」，不是「这个网络允许通」**。

**不可借/不适用**

- 托管服务，且开源仓库已停维护；不能把 Colab lane 搬进去。
- allowlist 不阻断流量：在 Colab/Kaggle 上我们**没有网络控制权**，lane 完全可以绕过代理直连。因此「占位符代理」只对「值本身不可用」有效；对「必须经过代理才能用」的场景（例如代理侧再签一次名）不成立。
- h2/pinning/1MiB/非 80-443 的边界意味着它**不能透明覆盖所有客户端**；lane 里若用 Go/Rust 默认 h2 的 HTTP 客户端，需要显式降级。
- 它没有 ref 级 git 策略：允许 github.com 后，token 能对该 host 上 token scope 内任意 repo/ref 发起 push。**git 侧必须再加协议门。**

---

### 2.2 CyberArk Secretless Broker：连接代理（类目 1）

**来源**：`https://github.com/cyberark/secretless-broker`（README）、`https://docs.secretless.io/`（本次仅 README 与仓库文档树可用，细节页未逐页取）。

**核实到的机制（加深：4731 只写了「连接代理 + HTTP Basic Beta」）**

1. **连接级而非请求级**：客户端连 broker 的 listener，broker 代连目标并在**协议握手**处注入；客户端「no longer has direct access to the password」。README 的 connector 列表是 MySQL（Socket/TCP）、PostgreSQL（Socket/TCP）、SSH/SSH-Agent（Beta）、HTTP Basic（Beta）；**每个 connector 的认证路径覆盖范围本次未逐页核实**（见 §9）。
2. **默认没有客户端认证**：listener 用 `listenOn` 配在 loopback / Unix socket，README 明确「the client is not the threat surface」——安全边界是**网络不可达**，不是认证。因此必须配 NetworkPolicy / 只绑 unix socket。
3. **HTTP Basic（Beta）**：只覆盖允许列表内的目标；对 git-over-HTTPS 是「能跑」但不保证所有边缘（重定向、chunked、大 body）。
4. **TLS**：由 connector 配置决定（如 PostgreSQL `sslmode`），broker 终止客户端侧连接再向目标建连。
5. **轮换透明**：provider（Conjur/Vault）换值，客户端无感——因为客户端从来没见过值。
6. **审计在目标侧**：broker 自身不产生「谁用了哪个 secret」的统一审计，数据库侧日志才是证据。

**可借点**

- L4 通用 API/DB 中转：**连接级注入**比请求级更彻底（值不进请求体，只在 broker 的出站握手）。
- L2 策略：**「不可达」优先于「认证」**——控制面内网 listener 不暴露公网，比加 token 更有效。
- L1：轮换对客户端透明，可作为「凭据轮换不打断 lane」的目标语义。

**不可借/不适用**

- 无客户端认证是**设计前提**，不是疏忽；把它放到 lane 可达的位置等于开放代理。
- git 不是原生目标；HTTP Basic Beta 不覆盖 smart HTTP 的 ref 策略。
- 需要额外 secret provider（Conjur/Vault）与每协议 connector 进程，单机成本高。

---

### 2.3 Vault / OpenBao：动态凭据、lease、wrapping、策略（类目 2）

**来源**：`https://developer.hashicorp.com/vault/docs/concepts/lease`、`/concepts/response-wrapping`、`/concepts/policies`、`/docs/audit`、`/docs/secrets/databases`、`/docs/auth/approle`、`/docs/concepts/seal`、`/docs/configuration/storage/raft`；`https://github.com/openbao/openbao`（README）。

**核实到的机制（4731 之外的部分）**

1. **lease 的续期是「从当前时刻起算」**：原文 `This is not an increment at the end of the current TTL; it is an increment from the current time`；且 `The requested increment is completely advisory`，后端可缩短。**推论**：滑动续期必须每次从 now 起算，并用返回的 `lease_duration` 校正；不能「剩余时间 + 增量」累加。
2. **动态凭据强制带 lease**：数据库 secrets engine 的 dynamic role 产出「按需创建、TTL 到期由 Vault 撤销」的账号；`default_ttl`/`max_ttl` 控制上限；static role 则是轮换固定账号。**KV 没有 lease**——「网站密码」这类静态值放 KV 只能靠 wrapping/短 token 控制读取面，不能靠自动过期。
3. **撤销粒度**：单 lease `vault lease revoke`、按前缀 `revoke-prefix`、按 token 撤销其子 lease；到期自动 revoke；「If Vault cannot revoke the lease, the lease could eventually become an irrevocable lease」——**撤销失败是一等公民**，必须有对账任务。
4. **response wrapping**：把响应塞进 cubbyhole，返回一个 **single-use** token；`unwrap` 一次即销毁；可检测拦截/篡改；wrapping token 的 TTL 受限于原 token TTL。语义是「**传输中不暴露 + 单方取用 + 可取用即安全事件**」，不是「值加密存储」。
5. **策略引擎**：默认 deny；`capabilities`（create/read/update/patch/delete/list/sudo/recover/**deny**）；**最具体路径优先**；同一 pattern 在多策略中出现则**并集**；显式 `deny` 优先于 allow，且大小写变体也 deny；`allowed_parameters` 可限定某路径只接受固定参数/枚举值。
6. **AppRole**：`role_id` + `secret_id`（`secret_id_ttl`、`secret_id_num_uses`）→ token（`token_ttl`、`token_max_ttl`、`token_type=batch`）。示例值 `secret_id_ttl=10m`、`token_ttl=20m`、`token_max_ttl=30m`、`secret_id_num_uses=40`——**分钟级、次数受限**是官方示例的默认画风。
7. **审计可用性耦合**：`if you have audit devices enabled and Vault cannot log information to at least one of the enabled devices, Vault refuses to service the corresponding API request`；默认只写 HMAC-SHA256（可 `hmac_accessor=false` 关）；file/syslog/socket 三种；建议至少两个 device。
8. **单机形态**：integrated storage（Raft）单节点即可跑；启动是 **sealed**，默认 Shamir 需要阈值份 unseal key 才能解封；重启后要重新 unseal（auto-unseal 需外部 KMS）。
9. **OpenBao**：Vault 的开源 fork（OpenSSF 项目），README 明确保留 leasing/renewal/revocation 与 plugin 体系；对本调研的意义是「同一套语义有可自由使用的实现」。

**可借点**

- L1 密钥库：动态凭据 + lease + 到期自动撤销的**语义**（不必上 Vault）。
- L3 token：`token_ttl`/`token_max_ttl`/`token_num_uses` + `secret_id_num_uses`；文档建议 AppRole 用 batch token；`token_num_uses` 要允许创建子 token 时需设为 0。
- L2 策略：最具体优先 + 显式 deny 优先 + `allowed_parameters`（对应「只允许 refs/heads/lane-*」这类参数约束）。
- L4：数据库类中转可直接用 dynamic role；git/AI 不适用。
- L5：审计 HMAC 化（只存 keyed hash，不存值）；审计失败与签发失败的耦合要**弱化**。

**不可借/不适用**

- 单人 + 单机常驻 Vault：新增一个必须 unseal、必须备份、必须监控的关键服务；成本与收益不匹配（除非 broker 要管理的凭据类型/数量上一个量级）。
- KV 不能给「网站密码」自动过期；dynamic secret 也不覆盖「网站账号」。
- 审计「写不进去就拒服务」在单机上会把磁盘故障放大成全站故障。
- Vault 策略只覆盖 Vault 自己的路径，不覆盖「git ref / 模型名 / HTTP 方法」；这些约束要 broker 自己实现。

---

### 2.4 GitHub App installation token：1h、权限子集、可吊销（类目 3，加深）

**来源**：`https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app`、`.../generating-a-json-web-token-jwt-for-a-github-app`、`https://docs.github.com/en/rest/apps/installations`（Delete an installation access token）。

**4731 已写**：JWT→installation token、`repositories`/`permissions` 可收窄、1h、revoke installation。
**本次新增（字段级）**：

1. **权限只能取子集**：`The installation access token cannot be granted permissions that the app was not granted.` 未指定 `permissions` 时拿 app 的全部权限——**默认是宽的**，必须显式传。
2. **仓库上限 500**：`You can list up to 500 repositories.` 超过要分批或用 `repository_ids`。
3. **JWT 约束**：RS256；`exp` 不超过未来 10 分钟；`iat` 建议回拨 60s 抗时钟漂移。
4. **单 token 吊销端点**：`DELETE /installation/token`，用该 token 自身认证，返回 **204**；这是「lane 结束立即失效」的可靠手段，不必等 1h。
5. **1h 是硬上限**：文档没有「可续期」参数；要延长只能重新 mint（需要 App 私钥，只能在控制面）。
6. **2026-04-27 起 stateless 新格式** `ghs_APPID_JWT`：文档提醒「不要假设 token 恰好 40 字符」。**不要对 token 长度/前缀做校验**，只当不透明 bearer。
7. **token 是 bearer**：文档未提供来源 IP/设备绑定；拿到即可用——所以「投递到 lane」等于「lane 内任何代码可用」。

**可借点**

- L3 token：短、窄、可吊销、**签发时才收窄**（不是使用时再判断）。
- L4 git 中转：控制面持有 App 私钥，按「repo + 权限子集」mint，broker 侧使用，lane 不见 token（首选）；若必须给 lane，则 1h + 用后 `DELETE /installation/token`。
- L5：mint/revoke 都记审计（谁、哪个 installation、哪些 repo、什么权限）。

**不可借/不适用**

- 不能把「1h」当「24h lane 的安全窗口」；必须按操作 mint。
- stateless 格式提醒我们：**任何对凭据形态的假设都会过期**；broker 内部不要把 token 当可解析结构。
- installation token 仍可对「该 installation 的全部授权 repo」操作（除非每次 mint 时收窄 `repositories`），所以「按 repo 收窄」必须每次显式传。

---

### 2.5 FINOS GitProxy：push 拦截链（类目 3，新增）

**来源**：`https://github.com/finos/git-proxy`、`https://git-proxy.finos.org/docs/architecture`。

**核实到的机制**

1. **位置**：GitProxy 是「开发者与 Git host 之间」的代理；客户端 **authenticate to GitProxy, not to Git**（架构页原文），GitProxy 再把 push 转给真实远端。
2. **三种 action chain**：push / pull / fetch；push 链默认**阻止**（`blocks push by default`），处理器包括 `parseAction`、`checkRepoInAuthorisedList`、`checkCommitMessages`、`checkUserPushPermission`、`pullRemote`、`writePack`、`preReceive`、`blockForAuth`。
3. **审批是「二次 push」**：第一次 push 被接住 → 进入 pending → 审批人（UI，需过 attestation 问卷）批准 → **用户再 push 一次**才真正写到远端；拒绝则标记 rejected，改完再来。
4. **凭据归属**：`checkUserPushPermission` 校验的是「pusher resolved from the push credential」——**GitProxy 用的是客户端自己的 push 凭据**，它并不持有上游写凭据。它是「拦截 + 审批」，不是「凭据保管」。
5. **审计**：每个 processor 执行完写 DB（action + 全部步骤），有 UI 可查。
6. **传输**：HTTP/HTTPS 与 SSH 都支持（SSH 走 agent forwarding）；auth 方式 Local/AD/OIDC；有 `proxy.config.json` 的 allowed repo / commit 规则。
7. **不是为「lane 无凭据」设计**：lane 仍要持有「能 push 到 GitProxy 的凭据」，只是不能直接 push 到 GitHub。

**可借点**

- L4 git 中转：**协议感知的拦截点**（parse → authorize → writePack → preReceive）比通用 HTTP 代理正确；`preReceive` 对应 git 的 pre-receive 语义。
- L2 策略：allowed repo + commit message 规则 + 用户 push 权限，三层都可映射到「lane 标签 + 目标 repo/ref + 内容规则」。
- L5：每一步落审计（谁、哪个 repo、哪个 ref、过了哪些 processor、结果）。

**不可借/不适用**

- Node/Express + DB + Web UI + 人工审批：对「预授权、零人工」的我们是反向的（我们要自动判定，不要 pending 队列）。
- 它不保管上游凭据；我们要的是「broker 持有 GitHub App 私钥 + 代 push」，这点必须自己写。
- SSH + agent forwarding 会把「转发任意签名」的能力带进来，不适合 lane。

---

### 2.6 git 原语：`http-backend` / `update` hook / `bundle`（类目 3，新增）

**来源**：`https://git-scm.com/docs/git-http-backend`、`https://git-scm.com/docs/githooks`、`https://git-scm.com/docs/git-bundle`；对照 `https://docs.gitlab.com/user/project/repository/branches/protected/`。

**核实到的机制**

1. **`git http-backend` 是 CGI**：Web 服务器把请求转成 CGI 环境变量；**默认只开 `upload-pack`**；只有请求被认证后，才允许 `receive-pack`；`http.receivepack` 为 false 时对匿名禁用、对认证用户启用；`GIT_HTTP_EXPORT_ALL` 控制是否导出所有仓。**认证是 Web 服务器的事**，它自己不做用户体系。
2. **`update` hook 是逐 ref 的闸门**：参数是 `ref` + `old-oid` + `new-oid`；**非零退出即拒绝该 ref 更新**；可用 `git rev-list` 判断是否 fast-forward，也可只允许特定前缀（如 `refs/heads/lane-*`）。`pre-receive` 是整批一次，`post-receive` 是事后。
3. **`git bundle` 只读不写**：原文 `There's no corresponding "write" support, i.e. a git push into a bundle is not supported.` 但可以 `clone/fetch/ls-remote` 一个 bundle；bundle 里带 ref 名（`HEAD`、`refs/heads/x`）。**这给了一个「lane 只能交对象、不能决定远端 ref」的天然容器**。
4. **protected branch 的产品语义**：allowed-to-push/merge、force push 开关、通配符分支名、deploy key 例外——与 `update` hook 是同一层（服务端逐 ref），不是客户端 hook。

**可借点**

- L4 git 中转：**最小实现 = 一个只做 smart HTTP 的 reverse proxy + 服务端 `update` hook**。broker 在 `receive-pack` 前认证 lane（capability token），在 `update` 里按「lane 前缀 + fast-forward + 禁 force」拒绝。
- L3：lane 的 push 目标是 `broker/lane-<id>.git`，而不是 GitHub；broker 再把 `refs/heads/lane-*` 推到上游（用自己的 App token）。**lane 永远不知道上游 URL/凭据。**
- L1/L5：bundle 可作为「lane 交付物」：lane `git bundle create` 到共享盘，控制面校验后 `fetch` 再 push；bundle 不可 push，天然防「lane 直接改远端 ref」。

**不可借/不适用**

- `http-backend` 的认证很粗（HTTP 层），不能表达「ref 级」；必须配 hook。
- 自建裸仓 + hook 需要控制面有可写磁盘与 git 二进制；单机可行，但要处理并发 push 的锁与 GC。
- bundle 方案是「异步交付」，不适合需要 lane 内 `git push` 即时反馈的工作流（可作为 fallback）。

---

### 2.7 LiteLLM 虚拟 key（+ newapi 对照）（类目 4，新增）

**来源**：`https://docs.litellm.ai/docs/proxy/virtual_keys.md`、`https://docs.litellm.ai/docs/proxy/deleted_keys_teams.md`；本地 `newapi` 源码 `/work/newapi-upstream-gap-20261214/model/token.go`、`middleware/auth.go`（commit `eb34206a`，只读，未读取任何配置/凭据）。

**核实到的机制（LiteLLM）**

1. **签发即收窄**：`POST /key/generate` 支持 `models`（模型 allowlist）、`duration`/`expires`（寿命）、`max_budget`/`budget_duration`、`rpm_limit`/`tpm_limit`、`allowed_ips`、`metadata`、`auto_rotate`/`rotation_interval`。
2. **策略钩子**：`default_key_generate_params`、`upperbound_key_generate_params`（管理员设上限）、`custom_key_generate` / `custom_key_update` / `custom_key_policy`。文档明确警告：**只挂 `custom_key_generate` 时，`/key/update` 可把合规 key 改成不合规**（例如删掉过期时间）；要覆盖 generate+update+regenerate 必须用 `custom_key_policy`。
3. **失效手段**：`/key/block` / `/key/unblock`（立即禁用/恢复）；删除后进「Deleted Keys & Teams」审计（记录删除时间、操作者、删除时 spend/budget）。
4. **轮换**：`auto_rotate` + `rotation_interval`，有 grace period（旧 key 在新 key 生效后仍可用一段时间）；`LITELLM_KEY_ROTATION_GRACE_PERIOD` 可配，空=立即吊销。
5. **spend 归属**：`/key/info` 返回 key 的 spend；预算按 key/team/user 继承（文档有 inheritance 专页）。
6. **无 DB 模式不支持虚拟 key**：单容器无库时只有 master key 可用，虚拟 key/预算/花费追踪都不可用——**虚拟 key 的代价是一个 Postgres**。

**对照：本地 newapi 源码（第一手）**

- `model.Token` 字段：`Key`、`Status`、`ExpiredTime`（`-1` = 永不过期）、`RemainQuota`/`UnlimitedQuota`、`ModelLimitsEnabled`/`ModelLimits`、`AllowIps`、`Group`、`UsedQuota`、`AccessedTime`、`AutoGroups`。
- 校验顺序（`ValidateUserToken`）：status（enabled/exhausted/expired）→ `ExpiredTime != -1 && < now` → `!UnlimitedQuota && RemainQuota <= 0`；**每次请求都查**。
- `middleware/auth.go`：从 `Authorization: Bearer` 取 key（也接受裸 `sk-`），按 `GetIpLimits()` 校验来源 IP，按 `token_model_limit` 限制模型。
- `GetFullKey()` 直接返回 `token.Key`：**虚拟 key 在库中是原值**（用于再次展示/复制）。这意味着「库被读」=「所有虚拟 key 泄露」，与「真实上游 key 加密存」是两回事。

**可借点**

- L3 token：per-lane 虚拟 key = `models` + `duration` + `max_budget` + `rpm` + 可选 `allowed_ips`；**TTL 与预算同时约束**，比单一 TTL 更贴合「成本敏感」。
- L2 策略：`upperbound_key_generate_params` 是「预授权上限」的现成语义；`custom_key_policy` 的教训（update 也要过策略）必须抄。
- L5：按 key 记账 + 删除审计（删除时冻结 spend/budget 快照）。
- L4 AI 中转：直接跑 LiteLLM 或复用 newapi 的 token 模型；lane 只拿虚拟 key，上游 key 留在网关。

**不可借/不适用**

- `allowed_ips` 对 Colab/Kaggle **基本无效**：出口 IP 不固定且可能共享；应改用 TTL + 预算 + 模型 allowlist。
- 虚拟 key 在库中原值存储：broker 若自建，应存 hash + 前缀（可检索），而不是原值；newapi 的做法不能照抄到「更高价值的真实凭据」上。
- LiteLLM 的 Postgres 依赖与「无库即无虚拟 key」：单机可接受，但要把 DB 备份纳入 broker 的 L1。
- 它只管 AI 模型，不管 git/网站；跨类目统一要靠外层 broker。

---

### 2.8 macaroons + Biscuit：capability token 的两种取舍（类目 5，新增）

**来源**：`https://theory.stanford.edu/~ataly/Papers/macaroons.pdf`（PDF 抽文本）、`https://github.com/rescrv/libmacaroons`（README）、`https://doc.biscuitsec.org/`、`https://github.com/biscuit-auth/biscuit/blob/main/SPECIFICATIONS.md`。

**核实到的机制（macaroons）**

1. **HMAC 链式签名 + 追加 caveat**：持有者只能**追加** caveat（衰减），不能删除；验证方用 root key 重算链。
2. **third-party caveat**：把「某第三方断言」嵌进来，验证时需要该第三方的 discharge macaroon；用于「去中心化授权/撤销检查」。
3. **验证是本地计算**：不需要回中心；文档示例里时间 caveat 由 verifier 自己实现（`V.check` 传时间谓词）。
4. **撤销没有内建机制**：论文原文把撤销归为四类策略——短寿命、新鲜性约束、外部权威状态（吊销列表/epoch）、拆分凭据；并明确「macaroons excel at all four」但**都需要外部配合**。**不要指望 macaroon 自带吊销。**

**核实到的机制（Biscuit）**

1. **公钥体系 + 离线衰减**：root 公钥可验证；衰减用临时密钥对，追加 block；`sealed` 版本**禁止再衰减**。
2. **block 结构**：authority block（权利）+ 后续 block（只能加 checks，收紧）；每个 block 有 **revocation id**（block 签名的标识），撤销检查是「token 的任一 revocation id 在吊销列表里 → 拒」。
3. **Datalog**：facts/rules/checks；authorizer 注入请求事实（time、resource、operation、source IP 等），策略按顺序匹配，**第一条命中的 policy 决定 allow/deny**。
4. **能力**：`check if time($t), $t <= 2026-12-14T00:00:00Z`、`check if resource($r), $r.starts_with("repo:org/")` 这类约束可写在 token 里；校验方不需要联系签发方。

**可借点**

- L3 token：**「签发时固化 scope + 只能收紧」**是核心；如果未来出现「lane 派生 sub-lane」的需求，Biscuit 的 append-only block 是正确形状（父 lane 给子 lane 一个更窄的 token，不需要回控制面）。
- L2 策略：Biscuit 的 authorizer 事实（time/source/resource/operation）+ 顺序策略，可直接映射到「(lane, secret, repo/ref, model, host/method, ttl)」元组。
- L5：revocation id 列表 = 可对账的吊销面（比「删 DB 行」更可审计）。

**不可借/不适用**

- 单控制面 + 在线校验：**不需要离线验证**，引入 Datalog 只是增加实现/调试成本。
- macaroon 的 root key 必须在验证方；多服务共享 root key 会扩大泄露面。
- 两者都**不解决**「lane 内明文」：token 本身是 bearer，lane 拿到就能用；它们约束的是「能用在哪」，不是「能不能被偷」。
- 撤销仍需在线列表/短 TTL；「离线」与「即时吊销」不可兼得。

---

### 2.9 浏览器会话/密码库代填（类目 6，新增）

**来源**：`https://playwright.dev/docs/auth`、`https://github.com/steel-dev/steel-browser`、`https://github.com/browser-use/browser-use`、`https://bitwarden.com/help/cli/`、`https://github.com/dani-garcia/vaultwarden`。

**核实到的机制**

1. **Playwright `storageState`**：把 cookies + localStorage 导出为 JSON（**IndexedDB 默认不含**，需 `storageState({ indexedDB: true })` 显式开启），`browser.newContext({ storageState })` 复用已登录态；文档警告 state 文件含可冒充你的敏感 cookie/header、「delete the stored state when it expires」；**不处理 CAPTCHA/2FA**（文档未提供）。
2. **Steel**：开源浏览器 API，`/sessions` 可创建/重置 browser state；支持 proxy chain（IP 轮换）、stealth/指纹；README 原文「Ports 3000 and 9223 have no authentication. Don't expose them to the public internet」；自述 public beta。
3. **browser-use**：Python agent + CDP；`sensitive_data` 可按域名限定「哪些值只对哪些域可见」（`{'https://*.example.com': {'password': ...}}`），输出/trace 里会被 redact；README 明确「Not a sandbox: model-written Python can read the value」，且本地 `Browser('chromium')` 会在 `127.0.0.1` 开**无认证调试端口**——同机其他本地用户可 attach 到浏览器与其登录态（共享 `/work` 的 root 场景尤其相关）；云端版提供 stealth/CAPTCHA solving/住宅代理，**这些是付费托管能力，不在本地 OSS 路径**；judge 有 `bot_block_or_captcha_detected` 字段。
4. **Bitwarden CLI**：`bw unlock` 出 session key（`BW_SESSION`），后续命令凭它；`bw login --apikey` 用 personal API key（≠ master password）；`bw serve` 默认在 **localhost:8087** 起 REST，文档未给 token 鉴权、安全假设就是「只绑 localhost」，并警告 `--hostname all` 会让网络上任何机器都能调 API；2FA 支持 authenticator/email/YubiKey，**FIDO2/Duo 不支持**（官方建议这类账号改用 `--apikey`）；org 的 trusted-device 用户不能用 CLI。
5. **Vaultwarden**：Bitwarden 兼容的自托管服务端（Rust），给「密码库放自己机器」提供可能；客户端仍是 Bitwarden 系。

**可借点**

- L4 网站中转：**控制面跑浏览器**（Playwright/Steel），lane 只发「URL + 选择器 + 动作」的意图；cookie/密码永不出控制面。
- L2 策略：按域名 + 动作（read/fill/submit）授权；`sensitive_data` 的 domain 绑定是「值只对该域可见」的最小语义。
- L1：密码库（Vaultwarden/Bitwarden）作为「静态网站密码」的存储；`bw serve` 只绑 localhost + 只对控制面进程开放。
- L5：每次 fill/submit 记「哪个账号、哪个域、什么动作」，不记值。

**不可借/不适用**

- `storageState` 文件 = 会话凭据；放进 lane 共享盘（root 可读）等于泄露。**只能在控制面内存/临时目录，且用完即删。**
- Steel 的 3000/9223 端口无鉴权 + browser-use 明说「不是 sandbox」：**不能把远程浏览器当隔离边界**；必须网络隔离 + 仅控制面可达。
- CAPTCHA/2FA/IP 绑定是产品能力，不是 OSS 能自动解决的：要么人工在控制面过一次，要么接受「部分站点不可自动化」。
- `bw serve` 的鉴权模型就是「只绑 localhost」（文档未提供 token）；在同机多进程/root 场景等于无保护；session key 在环境变量里也会被同 UID 读到。
- 「代理填充」不能解决「填完之后页面能做什么」：登录后的操作仍需动作 allowlist，否则是另一个混淆代理。

---

### 2.10 SOPS + age：只解决静态（类目 7，加深）

**来源**：`https://getsops.io/docs/`、`https://getsops.io/docs/security/`、`https://getsops.io/docs/usage/key-management/`、`https://getsops.io/docs/usage/key-groups/`、`https://github.com/FiloSottile/age`。

**4731 已写**：文件级信封、KMS/age/PGP、只防静态、lane 内解密即失效。
**本次新增**：

1. **数据密钥与主密钥分离**：每个文件一个 data key（AES256_GCM 加密各 value），data key 再由 KMS/PGP/age 包裹；`sops rotate` 只换 data key，`sops updatekeys` 换 recipient。
2. **key groups / Shamir**：可要求「多个主密钥中的 N 个」才能解，适合「控制面 + 离线备份」双人/双因子场景。
3. **轮换顺序有坑**：加新主密钥 → 确认可解 → 再移除旧主密钥 → `sops rotate`；顺序反了会把自己锁在外面（文档的 rotation 页明确）。
4. **威胁模型写得很直白**：KMS 凭据被偷、PGP 私钥被偷、RSA 因子分解、弱 AES——**它不防「解密端被攻破」**。
5. **age**：`age-keygen` 出公私钥、`age -d -i key`；无配置、无 agent；私钥文件就是唯一凭据。

**可借点**

- L1：broker 的「静态备份/离线导出」用 SOPS+age；主密钥放控制面独立路径（0600）+ 离线副本。
- L5：`updatekeys`/`rotate` 作为「凭据轮换」的审计事件。

**不可借/不适用**

- 对「lane 内明文」零缓解：解密私钥若进 lane，锁和钥匙一起给。
- 不适合做「运行时下发」：每次解密都要主密钥；没有 lease/撤销语义。
- key groups 的 Shamir 对单人是负担；单人场景一个 age key + 离线备份足够。

---

### 2.11 mitmproxy（作为 #1 的自建载体，不计入主调研）

**来源**：`https://docs.mitmproxy.org/stable/addons/overview/`、`/concepts/certificates/`、`/howto/transparent/`。

- addon 事件模型可写「请求前改 header / 响应后回填」；`mitmproxy-ca.pem` 需装到客户端；on-the-fly 为每个 host 签证书；transparent 模式靠 iptables/pf 或 WireGuard 把流量导入。
- **价值**：如果自建占位符代理，mitmproxy 是最短路径（addon 里做「host allowlist + 替换 + 回填」）。
- **边界**：CA 必须被 lane 信任（root 可写系统信任库 → 可行；CA 私钥只在代理侧，lane 只拿证书）；transparent 需要网络控制权（Colab 没有），只能显式 `HTTP_PROXY`/`HTTPS_PROXY`，客户端可绕过。
- **不借用**：不要把 mitmproxy 当「安全边界」；它只是替换引擎，授权/审计仍在 broker。

---

## 3. 跨项对照（选型用）

| 机制 | lane 内会出现什么 | 需要 lane 改配置/信任 CA | 控制面依赖 | 撤销粒度 | 对「临时租约/无稳定身份」 | 单机成本 |
|------|-------------------|--------------------------|------------|----------|---------------------------|----------|
| Daytona 占位符代理 | 占位符（无值） | 要（信任代理 CA；h2 降级） | 代理进程 + 上游网络 | 按 secret/host（替换面） | 不依赖身份，靠「值不可用」 | 中（TLS 终结 + CA 分发） |
| CyberArk Secretless | 无（连接由 broker 建） | 要（改连接串/端口） | broker + secret provider | 按连接/凭据 | 不依赖身份，靠「不可达」 | 高（每协议 connector） |
| Vault/OpenBao | token（可短至分钟） | 要（地址/认证） | Vault + 存储 + unseal | lease/token/prefix | 不依赖身份，靠 TTL | 高（常驻 + 运维） |
| GitHub App token | 1h bearer（若直投） | 否（git 原生） | App 私钥 + mint 服务 | 单 token（DELETE）/installation | 不依赖身份 | 低（无状态） |
| FINOS GitProxy | 代理凭据（仍可 push 到代理） | 要（remote 改代理） | Node + DB + UI | 按 push/审批 | 不依赖身份 | 中高（DB+UI+审批） |
| git http-backend + hook | capability token | 要（remote 改 broker） | 裸仓 + git + hook | 按 ref（update hook） | 不依赖身份 | 低（git 自带） |
| LiteLLM 虚拟 key | 虚拟 key（可用） | 要（base_url 改网关） | 网关 + Postgres | 按 key（block/过期） | 不依赖身份，靠 TTL+预算 | 中（DB） |
| macaroons/Biscuit | capability token（可用） | 要（验证方） | 签发方 + root key/公钥 | 吊销列表/短 TTL | 不依赖身份（可离线） | 低（库） |
| 控制面浏览器 | 意图（无 cookie） | 要（改调用方式） | 浏览器 + 密码库 | 按会话/动作 | 不依赖身份 | 中（浏览器常驻） |
| SOPS+age | 无（静态） | 否 | 主密钥 | 换 recipient | 无关 | 极低 |

**读法**：前三列决定「lane 被攻破时能偷到什么」；后三列决定「我们运维得起吗」。唯一同时满足「lane 无值 + 单机低成本 + 不依赖稳定身份」的组合是：**git = broker 代 push（App token 在 broker 侧）；AI = 虚拟 key；通用 API = 占位符代理；网站 = 控制面浏览器**。

---

## 4. 映射到分层：每层借什么、谁来做

| 层 | 职责 | 借用对象 | 落地要点 | 不要借 |
|----|------|----------|----------|--------|
| L1 密钥库 | 真实凭据的存储/加密/轮换 | Vault 的 lease 语义（不必上 Vault）、SOPS+age 的静态加密、GitHub App 私钥 custody | 控制面单机 + 磁盘加密；真实值只进 broker 进程内存；备份用 age；轮换按「加新→验→删旧→rotate」 | Vault 常驻、KV 当动态、把解密私钥下发 |
| L2 策略（预授权） | 启动前判定，请求时零人工 | GitHub App 的「签发时收窄」、Vault 的「最具体优先 + 显式 deny + allowed_parameters」、LiteLLM 的 upperbound + policy-on-update | 策略元组 `(lane, secret, scope, ttl, budget, max_uses)`；**update/续期也要过策略**；默认拒绝，显式 allow | 「默认同意」= 无策略；只在校验时判断、签发时不管 |
| L3 capability token | lane 拿什么来换服务 | Biscuit 的「只能收紧」、Vault 的 ttl/max_ttl/num_uses、GitHub 的「1h 硬上限」 | 不透明随机 token + DB 查（首选）；若需 sub-lane 派生再用 Biscuit；token 里不放真实值 | 离线 Datalog、root key 下发、长寿命 bearer |
| L4 中转 | 四类协议的实际执行 | git：http-backend+update hook / GitProxy 链；AI：LiteLLM；通用：Daytona 占位符；网站：Playwright/Steel | git 必须协议感知 + ref 钉死；通用代理要 host+method+path 三元 allowlist；网站只发意图 | 通用 HTTP 代理承载 git；把 allowlist 当 egress 管控；把远程浏览器当 sandbox |
| L5 审计/结算 | 谁在何时用了什么、花了多少 | Vault 的 HMAC 审计、LiteLLM 的 spend/删除快照、GitProxy 的 processor 链审计 | 事件含 `lane/secret/scope/ttl/result`，不含值；审计失败不阻断已签发；按 lane 聚合成本 | 「写不进审计就拒服务」、记录明文、只记成功不记拒绝 |

---

## 5. 四类中转的具体裁决

| 类目 | 推荐形态 | lane 侧 | broker 侧 | 关键约束（来自上文） |
|------|----------|---------|-----------|----------------------|
| git | **协议感知代 push**（首选）；daytona 式占位符代理（次选）；bundle 交付（兜底） | `remote = broker/lane-<id>.git` + capability token；或占位符当 Basic 密码 | 持有 App 私钥；mint 时钉 repo + `permissions`；`update` hook 只放 `refs/heads/lane-*` 且 fast-forward；push 完 `DELETE /installation/token` | 1h 硬上限；host allowlist 不防「同 host 任意 repo/ref」；`update` hook 是唯一逐 ref 闸门 |
| AI | **per-lane 虚拟 key**（LiteLLM 或复用 newapi token 模型） | `base_url = broker`；key 只在内存 | 真实上游 key 只在网关；key 绑 `models`+`duration`+`max_budget`+`rpm` | 虚拟 key 是 bearer；`allowed_ips` 对临时 IP 无效；无 DB 则虚拟 key 不可用 |
| 通用 API | **占位符 + 出站 TLS 代理**（自建，mitmproxy addon 最短路径） | 占位符（无值）；信任代理 CA；h1 客户端 | host+method+path allowlist；替换/回填；审计按 secret 名 | allowlist 不阻断流量；1MiB/端口/h2/pinning 边界；不能防「允许域内混淆代理」→ 必须加 method/path |
| 网站账号 | **控制面浏览器代操作** | 只发「URL + 动作」意图（capability token 限定域/动作） | Playwright/Steel 常驻；密码库（Vaultwarden/Bitwarden）只对控制面进程开放；CAPTCHA/2FA 人工过 | cookie/密码绝不进 lane；远程浏览器不是 sandbox；登录后动作仍需 allowlist；IP 绑定靠控制面出口 |

**一条必须写死的判定**：四类里只有 git 和通用 API 适合「代理注入」；AI 适合「虚拟 key」；网站必须「代操作」。把网站也做成 header 注入代理（把 cookie 注入请求）等于把会话交给 lane，**不满足「真实凭据不进不可信执行端」**。

---

## 6. TTL / 续期 / 结算撤销

### 6.1 建议默认值（按类目）

| 类目 | 默认 TTL | 硬上限 | 续期 | 结算时撤销 | 依据 |
|------|----------|--------|------|------------|------|
| git（broker 侧 App token） | 按操作 mint，单次 push 批量 | **1h（GitHub 硬上限）** | 不续；需要再 mint | `DELETE /installation/token`（204） | GitHub 文档 |
| lane 的 broker capability token | 30–60m | 租约上限 | 可续 1 次（从 now 起算） | 删 DB 行/加入吊销列表 | Vault lease 语义（increment from current time） |
| AI 虚拟 key | 2h | 租约上限（可到 24h，但不建议） | 滑动续期，每次重算预算 | `/key/block`（删除后进审计） | LiteLLM block + 删除审计 |
| 通用 API 占位符 | 15–30m | 1h | 不续，一次一换 | 从代理替换表移除 | Daytona detach 秒级生效 |
| 网站会话 | 10–15m | 30m | 不续 | 关闭浏览器 context + 删 storageState | Playwright 文档「delete when expired」 |
| Vault token（若引入） | 20m | 30m | 可续至 max_ttl | `vault token revoke` / lease revoke | AppRole 示例值 |

### 6.2 对「24h」的裁决

- 24h 应作为**租约上限**，不是默认 TTL。默认按上表；只有「长任务 + 低风险类目（只读模型调用）」才允许滑到 24h。
- **滑动续期必须 anchored at now**：`new_expiry = now + increment`，且用返回值校正；不能 `old_expiry + increment`（Vault 文档明确 increment 不是加在旧 TTL 末尾）。
- **结算撤销优先于 TTL**：lane 进入 done/blocked 时，broker 主动 revoke（git token、AI key、代理替换表、浏览器 context），TTL 只是兜底。撤销失败要进对账队列（Vault 的「irrevocable lease」教训）。
- **成本敏感**：AI key 的 `max_budget` 应在签发时按「预计 token 数 × 单价 × 1.2」算死，续期时按剩余预算收紧；不要给 `unlimited_quota`。

### 6.3 策略预授权的判定式

预授权 = 启动前对以下元组做一次判定，结果写进 capability token/DB；请求时只做「token 有效 + scope 匹配」，**不再问人**：

```
(lane_id, secret_ref, scope{repo, ref_pattern, models, budget, hosts, methods, paths},
 ttl, max_uses, issued_by, policy_version)
```

- 判定必须**默认拒绝**；allow 要显式（Vault 的 deny-by-default）。
- 同一 pattern 的组合取**并集**会放大权限，所以要有**显式 deny 优先**（Vault 的 deny capability）。
- **续期/更新要重新过策略**（LiteLLM 的 `custom_key_update` 教训），否则「先合规签发、再改成不合规」。
- 参数级约束（如 `ref_pattern = refs/heads/lane-*`、`models = [whitelist]`）应写进 token 或 broker 的校验器，而不是只写在文档里（Vault `allowed_parameters` 的形态）。

---

## 7. 优先级与最小验证

| 优先级 | 做什么 | 为什么先做 | 最小验证（半天内） | 风险 |
|--------|--------|------------|--------------------|------|
| **P0** | git：broker 代 push（App 私钥在控制面，mint 时钉 repo+permissions，`update` hook 钉 ref，用后 DELETE） | 直接消除「lane 内有 git 凭据」；1h 硬上限 + 可吊销；git 原生 | 本地裸仓 + `git http-backend` + `update` hook 拒非 `lane-*`/force；用假 token 跑通 clone/push | 需要控制面有可写裸仓与公网可达（或 relay）；并发 push 锁 |
| **P0** | AI：per-lane 虚拟 key（models+duration+max_budget+rpm） | 现成（LiteLLM/newapi）；成本可控；lane 只拿可废 key | 起 LiteLLM（或 newapi），生成 2h key，验证过期/超额/模型越界都被拒 | Postgres 依赖；key 原值存库（自建要改 hash） |
| **P1** | 通用 API：占位符 + 出站代理（host+method+path allowlist；替换/回填） | 覆盖「非 git 的 HTTP API」；lane 无值 | mitmproxy addon：`Authorization: Bearer dtn_secret_x` → 仅对 `api.example.com` + `GET /v1/*` 替换；验证其他 host/method 原样 | CA 分发；h2/1MiB/端口边界；Colab 可绕过代理（值不可用兜底） |
| **P1** | capability token：不透明随机 + DB（ttl/max_uses/scope）+ 结算撤销 | 统一四类中转的「lane 拿什么」；比 JWT/Biscuit 简单 | 签发/校验/撤销/过期四个单测；scope 不匹配拒绝 | DB 单点；token 泄露=窗口内可用（靠 TTL/撤销） |
| **P2** | 网站：控制面浏览器 + 密码库 + 人工 2FA/CAPTCHA | 唯一能守住 cookie 的形态；但工程量大 | Playwright 在控制面登录一个测试站，lane 通过 broker 发「打开 URL/填选择器」；验证 lane 拿不到 cookie | 站点反自动化；2FA 人工；IP 绑定；浏览器不是 sandbox |
| **P2** | 审计/结算：事件表 + 按 lane 聚合 + 撤销对账 | 没有它，前三项无法证明「没泄露」 | 每次签发/使用/撤销写一行（不含值）；日结对账 | 审计失败不能阻断服务（弱化 Vault 语义） |
| **P3** | Vault/OpenBao 引入 | 只有凭据类型/数量上一个量级才值得 | 不验证；先记录触发条件 | 常驻 + unseal + 备份 + 审计可用性 |
| **P3** | Biscuit 派生 / SOPS key groups | 只有「sub-lane 派生」「多人共管」才需要 | 不验证 | 过度工程 |

**排序理由**：P0 两项都能在「不改 lane 代码」的前提下把真实凭据移出执行端（git 改 remote、AI 改 base_url），且都有现成开源件；P1 的通用代理是覆盖面补充，但边界多、收益低于 git/AI；网站类目收益高但成本/不确定性最高，放 P2。

---

## 8. 不借用清单（汇总）

| 项目 | 明确不借 | 原因 |
|------|----------|------|
| Daytona | 托管服务、仓库已停维护；allowlist 当 egress；h2/pinning/1MiB 边界 | 只借「占位符 + 替换 + 回填」的设计 |
| CyberArk Secretless | 「无客户端认证」前提；每协议 connector；需 secret provider | 只借「连接级注入 + 不可达优先」 |
| Vault/OpenBao | 常驻 + unseal + 审计拒服务；KV 当动态；策略覆盖不到 git/AI | 只借 lease/ttl/deny/allowed_parameters 语义 |
| GitHub App | 把 1h token 直投 lane 当「安全」；假设 token 40 字符 | 优先 broker 侧使用；直投必须用后 DELETE |
| FINOS GitProxy | Node+DB+UI+pending 审批；SSH agent forwarding | 只借 processor 链与审计 |
| git 原语 | 用 `http-backend` 的粗认证当 ref 策略；bundle 当实时 push | 只借 `update` hook 与「bundle 不可 push」 |
| LiteLLM | `allowed_ips` 对临时 IP；`unlimited_quota`；key 原值存库照抄 | 只借 models/duration/budget/rpm + policy-on-update |
| macaroons/Biscuit | 离线 Datalog、root key 下发、把 capability 当「防泄露」 | 只借「签发固化 + 只能收紧」 |
| 浏览器类 | storageState 进 lane；把 Steel/browser-use 当 sandbox；`bw serve` 当多进程安全 API | 只借「控制面代操作 + 域名/动作 allowlist」 |
| SOPS/age | 当运行时下发；解密私钥进 lane；单人上 Shamir | 只借静态备份/轮换顺序 |
| mitmproxy | 当安全边界；transparent 依赖网络控制权 | 只当代替换引擎 |

---

## 9. 未核实清单（不猜）

1. **Google macaroons 官方 README**：`https://github.com/google/macaroons` 返回 404（2026-12-13）；本文 macaroon 结论来自论文 PDF 与 `rescrv/libmacaroons` README。
2. **Biscuit 撤销专页**：`https://doc.biscuitsec.org/usage/revocation-ids`、`.../reference/revocation` 返回 404；撤销结论来自 `doc.biscuitsec.org` 打印版全文（含 `Revocation id` 示例与 `revocation_ids()` API）与 `SPECIFICATIONS.md`。
3. **Gitea protected branches 文档**：`https://docs.gitea.com/...` 取到 404；本文未使用 Gitea 作为来源（GitLab protected branch 页取到）。
4. **CyberArk Secretless 细节页**：仅 README 与仓库文档树；各 connector（MySQL/PostgreSQL/SSH/HTTP Basic）的认证路径覆盖与限制未逐页核对，本文只按 README 的 connector 列表陈述，不推断「partial」。
5. **Daytona v1 与 v2 的差异**：两版页面同时在线且描述不同（v1 header-only，v2 request line+header+body）；本文以 v2 为准并标注差异，未找到官方 changelog 说明。
6. **Daytona v1 的 `hosts` 通配语义**（`*` 与 `*.example.com`）在 v2 页有说明，但 v1 页未逐条核对。
7. **Vault auto-unseal 的外部 KMS 依赖**：本文只核到「默认 Shamir 需人工 unseal」；auto-unseal 的具体配置未逐页取。
8. **OpenBao 的许可证**：README 写「OSI-approved open-source license」，未逐字核对 LICENSE 文件。
9. **Bitwarden CLI 的 `bw serve` 鉴权**：文档未提供 token 认证说明；默认只绑 localhost（`--hostname all` 的警告原文已核到）。「同机其他进程可访问」是绑定语义的直接推论，未核到明文表述。
10. **Steel 的鉴权/多租户**：README 明写 3000/9223 端口无鉴权；是否有额外的内置 token 校验未逐页核。
11. **newapi 的 `Token.Key` 是否加密存储**：源码 `GetFullKey()` 返回原值，但生产库是否额外加密（如列级加密/外部 KMS）未核；结论仅限「代码路径原值返回」。
12. **GitHub App stateless token 的吊销语义**：文档只说明格式变化与长度假设风险，未说明 `DELETE /installation/token` 对新格式是否同样生效（按端点语义应当生效，但未逐字确认）。

---

## 10. 给「内部现状 + 设计」那一路的交接问题

1. 控制面是否已有「可写裸仓 + 公网可达（或经 relay）」？没有的话，git 代 push 的最小形态只能是「bundle 交付 + 控制面解包推送」。
2. lane 的 capability token 由谁校验：broker 自己（DB 查）还是复用现有 relay 的会话身份？如果复用，token 的 scope 要能表达 repo/ref/model/host。
3. 「结算」的触发点是什么：lane 进程退出、租约到期、还是控制面收到 done？撤销失败的兜底窗口多长？
4. AI 走 LiteLLM 还是 newapi？前者现成但多一个 Postgres；后者已有 token 模型但需改「key 原值存库」与「IP allowlist」。
5. 网站类目是否在首版范围内？若在，谁来做 2FA/CAPTCHA 的人工环节（控制面 UI 还是主会话）？
6. 审计落哪里：现有控制面 DB 还是独立追加文件？审计写失败时的降级策略（拒签发 vs 本地缓冲）要先定。
7. 「默认同意」的边界：哪些类目允许无人值守自动签发（只读模型？读 API？），哪些必须 lane 启动时由控制面显式带上 scope？
