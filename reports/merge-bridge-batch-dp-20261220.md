MERGE-BRIDGE-DP-DONE

# Bridge merge lane DP 结算（DN/DJ/cleanup32 报告支 + 5 代码支 -> beta）

- Lane：`fix/merge-bridge-batch-dp-20261220`；Marker：`MERGE-BRIDGE-DP-DONE`
- 仓库：`bridge`；隔离目录：`/work/bridge-merge-dp-20261220-100634-12317`（唯一后缀 `20261220-100634-12317`，独立 clone，未复用共享 checkout；本 lane 前一隔离目录因会话迁移被回收，按磁盘现状重建）
- 会话临时目录：`/tmp/lane-fix-merge-bridge-batch-dp-20261220`（`TMPDIR`/`GOCACHE`/构建产物/日志）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 通路；未匿名直连 GitHub，凭据未入日志/报告）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落点 | 12 位 hex `hostname`（各次会话不同，仅记录，**不单独作沙箱证据**） | 记录 |
| /work | 存在 | PASS |
| checkout | `/work/bridge` 为 git 仓（`git rev-parse --is-inside-work-tree` = true）；`origin` 指向 broker | PASS |
| insteadOf | `url.https://code.stickland.top/…github/.insteadof https://github.com/`、`git@github.com:`、cnb 两组均在 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 >=100G（>=20G） | PASS |
| 隔离 | clone 带唯一后缀；会话专属 `/tmp/lane-<branch>/` | PASS |

Gate0 PASS；无 BLOCKED，无绕行 clone。

## 2. 合前核验（ls-remote + 祖先/独有 + 冒烟节 + 冲突预判）

任务点名的 3 个报告支（本轮开始时远端快照）：

```text
$ git ls-remote origin refs/heads/fix/merge-bridge-batch-dn-20261220   # 0 行
$ git ls-remote origin refs/heads/fix/merge-bridge-batch-dj-20261220   # 0 行
$ git ls-remote origin refs/heads/fix/branch-cleanup32-20261220        # 0 行
$ git ls-tree --name-only origin/beta reports/ | rg 'merge-bridge-batch-dn|merge-bridge-batch-dj|branch-cleanup32'
reports/branch-cleanup32-20261220.md
reports/branch-cleanup32-20261220.postpush.txt
reports/branch-cleanup32-20261220.tsv
reports/merge-bridge-batch-dj-20261220.md
reports/merge-bridge-batch-dn-20261220.md
```

结论：3 支均已被并发 lane 合入 `beta`（历史含 `a6801c3`/`89a3a80`/`0aea639`/`680be1d` 等 merge）并已删除远端 ref；本轮 **no-op**，不重复合并、不重复删除。纯报告支，无功能冒烟（其报告本身已含各自冒烟/测试节）。

代码支（逐支 `git merge-base --is-ancestor <tip> beta` 初始 rc=1，即非已祖先；逐一 `git merge` 实测 rc=0，无冲突）：

| 源支 | tip | 独有内容（合入 beta 的增量） | 冒烟节查收 | 冲突预判 | 结论 |
|---|---|---|---|---|---|
| `fix/laneq-shadow-wiring-20261220` | `5c49eb2` | 10 文件 +953/-2：`internal/laneqshadow`、`cmd/laneq-shadow-seed`、cron/systemd env、`scripts/laneq-shadow-owner-smoke.sh` | 支内自带真启动 smoke 脚本 | merge rc=0 | 合入 |
| `fix/unicom-codeg-auto-20261220` | `ea7d01c` | 5 文件 +392/-3：`internal/router` Windows adapter、`cmd/acp-remote` 测试、canary 文档/报告 | 报告「测试与冒烟」节：router/preflight/pathmap、acp-remote 合成后端冒烟、bridge 包 | merge rc=0 | 合入 |
| `fix/dash-session-count-recheck-20261218` | `2de57dc` | 5 文件 +228/-13：`internal/dash` overview/session registry、报告 | 报告「冒烟（dash 真启动 + /api/state 真调用）」节 | merge rc=0 | 合入 |
| `fix/lane-notify-done-gate-20261216` | `4c367ca` | 5 文件 +594/-19：`deploy/lane_inbox.py`、`deploy/codeg-mcp-workspace.py`、测试、文档、报告 | 报告「测试」节：19 tests OK + CLI 冒烟 | merge rc=0 | 合入 |
| `feat/deploy-chain-gpt62sol-20261216` | `1858e23` | 13 文件 +3365：`deploy/deploy_chain/*`、`deploy-chain.py`、`deploy/test_deploy_chain.py`、报告 | 报告含离线回归测试（`python3 deploy/test_deploy_chain.py`） | merge rc=0 | 合入 |

未合：其余分支中与 `beta` 真实冲突的支一律跳过（不强行解冲突）；`beta`/`main` 为保护支不删。

## 3. 合并

批次起点 `origin/beta`=`fa41069`（Merge … branch-cleanup34 …）。5 支逐一合并，全部 `Merge made by the 'ort' strategy.` rc=0，无冲突、无跳过：

```text
d2f55c3 Merge … fix/laneq-shadow-wiring-20261220
5ee873a Merge … fix/unicom-codeg-auto-20261220
6571f1e Merge … fix/dash-session-count-recheck-20261218
b734af0 Merge … fix/lane-notify-done-gate-20261216
7ee2f93 Merge … feat/deploy-chain-gpt62sol-20261216
```

push 前再次 `git fetch origin beta`：`origin/beta`=`cb463fd`（另一 lane 又推进），非本地 HEAD 祖先（rc=1），先合回：

```text
$ git merge --no-edit origin/beta
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-dr-20261220.md | 69 ++++++++++++++++++++++++
MERGE_BETA_RC=0
最终待推 beta 头：85afde470c1b03370da26d46c702261eb87c197e
```

合后 5 个源支 tip 均为最终 `beta` 祖先（`git merge-base --is-ancestor` 全部 rc=0）。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏含 rc）

| 模块 | 确切命令 | 结果原文（脱敏，含 rc） | 判定 |
|---|---|---|---|
| `internal/laneqshadow` | `go test ./internal/laneqshadow -count=1 -timeout 180s` | `ok  github.com/stickland1101/bridge/internal/laneqshadow  0.593s`；rc=0 | PASS |
| `internal/router` | `go test ./internal/router -count=1 -timeout 180s` | `ok  github.com/stickland1101/bridge/internal/router  7.659s`；rc=0 | PASS |
| `internal/dash`（本批新增用例） | `go test ./internal/dash -run 'TestOverviewTranscriptOnlyRegistryKeepsCardSessions' -count=1 -timeout 180s` | `ok  github.com/stickland1101/bridge/internal/dash  0.055s`；rc=0 | PASS |
| `cmd/acp-remote`（Windows 自动目标真调用） | `go test ./cmd/acp-remote -run '^TestWindowsAutoTargetKeepsWindowsPaths$' -count=1 -v -timeout 180s` | `[acp-remote] DISPATCH-DECISION trace=windows-auto-smoke decision=selected backend=unicom tier=resident …`；`--- PASS: TestWindowsAutoTargetKeepsWindowsPaths`；`ok … 0.059s`；rc=0 | PASS |
| laneq shadow 真启动 | `bash scripts/laneq-shadow-owner-smoke.sh` | `list_before: tickets=6 queued=6`；`serve_once_rc=0`；`tick: dispatched=1 requeued=0 failed=0 …`；`sink_ledger: … records=1 non_shadow=0 shadow_ok=1`；`shadow_evidence: records=1 all_mode=shadow all_outcome=shadow all_http=200 codeg_hits=0`；`SMOKE_OK shadow_owner_isolated seed_rc=0 list_before_rc=0 serve_once_rc=0 list_after_rc=0 status_rc=0`；rc=0 | PASS |
| `deploy/lane_inbox.py` | `python3 deploy/test_lane_notify_inbox.py` | `Ran 19 tests in 0.597s` / `OK`；rc=0 | PASS |
| `deploy/codeg-mcp-workspace.py` | `python3 deploy/test_codeg_mcp_workspace_socket.py` | `Ran 30 tests in …` / `OK`；rc=0 | PASS |
| `deploy/deploy_chain` | `python3 deploy/test_deploy_chain.py` | `Ran 13 tests in 6.415s` / `OK`；rc=0 | PASS |
| `cmd/bridge` CLI 真启动 | `go build -trimpath -o $S/bin/bridge ./cmd/bridge`；`$S/bin/bridge --help`；`$S/bin/bridge status`；`$S/bin/bridge db migrate -db $S/smoke.db` | `CLI_BUILD_RC=0`；`HELP_RC=0`；`STATUS_RC=0`（`no backend config found: …/backends.json` / `status: no backends configured …`）；`DBMIGRATE_RC=0`（`migrated: …/smoke.db` / `schema: 8 (binary 8)` / `status: ok`） | PASS |
| 全仓构建 | `go build ./...`（240s 上限） | rc=124（机器高负载下超时，非编译错误；定向包与主二进制均构建通过） | UNKNOWN |

补充（FAIL/UNKNOWN 如实记，不冒充）：本 lane 早前一次 `go test ./internal/dash` 全包运行失败于两个环境敏感既有项：`TestCredsBrokerModeDashWithoutMasterKey`（`listen unix …/admin.sock: bind: invalid argument`，纯 TMPDIR 路径过长环境问题，干净 `origin/beta` 基线同样 FAIL）与 `TestTwoPassiveDashboardsLeaveStateUntouched`（`Relay 执行端` 源 `stale=true`，缺源不按 0；隔离重跑通过；`reports/merge-bridge-batch-dj-20261220.md` 已记录同类 flake）。与本批合并内容无关，本批新增 dash 用例 PASS。

冒烟综判：**PASS**（真实启动/关键路径/接口真调用均有；`go build ./...` 记 UNKNOWN 不抬为 PASS）。

## 5. push 与源支删除

`beta` 仅 push 一次：

```text
$ git push origin beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   cb463fd..85afde4  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
85afde470c1b03370da26d46c702261eb87c197e  refs/heads/beta
```

源支删除（各支一次，不重试）：

| 源支 | 删除后 ls-remote |
|---|---|
| `fix/laneq-shadow-wiring-20261220` | 0 行（已删除） |
| `fix/unicom-codeg-auto-20261220` | 0 行（已删除） |
| `fix/dash-session-count-recheck-20261218` | 0 行（已删除） |
| `fix/lane-notify-done-gate-20261216` | 0 行（已删除） |
| `feat/deploy-chain-gpt62sol-20261216` | 0 行（已删除） |

说明：删除命令在会话迁移前已执行，迁移导致命令回显丢失；事后 `git ls-remote` 逐支复核均为 0 行。**403 清单：无**（无残留 ref，无 403 证据）。3 个报告支在合入时已由并发 lane 删除，本轮未重复删除。保护支 `main`/`beta` 未删。

## 6. 新问题

无。（附注：本 lane 期间会话多次迁移，隔离 clone 按磁盘现状重建；非 bridge 代码缺陷。`go build ./...` 在高负载下超时记 UNKNOWN，定向构建/测试均通过。）

## 7. 推送本分支

本报告提交在 `fix/merge-bridge-batch-dp-20261220`（基于已推 `beta` `85afde4`），推送该分支；`beta` 不再二次推送。

`MERGE-BRIDGE-DP-DONE`
