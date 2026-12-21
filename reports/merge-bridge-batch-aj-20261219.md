# Bridge beta 合批 AJ（2026-12-19）

- Lane：`fix/merge-bridge-batch-aj-20261219`
- Marker：`MERGE-BRIDGE-BATCH-AJ-DONE`
- 合入目标：`beta`（任务基线 `3e8719767f8272d539b041a4833aba5bfd3d2161`，推送前 `ls-remote` 实测）
- 代码合并提交：`21f30dc`（`Merge remote-tracking branch 'refs/remotes/origin/fix/cred-delete-stale-rebase4-20261218' into beta`）

## Gate0 与隔离环境

- `hostname`：`3699fde1e575`（非控制面 `hcss-ecs-47d5`，未把 12 位 hex 单独当沙箱证明）；`/work/bridge` 存在且 `git rev-parse --show-toplevel` 为 `/work/bridge`，为真实 git 仓。
- 磁盘：`df -h /work /tmp` 可用 `107G`（>=20G 门槛）。
- 隔离目录：会话专属 `/tmp/lane-keeper0048-merge-aj-20261219/`（唯一后缀含 `keeper0048` 与任务 slug），隔离 clone 为 `/tmp/lane-keeper0048-merge-aj-20261219/repo`；未改动共享 checkout `/work/bridge`。
- 克隆前读取既有 `/work/bridge` 配置：`remote.origin.url=https://github.com/stickland1101/bridge.git`，rewrite 含
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/`（以及 `git@github.com:`），credential helper 为 `!cred-git-helper`；隔离 clone 沿用同一 broker rewrite 与 helper，未匿名直连 GitHub 私仓。`git remote -v` 实测 origin 解析为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。

## 逐支祖先核对与合入

推送前 `git ls-remote` 实测目标头：

```
3e8719767f8272d539b041a4833aba5bfd3d2161	refs/heads/beta
03ce4406ac9e2c8c1fb2bb9b2da0fe6af501b975	refs/heads/fix/cred-delete-stale-rebase4-20261218
e87ab90b559ae268e86343113bb71f8b77e1288e	refs/heads/fix/dash-envelope-pool2-rebase-20261218
b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370	refs/heads/fix/merge-delete-branch-root-20261218
```

对 `beta=3e87197` 逐支执行 `git merge-base --is-ancestor <tip> HEAD`：

| 批次 | 源分支 | 远端 SHA | 祖先核对 | 处理 |
| --- | --- | --- | --- | --- |
| 6225 | `fix/cred-delete-stale-rebase4-20261218` | `03ce4406ac9e2c8c1fb2bb9b2da0fe6af501b975` | NOT_ANCESTOR | 无冲突普通 merge 成功，合入 `beta`；未强解、未 cherry-pick、源支保留 |
| 6205 | `fix/merge-delete-branch-root-20261218` | `b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370` | ANCESTOR | no-op，仅记录 |
| 6202 | `fix/dash-envelope-pool2-rebase-20261218` | `e87ab90b559ae268e86343113bb71f8b77e1288e` | ANCESTOR | no-op，仅记录 |

- `03ce440` 相对 beta 仅新增 `reports/cred-delete-stale-rebase4-20261218.md`（`git diff --name-status origin/beta...origin/fix/cred-delete-stale-rebase4-20261218` 为 `A`），不含生产代码改动；合并后相对第一父提交仍仅新增该报告，`git diff --check HEAD^1..HEAD`：PASS（rc=0）。
- 未触碰受保护分支 `main`，未删除任何远端分支，未强推。

## 测试

隔离 clone 内、合并提交 `21f30dc` 后：

```
$ go build ./...
GO_BUILD_ALL_RC=0

$ go test -count=1 ./internal/dash ./cmd/bridge
GO_TEST_RC=0
ok  	github.com/stickland1101/bridge/internal/dash	12.144s
ok  	github.com/stickland1101/bridge/cmd/bridge	37.817s
```

## 冒烟（真实构建 + 真二进制启动 + HTTP 真调用）

本批合并相对 beta 仅新增报告文档（纯报告，无生产代码模块改动）；按任务基线冒烟要求仍对当前合并树真构建并启动 `bridge dash` 探活。

- 模块：`cmd/bridge`（`dash` 子命令真实服务启动、`/healthz` 与首页 HTTP 调用）。
- 确切命令：`/tmp/lane-keeper0048-merge-aj-20261219/smoke/run-smoke.sh`（脚本内真实执行 `go build -o ... ./cmd/bridge`，以隔离 HOME/配置启动 `bridge dash -listen 127.0.0.1:18768 ...`，随后真实 `curl /healthz` 与 `curl /`，退出清理进程）。
- 结果原文（脱敏，退出码 `SMOKE_SCRIPT_RC=0`）：

```
BRIDGE_BUILD_RC=0
DASH_PID=12152
HEALTHZ_HTTP=200
{"ok":true}

INDEX_HTTP=200
bridge dash 已启动: http://127.0.0.1:18768/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
DASH_SMOKE_OK healthz=200 index=200
```

冒烟结论：`bridge dash` 真启动成功，`/healthz` 返回 HTTP 200 且 JSON `ok=true`，首页 HTTP 200；脚本退出后已清理进程，无残留监听。

## 推送与远端核对

- 推送范围：仅 `beta` 一次与本报告分支 `fix/merge-bridge-batch-aj-20261219`（同一 HEAD 单次 push），不推 `main`，不强推，不删除源分支。
- 推送前 broker `ls-remote` 确认 `beta=3e8719767f8272d539b041a4833aba5bfd3d2161`（任务基线未前进），报告分支尚不存在。
- 最终远端头以推送后独立 `git ls-remote` 实测及 `lane_notify done` 摘要为准。

## 新问题

无。
