# sync 跳过不可读条目 — 合并刀（fix/sync-skip-unreadable-20261203 → main）

- 日期：2026-12-03
- 仓库：`stickland1101/bridge`
- 基线：`origin/main` @ **66d4fee**（开工 `ls-remote` 核到 66d4fee，push 前复核仍为 66d4fee）
- 修复分支：`fix/sync-skip-unreadable-20261203`
  - 交接头（conv2614 DONE）：**699ff4f**
  - rebase 后头：**8284a02**（3 个提交重放，无冲突）
- 检查点（先推自证远端绑定）：`699ff4f` → `refs/heads/merge/syncskip-20261203`，
  `ls-remote` 回读 = 699ff4fd94c6f7429b4a3dfdfe7932c0062952b9
- 本轮独占克隆：`/work/bridge-syncskip-merge-de8135`
  （`--filter=tree:0 --no-checkout --sparse`，credential 走 `/work/credstage/.git-credentials`）
- merge commit：**9612f4c**
- 部署：**未部署**（按要求，部署车次统一发车；未拉镜像、未动线上）

## 0. 结论

| 项 | 结果 |
| --- | --- |
| rebase 到 main 66d4fee | 通过，0 冲突；空检查点提交 c13fcfa 被 rebase 自动丢弃（`--empty=drop`），净重放 3 提交 |
| 全量 `go test ./...` | **47 包 ok / 0 FAIL**，exit 0 |
| 与基线同集 | 包集合与基线（66d4fee 工作树实测）**逐行 diff 为空** |
| `go vet ./...` | 0 输出，exit 0 |
| 合入 main + push | 完成（9612f4c → main） |
| 新增 FAIL | 0 |

## 1. rebase

```
git checkout -B fix/sync-skip-unreadable-20261203 699ff4f
git rebase origin/main        # = 66d4fee
Successfully rebased and updated refs/heads/fix/sync-skip-unreadable-20261203.
```

重放后分支头：

```
8284a02 docs(test): clarify unreadable helper is not used by push walk
2da6982 fix(sync): skip unreadable, non-regular and systemd-private entries during workspace push
d557961 test(archive): reproduce 20261203 sync abort on unreadable/systemd-private (red)
66d4fee docs(reports): L5R5 项4 合并刀 r2 复核（main 已在位 @4e8cb88；…）
```

改动面（vs 66d4fee）：

```
 cmd/acp-remote/main.go                   |  31 ++++++-
 internal/archive/sync_skip_test.go       | 144 +++++++++++++++++++++++++++++++
 internal/archive/tar.go                  | 104 +++++++++++++++++++++-
 internal/archive/unreadable_test.go      |   6 +-
 internal/archive/workspace_manifest.go   |  47 ++++++----
 internal/client/client.go                |  23 ++++-
 internal/client/push_stream_skip_test.go |  64 ++++++++++++++
 reports/sync-skip-unreadable-20261203.md | 110 +++++++++++++++++++++++
 8 files changed, 498 insertions(+), 31 deletions(-)
```

说明：交接头 699ff4f 上的空检查点提交 `c13fcfa`（`checkpoint: sync skip unreadable worktree @main 4e8cb88`）
仅为远端绑定自证，已在 rebase 中按空提交默认策略丢弃，不入 main 历史。

## 2. 全量对账（47 包口径）

基线（独立 worktree `/tmp/baseline-main` @66d4fee，同一 `GOCACHE`/`GOPATH`）：

```
go test ./...   → exit 0 ; ok 行 47 ; FAIL 行 0
```

修复分支（8284a02，rebase 后）：

```
go test ./...   → exit 0 ; ok 行 47 ; FAIL 行 0
go vet ./...    → exit 0 ; 输出 0 行
```

包集合对账（`grep '^ok' | awk '{print $2}' | sort`）：

```
diff /tmp/pkgs_baseline_ok.txt /tmp/pkgs_branch_ok.txt   → 空（IDENTICAL SET）
```

47 包清单（与基线一致）：

```
cmd/a2a-server  cmd/acp-remote  cmd/bridge  cmd/wscheck
internal/a2a  internal/a2aacp  internal/a2aserver  internal/agentenv  internal/agents
internal/archive  internal/artifact  internal/auth  internal/client  internal/config
internal/dash  internal/dispatch  internal/execstate  internal/executor  internal/logx
internal/mcpbridge  internal/mcpregistry  internal/metrics  internal/mode  internal/pathmap
internal/pathrewrite  internal/piauth  internal/placement  internal/preflight  internal/procsample
internal/procutil  internal/proto  internal/relay  internal/relayctl  internal/router
internal/sched  internal/server  internal/session  internal/sessionclient  internal/sessionfile
internal/sessionlog  internal/skills  internal/sysprobe  internal/tasklog  internal/taskqueue
internal/tunnel  internal/v1ref  test/a2a
```

（`test/a2a/cmd/golden`、`test/a2a/harness`、`test/a2a/stub`、`test/a2a/stubserver` 为 `[no test files]`，不计入 47。）

## 3. 合入与自证

```
git checkout -B main origin/main           # 66d4fee
git merge --no-ff fix/sync-skip-unreadable-20261203
 → 9612f4c merge: sync 跳过不可读/非常规/systemd-private 条目
            （fix/sync-skip-unreadable-20261203 @8284a02，全量 47 包绿，未部署）
```

- merge commit 树 = 分支头树：两者均为 `f30b848`，`git diff fix/... 9612f4c` 为空
  ⇒ 全量测试所跑代码树与 main 落点树**同一 tree**，无需重跑。
- push 前 `ls-remote origin main` 复核 = 66d4fee，属快进式合并（无他人并发推进）。
- 本报告随 main 一并 push（`reports/sync-skip-unreadable-merge-20261203.md`）。
- 检查点分支 `merge/syncskip-20261203`（699ff4f）保留在远端作为绑定凭证。

## 4. 边界

- 未部署、未动线上、未发任何车次。
- 未改动 47 包之外的构建/CI 配置。
