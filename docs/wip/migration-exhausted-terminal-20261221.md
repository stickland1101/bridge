# migration-exhausted-terminal — WIP Checkpoint

- 分支：`fix/migration-exhausted-terminal-20261221`，基线：`origin/main` @ `53f7c50853d79db53b334b8c034315c16dfea26e`。
- 只推自己的 `fix/migration-exhausted-terminal-20261221` 与 WIP 分支 `wip/migration-exhausted-terminal-20261221`；不直推 `main`/`beta`，不部署。

## 1. 目标与边界
- 根因：迁移预算耗尽把会话终结为 cancelled/auth_required；需改为 suspend/resumable、预算按实测供给自适应（0=不限）+ 熔断禁止 10m 硬死线、checkpoint 自动推送分支、统一 transient 分类。
- 目前状态：Gate0 通过，基线/测试夹具/迁移路径调研完成，准备写红灯验收测试与修复。

## 2. 强制节奏（≤15 分钟 checkpoint）
- 开工 2026-12-21T11:39:30Z，本 checkpoint 于 2026-12-21T11:52Z 推送；
- 之后每 ≤15 分钟继续推 `wip/migration-exhausted-terminal-20261221`，仅推 wip 分支、禁止 --force；
- 每个可运行编辑/测试块后立即 checkpoint；不使用 `--no-filter`/`--unshallow`/`--find-object`。

## 3. 恢复步骤
1. 重新 Gate0：`/work` 存在、origin 是 `stickland1101/bridge`、`df -h /work` ≥20G，否则零写入并 `lane_notify(kind="blocked")`。
2. `git ls-remote --heads origin 'refs/heads/wip/migration-exhausted-terminal-20261221*'` 找到最新 checkpoint。
3. 新隔离 worktree 单分支显式 refspec + `--filter=tree:0 --no-tags` 取回；`git log -1 --stat`、`git status --short` 核对。
4. 在恢复内容上继续 `fix/migration-exhausted-terminal-20261221`，清理 WIP 临时文件。
5. 找不到 WIP 时不得假装恢复成功：`lane_notify(kind="blocked")` 并说明证据。

## 4. 验收清单
- [ ] 每 ≤15 分钟有 WIP checkpoint 可从远端取回。
- [ ] 最终 `fix/migration-exhausted-terminal-20261221` 已推送且 `ls-remote` 与本地 HEAD 一致、相对基线唯一提交 >0。
- [ ] 红灯夹具先复现 `cancelled`/`auth_required`，修复后转绿（suspend/resumable）。
- [ ] 三态真实运行 smoke 记录模块、精确命令、原始 rc。
- [ ] 报告含 Gate0、机制选择与被拒方案、全流程节（触及资源/不存在行为/PLAN 债）、新问题节。
- [ ] 未推 main/beta、无凭据泄漏。

## 5. 边界与安全
- 凭据仅走 capability broker；不记录/不提交凭据；不部署、不重启、不改控制面配置。
- 发现新问题立即 `lane_notify` 并在结算「新问题」节记录。
