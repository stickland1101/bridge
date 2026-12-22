# merge lane 合入后删源分支修复

- lane: `fix/merge-lane-delete-branch-20261222`
- repo: `bridge`
- marker: `MERGE-LANE-DELETE-BRANCH-DONE`
- 控制面主机: `hcss-ecs-47d5`（执行容器 Gate0 `/work` 存在）
- 隔离 worktree: `/work/bridge-merge-lane-delete-branch-20261222`
- 会话临时目录: `/tmp/lane-merge-lane-delete-branch-20261222`
- 分支基线: `cec4f8de24b6230154a155206e754dbb1725b6db`（lane 启动时 `origin/beta`）
- 代码提交: `c8ffc45e16a3269b78205fbb47f4d888a3fd32c6`
- 推送远端: 仅 `origin fix/merge-lane-delete-branch-20261222`；未合 `beta`/`main`（keeper 合批）
- 推送时受保护头: `origin/beta=da744932354f01e6f409a918057dec22ccd5ad33`、`origin/main=7b63ea2e804f7cd33510cf14e390472ca5de5f3f`（未改动）
- `refs/heads/fix/*` 计数: 推送前 **241** → 推送本分支后 **242**（+1 本 lane，无删改他支）

## 根因与修复

原实现已有源支预检、实时 tip 祖先核与 broker trusted delete-merged 端点，但 merge
lane 合入后删支闭环仍有四个缺口：

1. **多源 merge 漏删**：`bridge branch cleanup` 的 `-source` 只能传单支；多源合并时
   容易只清理一支，其他源支留在远端。
2. **失败不落账**：`pending-delete-denied`（403/delete-denied）、
   `skipped-not-merged`（非祖先）、hard failure 只打印到终端/报告，没有结构化、
   可追加的失败登记，后续无人重试，形成「静态说已合、远端支还在」。
3. **保护清单缺口**：`crawl` 与 `in-flight` 不在 `internal/branchcleanup`
   `defaultKeepPatterns`，也不在 credbroker `protectedDeletePatterns`；与
   「main/beta/crawl/备份/live/in-flight 永不删除」要求不符。
4. **祖先核的冲突流程未写死**：源支 rebase 后合入副本会让原始源支不再成为 beta
   祖先，broker 祖先门继续 403；旧文档未说明必须在 merge commit 中解冲突并用
   `skipped-not-merged` 登记拒绝、不得绕过祖先门强删。

已落地改动：

- `internal/branchcleanup/cleanup_record.go`（新）：JSONL 失败登记模型与
  `RecordsForCleanup`/`RecordCleanup`。仅登记 `pending-delete-denied`→
  `branch-delete-pending`、`skipped-not-merged`→`branch-delete-refused`、
  `delete-failed`/`verify-failed`/`error`→`branch-delete-failed`；成功、本来不存在、
  受保护拒绝不记账；记录含 dispatch/lane、实时 integration tip、pre/post tip、
  denial_code、marker、脱敏 delete_output；`O_APPEND` 单行追加。
- `cmd/bridge/branch.go`：`-source` 改为可重复/逗号分隔批量清理；新增 `-record`、
  `-dispatch-id`、`-lane-id`；多支输出 `results[]` 批对象，退出码按
  `1 > 4 > 2 > 0` 聚合；记账失败返回 exit 1；单支输出兼容原形态。
- `internal/branchcleanup/branchcleanup.go` + `internal/credbroker/capability.go`：
  保护模式同步补齐 `crawl`/`crawl/*`/`crawl-*`/`crawl_*` 与
  `in-flight`/`inflight` 全族（含嵌套/带中缀变体），双清单由镜像测试锁定。
- `docs/merge-branch-cleanup-20261216.md`：补强制流程多源参数、失败登记 JSONL、
  保护清单、冲突/rebase 祖先约束与冒烟脚本。
- 测试：`cleanup_record_test.go`（状态映射+脱敏追加）、`branch_test.go` 真实
  bare remote CLI 多支批删/混合批账本用例、`branchcleanup_test.go` 保护表补
  crawl/in-flight、`broker_ref_delete_test.go` 保护镜像断言补 crawl/in-flight。
- `scripts/acceptance-merge-lane-delete-branch-20261222.sh`（新）：可重复执行冒烟。

## 登记面清单

- **registry/env 登记：无。** 未新增/修改环境变量、配置键、systemd/cron/deploy
  安装项或生命周期 registry 条目；新增的只是 `bridge branch cleanup` 本地 CLI
  flags（`-record`/`-dispatch-id`/`-lane-id`，`-source` 多值）与包内 JSONL 文件，
  不需要部署或 registry 登记。复核：`git diff` 新增行无 `os.Getenv`/`LookupEnv`/
  `BRIDGE_*`；仓库无 `registry/` 目录，非 docs/reports 引用仅出现在
  `cmd/bridge`、`internal/branchcleanup`、`internal/credbroker`、验收脚本。
- **双写面：有 1 处既有静态清单镜像。** 受保护模式同时存在于
  `internal/branchcleanup/branchcleanup.go:defaultKeepPatterns` 与
  `internal/credbroker/capability.go:protectedDeletePatterns`，本次两处同步增加
  crawl/in-flight，并由 `TestProtectedDeletePatternsMirrorBranchCleanup` 校验
  二者对 20+ 变体一致拒绝；后继修改必须双写并跑该测试。JSONL 记账只有
  `CleanupRecord` 单写者（`RecordCleanup` 追加），无 DB/服务双写。文档与帮助文本
  重复描述属说明性镜像，非运行时配置。
- **冲突面：**
  - 改动文件：`cmd/bridge/{branch.go,branch_test.go}`、
    `internal/branchcleanup/{branchcleanup.go,branchcleanup_test.go,cleanup_record.go,cleanup_record_test.go}`、
    `internal/credbroker/{capability.go,broker_ref_delete_test.go}`、
    `docs/merge-branch-cleanup-20261216.md`、新验收脚本。
  - 本地对象可判定的既有/在飞相关支（`ls-remote` + 本地对象，未 fetch）：
    `fix/cleanup-bridge41-20261221`(`d7847e40`)、
    `fix/bridge-beta-promote-decision-20261221`(`3d9473a0`)、
    `fix/spawn-rootfix-deploy-precheck-20261221`(`226ba83a`)、
    `fix/lease-supply-watermark-verify-20261221`(`971f062a`)、
    `fix/dash-bypool-verify2-20261221`(`e1314872`)、
    `fix/merge-bridge-batch-ep-20261221`(`b029b680`) 的 commit 均在本地对象中且
    是基线 `cec4f8de` 祖先（已合入），无合入冲突；其远端分支仍未删，见下「既有
    清理债」。
  - 本地无对象、按「禁懒取全量比对」未 fetch、文件级重叠未证明的相关在飞/同名支：
    `fix/merge-delete-branch-checkpoint-20261222`(`20085f2a`，名称最接近，**keeper
    需确认合并顺序/是否重复实现**)、`fix/cleanup-bridge39-20261221`、
    `fix/branch-cleanup-batch19-20261220`、`fix/laneq-inflight-ledger-20261219`、
    `fix/schema-v12-rollback-verify-20261221`、`fix/cred-delete-stale-comments-*`。
    它们未合入本分支基线。
  - 推送时 `origin/beta` 已从基线前进到 `da744932`（本 lane 期间其他批次合入）；
    按约束未拉取该增量做全量比对，merge-gate/测试在本分支树（基线+c8ffc45e）通过，
    合批时由 keeper 在最新 beta 上重跑 gate 处理可能冲突。
- **schema/表登记：无。** 未改 DB schema/migration/表定义，无 SQL/DDL、无
  `changes`/`trains` 新表；失败登记是调用方指定路径的本地追加 JSONL 文件，不是
  数据库表或服务端持久化 schema。

## 冒烟

### 1) merge 形态真删源支 + 失败登记（真实 git bare remote + 真实构建 CLI）

模块：`cmd/bridge` `bridge branch cleanup` + `internal/branchcleanup` +
真实 `git merge --no-ff` 推送形态。脚本内真实创建源支并 `--no-ff` 合入 `beta`，
调用构建出的 `bridge branch cleanup` 删除并 `git ls-remote --heads` 复核为空；
混合批用 pre-receive hook 返回 broker 形状 `delete-denied` 验证保留+登记，并验证
未合入拒绝、`crawl`/`in-flight` 受保护不删、不写账本。

确切命令：

```sh
cd /work/bridge-merge-lane-delete-branch-20261222
./scripts/acceptance-merge-lane-delete-branch-20261222.sh
```

结果原文（含退出码）：

```text
BUILD_BRIDGE_RC=0
=== CLEANUP merge sources=fix/smoke-a,fix/smoke-b rc=0 ===
{
  "ok": true,
  "exit_code": 0,
  "results": [
    {
      "status": "deleted",
      "ok": true,
      "remote": "origin",
      "source_branch": "fix/smoke-a",
      "source_ref": "refs/heads/fix/smoke-a",
      "integration_ref": "refs/heads/beta",
      "merged": true,
      "integration_tip": "cd47ffbb0752b5fb944e56bda52f51b664e6e27c",
      "pre_delete_tip": "428ca118b2a0749ed3fda4004c1cee452602d4f2",
      "deleted": true,
      "verified_absent": true,
      "report_marker": "BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-a",
      "report_action": "record deletion and empty ls-remote verification in the merge report"
    },
    {
      "status": "deleted",
      "ok": true,
      "remote": "origin",
      "source_branch": "fix/smoke-b",
      "source_ref": "refs/heads/fix/smoke-b",
      "integration_ref": "refs/heads/beta",
      "merged": true,
      "integration_tip": "cd47ffbb0752b5fb944e56bda52f51b664e6e27c",
      "pre_delete_tip": "48c1f92e8384ffcdd09892d7dd1f9dc45b6f361f",
      "deleted": true,
      "verified_absent": true,
      "report_marker": "BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-b",
      "report_action": "record deletion and empty ls-remote verification in the merge report"
    }
  ]
}
PASS: merged sources deleted and ls-remote verified absent
LS_REMOTE_ABSENT fix/smoke-a=''
LS_REMOTE_ABSENT fix/smoke-b=''
=== CLEANUP mixed sources=fix/smoke-denied,fix/smoke-unmerged,crawl/topic,in-flight/lane-1 rc=4 ===
{
  "ok": false,
  "exit_code": 4,
  "results": [
    {
      "status": "pending-delete-denied",
      "ok": false,
      "remote": "origin",
      "source_branch": "fix/smoke-denied",
      "source_ref": "refs/heads/fix/smoke-denied",
      "integration_ref": "refs/heads/beta",
      "merged": true,
      "integration_tip": "cd47ffbb0752b5fb944e56bda52f51b664e6e27c",
      "pre_delete_tip": "ca54837040e44945e3f96ab2ebedac6af2f64d57",
      "post_delete_tip": "ca54837040e44945e3f96ab2ebedac6af2f64d57",
      "deleted": false,
      "verified_absent": false,
      "denial_code": "delete-denied",
      "delete_output": "remote: remote: {\"code\":\"delete-denied\",\"hint\":\"merge-lane smoke denial\"}        \nTo /tmp/.pi/agent/sessions/tmp/merge-lane-delete-branch.SMlgRh/remote.git\n ! [remote rejected] fix/smoke-denied (pre-receive hook declined)\nerror: failed to push some refs to '/tmp/.pi/agent/sessions/tmp/merge-lane-delete-branch.SMlgRh/remote.git'",
      "report_marker": "BRANCH-DELETE-PENDING refs/heads/fix/smoke-denied code=delete-denied",
      "report_action": "deletion refused by fail-closed policy (source namespace/protection/unmerged or unavailable live beta, or credential denial): keep the branch, add 合入后删源分支 PENDING entry to the settlement report, notify lane_notify milestone (or blocked if deletion gates done), and hand off to control-plane cleanup; never force",
      "record_path": "/tmp/.pi/agent/sessions/tmp/merge-lane-delete-branch.SMlgRh/cleanup-ledger.jsonl"
    },
    {
      "status": "skipped-not-merged",
      "ok": false,
      "remote": "origin",
      "source_branch": "fix/smoke-unmerged",
      "source_ref": "refs/heads/fix/smoke-unmerged",
      "integration_ref": "refs/heads/beta",
      "integration_tip": "cd47ffbb0752b5fb944e56bda52f51b664e6e27c",
      "pre_delete_tip": "7d8f80b6cf04a6b09d53d9a3c10bbc9c499b510b",
      "deleted": false,
      "verified_absent": false,
      "report_marker": "BRANCH-DELETE-REFUSED refs/heads/fix/smoke-unmerged not-merged-into refs/heads/beta",
      "report_action": "source branch is not an ancestor of the live integration ref; merge first, do not delete",
      "record_path": "/tmp/.pi/agent/sessions/tmp/merge-lane-delete-branch.SMlgRh/cleanup-ledger.jsonl"
    },
    {
      "status": "skipped-protected",
      "ok": false,
      "remote": "origin",
      "source_branch": "crawl/topic",
      "source_ref": "refs/heads/crawl/topic",
      "integration_ref": "refs/heads/beta",
      "protected": true,
      "deleted": false,
      "verified_absent": false,
      "report_marker": "BRANCH-DELETE-PROTECTED refs/heads/crawl/topic",
      "report_action": "protected branch (main/master/beta/crawl/backup/live/in-flight or -keep); do not delete"
    },
    {
      "status": "skipped-protected",
      "ok": false,
      "remote": "origin",
      "source_branch": "in-flight/lane-1",
      "source_ref": "refs/heads/in-flight/lane-1",
      "integration_ref": "refs/heads/beta",
      "protected": true,
      "deleted": false,
      "verified_absent": false,
      "report_marker": "BRANCH-DELETE-PROTECTED refs/heads/in-flight/lane-1",
      "report_action": "protected branch (main/master/beta/crawl/backup/live/in-flight or -keep); do not delete"
    }
  ],
  "record_path": "/tmp/.pi/agent/sessions/tmp/merge-lane-delete-branch.SMlgRh/cleanup-ledger.jsonl"
}
PASS: pending denied + unmerged refused + crawl/in-flight protected
LS_REMOTE_KEPT fix/smoke-denied=$'ca54837040e44945e3f96ab2ebedac6af2f64d57\trefs/heads/fix/smoke-denied'
LS_REMOTE_KEPT fix/smoke-unmerged=$'7d8f80b6cf04a6b09d53d9a3c10bbc9c499b510b\trefs/heads/fix/smoke-unmerged'
LS_REMOTE_KEPT crawl/topic=$'7967c2d13c0cfb379c4622832f601cd7f4a1c8df\trefs/heads/crawl/topic'
LS_REMOTE_KEPT in-flight/lane-1=$'f778456e59e6e3573760b21b18180cb23de11cbc\trefs/heads/in-flight/lane-1'
PASS: failure ledger has pending+refused only
CLEANUP_MERGE_RC=0 CLEANUP_MIXED_RC=4
ACCEPTANCE_MERGE_LANE_DELETE_BRANCH_OK
```

退出码：`SMOKE_FINAL_RC=0`（脚本内聚合 `CLEANUP_MERGE_RC=0`、
`CLEANUP_MIXED_RC=4` 与断言一致）。

### 2) credbroker 真实 broker 删除授权/祖先门/trusted delete-merged

模块：`internal/credbroker`（真实 HTTP credbroker fixture + 真实临时 git remote
+ capability/gitrelay 全链路；覆盖 403/delete-denied、未合入拒绝、受保护拒绝、
beta merge grant 删源支、`/v1/delete-merged` 拒绝层与自动模式 fail-closed）。

确切命令：

```sh
cd /work/bridge-merge-lane-delete-branch-20261222
go test ./internal/credbroker -count=1 -timeout=240s -run '^(TestE2EStrictUpstreamCreateFFDelete|TestBundleDeleteMergedSource|TestBundleDeleteUnmergedDenied|TestBundleDeleteDenials|TestBundleDeleteNamespaceGate|TestDeleteGrantKeystoreAndIssuanceGates|TestE2EMergedSourceBranchDeleteAuthorization|TestProtectedDeletePatternsMirrorBranchCleanup|TestDeleteCandidateDoesNotNeedDeleteFlag|TestDeleteMerged.*|TestMergeGrantBetaSourceCleanup|TestE2EDeletePolicy)$' -v
```

结果原文（节选，全部 PASS）：

```text
=== RUN   TestBundleDeleteDenials/protected_main
--- PASS: TestBundleDeleteDenials/protected_main (0.02s)
--- PASS: TestBundleDeleteDenials/protected_beta (0.02s)
=== RUN   TestE2EMergedSourceBranchDeleteAuthorization/unmerged_even_with_delete
--- PASS: TestE2EMergedSourceBranchDeleteAuthorization (1.40s)
--- PASS: TestProtectedDeletePatternsMirrorBranchCleanup (0.00s)
--- PASS: TestDeleteMergedNonAncestorAndHeadChangedDeny (0.43s)
--- PASS: TestDeleteMergedProtectedAndUnknownDeny (0.29s)
--- PASS: TestDeleteMergedAutoNoTrainsFailClosed (0.09s)
--- PASS: TestDeleteMergedSuccessIdempotentAuditAndSwitchOff (1.12s)
--- PASS: TestE2EDeletePolicy (1.40s)
--- PASS: TestMergeGrantBetaSourceCleanup (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	13.681s
```

退出码：`rc=0`。

### 3) 全树 merge gate

确切命令：

```sh
cd /work/bridge-merge-lane-delete-branch-20261222
MERGE_GATE_CACHE_DIR=/tmp/.cache/go-build \
MERGE_GATE_TMPDIR=/tmp/lane-merge-lane-delete-branch-20261222/gotmp \
MERGE_GATE_TIMEOUT=10m ./scripts/merge-gate.sh -C .
```

结果原文：

```text
[merge-gate 2026-12-22T06:11:29Z] tree=/work/bridge-merge-lane-delete-branch-20261222 gocache=/tmp/.cache/go-build gotmpdir=/tmp/lane-merge-lane-delete-branch-20261222/gotmp gomodcache=<inherited> timeout=10m
MERGE_GATE_TREE=/work/bridge-merge-lane-delete-branch-20261222
MERGE_GATE_BUILD_RC=0
MERGE_GATE_BUILD_CLASS=PASS
MERGE_GATE_VET_RC=0
MERGE_GATE_VET_CLASS=PASS
MERGE_GATE_RED_PACKETS:
(none)
--- go build ./... rc=0 class=PASS lines=0 (tail 40) ---
--- go vet ./... rc=0 class=PASS lines=0 (tail 40) ---
MERGE_GATE=PASS
```

退出码：`MERGE_GATE_RC=0`。

## 验证

- `go test ./internal/branchcleanup ./cmd/bridge ./internal/credbroker -count=1 -timeout=300s`
  → 全部 PASS，`rc=0`（`branchcleanup` 2.498s，`cmd/bridge` 132.469s，
  `credbroker` 130.993s）。
- `go build ./...` → `GOBUILD_RC=0`；`go vet ./...` → `GOVET_RC=0`；
  `git diff --check` 通过。
- 既有预检回归 `./scripts/acceptance-merge-source-precheck-20261220.sh`：
  确切命令同上（本 worktree 执行），结果原文（节选）：

```text
=== PRECHECK exists source=fix/exists rc=0 ===
=== PRECHECK missing source=fix/missing rc=3 ===
PRECHECK_EXISTS_RC=0 PRECHECK_MISSING_RC=3
=== ENQUEUE missing source=fix/missing rc=3 ===
=== ENQUEUE exists source=fix/exists rc=0 ===
ENQUEUE_MISSING_RC=3 ENQUEUE_EXISTS_RC=0
PASS: missing source blocked, existing source enqueued
ok  	github.com/stickland1101/bridge/internal/lanelledger	0.344s
SETTLE_UNPUSHED_TEST_RC=0
```

  退出码：`PRECHECK_ACCEPTANCE_RC=0`。

## 既有清理债（本次实测，未代删他支）

推送前 `git ls-remote origin 'refs/heads/fix/*'` 共 241 支；其中本地对象可证明
已是基线 `cec4f8de` 祖先、但远端仍存活（已合未删）的支：

| 分支 | tip | 证据 |
|---|---|---|
| `fix/cleanup-bridge41-20261221` | `d7847e40723a06cfa32e2fc6a07ec839c2d4918e` | `merge-base --is-ancestor` = 是 |
| `fix/bridge-beta-promote-decision-20261221` | `3d9473a069ed7eb5385f0581d326fc22223495fd` | 是 |
| `fix/spawn-rootfix-deploy-precheck-20261221` | `226ba83a5dfa1cddb96e376b943f11636f51287c` | 是 |
| `fix/lease-supply-watermark-verify-20261221` | `971f062aa4480030a99c6bfa1b905147ec021b61` | 是 |
| `fix/dash-bypool-verify2-20261221` | `e1314872622e62228d9a6ef1b7a0534810fd15bd` | 是 |
| `fix/merge-bridge-batch-ep-20261221` | `b029b680ab5369dd4879c0ec3f1d19d4144a0b65` | 是 |

`fix/schema-v12-rollback-verify-20261221`(`658c4505`) 远端仍存活但本地无对象，
按禁懒取未 fetch，未证祖先，不计入上表。上述债交给控制面用新的批量
`bridge branch cleanup -source a,b,... -record ...` 重驱；本 lane 不删除其他 lane
分支、不 force-push。

## 新问题

无。未发现需阻断结算的新缺陷或凭据泄露；本轮代码/脚本/报告未包含 token。
观察项（不阻塞结算）：并发远端存在名称相邻的
`fix/merge-delete-branch-checkpoint-20261222`（本地无对象），keeper 合批时需
协调两份实现的先后，避免重复合入；既有清理债见上一节。
