# dash session_reconcile ByPool 恒空复现与回归夹具 — 2026-12-23

- Lane: `fix/dash-bypool-reconcile-20261223`
- Marker: `DASH-BYPOOL-RECONCILE-DONE`
- Repo: `bridge`
- Base: `origin/main` = `fd61be5`（包含 `origin/beta` = `56b7356`）
- Branch: `fix/dash-bypool-reconcile-20261223`（仅推此分支；未合 main/beta，未部署）
- 隔离仓：`/work/bridge-bypool-036bb97b`；会话临时目录：`/tmp/bridge-bypool-036bb97b`
- 结论：**根因修复已在基线中（`372bb45e`，经 `1bea42c` 合入）；本 lane 无新增生产代码改动。**
  新增多池会话输入夹具回归测试，复现旧深拷贝 bug 先失败、恢复基线实现后通过，并完成真实
  `bridge dash` API 冒烟。状态：**settled-pending-merge**。

## 0. Gate0

| 检查 | 证据 | 结果 |
| --- | --- | --- |
| 主机 | `hostname` = `9b9203ed0c36`；隔离仓存在可写 | PASS |
| `/work/bridge` | 是 git checkout（`main` @ `fd61be5`）；本 lane 写入只在隔离仓与 `/tmp` | PASS |
| remote / insteadOf | broker rewrite 到 `code.stickland.top`；隔离 clone 经 broker 拉取 | PASS |
| 磁盘 | `df -h /work /tmp`：overlay 108G，可用 105G（≥20G） | PASS |
| 凭据 | 仅 broker rewrite + `cred-git-helper`；本报告/日志无凭据值 | PASS |

## 1. 证据核查与根因现状

任务证据锚点 `internal/dash/session_reconcile.go:172-176` 对应旧
`cloneSessionReconciliation` 深拷贝 bug：先 `s.ByPool = make(...)`，随后遍历的
`range s.ByPool` 已是新空 map，导致 `count` 保留但 `by_pool` 恒空。当前基线已是修复写法
（先复制到局部 `byPool`，再赋回 `s.ByPool`）：

```text
$ git merge-base --is-ancestor 372bb45e HEAD; echo $?
0
$ git log -1 --format='%h %s' 372bb45e
372bb45 fix(dash): 对账源深拷贝保留 by_pool
$ git merge-base --is-ancestor 1bea42c HEAD; echo $?
0
$ git log -1 --format='%h %s' 1bea42c
1bea42c merge(beta): batch BP fix/dash-reconcile-bypool-20261219 (MERGE-BRIDGE-BATCH-BP)
```

相关前序修复也已在基线：`c6b614d`（sessionlog payload 不用事件行回填 SID）本身非
HEAD 祖先，但其 cherry-pick `e131487` 是 HEAD 祖先（`git merge-base --is-ancestor
e131487 HEAD` rc=0），`internal/dash/unified_sources.go` 已带对应注释与测试。
`PLAN.md` / `executor-bridge-ui.md` 仍不存在，属前序报告已记录的环境缺口，非本 lane 新问题。

## 2. 先失败复现（多池会话输入 ByPool 恒空）

新增夹具测试：`TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI`，从多池事件
（colab 2 / kaggle 1 / local 1，另含 device 0 值池）经 `buildSessionRegistry` →
`buildSessionReconciliation` → `cloneSessionReconciliation` → JSON 全链路断言 `by_pool`、
求和、freshness、relay `by_pool` 与缺失源 `no_data`。

先临时把 `cloneSessionReconciliation` 恢复为旧 bug 写法运行夹具（随后已恢复基线修复代码）：

```text
$ go test ./internal/dash -run '^TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI$' -count=1 -v
=== RUN   TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI
    session_reconcile_test.go:386: 多池 registry 源深拷贝后 device by_pool=0 (ok=false) 期望 0: map[]
--- FAIL: TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI (0.00s)
FAIL
FAIL_FIRST_RC=1
```

恢复基线修复实现后同一夹具通过：

```text
$ go test ./internal/dash -run '^TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI$' -count=1 -v
=== RUN   TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI
--- PASS: TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI (0.00s)
PASS
PASS_RC=0
```

## 3. 改动与登记面清单

| 面 | 登记内容 | 理由 |
| --- | --- | --- |
| 生产代码 | **无新增改动** | 根因修复 `372bb45e` 已在基线；SID 修复 `e131487` 已在基线，不重复改数据源/聚合。 |
| 回归测试 | `internal/dash/session_reconcile_test.go` 新增多池夹具 | 覆盖事件聚合→深拷贝→JSON，防止旧 bug 回归。 |
| 验收脚本 | 复用 `scripts/acceptance-dash-bypool-verify2-20261221.sh`、`verify3-20261221.sh` | 未修改；真实 `collect-dash` + dash HTTP 冒烟。 |
| registry/env 登记 | **无** | 未新增命令、flag、env、配置项或注册表项。 |
| 双写/schema/表 | **无** | 未改写入路径、DB schema、迁移、保留期或 `docs/lifecycle-registry.md`。 |
| 冲突面 | 仅 `internal/dash/session_reconcile_test.go` + 本报告 | 不碰生产文件，降低与在飞 dash 分支冲突。 |

## 4. 测试与全树构建

模块：`internal/dash`（session_reconcile / session_registry / unified_sources / relay 被动读）。

```text
$ cd /work/bridge-bypool-036bb97b
$ go test ./internal/dash -run 'TestCloneSessionReconciliationKeepsByPool|TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI|TestSessionReconciliationRelayByPool|TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg|TestSessionEventFromRowKeepsPayloadSIDForTraceMerge|TestRelaySessionFixturesNoTCPProbe' -count=1 -v -timeout 240s
--- PASS: TestRelaySessionFixturesNoTCPProbe (0.06s)  # normal/isolated/stale，relay 后端 TCP 探活=0
--- PASS: TestCloneSessionReconciliationKeepsByPool (0.00s)
--- PASS: TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI (0.00s)
--- PASS: TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg (0.02s)
--- PASS: TestSessionReconciliationRelayByPool (0.00s)
--- PASS: TestSessionEventFromRowKeepsPayloadSIDForTraceMerge (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.169s
TARGETED_RC=0
```

全树：

```text
$ go build ./... && echo BUILD_RC=0
BUILD_RC=0
$ go vet ./... && echo VET_RC=0
VET_RC=0
```

## 5. 冒烟（模块 + 确切命令 + 结果原文，无凭据需脱敏）

模块：`cmd/bridge` 真实二进制 + `internal/dash` + `internal/bridgedb`（DB 读路径）；
真实 `db import-relay` / `db collect-dash`、真实启动 `bridge dash`、真实
`GET /api/state?full=1`；临时 HOME/临时 DB，无生产路径、无凭据。

```text
$ cd /work/bridge-bypool-036bb97b
$ TMPDIR=/tmp/bridge-bypool-036bb97b bash scripts/acceptance-dash-bypool-verify2-20261221.sh
== build ==
$ go build -o .../bridge ./cmd/bridge
build_rc=0
collect_ok=true sessions_rows=8 events_rows=12
pool_watermark={"colab": [3, 1], "kaggle": [1, 1], "modelscope": [0, 0], "resident": [2, 1]}
overview_three_pool_relay={"colab": 3, "kaggle": 1, "local": 2}
reconcile_relay={"age_s": 2, "by_pool": {"colab": 3, "local": 1}, "count": 6, "status": "ok"}
transcripts={"detail": "live=4 fresh=4 settled=0 usage_only=0 stale_skipped=0 stale_session=0 archive_skipped=0 unreadable=0 deduped=0", "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "status": "ok"}
session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "transcript_added": null}
PASS: three-pool relay numbers sum to relay count; session_registry matches transcripts
missing_relay_pools={"colab": {"relay_agents": null, "relay_observed": null, "supply_status": "stale"}, ...}
missing_relay_source={"by_pool": null, "count": null, "detail": "relay 状态文件尚未上报", "status": "no_data"}
missing_registry_source={"by_pool": null, "count": null, "detail": "sessions.jsonl 未配置或不存在", "status": "no_data"}
PASS: missing relay is no_data and every unobserved pool omits relay_agents
PASS: missing session/transcript source is no_data with count/by_pool omitted
ALL PASS (three-pool relay/transcript parity + missing!=0)
VERIFY2_RC=0
```

```text
$ TMPDIR=/tmp/bridge-bypool-036bb97b bash scripts/acceptance-dash-bypool-verify3-20261221.sh
build_rc=0
collect_ok=true sessions_rows=8 events_rows=12
transcripts={"age_s": 2, "detail": "live=4 fresh=4 ...", "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "status": "ok"}
session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "transcript_added": null}
reconcile_registry={"age_s": 2, "by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "status": "ok"}
PASS: session_registry matches transcripts per pool (4 = 4; colab 2, kaggle 1, local 1)
missing_transcripts={"detail": "转录目录不存在: ...", "known": false, "live": 0, "live_by_pool": null, "status": "no_data"}
PASS: missing transcript dir is no_data with live_by_pool omitted
ALL PASS (by_pool parity + missing!=0)
VERIFY3_RC=0
```

零探活由上述真实二进制/单测链路共同覆盖：`TestRelaySessionFixturesNoTCPProbe` 断言
relay 后端 HTTP 计数为 0 且 `RelayBackendRequests=0`；`verify2` 中 dash 以
`BRIDGE_DB_READ=sessions,events` + `-legacy-sqlite-reads` 读 DB 并返回真实 API 数据。

## 6. 新问题

无新增问题。`PLAN.md` / `executor-bridge-ui.md` 缺失为既有环境缺口（前序
`reports/dash-bypool-empty-20261222.md`、`reports/relay-drop-recheck-20261221.md`
已记录），本 lane 无新 blocked/milestone 需要通知。

## 7. 结算

- 分支仅推送 `fix/dash-bypool-reconcile-20261223`，未推送 main/beta。
- 标记：`DASH-BYPOOL-RECONCILE-DONE`
- 状态：settled-pending-merge；push 后以 `git ls-remote` 自检分支头与标记提交一致。
