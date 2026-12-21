# 分支清理批2报告（BRANCH-CLEANUP-BATCH2-DONE）

- lane_id: `lane-branch-cleanup-batch2-20261219`
- 分支: `fix/branch-cleanup-batch2-20261219`
- marker: `BRANCH-CLEANUP-BATCH2-DONE`
- repo: `bridge`（`stickland1101/bridge`）
- 隔离目录: `/work/bridge-cleanup1018`（独立 clone，`--filter=blob:none`，未复用共享 checkout）
- 会话临时目录: `/tmp/branch-cleanup-1018-6c852f69`
- 性质: **远端分支清理（仅 `fix/*` 已证祖先支，上限 60）**；未改代码、未合入 main/beta、未改配置/部署

## Gate0

- 宿主: bridge 租约工作区 `/work/bridge`；`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，lane `6c852f69`。本会话 bash hostname `618299bb79fc`（12 位 hex 仅作事实记录，**不单独作为沙箱证明**；隔离由唯一目录后缀 + 会话专属 `/tmp` 子目录 + 独立 clone 保证）。
- `/work/bridge` 是 git 仓: `git rev-parse --is-inside-work-tree` -> `true`。
- remote 经 insteadOf 指向 broker: `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp insteadOf` 实测:
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:`
- 磁盘: `df -h /work` -> overlay `108G` 总量、可用 `100G`（>=20G）。
- 克隆配方: 先查 `/work/bridge` remote 与 insteadOf，再在隔离目录 clone 同 broker URL；凭据由 capability broker/credential helper 处理，未入日志/报告。

## 基线（ls-remote 实测）

```text
before: heads=269
beta   = d5fdd31dd389fb63f231ddb4956f15bf7f985bce
main   = 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
after : heads=209
```

删除前后 beta/main 实时头均未变。

## 判定口径

- 全量清单: `git ls-remote --heads origin`（269 支）；供 PR 支清单: `git ls-remote origin 'refs/pull/*/head'`（35 条）。
- 逐支以 **beta 现头 / main 现头** 做 `git merge-base --is-ancestor <branch-tip> origin/beta|origin/main`，只用隔离 clone 已有对象。
- 永不删: `main`/`master`/`beta`、backup/live 模式、`investigate/*` 及含 investigate 的名字、在飞（分支名含 `20261219`、tip 提交日期为今日、或正被 `/work` 下 lane checkout 占用）、供 PR 支（tip 命中 `refs/pull/*/head`）；只有 `fix/*` 是候选。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`，未做懒取回全量比对；partial clone filter 为 `blob:none`。
- 删除前再次 `ls-remote` 复核: 选中 60 支 live tip **60/60 未变**，beta/main live tip 未变，且无一支新成为 PR head。

## 结果

- 删除: **60** 支（上限 60）；`git push origin --delete` 逐支 rc=0（其中 1 支经 `bridge branch cleanup` CLI 真调用），删后 `ls-remote` 复核 **60/60 消失**。
- 403 / 删除被拒: **无**。
- 保留: **209** 支（删前 269）。
- 剩余分类: 已合 beta 的 fix 候选 54、未证祖先 79、在飞 45、保护名 13、供 PR 支 3、非候选 15。
- 未证祖先的 79 支保留，不盲删。

| 保留类别 | 数量 |
|---|---:|
| 已合 beta 的 fix 候选（下一批） | 54 |
| 未证祖先（unknown，不盲删） | 79 |
| 在飞（日期名/tip 今日/checkout） | 45 |
| 保护名（main/beta/backup/live/investigate 模式） | 13 |
| 供 PR 支（tip 命中 pull head） | 3 |
| 非候选（feat 等） | 15 |
| **合计** | **209** |

## 删除清单（60）

| # | branch | tip | 祖先目标 |
|---:|---|---|---|
| 1 | `fix/lane-queue-depends-on-v2-20261216` | `2cd9bbdc05a8e4fc295d535d5fc47493504a0d6e` | beta |
| 2 | `fix/mcp-relay-notify-override-v2-20261216` | `97d54b820f722b6e6df01383926596d3f5d7175a` | beta |
| 3 | `fix/bridge-unified-db-impl4-20261216` | `bdc1f932b476312bc5e735563d60b5fc66a418f8` | beta |
| 4 | `fix/dash-kaggle-missing-20261216` | `7d1b01517571dd23312ecd25c43c693a28c308ee` | beta |
| 5 | `fix/lane-queue-pause-rollback-20261216` | `0ad122bf01cf69136a4ab9bfec207a368d974985` | beta |
| 6 | `fix/cred-lease-renew-retry-after-20261216` | `2a23300dd26bba4008754015402208c0f6005c3e` | beta |
| 7 | `fix/lanequeue-depends-gate-v3-20261216` | `17d785274fafc8675477e73a5e96f8630e8d09d7` | beta |
| 8 | `fix/keeper-inbox-wake-v3-20261216` | `607a1874c91abcad191bbd81f2de29acce977c09` | beta |
| 9 | `fix/broker-delete-branch-probe-v4-20261216` | `33ecfc3c3155cb589913e2c5df1f901be42095a0` | beta |
| 10 | `fix/bridge-unified-db-impl5-20261216` | `61a3de5890b529058556a637b9faf96b1bb68a4d` | beta |
| 11 | `fix/lanequeue-backfill-backtest-20261216` | `64f560486675a800e15de0a2b2e06956b669d445` | beta |
| 12 | `fix/lease-warm-pool-v2-20261216` | `1d2830fe8d0d5d9df5e75785cdfcdba93f59c11a` | beta |
| 13 | `fix/cred-renew-heartbeat-20261216` | `43c2fb9475209616609cecb405045257431693ea` | beta |
| 14 | `fix/lane-backtest-lease-impl-20261216` | `398c935af7855bb8ff6ab6c0bdf91f720535ae9d` | beta |
| 15 | `fix/broker-ref-allow-feat-v2-20261216` | `9ff0f551f35357867d1268121b7011948f34f95d` | beta |
| 16 | `fix/lane-notify-socket-restore-v2-20261216` | `f8827e37f7d76b439a369a17678111edcdb31703` | beta |
| 17 | `fix/broker-policy-beta-sync-20261216` | `a1263c9a122f8c36f96fd78f4c37d54276486fd3` | beta |
| 18 | `fix/mcp-relay-conn-threadcount-20261216` | `727b36717e40150c7a13049c98cee53d22ab691e` | beta |
| 19 | `fix/pi-110-migration-regression-20261216` | `7dd2d996581ceb86c249e295acccc5b73fdd75d6` | beta |
| 20 | `fix/dispatch-efficiency-gpt62sol-20261216` | `9c483cea298699b08e23ae16e05119251aa37b53` | beta |
| 21 | `fix/cred-beta-push-retest-20261217` | `7f20da88e3a464d7844797afa1e0182325c73a38` | beta |
| 22 | `fix/merge-bridge-batch53-20261217` | `b08e75954056f0d5abab6d0f83a8d301ac17295e` | beta |
| 23 | `fix/epoch-fencing-align-beta-20261217` | `058ef4b6eb10a7e08aa6d92beaa9e80c91a92a0e` | beta |
| 24 | `fix/dash-session-v3-20261217` | `6f61e0b095ae0bdbfcd9f73f9e112c1856e6fd4d` | beta |
| 25 | `fix/relay-stream-drop-20261217` | `78d730da4b9a8e43005ff56e8d314ed5d8e6be12` | beta |
| 26 | `fix/cred-delete-grant-20261217` | `97e5bfbb384d6fb12f312bb3620b644176f0929e` | beta |
| 27 | `fix/cnb-build-p0-20261217` | `1905e55ea86da257c8152d59dc0ecbb5ee945305` | beta |
| 28 | `fix/integrate-infra1-20261217` | `3accdd6974e7c89886ba085742fa0d8ceeb4ffb7` | beta |
| 29 | `fix/integrate-canary-gate-20261217` | `ec21c428a5088230af2ff3f3b1fe889d863d101d` | beta |
| 30 | `fix/integrate-infra2-20261217` | `8d6a560ec437db5c64a6b041b33876691cac4ab0` | beta |
| 31 | `fix/quarantine-instance-key-20261217` | `9488111f236acf1b5a6f274335e0018bf78a8896` | beta |
| 32 | `fix/settled-migration-gate-20261217` | `a50439c6e4eac938b80a303e8223c63dd4d8a9e4` | beta |
| 33 | `fix/audit-true-verify-20261217` | `1d3493cc11dbdb2d03472cab42354fbd53c3abc1` | beta |
| 34 | `fix/mcp-relay-conn-limit-20261218` | `c7bf465b67ce63558dd111c8ba8b374679865bbb` | beta |
| 35 | `fix/dash-sched-admission-20261218` | `0485a873bc9c6bd1fd3fc107f352ce8927bf4d95` | beta |
| 36 | `fix/capability-grant-self-20261218` | `7336e3cf62cf82fd7ff6cccf0328008f5ca268f4` | beta |
| 37 | `fix/relay-lease-register-reject-20261218` | `5f80401fdb4490ea86db07540eedaf7f23735dce` | beta |
| 38 | `fix/merge-delete-branch-20261218` | `0cebd9f7ec8b03592dc55b8d9548adfb573c2fd8` | beta |
| 39 | `fix/dash-colab-overview-20261218` | `43d800bdd56d465dd879b47f4fc6463a3e5a47df` | beta |
| 40 | `fix/beta-ancestor-audit-20261218` | `71208ca62c72eee7631fe534b6aaf2941aff16f5` | beta |
| 41 | `fix/bridge-long-tmpdir-20261218` | `747030e3167a23012d39cf65408e66afd8ac3455` | beta |
| 42 | `fix/relay-hot-reload-backends-20261218` | `2c6a68385f209baba56ea3373557c4bb8406b41e` | beta |
| 43 | `fix/path-selfcheck-probe-20261218` | `be7e962b2124826ff0a0a92ab8b765e2e063277e` | beta |
| 44 | `fix/dash-execqueue-readonly-20261218` | `7ff4ff206e556aa738ff0207e3754632f0740321` | beta |
| 45 | `fix/cred-beta-push-retest-20261218` | `5fe7d40283127a87383700614a97106622b331b2` | beta |
| 46 | `fix/disk-memory-governance-20261218` | `a4ce54796637f6ae8da782b64b5652447890f7b6` | beta |
| 47 | `fix/lane-queue-db-missing-20261218` | `c67b2d2c4b9c63d39810e381b71981e79b0e1901` | beta |
| 48 | `fix/integrate-bridge-batch-b-20261218` | `9e878cfb11629b2f56cd684e608790df08f8d16c` | beta |
| 49 | `fix/check-user-feedback-os2-20261218` | `a632f121959ba9c70c9af7b60c49fd173fa57d2f` | beta |
| 50 | `fix/observability-acp-stderr-20261218` | `b9fa5a63fc19325d9048eb3a7e6bef831b9a1c6a` | beta |
| 51 | `fix/pi110-migration-regression-20261218` | `fd1ed5bf562a08d144c1d3f29531f076fda678b3` | beta |
| 52 | `fix/windows-exe-self-uninstall-20261218` | `44887b734738c59f5a530aeee1b84e6914140f0a` | beta |
| 53 | `fix/dash-calibrated-logspam-20261218` | `7d61e07ced048dd3ebbf5c9fe23ae5a1ecf3741b` | beta |
| 54 | `fix/model-429-retry-backoff-20261218` | `76c682cb5682fd335fa86f502fdd26b4b61ed13b` | beta |
| 55 | `fix/merge-bridge-batch-a-20261218` | `d9262fecdaa3d9a8a7a705761b021e738abc0bd4` | beta |
| 56 | `fix/merge-bridge-batch-d-20261218` | `b09767e2309cac6c74210869fffbfe82ae2aa28d` | beta |
| 57 | `fix/bridge-migration-cooldown-20261218` | `a862fed6e5af94e3b91dbc8f624a307d73d1237d` | beta |
| 58 | `fix/integrate-bridge-batch-e-20261218` | `875c9f155a78ad147d50368a5400ac12525bef01` | beta |
| 59 | `fix/dispatch-decision-log-20261218` | `1ce8d176a6cb9224f49d901696a8f84ad7d8ff20` | beta |
| 60 | `fix/dash-overview-colab-backtest-20261218` | `094f6461c632f807bdaf3f7b7530860981edff1b` | beta |

## 403 / 拒绝清单

无。

## 冒烟（模块/确切命令/结果原文，已脱敏）

- 模块: `cmd/bridge` -> `internal/branchcleanup`（真实 CLI 调用，非 unit/build）
- 构建: `go build -o /tmp/branch-cleanup-1018-6c852f69/bridge ./cmd/bridge` -> rc=0
- 确切命令:
  `bridge branch cleanup -dir /work/bridge-cleanup1018 -remote origin -source fix/lane-queue-depends-on-v2-20261216 -merged-into beta -json`
- 结果: rc=0，JSON 原文（脱敏）:
  `status=deleted`, `ok=true`, `merged=true`, `deleted=true`, `verified_absent=true`,
  `integration_tip=d5fdd31dd389fb63f231ddb4956f15bf7f985bce`,
  `pre_delete_tip=2cd9bbdc05a8e4fc295d535d5fc47493504a0d6e`,
  `report_marker=BRANCH-DELETE-VERIFIED refs/heads/fix/lane-queue-depends-on-v2-20261216`
- 其余 59 支: `git push origin --delete refs/heads/<branch>` 逐支 rc=0；删后 `git ls-remote --heads origin` 复核全部为空（不存在）。
- 相关测试: `go test ./internal/branchcleanup` -> `ok github.com/stickland1101/bridge/internal/branchcleanup 0.368s`，rc=0。
- 纯报告部分: 本次未修改代码；除上述真实 CLI 调用外，报告/清单生成为纯脚本分析，不涉及运行时代码路径。

## 保留清单（209，按类别）

- 已合 beta 的 fix 候选（下一批）: 54
- 未证祖先（不盲删）: 79
- 在飞: 45
- 保护名: 13
- 供 PR 支: 3
- 非候选: 15

## 新问题

无。

## 结算

- 状态: **已结算待合**（合并后才算完成）
- 分支: `fix/branch-cleanup-batch2-20261219`
- marker: `BRANCH-CLEANUP-BATCH2-DONE`
- 推送后 ls-remote 自核: `git ls-remote origin refs/heads/fix/branch-cleanup-batch2-20261219` 与 lane 本地 HEAD 一致（已核；最终头见 lane_notify done 事件 commit 字段）
