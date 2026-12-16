# Windows exe 删卡后停止重连并自卸载：交付报告（WINDOWS-EXE-SELFUNINSTALL-0848-DONE）

- 分支：`fix/windows-exe-self-uninstall-20261216`
- 基线：`beta=3b6d51c`（`Merge fix/dash-windows-command-20261216 into beta (MERGE-BRIDGE-BETA-0833)`）
- lane_id：`lane-winexe0848`
- 隔离工作区：`/work/bridge/wt-lane-winexe0848`
- 临时/日志目录：`/tmp/lane-winexe0848/`
- marker：`WINDOWS-EXE-SELFUNINSTALL-0848-DONE`

## 1. 结论

已实现「Windows `bridge.exe serve` 收到控制面删卡/吊销的明确永久拒绝后，停止
退避重连并自卸载」：

1. **relay 明确区分永久拒绝与瞬时故障**：设备不在策略白名单（删卡/策略消失）
   时回 `ERR deregistered`，注册签名不匹配（token 吊销/轮换）时回
   `ERR unauthorized`；5xx、网络错误、时钟偏差/重放、真相源暂时读不到、网关
   HTTP 401/410 都保持瞬时语义，不发永久拒绝。
2. **执行端停止重连并清理**：`runReverseWithCleanup` 仅在收到上述两个 sentinel
   时调用一次本地清理并返回 0；`serve` 接入 `internal/selfuninstall`，清理
   token、env/enroll 元数据、Windows 计划任务（及同名历史 SCM 服务）、
   `serve.cmd`/`install.json` 并安排退出后删除 `bridge.exe`，**保留
   `serve.log`、不递归删除安装目录**；同时用 `MoveFileEx` 做重启兜底。
3. **防误删/幂等**：token 文件若已属于更新的一次注册，旧进程返回
   `ErrSuperseded` 且不动任何文件；重复清理缺失文件/任务视为成功；清理失败
   仍以 0 退出，避免计划任务反复拉起。
4. **单测覆盖**：永久拒绝（删卡/token 吊销）停止重连且 cleanup 恰 1 次、清理
   失败仍停止、503 持续重试且绝不 cleanup、信号退出不清理、清理幂等/保留
   新注册/保留日志和安装目录、时钟偏差与重放不触发永久拒绝等。

未部署、未重启、未改生产配置；只提交并推送本分支。

## 2. Gate0 与隔离

```text
hostname=50b59640e6f6
/work exists（7 项）
/work/bridge exists（非 git 仓库，作为隔离父目录）
df /work: 总 108G，可用 104G（>20G）
目标分支远端不存在（ls-remote 仅 beta=3b6d51c、main=ad49480），与重派说明一致
```

- 使用 capability 凭据经 `cred-git-helper` 拉取 `beta`，未匿名克隆私仓；
  单分支显式 refspec + `--filter=tree:0`（未使用 `--no-filter`/`--unshallow`/
  `--find-object`/批量 blob 比对）。
- 全新隔离工作区 `/work/bridge/wt-lane-winexe0848` 从 `origin/beta` 建分支；
  临时文件/Go cache/日志全部只写 `/tmp/lane-winexe0848/`。

## 3. 改动文件

| 文件 | 内容 |
| --- | --- |
| `internal/relay/relay.go` | 拒绝注册时对白名单缺失（真相源健康时）回 `ERR deregistered`，对 `auth.ErrSig` 回 `ERR unauthorized`；`backendsReady` 反映最近一次真相源读取是否成功，读取失败保持瞬时语义 |
| `internal/relay/dial.go` | 解析 `ERR <code>` 为 `ErrRegisterDeregistered`/`ErrRegisterUnauthorized`；HTTP 4xx/5xx/网络错误不归类为永久拒绝 |
| `cmd/bridge/serve.go` | 新增 `runReverseWithCleanup`（旧 `runReverse` 兼容委托），永久拒绝时调用 `selfuninstall.Cleanup` 一次并返回 0 |
| `internal/selfuninstall/` | 新增包：token/env/enroll 元数据安全删除、token 代际保护、幂等；Windows 清理计划任务/同名服务、detached PowerShell 收尾、删除自身文件、保留 `serve.log`、`MoveFileEx` 兜底 |
| `internal/relay/register_permanent_test.go` | 永久拒绝 ACK/错误分类、HTTP 状态不误判、时钟偏差不误判、真相源未就绪/瞬时读取失败保持瞬时 |
| `cmd/bridge/serve_deregister_test.go` | 永久拒绝停止重连+cleanup 一次、cleanup 失败仍退出 0、503 瞬时故障持续退避且不 cleanup、信号退出不 cleanup |
| `internal/selfuninstall/cleanup_test.go` | 清理与幂等、保留新 token 注册、保留他人 env、缺失文件幂等、PowerShell BOM 元数据、保留 `serve.log`/安装目录与单引号转义 |
| `internal/relay/relay_test.go` | 既有拒绝断言兼容新 `ERR` 应答 |
| `docs/windows-serve.md` | 更新 §7.1 自卸载行为（保留日志、清理计划任务/同名服务、HTTP 4xx 瞬时）与真机验收清单 |

## 4. 验证命令与结果

环境：Go 1.27.5（Linux amd64 工具链），`GOMODCACHE`/`GOCACHE`/`GOTMPDIR`
均位于 `/tmp/lane-winexe0848/`。

### 4.1 相关包测试（PASS）

```bash
go test ./internal/selfuninstall ./internal/relay ./cmd/bridge -count=1
# ok github.com/stickland1101/bridge/internal/selfuninstall 0.007s
# ok github.com/stickland1101/bridge/internal/relay         1.553s
# ok github.com/stickland1101/bridge/cmd/bridge             26.139s
```

日志：`/tmp/lane-winexe0848/test-focused.log`

### 4.2 定向 race 测试（PASS）

```bash
go test -race ./internal/selfuninstall ./internal/relay ./cmd/bridge -count=1
# ok internal/selfuninstall 1.027s
# ok internal/relay         3.575s
# ok cmd/bridge             27.427s
# exit=0
```

日志：`/tmp/lane-winexe0848/test-race.log`

### 4.3 全量单测（PASS）

```bash
go test ./... -count=1
# 全包 PASS，exit=0
```

日志：`/tmp/lane-winexe0848/test-all-rerun.log`

（说明：首次全量运行时 `cmd/acp-remote` 的
`TestDeferredSessionNewFrameIsSingleLineNDJSON` 出现一次与本分支无关的
`TempDir RemoveAll cleanup: directory not empty` 抖动；该用例单跑 `-count=5`
通过，随后全量重跑所有包通过。本分支未改 `cmd/acp-remote`。）

### 4.4 Windows 交叉编译/静态检查/测试编译（PASS）

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o /tmp/lane-winexe0848/selfuninstall.test.exe ./internal/selfuninstall
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o /tmp/lane-winexe0848/cmd-bridge.test.exe ./cmd/bridge
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/lane-winexe0848/bridge-win.exe ./cmd/bridge
# 以上全部 PASS
```

日志：`/tmp/lane-winexe0848/windows-build.log`

边界：以上仅为 Linux 上的 Windows 交叉编译、`go vet` 和 Windows 目标测试
编译；**未在真实 Windows 上运行测试**，上线前必须执行 §5 真机验收。

## 5. 部署后真机验收步骤（上线窗口执行）

> 前提：relay 与 Windows `bridge.exe` 必须都升级到包含本特性的版本。应先升级
> relay（新 relay 对旧执行端兼容：旧执行端把 `ERR` 当普通断连继续退避），再升级
> 执行端。不要只升级一端就期待自卸载生效。

1. **部署 relay**
   - 按常规发布流程构建/替换 relay 二进制并重启（本次 lane 未做部署）。
   - 检查 `/v1/health`、设备注册、既有会话/命令正常；滚动窗口内旧执行端保持
     在线。
2. **升级 Windows 执行端**
   - 在目标 Windows 云桌面以管理员 PowerShell 执行新版本 `install-bridge.ps1`
     （或停任务、替换 `C:\ProgramData\bridge\bridge.exe` 后启动任务），确保
     使用的是含本分支的 `bridge-windows-amd64.exe`/`.exe` 资产并校验 SHA-256。
   - 确认 `Get-ScheduledTask bridge-serve` 为 `Running`，dash 设备卡片在线，
     `serve.log` 出现连接成功；执行一次无害命令确认可用。
3. **瞬时故障不误卸载（真机回归）**
   - 临时断开目标机出站网络或短暂停 relay 约 10–30 秒后恢复。
   - 确认 `serve.log` 继续出现重连/退避日志、进程仍在、计划任务存在、
     `bridge.token`/`install.json`/`bridge.exe` 未被删除；恢复后重新上线。
4. **dash 删卡触发自卸载**
   - 在 dash 设备页删除该 Windows 设备（如提示会话未排空，先结束会话或确认强制
     删除）。
   - 立即查看 `C:\ProgramData\bridge\serve.log`：应出现
     `registration permanently rejected` 与自卸载日志，随后不再出现新的重连
     记录；`Get-Process bridge` 无该进程。
   - 等待约 3 秒后确认：
     - `Get-ScheduledTask -TaskName bridge-serve` 报不存在；
     - `C:\ProgramData\bridge\bridge.token`、`install.json`、`serve.cmd`、
       `bridge.exe` 均不存在；
     - **`C:\ProgramData\bridge\serve.log` 仍存在**且包含上述日志；
     - 安装目录未被递归删除（日志保留）。
5. **重启兜底验收**
   - 若 `bridge.exe` 在步骤 4 因占用未立即消失，重启 Windows 一次；确认重启后
     `bridge.exe` 已被删除、计划任务不存在、不会自动重连，且 `serve.log` 仍在。
   - 若进程被 Job Object/权限策略阻止 detached helper，也应满足重启后二进制
     消失。
6. **重新注册与幂等验收**
   - 在 dash 重新生成该设备的注册码，重新运行安装器：应正常上线、可执行命令。
   - 再次删除该设备，确认第二次自卸载同样生效且无残留任务/token；验证清理
     幂等。
7. **记录留档**
   - 记录 Windows 版本（`winver`）、PowerShell 版本、Node/pi 版本、代理/防火墙
     设置、升级前后的 relay/exe 版本、`serve.log` 关键行（删卡前后各一段）、
     计划任务/文件清单检查结果，回填发布记录。验收期间保留 `serve.log` 作为
     证据，不手工删除。

## 6. 新问题

无。

## 7. 边界与回滚

- 本 lane 未推 `beta`/`main`，未部署、未重启任何服务、未改生产配置；仅推送
  本分支供 keeper 审核合并。
- 分支未合入/未部署即无生产影响；如需回滚，回退对应提交/merge 即可。若已
  部署新 relay 但未升级执行端，旧执行端仍保持原有退避重连行为；若已部署新
  执行端但 relay 未升级，则收不到 `ERR` 码，仍按旧行为退避，不会误删。
