# merge 源支派发前预检结算报告（2026-12-20）

- task: `MERGE-SOURCE-PRECHECK-DONE`
- lane: `fix/merge-source-precheck-20261220`
- repo: `bridge`
- isolated dir: `/work/bridge-mergeprecheck-1833`
- branch HEAD: `5c36a061a8d20c6b89f9ebf604222658c3776ff8`（报告提交前的代码提交）
- remote: `origin` = broker 重写后的 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- 未删除任何分支；本次没有触发 403。

## 问题与实现

17:00 复核发现 8 小时内 inbox 因源分支不在 origin 被阻塞 5 次。根因是
merge lane 在派发/结算时没有先证明源分支真实存在于远端。

实现（`internal/branchcleanup`、`cmd/bridge`、`internal/lanelledger`）：

1. `branchcleanup.Precheck`：只读 `git ls-remote --heads <remote> refs/heads/<source>`，
   不 fetch、不改 ref。
   - 全部存在：`dispatchable=true`，exit 0；
   - 任一支不存在：`blocked`，exit 3；
   - `ls-remote` 失败：`error`，exit 1（绝不当作 missing）；
   - 被拦/错误决策追加写入 JSONL（`merge-source-blocked` /
     `merge-source-error`，含 dispatch_id、lane_id、source_ref、status、exit_code）。
2. `bridge branch precheck -dir DIR -source A[,B] [-remote origin]
   [-record FILE] [-dispatch-id ID] [-lane-id ID] [-json]`。
3. `bridge laneq enqueue ... -merge-source A[,B]
   -merge-source-record FILE [-merge-source-remote origin]`：在打开队列 DB
   **之前**预检；被拦时不创建 ticket，exit 3，并写入记账记录。
4. 结算 fail-closed：`SettleLane` 在分支不在 origin 时返回
   `branch_unpushed`，不得结算成功；显式 `-allow-unpushed` 才可越过，
   且 evidence 记录 `branch_pushed=false` / `branch_push_known=true`。

## 验收（failing-first）

先写脚本，未实现时运行：

```sh
bash scripts/acceptance-merge-source-precheck-20261220.sh .
# ACCEPTANCE_BEFORE_RC=1
# === PRECHECK exists source=fix/exists rc=2 ===
# 用法: bridge branch cleanup -source BRANCH [flags]
# FAIL: existing source not reported exists:
```

实现后：

```sh
bash scripts/acceptance-merge-source-precheck-20261220.sh .
# ACCEPTANCE_RC=0
# PRECHECK_EXISTS_RC=0 PRECHECK_MISSING_RC=3
# ENQUEUE_MISSING_RC=3 ENQUEUE_EXISTS_RC=0
# PASS: missing source blocked, existing source enqueued
# ok github.com/stickland1101/bridge/internal/lanelledger
# SETTLE_UNPUSHED_TEST_RC=0
```

脚本验收点：不存在的源支阻塞（exit 3）且不产生队列 ticket、写入记账；
存在的源支正常入队；未推送分支拒绝结算。

## 冒烟（真实 CLI + 真实 broker remote）

module: `cmd/bridge` + `internal/branchcleanup`

```sh
cd /work/bridge-mergeprecheck-1833
tmp=$(mktemp -d /tmp/.pi/agent/sessions/tmp/merge-precheck-smoke.XXXXXX)
go build -o "$tmp/bridge" ./cmd/bridge
"$tmp/bridge" branch precheck -dir . -remote origin -source beta \
  -record "$tmp/blocked.jsonl" -dispatch-id smoke-existing -json
"$tmp/bridge" branch precheck -dir . -remote origin \
  -source fix/merge-precheck-does-not-exist-20261220 \
  -record "$tmp/blocked.jsonl" -dispatch-id smoke-missing -json
```

verbatim（脱敏；remote 无凭据）：

```text
SMOKE_EXISTING_RC=0
{"status":"dispatchable","ok":true,"dispatchable":true,"remote":"origin",
 "sources":[{"source_branch":"beta","source_ref":"refs/heads/beta",
 "status":"exists","exists":true,
 "head":"a560ccf5c390724e9f40a2e642711389aedfffec"}]}

SMOKE_MISSING_RC=3
{"status":"blocked","ok":false,"dispatchable":false,"remote":"origin",
 "sources":[{"source_branch":"fix/merge-precheck-does-not-exist-20261220",
 "source_ref":"refs/heads/fix/merge-precheck-does-not-exist-20261220",
 "status":"missing","exists":false}],
 "blocked":["refs/heads/fix/merge-precheck-does-not-exist-20261220"]}

SMOKE_RECORD:
{"at":"2026-12-20T11:13:07Z","kind":"merge-source-blocked",
 "dispatch_id":"smoke-missing","remote":"origin",
 "source_ref":"refs/heads/fix/merge-precheck-does-not-exist-20261220",
 "status":"missing",
 "reason":"source branch is not advertised by the remote; do not dispatch a merge lane",
 "exit_code":3,
 "command_note":"git ls-remote --heads origin refs/heads/fix/merge-precheck-does-not-exist-20261220"}
```

## 测试

- `go test ./internal/branchcleanup ./internal/lanelledger ./cmd/bridge ./internal/lanequeue`：全部 ok。
- `go test ./...`：仅 `cmd/acp-remote` 的
  `TestEnvPairsForSessionTmpFallback` 失败，与本 lane 无关：harness 环境设置了
  `TMPDIR=/tmp/.pi/agent/sessions/tmp` 与 `BRIDGE_SESSION_TMP`，测试期望回退环境
  保持 `TMPDIR=/tmp`。未改动的包、清空该环境后通过：
  `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp go test ./cmd/acp-remote -run '^TestEnvPairsForSessionTmpFallback$' -count=1` -> ok。

## Gate0

- hostname: `3b8378512014`（仅记录，不据此证明沙箱）。
- `/work/bridge` 是 git repo；remote 已由 `insteadOf` 重写到 broker（配置来自
  `/tmp/.gitconfig`；github.com / git@github.com -> broker，cnb.cool -> cnb broker）。
- `/work` 可用空间：启动时约 103G，报告时 `91G`（≥20G）。
- 使用独立目录 `/work/bridge-mergeprecheck-1833`，未使用共享 checkout；
  临时文件在会话专属 tmp 下。

## 新问题

无。
