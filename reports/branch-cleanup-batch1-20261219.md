# 分支清理批1报告（BRANCH-CLEANUP-BATCH1-DONE）

- lane_id: `lane-branch-cleanup-batch1-20261219`
- 分支: `fix/branch-cleanup-batch1-20261219`
- marker: `BRANCH-CLEANUP-BATCH1-DONE`
- repo: `bridge`（`stickland1101/bridge`）
- 隔离目录: `/work/bridge-cleanup-0948`（独立 clone `/work/bridge-cleanup-0948/bridge.git`，未复用共享 checkout）
- 会话临时目录: `/tmp/bridge-cleanup-0948-96797`
- 性质: **远端分支清理（仅 fix/feat 已证祖先支）**；未改代码、未合入 main/beta、未改配置/部署

## Gate0

- 宿主: bridge 租约工作区 `/work/bridge`；本会话 bash hostname `618299bb79fc`（12 位 hex 仅作事实记录，**不单独作为沙箱证明**；隔离由唯一目录后缀 + 会话专属 `/tmp` 子目录 + 独立 clone 保证）。`workspace_info` 控制面宿主为 `hcss-ecs-47d5`。
- `/work/bridge` 是 git 仓: `git rev-parse --is-inside-work-tree` -> `true`。
- remote 经 insteadOf 指向 broker: `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 实测含 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`（及 `git@github.com:`、cnb 两条）。
- 磁盘: `df -h /work` -> overlay `108G` 总量、可用 `102G`（>=20G）。
- 克隆配方: 先查 `/work/bridge` remote + insteadOf，再在隔离目录 clone 同 broker URL；凭据由 capability broker/credential helper 处理，未入日志/报告。

## 基线（ls-remote 实测）

```text
before: heads=327
beta   = d5fdd31dd389fb63f231ddb4956f15bf7f985bce
main   = 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
```

## 判定口径

- 全量清单: `git ls-remote --heads origin`（327 支），一次性 fetch 到隔离 clone。
- 逐支以 **beta 现头 / main 现头** 做 `git merge-base --is-ancestor <branch-tip> origin/beta|origin/main`，只用本地已有对象。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`，未做懒取回全量比对；删除前复核 live tip 未变（60/60 不变），beta/main live tip 未变。
- 保护永不删: `main`/`beta`、backup/live 模式、在飞（分支名含 `20261219`）、供 PR 支（tip 命中 `refs/pull/*/head`）、investigate 非候选；未证祖先的 88 支保留，不盲删。

## 结果

- 删除: **60** 支（上限 60）；`git push origin --delete` 逐支 rc=0，删后 `ls-remote` 复核全部消失（残留 0）。
- 403 / 删除被拒: **无**。
- 保留: **267** 支（删前 327）。
- 剩余已合未删: **152** 支（含受保护/在飞/PR 支）。其中可直接进入下一批的 merged fix/feat = 123；受保护但已合并 = 29（在飞 24、PR 2、保护名 3）。

| 保留类别 | 数量 | 其中已合 |
|---|---:|---:|
| 已合但未删（下一批候选） | 123 | 123 |
| 在飞（20261219） | 43 | 24 |
| 供 PR 支（tip 命中 pull head） | 3 | 2 |
| investigate 非候选 | 6 | 0 |
| 未证祖先（unknown，不盲删） | 88 | 0 |
| 保护名（main/beta/backup/live 模式） | 4 | 3 |

## 删除清单（60）

| # | branch | tip | 祖先目标 |
|---:|---|---|---|
| 1 | `fix/attempt-epoch-fencing-20261216` | `eb1db301cdda9b3af83ea0b169f39c029d893e95` | beta |
| 2 | `fix/attempt-epoch-fencing-v2-20261216` | `18789a71631a46b402f479e8420ba8b1ac6a29f4` | beta |
| 3 | `fix/backtest-check-gate-post-v2-20261216` | `250588d22e36c6831827db3089e7078e5abc424e` | beta |
| 4 | `fix/backtest-digest-cache-20261216` | `5a6ac5b6d37d8a4a5f3245fbefe09051c5ce5953` | beta |
| 5 | `fix/backtest-env-separation-v4-20261216` | `ad9fa7d882b6a37d20b7dfbb2240761d658efb6e` | beta |
| 6 | `fix/bridge-keeper-integration-internal-20261216` | `73c8e5242204cc35964dc24a637db6727d0a0021` | beta |
| 7 | `fix/bridge-lane-queue-mvp-20261216` | `2e8a0afeb2181d974b66945756ebe3d320d19f86` | beta |
| 8 | `fix/bridge-lane-queue-mvp-v2-20261216` | `96f93fc8292ca0b0f02ff321b5ad2bce4ece9e1a` | beta |
| 9 | `fix/bridge-long-tmpdir-20261216` | `e15376f2bd5d6bd9bf7c5499bb79e878e023513c` | beta |
| 10 | `fix/bridge-unified-db-design-20261216` | `654355f82b46f062be0246ab410af4dad79956c3` | beta |
| 11 | `fix/bridge-unified-db-impl1-20261216` | `407e39056369538ec76654ab97f411bd1c0885c5` | beta |
| 12 | `fix/bridge-unified-db-impl2-20261216` | `4c500b2bfdedeab10da20fbe2764d3baa227e4c2` | beta |
| 13 | `fix/bridge-unified-db-impl3-20261216` | `ead7e3d73cb61e8603ff5ef9cb04bbd4d04c8672` | beta |
| 14 | `fix/broker-ancestry-update-delete-v2-20261216` | `a598ac0541d284fbc22a547b344649e14d26b9ea` | beta |
| 15 | `fix/broker-entry-investigate-widen-v3-20261216` | `9f1acf52dc0e9e8dea2a851bb9345dd980007db5` | beta |
| 16 | `fix/broker-investigate-ref-allow-20261216` | `de19c8f034e751af843f2fd0b0b7fbcf5ddfcd9c` | beta |
| 17 | `fix/broker-promisor-400-20261216` | `ae562fcb56c4638fada39e89b24a66e340af1ad1` | beta |
| 18 | `fix/broker-ref-policy-20261216` | `ade5aa0d28a17035ccb7f602152afd4525e312e6` | beta |
| 19 | `fix/broker-thin-pack-20261216` | `7511a1453f5ff1c2e8e31a530bf656ad53f6186e` | beta |
| 20 | `fix/capability-branch-delete-20261216` | `78710bc7c0694c3f1d5e0fc858f8f2d2066315e2` | beta |
| 21 | `fix/capability-repo-binding-20261216` | `59e624f3157e027648e32f7e7a1c13e150c4331e` | beta |
| 22 | `fix/check-user-feedback-clean-20261216` | `fc614cc1fd63a2f32f95b54ec9782038f8ca3061` | beta |
| 23 | `fix/check-user-feedback-oserror-20261216` | `70a7cc908169cc68703aac08c7d8d0dba9a25a2a` | beta |
| 24 | `fix/container-memory-impl-20261216` | `149ed6d2e4631b73b3775fc3a0385f4bf7c64e25` | beta |
| 25 | `fix/container-memory-impl-v2-20261216` | `08ec17fe279042a0546b5997f203107917ac9c56` | beta |
| 26 | `fix/cred-beta-push-scope-20261216` | `914ef10e9f4428a4a58e238e7dfede62b81c8ad2` | beta |
| 27 | `fix/cred-events-unified-db-v2-20261216` | `7146803109f190ec4fe0dbe6b48090e172815b64` | beta |
| 28 | `fix/cred-lease-exact-repo-v4-20261216` | `1456ee5b3cfd696a3d3df2fb4be95f46f17553e2` | beta |
| 29 | `fix/cred-lease-renew-too-soon-20261215` | `5293b68622136219b7bcf7eea564d4a31507b7cc` | beta |
| 30 | `fix/cross-executor-interaction-20261216` | `a34bb763b04a15621289f710fbf285b3da21e262` | beta |
| 31 | `fix/cross-executor-mailbox-20261216` | `1ac3dd120602e8ba19e02c4f0dda1ab3b1a100d9` | beta |
| 32 | `fix/dash-data-envelope-20261216` | `abf85bfbd23bc8bc293e1b3d5f3b2ffc52a8d206` | beta |
| 33 | `fix/dash-session-count-reconcile-20261216` | `a0e88e84207da834e4f9445fe7bc2fb834aa41aa` | beta |
| 34 | `fix/dash-session-count-v2-20261216` | `395c0c5a802046d4884fa17c7a8b8aa343348fdc` | beta |
| 35 | `fix/dash-windows-command-20261216` | `4ef05e4fe9a2dd79b046af6db8b31c5e0b9989e7` | beta |
| 36 | `fix/disk-memory-governance-v2-20261216` | `78eecc2097e0d8efe3570307a35f484a29803660` | beta |
| 37 | `fix/executor-docs-visibility-20261216` | `737144862b10f672b5bcb004f6eb5769aa4c7e87` | beta |
| 38 | `fix/fence-reject-race-20261216` | `274f4cff6847b12e5d5a35be44b60897f733bbf1` | beta |
| 39 | `fix/keeper-integration-mapping-20261216` | `6f294f811d5bc4093183c9df6659a35ab9d72e5b` | beta |
| 40 | `fix/keeper-snapshot-integration-20261216` | `2bdbe46742b6943505876688a219358b0a8ff9f7` | beta |
| 41 | `fix/lane-notify-migrated-lease-20261216` | `b67230846d9b253b09aa5c9cdb717b2e73bd86a6` | beta |
| 42 | `fix/laneq-batch-tick-20261216` | `ced2d68fa53491a9a37a887c9f7103f45c7182ed` | beta |
| 43 | `fix/lease-warm-pool-20261216` | `ab04546a05c2ac5695ff47e4cc744956617e907b` | beta |
| 44 | `fix/mcp-get-session-info-20261216` | `ed0c26c2f8da44faf65852eb5d3eee6c79cc3acd` | beta |
| 45 | `fix/mcp-relay-conn-limit-20261216` | `bc76a00b5125e70d2dc6ce69970f73011c6f2c37` | beta |
| 46 | `fix/mcp-relay-first-frame-filter-20261216` | `7c9ea66ed21f3d983b06ade71128a1f735cc6dfa` | beta |
| 47 | `fix/mcp-relay-override-persist-20261216` | `5c3ba9997b01c91523d988d642be38a81717c42c` | beta |
| 48 | `fix/mcp-tunnel-failopen-v2-20261216` | `454cbc0b197047b48121c58a116455ac121d726c` | beta |
| 49 | `fix/merge-delete-branch-20261216` | `4552df3fa6ccd82ebfff5da3242a880ed21c102a` | beta |
| 50 | `fix/migration-cooldown-attempts0-20261216` | `057e95f22c98ac00a391007be549b0d1c096fcf0` | beta |
| 51 | `fix/migration-worktree-preserve-v3-20261216` | `faf48f5eab15dfba517d26efcf10fd9574d11d06` | beta |
| 52 | `fix/relay-rebuild-user-20261216` | `c30a7618322e842c57443fe23c30c532c3b71e7d` | beta |
| 53 | `fix/relay-streamdrop-hotreload-20261216` | `f8201aa417b3acd6d1bf19459652dbc2d18ca3db` | beta |
| 54 | `fix/relay-streamdrop-hotreload-backtest-20261216` | `fd6ce34da53d333958094c35f98e3f5bc7551539` | beta |
| 55 | `fix/relay-streamdrop-rootcause-20261216` | `e1aedd0397198d23cb7aec2b5215815c001ebe5b` | beta |
| 56 | `fix/share-bundle-backend-20261216` | `f3afadd0ab0355726d3f79f26aedcaae03e49400` | beta |
| 57 | `fix/share-bundle-endpoint-v2-20261216` | `cf4ea5ee70f3e219682a79c2c007769ccc5c915c` | beta |
| 58 | `fix/windows-exe-self-uninstall-v3-20261216` | `08b24d091eec33ad816d78b76bcc67c3e9af16e6` | beta |
| 59 | `fix/windows-release-command-20261216` | `5a6ffdf095d4fbe66e3627780e81dee2bd02ff37` | beta |
| 60 | `fix/wip-checkpoint-template-20261216` | `d344372e21cbd7d717bb69ff624dacf97689a073` | beta |

## 403 / 拒绝清单

无（60/60 删除命令 rc=0，删后复核不存在）。

## 冒烟（模块/确切命令/结果原文，已脱敏）

模块: 远端 ref 清理 + 祖先证明（真实 git/ls-remote，非 unit/build）。

```text
$ cd /work/bridge-cleanup-0948/bridge.git
$ git ls-remote --heads origin | wc -l
327
$ git push origin --delete refs/heads/fix/share-bundle-backend-20261216
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/share-bundle-backend-20261216
rc=0
$ git ls-remote --heads origin refs/heads/fix/share-bundle-backend-20261216
(空输出) rc=0
$ git merge-base --is-ancestor f3afadd0ab0355726d3f79f26aedcaae03e49400 origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor 1858e234e47d1bbe345fd783271149e12ba1ab51 origin/beta; echo rc=$?   # 抽样保留 unknown 支 feat/deploy-chain-gpt62sol-20261216
rc=1
$ git ls-remote --heads origin | wc -l
267
```

## 保留清单（267，按类别）

### 已合但未删（下一批候选）（123）

- `feat/deploy-canary-gate-20261217`
- `feat/deploy-manifest-schema-20261217`
- `feat/deploy-manifest-split-a-20261218`
- `feat/deploy-manifest-split-b-20261218`
- `feat/epoch-fencing-gpt62sol-20261216`
- `feat/executor-telemetry-20261217`
- `feat/executor-tier-grading-20261218`
- `feat/lane-ledger-20261217`
- `fix/audit-true-verify-20261217`
- `fix/beta-ancestor-audit-20261218`
- `fix/bridge-long-tmpdir-20261218`
- `fix/bridge-migration-cooldown-20261218`
- `fix/bridge-unified-db-impl4-20261216`
- `fix/bridge-unified-db-impl5-20261216`
- `fix/broker-delete-branch-probe-v4-20261216`
- `fix/broker-policy-beta-sync-20261216`
- `fix/broker-ref-allow-feat-v2-20261216`
- `fix/canary-0fbf895-bridge-20261218`
- `fix/canary-3cc0ea3-20261218`
- `fix/canary-ade3cff-bridge-20261218`
- `fix/canary-b4ce142-20261218`
- `fix/canary-f4a77cb-bridge-20261218`
- `fix/capability-grant-self-20261218`
- `fix/check-user-feedback-os2-20261218`
- `fix/cnb-build-p0-20261217`
- `fix/cred-beta-push-retest-20261217`
- `fix/cred-beta-push-retest-20261218`
- `fix/cred-delete-grant-20261217`
- `fix/cred-delete-stale-rebase-20261218`
- `fix/cred-delete-stale-rebase2-20261218`
- `fix/cred-delete-stale-rebase4-20261218`
- `fix/cred-install-rewrite-20261218`
- `fix/cred-lease-renew-retry-after-20261216`
- `fix/cred-renew-heartbeat-20261216`
- `fix/dash-calibrated-logspam-20261218`
- `fix/dash-colab-overview-20261218`
- `fix/dash-envelope-missing-pool2-20261218`
- `fix/dash-envelope-pool2-rebase-20261218`
- `fix/dash-execqueue-readonly-20261218`
- `fix/dash-kaggle-missing-20261216`
- `fix/dash-overview-colab-backtest-20261218`
- `fix/dash-provider-missing-pool-20261218`
- `fix/dash-provider-status-envelope-20261218`
- `fix/dash-provider-status-envelope-pool-20261218`
- `fix/dash-sched-admission-20261218`
- `fix/dash-sched-admission-adapters-20261218`
- `fix/dash-sched-admission-ledger-20261218`
- `fix/dash-session-v3-20261217`
- `fix/dash-unified-db-collect-20261218`
- `fix/dash-unified-db-readsource-20261218`
- `fix/dash-unified-db-sources-20261218`
- `fix/dash-v3-pool-20261218`
- `fix/deploy-canary-gate-20261218b`
- `fix/deploy-canary-gate-v2-20261218`
- `fix/deploy-manifest-atomic-20261218`
- `fix/deploy-manifest-unknown-20261218`
- `fix/disk-memory-governance-20261218`
- `fix/dispatch-decision-log-20261218`
- `fix/dispatch-efficiency-gpt62sol-20261216`
- `fix/dispatch-observability-20261218`
- `fix/dispatch-observability-e-20261218`
- `fix/epoch-fencing-align-beta-20261217`
- `fix/executor-tier-overflow-20261218`
- `fix/integrate-bridge-batch-b-20261218`
- `fix/integrate-bridge-batch-e-20261218`
- `fix/integrate-canary-gate-20261217`
- `fix/integrate-infra1-20261217`
- `fix/integrate-infra2-20261217`
- `fix/keeper-inbox-wake-v3-20261216`
- `fix/lane-backtest-lease-impl-20261216`
- `fix/lane-notify-socket-restore-v2-20261216`
- `fix/lane-queue-db-missing-20261218`
- `fix/lane-queue-depends-on-v2-20261216`
- `fix/lane-queue-pause-rollback-20261216`
- `fix/lanequeue-backfill-backtest-20261216`
- `fix/lanequeue-depends-gate-v3-20261216`
- `fix/lease-warm-pool-v2-20261216`
- `fix/live-shape-gate-template-20261218`
- `fix/mcp-relay-conn-limit-20261218`
- `fix/mcp-relay-conn-threadcount-20261216`
- `fix/mcp-relay-notify-override-v2-20261216`
- `fix/merge-bridge-batch-a-20261218`
- `fix/merge-bridge-batch-ab-20261218`
- `fix/merge-bridge-batch-ac-20261218`
- `fix/merge-bridge-batch-af-20261218`
- `fix/merge-bridge-batch-ah-20261218`
- `fix/merge-bridge-batch-ai-20261218`
- `fix/merge-bridge-batch-d-20261218`
- `fix/merge-bridge-batch-n-20261218`
- `fix/merge-bridge-batch-p-20261218`
- `fix/merge-bridge-batch-w-20261218`
- `fix/merge-bridge-batch-x-20261218`
- `fix/merge-bridge-batch-y-20261218`
- `fix/merge-bridge-batch53-20261217`
- `fix/merge-delete-branch-20261218`
- `fix/merge-delete-branch-root-20261218`
- `fix/merge-diskmem-20261218`
- `fix/model-429-retry-backoff-20261218`
- `fix/observability-acp-stderr-20261218`
- `fix/path-selfcheck-probe-20261218`
- `fix/path-selfcheck-probe-v2-20261218`
- `fix/path-selfcheck-timer-20261218`
- `fix/pi-110-migration-regression-20261216`
- `fix/pi-provider-cred-ref-20261218`
- `fix/pi110-migration-regression-20261218`
- `fix/quarantine-cooldown-autoclear-20261218`
- `fix/quarantine-instance-key-20261217`
- `fix/quarantine-integrate-pr-20261218`
- `fix/relay-entrypoint-perm-root-20261218`
- `fix/relay-entrypoint-root-test-20261218`
- `fix/relay-hot-reload-backends-20261218`
- `fix/relay-hotload-backends-20261218`
- `fix/relay-lease-register-reject-20261218`
- `fix/relay-lease-rotate-drain-20261218`
- `fix/relay-stream-drop-20261217`
- `fix/session-diff-snapshot-20261218`
- `fix/session-suspend-noalt-20261218`
- `fix/settled-migration-gate-20261217`
- `fix/stale-cred-comments-20261218`
- `fix/stale-investigate-cleanup-20261218`
- `fix/windows-exe-self-uninstall-20261218`
- `fix/zombie-session-close-20261218`
- `fix/zombie-session-close-rebase-20261218`

### 在飞（20261219）（43）

- `fix/branch-audit-bridge-20261219`
- `fix/branch-audit-incremental2-20261219`
- `fix/branch-cleanup-verify-20261219`
- `fix/bridge-beta-main-reconcile-20261219`
- `fix/bridge-beta-promote-refresh-20261219`
- `fix/broker-ancestry-unknown-audit-20261219`
- `fix/canary-3300bdc2-20261219`
- `fix/canary-7d80b3e-20261219`
- `fix/canary-9351369-20261219`
- `fix/canary-9e5fba8-20261219`
- `fix/channel-health-beta-integrate-20261219`
- `fix/channel-health-failover-20261219`
- `fix/cred-secrets-beta-integrate-20261219`
- `fix/dash-calibrated-recheck-20261219`
- `fix/dash-unified-beta-integrate-20261219`
- `fix/deploy-spawn-loss-20261219`
- `fix/executor-checkout-missing-verify-20261219`
- `fix/lane-queue-verify-20261219`
- `fix/laneq-auto-settle-20261219`
- `fix/laneq-dispatch-sink-20261219`
- `fix/laneq-inflight-ledger-20261219`
- `fix/laneq-integrate-20261219`
- `fix/merge-bridge-batch-aj-20261219`
- `fix/merge-bridge-batch-al-20261219`
- `fix/merge-bridge-batch-am-20261219`
- `fix/merge-bridge-batch-an-20261219`
- `fix/merge-bridge-batch-ao-20261219`
- `fix/merge-bridge-batch-aq-20261219`
- `fix/merge-bridge-batch-ar-20261219`
- `fix/merge-bridge-batch-au-20261219`
- `fix/merge-bridge-batch-ax-20261219`
- `fix/merge-bridge-batch-bb-20261219`
- `fix/merge-bridge-batch-bc-20261219`
- `fix/merge-bridge-batch-bd-20261219`
- `fix/merge-bridge-batch-bg-20261219`
- `fix/newapi-checkout-origin-20261219`
- `fix/p0-integrate-quarantine-refresh-20261219`
- `fix/relay-detach-backend-stream-20261219`
- `fix/relay-stream-drop-root2-20261219`
- `fix/retention-delete-to-main-20261219`
- `fix/retention-delete-to-main-20261219-rebased`
- `fix/transcript-archive-disk-20261219`
- `fix/transcript-archive-rebase2-20261219`

### 供 PR 支（tip 命中 pull head）（3）

- `feat/unified-db-gpt62sol-20261216`
- `fix/capability-binding-live-20261216`
- `fix/capability-refallow-blocker-20261216`

### investigate 非候选（6）

- `investigate/bridge-beta-ready-9cb3104-20261215`
- `investigate/bridge-beta-ready-dba1e135-20261215`
- `investigate/bridge-control-image-49b66bb-20261215`
- `investigate/bridge-deploy-ready-2f7a154-20261215`
- `investigate/bridge-deploy-ready-49b66bb-20261215`
- `investigate/bridge-image-ready-49b66bb-20261215`

### 未证祖先（unknown，不盲删）（88）

- `feat/deploy-chain-gpt62sol-20261216`
- `feat/deploy-manifest-order-20261217`
- `feat/deploy-version-handshake-20261217`
- `feat/infra-perf-gpt62sol-20261216`
- `feat/lane-queue-live-20261217`
- `feat/second-deploy-gpt62sol-20261216`
- `feat/unicom-win-probe-20261217`
- `fix/acp-sync-limit-20261217`
- `fix/audit-true-verify-20261218`
- `fix/backtest-check-gate-post-20261216`
- `fix/backtest-env-separation-v2-20261216`
- `fix/backtest-env-separation-v3-20261216`
- `fix/bridge-beta-promote-preflight-20261218`
- `fix/bridge-beta-promote-preflight2-20261218`
- `fix/bridge-beta-promote-rehearsal-20261218`
- `fix/bridge-lane-queue-internal-20261216`
- `fix/broker-entry-investigate-widen-v2-20261216`
- `fix/broker-ref-policy-sync-20261216`
- `fix/canary-merge-4c29f40-20261217`
- `fix/canary-pool-20261218-1600`
- `fix/capmint-placement-v2-20261217`
- `fix/check-user-feedback-clean-20261215`
- `fix/checkout-tmp-gate-v3-20261217`
- `fix/cooldown-reprobe-deadlock-20261218`
- `fix/cred-beta-push-retest-20261216`
- `fix/cred-beta-push-retest-probe-20261218`
- `fix/cred-beta-push-retest2-20261216`
- `fix/cred-broker-secret-import-20261214`
- `fix/cred-canary-v11-20261215`
- `fix/cred-delete-stale-comments-20261218`
- `fix/cred-delete-stale-comments-rebase-20261218`
- `fix/cred-delete-stale-comments-rebase3-20261218`
- `fix/cred-deploy-retest-20261217`
- `fix/cred-derive-live-debug-20261215`
- `fix/cred-install-rewrite-20261218-rebased-beta`
- `fix/cred-lease-exact-repo-v2-20261216`
- `fix/cred-multirepo-v2-20261217`
- `fix/cred-relay-rebase-beta-20261218`
- `fix/cred-resign-refresh-e2e-20261218`
- `fix/dash-envelope-missing-pool-20261218`
- `fix/dash-execqueue-readonly-20261217`
- `fix/dash-firstbuild-backtest-20261216`
- `fix/dash-overview-backtest-harness-20261216`
- `fix/dash-provider-envelope-pool-20261218`
- `fix/dash-session-count-20261216`
- `fix/dash-session-count-recheck-20261218`
- `fix/deploy-acpbin-sync-20261217`
- `fix/disk-memory-governance-20261216`
- `fix/dispatch-capability-repo-binding-20261218`
- `fix/double-heartbeat-20261216`
- `fix/double-heartbeat-v2-20261216`
- `fix/double-heartbeat-v4-20261216`
- `fix/double-heartbeat-v5-20261216`
- `fix/empty-workspace-regress-20261218`
- `fix/emptyws-writecheck-20261218`
- `fix/keeper-inbox-wake-integration-v2-20261216`
- `fix/lane-hibernate-wake-20261216`
- `fix/lane-hibernate-wake-v2-20261216`
- `fix/lane-hibernate-wake-v3-20261216`
- `fix/lane-hibernate-wake-v4-20261216`
- `fix/lane-notify-done-gate-20261216`
- `fix/lane-notify-migration-verify-20261216`
- `fix/lane-notify-migration-verify-v2-20261216`
- `fix/lane-queue-depends-on-20261216`
- `fix/lanequeue-mvp-backtest-20261216`
- `fix/mcp-relay-conn-limit-20261217`
- `fix/mcp-tunnel-failopen-20261215`
- `fix/merge-bridge-batch-z-20261218`
- `fix/merge-bridge-batch54-20261217`
- `fix/migrate-cred-coords-20261217`
- `fix/migration-exhausted-cooldown-20261216`
- `fix/path-selfcheck-g-20261218`
- `fix/pi-acp-dist-sync-20261218`
- `fix/pool-recovery-probe-20261215-1355`
- `fix/quarantine-pr-preflight-20261218`
- `fix/relay-backends-hotreload-20261216`
- `fix/relay-closefin-retest-20261218`
- `fix/relay-entrypoint-perm-test-20261218`
- `fix/relay-entrypoint-perm-test-20261218-rebased-beta`
- `fix/relay-lease-register-reject-verify-20261218`
- `fix/relay-stream-drop-20261218b`
- `fix/stale-investigate-comments-20261218`
- `fix/windows-exe-self-uninstall-20261216`
- `fix/windows-exe-self-uninstall-v2-20261216`
- `fix/windows-exe-vet-20261217`
- `fix/zombie-close-verify-20261218`
- `fix/zombie-session-audit-20261218`
- `fix/zombie-session-close-20261218b`

### 保护名（main/beta/backup/live 模式）（4）

- `beta`
- `fix/session-backups-retention-20261217`
- `fix/session-backups-retention-20261218`
- `main`

## 新问题

无。

## 结算

已结算待合：报告支 `fix/branch-cleanup-batch1-20261219` 已推，待合入。
