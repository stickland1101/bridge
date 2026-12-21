# 临时 lane 的 git 凭据传递：内部现状 + 安全设计（2026-12-14）

分支：`fix/lane-gitcred-internal-20261214`（合入目标 `beta`）。本文只做现状取证 +
设计，**不改代码、不合入、不部署、不重启**；落地动作只写"下一步该改哪里"。

- 本文是两路并行调研中的**内部现状 + 设计**一路；开源横向对比是另一路（互不依赖，
  结论不互相引用）。
- 取证环境：租约 `0db2d6397dcc`（`/work` 存在，107G 可用；镜像里同时有
  `/var/colab` 与 `/kaggle/input`，属于 colab/kaggle 混合底座）。本会话自身就跑在
  这条链路上，因此除了读代码，还能对**文件元数据**做实测。
- **凭据铁律**：全程没有读取任何凭据文件的内容。所有涉及凭据的观测只有
  `stat`（权限/属主/大小/时间）与代码里的**路径字符串**；`git config` 只取了
  `credential.helper` 的值（它是路径，不是凭据）。本文不出现任何凭据值、前后缀或
  长度以外的形态特征。

---

## 0. 结论（先看这里）

1. **现状一句话**：控制面把一份**长期有效的明文 HTTPS PAT**（单行 `store` 格式）
   经 `execute_code` 以 base64 直接写进租约的 `/work/gitcred-stage/.git-credentials`
   （0600），再让 `/root`、`/tmp` 两个 `HOME` 的 `credential.helper` 指向它——**凭据与
   租约同生共死，却与"这次任务该推哪个分支"没有任何绑定**：拿到租约里任意进程的读权限，
   就等于拿到该用户在该 host 上的全部 git 能力，直到有人手工换 PAT。
2. **最大缺口不是"传"，是"传过去之后还在"**：传输链路（TLS + 已有凭据通道）本身
   不算最弱环节；弱在①落盘即长存、无 scrub、无 TTL、无 scope；②`/work` 是整台
   租约共享的（同租约多 lane 同为 root）；③凭据还会被**复制**到
   `~/.config/git/credentials`，并在 kernel 执行历史里留下 base64 形态；④仓库里
   已有"staged 凭据指纹对账"防线（relay + `internal/relay`），但**生产上默认没开**。
3. **排序（详见 §3）**：
   - **今天做（P0，0 新基建）**：把 helper 收窄成一个**按 repo+domain 白名单应答**
     的小 helper、只留一份副本、bootstrap 起手先 scrub、把已有的指纹对账打开。
   - **近期（P1，沿用已有 claim 通道）**：GitHub App **installation token**
     （1h TTL、repo 白名单、按需续签、不落盘或落盘即过期），一次改造同时解决
     "短命"和"Kafka 侧可用"。
   - **终局（P2）**：**凭据代理**——lane 一个字节都不持，push 经控制面代推。
     这是唯一能扛住"lane 本身不可信（提示注入后主动外带）"的形态。
4. **Kaggle 侧今天就是"零凭据"**：没有写入端，bootstrap 渲染期 `git_cred_stage_roots`
   为空 → 显式跳过 staging。所以 Kaggle lane 只能只读/无凭据工作，不是"忘了传"，
   是**刻意没接**。P1（claim 通道 + 短命 token）是让 Kaggle 拿到**写能力**的最短路径。

| 排序 | 方案 | 落点 | 工作量 | 残余风险（关键） | Colab | Kaggle |
|---|---|---|---|---|---|---|
| **P0** | 收窄 helper + 单副本 + 起手 scrub + 打开指纹对账 | colab-lab `colab_templates.py` / `executor_lease.py`；bridge `deploy/codeg-mcp-relay.py` 环境变量 | 2–3 人日 | 凭据仍是长命明文，只是"更难被顺手读走/外带" | ✅ | ➖（本就没凭据） |
| **P1** | GitHub App installation token（1h，repo 白名单，claim 通道下发） | colab-lab `claim.py` 复用 + `executor_lease.py` 新增 mint/renew；bridge 加一个 repo 白名单声明 | 5–8 人日 | App 私钥在控制面（与现状同级）；1h 窗口内的外带仍可能 | ✅ | ✅ |
| **P2** | 凭据代理 / 控制面代推（lane 零凭据） | 租约侧 `git` 远端改为 127.0.0.1 代理 → 控制面注入 `Authorization`；bridge 新增代推端点 | 10–15 人日 | 控制面成为唯一持凭据点（已被攻破则全失）；大 push 走控制面带宽 | ✅ | ✅ |
| P3 | fine-grained PAT（静态、repo-scoped、90d） | 只改 `newapi/.secrets/git-credentials` 的制备流程 | 0.5 人日 | 仍是长期明文，只是半径从"该用户全部仓"缩到"一个仓" | ✅ | ➖ |
| P4 | deploy key（per-repo SSH，写权限） | 同上 + helper 改 SSH key 路径 | 1–2 人日 | key 仍长期、仍明文落盘；但有 per-repo 边界 | ✅ | ➖ |
| P5 | SSH 证书（SSH CA 签短命证书） | 控制面加 CA 签名服务 + 租约侧 `ssh-keygen -s` 取证书 | 6–10 人日 | GitHub 侧仍需 `Trusted CA` 配置；证书 TTL 内可外带 | ✅ | ✅ |
| P6 | 加密 blob + key 分离（dataset 传密文 / Kaggle Secret 放 key） | `kaggle_lease.py` `KernelNonceChannel` 加 `ciphertext` 模式 + bootstrap 用 `kaggle_secrets` 取 key | 4–6 人日 | 只保护"静态暴露"（dataset 泄露）；**挡不住 lane 自己外带** | ➖ | ✅（正解的一半） |
| P7 | OIDC 换 token | — | — | **Colab/Kaggle 都不提供租约身份 OIDC**，无可换主体 | ❌ | ❌ |

> P6 单独说明：现有 `KernelNonceChannel` 注释里已经写明 `env/secrets` 模式
> "push 进程环境不会继承到 kernel，secrets 也只有名字没有值注入路径"——即**机制存在但
> 没接线**。P1 若走 dataset 传密文，需要额外写 `kaggle_secrets.UserSecretsClient`
> 的读取分支，否则 key 也到不了 kernel。

---

## 1. 现状量测

### 1.1 凭据从哪来、怎么到租约

```text
[控制面 hcss-ecs-47d5]
  ~/.git-credentials（宿主，长期明文 PAT）
        │  人工副本（本仓无自动化脚本）
        ▼
  ~/newapi/.secrets/git-credentials         ← .gitignore 已排除 .secrets/
        │  executor_lease._sync_git_credentials():
        │  read_bytes() → base64 → execute_code（kernel cell）
        ▼
[租约 0db2d6397dcc]
  /work/gitcred-stage/.git-credentials  0600 root:root
        │  GIT_CRED_DEFAULT_CONFIG_CODE()
        ├─► /root/.gitconfig   credential.helper = store --file=<staged>
        ├─► /tmp/.gitconfig    credential.helper = store --file=<staged>
        └─► bootstrap: ensure_git_credentials() 再复制一份
              ~/.config/git/credentials  0600（+ 同一 helper）
```

代码锚点（全部为**只读**引用）：

| 环节 | 位置 |
|---|---|
| 源/落点/helper 常量 | `colab-lab/harness/executor_lease.py:171-178`（`GIT_CREDENTIALS_SRC/DST`、`GIT_CRED_DEFAULT_HELPER`） |
| 两个 HOME 的 helper 写入片段 | `executor_lease.py:184-213`（`GIT_CRED_DEFAULT_CONFIG_CODE`，含 `("/root", "/tmp")`） |
| 实际投送（read → b64 → 写 0600） | `executor_lease.py:2251-2311`（失败只 `warning`，日志只记 `bytes`） |
| 工作区同步完成后触发 | `executor_lease.py:2245-2248` |
| bootstrap 预同步 | `executor_lease.py:2768-2782`（`bootstrap_gitcred_presync`） |
| 分发前 staging 门禁 | `executor_lease.py:2391-2470`（审计 + 补投 + 补不齐抛 `LeaseError` 阻断 lane） |
| 审计片段（只 stat + `ls-remote` rc） | `executor_lease.py:205-256`（`LEASE_STAGING_AUDIT_CODE`） |
| bootstrap 侧安装/自证 | `colab-lab/harness/colab_templates.py:22-33`、`74-120`（`ensure_git_credentials`） |
| bootstrap 硬关卡 | `colab-lab/harness/provider_bootstrap.py:975-983`（失败 `SystemExit(1)`，租约判 bootstrap 失败） |
| staging 根渲染期覆盖 | `provider_bootstrap.py:187`/`751`/`1041`（`git_cred_stage_roots` 默认空 = 不 staging） |

### 1.2 形态 / scope / 寿命

| 维度 | 实测/代码结论 | 依据 |
|---|---|---|
| 形态 | **单条 HTTPS `store` 格式行**（`https://<user>:<token>@<host>`），token 类型为 **PAT**；classic 还是 fine-grained **未核实**（读内容是被禁的） | 文件 128 B 且 `credential.helper = store --file=...`；`colab_templates.py:32` 注释写明"匿名 HTTPS 在租约出口系统性 401" |
| 协议 | HTTPS（非 SSH key、非证书） | 同上 + repo 全仓无 SSH key 落点 |
| scope | **未核实**（仓内无任何 scope 声明/校验）；从"任何仓都能推"的用法推断至少覆盖 bridge+colab-lab | 无代码读取 scope |
| 寿命 | **长期**：与 PAT 自身有效期同寿；**仓内没有任何轮换自动化**（只有租约轮换） | `rg 'GIT_CREDENTIALS_SRC'` 仅 3 处，全是读；`rotation*.py` 无 git 凭据轮换逻辑 |
| 绑定 | **不绑定**：不绑 repo、不绑 branch、不绑 lane、不绑任务 | `_sync_git_credentials` 只做整文件搬运 |

### 1.3 落盘矩阵（本租约实测，只有元数据）

| 路径 | 权限 | 属主 | 大小 | mtime（UTC） | 写入者 | 可读范围 |
|---|---|---|---|---|---|---|
| `/work/gitcred-stage/.git-credentials` | `600` | `root:root` | 128 | 2026-12-13 16:19:43 | 控制面 `_sync_git_credentials` | 租约上**任意 root 进程**（= 全租约） |
| `/root/.config/git/credentials` | `600` | `root:root` | 128 | 2026-12-13 13:06 | bootstrap `ensure_git_credentials` | 同上 |
| `/root/.gitconfig` | `644` | `root:root` | — | — | 控制面 / bootstrap | 不含凭据值（只含路径） |
| `/tmp/.gitconfig` | `644` | `root:root` | — | — | 控制面 / bootstrap | 同上 |
| `/work/gitcred-stage/` | `755` | `root:root` | — | 16:19 | 控制面 | 目录可枚举，文件 600 |

两条**实测**推论（重要）：

- **有残留**：`~/.config/git/credentials` 的 mtime（13:06）早于 staged 文件（16:19），
  说明这台 VM 上**先前已有一份凭据副本**，本会话的 staging 只是覆盖了 `/work` 那份。
  全仓没有任何"租约释放/接管时删除凭据"的代码 → **租约死亡不清理**。
- **/work 是全租约共享的**：本机 `/work` 下同时挂着 `bridge`、`bridge-task-27`、
  `one-agent`、`one-agent-task-28`、`newapi-branch-cleanup` 等多个 lane 目录，权限
  全是 `755 root`。同租约的其他 lane 与本 lane 同为 root → **互读无门槛**。

### 1.4 生命周期时序

1. bootstrap（`provider_bootstrap`）先 `ensure_git_credentials()`：把 staging 区凭据
   复制到 `~/.config/git/credentials`，做一次 `git ls-remote` 自证（只记 rc）。
   **找不到 staging 就 `SystemExit(1)`**（硬关卡，故意不降级）。
2. 工作区同步完成后，控制面 `_sync_git_credentials` 再投一次（幂等覆盖）。
3. lane 分发前，控制面 `ensure_lease_staging()` 审计远端 staging（存在/权限/大小 +
   `ls-remote` rc，**不读内容**）；不达标就补投一次，仍不达标 → `LeaseError` 阻断
   lane（"不把 rc=128 静默留给 Gate0"）。
4. 租约轮换（`ROTATE_BEFORE_S=1800`）→ 新 runtime，凭据**要等下一次同步**才到位；
   旧 runtime 的凭据随 VM 消失（Colab），但**控制面副本与 `~/.config/git/credentials`
   不删**。
5. 租约死亡/被回收：**无 scrub 代码**。

### 1.5 Kaggle 现状：零凭据是刻意的

- `provider_bootstrap.BootstrapSpec.git_cred_stage_roots` 默认 `()`（`provider_bootstrap.py:191`），
  渲染时写进 `GIT_CRED_STAGE_ROOTS`；bootstrap 据此打印
  `__BRIDGE_GITCRED__ skipped (no stage roots configured)` 并继续（`provider_bootstrap.py:975-983` 的另一分支）。
- `kaggle_lease.py` 里**没有任何** git/凭证 staging 代码（`rg 'git'` 命中 0 条）；
  它只做 **nonce 通道**：`KernelNonceChannel` 默认把一次性 nonce 放进私有
  `bridge-claim.json` dataset（`kaggle_lease.py:627-660`），bootstrap 用
  `POST /v1/executor/claim` 换 relay token（`provider_bootstrap.py:405-430`）。
- 该注释明确写了 `secrets` 模式"**只有名字没有值注入路径**"——即 Kaggle Secret 到
  kernel 的读取分支**没实现**。
- 结论：Kaggle lane 今天**没有** git 写能力，也没有 git 凭据可泄漏。要给它写能力，
  最短路径是复用 claim 通道（P1），而不是"再写一个 staging 文件"。

### 1.6 现有防线清单（以及它们为什么不够）

| 已有防线 | 位置 | 覆盖到什么 | 缺口 |
|---|---|---|---|
| 文件 0600 + 目录 755 | 实测 | 挡非 root（同租约基本全 root，实际不挡） | 同租约互读 |
| 日志只记 `bytes` / 不打印值 | `executor_lease.py:2310`；`colab_templates.py` 文档串 | 挡"日志捞凭据" | kernel **执行历史**里仍有 base64 代码（见 §2 T2） |
| 分发前 staging 审计 | `executor_lease.py:2391-2470` | 挡"凭据没到位就放 lane"（可用性），顺带发现文件被换 | 不校验**内容归属**（换成别人的凭据也能过，只要非空 + ls-remote ok） |
| **staged 凭据指纹对账** | bridge `deploy/codeg-mcp-relay.py:184-220`；`internal/relay/policy.go:142-230`（`CredentialGuard`/`VerifyStagedCredential`） | 同意时记 sha256，工具调用前比对；不一致即拒 | **默认关闭**：只有设了 `CODEG_MCP_RELAY_GITCRED_FINGERPRINT` 才生效；仓内/compose 里**没有**生产接线（`deploy/docker/compose.control.yml:222-224` 只设了 listen/secret/log） |
| relay 工具/域名白名单 | `codeg-mcp-relay.py:46-75`（`BLOCKED_TOOLS`、`LANE_DECLARATION`） | 能挡"经 MCP 工具把凭据发出去" | 声明可选；不挡 `curl`/`terminal` 直连 |
| Kaggle 无凭据 | 见 §1.5 | 直接消除该后端风险 | 也消除了写能力 |

---

## 2. 威胁模型

记号：**能力**=攻击者能做的事；**半径**=受影响资源；**现状**=今天有什么挡；
**残余**=本设计要补什么。凭据类型统一按"用户级 HTTPS PAT（repo scope 未核实）"计。

### T1 租约被他人接管（回收后重开 / 同账号他看到 runtime / 抢占复用的 VM）

- **能力**：读到 `/work/gitcred-stage/.git-credentials` 与 `~/.config/git/credentials`；
  直接 `git push` 到**该 PAT 覆盖的所有仓**（含 beta/main 若 branch protection 不挡）。
- **半径**：整个账号的 git 写权限 + 读私有仓；可植后门 commit、可改 CI。
- **现状**：无。凭据不随租约过期；`ensure_lease_staging` 只在**分发前**查一次，
  不阻止"分发后 VM 被复用"（Colab 的 runtime 复用窗口里 `/work` 还在）。
- **残余（P0/P1 能压到）**：TTL + repo 白名单 → 半径=一个仓、时间=1h；
  P2 → 零（租约上无凭据可读）。

### T2 日志泄漏

- **能力**：读控制面日志 / kernel 执行历史 / `ps`。
- **半径**：控制面日志今天**不含**凭据值（只 `bytes=128`）；但：
  1. 投送代码是 `open(dst,'wb').write(base64.b64decode('<b64>'))`，
     这段**带 base64 的源码进 kernel cell**，会留在 IPython 执行历史
     （`/root/.ipython/profile_default/history.sqlite`、`%history`），同租约任意进程可读；
  2. 若走隧道分支的 `-c <code>`，还会出现在 `/proc/<pid>/cmdline`（`ps` 可见）。
     现状 `_sync_git_credentials` **只走 kernel cell**，不落 argv——但这是"碰巧安全"，
     没有测试守着。
- **现状**：应用日志脱敏（`_redact`）+ 只记字节数。
- **残余（P0 可补）**：投送后 `history` 清理/改用 stdin 通道；加一条"凭据不得出现在
  任何 argv/history"的测试。

### T3 dataset 暴露（Kaggle 特有）

- **能力**：读到 `bridge-claim-*` 私有 dataset 内容（同账号合作者 / dataset 误设 public /
  Kaggle 侧日志）。
- **半径**：今天 dataset 里**只有一次性 nonce**（sha256 存库、单次消费、TTL≤32400s、
  消费后延迟删除）→ 半径=一次 relay 注册。
- **现状**：设计良好（`claim.py:20-45`）。
- **残余**：若 P6 把**密文凭据**放进 dataset，则 dataset 泄露 = 拿到密文；
  这时 key 必须走另一条通道（Kaggle Secret），否则等于没加密。

### T4 lane 本身不可信（模型被提示注入后主动外带）——**最现实的一条**

- **能力**：agent 有 `terminal`/`bash` 工具，**它自己就能读凭据文件**，再 `curl` 出去，
  或直接 `git push` 到攻击者仓 / 推到 beta。
- **半径**：T1 同款（全账号写权限）。这条**不可能靠文件权限解决**——这是现状模型的
  本质缺陷：让不可信代码持有可信凭据。
- **现状**：relay 的域名白名单（可选）+ 工具封禁（`workspace_bash` 等）能挡一部分
  MCP 侧外带，但 `terminal` 是本机 exec，直接绕开。指纹对账**只证明文件没被换**，
  不证明"没被读"。
- **残余（只有 P2 真解决）**：P0 能把"顺手读"变成"必须刻意"（helper 只在
  `example.com/<owner>/<repo>` 上应答、文件在 `0700` per-lane 目录、立即 scrub）；
  P1 把窗口压到 1h；P2 归零。

### T5 控制面被攻破

- **能力**：直读 `~/newapi/.secrets/git-credentials`（宿主副本）+ `~/.git-credentials`，
  以及 mint 用的 App 私钥（若上 P1）。
- **半径**：**全部**——控制面本来就是唯一可信根；git PAT 只是它持有的众多秘密之一
  （`auth.json`、relay token、Kaggle key 同处一地）。
- **现状**：容器只挂载 `newapi`（`WORKSPACE_SRC_ROOT`），宿主 `~/.git-credentials`
  严格说在容器外；但两者是同一内容的两份副本。
- **判断**：**P1/P2 不改善这条**（控制面仍是根）。所以 T5 的答案是"控制面加固 + 秘密
  集中（vault-style）+ 最小权限 PAT"，不属于本 lane 的传输设计范畴；本文只标注：
  上 P1 会**新增**一个高价值目标（App 私钥），必须同时把私钥放进程外（KMS/独立签名服务）
  才划算。

### T6 凭据替换（谁把 staged 文件换了）

- **能力**：把 `/work/gitcred-stage/.git-credentials` 换成攻击者自己的 PAT，让 lane 的
  push 落到攻击者仓（或让后续审计"看起来正常"）。
- **半径**：一次 push 的去向（内容泄露）。
- **现状**：`ensure_lease_staging._ready()` 只查"非空 + ls-remote rc=0"→ **换掉也能过**；
  relay 的指纹对账能挡，但默认关。
- **残余（P0）**：打开指纹对账即可（已有实现 + 已有测试
  `deploy/test_codeg_mcp_relay_sandbox.py`），成本≈接线。

### T7 同租约并发 lane（互信问题）

- **能力**：任一 lane 读别人的 staging、读 `/root/.gitconfig`、读 `history`。
- **半径**：T4 同款。
- **现状**：无隔离（全 root + `/work` 共享 755）。
- **残余（P0）**：per-lane `0700` 目录 + 每次分发独立凭据（P1 的 installation token 天然
  支持"每租约/每 lane 一个 token"）。

### 影响半径一览

| 威胁 | 今天能拿到 | 今天半径 | 上 P0 后 | 上 P1 后 | 上 P2 后 |
|---|---|---|---|---|---|
| T1 接管/复用 | 明文 PAT | 全账号仓写 | 同（更难发现地读） | 1 仓 / ≤1h | 零 |
| T2 日志/history | 明文（kernel history） | 全租约读 | 清 history | 1h token | 零 |
| T3 dataset | 一次性 nonce | 一次注册 | 同 | 密文+key 分离 | 零 |
| T4 lane 不可信 | 明文 PAT（agent 自己可读） | 全账号仓写 | 需刻意读取 | ≤1h / 1 仓 | **零** |
| T5 控制面 | 宿主 PAT 副本 | 全部 | 同 | 同 + App 私钥 | 同 |
| T6 替换 | 可换 | push 去向 | 指纹拦截 | 指纹 + mint 归属 | 无凭据可换 |

---

## 3. 设计选项（逐项：落点 / 工作量 / 残余 / Colab / Kaggle）

### A. P0：不新建基建的加固（今天可做）

**做什么**

1. `credential.helper` 从全局 `store --file=<staged>` 换成**带 URL 作用域**的写法：
   ```ini
   # 只对指定 host/路径应答，其余任何 host/路径一律空答
   [credential "https://github.com/stickland1101/bridge.git"]
       helper = store --file=/work/lanes/<lane>/.git-credentials
   [credential]
       helper = ""            # 清掉全局兜底，避免"任何 url 都能问出凭据"
   ```
   并把 `credential.useHttpPath = true`，让 helper 能按 path 区分（多仓时各自一行）。
2. **单副本**：bootstrap 不再复制到 `~/.config/git/credentials`（只保留 helper 指向
   staging 的那一份），或在 `ensure_git_credentials` 里**安装后立即 unlink 源**。
3. **起手 scrub**：bootstrap 第一段代码删除历史残留
   （`~/.config/git/credentials`、旧 `/work/credstage`、`/work/gitcred-stage` 以外的候选根），
   并清 IPython history 里的投送 cell（`history.sqlite` 里匹配 marker 的行）。
4. **打开指纹对账**：给 relay 进程注入 `CODEG_MCP_RELAY_GITCRED_FINGERPRINT`
   （控制面在投送后计算 sha256，写进 relay 的 unit env，或让 relay 读一个
   `0600` 的 `gitcred-fingerprint.json`）；把"审计通过"从"非空 + rc=0"升级为
   **指纹比对**。

**落点**：`colab-lab/harness/colab_templates.py`（helper 写法、scrub、单副本）、
`executor_lease.py:184-213`（同义实现，两处必须同步）、
`bridge/deploy/codeg-mcp-relay.py`（指纹来源改为文件，避免"环境变量随部署漂移"）、
`bridge/deploy/docker/compose.control.yml`（接线）。

**工作量**：2–3 人日（含测试）。
**残余**：凭据依然长命明文；T4 只能从"顺手"变"刻意"。
**Colab**：✅ 全部适用。**Kaggle**：➖ 无凭据，只需保证 P1 接入时不复制这套坏习惯。

### B. P1：GitHub App installation token（推荐的中期主线）

**做什么**：控制面持 App 私钥 → 对**目标仓 + `contents:write`** 签发 installation
token（GitHub 固定 **1h**）→ 经**已有 claim 通道**下发（一次性 nonce、绑定 backend、
TTL≈租约 TTL）→ 租约侧写进 `0700` 目录（或干脆只放内存 + 短命 `credential.helper`
从本地小守护进程取）→ 到期前 `_sync_git_credentials` 续签。

**为什么是它**：①TTL 由 GitHub 保证（不依赖我们清理）；②可**按租约/按 lane 区分**
token，T7 直接消解；③**Kaggle 可用**（claim 通道已在生产验证）；④不引入"长期 PAT
在租约上"这个最坏形态。

**落点**：
- `colab-lab/harness/`：新增 `gitcred_mint.py`（调用 App API，私钥从进程外读）；`claim.py`
  复用（新增 payload 字段 `git_token` / `expires_at` / `repo`）；`executor_lease._sync_git_credentials`
  改为"mint → 投送 → 记录 expires_at"，并在 `ensure_lease_staging` 里加"过期即补投"。
- `bridge`：`internal/relay/policy.go` 的 `CredentialFingerprint` 增加 `repo`/`expires_at`
  声明；`codeg-mcp-relay.py` 对账时同时校验 repo 与未过期（防"换了别人的 token 也能过"）。
- Kaggle：`kaggle_lease.py` 的 dataset 里放 nonce（不放 token），bootstrap claim 时
  **一次拿到 token + 到期时间**。

**工作量**：5–8 人日（App 注册/私钥保管 + 两端改造 + 回测）。
**残余**：App 私钥在控制面（T5 不变）；1h 窗口内外带仍可能；GitHub 侧要确认
"installation token 推 protected branch 是否被规则挡住"（**未核实**）。
**Colab**：✅。**Kaggle**：✅（这是给 Kaggle 开写权限的最短路径）。

### C. P3：fine-grained PAT（低改动、低上限）

**做什么**：把 `newapi/.secrets/git-credentials` 的制备从"用户级 PAT"改为
"**单仓 + contents:write + 90 天**"的 fine-grained PAT，并在日历上到期前轮换。

**落点**：只改**制备流程**（仓外，本文不涉及代码）；`executor_lease.py` 加一条
"声明 max-age"的启动断言（`stat` mtime 超过 N 天即 `warning`/阻断）。
**工作量**：0.5 人日 + 每 90 天一次人工轮换。
**残余**：仍是长期明文（90 天 ≠ 短命）；T4/T1 半径缩到 1 仓，但**时间窗口没变**。
**Colab**：✅。**Kaggle**：➖（不改"没有写入端"这件事）。

### D. P4：deploy key（per-repo SSH）

**做什么**：每个目标仓一枚 deploy key（write），私钥落 staging，helper 改
`GIT_SSH_COMMAND` + `IdentitiesOnly`。

**落点**：`colab_templates.ensure_git_credentials`（加 ssh key 分支）、
`executor_lease._sync_git_credentials`（按仓投不同 key）、`.gitconfig` 的
`url.<ssh>.insteadOf`。
**工作量**：1–2 人日。
**残余**：私钥长期明文；但**天然 per-repo**、不绑用户（优于 PAT 的一点：可单独吊销、
不影响其他仓；也不会因"用户被攻破"而全失）。**注意**：deploy key 默认对
protected branch 无 bypass，需确认推送目标（**未核实**）。
**Colab**：✅。**Kaggle**：➖（同 C）。

### E. P5：SSH 证书（短命、可审计）

**做什么**：控制面跑一个 SSH CA；租约 bootstrap 用一次性 nonce 换 `ssh-keygen -s`
签出的**短命用户证书**（principals 绑 repo、`valid_after/before` ≤ 1h），
GitHub 侧把 CA 加为 `Trusted CA`（或走 deploy key 轮换）。

**落点**：新增 CA 服务（或 `ssh-keygen` 本地调用）+ `claim.py` 增加 `ssh_cert` 字段 +
`colab_templates` 的 ssh 分支。
**工作量**：6–10 人日（CA 运维 + GitHub 侧配置 + 回滚预案）。
**残余**：证书 TTL 内外带可行；GitHub 的 `Trusted CA` 是**账号级**信任，配错会扩大
半径（比 PAT 更"重"）。
**Colab**：✅。**Kaggle**：✅（claim 通道同样可用）。

### F. P6：加密 blob + key 分离（dataset 传密文 / Secret 放 key）

**做什么**：控制面把凭据用 AEAD（AES-GCM）加密成 `gitcred.enc` 放进私有 dataset；
解密 key 放 **Kaggle Secret**；bootstrap 用 `kaggle_secrets.UserSecretsClient`
取 key 并解密。key 与密文走**两条不同通道**，任一条泄露都不足以还原。

**落点**：`kaggle_lease.py:627-660`（`KernelNonceChannel` 加 `ciphertext` 模式 +
dataset 文件名）、`provider_bootstrap.py`（新增 `USER_SECRETS` 分支，见 §1.5 缺口）、
`claim.py`（可选：key 也走 claim，一次一用）。
**工作量**：4–6 人日。
**残余**：**只防静态暴露**（T3）；解密后仍在 `/work` 明文 → 对 T1/T4 无改善；
且 Kaggle Secret 对同 kernel 的所有代码可读（`UserSecretsClient` 无 per-lane ACL）。
**Colab**：➖（无 dataset/Secret 等价物；Colab Secrets 只在 UI 会话级，不可编程注入）。
**Kaggle**：✅ 但**只应作为 P1 的补充**，不能替代 TTL。

### G. P7：OIDC 换 token（结论：不可用）

Colab runtime 与 Kaggle kernel **都不提供**"租约身份"的可验证 OIDC：没有
`/.well-known/openid-configuration`、没有 workload identity、没有可签发的 subject。
即便自建 STS，也要先有一个"租约能证明自己是谁"的根——而这个根回到"控制面签发的一次性
nonce"（= 已有 claim 通道）。所以 OIDC 在结构上**退化为 P1/P2**，单独列项无收益。
（若将来 Colab 提供 workload identity federation，可把 P1 的 mint 换成"租约持 OIDC
token 直连 GitHub/GCP STS"，成本会显著下降——**记入观察项**。）

### H. P2（终局）：凭据代理 / 控制面代推

**做什么**：lane 侧 `git push` 打到一个 **127.0.0.1 的转发代理**（固定端口，只允许
`/owner/repo.git` 的 `git-receive-pack` 路径）→ 经**已有** lease↔控制面通道
（`_serve_exec_cmd` 的隧道面 / SSH -R / MCP relay）到控制面 → 控制面注入
`Authorization` 后转发 GitHub。**lane 侧无任何 token**；控制面可按 branch 前缀、
按 lane、按时间做**推送策略**（例如只允许 `fix|feat/*`，禁止 `beta|main`）。

两种实现路径：
- **H1（薄）**：租约侧 agent 的 `origin` 改成 `http://127.0.0.1:PORT/stickland1101/bridge.git`；
  代理进程随 bootstrap 起（在 `_GIT_CRED_STAGE_TEMPLATE` 同级加一个模板）。
- **H2（更薄，先验证价值）**：`git bundle create` → 经 **MCP `workspace_write`**（写控制面
  文件）交付 → 控制面侧 `git fetch <bundle> && git push`。**零新端点**，但受 16MB
  单行上限、无流式、并发/竞态要处理（本 lane 的发现在 lane-notify 调研里已实测过
  `workspace_write` 可写控制面）。

**落点**：租约模板（`colab_templates.py`）+ 控制面代理/推送器（`bridge` 新增
`internal/gitproxy` 或独立小服务）+ 部署（`deploy/docker/compose.control.yml` 一个新端口，
仅回环）。
**工作量**：10–15 人日（H2 可先 2–3 人日做 POC）。
**残余**：控制面成为唯一持凭据点（T5 不变，但**不再扩散**）；大 push 走控制面带宽；
lane 仍有"推任意内容"的能力（完整性风险，靠 branch 策略收）。
**Colab**：✅。**Kaggle**：✅（同一代理，Kaggle 从"只读"变"可写"）。

### I. 补充：本地凭据守护（P1 的租约侧形态）

**做什么**：lane 里跑一个 0600 UNIX socket 小守护：内存持 token，按
`{"host","path","op"}` 应答 `git credential fill`，只应答白名单 repo、只应答
`get`、每次应答写审计行（谁在什么 cwd 问了什么）；token 事实来源是 P1 的 mint，
不落盘。

**落点**：`colab_templates` 新模板 + `credential.helper` 指向
`!f() { exec /usr/local/bin/gitcred-ask; }; f`。
**工作量**：3–4 人日（在 P1 之上）。
**残余**：同进程可被同租约 root 读内存（`/proc/<pid>/mem`）；但**可审计**——
这是现状完全没有的。
**Colab/Kaggle**：✅/✅。

---

## 4. 最小闭环落地步骤（先做什么、后做什么）

原则：**先关掉"无代价就能拿"的路，再改凭据本体**。每一步都能独立回滚。

**Step 0（0.5 人日，纯运维）**
把 `newapi/.secrets/git-credentials` 换成**单仓 fine-grained PAT**（P3），记下到期日；
同时确认 GitHub 侧 `beta`/`main` 的 branch protection 状态（决定"就算拿到凭据能推什么"）。

**Step 1（1 人日，配置）**
接线 relay 指纹对账：
- 控制面投送后写 `~/.local/state/bridge/gitcred-fingerprint.json`（`0600`，含
  `source`/`sha256`/`repo`）；
- `codeg-mcp-relay.py` 支持从该文件读（而不是只从 env），compose 里挂上。
- 验证：把 staged 文件换成另一个内容（用**测试用的假凭据文件**，不是真值），
  relay 必须拒 `tools/call`（现有测试已覆盖判定逻辑，这里验"生产接线生效"）。

**Step 2（1–1.5 人日，租约侧行为）**
- helper 作用域化（`credential.<url>.helper` + `useHttpPath=true`，清掉全局兜底）；
- **单副本**：`ensure_git_credentials` 不再留 `~/.config/git/credentials`；
- **起手 scrub**：bootstrap 首段删除历史残留文件 + 清 IPython history 里的投送 cell；
- `ensure_lease_staging` 的 `_ready()` 从"非空+rc=0"升级为"指纹+未过期"。
- 验证：新租约上 `ls` 不应出现第二份凭据；`%history` 不应含 b64 形态的 cell。

**Step 3（5–8 人日，P1 主线）**
GitHub App + installation token + claim 下发 + 到期续签；Colab 先上（链路成熟），
Kaggle 后上（同一 claim 端点，先只给"只读 token"跑通，再开 `contents:write`）。
- 灰度：先只对**新租约**启用，旧租约继续用静态 PAT；用 `lease_id` 维度灰度。

**Step 4（10–15 人日，P2）**
凭据代理/代推。先做 H2 的 POC（bundle + `workspace_write`）验证"代推"语义够用
（含大 push 的上限），再决定是否上 H1 的完整代理。
- 完成判据：租约上**搜不到**任何 token 形态的文件；`git push` 仍成功。

**Step 5（收尾）**
删掉静态 PAT 的制备流程与所有 `~/.git-credentials` 副本（控制面 + 镜像），
把"租约上无凭据"写成 Gate0 的一部分（新的 lane 任务书模板里加一条自检）。

---

## 5. 回测方法（怎么证明"更安全"和"旧的真的失效"）

| 断言 | 测法 | 通过判据 |
|---|---|---|
| 旧凭据真的失效 | 在**控制面**用已吊销的 PAT 做一次 `git ls-remote`（**只测拒**，不打印凭据） | `rc≠0` / HTTP 401；且 GitHub 侧 PAT 列表显示已 revoke |
| 租约上不再有长命凭据 | 新租约上 `find / -name '*credential*' -newer /tmp/.lane-start`（只列路径）+ 扫 `/proc/*/cmdline` 是否含 b64 形态 | 无 token 形态文件；cmdline 无 base64 长串 |
| 指纹对账真生效 | 用**假凭据文件**替换 staged → 调任一 MCP 工具 | 返回 `credential-fingerprint-mismatch` 拒绝；恢复后放行 |
| helper 不能跨仓外带 | 在租约上 `git -c credential.helper=... ls-remote https://github.com/<other>/<repo>` | 无凭据应答（401/403），**不会**吐出 token |
| token 真的是短命 | 记下 `expires_at`，等到过期后 `git push` | 401；且 `_sync_git_credentials` 已在过期前续签（看 `gitcred_renew` 日志） |
| 半径真的缩到 1 仓 | 用该 token 试推**另一个仓** | 403（fine-grained/installation 的 repo 白名单生效） |
| 残留真的清掉 | 模拟"上一租约"留下 `~/.config/git/credentials` → 跑 bootstrap | bootstrap 后该文件不存在；审计日志有 `gitcred_scrub` 行 |
| 同租约隔离 | 两个 lane 并发，A 的 helper 只应答 A 的 repo | B 拿 A 的 cwd 也问不到 A 的 token |
| 代推（P2）不改语义 | lane 上 `git push origin fix/x`（无凭据） | 分支出现在 origin，`git ls-remote` 可见；租约侧无 token |
| 反例（防止"为了安全把活干死"） | 上面全部通过后，跑一次正常 lane 全流程（clone→commit→push→merge 请求） | 端到端成功，无人工干预 |

回测纪律：**任何**涉及凭据的测试都用"测试专用假凭据文件"，真值永不进入测试代码/日志；
验证"拒绝"时只看 rc/HTTP 码，不打印请求头。

---

## 6. 未核实项（明确写出来，避免被当成结论）

1. **PAT 的 scope / 类型**（classic 还是 fine-grained、是否覆盖 org、是否带
   `workflow`）——读内容被铁律禁止，仓内也没有 scope 校验代码。**只能靠制备侧确认**。
2. **生产 relay 进程是否已设** `CODEG_MCP_RELAY_GITCRED_FINGERPRINT`——
   仓内/compose 无接线（证据指向"未开"），但无法从租约侧读控制面进程环境。
3. **`beta`/`main` 的 branch protection 现状**（是否允许直接 push、PAT 是否有 bypass）。
   这直接决定 T1/T4 的"能不能改主干"。
4. **`newapi/.secrets/git-credentials` 的制备是谁、多久一次**——仓内无脚本
   （`rg 'git-credentials'` 在 colab-lab 只命中读取侧），推测为人工。
5. **Kaggle 的 `UserSecretsClient` 是否对 kernel 内任意代码可读**（P6 的前提）——
   按 Kaggle 文档应为是，但本 lane 未在 Kaggle 上实测。
6. **installation token 能否推 protected branch**（受 ruleset 约束），影响 P1 是否需要
   额外的 ruleset bypass 设计。
7. **租约回收后 `/work` 的持久性**：本机观测到"跨会话残留"（§1.3 的 mtime 差），
   但无法确定是 Colab 的 runtime 复用还是镜像层预置。
8. **`/work/bridge` 与本 lane 目录的属主关系**（全 root）是否在所有后端成立
   （modelscope/ssh provider 的 `HOME`/用户可能不同）。

---

## 7. 附录：代码位置索引

| 主题 | 文件:行 |
|---|---|
| 源/落点/helper 常量 | `colab-lab/harness/executor_lease.py:171-178` |
| 两个 HOME 的 helper 写入 | `executor_lease.py:184-213`（`GIT_CRED_DEFAULT_CONFIG_CODE`） |
| staging 审计（只 stat + rc） | `executor_lease.py:205-256`（`LEASE_STAGING_AUDIT_CODE`） |
| 分发前门禁 | `executor_lease.py:2391-2470`（`ensure_lease_staging`） |
| 凭据投送 | `executor_lease.py:2251-2311`（`_sync_git_credentials`） |
| 同步后触发 | `executor_lease.py:2245-2248` |
| bootstrap 预同步 | `executor_lease.py:2768-2782` |
| bootstrap 侧安装/自证 | `colab-lab/harness/colab_templates.py:22-33, 74-120` |
| bootstrap 硬关卡 / 跳过 | `colab-lab/harness/provider_bootstrap.py:975-983`；`187, 751, 1041` |
| nonce-claim 取 token | `provider_bootstrap.py:405-430`（`claim_config`/`load_token`） |
| 一次性 nonce 设计 | `colab-lab/harness/claim.py:20-45, 168-230` |
| Kaggle nonce 通道 | `colab-lab/harness/kaggle_lease.py:627-660`；`100`（claim URL） |
| Kaggle API key（另一类凭据） | `kaggle_lease.py:799`（`load_kaggle_credentials`） |
| relay 指纹对账（Python） | `bridge/deploy/codeg-mcp-relay.py:184-220`；`:46-56`（工具封禁） |
| 指纹对账（Go） | `bridge/internal/relay/policy.go:142-230`（`CredentialGuard`） |
| bridge 只读 git 状态（不代推） | `bridge/cmd/acp-remote/session_sync.go:404-430`（`captureGit`） |
| 执行端 API（token 鉴权） | `bridge/internal/server/server.go:249-259` |
| 部署接线现状 | `bridge/deploy/docker/compose.control.yml:222-224` |
