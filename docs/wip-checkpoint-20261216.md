# WIP checkpoint 约定与模板校验

- 日期：2026-12-16
- 相关模板：`docs/executor-guides/wip-checkpoint-template.md`
- 校验脚本：`scripts/validate-wip-checkpoint-template.py`
- 测试：`tests/test_wip_checkpoint_template.py`（`make test-wip-checkpoint`）

## 背景

租约迁移/会话中断已多次导致只存在于本机 `/work` 的未提交 worktree 修改丢失。
现有执行路径模板只要求收尾时推最终分支，没有要求过程中的持久化节奏；一旦迁移
发生在收尾之前，已完成的工作会全部蒸发。

本分支把「≤15 分钟 checkpoint 推送 WIP 分支或等价持久化」固化进任务书模板，并
提供可执行校验脚本/测试，防止模板后续被改回只有收尾推送。

## 模板硬性要求

1. **节奏**：自开工起每 ≤15 分钟、以及每个可运行编辑/测试块后做 checkpoint；
   不得等收尾。
2. **持久化方式**：首选 `git push origin HEAD:refs/heads/wip/<lane-id>`；远端不可用
   时才允许等价持久化（`git bundle` + 持久化位置 + sha256 + milestone 记录）。
   仅本地 `/work` 或 `/tmp` 不算持久化。
3. **恢复步骤**：新租约 Gate0 → `ls-remote` 找 WIP 分支/最新 SHA → 单分支显式
   refspec `--filter=tree:0` 取回 → 核对 commit/内容 → 继续最终分支 → 测试 →
   推送最终分支并 `ls-remote` 核对；bundle 等价路径给出 `bundle verify` 恢复。
4. **收尾边界**：最终 marker/`done` 只能在最终分支推送并核对后发送；丢失且无
   checkpoint 时必须 `blocked`，不得伪造恢复。
5. **安全边界**：只推自己的分支；禁直推 `main`/`beta`、禁匿名克隆私仓、禁禁用
   git 参数；凭据经 capability broker。

## 校验脚本

```bash
python3 scripts/validate-wip-checkpoint-template.py \
  docs/executor-guides/wip-checkpoint-template.md
```

脚本检查模板中必须同时存在：

- ≤15 分钟 checkpoint 节奏；
- WIP 分支推送（`refs/heads/wip/` + `git push`）或等价持久化说明；
- 恢复步骤（「恢复」小节、`ls-remote`、单分支 `fetch`、`--filter=tree:0`、
  `git switch`/`git checkout`、bundle 恢复）；
- 最终分支推送 + `ls-remote` 后才发 `done`/marker 的规则；
- 禁推 `main`/`beta`、禁匿名克隆、凭据 broker 等安全边界。

失败时打印 `FAIL: ...` 并以非零退出；测试用正反例覆盖「缺节奏」「缺持久化」
「缺恢复步骤」都会失败。

## 测试

```bash
python3 scripts/validate-wip-checkpoint-template.py \
  docs/executor-guides/wip-checkpoint-template.md
python3 tests/test_wip_checkpoint_template.py
```

## 不在本分支的范围

- 不改 `deploy/` 控制面脚本、不改 Docker/compose、不触发部署或重启。
- 不要求控制面自动创建 WIP 分支；模板由任务书渲染方/执行 lane 按命令执行。
