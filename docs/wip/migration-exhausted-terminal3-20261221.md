# migration-exhausted-terminal3 — WIP Checkpoint

- 分支：`fix/migration-exhausted-terminal3-20261221`，基线：`origin/main` @ `53f7c50853d79db53b334b8c034315c16dfea26e`。
- 隔离工作区：`/tmp/lane-term3-2133/work/`。
- 只推本分支；不直推 `main`/`beta`，不合并，不部署。

## 1. 目标与边界
- 根因：迁移耗尽（预算/租约名额/死线）把会话终结为 cancelled/auth_required；需改为 suspend/resumable，预算按实测供给自适应（0=不限），禁止 10m 硬死线直接杀会话；并接入 checkpoint 自动推送与统一 transient 分类。
- 已核远端旧支：`fix/migration-checkpoint-autopush-20261221`（93871e0a 红夹具 + 6033f238 实现）基线为 beta 402346e6，相关文件与 main 相同，可直接复用其实现，不复制粘贴。
- 当前状态：Gate0 通过，隔离 clone 完成；准备拉入/复用 checkpoint 自动推实现，并写本切面红夹具。

## 2. 强制节奏（≤15 分钟 checkpoint）
- 每个可运行编辑/测试块后立即 checkpoint 到本分支；禁止 --force。
- 不使用 `--no-filter`/`--unshallow`/`--find-object` 或批量 blob 比对；不读取整仓库/大文件。
- 凭据只走 capability broker；不记录/不提交凭据值。

## 3. 恢复步骤
1. 重新 Gate0：`hostname` 非 `hcss-ecs-47d5`、`/work` 存在、目标仓是 git 仓、remote 经 `insteadOf` 指向 `code.stickland.top`、`df` 充足；否则 `lane_notify(kind="blocked")` 零写入。
2. `git fetch origin refs/heads/fix/migration-exhausted-terminal3-20261221:refs/remotes/origin/fix/migration-exhausted-terminal3-20261221 --filter=blob:none --no-tags`。
3. `git log -1 --stat`、`git status --short` 核对本 WIP。
4. 在恢复内容上继续实现并运行红/绿夹具、whole-tree gate、真实二进制 smoke。
5. 找不到远端 checkpoint 时不得假装恢复成功：`lane_notify(kind="blocked")` 并说明证据。

## 4. 验收清单
- [ ] 每 ≤15 分钟有 checkpoint 可从本分支远端取回。
- [ ] 红灯夹具先复现 exhaustion → cancelled/auth_required；修复后转绿（suspend/resumable）。
- [ ] 迁移耗尽进入挂起可 resume；checkpoint 自动推支可恢复；transient 分类统一。
- [ ] 三态真实运行 smoke 记录模块、精确命令、原始 rc。
- [ ] whole-tree gate 通过；shadow 有显式退出。
- [ ] 报告含 Gate0、机制选择与被拒方案、全流程节、新问题节，部署/canary/backpressure 标 UNKNOWN。
- [ ] `ls-remote` 自检 HEAD≠基线且唯一提交>0，marker `MIGRATION-EXHAUSTED-TERMINAL3-DONE`。
