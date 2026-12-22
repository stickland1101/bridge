# Merge Bridge Batch 0218-20261223 结算报告

- Lane：`fix/merge-bridge-batch-20261223-0218`
- Marker：`MERGE-BRIDGE-BATCH-0218-DONE`
- 仓库：`stickland1101/bridge`
- 原任务基线：`beta=65f01cae4bc65b455ecce0aa336663b3e07cf82f`、`main=3bd590391c915aeb1c5c6e8e619f94ed0a4bae83`
- 并发 beta 整合前远端头：`62c645ada8eaeb49128729558efbeed4ee112a4f`（并发 lane `cred-direct-merge-deploy-r2` 推进）
- 合后代码头（报告提交前，也是新 beta 头）：`402746d5cc964b6b0f5e4724faf5b15972d8bc5a`
- 状态：隔离树内合并、整树门/相关测试/真实冒烟完成；`beta` 已成功推送一次（非 force），本报告提交在任务分支并推送，不再次推 `beta`、不合 `main`。最终 head 以 `ls-remote` 自核并记录在 `lane_notify done`。

## Gate0 与隔离环境

会话期间发生网关迁移，最终宿主 `da625bbbfe5f` 上重新复核 Gate0 正面条件；12 位 hex 主机名不单独作为沙箱证明。测试与冒烟在迁移前宿主 `89d8a1af1ec2` 的最终代码树 `402746d5` 上实跑，远端 checkpoint 保留了同一提交；迁移后重新拉取该提交完成报告与自核。

| 检查 | 证据 | 结果 |
|---|---|---|
| 租约/主机 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，lane/trace/task=`014151a0`；最终宿主 `da625bbbfe5f`，非控制面 `hcss-ecs-47d5` | PASS |
| `/work` 与库 | `/work` 存在；`/work/bridge` 是有效 git 仓库；未写入共享 checkout，使用隔离目录 `/work/bridge-merge0218` | PASS |
| remote / insteadOf | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.*.insteadOf` 覆盖 GitHub/CNB；凭据走 capability broker/`cred-git-helper`，未入日志/报告 | PASS |
| 磁盘 | `df -BG /work`：108G total，106G available（>=20G） | PASS |
| 隔离/临时目录 | 独立 clone `/work/bridge-merge0218`；会话临时目录 `/tmp/bridge-merge0218`；未复用共享 checkout | PASS |
| 限制项 | 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对；promisor 读取均经 broker | PASS |

## 合前逐支核对与判定

`git ls-remote` 实测四支远端头均与任务给定 head 一致；以原任务基线 `65f01cae` 计算“相对 beta 唯一提交”（`git rev-list --count 65f01ca..<head>`）及 merge-base。

| PR/分支 | 远端 head（实测） | 相对原 beta 唯一提交 | merge-base | 冒烟节审计 | 合入/最终判定 |
|---|---|---:|---|---|---|
| 8060 `fix/collect-dash-cron-solidify-20261223` | `4bfc49e0b2055692cfd7b5101157d32353f13bf4` | 2 | `56b735614eb3` | 源报告 `reports/collect-dash-cron-solidify-20261223.md`（marker `COLLECT-DASH-CRON-SOLIDIFY-DONE`）含 Verification/smoke，自报 `acceptance_rc=0`、`ALL PASS` | **FAIL（冲突跳过，未合入、未强解）** |
| 8061 `fix/dash-bypool-reconcile-20261223` | `62d0a99dcab6c5f8fce1c45a9234bfd768382bbf` | 2 | `56b735614eb3` | 源报告 `reports/dash-bypool-reconcile-20261223.md`（marker `DASH-BYPOOL-RECONCILE-DONE`）含 §5 真实 dash CLI 冒烟，`VERIFY2_RC=0`/`VERIFY3_RC=0` | **PASS（无冲突合入 `3922a0a5`，最终树复跑通过）** |
| 8062 `fix/relay-detach-stream-20261223` | `b88a7fd70e1cec96d18d481b8ac584f5e3407cbf` | 2 | `56b735614eb3` | 源报告 `reports/relay-detach-stream-20261223.md`（marker `RELAY-DETACH-STREAM-DONE`）含默认 drain + 逃生开关真进程冒烟 rc=0 | **PASS（无冲突合入 `7e8c54fe`，最终树复跑通过）** |
| 8057 `fix/cred-mint-audit-fix-20261223` | `29ec0c6a54e6d2b8c9f7d3a388c00facd7ab6cb6` | 5 | `5460d01597a4` | 源报告 `reports/cred-mint-audit-fix-20261222.md`（marker `CRED-MINT-AUDIT-FIX-DONE`）含真实 `bridge cred git-helper` stub 冒烟 | **FAIL（冲突跳过，未合入、未强解）** |

- 四支合前均不是原 `beta@65f01ca` 的祖先（`merge-base --is-ancestor` rc=1），且唯一提交数均 `>0`。
- 8061/8062 合入后均已是最终头 `402746d5` 的祖先；8060/8057 未合入，保持远端原分支待作者 rebase。
- 约束三态：**PASS=2（8061/8062）；FAIL=2（8060/8057 冲突跳过）；UNKNOWN=0**。

## 冲突跳过清单（未强解）

- **8060**：对上 `65f01ca` 预检 `git merge-tree --write-tree` rc=1，冲突文件：
  - `deploy/docker/containers.spec.json`
  - `docs/lifecycle-registry.md`
  - 按规则跳过并 `merge --abort`，未手改冲突、未 force、未删除源支（`4bfc49e`）。
- **8057**：对上 `65f01ca` 预检 `git merge-tree --write-tree` rc=1，冲突文件：
  - `internal/credbroker/config.go`
  - `internal/credbroker/server.go`
  - `internal/credtools/githelper.go`
  - 按规则跳过并 `merge --abort`，未手改冲突、未 force、未删除源支（`29ec0c6`）。

## 合入结果与并发 beta 竞态

1. 8061 无冲突合入：merge commit `3922a0a5a050980741b7cf19b9f3d9832c205f86`（parents `65f01cae` + `62d0a99d`；2 文件 `internal/dash/session_reconcile_test.go`、`reports/dash-bypool-reconcile-20261223.md`）。
2. 8062 无冲突合入：merge commit `7e8c54fe1e6afc53bd30fce56cdda47f4cd5e16e`（parents `3922a0a5` + `b88a7fd7`；7 文件：`cmd/bridge/flags.go`、`cmd/bridge/relay.go`、`cmd/bridge/relay_detach_flag_test.go`、`internal/relay/relay.go`、`internal/relay/relay_detach_drain_escape_test.go`、`reports/relay-detach-stream-20261223.md`、`scripts/relay-detach-drain-escape-smoke.sh`）。
3. **并发 beta 推进处理**：准备推 `beta` 时发现远端 `beta` 已被并发 lane 从 `65f01ca` 推进到 `62c645ad`（cred direct merge/deploy R2 结算）。先前一次普通 push 被 `non-fast-forward` 拒绝（零写入、未 force）。随后 fetch 并将 `origin/beta@62c645ad` 无冲突合入任务分支，得到整合提交 `402746d5cc964b6b0f5e4724faf5b15972d8bc5a`（parents `7e8c54fe` + `62c645ad`；不带入 8060/8057）。
4. 最终对 `beta` 成功普通 push 一次：`62c645ad..402746d5  HEAD -> beta`（rc=0）；推后自核 `git ls-remote origin refs/heads/beta` = `402746d5cc964b6b0f5e4724faf5b15972d8bc5a`。此后不再推 `beta`。
5. 未合入、未推送 `main`；期间观测远端 `main` 由外部从 `3bd5903` 推进（现为 `493e7246`），本 lane 未触碰 `main`。

## 整树门与相关测试（最终树 `402746d5` 实跑）

环境：`go1.27.5`，`TMPDIR=/tmp/bridge-merge0218`，模块缓存随新宿主重新下载；命令均在隔离 clone 根目录执行。

| 命令 | 结果（脱敏） |
|---|---|
| `go build ./...` | `FINAL_BUILD_RC=0`，耗时约 420s（仅依赖下载日志，无错误） |
| `go vet ./...` | `FINAL_VET_RC=0`，耗时约 171s |
| `go test ./internal/dash -count=1 -timeout 600s` | `FINAL_DASH_TEST_RC=0`；`ok github.com/stickland1101/bridge/internal/dash 40.448s` |
| `go test ./internal/relay -count=1 -timeout 600s` | `FINAL_RELAY_TEST_RC=0`；`ok github.com/stickland1101/bridge/internal/relay 2.940s` |
| `go test ./cmd/bridge -count=1 -timeout 900s` | `FINAL_CMDBRIDGE_TEST_RC=0`；`ok github.com/stickland1101/bridge/cmd/bridge 120.276s` |

## 冒烟（真实进程/真实调用；模块、确切命令、脱敏结果与 rc）

### 1. 8062 relay detach drain 逃生开关（真实二进制 + 真实隧道/HTTP）

- 模块：`internal/relay` 逃生分支 + `cmd/bridge` `BRIDGE_RELAY_DETACH_DRAIN=0 bridge relay`；真实启动 `bridge relay`/`bridge serve`，在途流存在时删除后端，核对立即关闭、`class=tunnel-closed`、健康后端不受影响。
- 确切命令：
  ```bash
  cd /work/bridge-merge0218 && TMPDIR=/tmp/bridge-merge0218 RELAY_SMOKE_TMPDIR=/tmp/bridge-merge0218 \
    bash scripts/relay-detach-drain-escape-smoke.sh
  ```
- 结果原文（脱敏），`FINAL_SMOKE_RELAY_ESCAPE_RC=0`：
  ```text
  REAL_HEALTH_OK
  INFLIGHT_STREAM_CUT bytes=127 no_part2=1
  2026/12/22 19:35:18 BACKEND-REMOVED name=agent remote=<redacted> old_streams=1 action=close escape=true
  2026/12/22 19:35:18 RELAY-STREAM-DROP backend=agent remote=<redacted> class=tunnel-closed err=tunnel: closed
  REAL_RELAY_ESCAPE_CLOSE_OK action=close escape=true class=tunnel-closed backend_port_closed health_unaffected
  ```

### 2. 8062 relay 默认 drain（真实二进制 + 真实隧道/HTTP）

- 模块：`internal/relay` 默认 drain 路径 + 真二进制 `bridge relay`/`bridge serve`；在途流完整收尾、无 `RELAY-STREAM-DROP`、旧隧道流归零后 retire、另一后端健康。
- 确切命令（隔离副本仅重定向 ROOT/TMP 并追加脱敏关键日志打印，不改变断言）：
  ```bash
  cd /work/bridge-merge0218 && TMPDIR=/tmp/bridge-merge0218 \
    sed -e 's|^ROOT=.*|ROOT=/work/bridge-merge0218|' \
        -e 's|^TMP=$(mktemp -d /tmp/lane-keeper0048-root2-smoke\.XXXXXX)|TMP=$(mktemp -d /tmp/bridge-merge0218/smoke.XXXXXX)|' \
        scripts/relay-stream-drop-root2-smoke.sh > /tmp/bridge-merge0218/relay-drain-smoke.sh
  cat >> /tmp/bridge-merge0218/relay-drain-smoke.sh <<'EOF'
  echo "BACKEND_REMOVED_LINES:"
  grep 'BACKEND-REMOVED' "$TMP/relay.log" || true
  echo "REGISTER_RETIRE_LINES:"
  grep 'REGISTER-RETIRE' "$TMP/relay.log" || true
  echo "STREAM_DROP_COUNT=$(grep -c 'RELAY-STREAM-DROP' "$TMP/relay.log" || true)"
  EOF
  bash /tmp/bridge-merge0218/relay-drain-smoke.sh
  ```
- 结果原文（脱敏），`FINAL_SMOKE_RELAY_DRAIN_RC=0`：
  ```text
  REAL_HEALTH_OK name=health proto=2
  INFLIGHT_STREAM_COMPLETED bytes=137
  REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
  BACKEND_REMOVED_LINES:
  2026/12/22 19:35:49 BACKEND-REMOVED name=agent remote=<redacted> old_streams=1 action=drain
  REGISTER_RETIRE_LINES:
  2026/12/22 19:35:49 REGISTER-RETIRE name=agent old_remote=<redacted> streams=0（旧隧道已排空，关闭）
  STREAM_DROP_COUNT=0
  ```

### 3. 8061 dash bypool verify2（真实 `bridge dash` + 真 HTTP `/api/state?full=1`）

- 模块：`cmd/bridge` 真二进制 `db import-relay`/`db collect-dash`、`bridge dash`；`internal/dash`/`internal/bridgedb` 真实 SQLite 与 API；临时 HOME/DB，无生产路径/凭据。
- 确切命令：
  ```bash
  cd /work/bridge-merge0218 && TMPDIR=/tmp/bridge-merge0218 \
    bash scripts/acceptance-dash-bypool-verify2-20261221.sh
  ```
- 结果关键行（脱敏），`FINAL_SMOKE_DASH_VERIFY2_RC=0`：
  ```text
  build_rc=0
  collect_ok=true sessions_rows=8 events_rows=12
  pool_watermark={"colab": [3, 1], "kaggle": [1, 1], "modelscope": [0, 0], "resident": [2, 1]}
  overview_three_pool_relay={"colab": 3, "kaggle": 1, "local": 2}
  reconcile_relay={"age_s": 3, "by_pool": {"colab": 3, "local": 1}, "count": 6, "status": "ok"}
  PASS: three-pool relay numbers sum to relay count; session_registry matches transcripts
  PASS: missing relay is no_data and every unobserved pool omits relay_agents
  PASS: missing session/transcript source is no_data with count/by_pool omitted
  ALL PASS (three-pool relay/transcript parity + missing!=0)
  ```

### 4. 8061 dash bypool verify3（真实 `collect-dash` + 真 HTTP `/api/state?full=1`）

- 模块：同上；验证 `session_registry` 与 `acp-transcripts` 按池一致，以及缺失转录源为 `no_data` 且省略 `live_by_pool`（不伪造 0）。
- 确切命令：
  ```bash
  cd /work/bridge-merge0218 && TMPDIR=/tmp/bridge-merge0218 \
    bash scripts/acceptance-dash-bypool-verify3-20261221.sh
  ```
- 结果关键行（脱敏），`FINAL_SMOKE_DASH_VERIFY3_RC=0`：
  ```text
  build_rc=0
  collect_ok=true sessions_rows=8 events_rows=12
  PASS: session_registry matches transcripts per pool (4 = 4; colab 2, kaggle 1, local 1)
  PASS: missing transcript dir is no_data with live_by_pool omitted
  ALL PASS (by_pool parity + missing!=0)
  ```

- 8060/8057 未合入，未在合并树重跑其冒烟；仅完成合前源报告冒烟节审计（见上表）。

## 源支删除尝试（合入后逐支一次，不重试）

`beta` 成功推送并自核后执行；未扩权、未 force、未重试。

| 源支 | 命令 | 结果 | 删后远端复核 |
|---|---|---|---|
| `fix/dash-bypool-reconcile-20261223`（8061，已合入） | `git push origin --delete fix/dash-bypool-reconcile-20261223` | `DELETE_RC=0`；`- [deleted] fix/dash-bypool-reconcile-20261223` | `ls-remote` 无该 ref |
| `fix/relay-detach-stream-20261223`（8062，已合入） | `git push origin --delete fix/relay-detach-stream-20261223` | `DELETE_RC=0`；`- [deleted] fix/relay-detach-stream-20261223` | `ls-remote` 无该 ref |
| `fix/collect-dash-cron-solidify-20261223`（8060，冲突跳过） | 未尝试删除（未合入，保留给源支 rebase） | — | 仍为 `4bfc49e0b2055692cfd7b5101157d32353f13bf4` |
| `fix/cred-mint-audit-fix-20261223`（8057，冲突跳过） | 未尝试删除（未合入，保留给源支 rebase） | — | 仍为 `29ec0c6a54e6d2b8c9f7d3a388c00facd7ab6cb6` |

- 403 清单：无（两支已合入源支删除均返回 rc=0 成功）。

## 登记面清单

| 面 | 8061 dash-bypool | 8062 relay-detach | 跳过支摘要（未入 beta） |
|---|---|---|---|
| registry / lifecycle | 无 | 无（未新增/修改服务注册表或持久化登记项） | 8060 源支曾修改 `docs/lifecycle-registry.md`（跳过后不生效）；8057 未改 lifecycle registry |
| env / config | 无 | 新增 `BRIDGE_RELAY_DETACH_DRAIN`（默认 `true`；`0`/`false` 为逃生立即关）；对应 CLI `-relay-detach-drain`；`relay.Config.DetachDrain`（显式配置优先） | 8060 源支涉及 `BRIDGE_DASH_COLLECT_*`/`BRIDGE_COLLECT_DASH_CRON_DISABLED` 部署/文档（未入）；8057 无新 env |
| schema / DB / 双写 | 无；仅新增 `internal/dash/session_reconcile_test.go` 与报告 | 无；未改 DB/JSON/API schema、状态文件或双写路径 | 8057 源支涉及 credbroker config/server/githelper 与 directmint 审计修复（冲突跳过，未入）；8003 并发的 `62c645ad` 仅作为新基线整合，非本批四支载荷 |
| CLI / 脚本 / 文档 | 无新 CLI；复用既有 verify2/verify3 脚本；新增 1 测试 + 1 报告 | 新增/接入 `-relay-detach-drain` 字符串标志；新增两份 Go 测试、`scripts/relay-detach-drain-escape-smoke.sh` 与报告 | 8060 冲突文件含 docker/container spec 与 lifecycle registry（未入） |
| 冲突面 | 无冲突 | 无冲突 | 8060：`deploy/docker/containers.spec.json`、`docs/lifecycle-registry.md`；8057：`internal/credbroker/config.go`、`internal/credbroker/server.go`、`internal/credtools/githelper.go` |

## 新问题

无。

## 待办/交接

- 8060 `fix/collect-dash-cron-solidify-20261223@4bfc49e`：需 rebase 最新 beta 后重提（冲突面见上）。
- 8057 `fix/cred-mint-audit-fix-20261223@29ec0c6`：需 rebase 最新 beta 后重提（冲突面见上；其审计修复未包含在本批 beta 中）。
- 生产部署/重启未执行；本批仅完成 beta 合并与验证。

`MERGE-BRIDGE-BATCH-0218-DONE`
