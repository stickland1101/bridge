# Bridge beta 合批 BE 结算报告

- 任务分支：`fix/merge-bridge-batch-be-20261219`
- Marker：`MERGE-BRIDGE-BATCH-BE-DONE`
- Trace：`349e4811`
- 目标：按 `ls-remote` 基线核对后，将 batch BE 源支干净合入 `bridge` 的 `beta`；不 force、不直推 `main`、不强解语义冲突。
- 源支：
  1. `fix/relay-detach-rebase-beta-20261219`（6368，等价 no-op 报告）
  2. `fix/relay-streamdrop-kerneldead-investigate-20261219` @ `28c24112b1e01f116440de08390de4dd7230225f`
  3. `fix/branch-audit-incremental-20261219`（6357 报告）
- 结论：**PASS**。三源支报告提交均已是合前 `beta` 祖先（no-op）；无冲突、无强解、未改 `main`。`beta` 保持 `432c671a2573a3d6371c01b816ec3f4eda33c918` 无需更新（未对 `beta` push）；仅推送本任务结算分支。合后 go build/test 与 dash 真启动冒烟均 PASS。

## Gate0 / 隔离

| 检查 | 结果 |
|---|---|
| hostname | `c83ccad8c0bb`（12 位 hex，按规则不单独作为沙箱证明） |
| 宿主/租约 | 现场存在 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、`BRIDGE_CRED_LANE=349e4811`，凭据经 capability broker，未输出/记录凭据值 |
| `/work` 与目标仓 | `/work` 存在；`/work/bridge` 为 git 仓（`main` @ `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`），未修改共享 checkout |
| remote.origin.url | `/work/bridge` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker） |
| url.*.insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` ← `https://github.com/`、`git@github.com:`；另有 `cnb` rewrite |
| 磁盘 | `df -Pk /work`：overlay 面积 `112947452 KB`，可用 `111307660 KB`（约 106 GiB，≥20 GiB） |
| 隔离目录 | `/work/bridge-merge-be-0933`（唯一后缀 `be-0933`，独立 clone，非共享 checkout） |
| 会话专属 /tmp | `/tmp/lane-merge-be-0933`（Go cache/tmp、构建产物、dash 冒烟目录均在此） |
| clone 方式 | 先核 `/work/bridge` remote 与 `insteadOf`，经 broker URL `git clone https://github.com/stickland1101/bridge.git`，隔离 clone 验证 rewrite 生效；未匿名直连 github.com，未用 `--no-filter`/`--unshallow`/`--find-object` |

结论：Gate0 PASS。

## 合前核验（fresh ls-remote）

实时 `git ls-remote origin` 基线：

```text
432c671a2573a3d6371c01b816ec3f4eda33c918	refs/heads/beta
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a	refs/heads/main
28c24112b1e01f116440de08390de4dd7230225f	refs/heads/fix/relay-streamdrop-kerneldead-investigate-20261219
# fix/relay-detach-rebase-beta-20261219 无输出（远端 ref 不存在）
# fix/branch-audit-incremental-20261219 无输出（远端 ref 不存在）
```

| 源支 | 祖先核验 | 独有提交 | 冲突预判 | 报告/冒烟节查收 | 处置 |
|---|---|---|---|---|---|
| `fix/relay-detach-rebase-beta-20261219`（远端 ref 不存在）@ `434bc7af8e26dd72b86503b8f947ac13af81282c` | 对象在库；`merge-base --is-ancestor 434bc7a origin/beta` rc=0 | 0（`beta..434bc7a` count=0） | `merge-tree --write-tree origin/beta 434bc7a` rc=0，tree=`b9436afddde179cf12605147d583b49c01139962`（=beta tree） | 报告 `reports/relay-detach-rebase-beta-20261219.md` 已在 beta；第 60 行起含 relay detach 真二进制冒烟节，等价 no-op 证据齐全 | 已祖先 no-op |
| `fix/relay-streamdrop-kerneldead-investigate-20261219` @ `28c24112b1e01f116440de08390de4dd7230225f` | `merge-base --is-ancestor 28c2411 origin/beta` rc=0（已经 `d6e2420` 合入 beta） | 0 | `merge-tree --write-tree origin/beta 28c2411` rc=0，tree=`b9436afddde179cf12605147d583b49c01139962` | 报告 `reports/relay-streamdrop-kerneldead-investigate-20261219.md` 已在 beta；报告注明纯报告支无生产代码改动、无冒烟，并记录 `go test ./internal/relay` PASS | 已祖先 no-op |
| `fix/branch-audit-incremental-20261219`（远端 ref 不存在）@ report head `e76266b222508ed66a6b268b3d5fb4e7b68d65dc`（由 merge `97257ca` 第二父提交核对） | 对象在库；`merge-base --is-ancestor e76266b origin/beta` rc=0（已经 `97257ca` 合入 beta） | 0 | `merge-tree --write-tree origin/beta e76266b` rc=0，tree=`b9436afddde179cf12605147d583b49c01139962` | 报告 `reports/branch-audit-incremental-20261219.md` 第 8 节明确纯报告支无冒烟，含远端 head 自核 | 已祖先 no-op |

冲突预判汇总：三源支均已被当前 `beta` 完全包含，`merge-tree` 均 rc=0 且树等同 `beta` tree；无语义冲突，无需跳过项，无强解操作。

## 合入结果与 beta 状态

- 三源支均为已祖先 no-op，不产生新合并提交；未执行 cherry-pick、未用 `-X ours/theirs`。
- 合前/合后 `beta` 均为 `432c671a2573a3d6371c01b816ec3f4eda33c918`；`main` 保持 `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` 未触碰。
- 因 `beta` 无需更新，本批未对 `beta` 执行 push（0 次，符合“只 push 一次”上限且避免空推），仅向本任务分支推送结算报告提交。

## 合后构建、测试与冒烟（合入树实跑）

### 构建与相关包测试

隔离环境：`TMPDIR=/tmp/lane-merge-be-0933/tmp`、`GOCACHE=/tmp/lane-merge-be-0933/gocache`、`GOMODCACHE=/tmp/go/pkg/mod`。

```text
$ cd /work/bridge-merge-be-0933 && go build ./...
BUILD_RC=0

$ go test -count=1 ./cmd/bridge ./internal/dash ./internal/relay
ok  	github.com/stickland1101/bridge/cmd/bridge	40.151s
ok  	github.com/stickland1101/bridge/internal/dash	12.187s
ok  	github.com/stickland1101/bridge/internal/relay	2.824s
TEST_RC=0
```

### 冒烟：dash 真启动 + 真 HTTP 调用

- 模块：`cmd/bridge dash` + `internal/dash`（任务指定真启动回归；本批源支均为报告/no-op，无生产代码改动）。
- 确切命令（合成 fixture，仅 loopback；进程 SIGTERM 正常退出）：

```bash
cd /work/bridge-merge-be-0933
export TMPDIR=/tmp/lane-merge-be-0933/tmp GOCACHE=/tmp/lane-merge-be-0933/gocache GOMODCACHE=/tmp/go/pkg/mod
go build -o /tmp/lane-merge-be-0933/bin/bridge ./cmd/bridge
mkdir -p /tmp/lane-merge-be-0933/smoke/dashhome /tmp/lane-merge-be-0933/smoke/state
printf '{"backends":[]}\n' > /tmp/lane-merge-be-0933/smoke/backends.json
HOME=/tmp/lane-merge-be-0933/smoke/dashhome \
BRIDGE_STATE_DIR=/tmp/lane-merge-be-0933/smoke/state \
/tmp/lane-merge-be-0933/bin/bridge dash \
  -listen 127.0.0.1:57473 -interval 1 -history 5 \
  -config /tmp/lane-merge-be-0933/smoke/backends.json -agents=false \
  -state "" -tasks "" -queue-state "" -events-file "" -placement "" \
  -sched "" -leases "" -colab-lease "" -kaggle-lease "" -modelscope-lease ""
# 随后 curl 请求 /healthz、/healthz/、/dash/healthz、/dash/healthz/、/api/state?full=1、/；最后 SIGTERM
```

- 结果原文（脱敏）：

```text
BUILD_BIN_RC=0
DASH_READY=1
bridge dash 已启动: http://127.0.0.1:57473/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
  Lane 队列: /tmp/lane-merge-be-0933/smoke/state/lane-queue.db
  日志源: 8 配置 · 0 自动发现
PATH=/healthz 200 application/json; charset=utf-8 bytes=12 prefix={"ok":true}
PATH=/healthz/ 200 application/json; charset=utf-8 bytes=12 prefix={"ok":true}
PATH=/dash/healthz 200 application/json; charset=utf-8 bytes=12 prefix={"ok":true}
PATH=/dash/healthz/ 200 application/json; charset=utf-8 bytes=12 prefix={"ok":true}
PATH=/api/state?full=1 200 application/json; charset=utf-8 bytes=21425 prefix={"ts":1797643993,"rev":1,"version":"vdev","backends":[],"queue":{"available":false,"path":"","enable
PATH=/ 200 text/html; charset=utf-8 bytes=247445 prefix=<!doctype html> <html lang="zh-CN"> <head> <meta charset="utf-8"> <meta name="viewport" content="wid
DASH_RC=0
```

### 冒烟/判定总账

| 项 | 判定 | 依据 |
|---|---|---|
| `go build ./...` | PASS | `BUILD_RC=0` |
| 相关包测试（`cmd/bridge` / `internal/dash` / `internal/relay`） | PASS | 三包均 `ok`，`TEST_RC=0` |
| `bridge dash` 真启动 + 多端点真请求 | PASS | 6 个端点 HTTP 200，`/api/state?full=1` 合法 JSON 21425 bytes，`DASH_RC=0` |
| 三源支纯报告/no-op | 无独立运行时冒烟 | 报告本身注明纯报告/no-op；已由本批合后 build/test/dash 冒烟覆盖 |

三态汇总：**PASS=3，FAIL=0，UNKNOWN=0**；总判定 **PASS**。

## 推送与源支删除尝试

- 本任务结算报告提交仅推 `fix/merge-bridge-batch-be-20261219`；未推 `main`、未推/改 `beta`、未 force、未改控制面配置。
- 源支删除尝试（合后执行，单次，不重试）：

| 源支 | 尝试结果 |
|---|---|
| `fix/relay-detach-rebase-beta-20261219` | `git push origin --delete` rc=1：`remote ref does not exist`（远端本无该 ref，非 403） |
| `fix/relay-streamdrop-kerneldead-investigate-20261219` | `git push origin --delete` rc=0：`- [deleted] fix/relay-streamdrop-kerneldead-investigate-20261219` |
| `fix/branch-audit-incremental-20261219` | `git push origin --delete` rc=1：`remote ref does not exist`（远端本无该 ref，非 403） |

- 403 清单：**无**。
- 受保护 `main`/`beta` 未被删除或改写。

## 新问题

无。

`MERGE-BRIDGE-BATCH-BE-DONE`
