# PLAN debts — audit-sample-7638-7641-20261221

- [ ] 7641 报告 `binary.version_identity` 的 PASS 针对已安装 `/usr/local/bin/bridge`（`4c29f40`，`vcs_revision=none`），不是 HEAD `6e16c99` 构建物；建议报告字段标注“安装物身份”与“HEAD 构建物”区分。
- [ ] 五表验收脚本 Gate0 要求 checkout 位于 `/work` 下（`/tmp` worktree 实测 `BLOCKED ... ACCEPT_RC=3`）；建议脚本对只读外部 checkout 给出明确提示或支持参数。
- [ ] 执行器看不到控制面 lane-inbox 根（`/work/.local/state/bridge` 不存在），done 收据只能经 workspace MCP 读取；建议提供只读映射或导出快照。
- [ ] 两路报告正文均未钉最终 40 位头（7638 正文交由 done 收据固定；7641 第 8 节只写命令）。建议模板强制回填最终 `ls-remote` 头。
- [ ] `/work/bridge` 脏工作树含其他 lane 未提交修改（Makefile、cmd/acp-remote/migrate.go 等）；本审计未触碰，需由属主清理。
