# Windows exe 自卸载分支冲突解开重推：交付报告（WINDOWS-EXE-SELFUNINSTALL-V2-0936-DONE）

- 分支：`fix/windows-exe-self-uninstall-v2-20261216`
- 基线：`beta=f8607c2`（`docs: record beta merge batch MERGE-BRIDGE-BETA4-0900-DONE`）
- 原始修复：`fix/windows-exe-self-uninstall-20261216 @8acda9f`
- lane_id：`lane-winexe0936`
- 隔离工作区：`/work/wt-lane-winexe0936`
- 临时/日志目录：`/tmp/lane-winexe0936/`
- marker：`WINDOWS-EXE-SELFUNINSTALL-V2-0936-DONE`

## 1. 结论与冲突解法

已以最新 `origin/beta=f8607c2` 为基线，将 `8acda9f` 的 Windows exe 删卡/吊销后
停止重连并自卸载变更完整 cherry-pick 到新分支；唯一冲突
`internal/relay/relay.go` 的 `Server` 字段区已按双方并存解决：

- beta 侧（`3768650` 引入）字段保留：`cfg`、`enabled`、`allowed`、`replay`、
  `upgrader`、`copyPool sync.Pool`。
- 修复侧字段保留：`backendsReady atomic.Bool` 及语义注释（真相源未就绪时注册
  拒绝保持瞬时语义）。
- 核对无遗漏：
  - 初始化：`s.copyPool.New` 使用 `cfg.CopyBufferSize`（beta 逻辑）；
    `cfg.BackendsSource == nil` 时 `s.backendsReady.Store(true)`（修复逻辑）。
  - 使用处：`copyBuf` 使用 `s.copyPool.Get/Put`；`SyncBackends` 读失败置
    `backendsReady=false`、读成功置 `true`；`handleRegister` 仅在
    `s.backendsReady.Load()` 时对白名单拒绝回 `ERR deregistered`（以及
    `auth.ErrSig` 回 `ERR unauthorized`）。
- 逐文件核对原分支清单：对 `8acda9f` 涉及的 12 个文件做差异核查，除
  `internal/relay/relay.go` 外其余 11 个文件均与 `8acda9f` 完全一致；
  `relay.go` 相对 `8acda9f` 仅有 beta 侧 85 行增量（72+/13-：`copyPool`、
  缓冲大小环境变量/旗标及 `s.copyBuf` 调整），本修复的 `backendsReady` 与
  永久拒绝逻辑全部保留。`git diff --check` 通过。

分支可直接进入下一 merge 批（已基于最新 beta 单分支重放，冲突已解，无需
再人工处理 `relay.go` 字段冲突）。只推本分支，未合 `beta`、未推 `main`；
未部署、未重启、未改生产配置。

## 2. Gate0 与隔离

```text
最终容器 hostname=39c866e48cb9（非控制面 hcss-ecs-47d5）
/work 存在且可写（隔离目录 /work/wt-lane-winexe0936）
df -h /work: 108G 总量，可用 105G（>20G）
目标仓可达：ls-remote beta=f8607c2、main=ad49480；修复分支 8acda9f 已取到
```

- 任务期间会话因网关错误迁移，原 checkout 不在磁盘后，按 Gate0 使用
  capability 凭据通过 `cred-git-helper` 重新 clone 私仓到隔离目录，未匿名克隆、
  未见/未读真实密钥值。
- clone/fetch 均使用 `--filter=tree:0` 单分支：clone 仅 beta，
  `git fetch --filter=tree:0 origin fix/windows-exe-self-uninstall-20261216:<ref>`
  单分支显式 refspec；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量
  blob 比对。
- 临时文件、Go cache、日志全部只写 `/tmp/lane-winexe0936/`。

## 3. 验证命令与结果

Go 1.27.5 linux/amd64，`GOCACHE`/`GOMODCACHE`/`GOTMPDIR`/`GOPATH` 均在
`/tmp/lane-winexe0936/`。

### 3.1 相关包测试（PASS，exit=0）

```bash
go test ./internal/selfuninstall ./internal/relay ./cmd/bridge -count=1
# ok  github.com/stickland1101/bridge/internal/selfuninstall  0.033s
# ok  github.com/stickland1101/bridge/internal/relay          3.223s
# ok  github.com/stickland1101/bridge/cmd/bridge              27.254s
```

日志：`/tmp/lane-winexe0936/test-focused.log`

### 3.2 relay 相关 race 测试（PASS，exit=0）

```bash
go test -race ./internal/selfuninstall ./internal/relay -count=1
# ok  github.com/stickland1101/bridge/internal/selfuninstall  1.117s
# ok  github.com/stickland1101/bridge/internal/relay          5.671s
```

日志：`/tmp/lane-winexe0936/test-race-relay.log`

### 3.3 Windows 交叉构建/vet（PASS，均 exit=0）

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
```

日志：`/tmp/lane-winexe0936/win-build-amd64.log`、
`/tmp/lane-winexe0936/win-build-arm64.log`、
`/tmp/lane-winexe0936/win-vet-amd64.log`（成功时无输出）。

边界：以上为 Linux 上的 Windows 交叉编译/vet 与 Linux 下 Go 测试/race，
未在真实 Windows 运行测试；上线前必须执行原报告 §5 真机验收。

## 4. 推送与 ls-remote 核头

仅推送 `fix/windows-exe-self-uninstall-v2-20261216` 到 origin，不合 beta、不推
main。推送后 `git ls-remote origin refs/heads/fix/windows-exe-self-uninstall-v2-20261216`
用于核对远端头与本地 HEAD 一致；远端 `beta`/`main` 保持 `f8607c2`/`ad49480`。

## 5. 真机验收步骤

沿用原报告 `reports/windows-exe-self-uninstall-20261216.md` §5「部署后真机验收
步骤」不变（先升级 relay、再升级 Windows 执行端；瞬时故障不误卸载；dash 删卡
触发自卸载；重启兜底；重新注册与幂等；记录留档）。本次未部署、未重启、未改
生产配置。

## 6. 新问题

无。（说明：会话迁移导致原隔离容器 checkout 丢失，已按 Gate0 重新 clone 并在
最终隔离目录完成全部验证，不影响分支产物与验收结论。）
