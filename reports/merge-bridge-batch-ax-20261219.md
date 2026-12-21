# Bridge beta 合批 AX

- Lane：`fix/merge-bridge-batch-ax-20261219`
- Marker：`MERGE-BRIDGE-BATCH-AX-DONE`
- 目标：基于 `beta=7f1bd8d356e460a27a88fdadb249d38bb4316fef`（`git ls-remote` 实头），逐支核祖先/冒烟节/冲突预判后干净合入；已祖先 no-op、冲突跳过不强解；`beta` 只普通 push 一次，不推 `main`，不 force；合后跑 relay 相关测试 + dash 真启动冒烟。未部署、未重启生产。

## Gate0 与隔离环境

| 检查 | 结果 |
|---|---|
| hostname | `0c6b9d55c7c8`（12 位 hex，**不能单独证明沙箱**；另以 `/work` 存在与下述路径/仓库/磁盘正面条件核实） |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名直连 github.com） |
| url.*.insteadOf | `.../github/` ← `https://github.com/`、`git@github.com:`；`.../cnb/` ← `https://cnb.cool/`、`git@cnb.cool:` |
| credential.helper | `!cred-git-helper`（凭据走 capability broker，未入日志/报告） |
| 磁盘 | overlay 108G，Avail **105G** ≥ 20G |
| 隔离目录 | `/work/bridge-merge-ax-0633-20261218T2248Z`（唯一后缀，独立 clone，非共享 checkout） |
| 会话专属 /tmp | `/tmp/merge-ax-0633-11751` |

Clone 配方：先查 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，再 `git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git <隔离目录>`；未用 `--no-filter`/`--unshallow`/`--find-object` 做全量比对。

## 合前核验（fresh ls-remote）

- `beta=7f1bd8d356e460a27a88fdadb249d38bb4316fef`（与任务给定 `~7f1bd8d` 一致）。
- `fix/relay-detach-backend-stream-20261219=28865652552a8a7a9d128b2aede4da7967abd740`（任务 `@2886565` 一致）。
- `fix/branch-audit-incremental-20261219=e76266b222508ed66a6b268b3d5fb4e7b68d65dc`。

| 源支 | 祖先？ | 冒烟节 | merge-tree(beta) 预判 |
|---|---|---|---|
| `fix/relay-detach-backend-stream-20261219@2886565` | 否 | 支内无报告文件（仅代码+测试）；提交自述新增 `TestDetachBackendDrainsInFlightStream`；lane 元数据称冒烟齐 | **rc=1 冲突**：`CONFLICT (content): Merge conflict in internal/relay/relay.go` |
| `fix/branch-audit-incremental-20261219@e76266b` | 否 | 纯报告支，报告自述无运行时修改、无冒烟 | rc=0 clean |

## 逐支合入结果

| 源支 | 源 SHA | 结果 | 说明 |
|---|---|---|---|
| `fix/relay-detach-backend-stream-20261219` | `2886565` | **冲突跳过（未强解）** | `git merge-tree --write-tree` rc=1，冲突仅在 `internal/relay/relay.go`。该支与 beta 现有 `c1f9349`（`fix(relay): drain backend-removed tunnels instead of closing active streams`）改同一 `detachBackend`：两者语义等价（drain 而非直接 close），差异是文本/辅助函数组织。按“冲突跳过”要求保留源支给作者 rebase；未手改、未强解。 |
| `fix/branch-audit-incremental-20261219` | `e76266b` | **已合入** `97257ca` | `git merge --no-ff --no-edit` 无冲突；仅新增 `reports/branch-audit-incremental-20261219.md`（102 行）与 `.tsv`（16 行）。 |

合入后代码头：`97257ca92aefd5ba6f30f7d2eb6b2bc911c87c3f`（`Merge remote-tracking branch 'origin/fix/branch-audit-incremental-20261219' into beta`）。

## 相关测试与冒烟（最终合入树实跑）

模块：`internal/relay`（relay 相关）。

```
$ go test ./internal/relay/ -count=1 -timeout 10m
ok  	github.com/stickland1101/bridge/internal/relay	2.733s
GO_TEST_RC=0
```

模块：`cmd/bridge` dash 真启动（非仅 unit/build）。

```
$ go build -o /tmp/merge-ax-0633-11751/dash-smoke/bridge ./cmd/bridge
BUILD_RC=0
$ HOME=/tmp/merge-ax-0633-11751/dash-smoke/home /tmp/merge-ax-0633-11751/dash-smoke/bridge dash \
    -listen 127.0.0.1:<port> -interval 1 -auth-file <auth0600> \
    -config <fixture>/backends.json -state "" -tasks "" -queue-state "" -events-file ""
$ curl -s -o state.json -w '%{http_code}' -u admin:pw http://127.0.0.1:<port>/api/state?full=1
200
$ python3 -c 'json.load(open("state.json"))'
PASS: /api/state json rev=0 keys=['backends','devices_on','events_err','failures','history_err','me','overview','queue','rev','sessions','ts','version']
DASH_SMOKE_RC=0
```

`dash.err` 仅 INFO 行（最后一行为 `sched admission ledger calibrated`，`source_status=ok`）；进程在冒烟后正常 kill。纯报告支 `fix/branch-audit-incremental-20261219` 无运行时模块可冒烟。

## 推送与自核

- `beta` 普通 push 一次：`7f1bd8d..97257ca  beta -> beta`，rc=0（未 force）。
- 推送后 `git ls-remote origin refs/heads/beta` -> `97257ca92aefd5ba6f30f7d2eb6b2bc911c87c3f`，自核一致。
- 本 lane 报告分支 `fix/merge-bridge-batch-ax-20261219` 单独推送（见 lane 结算回执的自核 head）。
- 未推 `main`，未 force，未改其他分支。

## 源支删除

按 lane 约束“禁删分支”，本 lane **未发起删除请求**，因此无 403 回执可记；两个源支均保留在远端（`fix/relay-detach-backend-stream-20261219` 未合入，保留给作者 rebase；`fix/branch-audit-incremental-20261219` 已合入但按约束未删）。前序 lane 已记录 broker 对删除返回 HTTP 403，不在此重复尝试、不扩权。

## 新问题

无。（冲突源支与 beta 现有等价修复重叠，属批处理已报告项，不是新故障。）
