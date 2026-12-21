# Bridge merge lane EJ 结算（7222 zombie 审计 / 7223 merge-source precheck；7224、7231 远端不存在跳过）

- lane: `fix/merge-bridge-batch-ej-20261221`
- marker: `MERGE-BRIDGE-EJ-DONE`
- repo: bridge，隔离目录 `/work/bridge-merge-ej-0218`（唯一后缀 0218，独立 worktree）
- 会话临时目录：`/tmp/merge-ej-0218-sess`
- 目标：`beta`（只推 beta，不直推 main，不部署）

## 1. Gate0 与环境

| 检查 | 结果 |
|---|---|
| hostname | `8788ec2f0987`（12 位 hex，单独不能证明沙箱） |
| `/work/<repo>` checkout | `/work/bridge` 是 git 工作树；隔离 worktree `/work/bridge-merge-ej-0218` 由其创建 |
| git remote | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker rewrite，非匿名直连私仓） |
| credential/insteadOf | `credential.helper=!cred-git-helper`；`url.https://code.stickland.top/.../github/.insteadOf` 覆盖 `https://github.com/` 与 `git@github.com:`（已配置，无需手补） |
| 磁盘 | `df -h /work` = `overlay 108G 2.4G used 106G avail 3%`（>20G） |

Gate0 通过，未 BLOCKED。

## 2. 源支核对（先 ls-remote，再祖先核）

基线 `origin/beta` = `e75ad4a087d1b54b46f581e413483d4cb0c7e15f`（MERGE-BRIDGE-EI 结算）。

| 源支（批号） | ls-remote | 相对 beta | 处置 |
|---|---|---|---|
| `fix/zombie-freeze-audit-20261221`（7222） | 存在 `21bdbdbc23f26cb5fd0d1897ea54beb35abbae10` | not-ancestor，独有 `21bdbdbc` | 合并 |
| `fix/merge-source-precheck-20261221`（7223） | 存在 `ac2beed3260994cdd46d74ded02986964636325a` | not-ancestor，独有 `5ef69aff`、`ac2beed3` | 合并 |
| `fix/collect-cron-solidify-20261221`（7224） | **不存在**（远端已删） | 本地 tracking tip `b184e793` 是 beta 祖先 | 跳过（非未推支：EI 已合入并删支） |
| `fix/merge-bridge-batch-ei-20261221`（7231） | **不存在**（远端已删） | EI 结算 `e75ad4a0` 已在 beta | 跳过；EI 报告已附带于 `reports/merge-bridge-batch-ei-20261221.md`（见第 4 节） |

`bridge branch precheck` 只读核验（真 CLI 调用）对四支的结果：7222/7223 `exists`，7224/7231 `missing` → `blocked`，exit 3；两条 blocked 记录写入 `/tmp/merge-ej-0218-sess/precheck.jsonl`。7224/7231 没有可合并的远端源支，本批不重复合入。

## 3. 合并（无冲突）

在 `/work/bridge-merge-ej-0218`（`merge/ej-0218`，基线 `origin/beta`=`e75ad4a0`）：

```text
git merge --no-ff origin/fix/zombie-freeze-audit-20261221      # 9e778285 rc=0
git merge --no-ff origin/fix/merge-source-precheck-20261221    # 9f1644ea rc=0
```

两次均 `Merge made by the 'ort' strategy`，无冲突、无跳过（除上述远端不存在的两支）。合并头（本报告提交前）：`9f1644eaaa956965c8359027a764a8e68fac7af5`。

## 4. 僵尸 11 路结论（逐路判定）

来源：`reports/zombie-freeze-audit-20261221.md`（7222）。事实边界：01:20 同一分钟 11 路 detach，01:31 codeg 重启后无增长；本 lane **没有**当时执行端/控制面日志，也没有 DB 查询通道，因此 11 路**逐路无法唯一判定**，不臆造因果。可逐路判定的只有代码已证的根因与判别证据：

| 路/假设 | 判定条件（报告第 4 节） | 本 lane 判定 |
|---|---|---|
| H1 共享断连 → 11 路 detach → 冻结 → resume 时 F1 竞态/未解冻 | 11 条 `detached`、11 条 `frozen`；resume 有但**无** `thawed`；进程组 `T` | 未定（缺日志）；F1 代码已证：attach 只按 `frozen` 布尔解冻，而 STOP 在标记解锁之后 |
| H2 resume 命中 F3（冷加载，turn 丢失） | `RESUME-STATE-SKIP/LOAD`；`SESSION-LOAD-ATTACHED` vs `PUSH-OK`；无 turn 终局 | 未定（缺日志）；F3 代码已证：凭据只在进程启动时加载，普通 resume 不续跑被打断 turn |
| H3 F4 锁链（迁移/同步卡住） | `MIGRATE-SESSION-PUSH` 无后续；`SESSION-SYNC-ERR`；`session/load` 未到 adapter | 未定（缺日志）；F4 代码已证：`startSessionSync` 跨 `stop()` 持 `syncMu`，`pullMu` 无 deadline |
| H4 共享组件（relay/codeg）重启导致全体断连 | relay/codeg 重启时间线；隧道 `stream drop`/`pong timeout` 计数 | 未定（缺日志）；relay/tunnel 传输层有读/写 deadline 与 PONG 看门狗，非首选嫌疑 |

- 11 路共同点：**F2 已证**（心跳由读循环直接写回、任意帧续期，无“无数据进展上限”），所以被停住/卡死的 agent 永远“在线”，不重连、不迁移、不结算；`close-zombies` 也因“有活连接”跳过。
- 最快分流：逐路查 01:20 前后 `detached/frozen/thawed/resumed` 四类日志是否成对。有 frozen 无 thawed → F1/H1；有 resumed 无数据无 turn 终局 → F2/F3；有迁移/同步开始无结束 → F4。
- 结论：11 路逐路判定需事故日志/DB，本 lane 不可得；本 lane 交付的是**代码已证根因 F1-F4 + 逐路判别矩阵**，不是 11 路的最终归因。

## 5. 冒烟（模块 / 确切命令 / 结果原文脱敏）

7222 为纯报告 + 先失败验收草稿，未改生产模块；7223 改了 `internal/branchcleanup`、`cmd/bridge`。实跑：

```text
go build ./cmd/bridge/ ./internal/branchcleanup/     # rc=0 (go1.27.5)
go test ./internal/branchcleanup/ ./cmd/bridge/      # ok branchcleanup 1.057s; ok cmd/bridge 44.106s
TMPDIR=/tmp/merge-ej-0218-sess ./scripts/acceptance/zombie-freeze-20261221/acceptance.sh   # rc=0
```

验收原文（脱敏）：

```text
OK   [A] TestAttachRevivesUntrackedStoppedSession -> fail (期望 fail)
OK   [B] TestPumpNoProgressCapReconnectsDespiteHeartbeatReplies -> fail (期望 fail)
OK   [C] TestStartSessionSyncDoesNotBlockOnSlowStop -> fail (期望 fail)
acceptance: 全部符合期望（mode=fail-first）
```

接口真调用（7223 新 CLI）：

```text
/tmp/merge-ej-0218-sess/bridge branch precheck -dir /work/bridge \
  -source fix/zombie-freeze-audit-20261221 -source fix/merge-source-precheck-20261221 \
  -source fix/collect-cron-solidify-20261221 -source fix/merge-bridge-batch-ei-20261221 \
  -record /tmp/merge-ej-0218-sess/precheck.jsonl -dispatch-id ej-0218 -lane-id merge-ej-0218 -json
# exit=3; status=blocked; blocked=collect-cron-solidify, merge-bridge-batch-ei
```

冒烟三态：PASS（build/test/验收脚本/CLI 均符合预期）。FAIL：无。UNKNOWN：无。注意先失败 A/B/C 仍是 **FAIL**（bug 未修），这是 7222 的预期状态，不代表修复完成；`--expect-pass` 目前不会通过。

## 6. 推送与源支删除

- 推送：`git push origin HEAD:beta`（一次；推前 beta=`e75ad4a0`）。推后 beta 头与删除尝试结果记录于 lane_notify `MERGE-BRIDGE-EJ-DONE` 及本会话结算回复。
- 源支删除：推送成功后逐支 `git push origin --delete`；403/拒绝清单见结算回复。

## 7. 新问题

- **precheck 对“已合入并删支”的源支只报 missing/blocked**：7224/7231 远端已不存在，但 7224 tip 已是 beta 祖先、7231 内容已在 beta；precheck 仅凭 `refs/heads/<branch>` 本地是否存在区分 `unpushed`，无法区分“从未推送”与“已合并删除”，会把 no-op merge lane 永久记成 blocked。建议派发侧在 missing 时追加 beta 祖先/PR 记录判定，或清理 ledger。
- 7222 只是审计 + 先失败验收，F1-F4 **均未修复**；`acceptance.sh --expect-pass` 仍会失败，需要后续修复 lane。
- 11 路逐路归因缺事故日志/DB 通道，需要执行端/控制面日志才能定论（本 lane 无法补齐）。
