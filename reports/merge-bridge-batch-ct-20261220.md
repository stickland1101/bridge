# Bridge merge lane CT 结算（6494 ByPool 复核；6816/6820 顺带核对）

- Lane：`fix/merge-bridge-batch-ct-20261220`；Marker：`MERGE-BRIDGE-CT-DONE`
- 隔离目录：`/work/bridge-byPool-20261219-211531`（时间戳唯一后缀，未使用共享 checkout）；会话目录：`/tmp/lane-bridge-byPool-20261219-211531`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 前缀；未匿名直连 github.com，凭据未入日志/报告）
- Gate0：hostname `ef216e68a7f1`（会话迁移后环境；非 `hcss-ecs-47d5`），`/work` 存在，且 `cd /work/bridge && git rev-parse --show-toplevel` = `/work/bridge` 正面证实为 git 工作树 -> 通过。`df /work` 约 107G 可用（>=20G）。

## 1. 目标核对

| 目标 | 实际支/头 | 祖先 | 冒烟节 | 处置 |
|---|---|---|---|---|
| 6494 dash ByPool 恒空 | `fix/dash-reconcile-bypool-20261219`（据 `reports/merge-bridge-batch-bp-20261219.md`；`ls-remote` 已无此支）头 `372bb45ead7c041d1adf64e8f1582d69ab34e6bd` | `372bb45` 与合入点 `1bea42c` 均为 `origin/beta` `08aee0b2416a8a90b7cdc22178e6b3d463f03cef` 祖先（经 `1bea42c merge(beta): batch BP ...`） | 支上无报告冒烟节（bp 记录：合前 `go test ./internal/dash/` PASS + dash 真启动 PASS）；本 lane 在 beta 上重跑真冒烟，见 §3 | **NO-OP**：已合入，无新合并、未 push beta、未删支 |
| 6816（merge-CR） | `fix/merge-bridge-batch-cr-20261220` 头 `abe8945ecc71f0cde68db8f1c0dc264a9dab0664` | **非** beta 祖先（仅多 1 个结算报告提交；实体合并 `09ab116`/`9bde830` 已在 beta） | 在飞 lane 结算报告 | 不入清理清单（未删除） |
| 6820 | `ls-remote` 无对应支；beta/main 全树与全部远程 ref 的 reports/docs 按词边界搜索无 6820 映射 | 未知 | 无 | **UNKNOWN**，不入清理清单 |

- beta 头：`git ls-remote --heads origin beta` = `08aee0b2416a8a90b7cdc22178e6b3d463f03cef`（本 lane 前后一致，未 push）。
- 清理清单（仅列不删）：`fix/merge-bridge-batch-cp2-20261220`（`ff96102`，beta 祖先）。6816 支非祖先、6820 无法定位，均不列入。
- 删支结果：6494 源支已不存在（`ls-remote` 0 行），无删除动作、无 403；未使用 `--force`。

## 2. 复现/证据

- `git ls-remote --heads origin` 无 `fix/dash-reconcile-bypool-20261219`。
- `git merge-base --is-ancestor 372bb45... origin/beta` -> 0；`... 1bea42c origin/beta` -> 0。
- beta 上 `internal/dash/session_reconcile.go` 的 `cloneSessionReconciliation` 为修复后写法（局部 `byPool` map 拷贝后再赋回）。

## 3. 冒烟（真实启动 + 接口真调用）

模块：`internal/dash`（ByPool 深拷贝路径，概览与 `/api/state` 下发）。

1. 构建：`go build -o /tmp/lane-bridge-byPool-20261219-211531/bridge ./cmd/bridge` -> rc=0（二进制 28626872 字节）。
2. 启动：隔离 HOME 下 `bridge dash -listen 127.0.0.1:18765 -config <tmp>/backends.json -events-file <tmp>/sessions.jsonl -interval 1 -state "" -queue-state "" -bridge-db "" -lane-queue "" -tasks "" -exec-queue ""` -> 启动行原文：`bridge dash 已启动: http://127.0.0.1:18765/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）`；`curl -m 3 http://127.0.0.1:18765/healthz` -> HTTP 200。
3. 接口：`curl -sS -m 5 "http://127.0.0.1:18765/api/state?full=1"` -> rc=0；`jq '.session_reconcile.sources[0]'` 原文：`{"key":"session_registry","status":"ok","count":2,"by_pool":{"colab":1,"device":0,"kaggle":1,"local":0},"detail":"event_live=2 stale_sids=0 source=<tmp>/sessions.jsonl"}`（种子事件：colab-a 与 kaggle-a 各一条新鲜 CONNECT/HEARTBEAT）。修复前该 `by_pool` 为空，现多池计数保留。
4. 受影响包测试：`go test ./internal/dash/` -> `ok  github.com/stickland1101/bridge/internal/dash  34.158s`，rc=0。

三态判定：**PASS**（真启动、真 HTTP 调用、多池 by_pool 非空、包测试通过）。

## 4. 新问题

无。（6820 在仓库内无映射，记 UNKNOWN；非代码问题，未触发 blocked。）

MERGE-BRIDGE-CT-DONE
