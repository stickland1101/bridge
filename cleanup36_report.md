# CLEANUP-BRIDGE36 分支清理报告（已结算待合 beta）

- lane: `fix/cleanup-bridge36-20261220`
- marker: `CLEANUP-BRIDGE36-DONE`
- 状态: 已结算待合；合并进 beta 后才算完成
- repo: bridge
- 隔离目录: `/work/bridge-cleanup36-2248`（唯一后缀）
- 会话专属 /tmp: `/tmp/bridge-cleanup36-2248`

## Gate0 正面条件

- 落租约宿主上的隔离目录：`/work/bridge-cleanup36-2248`
- `/work/bridge` 是 git 仓：`git rev-parse --is-inside-work-tree` -> `true`
- remote：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- `insteadOf`：`https://github.com/` 与 `git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`（broker）
- 磁盘：`df -h /work` -> 可用 104G（>= 20G）
- clone：`git clone --filter=tree:0 --no-checkout https://github.com/stickland1101/bridge.git /work/bridge-cleanup36-2248` -> `CLONE_RC=0`
- 未匿名直连 github.com 私仓；凭据由 capability broker 注入，未写入日志/报告。

## ls-remote 全清单

- 清理前：`git ls-remote --heads origin` -> `LS_REMOTE_RC=0`，125 个 head。
- 清理后：同一命令 -> `POST_ALL_LS_REMOTE_RC=0`，123 个 head。
- 保护 ref 仍在：`main d7847e40723a06cfa32e2fc6a07ec839c2d4918e`、`beta 4ac4ec7bcb476edab768b8ad571af33a31c6d1c4`。

## 逐支祖先判定

规则：`git merge-base --is-ancestor <branch-tip> origin/beta`（以及 `origin/main`）。使用 tree:0 clone 的本地 commit 对象，未做懒取回全量、未用 `--no-filter/--unshallow/--find-object`。

- `main`：保护，永不删。
- `beta`：保护，永不删。
- 确已合入 beta 且本轮删除：2 支
  - `fix/lease-supply-watermark-20261220` tip `c4e8ec124a0fe11e2cbcf0071f836f9a5a82aca4`
  - `fix/long-tmpdir-socket-20261220` tip `5f83cd37d8424fa21416891f3543327502ada0a4`
- main 祖先：除 main 自身外 0 支。
- 非 beta/main 祖先：121 支，全部列入下方 UNKNOWN 清单，不盲删。
- 在飞 lane 支（如 `fix/merge-bridge-batch-eb-20261220`）不在祖先集，保留。
- 供 PR 支、受保护禁派支无法由祖先关系证明可删，一律按 UNKNOWN 保留。
- 无 `backup*`/`live*` 命名的远端分支；保护策略仍按 main/beta/backup/live/in-flight/PR/protected 执行。

## 删除动作

删除前实时快照：`git ls-remote --heads origin refs/heads/beta refs/heads/fix/lease-supply-watermark-20261220 refs/heads/fix/long-tmpdir-socket-20261220` -> `PRE_LS_REMOTE_RC=0`；两支均为 beta tip `4ac4ec7...` 的祖先（`merge-base --is-ancestor` rc=0）。

1. `git push origin --delete fix/lease-supply-watermark-20261220`
   - `DELETE_RC=0`
   - 原文：`- [deleted]         fix/lease-supply-watermark-20261220`
   - 复核：`git ls-remote --heads origin refs/heads/fix/lease-supply-watermark-20261220` -> `POST_LS_REMOTE_RC=0`，输出为空（已消失）。
2. `git push origin --delete fix/long-tmpdir-socket-20261220`
   - `DELETE_RC=0`
   - 原文：`- [deleted]         fix/long-tmpdir-socket-20261220`
   - 复核：`git ls-remote --heads origin refs/heads/fix/long-tmpdir-socket-20261220` -> `POST_LS_REMOTE_RC=0`，输出为空（已消失）。

- 403/删除拒绝清单：无。
- 全量复核：清理后 123 head 中不含上述两支（`ABSENT_BOTH`），main/beta 仍在。

## 不明保留列清单（UNKNOWN，121 支，不盲删）

格式：`branch tip`

```
feat/deploy-manifest-order-20261217 55637e9b
feat/deploy-version-handshake-20261217 f0ed77c8
feat/infra-perf-gpt62sol-20261216 670bbd9b
feat/lane-queue-live-20261217 6bd50c2d
feat/second-deploy-gpt62sol-20261216 88911d24
feat/unicom-win-probe-20261217 3793c114
fix/acp-sync-limit-20261217 94cdcfb9
fix/audit-true-verify-20261218 d35e67a6
fix/backtest-check-gate-post-20261216 b3b9a229
fix/backtest-env-separation-v2-20261216 3a79ee61
fix/backtest-env-separation-v3-20261216 62741b82
fix/branch-cleanup-batch19-20261220 039a4a7d
fix/bridge-beta-promote-preflight-20261218 292d7a5f
fix/bridge-beta-promote-preflight2-20261218 69cdf68d
fix/bridge-beta-promote-rehearsal-20261218 3f68e18f
fix/bridge-beta-promote-verify-2233-20261219 301cb21c
fix/bridge-lane-queue-internal-20261216 0cbf0ab3
fix/broker-entry-investigate-widen-v2-20261216 f69df470
fix/broker-ref-policy-sync-20261216 e71d3b73
fix/canary-merge-4c29f40-20261217 4523e6a4
fix/canary-pool-20261218-1600 75bb9f54
fix/capability-binding-live-20261216 eba7d64e
fix/capmint-placement-v2-20261217 04af980c
fix/check-user-feedback-clean-20261215 2bfbd2dc
fix/checkout-tmp-gate-v3-20261217 c0e3fa65
fix/contains-batch-20261220 99990f5c
fix/cooldown-reprobe-deadlock-20261218 d92ede16
fix/cred-beta-push-retest-20261216 ed46bc70
fix/cred-beta-push-retest-probe-20261218 a24d8279
fix/cred-beta-push-retest2-20261216 1ef71721
fix/cred-broker-secret-import-20261214 a04f61b8
fix/cred-canary-v11-20261215 25b5c86e
fix/cred-delete-stale-comments-20261218 e8057ccf
fix/cred-delete-stale-comments-rebase-20261218 4cacd036
fix/cred-delete-stale-comments-rebase3-20261218 f325944a
fix/cred-deploy-retest-20261217 0cd70405
fix/cred-derive-live-debug-20261215 bb78d9a7
fix/cred-install-rewrite-20261218-rebased-beta 63ce06c1
fix/cred-lease-exact-repo-v2-20261216 e7b2bf10
fix/cred-multirepo-v2-20261217 88701308
fix/cred-relay-rebase-beta-20261218 e69675f6
fix/cred-resign-refresh-e2e-20261218 4dd6028e
fix/dash-envelope-missing-pool-20261218 7429fd45
fix/dash-execqueue-readonly-20261217 4da7f24d
fix/dash-firstbuild-backtest-20261216 6e308e80
fix/dash-overview-backtest-harness-20261216 1c78c0e1
fix/dash-provider-envelope-pool-20261218 aaa79b79
fix/dash-session-count-20261216 9b02b369
fix/deploy-acpbin-sync-20261217 2547eb60
fix/disk-memory-governance-20261216 04be9343
fix/dispatch-capability-repo-binding-20261218 228772b5
fix/double-heartbeat-20261216 227ee6a5
fix/double-heartbeat-v2-20261216 f05e7d36
fix/double-heartbeat-v4-20261216 984a87cd
fix/double-heartbeat-v5-20261216 99d3877f
fix/empty-workspace-regress-20261218 c6152b97
fix/emptyws-writecheck-20261218 a0376d27
fix/keeper-inbox-wake-integration-v2-20261216 ddb06e3e
fix/lane-hibernate-wake-20261216 ef925343
fix/lane-hibernate-wake-v2-20261216 c34df563
fix/lane-hibernate-wake-v3-20261216 6be4569e
fix/lane-hibernate-wake-v4-20261216 9865c971
fix/lane-notify-migration-verify-20261216 20ebd062
fix/lane-notify-migration-verify-v2-20261216 149e8b4d
fix/lane-queue-depends-on-20261216 8062c1b0
fix/laneq-auto-settle-20261219 cf9fd87f
fix/laneq-dispatch-sink-20261219 58bfdbfb
fix/laneq-inflight-ledger-20261219 9aadab95
fix/lanequeue-mvp-backtest-20261216 34569fba
fix/mcp-relay-conn-limit-20261217 5756a4cc
fix/mcp-tunnel-failopen-20261215 561f1749
fix/merge-bridge-batch-ce-20261219 5d8a8f12
fix/merge-bridge-batch-cj-20261220 71e27cb5
fix/merge-bridge-batch-co-20261220 e5e49417
fix/merge-bridge-batch-cr-20261220 abe8945e
fix/merge-bridge-batch-cs-20261220 52f4ff77
fix/merge-bridge-batch-cv-20261220 c3a6fe78
fix/merge-bridge-batch-do-20261220 79f45982
fix/merge-bridge-batch-dp-20261220 c1eee9a1
fix/merge-bridge-batch-dq-20261220 749d6547
fix/merge-bridge-batch-dt-20261220 e162024e
fix/merge-bridge-batch-dx-20261220 178d3df9
fix/merge-bridge-batch-eb-20261220 40d6610c
fix/migrate-cred-coords-20261217 f2050419
fix/migration-exhausted-cooldown-20261216 cdb6e6a7
fix/path-selfcheck-g-20261218 9db12e98
fix/pi-acp-dist-sync-20261218 6c18f47b
fix/pool-recovery-probe-20261215-1355 d47babf1
fix/quarantine-pr-preflight-20261218 e2739daf
fix/relay-backends-hotreload-20261216 8b25d2fe
fix/relay-closefin-retest-20261218 03e48dad
fix/relay-detach-backend-stream-20261219 28865652
fix/relay-entrypoint-perm-test-20261218 1849a41c
fix/relay-entrypoint-perm-test-20261218-rebased-beta 5287380a
fix/relay-lease-register-reject-verify-20261218 21669141
fix/relay-stream-drop-20261218b e3ddf668
fix/retention-delete-to-main-20261219 97ad6c84
fix/session-backups-retention-20261217 19eb31c1
fix/spawn-canary-20261220-0402 f27f1902
fix/spawn-canary-20261220-0452 65d28429
fix/spawn-canary-20261220-3442365 d76b6ba6
fix/spawn-canary-20261220-d1fe1e0 6c04509b
fix/spawn-canary-20261220-d7847e4 5efc29b5
fix/spawn-canary-20261220-pool-recover-0645 6c135835
fix/spawn-canary-20261220-poolrecover-1110 cd2500e6
fix/spawn-verdict-table-20261220 604b3053
fix/stale-investigate-comments-20261218 37a57b8b
fix/transcript-archive-disk-20261219 bf9845ca
fix/unicom-windows-lane-paths-20261219 a4668cdc
fix/windows-exe-self-uninstall-20261216 8acda9fb
fix/windows-exe-self-uninstall-v2-20261216 d1979e08
fix/windows-exe-vet-20261217 2a28dec1
fix/zombie-close-verify-20261218 289d7be1
fix/zombie-session-audit-20261218 4d86ff5a
fix/zombie-session-close-20261218b d56395c6
investigate/bridge-beta-ready-9cb3104-20261215 4f7abbb6
investigate/bridge-beta-ready-dba1e135-20261215 969491bf
investigate/bridge-control-image-49b66bb-20261215 402d1ff5
investigate/bridge-deploy-ready-2f7a154-20261215 1794a737
investigate/bridge-deploy-ready-49b66bb-20261215 b90b46ba
investigate/bridge-image-ready-49b66bb-20261215 a7d82ec4
```

## 新问题

无新增阻塞问题。7148/7156 的删支通路在本轮以 `DELETE_RC=0` 再次验证，未复现 403。

环境观察（非阻塞）：`/usr/local/bin/bridge`（`bridge 4c29f40`）的 `branch cleanup` 在只有 `origin/beta`、无本地 `refs/heads/beta` 的 tree:0 clone 中报 `fatal: Not a valid object name refs/heads/beta`；改用 git 原语完成同一祖先判定/删除/复核路径。

## 冒烟

- 模块/路径：远端删支 + ls-remote 复核（纯报告 lane，无代码修改）。
- 命令 1：`/usr/local/bin/bridge branch cleanup -dir /work/bridge-cleanup36-2248 -source fix/lease-supply-watermark-20261220 -merged-into refs/heads/beta`
  - 结果原文：`bridge branch cleanup: git merge-base --is-ancestor failed: fatal: Not a valid object name refs/heads/beta`，rc=1（陈旧 CLI 期望本地 beta ref；不是删除通路本身）。
- 命令 2：`git merge-base --is-ancestor c4e8ec124a0fe11e2cbcf0071f836f9a5a82aca4 4ac4ec7bcb476edab768b8ad571af33a31c6d1c4` -> rc=0。
- 命令 3：`git push origin --delete fix/lease-supply-watermark-20261220` -> `DELETE_RC=0`，`- [deleted]`。
- 命令 4：`git ls-remote --heads origin refs/heads/fix/lease-supply-watermark-20261220` -> `POST_LS_REMOTE_RC=0`，空输出。
- 命令 5：`git push origin --delete fix/long-tmpdir-socket-20261220` -> `DELETE_RC=0`，`- [deleted]`。
- 命令 6：`git ls-remote --heads origin refs/heads/fix/long-tmpdir-socket-20261220` -> `POST_LS_REMOTE_RC=0`，空输出。
- 结论：真实远端删除与复核路径通过；bridge CLI 冒烟失败已如实记录，不影响本报告结论。

## 本分支推送与 ls-remote 自核

- 报告分支：`fix/cleanup-bridge36-20261220`
- 基线：`beta 4ac4ec7bcb476edab768b8ad571af33a31c6d1c4`
- 推送：`git push origin fix/cleanup-bridge36-20261220`（只推本 fix 分支，未推 main/beta）
- 自核：`git ls-remote --heads origin refs/heads/fix/cleanup-bridge36-20261220` 与本地 HEAD 一致 -> PASS（head sha 见 lane 结算消息/commit）。

## 结算

- 删除：2 支（均 `DELETE_RC=0` 且 ls-remote 复核消失）。
- 剩余：123 支 = main/beta 保护 2 支 + UNKNOWN 保留 121 支。
- UNKNOWN：121 支。
- 403：0。
- 新问题：无（仅记录陈旧 CLI 的非阻塞环境观察）。
- 状态：已结算待合 beta；合并后才算完成。
- done marker：`CLEANUP-BRIDGE36-DONE`
