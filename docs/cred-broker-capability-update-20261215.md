# Cred broker capability 更新校验（BROKER-CAPABILITY-UPDATE-2118，2026-12-15）

## 症状（5263 colab-integration2 实证）

- 首次 push 新 lane 分支 `fix/colab-integration2-20261215`（`174af7a`）成功；
- 同分支 fast-forward update 到合并提交 `48ab97f`（其祖先含 `174af7a`）连拒 4 次 HTTP 403；
- 新 probe 分支 create 成功、delete probe 分支 403；lease 未过期、doctor ok。
- 影响：所有 lane 的二次 push / 修正推。

## 根因

`Capability.Authorize`（`internal/credbroker/capability.go:539`）只判 ref 名，
不区分 create/update；`checkPushCommand`（`internal/credbroker/gitrelay.go:395`）
同样没有 create-only 限制。create 与 update 的差别只在祖先校验
`checkAncestry`（`internal/credbroker/gitrelay.go:427`）：

- **create**：上游无该 ref，tips 循环跳过，**不走祖先 walk**，直接放行；
- **update**：在 depth-1 的临时镜像里 index pack 后用
  `git merge-base --is-ancestor <tip> <new>` 判快进（`checkAncestryWalk`，
  `gitrelay.go:563`）。

运行中的 broker 是过渡镜像 `bridge-control-git:sha-37f345c-git`
（见 `docs/cred-control-image-git-20261215.md`），其祖先校验没有后加的
全量镜像复验（beta 的 `3d777c6 credbroker: re-verify merge ancestry in
complete mirror before refusing`，尚未部署）。当被推的 merge 提交满足
「现 tip 经**第二父**可达、而第一父对象不在 depth-1 镜像中」时，
`git merge-base --is-ancestor` 输出 `Could not read <第一父>` 并退出 1，
被误判为 non-fast-forward → 403。tip 为第一父时同一命令退出 0，所以症状
只在特定 merge 拓扑出现，且表现为「create -only」。

本分支用已部署版 `37f345c` 的代码完整复现了该拒绝（新回归测试在旧版上
失败、审计码 `non-fast-forward` scope=目标 ref），在 beta 基底上通过。

**ancestry 全量镜像复验与 multirefspec（gzip 解码）修复均已在 beta
（`3d777c6`、`4ea47bc`），未部署，本分支不重复改那两处。** keeper 合入
beta 并部署后，5263 拓扑的 FF update 应恢复（回测标准见文末）。

## 本分支的修复（beta 上仍缺的删除策略）

beta（含 ancestry2）之前，relay 对**任何**删除一律拒绝并无视
`Grant.Delete`。本分支把删除策略明确化（`gitrelay.go:395` 起）：

- 默认（无 Delete grant）：删除任何 ref → 明确拒绝码 `delete-denied`
  （含自有 lane ref，例如 5263 的 probe 分支清理诉求；
  protected ref 在无 merge grant 时先在 Authorize 层得到 `protected-ref`）；
- 显式 Delete grant：允许删除「RefAllow 内、非 protected」的 ref。
  发放侧双门：keystore entry policy 必须 `AllowDelete`
  （`internal/credbroker/keystore.go`，`CheckGrant`），且 relay 侧
  `Grant.Delete=true`；lease/dispatch 发放路径本身就拒绝 Delete grant
  （`leasebootstrap.go`、`dispatch.go`），所以常规 lane capability
  不含删除权，行为与之前一致；
- protected ref（`main`/`master`/`beta`，`capability.go:233`）**永不**可删：
  即便同时带 Delete grant 与 beta merge grant，删除 beta 仍是
  `delete-denied`，删 main 是 `protected-ref`；
- bundle 面删除保持不变（恒 `delete-denied`）。

## 策略矩阵（单测覆盖）

| 场景 | 期望 | 覆盖 |
|---|---|---|
| create `fix/*`、`feat/*`、`investigate/*`、`crawl/*` | 放行 | `TestCheckPushCommandCreateUpdateMatrix`、各 E2E |
| FF update 已授权 ref（线性、第一父 merge、第二父 merge） | 放行 | `TestE2ECloneFetchPushPartial`、`TestE2EThinPackPushAncestry`、`TestE2EMergeSecondParentFFUpdateToFixBranch`（新增） |
| non-FF / force update | 拒 `non-fast-forward`，上游 ref 不动 | `TestE2EDenyMatrix/force_push`、`TestE2EThinPackPushAncestry` |
| 直推 `main` | 拒 `protected-ref` | `TestE2EDenyMatrix`、矩阵单测 |
| 直推 `beta` 无 merge grant | 拒 `protected-ref` | `TestE2EDenyMatrix`、矩阵单测；有 merge grant 放行见 `TestE2EMergeCommitPushToBeta` |
| delete 无 Delete grant | 拒 `delete-denied` | `TestE2EDeletePolicy/no_grant...`、既有 DenyMatrix/refpolicy |
| delete 自有 `fix/*` 有 Delete grant | 放行、ref 消失 | `TestE2EDeletePolicy/delete_grant...`（新增） |
| delete `main`/`beta`（含 Delete+merge grant） | 拒 `protected-ref`/`delete-denied` | 矩阵单测、`TestE2EDeletePolicy` |

新增测试文件：`internal/credbroker/gitrelay_capability_update_test.go`。

## 运行的测试

```bash
go test ./internal/credbroker/ -count=1
# ok  github.com/stickland1101/bridge/internal/credbroker  24.004s
go test ./internal/credbroker/ -run 'TestCheckPushCommandCreateUpdateMatrix|TestE2EMergeSecondParentFFUpdateToFixBranch|TestE2EDeletePolicy' -count=1 -v
# PASS（矩阵 11 子测 + 第二父 merge FF + delete 策略 2 子测）
go vet ./internal/credbroker/   # 无输出
```

第二父回归在已部署版 `37f345c` 上失败（`non-fast-forward` 403），
在 beta 基底 `3d062ff` 与本分支上均通过。

## 新问题

- **全量镜像复验的成本**：walk 失败时（beta `3d777c6` 的复验路径，
  `gitrelay.go:577` 起）会从上游 fetch 全部 heads 的完整历史
  （`fetchAllHeads(true)`）。本仓分支众多、历史不小，生产经 GitHub
  fetch 时可能慢到触发 ingress/客户端超时。建议后续把复验收窄为
  「目标 ref 完整历史 + 第二父所在 ref」，属 ancestry 路径的优化，
  不在本分支范围（本分支按要求不重做 ancestry 两处）。
- **部署滞后即症状滞后**：在 keeper 把 beta 提升并重新部署 broker
  之前，生产仍是 `37f345c` 行为，lane 二次 FF push（merge 拓扑）仍会
  被拒；这不是本分支代码能单独解决的，需走既定提升/部署流程。
- 沙箱无 Go 工具链，本分支用临时下载的 Go 1.27.0 工具链跑测
  （`/tmp/lane-BROKER-CAPABILITY-UPDATE-2118-DONE/go`，未入仓）；
  另 `tree:0` 部分 fetch 经 broker relay 时 promisor 遇 HTTP 400，
  改用单分支全量 fetch 绕行并已记录在 lane 临时目录 `notes.txt`。

## 回测（keeper 合入 beta 并部署后）

1. 同分支二次 push：已授权 `fix/*` 先 create、再以 merge 提交（tip 为
   第二父拓扑）FF update，期望成功；
2. 越权仍拒：force/non-FF、`main` 直推、`beta` 无 merge grant 直推、
   无 Delete grant 删除，期望保持上述拒绝码。

## 操作侧清理（2026-12-16 历史观察，已被下文 2026-12-18 根修复更新覆盖）

常规 lane capability（lease/dispatch 发放路径）仍不含 Delete grant，因此
merge lane 合入后删除源分支时会得到 `delete-denied`（或 protected ref 的
`protected-ref` / HTTP 403）。这属于预期的 fail-closed 拒绝：merge lane 使用
`bridge branch cleanup` 记录 `pending-delete-denied`、`ls-remote` 复核证据与
`report_marker`，在结算报告「合入后删源分支」节和 `lane_notify` 中上报，由
控制面用具备删除权限的凭据清理；不得 force push 或放宽 capability。协议见
`docs/merge-branch-cleanup-20261216.md`。


## 当前删除策略（2026-12-18 根修复，覆盖上文 2026-12-16 观察）

上文把常规 lane capability 删除 merged 源分支得到 `delete-denied` 记为
预期行为，这是 `fcf4b56` 把删除额外绑定到显式 `Grant.Delete` 后与
`docs/merge-branch-cleanup-20261216.md` 产生的回归：merge lane 的
lease/dispatch 发放路径本就不发放 Delete grant，导致所有合入后的源分支清理
都 403。

当前实现恢复并收紧了安全删除路径：

- 常规无 Delete grant 的 lane capability 可删除**已由 live ancestry 证明合入
  live beta** 的 `fix/*`、`feat/*` 源分支（capability 的 entry/ops/ref_allow/
  ref_deny 校验照常执行）；不需要 force，不改变 ref 更新/合并授权。
- `Grant.Delete` 不再是删除必要条件，且不会放宽任何边界；显式 Delete grant
  的 keystore/lease/dispatch 发放限制保留。
- 静态保护：`main`/`master`/`beta` 以及 backup/live 模式
  （`backup`、`backup/*`、`backup-*`、`backup_*`、`*-backup*`、`*_backup*`、
  `live`、`live/*`、`live-*`、`live_*`，与 branchcleanup keep patterns 对齐）
  永不删除；非 `fix/*`/`feat/*` namespace（含 `crawl/*`、`investigate/*`）
  永不删除。
- fail-closed：live source/beta 缺失、未合入、ancestry walk 无法证明、pack/
  fetch/index 错误、capability entry/scope/ref_deny 不符，全部拒绝且不修改
  上游；bundle 面使用相同静态门 + `deleteRef` 的 live ancestry/expect 证明。
- 剩余 `pending-delete-denied` 只用于上述真正的 fail-closed 边界；保持
  `bridge branch cleanup` 的保留分支/报告/lane_notify/控制面交接路径，不
  force push、不改走静态 PAT、不放宽 capability。
