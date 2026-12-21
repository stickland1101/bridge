# Bridge beta 合批 D

- Lane：`fix/merge-bridge-batch-d-20261218`
- Marker：`MERGE-BRIDGE-BATCH-D-DONE`
- Trace：`9546a6e3`
- 目标：基于 `beta=d9262fe` 续合批 D 候选；不强解、不 force、不推 `main`，`beta` 只 push 一次。

## Gate0 与隔离克隆

- `hostname=f2f7f891d3af`（不等于 `hcss-ecs-47d5`），`/work` 存在：Gate0 PASS。
- `/work/bridge/.git` 缺失按任务说明不阻塞；在会话目录 `/tmp/lane-merge-d-9460` 下通过 rewrite 隔离克隆 `https://github.com/stickland1101/bridge.git`。
- 全局 `/tmp/.gitconfig` 已存在 `code.stickland.top` 的 `insteadOf`（覆盖 `https://github.com/`、`git@github.com:`）与 `cred-git-helper`；仅核存在，未读取 token/凭据值。
- 续核 checkpoint：`fix/merge-bridge-batch-d-20261218@f031a38` 已基于 `beta=d9262fe` 合入前 3 支候选，从该头续做。

## 候选核对与合入结果

| 候选 | 源 SHA | 结果 | 说明 |
|---|---|---|---|
| 批 C `fix/integrate-bridge-batch-c-20261218` | 未推 | 跳过（不空等） | 初始及推 beta 前 `ls-remote`/`fetch` 均无该远端 ref |
| `fix/cnb-build-p0-20261217` | `1905e55` | 已合入 checkpoint | diff 仅配置级：CNB 升 8 核、砍 executor 出站镜像、Windows 构建移出关键路径、计时/日志；无密钥实值，引用既有环境变量，范围符合 |
| `fix/integrate-bridge-batch-b-20261218` | `9e878cf` | 已合入 checkpoint | 无冲突 |
| `fix/integrate-canary-gate-20261217`（含 `ec21c42`） | `ec21c42` | 已合入 checkpoint | 无冲突；迁移 V5 `deploy_canary_results` 唯一占用 |
| `fix/integrate-infra1-20261217`（含 `3accdd6`） | `3accdd6` | 跳过并点名 | `git merge --no-ff` 冲突 `internal/relay/relay.go`，已 abort，未强解 |
| `fix/integrate-infra2-20261217`（含 `8d6a560`） | `8d6a560` | 跳过并点名 | 冲突 `docs/bridge-unified-db-design.md`、`internal/bridgedb/schema.go`、`internal/bridgedb/store.go`；且 migration 编号冲突：其 `executor_memory_telemetry` 占 V5，与本批 `deploy_canary_results` V5 冲突（已 abort） |

## FAIL_TO_PASS 修前原文与修后回归

修前基线 `main=4c29f40` 实跑原文（canary gate 不存在）：

```
$ test -f deploy/deploy_canary_gate.py && echo EXISTS || echo MISSING
MISSING
$ python3 deploy/deploy_canary_gate.py --help
python3: can't open file '/tmp/lane-merge-d-9460/base/deploy/deploy_canary_gate.py': [Errno 2] No such file or directory
EXIT=2
$ test -f deploy/test_deploy_canary_gate.py && echo EXISTS || echo MISSING
MISSING
```

合入后定向测试（当前执行端实跑，全部 PASS）：

- Python：`deploy/test_deploy_canary_gate.py` Ran 17 tests OK（含 UNKNOWN 停止 `decision=stop`、不回滚、exit 3；definite failure 优先；四仓/凭据 exact-repo 形态门，cred 验收未缩）；`deploy/test_cnb_ifmodify.py` 3 OK；`deploy/test_dockerfile_control_git.py` 8 OK；`deploy/test_deploy_manifest.py` 10 OK；`deploy/test_manifest_compare.py` 12 OK。
- PASS_TO_PASS Python：`deploy/test_lane_notify_inbox.py` 14 OK。
- Go：`go test ./internal/bridgedb ./internal/stateowner ./cmd/bridge -count=1` PASS；`go build ./...` PASS；`go test ./internal/credgate ./internal/server ./internal/credtools ./internal/branchcleanup ./internal/dash ./internal/relay -count=1` PASS。

## 变更文件

`reports/merge-bridge-batch-d-20261218.md` 外，代码/配置/文档共 36 文件：

```
.cnb.yml
cmd/bridge/branch.go
cmd/bridge/branch_test.go
cmd/bridge/db.go
cmd/bridge/db_canary.go
deploy/deploy-manifest.py
deploy/deploy_canary_gate.py
deploy/manifest_compare.py
deploy/test_cnb_ifmodify.py
deploy/test_deploy_canary_gate.py
deploy/test_deploy_manifest.py
deploy/test_dockerfile_control_git.py
deploy/test_manifest_compare.py
docs/bridge-release-ci.md
docs/bridge-unified-db-design.md
docs/deploy-canary-gate-20261217.md
docs/integrate-canary-gate-20261217.md
docs/merge-branch-cleanup-20261216.md
internal/branchcleanup/branchcleanup.go
internal/branchcleanup/branchcleanup_test.go
internal/bridgedb/deploy_canary.go
internal/bridgedb/deploy_canary_test.go
internal/bridgedb/schema.go
internal/bridgedb/store.go
internal/dash/overview_colab_lanes_regression_test.go
internal/relay/fencing.go
internal/relay/relay.go
internal/relay/relay_lease_register_reject_test.go
internal/stateowner/owner.go
internal/stateowner/owner_test.go
reports/cnb-build-p0-20261217.md
reports/dash-colab-overview-20261218.md
reports/deploy-manifest-split-a-20261218.md
reports/deploy-manifest-split-b-20261218.md
reports/integrate-bridge-batch-b-20261218.md
reports/merge-delete-branch-20261218.md
```

## 新问题

- 批 C 远端分支在本次推 beta 前复核时仍未出现，未合并。
- infra1 冲突、infra2 冲突且存在 V5 migration 编号冲突，均跳过点名，未强解。
- 已合源支删除结果在最终结算回执列明；403 只试一次不重试。
