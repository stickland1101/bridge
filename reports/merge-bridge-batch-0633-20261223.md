# MERGE-BRIDGE-BATCH-0633-DONE（8149 冲突跳过 / 8153 合入 beta）

- 日期：2026-12-22T23:29Z（UTC；批名 20261223）
- 任务：merge 批。已结算源支 8149 `fix/pipeline-autodeploy-wiring-check-20261223`、8153 `fix/dash-cutover-verify-r2-20261223`
- lane：`fix/merge-bridge-batch-20261223-0633`
- 目标：`beta`（起点 `b8c7d011f1835a916d0c04cb28c3c456a1ce99e8`）

## 1. Gate0 与环境

- 主机名：`c9dd51f89371`（12 位 hex；按规则不单独作为沙箱证明）。
- 正面核验：`/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` = true）；remote 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadof` 含 GitHub 与 cnb 的 broker rewrite；`credential.helper=!cred-git-helper`。无需手工补 rewrite。
- 磁盘：`df -h /work` → overlay 108G，可用 106G（≥20G，通过）。
- 隔离目录：`/work/bridge-merge0633`（唯一后缀，经 broker 全量 clone，`is-shallow-repository=false`；未使用共享 checkout）。会话专属临时目录：`/tmp/lane-merge-bridge-batch-0633/`。
- 同仓单写者核对：无其他 bridge merge 进程（`ps` 仅 `bridge serve`）；本宿主无 `~/.local/state/bridge/leases.json`/lane-inbox 活动租约；`/work` 下无并行 bridge merge lane（上一批 0548 已结算在 beta `b8c7d011`）。
- 备注：本会话在网关错误后迁移宿主；旧租约的隔离目录不在当前盘上，无法复用，故在现宿主重新 clone/merge，以下均为现宿主实跑结果。
- 结论：**Gate0 PASS**。

## 2. 源支核验（逐支 ls-remote + 祖先/独有 + 冒烟节）

| 源支 | ls-remote 头 | 相对 beta 祖先/独有 | 冒烟节 | 决定 |
|---|---|---|---|---|
| `fix/pipeline-autodeploy-wiring-check-20261223`（8149） | 存在 `69f43d25f1d377e699c19502c2978b136c3f33f4` | 非祖先（merge-base `493e7246`）；3 独有提交（`fix(pipeline): wire train_changes...`、`test(pipeline): pin disabled-owner...`、`docs(pipeline): settle...`）；beta 侧 24 独有 | 有：`reports/pipeline-autodeploy-wiring-check-20261223.md` §6，含真实 owner 冷启动冒烟与 pipeline 真行 + escape 冒烟 | **跳过（冲突）** |
| `fix/dash-cutover-verify-r2-20261223`（8153） | 存在 `72df66d4560a9406989fb2d79f60fc03020d540e` | 非祖先（merge-base `493e7246`）；3 独有提交（`checkpoint(dash-cutover-timer)...`、`fix(dash-cutover-timer): wire applied marker...`、`fix(dash-cutover-r2): fail closed...`）；beta 侧 24 独有 | 有：`reports/dash-cutover-verify-r2-20261223.md`「Real disposable smoke」+「Tests / checks」，真实 `bridge dash`/HTTP/CLI | **合并** |

合并前、合并后、推送前三次 `git ls-remote --heads origin` 头一致（未漂移）。

## 3. 合并

lane 从 `origin/beta@b8c7d011` 建分支，逐个 `--no-ff`：

```text
# 8149
$ git merge --no-ff origin/fix/pipeline-autodeploy-wiring-check-20261223
CONFLICT (content): Merge conflict in deploy/docker/healthcheck-reconciler-owner.sh
CONFLICT (content): Merge conflict in deploy/test_reconciler_owner_deploy.py
CONFLICT (content): Merge conflict in docs/lifecycle-registry.md
CONFLICT (content): Merge conflict in scripts/reconciler-owner-coldstart-smoke.sh
merge_pipeline_rc=1 -> git merge --abort（按规则冲突跳过）

# 8153
$ git merge --no-ff origin/fix/dash-cutover-verify-r2-20261223
14f211e33390bd15c213990bf0f6b2a4179705b4
merge_dash_rc=0
```

- 8149 冲突跳过（未合入）；8153 无冲突合入。
- 合后核对：`git merge-base --is-ancestor origin/fix/dash-cutover-verify-r2-20261223 HEAD` → rc=0（已包含）。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏 rc）

合后在 lane worktree 真跑：

```text
$ go build ./cmd/... ./internal/...
build_rc=0

$ go build -o /tmp/lane-merge-bridge-batch-0633/bridge ./cmd/bridge
bridge_build_rc=0

$ go test ./internal/dash ./cmd/bridge -count=1 -timeout 900s
ok   github.com/stickland1101/bridge/internal/dash  18.737s
ok   github.com/stickland1101/bridge/cmd/bridge     74.206s
test_rc=0

$ TMPDIR=/tmp/lane-merge-bridge-batch-0633/tmp BRIDGE_BIN=/tmp/lane-merge-bridge-batch-0633/bridge \
    bash scripts/verify-dash-cutover-applied.sh
shadow_integrity=OK applied=True read_only=True status=match pools=3
marker_integrity=OK applied=True reason=enabled
PASS applied=true and marker present
PASS rollback applied=false reason=rollback_disabled
APPLIED_VERIFY_RC=0

$ TMPDIR=/tmp/lane-merge-bridge-batch-0633/tmp BRIDGE_BIN=/tmp/lane-merge-bridge-batch-0633/bridge \
    bash scripts/verify-collect-dash-timer-solidify.sh
Ran 21 tests in 1.388s
OK
installer_test_rc=0
systemd_install_rc=0
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
install_check_rc=1（租约内 active 状态 UNKNOWN，预期）
postdeploy_timer_rc=2（db/dash.api UNKNOWN，预期）
freshness_timer_rc=1（租约内无数据 UNKNOWN，预期）
TIMER_VERIFY_RC=0

$ TMPDIR=/tmp/lane-merge-bridge-batch-0633/tmp BRIDGE_BIN=/tmp/lane-merge-bridge-batch-0633/bridge \
    bash scripts/verify-dash-shadow-diff-convergence.sh
ledger_integrity=OK rows=1
PASS shadow converged to match
DIFF_VERIFY_RC=0

$ python3 deploy/test_deploy_agent.py
Ran 22 tests in 3.376s
OK
deploy_agent_test_rc=0

$ python3 deploy/generate_container_spec.py --check
container spec up to date: 13 services
container_spec_check_rc=0

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8
registry_validate_rc=0
```

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 关键包构建 | `go build ./cmd/... ./internal/...` | `build_rc=0` | **PASS** |
| `internal/dash` + `cmd/bridge`（8153 修改） | `go test ./internal/dash ./cmd/bridge -count=1 -timeout 900s` | 2 包 ok（18.737s / 74.206s） | **PASS** |
| dash applied cutover（真启动 dash + HTTP + 真 CLI + marker） | `bash scripts/verify-dash-cutover-applied.sh` | `APPLIED_VERIFY_RC=0`；applied=true marker 0600；rollback 清 marker | **PASS** |
| collect-dash timer/compose（真实 systemd 目录安装 + verifier CLI） | `bash scripts/verify-collect-dash-timer-solidify.sh` | `TIMER_VERIFY_RC=0`；安装器 21 tests OK；生产 active 状态 UNKNOWN（租约不可读，预期） | **PASS** |
| dash shadow diff ledger 收敛（真 dash + JSONL 账本） | `bash scripts/verify-dash-shadow-diff-convergence.sh` | `DIFF_VERIFY_RC=0`；`PASS shadow converged to match` | **PASS** |
| deploy agent | `python3 deploy/test_deploy_agent.py` | `Ran 22 tests ... OK`，rc=0 | **PASS** |
| compose/容器 spec | `python3 deploy/generate_container_spec.py --check` | `container spec up to date: 13 services`，rc=0 | **PASS** |
| 登记面 | `python3 scripts/validate-lifecycle-registry.py` | `GREEN ... rows=111 ...`，rc=0 | **PASS** |

## 5. 推送与 beta 头

- 自己的分支：`git push origin fix/merge-bridge-batch-20261223-0633`。
- beta：`b8c7d011` → 本报告提交（fast-forward，`git push origin HEAD:beta` 仅一次，无 force）。
- 未直接推 `main`。

## 6. 源支删除尝试（403 清单）

| 源支 | 尝试 | 结果 |
|---|---|---|
| `fix/dash-cutover-verify-r2-20261223`（8153，已合入） | `git push origin --delete fix/dash-cutover-verify-r2-20261223` | **失败，RC=1**：`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；分支仍在 `72df66d4560a9406989fb2d79f60fc03020d540e` |
| `fix/pipeline-autodeploy-wiring-check-20261223`（8149） | 未尝试 | 未合入（冲突跳过），不应删除；仍在 `69f43d25` |

## 7. 登记面清单

- **registry**：本 merge 不新增登记面；8153 源支已更新 `docs/lifecycle-registry.md`（`BRIDGE_DASH_DB_READ_MARKER`、`BRIDGE_DASH_DB_READ_SHADOW_LEDGER`、`DASH_DB_READ_NOW_DATE`、`BRIDGE_DASH_COLLECT_INTERVAL`、`BRIDGE_DASH_COLLECT_TIMEOUT`，以及 `dash-db-read-shadow`/kill-switch 行）；`scripts/validate-lifecycle-registry.py` GREEN rc=0。8149 未合入，其 registry 改动未进入 beta。
- **env**：merge 本身无新 env 名；上列为 8153 带来。无 secret 值进入日志/报告；R2 marker 不需要 compose env 变更。
- **双写面**：无新增双写。dash DB 读切流为 shadow-only（legacy JSON+probe 仍权威），可选 JSONL 账本行固定 `applied=false/read_only=true`；未新增 DB 双写。
- **冲突面**：8149 与 beta 在 4 文件冲突（`deploy/docker/healthcheck-reconciler-owner.sh`、`deploy/test_reconciler_owner_deploy.py`、`docs/lifecycle-registry.md`、`scripts/reconciler-owner-coldstart-smoke.sh`），按规则整支跳过；8153 无冲突。
- **schema**：无。未新增迁移/DDL/SQL；新增持久化仅为 sidecar marker JSON 与可选 JSONL 账本。

## 8. 新问题

- 无新增代码问题。
- 观察项（非阻塞）：
  - 8149 源支与 beta 冲突被跳过，未合入；需源支 rebase/重做后再排 merge。
  - 8153 源支删除被 broker 403 拒绝，远端仍保留，需有删除权限的通道清理。

## 9. 结算

- MERGE-BRIDGE-BATCH-0633-DONE
- 8153 `fix/dash-cutover-verify-r2-20261223@72df66d4` 已合入 lane 并随 beta 一次 fast-forward 推送；8149 `fix/pipeline-autodeploy-wiring-check-20261223@69f43d25` 因冲突跳过、未合入。
- 冒烟：构建 PASS；`internal/dash`+`cmd/bridge` 测试 PASS；dash applied（真 HTTP/CLI/marker）PASS；timer/compose verifier PASS（生产 active 状态 UNKNOWN）；shadow ledger 收敛 PASS；deploy agent/compose spec/registry 校验 PASS。
- beta 头：`b8c7d011` → 本报告提交（fast-forward，仅一次）。
