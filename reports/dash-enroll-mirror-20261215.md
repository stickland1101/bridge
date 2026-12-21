# DASH-ENROLL-MIRROR-DONE

分支：`fix/dash-enroll-mirror-command-20261215`（从 bridge `beta` `4f78908` 切出；只推分支，不合入）
目标：dash 设备注册的 Windows PowerShell 命令与 `install-bridge.ps1` 内二进制下载地址不再指向不存在的 GitHub release，改指向已验证镜像；注册码兑换流程不变。

## 1. 基线定位

- `internal/dash/device_enroll.go`：`windowsInstallScriptURL` 原为
  `https://github.com/stickland1101/bridge/releases/latest/download/install-bridge.ps1`。
- `deploy/windows/install-bridge.ps1`：`-ReleaseBase` 原为
  `https://github.com/stickland1101/bridge/releases`，`Resolve-DownloadUrl` 拼
  `/latest/download/bridge-windows-<arch>.exe`。
- 2026-12-15 实测：GitHub `releases/latest/download/install-bridge.ps1` = 404；
  镜像 `code.stickland.top/dl/install-bridge.ps1`、
  `bridge-windows-amd64.exe`、`bridge-windows-amd64.exe.sha256` 均 = 200。

## 2. 改动

- `internal/dash/device_enroll.go`
  - `windowsInstallScriptURL = "https://code.stickland.top/dl/install-bridge.ps1"`。
  - Windows tab note 改为说明从已验证镜像 `code.stickland.top/dl` 下载；
    兑换、token ACL、计划任务 `bridge-serve`、`-Roots` 注入语义未改。
- `deploy/windows/install-bridge.ps1`
  - `-ReleaseBase` 默认值改为 `https://code.stickland.top/dl`；
    `Version=latest` 时 flat 解析为 `$base/bridge-windows-<arch>.exe`，同名
    `.sha256` sidecar 随之从同一镜像下载。
  - 保留 `BRIDGE_RELEASE_BASE` / `BRIDGE_DOWNLOAD_URL` 覆盖与 legacy
    release-style 回退；exe 仍只是打包形式，不新增执行端目录/单元/勾选。
- 测试
  - `internal/dash/device_enroll_test.go`：断言命令含镜像 URL 且不再含 GitHub release。
  - `internal/executor/onboard_test.go::TestWindowsInstallScriptContract`：
    锁定默认镜像 `ReleaseBase` / flat 下载解析，并断言脚本不含旧 GitHub release。
- 文档
  - `docs/windows-serve.md`：安装命令/手写命令、脚本下载说明、排障、构建分发、
    dash 集成段全部改指镜像；`uninstall-bridge.ps1` 目前镜像 404，不再给死链，
    改为从仓库脚本取得。

## 3. 测试

测试环境：Go 1.27.5（只读复用工具链），`GOCACHE/GOMODCACHE/TMPDIR` 均在
`/tmp/lane-dash-enroll-mirror-0846/`。

基线（改动前，`4f78908`）：

```
go test -count=1 ./internal/dash ./internal/executor ./internal/enroll ./cmd/bridge
ok internal/dash, internal/executor, internal/enroll, cmd/bridge
```

改动后结果：

```
go test -count=1 ./internal/dash ./internal/executor ./internal/enroll ./cmd/bridge
ok internal/dash, internal/executor, internal/enroll, cmd/bridge
```

附加检查：`gofmt` 无差异；`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...`
与相关包 `go vet` 通过；`install-bridge.ps1` 逐字节 ASCII 检查通过；
`git diff --check` 通过。

全量 `go test -p 1 -parallel 1 -count=1 ./...` 附加尝试中，相关包均 ok；
`internal/archive` / `internal/client` 的 3 个既有 socket 测试因本 lane 的
长 `TMPDIR` 路径（`/tmp/lane-dash-enroll-mirror-0846/...` > UNIX socket 107 字节上限）
报 `bind: invalid argument`，与本次改动文件无关，未改这些包。

## 4. 部署后真机回测清单（未完成前不得称真机可用）

镜像/仓库均不代表真实 Windows 已验收；部署后需在目标 Windows 管理员 PowerShell 实测：

1. dash 生成 `profile=windows` 注册码，复制 Windows (PowerShell) 命令，确认首跳为
   `https://code.stickland.top/dl/install-bridge.ps1`。
2. 粘贴执行，确认脚本 200 下载、`bridge-windows-amd64.exe` 与其 `.sha256` 从镜像
   下载并通过 `Get-FileHash` 校验；注册码兑换 200。
3. 确认计划任务 `bridge-serve` 注册并运行，`serve.log` 连接成功；dash 设备列表出现
   对应卡片且在线，`child_home`/`pi_agent_dir` 为 `C:\...`。
4. 在 dash 删除该设备，确认策略/token 清理后执行端不再重连（必要时卸载/停任务）。
5. 记录 Windows/PowerShell 版本、退出码与日志；本分支当前仅通过 Linux 单测/静态检查，
   未做真实 Windows 验收，也未部署线上。
