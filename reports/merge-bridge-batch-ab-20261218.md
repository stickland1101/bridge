# Bridge beta 合批 AB

- Lane：`fix/merge-bridge-batch-ab-20261218`
- Marker：`MERGE-BRIDGE-BATCH-AB-DONE`
- 目标：逐支核对 5 支 fix 分支是否为 `beta` 祖先；已祖先者 no-op 并附证据，冲突跳过不强解；仅普通 push `beta` 一次，不碰 `main`；冒烟为相关 Go 测试 + `bridge dash` 真启动且 `/api/state` 返回 200。

## Gate0 与隔离环境

- `hostname=c9234d81c051`（非拦截主机名；12 位 hex 不单独当沙箱证据）。
- 已正面核实：`/work` 存在且可用；`/work/bridge` 为有效 git 仓（`git rev-parse --show-toplevel` → `/work/bridge`）。
- `git config --global --get-regexp 'url\..*\.insteadof'` 确认 GitHub/CNB 重写指向 broker `code.stickland.top`（未读取/回显凭据值），无需手动补 rewrite。
- `df -h /work` 可用约 `105G`（>=20G）：Gate0 PASS。
- 隔离克隆：`/work/bridge-lane--ab-20261218`（`git clone https://github.com/stickland1101/bridge.git`，经 insteadOf 走 broker；未改共享 checkout、未匿名直连 GitHub）。会话临时目录：`/tmp/lane--ab-20261218/`。仓库本地提交身份：`bridge-lane <bridge-lane@localhost>`。

## 合前远端复核

- fresh fetch 后：`origin/beta=e18040dab1a4a2aa05db187cc0e81aec37daa3cd`（与任务给定 `~e18040d` 一致）。
- 逐支核实远端头与任务给定短 sha 一致，并以 `git merge-base --is-ancestor <src> origin/beta` + `git rev-list --count origin/beta..<src>` 判定：

| # | 源分支 | 远端头 | 判定 | beta..src |
|---|---|---|---|---|
| 1 | `fix/deploy-manifest-atomic-20261218` | `182a10aa9271698ccff6220ee69dea3f7378e651` | ALREADY_ANCESTOR | 0 |
| 2 | `fix/model-429-retry-backoff-20261218` | `76c682cb5682fd335fa86f502fdd26b4b61ed13b` | ALREADY_ANCESTOR | 0 |
| 3 | `fix/dash-calibrated-logspam-20261218` | `7d61e07ced048dd3ebbf5c9fe23ae5a1ecf3741b` | ALREADY_ANCESTOR | 0 |
| 4 | `fix/lane-queue-db-missing-20261218` | `c67b2d2c4b9c63d39810e381b71981e79b0e1901` | ALREADY_ANCESTOR | 0 |
| 5 | `fix/cred-renew-retry-after-20261218` | `6fe230f97bf88ab2dc91b1fd1f1ddb48134e3bd0` | ALREADY_ANCESTOR | 0 |

## 合入结果

- 5 支均为 `origin/beta=e18040d` 的祖先（`ahead=0`），无需重复 merge：**无 merge commit、无冲突、无代码变更**。按任务要求 no-op 并记录证据，未强解、未改写历史。
- 本报告提交前代码树即 `origin/beta=e18040d`，无新增代码头；报告提交后 `beta` 仅前进一个文档提交。
- 未触碰 `main`；未部署、未重启生产。

## 相关测试（当前树实跑）

- 确切命令：`go test ./internal/sessionclient ./internal/sched ./internal/lanequeue ./internal/dash ./internal/credbroker -count=1`

| 包 | 结果原文（脱敏） |
|---|---|
| `internal/sessionclient` | `ok github.com/stickland1101/bridge/internal/sessionclient 11.581s`（rc=0） |
| `internal/sched` | `ok github.com/stickland1101/bridge/internal/sched 3.829s`（rc=0） |
| `internal/lanequeue` | `ok github.com/stickland1101/bridge/internal/lanequeue 14.837s`（rc=0） |
| `internal/dash` | `ok github.com/stickland1101/bridge/internal/dash 23.987s`（rc=0） |
| `internal/credbroker` | `ok github.com/stickland1101/bridge/internal/credbroker 47.251s`（rc=0） |

- 包选择依据：5 支涉及 `deploy/*`（Python）、`internal/sessionclient`、`internal/sched`、`internal/dash`+`internal/lanequeue`、`internal/credbroker`。
- deploy 相关 Python 测试：`python3 -m pytest -q deploy/test_deploy_atomic.py deploy/test_deploy_manifest.py` → `24 passed, 1 skipped in 6.95s`（rc=0）。

## 冒烟

### `bridge dash` 真启动 + `/api/state`

- 模块：`internal/dash` 及 `cmd/bridge dash` 启动/路由接线。
- 真实构建：`go build -o /tmp/lane--ab-20261218/bin/bridge ./cmd/bridge` → `BUILD_OK`（rc=0）。
- 确切命令（隔离 `HOME`，仅回环、无认证；未配置的数据源显式置空，`backends.json` 为 `{"backends":[]}`）：
  `HOME=/tmp/lane--ab-20261218/dash-home /tmp/lane--ab-20261218/bin/bridge dash -listen 127.0.0.1:18765 -interval 1 -procs 0 -history 5 -queue-state '' -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -bridge-db-socket '' -relay-control '' -relay-status '' -executors '' -executor-dead '' -proxy-status '' -events-file '' -placement '' -sched '' -leases '' -colab-lease '' -kaggle-lease '' -modelscope-lease '' -colab-control '' -colab-health '' -lease-params '' -provider-status-dir '' -agents=false -creds-store '' -creds-key-file '' -creds-db '' -enroll-store '' -device-state '' -snapshot-disk '' -snapshot-state-dir ''`
- 接口真调用：`curl -s -o /tmp/lane--ab-20261218/api-state.json -w '%{http_code}' http://127.0.0.1:18765/api/state`
- 结果原文（脱敏）：
  - `API_STATE_HTTP=200`
  - body 前缀：`{"ts":1797597483,"rev":1,"version":"vdev","backends":[],"queue":{"available":false,...`
  - 启动日志：`bridge dash 已启动: http://127.0.0.1:18765/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`
- 进程随后已终止；未连接生产 dash、未写入生产状态目录。

## 源支删除

- 5 支均已合入 beta（祖先）；push 后按固定要求对源分支尝试删除一次，403 记录不重试、不放宽权限。结果见下方「源支删除结果」。

## 新问题

- 无。

## 源支删除结果

- 命令（5 支均已祖先，一次性尝试删除，仅一次）：`git push origin --delete fix/deploy-manifest-atomic-20261218 fix/model-429-retry-backoff-20261218 fix/dash-calibrated-logspam-20261218 fix/lane-queue-db-missing-20261218 fix/cred-renew-retry-after-20261218`
- 结果原文（脱敏）：
  - `DELETE_RC=1`
  - `error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`
  - `send-pack: unexpected disconnect while reading sideband packet`
  - `fatal: the remote end hung up unexpectedly`
  - `Everything up-to-date`
- 未重试、未放宽权限；随后 `git ls-remote` 确认 5 支仍存在且头未变（`182a10a` / `76c682c` / `7d61e07` / `c67b2d2` / `6fe230f`）。

`MERGE-BRIDGE-BATCH-AB-DONE`
