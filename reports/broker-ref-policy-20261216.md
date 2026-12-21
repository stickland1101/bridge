# broker ref 策略两子项 — feat/* ref_allow 与合入后源分支删除 (20261216)

- Lane: `lane-brokerref0925`
- Branch: `fix/broker-ref-policy-20261216`
- Marker: `BROKER-REF-POLICY-0925-DONE`
- Baseline: `beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`
  （隔离目录 `/tmp/lane-brokerref0925/repo`，单分支 tree:0 clone，干净工作树）
- Gate0：hostname `39c866e48cb9`（非控制面 `hcss-ecs-47d5`）、`/work` 存在、
  `/tmp` 可用约 108G（≥20G）；capability 绑定的 `stickland1101/bridge.git`
  可 clone/ls-remote。会话迁移后 `/tmp` 曾清空，已在隔离目录重新 clone 后完成
  全部验证。

本分支只推 `fix/broker-ref-policy-20261216`，不合 beta、不推 main、不部署、
不重启、不改任何生产配置。

## 子项1：feat/* ref_allow（5379 / 5414）

### 结论

**代码默认、声明模板和 ingress 契约都已包含 `refs/heads/feat/*`；5379 的 403
是旧 lane lease/declaration 的 `ref_allow` 只收窄到 `fix/*`，不是 feat 默认
代码缺失。** 生产签发走声明/lease 而非 `DefaultGrants`：keystore entry 里的
`feat/*` 只是上限（ceiling），不会自动写入已签发 lease；lease derive 也只能
继承或收窄父 lease，不能扩大。当前 live capability self 已显示本 lane 的
`ref_allow` 含 `refs/heads/feat/*`，说明生产 lease 声明面已完成同步；旧
在途 lease 的 renew 不会自动扩权，需按更新后的声明新签/新派生。

本分支不改默认代码与生产配置，补上 feat/* 专用回归测试（此前只有通用矩阵的
一个 create 样例和 `investigate/*` 专题覆盖）并把“每个前缀必须在已安装
declaration 中显式出现”的文档说明补齐。

### 证据

- 5379 现象与租约范围：`reports/lane-queue-mvp-20261216.md:89-91` 记录该
  环境 lease 的 `ref_allow` 只覆盖 `fix/*`，因此
  `feat/bridge-lane-queue-mvp-20261216` 推送得 403 `scope-exceeded`，改用
  `fix/bridge-lane-queue-mvp-20261216` 后推送成功；并明确“代码里的
  `DefaultGrants` 不是生产签名来源”。
- 当前 beta 代码同步点：
  - `internal/credbroker/capability.go:843` `DefaultGrants` 的
    `RefAllow = refs/heads/fix/*, refs/heads/feat/*, refs/heads/investigate/*`，
    `Force/Delete=false`，`RefDeny` 含 main/master/beta；
  - `internal/credbroker/keystore.go:480` `normalizePolicy` 对空 `KeyPolicy`
    的 git entry 默认 `Refs` 与 `DefaultGrants` 一致；
  - 显式命名的 entry policy 不被默认放宽：`CheckGrant`
    （`internal/credbroker/keystore.go:868-873`）逐项 `patternCovered`，
    entry 没有 `feat/*` 时带 `feat/*` 的 grant 在签发期即
    `scope-exceeded`。
- 声明/模板面已同步：
  - `deploy/cred-lease.spec.example.json:16` 的 `ref_allow` 为
    `fix/* / feat/* / investigate/*`（`bbb399e` 由 `96ce59b` 的仅 `fix/*`
    扩为三前缀）；
  - `deploy/test_cred_ingress_config.py:143-146` 只放行这三类前缀；
  - `docs/cred-ingress-bootstrap-20261214.md:165-169` 说明三前缀，并注明已
    安装的 keystore entry policy / declaration 必须显式列出所需前缀。
- 当前 live capability self（`GET $BRIDGE_CRED_URL/v1/capability/self`，
  仅记坐标，不含 token 值）：id `00c41ef16772`、kind `git`、
  repo `stickland1101/bridge.git`、lane `57307e16`、lease
  `lease-cred-prod-20261214`、status `active`、grants 为
  entry `git/github`、ops `fetch,push`、
  `ref_allow = ["refs/heads/fix/*","refs/heads/feat/*","refs/heads/beta","refs/heads/crawl/*"]`、
  `force=false`、`delete=false`、`merge_ref=refs/heads/beta`、
  `allow_integration=true`。即当前生产 lease 对 `feat/*` 已放行。
- 5414 分支缺失复核：`git ls-remote --heads ... refs/heads/beta
  refs/heads/fix/broker-ref-policy-20261216
  refs/heads/fix/broker-ref-allow-feat-20261216` 仅返回 beta
  `f8607c239a766ecbda765b0547366aa4c2efb828`，后两者均不存在。5414 未留下
  远端分支；本分支按任务书补交回归与结算。

### 修复/交付

- 新增 `internal/credbroker/refallow_feat_test.go`：
  - `TestFeatDefaultRefAllowAndEntryCeiling`：默认同步（DefaultGrants 与
    normalizePolicy 均为三前缀）、lease spec 接受 `feat/*`、entry 含
    `feat/*` 放行、entry 缺 `feat/*` 时 `scope-exceeded`；
  - `TestFeatPushAuthorizationMatrix`：`feat/topic` 与
    `feat/team/topic` 放行；main/master/beta `protected-ref`；release/tag/
    裸 `feat` 前缀 `scope-exceeded`；跨仓 `repo-not-allowed`（均映射 403）；
    `checkPushCommand` create + FF update 放行、无 Delete grant 删除
    `delete-denied`；
  - `TestE2EFeatCreateUpdateAndDeniedMatrix`：真实 git relay 上 create
    `feat/broker-ref-policy-0925`、普通 FF update 落盘；force
    `non-fast-forward`、main `protected-ref`、release `scope-exceeded`、
    无 grant 删除 `delete-denied`、跨仓 `repo-not-allowed`，拒绝后上游 ref
    不动，审计不含 token/上游密钥。
- 文档同步补充：`docs/cred-ingress-bootstrap-20261214.md` 明确每个所需
  前缀（`feat/*`、`investigate/*`）都必须在 live keystore entry policy 与
  已安装 declaration 中显式出现，entry 含 `feat/*` 不会自动扩宽父 lease。
- live 配置更新/回测清单（主会话执行，本分支未改生产）：
  1. 核对 live keystore entry `git/github` 的 `refs` 已含
     `refs/heads/feat/*`；
  2. 核对 `BRIDGE_CRED_LEASE_SPEC` 指向的 lease bootstrap spec 与
     `BRIDGE_CRED_DECLARATION_FILE` / `BRIDGE_CRED_DECLARATION` 的 git
     entry grant `ref_allow` 都显式含 `refs/heads/feat/*`；
  3. 用更新后的声明新签/派生 lane capability（在途旧 lease 不自动扩权）；
  4. 新 lane 内推 `feat/<name>` create 成功，再普通 FF update 成功，
     `ls-remote` 头等于本地 HEAD；试推 `release/x` 得 403
     `scope-exceeded`、试推 main/beta 得 403 `protected-ref`、其他 repo
     路径得 403 `repo-not-allowed`。
  5. 回滚：从 declaration/lease 中移除 `refs/heads/feat/*` 即收紧；代码
     默认保留不影响显式 policy。

## 子项2：merge 合入后源分支 update/delete grant（5441 / 5434 / 5277）

### 结论

**beta 代码已完备（5277 `91516c1` 及 ancestry/gzip 修复均已是当前 beta
`f8607c2` 祖先），缺口不在删除策略代码，而在部署代际与签发面 policy 同步。
** 当前 live capability self 为 `delete=false`，且 lease/dispatch 发放路径
按设计永远拒绝 `Delete` grant，因此常规 lane（含 merge lane 的 lease 派生
capability）在合入后删源分支仍会得到 403 `delete-denied`（protected ref 为
`protected-ref`），属 fail-closed 预期，不是新代码缺陷。按要求不硬改策略；
本分支补上“已合源分支 delete 授权判定”回归测试与部署后回测步骤。

### 证据（代码已在 beta）

当前 beta `f8607c239a766ecbda765b0547366aa4c2efb828` 上：

- `91516c1 credbroker: explicit delete policy and capability-update regression matrix` 是 beta 祖先（`git merge-base --is-ancestor` exit 0）；
- `3d777c6`（完整镜像复验 ancestry）、`3e52248`（按需证明 FF）、`b1a91f1`/`4ea47bc`（gzip 解码）也都是 beta 祖先；线上仍运行的旧镜像
  `bridge-control-git:sha-37f345c-git` 早于这些提交，见
  `docs/cred-broker-capability-update-20261215.md` 与
  `reports/cred-beta-push-scope-20261216.md`。
- 删除判定链：
  - relay `checkPushCommand`（`internal/credbroker/gitrelay.go:393-418`）：
    删除命令先过 `Capability.Authorize`（entry/op/repo/ref/protected）；
    通过后仅当 `!protectedPush(ref)` 且 grant 的 `Delete=true` 才放行，
    否则 `delete-denied`；protected ref（main/master/beta）即使带
    Delete/merge grant 也不可删；
  - keystore `CheckGrant`（`internal/credbroker/keystore.go:864-865`）：
    `g.Delete && !entry.Policy.AllowDelete` → `delete-denied`，双门之一；
  - bundle 面：`X-Cred-Delete` 请求恒被拒为 `delete-denied`
    （`internal/credbroker/bundle.go:140-141`），即便 grant 带 Delete；
  - lease/dispatch 发放面：`LeaseSpec.Validate`
    （`internal/credbroker/leasebootstrap.go:187-189`）与
    `DispatchSpec.validate`（`internal/credbroker/dispatch.go:86-88`）均
    拒绝 Delete grant；derive 不得扩大父 lease 权限
    （`leasebootstrap.go:712-714`）。所以普通 lane 无删除权是明确设计。
- 操作侧协议：`bridge branch cleanup`（`internal/branchcleanup`，见
  `reports/merge-delete-branch-20261216.md`）保护
  main/master/beta/backup*/live*，先以远端 tip 证明已合入再删除，绝不
  force；无 Delete 权限时归一为 `pending-delete-denied`（exit 4）并上报，
  不绕过 capability。
- 当前 live capability self：同一 lease 的 grant `delete=false`，直接解释
  5441/5434 的源分支删除 403 是当前租约没有删除授权（叠加旧镜像未部署
  5277），无法通过 renew 获得。

### 修复/交付（代码不改，补回归与回测）

- 新增 `internal/credbroker/broker_ref_delete_test.go`：
  - `TestDeleteGrantKeystoreAndIssuanceGates`：entry 未开 `AllowDelete` 时
    Delete grant `delete-denied`；entry 显式 `AllowDelete=true` 且 ref 在
    policy 内时放行；ref 超出 entry `Refs` 时 `scope-exceeded`；lease spec、
    dispatch（普通与 lease-mode）声明带 Delete 均被拒；
  - `TestE2EMergedSourceBranchDeleteAuthorization`（真实 git relay）：
    先经 relay 创建 `fix/merged-source`，再在 bare 上游把它 merge 进
    `beta` 并断言源 tip 是 beta 祖先（模拟 merge 批合入）；
    - 默认 lane capability（无 Delete）：删除源分支 403
      `delete-denied`，ref 仍在；
    - 显式 Delete grant：同一已合源分支删除成功且上游 ref 消失；但删
      `beta` 仍 `protected-ref` 且头不动；范围外 `release/keep` 即使带
      Delete grant 也被 `scope-exceeded` 拒绝；
    - 审计不含 token/上游密钥。
  - `TestBundleDeleteAlwaysDeniedEvenWithGrant`：bundle 带 Delete grant 与
    `X-Cred-Delete: true` 仍 403 `delete-denied`。
- 既有 `TestCheckPushCommandCreateUpdateMatrix`、`TestE2EDeletePolicy`、
  `TestE2EMergeSecondParentFFUpdateToFixBranch` 等保持不变并通过。

### 部署后回测步骤（主会话执行；本分支不部署、不改配置）

1. **部署核对**：部署含 `f8607c2` 或至少含
   `3d777c6/3e52248/b1a91f1/4ea47bc/91516c1` 的镜像；`docker inspect`
   确认不再是 `bridge-control-git:sha-37f345c-git`；`GET
   /v1/cred/healthz` 200；`GET /v1/cred/v1/capability/self` 对无 token
   返回 401（旧镜像为 404）。
2. **update 路径（普通 lane capability，delete=false）**：
   - 用含 `fix/*, feat/*, investigate/*` 与必要 `merge_ref` 的更新声明新签
     lease/capability；
   - 新 lane 创建源分支并推一次，再提交做普通 FF update，均成功且
     `ls-remote` 头等于本地 HEAD；force/non-FF 仍 403 `non-fast-forward`；
   - merge commit 以第二父拓扑单独 FF update 源分支成功（覆盖 `3d777c6`）。
3. **delete 路径（仅控制面显式授权，不经 lease/dispatch）**：
   - 确认目标 keystore entry 政策已显式 `allow_delete: true` 且 `refs`
     覆盖源分支；先用 `cred-key show` 记录原政策，再最小化 update；
   - 用直接签发（非 lease/dispatch derive）的 Delete capability，
     `ref_allow` 精确覆盖待删源分支前缀，确认 grant `delete=true`；
   - 对已合入 beta 的源分支执行删除（或用控制面 `bridge branch cleanup
     -source <branch> -merged-into beta` 在有删除权限凭据下执行），期望
     成功、`ls-remote` 复核该 ref 不存在；记录 broker audit 的 allow 行；
   - 负向：无 Delete 的 lane capability 删除仍 403 `delete-denied`；
     删 `beta`/`main` 仍拒绝且头不动；范围外 ref 仍 `scope-exceeded`；
     bundle `X-Cred-Delete` 仍 `delete-denied`；未开 `AllowDelete` 的 entry
     签发 Delete grant 仍 `delete-denied`。
4. **回滚**：删除该临时 delete capability，并把 entry 政策 `allow_delete`
   恢复为原值；不修改 lease/dispatch 默认拒绝 Delete 的行为。

## 测试结果

```text
$ go test ./internal/credbroker/ -run 'TestFeatDefaultRefAllowAndEntryCeiling|TestFeatPushAuthorizationMatrix|TestE2EFeatCreateUpdateAndDeniedMatrix|TestDeleteGrantKeystoreAndIssuanceGates|TestE2EMergedSourceBranchDeleteAuthorization|TestBundleDeleteAlwaysDeniedEvenWithGrant' -count=1 -v -timeout=2m
--- PASS: TestDeleteGrantKeystoreAndIssuanceGates (0.10s)
--- PASS: TestE2EMergedSourceBranchDeleteAuthorization (2.07s)
    --- PASS: .../default_lane_capability_is_delete-denied_after_merge (0.91s)
    --- PASS: .../Delete_grant_allows_the_merged_source_ref_only (1.17s)
--- PASS: TestBundleDeleteAlwaysDeniedEvenWithGrant (0.52s)
--- PASS: TestFeatDefaultRefAllowAndEntryCeiling (0.06s)
--- PASS: TestFeatPushAuthorizationMatrix (0.00s)
--- PASS: TestE2EFeatCreateUpdateAndDeniedMatrix (2.58s)
PASS
ok  github.com/stickland1101/bridge/internal/credbroker  5.425s

$ go test ./internal/credbroker/ -count=1 -timeout=4m
ok  github.com/stickland1101/bridge/internal/credbroker  149.270s

$ go vet ./internal/credbroker/
(no output, exit 0)

$ python3 deploy/test_cred_ingress_config.py
Ran 5 tests in 0.054s
OK
```

## 新问题

无。
