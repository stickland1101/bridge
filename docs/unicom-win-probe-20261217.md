# Unicom Windows 能力探查与启动路径补缺（2026-12-17）

- Lane: `feat/unicom-win-probe-20261217`
- Marker: `UNICOM-WIN-PROBE-DONE`
- 真机边界：本 lane 在租约上**没有联通云桌面直接访问**，只完成仓库内代码核查、
  只读 probe 脚本、可小修的启动路径修复与静态/交叉编译验证；**真机执行待主会话**。
  本文件不声明已连上联调真机，也不声明已部署。

## 1. 基线与 Gate0 记录

- 远端 `origin/main` 在本 lane 期间前进为 `4376919`（Merge PR #27；
  原预期 `1eeb091` 仍在历史中），本分支从最新远端 `origin/main` 建立，以远端为准。
- 本 lane 执行 `git ls-remote --heads` 时远端未出现 `colab-lab`
  （也未出现旧的 `feat/unicom-win-probe-20261217`），因此无法核对预期
  `6b1c968`；按“前进以远端为准”记录该差异。
- 开工 Gate0（控制侧）：hostname `9984cd0b58ab` 不等于 `hcss-ecs-47d5`；
  `/work` 存在；`df -h /work` 可用约 `107G`（>= 20G）。
- 前一轮网关中断后旧主机 `/tmp/lane-unicom-*` 隔离目录未保留；当前会话在
  新隔离目录重新 clone 并重放改动，未覆盖或改写远端 `main/beta`。
- 全局 Git 配置只补齐缺失的
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf https://github.com/`；
  保留既有 `credential.helper`，未读取/回显 token 值。

## 2. 交付物

### 2.1 只读探查脚本

`deploy/windows/probe-unicom-win.ps1`（纯 ASCII，LF，PowerShell 5.1 兼容）

- Gate0 先行：hostname 不是 `hcss-ecs-47d5`、工作目录存在（默认
  `<SystemDrive>\work`）、工作卷可用空间 >= `-MinFreeGB`（默认 20 GiB）；
  任一不满足打印 `BLOCKED` 并以 exit 2 结束，不进入探查、不写文件。
- 零写约束：仅查询/读取，不含文件写入、删除、服务/计划任务变更、进程启停；
  不读取 token/凭据文件内容；`credential.helper` 只输出“是否存在/条数”并固定
  `<redacted>`，`insteadOf`/代理 URL 中的 userinfo/query secret 做脱敏。
- 探查项：OS/版本/架构/PowerShell/管理员/启动时间；控制台与系统代码页
  （chcp/OutputEncoding/ACP/OEMCP）、`LongPathsEnabled`；工作目录/child-home/磁盘
  空间；Node/npm/pi/claude 路径、版本与是否机器级安装；Git for Windows 路径、
  版本、exec-path、`credential.helper`、`insteadOf`、`core.autocrlf`、
  `core.longpaths`、`core.symlinks`；休眠/快速启动（注册表 + `powercfg /a`）；
  `bridge-serve` 计划任务/服务/安装文件存在性；`TEMP/TMP/TMPDIR/HOME` 与用户目录
  隔离；控制面与 GitHub 的 DNS/TCP 443 RTT（默认 3 次采样、5s 超时）。
- 用法（目标机，只读，不安装）：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\deploy\windows\probe-unicom-win.ps1 -Json
# 可选：-WorkDir C:\work -MinFreeGB 20 -RelayHost code.stickland.top -RttSamples 3
```

### 2.2 Windows 启动路径小修（不破坏 Linux）

修复 `.cmd/.bat` 包装器经 `cmd.exe /d /s /c` 启动时的引号/空格缺陷：

- 原实现把 `.cmd` 路径作为普通 argv 交给 Go `os/exec`，Go 按
  `CommandLineToArgvW` 规则反斜杠转义内部双引号；`cmd.exe` 不按该规则解析，
  且 `/s` 会剥掉最外层引号，导致 `C:\Program Files\...\pi.cmd` 等带空格路径
  或带引号参数被拆坏。
- 新增 `internal/server/cmdline.go` 生成 `cmd.exe /d /s /c "..."` 原始命令行
  （外层包裹引号、按 cmd 元字符/空白加引号、内部双引号与尾部反斜杠按
  `CommandLineToArgvW` 规则处理）；`command_windows.go` 通过
  `syscall.SysProcAttr.CmdLine` 传入原始命令行。
- `procutil.ApplyChildSysProcAttr` 在 Windows 设置
  `CREATE_NEW_PROCESS_GROUP` 时保留预置的 `CmdLine`；Linux 路径语义不变。
- 新增测试：
  - `internal/server/cmdline_test.go`：纯跨平台引号/命令行单测；
  - `internal/procutil/procutil_windows_test.go`：Windows 下保留 `CmdLine`；
  - `internal/executor/windows_probe_test.go`：probe 脚本 ASCII/只读/Gate0/
    关键项静态契约。

## 3. 代码现状核查结论

| 维度 | 现状 | 本 lane 处理 |
| --- | --- | --- |
| 进程树 | `internal/procutil` Windows 使用 `CREATE_NEW_PROCESS_GROUP` + Job Object（`KILL_ON_JOB_CLOSE`），清理走 `TerminateJobObject`/`taskkill /T`；`startProc` 统一交给 `procutil` | 保留机制；修复 `.cmd` 原始命令行被 Go 转义覆盖的问题 |
| 编码 | 安装器/探针均要求纯 ASCII 以适配 PS 5.1 无 BOM；子进程输出字节直传，Windows cmd/PowerShell 代码页可能产生 GBK/OEM 输出 | 探针采集 chcp/OutputEncoding/ACP/OEMCP；本 lane 不盲改编码策略（见 W3） |
| 长路径 | Go 侧主要走 Windows API；Git/Node 等子工具受 `LongPathsEnabled` 与 `core.longpaths` 影响 | 探针读取二者；策略变更见 W4 |
| PowerShell Gate0 | `install-bridge.ps1` 只要求管理员，不做目标主机/磁盘 Gate0；本 lane 将 Gate0 放入只读 probe | 真机先跑 probe；安装器 Gate0 整合单列 W6 |
| `C:\work` | 默认 root/child-home 为 `C:\work`、`C:\work\.home`，测试已锁；`install-bridge.ps1` 默认 roots 为 `C:\work,%TEMP%` | 探针报告目录/空间；root 与 SYSTEM TEMP 差异单列 W5 |
| Git for Windows | `credtools/doctor` 检查 broker `insteadOf`；未统一管理 `core.autocrlf`/`core.longpaths`；SYSTEM 与管理员用户的全局配置可能不同 | 探针只读检查当前上下文并脱敏；配置对齐见 W4/W2 |
| `%TEMP%` 隔离 | Windows 会话 `sessiontmp`/`server.paths` 同时写 `TEMP/TMP/TMPDIR`；但安装器用管理员 `%TEMP%` 作为默认第二 root，SYSTEM 任务实际 `TEMP` 通常是 `C:\Windows\Temp` | 探针报告当前 TEMP/TMP 与归属；对齐方案单列 W5 |
| adapter 产物 | `cmd/bridge/agent.go` manifest 仍写 `/work/pi-acp-pkg.cjs`（Linux 路径）；exe 只是打包，未加目录勾选 | 不在本 lane 硬改；单列 W7 |

## 4. 缺口清单（按单机制拆路）

| 编号 | 单机制 | 现状/缺口 | 下一步（单路推进） |
| --- | --- | --- | --- |
| W1 | cmd.exe 启动引号 | 已修复并加测试 | 本 lane 合入；真机验证 `pi.cmd`/`claude.cmd` 带空格路径与参数 |
| W2 | 真机只读探查 | 本 lane 无联通真机访问，探针尚未在 Win10 4C8G 上执行 | **主会话**在目标机运行 probe（`-Json`），回传报告；注意 SYSTEM 上下文与管理员上下文 TEMP/Git 配置差异 |
| W3 | 输出编码策略 | 未决定是否在 wrapper 固定 `chcp 65001` 或对子进程输出做转码/声明；盲改可能影响旧 GBK 工具 | 先看 probe 的代码页/实际输出；单独 lane 做编码策略 + 兼容测试 |
| W4 | 长路径与 Git 文本配置 | 未统一 `LongPathsEnabled`、`core.longpaths`、`core.autocrlf`；真机 Node/pi 未装 | 依据 probe 结果单独做 Windows 环境配置/文档；不改用户既有 Git 全局配置除非明确需要 |
| W5 | 安装 roots 与 SYSTEM TEMP 对齐 | 安装器默认 `C:\work,%TEMP%`，策略/dash 常为 `C:\work,C:\Windows\Temp`，SYSTEM 与管理员 `%TEMP%` 不同；child-home 必须落在 root 内 | 单独收口安装器默认值或显式要求 `-Roots`；补 ps1 契约/文档测试，避免静默 403 |
| W6 | Gate0 接入安装/自动化 | Gate0 目前只在 probe；`install-bridge.ps1` 管理员检查后即可下载/写盘 | 评估是否把 hostname/磁盘/`C:\work` Gate0 前移到安装入口；以不阻断既有合法主机为前提 |
| W7 | adapter 产物与 Windows 路径 | `agent.go` 默认 `pi-remote` Adapter 仍为 `/work/pi-acp-pkg.cjs`；exe 只是打包，不校验目录 | 单独 lane 设计 Windows adapter 路径（如 `C:\work\pi-acp-pkg.cjs` 或 path_map/参数化）与注册/校验；不加目录勾选 |
| W8 | 凭据/代理配置跨上下文 | 探针只读当前上下文；SYSTEM 任务与安装管理员用户的 Git 全局 `insteadOf`/`credential.helper` 可能不一致 | 主会话真机 probe 后，按需在 SYSTEM 上下文单独核对（仍只读、不回显 token） |
| W9 | 本地包装器/回退启动 `.cmd` | `cmd/bridge/agentwrap.go`、`shim.go`、`cmd/acp-remote/main.go` 的本地启动仍是 `exec.Command(bin, ...)` 直启；若 `bin` 解析为 `.cmd`，Windows CreateProcess 不能直接执行 | 与 W1 分开收口：评估这些回退路径是否走统一 `.cmd` 解析 helper；先用真机确认实际触发面 |

## 5. 验证

- 控制侧 Linux 定向测试：
  - `go test ./internal/server`（一次 `TestOrphanScanMaxKillsTruncates` 出现既有的
    多进程启动时序抖动；单独重跑通过，其余通过）
  - `go test ./internal/procutil ./internal/executor` 通过
  - 新增契约测试单独通过：
    `TestQuoteCmdArg`、`TestBuildCmdExeCommandLine`、
    `TestWindowsProbeScriptContract`、`TestWindowsInstallScriptContract`、
    `TestWindowsOnboardDefaultsRoots`
- 脚本静态校验：纯 ASCII、LF、括号/花括号平衡、无 `= if (` 三元写法、
  forbid-write cmdlet 列表为空、Gate0 位于探查段之前（由 Go 测试锁定）。
- Windows 交叉编译/vet：
  - `GOOS=windows GOARCH=amd64 go vet ./internal/server ./internal/procutil ./internal/executor ./cmd/bridge` 通过
  - `GOOS=windows GOARCH=amd64 go test -c` 编译 server/procutil/executor 测试通过
  - `GOOS=windows GOARCH=amd64 go build ./cmd/bridge` 通过（产物在临时目录，未提交/未部署）
- 限制：控制侧无 `pwsh`/`powershell`，脚本真实 PowerShell 5.1 解析与 Windows
  行为仍需真机执行确认。

## 6. 真机执行待主会话

1. 在目标 Win10（联通云桌面 4C8G，唯一常驻）上取得本分支
   `deploy/windows/probe-unicom-win.ps1`。
2. 先跑只读 probe（无需管理员可跑；管理员/SYSTEM 上下文结果应分别留存）：
   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File .\deploy\windows\probe-unicom-win.ps1 -Json
   ```
   确认 Gate0=PASS 并回传 JSON（含 OS/编码/磁盘/node/pi/git/休眠/自启/TEMP/RTT）。
3. 对照 W2–W8 决定后续单机制 lane；在真机验证前不要声称已安装或已连通。
4. 如后续执行安装，逐项确认 child-home 在 roots 内、SYSTEM PATH 可见
   node/pi、`bridge-serve` 计划任务状态与 `serve.log` 连接结果。

## 7. 部署同步清单

- 本 lane 只推分支 `feat/unicom-win-probe-20261217`；**不合 `main`/`beta`，不部署**。
- 合入后需同步：
  - 仓库：`docs/windows-serve.md` 的 probe 入口与 W3/W4/W5/W6/W7 后续结论；
  - 发布/安装资产：`probe-unicom-win.ps1` 是否随 `bridge-release` 发布由后续
    release lane 决定；本次未改 Release/内部制品/计划任务；
  - 真机：安装前先运行 probe；如修改系统级配置（长路径/休眠/Git 全局配置）
    需单独评审与回滚说明。
