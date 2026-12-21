# 审计计划 fix/audit-sample-7621-7632-20261221

- 任务：`AUDIT-SAMPLE-7621-7632-DONE`，独立只读抽核 5 条新结算路径。
- 审计仓：`bridge`（纯报告支，只推本审计支，不合 `beta`/`main`，不部署；背压/金丝雀保持 UNKNOWN）。
- 被审路径（跨仓，经 capability broker 按仓读取，不记录/复制凭据值）：
  1. 7621 `okx` `fix/okx-complete135b-20261221` @ `a0d810bc`（声明独有 3）
  2. 7622 `newapi` `fix/newapi-gap89b-20261221`（任务声明头部 `1939846`，实测待核）
  3. 7630 `newapi` `fix/newapi-gap91-20261221` @ `796b536`
  4. 7632 `okx` `fix/okx-crawl34-20261221` @ `f82198d`（声明独有 4）
  5. 7616 `okx` `fix/okx-integrate41b-20261221` @ `53511d5`（声明独有 53，供 PR）

## 步骤
1. Gate0 正面检查并留原文（hostname/`/work`/git remote insteadOf/broker/df）。
2. 逐路 `ls-remote` 核头 ≠ 基线、独有提交数 `rev-list --count base..head`。
3. 每路核对 marker、结算报告冒烟节、全流程节；检查 diff 是否真正落地/非平凡。
4. 实际复跑可复现的测试/冒烟命令，保留原始 rc 与日志；不信任结算文字。
5. 结论逐路一行（PASS / B- / 退回 / D），退回项点名；新增问题立即 `lane_notify`。
6. 报告落 `reports/audit-sample-7621-7632-20261221.md`，附 `evidence/`；推送后自验 `ls-remote` 头≠基线且独有>0。

## 约束
- 禁止 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；隔离克隆用 `--filter=blob:none` 按需取 blob。
- 不匿名直连 github.com 私仓；只用已有 `insteadOf` + capability broker 凭据环境，不抄凭据值。
- 跨仓 403 如实记 UNKNOWN，不记 PASS。
- 资源接触记录与缺失处理、欠账在本文件/最终报告补全。
