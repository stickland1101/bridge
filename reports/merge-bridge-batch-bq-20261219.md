# MERGE-BRIDGE-BATCH-BQ-DONE

- lane: `fix/merge-bridge-batch-bq-20261219`
- repo: bridge
- marker: `MERGE-BRIDGE-BATCH-BQ-DONE`
- date: 2026-12-19
- 性质：把两支报告/修复支合入 `beta`，`beta` 只推一次；**未直推 `main`、未部署、未整提 `main`**。

## Gate0

| 检查 | 结果 |
|---|---|
| hostname | `30fde9a6bf81`（合并会话）/ `328d41eaae2a`（迁移后会话）：12-hex 仅环境标识，**不单独作为沙箱证明** |
| `/work` 与目标仓 | PASS：`/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --show-toplevel` → `/work/bridge`） |
| insteadOf | PASS：全局 `url.*.insteadOf` 把 `https://github.com/`、`git@github.com:` 重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`（cnb 同形） |
| 磁盘 | `df -h /work` → overlay 108G，Avail 102G（合并会话）/106G（迁移后），≥ 20G |
| 隔离与克隆 | `/work/bridge-merge-bq-20261219-a7f3`（合并会话）→ 迁移后重建 `/work/bridge-merge-bq-20261219-b7c1`；均经 broker 显式 URL clone，**未匿名克隆私仓**；会话目录 `/tmp/lane-merge-bridge-bq/` |

## 1. 合并前逐支核验（对 beta `b370037`）

`git ls-remote origin` 原文：`b370037… beta`、`dc558b6… fix/branch-cleanup-batch8-20261219`、`9f122b4… fix/bridge-beta-promote-verify2-20261219`。

| 支 | ls-remote 头 | merge-base(beta,支) | beta独有/支独有 | 冒烟节 | 冲突预判 `merge-tree --write-tree` |
|---|---|---|---|---|---|
| `fix/branch-cleanup-batch8-20261219` | `dc558b6c1cdd9bd1a4682f345945916f84552645` | `348f7e5` | 27 / 7 | 报告称纯分支清理“无 module smoke”；实际携带 integrate3/PR#41 代码，故合后另跑真冒烟 | **rc=0**，树 `2d6b4f3fc26649b65ef0523e6e587a6a01593677` |
| `fix/bridge-beta-promote-verify2-20261219` | `9f122b413ab2021b0a2820c0457db57d1dec9a2a` | `fb5553d` | 7 / 1（仅报告） | 已有真跑冒烟：build/test rc=0、healthz 200；定版 **整提 GO / 部署 HOLD** | **rc=0**，树 `5de74f1f5f92ba4c8fe15bd903c273dd22dd8db2` |

- 祖先方向：`beta` 不是两支祖先（rc=1）；`main@ea5115e` 是 batch8 祖先（rc=0），故 batch8 会把 main 的 PR#41 链路带入 beta（任务指定合入）。
- 两支均无冲突，**无跳过支**。

## 2. 合并与推送（只推 beta 一次）

推送前重新 fetch 复核 beta 头仍为 `b370037`（merge-BP 6504 未推进），无需 rebase：

```text
$ git merge --no-ff -m "merge(beta): batch BQ fix/branch-cleanup-batch8-20261219 (6519) (MERGE-BRIDGE-BATCH-BQ)" origin/fix/branch-cleanup-batch8-20261219
Merge made by the 'ort' strategy.  → 750ee41
$ git merge --no-ff -m "merge(beta): batch BQ fix/bridge-beta-promote-verify2-20261219 (6510) (MERGE-BRIDGE-BATCH-BQ)" origin/fix/bridge-beta-promote-verify2-20261219
Merge made by the 'ort' strategy.  → aea6bbf
$ git push origin beta:beta
   b370037..aea6bbf  beta -> beta
PUSH_BETA_RC=0
```

合并头：`aea6bbfaeecba436593a4c13fc362d2204969925`。未 push main、未部署。

## 3. 合后冒烟（真跑于合并头 `aea6bbf`）

环境：隔离 checkout、`TMPDIR/GOCACHE/GOPATH` 指向会话目录、隔离 `HOME`、假 auth；未触生产状态/凭据。

```text
$ go build ./...
GO_BUILD_ALL_RC=0

$ go test ./internal/sched ./cmd/acp-remote ./internal/deploymanifest ./internal/dashcollect ./internal/stateowner ./internal/lanequeue -count=1
ok  github.com/stickland1101/bridge/internal/sched        2.754s
ok  github.com/stickland1101/bridge/cmd/acp-remote        88.491s
ok  github.com/stickland1101/bridge/internal/deploymanifest 0.126s
ok  github.com/stickland1101/bridge/internal/dashcollect   0.388s
ok  github.com/stickland1101/bridge/internal/stateowner    0.296s
ok  github.com/stickland1101/bridge/internal/lanequeue     9.423s
GO_TEST_RC=0
```

`bridge dash` 隔离启动（loopback 随机端口，合成空 `backends.json`，Basic admin）：

```text
HEALTHZ_GET_RC=0 HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}
DASH_PROCESS_WAIT_RC=0
```

冒烟判定：**PASS**（build + 关键包 unit/集成测试 + 真实 dash `/healthz` 200，非仅 unit）。

## 4. 源支删除与复核

```text
$ git push origin --delete fix/branch-cleanup-batch8-20261219 fix/bridge-beta-promote-verify2-20261219
 - [deleted]         fix/branch-cleanup-batch8-20261219
 - [deleted]         fix/bridge-beta-promote-verify2-20261219
DELETE_RC=0
$ git ls-remote origin refs/heads/beta refs/heads/fix/branch-cleanup-batch8-20261219 refs/heads/fix/bridge-beta-promote-verify2-20261219
aea6bbfaeecba436593a4c13fc362d2204969925	refs/heads/beta
LS_REMOTE_RC=0
```

两源支已不存在；无 403，未重试。

## 5. 新问题 / 风险

1. **会话迁移**：合并会话因网关错误中断，旧 `/tmp/lane-merge-bridge-bq/` 与 `/work/bridge-merge-bq-20261219-a7f3` 在迁移后磁盘上已不存在（可能在旧主机同名路径）。本报告不假设其保留：远端 `beta@aea6bbf` 与源支删除已由 ls-remote 正面复核；报告支按磁盘现状在新隔离 clone（唯一后缀 `b7c1`）从 `beta@aea6bbf` 重建，未重做已推送的合并。
2. **beta 带入 main 链路**：batch8 基于 `main@ea5115e`，合入后 beta 含 main 的 PR#41 checkout 修复。main/beta 为 criss-cross 双 merge-base（`348f7e5`/`3ba9143`），后续 diff/计数须用 `--all`，不能用单基或单侧祖先判断。
3. **在飞头部**：merge-BP 6504 可能推进 beta；本次推送前复核仍为 `b370037`，无 push 拒绝、无 rebase。
4. **部署仍 HOLD**：verify2 定版为整提 GO / 部署 HOLD；五件套（image/acp_remote/lease_bin/local_bin/colab_harness）、config.keys/known_good/rollback 未闭合，precheck/preflight 为 rc=2 UNKNOWN，不得当 PASS；laneq shadow 维持 NO-GO 未切流。本次未部署、未改 manifest。
5. batch8 报告自述“纯分支清理无 module smoke”，但其分支实际携带代码提交；本次以合并头真跑冒烟覆盖，不以报告自述代替。

## 6. 报告支自核

- 本报告提交位于 `beta@aea6bbf` 之上，仅推 `fix/merge-bridge-batch-bq-20261219`；不再次推 `beta`、不推 `main`。
- 推送后 `git ls-remote` 核验本支头与本地 HEAD 一致。

`MERGE-BRIDGE-BATCH-BQ-DONE`
