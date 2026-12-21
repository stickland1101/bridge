# WINDOWS-RELEASE-COMMAND-DONE

分支：`fix/windows-release-command-20261216`
lane_id：`lane-winrel1427`（marker `WINDOWS-RELEASE-COMMAND-DONE`）
目标：审计 dash/文档/生成的 Windows 安装命令，统一指向公开仓
`stickland1101/bridge-release` v0.1.0 的 `install-bridge.ps1`、带进程级
`-ExecutionPolicy Bypass` 与 sha256 校验步骤；核查 release CI 与公开仓接线，
缺失 `BRIDGE_RELEASE_PAT` 时 fail-loud 而非静默回退。

## Gate0 / 隔离

- hostname `cc61fe157537`；正面核实 `/work` 存在且可写，`df` 可用约 106G
  （>20G）；租约 `lease-cred-prod-20261214` 有效（`BRIDGE_CRED_LANE=2d831bb4`）。
- 隔离 worktree：`/work/bridge-winrel-1427a`；会话目录 `/tmp/lane-winrel1427/`。
- 基于最新 `origin/beta`（`b79f2d5`）；凭据经 capability broker，未匿名克隆、
  未读/写任何密钥值、未使用禁用 git 选项。

## 基线审计结果

- `origin/beta` 已含提交 `4ef05e4`：`internal/dash/device_enroll.go` 的
  `windowsInstallScriptURL` / `windowsBinaryURL` / `windowsBinarySHA256URL`
  已指向公开仓 v0.1.0 Release，命令含 `Set-ExecutionPolicy -Scope Process Bypass -Force`、
  `-DownloadUrl` 与从同名 `.sha256` 取值的 `-Sha256 $s`，固定 amd64；
  `internal/dash/device_enroll_test.go` 已锁定公开仓 URL 并断言不含私有仓/`/dl/`/arm64。
- 剩余缺口：
  1. `internal/executor/onboard.go` 生成的 Windows bootstrap 包仍让用户运行私有仓
     `deploy/windows/install-bridge.ps1`，缺公开仓 URL、Bypass 与 sha256 步骤。
  2. `docs/windows-serve.md` 部分章节仍写“默认镜像 / 仓库无 GitHub release / 人工分发”，
     与公开仓发布现状矛盾。
  3. release CI：CNB `windows-release-tag-push*` 未在构建前校验 `BRIDGE_RELEASE_PAT`；
     `scripts/sync-bridge-release.sh` 缺 `BRIDGE_RELEASE_PAT` 时静默回退 `GHCR_PAT`。

## 改动

- `internal/executor/onboard.go`
  - Windows bootstrap 包改为生成与 dash 同形态的管理员 PowerShell 单行命令：
    Bypass → 导出 `BRIDGE_ENROLL_CODE`/`BRIDGE_ENROLL_SERVER` → 从公开仓下载
    `install-bridge.ps1` → 取公开仓 `bridge-windows-amd64.exe.sha256` → 显式传
    `-DownloadUrl`/`-Sha256`（含 `-Name`、策略 `-Roots`）；单引号字面量转义。
  - 卸载说明改为从仓库 `deploy/windows/uninstall-bridge.ps1` 取得（公开仓 v0.1.0
    未随附该资产）。
- `internal/executor/onboard_test.go`
  - 锁定公开仓三个 URL、Bypass、`-DownloadUrl/-Sha256`，并断言不含私有仓 URL、
    `/dl/` 镜像与 arm64。
- `scripts/sync-bridge-release.sh`
  - 非 dry-run 只接受 `BRIDGE_RELEASE_PAT`；缺失即明确报错退出，不再静默回退
    `GHCR_PAT`；创建/查询失败信息补充 PAT 权限提示。
- `scripts/test-sync-bridge-release.sh`
  - 新增“仅设 `GHCR_PAT`、缺 `BRIDGE_RELEASE_PAT`”回测：非零退出、错误明确点名、
    零网络请求。
- `.cnb.yml`
  - `windows-release-tag-push` 与 `windows-release-tag-push-win` 首步新增
    `require BRIDGE_RELEASE_PAT (fail-closed)` 阶段，未配置在构建前报错退出
    （提示加入 cnb-keys `envs.yaml` 允许名单，只点名不写值）。
- `docs/bridge-release-ci.md`、`docs/windows-serve.md`
  - 同步公开仓主分发/备用镜像定位、tag 自动同步链路、PAT fail-closed 语义与
    排障/卸载说明；更新真机验收状态（2026-12-16 已通过）。
- `deploy/windows/install-bridge.ps1` 未改（exe 打包形式/安装器契约保持）。

## 命令最终形态（脱敏，code 打码）

dash Windows tab（`profile=windows`，脱敏）：

```powershell
Set-ExecutionPolicy -Scope Process Bypass -Force; $ErrorActionPreference='Stop'; $env:BRIDGE_ENROLL_CODE='brg1_****************'; $env:BRIDGE_ENROLL_SERVER='https://code.stickland.top'; $p=Join-Path $env:TEMP 'install-bridge.ps1'; Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/install-bridge.ps1' -OutFile $p -UseBasicParsing; $s=((Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe.sha256' -UseBasicParsing).Content -split '\s+')[0]; & $p -DownloadUrl 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe' -Sha256 $s -Roots 'C:\work,C:\Windows\Temp'
```

bootstrap 包渲染（同样 Bypass + sha256，附加 `-Name`；`brg1_...` 占位）。

## 测试结果

- `go test -count=1 ./internal/dash ./internal/executor ./internal/enroll ./cmd/bridge`
  → 4/4 ok（含 dash Enroll/Windows 命令单测与 executor
  `TestWindowsBootstrapRenderAndServeCommand` 等）。
- `bash scripts/test-sync-bridge-release.sh` → `SUMMARY pass=28 fail=0`
  （含新增缺 `BRIDGE_RELEASE_PAT` 不回退 GHCR_PAT 用例）。
- `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/executor` → rc=0。
- `gofmt -l` 无输出、`git diff --check` 通过、`.cnb.yml` YAML 解析通过、
  shell 脚本 `bash -n` 通过。

## 新问题

无。

备注：`BRIDGE_RELEASE_PAT` 仍需用户/executor 配置到 CNB cnb-keys `envs.yaml`
允许名单或 GitHub repo secret（本 lane 只点名，未读取/操作凭据值）；未配置时
流水线与同步脚本现会 fail-loud。
