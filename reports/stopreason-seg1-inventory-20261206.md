# stopReason 修复 分段盘点（seg1 inventory, 2026-12-06）

显式远端实测（ls-remote rc=0）：
- main = 950cbc255e61ec59c1ed4ff322ae1d834eec7ce6
- fix/acp-stopreason-valid-20261206 = 647801f4d86bd326f998b9f2e62f03a4b6d96506

## 分支相对 main 的改动（git diff --stat 950cbc2...HEAD）
- deploy/docker/pi-acp-mcp-patched-dist.js (+49/-12 行量级)
- tests/piacp_acp_client.py、tests/test_piacp_retry_settled.py
- tests/fixtures/piacp-retry/{terminal_error_180,empty_180,error_cancel_180}.json
- reports/acp-stopreason-valid-20261206.md（skeleton）

## 已完成段
1. ✅ pi-acp 终局错误改 JSON-RPC error（-32603，message 带供应商错误原文）、
   empty→end_turn 映射、ACP 合法集断言（ACP_LEGAL_STOP_REASONS）、
   cancel 并发仍 cancelled；lastTurnError 透传。
   定向矩阵（pytest tests/test_piacp_retry_settled.py）：
   terminal_error→JSON-RPC error、empty→end_turn、error+cancel→cancelled、
   exhaust→JSON-RPC error，既有 recover/settled/wedged/noretry 全绿
   （10 passed, 1 skipped，2026-12-06 实测）。

## 剩余段清单
2. ⬜ pump 转发出口合法性守卫（internal/sessionclient，唯一出口为
   TurnRetryWriter.Write 的最终转发帧）：result.stopReason 非法
   （error/rejected/unknown）→ 改写为同 id JSON-RPC error 响应
   （-32603，message 取 errMsg/turn 错误文本）；"empty"→end_turn。
   与 TurnRetrier 扣留/宽限层共存：守卫只作用于最终转发帧，
   扣留期间的重试分类不变。预计文件：
   internal/sessionclient/turnretry.go（新增 guard 函数 +
   TurnRetryWriter 出口挂钩）、internal/sessionclient/turnretry_test.go
   （或新 stopreason_guard_test.go：error/rejected/empty/unknown/legal
   各帧断言转发形态；可重试错误仍被扣留，既有测试无回归）。
3. ⬜ bundle 租约重建：scripts/build-pi-acp-pkg.sh 重建 pi-acp-pkg.cjs，
   记录新 sha256/bytes/toolchain，grep 断言响应构建处无 "error" stopReason
   出口。新 sha（本轮重建实测 c49f01dd…，以最终重建为准）取代 settled-pin
   目标 306bec7f。三处 pin 同车：
   - bridge internal/artifact/agents.json（pi-acp-pkg sha256，required=true）
   - bridge-artifacts 分支（pi-acp-pkg.cjs + pi-acp-pkg.cjs.sha256 推送）
   - colab-lab harness/artifacts-colab.json
   预计文件：scripts/build-pi-acp-pkg.sh、internal/artifact/agents.json、
   bridge-artifacts 远端分支、colab-lab artifacts-colab.json。
4. ⬜ 全仓 go test 双侧对账：基线 main 950cbc2 同步重跑 vs 分支头，
   失败集对称差 0；flake 隔离复跑定性（双侧各 5 轮）。
5. ⬜ 终稿报告 reports/acp-stopreason-valid-20261206.md 分节 append 逐节提交：
   段2/段3 证据、三 pin 原子同车与合入序（bundle 列车可先独立部署止血；
   pump 守卫随 0.1.26 后的下一发车）、step6 验收标准、标记行
   ACP-STOPREASON-VALID-DONE。

## 约束
- 分支-only，不合 main、不部署；每小段 commit+push 检查点防迁移丢失。
- 凭据不落盘不打印；构建只在租约内 go test。
