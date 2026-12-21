# MERGE-BRIDGE-BATCH-AM (2026-12-19)

- 目标：`beta`；lane 分支：`fix/merge-bridge-batch-am-20261219`
- Marker：`MERGE-BRIDGE-BATCH-AM-DONE`
- 隔离 worktree：`/tmp/bridge-merge-am-20261219-7f3a/wt`（会话临时目录
  `/tmp/bridge-merge-am-20261219-7f3a/`）
- Gate0：`hostname=b4d376242719`（非控制面 `hcss-ecs-47d5`），`/work` 存在，
  `/work/bridge` checkout 存在；`df /tmp` 可用 104G（>20G）。PASS，继续。
- 远端：`origin` 已经是 broker 路径
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  `insteadOf` GitHub/Cnb rewrite 已存在。未读任何真实密钥。

## 1. 源支核验（ls-remote 为准）与合并结果

| 源支 | ls-remote 头 | 期望 | 与 beta 关系 | 结果 |
|---|---|---|---|---|
| `fix/laneq-dispatch-sink-20261219` | `58bfdbfb6c5738a6762640677684a61f92bdc0ac` | `58bfdbf` | 非祖先，有独有提交 | **CONFLICT-SKIP**，保留 |
| `fix/laneq-auto-settle-20261219` | `cf9fd87f927a37c4c00394d0f926d4deade31e57` | `cf9fd87` | 非祖先，有独有提交 | **CONFLICT-SKIP**，保留 |
| `fix/cred-broker-healthz-20261218` | `02618568cddf3a5ef2684ed2ab63b9161b4d11dc` | `0261856` | beta 祖先 | **no-op 入清理清单，已删源支** |

名称差异：任务书写 `fix/cred-broker-healthz-20261217`，远端不存在该名；远端
`fix/cred-broker-healthz-20261218` 的头正是 `0261856`，按头为准处理。

合并尝试（`git merge --no-ff --no-edit <origin/源支>`）：

- dispatch-sink：`MERGE_RC=1`，冲突
  `cmd/acp-remote/migrate.go`、`cmd/acp-remote/migrate_preserve_source.go`、
  `cmd/bridge/laneq.go`；`git merge --abort` rc=0。
- auto-settle：`MERGE_RC=1`，冲突
  `cmd/acp-remote/migrate.go`、`cmd/acp-remote/migrate_preserve_source.go`；
  `git merge --abort` rc=0。

按要求不强解冲突。**没有任何源支合入 beta，因此未 push beta**；beta 头保持
`02131b5ae31a7be631fc058308fc516b7fe23599`。lane 分支已在早期 checkpoint 推送。
源支删除：`git push origin --delete fix/cred-broker-healthz-20261218` →
`- [deleted] ...`，`DELETE_RC=0`；两个冲突源支保留未删。

## 2. beta 头真实构建与测试（未合入也跑，目标头 02131b5）

```text
$ go build -o .../bridge ./cmd/bridge
BUILD_RC=0

$ go test ./internal/lanequeue ./internal/laneinbox ./internal/credtools ./internal/dash ./internal/credbroker -count=1
ok  github.com/stickland1101/bridge/internal/lanequeue   19.219s
ok  github.com/stickland1101/bridge/internal/laneinbox   0.032s
ok  github.com/stickland1101/bridge/internal/credtools   9.016s
ok  github.com/stickland1101/bridge/internal/dash        28.459s
ok  github.com/stickland1101/bridge/internal/credbroker  68.996s
TEST_RC=0

$ go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  40.485s
CMDBRIDGE_TEST_RC=0
```

## 3. 冒烟（真启动 / 真接口调用）

### laneq（beta 二进制）

临时 DB/ledger；fake dispatch HTTP 服务（`/v1/health` + `/dispatch`）；capacity=2。

```text
$ bridge laneq enqueue -db q.db -ledger ledger.jsonl -dispatch-id d-smoke-1 -agent pi -dir /tmp -prompt 'smoke first'
ticket: lq-20261218-db4bec1c1040a4a5
dispatch_id: d-smoke-1
state: queued
rc=0

$ bridge laneq serve -once -db q.db -ledger ledger.jsonl -dispatch-url http://127.0.0.1:57567/dispatch -config backends.json -inbox-root inbox -interval 1s
tick: dispatched=1 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
SERVE_RC=0

$ bridge laneq list -db q.db
lq-20261218-db4bec1c1040a4a5  dispatched  ... BACKEND=fake-remote ATT=1 DISPATCH_ID=d-smoke-1

dispatch 请求原文（节选）：
{"ticket_id":"lq-20261218-db4bec1c1040a4a5","dispatch_id":"d-smoke-1","agent_type":"pi","working_dir":"/tmp","backend":"fake-remote",...}
ledger：kind=started；kind=accepted external_id=ext-smoke-1

$ bridge laneq complete d-smoke-1 -db q.db -ledger ledger.jsonl -detail 'smoke complete'
completed: lq-20261218-db4bec1c1040a4a5 state=completed dispatch_id=d-smoke-1   rc=0

$ bridge laneq pause ...   → pause: paused=true reason=smoke      rc=0
$ bridge laneq resume ...  → resume: paused=false reason=-        rc=0
```

`LANEQ_SMOKE=PASS`。

### cred-broker（beta 二进制，真启动）

最小 loopback 配置（空 entries，无真实凭据）；`BRIDGE_DB`/`BRIDGE_STATE_DIR`/
`BRIDGE_CRED_EVENTS_SPOOL` 全部指向会话临时目录。

```text
$ cred-broker -config cred/broker.json
data plane on 127.0.0.1:18997 (entries=0)
admin plane on unix:/tmp/.../cred/admin.sock (0600)

$ curl -i http://127.0.0.1:18997/healthz
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json
{"ok":true}
CURL_DATA_RC=0

$ curl -i --unix-socket cred/admin.sock http://localhost/healthz
HTTP/1.1 200 OK
Content-Type: application/json
{"ok":true}
CURL_ADMIN_RC=0

kill → BROKER_STOP_RC=0
```

`CRED_BROKER_SMOKE=PASS`。

## 4. 新问题与残余风险

- 任务给的 cred 源支名 `...-20261217` 与远端实际 `...-20261218` 不一致（头一致，已按头处理）。
- 两个 laneq 源支与 beta 冲突，未合入；其 laneq/session-snapshot 功能仍只在各自分支上。
- beta 头未因本批变化，冒烟/测试结论只对 `02131b5` 有效。

MERGE-BRIDGE-BATCH-AM-DONE
