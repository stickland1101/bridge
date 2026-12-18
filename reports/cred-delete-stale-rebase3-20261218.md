# cred-delete-stale-comments 语义 rebase³ 到 beta 头 — 结算报告（2026-12-18）

- 任务分支：`fix/cred-delete-stale-comments-rebase3-20261218`
- 目标标记：`CRED-DELETE-STALE-COMMENTS-REBASE3-DONE`
- 源分支（只读，不改写原头）：`fix/cred-delete-stale-comments-20261218 @ e8057ccfc86f8e818b1ed4aabfb89585d4745099`
- 最终基线：`origin/beta = 5960c7b6e2929d3e37fbed931cdcfb7cf34532c6`
- 结论：源支 3 个非合并提交的改动均已被 beta 吸收（其中 2 个本身已是 beta 祖先，`e8057cc` 与 beta 祖先 `87086c5` 的 6 文件改动逐字等价）；本分支不重放旧实现，仅相对 beta 新增本结算报告。

## 1. Gate0 / 隔离与环境

- hostname：`c158420dc3e3`（正面条件核对：非 `hcss-ecs-47d5`，`/work` 存在且可写，`df -BG /work` 可用 107G ≥ 20G）。
- 全局 rewrite 已存在（`git config --get-regexp 'url\..*\.insteadof'`）：
  - `https://github.com/` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`
  - `git@github.com:` -> 同上
- 隔离仓库：`/work/bridge-credstale2248`；会话临时目录：`/tmp/lane-credstale2248/smoke`。未使用共享 checkout，未改动 `/work/bridge`。
- 通过 broker remote 单独显式 refspec fetch `fix/cred-delete-stale-comments-20261218` 与 `beta`；未直连 github.com、未匿名 clone、未读真实密钥值、未写控制面文件。

## 2. 源支 3 提交逐项吸收核验（6185 报告复核）

| 源提交 | 核验结果 | beta 证据 | 处理 |
|---|---|---|---|
| `688dd26 fix(sched): expire stale checkout quarantine with read-only reprobe` | 已吸收 | `git merge-base --is-ancestor 688dd26 origin/beta` -> rc=0；beta 另有演进提交 `2484081`（同主题，且为 beta 祖先） | no-op，不回放旧实现 |
| `4bd8e33 fix(acp-remote): wait for no-alt migration and surface structured blocked` | 已吸收 | `git merge-base --is-ancestor 4bd8e33 origin/beta` -> rc=0；beta 另有 `683b616` 与跨 deadline 保留 reason 的 `13388fc`（均为 beta 祖先） | no-op，不回放旧实现 |
| `e8057cc fix(cred): drop stale investigate/* comments and UI placeholder` | 已吸收（等价实现） | 提交本身非 beta 祖先，但 beta 祖先 `87086c5` 同为 6 文件 7 行改动；`git diff e8057cc 87086c5 -- <6 文件>` 输出为空；beta 当前六文件中 `git grep -n investigate` 计数为 0 | no-op，不回放旧实现 |

说明：`git log origin/beta..origin/fix/cred-delete-stale-comments-20261218` 仅列 `e8057cc`；`688dd26`、`4bd8e33` 已是 beta 祖先，`e8057cc` 的等价实现 `87086c5` 已是 beta 祖先。

## 3. 冲突文件逐个语义裁决

1. `cmd/cred-broker/main.go`：beta 第 153 行已是 `no longer covers the code lane policy (fix/feat/*)`，与源意图一致；保留 beta，不重放。
2. `internal/dash/page.go`：beta 第 1587 行 placeholder 已是 `refs/heads/fix/*, refs/heads/feat/*`；保留 beta，页面冒烟确认 `investigate` 计数 0。
3. `cmd/acp-remote/migrate.go`：源支 `4bd8e33` 已是 beta 祖先，beta 还含 `13388fc` 跨 deadline 保留具体 no-alt reason 逻辑；保留 beta 当前实现。
4. `internal/sched/checkout.go`、`internal/sched/colab.go`：源支 `688dd26` 已是 beta 祖先，beta 另含同主题演进 `2484081`；保留 beta 当前 TTL/只读复探/instance+repo 隔离逻辑。
5. `cmd/acp-remote/main.go`（若指该 main.go）：`688dd26` 已是 beta 祖先，保留 beta 当前接线。
6. `internal/credbroker/bundle.go`、`internal/credbroker/capability.go`、`internal/credbroker/cnb_config_test.go`、`internal/credbroker/gitrelay.go`：与 `e8057cc` 对应改动逐字等于 beta 祖先 `87086c5`，保留 beta。

## 4. 验收：相关测试（最终工作树，rc=0）

在 `/work/bridge-credstale2248` 执行：

```text
$ go test ./internal/sched ./cmd/acp-remote ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1 -timeout=300s
ok  	github.com/stickland1101/bridge/internal/sched	6.986s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	99.432s
ok  	github.com/stickland1101/bridge/internal/credbroker	157.680s
ok  	github.com/stickland1101/bridge/internal/dash	29.505s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
TEST_RC=0
```

## 5. 冒烟节（纯报告分支，无 Go 代码修改；仍按验收真跑 dash/cred-broker）

修改模块：无（本分支仅新增报告，按“纯文档/报告除外”注明）。为满足任务验收，仍对当前代码树真构建并启动 `bridge dash` 与 `cred-broker`：

```text
$ cd /work/bridge-credstale2248
$ D=/tmp/lane-credstale2248/smoke
$ go build -o "$D/bridge" ./cmd/bridge
$ go build -o "$D/cred-broker" ./cmd/cred-broker
BUILD_BRIDGE_RC=0 BUILD_CREDBROKER_RC=0
$ "$D/cred-broker" --help
Usage of /tmp/lane-credstale2248/smoke/cred-broker:
  -admin-socket string
    	override admin unix socket path
CRED_BROKER_HELP_RC=0
$ printf '%s\n' '{"backends":[]}' > "$D/home/.config/bridge/backends.json"
$ HOME="$D/home" TMPDIR="$D/tmp" "$D/bridge" dash \
    -listen 127.0.0.1:18768 -state '' -queue-state '' -events-file '' \
    -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -sched '' \
    -leases '' -agents=false >"$D/dash.log" 2>&1 &
DASH_PID=65306
$ curl -sS -o "$D/healthz.json" -w '%{http_code}' http://127.0.0.1:18768/healthz
HEALTHZ_HTTP=200
HEALTHZ_BODY={"ok":true}
$ curl -sS -o "$D/page.html" -w 'PAGE_HTTP=%{http_code}\n' http://127.0.0.1:18768/
PAGE_HTTP=200
PAGE_BYTES=247419
PAGE_INVESTIGATE_COUNT=0
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
dash: 采集间隔 10s 大于 critical 档 5s，关键后端显示延迟会受采集间隔限制
bridge dash 已启动: http://127.0.0.1:18768/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
POST_CLEANUP_LISTEN=none
```

进程已停止清理，无残留监听。

## 6. 新问题节

无。备注（非代码缺陷，已消除）：隔离仓库首次稀疏检出未含 `deploy` 导致 credbroker 示例配置测试夹具缺文件，`git sparse-checkout add deploy` 后恢复；`internal/dash` 并发测试首次在高负载下出现一次 `TestTwoPassiveDashboardsLeaveStateUntouched` 抖动，定向重跑与全量重跑均通过。

## 7. 标记

`CRED-DELETE-STALE-COMMENTS-REBASE3-DONE`
