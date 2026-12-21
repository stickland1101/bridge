# bridge acp-remote 终端显示归一化合入 — 20261206

- 状态: DONE（只合入不发版不部署；未发 acp-remote 新版、未改版本号、未构建/拉取 Docker 镜像、未重启容器、未改 sched.json/启用门、未碰 fix/acp-pump-settle-grace-20261206）
- 远端: https://github.com/stickland1101/bridge.git（显式远端，未从租约文件推断）
- 后端/落点: pi-remote；执行端租约 /work/bridge；独占克隆 /work/bridge-termdisplay-merge-20261206（`--filter=tree:0`）；构建测试只在执行端，Go `/tmp/goroot127/bin/go` go1.27.4 linux/amd64
- 候选分支: fix/acp-terminal-display-20261206；合入分支: merge/acp-terminal-display-20261206；实现刀 conv 3809，独立复验 conv 3848

## Gate0 三头（开工 ls-remote rc=0，逐字核对）

```
beb0200c255f94ac284270ef0eee186339303f87	refs/heads/fix/acp-terminal-display-20261206
b01c457e2d17d8b4b1df61f2e3ce11e3197d7f12	refs/heads/main
f20a6da35774d377e0ef0342aa196648b8376a23	refs/heads/verify/acp-terminal-display-step6-20261206
```

- main 与候选与派发头逐字一致，无漂移（main=b01c457e2d17d8b4b1df61f2e3ce11e3197d7f12，候选=beb0200c255f94ac284270ef0eee186339303f87）；merge 分支开工时不存在。
- 凭据：`mkdir -p ~/.config/git`，`cp /work/credstage/.git-credentials ~/.config/git/credentials`，`chmod 600`，credential.helper=store，ls-remote rc=0。报告不含密钥。
- merge-base（实测）= `2a109960c59f6e5456ea19dbe7f885e2dfb61d81`，与派发一致。候选相对 merge-base 净差恰 4 文件（见下）；main 侧自 merge-base 以来未触碰 sessionclient（`grep sessionclient` 无输出）。
- merge-tree 预检：`git merge-tree --write-tree origin/main origin/fix/acp-terminal-display-20261206` rc=0，tree `2fe555ade3011d6ef6e0d7ffd6d9c1a6739ffe89`，零冲突。

## 骨架（防双写）

- 骨架提交 `775380b89c6768f2159fa385029940e90268594f`（docs(termdisplay-merge): skeleton checkpoint 20261206，仅本报告占位），推 `merge/acp-terminal-display-20261206` 成功，ls-remote 回读一致（775380b…）。

## Rebase 结果与终稿文件面

- 正确 rebase：候选 8 提交（含临时 CI 提交 2b31eab/1d1f702/a474a5d/2806305/083899a 的 rebased 等价、d744cbf 实施、ea2d570 骨架、beb0200 终稿）onto 骨架头 775380b（即 main b01c457 + 本报告），rc=0 零冲突，无 4 文件外冲突。
- 合并头（rebase 后）：`2c3349b5deca73d2bc26e6914bdd7b7ef5f82cac`，FF 推 merge 分支并回读一致。
- 过程登记：曾在本地误用方向执行一次 rebase（main 历史 replay 到候选上），未推送任何远端，随即本地 `reset --hard 775380b…` 撤销并按正确方向重做；远端与终稿树均未受影响。
- 终稿树相对 origin/main 净差恰 5 文件 = 候选 4 文件 + 本合入报告：

```
M	internal/sessionclient/pump.go
A	internal/sessionclient/termdisplay.go
A	internal/sessionclient/termdisplay_test.go
A	reports/acp-terminal-display-20261206.md
A	reports/acp-terminal-display-merge-20261206.md
5 files changed, 1010 insertions(+), 1 deletion(-)
```

- 临时 workflow 不在终稿树：`.github/workflows/termdisplay-fulltest.yml` 在终稿 ls-tree 与工作树均不存在（终稿提交等价于 beb0200 删除该文件）；终稿树仅含既有 workflows（acp-remote-build.yml、docker.yml、piacp-pin-align-gate.yml）。
- 4 候选文件 blob 与 beb0200 逐一相等（零语义改动）：pump.go adc9171a83b3bc910bd502e802fde53eb3a35a26、termdisplay.go a58354f7f4b8ee8e3293dd37ea456972a55358d9、termdisplay_test.go 6a529b2daf0e8c282551a68a9dc36370421e6498、reports/acp-terminal-display-20261206.md a89d5c2586189bcea0b7ad87e9d01ebb3e683372。

## 定向复跑（8 例，原文）

命令：`/tmp/goroot127/bin/go test ./internal/sessionclient/ -run TestTermDisplay -count=1 -v`，rc=0，日志 `/tmp/tdm-targeted.log`，原文：

```
=== RUN   TestTermDisplayPiSequence
--- PASS: TestTermDisplayPiSequence (0.00s)
=== RUN   TestTermDisplayQoderSequence
=== RUN   TestTermDisplayQoderSequence/有累积时以累积为准
=== RUN   TestTermDisplayQoderSequence/无累积时以_rawOutput_为文本源
--- PASS: TestTermDisplayQoderSequence (0.00s)
    --- PASS: TestTermDisplayQoderSequence/有累积时以累积为准 (0.00s)
    --- PASS: TestTermDisplayQoderSequence/无累积时以_rawOutput_为文本源 (0.00s)
=== RUN   TestTermDisplayClaudeSequenceUnchanged
--- PASS: TestTermDisplayClaudeSequenceUnchanged (0.00s)
=== RUN   TestTermDisplaySplitAcrossFrames
--- PASS: TestTermDisplaySplitAcrossFrames (0.00s)
=== RUN   TestTermDisplayPassthrough
--- PASS: TestTermDisplayPassthrough (0.00s)
=== RUN   TestTermDisplayThrottle
--- PASS: TestTermDisplayThrottle (0.01s)
=== RUN   TestTermDisplayCap256KB
--- PASS: TestTermDisplayCap256KB (0.33s)
=== RUN   TestTermDisplayIDReuseAfterFinal
--- PASS: TestTermDisplayIDReuseAfterFinal (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/sessionclient	0.417s
```

8 个顶层用例全 PASS（Qoder 含 2 子例）。

## 双侧全量对账（顺序双跑）

- 基线 = 当前 main 头 b01c457e2d17d8b4b1df61f2e3ce11e3197d7f12；候选 = rebase 后合并头 2c3349b5deca73d2bc26e6914bdd7b7ef5f82cac。
- 各跑 `/tmp/goroot127/bin/go test ./... -count=1`；日志全程绝对路径：基线 `/tmp/tdm-base.log`，候选 `/tmp/tdm-cand.log`。
- 结果：基线 rc=0（47 ok 包 + 4 无测试包，51 行日志）；候选 rc=0（47 ok 包 + 4 无测试包，51 行日志）。双侧均无失败，故无同头重跑定性需要，未用 sleep/retry/Skip/放宽断言。
- FAIL 集原文（`grep -E '^--- FAIL|^FAIL'`）：双侧均为 `(none)` 即空集。
- 对称差原文：`comm -3 /tmp/tdm-base.fail /tmp/tdm-cand.fail` 无输出，`symdiff_lines=0`；双侧 FAIL 集均 ∅，对称差 = 0。
- 候选侧无新增失败，不 BLOCKED。

## 独立复验 conv 3848 状态（推 main 前复核）

- 推 main 前 ls-remote/fetch：verify 分支头已由 Gate0 的 f20a6da35774d377e0ef0342aa196648b8376a23 前进至 `f9bf43cba61cb46a5571887e109eedc79cbbb54e`。
- 读其报告 `reports/acp-terminal-display-step6-20261206.md` 终稿：逐块 ①8 例 PASS ②sessionclient 全包 PASS ③对 ac2f678 双侧全量 symdiff 0 PASS（并重锚登记 b01c457 代码面成立）④负断言 PASS；真会话显示面 NOT-TESTED 分栏登记（待部署后验收，不属代码级结论）。末行 marker `BRIDGE-TERMDISPLAY-STEP6-PASS`。
- verdict = PASS，非 FAIL/PARTIAL，无落在 termdisplay 4 文件面的缺陷，不 BLOCKED。

## 推送回读头链

- 推 main 前再 ls-remote：main 仍为 b01c457e2d17d8b4b1df61f2e3ce11e3197d7f12（未被他人推进，无漂移，无需重 rebase）。
- `git merge-base --is-ancestor origin/main HEAD` rc=0（FF-ok）；`git push origin HEAD:main` rc=0：`b01c457..2c3349b  HEAD -> main`。
- 回读：`refs/heads/main` = `2c3349b5deca73d2bc26e6914bdd7b7ef5f82cac` = `refs/heads/merge/acp-terminal-display-20261206`，一致。
- 头链：main b01c457e2d17d8b4b1df61f2e3ce11e3197d7f12 → 骨架 775380b89c6768f2159fa385029940e90268594f → rebase 合并头 2c3349b5deca73d2bc26e6914bdd7b7ef5f82cac（= 推 main 时的 main 头）→ 本报告 docs 提交（终回读见任务终答；本报告自身提交无法自引用其哈希）。

## 纪律

只合入不发版不部署：未发版、未改版本号、未构建/拉取 Docker 镜像、未重启容器、未改 sched.json/启用门、未碰 pump 宽限分支 fix/acp-pump-settle-grace-20261206（合入序在本刀之后，Gate0(ls-remote) 见其头 1d38a361cbc84a6f2fd8d69ee3c810613bd9564e，仅登记未触碰）、未改写候选分支历史（rebase 结果只落在 merge 分支与 main，候选分支头仍为 beb0200…）。

TERMDISPLAY-MERGE-DONE
