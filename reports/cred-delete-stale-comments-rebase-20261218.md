# cred-delete-stale-comments 分支语义 rebase 到 beta 头 — 结算报告（2026-12-18）

- 任务分支：`fix/cred-delete-stale-comments-rebase-20261218`
- 目标标记：`CRED-DELETE-STALE-COMMENTS-REBASE-DONE`
- 最终基线：`origin/beta = 65208da21688f136c16b04a421bf3e0fc0005288`（执行前/推送前均 `git ls-remote` 核对）
- 源分支（只读，不改写原头）：`fix/cred-delete-stale-comments-20261218 @ e8057ccfc86f8e818b1ed4aabfb89585d4745099`
- 结论：源支 3 个非合并提交均已被 beta 以等价/演进实现吸收；语义 rebase 后不重放旧实现，保留 beta 现有新逻辑，分支相对 beta 仅新增本结算报告（no-op 报告支）。

## 1. Gate0 / 隔离与环境

- 当前沙箱 hostname `8b6c0c0cbb27`（12 位 hex 不单独作为沙箱证明）；正面核验 `/work/bridge` 为真实 git 仓库（`git rev-parse --show-toplevel = /work/bridge`），`origin` 经全局 `/tmp/.gitconfig` 的 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:` 指向 capability broker，凭据 helper 为 `!cred-git-helper`，未匿名直连 GitHub 私仓。
- `df -h /work /tmp`：overlay 可用 107G（>=20G）。
- 隔离目录：`/work/bridge-creddelc-2148`（经 broker URL 以 `--filter=blob:none` 独立 clone，未用共享 checkout、未整读大文件/报告）；会话临时目录：`/tmp/lane-cred-delete-stale-comments-rebase-20261218`；未改动共享 `/work/bridge`。
- 会话迁移说明：迁移前旧主机上的隔离 clone 与未完成测试进程在该主机不可见，已按同一配方在当前主机重建隔离 clone 并重新完成全部核验/测试/冒烟；无共享分支或 beta 写入受影响。

## 2. 源支提交吸收核验与冲突语义裁决

源支非合并提交（基线对比 `origin/beta..fix/cred-delete-stale-comments-20261218`）逐项：

| 源提交 | 判定 | beta 证据 | 处理 |
|---|---|---|---|
| `688dd26 fix(sched): expire stale checkout quarantine with read-only reprobe` | 已吸收并演进 | beta 已在 `2484081` 合入同主题，并演进为 instance+repo 粒度：`internal/sched/checkout.go` 的 `CheckoutQuarantineExpiredFor(h, instanceID, repo, now)` / `RenewCheckoutQuarantineFor(backend, instanceID, path, now)` 及 `cmd/acp-remote/main.go` 只读复探接线 | no-op，不回放旧实现 |
| `4bd8e33 fix(acp-remote): wait for no-alt migration and surface structured blocked` | 已吸收并演进 | beta 已在 `683b616` 合入 no-alt 有界等待/退避、结构化 blocked，并由 `13388fc` 补齐跨 deadline 保留具体 no-alt reason（`cmd/acp-remote/migrate.go` 现有 reason 处理） | no-op，不回放旧实现 |
| `e8057cc fix(cred): drop stale investigate/* comments and UI placeholder` | 已吸收 | beta 已含 `87086c5` / `afccbbf`；当前 beta 六个目标文件中 `investigate` 计数均为 0，`internal/dash/page.go` 的 `credRefs` placeholder 为 `refs/heads/fix/*, refs/heads/feat/*` | no-op；页面与注释已是目标状态 |

- 辅助核验：前次同族语义分析基线 `2ae95e6` 是当前 `origin/beta=65208da` 的祖先（`git merge-base --is-ancestor` rc=0），源支头仍为 `e8057cc`；当前 beta 保留并叠加了后续新逻辑。
- 合并提交 `aafccf6`（PR #32）/`0fbf895`（PR #33）只是把上述已吸收提交带入源支历史，无额外独立改动，不重放。

### 逐冲突文件语义裁决（保留 beta 新逻辑 + 原意图）

1. `cmd/acp-remote/main.go`：源支 checkout quarantine 过期只读复探接线已由 beta 吸收且演进为 instance+repo 判定与后续 dispatch capability probe 逻辑；保留 beta。
2. `internal/sched/checkout.go`、`internal/sched/colab.go`：保留 beta 当前 TTL + 只读复探清除/续期、instance+repo 隔离记录及 reason/since 保留、不触碰 cooldown/capability 的实现；不覆盖为源支早期单字段变体。
3. `cmd/acp-remote/migrate.go`：保留 beta 当前 no-alt 等待/退避、结构化 blocked 与跨 deadline 保留 reason 逻辑。
4. `internal/dash/page.go` 与 credbroker 注释文件（`cmd/cred-broker/main.go`、`internal/credbroker/bundle.go`、`internal/credbroker/capability.go`、`internal/credbroker/cnb_config_test.go`、`internal/credbroker/gitrelay.go`）：保留 beta 当前 `fix/*, feat/*` 注释/placeholder，页面无 `investigate/*`。
5. 其余源支测试/夹具在 beta 中均已有等价实现，不重放以免倒退。

## 3. 验收：相关测试（最终代码树）

- 首轮聚合命令在 420s 工具超时前已输出前两个包通过（`internal/sched` 3.787s、`cmd/acp-remote` 100.648s）；随后对其余包补跑完成，rc=0。

```
$ cd /work/bridge-creddelc-2148
$ go test ./internal/sched ./cmd/acp-remote ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1
ok  	github.com/stickland1101/bridge/internal/sched	3.787s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	100.648s
[首轮命令因工具 420s 超时在后续包完成前中断]
$ go test ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	141.350s
ok  	github.com/stickland1101/bridge/internal/dash	29.268s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
GO_TEST_REST_RC=0
```

## 4. 冒烟节（真构建 + bridge dash 真启动 HTTP 探活，输出已脱敏）

修改/关注模块：`cmd/bridge`（含 `internal/dash` 页面）、`cmd/cred-broker`。确切命令与结果原文：

```
$ cd /work/bridge-creddelc-2148
$ D=/tmp/lane-cred-delete-stale-comments-rebase-20261218/smoke
$ go build -o "$D/bridge" ./cmd/bridge
$ go build -o "$D/cred-broker" ./cmd/cred-broker
BRIDGE_BUILD_RC=0 BROKER_BUILD_RC=0 BROKER_HELP_RC=0
Usage of /tmp/lane-cred-delete-stale-comments-rebase-20261218/smoke/cred-broker:
  -admin-socket string
$ mkdir -p "$D/home/.config/bridge" "$D/tmp"
$ printf '%s\n' '{"backends":[]}' > "$D/home/.config/bridge/backends.json" && chmod 600 "$D/home/.config/bridge/backends.json"
$ HOME="$D/home" TMPDIR="$D/tmp" "$D/bridge" dash \
    -listen 127.0.0.1:18767 -state '' -queue-state '' -events-file '' \
    -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -sched '' \
    -leases '' -agents=false >"$D/dash.log" 2>&1 &
DASH_PID=33322 DASH_STARTED=1 ROOT_HTTP=200
dash: 采集间隔 10s 大于 critical 档 5s，关键后端显示延迟会受采集间隔限制
bridge dash 已启动: http://127.0.0.1:18767/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
$ curl -sS -o "$D/healthz.json" -w 'HEALTHZ_HTTP=%{http_code}\n' http://127.0.0.1:18767/healthz
HEALTHZ_HTTP=200
{"ok":true}
$ grep -o 'id="credRefs"[^>]*' "$D/page.html" | head -1
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
$ grep -o -i 'investigate' "$D/page.html" | wc -l
PAGE_INVESTIGATE_COUNT=0
PAGE_BYTES=247419
DASH_STOPPED=1
```

- `/` 与 `/healthz` 均 HTTP 200，healthz 返回 `{"ok":true}`；页面 `credRefs` placeholder 正确为 `refs/heads/fix/*, refs/heads/feat/*`，`investigate` 计数 0；进程已停止清理，无残留监听。

## 5. 新问题节

无。

## 6. 标记

`CRED-DELETE-STALE-COMMENTS-REBASE-DONE`
