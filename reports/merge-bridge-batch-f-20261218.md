# Bridge beta 合批 F

- Lane：`fix/merge-bridge-batch-f-20261218`
- Marker：`MERGE-BRIDGE-BATCH-F-DONE`
- Trace：`f2f420b6`
- 目标：基于 `beta=b09767e` 逐个合入五支已结算分支；冲突支跳过不强解，不 force、不推 `main`，`beta` 只 push 一次。

## Gate0 与隔离克隆

- `hostname=8a3b850c907b`（不等于 `hcss-ecs-47d5`）；`/work` 存在；`df -h /work` 可用 `107G`（>=20G）：Gate0 PASS。
- 目标仓隔离克隆 `/tmp/lane-merge-bridge-batch-f-20261218/repo` 可达；`/work/bridge/.git` 缺失，按隔离目录要求不直接改共用 checkout。
- 已核对 `git config --get-regexp insteadof` 存在 GitHub -> `code.stickland.top` broker rewrite；未读取或回显任何密钥值。

## 源支核对与合入结果

合前 `ls-remote origin` 核对五支头均与任务给定一致；五支合前均非 `beta=b09767e` 祖先（均未提前合入）。

| 源支 | 源 SHA | 结果 | 说明 |
|---|---|---|---|
| `fix/integrate-bridge-batch-e-20261218` | `875c9f1` | 已合入 `916abbc` | `--no-ff` 无冲突 |
| `fix/dash-v3-pool-20261218` | `66f60cb` | 已合入 `806e2bf` | `--no-ff` 无冲突 |
| `fix/bridge-migration-cooldown-20261218` | `a862fed` | 已合入 `437f732` | `--no-ff` 无冲突 |
| `fix/deploy-manifest-unknown-20261218` | `ccbcf7a` | 已合入 `3234434` | `--no-ff` 无冲突 |
| `fix/stale-investigate-comments-20261218` | `37a57b8` | 冲突跳过 | 合入冲突 `CONFLICT (content): Merge conflict in cmd/cred-broker/main.go`；已 `git merge --abort`，未强解 |

合入后代码头（报告提交前）：`3234434`。

## 相关测试

合入后实跑命令与结果（全部 PASS）：

```
$ go test ./internal/lanelledger ./internal/lanequeue ./internal/relay ./internal/server ./internal/sysprobe ./internal/telemetry ./internal/dash ./internal/deploymanifest ./cmd/acp-remote ./cmd/deploy-manifest
ok  	github.com/stickland1101/bridge/internal/lanelledger	1.023s
ok  	github.com/stickland1101/bridge/internal/lanequeue	15.299s
ok  	github.com/stickland1101/bridge/internal/relay	2.313s
ok  	github.com/stickland1101/bridge/internal/server	30.166s
ok  	github.com/stickland1101/bridge/internal/sysprobe	0.028s
ok  	github.com/stickland1101/bridge/internal/telemetry	0.005s
ok  	github.com/stickland1101/bridge/internal/dash	13.337s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.262s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	82.895s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
```

## 冒烟

按模块真跑（构建产物位于隔离目录，未触碰共享状态）：

1. `bridge` + `dash` / `dash-v3-pool` 模块（`cmd/bridge`、`internal/dash`、`internal/lanequeue`、`internal/lanelledger`）
   - 命令：
     - `go build -o /tmp/lane-merge-bridge-batch-f-20261218/bin/bridge ./cmd/bridge`
     - `HOME=/tmp/lane-merge-bridge-batch-f-20261218/home bin/bridge dash -listen 127.0.0.1:18765 ...`；随后 `curl http://127.0.0.1:18765/` 与 `/api/state`
     - `bin/bridge laneq -db ... enqueue ... -json`、`bin/bridge laneq ... list -json`
     - `bin/bridge lane-ledger -db ... register smoke-lane -state running -source bridge -branch fix/smoke -json`、`bin/bridge lane-ledger ... list -json`
   - 结果原文（脱敏后）：
     - dash 启动日志：`bridge dash 已启动: http://127.0.0.1:18765/  采集 60s · 历史 90 点 · 认证 关闭（仅回环）`
     - `GET /` -> `http_code=200 bytes=247289`，返回 HTML
     - `GET /api/state` -> `http_code=200 bytes=17899`，返回 JSON（`"backends":[]`）
     - laneq enqueue/list -> `rc=0`，`"ok": true`、`"state": "queued"`、`"total": 1`
     - lane-ledger register/list -> `rc=0`，`"lane_id": "smoke-lane"`、`"state": "running"`
     - 进程已停止，无残留。

2. `deploymanifest` 模块（`cmd/deploy-manifest`、`internal/deploymanifest`）
   - 命令：`go build -o bin/deploy-manifest ./cmd/deploy-manifest`，并用临时 observe-dir 真跑 `build`、`validate`、`precheck`（正常与缺失 `acp_remote.version` 的 UNKNOWN 分支）。
   - 结果原文：
     - `MANIFEST_BUILT release_id=rel-smoke-01 ...` `rc=0`
     - `MANIFEST_VALID release_id=rel-smoke-01` `rc=0`
     - `PRECHECK PASS release_id=rel-smoke-01` `rc=0`（7 项 PASS）
     - UNKNOWN 场景：`rc=2`，JSON `"status": "UNKNOWN"`，`acp_remote` `"state": "UNKNOWN"`

3. `acp-remote` 模块（`cmd/acp-remote` 迁移冷却实现）
   - 命令：
     - `go build -o bin/acp-remote ./cmd/acp-remote`
     - `bin/acp-remote -h`
     - `bin/acp-remote -backend smoke-none -adapter /bin/true -config <不存在路径>`
   - 结果原文：
     - `-h` -> `rc=0`，输出 69 行用法
     - 无效配置真实启动 -> `rc=1`，`[acp-remote] SPAWN-GATE-FAIL ... error_code=config_load_failed exit=1`
   - 说明：迁移冷却逻辑无独立 CLI 子命令，真实跨租约迁移需要可达远端租约；已完成二进制入口真执行，并用 `go test ./cmd/acp-remote` 全部用例覆盖冷却/半开探针逻辑。

4. 冲突跳过支 `fix/stale-investigate-comments-20261218`：未合入，不适用冒烟。

## 新问题

- `fix/stale-investigate-comments-20261218` 合入冲突（`cmd/cred-broker/main.go`），按任务要求跳过并点名，未强解。
- 已合源支删除在推 beta 后尝试一次；若 broker 返回 403 则保留残留清单，不重试。
