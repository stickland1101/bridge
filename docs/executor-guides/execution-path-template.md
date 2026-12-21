# <执行路径标题>

- 状态：<draft|active|deprecated>（YYYY-MM-DD）
- 适用任务：<一句话>
- 不适用：<一句话；避免 lane 误用>
- 维护者/来源：<keeper 或仓库内文档链接；不要写 Muse 私有链接>

## 1. 目标与边界

<这条路径要让 lane 完成什么；哪些内容明确不在范围内。>

## 2. 前置条件（Gate0）

按顺序检查，任一失败即停止写入并上报：

```bash
hostname
test -d /work && df -h /work
test -r /work/.executor/state.json && sed -n '1,80p' /work/.executor/state.json
printf 'task=%s lease=%s\n' "$BRIDGE_TASK_ID" "$BRIDGE_CRED_LEASE"
bridge cred doctor -capability-only
```

要求：

- 落点必须正面核验，不能只凭 12 位 hex hostname；至少同时满足 `<条件 1>`、
  `<条件 2>`、`<条件 3>`。
- 磁盘可用 `<最低阈值>`；不足时零写入并 `lane_notify(kind="blocked", ...)`。
- 私仓克隆必须走 capability broker / `cred-git-helper`，禁止匿名 clone。

## 3. 隔离目录

```bash
ISO=$(mktemp -d /work/<lane>-XXXXXXXX)
SESS=/tmp/<lane>
mkdir -p "$SESS"
git clone --depth 1 --branch <baseline-branch> <repo-url> "$ISO/repo"
cd "$ISO/repo"
git rev-parse HEAD   # 期望 <baseline-sha>
git switch -c <fix-branch>
```

- 只推 `<fix-branch>`，不直推 main/beta。
- 工作区、临时文件、证据都放 `$ISO` 和 `$SESS`，不要复用其他 lane 的 checkout。

### 3.1 WIP checkpoint（防租约迁移丢 worktree / 未提交改动）

租约轮换可能换主机，隔离 worktree 与未提交改动有丢失风险；不要等任务收尾才提交：

```bash
# 每完成一小步就把 WIP 入仓并推到自己的分支（不会污染 beta/main）：
git -C "$ISO/repo" add -A
git -C "$ISO/repo" commit -m "wip: <step> (lane checkpoint)"
git -C "$ISO/repo" push -u origin <fix-branch>
```

- 若暂时不能提交，至少把隔离目录写进会话环境 `BRIDGE_PRESERVE_DIRS=/abs/path1:/abs/path2`
  （冒号分隔），迁移时 bridge 会按显式目录优先收获；默认范围还包含
  `/tmp/lane-*`、`/work/lane-*`、`/work/bridge-*`、`/work/*-*`、`/work/*`，
  且会话 `/work/...` 工作区与 `remoteCwd` 会自动作为显式目录；干净 clone
  也会整包保留 `.git` 元数据（迁移后仍可 `git status` / 保留分支提交）。
- linked git worktree 的 `.git` 是文件且通常指向主仓外部 gitdir；整包会带上
  该文件，若外部主仓未同迁导致探针失败，bridge 会把 `work-*.patch`、
  `untracked-*.txt`、`iso-manifest.json` 导出到同名目录 `.bridge-preserve/<trace>/`
  并发出 `preserve-isolation-warn`。看到告警/恢复提示时先按它恢复。
- 验收/交付前确认分支头在远端可见：`git ls-remote origin refs/heads/<fix-branch>`。

## 4. 执行步骤

1. <步骤；命令>
2. <步骤；命令>
3. <步骤；命令>

每一步写清输入、输出和失败语义。涉及远端/租约时，命令必须能单独复制执行。

## 5. 验收与证据

| 项 | 命令 | 期望 |
| --- | --- | --- |
| 相关单测 | `go test ./<pkg>` | PASS |
| 机制可复现 | `<命令>` | <输出中的关键字段/路径> |
| 分支头 | `git ls-remote origin refs/heads/<fix-branch>` | 与本地 HEAD 一致 |
| 租约可读 | `cat <staged path>` | 内容非空且与 manifest 一致 |

证据写到 `<evidence path>`；报告里引用路径，不贴秘密。

## 6. 失败处理与新问题

- 新问题立即 `lane_notify(kind="blocked"|"milestone", lane_id=..., ...)`。
- 结算报告必须有“新问题”节；无则写“无”。
- 回滚：不合入即无影响；合入后 `git revert <merge>`。

## 7. 后续交接

<keeper 需要做什么；哪些文件/分支不在本任务范围。>
