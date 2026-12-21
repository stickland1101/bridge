# 长 TMPDIR 下 unix socket sun_path 根治（20261220）

- 分支：`fix/long-tmpdir-socket-20261220`
- 分支起点：`main` @ `426434b`（工作期间 `origin/main` 已前进到 `d7847e4`，未合并）
- Marker：`LONG-TMPDIR-SOCKET-DONE`
- 状态：已结算待合（分支已推，未合并）

## Gate0

- 执行宿主：当前租约宿主，`hostname` 为 12 位 hex（不单独作为沙箱证据）；`BRIDGE_CRED_LEASE` 存在。
- `/work/bridge` 是 git 工作树，`origin` 经 `insteadOf` 指向 `code.stickland.top` capability broker。
- `df -h /work /tmp`：overlay 108G，可用 107G（>= 20G）。
- 隔离工作区：`/work/bridge-longtmp-1948`（唯一后缀），测试使用会话专属 `$TMPDIR` 子目录，未在共享 checkout 上改动。

## PLAN 存量项去重

- `git ls-remote --heads origin 'refs/heads/fix/bridge-long-tmpdir*'`：空（远端已无该分支）。
- 树内报告 `reports/bridge-long-tmpdir-20261216.md` 与 `20261218.md` 记录该修复已并入 `main`（`020598ff`，后续补齐 stateowner/dash 测试）。
- 因此本 lane 不重做旧修复，只补回归与遗漏的 socket 测试夹具。

## 根因

`t.TempDir()` / 会话 `$TMPDIR` 可能远长于 `sockaddr_un.sun_path` 的 107 字节上限。测试把 unix socket 放在这些目录下时，`bind` 返回 `EINVAL`（`bind: invalid argument`），表现为与代码逻辑无关的假失败；短 `TMPDIR` 下同一套测试全绿。生产侧已有 `maxUnixSocketPathLen` 校验，问题集中在测试夹具。

## 修复机制

新增 `internal/testsock.Dir(t, prefix)`：

- 测试临时目录不超过 80 字节时原样使用，保持原有隔离；
- 过长时对目录做 SHA-256，取前 8 字节 hex，落到短基准目录（优先 `/tmp`）下的 `prefix-<16hex>`；
- `t.Cleanup` 删除哈希目录；
- 显式 `chmod 0700`（`t.TempDir` 后续子目录是 `0777&umask`，state owner 会拒绝非私有 socket 父目录）。

各包重复的 `shortSocketDir` 统一改为调用该 helper；并修复仍把 socket 放在 `t.TempDir()` 的夹具：`internal/dash` creds broker、`internal/dashcollect`、`internal/stateowner` canary route、`cmd/acp-remote` deploy-hold / repo-probe smoke。新增 `internal/testsock` 回归测试，固定“长 TMPDIR 下路径短、不同目录不碰撞、cleanup 删除”三个性质。

## 先红后绿

红：在 `main` @ `d7847e4` 的独立 clone 上，`TMPDIR` 长度 123 字节：

```text
--- FAIL: TestCredsBrokerModeDashWithoutMasterKey (0.10s)
    creds_broker_test.go:94: listen unix /tmp/lt-1948-.../admin.sock: bind: invalid argument
--- FAIL: TestOwnerDeployCanaryRoute (0.00s)
    owner_test.go:179: owner startup: state owner: listen: listen unix /tmp/lt-1948-.../owner.sock: bind: invalid argument
--- FAIL: TestCollectOnceSocketMissingSourcesStayNoData (6.01s)
    collect_test.go:412: owner exited before ready: ... bind: invalid argument
--- FAIL: TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow (0.24s)
    cred_deploy_hold_test.go:50: spawn was admitted before the broker returned: elapsed=171.607µs < downtime=240ms
--- FAIL: TestAwaitAdmissionFailsAfterCredBrokerOutageBudget (0.00s)
    cred_deploy_hold_test.go:69: expected no targets after the outage budget, got 1
FAIL
```

绿：本分支、同一 123 字节 `TMPDIR`、同一组测试：

```text
--- PASS: TestCredsBrokerModeDashWithoutMasterKey (0.13s)
--- PASS: TestObserverLongTMPDIR (0.12s)
--- PASS: TestOwnerLongTMPDIR (0.11s)
--- PASS: TestOwnerDeployCanaryRoute (0.10s)
--- PASS: TestCollectOnceSocketMissingSourcesStayNoData (0.10s)
--- PASS: TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow (0.24s)
--- PASS: TestAwaitAdmissionFailsAfterCredBrokerOutageBudget (0.18s)
--- PASS: TestDirHashesLongTMPDIRAndCleansUp (0.00s)
rc=0
```

## 全量

- 短 `TMPDIR=/tmp`：`env -u BRIDGE_SESSION_TMP TMPDIR=/tmp go test -count=1 ./...` → `rc=0`。
- 长 `TMPDIR`（123 字节）：`env -u BRIDGE_SESSION_TMP TMPDIR="$LONG" go test -p 2 -count=1 ./...` → `rc=0`。
- 默认并行度下满载时，既有的计时类测试偶发（`internal/executorlink`、`internal/server`、`cmd/acp-remote`），单独/降并行复跑通过，与本修复无关。

## 冒烟

- 模块：`internal/testsock` + `internal/dash` + `internal/stateowner` + `internal/dashcollect` + `cmd/acp-remote`。
- 命令：`env -u BRIDGE_SESSION_TMP TMPDIR="$LONG" go test -count=1 -v -run '<上述 8 个测试>' ./internal/testsock ./internal/dash ./internal/stateowner ./internal/dashcollect ./cmd/acp-remote`
- 结果原文：上述 8 个 `--- PASS`，各包 `ok`，`rc=0`（真实启动 state owner/creds broker unix socket 并完成请求）。
- 真实监听探活（长 TMPDIR 123 字节，哈希短目录）：

```text
long_tmpdir_len=123 socket_path_len=42 short_dir=/tmp/sockprobe-cd7f0b1ca9b17b33 got=b'pong'
rc=0
```

## 新问题

无。
