# acp-remote workspace push：跳过不可读/非常规/systemd-private 条目

日期：2026-12-03
分支：`fix/sync-skip-unreadable-20261203`（仅分支，未合 main、未部署）
检查点：`c13fcfa`（空提交，先推送自证远端绑定）
红测试：`45ad704`（`test(archive): reproduce ... (red)`）
绿实现：本报告所在提交

## 1. 事故与根因

2026-12-03 预同步 walk `/tmp` 时遇到 `systemd-private-*`（0700 root）等不可读条目。
`internal/archive` 的 tar walk 对 `os.Open` 的 EACCES 返回
`UnreadableFileError`，`filepath.Walk` 把它当 callback error 向上返回，
`archive.TarGz` 失败 → `client.PushDirStream` 失败 → `maybePushWorkspace`
逐后端重试；codeg 的 60s Initialize 截止被耗尽，所有派发变成空壳。
`/tmp` 膨胀到 2.2G 又放大了单次 push 的超时风险。

本次修复把 push 从“遇到一个不可读条目就整包失败”改为“逐条跳过 + 计数日志”，
并统一 tar / workspace manifest / 大小估算三处排除口径。

## 2. 修改内容

### `internal/archive/tar.go`

- `filepath.Walk` 的 `err != nil` 分支：记录 `unreadable` 后返回 `nil`，继续 walk，
  不再 abort 整个 tar。
- `os.Open` 失败（EACCES/EPERM/EIO 等）：记录 `unreadable` 后跳过该文件，
  不再返回 `UnreadableFileError`。
- 新增 `SkipNamePatterns = []string{"systemd-private-*"}` 与 `SkipPattern` /
  `ShouldSkipName`；命中的目录直接 `filepath.SkipDir`。
- 非普通文件（socket / fifo / device）与软链计入 `nonregular` 并跳过。
- 新增 `SkipStats{Unreadable, NonRegular, Pattern}`、`Options.SkipStats` /
  `Options.Logf`，支持调用方计数和逐条日志。
- `Options.openFile` 仅用于测试注入确定性的 EACCES（root 下也能回归）。

### `internal/archive/workspace_manifest.go`

- manifest 与 tar 使用同一套跳过口径：不可读、非常规、`systemd-private-*`。
- 清单不再因单个不可读文件 abort；`SkipStats/Logf` 同样生效。
- 保留 `UnreadableFileError` / `IsUnreadableFile` 供旧的严格失败调用方使用，
  但 push 路径不再使用它。

### `internal/client/client.go`

- `PushDir` / `PushDirStream` 传入 `SkipStats` 与 `Logf: log.Printf`。
- 每次 push 输出汇总：`push: <dir> skipped unreadable=... nonregular=... pattern=... total=...`。

### `cmd/acp-remote/main.go`

- `buildLocalWorkspaceManifest` 传入 `SkipStats/Logf`，输出
  `[acp-remote] WORKSPACE-SYNC-SKIP local=... skipped=...`。
- `localDirSize` 对 walk EACCES 不再返回错误；非常规文件跳过并计入
  `walk-skipped`，避免在 tar 之前先 abort。
- `syncSkipDir` 纳入 `archive.SkipPattern`，大小估算与 tar/manifest 一致。

## 3. 回归测试

### 红（修复前，同一测试）

```text
$ go test ./internal/archive -run 'TestPushSkips|TestManifestSkips' -count=1
--- FAIL: TestPushSkipsUnreadableNonRegularAndSystemdPrivate (0.01s)
    sync_skip_test.go:88: 不可读/非常规/模式目录不应 abort 整个 push: archive: 工作区文件不可读: .../locked.bin: open .../locked.bin: permission denied
--- FAIL: TestManifestSkipsUnreadableNonRegularAndSystemdPrivate (0.00s)
    sync_skip_test.go:122: 不可读/非常规/模式目录不应 abort 清单构建: archive: 工作区文件不可读: .../locked.bin: open .../locked.bin: permission denied
FAIL
```

### 绿（修复后）

```text
$ go test ./internal/archive -run 'TestPushSkips|TestManifestSkips' -count=1
ok  	github.com/stickland1101/bridge/internal/archive	0.010s

$ go test ./internal/client -run 'TestPushDirStreamSkips' -count=1 -v
=== RUN   TestPushDirStreamSkipsUnreadableNonRegularAndSystemdPrivate
... archive: skip .../agent.sock (nonregular)
... archive: skip .../systemd-private-1234-systemd-logind.service-abc (pattern)
... push: ... skipped unreadable=0 nonregular=1 pattern=1 total=2
--- PASS: TestPushDirStreamSkipsUnreadableNonRegularAndSystemdPrivate (0.02s)
ok  	github.com/stickland1101/bridge/internal/client	0.033s
```

测试树同时包含：不可读文件（`mode 0000`，root 下通过测试注入口注入 EACCES）、
unix socket、`systemd-private-*` 目录、正常文件。断言：

- `TarGz` / `BuildWorkspaceManifest` / `PushDirStream` 均成功；
- tar 与 manifest 均不含 `locked.bin`、`agent.sock`、`systemd-private-*` 及其内容；
- 正常文件 `keep.txt` / `sub/keep2.txt` 完整到达；
- `SkipStats` 的 `Unreadable` / `NonRegular` / `Pattern` 三项均非零。

### 全量

```text
$ go test ./... -count=1
ok  ... 47 个包
FULL_EXIT=0
```

（另有 `go vet ./internal/archive ./internal/client ./cmd/acp-remote` 通过。）

## 4. 边界与部署

- 仅跳过“单个条目”，tar writer / gzip / 网络等整体性错误仍然返回失败。
- `MaxFileSize`、`.gitignore`、既有 `SkipDirs`、根目录安全检查语义不变。
- `unsafeWorkspaceRoot` 仍会拒绝把 `/tmp`、`/`、家目录根当成工作区；
  本次修复即使误传这类目录也不会再被单个 0700 条目打断。
- 分支-only：未合入 `main`，未部署。与项 4 合并刀串行，部署车次统一安排。
- 独占克隆：`/work/bridge-syncskip-0f0575`（`--filter=tree:0 --no-checkout` +
  sparse checkout）。
