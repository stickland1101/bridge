# relay STREAM-DROP 复测：DROP/h 口径与 close_fin 残留

- lane：`fix/relay-drop-recheck-20261221`
- marker：`RELAY-DROP-RECHECK-DONE`
- 仓库：`bridge`；基线 `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`（本地 shallow clone，单提交，不做祖先关系判断）
- 结论：**PASS（纯调查 + 文档修订，无生产代码改动）**。DROP/h 的计数口径可自洽；`close_fin` 没有跨注册残留，剩余的是旧执行端兼容噪音与部署落差，不是 relay 状态泄漏。

## 0. Gate0 / 隔离

| 项 | 实测 |
|---|---|
| hostname | `2211e8101c33`（12 位 hex 只作弱证据；不是控制面 `hcss-ecs-47d5`） |
| pwd / `/work` | `/tmp`；`/work` 存在 |
| 磁盘 | `overlay 108G 1.5G 107G 2% /`（>20G） |
| 隔离目录 | `/work/bridge-lane-relay-drop-recheck-done-0333`（独立 clone，未用共享 checkout） |
| 会话目录 | `/tmp/lane-relay-drop-recheck-done-0333/` |
| clone | 本地 clone 后把 `origin` 设为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`insteadOf` 已由环境配置，未匿名克隆私仓，未回显凭据 |

## 1. 文档可用性

任务指定的 `executor-bridge-ui.md` 在 `/work` 与本 clone 中不存在（全盘 `find` 无结果）。
仓内相近文件只有 `reports/bridge-executor-ui-20261214.md`，内容是 dash 执行端安装配置 UI，
与 relay STREAM-DROP 无关。因此本节改用真正相关的文档与代码：
`docs/relay-groups.md` §9、`reports/relay-streamdrop-rootcause-20261216.md`、
`reports/relay-streamdrop-rootcause-20261220.md`、`reports/relay-streamdrop-root-20261218.md`。

## 2. DROP/h 口径核查

代码事实（`internal/relay/relay.go`）：

- `StreamDropStats{Total,ByClass,LogSuppressed,LastAt}`（约 :206）由 `noteStreamDrop`
  （约 :2073）在**每次**判定为 drop 时累加；日志抑制只增加 `LogSuppressed`，
  不影响 `Total`/`ByClass`。
- `/v1/stats`（`StatsView.StreamDrops`，约 :1907）与 `relay-status.json`
  （`relayctl.StreamDropStats`）字段同形，dash 原样透传。
- `remote-rst` 是唯一可抑制类别（5 分钟/backend）；`tunnel-closed`、
  `local-overflow`、`local-abort`、`remote-reset` 等逐条可见。

口径结论：

1. **DROP/h 必须用计数快照差**：`Δstream_drops.total / Δ小时`，或用 `by_class`
   拆分；不能用 `RELAY-STREAM-DROP` 日志行数估算（旧端 `remote-rst` 被限频）。
2. 4h 日志基线 `727-916` 等价于 **约 182-229 行/小时**，它是日志行口径，
   不是计数口径，只用于和旧基线对比。
3. **跨重启不可直接算**：计数随 relay 重启清零，而 `last_at` 只是最近一次
   drop 时间，不是进程起点；`/v1/stats` 当前没有 `uptime_s`。跨重启需先留
   快照，或退回日志基线。回测脚本在 `total < 日志行数` 时会 WARN。
4. 现网绝对值**未测**：本环境没有生产 stats/日志/终端，不做臆测。仓内已归档
   的最近参考是 20261219 调查里的 04:09–04:30 共 67 条（约 191/h，21 分钟窗）
   与更早的 145 条/分钟事故（约 8700/h）；两者都不是本次实测。

## 3. close_fin 残留核查

代码事实：

- 注册首帧 `registerMsg.CloseFIN`（`close_fin`，约 :1495）写入 `agent.closeFIN`
  （约 :1715），`REGISTER OK` 日志带 `close_fin=%v`（约 :1766）。
- `/v1/agents` 的 `AgentView.CloseFIN`（约 :1827）读取**当前** agent（约 :1845）。
- 同名重注册/租约轮换时，若接受新隧道，新 `agent` 由新注册帧构造；若走
  `dedupe`/`noop`，保留的是仍然健康的旧隧道，能力位描述该旧隧道，不存在
  “新连接的能力写到旧隧道”或反之。`commitRegister`（`internal/relay/fencing.go:118`）
  原子换表，旧隧道进 `detached` drain。

结论：

- **无跨注册残留**：`close_fin` 是每条隧道注册时的能力位，随隧道生命周期结束。
- `close_fin=false` 是**旧执行端**：正常关流仍只发 RST，relay 按
  `class=remote-rst` 兼容计数（日志限频、计数不限），升级完成前 DROP/h 不会归零。
- `close_fin=true` 的对端仍发 RST 时记 `class=remote-reset`（真异常，逐条可见）。
- `Stream.Close()` 仍发 FIN 后补一帧兼容 RST（`internal/tunnel/tunnel.go` 约 :982）。
  新对端先处理 FIN 并移除流，随后 RST 因 id 不存在被忽略；旧对端忽略 FIN、靠 RST
  清流表。因此这不是计数残留，而是滚动升级兼容设计。
- 部署落差：`reports/relay-streamdrop-root-20261218.md` 曾记录部署基线
  `origin/main b4ce142` 缺 close_fin 分类。本次 HEAD `d7847e4` 已包含该分类
  （代码与定向测试均在），源码级落差已闭合；现网是否运行此 sha **UNKNOWN**。

## 4. 证据命令与结果原文

相关包全量：

```
$ go test ./internal/relay -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/relay	2.742s
```

close_fin / DROP 分类定向（5 个顶层用例）：

```
$ go test ./internal/relay -run '^(TestCloseFINPeerNormalCloseIsNotDropAndExposed|TestCloseFINAwareResetClassification|TestDialAdvertisesCloseFINAndNormalRequestsNoDrop|TestStreamDropClassMapping|TestStreamDropClassForPeerFINCapability)$' -count=1 -v
--- PASS: TestCloseFINPeerNormalCloseIsNotDropAndExposed (0.22s)
--- PASS: TestCloseFINAwareResetClassification (0.00s)
    --- PASS: TestCloseFINAwareResetClassification/legacy-rst (0.00s)
    --- PASS: TestCloseFINAwareResetClassification/fin-peer-rst (0.00s)
--- PASS: TestDialAdvertisesCloseFINAndNormalRequestsNoDrop (0.22s)
--- PASS: TestStreamDropClassMapping (0.00s)
--- PASS: TestStreamDropClassForPeerFINCapability (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/relay	0.466s
```

隧道终止原因：

```
$ go test ./internal/tunnel -run 'TestStreamTerm' -count=1 -v
--- PASS: TestStreamTermReasons (0.03s)
PASS
ok  	github.com/stickland1101/bridge/internal/tunnel	0.046s
```

回测脚本自检：

```
$ python3 scripts/relay-streamdrop-backtest.py selftest
SELFTEST=PASS
```

真实进程复测（`scripts/relay-stream-drop-root2-smoke.sh`：真编译并启动
`bridge relay` + `bridge serve`，真实隧道注册、真实 TCP/HTTP，在途请求时删除
动态后端）：

```
$ bash scripts/relay-stream-drop-root2-smoke.sh
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_RC=0
```

## 5. 修改与冒烟

- 修改：仅 `docs/relay-groups.md` §9（新增 §9.1 DROP/h 口径、§9.2 close_fin 残留
  排查），以及本报告。**无 Go/脚本代码改动。**
- 冒烟：纯文档/调查，**无“修改模块”冒烟**。上面第 4 节的 real relay+serve 复测
  是对现有 HEAD 行为的额外证据，不是对本次修改的冒烟（本次修改只有文档）。

## 6. 新问题

- **无阻塞性新问题。**
- 观察（非缺陷）：`/v1/stats` 没有进程启动时间/`uptime_s`，跨重启的 DROP/h 只能
  靠快照或日志基线；若要严格按小时归一，需另加字段（本次未改代码）。
- 观察（非缺陷）：旧执行端 `close_fin=false` 期间 `remote-rst` 计数仍会增长；
  这是兼容语义，消除手段是升级执行端，不是放宽分类。
- 文档缺口：任务引用的 `executor-bridge-ui.md` 不在本仓/本工作区；若它是别的仓的
  文档，需要在派单里给出仓库或路径。
