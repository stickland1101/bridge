# Bridge beta 提升定版核验（verify2233）— 2026-12-19

- 任务分支：`fix/bridge-beta-promote-verify-2233-20261219`
- Marker：`BRIDGE-PROMOTE-VERIFY2233-DONE`
- 性质：定版核验报告 + 真跑关键包测试与 `dash`/`serve` 冒烟；**只推本报告分支**，未合并 `beta`、未推送 `main`/`beta`、未部署、未删除远端分支、未改共享 `/work/bridge`。
- 隔离 clone：`/work/bridge-promote-2233-14beb753`；会话临时目录：`/tmp/bp2233-14beb753`（0700）。
- 核验时点：当前隔离环境重核/复跑完成时间 `2026-12-19T14:53:45Z`；报告写定前远端头与本地 `origin/main`/`origin/beta` 一致。
- 迁移说明：旧租约传输中断后按控制面快照继续；旧隔离 clone 与 `/tmp` 未保留，已在磁盘现状重建当前隔离 clone，并在此 clone 重新完成关键核验、测试与冒烟。远端 `main`/`beta` 头与迁移前一致。

## 0. Gate0 与隔离/取回约束

| 检查 | 结果 |
|---|---|
| 宿主/租约 | `hostname=14beb75304d6`（12-hex 仅环境标识，不单独当沙箱证明）；租约 lane=`7df40d06`，隔离目录与 `/tmp` 专属子目录独立 |
| `/work/bridge` | `git -C /work/bridge rev-parse --is-inside-work-tree` → `true`；共享 checkout 仅只读查询 remote/config，不写入 |
| remote rewrite | `origin` 指向 broker URL；全局 `url.*.insteadOf` 将 `https://github.com/`、`git@github.com:` 重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 cnb）；clone 经 broker，不直连 GitHub，未打印凭据/令牌 |
| 磁盘 | `df -h /work` → overlay 108G，可用约 107G（远高于 20G） |
| clone/fetch | `git clone --filter=blob:none --no-checkout` + `git fetch --filter=blob:none origin '+refs/heads/*:refs/remotes/origin/*'`；未用 `--no-filter`、`--unshallow`、`--find-object` |
| 祖先判定 | 所有 `merge-base --is-ancestor`、提交计数与 diff 路径均在已取回的本地 commit/tree 对象上完成，未用懒取回做祖先方向或树比对 |

## 1. 远端头、拓扑方向与 beta 超前量

`git ls-remote --heads origin main beta`（迁移前后及写报告前复核一致）：

```text
148fb6603a058879442d4162106f5c9a1f79fbaf	refs/heads/beta
d8dbf4c3f18d4af72b8efc6891c56318ec0991ac	refs/heads/main
```

- `origin/main = d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`
- `origin/beta = 148fb6603a058879442d4162106f5c9a1f79fbaf`
- `git merge-base --is-ancestor origin/main origin/beta` → **rc=0**（`main` 是 `beta` 祖先）
- `git merge-base --is-ancestor origin/beta origin/main` → **rc=1**（`beta` 不是 `main` 祖先）
- `git merge-base origin/main origin/beta` = `d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`（即 `main`）
- `git rev-list --count origin/main..origin/beta` = **19**；`origin/beta..origin/main` = **0**
- 结论：拓扑为单向 **main → beta**，`main` 可直接 fast-forward 到 `beta`，无分叉/冲突面。

## 2. beta-ahead 提交分类（19）

| # | commit | parents | 分类 | subject |
|---:|---|---:|---|---|
| 1 | `5914d8a` | 1 | report/docs | docs(reports): disk follow-up 20261219 (core triage, %h consumers, retention) |
| 2 | `a434333` | 1 | report/docs | docs(report): settle MERGE-BRIDGE-BZ-DONE (batch BZ -> beta) |
| 3 | `c6e6dc7` | 2 | merge | Merge remote-tracking branch 'origin/fix/bridge-disk-followup-20261219' into beta |
| 4 | `f5a957e` | 1 | report/docs | docs(report): settle MERGE-BRIDGE-CA-DONE (batch CA -> beta) |
| 5 | `49ac24f` | 1 | report/docs | report(branch-cleanup): batch14 classification of 121 heads; 0 deletable |
| 6 | `f893c75` | 1 | report/docs | report(branch-cleanup): batch14 reclassified against final snapshot (122 heads) |
| 7 | `92c95f8` | 2 | merge | Merge remote-tracking branch 'origin/fix/branch-cleanup-batch14-20261219' into beta |
| 8 | `e68048e` | 2 | merge | Merge remote-tracking branch 'origin/fix/merge-bridge-batch-ca-20261219' into beta |
| 9 | `aa7776f` | 1 | report/docs | docs(report): settle MERGE-BRIDGE-CB-DONE (batch CB -> beta) |
| 10 | `effaaf9` | 2 | merge | merge(beta): batch CC 6644 fix/merge-bridge-batch-cb-20261219 (MERGE-BRIDGE-CC) |
| 11 | `3a185b4` | 1 | report/docs | docs(report): settle MERGE-BRIDGE-CC-DONE (batch CC -> beta) |
| 12 | `b92df91` | 1 | report/docs | report(branch-cleanup): batch15 classification against 121-head snapshot; 0 deletable |
| 13 | `862d218` | 2 | merge | merge(beta): batch CD 6655 fix/branch-cleanup-batch15-20261219 (MERGE-BRIDGE-CD) |
| 14 | `dfe9e5a` | 2 | merge | merge(beta): batch CD 6649 fix/merge-bridge-batch-cc-20261219 (MERGE-BRIDGE-CD) |
| 15 | `3a11b42` | 1 | report/docs | report(branch-cleanup): batch16 classification against 122-head snapshot; 0 deletable |
| 16 | `1799de8` | 1 | report/docs | report(branch-cleanup): batch16 fill canonical sha256 and real smoke outputs |
| 17 | `3a26d36` | 1 | report/docs | docs(report): settle MERGE-BRIDGE-CD-DONE (batch CD -> beta) |
| 18 | `85c393d` | 2 | merge | merge(beta): batch CE 6669 fix/merge-bridge-batch-cd-20261219 (MERGE-BRIDGE-CE) |
| 19 | `148fb66` | 2 | merge | merge(beta): batch CE 6671 fix/branch-cleanup-batch16-20261219 (MERGE-BRIDGE-CE) |

分类计数：`merge=8`，`report/docs=11`；**无产品代码/脚本/配置改动提交**。

`git diff --name-only origin/main..origin/beta` 共 **12** 个文件，全部位于 `reports/`，`reports/` 之外改动数 **0**：

- `reports/branch-cleanup-batch14-20261219.md`
- `reports/branch-cleanup-batch14-20261219.tsv`
- `reports/branch-cleanup-batch15-20261219.md`
- `reports/branch-cleanup-batch15-20261219.tsv`
- `reports/branch-cleanup-batch16-20261219.md`
- `reports/branch-cleanup-batch16-20261219.tsv`
- `reports/disk-followup-20261219.md`
- `reports/merge-bridge-batch-bz-20261219.md`
- `reports/merge-bridge-batch-ca-20261219.md`
- `reports/merge-bridge-batch-cb-20261219.md`
- `reports/merge-bridge-batch-cc-20261219.md`
- `reports/merge-bridge-batch-cd-20261219.md`

## 3. PR 支清单与已合未删数

- 远端 heads 总数：`121`（`git ls-remote --heads origin` 与本地 `refs/remotes/origin/*` 逐项比对：`LSREMOTE_HEAD_COUNT=121`、`LOCAL_ORIGIN_HEAD_COUNT=121`、`REFS_EQUAL=True`）
- 排除 `main`、`beta`（以及符号 `origin/HEAD`）后的 PR 分支：**119**
- 已合入 `main`（因 `main` 为 `beta` 祖先，同时也已合入 `beta`）：**17**
- 仅已合入 `beta`、未合入 `main`：**0**
- 未合入：**102**
- **已合未删数（分支已合入 beta 且远端 head 仍存在）：17**
- 口径说明：`origin/HEAD` 是符号引用，不得计入 PR 支；此前临时计数中的 18 含 `main` 自身/符号项，按上述排除口径精确为 **17**。

### 3.1 已合未删支（17）

- `fix/branch-cleanup-batch10-20261219` @ `e1127cb` — report(branch-cleanup): batch 10 incremental audit
- `fix/branch-cleanup-batch11-20261219` @ `82ce851` — report(branch-cleanup): batch 11 incremental audit
- `fix/branch-cleanup-batch7-20261219` @ `272dd5a` — docs(report): branch cleanup batch7 - 0 deleted, 106 unproven kept
- `fix/canary-2f16d16-bridge-20261219` @ `d8dbf4c` — Merge pull request #45 from stickland1101/beta
- `fix/canary-789062b-bridge-20261219` @ `789062b` — Merge pull request #43 from stickland1101/fix/bridge-beta-promote-integrate5-20261219
- `fix/canary-b4596fc-bridge-20261219` @ `b4596fc` — Merge pull request #42 from stickland1101/fix/bridge-beta-promote-integrate4-20261219
- `fix/canary-ea5115e-bridge-20261219` @ `ea5115e` — Merge pull request #41 from stickland1101/fix/bridge-promote-integrate3-20261219
- `fix/canary-f26695a-bridge-20261219` @ `f26695a` — Merge pull request #44 from stickland1101/beta
- `fix/disk-rootcause-20261219b` @ `23c4965` — fix(deploy): retain regenerable /tmp deploy binaries under disk governor
- `fix/merge-bridge-batch-bp-20261219` @ `201184f` — docs(report): settle MERGE-BRIDGE-BATCH-BP-DONE (batch BP -> beta)
- `fix/merge-bridge-batch-bq-20261219` @ `ea8041f` — docs(report): merge bridge batch BQ (MERGE-BRIDGE-BATCH-BQ-DONE)
- `fix/merge-bridge-batch-bt-20261219` @ `3c1f4ef` — report(merge-bt): merge batch BT prepared; beta push blocked 403
- `fix/merge-bridge-batch-bv-20261219` @ `c533cff` — docs(report): settle MERGE-BRIDGE-BATCH-BV-DONE (batch BV -> beta) (6558)
- `fix/merge-bridge-batch-bw-20261219` @ `7f67f30` — docs(report): settle MERGE-BRIDGE-BW-DONE (batch BW -> beta)
- `fix/merge-bridge-batch-z-20261218` @ `df6c159` — docs(report): record transient broker 522 before beta fast-forward
- `fix/merge-bridge-batch54-20261217` @ `152abbd` — Record Bridge beta batch 54 verification and cleanup
- `fix/relay-detach-semantic-merge-20261219` @ `f70b834` — docs(report): relay detachBackend semantic merge verdict PASS (RELAY-DETACH-SEMANTIC-MERGE-DONE)

### 3.2 未合入支（102）

- `feat/deploy-chain-gpt62sol-20261216` @ `1858e23`
- `feat/deploy-manifest-order-20261217` @ `55637e9`
- `feat/deploy-version-handshake-20261217` @ `f0ed77c`
- `feat/infra-perf-gpt62sol-20261216` @ `670bbd9`
- `feat/lane-queue-live-20261217` @ `6bd50c2`
- `feat/second-deploy-gpt62sol-20261216` @ `88911d2`
- `feat/unicom-win-probe-20261217` @ `3793c11`
- `fix/acp-sync-limit-20261217` @ `94cdcfb`
- `fix/audit-true-verify-20261218` @ `d35e67a`
- `fix/backtest-check-gate-post-20261216` @ `b3b9a22`
- `fix/backtest-env-separation-v2-20261216` @ `3a79ee6`
- `fix/backtest-env-separation-v3-20261216` @ `62741b8`
- `fix/bridge-beta-promote-preflight-20261218` @ `292d7a5`
- `fix/bridge-beta-promote-preflight2-20261218` @ `69cdf68`
- `fix/bridge-beta-promote-rehearsal-20261218` @ `3f68e18`
- `fix/bridge-lane-queue-internal-20261216` @ `0cbf0ab`
- `fix/broker-entry-investigate-widen-v2-20261216` @ `f69df47`
- `fix/broker-ref-policy-sync-20261216` @ `e71d3b7`
- `fix/canary-merge-4c29f40-20261217` @ `4523e6a`
- `fix/canary-pool-20261218-1600` @ `75bb9f5`
- `fix/capability-binding-live-20261216` @ `eba7d64`
- `fix/capmint-placement-v2-20261217` @ `04af980`
- `fix/check-user-feedback-clean-20261215` @ `2bfbd2d`
- `fix/checkout-tmp-gate-v3-20261217` @ `c0e3fa6`
- `fix/cooldown-reprobe-deadlock-20261218` @ `d92ede1`
- `fix/cred-beta-push-retest-20261216` @ `ed46bc7`
- `fix/cred-beta-push-retest-probe-20261218` @ `a24d827`
- `fix/cred-beta-push-retest2-20261216` @ `1ef7172`
- `fix/cred-broker-secret-import-20261214` @ `a04f61b`
- `fix/cred-canary-v11-20261215` @ `25b5c86`
- `fix/cred-delete-stale-comments-20261218` @ `e8057cc`
- `fix/cred-delete-stale-comments-rebase-20261218` @ `4cacd03`
- `fix/cred-delete-stale-comments-rebase3-20261218` @ `f325944`
- `fix/cred-deploy-retest-20261217` @ `0cd7040`
- `fix/cred-derive-live-debug-20261215` @ `bb78d9a`
- `fix/cred-install-rewrite-20261218-rebased-beta` @ `63ce06c`
- `fix/cred-lease-exact-repo-v2-20261216` @ `e7b2bf1`
- `fix/cred-multirepo-v2-20261217` @ `8870130`
- `fix/cred-relay-rebase-beta-20261218` @ `e69675f`
- `fix/cred-resign-refresh-e2e-20261218` @ `4dd6028`
- `fix/dash-envelope-missing-pool-20261218` @ `7429fd4`
- `fix/dash-execqueue-readonly-20261217` @ `4da7f24`
- `fix/dash-firstbuild-backtest-20261216` @ `6e308e8`
- `fix/dash-overview-backtest-harness-20261216` @ `1c78c0e`
- `fix/dash-provider-envelope-pool-20261218` @ `aaa79b7`
- `fix/dash-session-count-20261216` @ `9b02b36`
- `fix/dash-session-count-recheck-20261218` @ `2de57dc`
- `fix/deploy-acpbin-sync-20261217` @ `2547eb6`
- `fix/disk-memory-governance-20261216` @ `04be934`
- `fix/dispatch-capability-repo-binding-20261218` @ `228772b`
- `fix/double-heartbeat-20261216` @ `227ee6a`
- `fix/double-heartbeat-v2-20261216` @ `f05e7d3`
- `fix/double-heartbeat-v4-20261216` @ `984a87c`
- `fix/double-heartbeat-v5-20261216` @ `99d3877`
- `fix/empty-workspace-regress-20261218` @ `c6152b9`
- `fix/emptyws-writecheck-20261218` @ `a0376d2`
- `fix/keeper-inbox-wake-integration-v2-20261216` @ `ddb06e3`
- `fix/lane-hibernate-wake-20261216` @ `ef92534`
- `fix/lane-hibernate-wake-v2-20261216` @ `c34df56`
- `fix/lane-hibernate-wake-v3-20261216` @ `6be4569`
- `fix/lane-hibernate-wake-v4-20261216` @ `9865c97`
- `fix/lane-notify-done-gate-20261216` @ `4c367ca`
- `fix/lane-notify-migration-verify-20261216` @ `20ebd06`
- `fix/lane-notify-migration-verify-v2-20261216` @ `149e8b4`
- `fix/lane-queue-depends-on-20261216` @ `8062c1b`
- `fix/laneq-auto-settle-20261219` @ `cf9fd87`
- `fix/laneq-dispatch-sink-20261219` @ `58bfdbf`
- `fix/laneq-inflight-ledger-20261219` @ `9aadab9`
- `fix/lanequeue-mvp-backtest-20261216` @ `34569fb`
- `fix/mcp-relay-conn-limit-20261217` @ `5756a4c`
- `fix/mcp-tunnel-failopen-20261215` @ `561f174`
- `fix/merge-bridge-batch-ce-20261219` @ `5d8a8f1`
- `fix/migrate-cred-coords-20261217` @ `f205041`
- `fix/migration-exhausted-cooldown-20261216` @ `cdb6e6a`
- `fix/path-selfcheck-g-20261218` @ `9db12e9`
- `fix/pi-acp-dist-sync-20261218` @ `6c18f47`
- `fix/pool-recovery-probe-20261215-1355` @ `d47babf`
- `fix/quarantine-pr-preflight-20261218` @ `e2739da`
- `fix/relay-backends-hotreload-20261216` @ `8b25d2f`
- `fix/relay-closefin-retest-20261218` @ `03e48da`
- `fix/relay-detach-backend-stream-20261219` @ `2886565`
- `fix/relay-entrypoint-perm-test-20261218` @ `1849a41`
- `fix/relay-entrypoint-perm-test-20261218-rebased-beta` @ `5287380`
- `fix/relay-lease-register-reject-verify-20261218` @ `2166914`
- `fix/relay-stream-drop-20261218b` @ `e3ddf66`
- `fix/retention-delete-to-main-20261219` @ `97ad6c8`
- `fix/session-backups-retention-20261217` @ `19eb31c`
- `fix/stale-investigate-comments-20261218` @ `37a57b8`
- `fix/transcript-archive-disk-20261219` @ `bf9845c`
- `fix/unicom-windows-lane-paths-20261219` @ `a4668cd`
- `fix/windows-exe-self-uninstall-20261216` @ `8acda9f`
- `fix/windows-exe-self-uninstall-v2-20261216` @ `d1979e0`
- `fix/windows-exe-vet-20261217` @ `2a28dec`
- `fix/zombie-close-verify-20261218` @ `289d7be`
- `fix/zombie-session-audit-20261218` @ `4d86ff5`
- `fix/zombie-session-close-20261218b` @ `d56395c`
- `investigate/bridge-beta-ready-9cb3104-20261215` @ `4f7abbb`
- `investigate/bridge-beta-ready-dba1e135-20261215` @ `969491b`
- `investigate/bridge-control-image-49b66bb-20261215` @ `402d1ff`
- `investigate/bridge-deploy-ready-2f7a154-20261215` @ `1794a73`
- `investigate/bridge-deploy-ready-49b66bb-20261215` @ `b90b46b`
- `investigate/bridge-image-ready-49b66bb-20261215` @ `a7d82ec`

## 4. 真跑测试（当前 beta 候选树 `148fb660`）

构建与版本：

```text
$ go build -o /tmp/bp2233-14beb753/smoke/bin/bridge ./cmd/bridge
BUILD_BRIDGE_RC=0
$ go build -o /tmp/bp2233-14beb753/smoke/bin/deploy-manifest ./cmd/deploy-manifest
BUILD_DEPLOY_MANIFEST_RC=0
$ env -i PATH="$PATH" HOME=/tmp/bp2233-14beb753/home TMPDIR=/tmp/bp2233-14beb753/t /tmp/bp2233-14beb753/smoke/bin/bridge --version
bridge dev
VERSION_RC=0
```

关键包真实 `go test`（隔离 `HOME`/`GOCACHE`/短 `TMPDIR`）：

```text
$ TMPDIR=/tmp/bp2233-14beb753/t GOCACHE=/tmp/bp2233-14beb753/gocache HOME=/tmp/bp2233-14beb753/home go test -count=1 ./cmd/bridge ./internal/dash ./internal/relay ./internal/lanequeue ./internal/deploymanifest ./internal/stateowner ./internal/dashcollect
ok  	github.com/stickland1101/bridge/cmd/bridge	47.584s
ok  	github.com/stickland1101/bridge/internal/dash	12.668s
ok  	github.com/stickland1101/bridge/internal/relay	3.055s
ok  	github.com/stickland1101/bridge/internal/lanequeue	14.702s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.133s
ok  	github.com/stickland1101/bridge/internal/stateowner	0.381s
ok  	github.com/stickland1101/bridge/internal/dashcollect	0.480s
GO_TEST_KEY_RC=0
```

环境说明：先前使用较长会话 `TMPDIR` 时仅 `internal/dashcollect` 的 `TestCollectOnceSocketMissingSourcesStayNoData` 因 Unix socket 路径超过上限报 `bind: invalid argument`；切到短会话专属 `TMPDIR=/tmp/bp2233-14beb753/t` 后同一包及全部关键包 rc=0，非产品缺陷。

## 5. 真启动冒烟（当前构建二进制）

### 5.1 `bridge dash`

真实启动命令（隔离 HOME/TMP，空 backends 配置，回环随机端口）：

```text
$ env -i PATH="$PATH" HOME=$S/dash/home TMPDIR=/tmp/bp2233-14beb753/t LANG=C.UTF-8 $S/../smoke/bin/bridge dash -listen 127.0.0.1:39679 -interval 1 -history 5 -config $S/backends.json -state $S/dash/state/history.jsonl
```

结果原文/脱敏摘要：

```text
bridge dash 已启动: http://127.0.0.1:39679/  采集 1s · 历史 5 点 · 认证关闭（仅回环）
HEALTHZ_CURL_RC=0 HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}
STATE_CURL_RC=0 STATE_HTTP_BYTES=200 24310
STATE_JSON_VALID=1 TOP_KEYS=backends,codeg_connections,data_sources,devices_on,events_err,exec_queue_on,exec_queue_status,failures,history_err,lane_queue,lane_queue_on,me,overview,queue,registry,relay,rev,sched,session_reconcile,session_transcripts,sessions,tasks_on,three_pool,ts,version
ROOT_CURL_RC=0 ROOT_HTTP_CT=200 text/html; charset=utf-8
DASH_PROCESS_WAIT_RC=0
```

### 5.2 `bridge serve` + 中继注册/健康检查

真实启动 `bridge relay` 与 `bridge serve`（合成令牌仅在子进程环境注入，未写入报告/日志；`-backend agent=127.0.0.1:<原始端口>` 指向该 serve）：

```text
$ env -i PATH="$PATH" HOME=$S/serve/relayhome TMPDIR=/tmp/bp2233-14beb753/t LANG=C.UTF-8 RELAY_TOKEN=<redacted-synthetic> $S/../smoke/bin/bridge relay -listen 127.0.0.1:43669 -backend agent=127.0.0.1:<auto-port>
2026/12/19 14:50:36 relay register listening on 127.0.0.1:43669
$ env -i PATH="$PATH" HOME=$S/serve/servehome TMPDIR=/tmp/bp2233-14beb753/t LANG=C.UTF-8 BRIDGE_TOKEN=<redacted-synthetic> $S/../smoke/bin/bridge serve -connect ws://127.0.0.1:43669/v1/tunnel/register -name agent -roots $S/serve/roots -child-home $S/serve/childhome -max-jobs 2 -max-sessions 2 -orphan-scan-interval 0
{"time":"2026-12-19T14:50:37.00487711Z","level":"INFO","msg":"reverse: connected name=agent relay=ws://127.0.0.1:43669/v1/tunnel/register mux=v2"}
2026/12/19 14:50:37 REGISTER OK name=agent remote=127.0.0.1:36588 mux=v2 close_fin=true
ALIVE_RELAY=yes ALIVE_SERVE=yes
RELAY_HEALTH_CURL_RC=0 RELAY_HEALTH_HTTP=200 BYTES=53
RELAY_HEALTH_JSON_VALID=1 KEYS=agents,enabled,ok,role
SERVE_STOP_WAIT_RC=0
RELAY_STOP_WAIT_RC=0
```

## 6. 定版建议（一轮定版）

1. **推荐整提 full promotion（GO）**：由有权限的集成/合并通道将 `main` fast-forward 到 `beta@148fb6603a058879442d4162106f5c9a1f79fbaf`（或等价合入）；本任务不直接推送 `main`/`beta`。理由：`main` 已是 `beta` 祖先且 `beta..main=0`；`main..beta` 的 19 提交全部为 report/docs 与 merge 提交；12 个改动文件全部在 `reports/`，代码/脚本/配置差异为 0，无冲突面。
2. **不需要 cherry-pick**：无独有代码提交可挑；19 个提交中 11 个报告/文档、8 个 merge，逐提交 cherry-pick 反而丢合并历史且无收益。
3. **不作废**：若作废 beta 的这 19 个报告批次，只会人为制造 main/beta 不一致；没有必要丢弃已完成的报告类提交。
4. **分支清理观察**：存在 17 个“已合入 beta 且未删除”的 PR 分支；本 lane 不删远端分支，仅作为后续清理输入，不阻塞整提。
5. **范围限制**：本报告只核验源码提升/定版拓扑与当前 beta 候选树构建测试冒烟，不宣称部署、manifest 或生产切换已通过。

## 7. 新问题 / 风险

- **新问题：无新增产品代码缺陷。**
- 口径纠正：已合未删 PR 支精确为 **17**（`origin/HEAD` 与 `main` 不计入 PR 支）；旧 `bridge-beta-promote-verify2-20261219.md` 绑定旧头 `fb5553d`/`ea5115e`，不能作为当前头 `148fb66`/`d8dbf4c` 的定版证据。
- 定版后若 `main`/`beta` 头再次前进，必须重新核对拓扑与增量。

## 8. 推送与结算

- 仅推送本任务分支 `fix/bridge-beta-promote-verify-2233-20261219`；报告提交位于 `origin/beta@148fb66` 之上。
- 推送后以 `git ls-remote` 自核本支 HEAD 与本地 HEAD 一致；**已结算待合**（settled pending merge），合并入 `main`/`beta` 后才算完成。

`BRIDGE-PROMOTE-VERIFY2233-DONE`
