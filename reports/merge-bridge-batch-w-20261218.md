# Bridge beta 合批 W

- Lane：`fix/merge-bridge-batch-w-20261218`
- Marker：`MERGE-BRIDGE-BATCH-W-DONE`
- 目标：基于 `beta=ac03908aaf0c8315964d61d71a2e065d75c83a78` 顺序语义合入三个指定分支；仅对远端 `beta` 做普通 fast-forward push（不 force、不推 `main`）；验证 `beta` 新头后删除三支源分支，删除遇 403 则如实回报，不扩大权限。未部署、未重启生产。

## Gate0 与隔离环境

- 当前主机 `hostname=1d34278b3a3a`（非 `hcss-ecs-47d5`）；已正面核实 `/work` 存在且 `/work/bridge` 为有效 checkout（`main=ade3cff`）；`df -h /work /tmp` 可用约 `107G`（>=20G）：Gate0 PASS。
- `git config --get-regexp 'url\..*\.insteadof'` 确认 GitHub/CNB -> broker 重写存在；未读取/回显凭据 helper 值，未匿名克隆，未改共享 checkout。
- 隔离 worktree：`/work/bridge-wt-merge-bridge-batch-w-20261218-1d3427`；会话临时目录：`/tmp/lane-merge-bridge-batch-w-20261218`。
- 合前 `git ls-remote`：`beta=ac03908aaf0c8315964d61d71a2e065d75c83a78`；三支源分支头与任务给定一致：`aaa79b7976191bf6c419fbbe14488cbf6d1f1373`、`6c18f47b38b2c228a89d4f0545d7198305d01f9d`、`228772b51dfd9d992f956a7329b47daad0569854`。

## 会话迁移与恢复说明

- 本任务期间发生两次网关错误/会话迁移，主机从初始终止的旧环境切换至 `4f815e696726`，再切换至当前 `1d34278b3a3a`；旧隔离 worktree 与 `/tmp/lane-*` 目录均未保留，无法确认旧未推送工作是否还在，未假设其存在。
- 远端 `beta` 始终未被推进。已从远端源分支重新执行三路语义合并，并先把结果作为 checkpoint 推送到 `fix/merge-bridge-batch-w-20261218`（`55c2a34aa7c2dcb147d89a02be1cb5e8730d248c`），随后在当前主机基于该持久分支重新实跑全部相关测试与冒烟。以下结果均为当前主机最终提交之上的实跑结果。

## 逐支合入结果

| 源支 | 源 SHA | 合入提交 | 冲突与语义处理 |
|---|---|---|---|
| `fix/dash-provider-envelope-pool-20261218` | `aaa79b7976191bf6c419fbbe14488cbf6d1f1373` | `68735da` | `internal/dash/data_envelope.go` 冲突。核对后确认 beta 已包含等价行为（provider-status 缺池 `no_data` 信封与规范池条目，来自 beta 既有提交）；保留 beta 版本。源支新增测试文件与 beta 既有 `provider_status_envelope_test.go`/`provider_status_envelope_canonical_test.go` 符号重复，不导入；以 no-op/说明提交记录合入。 |
| `fix/pi-acp-dist-sync-20261218` | `6c18f47b38b2c228a89d4f0545d7198305d01f9d` | `a3e8596` | 无冲突，clean cherry-pick；含 `deploy/pi-acp-dist-sync.json`、sync/build/test 脚本、Dockerfile 门禁、`internal/artifact/pi_acp_dist_sync_test.go` 与报告。 |
| `fix/dispatch-capability-repo-binding-20261218` | `228772b51dfd9d992f956a7329b47daad0569854` | `86f07df`（代码）+ `55c2a34`（报告） | `cmd/acp-remote/main.go`、`migrate.go` 自动合并；与 beta 当前 fatal/lane-inbox API 语义解冲突：`fatal.go` 抽出 `surfaceFatalFrame` 并新增 `surfaceFatalBlocked`，保留 beta `surfaceFatalRecoverable` 语义与迁移路径行为；`cred_repo_probe.go` 增加本地 `clipRunes` 与 `noteRepoProbeBlocked`（复用 `laneinbox.NotifyBlocked`），探测失败改走 `surfaceFatalBlocked`；保留能力仓库 `info/refs` 探测与精确仓绑定校验。报告 commit `228772b` 同步 cherry-pick。 |

相对合前 `beta=ac03908` 的最终代码差：`16 files changed, 2097 insertions(+), 21 deletions(-)`（不含本合并报告）；合入三支源分支语义变化均未跳过。

## 相关测试（当前主机最终提交实跑）

| 命令 | 结果 |
|---|---|
| `go test ./internal/artifact -count=1 -timeout 120s` | `ok github.com/stickland1101/bridge/internal/artifact 0.255s`（rc=0） |
| `python3 scripts/test_pi_acp_dist_sync.py` | `PASS test_pi_acp_dist_sync (5 scenarios)`（rc=0） |
| `go test ./internal/dash -count=1 -timeout 360s` | `ok github.com/stickland1101/bridge/internal/dash 12.526s`（rc=0） |
| `go test ./cmd/acp-remote -count=1 -timeout 360s` | `ok github.com/stickland1101/bridge/cmd/acp-remote 84.885s`（rc=0） |
| `go test ./internal/credbroker ./internal/credtools ./internal/credgate -count=1 -timeout 360s` | `ok credbroker 59.739s`、`ok credtools 11.680s`、`ok credgate 1.103s`（rc=0） |

## 冒烟

### dash（分支 1 语义保留验证，真启动 + 真接口）

- 模块：`internal/dash/data_envelope.go` 对应 beta 行为验证；真实编译并启动当前分支 `bridge` 二进制（`go build -o /tmp/lane-merge-bridge-batch-w-20261218/bin/bridge ./cmd/bridge`），隔离 fixture 仅写 `provider-status/kaggle.json`（缺失 `colab.json`），`HOME`/状态目录均在会话临时目录下。
- 确切启动命令模板（实际端口 `56355`，每次运行取空闲端口）：

```bash
HOME=/tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/home \
/tmp/lane-merge-bridge-batch-w-20261218/bin/bridge dash \
 -listen 127.0.0.1:56355 -interval 1 -history 5 -procs 0 \
 -config /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/backends.json \
 -provider-status-dir /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/provider-status \
 -colab-lease /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/colab-lease.json \
 -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' \
 -sched '' -leases '' -colab-control '' -colab-health '' \
 -queue-state '' -tasks '' -exec-queue '' -lane-queue '' \
 -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' \
 -executors '' -executor-dead '' -proxy-status '' -placement '' \
 -events-file '' -logs-file '' -admin-file '' -state '' \
 -device-state '' -enroll-store '' -executor-config '' -agents=false \
 -bridge-db-socket '' -executor-telemetry-db '' \
 -snapshot-state-dir /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/home/state \
 -snapshot-inbox /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/home/inbox \
 -snapshot-transcripts /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/home/transcripts
curl -sS -o /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/state.json \
 -w '%{http_code}' 'http://127.0.0.1:56355/api/state?full=1'
```

- 结果原文（脱敏，rc=0）：
  - 启动日志：`bridge dash 已启动: http://127.0.0.1:56355/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`
  - `SMOKE_DASH port=56355 http=200 rev=2 iter=8`
  - `data_source provider_status status= no_data observed= True detail= providers=kaggle backends=1 missing=colab`
  - `data_source provider_status.kaggle status= ok observed= True detail= kind=leased backends=1 events=0 path=/tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/provider-status/kaggle.json`
  - `data_source provider_status.colab status= no_data observed= False detail= provider-status/colab.json 不存在（缺失=No Data，不按 0；目录: /tmp/lane-merge-bridge-batch-w-20261218/smoke-dash/provider-status）`
  - `overview.online= 1 missing= True pools= [('colab', 'no_data', True), ('kaggle', 'ok', None), ('local', 'ok', None), ('device', 'ok', None)]`
  - 停止后 `dash_wait_rc=0`，无残留进程。

### cmd/acp-remote capability repo probe（真实 broker 二进制 + 真实探测输出）

- 模块：`cmd/acp-remote` 新增 capability repo 绑定探测与 blocked 终局；真实构建 `cred-broker` 二进制后运行 gated smoke（真实 admin unix socket 签发 capability、真实 broker git relay、loopback smart-HTTP upstream；同时验证成功 `200` 与错绑 `403 repo-not-allowed`）。
- 准备命令：

```bash
go build -o /tmp/lane-merge-bridge-batch-w-20261218/bin/cred-broker ./cmd/cred-broker
go build -o /tmp/lane-merge-bridge-batch-w-20261218/bin/acp-remote ./cmd/acp-remote
```

- 实跑命令（短 `TMPDIR=/tmp/lane-w-smoke/tmp` 满足 unix socket 107 字节上限；凭据仅测试内部值，输出已脱敏）：

```bash
HOME=/tmp/lane-w-smoke/home TMPDIR=/tmp/lane-w-smoke/tmp \
BRIDGE_DB=/tmp/lane-w-smoke/bridge.db \
BRIDGE_SMOKE_BROKER_BIN=/tmp/lane-merge-bridge-batch-w-20261218/bin/cred-broker \
go test -v ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe$' -count=1
```

- 原始输出（脱敏，rc=0）：

```text
=== RUN   TestSmokeRealBrokerRepoProbe
cred-broker: unified cred events sink map[db_available:true db_path:/tmp/lane-w-smoke/bridge.db spool_path:/tmp/lane-w-smoke/cred-events-spool.jsonl spooled:0]
cred-broker: data plane on 127.0.0.1:38387 (entries=1)
cred-broker: admin plane on unix:/tmp/lane-w-smoke/tmp/TestSmokeRealBrokerRepoProbe4240341398/001/admin.sock (0600)
    cred_repo_probe_smoke_test.go:129: SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=d190793a5659 ok=true status=200 code= hint="" dur=9ms
    cred_repo_probe_smoke_test.go:158: SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=c143d0a5a58c ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=41ms
        CRED-DISPATCH-PROBE-BLOCKED trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=c143d0a5a58c status=403 code=repo-not-allowed hint="capability is bound to a different repository" detail=HTTP 403 code=repo-not-allowed hint=capability is bound to a different repository
--- PASS: TestSmokeRealBrokerRepoProbe (0.16s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.172s
```

### pi-acp dist->bundle 同步（分支 2，关键路径真构建）

- 模块：`deploy/docker/Dockerfile`、`deploy/pi-acp-dist-sync.json`、`scripts/sync_pi_acp_dist.py`、`scripts/build-pi-acp-pkg.sh`、`internal/artifact`；真实执行源头门禁与从 patched dist 重建可复现 bundle。
- 确切命令与结果（rc=0）：

```text
$ python3 scripts/sync_pi_acp_dist.py check
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
check_rc=0

$ bash scripts/build-pi-acp-pkg.sh /tmp/lane-merge-bridge-batch-w-20261218/pi-acp-build
...
==> node --check
    bundle sha256: 58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153
==> done
-rwxr-xr-x 1 root root 613815 Dec 18 09:55 /tmp/lane-merge-bridge-batch-w-20261218/pi-acp-build/pi-acp-pkg.cjs
58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153  pi-acp-pkg.cjs
build_rc=0
```

## 新问题

- 会话迁移导致旧隔离目录与本地未推送 checkpoint 丢失（任务环境问题，已通过远端 checkpoint 分支恢复并全量重测，不影响远端 beta/源分支）。
- capability smoke 首次以深路径 `TMPDIR` 运行时，真实 `cred-broker` 报 admin unix socket 路径超过 `107` 字节 `sun_path` 限制；改用短会话专属 `/tmp/lane-w-smoke/tmp` 后通过，属环境夹具限制，非产品代码缺陷。
- 无新增产品缺陷。

## 源分支删除状态

- 本报告提交并推送到远端 `beta` 前，三支源分支尚未删除；计划在 `beta` fast-forward push 成功且 `git ls-remote` 核实新 `beta` 头后删除 `fix/dash-provider-envelope-pool-20261218`、`fix/pi-acp-dist-sync-20261218`、`fix/dispatch-capability-repo-binding-20261218`。若 broker 返回 403，只在最终结算如实记录，不扩大权限；删除结果不伪报为已完成。

`MERGE-BRIDGE-BATCH-W-DONE`
