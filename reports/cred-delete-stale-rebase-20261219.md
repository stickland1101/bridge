# cred-delete-stale 分支语义 rebase 到 beta 头 — 结算报告（2026-12-19）

- 任务：6056
- 任务分支：`fix/cred-delete-stale-rebase-20261219`
- 目标标记：`CRED-DELETE-STALE-REBASE-DONE`
- 隔离目录：`/work/bridge-creddel-0648`
- 会话临时目录：`/tmp/bridge-creddel-0648-session`
- 源分支（只读，不改写原头）：`fix/cred-delete-stale-comments-20261218 @ e8057ccfc86f8e818b1ed4aabfb89585d4745099`
- 最终基线：`origin/beta = 4ae72f727e115fff59851bcf926a9890d3ada18a`
  - 开始 `git ls-remote` 实测 `refs/heads/beta = 97257ca92aefd5ba6f30f7d2eb6b2bc911c87c3f`；随后 `git fetch --filter=blob:none` 时 beta 已推进到 `4ae72f727e115fff59851bcf926a9890d3ada18a`，本分支基于最新实测头创建。
- 结论：源支相对现 beta 仅剩 `e8057cc` 一个独有提交，其语义（清理 stale `investigate/*` 注释与 dash refs placeholder）已由 beta 吸收；语义 rebase 后不回放旧逻辑，代码树与 beta 基线一致，相对 beta 仅新增本结算报告。已结算待合。

## 1. Gate0 / 隔离与纪律

- 宿主 `hostname = 8e1c23f3785d`（未把 12 位 hex 单独当作沙箱证明）；正面核对 `/work/bridge` 为真实 git 仓库，`origin` 为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp insteadOf` 实测包含 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`；凭据经 broker credential helper，未匿名直连 GitHub 私仓，日志/报告不含凭据。
- `credential.helper=!cred-git-helper`；租约环境 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、`BRIDGE_CRED_ID=71d8d7fde837`。
- 磁盘：`df -h /work` 可用 107G（> 20G 门槛）。
- 独立 clone：`/work/bridge-creddel-0648`（经 broker URL、`--filter=blob:none`）；未使用共享 checkout，未改动 `/work/bridge`。

## 2. 源支独有语义与冲突逐处判定

- `git merge-base origin/beta origin/fix/cred-delete-stale-comments-20261218` = `0fbf895f38fb312b5a09cb082ab3d2c979f5c72b`。
- `git log origin/beta..origin/fix/cred-delete-stale-comments-20261218` 仅 `e8057cc fix(cred): drop stale investigate/* comments and UI placeholder`。
- `e8057cc` 的 7 行改动目标六文件中 `investigate` 计数均为 0，`internal/dash/page.go` 当前 `credRefs` placeholder 已是 `refs/heads/fix/*, refs/heads/feat/*`，即源语义已完整在 beta 中。
- 干跑 `git cherry-pick -n e8057cc`：`cmd/cred-broker/main.go`、`internal/credbroker/bundle.go`、`capability.go`、`cnb_config_test.go`、`gitrelay.go` 自动合并后与 beta 零差异；唯一文本冲突在 `internal/dash/page.go`。
- 冲突裁决：`internal/dash/page.go` 保留 beta 新逻辑（`credRefs` target placeholder 一致，同时保留 beta 新增的 `credModels` 文案 `models（ai，必填）` 与 `gpt-4o* 或 *`），不回退为源支旧行；其余文件保留 beta 当前实现。已 `git cherry-pick --abort`，未重放旧实现。
- 冲突文件清单对应核验：`cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`、`internal/dash/page.go`、`internal/sched/checkout.go`、`internal/sched/colab.go` 均保留 beta 现有新逻辑，无代码回退。

## 3. 验收：残留 grep 与 PASS_TO_PASS 测试

目标注释/placeholder 残留 grep（基线即 0；无残留故无需改码转绿）：

```
$ cd /work/bridge-creddel-0648
$ rg -n -g '!reports/**' -g '!*.md' \
    -e 'investigate/\*|fix/feat/investigate|refs/heads/investigate/\*' \
    cmd/cred-broker/main.go internal/credbroker/bundle.go \
    internal/credbroker/capability.go internal/credbroker/cnb_config_test.go \
    internal/credbroker/gitrelay.go internal/dash/page.go
TARGET_GREP_RC=1 lines=0
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
id="credModels" placeholder="gpt-4o* 或 *"
```

（仓内其余 `investigate` 命中为拒绝策略测试夹具，不是 stale 注释/placeholder。）

相关测试（最终代码树）：

```
$ cd /work/bridge-creddel-0648
$ GOCACHE=/tmp/bridge-creddel-0648-session/gocache \
  go test ./internal/sched ./cmd/acp-remote ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1
ok  	github.com/stickland1101/bridge/internal/sched	5.301s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	108.341s
ok  	github.com/stickland1101/bridge/internal/credbroker	98.345s
ok  	github.com/stickland1101/bridge/internal/dash	13.314s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
TEST_RC=0
```

## 4. 冒烟节（真构建 + 真启动 + 真 HTTP/unix socket 调用，输出脱敏）

涉及模块：`cmd/cred-broker`（broker data/admin 端点）、`cmd/bridge` + `internal/dash`（dash 页面与健康检查）。

```
$ cd /work/bridge-creddel-0648
$ D=/tmp/bridge-creddel-0648-session/smoke
$ go build -o "$D/bridge" ./cmd/bridge              # BRIDGE_BUILD_RC=0
$ go build -o "$D/cred-broker" ./cmd/cred-broker    # CRED_BROKER_BUILD_RC=0
# 启动 cred-broker: 127.0.0.1:18997 + unix admin socket
$ curl -sS -o "$D/broker-healthz.json" -w 'BROKER_HEALTHZ_HTTP=%{http_code}\n' http://127.0.0.1:18997/healthz
BROKER_HEALTHZ_HTTP=200
{"ok":true}
$ curl -sS --unix-socket "$D/state/admin.sock" -o "$D/broker-admin-healthz.json" -w 'BROKER_ADMIN_HEALTHZ_HTTP=%{http_code}\n' http://localhost/healthz
BROKER_ADMIN_HEALTHZ_HTTP=200
{"ok":true}
$ curl -sS -o "$D/broker-self.json" -w 'BROKER_SELF_HTTP=%{http_code}\n' http://127.0.0.1:18997/v1/capability/self
BROKER_SELF_HTTP=401
{"code":"token-missing","entry":"","hint":"no capability token presented","op":"self","scope":""}
# 启动 bridge dash: 127.0.0.1:18768
$ curl -sS -o "$D/dash-healthz.json" -w 'DASH_HEALTHZ_HTTP=%{http_code}\n' http://127.0.0.1:18768/healthz
DASH_HEALTHZ_HTTP=200
{"ok":true}
$ curl -sS -o "$D/page.html" -w 'DASH_PAGE_HTTP=%{http_code}\n' http://127.0.0.1:18768/
DASH_PAGE_HTTP=200
$ rg -o 'id="credRefs"[^>]*' "$D/page.html" | head -1
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
$ rg -o 'id="credModels"[^>]*' "$D/page.html" | head -1
id="credModels" placeholder="gpt-4o* 或 *"
PAGE_INVESTIGATE_COUNT=0
# 进程已停止清理，无残留监听
```

## 5. 新问题节

无。

## 6. 标记

`CRED-DELETE-STALE-REBASE-DONE`
