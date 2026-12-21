# cred-broker 卫生项 Step1-2：指纹对账生产接线 + helper 作用域/单副本/scrub/门禁升级

- 分支：`fix/lane-gitcred-hygiene-20261214`（基线 `origin/beta@da49e09`，合入目标 `beta`）
- 隔离目录：`/work/bridge-gitcred-hygiene-1797184308-19362`
- 会话临时目录：`/tmp/lane-gitcred-hygiene/`
- 只推分支；**未合入 beta/main，未部署、未重启任何容器/服务**。
- 本 lane **不碰任何真实凭据值**：所有测试用占位串（`fake-credential-vN`），
  对真实 staged 文件只做 `stat`（存在/权限），从未打开读取内容。

## 0. 读了什么、结论怎么变成改动

| 来源 | 采信的结论 |
|---|---|
| `docs/lane-gitcred-internal-20261214.md`（beta 已合入） | §0/§3A 的 **P0** 排序：①打开 relay 指纹对账（"成本≈接线"）；②helper 作用域化（`credential.<url>.helper` + `useHttpPath`，清全局兜底）；③单副本（不再留 `~/.config/git/credentials`）；④起手/会话结束 scrub；⑤staging 门禁从"非空 + `ls-remote rc=0`"升级。§1.6 指出 relay 指纹对账**默认关闭、只认 env、compose 无接线**；§2 T6（凭据替换）就是"换掉也过"。 |
| `docs/lane-gitcred-oss-20261214.md`（beta 已合入） | §2.12 `git-credential-store` 的 scope 语义（`credential.<url>.helper` 可做 URL 级限定，`store` 本身无限期）；§4 陷阱 2/3/4（root 下文件权限不隔离、scope 会自己变大、allowlist 缺省即全开）；§5.2/P0 的"控制面签 1h token"是后续 Step3，本 lane 不碰。 |
| cred-broker 设计报告 | **不在 `origin/beta`**（`git ls-tree origin/beta docs reports | grep cred-broker` 为空）。本 lane 不臆造其内容，只按上面两份已合入报告的 P0/Step1-2 落地；POC lane 4748 的动态密钥部分未被本 lane 触碰。 |

本 lane 只做**卫生项**：不改凭据投送通道（控制面 → `/work/gitcred-stage` 仍是唯一
副本来源）、不改凭据形态、不引入新服务、不联网。

## 1. 实现（4 个文件）

### 1.1 `deploy/gitcred_guard.py`（新增，360+ 行）

控制面/租约两侧共用的卫生工具（CLI + 可 import）：

| 能力 | 函数 | 说明 |
|---|---|---|
| 指纹 | `fingerprint(path)` | sha256 + 字节数 + 权限位 + mtime；**不返回内容** |
| 签发 | `build_declaration` / `write_declaration` | 声明含 `source/sha256/repo/branch/expires_at`，0600 原子写；**签发即记审计** |
| 校验 | `verify` / `_verify` | 指纹、来源、单仓作用域、到期、权限位、可选签名；**每次判定记审计** |
| 作用域对账 | `check_repo_allowed` | 工具要动的仓/分支必须落在声明内 |
| helper | `render_scoped_gitconfig` / `install_gitconfig` | `credential.<url>.helper` + `useHttpPath=true` + 全局 `helper =` 清空；幂等，保留非凭据段 |
| scrub | `scrub` / `residual_copies` | 只删"白名单副本候选 + 扫描根里形如凭据的文件"，保留唯一 staged 一份，返回 `residual` 自证 |
| 会话结束 | `end_session` | 删 staged + 声明 + 副本，并从 `.gitconfig` 摘掉引用该 staged 文件的 credential 段 |
| 签名（可选） | `sign_declaration` / `verify_signature` | HMAC-SHA256 覆盖 `source|sha256|repo|branch|expires_at`；配了 key 就必须验签 |

CLI：`fingerprint | issue | verify | scrub | end-session | render-gitconfig`。
所有输出只有 sha256/路径/判定，审计落 `gitcred-audit.jsonl`（0600）。

### 1.2 `deploy/codeg-mcp-relay.py`（Step1 生产接线）

- 新增 `CODEG_MCP_RELAY_GITCRED_DECL`（声明文件）与
  `CODEG_MCP_RELAY_GITCRED_AUDIT`（审计 JSONL），声明 schema 与 guard 完全一致；
- `credential_decl_policy()` 每次 `tools/call` 前对账：指纹 + 来源 + 单仓作用域 +
  到期 + 权限位 +（可选）签名；
- **兼容矩阵**（关键：不把现有 lane 干死）：
  | 状态 | 行为 |
  |---|---|
  | 未配 `..._DECL` | 完全旧行为（只认老的 `..._FINGERPRINT/SOURCE` env） |
  | 配了但声明文件不存在 | 门禁惰性（大多数 lane 不用 git 凭据），记一行 `declaration-absent` |
  | 声明文件存在且合法 | 放行并记审计（sha256/repo/branch/expires） |
  | 换包/换源/越界/过期/权限过宽/签名不符 | 拒绝 `tools/call`，错误码可定位 |
  | 读到过合法声明后又消失 | `credential-declaration-disappeared` 拒绝（sticky，防"删声明绕过"） |
- `_gitcred_audit()` 同时写 relay 日志与 JSONL 审计（**无凭据值**）。

### 1.3 `internal/relay/policy.go`（Go 侧同一语义）

- `CredentialFingerprint` 增加可选 `Repo/Branch/ExpiresAt`；
- `VerifyStagedCredential` 在指纹/来源对上后再 `verifyCredentialScope`（单仓形态、
  到期、fail-closed）；
- 新增 `CheckCredentialRepo`（越界仓/分支 → `ErrCredentialScope`）；空声明保持旧行为。

### 1.4 `deploy/docker/compose.control.yml` + `deploy/docker/Dockerfile`

- mcp-relay 注入 `CODEG_MCP_RELAY_GITCRED_DECL`（默认
  `/home/bridge/.local/state/bridge/gitcred-fingerprint.json`，即已挂载的 state 卷）、
  `..._AUDIT`、可选的 `..._HMAC_KEY`；显式置空即回旧行为；
- 镜像内新增 `gitcred_guard`（`/usr/local/bin/gitcred_guard[.py]`）。

## 2. 回测（逐项证据，全过）

命令都在隔离目录跑；Go 用 `/usr/local/go/bin/go`（镜像 PATH 未带）。

### 2.1 `go test ./...`（全仓）

```
$ go test ./...
rc=0        # 无 FAIL 行；internal/relay、cmd/bridge、cmd/acp-remote 等全 ok
```

### 2.2 `deploy/test_gitcred_guard.py`（新增，48 个断言点，全 PASS）

```
$ python3 deploy/test_gitcred_guard.py
OK: gitcred guard probes passed     rc=0
```

覆盖（节选，逐项对应任务书的回测要求）：

| 要求 | 断言 |
|---|---|
| 指纹匹配放行 | `verify-match-allows`、`verify-restored-allows` |
| 不匹配拒绝 | `verify-swapped-content-rejected`（`credential-fingerprint-mismatch`）、`verify-swapped-source-rejected`、`verify-missing-rejected` |
| 作用域 | `verify-decl-without-repo-rejected`、`check-repo-cross-repo-denied`、`check-branch-out-of-scope-denied` |
| 寿命/权限 | `verify-expired-rejected`、`verify-not-expired-allows`、`verify-group-readable-rejected` |
| helper 作用域化 | `helper-url-scoped`、`helper-http-path-on`、`helper-global-fallback-cleared`、`helper-no-second-copy`、`gitconfig-idempotent-one-block` |
| **换凭据不能蒙混过关** | `forged-decl-rejected-with-key`（`credential-signature-missing`）、`tampered-scope-breaks-signature`（`credential-signature-invalid`）；relay 侧 `relay-forged-signed-decl-denied` |
| scrub 后无副本残留 | `scrub-removes-copies`、`scrub-single-copy-residual-empty`、`scrub-keeps-staged`、`scrub-idempotent` |
| 会话结束 scrub | `end-session-ok`（`residual: []`）、`end-session-removed-staged`、`end-session-removed-decl`、`end-session-stripped-gitconfig`、`end-session-no-copy` |
| 审计不含凭据值 | `audit-has-fingerprint`、`audit-no-secret-value`、`audit-has-scrub-and-end` |
| relay 生产接线 | `relay-absent-decl-is-inert`、`relay-valid-decl-allows`、`relay-swapped-credential-denied`、`relay-restored-allows`、`relay-decl-disappeared-denied` |

### 2.3 `deploy/test_codeg_mcp_relay_sandbox.py`（26 个断言点，其中 12 个为本次新增，全 PASS）

```
$ python3 deploy/test_codeg_mcp_relay_sandbox.py
FAILS: []      rc=0
```

新增：`gitcred-decl-absent-inert`、`gitcred-decl-match-allows`、
`gitcred-decl-swap-denied`、`gitcred-decl-restored-allows`、
`gitcred-decl-expired-denied`、`gitcred-decl-missing-scope-denied`、
`gitcred-audit-records-fingerprint`、`gitcred-audit-no-secret`、
`gitcred-signed-decl-allows`、`gitcred-bad-signature-denied`、
`gitcred-missing-signature-denied`。

### 2.4 `internal/relay` Go 单测（新增 1 个用例）

`TestStagedCredentialScopeAndExpiryRejectUse`：作用域合法放行 / 非法仓拒 /
到期拒（错误含 `expired`）/ 到期时间不可解析拒 / 跨仓与越界分支拒 /
空声明不限制；并断言错误串**不含凭据内容**。

### 2.5 全部 `deploy/test_*.py`

```
test_codeg_mcp_relay_filter.py rc=0
test_codeg_mcp_relay_sandbox.py rc=0
test_codeg_mcp_workspace_socket.py rc=0
test_dockerfile_install.py rc=0
test_executor_target.py rc=0
test_gitcred_guard.py rc=0
test_lane_notify_inbox.py rc=0
```

### 2.6 CLI 端到端（假凭据，`/tmp/lane-gitcred-hygiene/cli`）

```
issue  -> ok=true, sha256=fd546e80…, sig=b2a951fe…（无凭据值）
verify -> ok=true, violations=[]
swap   -> ok=false, code=credential-fingerprint-mismatch (rc=1)
scrub  -> removed=[home copy, scan copy], residual=[], ok=true
end    -> removed=[staged, declaration], residual=[], ok=true
find /tmp/lane-gitcred-hygiene/cli ... -> 只剩 gitcred-audit.jsonl
grep -c 'fake-credential\|fake-user' gitcred-audit.jsonl -> 0
```

## 3. 残余风险 / 边界（写清楚，别当成"已解决"）

1. **凭据仍是长命明文**：本 lane 只做 P0 卫生项，不缩短寿命、不改 PAT scope；
   T1/T4 的半径要靠后续 Step3（GitHub App 1h token）才真正收窄。
2. **指纹对账只证明"文件没被换"**：不阻止 lane 自己读凭据并外带（T4）。
3. **声明文件与 staged 文件同在租约 root 可写面**：未配
   `CODEG_MCP_RELAY_GITCRED_HMAC_KEY` 时，攻击者换凭据 + 重写自洽声明仍能过；
   **配了签名 key 才能挡住这条路**（key 只应放控制面，且不随 state 卷进租约）。
   compose 默认未设 key —— 这是刻意的：默认值必须能直接部署而不炸，签名是加档。
4. **helper 作用域化落在租约侧**（colab-lab `colab_templates.py` /
   `executor_lease.py`，不在本仓）：本 lane 交付的是"可被两侧调用的同一实现 + 门禁"，
   接线到租约 bootstrap 的改动属于 colab-lab 仓，未在本 lane 动（避免跨仓越界）。
5. 未核实项沿用内部报告 §6（PAT scope、branch protection 等），本 lane 未新增结论。

## 4. 一个需要披露的副作用

早期版本的自测脚本用**默认副本候选**跑 scrub，删掉了本租约上的历史残留副本
`/root/.config/git/credentials`（内部报告 §1.3 记录的那份 128B 副本）。
- 未读取/打印该文件内容；只按路径 `unlink`。
- 该副本不是 helper 的指向目标（`/root/.gitconfig` 指向 `/work/gitcred-stage/...`），
  删掉不影响本会话的 git 认证；唯一 staged 副本未动。
- 已修正：`scrub` 现在支持 `GITCRED_COPY_CANDIDATES` **整体覆盖**候选列表，测试
  一律用它，绝不触碰宿主真实路径；`test_gitcred_guard.py` 全程只用临时目录。

## 5. 什么时候会被生产用到（接线清单）

1. 控制面投送 staged 凭据后执行
   `gitcred_guard.py issue --staged /work/gitcred-stage/.git-credentials --repo <owner/name> --branch <branch>`
   （可选 `--hmac-key-file`、`--gitconfig`）→ 写 `gitcred-fingerprint.json`；
2. relay 侧（本仓 compose 已接线）读到即开始对账，审计落 `gitcred-audit.jsonl`；
3. 租约 bootstrap 起手 / 会话结束时调用 `gitcred_guard.py scrub` / `end-session`；
4. 回滚：把 `CODEG_MCP_RELAY_GITCRED_DECL` 置空即回到改动前的行为。
