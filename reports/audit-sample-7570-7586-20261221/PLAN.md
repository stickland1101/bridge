# PLAN — audit-sample-7570-7586-20261221 欠账

1. **7570 退回续做**：从 `fix/migration-exhausted-terminal-20261221@d27117d`（WIP 文档）恢复，补红灯夹具（`cancelled`/`auth_required`）、根因修复（suspend/resumable、0=不限预算/自适应、熔断与统一 transient 分类）、三态真实 smoke（模块+确切命令+原文 rc）、正式报告（含全流程节/新问题节）、推 `fix/*` 并自核后再发 done；在此之前不得以 DONE 名义出现。
2. **审计多仓只读能力**：为审计 lane 临时授予 `newapi`/`one-agent`/`okx` 的只读 `ls-remote`/fetch（或安排具备对应 lease 的审计上下文），补齐 7579/7580/7582/7583/7586 的远端头、独有提交数、marker/报告原文核验。
3. **okx 三条报告与快照留档**：把 `reports/okx-complete132-20261221/...`、`reports/okx-crawl31-20261221/...`、`reports/okx-complete133-20261221/SETTLEMENT.md` 及对应 diff/manifests 纳入控制面可读快照（或审计可取回对象存储），否则 7582/7583/7586 只能维持 B-。
4. **离线冒烟依赖**：为评审/审计上下文预置 `wrangler`、Chromium/Playwright、okx `node_modules`（含 `pinets`）或离线 npm 缓存；否则 verify45 原浏览器路径与 okx PineTS smoke 不能独立重放。
5. **WIP 文档与 broker 策略对齐**：修正 7570 WIP 文档中推 `wip/*` 的指引（broker 当前仅 allow `fix/*`），或评审扩展 `ref_allow` 策略；避免后续 lane 因第 1 次 checkpoint 推 `wip/*` 被 `scope-exceeded` 拒绝。
6. **verify45 独有提交口径**：待具备远端能力后复核 `fix/oa-beta-verify45-20261221` 相对 one-agent beta 的独有提交数（报告自核 3 vs 线索 2 的口径差）。
7. **审计运行卫生**：后续复跑统一先复制到 `/tmp/lane-audit2018/...`，Python 使用 `PYTHONDONTWRITEBYTECODE=1 pytest -p no:cacheprovider`，避免在 `/work` 检出残留 `.pytest_cache`/`__pycache__`（本次已清理 `/work/okx/.pytest_cache` 并确认 `git status --short` 为空）。
