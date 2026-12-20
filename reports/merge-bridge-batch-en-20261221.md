# MERGE-BRIDGE-EN-DONE（7259/7250 代码支 + 7262/7252/7256 报告支 合 beta）

- repo：`bridge`；目标支：`beta`
- lane 支：`fix/merge-bridge-batch-en-20261221`
- marker：`MERGE-BRIDGE-EN-DONE`

## 1. Gate0 与环境

- hostname `ffe1881977ca`（12 位 hex，按规则不单独判沙箱）；正面核 `/work` 存在、`/work/bridge` 是有效 git checkout（`git rev-parse --is-inside-work-tree` = `true`，origin 指向 broker）；`df /work` 可用 ~107G（>20G）。Gate0 通过。
- 隔离目录：`/work/bridge-merge-batch-en-20261221`（本分支唯一后缀），由 `/work/bridge` 复制得到，未用共享 checkout。
- 核过 `git config`：GitHub -> `code.stickland.top` 的 `insteadOf` rewrite 与 `credential.helper = !cred-git-helper` 均存在；未匿名克隆私仓，未直连 github 认证重试。
- 会话迁移一次（旧沙箱目录丢失）：在 `/work` 持久目录内重做 fetch/合并，最终产物在磁盘现状。

## 2. 源支核验（逐支 ls-remote + 祖先/独有 + 冒烟节）

起点 beta = `554b1f5d`。

| 源支 | ls-remote 头 | 相对 beta 祖先/独有 | 冒烟节 | 决定 |
|---|---|---|---|---|
| `fix/dash-sched-admission-20261221`（7259） | 存在 `1edbef8d7f2efd53883822e4cb6521fec7a9829d` | 非祖先；1 独有（基线 `d7847e4`） | 报告「冒烟」：真启动 dash + 真 HTTP 接口 | **合并** |
| `fix/dash-collect-owner-lock-20261221`（7250） | 存在 `1b7630ece7efa44ee3b922253f4b52ed3959952f` | 非祖先；2 独有（基线 `c4f502e`） | 报告「冒烟」：真二进制 `db serve`/`db collect-dash` + 落库行数 | **合并** |
| `fix/relay-drop-recheck-20261221`（7262） | 存在 `3a1d5f2d94c4f170398f6343260d4781af9b40cf` | 非祖先；1 独有（基线 `d7847e4`） | 报告 §5：纯调查+文档，无修改模块冒烟（附 real relay 复测） | **合并** |
| `fix/merge-bridge-batch-el-20261221`（7252） | 存在 `978d55bd3f925f87c47395cd0d86a94b0d73eb89` | 非祖先；1 独有（纯报告） | 报告「冒烟」：dash+relay 冒烟整体 PASS | **合并** |
| `fix/merge-bridge-batch-em-20261221`（7256） | 存在 `f197c7c448f19e84c9cce21ccc316bfc3b35f5f3` | **已是 beta 祖先**；1 独有（纯报告） | 报告 §4：冒烟判定 PASS（真 ACP initialize + 真 dash HTTP） | **合并**（报告支） |

## 3. 合并

- 逐支 `git merge --no-ff origin/<branch>`，顺序：sched → collect → relay → el → em。
- merge 提交：`4125876`（sched）、`0923871`（collect）、`d942496`（relay）、`1935234`（el）、`8bccf9f`（em）。
- 5 支全部无冲突合入；无因冲突跳过。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏）

合并后相关包：

```text
$ go build ./cmd/... ./internal/...
BUILD_CMD_INTERNAL_RC=0

$ go test ./internal/sched/ ./internal/dashcollect/ ./internal/fslock/ ./internal/relay/
ok  github.com/stickland1101/bridge/internal/sched
ok  github.com/stickland1101/bridge/internal/dashcollect
ok  github.com/stickland1101/bridge/internal/fslock
ok  github.com/stickland1101/bridge/internal/relay

$ go test ./internal/dash/
ok  github.com/stickland1101/bridge/internal/dash  13.840s
```

注：`go build ./...` 会在 `scripts/acceptance/zombie-freeze-20261221` 报混包（`package server` 与 `package sessionclient`），该问题在源支报告已披露，非本次合并引入；`./cmd/... ./internal/...` 全量构建 rc=0。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| sched admission | `go build -o /tmp/merge-en-smoke/bin/bridge ./cmd/bridge`；随后见下方 dash 命令 | `BUILD_OK`；`api_sched: ... "admission":{"enabled":true,"adapters":3,"node_adapters":3,"shims":0,...}`；`api_state: {"ts":...,"rev":1,...,"backends":[{"name":"local",...}]}` | **PASS** |
| dash collect / owner lock | `go build -o /tmp/merge-en-smoke/bin/bridge ./cmd/bridge`；双并发 `db collect-dash -once -json`；`db serve` + `kill -9` 后 takeover；活 owner 下 `-lock-timeout 300ms` | `dual_rc_a=0 dual_rc_b=0`；`components=2 leases=2 sessions=1 events=3`；`stale_takeover_rc=0`；`live_seed_rc=0`；`live_contend_rc=1 elapsed_ms=325`，`{"error":"collect-dash/open: bridgedb: .../run.db: sqlite writer ownership conflict","ok":false}` | **PASS** |
| relay drop（文档支） | `bash scripts/relay-stream-drop-root2-smoke.sh` | `REAL_HEALTH_OK name=health proto=2`；`INFLIGHT_STREAM_COMPLETED bytes=137`；`REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected`；`RELAY_SMOKE_RC=0` | **PASS**（额外证据；本次修改仅文档） |
| el / em 报告支 | 无（纯报告，未改代码） | 无 | 无冒烟（纯报告） |

sched 冒烟确切命令（真启动 dash + 真 HTTP）：

```bash
$ /tmp/merge-en-smoke/bin/bridge dash -listen 127.0.0.1:18991 -interval 1 -history 5 -procs 0 \
  -state '' -queue-state '' -admin-file '' -audit-file '' -logs-file '' -events-file '' -placement '' \
  -sched /tmp/merge-en-smoke/sched/sched.json -leases /tmp/merge-en-smoke/sched/leases.json \
  -colab-lease '' -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' \
  -lease-params '' -colab-control '' -colab-health '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' \
  -proxy-status '' -provider-status-dir '' -agents=false
$ curl -fsS http://127.0.0.1:18991/api/sched
$ curl -fsS http://127.0.0.1:18991/api/state
```

collect 冒烟核心命令（真二进制 + 真 socket owner）：

```bash
$ bridge db collect-dash -once -json -db $DUAL/run.db -backends ... -leases ... -colab-lease ... -sessions ... &  # 两次并发
$ bridge db serve -db $STALE/run.db -socket $STALE/sock/owner.sock &   # 然后 kill -9
$ BRIDGE_DB_SOCKET=$STALE/sock/owner.sock bridge db collect-dash -once -json -db $STALE/run.db
$ bridge db serve -db $LIVE/run.db -socket $LIVE/sock/owner.sock &
$ BRIDGE_DB_SOCKET=$LIVE/sock/owner.sock bridge db collect-dash -once -json -db $LIVE/run.db   # seed
$ bridge db collect-dash -once -json -db $LIVE/run.db -lock-timeout 300ms   # 无 socket，owner 存活
```

## 5. 推送与 beta 头

- beta 只 push 一次：`554b1f5..8bccf9f`，RC=0。
- `ls-remote` 自核 beta = `8bccf9fa61bace8b6ee047e215a3e7cb86de4977`。
- 本报告提交只在 lane 支，不再推 beta。

## 6. 源支删除尝试

| 源支 | 结果 |
|---|---|
| `fix/dash-sched-admission-20261221` | 已删除，RC=0 |
| `fix/dash-collect-owner-lock-20261221` | 已删除，RC=0 |
| `fix/relay-drop-recheck-20261221` | 已删除，RC=0 |
| `fix/merge-bridge-batch-el-20261221` | 已删除，RC=0 |
| `fix/merge-bridge-batch-em-20261221` | 已删除，RC=0 |

删除后 `ls-remote` 复查：5 支均不存在。

## 7. 新问题

无新增问题。（`go build ./...` 的 `scripts/acceptance/zombie-freeze-20261221` 混包失败为既有问题，已由 7250 报告披露，非本次合并引入。）

## 8. 结算

- beta 新头：`8bccf9fa61bace8b6ee047e215a3e7cb86de4977`（push 后 ls-remote 自核）。
- 相关 go test：PASS；模块冒烟：sched PASS、collect PASS、relay PASS（文档支，额外证据）；el/em 纯报告无冒烟。
- 源支删除：5/5 成功。
- marker：`MERGE-BRIDGE-EN-DONE`。
