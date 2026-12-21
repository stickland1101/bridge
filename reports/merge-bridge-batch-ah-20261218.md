# Bridge beta 合批 AH

- Lane：`fix/merge-bridge-batch-ah-20261218` / 任务标识：`MERGE-BRIDGE-BATCH-AH-DONE`
- Marker：`MERGE-BRIDGE-BATCH-AH-DONE`
- 仓库：`bridge`（`stickland1101/bridge`），工作区 `/work/bridge`
- 目标：以任务给定 beta `78d64cf`（6209 批 AG 后）为基，逐个核对 3 支源分支祖先；已祖先按 no-op 如实记录；只对 `beta` 推送一次、不推 `main`；相关 Go 包测试 + dash/relay 真启动冒烟；报告追加在结算提交中。
- 结论：**3 支源分支均已为 beta 祖先，全部 no-op，无合并提交、无冲突、无跳过项**；beta 代码面保持 `78d64cf`，仅追加本报告 docs-only commit。

## Gate0 与隔离环境

- `hostname=d753b7a0ac2f`（非控制面拦截主机名 `hcss-ecs-47d5`；12 位 hex 不单独作为沙箱结论）。
- 正面核实 `/work` 与 `/work/bridge` 存在：`/work/bridge` 为 git 仓库（`git rev-parse --is-inside-work-tree` → `true`）。
- `git config --list --show-origin` 核实：
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=git@github.com:`
  - `credential.helper=!cred-git-helper`
  - 所有 fetch/ls-remote/push 均经 broker 重写到 `code.stickland.top`，未匿名 clone 私仓，未读取/回显密钥值。
- 磁盘预检：`df -Pk /tmp` → 总量 `112947452K`、可用 `111384216K`（约 `106.2G`，>=20G，PASS）。
- 隔离目录：使用已有 `/work/bridge` 的隔离 worktree `/tmp/lane-keeper2318-ah/wt`（唯一后缀 `keeper2318`，本地分支 `fix/merge-bridge-batch-ah-20261218`，基于 `origin/beta@78d64cf`）；会话临时目录 `/tmp/lane-keeper2318-ah/`，测试缓存、构建产物与冒烟 fixture 均在该目录内；未改动共享 checkout `/work/bridge`。

## 分支头 ls-remote 原文与祖先核

合前/写报告前 `git ls-remote origin refs/heads/beta refs/heads/fix/dash-envelope-pool2-rebase-20261218 refs/heads/fix/relay-hotload-backends-20261218 refs/heads/fix/dash-envelope-missing-pool2-20261218 refs/heads/fix/merge-bridge-batch-ah-20261218` 原文：

```text
78d64cf52c7926b8b34c5d60b1869fcdc143dc55	refs/heads/beta
791400b194014ea3003ee20607441244912bd20b	refs/heads/fix/dash-envelope-missing-pool2-20261218
e87ab90b559ae268e86343113bb71f8b77e1288e	refs/heads/fix/dash-envelope-pool2-rebase-20261218
98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513	refs/heads/fix/relay-hotload-backends-20261218
```

（`refs/heads/fix/merge-bridge-batch-ah-20261218` 当时不存在，故无输出。）

逐支 `git merge-base --is-ancestor <源支头> HEAD`（HEAD=`78d64cf52c7926b8b34c5d60b1869fcdc143dc55`）结果：

| # | 源分支 | 远端头 | merge-base | 祖先 rc | 处置 |
|---|---|---|---|---|---|
| 1 | `fix/dash-envelope-pool2-rebase-20261218` | `e87ab90b559ae268e86343113bb71f8b77e1288e` | `e87ab90b559ae268e86343113bb71f8b77e1288e` | `0` | **ALREADY_ANCESTOR → no-op**，不产生合并提交 |
| 2 | `fix/relay-hotload-backends-20261218` | `98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513` | `98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513` | `0` | **ALREADY_ANCESTOR → no-op**，不产生合并提交 |
| 3 | `fix/dash-envelope-missing-pool2-20261218` | `791400b194014ea3003ee20607441244912bd20b` | `791400b194014ea3003ee20607441244912bd20b` | `0` | **ALREADY_ANCESTOR → no-op**，不产生合并提交 |

- 三支远端头与任务给定短 SHA 完全一致；祖先判定全部 `rc=0` 且 merge-base 即源支头，说明前序批 AF/AG 已将其完整合入 beta；本 lane 无冲突需要语义解析，无跳过支，无代码面变更。
- 源支删除：本 lane 无新合入支（全部已祖先 no-op）；前序批 AF/AG 报告已对相应源支尝试删除并遇到 broker HTTP 403，本 lane 不重复尝试删除，保留远端源支，不扩权、不重试。

## 测试（受影响 Go 包当前树实跑）

受影响包按 3 支源分支涉及面取 `./internal/dash`（dash 信封/缺池 no_data）、`./internal/relay` 与 `./cmd/bridge`（relay 热加载/策略/入口）。在隔离 worktree 中以 `GOPROXY=off` 使用已缓存依赖实跑：

```text
GOPROXY=off GOCACHE=/tmp/lane-keeper2318-ah/gocache GOTMPDIR=/tmp/lane-keeper2318-ah/tmp \
  go test -count=1 ./internal/dash ./internal/relay ./cmd/bridge
```

原始结果（脱敏，`rc=0`）：

```text
ok  	github.com/stickland1101/bridge/internal/dash	14.430s
ok  	github.com/stickland1101/bridge/internal/relay	2.790s
ok  	github.com/stickland1101/bridge/cmd/bridge	37.741s
```

## 冒烟（模块 + 确切命令 + 结果原文）

真实构建：`GOCACHE=/tmp/lane-keeper2318-ah/gocache GOTMPDIR=/tmp/lane-keeper2318-ah/tmp go build -o /tmp/lane-keeper2318-ah/bin/bridge ./cmd/bridge` → `BUILD_RC=0`。

| 模块 | 确切命令 | 原始结果（脱敏） |
|---|---|---|
| `cmd/bridge` dash + `internal/dash`（真启动 + `/healthz` + `/api/state` 缺池 no_data） | `HOME=/tmp/lane-keeper2318-ah/smoke/dash/home /tmp/lane-keeper2318-ah/bin/bridge dash -listen 127.0.0.1:49731 -interval 1 -history 5 -config /tmp/lane-keeper2318-ah/smoke/dash/backends.json -provider-status-dir /tmp/lane-keeper2318-ah/smoke/dash/provider-status -agents=false -snapshot-state-dir /tmp/lane-keeper2318-ah/smoke/dash/home/state -snapshot-inbox /tmp/lane-keeper2318-ah/smoke/dash/home/inbox -snapshot-transcripts /tmp/lane-keeper2318-ah/smoke/dash/home/transcripts -sched '' -leases '' -colab-lease '' -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -colab-control '' -colab-health '' -queue-state '' -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' -proxy-status '' -placement '' -events-file '' -logs-file '' -admin-file '' -state '' -device-state '' -enroll-store '' -executor-config '' -bridge-db-socket '' -executor-telemetry-db '' -audit-file ''`；fixture：`backends.json={"backends":[]}`，`provider-status/` 仅放健康 `kaggle.json`、真实缺 `colab.json`；随后 `curl -s -D ... -o ... -w '%{http_code} %{content_type}' http://127.0.0.1:49731/healthz`、`curl ... 'http://127.0.0.1:49731/api/state?full=1'` | `ready=1 pid_alive=yes`；启动日志 `bridge dash 已启动: http://127.0.0.1:49731/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`healthz_http=200 healthz_ct=application/json; charset=utf-8`，body `{"ok": true}`；`state_http=200 state_ct=application/json; charset=utf-8`；`data_sources_count=19`；`provider_status={"status":"no_data","expected":true,"observed":true,"detail":"providers=kaggle backends=1 missing=colab","age_s":5}`；`provider_status.colab={"status":"no_data","expected":true,"observed":false,...}`；`provider_status.kaggle={"status":"ok","expected":true,"observed":true,...}`；断言 `ASSERT_OK missing_pool_no_data`；进程随后正常终止。 |
| `cmd/bridge` relay + `internal/relay`（真启动 + `/v1/health` 200 + 坏 backends.json 保旧表） | `HOME=/tmp/lane-keeper2318-ah/smoke/relay/home RELAY_TOKEN=<redacted-test-token> /tmp/lane-keeper2318-ah/bin/bridge relay -listen 127.0.0.1:34587 -backends-file /tmp/lane-keeper2318-ah/smoke/relay/backends.json -policy-refresh 200ms`；初始 `backends.json={"backends":[{"name":"agent-a","url":"http://127.0.0.1:39749"}]}`；就绪后写入坏配置 `{"backends": [` 并等待防抖+刷新（2s），再 `curl -s -o ... -w '%{http_code}' http://127.0.0.1:34587/v1/health`、`curl ... http://127.0.0.1:34587/v1/stats`，并以 TCP 探测旧后端端口 39749 | `ready=1 pid_alive=yes`；`health_before_http=200`、`stats_before_http=200`；坏配置后 `health_after_http=200 ct=application/json`，body `{"agents":0,"enabled":true,"ok":true,"role":"relay"}`；`stats_after_http=200`；`before_backends=['agent-a']`；`after_backends=['agent-a']`；`backends_file={"cached":true,"backends":1,"updates":1,"rejected":1,"last_error":"backends.json 不是合法 JSON: unexpected end of JSON input",...}`；`backend_port_39749=tcp_ok bad_config_kept_old=OK`；日志含 `backends.json 热加载拒绝坏配置（保留旧表）`；进程随后正常终止。 |

## 推送与合入后核验

- 本 lane 无代码合并提交；本报告作为 docs-only commit 追加在 `78d64cf52c7926b8b34c5d60b1869fcdc143dc55` 之上，在同一隔离 worktree 中提交（身份 `bridge-lane <bridge-lane@localhost>`）。
- 推送前再次 `git ls-remote origin refs/heads/beta` 复核；随后以单次普通 fast-forward push 将 HEAD 推到指定的 beta 与报告分支 `fix/merge-bridge-batch-ah-20261218`（`git push --no-thin origin HEAD:refs/heads/fix/merge-bridge-batch-ah-20261218 HEAD:refs/heads/beta`），不 force、不推 `main`；beta 仅此一次 push。
- 推送后以 `git ls-remote origin refs/heads/beta refs/heads/fix/merge-bridge-batch-ah-20261218` 核验两端头与本地 HEAD 一致；最终 head SHA 与 `lane_notify done` 回执留存在 lane 事件与下条结算消息中。

## 新问题

- 无遗留新问题。3 支源分支均已为 beta 祖先，本 lane 全部按 no-op 如实记录；相关包测试 rc=0，dash 缺池 no_data 与 relay 坏配置保旧真启动冒烟均通过。
- 源支删除未在本 lane 重试（无新合入支；前序 AF/AG 删除 403 已有记录），远端源支保留待控制面处理。

`MERGE-BRIDGE-BATCH-AH-DONE`
