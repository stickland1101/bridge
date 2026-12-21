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

## 执行后欠账（详见最终报告）
- [ ] 7622 gap89b：声明头 `1939846` 不可解析且与远端 `3a389f57` 不符（退回）；报告自核停在 `a20c7fe`；目标 admin CRUD e2e 独立复跑 UNKNOWN（verifier schema+seed >90s 无 BASE）；整轮 payment suite 15min 超时 UNKNOWN。
- [ ] 7632 crawl34：缺独立 `OKX-CRAWL34-DONE` marker 文件（退回）；`verify.log` unique=3 未随末两提交更新为 4；GitLab 429 surface UNKNOWN。
- [ ] 7621 complete135b：声明独有 3 vs 实测 5（vs main）/4（vs 父 checkpoint）（B-）；审计环境缺 pinets/行情 parquet，5 个 HTF pytest skipped（以 node 冒烟补证）；complete124/129 去重 UNKNOWN。
- [ ] 7630 gap91：lane-inbox 在本环境不可读（UNKNOWN）；既有基线 6 红与 `cached_token_rate_mode` 空串边界延续。
- [ ] 7616 integrate41b：P4F 17 skipped、integrate40 基线失败、全量 135/5 与 batchCH 10/10 未由审计重跑（仅定向 97/5 独立重跑）。
- [ ] 约定统一：按仓明确 marker 文件 vs 报告内文本规则，后续报告自核固定最终 40 位头。
- [ ] 未合并 `beta`/`main`、未部署；backpressure/canary 保持 UNKNOWN。
