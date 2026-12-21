# broker feat/* ref_allow push 403：根因与分层回归（v2）

- **marker**: `BROKER-REF-FEAT-V2-1833-DONE`
- **lane**: `lane-brokerfeat1833`
- **branch**: `fix/broker-ref-allow-feat-v2-20261216`
- **base**: `beta@19771539d91ed0f0230130392190224c29e10d71`

## 结论

- **feat/***：判定链三层（mint entry ceiling、broker policy、declaration 子集）
  **代码均已支持**，在 beta 上无法用代码复现 403。线上 403 的根因是**签发期快照**：
  在途旧 lease/旧 declaration 的 `ref_allow` 只覆盖 `fix/*`（5379 现场记录），或旧部署
  代际；`renew` 只延期、不扩权。entry 与 declaration 都含 `feat/*` 后必须**新签/新派生**
  lease 才生效。
- **investigate/***：代码默认已含 `investigate/*`（`capability.go:933`、
  `keystore.go:480`），但 live entry `refs` 为
  `fix/*, feat/*, beta, main, crawl/*`，缺 `investigate/*`，mint 时被
  `KeyStore.CheckGrant` 以 `scope-exceeded` 拒绝。**结论：代码支持，entry 扩权待部署**；
  扩权后同样需要新 lease。
- 本分支**不重复** `fix/broker-ref-policy-20261216`（已合入 beta）的代码改动；新增的是
  mint / derive / declaration 三层的 feat 回归测试，补上既有 feat 覆盖（默认值、
  `Authorize`、E2E）没有钉住的两层。

## 判定链（三层）

| 层 | 代码位置 | feat 现状 | 不含 feat 时的拒绝 |
| --- | --- | --- | --- |
| mint entry ceiling | `leasebootstrap.go` `Bootstrap` → `checkKeyGrants` → `KeyStore.CheckGrant`（`keystore.go:819`）→ `patternCovered`（`keystore.go:932`） | live entry 含 `refs/heads/feat/*` → 通过 | `scope-exceeded`，`Scope=refs/heads/feat/*`，不落库 |
| broker policy | `Capability.Authorize`（`capability.go:634`），push 入口 `gitrelay.go:411` | grant `ref_allow` 含 feat → create/update 可推 | `scope-exceeded`（HTTP 403） |
| declaration 子集 | `ValidateLeaseDeclaration`（`leasebootstrap.go:681`）→ `grantsWithinParent`（`leasebootstrap.go:729`）；`LeaseIssuer.Derive`（`leasebootstrap.go:534`） | 生产形声明通过 | 扩权报 `outside the lease scope`；derive 报 `lease-scope-denied` |

默认值单源核对：`DefaultGrants`（`capability.go:929/933`）与
`normalizePolicy`（`keystore.go:480`）均为 `fix/*, feat/*, investigate/*`。

## 证据

- live `/v1/capability/self`（本 lane 早前只读核对）：git/github grant
  `ref_allow = fix/*, feat/*, beta, crawl/*`，`merge_ref = refs/heads/beta`，
  `allow_integration = true`。
- live entry `refs = fix/*, feat/*, beta, main, crawl/*`（无 `investigate/*`）。
- `deploy/cred-lease.spec.example.json` 的 git/github、git/cnb 声明含
  `fix/*, feat/*, investigate/*, beta, crawl/*`。
- 5379 现场：`reports/lane-queue-mvp-20261216.md:89-91` 记录 lease `ref_allow`
  只覆盖 `fix/*`，改用 `fix/...` 分支后推送成功。
- 既有结论：`reports/broker-ref-policy-20261216.md`（5414 未留下分支；feat 的
  代码默认与声明模板已含）。

## 复现与测试

新增 `internal/credbroker/refallow_feat_v2_test.go`：

1. `TestFeatMintCeilingAllowsAndRefuses`：按 live entry（含 feat）走真实
   `Bootstrap` mint，feat 新建/多级更新 push 允许，`main` 仍 protected，
   `release/*` scope-exceeded；entry 缺 feat 时 `Bootstrap` 拒绝且 store 0 条。
2. `TestFeatNarrowedDeclarationDeniesPush`：entry 有 feat、declaration 不含
   feat 时 mint 成功，但 feat push 为 `scope-exceeded`（403），`fix/*` 仍可推。
3. `TestFeatDeclarationSubsetAgainstLease`：生产形 declaration 通过；
   lease 缺 feat 时扩权被点名 `refs/heads/feat/*` + `outside the lease scope`；
   收窄声明仍通过。
4. `TestFeatDeriveCannotWidenParent`：父 lease 含 feat → derive 的 feat 子能力
   可推；父 lease 不含 feat → derive 拒 `lease-scope-denied`，不会产生更宽子能力。

验证结果：

```bash
$ go build ./...
# exit 0

$ go vet ./internal/credbroker/
# exit 0

$ go test ./internal/credbroker/ ./internal/credgate/ -count=1 -timeout=900s
ok  github.com/stickland1101/bridge/internal/credbroker  42.993s
ok  github.com/stickland1101/bridge/internal/credgate    0.034s
```

feat 相关既有测试（`TestFeatDefaultRefAllowAndEntryCeiling`、
`TestFeatPushAuthorizationMatrix`、`TestE2EFeatCreateUpdateAndDeniedMatrix`）与新增
4 条同批通过。

## investigate/* 结论与后续动作

- 403 发生在 **mint entry ceiling**，不是 broker policy，也不是 declaration 子集：
  entry 不认 `refs/heads/investigate/*`，声明再宽也签不出来。
- 处理顺序（部署面，不在本 lane 执行）：先给 entry 追加
  `refs/heads/investigate/*`（`cred-key update`，保留原 ops/repos/refs），同步
  lease/declaration，再新签 lease/新派生 lane。旧 lease `renew` 不会扩权。
- 提示：未合入的 `fix/broker-ref-policy-sync-20261216` 会在启动时 fail-loud 校验
  entry 与代码默认集合；若先部署该版本而 entry 未扩权，会启动失败。部署时先扩
  entry 再上新二进制。

## 新问题

无。
