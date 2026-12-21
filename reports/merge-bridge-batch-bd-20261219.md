# Bridge beta 合批 BD 结算报告

- 任务分支：`fix/merge-bridge-batch-bd-20261219`
- Marker：`MERGE-BRIDGE-BATCH-BD-DONE`
- Trace：`5ea9c39b`
- 目标：按 ls-remote 基线核对后，将 batch BD 源支合入 `bridge` 的 `beta`；只 push `beta` 一次，不 force、不直推 `main`。
- 源支：
  1. `fix/manifest-healthz-premerge-verify-20261219` @ `3b1de7f85f0b1ccbd9648bc83eccb30b1399240b`（6393 报告）
  2. `fix/relay-detach-rebase-beta-20261219` @ `434bc7af8e26dd72b86503b8f947ac13af81282c`（6368 等价 no-op 报告）

## Gate0

- `hostname=bb6a8bee2929`（12 位 hex，按规则不单独作为沙箱证明）。
- 正面落点条件：
  - `/work` 存在（`drwxr-xr-x`）。
  - `/work/bridge` 存在且 `git rev-parse --is-inside-work-tree=true`，`origin` 为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
  - 隔离 clone 前已核 `/work/bridge` 存在 rewrite：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`；另有 `cnb` rewrite。`credential.helper` 存在（仅核存在，未记录任何凭据值）。
- 磁盘预检：`df -Pk /work` 可用 `109068296 KB`（约 104 GiB，≥20 GiB）。
- 隔离目录：`/work/bridge-merge-bd-20261219-005303-29465`（带唯一后缀，未使用共享 checkout）。
- 会话专属临时目录：`/tmp/lane-merge-bd`（Go cache/tmp、冒烟输出均在此目录）。
- clone 使用 broker rewrite 的 `https://github.com/stickland1101/bridge.git`，未匿名直连 github.com，日志/报告未输出凭据。

## 合并前核验

实时 `git ls-remote` 基线：

```text
65737f22d263830f3bee2408843ae22e5ca938f7	refs/heads/beta
3b1de7f85f0b1ccbd9648bc83eccb30b1399240b	refs/heads/fix/manifest-healthz-premerge-verify-20261219
# refs/heads/fix/relay-detach-rebase-beta-20261219 无输出（远端 ref 不存在）
```

| 源支 | 祖先核验 | 独有提交（合入前） | 冲突预判 | 报告冒烟节查收 | 处置 |
|---|---|---|---|---|---|
| `fix/manifest-healthz-premerge-verify-20261219` @ `3b1de7f` | `merge-base --is-ancestor 3b1de7f origin/beta` rc=1；merge-base=`95b494c` | 1（仅新增 `reports/premerge-manifest-healthz-verify-20261219.md`，113 行纯报告，无代码改动） | `git merge-tree --write-tree origin/beta 3b1de7f` rc=0，tree=`b9436afddde179cf12605147d583b49c01139962`，无冲突 | 已查收：报告第 4 节含 Go 测试与真服务冒烟（cred-broker/dash/credtools，含精确命令与脱敏结果） | `git merge --no-ff` 合入 |
| `fix/relay-detach-rebase-beta-20261219` @ `434bc7a` | 远端分支 ref 不存在；commit 对象在库中且 `merge-base --is-ancestor 434bc7a origin/beta` rc=0；独有提交=0 | 0 | 已祖先 no-op | 报告已在 beta：`reports/relay-detach-rebase-beta-20261219.md` 第 60 行起含 relay detach 真调用冒烟节 | 不重复合入，直接记清理清单 |

## 合入结果

- 使用 `git merge --no-ff 3b1de7f` 合入 `fix/manifest-healthz-premerge-verify-20261219`，无冲突、无强解：
  - merge commit：`432c671a2573a3d6371c01b816ec3f4eda33c918`
  - parents：`65737f22d263830f3bee2408843ae22e5ca938f7` + `3b1de7f85f0b1ccbd9648bc83eccb30b1399240b`
  - diff：仅新增 `reports/premerge-manifest-healthz-verify-20261219.md`（113 insertions）。
- 源支 2 为已祖先 no-op，无新增提交；清理清单记录：`fix/relay-detach-rebase-beta-20261219` @ `434bc7a` 已包含于 beta，远端 ref 不存在，无需合入/删除。
- 合入后、推送前，先把同一状态作为 checkpoint 推本任务分支：`fix/merge-bridge-batch-bd-20261219=432c671a2573a3d6371c01b816ec3f4eda33c918`（未 push beta）。

## 冒烟

三态汇总：`PASS=3（build/test/dash真启动真请求）`、`FAIL=0`、`UNKNOWN=0`；总判定 **PASS**。

| 模块/检查 | 确切命令 | 结果原文（脱敏，含 rc/状态码） | 三态 |
|---|---|---|---|
| 整个 Go 仓构建 | `cd /work/bridge-merge-bd-20261219-005303-29465 && TMPDIR=/tmp/lane-merge-bd/tmp GOCACHE=/tmp/lane-merge-bd/gocache GOMODCACHE=/tmp/go/pkg/mod go build ./...` | 无输出，`BUILD_RC=0` | PASS |
| `cmd/bridge` + `internal/dash` 测试 | `go test -count=1 ./cmd/bridge ./internal/dash`（同上隔离 env） | `ok github.com/stickland1101/bridge/cmd/bridge 38.229s`；`ok github.com/stickland1101/bridge/internal/dash 14.405s`；`TEST_RC=0` | PASS |
| `cmd/bridge dash` + `internal/dash` 真启动/接口真调用 | `go build -o /tmp/lane-merge-bd/bin/bridge ./cmd/bridge`（rc=0）；`HOME=/tmp/lane-merge-bd/smoke/dashhome /tmp/lane-merge-bd/bin/bridge dash -listen 127.0.0.1:57471 -interval 1 -history 5 -config /tmp/lane-merge-bd/smoke/backends.json -agents=false ...`（数据/队列/DB/relay 等可选路径 flag 置空，`backends.json={"backends":[]}`）；随后 `curl` 请求 `/healthz`、`/healthz/`、`/dash/healthz`、`/dash/healthz/`、`/api/state?full=1`、`/` | 启动输出：`bridge dash 已启动: http://127.0.0.1:57471/ 采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`/healthz`、`/healthz/`、`/dash/healthz`、`/dash/healthz/` 均 `HTTP=200 Content-Type: application/json; charset=utf-8`，body=`{"ok":true}`（12 bytes）；`/api/state?full=1` `HTTP=200 application/json; charset=utf-8`，20043 bytes，body 前缀 `{"ts":...,"rev":1,"version":"vdev","backends":[],"queue":{"available":false,...}}`；`/` `HTTP=200 text/html; charset=utf-8`，`<!doctype html>`；进程清理 `DASH_RC=0` | PASS |

说明：本次合入的源支 1 仅新增 Markdown 报告，无生产代码改动；仍按任务要求对合入后 beta 执行 build/test 与 dash 真启动真请求冒烟。

## 推送、删源支与保护范围

- `beta` 仅 push 一次（普通快进，无 force）：`65737f2..432c671  HEAD -> beta`，`BETA_PUSH_RC=0`。
- 推送后 `git ls-remote` 自核：`beta=432c671a2573a3d6371c01b816ec3f4eda33c918`。
- 合后删源支（单次尝试，不重试）：
  - `fix/manifest-healthz-premerge-verify-20261219`：`git push origin --delete` rc=0，回执 `- [deleted] fix/manifest-healthz-premerge-verify-20261219`；随后 ls-remote 该 ref 已无输出。
  - `fix/relay-detach-rebase-beta-20261219`：无操作清理清单（合入前 ls-remote 即无该 ref；commit `434bc7a` 已为 beta 祖先，无远端分支可删/无需强删）。
- 本报告提交只推任务分支 `fix/merge-bridge-batch-bd-20261219`，不改变 beta（beta 保持 `432c671`）；未推 `main`、未 force、未部署/重启、未改控制面配置。

## 新问题

无。

`MERGE-BRIDGE-BATCH-BD-DONE`
