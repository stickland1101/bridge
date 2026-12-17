# Windows exe vet 复核（2026-12-17）

- 分支：`fix/windows-exe-vet-20261217`
- 基线：`main=4c29f4071923f937ac4be9c7ca7b4feb0636055c`（`git ls-remote` 核对）
- 隔离工作目录：`/tmp/lane-exe-20261217-12297/repo`
- Gate0：executor hostname `31a65de11ae2`（非 `hcss-ecs-47d5`）且 `/work` 存在；`/` 可用 107G（>=20G）。
- 通路：保留 `credential.helper`，使用已注入的 `insteadOf`（`https://github.com/` → cred broker），未读取 token。
- 边界：只推特性分支；未部署、未修改 `.cnb.yml`。

## 复现结论

任务给出的已知失败是 `cmd/bridge/relay_rebuild_deploy_test.go:208` 使用 Unix-only
`syscall.Credential` 缺 build constraint。该失败在本次基线**已不可复现**：

- 该文件第 1 行已为 `//go:build linux`；
- `syscall.Credential` 当前位于第 98 行（第 208 行已不是该调用）；
- 该约束由祖先提交 `909f05fa2bd8ccdb71b09da52ba6bdca70a1ef6e`
  （`Persist relay runtime defaults in control-plane rebuilds`）加入，且已是基线 `4c29f40` 的祖先。

按 `.cnb.yml` Windows 流水线原样顺序执行：

```sh
VERSION=4c29f40 ARCHES=amd64 bash scripts/build-windows.sh
( cd dist/windows && sha256sum -c SHA256SUMS )
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
```

结果三步全部 `exit 0`。修复前/修后均无 vet 诊断，因此本 lane 不额外改代码；
已通过 lane_notify 发送 `WINDOWS-EXE-VET-REPRO-NOT-ESTABLISHED`。

## 修前 vet 原文

冷模块缓存下第一次执行：

```sh
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go: downloading github.com/a2aproject/a2a-go/v2 v2.9.0
go: downloading google.golang.org/grpc v1.83.2
go: downloading github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
go: downloading gopkg.in/yaml.v3 v3.0.1
go: downloading modernc.org/sqlite v1.64.0
go: downloading golang.org/x/sys v0.49.0
go: downloading golang.org/x/net v0.60.0
go: downloading github.com/google/uuid v1.6.0
go: downloading google.golang.org/protobuf v1.36.11
go: downloading google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa
go: downloading golang.org/x/mod v0.42.0
go: downloading google.golang.org/genproto/googleapis/api v0.0.0-20260526163538-3dc84a4a5aaa
go: downloading golang.org/x/sync v0.24.0
go: downloading golang.org/x/text v0.42.0
go: downloading modernc.org/libc v1.80.1
go: downloading github.com/dustin/go-humanize v1.1.0
go: downloading github.com/mattn/go-isatty v0.0.24
go: downloading github.com/ncruces/go-strftime v1.1.0
go: downloading modernc.org/mathutil v1.7.1
go: downloading modernc.org/memory v1.12.1
go: downloading github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec
# 无任何 vet 诊断，exit 0
```

构建 Windows exe 后再次执行 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...`：
输出为空，`exit 0`。

## 修复与验证

无需新增代码修复：Linux-only 回归测试已用最小正确约束 `//go:build linux` 隔离，
Linux 下仍编译并运行；Windows 下由可移植静态/Go 校验用例覆盖。

Windows exe 构建证据（CNB 同目标 `./cmd/bridge`、`amd64`）：

```text
windows-dist: version=4c29f40 out=dist/windows arches=amd64
  build GOOS=windows GOARCH=amd64
dist/windows/bridge-windows-amd64.exe: PE32+ executable (console) x86-64, for MS Windows, 8 sections
bridge-windows-amd64.exe: OK
size_bytes=18536448 (18M)
sha256=ed099697ce5a4e70629b825c9e7c26c6c73f119ad04e0a3e47ad75be5b7f1a60
```

Linux 测试（`go test -count=1`，全部通过）：

```text
ok  github.com/stickland1101/bridge/cmd/bridge          31.274s
ok  github.com/stickland1101/bridge/internal/credtools  3.495s
ok  github.com/stickland1101/bridge/internal/fslock     0.043s
ok  github.com/stickland1101/bridge/internal/fsinfo     0.002s
ok  github.com/stickland1101/bridge/internal/procutil   0.024s
ok  github.com/stickland1101/bridge/internal/server     28.410s
ok  github.com/stickland1101/bridge/internal/sched      2.736s
ok  github.com/stickland1101/bridge/internal/stateowner 0.105s
ok  github.com/stickland1101/bridge/internal/dash       12.012s
ok  github.com/stickland1101/bridge/internal/client     3.247s
ok  github.com/stickland1101/bridge/cmd/acp-remote      80.175s
```

`go test ./cmd/bridge -run TestRelay -count=1 -v` 通过，包含 Linux 权限/凭据降权用例
（`TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable` 等）。Windows 包测试文件列表
不含 `relay_rebuild_deploy_test.go`，但仍含 `relay_rebuild_deploy_static_test.go`；
Linux 列表两者都含。

## 同族核查

全仓 `syscall.Credential` / Unix-only syscall 用法核查：

| 文件 | 约束/配对 |
| --- | --- |
| `cmd/bridge/relay_rebuild_deploy_test.go` | `//go:build linux`（`syscall.Credential`） |
| `internal/credtools/watchlock_unix.go` | `//go:build !windows` + `watchlock_windows.go` |
| `internal/fslock/fslock_unix.go` | `//go:build !windows` + `fslock_windows.go` |
| `internal/fsinfo/fsinfo_unix.go` | `//go:build !windows` + `fsinfo_windows.go` |
| `internal/procutil/procutil_unix.go`、`procutil_test.go` | `//go:build !windows` + `procutil_windows.go` |
| `internal/server/sysinfo_test.go`、`destroy_test.go`、`procactive_test.go`、`orphan_test.go` | `//go:build !windows` |
| `internal/stateowner/socket_unix.go`、`owner_test.go` | `//go:build unix` + `socket_nonunix.go` |
| `internal/client/push_stream_signal_test.go` | `//go:build !windows` |
| `cmd/acp-remote/verify_wake_retest_test.go` | `//go:build !windows` |
| `internal/server/harden_linux.go` / `harden_other.go` | `linux` / `!linux` |

其余使用 `syscall.Signal`/`SIGTERM` 等可移植常量的文件已通过 Windows
`go vet ./...` 与 `./cmd/bridge` Windows 交叉编译验证，无需额外约束。

## 新问题

- `docs/bridge-unified-db-design.md:195` 仍记录旧基线 Windows vet 非零
  （`relay_rebuild_deploy_test.go:208 undefined: syscall.Credential`），现已过时；
  属文档历史记录，本 lane 未改动。

WINDOWS-EXE-VET-DONE
