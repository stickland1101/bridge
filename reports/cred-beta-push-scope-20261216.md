# cred beta push scope 403 根因与修复 — 20261216

Lane: `lane-betapush0428` · Branch: `fix/cred-beta-push-scope-20261216`
Marker: `CRED-BETA-PUSH-SCOPE-0428-DONE`
Baseline: `beta` @ `0037a6836293e1ce7ee80c4c5752295c625deb59`
（隔离目录 `/work/lane0428-01`；开工时远端 `fix/cred-beta-push-scope-20261216`
不存在，`beta=0037a6836293e1ce7ee80c4c5752295c625deb59`、
`main=6e3c366013fb35ae85cf3a8b534da1e691c54e2f`。）

## 结论

`beta` push 的 HTTP 403 有两个相互独立、但都会表现为 403 的原因，需分别处理：

1. **bridge 合并提交推 beta 的 403 是已部署 broker 旧镜像的 ancestry 误判，
   不是 capability grant/`allow_integration` 缺失。** 线上仍运行
   `bridge-control-git:sha-37f345c-git`（`37f345c`），其旧 `checkAncestry`
   只以 `--depth=1` 拉取本次 push 的 ref tip；当 push 的是 merge commit 且
   分支 tip 已在远端 advertisement 中（client 不在 pack 重复发送第二 parent）
   时，临时 mirror 缺第二 parent，`git merge-base --is-ancestor` 失败，旧代码
   fail-closed 误判 `non-fast-forward` 返回 403。beta 已有修复
   （`3d777c6`/`3e52248`）及 gzip/multi-refspec 修复（`b1a91f1`/`4ea47bc`），
   但未部署。
2. **四仓（bridge/colab-lab/one-agent/newapi）的声明 repo 在 lease derive 时
   被丢弃，是真实存在的 scope 代码缺口。** 修复前 `AdminClient.DeriveFromLease`
   与 `LeaseClient.Derive` 都不发送 `spec.Repo`，broker `LeaseIssuer.Derive`
   永远继承 parent lease 的 `Repo`；因此声明里写另一个 repo 的 lane 仍会拿到
   parent 的 repo 绑定（最终 `repo-not-allowed` 403），wildcard parent 也不会
   收窄到声明的精确 repo；同 lane 带更窄 grants 时还会直接复用更宽的 lease
   token。本分支修复此问题：repo 绑定随 derive 请求传递，broker 校验必须被
   parent 覆盖、收窄必须精确、merge grant 必须精确 repo；同 lane 只有在既
   不窄化 repo 也不窄化 grants 时才共享 lease token。

**本分支不推 `beta`/`main`，只推 `fix/cred-beta-push-scope-20261216`。**
生产要解除 403，需要把含本修复及 beta 既有 ancestry/gzip 修复的镜像部署，
并为四仓分别配置精确 repo 的 lease/declaration（含 `merge_ref: refs/heads/beta`）。

## 403 根因证据链（bridge merge0218）

- 现场：`bridge` beta tip `0037a6836293e1ce7ee80c4c5752295c625deb59`；
  merge0218 本地合法 merge commit `0fb0fb121ece105d0fa39e88054c34cc2974e313`
  （first parent 即当时远端 beta tip），单独 push beta 返回
  `error: RPC failed; HTTP 403 curl 22 ...` / `send-pack: unexpected disconnect`。
- broker 审计记录：
  `{"op":"push","scope":"refs/heads/beta","decision":"deny","code":"non-fast-forward"}`。
- `GIT_TRACE_CURL` 的 `POST /git-receive-pack` 仅 1595 字节：23 条 `shallow`
  行 + 1 条 `beta` command + flush + 197 字节单提交 pack；第二 parent 不在
  pack 中。旧 mirror 只 fetch `--depth=1` 的 beta 旧 tip，缺第二 parent，
  本地报 `Could not read <第一父>`，旧 `checkAncestry` 将该错误当作非 FF。
- 旧部署版本证据：`docs/cred-broker-capability-update-20261215.md` 记录运行中
  镜像为 `bridge-control-git:sha-37f345c-git`；`reports/cred-broker-multirefspec-20261216.md`
  记录同款旧 `checkAncestry` 误拒与 beta 的 `3d777c6`/`3e52248` 修复；该报告
  同时确认旧镜像缺 `b1a91f1`/`4ea47bc` gzip 解码修复。
- 本次 live 复核（2026-12-15T21:09Z）：
  `GET https://code.stickland.top/v1/cred/healthz` = 200；
  `GET https://code.stickland.top/v1/cred/v1/capability/self` = 404
  （旧镜像早于 capability-self 路由），`ls-remote` 仍为
  `beta=0037a683...`、`main=6e3c3660...`。说明线上仍是旧部署，本次未尝试
  推 beta，也未通过旧 broker 做破坏性写操作。

## 本分支代码修复

变更文件：

- `internal/credbroker/leasebootstrap.go`
  - `DeriveSpec` 新增 `Repo`（可选，空表示继承 parent；非空必须被 parent
    覆盖）。
  - `LeaseIssuer.Derive`：校验声明 repo；若与 parent 不同则必须是精确
    `owner/repo` 且匹配 parent 绑定（wildcard parent 可收窄到精确 repo），
    否则返回 `lease-scope-denied`；派生 child 的 `IssueInput.Repo` 使用
    收窄后的 repo。若最终 grants 含 merge 目标，强制 repo 必须是精确绑定。
  - 同 lane 只有在 `grants` 为空且 repo 未收窄时才返回 parent lease token；
    带更窄 grants 或 repo 收窄时改为派生 child，避免把更宽的 lease token
    泄漏给更窄的声明。
  - 新增 `sameRepoBinding`（忽略大小写和 `.git` 比较解析后的绑定）与
    `grantsHaveMerge` 辅助。
- `internal/credbroker/leasebootstrap_client.go`：`leaseDeriveRequest` 增加
  `repo`，`LeaseClient.Derive` 发送 `spec.Repo`。
- `internal/credbroker/leasebootstrap_http.go`：`handleLeaseDerive` 将
  `req.Repo` 传入 `DeriveSpec`。
- `internal/credbroker/dispatch_client.go`：`AdminClient.DeriveFromLease`
  的请求体增加 `repo` 并发送 `spec.Repo`（`cmd/acp-remote` 已从
  declaration 的 `DispatchSpec.Repo` 传入）。
- 测试：
  - `leasebootstrap_derive_test.go` 新增 wildcard repo 收窄、精确 parent
    拒绝跨仓 derive、merge grant 精确 repo/拒绝跨仓、同 lane 窄化 grants
    必须派生 child 的回归。
  - `dispatch_client_test.go` 新增 `AdminClient.DeriveFromLease` 确实发送
    declaration repo 的回归。
  - 既有 merge 第二 parent FF、删除策略、`allow_integration` 仅 lease 可发、
    lease derive 不可扩权等测试全部保留并通过。

## 部署与 entry/declaration 更新方案

### 1. 部署 broker 镜像（解除 bridge 403 与 scope 代码缺口）

1. 以本分支（或将其 commit 合入 beta 后构建）重建控制面镜像；镜像 commit
   必须同时包含：
   - `3d777c6` / `3e52248`：ancestry 全量镜像复验修复；
   - `b1a91f1` / `4ea47bc`：gzip 解码/转发修复；
   - 本分支 `fix/cred-beta-push-scope-20261216`：derive repo 传播/收窄修复。
2. 部署后用 `docker inspect` 核对镜像 sha/digest 不再是
   `bridge-control-git:sha-37f345c-git`；确认 broker 进程健康
   `GET /v1/cred/healthz` 200，且 `GET /v1/cred/v1/capability/self` 不再 404
   （401 表示路由已在新镜像、但未带 token，属预期）。
3. 若只升 broker 未更新 lane 镜像，至少确保 `acp-remote`/`cred-lease` 使用
   同一 commit 的二进制（`cred-git-helper`、`cred-lease`、`acp-remote` 在
   本分支/新镜像中一起构建）。

### 2. 四仓各自配置精确 repo 的 lease 与 declaration

> 设计约束：merge grant（`merge_ref: refs/heads/beta` 或 legacy
> `allow_integration`）只允许绑定**精确** `owner/repo`，不能绑定 wildcard；
> 因此四个仓必须分别使用各自的 lease（不同 `lease`/`lane`，精确 `repo`），
> 不能用一个 wildcard lease 承载四仓 beta merge。`entry` 使用 broker keystore
> 的 GitHub entry 名（生产按实际配置，例如 `github`），并确认该 entry 的
> `ops` 含 `fetch`/`push`、`refs` 覆盖 `refs/heads/beta`。

以每个仓的 `owner/repo` 替换下面模板（四仓示例：`stickland1101/bridge.git`、
`stickland1101/colab-lab.git`、`stickland1101/one-agent.git`、
`stickland1101/newapi.git`；若实际 owner 不同以生产配置为准）：

`/home/collin/.config/bridge/cred-lease-<repo>.json`（0600）：

```json
{
  "trace": "lease-cred-beta-<repo>",
  "session": "session-cred-beta-<repo>",
  "lane": "lane-cred-beta-<repo>",
  "backend": "colab",
  "lease": "lease-cred-prod-<repo>",
  "repo": "stickland1101/<repo>.git",
  "ttl_s": 900,
  "max_ttl_s": 28800,
  "renew_interval_s": 300,
  "max_renews": 48,
  "grants": [
    {
      "entry": "github",
      "ops": ["fetch", "push"],
      "ref_allow": ["refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/investigate/*", "refs/heads/beta"],
      "merge_ref": "refs/heads/beta"
    }
  ]
}
```

要点：

- `repo` 必须是精确 `owner/repo.git`（不能 wildcard）；四个仓各自一份 lease
  文件，不要共用同一个 `lease` id。
- `ref_allow` 保留 lane 前缀，并显式包含 `refs/heads/beta`（与
  `merge_ref`/legacy `allow_integration` 配套）；不要用 `refs/heads/beta/*`
  代替 `refs/heads/beta`；`ref_deny` 不能包含 `refs/heads/beta`。
- `entry` 的 keystore policy `refs` 必须覆盖 `refs/heads/beta`，且允许 push；
  `merge_ref` 必须带 push，force/delete 不能与 merge grant 同开（lease
  validation 会拒绝）。
- 启用 `cred-lease` profile（默认 `up -d` 不含它）：
  `docker compose -f deploy/docker/compose.control.yml --profile cred-broker --profile cred-lease up -d cred-broker cred-lease`；
  确认 `lease.token` 与 `lane.env` 为 0600，且 `BRIDGE_CRED_LEASE_BOOTSTRAP=on`。
- `acp-remote` 的 `acp-remote.env`（0600）使用 lease 模式并与声明一致：

```dotenv
BRIDGE_CRED_DISPATCH=on
BRIDGE_CRED_DISPATCH_MODE=lease
BRIDGE_CRED_CAPABILITY_ONLY=on
BRIDGE_CRED_LEASE_BOOTSTRAP=on
BRIDGE_CRED_ADMIN_SOCKET=/home/collin/.local/state/bridge/cred-broker/admin.sock
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
BRIDGE_CRED_DECLARATION_FILE=/home/collin/.config/bridge/lease-dispatch-<repo>.json
BRIDGE_CRED_LEASE_TOKEN_FILE=/home/collin/.local/state/bridge/cred-broker/lease.token
BRIDGE_CRED_LEASE_END=on
```

- dispatch declaration（`lease-dispatch-<repo>.json`）中的 `repo` 必须与对应
  lease 的精确 repo 一致，grants 可只声明该仓的 `ref_allow` 和
  `merge_ref`/`allow_integration`；**若声明 repo 与 lease repo 不一致，修复后
  broker 会在 derive 阶段返回 `lease-scope-denied`，不会再静默给出 parent
  repo**。
- 检查 `BRIDGE_CRED_CAPABILITY_ONLY=on` 与 `BRIDGE_CRED_LEASE_BOOTSTRAP=on`
  同时开启（若 capability-only 开启而 lease bootstrap 关闭，`cred-lease`
  会以 exit 2 拒绝回退静态 PAT）。

## 部署后四仓 beta push 回测步骤

> 以下由 keeper 在部署新镜像并配好四份精确 repo lease/declaration 后执行；
> 本 lane 不直接推 beta。

对每个仓 `<repo>`（bridge、colab-lab、one-agent、newapi）分别执行：

1. **预检**：
   - `docker inspect` 确认 broker 镜像不是 `sha-37f345c-git`，且包含上述
     ancestry/gzip/scope 修复；
   - `curl -sS -o /dev/null -w '%{http_code}\n' https://code.stickland.top/v1/cred/healthz`
     期望 200；
   - `curl -sS -o /dev/null -w '%{http_code}\n' https://code.stickland.top/v1/cred/v1/capability/self`
     期望 401（不再 404；带有效 token 的 lane 可进一步核对 `merge_refs`）；
   - 确认该仓 lease/declaration/keystore entry 的 `repo` 精确一致、`entry.refs`
     覆盖 `refs/heads/beta`、`cred-lease` 容器 healthy、`lease.token` 0600。
2. **基线**：`git ls-remote <broker-repo-url> refs/heads/beta`，记录 tip。
3. **分支推送仍正常**：从 beta 拉出 `fix/beta-scope-backtest-<repo>`，提交
   一个空/文档变更，`git push origin HEAD:refs/heads/fix/beta-scope-backtest-<repo>`，
   期望成功且 `ls-remote` 头一致（覆盖修复后普通 fix 分支不回归）。
4. **合并提交单独推 beta（原失败路径）**：
   - 在本地 beta 上 `git merge --no-ff fix/beta-scope-backtest-<repo>` 生成
     第二 parent 的 merge commit；
   - **只** `git push origin HEAD:refs/heads/beta`（不要同时 push 分支）；
   - 期望 rc=0；`git ls-remote ... refs/heads/beta` 等于本地 merge commit；
   - 若仍 403，查 broker 审计 `op=push, scope=refs/heads/beta, code`：
     - `non-fast-forward` 且请求仍是小 pack/shallow 行：镜像仍未部署
       ancestry 修复（仍是 `37f345c`）；
     - `protected-ref`：lease/declaration 未正确声明 `merge_ref`/legacy
       `allow_integration` 或 `ref_allow` 未含精确 beta；
     - `repo-not-allowed`：lease/declaration 的精确 repo 与目标仓不一致或
       entry 未覆盖该仓；
     - `lease-scope-denied`：derive 时声明 repo 与 parent lease repo 不一致
       （修复后预期行为，需修正为对应仓的 lease/declaration）。
5. **负向回归（每个仓至少一次）**：
   - 用 bridge 的 lease 声明去推 colab-lab beta：应在 derive 阶段
     `lease-scope-denied`（或授权阶段 `repo-not-allowed`），远端不动；
   - 直接推 `main`：403 `protected-ref`；
   - 对 beta 做非 fast-forward/force：403 `non-fast-forward`，远端 tip 不变；
   - 删除 beta：403 `delete-denied`（即使带 delete grant，protected ref 也
     永不可删）；
   - 审计中确认 `grant_type=merge` / `target_ref=refs/heads/beta`（按当前
     audit 字段）且无明文 token。
6. **记录**：每仓保存基线/最终 `ls-remote` tip、merge commit sha、push 退出码
   与 broker 审计行；四仓全部通过后再把 beta 推送状态视为恢复。

## 测试结果（本分支实测）

先跑新增与相关回归（`go1.27.5`，隔离 `GOPATH/GOMODCACHE/GOCACHE`）：

```text
$ go test ./internal/credbroker -run '^(TestCheckPushCommandCreateUpdateMatrix|TestE2EMergeSecondParentFFUpdateToFixBranch|TestE2EDeletePolicy|TestAllowIntegrationOnlyFromLeaseBootstrap|TestLeaseDeriveIntegrationCannotWiden|TestLeaseDeriveNarrowsWildcardRepoBinding|TestLeaseDeriveRefusesRepoOutsideExactParent|TestLeaseDeriveMergeRepoBindingMustBeExactAndCovered|TestLeaseDeriveSameLaneNarrowedGrantsMintsChild|TestAdminClientDeriveFromLeaseSendsRepoBinding)$' -count=1 -v -timeout=5m
=== RUN   TestAdminClientDeriveFromLeaseSendsRepoBinding
--- PASS: TestAdminClientDeriveFromLeaseSendsRepoBinding (0.01s)
=== RUN   TestCheckPushCommandCreateUpdateMatrix
--- PASS: TestCheckPushCommandCreateUpdateMatrix (0.00s)
=== RUN   TestE2EMergeSecondParentFFUpdateToFixBranch
--- PASS: TestE2EMergeSecondParentFFUpdateToFixBranch (0.67s)
=== RUN   TestE2EDeletePolicy
--- PASS: TestE2EDeletePolicy (0.73s)
=== RUN   TestLeaseDeriveNarrowsWildcardRepoBinding
--- PASS: TestLeaseDeriveNarrowsWildcardRepoBinding (0.02s)
=== RUN   TestLeaseDeriveRefusesRepoOutsideExactParent
--- PASS: TestLeaseDeriveRefusesRepoOutsideExactParent (0.01s)
=== RUN   TestLeaseDeriveMergeRepoBindingMustBeExactAndCovered
--- PASS: TestLeaseDeriveMergeRepoBindingMustBeExactAndCovered (0.01s)
=== RUN   TestLeaseDeriveSameLaneNarrowedGrantsMintsChild
--- PASS: TestLeaseDeriveSameLaneNarrowedGrantsMintsChild (0.01s)
=== RUN   TestAllowIntegrationOnlyFromLeaseBootstrap
--- PASS: TestAllowIntegrationOnlyFromLeaseBootstrap (0.00s)
=== RUN   TestLeaseDeriveIntegrationCannotWiden
--- PASS: TestLeaseDeriveIntegrationCannotWiden (0.02s)
PASS
ok  github.com/stickland1101/bridge/internal/credbroker  1.489s
```

完整相关包测试：

```text
$ go test ./internal/credbroker ./cmd/acp-remote -count=1 -timeout=15m
ok  github.com/stickland1101/bridge/internal/credbroker  90.655s
ok  github.com/stickland1101/bridge/cmd/acp-remote       84.921s

$ go vet ./internal/credbroker ./cmd/acp-remote
（无输出，exit 0）
```

（日志：`/tmp/lane0428-01/relevant-test.log`、`/tmp/lane0428-01/targeted-verbose.log`、
`/tmp/lane0428-01/vet.log`；新会话重建后路径以当前 lane 隔离目录为准。）

## 新问题

- **前 lane 5329 死于 `provider_billing_blocked` 且未落分支**：其工作未形成
  可复用的分支/commit，本 lane 重新从 beta 基线完成；生产若仍依赖该 lane
  的产物，需要重新安排执行，不能假设其有分支可用。
- **部署滞后仍是生产阻塞**：线上 `/v1/capability/self` 仍为 404，说明仍是旧
  镜像（早于 `37f345c` 之后的 ancestry/gzip/capability-self 修复）；代码分支
  合入前 bridge 的 merge→beta 403 不会消失。需按上面部署步骤提升镜像，并在
  部署后按四仓回测确认。
- **四仓需四份精确 lease**：由于 merge grant 安全策略明确禁止 wildcard repo
  binding（`LeaseSpec.Validate` / `Store.Issue` / `Authorize` 三层均拒绝），
  一个 lease 不能覆盖四仓 beta push；运维需为每仓创建/轮换独立 lease 与
  declaration。若希望单一租约覆盖多仓，需要另行设计“多精确 repo grant”模型，
  不属于本分支范围。
- **旧 broker 的 promisor/`tree:0` fetch 仍可能 HTTP 400**：本 lane 探测中
  `--filter=tree:0` 经 broker 返回 `expected 'packfile'`，已用普通单分支
  fetch 绕过；与旧部署/multi-refspec 修复相关，部署新镜像后应按
  `reports/cred-broker-multirefspec-20261216.md` 一并回测。
- 未在本次会话中重放生产 beta push（遵守“不直推 beta、不尝试合 beta”约束）；
  四仓回测需在 keeper 部署后执行并留存每仓证据。
