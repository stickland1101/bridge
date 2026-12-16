# Lane hibernate/wake v3（v2 语义重放到最新 beta）

LANE-HIBERNATE-WAKE-V3-1818-DONE

- Lane：`lane-hibernate1818`
- 分支：`fix/lane-hibernate-wake-v3-20261216`
- 源提交：`c34df563591d6faf6f678277a88d9227347d8fa5`（`fix/lane-hibernate-wake-v2-20261216`，
  merge 批33 因 `internal/lanequeue/store.go` 冲突被跳过）
- Base：`origin/beta` @ `19771539d91ed0f0230130392190224c29e10d71`
  （派单记录 beta@`651ddf4`；fetch 核实 `651ddf4` 已是 `origin/beta` 祖先，beta 已前进。
  按任务“基于最新 beta”，以 fetch 到的 `origin/beta` 为基）
- Merge commit：`01f897a`（本报告为其上的 docs commit）

## Gate0

- `hostname`（executor）：`e16d48fb777f`（12 位 hex，非控制机 `hcss-ecs-47d5`；
  按规则不单独作为沙箱证明）
- `/work` 存在；`/work/bridge` 只有 `.pi`，**无 `.git`**，故走凭据克隆路径：
  `bridge cred doctor -json` 通过（7/7 env、helper+lease、gitconfig helper、broker healthz 200），
  未读取任何真实密钥。
- 通过 `cred-git-helper`（capability broker）以单分支显式 refspec + `--filter=tree:0`
  把 bridge 拉到隔离目录 `/tmp/lane-hibernate1818/bridge`，未匿名 clone 私仓。
- `df`：可用约 107G（> 20G 拒绝线）。
- 结论：通过，执行写入。

## 隔离

- 会话专属目录：`/tmp/lane-hibernate1818/`
- 工作树：`/tmp/lane-hibernate1818/worktree-lane-hibernate1818`（唯一后缀 `lane-hibernate1818`）
- 只推送本 fix 分支，未直推 `main`/`beta`。

## 冲突解决（merge c34df56 → beta@1977153）

`internal/lanequeue/store.go` 2 处冲突，均保留两边语义：

| # | 位置 | beta（HEAD） | c34df56（v2） | 解法 |
| --- | --- | --- | --- | --- |
| 1 | `store.go` 错误变量 | `ErrStaleEpoch`（attempt epoch fencing） | `ErrStaleWake` / `ErrNotHibernatable` | 三个错误变量全部保留 |
| 2 | `store.go` `RequeueFenced` 之后 | `Complete` 委托 `CompleteFenced`（epoch fencing） | `OccupiedSlots` / `Hibernate` / `Wake` | 保留 v2 三个方法（attempt fence 语义不变），随后接 beta 的 `Complete`→`CompleteFenced` |

自动合并部分核对：`Stats` 同时保留 beta 的 env-tier `Depth` 分层与 v2 的
`Hibernated`/`OccupiedSlots`；`ReadView` 的 `ORDER BY` 含 hibernated 且仍使用
`ticketColumns(hasEpoch)`；dispatcher 的 beta pause 逐轮复查与 v2 `Engine.Hibernate`
共存；`unified.go` 同时保留 beta 的 `Epoch` 映射与 v2 的 hibernated 统计。
`git diff --stat origin/beta..HEAD` 与 v2 原始改动一致（7 文件，+598/-3），无 beta 回退。

## 验收回测

在 `/tmp/lane-hibernate1818/worktree-lane-hibernate1818`：

```sh
gofmt -l internal/lanequeue            # 空
go vet ./internal/lanequeue/...        # 0
go build ./...                        # exit 0
go test ./internal/lanequeue/... -count=1
# ok  github.com/stickland1101/bridge/internal/lanequeue  1.534s
go test ./internal/bridgedb/... ./internal/dash/... ./cmd/bridge/... -count=1
# ok  bridgedb 2.208s / dash 9.788s / cmd/bridge 30.430s
```

含 v2 的 hibernate/wake 回归与 beta 的 epoch fencing、pause/rollback、depends 迁移测试，全部通过。

## 新问题

无。（v2 报告 `reports/lane-hibernate-wake-v2-20261216.md` 记录的既有问题不在本次 scope，
未发现新的阻塞或回归。）

## 约束遵守

- 未匿名 clone、未读密钥、未部署、未改部署/配置/控制面。
- 未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。
- 无新增 schema 迁移或外部依赖。
