# Bridge merge lane EC 结算（7156 EB 报告支 + 7162 cleanup36 报告支 + 近端已结算代码支）

MERGE-BRIDGE-EC-DONE

- Lane：`fix/merge-bridge-batch-ec-20261220`；Marker：`MERGE-BRIDGE-EC-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-ec`（独立 clone，未复用共享 checkout）
- 会话临时目录：`/tmp/merge-ec-3bf52ad9`（`TMPDIR`/构建产物/冒烟状态）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 通路；未匿名直连 GitHub，凭据值未入日志/报告）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落点 | `hostname`=`08cef124923e`（非 `hcss-ecs-47d5`） | PASS |
| /work | 存在；`/work/bridge` 为 git 仓（`git rev-parse --is-inside-work-tree`=true） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，avail 106G（>= 20G） | PASS |
| insteadOf | `~/.gitconfig` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` -> broker rewrite | PASS |
| 隔离 | `git clone ... /work/bridge-merge-ec` rc=0；会话专属 `/tmp/merge-ec-3bf52ad9` | PASS |

Gate0 PASS；无 BLOCKED，无绕行 clone。

## 2. 源支核对（合并前 ls-remote + 祖先/冲突）

合前 `origin/beta`=`4ac4ec7bcb476edab768b8ad571af33a31c6d1c4`。

任务点名的报告支（附带，不占代码支名额）：

| 源支 / 任务 | ls-remote 头 | 相对 beta | 处置 |
|---|---|---|---|
| 7156 `fix/merge-bridge-batch-eb-20261220` | `40d6610ca00462f6b0bde905e9b83ca9425c435a` | rc=1（非祖先）；1 提交，仅 `reports/merge-bridge-batch-eb-20261220.md`（+80） | **合入**（无冲突） |
| 7162 `fix/cleanup-bridge36-20261220` | `a7826e3c8eaa945466891ea909713df4f04773a9` | rc=1（非祖先）；1 提交，仅 `cleanup36_report.md`（+218） | **合入**（无冲突） |

近端已结算代码支（取未合入、tip 带结算/DONE 标记且含非文档代码改动者，按提交时间近端优先，至多 5 支；逐支试合）：

| 源支 | tip | 独有内容 | 试合结果 | 处置 |
|---|---|---|---|---|
| `fix/spawn-verdict-table-20261220` | `604b305` | 19 文件 +1606/-7（`internal/tasklog` 等 + 报告） | 4 处 CONFLICT | **冲突跳过**（不强行解冲突） |
| `fix/laneq-auto-settle-20261219` | `cf9fd87` | 6 文件 +1765/-2（laneq 结算 + 报告/冒烟脚本） | 4 处 CONFLICT | **冲突跳过** |
| `fix/stale-investigate-comments-20261218` | `37a57b8` | 6 代码文件（credbroker/dash 清理） | 2 处 CONFLICT | **冲突跳过** |
| `feat/deploy-manifest-order-20261217` | `55637e9` | 13 文件 +3365：`internal/deployorder`、`cmd/deploy-order`、`deploy/deploy_chain/*`、测试与报告 | CLEAN（rc=0） | **合入** |
| `fix/capmint-placement-v2-20261217` | `04af980` | 25 代码文件 + 报告 | 9 处 CONFLICT | **冲突跳过** |

- 试合均在临时分支执行并 `merge --abort`，未在 beta 留半合状态。
- 冲突跳过支保留远端 ref，不删除。

## 3. 合并与推送（beta 只 push 一次）

```bash
git checkout -B beta origin/beta                 # 4ac4ec7
git merge --no-ff -m "merge(beta): batch EC 7156 fix/merge-bridge-batch-eb-20261220 report (MERGE-BRIDGE-EC)" origin/fix/merge-bridge-batch-eb-20261220
# dacc101  reports/merge-bridge-batch-eb-20261220.md | 80 +++++  MERGE_EB_RC=0
git merge --no-ff -m "merge(beta): batch EC 7162 fix/cleanup-bridge36-20261220 report (MERGE-BRIDGE-EC)" origin/fix/cleanup-bridge36-20261220
# 1a50c30  cleanup36_report.md | 218 +++++  MERGE_CLEANUP_RC=0
git merge --no-ff -m "merge(beta): batch EC feat/deploy-manifest-order-20261217 (MERGE-BRIDGE-EC)" origin/feat/deploy-manifest-order-20261217
# 442b715  Merge made by the 'ort' strategy.  MERGE_DEPLOY_RC=0
git push origin HEAD:beta
# To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
#    4ac4ec7..442b715  HEAD -> beta
# PUSH_RC=0
git ls-remote --heads origin beta
# 442b715bc2a8bc2c349f393535bb668f6be0efb4	refs/heads/beta
```

- 合后 beta 头（目标头）：`442b715bc2a8bc2c349f393535bb668f6be0efb4`（ls-remote 自核一致）。
- 推送前 `git fetch origin beta` 复核远端仍为 `4ac4ec7`（本地 HEAD 含之，UP_TO_DATE=yes），只 push 一次。
- 合后祖先核（按 tip sha）：`40d6610` rc=0；`a7826e3` rc=0；`55637e9` rc=0。

## 4. 合后验证（目标头 `442b715`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 全仓构建 | `env TMPDIR=/tmp/merge-ec-3bf52ad9 go build ./...` | 无错误输出；`BUILD_RC=0` | PASS |
| Go 关键包（受影响） | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-ec-3bf52ad9 go test -count=1 ./internal/deployorder ./cmd/deploy-order` | `ok .../internal/deployorder 0.138s`；`ok .../cmd/deploy-order 0.030s`；`GO_TEST_RC=0` | PASS |
| Go 主二进制包 | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-ec-3bf52ad9 go test -count=1 ./cmd/bridge` | `ok github.com/stickland1101/bridge/cmd/bridge 44.160s`；`BRIDGE_TEST_RC=0` | PASS |
| deploy 链回归 | `env TMPDIR=/tmp/merge-ec-3bf52ad9 python3 deploy/test_deploy_chain.py` | `Ran 13 tests in 0.937s` / `OK`；`PY_TEST_RC=0` | PASS |

三态判定：**PASS**（构建 PASS、关键包测试 PASS、冒烟 PASS；无 DEGRADED/FAIL/UNKNOWN 项）。

## 5. 冒烟（受影响模块，真实二进制启动 + 真调用关键路径）

受影响模块：`internal/deployorder` / `cmd/deploy-order`（有序部署状态机）。使用会话专属状态目录，命令无凭据。

```text
go build -trimpath -o /tmp/merge-ec-3bf52ad9/smoke/deploy-order ./cmd/deploy-order   # BUILD_BIN_RC=0
/tmp/merge-ec-3bf52ad9/smoke/deploy-order --manifest .../manifest.json --dry-run --json
# {"status":"DRY_RUN","phase":"new","release_id":"rel-ec","steps":["stage_lease_volume release=rel-ec","accept_pre (single-lease synthetic mock)","if UNKNOWN: stop (no replace, no rollback)","if FAIL: rollback_all image+acp_remote+lease_volume+config","replace_container_and_acp_remote image=bridge:ec acp_remote=acp-ec","relay constraints: --user 1000:1000 --env-file /home/collin/.config/bridge/relay.env mcp-relay-override=../codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace-override:ro","accept_post (single-lease synthetic mock)","if UNKNOWN: stop (no rollback)","if FAIL: rollback_all image+acp_remote+lease_volume+config","if PASS: done"]}
# DRYRUN_RC=0
/tmp/merge-ec-3bf52ad9/smoke/deploy-order --manifest .../manifest.json --state .../state.json --mock-pre PASS --mock-post PASS --json
# {"status":"PASS","phase":"done","release_id":"rel-ec","steps":["stage_lease_volume","accept_pre=PASS","replace_container_and_acp_remote","accept_post=PASS"]}
# RUN_RC=0
# state journal: release_id=rel-ec phase=done verdict=PASS
```

## 6. 源支删除尝试 / 403 清单

| 源支 | 命令 | 结果原文 | rc |
|---|---|---|---|
| `fix/merge-bridge-batch-eb-20261220` | `git push origin --delete ...` | `- [deleted]  fix/merge-bridge-batch-eb-20261220` | 0 |
| `fix/cleanup-bridge36-20261220` | 同上 | `- [deleted]  fix/cleanup-bridge36-20261220` | 0 |
| `feat/deploy-manifest-order-20261217` | 同上 | `- [deleted]  feat/deploy-manifest-order-20261217` | 0 |

- 403/删除拒绝清单：**无**。
- 冲突跳过支未合入，故不删除。

## 7. 新问题

无新增阻塞。4 支近端代码支因与 beta 冲突按规则跳过（`spawn-verdict-table`、`laneq-auto-settle`、`stale-investigate-comments`、`capmint-placement-v2`），留待各自 rebase 后由后续 merge 批处理。
