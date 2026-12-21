# credbroker thin-pack 基对象解析修复 — 20261216

Lane: `lane-thinpack1103` · Branch: `fix/broker-thin-pack-20261216`
Marker: `BROKER-THIN-PACK-1103-DONE`
Baseline: `beta` @ `2e4202e1fd154d302cb239b836c54aece5efdc81`
Worktree: `/work/bridge-lane-thinpack1103`（隔离 worktree，基准为 `origin/beta`）

## 结论

已定位并修复 merge batch 9 的 403 根因：broker 校验 thin pack 时，
`checkAncestry` 的回退阶段把某个 head 的 `--depth=1` 快照 fetch 进了
**共享 cache 仓库**。该仓库此前已通过 `--filter=tree:0` 或 commit-only
fetch 持有同一 tip commit，却没有其 tree/blob；Git 服务端因此认为该
commit 的所有对象都已存在，不再传输 tree/blob。thin pack 的 `REF_DELTA`
基对象若是某个**未更新分支 tip** 上的 tree/blob，就始终缺失，
`index-pack`/`rev-list --objects --stdin` 无法验证，最终以
`non-fast-forward` 拒绝合法 fast-forward：

```text
received pack cannot be verified; refusing the update
```

修复方式：每个 head 的 depth-1 回退快照都 fetch 进一个**全新的 bare
仓库**（无本地 ref/对象），再通过 alternates 将其 object store 暴露给
校验 mirror。全新仓库保证服务端不会因“已有该 commit”而省略 tree/blob。
同时，单 ref fetch 的存在性判断改为使用 `ls-remote` 给出的当前 tip OID，
避免共享 cache 中复用的 `refs/cred/*` 旧 ref 让 fetch 被错误跳过。

## 证据（旧版失败 / 修复后通过）

同一回归测试在基准 `origin/beta`（未打修复）上直接复现生产拒绝：

```text
=== RUN   TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob
    gitrelay_thin_resolve_test.go:201: valid fast-forward with base on non-updated branch tip must be allowed: code=non-fast-forward hint="received pack cannot be verified; refusing the update"
--- FAIL: TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob (2.81s)
FAIL
FAIL    github.com/stickland1101/bridge/internal/credbroker   2.848s
```

修复后：

```text
=== RUN   TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob
--- PASS: TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob (5.08s)
PASS
ok      github.com/stickland1101/bridge/internal/credbroker     5.164s
```

## 本分支变更

1. `internal/credbroker/gitrelay.go`
   - 新增 `fetchRefSnapshot`：为单个 head 在 `mirror/snap/<n>` 新建 bare
     仓库，`--depth=1` fetch 该 head，并把其 objects 加入 mirror 的
     alternates。`resolvePackBySingleHeads` 不再复用共享 cache 的
     commit-only 对象。
   - 新增 `appendAlternate`，保留 mirror 原有的 cache alternate。
   - 新增 `remoteHeadsDetailed`（ref -> OID，仅 `ls-remote` 元数据）和
     `fetchSingleRefAt`；expansion 2/3 以当前远端 tip OID 判断对象是否
     已存在，而不是只看可能过期的本地 ref。
   - 删除操作走 expansion 2 时，ref 是 `beta`，待证明 tip 取 `p.from`
     （beta tip），与分支删除逻辑保持一致。
2. `internal/credbroker/gitrelay_thin_resolve_test.go`
   - `TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob`：构造
     `H -- Bt (beta)` 与 `H -- F2 (fix/feat)`，本地在 `merge(Bt,F2)`
     之上再提交 `N`；`big.txt` v3 的 `REF_DELTA` 基对象是 `F2` tip 上的
     blob。测试先向 cache 只写入 `F2` 的 commit 对象，再断言该合法
     fast-forward 必须被允许。
   - 测试拒绝 raw OID want（模拟 GitHub 行为），并断言 thin pack 的
     `REF_DELTA` 基对象确实包含未更新分支 tip 的 blob，防止 fixture
     退化。

## 测试与构建结果

```text
$ go test ./internal/credbroker -run '^TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob$' -count=1 -v -timeout=120s
PASS (ok ... 5.164s)

$ go test ./internal/credbroker -count=1 -timeout=15m
ok github.com/stickland1101/bridge/internal/credbroker 618.022s

$ go build ./...
GO_BUILD_RC=0
```

`git diff --check` 无输出；全量 `internal/credbroker` 测试在修复后通过。

## 推送与远端校验

代码 + 回归测试提交：`358b219f35822c4d0e62ac0e48aeebfb703bf68b`。

普通 push 一次成功，未触发 thin-pack 403，因此**未使用**
`git -c pack.window=0 push` 规避：

```text
$ git push origin HEAD:refs/heads/fix/broker-thin-pack-20261216
 * [new branch]      HEAD -> fix/broker-thin-pack-20261216
PUSH_NORMAL_RC=0
```

```text
$ git ls-remote origin refs/heads/fix/broker-thin-pack-20261216
358b219f35822c4d0e62ac0e48aeebfb703bf68b    refs/heads/fix/broker-thin-pack-20261216
LOCAL_HEAD=358b219f35822c4d0e62ac0e48aeebfb703bf68b
```

以上是本报告提交前的校验；报告提交会在此代码提交之上追加，追加后再次
push 并用 `ls-remote` 核对最终分支 tip。未推送 `main`，未做部署/重启/
控制面变更。

## 新问题

无。本次问题已定位并修复；未发现新的独立阻塞问题。
