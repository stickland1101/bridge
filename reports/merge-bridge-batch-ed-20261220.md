# Bridge merge lane ED 结算（7161 sched-telemetry + 7167 promote-verify 报告 + 7168 merge-EC 报告）

MERGE-BRIDGE-ED-DONE

- Lane：`fix/merge-bridge-batch-ed-20261220`；Marker：`MERGE-BRIDGE-ED-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-ed-2344`（独立 clone，未复用共享 checkout）
- 会话临时目录：`/tmp/merge-ed-2344`（`TMPDIR`/构建/冒烟产物）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker；未匿名直连 github.com，凭据值未入日志/报告）
- 日期：2026-12-20（UTC）；结算时间 `2026-12-20T16:03:13Z`

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落点 | `hostname`=`3e3c55e93290`；workspace_info control=`hcss-ecs-47d5`、executor root=`/work/bridge`。12 位 hex 主机名本身不作沙箱证明，以下三项正面条件同时成立 | PASS |
| /work | 存在；`/work/bridge` 为 git 仓（`git rev-parse --is-inside-work-tree`=true） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，avail 105G（>= 20G） | PASS |
| insteadOf | `~/.gitconfig` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` -> broker rewrite；`credential.helper=!cred-git-helper` | PASS |
| 隔离 | `git clone https://github.com/stickland1101/bridge.git /work/bridge-merge-ed-2344` rc=0；会话专属 `/tmp/merge-ed-2344` | PASS |

Gate0 PASS；无 BLOCKED，无绕行 clone。

## 2. beta 头与源支核对（合并前 ls-remote / 逐支祖先核）

合前 `origin/beta`=`442b715bc2a8bc2c349f393535bb668f6be0efb4`（ls-remote 实核）。

| 任务/源支 | ls-remote 头 | 相对 beta | 独有内容 | 试合/处置 |
|---|---|---|---|---|
| 7161 `fix/sched-telemetry-policy-20261220` | `3ba94d598d576b76d3276ae97ec71241f957dc77` | rc=1（非祖先） | 18 文件 `+1453/-32`（bridgedb/dashcollect/sched/stateowner/cmd/bridge + 测试/报告/验收脚本） | 无冲突，**合入** |
| 7167 `fix/bridge-beta-promote-verify2303-20261220` | `d4373dd594d91222617bb426c9131b3a45bcaa01` | rc=1（非祖先） | 1 文件 `reports/bridge-beta-promote-verify2303-20261220.md` `+167` | 无冲突，**合入** |
| 7168 `fix/merge-bridge-batch-ec-20261220` | `784f763096f74631469249c5d97af4e2559b90bb` | rc=1（非祖先） | 1 文件 `reports/merge-bridge-batch-ec-20261220.md` `+108` | 无冲突，**合入** |

冲突跳过：无。

### 2.1 7167 指出的 deploy-manifest 计数不符（核实）

7167 报告称 EC 结算报告把 `feat/deploy-manifest-order-20261217` 记为“13 文件 +3365 含 `deploy/deploy_chain`”不准确。实测（本地对象，`55637e9` 为 `442b715` 第二父）：

```text
git diff --numstat 76abd30^ 55637e9
6 files changed, 1302 insertions(+)          # 实际唯一改动：internal/deployorder/*, cmd/deploy-order/*
git ls-tree -r --name-only 0897ee2 -- deploy/deploy_chain | wc -l   # 10
git ls-tree -r --name-only 442b715 -- deploy/deploy_chain | wc -l   # 10
git ls-tree -r --name-only 55637e9 -- deploy/deploy_chain | wc -l   # 0
```

判定：**7167 的计数偏差结论成立**。EC 报告的“13 文件 +3365 含 deploy_chain”不准确；该支实际为 6 文件 `+1302`，`deploy/deploy_chain` 是 main/PR#48 既有内容（实测 10 文件，7167 报告写 11，差 1，应予更正为 10）。代码与祖先关系本身成立。

## 3. 合并与推送（beta 只 push 一次）

```text
git checkout -b fix/merge-bridge-batch-ed-20261220 origin/beta    # 442b715
git merge --no-ff ... origin/fix/sched-telemetry-policy-20261220
# c3d1ef2e9bc4165d151b67129bd06e8a3f92ad63  MERGE_7161_RC=0
git merge --no-ff ... origin/fix/bridge-beta-promote-verify2303-20261220
# 50347aba6fc10e05e2d41518e1fbce00617f2eaa  MERGE_7167_RC=0
git merge --no-ff ... origin/fix/merge-bridge-batch-ec-20261220
# 0c87e81c577ca18b1a796b906c6f111ab38ce9a2  MERGE_7168_RC=0
git push origin HEAD:beta
# To https://code.stickland.top/.../bridge.git
#    442b715..0c87e81  HEAD -> beta
# PUSH_BETA_RC=0
```

推送后自核：`git ls-remote origin refs/heads/beta` = `0c87e81c577ca18b1a796b906c6f111ab38ce9a2`，与本地 HEAD 一致。beta 仅推送这一次。

## 4. 冒烟（模块 / 确切命令 / 结果原文 / rc）

| 模块 | 确切命令 | 结果原文（脱敏） | rc |
|---|---|---|---|
| sched-telemetry 真实二进制 + 真实 collect 两轮 + CLI 查询 + policy 兼容 | `export TMPDIR=/tmp/merge-ed-2344; bash test/sched_telemetry_policy_acceptance.sh` | `ACCEPTANCE_OK lifecycle=6 replenish=3 schema=10 capacity=0` | 0 |
| 受影响包测试 | `go test ./internal/bridgedb ./internal/dashcollect ./internal/sched ./internal/stateowner ./cmd/bridge -count=1` | `ok .../internal/bridgedb 5.278s`；`ok .../internal/dashcollect 2.321s`；`ok .../internal/sched 4.307s`；`ok .../internal/stateowner 0.619s`；`ok .../cmd/bridge 48.701s` | 0 |
| 全仓构建 | `go build ./...` | 无错误输出 | 0 |

冒烟三态判定：**PASS**（真实启动/真调用关键路径通过）。FAIL：无；UNKNOWN：无。

## 5. 源支删除尝试 / 403 清单

| 源支 | 命令 | 结果原文 | rc |
|---|---|---|---|
| `fix/sched-telemetry-policy-20261220` | `git push origin --delete ...` | `- [deleted]  fix/sched-telemetry-policy-20261220` | 0 |
| `fix/bridge-beta-promote-verify2303-20261220` | 同上 | `- [deleted]  fix/bridge-beta-promote-verify2303-20261220` | 0 |
| `fix/merge-bridge-batch-ec-20261220` | 同上 | `- [deleted]  fix/merge-bridge-batch-ec-20261220` | 0 |

- 删除后 `git ls-remote origin refs/heads/<branch>` 均 0 行，自核已删。
- 403/删除拒绝清单：**无**。
- 冲突跳过支：无（本批三支全部合入）。

## 6. 新问题

无新增阻塞问题。既有非阻塞观察（非本任务引入）：7161 报告披露的 broker 对空 receive-pack 探针返回 400 的兼容性问题，本次 `git 2.43.0` 普通 push 未复现（beta 与源支删除均 rc=0）；EC 报告计数偏差已按 §2.1 核实并更正。
