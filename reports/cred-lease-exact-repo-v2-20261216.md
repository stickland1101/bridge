# cred-lease exact single-repo binding 与 ref_allow 子集门禁（2026-12-16）

- Lane: `lane-credlease0925`
- Branch: `fix/cred-lease-exact-repo-v2-20261216`
- Base: `beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`
- Marker: `CRED-LEASE-EXACT-REPO-V2-0925-DONE`

## 结论

本分支把“cred-lease / acp-remote 声明生成侧必须使用精确单仓绑定、且 ref
授权必须是租约 ref_allow 的子集”固化进代码与部署模板。通配 repo（`*`/`?`）、
越界 ref、full wildcard、以及未带 `allow_integration` 的 protected `beta`
现在都在本地生成/解析阶段以可读错误失败，不再先发到 broker 再收到不透明的
403。broker/derive 的最终校验仍然保留，形成双层门禁。

本分支**只推送自己的 fix 分支**，未推 `main`/`beta`，未部署、未重启、未改
生产配置。线上 08:25 的热修复仍需主会话按文末回测步骤确认，并用本分支代码
替换临时配置路径。

## 背景与缺口

- 5433 的结算没有留下可用远端分支；开工前
  `git ls-remote origin 'refs/heads/fix/cred-lease-exact-repo*'` 为空。
- 2026-12-16 08:18（现场记录）`bridge-cred-lease` bootstrap 被新 broker 拒绝：
  `merge grant needs an exact repo binding`，原因是租约声明使用了通配 repo
  段；08:25 控制面把配置热改为精确单仓 + `ref_allow=fix/feat/beta/crawl`
  后 renewal 成功，但生成侧没有代码保证下一次不会再次写出通配声明。
- `ad49480..86a7669` 的 diff 证明 beta 的 credbroker/credtools lease 核心没有
  对应修复；因此本分支在 beta 新基线上直接实现，未移植不存在的旧分支。
- `914ef10`（derive 请求携带 repo）已是 beta 祖先，本分支不重复修 derive
  传播，只补“生成侧 exact / 子集”门禁。

## 改动

### 1. 统一 exact single-repo 校验

`internal/credbroker/capability.go` 新增导出
`ValidateExactRepoBinding(binding string) error`：

- 空绑定拒绝；
- 含 `*` / `?` 直接拒绝，错误固定可读：
  `repo binding %q uses a wildcard; exact single repo binding owner/repo is required`；
- 其余交给 `parseRepoBinding(raw, false)`，要求恰好 `owner/repo` 两段
  （owner 大小写不敏感、repo 可选 `.git`），否则
  `exact single repo binding required: ...`。

该函数被 `LeaseSpec.Validate`、`LeaseIssuer.Derive`、`DispatchSpec.validate`、
`credtools.ParseLeaseSpec`、`cmd/acp-remote` 的声明解析共同复用，错误形状
一致。

### 2. bootstrap / derive / dispatch 生成侧

- `internal/credbroker/leasebootstrap.go`
  - bootstrap 的 repo 校验改用 `ValidateExactRepoBinding`；通配租约在 mint
    任何 capability 之前失败。
  - derive 的 requested repo 同样必须精确；legacy 通配 parent 仍可收窄到
    精确 repo，但不能再 mint 通配 child。
  - 含 merge grant 时无条件要求精确 repo，保留
    `cred-broker: merge grant needs an exact repo binding` 前缀。
  - 新增 `ValidateLeaseDeclaration(lease, decl)`：校验 lease spec、lease/
    declaration 的 exact repo、两者 repo 一致、`ValidateLeaseGrants()`，最后
    用既有 `grantsWithinParent`（`refPatternCovered`/`globSubsumes`/
    `denyPatternKept`）判断 ref 子集；错误统一以 `cred-lease-declaration:`
    开头，越界 ref 报 `outside the lease scope`。
- `internal/credbroker/dispatch.go`
  - `leaseDerivation` 模式下 ref pattern 走 `leaseBranchPattern`：只允许精确
    分支或单段尾部 `/*` 前缀通配；`refs/heads/*` 等多段/全通配在本地失败。
  - repo 维度使用 `ValidateExactRepoBinding`。
- `internal/credtools/lease.go`
  - 抽出 `ParseLeaseSpec(raw []byte)` 与 `LoadLeaseSpecFile(path)`；
    `RunLease` bootstrap 复用它们，坏声明在联系 broker 前以 exit 2 + 可读
    stderr 结束。

### 3. acp-remote 声明门禁

`cmd/acp-remote/cred_dispatch.go`：

- lease 模式即使 grants 为空（继承租约）也先校验 `spec.Repo` 精确。
- 若设置了 `BRIDGE_CRED_LEASE_SPEC`（与 cred-lease 共用租约声明），加载该
  文件并在发送 derive 请求前调用
  `credbroker.ValidateLeaseDeclaration(leaseSpec, spec)`；未设置时保持原行为，
  最终由 broker 校验。
- 因此 wildcard repo、`refs/heads/*`、越界 ref、跨 repo 声明都会在派发侧
  先报可读错误。

### 4. 部署模板 / 文档 / 静态测试

- `deploy/cred-lease.spec.example.json` 的 ref_allow 对齐生产形态：
  `fix/*`、`feat/*`、`beta`、`crawl/*`，并带 `"allow_integration": true`。
- `deploy/test_cred_ingress_config.py` 新增 exact repo / 子集 / beta
  allow_integration / 尾部单段通配检查，并加
  `test_lease_spec_mutations_are_detected`（wildcard repo、investigate 越界、
  beta 缺 flag 三种突变必须被检出）。
- `deploy/acp-remote.env.example` 记录可选
  `BRIDGE_CRED_LEASE_SPEC`。
- `docs/cred-ingress-bootstrap-20261214.md`、
  `docs/cred-dispatch-lane-env-20261214.md` 记录 exact repo 规则、生产
  ref_allow 子集和本地校验行为。

## 验收与测试

Go 工具链：`/usr/local/lib/go1.27.5/bin/go`（镜像默认 PATH 无 `go`）。

1. 相关包全量：

```
$ go test ./internal/credbroker ./internal/credtools ./cmd/acp-remote -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	129.766s
ok  	github.com/stickland1101/bridge/internal/credtools	0.144s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	93.400s
```

2. 部署静态检查：

```
$ python3 deploy/test_cred_ingress_config.py
Ran 6 tests in 0.032s
OK
```

新增/更新的关键回归：

- `internal/credbroker/exact_repo_binding_test.go`
  - `TestExactRepoBindingRegression`：LeaseSpec / DispatchSpec 通配错误；
    Go client bootstrap 被拒且 mint 0；raw HTTP
    `POST /v1/lease/bootstrap` 通配返回 400 且 body 含
    `exact single repo`，mint 0；精确 `owner/repo.git` 成功。
  - `TestLeaseDeclarationRefAllowSubsetValidation`：子集通过；继承
    grants（含空 grants）通过；越界 ref、full wildcard、wildcard repo、
    跨 repo、beta 缺 `allow_integration` 均拒绝；beta + flag 通过。
- `internal/credbroker/leasebootstrap_test.go`：wildcard-repo /
  owner-wildcard-repo / question-repo-glob 的期望改为 `exact single repo`。
- `internal/credbroker/leasebootstrap_derive_test.go`：
  `TestLeaseDeriveRejectsWildcardRepoBinding` 与改造后的
  `TestLeaseDeriveNarrowsWildcardRepoBinding`，用
  `seedLegacyWildcardLease` 直接 mint 旧通配 parent，证明：
  wildcard bootstrap 被拒、legacy parent 不能再派生通配 child、精确收窄
  可用、parent repo 不被改写。
- `internal/credtools/lease_exact_repo_test.go`：
  `TestParseLeaseSpecExactRepoAndSubset`（生产形态解析；wildcard repo /
  full wildcard 可读失败）与
  `TestRunLeaseBootstrapWildcardRepoFailsBeforeBroker`（exit 2、不写 env
  file）。
- `cmd/acp-remote/cred_envfile_test.go`：fixture 改为精确 repo；
  `TestCredDispatchGenerationRejectsWildcardAndOutOfSubset` 覆盖 issue/lease
  两模式通配拒绝、lease 继承通配拒绝、`BRIDGE_CRED_LEASE_SPEC` 下子集
  通过/越界/full wildcard/跨 repo/文件加载失败。

## 推送与远端 head

- 代码/测试提交：`4f55c47cdf143e589444755ee1687fb3137eed24`
  （fix），`f3f0957af0904667a7c9705d06be20e0ec68954f`（test/deploy/docs）。
- 推送后复核：

```
$ git ls-remote origin refs/heads/fix/cred-lease-exact-repo-v2-20261216
f3f0957af0904667a7c9705d06be20e0ec68954f	refs/heads/fix/cred-lease-exact-repo-v2-20261216
```

- 本报告提交是该 head 之后的 docs-only commit；最终分支 head 以推送后的
  `git ls-remote` 与 `lane_notify done` 的 `commit` 字段为准（报告文件无法
  在自身内容里写入自身提交 SHA）。
- 推送约束：只推此 fix 分支；未推 `main`/`beta`；未使用
  `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 部署后回测（主会话执行）

前置：控制面已用含本分支的镜像/二进制；`cred-lease.json` 的 `repo` 为
精确 `owner/repo(.git)`，ref_allow 为生产子集
`fix/*, feat/*, beta, crawl/*`，beta 带 `allow_integration: true`。

1. **cred-lease healthy**
   ```
   docker compose -f deploy/docker/compose.control.yml \
     --profile cred-broker --profile cred-lease ps
   curl -fsS http://127.0.0.1:18996/healthz
   stat -c '%a %n' /home/collin/.local/state/bridge/cred-broker/lease.token
   grep -c '^BRIDGE_CRED_' /home/collin/.local/state/bridge/cred-broker/lane.env
   docker compose -f deploy/docker/compose.control.yml logs --tail=100 cred-lease
   ```
   期望：`cred-lease` 为 `healthy`/running；`/healthz` 200；token 0600；
   lane.env 恰 7 个 `BRIDGE_CRED_*`；日志出现 `renew_count` 且无
   `cbt_`/明文 token；不再出现 wildcard/exact repo 相关启动失败。

2. **renewal 成功**
   等待至少一个 `renew_interval_s`，确认日志新增一次成功 renew（无
   `renew-too-soon` 致命、无 `lease-renew-failed`），并对比
   `BRIDGE_CRED_EXPIRES`/租约 API 的 `expires_at` 向前推进；若触发
   `429 renew-too-soon`，应按 broker 的 `retry_after` 退避后成功，不得
   revoke/退出。随后 `bridge cred doctor -json -capability-only` 的
   `env/broker/helpers` 应为 ok。

3. **新 spawn transcript 增长**
   新建一个 lane/spawn（或重派发一个使用 lease 的 acp-remote 会话），确认：
   - 新 transcript 文件出现，行数/字节数相对派发前增长；
   - transcript 内出现本 lane 的派发/凭据初始化记录，且没有
     `repo-not-allowed`、`wildcard`、`outside the lease scope`；
   - 新会话拿到的 repo 与声明的精确 repo 一致，ref 只在允许子集内；
   - 旧会话不会被重启，`lease.token` 由新会话按需重读。
   若设置了 `BRIDGE_CRED_LEASE_SPEC`，再确认 acp-remote 启动日志没有声明
   校验错误；故意把临时副本 repo 改成通配应在本地面失败（负向回测后可删除
   临时副本）。

## 新问题

1. **同分支第二次 push 被已部署 broker 以 HTTP 403
   `non-fast-forward: received pack cannot be verified; refusing the update`
   拒绝（非阻塞，已绕过）。**
   - 现象：首次 create `4f55c47` 成功；update 到 `f3f0957` 连续 3 次 403。
   - 证据：`GIT_TRACE_CURL` 解压后 broker body 为该 code/hint；改用
     `git -c pack.window=0 -c pack.depth=0 push --no-thin` 后同一提交成功，
     `ls-remote` 立即变为 `f3f0957`。说明触发点是 thin pack 的 delta base
     在 broker 临时 mirror 中无法完成 `index-pack --fix-thin`，不是 ref
     scope/lease 过期。
   - 影响：从 partial clone（`tree:0`）发起的二次 push 可能被误拒；首次
     create 不受影响。当前已部署 broker 若仍含旧 ancestry/pack 逻辑，其他
     lane 也可能遇到同类 403。
   - 建议：主会话把本分支连同 beta 既有 ancestry/pack 修复部署后，用
     partial clone 复测“create 后再 update”；在修复上线前，lane 可用
     `pack.window=0 pack.depth=0 --no-thin` 作为可重复的绕过方式（本报告
     的最终推送即以此完成）。该问题不改变本分支的 exact repo 行为，未
     阻塞交付。

2. 生产临时热修（08:25）与仓内部署模板的一致性需要主会话确认：本分支已把
   example/静态测试对齐到 `fix/feat/beta/crawl`，但线上实际
   `cred-lease.json` 不在仓内；部署时应以同一份声明同时供 `cred-lease` 和
   （可选）`BRIDGE_CRED_LEASE_SPEC` 使用，避免两份配置漂移。

## 边界

- 未改 5444 的 folder/workdir repo-selection 逻辑
  （`fix/capability-repo-binding-20261216`）。
- 未部署、未重启、未改生产配置；未合 `beta`/`main`。
- 凭据全程走 capability broker；未读取/回显真实 token；临时文件仅在
  `/tmp/lane-credlease0925/`。

CRED-LEASE-EXACT-REPO-V2-0925-DONE
