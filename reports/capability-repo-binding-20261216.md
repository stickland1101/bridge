# capability 按 folder 选仓修复 — 20261216

Lane: `lane-capbinding0900` · Branch: `fix/capability-repo-binding-20261216`
Marker: `CAPABILITY-REPO-BINDING-0900-DONE`
Baseline: `beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`

## 结论

capability 之前只有一个静态 repo 绑定：`acp-remote` 从
`BRIDGE_CRED_DECLARATION_FILE` 读出 `stickland1101/bridge.git`，
所有 folder（包括 `/home/collin/colab-lab`）都拿这个绑定去 broker 派生。
生产配置又把 lease 精确收窄到 `bridge.git`，于是 colab-lab folder 的
派生结果是「bridge token 去访问 colab-lab」，relay 返回
`repo-not-allowed` / HTTP 403。`fix/cred-beta-push-scope-20261216`
（`914ef10`）只修复了「derive 请求不再丢 `spec.Repo`」，没有修复
「派发时应该选哪个 repo」；本分支补上后者。

修复不把 lease 放宽成 `stickland1101/*.git`。merge grant 的安全策略在
`LeaseSpec.Validate` / `Store.Issue` / `Authorize` 三层都拒绝 wildcard repo，
放宽会同时破坏 merge 精确仓约束。正确做法是：

1. 按实际派发 folder 的 git `origin` 选精确仓（operator 可用
   `BRIDGE_CRED_REPO` 显式 pin）；
2. 每个精确仓使用自己的父 lease token，由 0600 的
   `BRIDGE_CRED_LEASE_TOKEN_MAP` 选择；
3. bridge folder 仍是 `stickland1101/bridge.git` 单仓精确绑定，绝不产生
   wildcard。

## 现场证据

- 2026-12-16T02:00Z 本 lane 复现：
  - `git ls-remote <cap-url>/bridge.git refs/heads/beta` → `f8607c239a...`；
  - `git ls-remote <cap-url>/colab-lab.git refs/heads/main` →
    `fatal: ... The requested URL returned error: 403`。
- 派发端运行配置（控制面读取，路径 `/home/collin/.config/bridge/`）：
  `cred-lease.json` 与 `lease-dispatch.json` 的 `repo` 都是
  `stickland1101/bridge.git`；
  `acp-remote.env` 为 `BRIDGE_CRED_DISPATCH=on`、
  `BRIDGE_CRED_DISPATCH_MODE=lease`、`BRIDGE_CRED_CAPABILITY_ONLY=on`，
  只配置了一个 `BRIDGE_CRED_LEASE_TOKEN_FILE`。
- 同目录的 `*.bak-20261216-exactrepo` 备份中 `repo` 是
  `stickland1101/*.git`。说明 2026-12-16 的 exactrepo 变更把通配 lease
  收窄为 bridge.git；本分支不撤销该安全收窄，而是给每个仓独立精确 lease。
- 生产镜像仍可能是旧 `bridge-control-git:sha-37f345c-git`；其
  `checkAncestry --depth=1` 误判和 promisor/`tree:0` 400 是另一个独立问题，
  见 `reports/cred-beta-push-scope-20261216.md`，本分支不改 broker 这部分。

## 绑定选择路径

派发时（`cmd/acp-remote/cred_dispatch.go` 的
`issueDispatchCredentialHandle`）按以下顺序构造最终 `spec.Repo`：

```
BRIDGE_CRED_DECLARATION_FILE (declaration repo)
        │  fallback only
        ▼
selectDispatchRepo(localCwd, declared, pin)
  1. BRIDGE_CRED_REPO 显式设置（RepoPinned） → 直接使用（操作员 pin）
  2. localCwd 是 git worktree
       git -C <folder> config --local --get remote.origin.url
       → repoFromRemoteURL：https / ssh / git / scp-like / relay URL
       → canonical exact owner/repo.git
       → checkDeclaredOwner：owner 必须与 declaration 一致
  3. 非 git folder / 无 origin → declaration（旧行为）
        │
        ▼
leaseTokenFileForRepo(selectedRepo, source)
  - map 中有该精确仓 → 该仓自己的父 lease token 文件
  - 没有 map，或非 folder 的 declaration 仓 → 单一
    BRIDGE_CRED_LEASE_TOKEN_FILE（兼容旧配置）
  - folder 选出的仓与 declaration 不同、且 map 没有它 → fail closed：
    `no lease token mapped for folder repo ...`
        │
        ▼
readLeaseTokenFile(tokenPath)  // 每次派发重读，0600 / 绝对路径 / 非 symlink
        │
        ▼
AdminClient.DeriveFromLease(parent, spec)   // spec.Repo 已含 folder 选出的精确仓
        │
        ▼
broker LeaseIssuer.Derive + Capability.Authorize
  - parent repo 必须覆盖 child repo（精确，不收窄到 wildcard）
  - merge grant 必须精确 repo
  - 最终 capability 绑定 colab-lab.git，而不是 bridge.git
```

`selectDispatchRepo` 解析出的 folder 仓永远精确，不会返回 `*`。即使
declaration 是 `stickland1101/*.git`，bridge folder 也得到
`stickland1101/bridge.git`。

## 代码改动

- `cmd/acp-remote/cred_repo_binding.go`（新增）
  - `selectDispatchRepo`：folder origin 优先、pin 最高、非 git folder 回退
    declaration；owner 不一致直接拒绝，避免 fork/typo 静默拿到同 owner 的
    另一个仓 token。
  - `repoFromRemoteURL`：支持 `https://`、`ssh://`、`git://`、scp-like
    `git@host:owner/repo.git`、裸 `owner/repo.git`，也支持生产 relay URL
    `https://code.stickland.top/v1/cred/v1/git/git/github/owner/repo.git`；
    拒绝本地路径、相对路径、`file:`、单段路径和通配；错误不打印 URL 里的
    凭据。
  - `credLeaseTokenMapFile` / `parseLeaseTokenMapFile`：
    `{"version":1,"tokens":{"owner/repo.git":"/abs/path.token"}}`；
    绝对路径、regular file、非 symlink、0600、≤1 MiB、无未知字段、无尾随
    JSON、repo 归一化去重、token 路径绝对；key 必须是精确仓，wildcard 拒绝。
  - `leaseTokenFileForRepo`：精确仓映射优先；未映射的 folder 仓显式失败，
    不静默回退到 declaration 的 bridge token。
- `cmd/acp-remote/cred_dispatch.go`
  - 新增 `BRIDGE_CRED_LEASE_TOKEN_MAP`、`LeaseTokenFiles`、`RepoPinned`。
  - lease 模式要求 token file 或 token map 至少一个；map 仅 lease 模式合法；
    map 在启动时解析（结构/权限），token 文件在每次派发重读。
  - 在 `spec.Session` 之后、`DeriveFromLease`/`Issue` 之前调用
    `selectDispatchRepo`；失败日志 `CRED-DISPATCH-REPO-ERR`，
    capability-only 下 fail closed。
  - 成功日志 `CRED-DISPATCH-REPO`；`CRED-DISPATCH-LEASE` 增加
    `repo=` 与 `binding=folder|declaration`，便于回测时确认选择路径。
- `internal/credbroker/capability.go`
  - 新增 `NormalizeRepoBinding`（精确、拒 wildcard、小写 `owner/repo.git`）
    与 `RepoBindingOwner`（owner 段解析；repo 段允许 wildcard，仅用于
    owner guard）。
- `deploy/acp-remote.env.example`、`deploy/lease-token-map.example.json`
  - 记录 map 格式与逐仓 token 配置；示例不包含真实 token。

## 测试

执行（隔离 HOME，GIT_TERMINAL_PROMPT=0）：

```
go test ./cmd/acp-remote -run 'TestRepoFromRemoteURL|TestSelectDispatchRepo|TestParseLeaseTokenMapFile|TestLeaseTokenFileForRepo|TestIssueDispatchFolderSelectsExactRepo' -count=1
# ok github.com/stickland1101/bridge/cmd/acp-remote 0.861s

go test ./cmd/acp-remote ./internal/credbroker ./internal/credtools ./internal/credgate -count=1
# ok github.com/stickland1101/bridge/cmd/acp-remote 86.382s
# ok github.com/stickland1101/bridge/internal/credbroker 51.600s
# ok github.com/stickland1101/bridge/internal/credtools 0.177s
# ok github.com/stickland1101/bridge/internal/credgate 0.023s
```

新增回归覆盖：

- `TestRepoFromRemoteURL`：https/ssh/scp/relay/bare；本地路径、`file:`、
  单段、wildcard 拒绝；错误不泄露 URL 凭据。
- `TestSelectDispatchRepoFromFolder`：colab folder 及其子目录 →
  `owner/colab-lab.git`；bridge folder 在 wildcard declaration 下仍是精确
  bridge；非 git folder 回退 declaration；`BRIDGE_CRED_REPO` pin 优先。
- `TestSelectDispatchRepoOwnerGuard`：不同 owner 的 folder 被拒绝。
- `TestParseLeaseTokenMapFile`：大小写归一化、重复拒绝、0600/绝对路径/
  非 symlink/无未知字段/无尾随 JSON/拒 wildcard。
- `TestLeaseTokenFileForRepo`：逐仓 token 优先、未映射 folder 拒绝、
  declaration/非 git 回退、单 token 旧配置兼容、wildcard declaration 仅
  作为 broker 收窄入口。
- `TestIssueDispatchFolderSelectsExactRepo`：stage7 broker 端到端回归。
  declaration 为 `owner/bridge.git`，父 lease 为 `owner/colab-lab.git`，
  token map 指向 colab；runner 的 folder 是 colab worktree，派发得到的
  capability `Repo == "owner/colab-lab.git"`、无 wildcard、非 Shared、
  `Lease=lease-7`、`Lane=lane-b`。

## 部署后 colab lane clone+push 回测

以下步骤只作为部署后验证，不在本分支执行；本分支不部署、不重启、不改生产
配置。前提：broker/acp-remote 镜像同时包含 `914ef10` 的 derive repo 修复、
beta 既有 ancestry/gzip 修复和本分支。

1. **给每个仓建精确父 lease**（不要用 `owner/*.git`）。以 colab 为例：
   `repo: "stickland1101/colab-lab.git"`，`backend`/`lane` 与派发一致，
   grants 用 `git/github` + `fetch,push`，`ref_allow` 放
   `refs/heads/fix/*`（`main` 只用于 fetch，不需要放进 push allowlist；
   保护分支不能进普通 push grant）。bridge 的 lease 保持
   `repo: "stickland1101/bridge.git"`；merge 批如需 beta，单独使用
   `merge_ref: "refs/heads/beta"` 的精确 merge grant。
2. **启动逐仓 cred-lease watcher**，每个实例使用不同的 spec / env 输出 /
   token 输出，例如：
   ```
   BRIDGE_CRED_LEASE_BOOTSTRAP=on \
   BRIDGE_CRED_ADMIN_SOCKET=/home/collin/.local/state/bridge/cred-broker/admin.sock \
   BRIDGE_CRED_URL=https://code.stickland.top/v1/cred \
   BRIDGE_CRED_LEASE_SPEC=/home/collin/.config/bridge/cred-lease-colab-lab.json \
   BRIDGE_CRED_LEASE_ENV_FILE=/home/collin/.config/bridge/lease-colab-lab.env \
   BRIDGE_CRED_LEASE_TOKEN_FILE=/home/collin/.local/state/bridge/cred-broker/lease-colab-lab.token \
   cred-lease watch
   ```
   bridge/one-agent/newapi 各自重复，token 文件不能共用。
3. **写 0600 映射**（绝对路径、非 symlink；repo key 精确）：
   ```
   {
     "version": 1,
     "tokens": {
       "stickland1101/bridge.git": "/home/collin/.local/state/bridge/cred-broker/lease-bridge.token",
       "stickland1101/colab-lab.git": "/home/collin/.local/state/bridge/cred-broker/lease-colab-lab.token",
       "stickland1101/one-agent.git": "/home/collin/.local/state/bridge/cred-broker/lease-one-agent.token",
       "stickland1101/newapi.git": "/home/collin/.local/state/bridge/cred-broker/lease-newapi.token"
     }
   }
   ```
4. **acp-remote.env** 增加
   `BRIDGE_CRED_LEASE_TOKEN_MAP=/home/collin/.config/bridge/lease-tokens.json`，
   保留 `BRIDGE_CRED_LEASE_TOKEN_FILE` 作为非 git folder / declaration 的
   回退。重启 acp-remote 后检查启动期 map 校验通过（坏文件会在启动时
   fail closed，而不是首个 dispatch 才 403）。
5. **colab clone 回测**：在 colab 执行端，先确认有 capability helper
   （`bridge cred doctor`，不得匿名 clone 私仓），然后 clone 到带唯一后缀的
   隔离目录：
   ```
   git clone --filter=tree:0 --single-branch --branch main \
     https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git \
     /work/colab-lab-lane-capbinding0900
   ```
   预期：不再 403；`git -C ... remote get-url origin` 是 relay URL；
   `git -C ... config --local remote.origin.url` 能被 folder 选择器解析为
   `stickland1101/colab-lab.git`。若出现 `expected 'packfile'`，按旧 broker
   promisor 400 记录为新问题，不当成授权失败。
6. **push 回测**：在 clone 中创建一个无业务影响的 marker 分支并只推该分支：
   ```
   git -C /work/colab-lab-lane-capbinding0900 switch -c fix/capbinding0900-smoke
   git -C ... commit --allow-empty -m 'test: capability repo binding smoke'
   git -C ... push origin HEAD:refs/heads/fix/capbinding0900-smoke
   git ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git \
     refs/heads/fix/capbinding0900-smoke
   ```
   预期 push 成功且 `ls-remote` 看到同一 SHA；不要 push `beta`/`main`。
7. **日志核对**：控制面 `CRED-DISPATCH-REPO ... selected=stickland1101/colab-lab.git`
   和 `CRED-DISPATCH-LEASE ... repo=stickland1101/colab-lab.git
   binding=folder`；bridge folder 的日志必须是
   `selected=stickland1101/bridge.git`，且 `h.Repo` 中不能出现 `*`。

## Gate0 / 隔离

- 本 lane 执行端 hostname `8543936a6ff8`（12 位 hex 本身不作数）；正面核查
  `/work` 存在、`df` 可用约 107G（>20G）、目标 bridge 仓经 capability URL
  `ls-remote`/clone 可达，未命中控制面 `hcss-ecs-47d5`，故未 BLOCKED。
- 源仓：`/tmp/lane-capbinding0900/repo`，`--filter=tree:0 --single-branch
  --branch beta`；临时/日志/测试资产均在 `/tmp/lane-capbinding0900/`。
- 分支操作只用 `ls-remote` 和本地对象；未使用 `--no-filter` /
  `--unshallow` / `--find-object` / 批量 blob 比对；未推 beta/main，未部署、
  未重启、未改生产配置。
- colab-lab 目标 checkout `/work/colab-lab` 当前不存在；本 lane 未匿名 clone
  私仓，仅用 capability 凭据做只读 `ls-remote` 复核 403。

## 新问题

1. **colab-lab.git 403 的生产解除仍依赖部署和配置**：本分支只修派发端
   选仓；线上旧 `lease-dispatch.json` 仍精确到 bridge、旧镜像仍可能缺
   `914ef10`/ancestry/gzip 修复。未部署前 colab lane 仍会 403；需按上面
   「部署后回测」配置四份精确 lease + token map 并部署同一镜像。
2. **旧 broker promisor/`tree:0` fetch 400**：`expected 'packfile'` 的旧镜像
   问题需要新镜像部署后回测；本 lane 的 bridge 源 clone 使用 `tree:0` 成功，
   但 colab 回测仍应单独确认。
3. **MCP get_session_info(5436/5437) 失败**：broker round-trip
   `No such file or directory`；本 lane 未能读取这两个 session 的实时状态，
   相关结论来自现场命令与运行配置。
4. **`bridge status -v` 缺 `/tmp/.config/bridge/backends.json`**：本 lane
   未依赖该文件；留作运维缺口。
