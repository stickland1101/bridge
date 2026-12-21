# Bridge beta 批20 合入结算报告（MERGE-BRIDGE-BETA20-1418-DONE）

- lane_id: `lane-mergebridge201418`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA20-1418-DONE`
- 初始基线 beta: `8a2bae7e864ce89d985d4f64b0ac82afe75a6523`（`ls-remote` 实测）
- 重取后合并基线 beta: `0696a3e0490936acc4defc8d51906c29ef3a8cae`（push 前复核发现并发
  merge19 已推进 beta，按规则重取并基于新头重新合入两支）
- 合并后 HEAD（报告提交前）: `01f13a3cf75734e9b1a5bc4507161711147e22c3`
- 隔离 worktree: `/work/bridge-lane-mergebridge201418`（唯一后缀）
- 会话临时目录: `/tmp/lane-mergebridge201418/`
- 约束: 只合入/推送 `beta`，不直推 `main`，不 force，不部署/重启/改生产配置

## Gate0

- hostname: `21b54c0cb586`（12 位 hex；未单独作为沙箱证明）
- 正面核验: `/work` 存在且可写；`/work/bridge` 存在且通过 touch/rm 探针证实可写；
  `origin` 为 capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 主机正面条件: hostname 非控制面 `hcss-ecs-47d5`
- 磁盘预检: `df -h /work` 可用约 105G（>=20G）
- 凭据: 走 capability broker，未匿名 clone 私仓，未读取/打印真实密钥值
- 抓取/核查方式: 分支核查使用 `ls-remote` + 本地对象；未使用 `--no-filter` /
  `--unshallow` / `--find-object`，未做批量 blob 比对

## 分支核查与合并

逐支 `ls-remote origin refs/heads/<branch>` 核头，均与任务指定短 sha 一致：

| # | 源分支 | 远端头 | beta 祖先判定（合并后） | 处置 |
|---|---|---|---|---|
| 1 | `fix/dash-sched-admission-ledger-20261216` | `1f6ab1852570d5cf73eb45c4f9e9d33dc44de427` | ANCESTOR_OK | 无冲突合入，merge commit `94a8905` |
| 2 | `fix/backtest-digest-cache-20261216` | `5a6ac5b6d37d8a4a5f3245fbefe09051c5ce5953` | ANCESTOR_OK | 无冲突合入，merge commit `01f13a3` |

- 首次基于 `8a2bae7` 合入两支均无冲突；push 前复核发现远端 beta 已前进到
  `0696a3e`（并发 merge19），遂将隔离分支 reset 到 `0696a3e` 并按原顺序重取/重合并，
  两支仍均无冲突、无强解。
- 冲突支: 无，两支全部合入。
- 命名对接核查: 当前 beta 中不存在 `internal/backtest` 包/`envsep` 骨架；本次合入
  新建 `internal/backtest` 包，`ActionInput`/`ActionCache`/`ActionRunResult` 等
  `Action*` 命名与现有 beta 代码无符号冲突。后续与 `envsep` 骨架对接时仍需统一
  `Action*` 命名口径（既有待对接事项，非本次合入新增冲突）。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`，工作树 `/work/bridge-lane-mergebridge201418`。

```text
go test -count=1 ./internal/sched ./internal/sysprobe ./internal/dash ./internal/backtest
ok  github.com/stickland1101/bridge/internal/sched     5.033s
ok  github.com/stickland1101/bridge/internal/sysprobe  0.049s
ok  github.com/stickland1101/bridge/internal/dash      9.504s
ok  github.com/stickland1101/bridge/internal/backtest  0.729s
TEST_RC=0

git diff --check
DIFF_CHECK_RC=0
```

- 重取到新 beta 并重新合并两支后执行上述四包回测，全部 PASS。
- 合并后复核：远端 beta 新头、两支 tip 祖先关系均通过（见 lane 结算消息）。

## 推送与合入后删源分支

- 向 `refs/heads/beta` 执行非 force 合并推送一次：
  `0696a3e..01f13a3  HEAD -> beta`，push 后 `ls-remote` 核实 beta 新头为
  `01f13a3cf75734e9b1a5bc4507161711147e22c3`，两支均为新头祖先；不推 `main`。
- 本结算报告作为追加提交 fast-forward 到 beta，不 force、不重写已推历史。
- 源分支删除：push 后对两支各尝试一次
  `git push origin --delete fix/dash-sched-admission-ledger-20261216
  fix/backtest-digest-cache-20261216`，远端返回
  `error: RPC failed; HTTP 403` / `The requested URL returned error: 403`；
  两支远端分支仍保留，结论为 `pending-delete-denied`，按规则不重试、不强删。

## 新问题

无。未发现本批合入引入的编译/测试/命名冲突或语义问题；已将源分支删除 403 记为
pending（不改用强删），并将 `Action*` 与后续 `envsep` 骨架命名对接列为既有跟进项。
