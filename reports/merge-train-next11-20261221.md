# Merge Train Next11 — 结算报告（checkpoint2）

- Lane: `fix/merge-train-next11-20261221`
- Final marker: `MERGE-TRAIN-NEXT11-DONE`（仅最终结算提交写入）
- Repo: `bridge` (`stickland1101/bridge.git`)
- 隔离目录: `/tmp/lane-train2103/`（clone `/tmp/lane-train2103/bridge`、lane worktree `/tmp/lane-train2103/wt-lane`、beta 合并 worktree `/tmp/lane-train2103/wt-beta`）
- 日期: 2026-12-21 UTC
- 状态: CHECKPOINT2（已完成顺序合并+整树门；模块冒烟待跑；尚未 push beta、未删源支、未部署、未碰 main）

## 1. Gate0（新 lease 正面核落点）

- session migration 后新 lease `hostname` = `a7a221e890c3`，≠ 控制面 `hcss-ecs-47d5`；12 位 hex 主机名不单独证明沙箱。
- `/work` 存在；`/work/bridge` 是 git 仓（`rev-parse --is-inside-work-tree=true`，HEAD `53f7c50`）。
- `/work/bridge` remote 指向 broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:`；凭据只经 `cred-git-helper`，值未入日志/报告/提交。
- `df -h / /work /tmp`：overlay 108G，可用 106G（充足）。
- 隔离 clone 经 broker `--filter=blob:none --no-checkout`（rc=0），非 shallow；未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 2. 输入与基线 pin（重新 ls-remote 复核）

- 7576 报告支 `fix/merge-rehearsal-b-20261221@8d18525b`（`MERGE-REHEARSAL-B-DONE`，独立抽核 7597 PASS）。
- 7597 抽核 `fix/audit-sample-7576-7589-20261221@c46f843`：7576 PASS。
- 本次发车 pin：
  - `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`
  - `origin/beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
  - `main`/`beta` 合前树等价：双方 tree=`59992ecc6fac11aa1c937c969c9fcf86bb1ac57d`；`rev-list --left-right --count main...beta` = `1 0`。
  - 回滚点（任务指定）= `53f7c50`。

## 3. 7576 清单与红笔

7576 §5.1 列 11 支（含 7540 条件项）。红笔：
- `7544` / `7554` 映射 UNKNOWN，排除点名。
- `7552` race-b 无远端 ref，排除点名。
- `7540` `fix/reconciler-owner-wiring2-20261221@25067a6`：独立验证支 `fix/owner-entrypoint-verify2-20261221@8c9cd79` 报告明确判 `25067a6` **WIRING MISSING — not accepted on its own**（0 deploy/entrypoint/compose/systemd 改动）。因此不直接合 7540；改以包含 7540 提交为祖先并补齐 deploy wiring 的 verify2 支替代并入，凑齐 11 支合入（范围替换已在本报告披露）。
- `nightly-postsubmit` 缺仓库内报告文件（沿 7576 红笔记录，作为 shadow 脚本挂车，欠账入 PLAN）。

## 4. 合并 / 整树门（已执行，beta 尚未 push）

- 隔离 beta worktree 基于 `origin/beta@402346e`（tree `59992ecc`）。
- 顺序合并 11 支，全部 `MERGE_RC=0`，无冲突、无 `MERGE_FAILED_SKIP`：
  1. `fix/owner-entrypoint-verify2-20261221@8c9cd79`（含 7540 提交，补 wiring）→ `895450b`
  2. `fix/dash-db-read-shadow-20261221@dafbc12` → `6d71284`
  3. `fix/retention-enable-dryrun-20261221@eaa6eb2` → `44785fe`
  4. `fix/unicom-canary-prep-20261221@53a740e` → `12b9ad1`
  5. `fix/nightly-postsubmit-20261221@5bc940d` → `895cddc`
  6. `fix/bridge-canary-owner-acceptance-20261221@1e37eca` → `799a918`
  7. `fix/canary53-scope-version-20261221@e9a7793` → `8f5726a`
  8. `fix/frozen11-head-audit-20261221@784ab46` → `509b5b2`
  9. `fix/canary-53f7c50-20261221@82bb56a` → `4d91990`
  10. `fix/merge-bridge-batch-fo-20261221@0a0c16a` → `e6a6e07`
  11. `fix/merge-bridge-batch-fn-20261221@0fc2b25` → `7bb058b`
- 合后树 HEAD=`7bb058bfc0cedad05926c56ad8201cd08d8541c3`，tree=`0e6496efdf16b1894a6dafd05da45039dc082983`。
- 整树真跑（2026-12-21T13:51–13:56Z）：
  - `go build ./...`：`BUILD_RC=0`
  - `go vet ./...`：`VET_RC=0`
  - `MERGE_GATE_CACHE_DIR=/tmp/lane-train2103/gocache MERGE_GATE_TMPDIR=/tmp/lane-train2103/gotmp ./scripts/merge-gate.sh -C /tmp/lane-train2103/wt-beta`：`GATE_RC=0`、`MERGE_GATE=PASS`、`MERGE_GATE_BUILD_RC=0`、`MERGE_GATE_VET_RC=0`、`MERGE_GATE_RED_PACKETS=(none)`。

## 5. 模块冒烟 / beta push / 源支删除（待完成）

CHECKPOINT2：模块冒烟、beta 一次 push、源支删除尝试、最终自核待执行。

## 6. 全流程节（资源 / 缺失处理 / 欠账）

- 资源：隔离 clone/worktree 位于 `/tmp/lane-train2103/`；仅读 `/work/bridge` Gate0；远端仅本 lane 支（checkpoint）+ 后续 beta 一次；不碰 main/生产/部署。
- migration 恢复：原 lease `cae8a63a317d` 的 `/tmp/lane-train2103` 在新 lease 丢失；未重写历史，从已推 checkpoint `3da6245` 重新 clone 到新隔离目录并重跑合并/整树门。已写入磁盘的 `/work` 保持现况未改。
- 缺失处理：隔离目录不存在则新建；若 broker 不通按 Gate0 BLOCKED 零写停（本次未触发）。
- 欠账：7540 由 verify2 替代已补 wiring 但生产 canary/五表接线仍 UNKNOWN；nightly 报告缺文件；Docker compose 运行时无 Docker CLI UNKNOWN；其余见最终节。

（checkpoint2：最终 marker 待冒烟/beta push/源支删除尝试完成后写入。）
