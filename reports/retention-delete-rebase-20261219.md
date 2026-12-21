# retention + 删支根治分支 rebase 结算报告（RETENTION-DELETE-REBASE-DONE）

- 任务分支：`fix/retention-delete-to-main-20261219`
- 原头：`97ad6c843714751cb8969bfc05c5d58f8a441939`；基：`9e5fba8`（旧 main）
- rebase 目标：`origin/main` = `3300bdc`（Merge pull request #39，现场头）
- 隔离 clone：`/tmp/lane-retrebase-20261219`（未用共享 `/work/bridge` checkout）
- 证据环境：hostname `b4d376242719`（租约容器）、Go `go1.27.5`、`GOCACHE=/tmp/lane-retrebase-20261219-cache`
- Marker：**未写 DONE**（目标分支未能更新）；lane_notify 记 `blocked`
- 新头：rebase 结果 `ec13fc1`（parent `3300bdc`，仅本报告）；目标分支推送 **403 被拒**，未更新（仍 `97ad6c8`）。checkpoint 另推新分支 `fix/retention-delete-to-main-20261219-rebased`。

## 0. 推送结果：BLOCKED（403，force 被拒）

远端推送前确认为原头 `97ad6c8`（`git ls-remote`），随后两次尝试：

```text
$ git push --force-with-lease=fix/retention-delete-to-main-20261219:97ad6c8... origin HEAD:fix/retention-delete-to-main-20261219
Pushing to https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
POST git-receive-pack (5519 bytes)
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
PUSH_RC=1
```

第二次重试同样 403，远端 ref 仍为 `97ad6c8`（未变）。原因：rebase 后新头不是旧头的后代，属 non-fast-forward；broker 的 `checkAncestry` 对非快进一律拒绝（`Grant.Force` 不改变该判定），本 lane capability 亦无 Force。未绕过（未换 ref/凭据/删支重推），按要求如实报告。旧支也不能删：`97ad6c8` 既非 `origin/beta` 也非 `origin/main` 祖先，删除会被 ancestry 证明拒绝。

因此 rebase 结果（本报告提交）作为 checkpoint 推到**新分支** `fix/retention-delete-to-main-20261219-rebased`；目标分支保持原头。

## 1. 等价判定：丢/留提交

命令：

```text
$ git cherry -v origin/main origin/fix/retention-delete-to-main-20261219
- d0a178d fix(deploy): bound session-backups by count/age/total bytes
- 985b4a8 fix(deploy): gate session-backups deletion on settled-session migration
- 21162ff fix: confirm live remote integration tip before branch cleanup
+ 97ad6c8 fix(credbroker): permit beta-merged source branch cleanup via static gate and ancestry proof
```

`-` = patch-id 等价已在 main；`+` = 整提交 patch 不同，需逐文件核。逐项：

| 提交 | 判定 | 判据 |
|---|---|---|
| `d0a178d` retention 上限 | **丢** | `git cherry` 为 `-`；分支头的 `deploy/session-backups-retention.py`、`deploy/test_session_backups_retention.py`、cron、service、timer、`docs/session-backups-retention.md` blob 与 main 完全相同。 |
| `985b4a8` settled 门控 | **丢** | `git cherry` 为 `-`；`.py`/测试/cron/service/docs blob 与 main 相同。`Makefile` 与报告 main 版更新（main 另有 `test-disk-memory-audit`、`test-live-shape-gate` 及报告 beta 合入段），保留 main 版。 |
| `21162ff` 远端集成头确认 | **丢** | `git cherry` 为 `-`；`cmd/bridge/branch.go`、`internal/branchcleanup/branchcleanup.go`、测试、报告 blob 与 main 相同。 |
| `97ad6c8` credbroker 删支门 | **丢** | 整提交 patch-id 不相等，但 13 个文件里 10 个 blob 与 main 完全相同；`bundle.go`/`capability.go`/`gitrelay.go` 的差异全是 main 侧后续新增（见第 4 节）；且 beta 等价提交 `00fdc40`（同名 subject）经 `git merge-base --is-ancestor 00fdc40 origin/main` 证实已在 main 历史中。 |

结果：**4 个提交全部丢弃，0 个保留**。rebase 后分支树与 main 树相同：

```text
$ git rev-parse lane/rebase^{tree} origin/main^{tree}
80c99fae2332d15ff344e48ebaa4e062dcdb7529
80c99fae2332d15ff344e48ebaa4e062dcdb7529
$ git log --oneline origin/main..lane/rebase | wc -l
0
```

结论：该分支相对 main **没有未入 main 的代码增量**；retention 与删支语义均已由 beta 整提进入 main。本分支只剩本报告一个文档提交。

## 2. 冲突解法

```text
$ git rebase --onto origin/main 9e5fba8
CONFLICT (add/add): deploy/cron/bridge-session-backups-retention.cron
CONFLICT (add/add): deploy/session-backups-retention.py
CONFLICT (add/add): deploy/systemd/bridge-session-backups-retention.service
CONFLICT (add/add): deploy/test_session_backups_retention.py
CONFLICT (add/add): docs/session-backups-retention.md
CONFLICT (content): Makefile
CONFLICT (add/add): reports/session-backups-retention-20261218.md
CONFLICT (content): internal/branchcleanup/branchcleanup.go
```

解法：全部 `git checkout --ours`（rebase 中 ours = main）后 `git add` + `git rebase --continue`。依据是第 1 节的 blob 对照：main 版与分支头相同或为超集，分支侧没有需要叠加的行。rebase 自身随后报 `dropping 97ad6c8 ... patch contents already upstream`，四个提交均变空被丢。收尾核对树 SHA 与 main 完全相同（见上）。语义合并，未整文件盲取后不核。

## 3. diff --stat

- rebase 结果对 main：**空**（0 文件，树相同）。
- 最终分支相对 main 只新增本文件：`reports/retention-delete-rebase-20261219.md`。除此之外无文件。

## 4. credbroker 增量语义核对

`97ad6c8` 与 main 现版的三文件差异逐处如下（`git diff 97ad6c8 origin/main -- <file>`）：

1. `internal/credbroker/bundle.go`：main 注释为 `fix/feat/investigate`，分支为 `fix/feat`。main 更新，保留 main。
2. `internal/credbroker/capability.go`：main 多 `CodeDuplicateWatcher`、`CodeWatcherSuperseded`；main 的 `DefaultGrants` 注释含 `investigate/*`。main 更新，保留 main。
3. `internal/credbroker/gitrelay.go`：main 注释含 `investigate`；`statusFor` 多处理 watcher 两个 code。main 更新，保留 main。

关键门控 `checkDeleteGrant` 在 main 与分支头**逐字相同**（`diff -u` 无输出）：

```go
if protectedDelete(ref) || !deletableSourceRef(ref) { ... delete-denied ... }
g := c.grant(entry)
if g == nil || !containsOp(g.Ops, OpPush) || !matchAnyRef(g.RefAllow, ref) { ... delete-denied ... }
for _, pat := range g.RefDeny { if matchRef(pat, ref) { ... delete-denied ... } }
return nil
```

四判保持不变：① 授权且已合入的 fix/feat 源支可删（普通 lane capability，无需 `Grant.Delete`）；② 无匹配 grant（含 `g == nil`、无 push op、越 `ref_allow`）拒；③ 保护名单（main/master/beta/backup*/live*）拒；④ 未合入 beta（或 beta 不存在）拒——由 `checkAncestry` 证明源支活头是 beta 活头祖先。

注意：旧分支三文件落后 main，直接合旧头会回退 `investigate/*` 支持与 watcher denial code；因此不能保留分支版本，只能采用零增量结果。

PASS_TO_PASS（main 树，全包真跑）：

```text
$ go test -count=1 -timeout=600s ./internal/credbroker ./internal/branchcleanup ./cmd/bridge
ok  github.com/stickland1101/bridge/internal/credbroker   189.956s
ok  github.com/stickland1101/bridge/internal/branchcleanup 1.615s
ok  github.com/stickland1101/bridge/cmd/bridge             46.651s
```

覆盖 capability 签发/校验、insteadOf/凭据入口、clone/push 通路、branchcleanup 与 cmd/bridge 既有用例，未回归。

## 5. 冒烟

### 5.1 retention 真 CLI（临时样本：超 count/age/bytes + 未 settled + 活跃）

样本：8 个 `YYYYMMDD-HHMMSS` 目录各 1000B，mtime 从 100h 到 0h；`latest -> 20261206-000001`；参数 `--max-count 3 --max-age-hours 24 --max-total-bytes 2500`。

① dry-run（gate 未开）：

```text
$ python3 deploy/session-backups-retention.py --root $ROOT --max-count 3 --max-age-hours 24 --max-total-bytes 2500
session-backups-retention mode=dry-run ... gate=blocked gate_reason=gate-missing backups=8 kept=2 deleted=0 would_delete=6 deleted_by_age=3 deleted_by_count=2 deleted_by_bytes=1 ... remaining_bytes=2000 ...
rc=0
dirs_after_dry_run=8        # dry-run 未删任何目录
```

只列可删：age 3 个（01/02/03）、count 2 个（04/05）、bytes 1 个（07）；保留最新 `20261208` 与 `latest` 目标 `20261206`（活跃/最新不被删）。

② `--apply` 但 migration gate 未开（未 settled）：

```text
$ ... --apply
session-backups-retention mode=apply ... gate=blocked gate_reason=gate-missing ... deleted=0 ...
refusing --apply: settled-session migration gate closed (gate-missing); no snapshots deleted. ...
rc=3
dirs_after_blocked_apply=8  # 零删除
```

③ 写非空 `SETTLED-SESSIONS-MIGRATED` 后 `--apply`：

```text
$ ... --apply
session-backups-retention mode=apply ... gate=open ... backups=8 kept=2 deleted=6 would_delete=6 deleted_by_age=3 deleted_by_count=2 deleted_by_bytes=1 ... deleted_bytes=6000 remaining_bytes=2000 ...
rc=0
remaining: 20261206-000001 20261208-000001
```

另：`python3 deploy/test_session_backups_retention.py` → `Ran 12 tests ... OK`。

### 5.2 删支真接口（真 git push HTTP + 真 bare 仓 + broker/relay handler）

```text
$ go test -count=1 -v -timeout 300s ./internal/credbroker -run 'TestE2EMergedSourceBranchDeleteAuthorization|TestE2EDeletePolicy|TestBundleDeleteUnmergedDenied|TestBundleDeleteDenials|TestBundleDeleteNamespaceGate|TestProtectedDeletePatternsMirrorBranchCleanup|TestDeleteCandidateDoesNotNeedDeleteFlag|TestCheckPushCommandCreateUpdateMatrix'
GO_TEST_RC=0
--- PASS: TestE2EMergedSourceBranchDeleteAuthorization (5.02s)   # delete_outside_scope / unmerged_even_with_delete / main_with_delete / beta_with_merge_authority
--- PASS: TestE2EDeletePolicy (4.16s)                             # merged deletes with ordinary capability; unmerged denied even with Delete
--- PASS: TestBundleDeleteUnmergedDenied (2.99s)
--- PASS: TestBundleDeleteDenials (1.87s)                         # protected_main / protected_beta / outside_ref_allow / stale_expect / absent_source
--- PASS: TestBundleDeleteNamespaceGate (1.29s)
--- PASS: TestProtectedDeletePatternsMirrorBranchCleanup (0.01s)
--- PASS: TestDeleteCandidateDoesNotNeedDeleteFlag (0.00s)
--- PASS: TestCheckPushCommandCreateUpdateMatrix (0.01s)
PASS
ok  github.com/stickland1101/bridge/internal/credbroker  15.494s
```

四判对应：可删 = `TestE2EDeletePolicy` 已合入源支用普通 capability 删除；无匹配 grant 拒 = `delete_outside_scope`（真 push 被拒，denial scope 为该 ref）；保护拒 = `main_with_delete`（protected-ref）与 `TestBundleDeleteDenials/protected_main,protected_beta`、`TestBundleDeleteNamespaceGate`；未合拒 = `unmerged_even_with_delete`（delete-denied）与 `TestBundleDeleteUnmergedDenied`。所有拒绝均断言 upstream ref 未变化。

## 6. 先失败对照

不存在“增量缺失”的失败判据：四个提交的等价补丁都已在 main（第 1 节）。因此没有可引用的先失败原文，也**不是 UNKNOWN**，而是明确的“无增量”。可给的对照是入 main 前后的门控差异：

```text
# 旧基 9e5fba8（BEFORE）：删支必须有显式 Delete grant
if g != nil && g.Delete && matchAnyRef(g.RefAllow, ref) { return nil }
# main 3300bdc（AFTER）：静态门 + 后续 ancestry 证明，无需 Delete grant
if g == nil || !containsOp(g.Ops, OpPush) || !matchAnyRef(g.RefAllow, ref) { ... }
```

该 AFTER 行为在 5.2 的真接口冒烟中四判全过。

## 7. UNKNOWN 三项状态

1. **colab writer 仍按 KEEP 直删、不查 marker**：跨仓缺口，本路不修。本路未改该仓/该 writer，无回归；是否已由他人修复仍 **UNKNOWN**。
2. **生产 cron 是否已安装**：**UNKNOWN**，本路未验（未触碰生产）。
3. **retention `--apply` gate 部署后验证**：**UNKNOWN**，本路只做本地真 CLI（5.1 已验 gate 关闭拒/开启删）；生产部署后验证未做，也未部署。

以上三项不当作 PASS。

## 8. 新问题

- 无新缺陷。记录一个合并风险：旧头 `97ad6c8` 的 `bundle.go`/`capability.go`/`gitrelay.go` 落后 main，若直接合旧头会回退 `investigate/*` 与 watcher denial code；应以本 rebase 结果（零代码增量）为准，不合旧头。

RETENTION-DELETE-REBASE-BLOCKED（force-push-403；DONE marker 未写）
