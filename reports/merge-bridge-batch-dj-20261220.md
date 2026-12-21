# Bridge merge lane DJ 结算（DI 报告支 -> beta）

- Lane：`fix/merge-bridge-batch-dj-20261220`；Marker：`MERGE-BRIDGE-BATCH-DJ-DONE`
- 任务：核 `fix/merge-bridge-batch-di-20261220`（`be4647d`，6986 报告）的头/祖先/冒烟节，
  干净合入 bridge `beta` 且只 push 一次；已祖先则 no-op 入清理清单；源支删除尝试结果如实记。
- 隔离目录：`/work/bridge-merge-dj-1448`（唯一后缀，独立 clone，未共享既有 checkout）
- 会话临时目录：`/tmp/bridge-merge-dj-1448`（`TMPDIR`/`GOCACHE`/`GOPATH`/构建产物/日志）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`url.…insteadOf` 将 `github.com`/`cnb.cool` 重写至 broker `code.stickland.top`；
  未匿名直连 GitHub，凭据未入日志/报告）
- 日期：2026-12-20（UTC）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；`hostname` 为 12 位 hex（仅记录，不单独证明沙箱） | PASS |
| workdir 是 git 仓 | `/work/bridge`：`git rev-parse --is-inside-work-tree` = `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*insteadOf'` 含 github/cnb 的 https 与 ssh -> broker | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 104G（≥20G） | PASS |

Gate0 PASS；无 BLOCKED，未走绕行 clone。

## 1. 合前核验（ls-remote 快照）

初始快照：

```text
40f3f0b4e861ffd8bebd183b5c26f117831f6535  refs/heads/beta
be4647d9b31b6b8a2e492b74624f99c7c45f2b63  refs/heads/fix/merge-bridge-batch-di-20261220
```

| 项 | 实测 | 结论 |
|---|---|---|
| 祖先 | 初始 `git merge-base --is-ancestor be4647d origin/beta` rc=1；反向 `origin/beta` 是 `be4647d` 祖先 rc=0 | 非已祖先，需合并 |
| 差异 | `git diff --stat origin/beta..be4647d`：仅 `reports/merge-bridge-batch-di-20261220.md`（+120） | 纯报告 |
| 冲突预判 | `git merge-tree --write-tree origin/beta be4647d` rc=0 | 无冲突 |
| 冒烟节查收 | DI 报告节：8 个关键包 `go test` 全 rc=0；`bridge --help`/`status`/`db migrate` 均 rc=0，综判 PASS | 已查收 |

合前期间其它 lane 继续推进 `beta`（`339da2b` -> `b32dffb` -> `2d31875`）；
每次 push 前都 fetch 并核 `origin/beta` 是否为 HEAD 祖先，非祖先则先把 `origin/beta`
合回本 lane 的 `beta`，避免非 fast-forward 覆盖他人提交。

## 2. 合并

逐次干净合并（无冲突、无跳过）：

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-di-20261220
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-di-20261220.md | 120 ++++++++++++++++++++++++++++++
 1 file changed, 120 insertions(+)
MERGE_RC=0

$ git fetch origin beta && git merge --no-edit origin/beta
Merge remote-tracking branch 'origin/beta' into beta
MERGE_BETA_RC=0
```

最终待推 `beta` 头：`5f105cc4f441e1e16dc33a3e8783fd13437d3b4e`。
（`2d31875` 合入带来 `internal/dashcollect` 等源码变化，已在合后补跑相关测试。）

## 3. 测试与冒烟

说明：lane 期间会话多次迁移，隔离目录/缓存被清后重建；以下结果均为实际运行，
并标注所跑 head。最终 head `5f105cc` 的 CLI 冒烟与关键包复测如下。

关键包测试（`TMPDIR`/`GOCACHE`/`GOPATH` 落会话临时目录）：

```text
# head 4efe512（tree = 339da2b + DI 报告）
$ go test ./cmd/bridge ./internal/dash ./internal/relay ./internal/sched ./internal/lanequeue ./internal/sessionclient -count=1 -timeout 1200s
ok  github.com/stickland1101/bridge/cmd/bridge        153.762s
--- FAIL: TestTwoPassiveDashboardsLeaveStateUntouched (30.40s)
FAIL github.com/stickland1101/bridge/internal/dash     60.241s
ok  github.com/stickland1101/bridge/internal/relay      5.149s
ok  github.com/stickland1101/bridge/internal/sched      6.016s
ok  github.com/stickland1101/bridge/internal/lanequeue 26.958s
ok  github.com/stickland1101/bridge/internal/sessionclient 16.879s

# dash 失败项隔离重跑（同一 head）
$ go test ./internal/dash -run TestTwoPassiveDashboardsLeaveStateUntouched -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dash       6.569s
DASH_RERUN_RC=0
```

`TestTwoPassiveDashboardsLeaveStateUntouched` 首跑失败原因为 `Relay 执行端` 观测源
`stale=true`（`relay-status.json` 过期，缺源不按 0），在整机高负载并发下出现；
隔离重跑通过，且本 lane 合并内容仅新增 `reports/` 文件，与 dash 代码无关。

```text
# head 5f105cc（合入 2d31875 后）
$ go test ./internal/dash -run TestTwoPassiveDashboardsLeaveStateUntouched -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dash       4.553s

$ go test ./internal/sched ./internal/relay ./internal/lanequeue ./internal/sessionclient -count=1 -timeout 900s
ok  github.com/stickland1101/bridge/internal/sched      4.451s
ok  github.com/stickland1101/bridge/internal/relay      3.446s
ok  github.com/stickland1101/bridge/internal/lanequeue 25.618s
ok  github.com/stickland1101/bridge/internal/sessionclient 13.128s

$ go test ./internal/dashcollect -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dashcollect 5.834s

$ go test ./cmd/bridge -run 'TestDashDeploy|TestControlComposeDashTasksUsesEntrypoint|TestDashTasksEntrypoint' -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/cmd/bridge         0.130s
```

冒烟（真构建 + 真启动 CLI + 真迁移临时 SQLite；最终 head `5f105cc`）：

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 主二进制 | `go build -trimpath -o $TMPD/bin/bridge ./cmd/bridge` | `BUILD2_RC=0` | PASS |
| CLI 入口 | `$TMPD/bin/bridge --help` | `HELP2_RC=0`（输出用法/子命令） | PASS |
| CLI 实调用 | `$TMPD/bin/bridge status` | `STATUS2_RC=0`；`no backend config found: …/backends.json` / `status: no backends configured …` | PASS |
| CLI 实调用 | `$TMPD/bin/bridge db migrate -db $TMPDIR/smoke2.db` | `DBMIGRATE2_RC=0`；`migrated: …/smoke2.db` / `schema: 8 (binary 8)` / `status: ok` | PASS |

冒烟综判：**PASS**（真构建 + 真启动 CLI 入口 + 真迁移临时 SQLite，不只 unit/build）。

## 4. push 与源支删除

`beta` 仅 push 一次：

```text
$ git push origin beta
# 传输期间会话迁移，命令回显丢失；事后自核：
$ git ls-remote origin refs/heads/beta
5f105cc4f441e1e16dc33a3e8783fd13437d3b4e  refs/heads/beta
```

远端 `beta` = 本地待推头 `5f105cc`，未二次推送。

源支删除尝试：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---:|---|---|
| `fix/merge-bridge-batch-di-20261220` | 未执行删除 | — | 推 `beta` 后核验时该 ref 已不存在（`ls-remote` 0 行），无需删除 | 0 行 |

**403 清单：无。** 清理清单：`fix/merge-bridge-batch-di-20261220`（已不存在）。

## 5. 新问题

无。合并期间 `beta` 被其它 lane 持续推进，已按“fetch -> 核祖先 -> 先合 `origin/beta`
再推”的方式处理，未覆盖他人提交；未发现 bridge 代码新缺陷，未触发 `lane_notify blocked`。

## 6. 推送本分支

本报告提交在 `fix/merge-bridge-batch-dj-20261220`（基于最终 `beta` `5f105cc`），
推送该分支；`beta` 不再二次推送。

`MERGE-BRIDGE-BATCH-DJ-DONE`
