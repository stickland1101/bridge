# quarantine/cooldown PR→main preflight — 2026-12-18

Branch: `fix/quarantine-pr-preflight-20261218`
Base: `main` @ `b4ce142`
Status: **DONE** — marker `QUARANTINE-PR-PREFLIGHT-DONE`.

纯报告 + 验收脚本：本分支不改生产源码，不向 `main`/`beta` 合并，不删任何分支。
验收脚本：`scripts/acceptance-quarantine-cooldown-preflight-20261218.sh`
（现网形态 fixture：`scripts/acceptance/fixtures/quarantine_cooldown_acceptance_20261218_test.go.fixture`）。

## Gate0 / 隔离环境

- `hostname` = `44dbc3604083`（非 `hcss-ecs-47d5`），`/work` 存在。
- `/work/bridge` 是 git worktree（`rev-parse --is-inside-work-tree=true`）。
- 远端与 rewrite 原文：
  - `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof = https://github.com/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof = git@github.com:`
  - `credential.helper = !cred-git-helper`
- 磁盘：`/work`、`/tmp` 所在 overlay 可用约 `107G`（>= 20G 租约）。
- 隔离 clone：`/tmp/lane-qpr-2303/repo`（从 broker URL clone，含独立 worktree
  `wt-5f3`、`wt-d92`、`wt-e76`）；未直连 github、未匿名 clone。

## ls-remote 快照（2026-12-18 运行）

```
5960c7b6e2929d3e37fbed931cdcfb7cf34532c6	refs/heads/beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
e76a7879afa450776f9d769b700aef77cb0e1db4	refs/heads/fix/quarantine-cooldown-autoclear-20261218
d92ede169a69033501c5eed1471aa666e6904a9a	refs/heads/fix/cooldown-reprobe-deadlock-20261218
5f3a8202b55fb41a044d9db88077088cd5abea6c	refs/pull/35/head
```

- 6085 分支名 `fix/quarantine-instance-key-rebase-20261218` 在远端 heads 中**不存在**；
  其提交 `5f3a820` 仍存在，挂在 `refs/pull/35/head`。
- 其余头部：`main=b4ce142`，`beta=5960c7b`（快照时）。
- 15:40 UTC 推送前复核：并发其他 lane 将 `beta` 从 `5960c7b` 推进到
  `78d64cf`（无关 batch 合并，非本 lane 动作）；重新 fetch 后 `main=b4ce142`
  不变，`5f3a820`/`main` 仍是 `78d64cf` 祖先，`e76a787`/`d92ede1` 仍不是
  beta 祖先；下文判定对最新 `beta=78d64cf` 同样成立。

## 祖先与重叠判定

| 分支/提交 | head | 与 main 关系 | 与 beta 关系 | 结论 |
|---|---|---|---|---|
| 6085 `fix/quarantine-instance-key-rebase-20261218` | `5f3a820`（仅 PR#35 head ref） | **已是 main 祖先**（PR#35 merge `3cc0ea3`） | **已是 beta 祖先** | **已被覆盖**，无需再 PR |
| 6150 `fix/quarantine-cooldown-autoclear-20261218` | `e76a787` | 非 main 祖先；基于 `b4ce142`（merge-base=`b4ce142`） | 非 beta 祖先 | **可直接 PR 到 main** |
| 6090 `fix/cooldown-reprobe-deadlock-20261218` | `d92ede1` | 非 main 祖先；merge-base=`5f3a820` | 非 beta 祖先 | **不直接 PR**：sched hunk 与 6150 完全相同（重复），自身 acp-remote fixture 红 |

`git merge-base --is-ancestor` 结果：

```
5f3a820_ancestor_main=0
5f3a820_ancestor_origin/beta=0
e76a787_ancestor_main=1
e76a787_ancestor_origin/beta=1
d92ede1_ancestor_main=1
d92ede1_ancestor_origin/beta=1
main_ancestor_origin/beta=0
```

重叠明细：

- `git diff --stat main e76a787`：仅 3 文件——`internal/sched/colab.go`(+6)、
  `internal/sched/cooldown_reprobe_test.go`(+174)、
  `reports/quarantine-cooldown-autoclear-20261218.md`(+201)。
- `git diff --stat 5f3a820 d92ede1`：4 文件——`internal/sched/colab.go`(+6)、
  `internal/sched/cooldown_reprobe_test.go`(+174)、
  `cmd/acp-remote/migrate.go`(+52)、
  `cmd/acp-remote/cooldown_terminal_resume_test.go`(+53)。
- `git diff --stat d92ede1 e76a787 -- internal/sched/colab.go internal/sched/cooldown_reprobe_test.go`
  为**空**：6090 的 scheduler cooldown 修复与 6150 完全相同；6150 已剔除 6090 的
  `cmd/acp-remote` 迁移退避 hunk。
- 6085 的三个提交链（`79ebf42`+`b4b0f72`+`5f3a820`）已通过 PR#35 `3cc0ea3`
  进入 main，且 main 整体又是 beta 的祖先，因此 main/beta 均已有 6085。
- beta 目前没有 6150/6090 的 cooldown 自续期修复（后续 promote 由主会话另行处理，
  本 lane 未动 beta）。

### 直接 PR 结论

1. **只推 6150 (`fix/quarantine-cooldown-autoclear-20261218@e76a787`) 进 main**：
   基线就是当前 `main@b4ce142`，改动面仅 3 文件，无冲突、无生产外溢；
   acceptance script 已在 `e76a787` 上 PASS。
2. **6085 不再开 PR**：remote branch 已不存在，提交 `5f3a820` 已被 main/beta 覆盖。
3. **6090 不合入**：scheduler 半截与 6150 重复；`cmd/acp-remote` 额外半截自带
   `TestMigrationTerminalCooldownBacksOffAndResumes` 红测（见新问题），如需迁移终局
   退避能力应单独拆支修 fixture 后再评估。

## FAIL_TO_PASS 验收脚本

脚本原文路径：`scripts/acceptance-quarantine-cooldown-preflight-20261218.sh`，
调用方式：

```
scripts/acceptance-quarantine-cooldown-preflight-20261218.sh <target-worktree>
```

脚本只读目标树，通过 `go test -overlay` 注入现网健康 JSON 形态 fixture，包含：

- `TestAcceptanceQuarantineExpiredReprobeClearsAndKeepsCooldown`：
  TTL 到期 → `CheckoutQuarantineExpiredFor=true` → `ActiveCheckoutQuarantine`
  不再硬挡 → `ClearCheckoutQuarantineFor` 清隔离；断言 `cooldown_until`/
  `consecutive_failures` 原样保留。
- `TestAcceptanceCooldownExpiredReprobeDoesNotSelfRenew`：
  带 `instance_id`/`health_key_version=2` 的现网 health JSON，`cooldown_until`
  已过期后再次失败；断言 `cooldown_until = now + 300s` 且
  `consecutive_failures=1`，不得沿用旧 streak 翻倍续期。

### 先红后绿 fixture 实跑（脚本原文同一文件）

目标 `main@b4ce142`（`/tmp/lane-qpr-2303/repo`）：

```
$ scripts/acceptance-quarantine-cooldown-preflight-20261218.sh /tmp/lane-qpr-2303/repo
=== FAIL_TO_PASS fixtures (overlay) ===
--- PASS: TestAcceptanceQuarantineExpiredReprobeClearsAndKeepsCooldown (0.02s)
--- FAIL: TestAcceptanceCooldownExpiredReprobeDoesNotSelfRenew (0.01s)
    zz_quarantine_cooldown_acceptance_20261218_test.go:138: expired cooldown reprobe must restart at base 300s: until=1800001200 want=1800000300 (record=map[consecutive_failures:3 cooldown_until:1.8000012e+09 health_key_version:2 instance_id:inst-prod-1 last_error:half-open probe failed updated_at:1.8e+09])
FAIL
rc=1
...
ACCEPTANCE_RESULT=FAIL root=/tmp/lane-qpr-2303/repo
MAIN_RC=1
```

说明：quarantine 到期复探清除子项在 main 上已绿（PR#35 及既有 main 提交已覆盖），
真正 red→green 的是 cooldown 自续期子项；整份脚本在 main 上 rc=1。

目标 `6150@e76a787`（`/tmp/lane-qpr-2303/wt-e76`）：

```
=== FAIL_TO_PASS fixtures (overlay) ===
--- PASS: TestAcceptanceQuarantineExpiredReprobeClearsAndKeepsCooldown (0.02s)
--- PASS: TestAcceptanceCooldownExpiredReprobeDoesNotSelfRenew (0.01s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.045s
rc=0
=== PASS_TO_PASS checkout gate reprobe interface ===
--- PASS: TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered (0.02s)
--- PASS: TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable (0.02s)
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.064s
rc=0
=== PASS_TO_PASS sched guards ===
... 7 项全 PASS ...
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.071s
rc=0
ACCEPTANCE_RESULT=PASS root=/tmp/lane-qpr-2303/wt-e76
E76_RC=0
```

同一脚本在 `6090@d92ede1` 上 scheduler 验收同样 `D92_RC=0`（但 6090 另有自身
acp-remote 红测，见新问题）。

## PASS_TO_PASS 清单

脚本内回归护栏（main/6150 两侧均 PASS）：

- `TestAcceptanceQuarantineExpiredReprobeClearsAndKeepsCooldown`
  （quarantine 到期复探清除且不碰 cooldown；main 已绿）
- `TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered`
  （真实 placement gate 只读复探清除、`pushed=0`、留 `DISPATCH-CHECKOUT-REPROBE-CLEARED`）
- `TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable`
  （origin 仍不可达只续期隔离，保留 reason/since/cooldown）
- `TestCheckoutQuarantineBlocksMatchingInstanceAndRepo`
- `TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe`
- `TestCheckoutQuarantineUnexpiredStaysIsolated`
- `TestRenewCheckoutQuarantinePreservesReasonSinceAndCooldown`
- `TestClearCheckoutQuarantineKeepsCooldownSemantics`
- `TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance`
- `TestBak1600LegacyHealthAdmitsColabBDINewInstances`

`6150` 分支新增 cooldown 护栏（在该分支全 PASS）：

- `TestCooldownOldInstanceDoesNotBlockNewInstance`
- `TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller`
- `TestCooldownSameInstanceStillBlocks`
- `TestCooldownFailureForNewInstanceResetsOldLedger`
- `TestCooldownExpiredReprobeDoesNotSelfRenew`（分支内 FAIL_TO_PASS）

## 全量相关测试与 fixture 复跑

- main `go test ./internal/sched ./cmd/acp-remote -count=1`：

```
ok  	github.com/stickland1101/bridge/internal/sched	6.051s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	85.488s
MAIN_FULL_RC=0
```

- 6150 单独重跑 `go test ./internal/sched ./cmd/acp-remote -count=1`：

```
ok  	github.com/stickland1101/bridge/internal/sched	4.981s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	87.816s
E76_FULL_RERUN_RC=0
```

（另有一次与 main 并发非 `-v` 全量跑 e76 曾返回 rc=1 且无 `--- FAIL:` 明细；
此后单独非 `-v` 重跑与 `-v` 全量跑均 rc=0，未复现，记作并发/宿主噪声。）

## 冒烟节

本分支是**纯报告 + 验收脚本**，无生产模块修改，故**纯报告无模块冒烟**。
按用户令执行的验收 fixture 真跑已在本报告“先红后绿 fixture 实跑”节给出：
使用脚本原文分别对 main（rc=1）、6150（rc=0）、6090（sched rc=0）真跑；
所有结果原文与 rc 已记录，无凭 unit/build/vet/typecheck 冒充冒烟。

## 新问题 / New issues

1. **6085 远端分支引用缺失**：`refs/heads/fix/quarantine-instance-key-rebase-20261218`
   在 `ls-remote` 中不存在，仅 `refs/pull/35/head=5f3a820`；由于 commit 已是
   main/beta 祖先，不需要补推或删支。
2. **6090 自带迁移终局退避红测**：在隔离 worktree `wt-d92`（`d92ede1`）执行
   `go test ./cmd/acp-remote -run '^TestMigrationTerminalCooldownBacksOffAndResumes$' -count=1 -v`
   → `rc=1`；日志出现 `MIGRATE-TERMINAL-BACKOFF` 与后续 `MIGRATE-EXHAUSTED`，
   `resumed` 未置 true。原因与 6150 报告中记录一致：fixture 的 `thaw` 用
   `time.Now().Add(time.Second)`，而 `coolingRunner` 的 `cooldown_until` 截断到整秒，
   复探窗口提前失效；该问题不影响 6150 的 sched-only P0 修复。
3. 其余无新问题；未合 main/beta，未尝试删源分支。

QUARANTINE-PR-PREFLIGHT-DONE
