# Settlement report — warm-pool checkout readiness gate (Phase 2)

- Lane: `lane-warmpool1757`
- Marker: `LEASE-WARM-POOL-V2-1757-DONE`
- Branch: `fix/lease-warm-pool-v2-20261216`
- Base: `origin/beta` @ `19771539d91ed0f0230130392190224c29e10d71`
- Checkout: `/work/bridge-lane-warmpool1757-uniq`（lane 唯一后缀，未共用其它 checkout）
- Temp dir: `/tmp/lane-warmpool1757`
- Implementation commit: `4f00ddcc8d0b69505272dab239880637454e1110`
- Merge target: `beta`；本 lane 只推功能分支，不直推 `main`/`beta`。

## Gate0 / precheck

- 写入前正面核落点：`/work` 存在且可写（探针文件创建/删除成功），
  `df -P /work` 可用空间约 107 GiB（> 20 GiB）。主机名为 12-hex executor id，
  非 `hcss-ecs-47d5`；按任务要求未把 12-hex 主机名单独当沙箱证明。
- 分支核查只用 `ls-remote` + 本地对象：`fix/lease-warm-pool-20261216`
  (`ab04546`) 已是 `origin/beta` 的祖先（`git merge-base --is-ancestor` 退出 0），
  即 P1 已合入 beta。因此本 lane 按任务要求做“已合”分支的增量，而不是在旧分支上
  解冲突。
- 私有仓访问只走 `cred-git-helper`/capability broker；未匿名克隆，未使用
  `--no-filter`/`--unshallow`/`--find-object` 或批量 blob 比对。

## 交付内容（Phase 2 增量）

在 P1 五态状态机之上，把 warm pool 与 `/work` checkout 就绪门衔接起来：

1. **暖池租约携带 checkout** — `internal/sched/warm_pool.go`
   - 新增 `WarmCheckout{Path, Branch, Head}`、`WarmCheckoutState` 与可注入的
     `WarmCheckoutProbe`。
   - `WarmPoolSlot` 记录 `Checkout/CheckoutHead/CheckoutBranch/
     CheckoutReadyAt/CheckoutCheckedAt`。
   - `WarmPool.WorkRoot` 默认 `/work`（测试可注入临时根），checkout 路径必须是
     绝对路径、位于根下且不能是根目录本身；`..` 逃逸在入池时即拒绝。
   - `AddPreheat` 现在必须收到 checkout 声明；缺失返回
     `ErrWarmCheckoutRequired`。

2. **真实的 checkout 就绪探测** — `ProbeWarmCheckout`
   - 解析符号链接后再次确认仍在 `WorkRoot` 下，防止链接逃逸。
   - 必须是目录、有 `.git`（目录或 linked worktree 的 `gitdir:` 文件），且
     `HEAD` 可解析到 commit：支持 loose ref、`packed-refs`、worktree
     `commondir`、detached HEAD。
   - 声明了 `Branch`/`Head` 时必须与实际一致（`Head` 支持 >=4 位缩写）。
   - 失败统一包装 `ErrWarmCheckoutNotReady`，调用方用 `errors.Is` 判定。

3. **门禁贯穿入池与复用** —
   - `CompletePreheat`：checkout 不就绪不得进入 `ready`，槽位保持 `preheat`。
   - `CanDispatch`/`Acquire`：每次派发前重新探测；checkout 丢失/漂移时拒绝，
     并跳过坏槽位选择下一个可用槽位。
   - `CompleteReset`：reset 完成后仍须复检 checkout；失败保持 `resetting`，
     由调用方 `Invalidate`/`EvictInvalid`，不会带旧 checkout 回到 `ready`。
   - P1 的 reset 未完成优先级保持不变。

4. **测试** — `internal/sched/warm_pool_test.go`（适配 checkout 必填）与
   `internal/sched/warm_pool_checkout_test.go`（新增）。
   - 覆盖：缺 checkout/相对路径/根外路径/根目录本身/`..` 逃逸；缺 HEAD、
     悬空 ref、branch/head 声明不符；checkout 丢失后 `CanDispatch`/`Acquire`
     拒绝且跳过坏槽位；符号链接逃逸；reset 后复检失败；linked worktree +
     `commondir` + `packed-refs` 解析。

## Verification commands and results

均在最终工作树上执行（`GOMAXPROCS=2`，隔离
`/tmp/lane-warmpool1757/{gocache,gotmp,gopath,gomodcache}`）：

- `go test ./internal/sched -run 'TestWarm|TestManagerDispatchWarm' -count=1 -v`
  → **PASS**（新增与既有 warm 测试全部通过，含 5 个 v2 checkout 测试函数及子测试）。
- `go test ./internal/sched/... -count=1`
  → **PASS**（`ok github.com/stickland1101/bridge/internal/sched 2.279s`）。
- `go test -race ./internal/sched -run 'TestWarm|TestManagerDispatchWarm' -count=1`
  → **PASS**（`ok .../internal/sched 1.070s`）。
- `go test ./internal/preflight/... ./internal/executor/... ./internal/execstate/... -count=1`
  → **PASS**（`preflight 18.295s`、`executor 0.039s`、`execstate 1.037s`）。
- `go vet ./internal/sched/...` → **PASS**（exit 0）。
- `gofmt -w internal/sched/warm_pool.go internal/sched/warm_pool_test.go
  internal/sched/warm_pool_checkout_test.go`；`git diff --check` → **PASS**。

## 远端核对

实现提交 `4f00ddc` 推送后：

```
$ git ls-remote origin refs/heads/fix/lease-warm-pool-v2-20261216
4f00ddcc8d0b69505272dab239880637454e1110	refs/heads/fix/lease-warm-pool-v2-20261216
```

本报告提交位于实现提交之上；分支头以推送后的 `ls-remote` 为准。

## 明确未做 / 非目标

- 未修改 `deploy/`、控制面配置，未部署、未重启任何服务。
- 未改变既有 colab lease 默认回收/轮转策略；`Manager.WarmPool` 仍为可选组件。
- 未把 warm pool 接入生产常驻调度循环、CLI 或持久化状态文件。
- 未合入/推送 `beta` 或 `main`。

## 新问题

无。
