# MERGE-BRIDGE-FA-DONE

- Lane: `fix/merge-bridge-batch-fa-20261221`
- Marker: `MERGE-BRIDGE-FA-DONE`
- Date: 2026-12-21 (UTC)
- Repo: `bridge` (`stickland1101/bridge.git`)
- Target: `beta` only（从未触碰 `main`）

## 1. Gate 0 / 环境

| Item | Evidence | Result |
|---|---|---|
| hostname | `bc0f764fe060`（不是 `hcss-ecs-47d5`） | PASS |
| `/work` | 存在（`drwxr-xr-x 19 root root`） | PASS |
| disk | `df -h /work /tmp` → `108G size / 103G avail / 5% used` | PASS (>20G，未拒绝) |
| 隔离 worktree | `/work/bridge-mergefa-20261221011003-45552`（唯一后缀；detached at `origin/beta` = `a303cae`） | PASS |
| 会话临时目录 | `/tmp/lane-mergefa/` | PASS |
| broker rewrite | 全局 config 已有 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`（及 `git@github.com:`）、`credential.helper=!cred-git-helper`；origin 即 broker URL；未匿名访问 GitHub，未回显凭据 | PASS |

## 2. Pre-merge 核对（ls-remote + ancestry）

`git ls-remote origin`（推送前）：

- `beta` = `a303cae9c9fd90c36df05ac8e4e1506ed9095620`（与任务给出的基线 `a303cae` 一致）
- `fix/colab-beta-push403-20261221` = `2b714458d979db228a191564e6c92b9915478b71`（与任务给出的 `@2b71445` 一致）
- `fix/merge-bridge-batch-ez-20261221`（report-only 附件）= `d9c1f0bc63b4d4605e413b6bd41f3cdba11cc817`（与 `@d9c1f0b` 一致）
- `main` = `f3d96344f2c4161f9efa5454f066d4bbc948657c`（只读核对，未使用）

Ancestry：初始 clone 为 shallow，直接 `git merge-base` 为空；执行 `git fetch --unshallow origin`（rc=0）后：

- merge-base(`beta`, source) = `f71f9ec29a75352caf2c5e05992c94081064cec1`
- `beta` 不是 source 的祖先（NO）；source 也不是 `beta` 的祖先（NO）
- `git rev-list --left-right --count beta...source` = `152  4`（source 领先 4 个提交，落后 152）
- source 自 merge-base 起的提交：`1bd5bd4e`（spawn-probe retry）、`f3d96344`（PR #50 merge）、`72ad7fa8`（credbroker beta merge grant cleanup）、`2b714458`（report settle）

Smoke 资产在 source 中存在：`cmd/acp-remote/cred_repo_probe_smoke_test.go`（+156 行）、`scripts/acceptance-spawn-probe-transient-20261221.sh`（+51 行）、`internal/credbroker/merge_cleanup_grant_test.go`（+129 行）。

Report-only 附件：`fix/merge-bridge-batch-ez-20261221@d9c1f0b` 已存在，且 `git merge-base --is-ancestor d9c1f0b beta` → **YES**（已含于 beta 历史，仅报告，不计为代码，也未重复合并）。

## 3. 合并结果

- 在隔离 worktree（detached at `a303cae`）执行：
  `git merge --no-ff --no-commit 2b714458...`
- 输出：`Automatic merge went well; stopped before committing as requested`，`MERGE_RC=0`，**无冲突**。
- 变更文件（staged）：`internal/credbroker/{bundle,capability,gitrelay,store}.go`、`internal/credbroker/merge_cleanup_grant_test.go`、`reports/colab-beta-push403-20261221.md`。
- Merge commit：`ee7c870a2603b7982cbe7becee4bbaf21d4e52e8`
  （`Merge branch 'fix/colab-beta-push403-20261221' into beta`）。

## 4. Post-merge 测试 / Smoke（确切命令与 rc）

隔离环境：`$W=/work/bridge-mergefa-20261221011003-45552`，`$T=/tmp/lane-mergefa`。

| 命令 | 结果 | rc |
|---|---|---|
| `go test ./internal/credbroker` | `ok github.com/stickland1101/bridge/internal/credbroker 51.626s` | 0 |
| `go build -o /tmp/lane-mergefa/bridge ./cmd/bridge` | BUILD_OK（29,165,376 bytes） | 0 |

真实二进制启动探测（不是 unit/build-only）：

```bash
printf 'smoke:smoke\n' > /tmp/lane-mergefa/auth.txt && chmod 600 /tmp/lane-mergefa/auth.txt
printf '{"backends": []}\n' > /tmp/lane-mergefa/backends.json
/tmp/lane-mergefa/bridge dash -listen 127.0.0.1:18765 \
  -auth-file /tmp/lane-mergefa/auth.txt \
  -config /tmp/lane-mergefa/backends.json \
  -state /tmp/lane-mergefa/dash-state.json \
  -queue-state "" -events-file "" -tasks "" &
curl -s -o /tmp/lane-mergefa/dash-index.html -w '%{http_code}' -u smoke:smoke http://127.0.0.1:18765/
curl -s -o /tmp/lane-mergefa/dash-api.json   -w '%{http_code}' -u smoke:smoke http://127.0.0.1:18765/api/state
curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18765/
kill $DPID; wait $DPID
```

结果：`DASH_INDEX_HTTP=200`、`DASH_API_HTTP=200`、`DASH_UNAUTH_HTTP=401`；日志 `bridge dash 已启动: http://127.0.0.1:18765/`；进程正常终止 rc=0。返回 JSON 含 `backends/queue/...`，未连接生产 dash、未写生产状态目录。

## 5. 推送 beta（一次成功推送）

- 推送前再次核对：remote `beta` = `a303cae`（未移动）。
- 第 1 次尝试：`git push origin HEAD:beta` → `error: RPC failed; HTTP 502 ... send-pack: unexpected disconnect`，`PUSH_BETA_RC=1`；随后 `ls-remote` 确认 **beta 未变化**（仍 `a303cae`，无副作用）。
- 第 2 次（唯一一次实际更新）：`git push origin HEAD:beta` →

  ```text
  To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
     a303cae9..ee7c870a  HEAD -> beta
  ```

  `PUSH_BETA_ATTEMPT2_RC=0`；`ls-remote origin refs/heads/beta` = `ee7c870a2603b7982cbe7becee4bbaf21d4e52e8`。
- 未强推、未改写历史；`main` 未触碰。

## 6. 源支删除（attempt）

```text
git push origin --delete fix/colab-beta-push403-20261221
  -> - [deleted] fix/colab-beta-push403-20261221   (rc=0)
```

403 list：**无**。`fix/merge-bridge-batch-ez-20261221`（`d9c1f0b`）为 report-only 附件、已含于 beta 历史，本批未删除（保留报告引用）。

## 7. 新问题 / 观察（New problems）

1. **broker 推送偶发 HTTP 502**：首次 push beta 返回 `HTTP 502` + sideband disconnect（rc=1），但远端 ref 未变化；重试一次即成功。建议关注 broker git relay 的 502 瞬时失败（本次无数据损坏、无强推）。
2. **shallow clone 导致 ancestry 误判风险**：初始 clone 只有深度 1，`merge-base` 为空会看起来像“无共同祖先”；必须 `git fetch --unshallow` 后再判断。本次已 unshallow（rc=0）并得到真实 merge-base `f71f9ec`。
3. **`bridge dash` 无 `-config` 时直接退出**：首次 smoke 尝试在默认路径缺 `backends.json` 时打印 `加载配置 ... 失败` 并退出（curl rc=7 / HTTP 000）；提供最小 `{"backends": []}` 后正常。对纯启动探测来说门槛略高，但不影响 dash 本身。
4. 无新增仓库代码问题；credbroker 单测与真实 dash 启动探测均通过。

## 8. Settlement

- beta head（推送后）：`ee7c870a2603b7982cbe7becee4bbaf21d4e52e8`
- merged source：`fix/colab-beta-push403-20261221@2b71445`（已删除远端分支）
- report-only 附件：`fix/merge-bridge-batch-ez-20261221@d9c1f0b`（已在 beta 历史中）
- 未触碰 `main`。

`MERGE-BRIDGE-FA-DONE`
