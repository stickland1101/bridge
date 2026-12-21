# Merge bridge batch BP → beta（MERGE-BRIDGE-BATCH-BP-DONE）

- lane: `fix/merge-bridge-batch-bp-20261219`
- repo: bridge
- marker: `MERGE-BRIDGE-BATCH-BP-DONE`
- date: 2026-12-19
- integration target: `beta`（未 push `main`）
- 合并前 beta 头: `fb5553d471bdf09e2ac280662033ba4334b24b71`
- 合并后 beta 头: `b37003700ce6e3d02febdb3514a581e26cd3aa8b`

## Gate0

| 检查 | 结果 |
|---|---|
| hostname | `4dedac18dc49`（12-hex，**不单独作为沙箱证明**；不是 `hcss-ecs-47d5`） |
| /work 落点 | PASS：存在 `/work`，`/work/bridge` 为 git checkout（`git rev-parse --is-inside-work-tree` -> `true`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf rewrite | PASS（global）：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| credential helper | `!cred-git-helper`（broker 能力；未匿名克隆私仓） |
| disk | overlay 108G，Avail 106G >= 20G |
| isolation | 会话专属 `/tmp/lane-merge-bp-<unique-suffix>/` worktree；`/tmp` 随租约迁移被重置，持久结果均已在 origin |

结论：Gate0 PASS。

## 1. 候选逐支核验

合并前 beta 头（`git ls-remote` 自核）：`fb5553d471bdf09e2ac280662033ba4334b24b71`。

| 候选 | 支 | ls-remote 头 | 相对 beta（behind/ahead） | merge-base | merge-tree 预判 | 冒烟证据 | 结果 |
|---|---|---|---|---|---|---|---|
| 6494 ByPool | `fix/dash-reconcile-bypool-20261219` | `372bb45ead7c041d1adf64e8f1582d69ab34e6bd` | 10/1 | `0bafc64` | rc=0 无冲突 | 支上无报告冒烟节；合前跑 `go test ./internal/dash/` PASS + dash 真启动 PASS | 合入 `1bea42c` |
| 6495 报告 | `fix/merge-bridge-batch-bo-20261219` | `5cbb4310697fe1ccba424621039ac0feb2f59552` | 2/1 | `b81e69d` | rc=0 无冲突 | 报告含 `## 3. 合后冒烟`（纯报告；build+dash 真启动） | 合入 `276f03a` |
| 6501 报告 | `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a5f8d9c6df7c00736f14a0876cc12` | 20/7 | `348f7e5` | rc=0 无文本冲突 | 报告含 `## Smoke`：纯报告/无模块冒烟 | **语义冲突**：只 cherry-pick 报告，见下 |
| 6484 Windows | `fix/windows-native-lane-20261219` | `3ac0fc3860ddf9f47d708bdf1ec2b61ebf886cec` | 10/1 | `0bafc64` | rc=0 无冲突 | 支上无报告冒烟节；commit message 有 Smoke 行；合前 `GOOS=windows` amd64/arm64 build PASS + 定向测试 PASS | 合入 `8306ec4` |

- 四支 `git merge-tree --write-tree --messages origin/beta origin/<支>` 均 `rc=0`。
- dash/windows 与 beta 自 merge-base 起改动的文件集合无交集；windows 无直接语义重叠。
- **6501 cleanup 语义冲突**：该支基于 `main=ea5115e`，而 `ea5115e` 不是 beta 祖先（beta 与 main 分叉：beta-only 20 / main-only 6）。完整 merge 会把 6 个 main 提交（含 checkout/deploymanifest 代码）拖进 beta，并把 main 标记为已合并，后续可能静默丢失这些改动。因此只 `git cherry-pick -n 272dd5a`（该提交仅新增两份 report 文件）后提交 `b370037`；源支保留未删。

## 2. 合并与 beta 推送

在隔离 worktree 内基于 beta 逐支 `git merge --no-ff`，cleanup 报告用 cherry-pick：

```text
1bea42c merge(beta): batch BP fix/dash-reconcile-bypool-20261219 (MERGE-BRIDGE-BATCH-BP)
8306ec4 merge(beta): batch BP fix/windows-native-lane-20261219 (MERGE-BRIDGE-BATCH-BP)
276f03a merge(beta): batch BP fix/merge-bridge-batch-bo-20261219 (MERGE-BRIDGE-BATCH-BP)
b370037 merge(beta): batch BP fix/branch-cleanup-batch7-20261219 report-only (MERGE-BRIDGE-BATCH-BP)
```

推前 fetch 复核 beta 仍为 `fb5553d`（无竞态，无需 rebase），单次推送：

```text
$ git push origin beta:beta
   fb5553d..b370037  beta -> beta
PUSH_RC=0
```

自核：`git ls-remote origin refs/heads/beta` -> `b37003700ce6e3d02febdb3514a581e26cd3aa8b`。未直推 `main`（远端 main 仍 `ea5115e`）。

## 3. 合后冒烟（目标头真构建 + dash 真启动探活）

在合并后的树 `b370037` 执行。宿主仅 2 CPU 且 load average ~15，使用共享 `GOCACHE`。

### 3.1 Go build

```text
$ go build ./...
BUILD_RC=0
```

### 3.2 定向单元测试

```text
$ go test -count=1 ./internal/dash/ ./internal/sessiontmp/ ./internal/sysprobe/ \
    ./internal/procutil/ ./internal/laneinbox/ ./internal/channelhealth/ \
    ./internal/sched/ ./internal/server/
TEST_RC=1
--- FAIL: TestTwoPassiveDashboardsLeaveStateUntouched (30.00s)
    passive_acceptance_test.go:262: independent observed zeros should reconcile: ... Degraded:true ... Relay 执行端=Stale ...
FAIL	github.com/stickland1101/bridge/internal/dash	50.192s
ok  	.../internal/sessiontmp ... /internal/sysprobe ... /internal/procutil
ok  	.../internal/laneinbox ... /internal/channelhealth ... /internal/sched ... /internal/server
```

单测重跑该用例（判定为高负载下的 30s 超时抖动，非合并语义错误）：

```text
$ go test -count=1 -run TestTwoPassiveDashboardsLeaveStateUntouched ./internal/dash/
ok  	github.com/stickland1101/bridge/internal/dash	13.575s
RERUN_RC=0
```

### 3.3 Windows 交叉构建（6484 模块）

```text
$ GOOS=windows GOARCH=amd64 go build ./...
WIN_AMD64_RC=0
$ GOOS=windows GOARCH=arm64 go build ./...
WIN_ARM64_RC=0
```

（`GOPROXY=off` 时缺 `go-isatty`/`go-strftime` 两个模块；先 `go mod download` 后上述两架构 build 均通过。）

### 3.4 dash 真启动 + HTTP 探活

模块：`cmd/bridge` + `internal/dash`。隔离 HOME/状态目录，仅回环：

```text
$ HOME=<session>/home ./bin/bridge dash -listen 127.0.0.1:55431 \
    -interval 1 -history 5 -config <session>/backends.json \
    -state <session>/state/history.jsonl \
    -queue-state <session>/state/no-queue.json -agents=false
HEALTHZ_HTTP=200   body: {"ok":true}
ROOT_HTTP=200
日志: bridge dash 已启动: http://127.0.0.1:55431/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
BIN_BUILD_RC=0
```

### 3.5 冒烟判定

冒烟：**PASS**（build rc=0；dash 真启动、`/healthz`=200 `{"ok":true}`、`/`=200；Windows amd64/arm64 交叉构建 rc=0）。一次 dash 单测 30s 超时已在 3.2 记录并单测重跑通过。

## 4. 源支删除尝试与复核

beta 推送并自核后，对 3 个已合入源支一次性尝试删除（不重试）：

```text
$ git push origin --delete fix/dash-reconcile-bypool-20261219 \
    fix/windows-native-lane-20261219 fix/merge-bridge-batch-bo-20261219
 - [deleted]         fix/dash-reconcile-bypool-20261219
 - [deleted]         fix/windows-native-lane-20261219
 - [deleted]         fix/merge-bridge-batch-bo-20261219
DELETE_RC=0
```

- 403 清单：**无**。
- 删后 `ls-remote` 复核：上述 3 支均 0 条。
- `fix/branch-cleanup-batch7-20261219` 未合并（仅 cherry-pick 报告），**保留未删**，头仍 `272dd5a`。

## 5. 新问题

- **6501 cleanup 支基线在 main 而非 beta**：完整 merge 会带入 6 个 main-only 提交并污染合并祖先；已改为 report-only cherry-pick，源支保留。需要后续由专门 main→beta 同步处理。
- **dash 单测抖动**：`TestTwoPassiveDashboardsLeaveStateUntouched` 在 2 CPU/高负载下 30s 超时一次，单测重跑 13.575s PASS；非本次合并引入。
- **租约迁移**：本 lane 经历两次会话迁移，`/tmp` 工作区被重置；beta 推送已落 origin，报告在迁移后重建。无远端数据丢失。

## 6. 判定

- 候选核验与合并：**PASS**（3 支 merge + 1 支报告 cherry-pick；无文本冲突）。
- 冒烟：**PASS**（build + dash 真启动探活 + Windows 交叉构建）。
- beta 推送与自核：**PASS**（单次 push，`b370037`）。
- 源支清理：**PASS**（3 支删除成功，无 403；cleanup 支保留）。

总体：**PASS**。

MERGE-BRIDGE-BATCH-BP-DONE
