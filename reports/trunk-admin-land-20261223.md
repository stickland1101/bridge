# Trunk admin land 接线结算

- Lane: `feat/trunk-admin-land-20261223`
- Branch: `feat/trunk-admin-land-20261223`（仅推 feat 支；未直推 main/beta）
- Marker: `TRUNK-ADMIN-LAND-DONE`
- Date: 2026-12-22 UTC
- 状态: 已结算待合（merge 后才算完成）

## 结论

在隔离 clone `/work/bridge-trunk-1797961974-24243` 完成 trunk admin land 接线：

- `internal/credbroker/land.go`: 新增 admin-only `POST /v1/land`，接收 `train_id`（可选 `expected_main_head`），
  只挂在 `AdminHandler()` unix socket 管理面；data plane 无路由（404），lane capability token 即使打到
  admin 入口也返回 403 `scope-exceeded`，lane 直推 `main` 仍被 relay 拒绝。
- broker 自验：只读读取 `trains` + `gate_runs`（`mode=ro`，不改 DB），校验 train `GREEN`、最新 gate verdict
  `GREEN`、candidate parent/head/tree 与 gate 记录一致、whitelist、live main CAS、candidate tree 等于已测 tree；
  拒绝未验证 tree / tree mismatch / main advanced / 非 GREEN / 非白名单 repo。
- 默认关闭：`TRUNK_LAND_ENABLED` 未开直接 403 `land-disabled`；开后未给 `TRUNK_LAND_REAL` 只记录
  shadow `would-land`，绝不 push、不删支；两个开关都开才走 real fast-forward push。
- real FF push 只推精确 candidate commit 到 `refs/heads/main`，使用 `--force-with-lease=refs/heads/main:<old>`，
  推后回读验证 main；成功后按 recorded branch head + CAS 删除 `fix/*`/`feat/*` 源支，`main`/`beta` 等
  protected ref 与非源支绝不删，分支已前进时拒绝删除（保留新提交）。
- `internal/trunk/gate.go` + `cmd/bridge/trunk.go`: RED train 走真实二分隔离，新增 `ApplyBisectResult`
  只把被隔离 change 标 `GATE_RED`、其余健康 change 回 `QUEUED`，CLI 输出
  `TRUNK_BISECT/TRUNK_KICKED/TRUNK_KICKED_BRANCH/TRUNK_REQUEUED`（并保留既有 shadow land 输出）。
- existing `delete-merged` 端点保持原样未削弱。

## Gate0 正面核落点

| 检查 | 实测 | 结论 |
| --- | --- | --- |
| 宿主/租约 | 当前宿主 `f385fa121ef3`；凭据经 env lease 注入（未打印凭据） | PASS |
| `/work` checkout | `/work/bridge` 是 git repo（HEAD `3bd5903`） | PASS |
| remote/rewrite | origin 走 `code.stickland.top` broker；`insteadOf` 将 github/cnb 重写到 broker | PASS |
| 隔离 | `/work/bridge-trunk-1797961974-24243` 独立 clone；tmp `/tmp/trunk-admin-land-1797961974-24243` | PASS |
| df | overlay 108G，106G avail（2%） | >=20G PASS |

没有匿名直连 `github.com` 私有仓；没有在日志/报告写入任何凭据或明文 token。

## 先失败夹具

先写 `internal/credbroker/land_test.go` 与 trunk 状态夹具，实现前真实构建失败（节选）：

```
# github.com/stickland1101/bridge/internal/credbroker
internal/credbroker/land_test.go:30:11: e.server.Land undefined (type *Server has no field or method Land)
internal/credbroker/land_test.go:62:23: undefined: landPath
internal/credbroker/land_test.go:107:3: unknown field CandidateParentSHA in struct literal of type TrainRecord
internal/credbroker/land_test.go:115:11: undefined: EnvTrunkLandEnabled
...
FAIL github.com/stickland1101/bridge/internal/credbroker [build failed]
rc=1
```

实现后夹具覆盖：默认关、shadow 零 push/零删支、real FF main + 删源支、仅 red change 被踢并回队列、
unverified tree / tree-mismatch / non-green / 非白名单 / expected-main-advanced / live-main-advanced /
ff-invalid orphan / 分支前进不删支 / protected ref 不删支 / lane token 403 / data plane 404 /
只读 DB 读取 / audit 不泄密。

## 构建与测试

全部在隔离 clone 执行：

```
$ GOMAXPROCS=4 go build ./...
BUILD_RC=0

$ GOMAXPROCS=4 go vet ./...
VET_RC=0

$ GOMAXPROCS=4 go test ./internal/credbroker ./internal/trunk ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  117.938s
ok  github.com/stickland1101/bridge/internal/trunk       3.715s
ok  github.com/stickland1101/bridge/internal/bridgedb    37.204s
TEST_RC=0

$ GOMAXPROCS=4 go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  172.717s
TEST_RC=0
```

## 冒烟

模块：`cmd/bridge`（真实 `bridge` 二进制 + 真实 git candidate 构建 + 真实 SQLite `gate_runs`/`branch_refs` + 真实 gate 脚本）
与 `internal/credbroker`（真实 git binary / HTTP admin socket / bare upstream push+delete）。

确切命令（fixture repo 含 main + 三个分支 `chg-a`/`chg-b`/`chg-c`，`chg-b` 写入让 gate RED 的 `bad.txt`）：

```
# RED：真实二分隔离并踢 chg-b
$ bridge trunk gate -repo "$REPO" -main-ref main \
    -change a=chg-a -change b=chg-b -change c=chg-c -db "$DB1"
rc=1
TRUNK_GATE=RED
TRUNK_RUNNER=merge-gate
TRUNK_RUN_ID=gate-45bf0600a6b6121a271f2a39
TRUNK_TREE=313cd04f7cd6991a66eda82330cd713a6a81ef38
TRUNK_PARENT=419fa4ee6ba9c6d4d2d503da3dbd9e1b82f7bff2
TRUNK_HEAD=e0ec28f35a6f1e9ed6e45d2adf0f47503fbdfda5
TRUNK_BISECT=kicked
TRUNK_KICKED=b
TRUNK_KICKED_CHANGE=b
TRUNK_KICKED_BRANCH=chg-b
TRUNK_REQUEUED=a,c

# GREEN + shadow（TRUNK_LAND_ENABLED=1，未开 REAL）：零 push
$ TRUNK_LAND_ENABLED=1 bridge trunk gate -repo "$REPO" -main-ref main \
    -change a=chg-a -change c=chg-c -db "$DB2"
rc=0
TRUNK_GATE=GREEN
TRUNK_RUNNER=merge-gate
TRUNK_RUN_ID=gate-2d817970965cee3d9bffa5d2
TRUNK_TREE=f24732717683d8ff554e44c17b5807d0b2a33b0b
TRUNK_PARENT=419fa4ee6ba9c6d4d2d503da3dbd9e1b82f7bff2
TRUNK_HEAD=b93f64c4845c3696525d5e9a07fa7a93da18dcab
TRUNK_DECISION=would-land
TRUNK_DECISION_MODE=shadow
TRUNK_DECISION_CODE=
TRUNK_PUSHED=false
```

broker admin land 真路径冒烟（真实 git HTTP + admin handler + bare upstream，含 real FF main、删源支、lane 无 main 写）：

```
$ GOMAXPROCS=4 go test ./internal/credbroker -run TestLand -count=1 -v
--- PASS: TestLandAdminOnlyLaneHasNoMainWrite (2.08s)
--- PASS: TestLandDefaultOffShadowWouldLandAndRealFastForward (4.42s)
--- PASS: TestLandRejectsUnverifiedTreeMismatchAndMainAdvanced (2.99s)
--- PASS: TestLandDefaultLookupReadsGateRunAndMetadataReadOnly (0.13s)
--- PASS: TestLandAuditNoSecretLeak (1.28s)
ok  github.com/stickland1101/bridge/internal/credbroker  11.011s
rc=0
```

（后续补丁后同一 `TestLand` 集合复跑 `ok ... 20.666s rc=0`，见本次 HEAD 自核。）

## 新问题

无。

## 自核与结算

- 仅推送 `feat/trunk-admin-land-20261223`；未推 main/beta、未删任何远端分支。
- `git ls-remote origin refs/heads/feat/trunk-admin-land-20261223` 在推送后自核头一致（最终头见交付回执）。
- 本结算为已结算待合（settled pending merge）。
