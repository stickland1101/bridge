# PLAN — audit-sample-7639-7657b

- [x] Gate0 正面核（hostname、/work、git 仓、insteadOf broker、df）
- [x] 逐路 ls-remote 核头、rev-list 核头≠基线且独有>0、marker、diff 真解
- [x] bridge 三路纯报告结构与 PLAN/全流程/新问题节核对
- [x] okx 四路与 newapi 7657 报告/冒烟节/新问题/全流程核对
- [x] 独立定向复跑与证据落盘（okx 工具/测试、newapi gap90 e2e）
- [x] 终判逐路结论 + 新问题节 + 全流程节 + 自核
- [ ] 推支后 ls-remote 自核并 lane_notify done（本提交推送后执行）

## 本审计支性质

纯报告/证据分支，无产品模块改动；修改模块冒烟不适用（已对可复现目标做独立定向复跑并附原始 rc）。

## 登记欠账（发现项，不代改被审分支）

1. 7654 `fix/okx-crawl36-20261221`：缺独立 `OKX-CRAWL36-DONE` marker 文件；`verify.log` 自核头/unique 陈旧 → 退回项，待原 lane 补文件并刷新自核。
2. 7639 `fix/okx-validate-ck-20261221`：欠账写入 `TODO.md`，无独立 `PLAN.md` → 文档/PLAN 欠账。
3. 7643 `fix/okx-complete139-20261221`：结算验收命令含 `...` 省略且临时 `smoke.py` 未入仓 → 复现文档欠账。
4. 7657 `fix/merge-newapi-next3-20261222`：树内无独立 `PLAN`/`TODO`/`BACKLOG` 文件（报告已自报欠账）→ PLAN 欠账。
5. 以上均只登记，不合并 beta/main、不部署；背压/canary 保持 UNKNOWN。
