# RELAY-STREAM-DROP 根因复核（20261218b）

- Lane：`fix/relay-stream-drop-20261218b`
- Marker：`RELAY-STREAM-DROP-20261218B-DONE`
- 结论：**根因已被当前 `origin/beta` 既有修复覆盖，本支不修改生产代码；本支只提交复核报告，并附真实启动冒烟与同口径复测脚本用法。**
- 复核基线：`origin/beta = 78d64cf52c7926b8b34c5d60b1869fcdc143dc55`（本 lane 进行中由 `5960c7b` 前进到 AG 合批后的 `78d64cf`，已快进到新基线并重跑全部证据）；`origin/main = b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`（生产部署 `sha-b4ce142` 仍在此提交）。
- 单一根因机制：**lease 轮换/旧 lease 注册失效时，旧隧道被直接从 agents 表摘除并关闭，导致在途流全部以 `tunnel-closed` 收尾并被计为 `RELAY-STREAM-DROP`。** 修复机制是 `29f9579` 的“旧隧道标 retiring、进 detached、等在途 `Streams == 0` 后再关”（`retireAgent`）；`5f80401` 补齐 stale lease reject 同一行为。策略目录热加载（`98d4cd3` / `5912f9a`）不是杀流根因，而是保证动态 enroll 的后端/新 `listen.relay` 端口无需重启即可生效，避免旧进程根本不认识新后端。
- 生产 `sha-b4ce142` 仍同时缺少 beta 中的 `29f9579`、`5f80401`、`78d730d`、`98d4cd3`、`5912f9a` 等提交；**在把最新 beta 部署到生产并完成 4h 同口径复测前，不能口头宣称生产 142 次 STREAM-DROP 已归零。**

## Gate0 与隔离环境

- `hostname=44dbc3604083`（不是拦截主机名 `hcss-ecs-47d5`）。
- `/work` 存在且可写；`df -h /work`：`overlay 108G 4.3G 104G 4% /`（可用 104G >= 20G）。
- `/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree=true`），`origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- Git rewrite/helper 已核验存在：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/` 与 `git@github.com:`（`/tmp/.gitconfig` 内 `credential.helper=!cred-git-helper`，`/usr/local/bin/cred-git-helper` 存在）。所有 fetch/push 均走该 broker remote，无匿名直连私仓。
- 隔离 clone：`/tmp/lane-rstream-2303/bridge-streamdrop-2303`；会话临时目录 `/tmp/lane-rstream-2303/`。未在共享 `/work/bridge` 写入；共享 checkout 中观察到既有未跟踪 `.pi/mcp.json`，本 lane 未触碰。
- 过程中观察到其他 lane 进程（如 `/tmp/lane-qpr-2303` 的 go test）；本 lane 的端口全部随机分配、构建/状态/日志均在会话目录，避免共享端口与临时文件冲突。

## 远端祖先矩阵（本 lane 实跑）

`git ls-remote origin refs/heads/beta refs/heads/main` 与本 clone 对齐：

```text
78d64cf52c7926b8b34c5d60b1869fcdc143dc55	refs/heads/beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

`git rev-list --left-right --count origin/main...origin/beta`：

```text
0	248
```

关键提交逐条 ancestry（`git merge-base --is-ancestor <sha> <ref>`）：

| 提交 | 作用 | 在 `origin/beta` | 在 `origin/main` |
|---|---|---|---|
| `557f8255af33f01c384879a63cbea3a33a998176` | CloseFIN 正常关闭语义与 FIN/RST 分类根因修复 | YES | YES |
| `78d730da4b9a8e43005ff56e8d314ed5d8e6be12` | 按对端 `close_fin` 能力分类 RST | YES | NO |
| `5f80401fdb4490ea86db07540eedaf7f23735dce` | stale lease reject 失效旧注册并改为 drain | YES | NO |
| `29f957978d36a3a672535448431b32edd66b87e5` | lease 轮换旧隧道 drain 而非直接杀流 | YES | NO |
| `98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513` | 策略目录热加载后端与新 relay group | YES | NO |
| `5912f9a193a87bbf86e2e880f4d89aa60f0d656f` | 热加载后端/端口实现 | YES | NO |
| `b9558a1d14c7713a738d5271eb692c1cc1430547` | 6172 根因报告 | YES | NO |

因此生产 `sha-b4ce142` 的 STREAM-DROP 属于**部署版本缺少 beta 已合修复**，而不是当前 beta 仍存在未覆盖接缝。AF 合批已把 6172/6179 合入 beta（`63640c8`、`d862f9e`）；本 lane 未向 beta 重复合入，也未推 main。

## 接缝逐条证明

### 1. lease 轮换：从直接 close 改为 drain（核心单机制）

代码位置（当前 beta）：

- `internal/relay/fencing.go:118` `commitRegister`：发现同名旧 agent 时 `old.retiring.Store(true)`，把旧 agent 放入 `s.detached`，不直接关闭。
- `internal/relay/relay.go:1707-1723` 注册处理：新 lease 接管后，旧 agent 标记 `closed="lease-rotated"`，日志 `REGISTER-LEASE-ROTATE ... action=drain`，随后调用 `s.retireAgent(old)`（当时输出 `old_streams`）。
- `internal/relay/relay.go:1098-1134` `invalidateStaleLeaseRegistration`：旧 lease 失效时摘牌、进 detached、标 `retiring`，日志 `REGISTER lease invalidated ... reason=rotated action=drain`，调用 `retireAgent`。
- `internal/relay/relay.go:711-748` `retireAgent`：**不主动杀流**；轮询 `ag.mux.Err()` 和 `ag.mux.Stats().Streams`，等在途流自然归零后才 `closeDetached(ag, "replaced-drained")`。
- `internal/relay/relay.go:305` `closeDetached` 仅用于计划内回收（顶替 drain 完成后、后端删除、group 停用、进程退出）。

原失败验收（引用 6172 报告在父提交上的原文，rc=1）：

```text
TestLeaseRotationDrainsActiveOldTunnel:42 租约轮换直接关闭旧隧道，杀掉在途流
TestStaleLeaseRejectDrainsActiveTunnel:86 旧 lease 重试拒绝直接关闭旧隧道
```

本 lane 在当前 beta 上复跑通过原文（`go test -v`，rc=0）：

```text
=== RUN   TestLeaseRotationDrainsActiveOldTunnel
--- PASS: TestLeaseRotationDrainsActiveOldTunnel (0.20s)
=== RUN   TestStaleLeaseRejectDrainsActiveTunnel
--- PASS: TestStaleLeaseRejectDrainsActiveTunnel (0.20s)
```

### 2. FIN/RST 分类：正常结束不多报 drop

- `557f825` 已在 `origin/main` 和 beta：正常整关闭走 `TermRemoteClose`，`handleConn` 静默跳过、不计数；旧端兼容语义仍保留。
- `78d730d` 仅在 beta：`internal/relay/relay.go:2303` `streamDropClassForPeer` 按对端 `close_fin` 能力区分：声明 FIN 的对端发 RST 记异常，旧端 RST 保留 `remote-rst` 兼容语义；`internal/relay/dial.go:89` 新执行端声明 `CloseFIN: true`；`internal/relay/relay.go:1740` 注册日志带 `close_fin=...`。
- 实测通过原文（当前 beta，rc=0）：

```text
--- PASS: TestCloseFINPeerNormalCloseIsNotDropAndExposed (0.22s)
--- PASS: TestCloseFINAwareResetClassification (0.01s)
    --- PASS: TestCloseFINAwareResetClassification/legacy-rst (0.01s)
    --- PASS: TestCloseFINAwareResetClassification/fin-peer-rst (0.00s)
--- PASS: TestDialAdvertisesCloseFINAndNormalRequestsNoDrop (0.21s)
--- PASS: TestStreamDropClassMapping (0.00s)
--- PASS: TestStreamDropClassForPeerFINCapability (0.00s)
```

`close_fin` 能力缺失影响的是“如何分类/是否抑制”，不是 6172 中 `tunnel-closed` 的直接杀流；生产 `b4ce142` 同时缺少 6172 的 drain 修复和 6179 的热加载修复，故先按上述主机制归因。

### 3. 热点接缝：策略目录热加载（6179 / 98d4cd3）

代码位置（当前 beta）：

- `cmd/bridge/relaygroups.go:145-165`：策略目录模式一律按注册名取 token（`policyBackendsFor(dir, port, "")` + `TokenSourceFor`），不再因共享 `token_file` 过滤后端，也不再要求所有后端共用一个 `TokenSource`。
- `internal/executor/apply.go:243,272-292`：只有 `p.SourceDir == ""` 的静态 `-backend` 模式才禁止不同 token_file 共用 relay 端口；策略目录模式放行。
- `cmd/bridge/relaygroups.go:421-455` `relayGroupSet.reconcile` / `syncBackends`：刷新策略目录发现新 `listen.relay` 端口时热建 group；坏策略保持旧 group（`TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy` 验证）。
- `cmd/bridge/relay.go:1406-1429` 的 `/v1/agents`、`/v1/health`、`/v1/stats` 可观测后端与 `hot_reload`/`stream_drops`。

本 lane 在当前 beta 上复跑原文（`go test -v ./cmd/bridge -run ...`，rc=0）：

```text
--- PASS: TestRelayHotloadNewBackendFromEnroll (0.01s)
--- PASS: TestRelayGroupSetReconcileAddsEnrolledDevice (0.00s)
--- PASS: TestRelayGroupNewDeviceJoinsExistingGroupWithOwnToken (0.00s)
--- PASS: TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy (0.00s)
```

其中 `TestRelayHotloadNewBackendFromEnroll` 日志可见真实注册与移除后拒绝：

```text
REGISTER OK name=device-b remote=127.0.0.1:35884 mux=v2 close_fin=true
...
REGISTER reject name="device-b" not in backend list
```

### 4. 边界说明：策略删除/主动停用仍会关隧道（计划内）

`internal/relay/relay.go:692-705` 的 `detachBackend("backend-removed")` 会直接关闭被删策略对应的 agent；`closeAllWith("group-disabled")` 在组停用时也会关闭隧道。它们对应“策略被主动删除/禁用”的计划内语义，不是常规 lease 轮换；`offboard` 在删策略前会先 `ColabDrain` + `WaitSessions`（`cmd/bridge/executor_onboard.go:197-217`），超时才强制切断。若生产中通过手工删文件/停 group 来“轮换账号”，仍可能产生 `tunnel-closed` drop；应按 6172 的 lease 轮换路径或先走 offboard drain。本次 142 次 drop 的日志未提供 class/backends 对应关系，无法进一步排除运维手工操作，因此列为复测关注项而非本次已证根因。

## 验收命令与原文

### 包级测试（当前 beta `78d64cf`）

```sh
go test ./internal/relay ./internal/tunnel ./internal/executor ./cmd/bridge -count=1
```

原文（rc=0，日志 `/tmp/lane-rstream-2303/go-test-all-latestbeta.log`）：

```text
ok  	github.com/stickland1101/bridge/internal/relay	2.873s
ok  	github.com/stickland1101/bridge/internal/tunnel	4.942s
ok  	github.com/stickland1101/bridge/internal/executor	0.035s
ok  	github.com/stickland1101/bridge/cmd/bridge	57.059s
```

### 聚焦测试 + race（当前 beta）

```sh
go test -count=1 ./internal/relay -run 'TestLeaseRotationDrainsActiveOldTunnel|TestStaleLeaseRejectDrainsActiveTunnel|TestCloseFINPeerNormalCloseIsNotDropAndExposed|TestCloseFINAwareResetClassification|TestDialAdvertisesCloseFINAndNormalRequestsNoDrop|TestStreamDropClassMapping|TestStreamDropClassForPeerFINCapability'
go test -race -count=1 ./internal/relay -run '<同上>'
```

原文：

```text
ok  	github.com/stickland1101/bridge/internal/relay	0.856s    (focus_rc=0)
ok  	github.com/stickland1101/bridge/internal/relay	2.000s    (race_rc=0)
ok  	github.com/stickland1101/bridge/cmd/bridge	0.063s      (hotload_rc=0；-v 输出见上文 PASS 行)
```

### 回测脚本自检

```sh
python3 scripts/relay-streamdrop-backtest.py selftest
```

原文：`SELFTEST=PASS`（rc=0，日志 `/tmp/lane-rstream-2303/backtest-selftest-latestbeta.log`）。

## 真启动与接口冒烟（当前 beta 现编二进制）

> 说明：以下为本 lane 自己构建并真实启动的 relay 进程，不是引用前序报告；策略 fixture 用 `kind=resident`（`kind=colab` 在 beta 强制要求 `lease_file`，否则加载策略失败）。端口均随机分配；本机无生产 relay 可观测（`code.stickland.top` 的 `/v1/health` 返回 401、`/v1/agents` 404），故以隔离环境真启动 + 接口调用替代，生产 4h 数据仍需部署后按下方脚本采集。

构建与启动命令（`SM=/tmp/lane-rstream-2303/smoke`，本 lane 随机端口：主 group `relay=37829`、新 group `relay=52651`）：

```sh
go build -o "$SM/bridge" ./cmd/bridge
"$SM/bridge" executor relay -all -dir "$SM/policy" \
  -control "$SM/run/control.json" -status "$SM/run/status.json" \
  -bridge-db "$SM/run/bridge.db" -bridge-db-socket "" \
  -executor-events "$SM/run/events.jsonl" -executor-dead "$SM/run/dead.json" \
  -policy-refresh 1s
```

fixture：`policy/{colab-smoke,device-b}.json` 同属主 group（`listen.relay=37829`，各自独立 token 文件，backend 端口 34723/35301）；运行中把 `device-d.json`（同 group，backend 端口 44153）写入策略目录；再写入 `device-c.json`（新 group `listen.relay=52651`，backend 端口 52265）。`relay` PID 全程 `32832`。

接口与脚本原文（脱敏/截取关键 JSON，日志 `/tmp/lane-rstream-2303/smoke-latest.log`）：

```text
=== initial group (37829) ===
GET /v1/health -> {"agents":0,"enabled":true,"ok":true,"role":"relay"} HTTP 200
GET /v1/agents -> {"agents":[],"count":0,"dead":[],"enabled":true} HTTP 200
GET /v1/stats  -> {"ok":true,"role":"relay","pid":32832,"enabled":true,"agents":0,"backends":["colab-smoke","device-b"],"backend_states":[{"name":"colab-smoke","addr":"127.0.0.1:34723","listen":true},{"name":"device-b","addr":"127.0.0.1:35301","listen":true}],"stream_drops":{"total":0},"hot_reload":{"syncs":1,"added":2,"removed":0,"last_added":["colab-smoke","device-b"]}} HTTP 200

=== script streamdrop（0 行日志 + /v1/stats 计数器 0） ===
RELAY-STREAM-DROP 回测
  log:            /tmp/lane-rstream-2303/smoke/relay.log
  lines_4h:       0
  baseline:       727..916 行/4h
  classes:        {}
  malformed:      0
  counter_total:  0
  counter_class:  {}
  log_suppressed: 0
  last_drop_at:   0
  hot_reload:     syncs=1 added=2 removed=0 unavailable=0
  verdict:        PASS (0 行/4h < 基线下限 727)
streamdrop_rc=0

=== script hotreload --require-new（运行中写入 device-d 策略） ===
Relay 热加载回测
  backend:        device-d
  initial_present:False
  elapsed:        2.039s
  relay_pid:      32832 -> [32832]
  listen:         True
  source:         http://127.0.0.1:37829/v1/stats
  hot_reload:     syncs=3 added=3 removed=0 last_added=device-d
  verdict:        PASS（状态中出现 backend，且 PID 未变）
hotreload_rc=0

=== 同 group 热加载 device-d 后 ===
GET /v1/stats -> {"ok":true,"role":"relay","pid":32832,"enabled":true,"agents":0,"backends":["colab-smoke","device-b","device-d"],"backend_states":[{"name":"colab-smoke","addr":"127.0.0.1:34723","listen":true},{"name":"device-b","addr":"127.0.0.1:35301","listen":true},{"name":"device-d","addr":"127.0.0.1:44153","listen":true}],"stream_drops":{"total":0},"hot_reload":{"syncs":8,"added":3,"removed":0,"last_added":["device-d"]}} HTTP 200
status group -> {"pid":32832,"id":"37829","backends":["colab-smoke","device-b","device-d"],"stream_drops":{"total":0}}

=== 热加载新 relay group (52651) 后 ===
GET /v1/health -> {"agents":0,"enabled":true,"ok":true,"role":"relay"} HTTP 200
GET /v1/stats -> {"ok":true,"role":"relay","pid":32832,"enabled":true,"agents":0,"backends":["device-c"],"backend_states":[{"name":"device-c","addr":"127.0.0.1:52265","listen":true}],"stream_drops":{"total":0},"hot_reload":{"syncs":6,"added":1,"removed":0,"last_added":["device-c"]}} HTTP 200
status groups -> {"pid":32832,"groups":[{"id":"37829","backends":["colab-smoke","device-b","device-d"]},{"id":"52651","backends":["device-c"]}]}

relay log:
relay[37829] relay backend colab-smoke -> 127.0.0.1:34723（热加载）
relay[37829] relay backend device-b -> 127.0.0.1:35301（热加载）
relay[37829] 初始同步: +[colab-smoke device-b] -[]
relay[37829] group 就绪 listen=127.0.0.1:37829 backends=[colab-smoke device-b] enabled=true
relay[37829] relay backend device-d -> 127.0.0.1:44153（热加载）
relay[37829] 策略热加载: +[device-d] -[]
relay[52651] relay backend device-c -> 127.0.0.1:52265（热加载）
relay[52651] group 就绪 listen=127.0.0.1:52651 backends=[device-c] enabled=true
relay[52651] 新 group 已热加载（策略目录出现 listen.relay=52651，无需重启）
SMOKE_RC=0
```

## 同口径复测脚本（部署后执行）

脚本：`scripts/relay-streamdrop-backtest.py`（只读，无第三方依赖；两个子命令共用 `/v1/stats` 与 `relay-status.json` 的 `stream_drops`/`hot_reload`/`backend_states` 口径）。

1) 部署最新 beta 后，在控制面导出 4h relay 日志并核验计数：

```sh
docker logs --since 4h bridge-relay > /tmp/relay-4h.log
python3 scripts/relay-streamdrop-backtest.py streamdrop \
  --log /tmp/relay-4h.log \
  --stats http://127.0.0.1:18881/v1/stats \
  --require-stats
```

口径：4h 日志行数以 `727..916` 为基线；`<727` 且无格式错误/计数不一致 → rc=0 PASS；落在基线区间 → rc=2 WARN（未证明改善）；`>916` 或出现 `remote-close`/`local-close` drop 计数、`stream_drops.total != by_class 合计`、`--require-stats` 无计数 → rc=1 FAIL。脚本同时核对日志抑制累计与 `log_suppressed`、`last_drop_at`。

2) 验证新 enroll 后端/新 relay 组免重启热加载（在 enroll 写入策略前启动）：

```sh
python3 scripts/relay-streamdrop-backtest.py hotreload \
  --source http://127.0.0.1:18881/v1/stats \
  --backend <新后端名> --timeout 30 --require-new
```

口径：初始快照必须无该 backend（`--require-new`），随后状态出现且 `listen=true`、relay PID 未变为 PASS（rc=0）；PID 变化判 FAIL。若观察 `relay-status.json`，同样可直接传文件路径。

## 结论与剩余边界

- **结论**：本次要求的单机制根因已由 beta 的 `29f9579`（+ `5f80401`）覆盖；`78d730d` 修正 FIN/RST 分类，`98d4cd3`/`5912f9a` 修正策略目录热加载。生产 `b4ce142` 缺少这些提交，因此复测前的观察与“部署主分支缺修复”一致。本支无需改代码，已按要求推报告分支、附逐条证明、真启动冒烟和同口径脚本。
- **仍待生产验证**：本机无法读取生产 relay 的 `/v1/health`/`/v1/agents`/`/v1/stats`（broker 返回 401/404），因此无法在本报告里给出生产 4h 归零原文；部署最新 beta 后必须按上文脚本实跑一次。

## 新问题

1. **生产 142 次 drop 的具体后端名未能在代码/当前仓库定位**：`colab-e42`、`colab-a27`、`colab-c23` 在 `/work`、`/home/collin`、`/work/colab-lab` 及远端分支全量检索均无命中；`/work/colab-lab/harness/rotation_controller.py:1031` 的 `_backend_name(index)` 只生成 `colab-a..z/aa...`，不带十六进制后缀。说明这三个名字更可能来自生产独有的 `rotation.json`、手工/旧版生成器或尚未合入的命名逻辑；需要在部署机导出 `rotation.json` 与日志 `backend=`/`class=` 对照，才能逐名归因，当前不能把 142 次逐条绑定到某个账号。
2. **部署机观测入口**：`https://code.stickland.top/v1/health` 返回 401、`/v1/agents` 返回 404（根路径为 HTML），说明该 broker 入口不是 relay 数据面/或未开放；复测脚本需在控制面/容器网络内访问实际 relay 端口的 `/v1/stats`（或读取 `relay-status.json`）。
3. **策略删除/手工停 group 的残余风险**：`detachBackend("backend-removed")` 仍会立即关闭活动隧道（`internal/relay/relay.go:692-705`）；正常 `offboard` 会先 drain/等会话，但如果运维在轮换账号时直接 `rm` 策略文件或禁用 group，仍会产生 `tunnel-closed` STREAM-DROP。建议后续在操作手册/告警中明确“只走 lease 轮换或 offboard drain”，或在下一次改动中评估是否要为“删除策略”也接入 drain 宽限期。
4. **`kind=colab` 策略必须有 `lease_file`**：冒烟首次用 `kind=colab` 无 lease 被 `executor.LoadDir` 拒绝（`kind=colab 必须给 lease_file（否则调度器无法知道租约何时到期）`）；这是既有校验而非本次故障，但编写回测 fixture/演练时需用 `kind=resident` 或补租约文件。
5. **beta 在本 lane 期间继续前进**：`origin/beta` 从 `5960c7b` 前进到 AG 合批的 `78d64cf`（beta 相对 main 多 248 个提交，但本次 relay 生产语义未变）；本支已基于最新 `78d64cf` 核验，未重复合 beta。若后续 beta 继续前进，报告分支不携带生产代码，仅需按最新 base 阅读/复跑脚本。

`RELAY-STREAM-DROP-20261218B-DONE`
