# Bridge branch cleanup 30 结算（20261220）

- Lane：`fix/branch-cleanup30-20261220`；Marker：`CLEANUP30-DONE`
- 任务：`ls-remote` 全清单，对每支核 `main`/`beta` 现头祖先；已证祖先支删除（保护
  `main`/`beta`/`live`/在飞/供 PR/受保护禁派），删后 `ls-remote` 复核；403 只列清单不重试。
- 隔离目录：`/work/bridge-lane-branch-cleanup30-20261220`（唯一后缀，未用共享 checkout）
- 会话临时目录：`/tmp/lane-branch-cleanup30-20261220`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`url.…insteadOf` 把 `github.com` 重写至 broker；`credential.helper=!cred-git-helper`；
  未匿名直连 GitHub，凭据未入日志/报告）
- 状态：**已结算待合**（纯报告 + 远端分支审计，无源码改动）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 非控制面宿主 | `hostname` = `4200640a3a51`（控制面为 `hcss-ecs-47d5`） | OK |
| `/work` 正面存在 | `ls -ld /work` -> `drwxr-xr-x 27 root root 4096 Dec 20 04:14 /work` | OK |
| 工作区映射 | `workspace_info`: `remote_root=/work/bridge`, `remote_cwd=/work/bridge` | OK |
| 磁盘预检 | `df -h /work` -> overlay 108G, Avail **105G**（≥20G） | OK |

12 位 hex 主机名未单独作为沙箱证明；以上宿主名、`/work` 实际存在与工作区映射共同作为正面条件。

## 1. 方法与保护

1. `git ls-remote --heads origin`（rc=0）全列：清理前 **119** 个 head
   （`fix/*` 104、`feat/*` 7、`investigate/*` 6、`main`、`beta`）。
   输出 sha256 `7e38ac40…36d4d6`。
2. 隔离全量 clone 后 `git fetch origin`；对每个 live tip 逐支执行
   `git merge-base --is-ancestor <tip> refs/remotes/origin/main` 与 `… origin/beta`。
3. 合入目标实时头（`git ls-remote origin refs/heads/main refs/heads/beta`，rc=0）：
   - `main@426434bc2fdb547e970fec41e57c817d85afdb2d`
   - `beta@13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5`
4. 保护规则（任一命中即不删）：
   - `main`/`beta`（永久主线）；`live*`/`master`/`backup*` 模式（本仓当前无此类分支）。
   - 供 PR：`refs/pull/*/head` 共 42 条，与本仓 head tip 精确匹配
     `fix/capability-binding-live-20261216@eba7d64`。
   - 在飞：本机活跃 lane checkout（`/work/bridge-dashcollect1151` ->
     `fix/dash-collect-readside-verify-20261220`，仅本地；`/work/bridge-lane-merge-bridge-batch-df-20261220/bridge`
     -> `beta`），以及近 72h 内有推送的保守窗口（70 支，清单见 TSV `protection=inflight-window`）。
   - `investigate/*` 6 支按惯例保留（见 TSV）。
5. 逐支分类明细：`reports/branch-cleanup30-20261220.tsv`（119 行，含 branch/tip/日期/
   `anc_main_rc`/`anc_beta_rc`/`pr_head`/`protection`）。

## 2. 祖先核验结果

| 结果 | 支数 |
|---|---:|
| 是 `main` 或 `beta` 现头祖先（rc=0） | **2**（仅 `main`、`beta` 自身） |
| 两者均非祖先（rc=1/1） | **117** |

- 删除候选（非保护且已证祖先）：**0**。
- 删除尝试：**0**；`git push --delete` 未执行；**无 403**，故无 403 清单。
- 结论：本轮没有可安全删除的已合入分支，未删除任何分支。

## 3. 分支@头（关键支）

| 分支 | 头 | 处置 |
|---|---|---|
| `main` | `426434bc2fdb547e970fec41e57c817d85afdb2d` | 永久主线，保留 |
| `beta` | `13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5` | 合入目标，保留 |
| `fix/capability-binding-live-20261216` | `eba7d64ec776f9c16eff25f841e46e0a33a46613` | PR head，保留 |
| `investigate/*`（6 支） | `4f7abbb`/`969491b`/`402d1ff`/`1794a73`/`b90b46b`/`a7d82ec` | 保留 |

其余各支 tip 见 TSV；所有非主线支均非 `main`/`beta` 祖先。

## 4. 删后 ls-remote 复核

```text
$ git ls-remote --heads origin
LS_REMOTE_AFTER_RC=0   heads=119
$ diff ls-remote-before.txt ls-remote-after.txt
LS_REMOTE_DIFF_EMPTY
```

删前后完全一致（同 sha256 `7e38ac40…36d4d6`）：无 removed、无 added。
`main`/`beta` 头未变。

## 5. 冒烟

无冒烟：纯报告/审计 lane，未修改任何源码模块（无 `go test`/`go build` 可承载的变更）。

## 6. 新问题

无。

## 7. 推送

仅推送本 lane 分支 `fix/branch-cleanup30-20261220`（本报告与 TSV）；未推
`main`/`beta`，未执行任何远端分支删除。

`CLEANUP30-DONE`
