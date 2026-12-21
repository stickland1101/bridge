# Merge Train Next11 — 结算报告

- Lane / branch: `fix/merge-train-next11-20261221`
- Final marker: `MERGE-TRAIN-NEXT11-DONE`
- Repo: `bridge` (`stickland1101/bridge.git`)
- 隔离目录: `/tmp/lane-train2103/`（clone `/tmp/lane-train2103/bridge`、lane worktree `/tmp/lane-train2103/wt-lane`、beta 合并 worktree `/tmp/lane-train2103/wt-beta`）
- 日期: 2026-12-21 UTC
- 状态: 已完成合并、整树门、模块冒烟、beta 一次 push、11 源支删除；未合 `main`、未部署、未触碰生产/`/work/bridge`。

## 0. Gate0（本次最终 lease 正面核落点）

- session migration 后最终 lease `hostname` = `a7a221e890c3`，≠ 控制面 `hcss-ecs-47d5`；12 位 hex 主机名不单独证明沙箱。
- `/work` 存在；`/work/bridge` 是 git 仓（`git -C /work/bridge rev-parse --is-inside-work-tree` → `true`，HEAD `53f7c50`）。
- `/work/bridge` remote 指向 broker（`code.stickland.top` 凭据路径）；全局 `insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:`；`credential.helper=!cred-git-helper`；凭据值未入日志/报告/提交。
- `df -h / /work /tmp`：overlay 108G，可用 106G（充足）。
- 隔离 clone 经 broker `--filter=blob:none --no-checkout`（`CLONE_RC=0`），非 shallow；未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 1. 输入、pin 与回滚点

- 7576 报告支 `fix/merge-rehearsal-b-20261221@8d18525b`（`MERGE-REHEARSAL-B-DONE`），独立抽核 7597 PASS (`fix/audit-sample-7576-7589-20261221@c46f843`)。
- 发车前重新 `ls-remote` pin：
  - `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`（`53f7c50`，回滚点，全程未动）
  - `origin/beta`（合前）= `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
  - 合前 `main`/`beta` tree 均为 `59992ecc6fac11aa1c937c969c9fcf86bb1ac57d`；`rev-list --left-right --count main...beta` = `1 0`。

## 2. 7576 清单逐支核验与红笔

逐支 `ls-remote` 均存在、头与 7576 清单一致、相对基线头≠基线且独有 commit > 0、marker/冒烟证据齐（nightly 报告缺文件但 commit message 含 marker，已按 7576 红笔记欠账）。最终合入 11 支：

| # | 分支 @头 | 独有 commit (vs beta/main) | marker 证据 | 冒烟/性质 |
|---|---|---:|---|---|
| 1 | `fix/owner-entrypoint-verify2-20261221` @`8c9cd79` | 3 / 2 | 报告 `OWNER-ENTRYPOINT-VERIFY2-DONE` | 替代 7540 合入；含 7540 提交并补 deploy/entrypoint/compose/systemd wiring；真实冷启动冒烟见 §4 |
| 2 | `fix/dash-db-read-shadow-20261221` @`dafbc12` | 1 / 1 | 报告 `DASH-DB-READ-SHADOW-DONE` | 真实二进制 + dash HTTP 端点 + 只读 SHA 验证见 §4 |
| 3 | `fix/retention-enable-dryrun-20261221` @`eaa6eb2` | 2 / 1 | 报告 `RETENTION-ENABLE-DRYRUN-DONE` | 真实 dry-run CLI + cron installer dry-run 见 §4 |
| 4 | `fix/unicom-canary-prep-20261221` @`53a740e` | 2 / 1 | 报告 `UNICOM-CANARY-PREP-DONE` | 验收脚本真跑 62/62 PASS 见 §4；真实 unicom-win 仍 UNKNOWN |
| 5 | `fix/nightly-postsubmit-20261221` @`5bc940d` | 3 / 2 | commit message `NIGHTLY-POSTSUBMIT-DONE`（无仓库报告） | shadow 脚本真跑见 §4（9/10 PASS，1 项被 /work 路径门拦） |
| 6 | `fix/bridge-canary-owner-acceptance-20261221` @`1e37eca` | 3 / 2 | 报告 `BRIDGE-CANARY-OWNER-ACCEPTANCE-DONE` | 纯验收脚本；bash -n rc=0；真跑被 /work 路径门拦 rc=3，生产证据 UNKNOWN |
| 7 | `fix/canary53-scope-version-20261221` @`e9a7793` | 2 / 1 | 报告 `CANARY53-SCOPE-VERSION-DONE` | 纯报告；无生产模块改动 |
| 8 | `fix/frozen11-head-audit-20261221` @`784ab46` | 1 / 1 | 报告 `FROZEN11-HEAD-AUDIT-DONE` | 纯报告；无生产模块改动 |
| 9 | `fix/canary-53f7c50-20261221` @`82bb56a` | 2 / 1 | 工件 `CANARY-53F7C50-DONE` | 只读探针工件；无生产模块改动 |
| 10 | `fix/merge-bridge-batch-fo-20261221` @`0a0c16a` | 1 / 1 | 报告 `MERGE-BRIDGE-FO-DONE` | 纯报告；无生产模块改动 |
| 11 | `fix/merge-bridge-batch-fn-20261221` @`0fc2b25` | 1 / 1 | 报告 `MERGE-BRIDGE-FN-DONE` | 纯报告；无生产模块改动 |

红笔剔除/处理：
- `7544` / `7554`：task/lane 映射 UNKNOWN，无分支可归属 → 排除点名。
- `7552` race-b：远端无 ref → 排除点名。
- `7540` `fix/reconciler-owner-wiring2-20261221@25067a6`：owner-entrypoint 复核支 `fix/owner-entrypoint-verify2-20261221@8c9cd79` 报告明确判其 **WIRING MISSING — not accepted on its own**（0 deploy/entrypoint/compose/systemd 改动）。不直接合 7540；以包含 7540 提交为祖先并补齐 wiring 的 verify2 替代并入，凑齐 11 支合入。本替换为范围披露项；`7540` 源 ref 保留为清理欠账。
- `nightly-postsubmit`：仓库内报告文件缺失（沿 7576 红笔），marker 仅在提交信息中；作为 shadow 脚本挂车，补报告入 PLAN 欠账。

## 3. 顺序合并与整树门（真跑原文 rc）

- 合并工作树：`/tmp/lane-train2103/wt-beta`，起点 `origin/beta@402346e`（tree `59992ecc`）。
- 顺序 `git merge --no-ff --no-edit origin/<branch>` 合并上述 11 支：**11/11 `MERGE_RC=0`，无冲突，无 abort/skip**。中间头：
  `895450b` (verify2) → `6d71284` (dash) → `44785fe` (retention) → `12b9ad1` (unicom) → `895cddc` (nightly) → `799a918` (canary-acceptance) → `8f5726a` (canary53-scope) → `509b5b2` (frozen11) → `4d91990` (canary-53f7c50) → `e6a6e07` (fo) → `7bb058b` (fn)。
- 合后 HEAD=`7bb058bfc0cedad05926c56ad8201cd08d8541c3`，tree=`0e6496efdf16b1894a6dafd05da45039dc082983`。
- 整树门真跑（2026-12-21T13:51–13:56Z，缓存 `/tmp/lane-train2103/gocache`，TMPDIR 隔离）：
  - 命令：`GOCACHE=/tmp/lane-train2103/gocache GOTMPDIR=/tmp/lane-train2103/gotmp GOMODCACHE=/tmp/go/pkg/mod go build ./...` → `BUILD_RC=0`
  - 命令：`... go vet ./...` → `VET_RC=0`
  - 命令：`MERGE_GATE_CACHE_DIR=/tmp/lane-train2103/gocache MERGE_GATE_TMPDIR=/tmp/lane-train2103/gotmp ./scripts/merge-gate.sh -C /tmp/lane-train2103/wt-beta` → 原文：`MERGE_GATE_BUILD_RC=0` / `MERGE_GATE_BUILD_CLASS=PASS` / `MERGE_GATE_VET_RC=0` / `MERGE_GATE_VET_CLASS=PASS` / `MERGE_GATE_RED_PACKETS:(none)` / `MERGE_GATE=PASS`，`GATE_RC=0`。

## 4. 模块冒烟（合并树真启动 / 关键路径 / 接口真调用）

1. reconciler-owner / entrypoint wiring（合并树 `wt-beta`）
   - 确切命令：`cd /tmp/lane-train2103/wt-beta && TMPDIR=/tmp/lane-train2103/tmp GOCACHE=/tmp/lane-train2103/gocache GOTMPDIR=/tmp/lane-train2103/gotmp GOMODCACHE=/tmp/go/pkg/mod bash scripts/reconciler-owner-coldstart-smoke.sh`
   - 原文 rc：`RECONCILER_SMOKE_RC=0`；真实 entrypoint 默认常驻启动、healthcheck `healthcheck_rc=0`、SIGTERM `entrypoint_terminated_rc=0`；五表真实行 `lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4`，`errors=0 mode=shadow`。
2. dash DB read shadow（真实二进制 + 真实 HTTP 端点）
   - 命令：`go build -o /tmp/lane-train2103/bin/bridge ./cmd/bridge` → `DASH_BINARY_BUILD_RC=0`；`bridge db -db .../real.db migrate` → `DASH_DB_MIGRATE_RC=0`；`bridge db -db .../real.db collect-dash -once ...` → `DASH_COLLECT_RC=0`。
   - 命令：启动 `bridge dash -listen 127.0.0.1:18765 -auth-file <0600 fixture> -bridge-db .../real.db ...` 并真实请求 `curl -u <fixture> 'http://127.0.0.1:18765/api/state?full=1'` → `DASH_ENDPOINT_RC=0 HTTP_CODE=200`；真实响应 `db_read_shadow`: `applied=False read_only=True status='UNKNOWN'`；`DASH_DB_SHA_UNCHANGED=true`（只读，未新建 `-wal/-shm`）。冷启动缺 legacy 采集输入故 status=UNKNOWN，不冒充 diff/PASS。
3. disk retention dry-run / installer（真实 CLI）
   - 命令：`python3 deploy/disk-retention.py --root /tmp/lane-train2103/retention-smoke2 --config deploy/disk-retention-policy.json --index ... --lock ... --state ... --disk-free-bytes 0` → `RETENTION_DRYRUN2_RC=0`，`items=2 skipped=2 roots_scanned=4 mode=dry-run`，`transcript_tree_unchanged=yes old_exists=yes`（真实扫描、零删除）。
   - 命令：`bash deploy/disk-retention-cron/install.sh --enable --dry-run --cron-dir /tmp/lane-train2103/retention-cron-dir2 --log ...` → `RETENTION_INSTALL_DRYRUN_RC=0 target_dir_exists=no`。
4. unicom canary prep（真实脚本/子进程 fixture）
   - 命令：`cd /tmp/lane-train2103/wt-beta && TMPDIR=/tmp/lane-train2103/tmp BRIDGE_SESSION_TMP=/tmp/lane-train2103/tmp bash scripts/acceptance-unicom-canary-prep-20261221.sh`
   - 原文 rc：`ACCEPTANCE SUMMARY pass=62 fail=0` / `ACCEPTANCE_RC=0` / `UNICOM_ACCEPT_RC=0`；真实 `update-exe.mjs`/`gate0.mjs`/`task.mjs`/`preflight-backends.mjs` 子进程与 loopback HTTP；真实 `unicom-win`、WinRM、生产 backends 仍 UNKNOWN。
5. nightly postsubmit shadow（真实脚本 10 subtests + dead-man）
   - 命令：`cd /tmp/lane-train2103/wt-beta && TMPDIR=/tmp/lane-train2103/tmp GOCACHE=/tmp/lane-train2103/gocache GOMODCACHE=/tmp/go/pkg/mod NIGHTLY_SUBTEST_TIMEOUT=90 bash scripts/shadow-nightly-postsubmit-20261221.sh --state-dir /tmp/lane-train2103/nightly-state2 --json`
   - 原文 rc：`NIGHTLY2_RC=1`；`subtests=10 overall_status=FAIL overall_rc=1 canary=PASS`；9 项 PASS（gate0/build/vet/unit-shadow/unit-lanequeue/checkdb/regress-e2e/unit-bridgedb/canary），仅 `shadow-evidence` rc=3 FAIL 原文 `BLOCKED: cwd is not under /work (/tmp/lane-train2103/wt-beta)`（其内部合成证据 `SHADOW_EVIDENCE_OK`，被 cutover acceptance 的 `/work` Gate0 拦；broker/任务要求隔离在 `/tmp`，不为此改写 `/work`）。不宣称 nightly PASS。
   - dead-man：`bash scripts/shadow-nightly-postsubmit-20261221.sh --state-dir ... --expected-run ... --deadman-check` → `NIGHTLY2_DEADMAN_CHECK_RC=0`（`DEADMAN PASS ... last_status=FAIL`）。
6. bridge canary owner acceptance 脚本
   - `bash -n scripts/acceptance-bridge-canary-owner-20261221.sh` → `CANARY_ACCEPT_BASH_N_RC=0`。
   - 真跑 `bash scripts/acceptance-bridge-canary-owner-20261221.sh --bridge-bin /tmp/lane-train2103/bin/bridge` → `CANARY_ACCEPT_RC=3`，原文 `BLOCKED: script checkout is not under /work: /tmp/lane-train2103/wt-beta`（脚本自身 Gate0 要求 `/work` checkout，隔离 `/tmp` 下零写停）；其源支报告 fixture PASS 14/14 与现网 rc=2 UNKNOWN 保持原证据，合后本 lease 生产五表证据仍 UNKNOWN。
7. 纯报告/工件支：`canary53-scope-version`、`frozen11-head-audit`、`canary-53f7c50`、`merge-bridge-batch-fo`、`merge-bridge-batch-fn` 无生产模块改动，不适用模块启动冒烟；合并 `MERGE_RC=0` 且整树 build/vet/gate PASS。

## 5. Beta push 与源支删除

- beta **仅 push 一次**：`git push origin HEAD:beta` → `BETA_PUSH_RC=0`，`402346e..7bb058b HEAD -> beta`；`ls-remote` 自核 `refs/heads/beta` = `7bb058bfc0cedad05926c56ad8201cd08d8541c3`。
- `main` 未动：`refs/heads/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`。
- 11 个已合源支删除尝试（`git push origin --delete refs/heads/<branch>`）：
  - 首轮 9 支 `RC=0` `[deleted]`：`owner-entrypoint-verify2`、`retention-enable-dryrun`、`unicom-canary-prep`、`nightly-postsubmit`、`bridge-canary-owner-acceptance`、`canary53-scope-version`、`frozen11-head-audit`、`merge-bridge-batch-fo`、`merge-bridge-batch-fn`。
  - 首轮 2 支遇到网关瞬时错误（非 403）：`dash-db-read-shadow` rc=128 HTTP 502；`canary-53f7c50` rc=1 HTTP 520；各重试一次均 `RC=0` `[deleted]`。
  - 复检 11 支远端 ref 均已不存在；**本次无 403 清单**。`7540` 未直接合并，其 ref 保留（清理欠账）。

## 6. 待部署清单（只列清单，本班不部署）

- 仓库：`stickland1101/bridge.git`
- 目标分支：`beta` 新头 `7bb058bfc0cedad05926c56ad8201cd08d8541c3`（tree `0e6496efdf16b1894a6dafd05da45039dc082983`）
- 回滚点：`53f7c50853d79db53b334b8c034315c16dfea26e`（`53f7c50`；合前 beta 为 `402346e`）
- 建议随部署核验的 11 支（均已合入、源支已删除）：
  1. `fix/owner-entrypoint-verify2-20261221` @`8c9cd79`（含 `fix/reconciler-owner-wiring2-20261221@25067a6`）
  2. `fix/dash-db-read-shadow-20261221` @`dafbc12`
  3. `fix/retention-enable-dryrun-20261221` @`eaa6eb2`
  4. `fix/unicom-canary-prep-20261221` @`53a740e`
  5. `fix/nightly-postsubmit-20261221` @`5bc940d`
  6. `fix/bridge-canary-owner-acceptance-20261221` @`1e37eca`
  7. `fix/canary53-scope-version-20261221` @`e9a7793`
  8. `fix/frozen11-head-audit-20261221` @`784ab46`
  9. `fix/canary-53f7c50-20261221` @`82bb56a`
  10. `fix/merge-bridge-batch-fo-20261221` @`0a0c16a`
  11. `fix/merge-bridge-batch-fn-20261221` @`0fc2b25`
- 部署前置/保持 UNKNOWN：生产 canary 五表接线、`unicom-win`/WinRM 真实执行、Docker compose 运行时（本执行器无 Docker daemon 冒烟）、nightly 完整 PASS 与 cron 安装（shadow 出口仅在 canary PASS 后）、bridge-canary-owner 生产形态重跑。不得把本次合入当部署或 canary PASS。

## 7. 新问题节

1. **session migration 清空 `/tmp/lane-train2103`**：新 lease 下旧隔离 clone/worktree/日志丢失；从已推 checkpoint `3da6245` 重新 clone 到 `/tmp/lane-train2103` 并重跑合并/整树门/冒烟；`/work` 保持磁盘现状未改，未伪造旧日志，结果以本最终报告新跑原文为准。
2. **隔离 `/tmp` 与 `/work` Gate0 路径门冲突**：`scripts/acceptance-bridge-canary-owner-20261221.sh` 要求 checkout 在 `/work` 下，故在隔离 `/tmp/lane-train2103/wt-beta` 真跑 `BLOCKED ... rc=3`；`laneq-shadow-cutover-acceptance.sh` 同样拦 `shadow-evidence`（nightly overall FAIL rc=1）。隔离要求在 `/tmp` 时这两项无法在本执行器达到 PASS，需在授权 `/work` checkout 重跑或由脚本支持显式隔离路径。
3. **新 lease 无 git 身份**：merge 首次失败 rc=128（`unable to auto-detect email address`），仅在隔离 clone 配置本地 `user.name/user.email` 后重跑，11/11 `MERGE_RC=0`；不是冲突、未强合。
4. **7544/7554 映射 UNKNOWN、7552 无 ref**：沿用 7576 红笔，未猜支。
5. **7540 条件项**：verify2 判其单独 WIRING MISSING；本班用 verify2 替代合入并在报告披露范围；`fix/reconciler-owner-wiring2-20261221` ref 仍未删，待清理确认。
6. **nightly-postsubmit 缺仓库内报告**：仅提交信息含 `NIGHTLY-POSTSUBMIT-DONE`，报告文件欠账。
7. **Docker 运行时/生产证据边界**：cold-start smoke 覆盖真实 entrypoint+binary+DB，但不证明 Docker daemon/compose 运行；生产 canary/五表、unicom-win 仍 UNKNOWN。

## 8. 全流程节（资源 / 不存在时怎么办 / 欠账入 PLAN）

- 触碰的资源：`/tmp/lane-train2103/`（broker clone、wt-lane/wt-beta、gocache/gotmp/tmp、日志、dash/retention/nightly 隔离 fixtures）；`/work/bridge` 仅只读 Gate0；远端仅本 lane 分支 checkpoint/final、`beta` 一次 push、11 个已合源支 ref 删除；未碰 `main`、未部署、未触碰生产 DB/配置/cron/凭据值。
- 资源/输入不存在时：隔离目录缺失则新建并从已推 checkpoint 恢复；git 身份缺失只在隔离 clone 配置本地身份；legacy 采集输入/backends 配置缺失时创建临时空 fixture 并如实显示 shadow UNKNOWN，不伪造 diff；生产 DB/inbox/spawn/delete 探针缺失时 canary 保持 UNKNOWN 不当 PASS；Docker 缺失则 compose 运行时保持 UNKNOWN；仓库无独立 PLAN 文件，欠账由本节承接。
- PLAN 欠账（待同步到 Muse/keeper PLAN）：
  - [ ] 部署 `beta@7bb058b`（授权后），按 §6 待部署清单执行并验证回滚点到 `53f7c50`；生产 canary/五表/`unicom-win`/Docker compose 运行时验证。
  - [ ] 在授权 `/work` checkout 重跑 `bridge-canary-owner-acceptance`（目标 rc=0 全 PASS）与 `laneq-shadow-cutover-acceptance`，闭合 nightly overall PASS；或让脚本显式支持隔离 checkout。
  - [ ] 补 `fix/nightly-postsubmit-20261221` 仓库内报告文件。
  - [ ] 建立权威 task/lane-id → branch/head 映射，闭合 `7544`/`7554`；处理 `7552` race-b ref。
  - [ ] 清理仍保留的 `fix/reconciler-owner-wiring2-20261221@25067a6` ref（其提交已随 verify2 合入）。
  - [ ] 治理 broker 删除瞬时 502/520 重试与清理流程（本次 11/11 最终删除成功，无 403）。

MERGE-TRAIN-NEXT11-DONE
