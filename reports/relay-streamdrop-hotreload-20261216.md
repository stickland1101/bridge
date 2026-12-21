# relay STREAM-DROP 热加载回测准备（2026-12-16）

- lane：`lane-relayhot0833`（任务 `ef3b03c2`）
- 分支：`fix/relay-streamdrop-hotreload-20261216`（只推此分支；不推 `beta`/`main`）
- 初始 clone 基线：`bridge` `beta` @ `ad49480697706b20f1150f2c763bb04e6232259e`（= `ad49480`）；`main` 仍是 `ad49480`
- 推送前基线：`beta` 已前进到 `86a7669d985dc0d249612ce12863545ff44f8296`（`MERGE-BRIDGE-BETA2-0848-DONE`，含 keeper snapshot / 容器内存等 8 个提交）；分支用合并提交带入该基线（不使用 force-push）
- 前置修复：`e1aedd0397198d23cb7aec2b5215815c001ebe5b`（`fix/relay-streamdrop-rootcause-20261216`）仍是 `86a7669` 的祖先
- marker：`RELAY-STREAMDROP-HOTRELOAD-0833-DONE`
- 范围：查清 STREAM-DROP 计数口径与 `backends.json` 热加载路径；补可观测计数/回测脚本/验收判据；修能修的残余问题。**未部署、未重启容器、未改生产配置、未推 beta/main。**
- 隔离：`/work/bridge-lane-relayhot0833`；临时文件仅 `/tmp/lane-relayhot0833/`。未触碰 `/work/bridge` 和 `/work/bridge-lane-mergebridge0833`。

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| `hostname` | `d2f8bf67c15b`（12 位 hex，**不能单独证明沙箱**，仅记录） |
| 是否控制面 `hcss-ecs-47d5` | 否 ✅ |
| `/work` | 存在，`drwxr-xr-x 12 root root` ✅ |
| 目标仓可达 | `/work/bridge` 不是有效 checkout（仅 `.pi` 配置）；按 Gate0 用 capability 凭据 clone 到隔离目录成功 ✅ |
| `df -BG /work` | overlay 108G，可用 **105G**（≥20G）✅ |
| 凭据租约 | `BRIDGE_CRED_ID=23e5ad1238c5`，`BRIDGE_CRED_LANE=ef3b03c2`，`BRIDGE_CRED_EXPIRES=2026-12-16T01:51:25Z`；推分支在此前完成 ✅ |

Gate0 通过：非控制面主机、`/work` 存在、目标仓经 capability clone 可达、磁盘充足。

## 1. 隔离 clone 与基线核验

```text
git clone --filter=blob:none --branch beta --single-branch <cred-url>/stickland1101/bridge.git \
  /work/bridge-lane-relayhot0833
```

- clone 后 HEAD：`ad49480`，`beta...origin/beta` 干净；本 lane 代码提交为 `b3c3909`。
- 开发期间 `beta` 被其他 lane 前进到 `86a7669`（01:05Z，含 `2bdbe46` keeper
  snapshot 等 8 个提交）；推送前用单分支 `tree:0` fetch 复核，并以合并提交
  把 `86a7669` 带入分支（远端分支保护不接受 force-push；合并后正常
  fast-forward 推送）。冲突只在 `Makefile`、`cmd/bridge/relay.go`、
  `internal/relay/relay.go` 的相邻改动，已手动合并（保留 beta 的 buffer/env
  选项 + 本 lane 的计数注入）。
- `git ls-remote` 初始核验：`beta` = `main` = `ad49480`；目标分支
  `fix/relay-streamdrop-hotreload-20261216` 推送前不存在（符合预期）。
- 远端另有 `fix/relay-streamdrop-rootcause-20261216`（`e1aedd0`）与
  `fix/keeper-snapshot-integration-20261216`（`2bdbe46`）；未改动它们。
- `git merge-base --is-ancestor e1aedd0 HEAD` 通过，确认根因修复仍在基线内。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`，未做批量 blob 比对。

## 2. 现状与残余问题

### 2.1 基线已有的根因修复（`e1aedd0`）

`reports/relay-streamdrop-rootcause-20261216.md` 记录并已由测试锁定：

- tunnel 的 `Stream.Close()` 不再恒发 RST，正常关闭发 FIN；
- relay 对 `TermRemoteClose` 静默收尾，不计数、不记日志；
- `streamDropClass` 新增 `remote-close` / `local-close` 可读分类；
- `remote-rst` 的 5 分钟限频只用于旧执行端滚动升级兼容；
- 真异常（`tunnel-closed` / `local-overflow` / `local-abort` /
  `accept-backlog` / `half-open-timeout`）逐条可见并计数。

### 2.2 残余可观测性缺口（本次修复）

修复后仍只有“限频后的日志行 + 进程内 `StreamDrops()`”：

1. `remote-rst` 日志每 backend 每 5 分钟最多一行，窗口内被吞的条数只在
   下一条日志的“此前 N 次未记录”后缀里出现；仅 grep 4h 日志无法区分
   “真降了”和“日志被抑制了”。
2. 没有 HTTP 端点或 `relay-status.json` 字段暴露真实累计计数；面板和
   回测脚本拿不到 `total` / `by_class` / `log_suppressed`。
3. `backends.json` 热加载（`BackendsFileSource`）只有日志和
   `LastError()`；没有“读文件失败 / 采纳 / 拒绝坏内容”的计数，也没有
   `updates` 观测面，enroll 后只能靠 `REGISTER` 成功间接判断。
4. 多 group 状态文件的 `GroupStatus` 没有热加载计数，无法证明新 backend
   是“免重启认出的”还是重启后重新加载的。

本次只修可观测面，不改 tunnel 行为，不改变既有日志限频语义。

## 3. 代码改动

| 文件 | 改动 |
| --- | --- |
| `internal/relay/relay.go` | 新增 `StreamDropStats{Total,ByClass,LogSuppressed,LastAt}`、`HotReloadStats{Syncs,Added,Removed,SourceUnavailable,LastSyncAt,LastChangeAt,LastAdded,LastRemoved}`；`noteStreamDrop(class)` 统一计数；`SyncBackends` 打点新增/移除/源不可用；新增只读 `GET /v1/stats`（`StatsView`），字段名与 relay-status 对齐；`Config` 新增 `BackendsFileStatsSource` |
| `internal/relay/backends_file.go` | 新增 `BackendsFileStats{Path,DebounceMS,Cached,Backends,Updates,Rejected,ReadErrors,Pending,PendingSince,LastUpdateAt,LastErrorAt,LastError}` 与 `Stats()`；读失败、坏配置、成功采纳三路径分别计数 |
| `cmd/bridge/relay.go` | `-backends-file` 模式把 `fileSource.Stats` 注入 `/v1/stats`；SIGHUP 提示同时提及 `-policy-dir/-backends-file` |
| `cmd/bridge/relaygroups.go` | `group.status()` 填充 `StreamDrops` / `HotReload`，写入 `relay-status.json` |
| `internal/relayctl/relayctl.go` | `GroupStatus` 新增同形 `stream_drops` / `hot_reload` 字段（`omitempty` 指针，向后兼容） |
| `internal/dash/relay.go` | `/api/state` / `/api/relay/groups` 透传两个新字段 |
| `scripts/relay-streamdrop-backtest.py` | 新增 `streamdrop` / `hotreload` / `selftest` 三个子命令；无第三方依赖 |
| `Makefile` | 新增 `test-relay-streamdrop-backtest` 自检目标 |
| `docs/relay-groups.md` | 第 9 节记录 `/v1/stats`、状态字段、回测命令与判据 |

### 3.1 计数语义

- `stream_drops.total`：每一次被判为 drop 的流，**不受日志限频影响**。
- `stream_drops.by_class`：按 class 拆分；`remote-rst` 只用于旧端兼容。
- `stream_drops.log_suppressed`：因 5 分钟窗口被吞掉的 `remote-rst` 日志条数。
- `hot_reload.syncs`：每次真正进入 `SyncBackends` 的轮次；包括 2s 轮询、
  SIGHUP、REGISTER 白名单未命中时的兜底同步。**它是“同步尝试”计数，
  不是定时器 tick 数**。
- `hot_reload.source_unavailable`：`BackendsSource` 返回 nil（目录/文件暂时
  不可读）的轮次；表示“保持现状”，不是“后端被删”。
- `hot_reload.last_added` / `last_removed`：最近一次实际变更的结果；
  `last_added` 为空表示最近一次变更不是新增。
- `backends_file.updates`：不同合法文件内容被采纳的版本数；同内容重复轮询
  不增长。`rejected` 是不同坏内容版本数；`read_errors` 是读文件失败次数
  （包含文件不存在的轮询失败，**不是故障事件数**）。

## 4. 验证

### 4.1 Go 测试

环境无系统 go，使用 lane 工具链 `/tmp/go-tool/bin/go`（go1.27.5 linux/amd64）。

```text
$ /tmp/go-tool/bin/go test ./... -count=1
# 全部包 ok（含 cmd/bridge、internal/relay、internal/relayctl、internal/dash）
# exit=0

$ /tmp/go-tool/bin/go test -race ./internal/relay ./internal/relayctl -count=1
ok  github.com/stickland1101/bridge/internal/relay  3.934s
ok  github.com/stickland1101/bridge/internal/relayctl  1.144s
# exit=0
```

新增/更新的关键测试：

- `TestStreamDropStatsSnapshotAndStatsEndpoint`：`/v1/stats` 的 total、
  by_class、log_suppressed、hot_reload.syncs/source_unavailable 与日志
  限频语义一致。
- `TestStreamDropTunnelClosedPerStream`：真异常逐条计数，且
  `tunnel-closed` 分项可读。
- `TestBackendsFileSourceStats`：缺失/采纳/同内容去重/坏内容拒绝/
  恢复后的 updates/rejected/read_errors/last_* 语义。
- `TestBackendsFileSourceAddRemoveWithoutRestart`：热加载新增/移除后
  `HotReloadStats` 的 added/removed/last_added/last_removed。
- `TestRelayGroupsCrossGroupBackendPortNotRebound`：`group.status()` 确实
  填充 `stream_drops`/`hot_reload`，且接管后有 `last_added=agent`。
- `internal/relayctl` 的 status 文件往返测试覆盖两个新字段。

`gofmt -l` 无输出；`git diff --check` 干净。

### 4.2 回测脚本自检与 fixture 实跑

```text
$ make test-relay-streamdrop-backtest
python3 scripts/relay-streamdrop-backtest.py selftest
SELFTEST=PASS
```

fixture 实跑（`/tmp/lane-relayhot0833/fixtures/`，非生产）：

- `streamdrop` 正常结果 exit=0（PASS），基线内 exit=2（WARN），
  超上限/计数不自洽 exit=1（FAIL）；
- 坏内容日志出现 `by_class` 缺失时 exit=1（malformed 保护）；
- `hotreload --require-new`：初始快照无 backend、0.3s 后状态出现且 PID
  不变 → PASS；初始已有该 backend → FAIL，明确提示无法证明是这次热加载。

### 4.3 未做的验证

- 未部署新镜像，未在真实 4h 窗口跑生产日志回测（分支未部署，supervisor
  在部署后执行第 5 节）。
- 未改生产 `backends.json` / 策略目录，未触发真实 enroll。
- 未推 `beta` / `main`，未重启任何容器。

## 5. 部署后验收步骤（supervisor）

前提：部署包含本分支的镜像，且 relay 进程在 4h 窗口内**不重启**（计数是
进程内累计，重启归零；脚本发现 `counter_total < log_lines` 会 WARN，但
不能自动还原因果）。

### 5.1 4h STREAM-DROP 行数对比

在控制面 `hcss-ecs-47d5` 按实际容器名执行：

```bash
# 1) 取最近 4h 日志（容器名以实际为准，compose 中为 bridge-relay）
docker logs --since 4h bridge-relay > /tmp/relay-4h.log

# 2) 优先用同进程的 /v1/stats；容器内 18881 是 relay group 端口
curl -s http://127.0.0.1:18881/v1/stats > /tmp/relay-stats.json
# 若宿主未发布端口：
# docker exec bridge-relay wget -qO- http://127.0.0.1:18881/v1/stats > /tmp/relay-stats.json

# 3) 回测
scripts/relay-streamdrop-backtest.py streamdrop \
  --log /tmp/relay-4h.log --stats /tmp/relay-stats.json --require-stats
```

判据：

| 结果 | 条件 |
| --- | --- |
| **PASS** | 4h 日志行数 **< 727**；`stream_drops.total == by_class 合计`；无 `class=` 缺失行；`remote-close`/`local-close` 计数与日志均为 0 |
| **WARN** | 行数仍在 **727-916** 区间（未证明改善）；或计数源缺失但日志口径正常 |
| **FAIL** | 行数 **> 916**；计数不自洽；出现正常关闭类别；`--require-stats` 下没有 `stream_drops` |

辅助口径：`log_suppressed > 0` 说明日志行数被低估，PASS 应以
`stream_drops.total` 和日志行数一起看，不能只看 grep 行数。

### 5.2 enroll 后免重启识别新 backend

enroll 写入 `backends.json`（或策略目录）**之前**启动观察：

```bash
# 多 group 用状态文件（一次看所有 group）；单 relay 也可直接 --source /v1/stats
scripts/relay-streamdrop-backtest.py hotreload \
  --source /home/collin/.local/state/bridge/relay-status.json \
  --backend windows-dev --timeout 30 --require-new
```

判据：

- 退出码 0：`backends` 中出现目标 backend；若 `backend_states` 有该条目，
  `listen` 必须为 true；relay PID 不变（脚本默认取初始快照 PID，变化即 FAIL）。
- `hot_reload.last_added` 包含该 backend，`hot_reload.added` 增长。
- 若状态文件不可用，可对单 group 用 `--source http://127.0.0.1:18881/v1/stats`。

### 5.3 面板/状态文件

```bash
# relay-status.json 每个 group 应含 stream_drops / hot_reload
docker exec bridge-relay cat /home/bridge/.local/state/bridge/relay-status.json \
  | python3 -m json.tool | grep -A8 -E 'stream_drops|hot_reload'

# dash API 应原样透传
curl -s http://127.0.0.1:8765/api/state | python3 -m json.tool \
  | grep -A8 -E 'stream_drops|hot_reload'
```

部署后如需确认 `backends.json` 源计数（仅 `-backends-file` 直配模式）：

```bash
curl -s http://127.0.0.1:18881/v1/stats | python3 -m json.tool | grep -A12 backends_file
```

### 5.4 回归

部署后除回测外，按既有发布流程跑相关 `go test` 或镜像 smoke；本 lane 的
`go test ./...` 已在合并 `86a7669` 后的分支上通过。

## 6. 逐项结论

| 项 | 结论 | 证据 |
| --- | --- | --- |
| Gate0 | **PASS** | 非控制面主机、`/work` 存在、可用 105G、capability clone 成功 |
| 查清 STREAM-DROP 计数口径 | **PASS** | 代码与根因报告一致；真实计数在内存，日志限频只影响可见性 |
| 查清 `backends.json` 热加载路径 | **PASS** | `BackendsFileSource` + `SyncBackends` + 2s 轮询/SIGHUP/REGISTER 兜底 |
| 可观测计数 | **PASS** | `/v1/stats` + relay-status `stream_drops`/`hot_reload` + dash 透传 |
| 回测脚本/判据 | **PASS** | `scripts/relay-streamdrop-backtest.py`，`make test-relay-streamdrop-backtest` |
| 残余根因 | **无可改代码根因** | `e1aedd0` 已在基线；本次只补观测面 |
| 相关 go test | **PASS** | `go test ./... -count=1`；`-race` relay/relayctl |
| 部署后 4h 回测 | **待 supervisor** | 分支未部署；步骤与判据见第 5 节 |
| 分支范围 | **PASS** | 代码提交 `b3c3909` + 合并 `86a7669`；推送仅 `fix/relay-streamdrop-hotreload-20261216`，不含 beta/main |

## 7. 新问题

1. **基线 727-916 行/4h 未在仓库内留档**：脚本默认值来自本次派单，仓库内
   没有该基线的采集时间、环境、relay 版本和日志过滤条件。supervisor 在
   部署后应优先用 `--baseline-min/--baseline-max` 显式传入经确认的基线，
   避免把不同环境/不同版本的数值当同一口径。
2. **计数是进程内累计，重启即归零**：本次没有加 `started_at` 字段。4h
   窗口内若 relay 重启，`stream_drops.total` 会小于日志行数；脚本会 WARN，
   但无法自动区分“重启”与“状态文件来自另一进程”。回测前需确认容器
   `StartedAt`/relay PID 在窗口内未变，或改用重启后的新窗口。
3. **`backends_file.read_errors` 不是故障事件数**：文件不存在时每轮轮询都
   会计一次；面板若直接告警会放大。建议只把它作为“源不可用”的斜率参考，
   告警口径仍用 `last_error` + 持续时间。
4. **`hot_reload.syncs` 包含所有触发源**：2s 轮询、SIGHUP、REGISTER 白名单
   兜底都会加一，不能当作“轮询定时器健康度”。判断进程是否在轮询应看
   `last_sync_at` 的增量。
5. **`/v1/stats` 免签**：与 `/v1/health`、`/v1/agents` 同级，暴露 PID、
   backend 名和只读计数，不含 token/流内容；这是既有设计取舍。对外部署
   仍建议在反代加 ACL，不要把管理端口直接暴露公网。
6. **`local-close` 的可读分类当前基本不可达**：`handleConn` 只对
   `TermRemoteClose` 静默，`TermLocalClose` 仍会进入计数路径；正常路径下
   `defer st.Close()` 发生在原因检查之后，所以实际不会产生计数。脚本把
   `local-close` 计数 >0 判 FAIL，作为未来回归护栏；若后续新增本端主动
   正常关闭路径，需要同步调整该判据，不能直接当成 bug。

## 8. Marker

`RELAY-STREAMDROP-HOTRELOAD-0833-DONE`
