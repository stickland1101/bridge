# Windows exe 删卡/offboard 自卸载与 v3 冲突解开交付报告

- lane_id：`lane-winexe1248`
- 分支：`fix/windows-exe-self-uninstall-v3-20261216`
- 基线：`beta` @ `b4f5e35df0f87e5bedcb2dfdf59e978f9a5699c6`
  （本 lane 开始 `ls-remote` 为 `faf48f5eab15dfba517d26efcf10fd9574d11d06`，期间
  beta 前进到 `b4f5e35`；增量仅涉及 dash/backtest/mcp-relay/reports，不触达
  `internal/relay`、`cmd/bridge/serve.go`、`internal/selfuninstall` 与
  `docs/windows-serve.md`。已 fetch 最新 beta 并合入本分支后完成最终回测）
- 隔离 worktree：`/work/bridge-winexe1248-uniq`
- 临时/日志/Go cache：`/tmp/lane-winexe1248/`
- marker：`WINDOWS-EXE-SELFUNINSTALL-V3-1248-DONE`
- 约束：只推本分支；不直推 `main`、不 force、不部署、不重启、不改生产配置；
  exe 仅作为打包形式，未新增执行端目录/单元/勾选。

## 1. 结论

基于最新 beta 完成 v3 重做与冲突解开，落地 Windows `bridge.exe serve` 在删卡/offboard
永久拒绝（`ERR deregistered` / `ERR unauthorized`）后停止退避重连、执行本地自清理
（token/env/注册元数据/计划任务或服务/`serve.cmd`/`install.json`/`bridge.exe`，
保留 `serve.log` 与安装目录），并退出 0；正常在线、瞬时故障（网络断开、真相源不可用、
HTTP 4xx/5xx）仍保持退避重连且绝不清理。补两条回归测试：

- `internal/relay/register_permanent_test.go`：
  `TestHotReloadRemovalCoexistsWithPermanentRejectAndStats`
  （beta 热加载统计 `Syncs/Added/Removed/SourceUnavailable` 与修复侧
  `backendsReady` 永久拒绝共存；真相源 nil 时保持瞬时语义、不发 ERR，且
  `source_unavailable` 正常计数）。
- `cmd/bridge/serve_deregister_test.go`：
  `TestRunReverseOnlineThenOffboardCleansUp`
  （执行端先正常在线，删卡后 relay 移除后端并断开旧隧道，执行端重连收到永久
  拒绝后 cleanup 恰调用一次并退出 0，不再无限退避）。

## 2. Gate0 与隔离环境

- 当前容器 hostname：`cc61fe157537`（12 位 hex，不单独判沙箱；已正面核验）
- `/work` 存在可写（隔离 worktree 成功创建）；可用约 `108G`（>= 20G 阈值）
- `origin` 正面核验：
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （capability broker，目标仓 `stickland1101/bridge`）
- 凭据走 `cred-git-helper`（capability broker），未匿名克隆；fetch 使用显式
  refspec + `--filter=tree:0`，未做全量懒取回/批量 blob 比对
- 本 lane 多次遇会话迁移，worktree/tmp 丢失后按远端已推送分支 `35e586b`
  （修复+测试+merge `faf48f5`）恢复，再合入最新 beta `b4f5e35`；未重做或回退
  已完成修复

## 3. 与 beta 的冲突点及解法

修复源为 v2 `d1979e0` 中的 `befeee8`（WINDOWS-EXE-SELFUNINSTALL-0848-DONE，12 文件）。
v2 与 beta 的真实冲突在 `internal/relay/relay.go`，本分支在基于最新 beta 的
merge 中按如下方式保留两侧语义：

1. **`Server` 结构体字段并存**：保留 beta 侧 `cfg`、`started time.Time`、
   `enabled`、`allowed`、`replay`、`upgrader`、`copyPool sync.Pool` 等全部字段，
   同时加入修复侧 `backendsReady atomic.Bool`（含语义注释）。beta 后续的
   rate-log suppression 线性化提交 `274f4cf` 等经 merge 原样保留，无冲突。
2. **`SyncBackends` 的 `items == nil`（真相源读不到）分支**：保留 beta 侧
   `s.hotReload.sourceUnavailable.Add(1)` 计数与瞬时语义，同时追加
   `s.backendsReady.Store(false)`；同步成功/无真相源配置时按既有语义置 true。
   真相源不可用不会下发永久拒绝 `ERR`，只有真相源明确移除后端（删卡/offboard）
   才以 `ERR deregistered` 拒绝，避免把瞬时读取失败误判为设备删除。
3. 除上述两处外，`cmd/bridge/serve.go`（`runReverseWithCleanup` 收到永久拒绝
   sentinel 后调用 `selfuninstall.Cleanup` 一次并 `return 0`）、
   `internal/relay/dial.go`（`ErrRegisterDeregistered` /
   `ErrRegisterUnauthorized` 与 `ERR <code>` 解析）、`internal/selfuninstall/*`、
   `docs/windows-serve.md` 与既有测试随修复带入；未 cherry-pick v2 的报告提交。

## 4. 验证命令与结果

环境：`go version go1.27.5 linux/amd64`；Go cache 与日志在
`/tmp/lane-winexe1248/`；`GOMAXPROCS=2`。

### 4.1 relay 相关包测试（PASS）

```bash
go test ./internal/selfuninstall ./internal/relay ./cmd/bridge -count=1
# ok github.com/stickland1101/bridge/internal/selfuninstall
# ok github.com/stickland1101/bridge/internal/relay
# ok github.com/stickland1101/bridge/cmd/bridge
# TEST_EXIT=0
```

日志：`/tmp/lane-winexe1248/test-focused.log`

### 4.2 Linux 构建（PASS）

```bash
go build ./...
# BUILD_EXIT=0
```

日志：`/tmp/lane-winexe1248/build-linux.log`

### 4.3 Windows 交叉构建（PASS）

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
# WIN_BUILD_EXIT=0
```

日志：`/tmp/lane-winexe1248/build-win.log`

（仅交叉构建生产代码；Windows 目标下 `cmd/bridge` 测试文件已有
`syscall.Credential` 平台编译问题属既有 beta 问题，不影响 `go build ./...`。）

### 4.4 推送与分支头

本分支历史保留真实 merge（含 beta `b4f5e35` 与 fix/测试），使用 capability
凭据仅更新
`refs/heads/fix/windows-exe-self-uninstall-v3-20261216`，未推 `main`/`beta`。
旧远端头 `4036efd`；中间已验证 `35e586b`；本报告提交后最终头以
`git ls-remote origin refs/heads/fix/windows-exe-self-uninstall-v3-20261216`
核验记录为准。

## 5. 新问题

1. **capability broker 对 merge 分支推送返回 403（已绕过，不改历史/不 force）**：
   将含 beta 第二 parent 的 merge commit 推到已存在分支时，broker 返回
   `HTTP 403 {"code":"non-fast-forward","hint":"received pack cannot be verified;
   refusing the update"}`（`GIT_TRACE_CURL` 显示 `git push` 生成 thin pack，
   155 个 unresolved delta；broker 临时 mirror 只取旧分支 tip depth=1，
   `index-pack` 无法补齐外部 delta base/第二 parent）。已用不绕过权限的方式完成
   推送：本地用 `git pack-objects --stdout --revs --no-thin` 生成自包含 pack，
   再以 capability 凭据通过 `git-receive-pack` POST 发送显式 old->new 命令；
   broker 返回 `unpack ok` 与 `ok refs/heads/fix/...`。建议后续修复生产 broker
   的 thin-pack/merge ancestry 校验或升级镜像；本 lane 未改 broker 代码/配置。
2. **beta 在 lane 执行期间前进**：派发/初始 `ls-remote` 后 beta 从
   `faf48f5` 前进至 `b4f5e35`，已按最新远端头重新 fetch + merge；增量不涉及本
   分支相关代码。
3. **既有 Windows 测试编译问题（非本分支引入，未扩大处理）**：
   `cmd/bridge/relay_rebuild_deploy_test.go` 使用 `syscall.Credential`，在
   `GOOS=windows` 下编译测试会失败；不影响 Windows 生产二进制 `go build ./...`。
   沿用旧 v3 报告记录，建议另开任务用 build tag/平台 stub 修复。

## 6. 验收边界

仅推送本分支供合并到 beta；未直接推 `main`、未部署、未重启、未改控制面或生产配置。
Windows 真机行为（删卡/offboard 后停止重连并自卸载、瞬时故障不误删、重启兜底、
保留 `serve.log`/安装目录、重新注册幂等）需按 v2 报告 §5 在升级部署后验收。
