# Windows exe 删卡/offboard 后自卸载修复报告（WINDOWS-EXE-SELF-UNINSTALL-DONE）

- 分支：`fix/windows-exe-self-uninstall-20261218`
- marker：`WINDOWS-EXE-SELF-UNINSTALL-DONE`
- 工作区：`/work/bridge-windows-exe-self-uninstall-20261218`
- 会话临时目录：`/tmp/lane-windows-exe-self-uninstall-20261218`
- 真机边界：本 lane 无 Windows 真机访问，Windows 原生服务/计划任务/自身文件
  删除与 detached helper 行为均标 **UNKNOWN**，需真机升级后验收。

## 1. 结论

真机残留问题「删卡/offboard 后 exe 退避重试未自卸载」的根因在 relay 停用组
路径：CLI `bridge executor offboard` 删除最后一份策略后会停用 relay group；
原 `handleRegister` 在检查白名单之前直接对 disabled group 回 HTTP 503，执行端
把它当瞬时故障继续无限退避，永远收不到 `ERR deregistered`，因此不会触发
`selfuninstall.Cleanup`。

本次单机制修复：

1. relay disabled group 收到 WebSocket 注册时先读注册首帧并核对当前策略真相源：
   - 真相源可读且不含该设备（offboard/删卡）：回 `ERR deregistered` 永久拒绝；
   - 策略仍存在（运维临时停组）：只普通断开、不发 `ERR`，保持瞬时重试语义；
   - 无真相源、真相源瞬时不可读（nil）、leased 动态组：保守维持原 503/断开语义。
2. 执行端既有退避停止逻辑收到该永久拒绝后停止重连并调用 `Cleanup` 一次、退出 0。
3. 自卸载收尾加固：detached PowerShell helper 增加 `CREATE_BREAKAWAY_FROM_JOB`
   优先（被 job 拒绝时回落普通 detached flags + 重启删除兜底），并在延迟清理
   脚本中补 `sc.exe stop/delete` 同名旧 SCM 服务（原 Go 侧立即删除保留）。

## 2. Gate0 与隔离

- 主机会话 hostname `f5d503d1d7cd`，非控制主机 `hcss-ecs-47d5`；
  已用 workspace_info/`/work`+clone 实证（非仅凭 12 位 hex hostname 判定沙箱）。
- `/work` 存在，`df` 可用约 104G（≥20G）。
- 克隆前核验 `git config --global --get-regexp '^url\.'`：存在 4 条 broker
  `insteadOf` rewrite；`credential.helper` 存在（仅报有无，未打印值）。
- 隔离目录 `/work/bridge-windows-exe-self-uninstall-20261218`，从 broker 克隆；
  未直推 main、未部署、未重启、未打印凭据。
- 旧分支核查：`origin/fix/windows-exe-self-uninstall-v3-20261216` 是 `main`
  祖先，核心 v3 修复（relay ERR、serve 清理、selfuninstall、既有单测）已合入
  main/beta；本次在其上补齐 offboard disabled-group 缺口。

## 3. FAIL_TO_PASS（修前失败原文，已脱敏）

修前新增测试并运行（仅本机 127.0.0.1 随机端口，无凭据）：

```text
--- FAIL: TestRegisterDisabledGroupOffboardIsPermanent (0.01s)
    register_permanent_test.go:275: read offboard ack: websocket: bad handshake
FAIL

2026/12/17 17:10:30 reverse: connected name=agent relay=ws://127.0.0.1:<port>/v1/tunnel/register mux=v2
2026/12/17 17:10:30 reverse: tunnel closed by relay (断联) err=websocket: close 1006 (abnormal closure): unexpected EOF
2026/12/17 17:10:30 reverse: reconnecting in 4.92s (failures=1)...
2026/12/17 17:10:35 reverse: register failed: dial ws://127.0.0.1:<port>/v1/tunnel/register: websocket: bad handshake (http 503)
2026/12/17 17:10:35 reverse: reconnecting in 8.46s (failures=2)...
--- FAIL: TestRunReverseOnlineThenOffboardDisabledGroupCleansUp (6.03s)
    serve_deregister_test.go:250: offboard 停用 relay group 后执行端仍在退避重试，未停止并清理
FAIL
```

修复后新增测试：

- `internal/relay`：
  `TestRegisterDisabledGroupOffboardIsPermanent`（offboard 停组回 `ERR deregistered`
  且 `Dial` 分类为 `ErrRegisterDeregistered`）、
  `TestRegisterDisabledGroupMaintenanceIsTransient`（临时停组不发永久拒绝）。
- `cmd/bridge`：
  `TestRunReverseOnlineThenOffboardDisabledGroupCleansUp`（在线后 offboard 停组：
  执行端停止退避、`cleanup` 恰 1 次、退出 0）。
- `internal/selfuninstall`：既有 `TestDeferredCleanupPreservesLogAndDirectory`
  补断言延迟脚本含服务停删 (`Get-Service`/`sc.exe stop/delete`) 且仍保留
  `serve.log`、不递归删除安装目录。

## 4. PASS_TO_PASS 回归

控制侧已跑：

```text
go test ./internal/relay ./internal/selfuninstall -count=1   # ok
go test ./cmd/bridge -count=1                                 # ok (36.054s)
```

覆盖既有永久拒绝/token 吊销/503 瞬时退避/信号退出/清理幂等与保留新注册/
保留日志和目录/热加载统计等；Windows 交叉编译 `internal/selfuninstall` 测试
二进制成功（`GOOS=windows GOARCH=amd64 go test -c`）。完整 `cmd/bridge`
Windows 交叉构建因环境下载模块超时未作为本次验证项。

## 5. 真机验收（UNKNOWN）

以下均未在本 lane 验证，标 **UNKNOWN**：

- Win10 4C8G 原生（非 WSL）执行 `offboard`/dash 删卡后：`bridge.exe` 停止
  重连、退出 0，计划任务与同名 SCM 服务被删除，`bridge.exe`/`serve.cmd`/
  `install.json`/`bridge.token` 被删除，`serve.log` 保留。
- Task Scheduler job 下 detached helper 是否成功 breakaway/完成文件删除；
  若被策略阻止，验证重启后 `MoveFileEx` 兜底删除 `bridge.exe`。
- 临时停用 relay group 不误卸载、网络抖动/5xx 不误卸载的真机回归。

## 6. 新问题

无。仅在 PC 侧发现并修复上述 offboard disabled-group 缺口；未新增部署/配置
变更，未触碰执行端目录/单元/勾选。

## 7. 自评

自写自测，证据等级最高 **C**（控制侧单测+交叉编译；真机 UNKNOWN）。

WINDOWS-EXE-SELF-UNINSTALL-DONE
