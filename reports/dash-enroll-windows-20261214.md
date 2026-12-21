# DASH-ENROLL-WINDOWS-DONE

分支：`fix/dash-enroll-windows-command-20261214`（从 bridge `beta` `4a01bff` 切出；只推该分支）
目标：dash 设备注册命令面板补上 Windows PowerShell 一条命令 + `profile=windows`，与 LANE-4841
的原生 Windows serve 契约一致；不合入 beta/main、不部署。

## 1. 方案选择（最小改动 + 语义清晰）

面板用哪种形态承载 Windows：

| 方案 | 结论 |
| --- | --- |
| 只加 `profile=windows`，命令面板复用 WSL2 tab | 不可行：WSL2 tab 跑的是 POSIX 命令，Windows 云桌面没有 systemd |
| `bridge enroll` 新增 Windows 分支（Go 里重写计划任务/ACL/serve.cmd） | 改动大、只能在 Linux 交叉编译，无法在真机回测；且与 4841 的 `deploy/windows/install-bridge.ps1` 逻辑重复、容易漂移 |
| **profile 新增 `windows` + 命令面板新增 Windows tab（采纳）** | 面板本来就是数据驱动（`commands[]` 渲染 tab），加一项即可；命令内容复用 4841 已发布并已文档化的安装脚本，不重复实现 serve 安装 |

因此最终方案是 **profile 选项 + Windows tab 两者都加**：`profile` 决定控制面策略语义
（roots / provider / 注册路径），tab 只负责给出该 profile 对应的设备侧命令。

## 2. 落地内容

### 2.1 `internal/enroll/store.go`（profile 校验）

- 新增 `ProfileWindows = "windows"`；非法 profile 的错误文案补上 `windows`。
- `profile=windows` 且 `provider` 留空时回落 `provider=windows` → 策略/命令走
  `/v1/tunnel/register-windows`（4841 契约）。显式 provider 不被覆盖。
- roots 按 profile 校验：
  - windows：只接受盘符绝对路径（`C:\work`、`D:/work`）或 UNC（`\\nas\share`），默认
    `C:\work`、`C:\Windows\Temp`（与 `install-bridge.ps1` 默认值一致）；
  - 其它 profile：保持原有“必须以 `/` 开头”的行为，零回归；
  - 两种 profile 都拒绝 `..` 与 `\x00\r\n`（roots 会进策略 JSON/serve 命令行）。

### 2.2 `internal/dash/device_enroll.go`（命令面板）

- `enrollCommands` 现在生成 4 个 tab：`linux`、`wsl2`、`docker`、`windows`。
  - 非 windows profile：顺序仍是 linux/wsl2/docker，Windows 殿后（现有三个命令逐字不变）；
  - `profile=windows`：Windows tab **排第一**（面板默认选中），因为该码兑换后写的是
    Windows 策略，其它 tab 的命令在 Windows 上本来跑不通。
- Windows 命令（单行，管理员 PowerShell 直接粘贴）：

  ```powershell
  $ErrorActionPreference='Stop'; $env:BRIDGE_ENROLL_CODE='brg1_…'; $env:BRIDGE_ENROLL_SERVER='https://…'; $p=Join-Path $env:TEMP 'install-bridge.ps1'; Invoke-WebRequest 'https://github.com/stickland1101/bridge/releases/latest/download/install-bridge.ps1' -OutFile $p -UseBasicParsing; & $p -Roots 'C:\work,C:\Windows\Temp'
  ```

  一条命令完成：设置 `BRIDGE_ENROLL_CODE` / `BRIDGE_ENROLL_SERVER` → 从官方 release 下载
  `install-bridge.ps1` → 脚本内下载 `bridge.exe` 并用同名 `.sha256` 校验（不匹配即中止）
  → 兑换注册码（`-force` 等价语义：`already_enrolled` 时复用本机 token；设备在 UI 删除后
  重装可加 `-ForceEnroll` 覆盖）→ 写 ACL 保护 token → 注册计划任务 `bridge-serve`
  （AtStartup/SYSTEM/失败重启）并启动 serve。日志 `C:\ProgramData\bridge\serve.log`。
  `-Roots` 取自注册码绑定的 roots（安装器默认拿调用者 `%TEMP%` 当第二个 root，与策略里的
  `C:\Windows\Temp` 不一致时 `/v1/fs` 会一边允许一边 403，所以命令显式传）。
- 转义：code/server/roots 一律按 PowerShell 单引号字面量注入（`'` → `''`，见 `psQuote`），
  防止闭引号注入额外语句；命令保持单行（可直接粘贴/复制）。
- 文案：
  - WSL2 note 由“Windows 请用 WSL2…；不要在 PowerShell 直接执行”改为指向 Windows tab；
  - 新增 Windows note（哈希校验、计划任务、日志路径、旧 token 复用/-ForceEnroll）。

### 2.3 `deploy/windows/install-bridge.ps1`（让两个 env 变量真正生效）

- `-EnrollCode` 缺省时读 `$env:BRIDGE_ENROLL_CODE`；`-Server` 未显式绑定时读
  `$env:BRIDGE_ENROLL_SERVER`（用 `$PSBoundParameters` 判断，因此原有默认值和显式传参
  行为不变）。脚本保持纯 ASCII（PowerShell 5.1 无 BOM 陷阱）。

### 2.4 `internal/dash/page.go`

- 生成注册码对话框的 profile 下拉新增 `windows`（原来的三个值不变）。

### 2.5 文档

- `docs/windows-serve.md`：§3 改为“`profile=windows` 已接受 + provider 回落 + roots 语义”；
  §4 一条命令换成 dash Windows tab 的实际内容（并保留手工两行写法）；§10 由
  “与 LANE-4840 的集成 TODO”改写为已落地说明（含发布前提：release 必须上传 ps1）；
  §12 验收步骤指向 Windows tab；§8 排障表相应更新。
- `docs/device-enroll-20261214.md`：命令面板描述改为四平台。

## 3. 测试（新增，均落在现有测试文件）

`internal/enroll/store_test.go::TestValidateParamsWindowsProfile`
- windows profile 被接受、provider 默认 `windows`、roots 默认 `C:\work,C:\Windows\Temp`；
- 显式 provider/roots 不被覆盖且去重（盘符 + UNC）；
- 拒绝：windows profile 给 `/work`、`C:work`（非绝对）、`C:\work\..\Windows`、含 `\n` 的 root；
  非 windows profile 给 `C:\work`；非法 profile（`wsl2`、大小写 `Windows`），且错误文案列出 `windows`。

`internal/dash/device_enroll_test.go`
- `TestEnrollWindowsCommandGeneration`：4 个 tab；windows profile 时 Windows 第一；
  命令含 `$env:BRIDGE_ENROLL_CODE='<code>'`、`$env:BRIDGE_ENROLL_SERVER='<base>'`（server 规范化去尾 `/`）、
  官方脚本 URL、`& $p -Roots '<roots>'`；命令无换行；Linux/WSL2/Docker 命令与 note 不回归；WSL2 note 不再含
  “不要在 PowerShell”；docker profile 时顺序仍是 linux/wsl2/docker/windows。
- `TestEnrollWindowsCommandEscaping`：code/server/roots 带 `'; <命令>; '` 时不会闭合引号（断言不存在
  未转义片段、存在 `''` 双写），`psQuote` 直测。
- `TestEnrollWindowsProfileRedeem`：API 生成 `profile=windows` → 响应 profile/provider 均 windows、
  commands[0] 是 Windows tab 且注入本次码 → 兑换 200、`register_path=/v1/tunnel/register-windows`、
  `connect_url=wss://…/v1/tunnel/register-windows`、落盘策略 `bootstrap.profile=windows` 且
  roots 为 `C:\work,C:\Windows\Temp`；非法 profile 生成阶段 400 且文案含 `windows`。
- 既有 `TestEnrollGenerateRedeemCardHiddenDelete` 的命令数断言从 3 → 4，并新增“第 4 项是 Windows tab”
  校验（其它断言未改）。

`internal/executor/onboard_test.go::TestWindowsInstallScriptContract`
- 契约文本检查补 `$env:BRIDGE_ENROLL_CODE`、`$env:BRIDGE_ENROLL_SERVER`（ASCII 检查继续生效）。

## 4. 回测结果

环境：Go 1.27.5（`/tmp/lane-bridge-relay-merge/go`，只读复用工具链），
`GOMODCACHE/GOCACHE` 在会话专属 `/tmp/lane-dashwin-20261214/`。

| 检查 | 结果 |
| --- | --- |
| `go build ./...` | PASS |
| `go test ./internal/enroll ./internal/dash ./internal/executor ./cmd/bridge` | PASS（4/4 ok） |
| `go test -p 1 -parallel 1 -count=1 ./...` | 55 个包 ok；唯一失败 `internal/server` 的 `TestOrphanScanSkipsFrozenSession`（既有偶发时序，见下方复核） |
| 失败复核 | `go test -run TestOrphanScan ./internal/server` PASS；`go test ./internal/server` PASS（整包 33s）→ 与本次改动无关（未触碰 server 包） |
| `go vet ./internal/enroll ./internal/dash` | 无输出 |
| `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` | PASS |
| `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/dash ./internal/enroll ./internal/executor ./cmd/bridge` | PASS |
| `go test ./...` 全量 | 见上（1 个既有 flaky，已复核通过） |
| `page.go` 两个 `<script>` 块 `node --check` | 均 PASS |
| `install-bridge.ps1` ASCII | PASS（Go 测试逐字节检查） |
| PowerShell 语法解析 | **未做**：本机无 `pwsh`/`powershell`（4841 曾用 PS 7.7.1 解析，本次新增仅为 2 行 `if`，未在真机执行） |
| 真实 Windows 运行 | **未做**（本 lane 无 Windows 主机；属真机验收项） |

`gofmt`：本次改动的 4 个 Go 文件均已格式化（仓库里 `internal/executorlink`、
`internal/sessionclient`、`cmd/bridge/executorlink.go` 的 gofmt 差异是基线既有，未触碰）。

## 5. 命令样例（code 打码）

生成 `profile=windows` 注册码后的 Windows tab（served base 为 `https://code.stickland.top`）：

```powershell
$ErrorActionPreference='Stop'; $env:BRIDGE_ENROLL_CODE='brg1_****************'; $env:BRIDGE_ENROLL_SERVER='https://code.stickland.top'; $p=Join-Path $env:TEMP 'install-bridge.ps1'; Invoke-WebRequest 'https://github.com/stickland1101/bridge/releases/latest/download/install-bridge.ps1' -OutFile $p -UseBasicParsing; & $p -Roots 'C:\work,C:\Windows\Temp'
```

其它 tab 不变（Linux）：

```bash
sudo env BRIDGE_ENROLL_CODE='brg1_****************' BRIDGE_ENROLL_SERVER='https://code.stickland.top' bridge enroll -force
```

## 6. 边界与后续（真机验收前需知）

- 发布前提：Windows tab 第一跳下载 `install-bridge.ps1`，因此 release 必须按
  `docs/windows-serve.md` §9 上传 `install-bridge.ps1` / `uninstall-bridge.ps1` 与
  `bridge-windows-<arch>.exe` + `.sha256`。缺脚本时该命令会 404（脚本下载失败即停）。
- 本方案没有新增 `bridge.exe enroll` 的 Windows 分支：Windows 的兑换是脚本里的
  `POST /api/device/enroll`（同一契约、同一码），`-force` 语义由脚本的“复用本机 token /
  `-ForceEnroll` 覆盖”承担；这样避免在 Go 里重复实现计划任务/ACL/serve.cmd。
- `provider`：`profile=windows` 且留空时默认 `windows`，多台 Windows 设备共用
  `/v1/tunnel/register-windows` 注册路径（relay 仍按设备名验 token），符合 4841 文档。
- roots 缺省按 4841 安装器默认值；若真机要用 `D:\work`，在生成注册码时显式给 roots
  （当前 UI 表单没有 roots 字段，可用 API `roots` 传；后续如需可在 UI 加输入框）。
- 未合入 beta/main、未部署、未改生产 nginx/relay；只在隔离 worktree 操作，凭据用
  `/work/gitcred-stage` 的 staged helper，单分支 `tree:0` fetch。
