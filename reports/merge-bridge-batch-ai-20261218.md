# Bridge beta 合批 AI（2026-12-18，6219 批 AH 后）

- Lane：`fix/merge-bridge-batch-ai-20261218`
- Marker：`MERGE-BRIDGE-BATCH-AI-DONE`
- Trace：`9624dfba`
- 合入目标：`beta`（任务基线 `5decf0ccbc7b4863cb30096991280e171be71f92`）
- 代码合并提交：`4da99a2`（`Merge remote-tracking branch 'refs/remotes/origin/fix/merge-delete-branch-root-20261218' into beta`）

## Gate0 与隔离环境

- `hostname`：`1844bb7872ad`（非控制面 `hcss-ecs-47d5`）；`/work/bridge` 存在且 `git rev-parse --show-toplevel` 为 `/work/bridge`，是真实 git 仓；`df -hP /work`：`106G` 可用（>=20G）。
- 未触碰共享 checkout；隔离 clone 位于会话专属目录
  `/tmp/task-9624dfba-merge-bridge-batch-ai-20261218-keeper2333/repo`（唯一后缀含分支名与 `keeper2333`）。
- 目标仓既有 rewrite（`git config -l` 实测）：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/`
  与 `git@github.com:`；credential helper 为 `!cred-git-helper`。clone/fetch/push 均走该 broker URL，未匿名直连 GitHub。
- `GET $BRIDGE_CRED_URL/v1/capability/self` HTTP 200：`kind=git`、`repo=stickland1101/bridge.git`、`lane=9624dfba`、`merge_refs=["refs/heads/beta"]`，grants 的 `ref_allow` 含 `refs/heads/beta` / `fix/*` / `feat/*`，`force=false`、`delete=false`。凭据值未落盘、未入报告。

## 逐支祖先核对与合入

按任务给定 SHA/分支逐一核对（`git merge-base --is-ancestor <tip> 5decf0c`）：

| 批次 | 源分支 | 任务/远端 SHA | 祖先核对 | 处理 |
| --- | --- | --- | --- | --- |
| 6205 | `fix/merge-delete-branch-root-20261218` | `b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370` | NOT_ANCESTOR | 普通 merge 成功、无冲突，合入 `beta`；合并提交 `4da99a2`；源支保留未删 |
| 6156 | `fix/deploy-canary-gate-v2-20261218` | `32de7b4e0619267e1e62e7bd7f44e07c8f0eccf9` | ANCESTOR | no-op，仅记录 |
| 6188 | `fix/migration-worktree-preserve-20261218` | `b7b7aae59b4690b533a44ee411126a180470780c` | ANCESTOR | no-op，仅记录 |
| 6189 | `fix/deploy-manifest-unknown-20261218` | `e6af281671d3167a6c65c20dca1f54a0178ff50c` | ANCESTOR | no-op，仅记录 |
| 6191 | `fix/cred-broker-healthz-20261218` | `02618568cddf3a5ef2684ed2ab63b9161b4d11dc` | ANCESTOR | no-op，仅记录 |

- 无冲突支，未强解、未挑拣（cherry-pick）。
- 6205 变更范围：`cmd/bridge/branch.go`、`internal/branchcleanup/*`、`internal/credbroker/{capability,bundle,gitrelay,...}.go` 及测试/文档；核心为删除已合入 `fix/*`/`feat/*` 源支不再额外要求显式 `Grant.Delete`，同时保留静态 push scope/ref_deny/protected 门与 live ancestry 证明。
- 合并后 `git diff --check 5decf0c..HEAD`：PASS；`go build ./...`：PASS。

## 测试

隔离 clone 内、HEAD=`4da99a2`：

`go test -count=1 ./internal/credbroker ./internal/branchcleanup ./cmd/bridge`

结果原文（脱敏）：

```
tests_rc=0
ok  	github.com/stickland1101/bridge/internal/credbroker	73.716s
ok  	github.com/stickland1101/bridge/internal/branchcleanup	1.796s
ok  	github.com/stickland1101/bridge/cmd/bridge	41.939s
```

## 冒烟（真实二进制启动 / 接口真调用）

- 模块：`internal/credbroker`（GitRelay、BundlePush、healthz）、`internal/branchcleanup` + `cmd/bridge branch cleanup`、`cmd/bridge dash` 探活。
- 确切命令：`bash /tmp/task-9624dfba-merge-bridge-batch-ai-20261218-keeper2333/smoke/run-smoke.sh`
  （脚本真实 `go build` 出 `cred-broker` 与 `bridge`，启动本地真实 `git http-backend`、真实 cred-broker 数据/管理 socket、真实普通 lane capability（`delete_grant=absent`），真实执行 relay delete、bundle delete、CLI cleanup、未合入/受保护拒绝以及真实 `bridge dash` 探活）。
- 结果原文（脱敏，退出码 `smoke_rc=0`）：

```
smoke_rc=0
build=ok cred-broker=3feecfedd283 bridge=dcc04a7b7410
broker=ok healthz_http=200 body={"ok":true}
issue=ok token_kind=cbt lane=smoke-lane delete_grant=absent
relay_delete=ok rc=0 ref=refs/heads/fix/merged verified_absent=1
bundle_delete=ok http=200 body={"bytes":0,"deleted":true,"entry":"git/test","new":"0000000000000000000000000000000000000000","ok":true,"old":"aa348aa9864973f9199a16fff402861d85346d0b","ref":"refs/heads/feat/merged","repo":"owner/repo.git"} ref=refs/heads/feat/merged verified_absent=1
cli_delete=ok rc=0 source=refs/heads/fix/smoke-cli integration_tip=7c017af78f4e3a97e4707d41bd3eae5c47a97080 verified_absent=1
cli_unmerged=ok rc=2 status=skipped-not-merged branch_retained=1
relay_unmerged=ok rc=1 ref=refs/heads/fix/unmerged retained=1
bundle_unmerged=ok http=403 code=delete-denied ref=refs/heads/fix/unmerged retained=1
protected_main=ok cli_rc=2 relay_delete_rc=1 branch_retained=1
upstream_refs=beta,fix/unmerged,main,
dash=ok healthz_http=200 body={"ok":true} index_http=200
secret_scan=clean state_dir=/tmp/task-9624dfba-merge-bridge-batch-ai-20261218-keeper2333/smoke/state
SMOKE_OK relay_delete=1 bundle_delete=1 bridge_cli_delete=1 cli_unmerged=1 server_unmerged=1 protected_main=1 broker_healthz=1 dash_healthz=1
```

冒烟结论：修改涉及的三个模块（credbroker 删除路径、branchcleanup/CLI、bridge dash 探活）均有真实启动/关键路径/接口调用并通过；状态与输出 secret 扫描 `secret_scan=clean`。

## 推送与远端核对

- 仅推送 `beta` 一次与本支 `fix/merge-bridge-batch-ai-20261218`（同一快进 push，含代码合并与本报文）；未推 `main`，未强推，未删除任何远端源分支。
- 推送前 broker `ls-remote` 确认 `beta=5decf0ccbc7b4863cb30096991280e171be71f92`（任务基线未前进）。
- 最终远端 head 以推送后独立 `git ls-remote origin refs/heads/beta refs/heads/fix/merge-bridge-batch-ai-20261218` 实测与 `lane_notify done` 摘要为准。

## 新问题

无。
