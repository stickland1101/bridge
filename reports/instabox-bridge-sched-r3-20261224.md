# InstaBox 调度入口 shadow 接线（r3）

- marker: `INSTABOX-SCHED-R3-DONE`
- 任务支: `feat/instabox-bridge-sched-r3-20261224`
- 代码 checkpoint: `3bcf82a6`（本报告随后续提交）
- 目标 beta: `4517e372`
- repo / workdir: `bridge` / `/work/bridge-instabox-sched-r3-20261224-312300`

## 0. 结论

DONE（最小切片）。InstaBox 作为调度候选只做 **登记 + usage 计量入 DB**，所有行
`applied=false`，不参与排序或派发。实验退出点固定为 **2026-12-25T18:00:00Z**：
到达前只返回 `PENDING`（非二值），到达/之后只返回 `KEEP` 或 `DROP`。

本路不断言 InstaBox 的真实 provider 能力；那是 UNKNOWN，见第 8 节。

## 1. Gate0 / 仓绑定

- `hostname` = `62588b9c1c8d`（12 位 hex，租约正常形态；不是 `hcss-ecs-47d5`）
- `/work` 存在，`cd /work/bridge` 成功
- origin fetch = `https://github.com/stickland1101/bridge.git`（`[tree:0]`）
- origin pushurl = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- `git ls-remote origin` rc=0：`beta=9c1b83070bfe9977311c0654a145d75308c700fa`，
  8417 支=`e6f3d864696c09484f885577ce44878897515d52`，r3 支起始不存在。
- `4517e372` 是 origin/beta 的历史祖先；本路按任务书以它为基线，但 origin/beta
  已前行到 `9c1b8307`。**没有推 beta/main**，只推任务支。

## 2. 8417 续跑收口

8417 原支头 `e6f3d864` 相对目标 beta 有 1 个独有提交
（`wip(instabox-sched-r2): checkpoint credential probe + routing shadow source`），
且该提交自身 build/vet/相关测试为绿。按“有独有提交则续跑收口”：

- 在 `4517e372` 上建 r3 支，merge `e6f3d864`（merge commit `46809c5d`，无冲突）
- r2 的 12 文件改动（execmodel InstaBox source、sched dynamic source、credbroker
  read-only probe、dash 展示面等）保留在历史中
- 8417 旧工作树里还有未推的 staged WIP；本路以**远端支头**为准，没有把未推
  WIP 混进 r3

## 3. 本路新增

| 面 | 文件 | 行为 |
|---|---|---|
| 退出规则 | `internal/sched/ibxshadow.go` | 固定 `IBXExitAt()`；`EvaluateIBXShadow` 在退出点前 `PENDING`，之后必为 `KEEP`/`DROP`；`Applied` 恒 false；`IBXShadowFromCandidate` 纯函数，不改候选 |
| DB | `internal/bridgedb/ibx_shadow.go`、`migration_20261223170324_ibx_sched_shadow.go` | `ibx_shadow_candidates` / `ibx_shadow_usage`；两表 `CHECK (applied = 0)`；结论只能写 `state='open' AND now >= exit_at_ms` |
| CLI | `cmd/bridge/sched_ibx_shadow.go` | `bridge sched ibx-shadow register\|record\|status\|exit`；`-json`；`-now` 仅用于验证退出边界 |
| 自动接线 | `cmd/bridge/schedwire.go` | `BRIDGE_IBX_SHADOW=1` 时在 `buildSchedCandidates` 末尾登记并计量 InstaBox 候选；失败 fail-open，默认 OFF 时零行为变化 |
| 验收 | `scripts/acceptance-instabox-sched-r3.sh` | 真 bridge 二进制 + 真 SQLite，断言 PENDING→KEEP/DROP、applied=false、表级 CHECK |

没有付费/绑卡代码；凭据只出现 `cred://cloud/instabox` 引用，不读取或回显 key。

## 4. Fail-first

先写 `internal/sched/ibxshadow_test.go`，在未实现时运行：

```
$ go test ./internal/sched -run 'IBXShadow' -count=1
# github.com/stickland1101/bridge/internal/sched [github.com/stickland1101/bridge/internal/sched.test]
internal/sched/ibxshadow_test.go:9:19: undefined: IBXCandidate
internal/sched/ibxshadow_test.go:10:9: undefined: NewIBXCandidate
internal/sched/ibxshadow_test.go:15:15: undefined: IBXUsage
...
FAIL	github.com/stickland1101/bridge/internal/sched [build failed]
rc=1
```

实现后同一组测试：

```
=== RUN   TestIBXShadowExitIsBinaryAtDeadline
--- PASS: TestIBXShadowExitIsBinaryAtDeadline (0.00s)
=== RUN   TestIBXShadowRejectsRawCredential
--- PASS: TestIBXShadowRejectsRawCredential (0.00s)
=== RUN   TestIBXShadowObservationDoesNotMutateCandidate
--- PASS: TestIBXShadowObservationDoesNotMutateCandidate (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.006s
```

## 5. 真冒烟（修改模块 + 确切命令 + rc/原文）

模块：`internal/sched` + `internal/bridgedb` + `cmd/bridge`（CLI）。不是仅 unit/build：
脚本先 `go build ./cmd/bridge`，再真启动二进制写/读真 SQLite。

```
$ ./scripts/acceptance-instabox-sched-r3.sh
CHECK build
CHECK register two candidates (one will have usage, one will not)
registered: instabox/ibx-keep exit_at=2026-12-25T18:00:00Z applied=false cred_ref=cred://cloud/instabox
registered: instabox/ibx-drop exit_at=2026-12-25T18:00:00Z applied=false cred_ref=cred://cloud/instabox
recorded: instabox/ibx-keep at=2026-12-23T17:07:59Z sessions=2 applied=false
CHECK before exit: PENDING, binary=false, applied=false
CHECK at exit: exactly KEEP (usage) / DROP (no usage), applied=false
CHECK json decisions: PASS
CHECK applied=false table invariant: PASS
RESULT rc=0 PASS (InstaBox shadow: registered + metered + applied=false + binary exit)
rc=0
```

边界断言原文：`-now 2026-12-25T17:59:59Z` → 两条决策均
`binary=false conclusion=PENDING applied=false`；`-now 2026-12-25T18:00:00Z` →
`instabox/ibx-keep` = `KEEP`（有 sessions>0 计量），`instabox/ibx-drop` = `DROP`
（无 usage 证据），均 `binary=true applied=false`。

## 6. 整树 build/vet + 相关测试

```
$ go build ./...
build_rc=0        (15.4s)

$ go vet ./...
vet_rc=0          (12.2s)

$ go test ./internal/sched ./internal/bridgedb ./cmd/bridge ./internal/execmodel -count=1
ok  	github.com/stickland1101/bridge/internal/sched	5.730s
ok  	github.com/stickland1101/bridge/internal/bridgedb	13.678s
ok  	github.com/stickland1101/bridge/cmd/bridge	65.635s
ok  	github.com/stickland1101/bridge/internal/execmodel	0.004s

$ go test ./internal/credbroker ./internal/credevents ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	79.088s
ok  	github.com/stickland1101/bridge/internal/credevents	3.308s
ok  	github.com/stickland1101/bridge/internal/dash	27.910s
```

## 7. 登记面清单

- **registry/env 登记**：有。
  - `docs/lifecycle-registry.md` 新增 shadow 行 `instabox-sched-entry-shadow-r3`，
    Expires=`2026-12-25（18:00Z 硬退出）`，Exit 规则写明 KEEP/DROP。
  - 新增 env 行：`BRIDGE_IBX_SHADOW`（默认 OFF）、`BRIDGE_IBX_SHADOW_DB`
    （默认 `bridgedb.DefaultPath()`）。
  - `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md`
    → `GREEN registry=docs/lifecycle-registry.md rows=120 ...` rc=0。
- **双写面**：无。只写新表 `ibx_shadow_candidates` / `ibx_shadow_usage`，
  没有对既有调度表或派发面双写；`buildSchedCandidates` 的候选切片不被修改
  （测试 `TestIBXShadowObservationDoesNotMutateCandidate` / `TestObserveIBXShadowWritesOnlyShadowRows`）。
- **与在飞/已结算未合支文件重叠**：直接相关的在飞支
  `fix/instabox-executor-shadow-20261223`（`62013b6c`）和
  `fix/instabox-canary-next-0948-20261223`（`f12152db`）与本节改动文件交集为空；
  8417 r2（`e6f3d864`）已 merge 进本支。其余未合支未逐一穷举（本切片不触碰它们的模块）。
- **schema/表登记**：有。migration id `20261223170324_ibx_sched_shadow`
  （compat version 22），登记在 `internal/bridgedb/schema_verify.go`：
  - tables: `ibx_shadow_candidates`、`ibx_shadow_usage`
  - indexes: `idx_ibx_shadow_candidates_state`、`idx_ibx_shadow_usage_candidate`
  - `bridge-schema manifest --json` 原文含：
    `20261223170324_ibx_sched_shadow version 22 tables ['ibx_shadow_candidates', 'ibx_shadow_usage'] indexes [...]`
- **deploy 面**：无 compose/systemd 改动；默认 OFF，未部署、未 canary。

## 8. 新问题

无。

边界说明（不是新问题）：真实 InstaBox provider 的可用性仍为 **UNKNOWN**；本路没有
账号、网络或上游端点，也没有声称 provider 已可用。本路只交付调度入口的 shadow
账本与二值退出机制。

## 9. 退出判定

- 退出点：`2026-12-25T18:00:00Z`（`IBXExitAt()`，DB 每行 `exit_at_ms`）。
- `now < exit`：`conclusion=PENDING`、`binary=false`，不写结论。
- `now >= exit`：`binary=true`，只可能是：
  - `KEEP`：至少一条计量样本 `sessions > 0`
  - `DROP`：无 usage 样本，或所有样本 `sessions == 0`
- `applied` 在 Go 结构、CLI JSON 和两张表的 `CHECK (applied = 0)` 三处都恒 false。
- `-now` 只用于验证退出边界；默认用真实时钟。

## 10. 残余风险

- `BRIDGE_IBX_SHADOW` 默认 OFF；打开后每个调度候选构建会同步打开 DB，失败
  fail-open。没有在真实生产流量里长跑验证。
- 真实 `bridge sched why` 带 InstaBox 后端的端到端路径未跑（没有真实端点）；
  接线函数本身用真 DB 直接测试，CLI 用真二进制冒烟。
- r2 旧工作树的 staged WIP 未纳入；如需保留应由 r2 owner 自行推支。

`INSTABOX-SCHED-R3-DONE`
