# Merge Train Next11 — 结算报告（checkpoint）

- Lane: `fix/merge-train-next11-20261221`
- Final marker: `MERGE-TRAIN-NEXT11-DONE`（仅最终结算提交写入）
- Repo: `bridge` (`stickland1101/bridge.git`)
- 隔离目录: `/tmp/lane-train2103/`（clone `/tmp/lane-train2103/bridge`、lane worktree `/tmp/lane-train2103/wt-lane2`、beta 合并 worktree `/tmp/lane-train2103/wt-beta`）
- 日期: 2026-12-21 UTC
- 状态: CHECKPOINT（合并与整树门进行中；未合 main、未部署、未触碰生产）

## 1. Gate0（正面核落点）

- `hostname` = `cae8a63a317d`，≠ 控制面 `hcss-ecs-47d5`；12 位 hex 主机名不单独证明沙箱。
- `/work` 存在；`/work/bridge` 是 git 仓（`rev-parse --is-inside-work-tree=true`）。
- `/work/bridge` remote 指向 broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 覆盖 `https://github.com/` 与 `git@github.com:`；凭据只经 `cred-git-helper`，值未入日志/报告/提交。
- `df -h /tmp /work`：overlay 108G，可用 103G（充足）。
- 隔离 clone 经 broker `--filter=blob:none --no-checkout`，非 shallow；未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 2. 输入与基线 pin

- 7576 报告支 `fix/merge-rehearsal-b-20261221@8d18525b`（`MERGE-REHEARSAL-B-DONE`，独立抽核 7597 PASS）。
- 7597 抽核 `fix/audit-sample-7576-7589-20261221@c46f843`：7576 PASS，11 支头匹配、组合树门 rc=0。
- 本次发车前重新 `ls-remote` pin：
  - `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`
  - `origin/beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
  - 回滚点（任务指定）= `53f7c50`；beta/main 树等价声明沿用 7576/7597，合前复核。

## 3. 7576 清单与逐支核验（进行中）

7576 §5.1 列 11 支，全部 ls-remote 存在且头与报告一致；各支相对 beta/main 独有 commit > 0、头 ≠ 基线；各支 marker/冒烟证据逐支核验结果将在最终结算表列全。

红笔：
- `7544` / `7554` 映射 UNKNOWN，排除。
- `7552` race-b 无远端 ref，排除。
- `7540` `fix/reconciler-owner-wiring2-20261221@25067a6` 附条件 owner-entrypoint 复核：独立验证支 `fix/owner-entrypoint-verify2-20261221@8c9cd79` 报告明确判 `25067a6` **WIRING MISSING — not accepted on its own**（0 deploy/entrypoint/compose/systemd 改动）；verify2 自身补 wiring 并 rc=0，但不在 7576 11 支清单，本班不擅自扩围强合，7540 本班剔除点名，verify2 留待下一班正式纳入并复核。

## 4. 合并 / 整树门 / 源支删除

CHECKPOINT：待执行隔离 beta worktree 顺序合入、只推 beta 一次、整树 build/vet/merge-gate 真跑、合后模块冒烟与源支删除尝试（403 清单如实记录）。

## 5. 全流程节（资源 / 缺失处理 / 欠账）

- 资源：隔离 clone/worktree 位于 `/tmp/lane-train2103/`；仅读 `/work/bridge` Gate0；远端仅本 lane 支（checkpoint）+ 后续 beta 一次；不碰 main/生产/部署。
- 缺失处理：隔离目录不存在则新建；checkout 首次 promisor blob 拉取 EOF 已重试成功；若 broker 仍不通按 Gate0 BLOCKED 零写停（本次未触发）。
- 欠账：7540 需下一班纳入 `owner-entrypoint-verify2`（含其 wiring 补丁）复核；其余见最终节。

（checkpoint：最终 marker 待合并/整树门/冒烟完成后写入。）
