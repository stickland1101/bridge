# server-flake-merge-20261206：internal/server 时序 flake 修复合入报告

- 任务：bridge internal/server 时序 flake 修复合入刀（串行 main 写者，本仓唯一写者；只合入不部署）
- 显式远端（唯一认）：https://github.com/stickland1101/bridge.git
- workdir：/home/collin/bridge（执行端 /work/bridge），folderId 153
- 结论：候选以 `--no-ff` 零冲突合入 main，双侧全量失败集对称差 0，定向 -count=20 全过；只合入不部署。

## Gate0 回读（逐字一致，rc=0）

首个工具调用为真实 bash：`mkdir -p ~/.config/git`，从 `/work/credstage/.git-credentials`
复制凭据到 `~/.config/git/credentials` 与 `~/.git-credentials`（chmod 600，不打印值），
然后显式远端 ls-remote。原文：

```
a9758d122184f1fa1aa92664371e8e89823cec0c	refs/heads/fix/server-flake-tests-20261206
287abdf3a43b0182abc88051c1b50ae6a19d3cbc	refs/heads/main
ec169bb92efa8da6aafd7408632db1a15436bcae	refs/heads/verify/server-flake-fix-20261206
rc=0
```

与任务前提逐字一致：

- main = 287abdf3a43b0182abc88051c1b50ae6a19d3cbc（plug-runtime 合入 ffd0b78 + docs 287abdf）
- 候选 = fix/server-flake-tests-20261206 @ a9758d122184f1fa1aa92664371e8e89823cec0c
- 独立复验 = verify/server-flake-fix-20261206 @ ec169bb92efa8da6aafd7408632db1a15436bcae
  （conv3816 PASS：候选 count100+race100 全过、双侧 47 包对称差 0；本刀仅引用该前提，未改写该分支）

## 合入方式与冲突面

- 骨架先行：自前提 main `287abdf` 建 `merge/server-flake-20261206`，加入本报告骨架，
  提交 `94a0ba3ef0ab759111d293c2c166db2c142120d2` 后首推；显式远端 ls-remote 回读
  `94a0ba3ef0ab759111d293c2c166db2c142120d2 refs/heads/merge/server-flake-20261206`、
  main 仍 `287abdf3a43b0182abc88051c1b50ae6a19d3cbc`，一致后再干活（防双写）。
- 候选基于旧 main：merge-base(origin/main, origin/fix/server-flake-tests-20261206)
  = `87f21e581b4745e5c82e2e170d02419c9220309c`，候选仅 1 提交 `a9758d1`。
  先在骨架分支上以 merge-tree 模拟：

  ```
  $ git merge-tree --write-tree --name-only HEAD origin/fix/server-flake-tests-20261206
  cc00d1ea324f7827bf6c16d4a6e42a96ade9d229
  rc=0
  ```

  零冲突（仅输出结果树、无冲突文件名单），故走 `--no-ff` 合入，无需任何并集保留式
  解冲突登记，未改候选测试语义、未加 sleep/retry/Skip、未放宽断言。
- 实际合入：`git merge --no-ff origin/fix/server-flake-tests-20261206`
  （ort 策略），合并提交 `4a8b31bc8203a0a021b3d37f2fb5dfb64f4a1574`，
  双亲 = 骨架 `94a0ba3` + 候选 `a9758d1`，结果树与 merge-tree 预测一致。
- 文件面：合入 diff（候选侧）3 文件 185+/2-，与 main 自 merge-base 以来的改动零文件交集
  （main 侧 36 文件面不含 internal/server 两文件）：
  `internal/server/lifecycle_test.go`（+44/-1 附近）、`internal/server/server.go`（+12）、
  `reports/server-flake-fix-20261206.md`（新增 131 行）。
  `287abdf..4a8b31b` 共 4 文件（含本报告骨架），`sched.json` 不在 diff 内。

## 双侧全量对账（原文登记）

- 执行面：仅租约执行端（hostname `6057fc005b13`），禁止控制面构建已遵守；
  工具链执行端独占 `/tmp/goroot`（go1.27.4 linux/amd64，与候选 lane 同口径）、
  `GOTOOLCHAIN=local`、`GOPATH=/tmp/sfmerge-gopath`、`GOCACHE=/tmp/sfmerge-gocache`。
- 工作树与顺序：detached 基线 @`287abdf3a43b0182abc88051c1b50ae6a19d3cbc` 先跑，
  后 detached 合并头 @`4a8b31bc8203a0a021b3d37f2fb5dfb64f4a1574`，同命令
  `go test -count=1 ./...` 顺序双跑，跑前 ls-remote 复核四头无漂移（main 287abdf、
  候选 a9758d1、复验 ec169bb、骨架 94a0ba3，rc=0）。
- 基线 attempt1（@287abdf）：**rc=0，47 ok，4 个 `[no test files]`，FAIL 行 0**。
  关键原文：
  `ok github.com/stickland1101/bridge/internal/server 28.069s`、
  `ok github.com/stickland1101/bridge/internal/relay 0.307s`。
- 合并头 attempt1（@4a8b31b）：**rc=0，47 ok，4 个 `[no test files]`，FAIL 行 0**。
  关键原文：
  `ok github.com/stickland1101/bridge/internal/server 28.213s`、
  `ok github.com/stickland1101/bridge/internal/relay 0.234s`。
- 失败集对称差（程序化比对）：基线失败测试名集 = ∅、合并头失败测试名集 = ∅，
  **对称差 = ∅（0）**；包条目集合两侧各 51 条（47 ok + 4 no-test-files）逐名相同、
  `diff` 为空，包对称差 0。基线侧无失败，故时序 flake 定性程序（同命令复跑互换 PASS +
  基线隔离定向 PASS）本刀未触发、无须登记为基线 flake；无失败被掩盖。
  候选侧无新增失败，不停步事由成立，进入推送。

## 定向复跑

合并头 @`4a8b31b`，候选相关时序测试定向：

```
go test -count=20 -run "^(TestLifecycleObservableEndToEnd|TestQueueIsFIFOWithLivePositions)$" ./internal/server/ -v
```

结果：**rc=0**，`--- PASS: TestLifecycleObservableEndToEnd` 20 次、
`--- PASS: TestQueueIsFIFOWithLivePositions` 20 次，尾行原文
`ok github.com/stickland1101/bridge/internal/server 2.607s`，无 FAIL。

## 头变化链与推送回读

- 头变化链：main `287abdf3a43b0182abc88051c1b50ae6a19d3cbc`
  →（骨架）`94a0ba3ef0ab759111d293c2c166db2c142120d2`
  →（--no-ff 合入候选 a9758d1）`4a8b31bc8203a0a021b3d37f2fb5dfb64f4a1574`。
- 推送前复核：测试通过后 ls-remote 复核远端无漂移（main 仍 287abdf、候选 a9758d1、
  复验 ec169bb、骨架 94a0ba3，rc=0）；本地 main FF 至合并头后
  `git push origin main` rc=0（`287abdf..4a8b31b main -> main`）。
- 推送回读：显式远端 `git ls-remote ... refs/heads/main ...` rc=0，回读
  `4a8b31bc8203a0a021b3d37f2fb5dfb64f4a1574 refs/heads/main`，候选/复验头不变
  （a9758d1 / ec169bb）。
- 本报告补全后的 docs-only 提交随后推 main，其最终头以该次推送后显式 ls-remote
  回读为准（见合入回执，本报告不自指自身提交哈希）。

## 范围纪律

- 只合入不部署；不重启容器；不本地打包 Docker；未改 sched.json/启用门
  （diff 面核验，sched.json 不在内）。
- 本刀为当前唯一 main 写者；未碰、未写在飞 branch-only lane 分支
  3809 `fix/acp-terminal-display-20261206`、3835 `fix/acp-pump-settle-grace-20261206`、
  3834 `verify/plug-runtime-postmerge`（本刀 fetch/ls-remote 仅触及 main/候选/复验/骨架四头）。
- 候选分支 `fix/server-flake-tests-20261206` @a9758d1 与复验分支
  `verify/server-flake-fix-20261206` @ec169bb 本身未改写。

SERVER-FLAKE-MERGE-DONE
