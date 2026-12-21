# 修复 merged 源分支删除 403 / delete-denied 根因（2026-12-18）

- 任务分支: `fix/merge-delete-branch-root-20261218`
- 集成基线: `origin/beta` @ `78d64cf52c7926b8b34c5d60b1869fcdc143dc55`（任务期间 beta 从 `5960c7b` 前进，已 rebase 到最新 beta）
- 代码提交: `00fdc402532f31f5ffdb870b94391ce523008cb7`
- 状态: 代码、文档、测试、真实二进制/接口 smoke 均完成；仅推送本分支，未推送 `main`/`beta`，未删除任何远端分支。

## 1. 既有 5849 修复核对

- `fix/merge-delete-branch-20261218` 的 `0cebd9f7ec8b03592dc55b8d9548adfb573c2fd8`
  （live-tip 祖先确认、保护列表、失败 marker）是 `origin/beta` 的祖先；
  上游 `78710bc`（`deletableSourceRef`/`protectedDeletePatterns`）与 `fcf4b56`
  （`X-Cred-Delete` bundle 路径）也已在 beta 中。
- 5849 修复之后仍有一个根因缺口：`fcf4b56` 把删除额外绑定到角色能力里的
  显式 `Grant.Delete`，而 lease/dispatch 发放的常规 lane capability 从不带
  `Delete=true`。因此即使 live ancestry 已证明 merged，`fix/*`/`feat/*`
  删除仍在 `checkDeleteGrant` 静态阶段返回 `delete-denied` / HTTP 403。
- fail-before 证据（`/tmp/lane-mdbr-2233/fail-before.log`、
  `/tmp/lane-mdbr-2233/fail-before-bundle.log`）：
  - `TestE2EStrictUpstreamCreateFFDelete`：
    `deny code=delete-denied scope=refs/heads/fix/topic`，随后
    `delete merged source ... HTTP 403`；
  - `TestBundleDeleteMergedSource`：普通 capability 删除 merged 源分支返回
    `403 {"code":"delete-denied","hint":"ref deletion requires an explicit delete grant for this push"}`；
  - `TestProtectedDeletePatternsMirrorBranchCleanup`：`backup_20261215`
    未被保护；`TestDeleteCandidateDoesNotNeedDeleteFlag`：`fix/x` 在静态门被拒。

## 2. 根因修复（最小安全改动）

核心改动在 `internal/credbroker/capability.go`：

- `checkDeleteGrant` 不再要求 / 消费 `Grant.Delete`。它仍然强制：
  - 目标必须是 `fix/*` 或 `feat/*` 源分支（默认 lane 写范围，非空且不是目录）；
  - 目标不得命中保护模式；
  - 必须命中该 capability 同 entry 的 `push` op、`ref_allow` 与 `ref_deny`；
  - 任何缺失/不匹配都 fail-closed 返回 `delete-denied`。
- `protectedDeletePatterns` 与 `internal/branchcleanup` 的 keep patterns 对齐：
  `main`/`master`/`beta`，`backup`、`backup/*`、`backup-*`、`backup_*`、
  `*-backup`、`*-backup-*`、`*-backup.*`、`*_backup`、`*_backup-*`，
  `live`、`live/*`、`live-*`、`live_*`。受保护 ref 永不删除。
- `checkAncestry` 仍是 relay 与 bundle 删除前的强制动态证明：live source tip
  必须存在且为 live beta tip 的祖先；beta/source 缺失、未合入、ancestry
  检查/git 错误均拒绝且不修改上游。
- 显式 `Grant.Delete` 不会放宽上述任何边界；keystore/lease/dispatch 对
  `Grant.Delete` 的发放限制保持不变。没有把删除放宽为 bare deletion。
- `gitrelay.go` / `bundle.go` 注释同步；`docs/merge-branch-cleanup-20261216.md`
  与 `docs/cred-broker-capability-update-20261215.md` 更新为当前策略（保留
  旧 2026-12-16 观察为历史并标明已被根修复覆盖）；
  `branchcleanup`/`cmd/bridge` 的 pending 提示改为 fail-closed 语义。

改动文件：

- `internal/credbroker/capability.go`, `gitrelay.go`, `bundle.go`, `doc.go`
- `internal/credbroker/ancestry_update_delete_test.go`,
  `broker_ref_delete_test.go`, `gitrelay_capability_update_test.go`,
  `leasebootstrap_derive_test.go`, `refallow_feat_test.go`
- `internal/branchcleanup/branchcleanup.go`, `branchcleanup_test.go`
- `cmd/bridge/branch.go`
- `docs/cred-broker-capability-update-20261215.md`,
  `docs/merge-branch-cleanup-20261216.md`

测试覆盖保留全部拒绝边界：受保护 ref、namespace 外、未合入、crawl、
ref_deny、错误/缺失 grant、无 token；新增/调整测试确认常规无 `Delete`
capability 在 ancestry 成立后可以删除 merged `fix/*`/`feat/*`，未合入即使有
显式 `Delete` grant 仍拒绝，bundle 删除走同一静态门 + `deleteRef` proof。

## 3. 测试与验证

最终 rebase 后（`HEAD = 00fdc40`）：

- `go build ./...`：通过。
- `go vet ./internal/credbroker ./internal/branchcleanup ./cmd/bridge`：通过（无输出）。
- `go test ./internal/credbroker ./internal/branchcleanup ./cmd/bridge -count=1`：
  - `ok github.com/stickland1101/bridge/internal/credbroker 72.649s`
  - `ok github.com/stickland1101/bridge/internal/branchcleanup 2.650s`
  - `ok github.com/stickland1101/bridge/cmd/bridge 45.151s`
  - 日志：`/tmp/lane-mdbr-2233/relevant-tests.log`
- 最终门禁定向回归：
  `go test ./internal/credbroker -run 'TestE2EDeletePolicy|TestE2EStrictUpstreamCreateFFDelete|TestBundleDeleteMergedSource|TestBundleDeleteUnmergedDenied|TestBundleDeleteDenials|TestProtectedDeletePatternsMirrorBranchCleanup|TestDeleteCandidateDoesNotNeedDeleteFlag|TestDeleteGrantKeystoreAndIssuanceGates' -count=1`
  通过（`/tmp/lane-mdbr-2233/final-targeted.log`）。
- fail-before / green 对比：
  - fail-before：上述 `fix/topic` 删除 `delete-denied`/403，`fix/x` 静态拒，
    `backup_20261215` 未保护；
  - green：`/tmp/lane-mdbr-2233/green-targeted.log` 全部目标测试通过；
    最终 suite 全部通过。

## 4. 真实二进制 / 接口 smoke

执行脚本：`/tmp/lane-mdbr-2233/smoke/run-smoke.sh`（日志
`/tmp/lane-mdbr-2233/smoke.log`，最后退出码 `smoke_script_rc=0`）。
真实构建并启动本分支二进制：`go build -o .../cred-broker ./cmd/cred-broker`、
`go build -o .../bridge ./cmd/bridge`；真实 `git http-backend` 上游、真实
cred-broker 数据/管理 unix socket、真实普通 lane capability（`delete=false`，
无 Delete grant），不向 lane 暴露上游 secret。

覆盖模块与实际接口：

| 模块 | 实际调用 | 结果（脱敏） |
| --- | --- | --- |
| `internal/credbroker` GitRelay | 真实 `git push --delete refs/heads/fix/merged` 经 `/v1/git/git/test/owner/repo.git` | rc=0，`fix/merged` 在 broker 与 upstream 均不存在 |
| `internal/credbroker` BundlePush | `POST /v1/bundle/git/test/owner/repo.git`，`X-Cred-Delete: true`、`X-Cred-Ref: refs/heads/feat/merged`、`X-Cred-Lane: smoke-lane`，空 body | HTTP 200，JSON `deleted=true`/`bytes=0`，`feat/merged` 已删除 |
| `internal/branchcleanup` + `cmd/bridge` | 真实 `bridge branch cleanup -dir ... -source fix/smoke-cli -merged-into beta -json`，remote 指向 broker | rc=0，`status=deleted`、`verified_absent=true`，upstream 已无该 ref |
| fail-closed（CLI unmerged） | 同 CLI `-source fix/unmerged -merged-into beta -json` | rc=2，`status=skipped-not-merged`，分支保留 |
| fail-closed（relay unmerged） | 真实 `git push --delete refs/heads/fix/unmerged` 经 relay | rc=1，分支保留 |
| fail-closed（bundle unmerged） | `POST /v1/bundle/...` 删除 `refs/heads/fix/unmerged` | HTTP 403，`code=delete-denied`，`source branch is not merged`，分支保留 |
| 保护 ref | CLI `-source main` + relay 直接 `--delete refs/heads/main` | CLI rc=2 `skipped-protected`；relay rc=1；`main` 始终保留 |
| 数据卫生 | 检查 broker state/audit 与 smoke 输出是否含原始 token/上游 secret | `secret_scan=clean` |

最终 upstream heads 仅剩 `beta,fix/unmerged,main`；smoke 关键行：

```
SMOKE_OK relay_delete=1 bundle_delete=1 bridge_cli_delete=1 cli_unmerged=1 server_unmerged=1 protected_main=1
```

## 5. New issues

- 无与本次修复相关的未解决新问题。
- 任务期间远端 `origin/beta` 从 `5960c7b` 前进到 `78d64cf`（其它 lane 合入）；
  已把本分支 rebase 到最新 `origin/beta` 并在 rebase 后重跑完整相关测试与
  smoke。未推送 `main`/`beta`，未删除任何远端分支。

## 6. 远端验证

- 代码提交推送后 `git ls-remote origin refs/heads/fix/merge-delete-branch-root-20261218`
  实际输出：
  `00fdc402532f31f5ffdb870b94391ce523008cb7\trefs/heads/fix/merge-delete-branch-root-20261218`
  （日志 `/tmp/lane-mdbr-2233/push-code.log`、`/tmp/lane-mdbr-2233/ls-remote-code.txt`）。
- 本报告提交后再次仅推该分支；包含本报告的最终远端 head 记录在
  `lane_notify done`（marker `MERGE-DELETE-BRANCH-ROOT-DONE`）摘要中的
  `ls-remote` head（报告文档本身无法自包含其提交后的 SHA）。
- `main`/`beta` 未由本 lane 推送或删除。
