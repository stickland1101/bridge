# cred-delete-stale 分支语义 rebase² 到 beta 头 — 结算报告（2026-12-18）

- 任务分支：`fix/cred-delete-stale-rebase2-20261218`
- 目标标记：`CRED-DELETE-STALE-REBASE2-DONE`
- 最终基线：`origin/beta = 2ae95e62412cdad01719472f4aff4d82edf8135d`（6167 批 AC 后；执行前已 `ls-remote` 核对）
- 源分支（只读，不改写原头）：`fix/cred-delete-stale-comments-20261218 @ e8057ccfc86f8e818b1ed4aabfb89585d4745099`
- 结论：源支 3 个非合并提交均已被 beta 以等价/演进实现吸收；语义 rebase 后不重放旧实现，保留 beta 现有新逻辑，分支相对 beta 仅新增本结算报告。

## 1. Gate0 / 隔离与环境

- hostname `3d046ec2cb49`（未单独作为沙箱证明；正面核对 `/work/bridge` 为真实 git 仓库：`git rev-parse --show-toplevel = /work/bridge`，`git status` 正常）。
- 全局 `credential.helper = !cred-git-helper`，且 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`；未匿名 clone 私仓。
- `df -h /work /tmp`：可用 105G（> 20G）。
- 隔离目录：`/work/bridge-lane-cred-del-stale-rebase2-20261218`（经 broker URL 独立 clone，未用共享 checkout）；会话临时目录：`/tmp/lane-cred-delete-stale-rebase2-20261218`；未改动共享 `/work/bridge`。

## 2. 源支提交吸收核验与冲突语义裁决

| 源提交 | 判定 | beta 证据 | 处理 |
|---|---|---|---|
| `688dd26 fix(sched): expire stale checkout quarantine with read-only reprobe` | 已吸收并演进 | `2484081`（同主题；beta 已有 `CheckoutUntil` / `CheckoutQuarantineExpired` / `CheckoutQuarantineExpiredFor(h, instanceID, repo, now)` / `RenewCheckoutQuarantineFor` 等 instance+repo 粒度实现） | no-op，不回放旧实现 |
| `4bd8e33 fix(acp-remote): wait for no-alt migration and surface structured blocked` | 已吸收并演进 | `683b616`（同主题：no-alt 有界等待/退避、结构化 blocked、lane inbox）+ `13388fc`（跨 deadline 保留具体 no-alt reason） | no-op，不回放旧实现 |
| `e8057cc fix(cred): drop stale investigate/* comments and UI placeholder` | 已吸收 | `87086c5`（同 6 文件 7 行改动，且已为 beta 祖先） | no-op；beta 当前六文件 `investigate` 计数为 0 |

### 逐冲突文件语义裁决（保留 beta 新逻辑 + 原意图）

1. `cmd/acp-remote/main.go`：源支的 checkout quarantine 过期只读复探接线已被 beta `2484081` 吸收，且 beta 后续还叠加了 dispatch capability repo probe、decision log 等新逻辑；保留 beta 当前版本，源意图不丢。
2. `internal/sched/checkout.go`、`internal/sched/colab.go`：保留 beta 当前 TTL + 只读复探清除/续期、instance+repo 隔离记录与保留 reason/since、不触碰 cooldown/capability 的实现；源支早期单字段变体不覆盖 beta。
3. `cmd/acp-remote/migrate.go`：保留 beta 当前 no-alt 等待/退避、结构化 blocked 与 `13388fc` deadline 保留 reason 逻辑；源支早期实现已被 `683b616 + 13388fc` 覆盖。
4. `internal/dash/page.go` 与 credbroker 注释文件：保留 beta 当前 `refs/heads/fix/*, refs/heads/feat/*` placeholder（与源支目标一致，页面无 `investigate/*`）。
5. 其余源支文件（quarantine/no-alt 测试与 inbox 等）在 beta 中均已有等价实现，不重放以免倒退。

## 3. 验收：相关测试（最终代码树，`rc=0`）

```
$ cd /work/bridge-lane-cred-del-stale-rebase2-20261218 && \
  go test ./internal/sched ./cmd/acp-remote ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1
ok   github.com/stickland1101/bridge/internal/sched       3.540s
ok   github.com/stickland1101/bridge/cmd/acp-remote       83.240s
ok   github.com/stickland1101/bridge/internal/credbroker  41.437s
ok   github.com/stickland1101/bridge/internal/dash        13.138s
?    github.com/stickland1101/bridge/cmd/cred-broker     [no test files]
rc=0
```

## 4. 冒烟节（真构建 + bridge 真启动 HTTP 探活，输出已脱敏）

修改/关注模块：`cmd/bridge`（含 `internal/dash` 页面）、`cmd/cred-broker`。真执行命令：

```
$ cd /work/bridge-lane-cred-del-stale-rebase2-20261218
$ D=/tmp/lane-cred-delete-stale-rebase2-20261218/smoke
$ go build -o "$D/bridge" ./cmd/bridge
$ go build -o "$D/cred-broker" ./cmd/cred-broker
BUILD_RC=0
$ "$D/cred-broker" --help
Usage of /tmp/lane-cred-delete-stale-rebase2-20261218/smoke/cred-broker:
  -admin-socket string ...
CRED_BROKER_HELP_RC=0
$ mkdir -p "$D/home/.config/bridge" "$D/tmp"
$ printf '%s\n' '{"backends":[]}' > "$D/home/.config/bridge/backends.json" && chmod 600 "$D/home/.config/bridge/backends.json"
$ HOME="$D/home" TMPDIR="$D/tmp" "$D/bridge" dash \
    -listen 127.0.0.1:18766 -state '' -queue-state '' -events-file '' \
    -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -sched '' \
    -leases '' -agents=false >"$D/dash.log" 2>&1 &
$ curl -fsS http://127.0.0.1:18766/ -o "$D/page.html"
DASH_STARTED=1
bridge dash 已启动: http://127.0.0.1:18766/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
$ curl -sS -o "$D/healthz.json" -w 'HEALTHZ_HTTP=%{http_code}\n' http://127.0.0.1:18766/healthz
HEALTHZ_HTTP=200
{"ok":true}
$ rg -o 'id="credRefs"[^>]*' "$D/page.html" | head -1
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
PAGE_INVESTIGATE_COUNT=0
PAGE_BYTES=247419
```

- 首次以空 HOME 启动因缺少 `~/.config/bridge/backends.json` 退出（冒烟夹具问题）；补最小 `{"backends":[]}` 后真实启动成功并探活 200 `{"ok":true}`。
- 进程已停止清理，无残留监听。

## 5. 新问题节

无。

## 6. 标记

`CRED-DELETE-STALE-REBASE2-DONE`
