# DASH-WINDOWS-COMMAND-0148-DONE

分支：`fix/dash-windows-command-20261216`（基于 bridge `beta` `70bc52a`；只推分支，不合入）
lane：`lane-dashwin0148`（external_id `01a27b27-81cb-70a2-ad06-02d8cc9edad4`）
目标：dash 生成的 Windows PowerShell 注册命令指向公开仓 `stickland1101/bridge-release`
v0.1.0 Release，保留 `Set-ExecutionPolicy -Scope Process Bypass` 与
`DownloadUrl`/`Sha256` 校验；只修 5180/5202 合入 beta 后的残余 URL 指向，不重复改安装器。

## Gate0 / 落点

- 执行器 hostname `2531391c6c93`（非控制面 `hcss-ecs-47d5`），`/work` 存在，
  `df` 可用约 107G（>20G）；租约 `lease-cred-prod-20261214` 有效。
- 隔离工作区：`/work/bridge-dashwin0148-01a27b27`；会话目录：
  `/tmp/lane-dashwin0148-01a27b27`（含自备 Go 1.27.5 工具链与 GOCACHE/GOMODCACHE）。
- 凭据走 capability/broker（`cred-git-helper`）；未匿名 clone，未读取真实密钥值。
- 基线回读：`origin/beta` 已含 5180/5202 相关提交（`47398a6`、`bfc99bc` 等）；
  目标分支 `fix/dash-windows-command-20261216` 推送前不存在于 origin。

## 基线现状与残余缺口

beta 已包含：

- `Set-ExecutionPolicy -Scope Process Bypass -Force`；
- 显式 `-DownloadUrl` + 从同名 `.sha256` sidecar 取 `-Sha256 $s`；
- 固定 `bridge-windows-amd64.exe`（不引 arm64）。

残余缺口：`internal/dash/device_enroll.go` 中 `windowsInstallScriptURL`、
`windowsBinaryURL` 仍指向 `https://code.stickland.top/dl/` 镜像，Windows tab note
也写的是该镜像；`docs/` 中关于 dash 命令指向镜像的说明同样过期。

## 改动

- `internal/dash/device_enroll.go`
  - 三个 URL 改为公开仓 `stickland1101/bridge-release` v0.1.0 Release：
    `.../releases/download/v0.1.0/install-bridge.ps1`、
    `.../releases/download/v0.1.0/bridge-windows-amd64.exe` 及同名 `.sha256`。
  - Windows tab note 与注释改为公开仓说明；Bypass、`-DownloadUrl/-Sha256`、
    单引号转义、`-Roots` 注入、兑换/计划任务语义保持不变。
- `internal/dash/device_enroll_test.go`
  - 断言更新为公开仓 v0.1.0 三个 URL 与 `-DownloadUrl` 参数；新增断言命令
    不含 `code.stickland.top/dl`，并继续断言不含私有仓 `bridge/releases` 与 arm64。
- `docs/bridge-release-ci.md`、`docs/windows-serve.md`
  - 更新 dash Windows 命令/分发前提为公开仓 v0.1.0 Release；说明仓库内安装器
    默认镜像仍作为备用源，未改安装器代码与默认值。

## 验证

公开资产匿名下载（2026-12-15T19:41Z，`curl -sL`，无认证）：

```
install-bridge.ps1              HTTP 200  18749 bytes
bridge-windows-amd64.exe        HTTP 200  13M
bridge-windows-amd64.exe.sha256 HTTP 200  91 bytes
exe sha256 = afefd4b3520f08ac59afec3cb43a2f4012cf9b3f6a72ec4eead7dea61f1ec7fe
sidecar    = afefd4b3520f08ac59afec3cb43a2f4012cf9b3f6a72ec4eead7dea61f1ec7fe  bridge-windows-amd64.exe
```

公开 ps1 含 `-Sha256` / `-DownloadUrl` 参数，显式传参可覆盖其默认 `ReleaseBase`。

测试（Go 1.27.5，隔离 GOCACHE/GOMODCACHE）：

```
go test ./internal/dash -run 'Enroll' -count=1 -v
  PASS TestEnrollGenerateRedeemCardHiddenDelete
  PASS TestEnrollRejectionsAndNameConflict
  PASS TestEnrollWindowsCommandGeneration
  PASS TestEnrollWindowsCommandEscaping
  PASS TestEnrollWindowsProfileRedeem
  PASS TestDeviceRootsEditAfterEnroll
go test ./internal/dash -count=1
  ok github.com/stickland1101/bridge/internal/dash
go test ./internal/executor -run 'Onboard|Windows|Install' -count=1 -v
  PASS TestPlanOnboardPrizedDefaults
  PASS TestPlanOnboardAllocatesAndOverridesPorts
  PASS TestOnboardCodexInBackends
  PASS TestWindowsBootstrapRenderAndServeCommand
  PASS TestWindowsOnboardDefaultsRoots
  PASS TestWindowsInstallScriptContract
  PASS TestWindowsPolicyShapeValidation
```

附加：`gofmt -l` 无输出、`git diff --check` 通过。

## 备注

- `BRIDGE_RELEASE_PAT` 仍需用户/executor 在 CNB `envs.yaml` 允许名单或 GHA repo
  secret 中配置；本 lane 只点名，未读取或操作其值。

## 新问题

无。
