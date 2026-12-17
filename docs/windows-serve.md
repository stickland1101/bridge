# Windows 云桌面执行端（原生，无 WSL2 / Docker）

这条路径让 Windows 云桌面（例如联通云桌面）直接以 `bridge serve` 作为执行端：
一个原生 `.exe`、一条出站 WSS、一个开机自启的计划任务。执行端不监听任何
入站端口，不需要 WSL2、Docker、Hyper-V 或公网 IP。

> **验证边界（必须如实引用）**
> Windows 真机验收已通过（2026-12-16 记录；公开仓 `stickland1101/bridge-release`
> v0.1.0 已发布 `ps1`+`exe`+`sha256`，匿名可下载）。本仓库 CI 仍覆盖 Linux 上
> `GOOS=windows` 交叉编译、Windows 目标 `go vet`、Go 单元测试和脚本检查；
> 部署新环境时建议按文末「真实机器验收清单」在目标云桌面复核。

## 1. 拓扑与依赖

```
Windows 云桌面                        控制面
┌──────────────────────┐   WSS 443   ┌──────────────────────┐
│ bridge.exe serve     │ ──────────> │ relay /v1/tunnel/    │
│  Job Object 子进程树 │  仅出站     │ register-windows     │
│  计划任务 AtStartup  │             │ dash / 设备页        │
└──────────────────────┘             └──────────────────────┘
```

- 注册路径由 `provider=windows` 推导为
  `/v1/tunnel/register-windows`（`internal/executor` 的 `RegisterPathForProvider`）。
- 设备 token 是**按设备名**的 token；同一台 relay 上不同设备不能混用。
- 执行端只主动连 relay；dash 的会话/文件操作都复用它已有的反向通道。

## 2. 前置条件

| 项 | 要求 |
| --- | --- |
| 系统 | Windows 10 1809+ / Windows Server 2019+，x64（公开仓 v0.1.0 只发布 amd64 资产；ARM64 需自建或镜像 arm64 资产） |
| PowerShell | 5.1（系统自带），**管理员**运行；脚本为纯 ASCII，避免 5.1 把无 BOM UTF-8 当 ANSI |
| Node | Node.js 18+，**机器级安装**（`C:\Program Files\nodejs`），计划任务以 SYSTEM 运行，用户级 PATH 不可见 |
| agent CLI | `pi` / `claude` 等能在 SYSTEM PATH 中找到；npm 的 `.cmd` shim 由 serve 自动经 `cmd.exe` 解析 |
| 工作目录 | 默认 `C:\work`（可用 `-Roots` 改）；需要可写、有足够空间 |
| 网络 | 出站 TCP 443 到 relay 域名；DNS 正常；无需入站规则 |
| 时间 | 与域/互联网时间同步（TLS 校验依赖） |
| 权限 | 安装/卸载需要本地管理员；计划任务账户为 `SYSTEM` |

## 3. 注册契约（复用 LANE-4840，不重写 UI）

dash 设备页生成一次性注册码（`brg1_` 前缀，单次使用，默认 15 分钟），
安装器兑换：

```http
POST <Server>/api/device/enroll
Content-Type: application/json

{"code":"brg1_..."}
```

设备名/`profile=windows` 由注册码本身绑定（在 dash 生成时选择）；安装器
只兑换 code。若 4840 的接口支持覆盖字段，再在脚本里加 `name` 即可，不能
假设它一定接受。响应至少包含：

```json
{"ok":true,"name":"win-desk-1","token":"...",
 "register_path":"/v1/tunnel/register-windows",
 "connect_url":"wss://...","server":"https://...","relay_host":"...",
 "max_concurrent":4,"agents":["pi"]}
```

- `profile=windows` 已被注册码存储接受（`enroll.ProfileWindows`），并且在
  `provider` 留空时自动回落 `provider=windows`：dash 生成的策略与命令都走
  `/v1/tunnel/register-windows`（见 §10）。roots 缺省为 `C:\work`、
  `C:\Windows\Temp`，显式给出的 roots 必须是盘符或 UNC 绝对路径。
- 安装器不依赖 `token_file`（固定写 `C:\ProgramData\bridge\bridge.token`）；
  `connect_url` 缺失时回退到 `<Server>/v1/tunnel/register-windows`。
- 重复兑换返回 `409 already_enrolled`；token 只返回一次，安装器据此提示
  改用 `-Token` 或到 UI 删除设备后重新生成。
- 设备删除/吊销由 dash 的既有逻辑负责。

## 4. 一条命令安装

在 **管理员 PowerShell** 中直接粘 dash「设备注册码」对话框的 **Windows (PowerShell)**
tab（生成时 profile 选 `windows`），形如：

```powershell
Set-ExecutionPolicy -Scope Process Bypass -Force; $ErrorActionPreference='Stop'; $env:BRIDGE_ENROLL_CODE='brg1_xxx'; $env:BRIDGE_ENROLL_SERVER='https://code.stickland.top'; $p=Join-Path $env:TEMP 'install-bridge.ps1'; Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/install-bridge.ps1' -OutFile $p -UseBasicParsing; $s=((Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe.sha256' -UseBasicParsing).Content -split '\s+')[0]; & $p -DownloadUrl 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe' -Sha256 $s
```

这一行做两件事：设置进程级 `ExecutionPolicy=Bypass` 与
`BRIDGE_ENROLL_CODE` / `BRIDGE_ENROLL_SERVER` 环境变量，然后从公开仓
`stickland1101/bridge-release` 的 v0.1.0 Release 下载并执行 `install-bridge.ps1`
（显式传入 `bridge-windows-amd64.exe` 与同名 `.sha256` sidecar，`-Sha256`
校验失败即中止；等价于
`bridge.exe enroll -force` 的兑换/覆盖语义，但把 serve 安装/自启交给计划任务）。
dash 在注册码绑定了 roots 时会再追加 `-Roots 'C:\work,C:\Windows\Temp'`，
让 serve 的 `-roots` 与控制面策略完全一致（不追加时安装器默认把调用者的
`%TEMP%` 当第二个 root，与策略里的 `C:\Windows\Temp` 不一致）。

等价的手写形式（显式传参）：

```powershell
$p = Join-Path $env:TEMP 'install-bridge.ps1'
Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/install-bridge.ps1' -OutFile $p -UseBasicParsing
$s = ((Invoke-WebRequest 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe.sha256' -UseBasicParsing).Content -split '\s+')[0]
& $p -EnrollCode 'brg1_xxx' -Server 'https://code.stickland.top' -DownloadUrl 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe' -Sha256 $s
```

指定名称/根目录：

```powershell
& $p -EnrollCode 'brg1_xxx' -Name 'win-desk-1' `
     -Roots 'D:\work,C:\Windows\Temp'
```

dash 命令与上面的手写形式都显式传公开仓 `stickland1101/bridge-release` v0.1.0 的
`-DownloadUrl` 与 `-Sha256`，因此不依赖仓库内安装器的默认源。安装器默认
`-ReleaseBase` 仍是 flat 备用镜像 `https://code.stickland.top/dl/`（不带 release tag），
`-Version` 仅在显式使用 release-style（`-ReleaseBase .../releases`）布局时生效；
自定义 flat 镜像可用 `-ReleaseBase` 或 `-DownloadUrl`。

`install-bridge.ps1` 做的事：

1. 校验管理员权限与 TLS 1.2；按 CPU 架构选 `bridge-windows-<arch>.exe`（dash/生成命令
   显式固定并传入公开仓已发布的 amd64 资产）。
2. 兑换 `POST /api/device/enroll`，拿到设备名/token/connect URL。
3. 下载二进制 + `.sha256` sidecar（显式 `-Sha256` 时直接使用；否则取 `-DownloadUrl`
   同名 `.sha256`；仓库内安装器未显式传参时默认备用镜像
   `https://code.stickland.top/dl/bridge-windows-<arch>.exe`），`Get-FileHash` 校验；**校验失败即中止**。
4. 安装到 `C:\ProgramData\bridge`，用 `icacls` 去掉继承，只授予
   `SYSTEM` 与 `Administrators` 完全控制（等价 Linux `0600` 的密钥文件）。
5. 生成 `serve.cmd` 包装器：把 node/pi/claude 所在目录补进 PATH，
   `-token-file` 读 ACL 保护的 token，参数不进入计划任务 XML。
6. 注册计划任务 `bridge-serve`：`AtStartup`、`SYSTEM`、失败自动重启；
   立即启动一次。
7. 写 `install.json`（Server/Name/Roots/ChildHome/Version），支持幂等重跑。

关键不变量：**child-home 必须在某个 root 下**。安装器默认取
`<第一个 root>\.home`（例如 `C:\work\.home`），与 Linux 的 `/work/.home`
一致；否则 `/v1/fs` 和 exec 访问 pi 配置/会话目录会被 403 拒绝。

### 为什么用计划任务而不是 SCM 服务

`bridge serve` 是控制台程序。做成真正的 Windows Service 需要额外实现
`StartServiceCtrlDispatcher` / 服务控制回调（或引入 wrapper 二进制），
而计划任务已经提供：开机启动、SYSTEM 账户、失败重启、无需交互登录。
本 lane 选择 Scheduled Task，并把 token 放在 ACL 文件里、由 `serve.cmd`
读取，避免 token 出现在任务 XML。若以后要做 SCM，`-token-file` 和
`serve.cmd` 的 PATH 逻辑可以原样复用。

## 5. Windows 平台适配（实现要点）

- 统一 `syscall` 差异：`internal/fslock`（flock → `LockFileEx`）、
  `internal/fsinfo`（UID/Inode/Statfs → `GetDiskFreeSpaceEx`）、
  `internal/procutil`（信号/进程组/Job Object）。
- 子进程清理：`procutil` 在 Windows 上创建 **Job Object** 并设置
  `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`；serve 退出/崩溃时内核回收整棵
  进程树。终止时优先 `TerminateJobObject`，兜底 `taskkill /T`。
- 命令解析：`pi.cmd` / `claude.cmd` 不能直接 `CreateProcess`，serve 通过
  `cmd.exe /d /s /c` 启动；`.exe` 保持直接启动。
- 路径：默认 roots `C:\work,%TEMP%`，child-home `C:\work\.home`；
  `C:\` 与 `/` 混用由 Go/Windows 接受，控制面侧用
  `internal/remotepath` 识别 Windows 绝对路径。
- 环境：Windows 子进程继承 `PATH/PATHEXT/SystemRoot/COMSPEC`，并写入
  `HOME/USERPROFILE/PI_CODING_AGENT_DIR/PI_CODING_AGENT_SESSION_DIR`；
  不再使用 Unix 固定 PATH 或 `/tmp`。
- 不可用/降级：`SIGSTOP/SIGCONT` 无等价信号，API 明确拒绝；
  进程表/`/proc` 扫描在 Windows 上不可用（返回空/保守值），
  安装器用 `-orphan-scan-interval 0` 关闭 `/proc` 扫描，清理交给 Job Object；
  负载/进程表等 `/proc` 指标为 0；内存改用 `GlobalMemoryStatusEx`、
  磁盘改用 `GetDiskFreeSpaceEx`，CPU 数仍可用。
- 跨系统工作目录：控制面 Linux 的 `/work/x` 不会自动变成 Windows 的
  `C:\work\x`。设备策略里要配 `path_map`（例如 `/work` -> `C:\work`），
  诊断时检查 `bridge` 日志里的 `PATH-MAP` 行。

## 6. 验证安装

安装前可先运行只读探针 `deploy/windows/probe-unicom-win.ps1`（Gate0 + OS/Node/pi/Git/
磁盘/休眠/自启/TEMP/RTT；不写文件、不读 token），详见
`docs/unicom-win-probe-20261217.md`：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\deploy\windows\probe-unicom-win.ps1 -Json
```

安装后验证：

```powershell
Get-ScheduledTask -TaskName bridge-serve | Format-List TaskName,State
Get-Content C:\ProgramData\bridge\serve.log -Tail 50
Get-Content C:\ProgramData\bridge\install.json
```

预期日志出现连接/注册成功，dash 设备列表出现同名设备且卡片在线。然后：

```powershell
# 在 dash/会话里执行无害命令（不要用生产 token 做实验）
cmd /c echo bridge-windows-ok
```

## 7. 卸载

```powershell
$u = Join-Path $env:TEMP 'uninstall-bridge.ps1'
# 公开仓 v0.1.0 只发布 install-bridge.ps1 + bridge-windows-amd64.exe(+.sha256)；
# 未随附 uninstall-bridge.ps1 时从仓库 deploy/windows/uninstall-bridge.ps1 取得后执行
# （后续 release 若同步了同名资产也可直接从公开仓下载）：
Copy-Item .\deploy\windows\uninstall-bridge.ps1 $u
& $u
```

默认：停任务 → 只杀本安装目录的 `bridge.exe` → 注销计划任务 → 删除
token（以及可选的二进制/日志/安装目录）。设备本身仍需在 dash UI 删除以
吊销 token；按验收清单确认删除后执行端**不再重连**。

### 7.1 设备删除后的自卸载（新执行端 + 新 relay）

relay 在“策略/后端被删”或“注册签名不匹配（token 已吊销/轮换）”时，会在
关闭注册 WS 前回一行机器可读的 `ERR deregistered` / `ERR unauthorized`。
新 `bridge.exe` 收到后不再进入退避重连，而是：

1. 停止并注销 `bridge-serve` 计划任务（若历史/自建同名 SCM 服务存在，也执行
   `sc.exe stop/delete`）；
2. 删除 `bridge.token`、`install.json`、`serve.cmd` 以及 `bridge enroll`
   产生的 `.env`/enroll 元数据（只删仍属于本进程 token 的文件）；
3. 启动一个 detached PowerShell 收尾进程，等 `bridge.exe` 退出后删除自身、
   wrapper 与注册文件；**保留 `serve.log`，不递归删除安装目录**；
4. 同时登记 `MoveFileEx(MOVEFILE_DELAY_UNTIL_REBOOT)` 兜底，确保最迟重启后
   二进制消失；
5. 以退出码 0 结束，不再重连。

网络错误、5xx、relay 暂时读不到策略真相源、网关/代理 HTTP 401/410 仍是
**瞬时故障**，继续按原指数退避重连，绝不触发卸载。只有 relay 明确回
`ERR deregistered` / `ERR unauthorized` 才清理。时钟偏差/重放也不会被当成
token 吊销。

要求 relay 与 `bridge.exe` 都升级到包含本特性的版本：旧 relay 只会直接关闭
WS，新执行端无法区分“网络抖动”和“设备删除”，会保持原有重连行为。手工
`bridge.exe serve`（不在 `C:\ProgramData\bridge`、没有 `install.json`）只会
清理 token/注册元数据，不会去动计划任务或删除任意路径的二进制。

Windows 不允许运行中的 exe 同步删除自己。正常路径由 detached helper 在退出
后删除；若 Job Object/权限策略阻止 helper，任务与 token 已删除、自启不会
复活，`bridge.exe` 最迟在重启时由系统删除。

## 8. 常见故障

| 现象 | 排查 |
| --- | --- |
| `POST .../api/device/enroll` 401/409 | 注册码过期/已用；用 `-Token` 或到 UI 删除设备后重新生成。dash 生成时 profile 必须选 `windows`（否则策略 roots/provider 是 Linux 语义） |
| 下载 404 | 确认公开仓 `stickland1101/bridge-release` 的 v0.1.0 Release 仍提供 `install-bridge.ps1`、`bridge-windows-amd64.exe` 与同名 `.sha256`（匿名可下载）；自定义 `-ReleaseBase`/`-Version` 或备用镜像 `https://code.stickland.top/dl/` 时检查地址布局 |
| `SHA-256 mismatch` | 代理/镜像改写了二进制；重新下载，或显式 `-Sha256 <64hex>` |
| 服务启动但注册失败 | 出站 443/DNS 被拦；检查系统代理（Go 读 `HTTPS_PROXY`，计划任务环境可能没有）；时间偏差导致 TLS 失败 |
| `node not found` / `pi` 启动失败 | Node/pi 必须机器级安装；以 SYSTEM 运行 `where node` 验证；必要时改 `serve.cmd` 的 PATH 后重启任务 |
| `403 path outside roots` | `-Roots` 不含 child-home；保持 `<root>\.home`，或同时改 `-ChildHome` |
| 会话卡在 `authRequired` | 控制面未把 `~/.pi/agent` 推到执行端；确认 health 的 `child_home/pi_agent_dir` 是 Windows 绝对路径，且 relay 能读到 |
| 设备删除后又上线 | token 未吊销或旧任务仍在跑；先卸载/停任务，再在 UI 删除；检查是否还有手工启动的 `bridge.exe` |
| 面板进程/负载指标为空 | Windows 无 `/proc`，属预期降级；内存/磁盘仍有数字，不影响会话与文件同步 |
| 无法冻结/恢复 | Windows 不提供 SIGSTOP/SIGCONT 语义，相关 API 会明确报错；使用 detach 宽限/销毁策略 |

## 9. 构建与发布

只交叉编译 + 校验和，**不自动发布**：

```bash
make windows-dist VERSION=windows-v1.2.3
# 产物：
# dist/windows/bridge-windows-amd64.exe (+ .sha256)
# dist/windows/bridge-windows-arm64.exe (+ .sha256)
# dist/windows/SHA256SUMS          (聚合校验和，可 sha256sum -c)
# dist/windows/VERSION
# ARCHES / WINDOWS_ARCHES 可只出 amd64（main 推送的构建链就是这一档）
```

- 资产名固定 `bridge-windows-<arch>.exe`，校验和是同名 `.sha256`
  （首字段为 sha256）。对外主分发面是公开仓 `stickland1101/bridge-release`
  的 GitHub Release（v0.1.0 已有 amd64 exe + `.sha256` + `install-bridge.ps1`，
  匿名可下载）；仓库内安装器默认 `https://code.stickland.top/dl/` 仍是 flat
  备用镜像（不带 release tag 路径），dash/bootstrap 生成命令显式传公开仓 URL。
- 公开仓 release 同步（tag 触发）与 GHCR 公开镜像的 CI 口径见
  `docs/bridge-release-ci.md`（CNB 主链路 + `scripts/sync-bridge-release.sh`）。
  tag 流水线在首步校验 `BRIDGE_RELEASE_PAT`，缺失即 fail-closed 报错退出
  （不静默回退 `GHCR_PAT`）；该 secret 由用户配置，本仓只点名不写值。
- CI 模板：`.github/workflows/windows-build.yml`（main push 只出 amd64，
  `VERSION=7 位短 SHA`；`workflow_dispatch` / `windows-v*` tag 出
  amd64+arm64）与 `.cnb.yml` 的 `windows-exe-main-push` / 手动触发
  （上传仓库内网 CNB OCI 制品）只构建、不创建 release、不推镜像；
  tag 触发的 `windows-release-tag-push` / `windows-release-tag-push-win`
  负责同步公开仓 release，发布兜底见 `.github/workflows/release-publish.yml`
  （手动触发、`dry_run` 默认 true）。
- 备用镜像 `https://code.stickland.top/dl/` 可按需人工同步同一资产集；
  `uninstall-bridge.ps1` 当前从仓库 `deploy/windows/uninstall-bridge.ps1` 取得。
- 交叉编译命令（可手工复现）：

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build ./...
```

## 10. 与 dash 设备页的集成（已落地）

LANE-4840 的注册码面板原来只有 Linux/WSL2/Docker 三个 tab，Windows 只能去跑
WSL2/Docker。`fix/dash-enroll-windows-command-20261214` 把下面的集成做在 dash 里：

1. 注册码存储接受 `profile=windows`（`enroll.ProfileWindows`），roots 默认
   `C:\work`、`C:\Windows\Temp`，`provider` 留空时回落 `provider=windows`，
   于是策略/命令都走 `/v1/tunnel/register-windows`。
2. 生成注册码对话框的 profile 下拉新增 `windows`；命令面板新增
   **Windows (PowerShell)** tab。profile=windows 时该 tab 排第一（默认选中），
   其它 profile 仍保持 linux/wsl2/docker 在前，Windows tab 殿后。
3. 该 tab 就是 §4 的单行命令：设置进程级 ExecutionPolicy=Bypass，导出
   `BRIDGE_ENROLL_CODE` / `BRIDGE_ENROLL_SERVER`，从公开仓
   `stickland1101/bridge-release` v0.1.0 Release 下载并执行 `install-bridge.ps1`，
   并显式传入 `bridge-windows-amd64.exe` 与 `.sha256`（校验、兑换、写 ACL token、
   注册 `bridge-serve` 计划任务并启动）。
   code/server/roots 按 PowerShell 单引号字面量双写转义；命令末尾按注册码绑定的
   roots 追加 `-Roots '<roots>'`；WSL2 tab 的 note 改为指向 Windows tab，不再写
   “不要在 PowerShell 执行”。
4. 兑换响应继续包含 `register_path` / `connect_url` / `token`（可缺省
   `connect_url`，安装器回退为 `<Server>/v1/tunnel/register-windows`）。

分发前提：公开仓 `stickland1101/bridge-release` 的 v0.1.0 Release 必须提供
`install-bridge.ps1`、`bridge-windows-amd64.exe` 与同名 `.sha256`（匿名可下载），
否则 Windows tab 的第一跳（下载脚本）或脚本内下载会 404。仓库内安装器默认镜像
`https://code.stickland.top/dl/` 作为备用分发口，仅在自定义 `-ReleaseBase` 或未显式
传 `-DownloadUrl` 时使用；dash 命令与 bootstrap 包渲染的 Windows 命令均显式指向公开仓。

## 11. 测试矩阵（本 lane 实际做了什么）

| 检查 | 状态 |
| --- | --- |
| Linux `go build ./...` | 通过（保持 beta 行为） |
| Linux 相关包/全量测试 | 见交付报告（与 beta 基线对比，0 新增失败） |
| `GOOS=windows GOARCH=amd64 go build ./...` | 通过 |
| `GOOS=windows GOARCH=arm64 go build ./...` | 通过 |
| `GOOS=windows GOARCH=amd64 go vet ./...` | 通过 |
| Windows 目标测试编译 | `go vet` 已覆盖；未在 Windows 执行 |
| PowerShell 语法解析 | 用 PowerShell 7.7.1（Linux）`Parser::ParseFile` 通过；**未用 Windows PowerShell 5.1 执行** |
| 脚本 ASCII 检查 | Go 测试逐字节检查 `install-bridge.ps1` |
| 真实 Windows 运行 | 已通过（2026-12-16 真机验收；非本仓 Linux CI 执行） |

## 12. 真实机器验收清单（必须在目标云桌面执行）

1. 在云桌面以管理员 PowerShell 运行 dash 生成页 **Windows (PowerShell)** tab
   的一条命令（§4），记录退出码与 `serve.log`。
2. `Get-ScheduledTask bridge-serve` 为 `Running`；重启云桌面后任务自动
   启动，`serve.log` 有新连接。
3. dash 设备列表出现该设备，卡片在线；`child_home`/`pi_agent_dir` 是
   `C:\...` 绝对路径。
4. 通过 dash 发起一个会话，执行 `cmd /c echo bridge-windows-ok`，确认
   输出回传、无孤儿进程（任务管理器检查 `pi.exe`/`node.exe`）。
5. 结束会话后确认子进程树被回收（Job Object）；再启动一次仍正常。
6. 在 dash UI 删除该设备，观察 `serve.log`：应出现
   `registration permanently rejected`，随后进程退出、不再重连；等待约 3 秒后
   `Get-ScheduledTask bridge-serve` 报不存在，`C:\ProgramData\bridge` 下的
   `bridge.token`/`install.json`/`serve.cmd`/`bridge.exe` 消失，
   **`serve.log` 仍在**（日志保留作为验收证据）。若 exe 仍被占用，重启一次
   确认 `MoveFileEx` 兜底已删除。重新生成注册码再次安装应能正常上线。
7. 手工运行 `deploy/windows/uninstall-bridge.ps1`，确认计划任务消失、
   `bridge.token` 不存在、端口/进程无残留。
8. 记录 Windows 版本、PowerShell 版本、Node/pi 版本、代理/防火墙设置，
   回填到发布记录。
