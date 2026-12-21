# MERGE-BRIDGE-EZ-DONE

- Lane: `fix/merge-bridge-batch-ez-20261221`
- Marker: `MERGE-BRIDGE-EZ-DONE`
- Date: 2026-12-21 (UTC)
- Repo: `bridge` (`stickland1101/bridge.git`)
- Target: `beta` only（未触碰 `main`）

## 1. Gate 0 / 环境

| Item | Evidence | Result |
|---|---|---|
| hostname | `b908265c48b0`（12 位 hex；不是 `hcss-ecs-47d5`，12hex 本身不作为沙箱证据） | 继续核对 /work |
| `/work` | 存在；`/work/bridge` 为有效 git 仓 | PASS |
| disk | `df -h /work` → `108G size / 107G avail` | PASS (>20G) |
| 隔离 worktree | `/work/lane-merge-bridge-batch-ez-20261221-20261221-005130-7441/bridge`（唯一后缀；从 `FETCH_HEAD`=`origin/beta` 建 `fix/merge-bridge-batch-ez-20261221`） | PASS |
| 会话临时目录 | `/tmp/lane-MERGE-BRIDGE-EZ-DONE/` | PASS |
| broker rewrite | `url.https://code.stickland.top/.../github/.insteadOf` 对 `https://github.com/` 与 `git@github.com:` 已存在；origin 即 broker URL；credential helper `!cred-git-helper`；未匿名克隆私仓，未回显凭据 | PASS |

## 2. Pre-merge 核对（ls-remote + ancestry）

`git ls-remote origin`：

- `beta` = `6a15fbbd1ec883e5f2eb3deca3dfb89a9fa98db7`
- 任务列出的三支源分支在远端均**不存在**（`refs/heads/fix/*` 全量核对，无近似名）。

| 源分支 | 远端 head | ancestry 证据 | 动作 |
|---|---|---|---|
| `fix/dash-wiring-guard-20261221` (7371) | 无（已删除） | 本地残留 ref `5a16498`；`git merge-base --is-ancestor 5a16498 beta` → 是；beta 含 `fb1b62e Merge branch 'fix/dash-wiring-guard-20261221' into beta` | **no-op skip**（已合入） |
| `fix/merge-bridge-batch-ey-20261221` report (7379) | 无（已删除） | 无可解析 head：无本地 ref、无 reflog、beta 树中无对应报告 | **skip**（source 不存在，无法核对 ancestry） |
| `fix/dash-relay-pool-measure-20261221` (7352) | 无（已删除） | 先前 EX 报告记录 head `19a78f1`；`git merge-base --is-ancestor 19a78f1 beta` → 是；merge `2529fb8` 亦为 beta 祖先 | **no-op skip**（已合入） |

结论：本批**没有需要合并的源分支**，无 merge commit、无冲突、无代码变更。

## 3. 合并结果

- 基线 `beta` = `6a15fbb`（`origin/beta`，与 ls-remote 一致）。
- 未对三支源分支做任何 merge（两支已祖先，一支不存在）。
- 只在隔离 worktree 中提交本报告；随后将本报告分支合入 `beta` 一次（纯文档），未强推、未改写历史。

## 4. 相关测试（当前树实跑）

确切命令（`env -u BRIDGE_SESSION_TMP`，`GOCACHE` 在隔离目录）：

```text
go build -o $PDIR/bin/bridge ./cmd/bridge
go test ./internal/dash -count=1
go test ./internal/dashcollect -count=1
go test ./internal/sched -count=1
```

结果：

| 命令 | 结果 | rc |
|---|---|---|
| `go build -o $PDIR/bin/bridge ./cmd/bridge` | BUILD_OK | 0 |
| `go test ./internal/dash -count=1` | `ok github.com/stickland1101/bridge/internal/dash 14.397s` | 0 |
| `go test ./internal/dashcollect -count=1` | `ok github.com/stickland1101/bridge/internal/dashcollect 2.459s` | 0 |
| `go test ./internal/sched -count=1` | `ok github.com/stickland1101/bridge/internal/sched 3.234s` | 0 |

## 5. Smoke（真实 `bridge dash` 启动 + HTTP）

- **修改模块**：本批无代码修改（纯报告）；仍对 `cmd/bridge dash` 接线与 `internal/dash` HTTP 路径做真实启动探测。
- **性质**：真实二进制启动 + 真实回环 HTTP 请求，不是 unit/build-only。
- **确切命令**（`$PDIR=/work/lane-merge-bridge-batch-ez-20261221-20261221-005130-7441`，`$W=$PDIR/smoke/probe`，隔离 `HOME=$W/home`，`backends.json={"backends":[{"name":"local","local":true}]}`，端口 34707）：

```bash
env -u BRIDGE_SESSION_TMP HOME=$W/home $PDIR/bin/bridge dash \
  -listen 127.0.0.1:34707 -interval 1 -history 5 -procs 0 -agents=false \
  -state $W/state.jsonl -tasks "" -queue-state ""
curl -fsS "http://127.0.0.1:34707/api/state?full=1" -o $W/state.json
```

- **结果**：`dash` 启动成功（日志 `bridge dash 已启动: http://127.0.0.1:34707/`），`curl_rc=0`，HTTP 200，进程随后正常终止 `dash_rc=0`。
- 返回 JSON 顶层键包含 `backends, relay, sched, session_reconcile, lane_queue, queue, registry` 等；未连接生产 dash，未写生产状态目录。

## 6. 源支删除（attempt）

```text
git push origin --delete fix/dash-wiring-guard-20261221      -> error: remote ref does not exist (rc=1)
git push origin --delete fix/merge-bridge-batch-ey-20261221   -> error: remote ref does not exist (rc=1)
git push origin --delete fix/dash-relay-pool-measure-20261221 -> error: remote ref does not exist (rc=1)
```

无 403（403 list: 无）；三支在尝试前已被删除，未重试、未放宽权限。

## 7. 新问题 / 观察

1. `fix/merge-bridge-batch-ey-20261221`（7379）远端不存在，且本地无 ref/reflog、beta 树中无对应报告，无法核对 ancestry；本次跳过并记录，未猜测 head。
2. 会话迁移导致 `/tmp` 两次被清空（网关中断）；本 lane 将隔离 worktree 与日志放在 `/work/lane-...` 唯一后缀目录以避免重复丢失，未改动共享 checkout 的工作树文件。
3. 无新增仓库代码问题；相关测试与 dash 启动探测均通过。

## 8. Settlement

- branch@head：`fix/merge-bridge-batch-ez-20261221@本报告提交`（远端 head 见推送输出）。
- beta head：lane 起点/源支核对后为 `6a15fbbd1ec883e5f2eb3deca3dfb89a9fa98db7`；本报告分支随后以一次纯文档合并推进 beta，最终 head 见 `git ls-remote origin refs/heads/beta` 与 lane settlement。
- merged sources：无（三支均已在远端删除；两支已确认祖先）。
- 未触碰 `main`。

`MERGE-BRIDGE-EZ-DONE`
