# 单进程多 relay group

## 1. 概念

一个 **relay group** 由三样东西组成：

1. 一条注册入口：`listen.relay`（执行端 `serve -connect` 连的端口）；
2. 验签密钥：`-policy-dir` 模式下每台设备可用自己的 `token_file`（relay 按
   注册名取密钥）；静态 `-backend` 模式仍共用一套 token；
3. 一组后端：每个执行端一个 `listen.backend` 端口。

一个 `bridge` 进程可以同时托管多个 group。group 之间不共享 token、allowed
表、后端端口或执行端注册表；停用一个 group 不会影响另一个 group 的在线会话
（除非整个进程退出）。

```
bridge executor relay -all
  ├─ group 18880  token=ecs.token    backend 19001  members=[agent]
  └─ group 18881  token=colab.token  backend 19002  members=[colab]
```

18882 是 leased 运行时组 B（kaggle/modelscope/generic），与常驻的 agent/colab
组同进程托管；2026-12-13 实况为三组同时在线（见第 6 节）。

## 2. 为什么这样做

- 合并的是**进程/容器**，不是**信任域**：agent 的稳定 token 与 colab 的轮换
  token 仍然各自一套；colab token 泄露不能注册成 `agent`。
- 保留两个 register 入口和两个公网 hostname（nginx / cloudflared）不变，
  迁移时不需要动执行端的 `tunnel` 配置。
- 一个 group 停用/启用只影响该 group；不会像“单 group 单 token”那样为了
  轮换一个 token 把主 relay 一起重启。

## 3. 控制文件与状态文件

默认路径（`BRIDGE_RELAY_CONTROL` / `BRIDGE_RELAY_STATUS` 可覆盖）：

```
~/.local/state/bridge/relay-control.json   面板写、relay 读（期望状态）
~/.local/state/bridge/relay-status.json    relay 写、面板读（实际状态）
```

控制文件：

```json
{
  "version": 1,
  "updated": 1795324901,
  "groups": {
    "18881": { "enabled": false, "reason": "maintenance", "updated": 1795324901 }
  }
}
```

- group id 当前就是 register 端口字符串（`"18880"`、`"18881"`）。
- 没有出现过的 group 默认 `enabled=true`。
- 文件缺失按空处理；文件损坏时 relay **保持当前状态**并记日志，不会因为
  一次半截编辑把所有 group 停掉。
- 写入是 flock + 原子替换（`internal/relayctl`）。

状态文件：

```json
{
  "version": 1,
  "pid": 12345,
  "updated": 1795324901,
  "groups": [
    {
      "id": "18881",
      "listen": "127.0.0.1:18881",
      "enabled": true,
      "agents": 1,
      "members": ["colab"],
      "backends": ["colab"],
      "updated": 1795324901
    }
  ]
}
```

relay 启动时写一次，之后每 5 秒刷新；启停变化会立即写。面板超过 30 秒没看到
心跳会标记“状态过期”。

## 4. 面板

dash 增加“Relay 域”页：

- 展示每个 group 的 id、listen、期望状态、实际状态、agent 数、成员；
- 管理员可以点“停用/启用”；
- 停用前前端二次确认，提示会断开该域已挂载的执行端。

API：

```
GET  /api/relay/groups          # 合并后的视图
POST /api/relay/groups          # {"id":"18881","enabled":false,"reason":"..."}
```

写接口与 `placement`/`kill` 一致：必须带 `X-Bridge-Dash: 1`；启用账号文件时
要求 admin 角色；所有操作写审计（action=`relay-group`）。

dash 启动参数：

```bash
bridge dash \
  -relay-control ~/.local/state/bridge/relay-control.json \
  -relay-status  ~/.local/state/bridge/relay-status.json
```

任一参数为空字符串即关闭该视图。

## 5. 停用语义

停用一个 group 时：

1. 立即拒绝该 group 的新注册（register HTTP 返回 503）；
2. 断开该 group 已挂载的执行端（隧道关闭，执行端按退避重连）；
3. 关闭该 group 的后端端口（`listen.backend`）；
4. **注册端点本身保持监听**，所以 `/v1/health` 仍能返回
   `{"ok":true,"enabled":false}`，面板/健康检查不会把“已停用”误判成“进程死了”。

启用时：允许注册、重开后端端口；执行端按自己的退避节奏重新挂上。正在跑的
会话在停用瞬间会被断开，这是“硬停用”的预期行为；如果只想停止接新活、让
已有会话跑完，应使用 colab 的 `bridge sched drain`，不要停 group。

## 6. 策略与迁移

合并模式要求 **主 relay 也走策略目录**。2026-11-28 C6 曾删除 agent.json 停用
agent 组（18880/19001，reports/closeout-small-items-20261128.md）；2026-12-13
控制面实况是同一进程托管 **18880(agent) + 18881(colab) + 18882(kaggle/leased
组 B)** 三组，canonical 重建规格（`deploy/watchdog/canonical/relay-rebuild-spec.json`）
按这三组期待健康端口。

canonical 的 `RELAY_HEALTH_PORTS` 与 `probes.health_urls` 只接受 18880/18881/
18882 的**升序子集且必须包含基线 colab 组 18881**（`18881`、`18880,18881`、
`18881,18882`、`18880,18881,18882`），health_urls 必须逐项对应；未知端口、
重复/乱序、缺 18881、端口与 URL 错位都会被守卫 `SPEC-REJECT`，没有通配/放宽。

下面这一段是**显式恢复 agent 组**的步骤（不是合并模式的前置条件）；恢复后
relay 会在该组注册成功时打 `WARN REGISTER agent 组` 提示核查（internal/relay/relay.go），
属预期行为，校验不变。若只跑部分组，把 canonical 规格的 `RELAY_HEALTH_PORTS`
与 `probes.health_urls` 一起改成对应子集（不要只改一处）：

```bash
cp deploy/executors/agent.json.example ~/.config/bridge/executors/agent.json
# 按实际 token 路径/roots/会话上限调整
bridge executor apply -dry-run
bridge executor apply
bridge executor check
```

迁移顺序（每一步都可回滚）：

1. 先创建 `agent.json`，`executor apply` 确认 `backends.json` 无意外变化；
2. 在备用端口/备用目录上跑 `executor relay -all`，验证两个 group 都能注册；
3. 停掉 `bridge-colab-relay` 容器，用合并容器替换 `bridge-relay`；
4. 验证 `ss -ltnp` 上 18880/18881 都由同一个 bridge 进程持有；
5. 面板“Relay 域”里停用/启用 colab group，确认 agent group 不受影响。

回滚：重新用 `executor relay -name colab` 拉一个独立 relay 容器/进程；主 relay
可以继续用合并模式（单 group）或旧的静态 `-backend` 模式。控制/状态文件可以
保留，不影响旧部署。

## 7. 边界与已知限制

- **group 集合热加载**：策略目录新增 `listen.relay` 端口时，运行中的 relay
  会在下一轮 reconcile 补建 group（坏/半写策略保持现有 group）；同一端口内
  新增/删除执行端与轮换 token 继续热加载。
- **单进程共享生死**：一个 Go runtime fatal/OOM 会同时影响所有 group。需要
  最强故障隔离时，仍应一个 group 一个进程。
- **同组每设备一把钥匙**：`-policy-dir` 模式下同一 group 允许不同
  `token_file`，relay 按注册名查对应策略取密钥；静态 `-backend` 模式仍只有
  一套 token。
- **静态 `bridge relay -backend ...` 模式不接入面板控制**：该路径保持原样；
  面板控制只覆盖 `bridge executor relay`（策略驱动）的 group。
- 控制文件损坏时 relay 在启动阶段按“全部启用”启动并记日志；运行期损坏则
  保持当前状态。修复/删除控制文件后下一轮轮询即可恢复。

## 8. 验收命令

```bash
# 两个 group 都在
curl -s http://127.0.0.1:18880/v1/agents
curl -s http://127.0.0.1:18881/v1/agents
curl -s http://127.0.0.1:18881/v1/health     # 应含 "enabled":true

# 面板停用 colab group
curl -s -X POST http://127.0.0.1:8765/api/relay/groups \
  -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"id":"18881","enabled":false,"reason":"test"}'

sleep 2
curl -s http://127.0.0.1:18881/v1/health     # "enabled":false
curl -s http://127.0.0.1:18881/v1/agents     # count=0
curl -s http://127.0.0.1:18880/v1/agents     # agent 仍在

# 重新启用
curl -s -X POST http://127.0.0.1:8765/api/relay/groups \
  -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"id":"18881","enabled":true,"reason":"test"}'
```

## 9. STREAM-DROP / 热加载回测可观测面

relay 的 `STREAM-DROP` 日志会按 backend 对 `remote-rst` 限频（5 分钟一行），
所以**日志行数不能单独当计数**。当前进程同时暴露真实累计值：

```bash
# 单 relay / group 都在这个只读端点里（与 /v1/health 同级，无鉴权）
curl -s http://127.0.0.1:18881/v1/stats | python3 -m json.tool
# stream_drops.total / by_class / log_suppressed
# hot_reload.syncs / added / removed / last_added / source_unavailable
# backends_file（仅 -backends-file 直配模式）
```

`relay-status.json` 的每个 group 也带同名的 `stream_drops` 与 `hot_reload`
字段（字段形状一致，dash `/api/state` 原样透传）。

### 9.1 DROP/h 口径

- **计数口径**：`stream_drops.total`（及 `by_class`）是进程内单调累计，不受
  日志限频影响。DROP/h 用两次快照的增量除以间隔小时数，不要用日志行数估算。
- **日志口径**：`remote-rst` 每 backend 5 分钟最多一行，被吞掉的条数进
  `log_suppressed`。4h 基线 727-916 行等价于约 182-229 行/小时，只用于与旧
  基线对比，不等于真实 DROP 数。
- **重启**：计数随 relay 重启清零；`last_at` 只是最近一次 DROP 时间，不是进程
  起点。跨重启算 DROP/h 要先在重启前留快照，或直接用日志基线。回测脚本在
  `stream_drops.total < 日志行数` 时会 WARN（窗口内可能重启过）。

### 9.2 close_fin 残留

`/v1/agents` 的每项带 `mux` 与 `close_fin`：

```bash
curl -s http://127.0.0.1:18881/v1/agents | python3 -c \
  'import json,sys; [print(a["name"], "mux=v%d" % a["mux"], "close_fin=%s" % a["close_fin"]) for a in json.load(sys.stdin)["agents"]]'
```

`close_fin=false` 是尚未升级的旧执行端：它正常关流仍只发 RST，relay 按
`class=remote-rst` 兼容计数（日志限频，计数不限），所以升级完成前 DROP/h
不会归零。`close_fin=true` 的对端若仍发 RST，记为 `class=remote-reset`
真异常，逐条可见、绝不抑制；`class=tunnel-closed` 是整条隧道死亡带走的
在途流。

回测工具：

```bash
# 4h 日志行数对比 727-916 行/4h 基线；同时核对计数、正常关闭类别与坏行
scripts/relay-streamdrop-backtest.py streamdrop \
  --log /tmp/relay-4h.log --stats http://127.0.0.1:18881/v1/stats --require-stats

# 观察 enroll 写入后新 backend 免重启出现；--require-new 要求初始快照没有它
scripts/relay-streamdrop-backtest.py hotreload \
  --source http://127.0.0.1:18881/v1/stats --backend windows-dev \
  --timeout 30 --require-new
```

判据：`streamdrop` 退出码 0=PASS（<727 行且计数自洽）、2=WARN（仍在
727-916 基线内，未证明改善）、1=FAIL；`hotreload` 退出码 0 要求后端出现且
relay PID 不变，否则说明是重启而不是热加载。工具自检：
`make test-relay-streamdrop-backtest`。
