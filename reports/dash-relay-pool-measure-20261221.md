# dash: 三池 relay agents 可测可显 + 租约 live/生命周期分离

- 任务：7322 / `dash-bypool-verify3`
- 分支：`fix/dash-relay-pool-measure-20261221`
- Marker：`DASH-RELAY-POOL-MEASURE-DONE`
- 合并目标：`beta`（不是 `main`）

## 问题

1. `session_reconcile` 的 `relay_agents` 只有总数，没有按池拆分；三池 relay 台数无法从面板判断，且缺失与 0 容易混淆。
2. `lease_reconcile` 把 `bridge.db` 的生命周期行数（含 stopped/lost 历史）直接与 legacy 文件当前行数比较，也没有新鲜度；“DB lifecycle 8”很容易被读成“live 8”。

## 改动

- `internal/dash/session_reconcile.go`：`relay_agents` 增加 `by_pool`。仅当组成员/后端名都属于同一池时归属该组 `agents`；跨池或未知成员计入 `unattributed`，不猜拆。观测到的 0 保留为 0，未观测的池不出现。
- `internal/dash/lease_reconcile.go`：逐池增加 `live_rows`（可服务口径），并在顶层增加 `observed_at` / `age_s` / `stale`。有 live 数据时按 live 对账，`db_rows` 仍保留为生命周期快照；超过 5 分钟标记 stale。
- `internal/dashcollect/collect.go`：`DomainResult` 增加可选 `live_rows`（指针：未测到为 nil，不伪造 0），collect 输出同时给出 `rows` 与 `live_rows`。
- `internal/sched/colab.go` / `colab_pool.go`：导出并复用 `LeaseLive`（active/starting、未过期、非 draining/degraded），读侧不再自造规则。
- 先写失败测试：`TestSessionReconciliationRelayByPool`、`TestReconcileLeasePoolsSeparatesLifecycleFromLive`（实现前编译失败），再实现。

## 测试

```
go test ./internal/dash ./internal/dashcollect ./internal/sched -count=1
rc=0
```

`go test ./... -count=1` 除一个环境敏感用例 `cmd/acp-remote TestEnvPairsForSessionTmpFallback` 外全部通过；该用例在 `BRIDGE_SESSION_TMP` 已设置时与预期 fallback 冲突，`env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run TestEnvPairsForSessionTmpFallback` rc=0，与本分支改动无关。

## 真实启动 smoke

1) `collect-dash`（真实二进制、真实 SQLite 写入）：

```
/tmp/lane-79baa1fa/bridge db collect-dash -once -json -db $W/bridge.db \
  -backends $W/backends.json -leases $W/leases.json \
  -colab-lease $W/colab-lease-db.json -kaggle-lease $W/kaggle-lease.json \
  -modelscope-lease $W/modelscope-lease.json -modelscope-ai-lease $W/modelscope-ai-lease.json \
  -sessions $W/sessions.jsonl
rc=0  ->  "leases":{"rows":10,"live_rows":6,...}
```

`$W=/tmp/lane-79baa1fa/smoke`；DB 侧 colab 为 4 条 live + 4 条 stopped 历史。

2) 真实启动 `dash` 后 `curl /api/state?full=1`：

```
BRIDGE_DB_READ=leases /tmp/lane-79baa1fa/bridge dash -listen 127.0.0.1:44055 \
  -interval 1 -history 5 -procs 0 -agents=false -config $W/backends.json \
  -leases $W/leases.json -colab-lease $W/colab-lease.json \
  -kaggle-lease $W/kaggle-lease.json -modelscope-lease $W/modelscope-lease.json \
  -modelscope-ai-lease $W/modelscope-ai-lease.json -events-file $W/sessions.jsonl \
  -bridge-db $W/bridge.db -legacy-sqlite-reads -relay-status $W/relay-status.json \
  -state $W/state/dash-history-44055.jsonl -tasks "" -queue-state ""
curl -fsS "http://127.0.0.1:44055/api/state?full=1" -o $W/state.json
smoke_assert_rc=0
```

断言结果：

```
SMOKE-ASSERT-OK relay_count=4 by_pool=colab:2,kaggle:1,modelscope:1 lease_colab_lifecycle=8 live=4 age_s=23
lease_reconcile.status=ok pool=colab legacy=4 db_lifecycle=8 db_live=4
```

## 推送验证

`git push -u origin fix/dash-relay-pool-measure-20261221` rc=0；`git ls-remote origin refs/heads/fix/dash-relay-pool-measure-20261221` 的 head 与本分支一致。
