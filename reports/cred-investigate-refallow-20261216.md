# credbroker investigate/* ref_allow — 5241 核实、回归测试与部署清单 (20261216)

Lane: `lane-invref0128` · Branch: `fix/cred-investigate-refallow-20261216`
Marker: `CRED-INVESTIGATE-REFALLOW-DONE`
Baseline: `beta` @ `d84b966251616619e6f33816860142f30d286b44` (隔离目录
`/work/bridge-invref0128` 现场 ls-remote 与新鲜单分支 clone 核实)

## 结论

**5241 已覆盖代码默认路径，本分支不改默认代码、不改线上配置。**
剩余缺口在部署面（live 显式 entry + declaration），须部署后由主会话更新，
再以新 lane push `investigate/*` 实证。本分支补齐了此前缺失的回归覆盖
（FF update、范围外 update、跨仓）与 in-repo 声明模板同步。

## 证据：846a556 已入 beta

- `git merge-base --is-ancestor 846a556 HEAD` 在 beta 上 exit 0；
  合入提交 `12419de Merge branch 'fix/cred-ref-allow-investigate-20261215'
  into beta (MERGE-BRIDGE-BETA-1928 cred-ref-allow)`。
- `846a556 fix(credbroker): allow investigate/* in default ref_allow`
  改两个默认同步点，当前 beta 代码仍在：
  - `internal/credbroker/capability.go:843` `DefaultGrants` 的
    `RefAllow = fix/*, feat/*, investigate/*`（`RefDeny` 仍含
    main/master/beta，`Force/Delete=false`）；
  - `internal/credbroker/keystore.go:480` `normalizePolicy` 的 git
    entry-policy 默认 `Refs` 与上者一致（仅当 `Refs` 为空时填充，
    `keystore.go:477-481`）。
- 方案边界（846 提交信息与既有测试钉死）：**显式命名的 live entry 不被
  代码默认放宽**；`CheckGrant`（`keystore.go:868-873`）按 entry policy 的
  `Refs` 逐项 `patternCovered` 校验 grant 模式，entry 没有
  `refs/heads/investigate/*` 时，带该模式的 grant 在签发期即
  `scope-exceeded`。
- 生产签发路径并不调用 `DefaultGrants`（全仓 grep：仅测试引用）：
  lane grants 来自声明文件 —— acp-remote 派发读
  `BRIDGE_CRED_DECLARATION_FILE` / `BRIDGE_CRED_DECLARATION`
  （`cmd/acp-remote/cred_dispatch.go:137-176`），lease 模式下声明 grants
  须是父 lease 的子集（`leasebootstrap.go:675-683` 派生校验），
  空 grants 继承 lease 集合（`cred_dispatch.go:189-195`）。因此
  **代码默认放宽不会自动修 live declaration / 已签发 lease**，
  与 lane 5324 在 push 期命中 `scope-exceeded` 的现象一致。

## 本分支变更（只推本分支，不合 beta）

1. 回归测试 `internal/credbroker/refallow_investigate_test.go` 新增：
   - `TestInvestigateDefaultGrantsCrossRepoDenied`：同仓 investigate 放行
     （对照）；`acme/other[.git]`、`stickland1101/bridge[.git]`、
     `other/demo` 以及跨仓 `fix/*` 均为 `repo-not-allowed` (403)。
   - `TestE2EInvestigateCreateUpdateOutOfScopeAndCrossRepo`（真实 relay）：
     lane 5324 的原分支名
     `investigate/bridge-keeper-integration-internal-20261216`
     **create 落盘 → 第二次普通（无 --force）FF update 落盘**；
     `release/x` create 与预置 `release/preexisting` 的 update 均
     `scope-exceeded` (403) 且上游 ref 不动；
     同 token 经 `owner/other.git` 路径推同一 investigate ref 为
     `repo-not-allowed` (403)，绑定仓 ref 不动。
   既有 846 测试（默认同步、Authorize 拒绝矩阵、entry 上限、
   create+protected/force/delete E2E）保持不变。
2. 声明模板同步（与 DefaultGrants 三前缀对齐）：
   - `deploy/cred-lease.spec.example.json`：`ref_allow` 补
     `refs/heads/feat/*`、`refs/heads/investigate/*`；
   - `deploy/test_cred_ingress_config.py`：spec 校验放行
     `refs/heads/investigate/` 前缀；
   - `docs/cred-ingress-bootstrap-20261214.md`：声明 refs 说明补
     `investigate/*` 并指向本报告。

## 测试结果

```text
go test ./internal/credbroker/ -run 'TestInvestigateDefaultGrantsCrossRepoDenied|TestE2EInvestigateCreateUpdateOutOfScopeAndCrossRepo' -count=1 -v
  --- PASS: TestInvestigateDefaultGrantsCrossRepoDenied (0.00s)
  --- PASS: TestE2EInvestigateCreateUpdateOutOfScopeAndCrossRepo (1.22s)

go test ./internal/credbroker/ -count=1        # 全包
ok  github.com/stickland1101/bridge/internal/credbroker  93.114s

go vet ./internal/credbroker/                  # PASS
python3 deploy/test_cred_ingress_config.py     # 5 tests OK
```

## 部署后 entry/declaration 更新清单（主会话执行；本分支未改任何线上配置）

> 待提升部署回测项：live broker 尚未在本次任务中部署或改配置，以下步骤
> 完成后才可声称 lane 5324 场景已修复。

1. **部署代码**：将含 846a556 的 beta 部署到 live credbroker
   （`beta @ d84b966` 已含该提交）。注意这只影响新建 entry/默认 grant，
   不改既有显式 entry 与已签发 lease。
2. **更新 live keystore entry（refs 上限）**：先用
   `cred-key show -store <live store> -key-file <live key_file> -name git/github`
   记录现有 ops/repos/refs/allow_force/allow_delete 等政策元数据
   （路径取 live broker 配置，不要按 example 猜），然后
   `cred-key update` 以原政策为基底、仅在 refs 中追加
   `refs/heads/investigate/*`。凭据值只经 `-in` 0600 文件或 stdin
   重新供给，禁 argv、禁回显；update 会 bump version。更新后再次
   `cred-key show` 核对 refs 含该前缀。
3. **更新声明面（两处都要，均为 git 仓外 live 文件）**：
   - lease bootstrap spec（`BRIDGE_CRED_LEASE_SPEC` 指向的安装文件，
     docs 示例路径 `/home/collin/.config/bridge/cred-lease.json`）：
     对应 git entry 的 grant 的 `ref_allow` 追加
     `refs/heads/investigate/*`；
   - acp-remote 派发声明（`BRIDGE_CRED_DECLARATION_FILE` 文件或
     `BRIDGE_CRED_DECLARATION` 环境值，路径以 live env 为准）：
     git entry grant 的 `ref_allow` 同样追加该前缀。
   两处 entry 名必须与步骤 2 的 keystore entry 一致，否则
   `CheckGrant` 在签发期以 `scope-exceeded` 拒绝。
4. **新签发**：已签发 lease 的 grants 是签发期快照、renew 继承原集合、
   子派生不得超父范围，故须以更新后的声明**新签 lease / 新派 lane**；
   不要指望在途 lane 的 renew 自动获得 investigate/*。
5. **回测口径（部署后实证）**：新 lane 内
   - 首次 push `investigate/<name>` 成功，`ls-remote` 的上游 tip ==
     本地 HEAD；
   - 再提交一次普通 FF push 成功，tip 前进；
   - 试推 `release/x` 得 HTTP 403 `scope-exceeded`、试推 main/beta 得
     403 `protected`、以其他 repo 路径试推得 403 `repo-not-allowed`；
   - 记录 broker audit 的 deny/allow code 与上游 `ls-remote` 输出。
6. **回滚**：从 entry 政策与两处声明中移除 `refs/heads/investigate/*`
   即可恢复收紧；代码默认保留不影响显式 policy。

## 新问题

无（本次范围外）。注：clone 时 tree:0 过滤的 promisor 懒取在该 remote 上
返回 HTTP 400（既有已知现象），已按 fresh 单分支 clone 绕行，未单独立案。
环境注记：本会话 `check_user_feedback` 工具自 Gate0 起即 broker
round-trip 失败（os error 2），不影响按任务书执行，已在结算中披露。
