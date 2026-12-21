# 临时 lane 的 git 凭据传递：开源横向调研（LANE-GITCRED-OSS-20261214）

- 分支：`fix/lane-gitcred-oss-20261214`（从 `beta@c438324` 切出）
- 隔离目录：`/work/bridge-gitcred-oss`；会话临时目录 `/tmp/lane-gitcred-oss/`
- 核验时间：2026-12-13 16:23–16:55 UTC（宿主 `0db2d6397dcc`，`/work` 可用 107G）
- 性质：**只调研**。未改任何代码、未动部署、未重启、未合入 `beta`/`main`。
- 方法：官方文档站与上游仓库原文抓取（`curl` → 正文抽取），逐条对齐关键词后引用；未取到原文的一律进第 8 节「未核实清单」，不凭印象写。
- 凭据红线：**全程未读取任何凭据文件内容或令牌值**。对 `/work/gitcred-stage/.git-credentials` 只做了 `stat`（权限位/属主/大小/mtime），clone 时仅把该路径作为 `credential.helper` 的引用参数传入。本文不出现任何真实凭据值。

> 我们自己的约束（后文「不适合点」全部对照此基线）：
> 1. lane 跑在**临时租约**上（Colab / Kaggle kernel），中位存活几分钟到几十分钟，**无稳定身份**（实例名每次变，无 workload identity）。
> 2. **kernel 内代码完全可见**：跑在 lane 里的 agent 就是「不可信代码」本身——它既能读 env、也能读文件、也能把自己的上下文/工具输出回传。凭据只要「lane 内可读」，就等价于「可被 prompt injection 拿走」。
> 3. Colab：已有 staged 凭据（`/work/gitcred-stage/.git-credentials`，实测 `-rw------- root root`，128B）。注意我们是**以 root 运行**，权限位对同进程树不构成隔离。
> 4. Kaggle：**没有凭据写入端**，当前只能跑只读/无凭据工作；`/kaggle/input` 是 dataset 挂载面，`/kaggle/working` 产出会随 notebook 版本对外可见。
> 5. 无企业 IdP、单人运维、成本敏感。

---

## 1. 调研对象清单

| # | 类别 | 机制 / 项目 | 核验来源 |
|---|------|-------------|----------|
| 1 | CI 短命 token | GitHub Actions OIDC（`permissions: id-token: write`） | `https://docs.github.com/en/actions/concepts/security/openid-connect`；`https://docs.github.com/en/actions/reference/security/oidc` |
| 2 | CI 短命 token | `GITHUB_TOKEN`（per-job installation token） | `https://docs.github.com/en/actions/concepts/security/github_token` |
| 3 | CI 短命 token | GitHub App installation access token | `https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app` |
| 4 | CI 短命 token | GitLab CI/CD job token（`CI_JOB_TOKEN`） | `https://docs.gitlab.com/ci/jobs/ci_job_token/` |
| 5 | 沙箱凭据注入 | Daytona Secrets（placeholder + 出站代理置换） | `https://www.daytona.io/docs/en/secrets/` |
| 6 | 沙箱凭据注入 | Ona（原 Gitpod）：OIDC + org/project/user secrets + file secrets | `https://ona.com/docs/ona/configuration/oidc.md`；`.../configuration/secrets/overview.md`；`.../configuration/secrets/files.md` |
| 7 | 沙箱凭据注入 | E2B environment variables | `https://e2b.dev/docs/sandbox/environment-variables` |
| 8 | 沙箱凭据注入 | Modal Secrets | `https://modal.com/docs/guide/secrets` |
| 9 | 云开发环境 | GitHub Codespaces secrets + 平台签发 token | `https://docs.github.com/en/codespaces/managing-your-codespaces/managing-secrets-for-your-codespaces`；`https://docs.github.com/en/codespaces/reference/security-in-github-codespaces` |
| 10 | 动态密钥 | Vault AppRole + Response Wrapping | `https://developer.hashicorp.com/vault/docs/auth/approle`；`https://developer.hashicorp.com/vault/docs/concepts/response-wrapping` |
| 11 | 工作负载身份 | SPIFFE / SPIRE JWT-SVID | `https://spiffe.io/docs/latest/spiffe-specs/jwt-svid/`；`https://spiffe.io/docs/latest/spire-about/spire-concepts/` |
| 12 | credential helper 协议 | `gitcredentials(7)`、`git-credential-store`、`git-credential-cache` | `https://git-scm.com/docs/gitcredentials`；`.../git-credential-store`；`.../git-credential-cache` |
| 13 | 代理式 secrets | CyberArk Secretless Broker | `https://github.com/cyberark/secretless-broker`（README） |
| 14 | 加密分发 | SOPS（+ age） | `https://getsops.io/docs/`；`https://getsops.io/docs/security/`；`https://github.com/FiloSottile/age`（README） |
| 15 | 加密分发 | Sealed Secrets（Bitnami） | `https://github.com/bitnami-labs/sealed-secrets`（README） |
| A | 本地现状事实 | Colab `google.colab.userdata` | 源码 `https://raw.githubusercontent.com/googlecolab/colabtools/main/google/colab/userdata.py` |

---

## 2. 逐项：凭据形态 / 寿命 / scope / 撤销 / 影响半径 / 不适合点

### 2.1 GitHub Actions OIDC

- **形态**：不是预置密钥。workflow 先声明 `permissions: id-token: write`，运行时平台按 job 现签发 JWT，请求入口是两个运行时环境变量（`ACTIONS_ID_TOKEN_REQUEST_URL` 与 `ACTIONS_ID_TOKEN_REQUEST_TOKEN`，文档示例直接 `curl -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" ...&audience=...`）。
- **寿命**：JWT 只在 job 期间有效；文档原文「your cloud provider issues a short-lived access token that is **only valid for a single job**, and then automatically expires」「available **only for the duration of the job**」。
- **scope**：由 JWT 的 `sub`/`aud` 等 claim 决定；云侧预先配置 trust（role 的 OIDC trust definition），校验 claim 后才换出云短时凭据。
- **撤销**：无需逐 token 撤销——过期即失效；要收回能力就改云侧 trust 或删 workflow 权限。
- **影响半径**：**单个 job**。JWT 泄露的窗口 = 该 job 剩余时间；且它只能换「trust 允许的那一个角色」。
- **不适合点（对我们）**：这套东西的前提是「有一个会签 workload identity 的平台在跑你的代码」。Colab/Kaggle 不是 Actions/GitLab runner，我们**没有平台侧的 job 身份**，这条路的根不存在。若未来把 push 动作挪进 Actions（lane 只交 patch），它才会变成主力方案——见 5.3。

### 2.2 `GITHUB_TOKEN`（per-job installation token）

- **形态**：GitHub App installation access token，每个 job 自动创建，仓库范围内、按 workflow `permissions` 限权。
- **寿命**：job 结束即失效；GitHub-hosted runner 上限 6h（受 job 最长 6h 约束）；self-hosted 上因是 installation token 最多可刷新到 24h。
- **scope**：仅「包含该 workflow 的那个仓库」。
- **撤销**：随 job 结束自动失效；无需人工。
- **影响半径**：单仓 + 单 job 时间窗。
- **不适合点**：同上，平台绑定。但它给了一个可照搬的**形态**：*「按任务现签、按仓库限权、随任务结束失效」*——这正好是我们能自建的东西（见 5.2 的 GitHub App 路线）。

### 2.3 GitHub App installation access token（自建签发端可用）

- **形态**：App 私钥签 JWT → 换 installation token；换的时候可以用 `repositories`/`repository_ids` 指定只授权哪几个仓，用 `permissions` 指定权限子集。
- **寿命**：文档原文「The installation access token will **expire after 1 hour**」。
- **scope**：installation 被授予的仓 ∩ 请求里指定的仓；权限取请求子集。
- **撤销**：可 revoke installation（App 侧）——比 PAT 更「可整体收回」；单 token 靠 1h 到期。
- **影响半径**：1 小时 + 指定仓库 + 指定权限。对我们这种「一次 push 一个分支」的用途，够窄。
- **不适合点**：**签发端必须持有 App 私钥**——私钥只能放控制面，绝不能进 lane。于是 lane 每次都要向控制面「要一个 1h token」，这又把问题变成「控制面→lane 的一次性投递」（见 5.1/5.4）。另外 GitHub App 需要一次性注册与维护，单人运维成本低但不为零。

### 2.4 GitLab CI/CD job token

- **形态**：pipeline job 启动时生成唯一 token，注入 job 环境；job 结束后「is revoked and you cannot use the token anymore」。
- **寿命**：单个 job 的生命周期。
- **scope**：**文档明确写的坑**——「The token receives the **same access level as the user that triggered the pipeline**」；跨项目访问默认要求目标项目把来源项目加入 **job token allowlist**；权限仅在 job 运行时授予；日志中被 mask。
- **撤销**：job 结束自动 revoke。
- **影响半径**：job 窗口内，等价于「触发者的权限」——这点比 GITHUB_TOKEN 粗，泄露后能做的事取决于触发者是谁。
- **不适合点**：绑定 GitLab runner；且「等同触发者权限」这个默认语义，说明**平台侧默认往往是粗的**，不能照抄。

### 2.5 Daytona Secrets（**本次最贴合我们威胁模型的机制**）

- **形态**：组织级加密存储的 secret，sandbox 里拿到的是**占位符**（文档举例 `dtn_secret_<random_string>`）；真实值只存在于 Daytona 的出站代理里。文档原文：「Daytona injects into a sandbox's outbound HTTPS traffic **without ever placing the plaintext inside the sandbox**」「The sandbox sees the placeholder in its environment」「the plaintext value is **never present** inside the sandbox environment, file system, process arguments, and logs」。
- **置换条件**：请求头里带占位符 **且** 目标 host 命中该 secret 的 `hosts` allowlist 才替换；不命中原样转发（占位符是无害串）。
- **寿命 / scope**：secret 本身长期存在（组织级），但**可用面**由 host allowlist 决定（支持精确 host 与 `*`；文档建议「Scope tightly: list only the hosts the secret requires」）。
- **撤销**：更新/移除 secret 即改代理侧的置换表；创建时用 `hosts` 收紧。挂载 secret 只需要 `write:sandboxes` 权限——文档自己提示这是风险点，所以「unless you have a specific reason not to」都要设 allowlist。
- **影响半径**：**没有 allowlist 时等于全泄露**（文档：「A secret without an allowlist is substituted for every host」）；设了 allowlist，则即使 agent 被注入，也只能把占位符发出去，明文出不了 allowlist 之外的 host。
- **不适合点**：这是**托管服务**，我们不可能把 lane 搬进 Daytona（成本 + 我们的 lane 是 Colab/Kaggle 的免费算力）。但它的**架构**可以直接抄：`lane 内只有占位符 + 出站走一个只对 github.com 置换的代理`。这是唯一能让「kernel 代码可见」这个前提失效的设计。

### 2.6 Ona（原 Gitpod）：OIDC + 三级 secrets + file secrets

- **形态**：三类可组合——(a) **OIDC token**：environment 内代码可请求，含标准 `iss/sub/aud/exp/iat` 加 principal 专属 claim，用于换云/三方短时凭据，文档定位是「without static credentials」；(b) **secrets**：org / project / user 三级，同名按 user > project > org 覆盖，静态加密（文档写 `AES256-GCM` + RDS 加密）；(c) **file secrets**：把内容**挂成文件**，文档明确列举 SSH key / service account JSON 这类「agent 做 git 操作」的场景。
- **寿命**：OIDC token 短时（`exp`）；secrets 长期，随 environment 生命周期注入。
- **scope**：secrets 的可见面 = 「由该 project 或该 user 创建的环境」。
- **撤销**：改/删 secret；OIDC 靠短时到期 + 云侧 trust。
- **影响半径**：secrets 一旦注入，environment 内**所有代码可读**（file secret 就是普通文件）——对我们等于「lane 内明文」。OIDC 部分则很窄。
- **不适合点**：托管平台；且它的 file secret 正是我们 Colab 上 staged `.git-credentials` 的同构做法，**不构成安全提升**，只是把「谁下发」产品化了。值得抄的是它的 OIDC 思路：如果我们的控制面能当 issuer，lane 就能拿「短时、aud 限定」的 token 去换东西——但那需要控制面有稳定身份与公网可达的 JWKS（我们目前没有，见 5.6）。

### 2.7 E2B environment variables

- **形态**：创建 sandbox 时 / 每次执行代码时 / 每命令级别设置环境变量；平台另外注入 `E2B_SANDBOX`、`E2B_SANDBOX_ID`、`E2B_TEMPLATE_ID` 等元数据变量。
- **寿命**：随 sandbox / 命令。
- **scope**：sandbox 内 process env。
- **撤销**：销毁 sandbox 即消失。
- **影响半径**：**sandbox 内全可读**（就是普通 env）。核验页面未见 secret 托管 / 代理置换能力——也就是说 E2B 的官方叙事是「你自己把值放进 env」。
- **不适合点**：等价于我们「把 token 塞进 lane 的 env」；对「kernel 代码可见」毫无缓解。列它是为了确认：**同类沙箱里，只有 Daytona 那条是「明文不出沙箱外」的设计**。

### 2.8 Modal Secrets

- **形态**：Secret = 一组键值，`modal.Secret.from_name("...")` 挂到 Function 后**以环境变量形式**出现在容器里（文档示例 `os.environ["MY_PASSWORD"]`）；可在 dashboard 建，也可 CLI（`modal secret`）建；单 secret 上限 1500 个变量。
- **寿命**：长期（Secret 对象），随容器注入。
- **scope**：workspace 级对象 + 挂载到哪些 Function/App。
- **撤销**：dashboard/CLI 改删；下次容器启动生效。
- **影响半径**：容器内全可读（env）。
- **不适合点**：同上，明文进 env。它的价值是提醒：**「Secret 管理」这个词经常只表示「加密存在服务端 + 注入成 env」，不等于「lane 拿不到明文」**。评估任何方案时必须问一句：注入后是 env 还是代理置换。

### 2.9 GitHub Codespaces secrets + 平台签发 token

- **形态**：(a) 用户/仓库/组织级 secrets，注入到 codespace 的**环境变量**；改完必须 stop→restart codespace 才生效；名字不能以 `GITHUB_` 开头。(b) 平台另外发一个 `GITHUB_TOKEN`，**scope 随你在该仓的权限变化**：有写权限 → 读写；授权了别的仓 → 那些仓也进 scope；从 fork 建的 codespace 还会**改变** token 的 scope。
- **寿命**：codespace 生命周期；改 secret 需重启。
- **撤销**：删 secret（需重启才生效）；token 随 codespace 生命周期。
- **影响半径**：`GITHUB_TOKEN` 的 scope 会随「你授权了哪些仓」**自动变宽**——这是「按用户身份签发」的典型副作用。
- **不适合点**：Codespaces 是 GitHub 自家托管环境，我们要的恰恰是「不在 GitHub 里的临时算力」。但它的 token scope 语义给了反例教材：**别用「人的身份」去签发 lane 的凭据**，否则权限会跟着人的授权面漂移。

### 2.10 Vault AppRole + Response Wrapping

- **形态**：AppRole = `role_id`（半公开标识）+ `secret_id`（真正的口令）→ 换 Vault token；token 可设 `token_ttl` / `token_max_ttl` / `secret_id_ttl` / `secret_id_num_uses`（文档示例：`secret_id_ttl=10m`、`token_ttl=20m`、`token_max_ttl=30m`、`secret_id_num_uses=40`），推荐用 **batch token**。Response Wrapping = 把「响应」塞进一个**单次使用** token 的 cubbyhole 里，返回该 token；取用需 `unwrap`，文档定位三件事：「cover（传输中不暴露值）」「只有单方能 unwrap」「可检测拦截/篡改，且未 unwrap 本身可触发安全事件」，并可用 TTL 限寿命。
- **寿命**：由上述 TTL 决定，分钟级可做到。
- **scope**：role 绑定的 policy。
- **撤销**：token revoke / secret_id 用尽（`num_uses`）/ TTL 到期。
- **影响半径**：单 role 的 policy 面 + 分钟级窗口。
- **不适合点**：**运维成本与我们的量级不匹配**——为一个单人、免费算力的 lane 常驻一套 Vault（或 OpenBao）属于过度工程。但 **response wrapping 的语义极适合「控制面→lane 一次性投递」**：控制面把一个 1h 的 GitHub App token 包成单次 token，lane unwrap 一次即失效，被截也不能二次使用。可以把「单次令牌」当成协议照抄，而不必引入 Vault（例如控制面自己实现一次性 nonce + relay 取件）。

### 2.11 SPIFFE / SPIRE JWT-SVID

- **形态**：JWT bearer token，把 SPIFFE ID 编进 `sub`；规范强制 `aud` 与 `exp` 必须存在且必须校验，缺失即拒；实现方被鼓励「keep the validity period as small as is reasonably possible」（规范不设硬上限）。签发侧：SPIRE 做 **node attestation（证明 agent 所在节点是谁）+ workload attestation（证明进程是谁）** 后才发 SVID；「A SPIRE Agent runs on every node on which an identified workload runs」。
- **寿命**：由签发方设 `exp`，可做到很短。
- **scope**：SPIFFE ID + `aud` 受众。
- **撤销**：靠短 `exp` + 停止签发（bundle/entry 移除）；无集中逐 token 吊销列表。
- **影响半径**：受众限定 + 短窗口。
- **不适合点**：**根上不可行**——需要节点上有 SPIRE agent 并完成 node attestation。Colab/Kaggle 的内核是别人的 VM，装不了 privileged agent，也没有可 attest 的节点身份（实例名每次变）。SPIRE 的思路（「先证明你是谁，再发短时 token」）我们只能借概念，不能借实现。

### 2.12 git credential helper 协议（我们现用机制的规范面）

- **形态**：`credential.helper` 可配多个，按序咨询；helper 被调用时带一个操作参数，**只有三种**：`get` / `store` / `erase`；凭据细节走 **stdin**（属性行格式，与 `git credential` 一致），`get` 时从 stdout 回属性；输出 `quit=true` 可终止后续 helper；一旦 username+password 齐全就不再问下一个。
- **`store`**：文档原文「will store your passwords **unencrypted on disk**, protected only by **filesystem permissions**」「stores credentials **indefinitely**」。可 `--file <path>` 换位置（我们 Colab 上的 staged 文件就是这种形态）。
- **`cache`**：只放**内存**，有可配 timeout，通过 **Unix domain socket 且限制当前用户**访问；daemon 死（重启）即丢。
- **scope**：按 protocol/host/path 匹配（`credential.<url>.helper` 可做 URL 级限定）。
- **撤销**：`erase` 或删文件；`store` 本身「indefinitely」= 没有自然过期。
- **影响半径**：**该文件/该 socket 能读到的进程都能用**，且因为我们以 root 跑，`0600 root:root` 对同进程树等于 0 保护。
- **不适合点**：这就是我们现状的规范描述——**`store` 的威胁模型是「多用户机器上保护别的用户」，不是「保护同 UID 的不可信代码」**。这条要写进结论：*继续用 `store` 只是把风险从「别人」换成「agent 自己」*。相对改进是 `cache`（不落盘、有 timeout），但仍在同 UID 可读面内。

### 2.13 CyberArk Secretless Broker

- **形态**：**连接代理**——客户端连 broker，broker 去连目标服务并在协议握手处注入凭据，客户端「no longer has direct access to the password」。服务连接器覆盖 databases / web services / SSH；README 列的现状里有 **「HTTP with Basic auth（Beta）」**、**「SSH / SSH-Agent（Beta）」**。
- **寿命 / scope / 撤销**：取决于它背后的 secret provider（Conjur / Vault 等），broker 可做「凭据轮换对客户端透明」。
- **影响半径**：客户端拿不到明文 → 即使 agent 被注入也偷不到；泄露面变成 broker 的配置面。
- **不适合点**：**git 不是它的原生目标**——HTTP Basic（Beta）能覆盖 `https://github.com` 的 PAT 推送，但属 Beta、且需自建 broker + 一个 secret provider（Conjur/Vault），对单人运维偏重。它的价值是证明「**代理注入对 git-over-HTTPS 是可行的**」，我们完全可以只抄这个最小内核（见 5.1）。

### 2.14 SOPS（+ age）

- **形态**：**文件级信封加密**——SOPS 生成 data key 加密文件里每个 value，data key 再用 recipients（KMS / **age** / PGP）包裹；文档主张「Encrypting each entry separately」「Secrets must always be encrypted on disk ... and only be decrypted on the target systems」。age 侧：显式 key（`age-keygen` 出公私钥）、`age --decrypt -i key`、无配置项。
- **寿命**：密文长期；明文寿命 = 解密进程的内存期。
- **scope**：谁能解 = 谁持有 recipient 私钥（或能调 KMS）。
- **撤销**：换 recipient 重加密 + 轮换密钥（KMS 侧可禁用 key）。
- **影响半径**：**它防的是「静态泄露」**（仓库、dataset、快照、备份被看到密文）。一旦 lane 里解密，明文又回到 lane 内存/文件——**对「kernel 代码可见」零缓解**。
- **不适合点**：我们需要的不是「凭据怎么存」，而是「凭据能不能不出现在 lane」。若把 age 私钥也放进 lane（否则解不开），等于把锁和钥匙一起递过去。**只在「凭据要随镜像/快照/公开 dataset 分发」时才有意义**——对我们的场景基本用不上。

### 2.15 Sealed Secrets（Bitnami）

- **形态**：`kubeseal` 把 Secret 加密成 `SealedSecret`（可进公开仓），**只有目标集群里的 controller 能解**；有 namespace/scope 约束，支持 re-encryption。
- **寿命 / scope / 撤销**：绑定集群 controller 的私钥与 namespace；换 key 需 re-encrypt。
- **影响半径**：解密能力被锁在集群内。
- **不适合点**：**Kubernetes 专用**。我们 lane 是 Colab/Kaggle notebook 进程，没有集群、没有 controller、没有 in-cluster identity。直接不适用；只借用它的思想（「密文可公开，解密只在受控执行面」）——这恰好指向上文的「把 push 移出 lane」。

### 2.A 本地事实：Colab `google.colab.userdata`

- **形态**：`userdata.get(key)` 通过 `_message.blocking_request('GetSecret', ...)` 向 **Colab 前端**要值；源码里有三种失败：`TimeoutException`（「Secrets can only be fetched when running from the **Colab UI**」）、`NotebookAccessError`（notebook 未被授予该 secret）、`SecretNotFoundError`。
- **寿命 / scope**：由 Colab UI 侧授权与存储；值不落 lane 磁盘。
- **撤销**：UI 侧删除 secret / 取消 notebook 授权。
- **影响半径**：**被授权的 notebook 内任意代码可读**——agent 自己就能调 `userdata.get()`。所以它比「落盘文件」好在**不落盘、导出后不可用**，但**没有**解决「agent 可读」。
- **对我们的意义**：Colab 侧有一个比 staged 文件更干净的投递口，值得作为 staged 文件的替代；Kaggle 侧是否存在等价物**未核实**（见第 8 节）。

---

## 3. 横向对比

| 机制 | lane 内是否出现明文 | 寿命 | scope 粒度 | 撤销 | 依赖 | 单人运维成本 |
|---|---|---|---|---|---|---|
| Actions OIDC | 是（JWT，短时） | 单 job | claim/aud | 到期/改 trust | 必须在 Actions | 低（但不可用） |
| `GITHUB_TOKEN` | 是 | ≤6h（hosted）/≤24h | 单仓 + permissions | 到期 | 必须在 Actions | 低（但不可用） |
| GitHub App token | 是 | **1h** | 指定仓库 + 权限子集 | 1h 到期 / revoke installation | 持有 App 私钥的签发端 | **低** |
| GitLab job token | 是 | 单 job | **= 触发者权限**（粗） | job 结束 revoke | 必须在 GitLab CI | 低（但不可用） |
| **Daytona secrets** | **否**（占位符） | secret 长期 / 面由 allowlist 定 | host allowlist | 改/删 secret | 托管服务（架构可自建） | 中 |
| Ona OIDC / secrets / file secrets | OIDC 否；secrets 是 | 短 / 长期 | project·user·org | 改删 secret | 托管平台 | 中 |
| E2B env | 是 | sandbox | env | 销毁 sandbox | 托管平台 | 低 |
| Modal Secrets | 是（env） | 长期 | workspace + 挂载点 | 改删 | 托管平台 | 低 |
| Codespaces secrets | 是（env） | codespace 期 | repo/org/user | 删 + 重启 | GitHub 托管 | 低 |
| Vault AppRole + wrapping | 是（token），wrapping 阶段否 | 分钟级 TTL | policy | revoke / num_uses | 常驻 Vault | **高** |
| SPIRE JWT-SVID | 是（JWT） | 极短 | SPIFFE ID + aud | 到期 | 节点 agent + attestation | **不可行** |
| `store` helper | 是（**磁盘，无限期**） | ∞ | protocol/host/path | 删文件 | 无 | 极低（**我们现状**） |
| `cache` helper | 是（内存） | 可配 timeout | 同上 | daemon 退出 | 无 | 极低 |
| Secretless Broker | **否**（代理注入） | 取决 provider | connector + 目标 | 轮换透明 | broker + provider | 中高 |
| SOPS + age | 是（解密后） | ∞ | 持钥者 | 重加密 | 私钥分发 | 低 |
| Sealed Secrets | 是（解密后） | ∞ | 集群/namespace | re-encrypt | K8s controller | 不适用 |

**一句话**：把「lane 内是否出现明文」这一列单独看，**只有代理置换（Daytona / Secretless）能在「kernel 代码完全可见」下成立**；其余所有方案都只是在缩短窗口、收窄 scope、或加密静态存储。

---

## 4. 共性陷阱（每个机制都在这里踩过）

1. **「Secret 管理」≠「lane 拿不到明文」**：Modal / E2B / Codespaces / Ona file secrets 全部是「加密存服务端 → 注入成 env 或文件」。注入后对 kernel 内代码完全可见。评估时必须问「注入形态是 env/文件，还是代理置换」。
2. **文件权限不是隔离**：我们以 root 跑，`0600 root:root` 对同进程树无效。`git-credential-store` 文档自己写的是「protected only by filesystem permissions」——它的威胁模型是**多用户机器**。
3. **scope 会自己变大**：Codespaces 的 `GITHUB_TOKEN` 随「你授权了哪些仓」漂移；GitLab job token 等同「触发者权限」。**别用人的身份给 lane 签凭据。**
4. **allowlist 缺省即全开**：Daytona 明确写「A secret without an allowlist is substituted for every host」。任何「按 host 置换」的代理，没 allowlist 就等于没有边界。
5. **短寿命必须配「窄 scope」才有效**：1 小时的全仓 admin token 泄露 = 1 小时的全仓 admin。GITHUB App token 之所以是 5.2 首选，是因为它同时给了「1h」和「指定仓库 + 权限子集」。
6. **一次性投递是可复用的好模式**：Vault response wrapping 的三条性质（传输不暴露、单方 unwrap、可检测拦截）与控制面→lane 的取件语义天然匹配，无需引入 Vault 也能自己实现（一次性 nonce + relay 取件 + 内存使用 + 立即 revoke）。

---

## 5. 映射到我们的场景与优先推荐

现状两支：**Colab 有 staged 凭据（能落文件）**；**Kaggle 无写入端（落不了文件，当前只能只读）**。任何「需要 lane 先拿到一份文件」的方案在天生对 Kaggle 不成立——这是排序的第一约束。

### 5.1 P0（首选）：出站代理置换，lane 只拿占位符

- **做法**：控制面起一个小代理（允许 host 仅 `github.com`），持有真实 token；lane 侧 `git push` 走 `HTTPS_PROXY`，`credential.helper` 只回一个占位符串，代理在 `Authorization: Basic` 头里把占位符换成真值。**抄 Daytona 的语义 + Secretless 的最小内核。**
- **为什么排第一**：这是唯一在「kernel 代码可见」前提下仍成立的方案；且 **Kaggle 只需 `HTTPS_PROXY` 环境变量 + 占位符，不需要任何写入端** —— 直接解掉「Kaggle 无凭据端」这个死结。
- **代价**：一个常驻小服务（单人可运维）+ 一张 host allowlist；TLS 终止方式要选（CONNECT 透传就只能在明文段置换，实际需要对 github.com 做 TLS 终结或本地 mitm，这是主要工程量与风险点）。
- **残留风险**：代理本身成为高价值目标（明文集中在控制面）。这是**有意的信任集中**：把「N 个临时租约各有一份明文」换成「1 个受控服务有 1 份明文」。
- **必须先验证**：github.com 对 git-over-HTTPS 的 Basic auth 是否接受代理侧改写（预计可以，因为对服务端就是普通 basic auth）；`http.proxy` 是否覆盖 git 的 push 路径（需要实测，属未核实）。

### 5.2 P0（并列，最小改动）：控制面签发 1h GitHub App token，lane 内存用、用完即 revoke

- **做法**：App 私钥留控制面；lane 开工时经 relay 取一个 `repositories=[本仓]` + `permissions:{contents:write, pull_requests:write}` 的 installation token（**1h**）；`git -c credential.helper='!f(){ [ "$1" = get ] && printf "username=x-access-token\npassword=%s\n" "$T"; }; f'` 只在内存里；push 完立刻 revoke。
- **为什么并列第一**：改动最小（不引入代理）、scope 天然窄、1h 自动到期。Colab 立刻可用。
- **残留风险**：**明文仍在 lane 内存**，agent 被 prompt injection 时可读可外传。影响半径 = 1 小时 + 单仓写 + 可立即 revoke。对「单人运维、免费算力」来说是**可接受的残余风险**，但要明确写下：**这条不解决 exfiltration，只压缩窗口**。
- **Kaggle 用法**：token 由控制面在 lane 启动后经 relay 投递（不落盘），即可让 Kaggle lane 具备 push 能力——**这是 Kaggle 侧最快能落地的路径**。
- **顺带**：把 Colab 的 `/work/gitcred-stage/.git-credentials` 换成 `cache` helper（内存 + timeout）或直接走本条，能立刻消掉「磁盘上无限期明文」。

### 5.3 P1：把 push 移出 lane（凭据不出现在临时租约）

- **做法**：lane 只产出 patch/`git bundle`（写到 `/kaggle/working` 或经 relay 回传），由控制面或 GitHub Actions（此时 OIDC 才成立）落地成分支并 push。
- **为什么值得做**：这是**唯一能把「影响半径」降到 0 的结构性改法**，也是 GitHub Actions OIDC / `GITHUB_TOKEN` 这类机制在我们场景里唯一能落地的位置。
- **代价**：lane 的产出契约要改（从「自己推分支」变成「交 patch」），且失去 lane 侧 rebase/冲突处理能力。
- **建议**：不必一次全切；**先让「无凭据 lane」（含 Kaggle 只读 lane）走这条**，有凭据的 lane 走 5.1/5.2。

### 5.4 P1：Colab 原生 `userdata` 取代 staged 文件

- **做法**：secret 存 Colab UI，代码 `from google.colab import userdata; userdata.get('...')`。
- **收益**：不落盘；导出/脱离 UI 后 `TimeoutException`（源码已核）；优于磁盘明文。
- **残留风险**：同 kernel 代码可读（agent 自己就能 `get`）。所以它是「减少静态泄露面」，不是「防 exfiltration」。Kaggle 是否有等价物：**未核实**。

### 5.5 P2：一次性投递（照抄 response wrapping 语义）

- **做法**：控制面把「1h token」封进一次性 nonce（单次取件、短 TTL、取件即失效、重复取件告警），lane 经 relay 取一次即用。
- **收益**：解决「投递过程被重放/被日志留存」；与我们已有 relay 天然契合。
- **代价**：要写取件端与告警；比 5.2 多一层。

### 5.6 P2/P3：其余

| 机制 | 结论 | 理由 |
|---|---|---|
| Vault / OpenBao AppRole | P2，仅当已有常驻控制面服务时 | 分钟级 TTL + `num_uses` 很好，但为一人的 lane 常驻 Vault 属过度工程 |
| SOPS + age | P3 | 只防静态泄露；私钥进 lane 等于把钥匙一起给 |
| Sealed Secrets | 不适用 | K8s controller 依赖 |
| SPIRE / JWT-SVID | 不可行 | 需节点 agent + node attestation；Colab/Kaggle 无稳定节点身份 |
| Actions OIDC / `GITHUB_TOKEN` / GitLab job token | 不适用（除 5.3 形态） | 我们没有平台签发的 job 身份 |
| Codespaces / Ona / E2B / Modal | 只借设计，不采用 | 托管平台；其中只有 Ona 的 OIDC 与 file-secret 语义值得参考 |
| `store` helper（现状） | 立即降级 | 磁盘无限期明文 + root 同 UID 可读 = 最差组合 |

### 5.7 排序总表

1. **P0** 出站代理置换（唯一「明文不出 lane」，且同时解 Colab + Kaggle）
2. **P0** 控制面签 1h App token + 内存使用 + 立即 revoke（改动最小，Colab 立刻可用，Kaggle 经 relay 可用）
3. **P1** push 移出 lane / patch 交付（结构性归零；无凭据 lane 先走）
4. **P1** Colab `userdata` 取代 staged 文件（去静态泄露面）
5. **P2** 一次性取件（wrapping 语义）
6. **P2** Vault/OpenBao（仅当已有常驻服务）
7. **P3** SOPS+age（仅当凭据需随镜像/快照分发）
8. **不适用** Sealed Secrets / SPIRE / CI 平台原生 token（除 5.3 形态）

---

## 6. 给「内部现状 + 设计」那一路的输入（只有问题，不含结论）

1. 现状 staged 文件的**生产者**是谁、生命周期多长、是否有 revoke 步骤？（本文只看了权限元数据：`0600 root:root`，128B，mtime 与租约启动同刻）
2. relay 是否已有「控制面→lane 单向下发」的通道？若有，5.2/5.5 的投递可以直接复用，不必新造。
3. lane 是否有稳定的对外出口（能设 `HTTPS_PROXY`）？这决定 5.1 的可行性与工程量。
4. Kaggle 侧是否有任何官方 secret 注入口（未核实）？若有，优先级会与 `/work/gitcred-stage/` 对齐。
5. push 失败重试时，凭据是否会被写到日志/`GIT_TRACE`/`http.saveCookies` 一类路径？（`GIT_TRACE=1` 会把 URL 打到 stderr）

---

## 7. 对我们最不利的三个事实（写在最显眼处）

1. **「kernel 代码可见」让所有「lane 内可读」的凭据等价于已泄露**——只是窗口长短不同。唯一的解是「lane 内不存在明文」。
2. **Kaggle 无写入端**，所以我们现有的「下发一个凭据文件」范式在 Kaggle 上根本不存在；任何以文件为载体的方案都无法覆盖两个平台。
3. **我们以 root 跑**，所以文件权限、Unix socket 属主这类「同机多用户隔离」手段全部失效。

---

## 8. 未核实清单（不猜）

| 项 | 状态 | 原因 |
|---|---|---|
| Kaggle Secrets（`kaggle_secrets` / `UserSecretsClient`）的具体行为、授权粒度、是否可编程写入 | **未核实** | `kaggle.com/docs/secrets`、`/docs/kernels` 对无 JS 抓取返回 404 或 JS 壳；`Kaggle/kaggle-api` 仓库树内无 secrets 模块（`git/trees/main?recursive=1` 检索为空） |
| Colab「Secrets」面板的官方文档页 | **部分核实** | 只核实了 `google.colab.userdata` 源码（`GetSecret` + 三种异常）；面板 UI 的官方说明页未取到原文 |
| `git push` 是否遵守 `HTTPS_PROXY` 并在 Basic auth 场景下可被代理改写 | **未核实** | 需实测；本文未在租约上做任何推送实验以外的验证 |
| Daytona secrets 的轮换/撤销 API 细节、字段全表 | **部分核实** | 核验了「placeholder + proxy + hosts allowlist + 无 allowlist 即全开」；轮换语义未逐项取原文 |
| Vault 动态数据库凭据的 lease/renew 语义 | **未核实** | 只核验了 AppRole 与 response wrapping 两页 |
| Codespaces 平台 `GITHUB_TOKEN` 的具体有效期 | **部分核实** | 核验了 scope 随权限/fork 变化的原文；有效期原文未取 |
| Sealed Secrets 的 re-encryption 具体流程 | **部分核实** | README 有该章节标题，未逐段核验 |
| Ona OIDC「V3 token」的完整 claim 集与云侧 trust 示例 | **部分核实** | 取到 `iss/sub/aud/exp/iat` + principal 专属 claim 与 V2/V3 差异说明；未逐条核验全部 claim |
| E2B 是否提供 secret 托管/代理置换 | **未核实（负面）** | 核验的 env 页未见此能力，属「未见」而非「确认没有」 |

---

## 9. 备注

- 本文所有引文均来自 2026-12-13 抓取的页面原文；页面会变，引用请以 URL + 抓取日期为准。
- 本路只做调研：**无代码改动、无部署、无重启、未合入 `beta`/`main`**，只推 `fix/lane-gitcred-oss-20261214`。
