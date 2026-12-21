# <任务标题> — WIP Checkpoint 任务书模板

- 状态：active（2026-12-16）
- 适用任务：任何可能跨越租约迁移、spot 回收或会话中断的修改类 lane 任务
- 不适用：纯只读、零文件改动且无后续执行的任务
- 维护者/来源：`docs/executor-guides/wip-checkpoint-template.md`；校验脚本
  `scripts/validate-wip-checkpoint-template.py`

> 使用方式：复制本文件作为任务书正文，替换 `<...>` 占位符。不得删除「强制节奏」、
> 「恢复步骤」、「验收清单」三节；校验脚本会检查这些硬性要求。

## 1. 目标与边界

- 分支：`<fix-branch>`，基线：`origin/beta` @ `<base-sha>`。
- 只推自己的 `<fix-branch>` 与 WIP 分支 `wip/<lane-id>`；不直推 `main`/`beta`，
  不部署、不重启、不改控制面配置。
- 凭据走 capability broker / `cred-git-helper`；禁止匿名克隆私仓。

## 2. 强制节奏（≤15 分钟 checkpoint）

**硬性要求：从开工起每 ≤15 分钟必须做一次 checkpoint**（以及每个可运行编辑块、
测试块或上下文接近上限时立即做），不得等收尾或等 `done`。

每次 checkpoint 必须把当前未提交的 worktree 持久化到远端 WIP 分支（首选），或
等价的持久化介质（仅当远端 push 不可用时；见 2.2）。只保存在本机 `/work` 或
`/tmp` 不算持久化——租约迁移时二者都会丢失。

### 2.1 首选：推 WIP 分支

```bash
# 先检查改动，禁止把 token/cookie/私钥/未去敏日志带进提交
git status --short
git diff --stat
git add -A
git commit -m "WIP(<lane-id>): checkpoint $(date -u +%Y%m%dT%H%M%SZ)"
git push origin HEAD:refs/heads/wip/<lane-id>
git ls-remote --heads origin refs/heads/wip/<lane-id>
```

- WIP 提交只推 `refs/heads/wip/<lane-id>`，不推 `main`/`beta`，不用 `--force`。
- 记录 `git rev-parse HEAD` 到 checkpoint 记录；建议同时
  `lane_notify(kind="milestone", lane_id="<lane-id>", marker="WIP-CHECKPOINT", branch="wip/<lane-id>", commit="<sha>", summary="checkpoint ...")`，
  让控制面收件箱也能定位最新 WIP SHA。

### 2.2 等价持久化（备用）

远端 push 不可用时，必须生成自包含 bundle 并复制到持久化位置，同时在
`lane_notify` milestone 里写下路径、sha256、commit：

```bash
BUNDLE="/tmp/<lane-id>/wip-$(date -u +%Y%m%dT%H%M%SZ).bundle"
git bundle create "$BUNDLE" --all
sha256sum "$BUNDLE"
# 将 bundle 复制到任务书指定的持久化存储（不得只留在 /work 或 /tmp）
```

## 3. 租约迁移 / worktree 丢失后的恢复步骤

1. 重新通过 Gate0：正面核验 `/work` 存在、`origin` 为
   `stickland1101/bridge`、`df -h /work` 可用 ≥20G；任一项不满足则零写入并
   `lane_notify(kind="blocked")`。
2. 找到该 lane 最新 WIP 分支/commit（用 `ls-remote` 或 milestone 里的 SHA）：

   ```bash
   git ls-remote --heads origin 'refs/heads/wip/<lane-id>*'
   ```

3. 在**新的隔离 worktree** 按单分支显式 refspec、`tree:0` 取回 WIP 分支：

   ```bash
   git fetch origin refs/heads/wip/<lane-id>:refs/remotes/origin/wip/<lane-id> \
     --filter=tree:0 --no-tags
   git switch -c restore/<lane-id> --track origin/wip/<lane-id>
   git log -1 --stat
   git status --short
   ```

4. 若使用 2.2 的 bundle：先核对 `sha256sum` 与 milestone 记录一致，再
   `git bundle verify <bundle>`、`git clone <bundle> <isolated-worktree>`，并确认
   `git log -1` 是预期的 checkpoint commit。
5. 在恢复出的修改上创建或继续 `<fix-branch>`：补完测试、清理 WIP 临时文件，
   推送最终分支并 `git ls-remote` 核对 HEAD。
6. WIP 分支与持久化 bundle 都找不到时：不要假装恢复成功；按丢失处理，立即
   `lane_notify(kind="blocked", lane_id="<lane-id>", summary="迁移后无 WIP checkpoint ...",
   ...)` 并说明证据。
7. 恢复完成后发 `lane_notify(kind="milestone", marker="WIP-RESTORED", ...)`，并在
   结算报告「新问题」节写明迁移/恢复事实。

## 4. 验收清单

- [ ] 开工到收尾全程按 **≤15 分钟** 节奏推 WIP 分支或做等价持久化，checkpoint
      commit 可从远端/bundle 取回。
- [ ] 最终 `<fix-branch>` 已推送，`git ls-remote --heads origin refs/heads/<fix-branch>`
      与本地 HEAD 一致。
- [ ] 最终 marker `<marker>` 只在最终分支已推送后写入，并调用
      `lane_notify(kind="done", ...)`。
- [ ] 相关测试 PASS；报告包含「新问题」节（无则写“无”）。
- [ ] 远端仓库无凭据/密钥泄漏；没有直推 `main`/`beta`。

## 5. 边界与安全

- 禁止 `--no-filter`、`--unshallow`、`--find-object` 与批量 blob 比对；分支核查
  用 `ls-remote` + 本地对象，抓取用单分支显式 refspec + `tree:0`。
- 不部署、不重启、不改控制面配置；凭据只经 capability broker。
- 发现新问题立即 `lane_notify(kind="blocked"|"milestone", ...)`，内容包含
  现象/证据/影响/建议 executor 段。
