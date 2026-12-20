# dash `session_reconcile` ByPool 读侧回测（DASH-BYPOOL-RECONCILE-DONE）

- 任务分支：`fix/dash-bypool-reconcile-20261221`
- 标记：`DASH-BYPOOL-RECONCILE-DONE`
- 基线：`beta` @ `35f54f942a0da601e52f87661ab10874d3ff97cf`（开工 `ls-remote`）
- 隔离仓库：`/work/bridge-bypool-0218`
- 会话临时目录：`/tmp/bridge-bypool-0218-sess/`
- 性质：**读侧回测报告 + 验收脚本，未改生产代码、未部署**。改动仅为新增报告与
  `scripts/acceptance-dash-bypool-readside-20261221.sh`。冒烟使用真实编译出的
  `bridge dash` 二进制、真实 `bridge db collect-dash` 与真实 `GET /api/state?full=1`。

## 0. Gate0（落点、仓库、凭据路径、磁盘）

| 检查 | 结果 |
| --- | --- |
| hostname | `8788ec2f0987`。**未单独用主机名证明沙箱**；同时正面核验 `/work/bridge` 为 git checkout、`/work` 存在且可写。 |
| `/work` / 磁盘 | `/work` 存在；`df -h /work` 显示 overlay 可用 **104G**（≥20G）。 |
| `/work/bridge` | 正面核验 `git rev-parse --is-inside-work-tree` = `true`，branch `main`。 |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 前缀，非匿名直连 GitHub）。 |
| insteadOf | `/tmp/.gitconfig` 已有 GitHub https/ssh、cnb https/ssh 四条 rewrite；隔离 clone 走 broker。 |
| 隔离目录 | `/work/bridge-bypool-0218`，`git clone --branch beta --single-branch` 后 HEAD = `35f54f94`、branch = `beta`；未在共享 `/work/bridge` 写入。 |

## 1. beta 是否已含 6494 ByPool 修复

### 1.1 `ls-remote` 与提交祖先

```text
$ git ls-remote origin refs/heads/beta refs/heads/main 'refs/heads/*bypool*' 'refs/heads/*ByPool*' 'refs/pull/6494/*' 'refs/pull/6504/*'
35f54f942a0da601e52f87661ab10874d3ff97cf	refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main
（无 bypool/ByPool 分支，无 pull/6494、pull/6504 伪引用）
```

```text
$ git merge-base --is-ancestor 372bb45 HEAD && echo bypool_fix_ancestor=yes
bypool_fix_ancestor=yes
$ git merge-base --is-ancestor 1bea42c HEAD && echo bp_merge_ancestor=yes
bp_merge_ancestor=yes
```

- `372bb45` `fix(dash): 对账源深拷贝保留 by_pool`：修复
  `cloneSessionReconciliation` 先把 `s.ByPool` 换成空 map 再 range 自身导致
  API/概览 `by_pool` 恒空的问题，并补 `TestCloneSessionReconciliationKeepsByPool`
  等测试。
- `1bea42c` `merge(beta): batch BP fix/dash-reconcile-bypool-20261219 (MERGE-BRIDGE-BATCH-BP)`：
  6494 修复已经 MERGE-BRIDGE-BATCH-BP 合入 beta。
- 仓库历史报告 `reports/merge-bridge-batch-bp-20261219.md` 与
  `reports/merge-bridge-batch-ct-20261220.md`（`7af0d2b`）亦确认 6494 ByPool
  已在 beta。

**结论：6494 修复已在 beta 现头，不需要重做代码修复；本 lane 按任务转为读侧逐池对账回测。**

## 2. 回测口径

- `session_reconcile.sources[session_registry]` 是事件流归并出的 live 逻辑会话口径，
  `by_pool` 应从 `SessionRegistry.LiveByPool` 透传；开启 `bridge.db` 读侧
  （`BRIDGE_DB_READ=sessions,events` + `-bridge-db ... -legacy-sqlite-reads`）后，
  registry 的 `Source=bridge.db`，事件来自 `events` 表。
- `session_reconcile.sources[relay_agents]` 来自 `relay-status.json`
  `groups[].agents` 求和；与 registry 单位不同，只做 **presence** 对账，**不相加**。
- 缺源语义：`status=no_data`、JSON 中省略 `count`/`by_pool`（不写 0），对应
  check 为 `degraded`，消息明确“缺源不按 0”。

回测 fixture：4 条逻辑 live 会话（colab 2、kaggle 1、local 1），每条含
shim `START`（仅有 trace）+ ACP `CONNECT`（带 backend/SID/同一 trace）+
`HEARTBEAT`；relay-status 两个 group，agents 合计 4。通过真实
`bridge db collect-dash -once` 写入 `bridge.db`。

## 3. 单元测试（模块 / 确切命令 / 结果原文）

```text
$ cd /work/bridge-bypool-0218
$ go test ./internal/dash -run 'TestCloneSessionReconciliationKeepsByPool|TestSessionReconciliationThreeSources|TestRefreshDataSourceEnvelopesMissingNoDataNotZero' -count=1 -v -timeout 180s
--- PASS: TestRefreshDataSourceEnvelopesMissingNoDataNotZero (0.02s)
--- PASS: TestSessionReconciliationThreeSources (0.00s)
--- PASS: TestCloneSessionReconciliationKeepsByPool (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.055s
```

全包回归：

```text
$ go test ./internal/dash ./internal/dashcollect ./internal/sessionlog -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/dash	18.698s
ok  	github.com/stickland1101/bridge/internal/dashcollect	2.962s
ok  	github.com/stickland1101/bridge/internal/sessionlog	0.167s
```

## 4. 冒烟（模块 + 确切命令 + 结果原文，已脱敏）

模块：`internal/dash`（`session_reconcile` / `/api/state?full=1` 读侧），
真实编译并启动 `bridge dash`，真实调用 dash HTTP 接口取 `by_pool` 原文。
无生产凭据，所有状态文件均在 `mktemp` 临时根目录且 `HOME` 重定向。

```text
$ cd /work/bridge-bypool-0218
$ bash scripts/acceptance-dash-bypool-readside-20261221.sh
```

### 4.1 正常读侧：ByPool 原文、relay 口径与 bridge.db rows

```text
$ go build -o /tmp/.pi/agent/sessions/tmp/dash-bypool-readside-GH3PLF/bridge ./cmd/bridge
build_rc=0
$ /tmp/.../bridge db collect-dash -once -json -db /tmp/.../fixture/bridge.db ...
collect_ok=true sessions_rows=8 events_rows=12
$ curl -fsS 'http://127.0.0.1:54789/api/state?full=1'
by_pool_raw={"colab": 2, "device": 0, "kaggle": 1, "local": 5}
session_registry={"status": "ok", "count": 8, "by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 5}, "detail": "event_live=8 stale_sids=0 source=bridge.db"}
relay_agents={"status": "ok", "count": 4, "detail": "groups=2 agents=4 stale=false"}
registry_vs_relay={"key": "registry_vs_relay", "left": "session_registry", "right": "relay_agents", "kind": "presence", "status": "ok", "left_count": 8, "right_count": 4, "message": "会话事件 registry=8 / Relay 执行端=4 存在性一致（口径不同，仅对账）"}
bridge_db_rows={"events": 12, "sessions": 8}
data_source_session_registry={"status": "ok", "observed": true, "detail": "source=bridge.db sessions=8 events=12"}
PASS: raw ByPool is non-empty, matches live_by_pool and sums to count; relay count=4; presence check ok
```

结论：`session_reconcile` 的 `by_pool` 在真实 HTTP 响应中**非空**，与
`session_registry.live_by_pool` 一致且各池之和等于 `count`；6494 修复生效。
relay agents 只做存在性对账（8 vs 4 不相加）；但这组数字同时暴露了 §5 的新问题
（同一批逻辑会话应为 4 条，不是 8 条）。

### 4.2 缺 bridge.db 源：no_data，非 0

```text
$ curl -fsS 'http://127.0.0.1:58331/api/state?full=1'
missing_db_session_registry_raw={"key": "session_registry", "label": "会话事件 registry", "status": "no_data", "unit": "live 会话", "scope": "sessions.jsonl 有界事件尾部 + shim 存活判断（逻辑会话；不含转录）", "detail": "sessions.jsonl 未配置或不存在"}
PASS: missing session_registry/bridge.db source is no_data with count/by_pool absent; no fake zero
```

同时 `data_sources` 的 `sessions` / `events` 域均为 `status=no_data`、
`observed=false`；`registry_vs_relay` 为 `degraded`，未把缺失当 0。

### 4.3 缺 relay-status 源：no_data，非 0

```text
$ curl -fsS 'http://127.0.0.1:59419/api/state?full=1'
missing_relay_raw={"key": "relay_agents", "label": "Relay 执行端", "status": "no_data", "unit": "relay agents", "scope": "relay-status.json groups[].agents（执行端注册口径，非会话槽；只做存在性对账，不相加）", "detail": "relay 状态文件尚未上报"}
PASS: missing relay source is no_data with count absent; by_pool still preserved; no fake zero
```

### 4.4 直读 sessions.jsonl vs 读 bridge.db 的逐池对照（新问题证据）

```text
$ curl -fsS 'http://127.0.0.1:55875/api/state?full=1'  # 直读 sessions.jsonl
direct_jsonl={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "detail": "event_live=4 stale_sids=0 source=/tmp/.../fixture/sessions.jsonl"}
bridge_db={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 5}, "count": 8, "detail": "event_live=8 stale_sids=0 source=bridge.db"}
KNOWN-ISSUE: bridge.db events read-side overcounts live sessions (sessionEventFromRow fills SID from row SessionID, splitting shim START from ACP CONNECT)
```

脚本默认返回 0（原始 ByPool 修复与缺源语义通过）；设 `STRICT_PARITY=1` 时在
parity 断言返回 1：

```text
$ STRICT_PARITY=1 bash scripts/acceptance-dash-bypool-readside-20261221.sh
...
KNOWN-ISSUE: bridge.db events read-side overcounts live sessions (...)
FAIL: STRICT_PARITY=1 and direct != bridge.db
strict_rc=1
```

## 5. 新问题（已 `lane_notify` milestone）

**bridge.db events 读侧会把同一条逻辑会话算成两条，导致 `by_pool` 与 registry count 虚高。**

- 位置：`internal/dash/unified_sources.go:558-560` `sessionEventFromRow`：
  ```go
  if se.SID == "" {
      se.SID = ev.SessionID
  }
  ```
- 来源链路：`internal/dashcollect/collect.go:702-706` 写事件行时把
  `SessionID: e.ID`（shim/acp 事件 ID），不是逻辑会话 SID；payload 里 shim
  `START` 事件本来没有 `sid`，只带 `trace`。读回 bridge.db 时，
  `sessionEventFromRow` 用行 `SessionID` 回填成 `se.SID`（例如 `colab-s1`），
  使 `LiveSessionsAt` 的 trace→SID 归并失效：`START` 归为
  `sid:colab-s1`，ACP `CONNECT` 归为 `sid:sid-colab-1`，同一条逻辑会话被算成两条。
- 实测影响：同一 fixture 直读 `sessions.jsonl` 为 4 条
  `{colab:2,kaggle:1,local:1}`，读 `bridge.db` 变成 8 条
  `{colab:2,kaggle:1,local:5}`；无 backend 的 shim 行全部落到 local，
  造成 `by_pool.local` 虚高、与 relay agents 的存在性对账掩盖计数偏差。
- 建议修复方向（本 lane 未改生产代码）：仅对没有 sessionlog payload / 需要
  行级 SID 兜底的异构事件用 `ev.SessionID` 填 `se.SID`；sessionlog payload
  缺 `sid` 时保持为空，让 `LiveSessionsAt` 按 trace 归并，并补直读与 DB 读
  一致的回归测试。
- 已即时发送 `lane_notify` milestone：lane `dash-bypool-reconcile-20261221`，
  external/trace `d34caa23`，seq `1`，路径
  `/home/collin/.local/state/bridge/lane-inbox/dash-bypool-reconcile-20261221/1-milestone-20261220T184505Z.json`。

## 6. 结算

- 6494 ByPool 修复已确认在 beta `35f54f9`，无需重复合并/改动。
- 真调用 dash `GET /api/state?full=1` 已取得 `by_pool` 原文；缺失源为
  `no_data` 且省略 `count`/`by_pool`，未按 0 处理。
- 发现并已 `lane_notify` 报告 1 个读侧新问题（bridge.db events adapter
  回填 SID 导致逻辑会话重复计数）；未在本 lane 修改生产代码、未部署。
- 本分支新增验收/回测脚本与报告，后续只推送本 lane 分支，不直推 main；
  为纯回测报告 lane，无生产代码变更。
