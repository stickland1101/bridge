# CLEANUP-BRIDGE37-DONE

- lane: `fix/cleanup-bridge37-20261220`
- repo: bridge（`stickland1101/bridge`）
- isolated clone: `/work/bridge-cleanup-bridge37-20261220-20261220T1541Z-59485`（唯一后缀 `20261220T1541Z-59485`）
- session tmp: `/tmp/.pi/agent/sessions/tmp/bridge37-20261220T1541Z-59485`（会话专属子目录）
- marker: `CLEANUP-BRIDGE37-DONE`
- date: 2026-12-20 UTC
- 性质：纯报告/分支核对 lane。未修改代码模块；未推 `main`/`beta`；除本报告分支外未创建/删除任何远端分支。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `08cef124923e`。12 位 hex 主机名**不单独作为沙箱证据**，仅作环境记录；控制面主机名为 `hcss-ecs-47d5`，当前不是该主机 |
| /work | PASS：存在（`drwxr-xr-x 20 root root /work`） |
| /work/bridge checkout | PASS：`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` |
| remote | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker） |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| disk | PASS：overlay 108G，Avail 101G >= 20G |
| isolation | PASS：clone 带唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout |

insteadOf 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；凭据值不入日志/报告。本 lane 只操作 bridge 仓库。

## 3. 远端快照

- `git ls-remote --heads origin`：rc=0，**125 heads**（2026-12-20T15:39Z）。
- heads 排序 sha256：`e504dd199ea76ba05d409df4978992883ae6b8d7705328e4a87602df4655177d`
- `main` = `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`
- `beta` = `442b715bc2a8bc2c349f393535bb668f6be0efb4`
- `refs/pull/*/head`：**43** refs，sha256 `77509af724575e0d4ffc1d4bd71847c16c02094837c13d13cdd3dcba66e0e416`
- PR-serving head 分支：`fix/capability-binding-live-20261216` @ `eba7d64ec776f9c16eff25f841e46e0a33a46613`
- 隔离 clone 的 remote-tracking tips 与上述实时 `ls-remote` 快照逐行一致（`REFS_IN_SYNC`）。
- 并发备注：本会话早前快照为 123 heads，审计期间远端新增分支，最终以 125-head 快照为准；属时点审计。

## 4. 方法

1. 先确认 `git config --show-origin --get-regexp '^url\.'` 已有 GitHub -> `code.stickland.top` broker rewrite，未重复写入。
2. 隔离 clone：`git clone --filter=blob:none --no-checkout https://github.com/stickland1101/bridge.git <ISODIR>`；生效 URL 为 broker（`git ls-remote --get-url origin` 已核）；`git rev-parse --is-shallow-repository` -> `false`。
3. 一次性 `git ls-remote --heads origin` 取清单；未做逐分支 `git fetch`。未使用 `--no-filter` / `--unshallow` / `--find-object`，未取回 blob 做全量内容比对。
4. 祖先判定：对每个 head 执行 `git merge-base --is-ancestor <tip> origin/main` 与 `... origin/beta`；**仅 rc=0 记为已合并**，rc=1 或其他一律保留。
5. 保护判定（保守）：`main`/`beta`；`backup*`/`live*`/`*-backup*`/`*-live*`；`investigate/*`（调查证据）；`branch-cleanup*`/`cleanup*`/`merge-*`/`*/merge-*`（报告与集成合并证据）；名字含 `20261219`/`20261220` 或 tip 提交时间在 12h 内的在飞窗口；tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
6. 报告支入账判定：对每支执行 `git diff --name-only <merge-base(main,tip)> <tip>`（只读 tree，不取 blob），若变更含 `reports/`/`docs/` 路径，再核这些路径是否已存在于 `origin/main` 的 tree；仅代表**路径级已入账**，内容同一性未核。

## 5. 结果（125 heads）

| 分类 | 数量 |
|---|---:|
| 已合未删 merged-not-deleted | **0** |
| 保护 protected | **44** |
| 独有不明 unique-unknown（未保护且未证祖先，不盲删） | **81** |

- 非主线已证祖先：**0**。125 heads 的 250 次祖先检查中，rc=0 仅 2 次（`main` 对自身、`beta` 对自身），其余 248 次 rc=1。
- 保护原因计数（可重叠，合计 61 个原因 / 44 支）：inflight-window 35、report-merge-evidence 14、investigate-evidence 6、backup-live 3、permanent-mainline 2、pr-serving 1。
- 删除候选：**0**；删除尝试：**0**；`push --delete` 403：**0**；本 lane 删除：**0**；本 lane 造成的远端 ref 变化：**0**（仅新增本报告分支）。

## 6. 报告支已入账判定

对 101 个含 `reports/`/`docs/` 路径变更的分支：

| 报告状态 | 数量 | 含义 |
|---|---:|---|
| mixed-booked-path | **19** | 变更的报告路径均已在 `origin/main` tree 中；同时含非报告路径；内容同一性未核（UNKNOWN） |
| unbooked | **46** | 有报告路径变更，但至少 1 个路径不在 `origin/main` tree |
| mixed-unbooked | **36** | 同上且有非报告路径变更 |
| `-` | 24 | 相对 merge-base 无报告/文档路径变更 |

汇总：路径级已入账 **19 / 101**，未入账 **82 / 101**。这只是路径存在性判定，不等于内容已入账。

本报告支 `fix/cleanup-bridge37-20261220` 在推送前于远端**不存在**（未入账、无同名历史报告）；本轮推送后入账，不复用、不删除其他报告支。

## 7. 独有不明保留清单（81，不盲删）

| branch | tip(12) |
|---|---|
| `feat/deploy-version-handshake-20261217` | `f0ed77c849a3` |
| `feat/infra-perf-gpt62sol-20261216` | `670bbd9ba0f1` |
| `feat/second-deploy-gpt62sol-20261216` | `88911d249419` |
| `feat/unicom-win-probe-20261217` | `3793c114b8a9` |
| `fix/acp-sync-limit-20261217` | `94cdcfb96b3c` |
| `fix/audit-true-verify-20261218` | `d35e67a62d90` |
| `fix/backtest-check-gate-post-20261216` | `b3b9a229f05b` |
| `fix/backtest-env-separation-v2-20261216` | `3a79ee61ed3c` |
| `fix/backtest-env-separation-v3-20261216` | `62741b82f929` |
| `fix/bridge-beta-promote-preflight-20261218` | `292d7a5f4002` |
| `fix/bridge-beta-promote-preflight2-20261218` | `69cdf68d6c51` |
| `fix/bridge-beta-promote-rehearsal-20261218` | `3f68e18fc173` |
| `fix/bridge-lane-queue-internal-20261216` | `0cbf0ab38448` |
| `fix/broker-entry-investigate-widen-v2-20261216` | `f69df4708f53` |
| `fix/broker-ref-policy-sync-20261216` | `e71d3b73f47b` |
| `fix/canary-merge-4c29f40-20261217` | `4523e6a40096` |
| `fix/canary-pool-20261218-1600` | `75bb9f54cf3c` |
| `fix/capmint-placement-v2-20261217` | `04af980c5ac5` |
| `fix/check-user-feedback-clean-20261215` | `2bfbd2dc46fa` |
| `fix/checkout-tmp-gate-v3-20261217` | `c0e3fa65fc88` |
| `fix/cooldown-reprobe-deadlock-20261218` | `d92ede169a69` |
| `fix/cred-beta-push-retest-20261216` | `ed46bc702b87` |
| `fix/cred-beta-push-retest-probe-20261218` | `a24d8279e921` |
| `fix/cred-beta-push-retest2-20261216` | `1ef71721f297` |
| `fix/cred-broker-secret-import-20261214` | `a04f61b8bf92` |
| `fix/cred-canary-v11-20261215` | `25b5c86e11ce` |
| `fix/cred-delete-stale-comments-20261218` | `e8057ccfc86f` |
| `fix/cred-delete-stale-comments-rebase-20261218` | `4cacd036f5a3` |
| `fix/cred-delete-stale-comments-rebase3-20261218` | `f325944ab461` |
| `fix/cred-deploy-retest-20261217` | `0cd704050381` |
| `fix/cred-install-rewrite-20261218-rebased-beta` | `63ce06c1d0ad` |
| `fix/cred-lease-exact-repo-v2-20261216` | `e7b2bf107a1d` |
| `fix/cred-multirepo-v2-20261217` | `887013088eab` |
| `fix/cred-relay-rebase-beta-20261218` | `e69675f65849` |
| `fix/cred-resign-refresh-e2e-20261218` | `4dd6028e19c1` |
| `fix/dash-envelope-missing-pool-20261218` | `7429fd45d7f4` |
| `fix/dash-execqueue-readonly-20261217` | `4da7f24d5168` |
| `fix/dash-firstbuild-backtest-20261216` | `6e308e806a48` |
| `fix/dash-overview-backtest-harness-20261216` | `1c78c0e13666` |
| `fix/dash-provider-envelope-pool-20261218` | `aaa79b797619` |
| `fix/dash-session-count-20261216` | `9b02b369080e` |
| `fix/deploy-acpbin-sync-20261217` | `2547eb6003f4` |
| `fix/disk-memory-governance-20261216` | `04be93433b27` |
| `fix/dispatch-capability-repo-binding-20261218` | `228772b51dfd` |
| `fix/double-heartbeat-20261216` | `227ee6a52cb4` |
| `fix/double-heartbeat-v2-20261216` | `f05e7d36d110` |
| `fix/double-heartbeat-v4-20261216` | `984a87cdc9a8` |
| `fix/double-heartbeat-v5-20261216` | `99d3877fe61b` |
| `fix/empty-workspace-regress-20261218` | `c6152b97365e` |
| `fix/emptyws-writecheck-20261218` | `a0376d27ee3f` |
| `fix/keeper-inbox-wake-integration-v2-20261216` | `ddb06e3ec375` |
| `fix/lane-hibernate-wake-20261216` | `ef9253434603` |
| `fix/lane-hibernate-wake-v2-20261216` | `c34df563591d` |
| `fix/lane-hibernate-wake-v3-20261216` | `6be4569ed71a` |
| `fix/lane-hibernate-wake-v4-20261216` | `9865c971e541` |
| `fix/lane-notify-migration-verify-20261216` | `20ebd0621eae` |
| `fix/lane-notify-migration-verify-v2-20261216` | `149e8b4df1a2` |
| `fix/lane-queue-depends-on-20261216` | `8062c1b0d93c` |
| `fix/lanequeue-mvp-backtest-20261216` | `34569fbaf097` |
| `fix/mcp-relay-conn-limit-20261217` | `5756a4cc1780` |
| `fix/mcp-tunnel-failopen-20261215` | `561f174911ea` |
| `fix/migrate-cred-coords-20261217` | `f20504194f6e` |
| `fix/migration-exhausted-cooldown-20261216` | `cdb6e6a74377` |
| `fix/path-selfcheck-g-20261218` | `9db12e98a097` |
| `fix/pi-acp-dist-sync-20261218` | `6c18f47b38b2` |
| `fix/pool-recovery-probe-20261215-1355` | `d47babf1e5c7` |
| `fix/quarantine-pr-preflight-20261218` | `e2739dafed7a` |
| `fix/relay-backends-hotreload-20261216` | `8b25d2fefe7b` |
| `fix/relay-closefin-retest-20261218` | `03e48dad1597` |
| `fix/relay-entrypoint-perm-test-20261218` | `1849a41c79ef` |
| `fix/relay-entrypoint-perm-test-20261218-rebased-beta` | `5287380ac7f8` |
| `fix/relay-lease-register-reject-verify-20261218` | `21669141ece9` |
| `fix/relay-stream-drop-20261218b` | `e3ddf6686396` |
| `fix/session-backups-retention-20261217` | `19eb31c1d9d8` |
| `fix/stale-investigate-comments-20261218` | `37a57b8bcaad` |
| `fix/windows-exe-self-uninstall-20261216` | `8acda9fbbb26` |
| `fix/windows-exe-self-uninstall-v2-20261216` | `d1979e080292` |
| `fix/windows-exe-vet-20261217` | `2a28dec134cf` |
| `fix/zombie-close-verify-20261218` | `289d7be19433` |
| `fix/zombie-session-audit-20261218` | `4d86ff5a10fc` |
| `fix/zombie-session-close-20261218b` | `d56395c60905` |

## 8. 新问题

- 仓库侧：无。
- 环境备注：会话迁移后 /work 下旧隔离目录与 /tmp 工作文件消失，已按磁盘现状重建隔离 clone；不影响远端 refs，也未据此做任何删除。

## 9. 冒烟

纯报告任务，未修改代码模块，**无冒烟**（不把 unit/build 当冒烟）。以下仅为只读证据命令：

```text
$ git -C <ISODIR> ls-remote --heads origin | wc -l
125
$ git -C <ISODIR> ls-remote origin 'refs/pull/*/head' | wc -l
43
$ git -C <ISODIR> rev-parse --is-shallow-repository
false
$ # 125 heads x 2（main/beta）merge-base --is-ancestor
$ # rc=0: 2（main 对自身、beta 对自身）; rc=1: 248; 非主线已证祖先: 0
```

## 10. 结算

- marker: `CLEANUP-BRIDGE37-DONE`
- 已合未删候选：0；删除尝试：0；删除成功：0；删除被拒：0。
- 保护保留：44；独有不明保留：81（见上表与 TSV）。
- 报告支入账：路径级 19 已入账 / 82 未入账 / 24 无报告变更。
- 本分支：`fix/cleanup-bridge37-20261220`（只推此分支；推送后由 `ls-remote` 复核，见 lane_notify done 摘要）。
- 状态：DONE。
