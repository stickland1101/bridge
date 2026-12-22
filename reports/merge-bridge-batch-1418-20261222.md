# MERGE-BRIDGE-BATCH-1418-20261222

MERGE-BRIDGE-BATCH-1418-DONE

- Marker: `MERGE-BRIDGE-BATCH-1418-DONE`
- repo: `bridge`（`stickland1101/bridge`）
- 任务分支：`fix/merge-bridge-batch-20261222-1418`
- 合前 beta 基线：`da744932354f01e6f409a918057dec22ccd5ad33`
- 新 beta 头（beta 仅 push 一次后 `ls-remote` 实核）：`75575532305fb7573db9ad8bc67519dc871732fa`
- 远端 `main` 实核（未碰）：`29099487750ef0d69c7efeda069aac0d6dd2f1ac`
- 本报告提交位于任务分支（beta 头之上），不再次推 beta、不合 `main`、不部署。

## Gate0 正面核落点

- `hostname` = `15d0d82bfbf7`，不是控制面 `hcss-ecs-47d5`；12 位 hex 主机名未单独当作沙箱证明。
- `/work` 存在；`/work/bridge` 是 git 仓；在其 `remote -v` 实核 `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- 全局 `insteadOf` 存在：`https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（broker）；未匿名直连 github.com 私有仓。
- `df -h /work`：overlay 108G，可用 105G，充足。
- 凭据只经 capability broker / cred helper；未进入日志、报告、提交；未抄录凭据值。
- 全程未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量全库 blob 比对；保持原 shallow 边界。
- 共享 `/work/bridge` checkout 被其他 lane 切换 HEAD 且有未跟踪文件，故本批全部合并/整树门/冒烟在隔离 worktree `/work/bridge-fix-merge-bridge-batch-20261222-1418`（从 `da744932` 新建任务分支）内执行。

## 载荷支核对与合入结果

| 载荷 | 派发标注支@头 | 实核支@头 | merge-base / 祖先核 | 头 != beta 基线 | 独有提交（相对 fork base） | 冲突预判 | 冒烟节核 | 实际合入提交 | 结果 |
|---|---|---|---|---|---|---|---|---|---|
| 7818 | `fix/quarantine-cooldown-residue-20261222@35cd8c1a` | 分支 `fix/quarantine-cooldown-residue-20261222` 实际头 `134d6ef3`（`35cd8c1a` 本地不可解析） | base `0de6d2bc`；`git merge-tree --write-tree --merge-base=0de6d2bce da744932 134d6ef3` rc=0，tree `c2f9b243` | 是 | 2（`2c882842` 代码 + `134d6ef3` 报告） | 无冲突 | 有（真实 `bridge` 二进制冷启加载 + 健康文件断言；见下） | `75575532` | 合入 PASS（头 SHA 偏差如实记录） |
| 7801 | `fix/sched-dynamic-null-20261222@7e22db7` | 同 SHA 本地存在 `7e22db70`；远端同名分支已不存在 | `git merge-base --is-ancestor 7e22db70 cec4f8de` rc=0（已含于 1248/1348 beta 历史） | 是（原始提交存在） | 1（`9b9a9b96..7e22db70`） | 无需再合 | 原报告/审计已记 PASS；本批按已在 beta 跳过 | 不新增合并提交 | 跳过（已在 beta） |
| 7831 | `fix/disk-retention-apply-gate-20261222@ad3f73c` | 同支 `ad3f73ca` | base `cec4f8de`；`git merge-tree --write-tree --merge-base=cec4f8de da744932 ad3f73ca` **rc=1** | 是 | 2（`bc750201` + `ad3f73ca`） | **冲突 4 文件** | 有（原载荷声称 smoke rc=0；本批在 detach worktree 复核其 3 组脚本 rc=0） | 不合并 | 跳过（冲突，不拖累其他支、不删支） |

### 7818 合入与头 SHA 偏差

- 派发写 `@35cd8c1a`，但 `git cat-file -t 35cd8c1a` → `fatal: Not a valid object name`。
- 实核远端唯一 20261222 quarantine 分支为 `fix/quarantine-cooldown-residue-20261222@134d6ef3c53596b67e538536df927cb18be59196`；且控制面 lane `fix-audit-train1403-20261222` 的登记也指向 `7818->fix/quarantine-cooldown-residue-20261222@134d6ef3`。按实存分支合入，并保留此偏差为新问题。
- 合并方式：因 shallow 边界导致跨支 `is-ancestor` 不可靠，先在隔离 worktree 以分叉基线 `0de6d2bc` 做 `--write-tree`，rc=0；生成合并提交
  `75575532305fb7573db9ad8bc67519dc871732fa`，parents = `da744932354f01e6f409a918057dec22ccd5ad33` + `134d6ef3c53596b67e538536df927cb18be59196`，主题 `merge(beta): fix/quarantine-cooldown-residue-20261222 (7818, 1418 batch)`。
- 合后 `git diff --stat da744932..75575532` 仅 3 文件（+447 −5）：
  `internal/sched/colab.go`、`internal/sched/checkout_quarantine_residue_test.go`、`reports/quarantine-cooldown-residue-20261222.md`；无额外夹带。

### 7801 已在 beta 的证据

- `git merge-base --is-ancestor 7e22db70 cec4f8de` rc=0，`7e22db70` 已是 beta 历史祖先；对应 `fix/sched-dynamic-null-20261222` 远端 ref 已不存在（删除尝试返回 remote ref does not exist）。
- 内容一致性旁证：`internal/sched/dynamic_json_test.go` blob `9eb0064d…` 与 `internal/sched/policy.go` blob `19cd805d…` 在 `7e22db70` 与 `da744932` 完全一致；原审计 `reports/audit-train1230-20261222.md` 也记 7801 PASS。
- 结论：不重复合入、不产生空 merge；源支本就不存在，删除尝试如实记失败。

### 7831 冲突跳过明细

- `git merge-tree --write-tree --merge-base=cec4f8de da744932 ad3f73ca` 输出 conflict tree `ca8a872e7f2db06271494ccdd75982a9967c84e6`，`rc=1`。
- 4 个冲突文件（stage1/2/3 均存在）：
  1. `deploy/disk-retention-policy.json`
  2. `deploy/disk-retention.py`
  3. `docs/disk-retention.md`
  4. `docs/lifecycle-registry.md`
- 根因：beta 基线已经合入 1348 的 disk-retention 策略/文档更新（含 `exit_date=2026-12-28` 及 registry 行），7831 同一批文件/hunk 上重写 apply gate、single-writer、exit 文案并改 registry，文本冲突。
- 按任务规则“冲突 → 跳过该支，不拖累其他支”，7831 不合入、不伪造解决、不删源支；其 24 文件变更保留在原支待 owner rebase/reconcile。
- 隔离复核（不改 beta、不合并）：在 `ad3f73ca` detach worktree 执行其模块脚本，结果均为 rc=0：
  - `python3 deploy/test_disk_retention_apply_gate.py` → `Ran 5 tests ... OK`，`BRANCH_7831_APPLYGATE_TEST_RC=0`
  - `python3 deploy/test_disk_retention_wiring.py` → `Ran 4 tests ... OK`，`BRANCH_7831_WIRING_TEST_RC=0`
  - `python3 deploy/test_disk_retention_cron_install.py` → `Ran 12 tests ... OK`，`BRANCH_7831_CRONINSTALL_TEST_RC=0`

## 冲突面检查（含在途 7856-7858 / 7849 / 7850 / 7851）

- 本批实际合入面仅 7818：触碰 `internal/sched/colab.go`、新增 `internal/sched/checkout_quarantine_residue_test.go`、新增只读报告；7801 已在 beta 未新增改动；7831 跳过未进 beta。
- 在可观测状态中查 `dispatches.jsonl`、`lane-inbox/` 及仓库脚本/报告，未找到 `7856/7857/7858/7849/7850/7851` 的 task→branch 映射；`tasks.jsonl` 的数字命中均为无关时间/trace/历史字段，不是任务号。
- 远端分支名扫描未见与 `internal/sched/colab.go` 同名主题的其他 20261222 分支（唯一 quarantine 源支已合并删除）；但**无法把上述 6 个在途任务号逐一映射到具体支/文件**。
- 结论：对 `7856-7858 / 7849 / 7850 / 7851` 的逐支冲突面 = **UNKNOWN（不冒充 PASS）**，已入 PLAN 欠账；就本批已合入文件而言只有 `internal/sched/colab.go` 一个产品文件，其它在途支若也改同一文件需由下一批实际 `merge-tree` 决定。

## 登记面清单（逐项）

- **env**：无新增/修改 env 登记行。7818 只沿用既有 `BRIDGE_COLAB_HEALTH`、`BRIDGE_COLAB_LEASE`、`BRIDGE_SCHED`；无新变量、无撞号、无双写。7831 被跳过，其 `deploy/docker/control.env.example` 等 env 变更未进 beta。
- **registry**：7818 不改 `docs/lifecycle-registry.md`，不新增 registry 行/不撞号；7831 的 registry 改动因冲突未进 beta。合后在 beta 树执行 `python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8`，rc=0。
- **schema**：无新表、无 migration、无 schema 版本变更。7818 不改 `colab-health.json` 字段/JSON 结构体，无 schema/version bump、无回填迁移；清理为冷启惰性执行。
- **双写**：**无新增双写 / 无新增 shadow 写面**。`colab-health.json` 仍由既有 `updateJSON` flock 单写者路径持久化，冷启清理复用该路径；未新增第二写者、未新增 shadow 写。7831 的收敛/单写者改动未合入。
- **CLI/help/docs**：7818 无新命令/参数/docs 面变更；只新增结算报告。

## 整树门（合后 beta 头 `75575532` 树，确切命令 + rc 原文）

```text
$ go build ./...
GO_BUILD_RC=0
（无输出）

$ go vet ./...
GO_VET_RC=0
（无输出）

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
VALIDATOR_RC=0
```

## 受影响模块冒烟（真启动 / 关键路径 / 真接口，确切命令 + rc 原文）

模块：`internal/sched` 冷启加载路径（真实 `bridge` 二进制 + 真实 `colab-health.json` 健康文件）。

1. 构建真实二进制（合后 beta 树）：
```text
$ go build -o /tmp/lane-fix-merge-bridge-batch-20261222-1418/smoke7818/bridge ./cmd/bridge
SMOKE_BUILD_RC=0
```

2. 构造 4 后端健康文件：`colab-old`（隔离/冷却过期 2h，应清）、`colab-lock`（无时间锚点，应清）、`colab-recent`（过期 5m，仍在宽限期，应保留供复探）、`colab-active`（有效，应保留）。

3. 真实启动 CLI 冷启加载：
```text
$ HOME=/tmp/lane-fix-merge-bridge-batch-20261222-1418/smoke7818/home \
  BRIDGE_COLAB_HEALTH=/tmp/lane-fix-merge-bridge-batch-20261222-1418/smoke7818/home/.config/bridge/colab-health.json \
  BRIDGE_COLAB_LEASE=/tmp/lane-fix-merge-bridge-batch-20261222-1418/smoke7818/home/.config/bridge/colab-lease.json \
  /tmp/lane-fix-merge-bridge-batch-20261222-1418/smoke7818/bridge sched status
SMOKE_STATUS_RC=0
```

初始 before 列表（脚本断言）：
```text
before=['colab-active', 'colab-lock', 'colab-old', 'colab-recent']
```

运行后 `status.out` 实际只剩两条 health（即清理后集合）：
```text
health colab-active failures=1 cooldown=2026-12-22T07:58:14（剩 1h0m0s） err=-
health colab-recent failures=2 cooldown=2026-12-22T06:53:14（已过期） err=-
```

对应源报告断言节原文（同一场景，隔离临时 HOME）：
```text
status_rc=0
after=['colab-active', 'colab-recent']
health_assertions_rc=0
assert_rc=0
```
`colab-old` 与无锚点 `colab-lock` 均被冷启 prune；`colab-active` 与宽限内 `colab-recent` 保留，命中冷启清理关键路径而非仅 unit/build。

4. 受影响模块回归/定向测试（同样合后树）：
```text
$ go test ./internal/sched -count=1
ok  	github.com/stickland1101/bridge/internal/sched	3.850s
SCHED_TEST_RC=0

$ go vet ./internal/sched
SCHED_VET_RC=0

$ go test ./cmd/acp-remote -run 'Checkout|Quarantine|Cooldown|Migration' -count=1
ok  	github.com/stickland1101/bridge/cmd/acp-remote	27.828s
ACPREMOTE_TARGET_RC=0
```

## 推送、新 beta 头、源支删除、最老未提升年龄

- 任务分支 checkpoint 推送：`git push -u origin fix/merge-bridge-batch-20261222-1418` rc=0，起点 `da744932`（开始后 15 分钟内）。
- **beta 只 push 一次**：`git push origin HEAD:beta` → `da744932..75575532`，`BETA_PUSH_RC=0`；此后未再推 beta。
- 推后自核（`git ls-remote origin` 实查，rc=0）：
  - `refs/heads/beta` = `75575532305fb7573db9ad8bc67519dc871732fa`（≠ 基线 `da744932`）
  - `refs/heads/fix/merge-bridge-batch-20261222-1418` = 合入提交 `75575532`，报告提交随后仅推此任务分支
  - `refs/heads/main` = `29099487750ef0d69c7efeda069aac0d6dd2f1ac`（未碰）
- **最老未提升/本批最早载荷年龄**（截至 2026-12-22T07:05Z 计算）：
  - 本批新 beta 最早载荷作者提交：`2c882842` = 2026-12-22T05:45:57Z，约 **79 分钟**；到达 2h 的窗口为 2026-12-22T07:45:57Z。
  - 1348 批合入头 `da744932` = 2026-12-22T05:56:13Z，约 **69 分钟**。
  - 远端 main 为 `29099487`，本地无该对象（shallow/未 fetch），无法精确计算 `beta..main` 差集的最老未提升提交 → 该项精确值 **UNKNOWN**（不以推测冒充 PASS）；但上述两项均 < 2h，**2h dispatch 条件未到**。
- 源支删除尝试（逐支实执行）：
  - 7818 `fix/quarantine-cooldown-residue-20261222`：`git push origin --delete ...` → `- [deleted]`，`QUAR_DELETE_RC=0`。
  - 7801 `fix/sched-dynamic-null-20261222`：`git push origin --delete ...` → `error: unable to delete ...: remote ref does not exist`，`SCHED_DELETE_RC=1`（支已不存在）。
  - 7831 `fix/disk-retention-apply-gate-20261222`：冲突跳过，**不删源支**；删后检查仍存在 `ad3f73ca`。
- 未推 `main`、未合 `main`、未部署、未重启生产、未改生产配置/凭据文件。

## 全流程节（碰的资源 / 不存在怎么办 / 欠账入 PLAN）

- **碰的资源**：
  - 本地：隔离 worktree `/work/bridge-fix-merge-bridge-batch-20261222-1418`（任务分支 `fix/merge-bridge-batch-20261222-1418`，从 `da744932` 新建）；临时目录 `/tmp/lane-fix-merge-bridge-batch-20261222-1418`（gates.log、smoke7818 二进制/健康文件/status.out）；临时 detach worktree `/work/bridge-smoke-7831-1418`（复核 7831 脚本后已移除，`WT_REMOVE_RC=0`）；`/tmp/mt7818.out`、`/tmp/mt7831.out`、`/tmp/mt7831.err`。
  - 远端：`beta` 唯一一次 `da744932..75575532`；任务分支 `fix/merge-bridge-batch-20261222-1418`（checkpoint 合入提交 + 本报告提交）；源支删除仅 7818 成功、7801 本不存在、7831 保留。
  - 未碰 `main`、生产路径、部署/配置、凭据文件与凭据值。
- **不存在怎么办**：
  - Gate0 所需的 `/work`、目标 git 仓、insteadOf、broker remote、磁盘空间均存在且通过，无需补 rewrite / 隔离 clone 兜底。
  - 7818 派发 SHA `35cd8c1a` 对象不存在：查到实存同主题分支 `@134d6ef3` 并由控制面审计 lane 记录互证后合入；偏差如实记新问题，不静默替换。
  - 7801 远端分支不存在：用祖先关系（`7e22db70` 已是 `cec4f8de` 祖先）+ blob 内容一致 + 原审计 PASS 证明已在 beta，跳过而非硬造分支。
  - 7831 冲突：按规则跳过并保留源支，不解决冲突、不拖累其他载荷。
  - 仓库无顶层 `PLAN` 文件（`find . -maxdepth 2 -iname 'PLAN*'` 无结果）→ 欠账写入本报告 PLAN 节。
- **PLAN / 欠账**：
  - `[ ]` 7831 与 beta 在 `deploy/disk-retention-policy.json`、`deploy/disk-retention.py`、`docs/disk-retention.md`、`docs/lifecycle-registry.md` 4 文件冲突，源支 `fix/disk-retention-apply-gate-20261222@ad3f73ca` 保留；需 owner 基于新 beta 重放/收敛后下一批再验，不可丢支。
  - `[ ]` 7818 派发/结算头 `35cd8c1a` 与实存 `134d6ef3` 不一致，属台账头字段漂移；需在任务台账/派发记录里更正映射（本批以实存支与审计记录交叉证据合入）。
  - `[ ]` 在途 `7856-7858 / 7849 / 7850 / 7851` 到具体分支/文件的映射在可观测状态中缺失，逐支冲突面 UNKNOWN；下一批前需由控制面补齐 task→branch 映射并实做 merge-tree。
  - `[ ]` 7818 源报告自述运行中进程对无时间锚点隔离仍保守阻止、只在冷启清理；若要进程内自愈需另开改动并调整 `TestCheckoutQuarantineLegacyRecordExpiresBySince` 保守断言。
  - `[ ]` 远端 main `29099487` 本地无对象，无法精确算 beta→main 的最老未提升年龄；需要下次 fetch（保持 shallow 边界）或控制面计算后决定 2h dispatch。
  - `[x]` 1418 批：7818 合入、7801 已含跳过、7831 冲突跳过；整树 build/vet + validator + 真实二进制冷启冒烟 + 受影响模块测试全绿；beta 单次推送；本报告提交随后仅推任务分支（不再推 beta）；源支删除尝试已记录。

## 新问题节

1. **7831 冲突（按规则跳过）**：`merge-tree` rc=1，4 文件内容冲突（policy JSON、disk-retention.py、docs/disk-retention.md、lifecycle-registry.md）。未合入，已入 PLAN；不影响 beta 头 `75575532` 与其它载荷。
2. **7818 派发头 SHA 不存在**：`35cd8c1a` 不是本地仓库对象；实存分支头为 `134d6ef3`，由控制面审计 lane 记录与唯一 quarantine 分支名互证后合入。属台账头字段偏差，不当作 PASS 静默处理。
3. **7801 源支远端已缺失**：`fix/sched-dynamic-null-20261222` 不在 `ls-remote`，删除返回 remote ref does not exist；但提交 `7e22db70` 已是 `cec4f8de` 祖先并在 beta 中，结论为已合入跳过。
4. **在途任务号无法映射**：`7856-7858 / 7849 / 7850 / 7851` 在 `dispatches.jsonl`/`lane-inbox`/仓库中无可解析的 task→branch 映射；逐支冲突面只能判 UNKNOWN（已入 PLAN），不冒充检查 PASS。
5. **broker 瞬时错误**：本次 `ls-remote` 曾出现 HTTP `522`（早先）与连续 `502`（07:02Z 附近），重试后 rc=0 成功实核 beta/task/main；不影响已完成的 beta 单次推送与头核验，仅记录执行侧网络不稳定。
6. **控制面状态路径执行端不可见**：`/home/collin/.local/state/bridge` 在 executor bash 中不存在；通过 `codeg_mcp__workspace_*` 可读控制面 workspace，但 `dispatches.jsonl`/`lane-inbox` 仍无上述在途任务号映射。
7. **shallow 边界下跨支计数异常**：`git rev-list --count da744932..75575532` 因 shallow 边界可达集不反映“仅 2 个载荷提交”，本报告改用 fork base 计数（`0de6d2bc..134d6ef3`=2、`cec4f8de..ad3f73ca`=2）及 `git diff --stat da744932..75575532`=3 文件为准，未使用禁用命令。
8. **本地 remote-tracking `origin/main` 陈旧**：本地 ref 指向 `7b63ea2e`，但 `ls-remote origin refs/heads/main` 实查为 `29099487`；未据此做任何 main 操作，已如实记远端实查值。

MERGE-BRIDGE-BATCH-1418-DONE
