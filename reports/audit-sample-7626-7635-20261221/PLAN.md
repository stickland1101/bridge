# PLAN debts — audit-sample-7626-7635-20261221

- [ ] 7626 `audit-scope-env`：补远端分支/报告/marker 或导出原始 transcript 尾部 JSONL（末条 `turn_end`、最后 agent 文本、stopReason）后复评；当前 D-UNKNOWN，静默 length 仅按报告尾部语义定性。
- [ ] 7617 债务关闭：7624 报告中的 D-UNKNOWN 已由本审计用 per-repo broker env 独立核到 `23f988f`（unique=1，marker 存在）；建议后续审计模板加入 per-repo env 步骤。
- [ ] 自核节最终头回填机制：统一要求推支后 `git ls-remote` 实测 head（40 位）记录在最终提交/自动化回填，避免 7605/7600/7624 类 checkpoint-only 自核。
- [ ] 凭据生命周期：`/tmp/.colab-lab/cred-broker/*.env` 的 lease 于 `2026-12-21T16:16:21Z` 到期；跨库核查需重新签发，且永远只记录变量名/lease，不落值。
- [ ] 控制面只读导出：为 `acp-transcripts` 尾部与 SQLite 状态（bridge.db/lane-queue.db）提供不泄露凭据的只读查询接口，避免执行环境只能 UNKNOWN。
