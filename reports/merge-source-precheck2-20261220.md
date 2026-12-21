# merge 源支预检复核报告（2026-12-20）

- task: `MERGE-SOURCE-PRECHECK2-DONE`
- lane: `fix/merge-source-precheck2-20261220`
- repo: `bridge`
- isolated dir: `/work/bridge-merge-source-precheck2-20261220`
- base: `main` @ `d7847e4`
- remote: `origin` = broker 重写后的
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- 未删除任何分支；未直推 `main`。

## 7081 结算载荷核查（祖先/接线）

已落地，本 lane 不重复实现。

祖先：

```text
5c36a06 2026-12-20 11:34:24 +0000 merge-source precheck: block dispatch when source branch is absent
606bc5d 2026-12-20 11:35:36 +0000 docs(reports): merge-source precheck settlement 20261220
b3fef09 2026-12-20 12:10:15 +0000 merge(beta): DV attached 7081 fix/merge-source-precheck-20261220 (MERGE-BRIDGE-DV)
```

`git merge-base --is-ancestor <sha> HEAD`：`5c36a06` / `606bc5d` / `b3fef09`
均为 `ANCESTOR_OK`；`git branch -r --contains 5c36a06` 与 `606bc5d` 均含
`origin/main`、`origin/beta`。

接线（`main` 工作树）：

- `internal/branchcleanup/precheck.go:82`：`Precheck`，只读
  `git ls-remote --heads <remote> refs/heads/<source>`，不 fetch、不改 ref。
- `cmd/bridge/branch.go:141`：`bridge branch precheck` CLI。
- `cmd/bridge/laneq.go:317`：`laneq enqueue -merge-source` 在打开队列 DB
  **之前**预检；被拦时 exit 3，不创建 ticket，并写 JSONL 记账。
- `internal/lanelledger/settle.go:194`：分支不在远端时
  `branch_unpushed`，默认拒绝结算；`cmd/bridge/lanelledger.go:237`
  仅显式 `-allow-unpushed` 可越过。

结论：载荷已落地且接线存在，只回测判定，不改代码。

## 回测（无代码修改）

### 验收脚本

```sh
TMPDIR=/tmp/.pi/agent/sessions/tmp/merge-source-precheck2.P6dJAt \
  bash scripts/acceptance-merge-source-precheck-20261220.sh .
```

结果：`ACCEPTANCE_PIPE_RC=0`。原文关键行（脱敏）：

```text
PRECHECK_EXISTS_RC=0 PRECHECK_MISSING_RC=3
ENQUEUE_MISSING_RC=3 ENQUEUE_EXISTS_RC=0
PASS: missing source blocked, existing source enqueued
ok  github.com/stickland1101/bridge/internal/lanelledger
SETTLE_UNPUSHED_TEST_RC=0
```

覆盖：不存在的源支被拦（exit 3）、不产生队列 ticket、写入记账；
存在的源支正常入队；未推送分支拒绝结算。

### 真实 CLI + broker remote

module: `cmd/bridge`（仅回测，未修改）

```sh
tmp=/tmp/.pi/agent/sessions/tmp/merge-source-precheck2.P6dJAt/retest
go build -o "$tmp/bridge" ./cmd/bridge
"$tmp/bridge" branch precheck -dir . -remote origin -source beta \
  -record "$tmp/blocked.jsonl" -dispatch-id retest-existing -json
"$tmp/bridge" branch precheck -dir . -remote origin \
  -source fix/merge-source-precheck2-does-not-exist-20261220 \
  -record "$tmp/blocked.jsonl" -dispatch-id retest-missing -json
```

原文结果（脱敏；remote 无凭据）：

```text
RETEST_EXISTING_RC=0
{"status":"dispatchable","ok":true,"dispatchable":true,"remote":"origin",
 "sources":[{"source_branch":"beta","source_ref":"refs/heads/beta",
 "status":"exists","exists":true,
 "head":"442b715bc2a8bc2c349f393535bb668f6be0efb4"}]}

RETEST_MISSING_RC=3
{"status":"blocked","ok":false,"dispatchable":false,"remote":"origin",
 "sources":[{"source_branch":"fix/merge-source-precheck2-does-not-exist-20261220",
 "source_ref":"refs/heads/fix/merge-source-precheck2-does-not-exist-20261220",
 "status":"missing","exists":false}],
 "blocked":["refs/heads/fix/merge-source-precheck2-does-not-exist-20261220"]}

RETEST_RECORD:
{"at":"2026-12-20T15:35:43Z","kind":"merge-source-blocked",
 "dispatch_id":"retest-missing","remote":"origin",
 "source_ref":"refs/heads/fix/merge-source-precheck2-does-not-exist-20261220",
 "status":"missing",
 "reason":"source branch is not advertised by the remote; do not dispatch a merge lane",
 "exit_code":3,
 "command_note":"git ls-remote --heads origin refs/heads/fix/merge-source-precheck2-does-not-exist-20261220"}
```

### 单测

```sh
TMPDIR=/tmp go test ./internal/branchcleanup ./internal/lanelledger ./cmd/bridge ./internal/lanequeue -count=1
```

```text
ok  github.com/stickland1101/bridge/internal/branchcleanup 1.511s
ok  github.com/stickland1101/bridge/internal/lanelledger    2.239s
ok  github.com/stickland1101/bridge/cmd/bridge              53.014s
ok  github.com/stickland1101/bridge/internal/lanequeue      16.885s
UNIT_PIPE_RC=0
```

## 冒烟

无。本 lane 为纯复核报告，未修改任何模块；真实 CLI 回测见上节。

## 新问题

无。

## Gate0

- hostname: `08cef124923e`（仅记录，不据此单独证明沙箱）。
- `/work` 存在且可用；启动时 `df -h /work` 可用约 `102G`（≥20G）。
- git url rewrite 已存在：`https://github.com/` 与 `git@github.com:` ->
  `https://code.stickland.top/v1/cred/v1/git/git/github/`。
- 使用独立目录 `/work/bridge-merge-source-precheck2-20261220`，
  临时文件在会话专属
  `/tmp/.pi/agent/sessions/tmp/merge-source-precheck2.P6dJAt` 下。

MERGE-SOURCE-PRECHECK2-DONE
