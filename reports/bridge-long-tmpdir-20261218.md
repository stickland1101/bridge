# 长 TMPDIR 下 unix socket sun_path 修复验收（20261218）

- 分支：`fix/bridge-long-tmpdir-20261218`
- 基线：`main` @ `4c29f40`（工作期间仅推 fix 分支，不直推 `main`/`beta`）
- Marker：`BRIDGE-LONG-TMPDIR-DONE`

## Gate0

- 主机 `6a682423e62f`，非控制面 `hcss-ecs-47d5`；12 位 hex 主机名未单独用于沙箱判定。
- 正面核验：`/work` 存在且可写；`df -h /tmp /work` 可用 `106G`（>= 20G）。
- 无 `/work/bridge` git checkout；按 gitconfig broker `insteadOf` 规则（renamed `https://github.com/` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`）clone `stickland1101/bridge` 到唯一隔离目录，工作区在会话专属 `/tmp/lane-c40bab24-longtmp2-WjdIx1`。
- 会话迁移说明：上一 turn 因网关错误迁移到新主机，旧 `/tmp/lane-c40bab24-longtmp-*` 未保留（磁盘核对确认不存在）；本轮从干净 clone 重做未提交工作，未假设旧工作仍在。

## 现行 main 修复状态

- 前任修复 `020598ff`（`fix: keep unix socket paths within sun_path limit under long TMPDIR`）已在 `origin/main` 祖先中（`git merge-base --is-ancestor 020598f origin/main` 为真）：credbroker 已有 `maxUnixSocketPathLen=107` 校验与测试短 socket 目录。
- 但 `main` 后续新增的 `internal/stateowner`（`owner_test.go`）与 `internal/dash/passive_acceptance_test.go` 将 unix socket 放在 `t.TempDir()` / `os.MkdirTemp("", ...)` 下，仍受 `$TMPDIR` 长度影响；构造 >108 字节 `TMPDIR` 时 socket 路径超过 `sockaddr_un.sun_path` 107 字节上限，报 `bind: invalid argument`。

## 修复机制（单机制）

测试用 socket 根目录缩短/回退到短目录 `/tmp`（与既有 `shortSocketDir` 机制一致），不再让 socket 路径继承可能过长的 `$TMPDIR`：

- `internal/stateowner` 新增 `testOwnerSocketDir`，`TestOwner` 与新增 `TestOwnerLongTMPDIR` 使用；`/tmp` 不可用时回退 `t.TempDir()`。
- `internal/dash` 新增 `testSocketDir`，两个 passive observer 测试与新增 `TestObserverLongTMPDIR` 使用；`/tmp` 不可用时回退 `os.MkdirTemp("", ...)`。

## FAIL_TO_PASS（现行 main 先失败）

回归测试显式构造 120 字节字符段、总长 >108 字节的 `TMPDIR` 后创建 state owner socket。

修复前失败输出摘要：

```text
=== RUN   TestOwnerLongTMPDIR
long_tmpdir_test.go:44: owner startup: state owner: listen: listen unix /tmp/owner-longtmp-.../tttt.../TestOwnerLongTMPDIR.../owner.sock: bind: invalid argument
--- FAIL: TestOwnerLongTMPDIR (0.00s)
FAIL	github.com/stickland1101/bridge/internal/stateowner	0.013s

=== RUN   TestObserverLongTMPDIR
passive_acceptance_test.go:111: state owner: state owner: listen: listen unix /tmp/TestObserverLongTMPDIR.../tttt.../bridge-observe-.../state.sock: bind: invalid argument
long_tmpdir_test.go:41: state owner did not start
--- FAIL: TestObserverLongTMPDIR (5.01s)
FAIL	github.com/stickland1101/bridge/internal/dash	5.022s
```

## PASS_TO_PASS（修复后）

长 `TMPDIR`（111+ 字节）下运行相关包全量测试：

```text
$ go test -count=1 ./internal/stateowner ./internal/dash
ok  	github.com/stickland1101/bridge/internal/stateowner	0.511s
ok  	github.com/stickland1101/bridge/internal/dash	23.350s
```

另在常规 `TMPDIR=/tmp` 下单独确认两个新增回归测试与既有 TestOwner / passive acceptance 用例均 PASS（`pass-stateowner.log`、`pass-dash.log`）。

## 新问题

无。
