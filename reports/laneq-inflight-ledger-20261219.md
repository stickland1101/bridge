# laneq inflight 生命周期 + dispatch ledger owner/幂等（20261219）

分支：`fix/laneq-inflight-ledger-20261219`（基 `origin/main=9e5fba8`，开工 `ls-remote` 复核见下）
任务 marker：`LANEQ-INFLIGHT-LEDGER-DONE`
上游核查：6240 报告 `fix/lane-queue-verify-20261219@d314e62` 的 §5.2/§7.1/§7.2（只读单文件）
本路范围：inflight 预留生命周期 + dispatch ledger owner/幂等 + fail-closed 预检前置（低）。
不做：接收端（路 1）、自动结算检测（路 3）、deploy。

## 0. 基线与环境

- `git ls-remote origin main beta`：`main=9e5fba8638b73503afca37e5c48ae944168c5c5c`，`beta=35d965a9c3f073bddbf36d887fa252b395a3c645`；从 `main` 切分支，未基 beta、未 merge beta。
- 隔离 clone：`/tmp/lane-laneqinfl/repo`；`GOCACHE=/tmp/lane-laneqinfl/gocache`；`go1.27.5 linux/amd64`。
- 未连接任何生产 codeg / 生产端点；未部署。

## 1. 代码定位（rg，不是整读）

（待填）

## 2. 验收先行：改前失败原文

（待填，已复现）

## 3. Inflight 释放契约

（待填）

## 4. Ledger owner/幂等语义

（待填）

## 5. 路 3 接缝与冲突面

（待填）

## 6. 测试

### 6.1 FAIL_TO_PASS

（待填）

### 6.2 PASS_TO_PASS

（待填）

## 7. 冒烟（真跑 bridge 二进制）

（待填）

## 8. 新问题

（待填）
