# PLAN — audit-sample-7594-7599-20261221 欠账

1. **7599 gap88 结算表述返修**：把“same single baseline red as pristine beta (`test_gap005_registry`)”更正为实际整树结果——pristine beta `npm run test:unit` 首个红灯是 `test_channel_cohere`（rc=1，6 passed/1 failed），且基线共有 5 段红灯（`test_channel_cohere`、`test_gap005_module_bedrock`、`test_gap005_registry`、`test_gap005_loader_hook`、`test_gap005_production_wiring`）；分支相对 beta 未新增红灯。另建议补独立末行 `NEWAPI-GAP88-DONE` marker。
2. **7596 okx 复核欠账**：当前 broker `ls-remote` 对 okx 返回 403（rc=128），`/work/okx` shallow 且无 `39303cf`/`8ee053b`/`5a2b803`/`b714ec7` 对象，无法独立核验远端头、独有 24、diff、marker、pytest/online Zeal smoke。需为审计上下文授予 okx 只读 `ls-remote`/fetch 或提供对象/报告/工作树存档，再复核 7596（当前维持 B-，不因 403 改判 PASS）。
3. **7594 gap87 生命周期收据补录规范**：`lane-gap87-20261221/` 仅 1 条 done，缺 start/milestone；要求后续 lane 至少保留 start + milestone 或明确豁免并说明原因。
4. **7596 trace/session 归属修正**：lane-inbox done trace `19e1d67d` 在 `session-git` 指向 `/work/colab-lab` + `/tmp/lane-gap89-2048`（gap89），而 okx 报告快照位于 session `01a298ae...` / trace `17d98952`；需修复控制面 trace 记录，避免跨 lane 证据污染。
5. **跨仓只读能力补齐（旧欠账复现）**：newapi 与 okx 的 `ls-remote` 经当前 capability broker 均 HTTP 403；建议为审计 lane 提供临时只读 lease 或镜像对象，便于后续独立核验远端头与独有提交数。
6. **整树测试工具化**：`npm run test:unit` 长链在本机 120s 超时，需支持分段执行/可配置超时；`git archive` 解包树缺 `.git` 会导致 `tests/test_credential_scan_guard.mjs` 伪红（`tools/scan-credentials.mjs:41`），审计脚本应在临时快照补 `.git` 元数据或显式排除。
7. **生产状态保持 UNKNOWN**：本次为只读抽样审计，未合并 beta/main、未部署，backpressure/canary/生产接线状态仍为 UNKNOWN；需由具备部署/生产核验能力的 lane 按“全流程”要求补齐。
