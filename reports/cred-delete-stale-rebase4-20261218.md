# cred-delete-stale 分支语义 rebase⁴ 到 beta 头 — 结算报告（2026-12-18）

- 任务：6056
- 任务分支：`fix/cred-delete-stale-rebase4-20261218`
- 目标标记：`CRED-DELETE-STALE-REBASE4-DONE`
- 最终基线：`origin/beta = 5decf0ccbc7b4863cb30096991280e171be71f92`（执行前 `git ls-remote` 实测）
- 源分支（只读，不改写原头）：`fix/cred-delete-stale-comments-20261218 @ e8057ccfc86f8e818b1ed4aabfb89585d4745099`
- 结论：源支非合并提交均已由 beta 以同提交/等价实现吸收；语义 rebase 后不回放旧逻辑，代码树与 beta 基线一致，相对 beta 仅新增本结算报告。

## 1. Gate0 / 隔离与纪律

- 宿主 hostname `d753b7a0ac2f`（未把 12 位 hex 当沙箱证明）；正面核对 `/work/bridge` 为真实 git 仓库（`git rev-parse --show-toplevel = /work/bridge`、`git status` 正常）。
- `git config -l` 实测：`credential.helper=!cred-git-helper`，`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`；`origin` 为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；capability 由 broker 凭据助手绑定目标仓，未匿名直连 GitHub。
- 磁盘：`df -h /work /tmp` 可用 105G（> 20G 门槛）。
- 隔离 clone：`/work/bridge-cred-delete-stale-rebase4-keeper2333`（经 broker URL 独立克隆）；会话临时目录：`/tmp/cred-delete-stale-rebase4-keeper2333-22977`；未改动共享 checkout `/work/bridge`。

## 2. 源提交吸收核验

- 源支 tip `e8057cc` 之前的 `688dd26`（checkout quarantine stale 复探）、`4bd8e33`（no-alt migration 等待/结构化 blocked）已分别经 PR #32/#33 进入 beta 祖先，`git merge-base --is-ancestor` 均为真，无需重放。
- `e8057cc` 的 6 文件 7 行改动已由 beta 内 `87086c5` 完整吸收（同内容、已是 beta 祖先）；beta 六个文件当前已无 stale `investigate/*` 文案。
- 尝试仅 cherry-pick `e8057cc` 做语义校验：5 个文件自动合并后与 beta 零差异，唯一文本冲突在 `internal/dash/page.go`。

## 3. 冲突处置逐文件（保留 beta 新逻辑，不回带旧逻辑）

| 文件 | 处置 | 说明 |
|---|---|---|
| `cmd/cred-broker/main.go` | 保留 beta | beta `87086c5` 已把入口 ref-policy 注释改为 `fix/feat/*`；无旧文案回带。 |
| `cmd/acp-remote/migrate.go` | 保留 beta | 不回放源支旧实现；beta 保留 no-alt 有界等待/退避、结构化 blocked、跨 deadline 保留具体 no-alt reason 等后续新逻辑。 |
| `internal/dash/page.go` | 解冲突保留 beta | 冲突为相邻的 models 标签（源支旧 `models（ai）` vs beta 新 `models（ai，必填）...gpt-4o* 或 *`）；保留 beta 新行，同时 `credRefs` 占位符已是 `refs/heads/fix/*, refs/heads/feat/*`，页面 `investigate` 计数 0。 |
| `internal/sched/checkout.go` | 保留 beta | 保留 beta 的 `CheckoutUntil` / `CheckoutQuarantineExpired` / `CheckoutQuarantineExpiredFor(instance,repo)` / `RenewCheckoutQuarantineFor` 等 instance+repo 粒度 TTL 复探逻辑，不回退旧单字段实现。 |
| `internal/sched/colab.go` | 保留 beta | 保留 beta 当前 quarantine/复探续期及后续演进逻辑。 |
| `cmd/acp-remote/main.go` | 保留 beta | 保留 beta 新增的 dispatch decision log、cred repo probe、capability 绑定等新逻辑，不覆盖为源支旧树内容。 |
| `internal/credbroker/bundle.go`、`capability.go`、`cnb_config_test.go`、`gitrelay.go` | 保留 beta | 与 `87086c5` 一致，stale `investigate/*` 注释已清理；无逻辑改动。 |

最终 `git diff beta..HEAD` 仅包含本报告文件，未引入任何旧逻辑或功能回退。

## 4. 相关测试（最终代码树）

```
$ cd /work/bridge-cred-delete-stale-rebase4-keeper2333 && \
  go test ./internal/sched ./cmd/acp-remote ./internal/credbroker ./internal/dash ./cmd/cred-broker -count=1
ok  	github.com/stickland1101/bridge/internal/sched	4.159s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	97.809s
ok  	github.com/stickland1101/bridge/internal/credbroker	146.753s
ok  	github.com/stickland1101/bridge/internal/dash	26.287s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
TEST_RC=0
```

## 5. 冒烟节（真构建 + 真二进制启动/HTTP 真调用，输出已脱敏）

涉及模块：`cmd/cred-broker`（cred-broker 真二进制）与 `cmd/bridge` + `internal/dash`（bridge dash 真二进制服务页面/健康检查）。

```
$ cd /work/bridge-cred-delete-stale-rebase4-keeper2333
$ D=/tmp/cred-delete-stale-rebase4-keeper2333-22977/smoke
$ go build -o "$D/bridge" ./cmd/bridge              # BRIDGE_BUILD_RC=0
$ go build -o "$D/cred-broker" ./cmd/cred-broker    # CRED_BROKER_BUILD_RC=0
$ "$D/cred-broker" --help
Usage of /tmp/cred-delete-stale-rebase4-keeper2333-22977/smoke/cred-broker:
  -admin-socket string ...
  -config string ...
  -data-addr string ...
  -state-dir string ...
CRED_BROKER_HELP_RC=0

$ mkdir -p "$D/home/.config/bridge" "$D/tmp"
$ printf '%s\n' '{"backends":[]}' > "$D/home/.config/bridge/backends.json" && chmod 600 "$D/home/.config/bridge/backends.json"
$ HOME="$D/home" TMPDIR="$D/tmp" "$D/bridge" dash \
    -listen 127.0.0.1:18767 -state '' -queue-state '' -events-file '' \
    -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -sched '' \
    -leases '' -agents=false >"$D/dash.log" 2>&1 &
DASH_PID=31240
bridge dash 已启动: http://127.0.0.1:18767/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
  日志源: 8 配置 · 0 自动发现
$ curl -sS -o "$D/healthz.json" -w 'HEALTHZ_HTTP=%{http_code}\n' http://127.0.0.1:18767/healthz
HEALTHZ_HTTP=200
{"ok":true}
$ rg -o 'id="credRefs"[^>]*' "$D/page.html" | head -1
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
$ rg -o 'id="credModels"[^>]*' "$D/page.html" | head -1
id="credModels" placeholder="gpt-4o* 或 *"
PAGE_INVESTIGATE_COUNT=0
# 进程已停止清理，无残留监听
```

## 6. 新问题节

无。

## 7. 标记

`CRED-DELETE-STALE-REBASE4-DONE`
