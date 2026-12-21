# Bridge beta 合批 L

- Lane：`fix/merge-bridge-batch-l-20261218`
- Marker：`MERGE-BRIDGE-BATCH-L-20261218-DONE`
- 目标：基于 `beta=b23d2b6` 逐个合入五支已结算分支；冲突支跳过不强解，不 force、不推 `main`，`beta` 只 push 一次。

## Gate0 与隔离克隆

- `hostname=d1a95a89c38f`（12 位 hex 不能单独证明沙箱，已做正面核落点；不等于控制面 `hcss-ecs-47d5`）；`/work` 存在；`df -h /work` 可用 `105G`（>=20G）：Gate0 PASS。
- 目标仓隔离克隆 `/work/bridge-merge-l-20261218-1797564736-20082` 成功（filtered clone，未用 `--no-filter`/`--unshallow`/`--find-object`）；会话临时目录 `/tmp/lane-merge-bridge-l/`，`TMPDIR`/`GOCACHE` 均置于其下。
- 已核对 `git config --get-regexp insteadof` 存在 GitHub -> `code.stickland.top` broker rewrite；`cred-git-helper` 存在于 `/usr/local/bin`，经 broker `git ls-remote` 成功（`rc=0`）。未读取或回显任何凭据值。

## 源支核对与合入结果

合前 `ls-remote origin` 核对五支头均与任务给定一致；五支合前均非 `beta=b23d2b6` 祖先，其中 `fix/capability-grant-self-20261218` 经 `merge-base --is-ancestor` 判定已在 beta 历史中。

| 源支 | 源 SHA | 结果 | 说明 |
|---|---|---|---|
| `fix/observability-acp-stderr-20261218` | `b9fa5a6` | 冲突跳过 | `CONFLICT (content): Merge conflict in internal/tasklog/tasklog.go`；已 `git merge --abort`，未强解 |
| `fix/pi110-migration-regression-20261218` | `fd1ed5b` | 已合入 `02709e6` | `--no-ff` 无冲突 |
| `fix/windows-exe-self-uninstall-20261218` | `44887b7` | 已合入 `3d7d1a5` | `--no-ff` 无冲突 |
| `fix/check-user-feedback-os2-20261218` | `a632f12` | 已合入 `09962ae` | `--no-ff` 无冲突 |
| `fix/capability-grant-self-20261218` | `7336e3c` | 已祖先跳过 | 源头已是 `beta=b23d2b6` 祖先，无需合入 |

合入后代码头（报告提交前）：`09962ae`。

## 相关测试

合入后实跑命令与结果（全部 PASS，`rc=0`）：

```
$ go test ./cmd/acp-remote/ ./cmd/bridge/ ./internal/relay/ ./internal/sched/ ./internal/selfuninstall/
ok  	github.com/stickland1101/bridge/cmd/acp-remote	83.298s
ok  	github.com/stickland1101/bridge/cmd/bridge	35.624s
ok  	github.com/stickland1101/bridge/internal/relay	1.968s
ok  	github.com/stickland1101/bridge/internal/sched	3.460s
ok  	github.com/stickland1101/bridge/internal/selfuninstall	0.008s
```

## 冒烟

按模块真跑（构建产物与临时状态均位于隔离/会话目录，未触碰共享状态）：

1. `cmd/bridge` CLI 真启动
   - 命令：`go build -o /tmp/lane-merge-bridge-l/bridge ./cmd/bridge`；`/tmp/lane-merge-bridge-l/bridge --help`
   - 结果原文（摘）：`bridge dev — 通用执行端 / 分流代理`、`用法:`、`bridge dash    -listen 127.0.0.1:8765 [-auth-file PATH]`；`rc=0`。

2. `dash` 真启动并真调用接口（`cmd/bridge` + `internal/dash` 等合入路径）
   - 命令：
     - `BRIDGE_CONFIG=/tmp/lane-merge-bridge-l/backends.json timeout 12 /tmp/lane-merge-bridge-l/bridge dash -listen 127.0.0.1:18767 -auth-file /tmp/lane-merge-bridge-l/dash-auth`
     - `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18767/`（无认证）
     - `curl -s -u smoke:smoke -o index.html -w '%{http_code}' http://127.0.0.1:18767/`（Basic 认证）
   - 结果原文（脱敏后）：
     - 启动日志：`bridge dash 已启动: http://127.0.0.1:18767/  采集 10s · 历史 90 点 · 认证 Basic smoke`
     - 无认证 `GET /` -> `http_code=401`
     - 认证后 `GET /` -> `http_code=200 bytes=247289`，返回 HTML
   - 说明：`backends.json` 为冒烟用最小配置 `{"backends": [], "fallback_local": false}`；dash 进程由 `timeout` 限时停止，无残留。

3. 冲突跳过支 `fix/observability-acp-stderr-20261218`：未合入，不适用冒烟；其改动范围含 `internal/tasklog`、`internal/a2aacp`、`internal/sessionclient`、`cmd/acp-remote`。

## 新问题

- `fix/observability-acp-stderr-20261218` 与 `beta=b23d2b6` 在 `internal/tasklog/tasklog.go` 合入冲突（`CONFLICT (content)`），按任务要求跳过并点名，未强解；需源支作者 rebase 或另开跟进支。
- 其余无。
