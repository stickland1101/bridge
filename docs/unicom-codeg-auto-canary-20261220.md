# unicom Windows 真机 canary（UNICOM-CODEG-AUTO-20261220）

目标：验证 `-backend auto` 在 resident Windows（unicom）候选上按执行端 OS 选择
cwd/adapter，而不是把 Linux `/work`、`/tmp` 发过去换回 403。

本文只给真机操作清单；本 lane 没有连接云桌面，真机执行结果必须由执行者回填。

## 0. 前置：恢复 backends 条目（只恢复 backends，不动 routing）

隔离期间 unicom 的 `backends` 条目被移除。canary 前在控制面
`~/.config/bridge/backends.json`（或 `$BRIDGE_CONFIG`）恢复，放在 `backends[]`
最前、priority 高于 colab：

```json
{
  "name": "unicom",
  "url": "http://127.0.0.1:<relay-backend-port>",
  "kind": "resident",
  "token_file": "~/.config/bridge/unicom.token",
  "priority": 200,
  "session": true,
  "exec": true,
  "max_concurrent": 4
}
```

同一文件的 `allowed_roots` 必须是执行端 serve 的实际 root，Windows 形如：

```json
"allowed_roots": { "unicom": ["C:\\work", "C:\\Windows\\Temp"] }
```

**不要**把 `unicom` 加回 `~/.config/bridge/sched.json`
（或 `$BRIDGE_SCHED`）的 `routing.order`；`-backend auto` 会按
resident > colab > kaggle 分层，不需要 routing 条目。加回去等于绕过隔离。

## 1. 旁路 VDI 接入

不要用 VDI 剪贴板/文件传输粘贴 token 或 exe。用运维给的直连通道
（WinRM / PowerShell Remoting / relay exec）进入 unicom-win：

```powershell
$Session = New-PSSession -ComputerName 'unicom-win' -Credential (Get-Credential)
Invoke-Command -Session $Session -ScriptBlock { $env:COMPUTERNAME; [Environment]::OSVersion.VersionString }
```

后续命令都用 `Invoke-Command -Session $Session -ScriptBlock { ... }`。
若只有 VDI 控制台而没有直连通道：停下，先拿到旁路通道，不在 VDI 里手工敲凭据。

## 2. 更新 Windows exe（显式 DownloadUrl + sha256）

在 unicom-win 上执行。`$Tag` 必须是包含本修复的 `bridge-release` tag；
`$Sha` 从同名 sidecar 显式读取并强校验，不依赖安装器的默认源：

```powershell
$Tag  = '<bridge-release tag>'
$Base = "https://github.com/stickland1101/bridge-release/releases/download/$Tag"
$Url  = "$Base/bridge-windows-amd64.exe"
$Sha  = ((Invoke-WebRequest "$Base/bridge-windows-amd64.exe.sha256" -UseBasicParsing).Content -split '\s+')[0]

$stage = Join-Path $env:TEMP 'bridge-canary.exe'
Invoke-WebRequest $Url -OutFile $stage -UseBasicParsing
if ((Get-FileHash $stage -Algorithm SHA256).Hash.ToLowerInvariant() -ne $Sha.ToLowerInvariant()) {
  throw "sha256 mismatch: want $Sha"
}

Stop-ScheduledTask bridge-serve
$install = 'C:\ProgramData\bridge'
Copy-Item "$install\bridge.exe" "$install\bridge.exe.bak-canary" -Force
Move-Item -Force $stage "$install\bridge.exe"
Start-ScheduledTask bridge-serve
Get-ScheduledTask bridge-serve | Select-Object TaskName, State
```

若 exe 只能走旁路通道传文件而不是 HTTP，仍要显式校验同一个 `$Sha`：

```powershell
if ((Get-FileHash 'C:\Windows\Temp\bridge-canary.exe' -Algorithm SHA256).Hash.ToLowerInvariant() -ne $Sha.ToLowerInvariant()) { throw 'sha256 mismatch' }
```

### 2.1 本 lane 构建物的校验值

源码 `1812581` 的 Windows amd64 构建（未提交二进制）：

```
sha256  9f33f7fdb78f1623a00331989a4a5b3c5933f340ad8889b337759f13b7e6aa71  bridge-windows-amd64.exe
```

重建命令见 `reports/unicom-codeg-auto-20261220.md`；若重建的 sha256 与上面
不一致，停下核对源码/工具链，不要带不确定的 exe 上真机。

## 3. 更新控制面 acp-remote（真正跑选路的二进制）

`internal/router` 同时链接进 `bridge` 和 `acp-remote`。codeg 的 pi-remote
拉起的是控制面的 `acp-remote`；只换 unicom 执行端 exe 不会更新选路逻辑。
把本分支构建的 `acp-remote` 按现有分发方式上线（`dist/acp-remote.tar.gz` +
`sha256`），校验后再重启 codeg/挂载：

```bash
sha256sum -c dist/acp-remote.sha256
# 按 deploy/mount-codeg.sh 的既有流程热更新；不要 kill 正在跑的会话
```

## 4. canary 派发

把 codeg pi-remote 的 args 从固定的
`-cwd /tmp -backend colab -adapter /work/pi-acp-pkg.cjs -fallback`
改成 `-backend auto`（cwd/adapter 保留，由 acp-remote 按目标 OS 映射）：

```
-cwd /tmp -backend auto -adapter /work/pi-acp-pkg.cjs -fallback
```

观察并回填：

1. acp-remote stderr：
   `DISPATCH-DECISION ... decision=selected backend=unicom tier=resident`
2. unicom `serve.log` 中本次 trace 的路径都是 `C:\work\...`，没有
   `403 Forbidden: path outside allowed roots: /work/...` 或 `/tmp`。
3. 在会话里执行 `cmd /c echo unicom-canary-ok`，确认输出回传、退出码 0。
4. 再跑一次真实 pi turn，确认 adapter 从 `C:\work\...` 启动、无孤儿进程。
5. 记录：exe sha256、acp-remote sha256、`serve.log` 片段、命令退出码。

## 5. 回滚

```powershell
Stop-ScheduledTask bridge-serve
Move-Item -Force 'C:\ProgramData\bridge\bridge.exe.bak-canary' 'C:\ProgramData\bridge\bridge.exe'
Start-ScheduledTask bridge-serve
```

控制面回滚到上一个 acp-remote tarball。然后把 unicom 从 `backends[]` 移除，
回到隔离状态；`routing.order` 始终不动。

## 6. 判定

- 通过：auto 选中 unicom，wire 路径全为 Windows，无 403，命令 rc=0。
- 失败：出现 403 或仍选 colab，保留日志并停止，不要继续重试写配置。
