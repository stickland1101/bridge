# CLEANUP25-DONE

- lane: `fix/branch-cleanup-batch25-20261220`
- repo: bridge
- isolated clone: `/work/bridge-cl25-20261219T220000Z-32270`（唯一后缀 `cl25-20261219T220000Z-32270`）
- session tmp: `/tmp/pi-cl25-20261219T220000Z-32270`
- marker: `CLEANUP25-DONE`
- date: 2026-12-19 UTC（分支名窗口 20261220）
- 性质：分支清理核对/删除尝试/报告。未修改代码模块，未推 `main`/`beta`。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `ef216e68a7f1`（容器 12 位 hex，非 `hcss-ecs-47d5`）；按规则「hostname=... 或 /work 存在」由 `/work` 满足 → PASS |
| /work | 存在（`drwxr-xr-x 45 root root`） |
| 目标仓 git | PASS：`/work/bridge` 是 git checkout，当前 `main` |
| remote（配置后） | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push） |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| credential.helper | PASS：`!cred-git-helper`（global） |
| disk | PASS：overlay 108G，Avail 99G >= 20G |
| isolation | PASS：clone 带唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout 做删除 |

insteadOf 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS（无 BLOCKED，零写条件未触发）。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（lease id，非凭据）。凭据值不入日志/报告。

## 3. 远端快照

- `git ls-remote --heads origin`：rc=0，**115 heads**
- heads 排序 sha256：`c6ea0e4cf63545b035e17e41720876fda4c7ef169ceff2f5077f5976ebc8c5fe`
- `main` = `b2ae06c236b33b5636157762b85b4f2477aec147`
- `beta` = `311553e88641986b78c65cb9f26e58bbf097680a`
- PR refs：**41**（`refs/pull/*/head`，sha256 `9a251836d5c93a649a4f3de43ec1f1587b4b351da37bb40d1b16d0da752b215a`）
- 删除尝试后复跑 `ls-remote --heads`：**115 heads，NO_CHANGE**（sha256 同上）。
- 本 lane 运行期间未见并发 head 变化。

## 4. 方法

1. 经 `insteadOf` 从 broker 隔离 clone：`git clone --filter=blob:none --no-checkout`；`rev-parse --is-shallow-repository` -> `false`。
2. `git fetch origin '+refs/heads/*:refs/remotes/origin/*'`，rc=0；fetched tips 与 `ls-remote` 快照逐行比对：**115/115 TIPS_MATCH=YES**。
3. 祖先判定：对每个 head 执行 `git merge-base --is-ancestor <tip> refs/remotes/origin/main` 与 `... origin/beta`；只用本地对象，**rc=0 才算已合并**，rc=1/其他一律保留。未做 `--unshallow`/全量取回。
4. 「无独有内容」证明（不取 blob）：先求 `main ∪ beta` 可达的 tree 闭包（`git log --format=%T` + 仅对 tree 对象做 `cat-file --batch`，闭包 **6596** 个 tree）。对每个分支取 `git rev-list <tip> --not main beta` 的独有提交，若其每个提交 tree 都在闭包中，则该分支每个快照都已存在于主线历史 → 无独有文件内容，判 `SUPERSEDED`。
5. 分析阶段设置 `GIT_NO_LAZY_FETCH=1`，任何缺对象会显式报错而不是懒取回。方法说明（如实披露）：在改用 tree 闭包法之前，一次 `git rev-list --objects` 探测触发了单对象懒取回尝试（随后弃用；未做全量比对）。
6. 保护规则（永不删）：`main`/`beta`；备份名（`backup*`/`*-backup*`）；live 名（`live*`/`*-live-*`）；`investigate/*` 证据；`fix/branch-cleanup*` 报告证据；`fix/merge-bridge-*` 集成支；`crawl*`；当前在飞窗口（名字含 `20261219`/`20261220`）；tip 命中 `refs/pull/*/head` 的供 PR 支。
7. 删除仅对「已证已合并」或「已证无独有内容」且未保护的分支执行：`git push origin --delete <b>`（绝不 force），每支只尝试一次；403 记录后**不重试**。

## 5. 结果

- 当前 heads：**115** = `main`/`beta` 2 + `fix/*` 100 + `feat/*` 7 + `investigate/*` 6。
- **已合并未删（proven ancestor，非主线）**：**1** → `fix/merge-bridge-batch-cp2-20261220`（`ff96102c033f633c031746949ae31f695aba20eb`），受保护（integration-merge + 在飞窗口），**不删**。
- **被取代且确认无独有内容**：**3**
  - `fix/cred-beta-push-retest-probe-20261218` = `a24d8279e9212119efff428c23e1c48ef28d6c60`（独有提交 1，未覆盖 tree 0）
  - `fix/cred-deploy-retest-20261217` = `0cd704050381fe6fe0053eecf6d52e72d78dd869`（独有提交 1，未覆盖 tree 0）
  - `fix/emptyws-writecheck-20261218` = `a0376d27ee3f973512f3eae9db74f182ea1e24fd`（独有提交 1，未覆盖 tree 0）
- **删除尝试：3；删除成功：0；403：3**（逐支一次，未重试）。
- **保留不明/未证祖先**：**109**（不猜删；未保护 84 个 + 受保护 25 个，原因可重叠）。
- 保护保留（按原因计，可重叠）：在飞窗口 19、integration-merge 8、investigate 6、live 3、permanent-mainline 2、pr-head 1、cleanup-report 1、backup 1。

### 403 清单（原文，脱敏）

三支返回相同 stderr（每支 `git push origin --delete <b>`，rc=1）：

```text
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
```

- `fix/cred-beta-push-retest-probe-20261218`：403，未重试（仍存在）
- `fix/cred-deploy-retest-20261217`：403，未重试（仍存在）
- `fix/emptyws-writecheck-20261218`：403，未重试（仍存在）

明细见 `reports/branch-cleanup-batch25-20261220.tsv`（115 行数据 + 表头；列：branch/tip/anc_main/anc_beta/ahead_main/ahead_beta/pr_head/protection/status/n_unique/n_uncovered；anc rc=0 表示祖先=已合并）。

## 6. 新问题

无新模式：分支删除被 broker/远端以 HTTP 403 拒绝（3/3），已按任务要求如实列清单且不重试；不重试即无配额消耗。未发现其他新问题。

## 7. 冒烟

纯报告 + 远端 ref 操作；相关真实调用（删除后，隔离 clone 内）：

```text
$ git -C /work/bridge-cl25-20261219T220000Z-32270 ls-remote --heads origin
rc=0  heads=115  （与删除前快照 NO_CHANGE）
311553e88641986b78c65cb9f26e58bbf097680a	refs/heads/beta
1858e234e47d1bbe345fd783271149e12ba1ab51	refs/heads/feat/deploy-chain-gpt62sol-20261216
55637e9b7b2fbc1199bc17f5545f070d6082cd6c	refs/heads/feat/deploy-manifest-order-20261217
f0ed77c849a37cc9f54b5a944741fa84db87be61	refs/heads/feat/deploy-version-handshake-20261217
670bbd9ba0f1ab6174eb07d3d73c581497a6665a	refs/heads/feat/infra-perf-gpt62sol-20261216
6bd50c2d0016892634d29a7e08f609ff5a2611c3	refs/heads/feat/lane-queue-live-20261217
88911d2494197e1b6704afccdff498a033449e8b	refs/heads/feat/second-deploy-gpt62sol-20261216
3793c114b8a932dcef07f33e262ccb6eb2623caa	refs/heads/feat/unicom-win-probe-20261217
94cdcfb96b3c738023c09a524ab0ffba3d398a58	refs/heads/fix/acp-sync-limit-20261217
d35e67a62d90522b66be75e847713750e9e33b13	refs/heads/fix/audit-true-verify-20261218
b3b9a229f05b45bd54595d661244f834201da75f	refs/heads/fix/backtest-check-gate-post-20261216
3a79ee61ed3c51d0e12b0d4e29dc8a5896dc92ac	refs/heads/fix/backtest-env-separation-v2-20261216
62741b82f92935a9afaafd4b8341015fc2008cdf	refs/heads/fix/backtest-env-separation-v3-20261216
039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3	refs/heads/fix/branch-cleanup-batch19-20261220
292d7a5f40025fbe65c2dbcc4c86e491e34e0941	refs/heads/fix/bridge-beta-promote-preflight-20261218
69cdf68d6c51749590a184cac20e72e5d2e59a2b	refs/heads/fix/bridge-beta-promote-preflight2-20261218
3f68e18fc173ef182111633bd0dbc1e365e60dad	refs/heads/fix/bridge-beta-promote-rehearsal-20261218
301cb21cf66ee4b4227426c32ba5e2189da05320	refs/heads/fix/bridge-beta-promote-verify-2233-20261219
0cbf0ab384480aaf54bfb5242c40e35979b766b6	refs/heads/fix/bridge-lane-queue-internal-20261216
f69df4708f53bc093d85ee2da3d7940f03cfbcd1	refs/heads/fix/broker-entry-investigate-widen-v2-20261216
e71d3b73f47b00a4284310c79d08ac7a813f5963	refs/heads/fix/broker-ref-policy-sync-20261216
4523e6a40096e1b47cb1f3cd55a1f04aed721848	refs/heads/fix/canary-merge-4c29f40-20261217
75bb9f54cf3ceae1643054a1db480150e3a1400d	refs/heads/fix/canary-pool-20261218-1600
eba7d64ec776f9c16eff25f841e46e0a33a46613	refs/heads/fix/capability-binding-live-20261216
04af980c5ac5f70799780be040465f7ac3bf6f45	refs/heads/fix/capmint-placement-v2-20261217
2bfbd2dc46fadb6434e71825d36546c734f25c21	refs/heads/fix/check-user-feedback-clean-20261215
c0e3fa65fc8888b364dd02971ff2955c47f4c5ac	refs/heads/fix/checkout-tmp-gate-v3-20261217
d92ede169a69033501c5eed1471aa666e6904a9a	refs/heads/fix/cooldown-reprobe-deadlock-20261218
ed46bc702b873b5fbc4b252030f6afe869f6666d	refs/heads/fix/cred-beta-push-retest-20261216
a24d8279e9212119efff428c23e1c48ef28d6c60	refs/heads/fix/cred-beta-push-retest-probe-20261218
1ef71721f297924d5619c49e8badec015396e0fc	refs/heads/fix/cred-beta-push-retest2-20261216
a04f61b8bf9287f6b23c8b550b7666cf6b2ffc18	refs/heads/fix/cred-broker-secret-import-20261214
25b5c86e11ce7759d3c78702c059607da69ca443	refs/heads/fix/cred-canary-v11-20261215
e8057ccfc86f8e818b1ed4aabfb89585d4745099	refs/heads/fix/cred-delete-stale-comments-20261218
4cacd036f5a313284805ab920ee7ff048cf91ace	refs/heads/fix/cred-delete-stale-comments-rebase-20261218
f325944ab46127dab46dea78f3393f406f432443	refs/heads/fix/cred-delete-stale-comments-rebase3-20261218
0cd704050381fe6fe0053eecf6d52e72d78dd869	refs/heads/fix/cred-deploy-retest-20261217
bb78d9a78ec9c584add3a79127673635ccfa1544	refs/heads/fix/cred-derive-live-debug-20261215
63ce06c1d0ad9c8840d0f237233ed4bbaea205a5	refs/heads/fix/cred-install-rewrite-20261218-rebased-beta
e7b2bf107a1dbd7434e4959767340f22d75aa036	refs/heads/fix/cred-lease-exact-repo-v2-20261216
887013088eab30692696fce09401395ddd3329e8	refs/heads/fix/cred-multirepo-v2-20261217
e69675f6584938627fb86b49dfea71762c1311fd	refs/heads/fix/cred-relay-rebase-beta-20261218
4dd6028e19c161d4b88de4cf08d57e41e93d68f4	refs/heads/fix/cred-resign-refresh-e2e-20261218
7429fd45d7f41884bc82a3ca1f129284ac294ed1	refs/heads/fix/dash-envelope-missing-pool-20261218
4da7f24d5168c5ba9d7414aac68702634868056c	refs/heads/fix/dash-execqueue-readonly-20261217
6e308e806a48e4f61db80fae0e3956fca966fe31	refs/heads/fix/dash-firstbuild-backtest-20261216
1c78c0e13666718244e5f3e8da1b593ec81acf88	refs/heads/fix/dash-overview-backtest-harness-20261216
aaa79b7976191bf6c419fbbe14488cbf6d1f1373	refs/heads/fix/dash-provider-envelope-pool-20261218
9b02b369080e17715cd220167c2439a721b24573	refs/heads/fix/dash-session-count-20261216
2de57dcbe929917ee5c83a6e7b5b99ff2612ed70	refs/heads/fix/dash-session-count-recheck-20261218
2547eb6003f4374d3237c8366c4033016ce673ae	refs/heads/fix/deploy-acpbin-sync-20261217
04be93433b2736703f77b2c0b22f14a1aff48c1a	refs/heads/fix/disk-memory-governance-20261216
228772b51dfd9d992f956a7329b47daad0569854	refs/heads/fix/dispatch-capability-repo-binding-20261218
227ee6a52cb44d637adffe1e43e02f7cc45e36fc	refs/heads/fix/double-heartbeat-20261216
f05e7d36d110f35d01223a22d3f70b6bb1e6f63d	refs/heads/fix/double-heartbeat-v2-20261216
984a87cdc9a8a4129daa852ac629c19a04a04353	refs/heads/fix/double-heartbeat-v4-20261216
99d3877fe61b2cbb6aef0e853f021a821b2669f9	refs/heads/fix/double-heartbeat-v5-20261216
c6152b97365e7873eebf1db2183b426075970ccc	refs/heads/fix/empty-workspace-regress-20261218
a0376d27ee3f973512f3eae9db74f182ea1e24fd	refs/heads/fix/emptyws-writecheck-20261218
ddb06e3ec375c45d65da409936bf8a8185e3ddb2	refs/heads/fix/keeper-inbox-wake-integration-v2-20261216
ef9253434603134c2443a961b78f2548b9d917e0	refs/heads/fix/lane-hibernate-wake-20261216
c34df563591d6faf6f678277a88d9227347d8fa5	refs/heads/fix/lane-hibernate-wake-v2-20261216
6be4569ed71a11c3bdc9510b5900fbd8ee838e02	refs/heads/fix/lane-hibernate-wake-v3-20261216
9865c971e54179f0c4ced4a1eaa3a3a3ad59bcf6	refs/heads/fix/lane-hibernate-wake-v4-20261216
4c367cadc84ce7a99c0173e1a4f0a8bc0a219c10	refs/heads/fix/lane-notify-done-gate-20261216
20ebd0621eaebb92210dc078fa3d477afa615a95	refs/heads/fix/lane-notify-migration-verify-20261216
149e8b4df1a2f8df110e7739afb9131150a655a7	refs/heads/fix/lane-notify-migration-verify-v2-20261216
8062c1b0d93c7036940929ae2d9117e3504a0ccd	refs/heads/fix/lane-queue-depends-on-20261216
cf9fd87f927a37c4c00394d0f926d4deade31e57	refs/heads/fix/laneq-auto-settle-20261219
58bfdbfb6c5738a6762640677684a61f92bdc0ac	refs/heads/fix/laneq-dispatch-sink-20261219
9aadab954c47c0cf42403ec9f7440119a1b87689	refs/heads/fix/laneq-inflight-ledger-20261219
34569fbaf0972fbaa9f22f685f977f0f723aa710	refs/heads/fix/lanequeue-mvp-backtest-20261216
5756a4cc178031959f9c6c53d6608f3ee564f298	refs/heads/fix/mcp-relay-conn-limit-20261217
561f174911ea25fb9e2178680d6a86e9d7385972	refs/heads/fix/mcp-tunnel-failopen-20261215
5d8a8f124e70d09196c6120e38c2d08ad48787c7	refs/heads/fix/merge-bridge-batch-ce-20261219
71e27cb5da51361cf1e06b5ad4d4bfec97ab184a	refs/heads/fix/merge-bridge-batch-cj-20261220
e5e494174b5c45fa25a7e9dec736c9b830a01bf6	refs/heads/fix/merge-bridge-batch-co-20261220
ff96102c033f633c031746949ae31f695aba20eb	refs/heads/fix/merge-bridge-batch-cp2-20261220
abe8945ecc71f0cde68db8f1c0dc264a9dab0664	refs/heads/fix/merge-bridge-batch-cr-20261220
52f4ff77672d85d559e6c5e06e1872e4438a22c0	refs/heads/fix/merge-bridge-batch-cs-20261220
c3a6fe78484d91040953b21b585f3dc4a0a51032	refs/heads/fix/merge-bridge-batch-cv-20261220
046a7456453a102f29cf1ce281099e4c3f71c460	refs/heads/fix/merge-bridge-batch-cw-20261220
f20504194f6e6895d5955725bf9b36d44ba123f9	refs/heads/fix/migrate-cred-coords-20261217
cdb6e6a74377b6596d8e903f68896ccdf1c2dad6	refs/heads/fix/migration-exhausted-cooldown-20261216
9db12e98a097252cad5341d65dfa6a230e709d09	refs/heads/fix/path-selfcheck-g-20261218
6c18f47b38b2c228a89d4f0545d7198305d01f9d	refs/heads/fix/pi-acp-dist-sync-20261218
d47babf1e5c73a56042f2ba1983018290633ce24	refs/heads/fix/pool-recovery-probe-20261215-1355
e2739dafed7a31b1d1054e3cb03d0e2a96b4efc2	refs/heads/fix/quarantine-pr-preflight-20261218
8b25d2fefe7b5aa9dc7019d82efc0a34d7b20c0a	refs/heads/fix/relay-backends-hotreload-20261216
03e48dad15973138990c62ad08bed4593d92aa79	refs/heads/fix/relay-closefin-retest-20261218
28865652552a8a7a9d128b2aede4da7967abd740	refs/heads/fix/relay-detach-backend-stream-20261219
1849a41c79efbf044290d749ae122c7a3d438933	refs/heads/fix/relay-entrypoint-perm-test-20261218
5287380ac7f8b1e2c51e4110edbe1f84b3b7c993	refs/heads/fix/relay-entrypoint-perm-test-20261218-rebased-beta
21669141ece9c3131101b9d3f1322264fb743435	refs/heads/fix/relay-lease-register-reject-verify-20261218
e3ddf6686396e3b0de1a480b07bba37cb3e95c1e	refs/heads/fix/relay-stream-drop-20261218b
97ad6c843714751cb8969bfc05c5d58f8a441939	refs/heads/fix/retention-delete-to-main-20261219
19eb31c1d9d896474c403f1dd2719442520b1927	refs/heads/fix/session-backups-retention-20261217
f27f19022ef6920efa8dc73d115d523ca44ae6f4	refs/heads/fix/spawn-canary-20261220-0402
65d28429d1ce6b65b57d240590ef1c739a086f06	refs/heads/fix/spawn-canary-20261220-0452
37a57b8bcaad52f163c03774b7b26cb9c5abcae4	refs/heads/fix/stale-investigate-comments-20261218
bf9845ca35aea9016d206a9f020245302864bb5f	refs/heads/fix/transcript-archive-disk-20261219
a4668cdc268ec7b29ac9172f36b3176547ab8850	refs/heads/fix/unicom-windows-lane-paths-20261219
8acda9fbbb2670371f1efd7b6b41f2e3ca1706d7	refs/heads/fix/windows-exe-self-uninstall-20261216
d1979e08029208478e91f640a72edb0aa25e9287	refs/heads/fix/windows-exe-self-uninstall-v2-20261216
2a28dec134cf9ef7e87478bdfe94889005a2cead	refs/heads/fix/windows-exe-vet-20261217
289d7be19433366620e0e8e60ec3e4919760cef3	refs/heads/fix/zombie-close-verify-20261218
4d86ff5a10fce5dc6e8d709ba33853fd9bca04d3	refs/heads/fix/zombie-session-audit-20261218
d56395c609053f6aeb8e4b0dca3d3a8e7a8cf5c9	refs/heads/fix/zombie-session-close-20261218b
4f7abbb687562f51dada19a7a642d6527e9d5188	refs/heads/investigate/bridge-beta-ready-9cb3104-20261215
969491bf1deedfe60aebd0e1aa1faeb3e2782906	refs/heads/investigate/bridge-beta-ready-dba1e135-20261215
402d1ff5dd9772caa69c62ac029926999005daad	refs/heads/investigate/bridge-control-image-49b66bb-20261215
1794a73717e5f5c4ccbf1e86c0eba6a3bc8feb80	refs/heads/investigate/bridge-deploy-ready-2f7a154-20261215
b90b46ba53e0fc5ee3ebece01b367b067e42881d	refs/heads/investigate/bridge-deploy-ready-49b66bb-20261215
a7d82ec42c69c0e2166d690b3a95de7141049fff	refs/heads/investigate/bridge-image-ready-49b66bb-20261215
b2ae06c236b33b5636157762b85b4f2477aec147	refs/heads/main
```

推送后自核（报告无法自包含其提交后的 SHA）：

```text
$ git ls-remote origin refs/heads/fix/branch-cleanup-batch25-20261220
（head 见 lane_notify done 摘要）
```
