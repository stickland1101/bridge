# UNICOM-CODEG-AUTO 结算（2026-12-20）

分支：`fix/unicom-codeg-auto-20261220`
状态：已结算待合（未合并；不写 done）。

## 变更

- `internal/router`：`adapterFits` 增加执行端形状判断。目标 health 报
  Windows（或 allowed_roots 本身是 `C:\...`）时，先用 acp-remote 同一套
  `pathmap.WindowsRoot/MapTarget` 把 `/work/...` adapter 映射成 Windows
  路径，再按大小写不敏感、任一分隔符的组件前缀与 allowed_roots 比较。
  Linux 目标保持原有 `filepath` + 软链解析逻辑不变。
- 新增 `Router.AdapterFitsFor(b, h, path)`；`AdapterFits`/`CwdFits`
  保留旧签名，内部走零值 health（Windows 形状仍可由 roots 推断）。
- 回归测试：`internal/router/windows_adapter_test.go`、
  `cmd/acp-remote/windows_auto_select_test.go`。

## 先失败测试

失败场景：resident Windows backend（health `os=windows`，
`child_home=C:\work\.home`，`allowed_roots=["C:\\work"]`）收到控制面的
`/work/pi-acp-pkg.cjs`。

```
=== RUN   TestWindowsBackendAdapterPathFits
    windows_adapter_test.go:34: Windows backend with C:\work root should accept /work adapter, got []
--- FAIL: TestWindowsBackendAdapterPathFits (0.01s)
FAIL
```

修复后同一条测试 `PASS`（rc=0）。

## 测试与冒烟

| 模块 | 确切命令 | 结果 |
| --- | --- | --- |
| router/preflight/pathmap | `go test ./internal/router ./internal/preflight ./internal/pathmap -count=1` | rc=0；三包 `ok` |
| acp-remote 合成后端冒烟 | `go test ./cmd/acp-remote -run '^TestWindowsAutoTargetKeepsWindowsPaths$' -count=1 -v` | rc=0；`DISPATCH-DECISION ... backend=unicom tier=resident`；cwd 为 `C:\work\lanes\windows-auto-smoke\tmp`；adapter 为 `node.exe C:\work\pi-acp-pkg.cjs` |
| bridge | `go test ./cmd/bridge -count=1` | rc=0（`ok ... 229.472s`） |
| acp-remote 全包 | `go test ./cmd/acp-remote -count=1` | rc=1；两个既有失败，见下 |

exe 构建（Windows amd64，源码 `1812581`）：

```
GOPROXY=off CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
  go build -trimpath -ldflags '-s -w -X main.Version=1812581' \
  -o dist/bridge-windows-amd64.exe ./cmd/bridge
# rc=0, 10m17s
sha256  9f33f7fdb78f1623a00331989a4a5b3c5933f340ad8889b337759f13b7e6aa71
  bridge-windows-amd64.exe
```

该 exe 未提交（二进制不进 git）；用上面的命令在干净 checkout 重建并核对
sha256。Linux `acp-remote` 的独立构建被会话迁移中断，没有 rc；其代码由
`go test ./cmd/acp-remote` 编译覆盖。

## 真机 canary

操作清单见 `docs/unicom-codeg-auto-canary-20261220.md`（旁路 VDI、显式
DownloadUrl+sha256、先恢复 backends 条目且不动 routing）。本 lane 未连接云桌面。

## 新问题

1. `TestColdStartDeadAdapterRecycledFast` 在本机稳定失败：期望
   `coldstart_timeout`，实际 checkout 阶段 `context canceled` 后
   `all_backends_unavailable`。在 main `b2ae06c` 上同样 rc=1，与本分支无关。
2. `TestEnvPairsForSessionTmpFallback` 在 harness 预设
   `TMPDIR=/tmp/.pi/agent/sessions/tmp`、`BRIDGE_SESSION_TMP=...` 时失败；
   `TMPDIR=/tmp BRIDGE_SESSION_TMP= go test ...` 通过。属测试环境依赖。
