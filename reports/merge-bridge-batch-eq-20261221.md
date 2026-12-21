# MERGE-BRIDGE-EQ-DONE（7294/7296 代码支合 beta）

- 日期：2026-12-21
- 任务：merge 批。源支 7294 `fix/lease-supply-watermark-verify-20261221@971f062`、7296 `fix/dash-bypool-verify2-20261221@e131487`
- lane：`fix/merge-bridge-batch-eq-20261221`
- 目标：`beta`（起点 `b029b680ab5369dd4879c0ec3f1d19d4144a0b65`）

## 1. Gate0 与环境

- 主机名：`2a415debdcec`（12 位 hex；按规则不单独作为沙箱证明）。
- 正面核验：`/work` 存在；目标仓 checkout 为 `/work/bridge`（`main@d7847e4`，与 `origin/main` 同步）；隔离 worktree 为 `/tmp/lane-merge-bridge-batch-eq-20261221/wt`，分支 `fix/merge-bridge-batch-eq-20261221`，起点 `origin/beta@b029b68`。
- insteadOf：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`（另有 `git@github.com:`）；`credential.helper=!cred-git-helper`。未缺失，无需手工补 rewrite。
- 磁盘：`df -h /work` → overlay 108G，可用 106G（≥20G，通过）。
- 会话临时目录：`/tmp/lane-merge-bridge-batch-eq-20261221/`。
- 结论：**Gate0 PASS**（落在有 `/work` 与目标仓 checkout 的控制面环境）。

## 2. 源支核验（逐支 ls-remote + 祖先/独有 + 冒烟节）

| 源支 | ls-remote 头 | 相对 beta 祖先/独有 | 冒烟节 | 决定 |
|---|---|---|---|---|
| `fix/lease-supply-watermark-verify-20261221`（7294） | 存在 `971f062aa4480030a99c6bfa1b905147ec021b61` | 非祖先（merge-base `f0cc59a`）；1 独有 `fix(supply): derive relay freshness from imported group updated_at`；beta 侧 8 个独有提交 | 有：报告 §5「冒烟证据（module + 命令 + sanitized rc）」，含真实 relay/DB import/collect/supply 与单测 | **合并** |
| `fix/dash-bypool-verify2-20261221`（7296） | 存在 `e1314872622e62228d9a6ef1b7a0534810fd15bd` | 非祖先（merge-base `f0cc59a`）；1 独有 `test(dash): verify per-pool relay/transcript parity`；beta 侧 8 个独有提交 | 有：报告 §5「冒烟（模块 + 确切命令 + 结果）」，含真实 dash HTTP `/api/state?full=1` 验收脚本 | **合并** |

两支均存在、头未漂移（合并前后两次 ls-remote 一致），均有冒烟节；无缺冒烟支。

## 3. 合并

lane 从 `origin/beta@b029b68` 建 worktree，逐个 `--no-ff` 合入：

```text
cdd047117a1ef40ef98da0f3a65d97a766640e46 Merge remote-tracking branch 'origin/fix/lease-supply-watermark-verify-20261221' into fix/merge-bridge-batch-eq-20261221
61d0a611709e2c1ef73dba7ed1b5414c62c29acb Merge remote-tracking branch 'origin/fix/dash-bypool-verify2-20261221' into fix/merge-bridge-batch-eq-20261221
```

- 无冲突，未跳过任何源支（冲突跳过报告：无）。
- 合后核对：`git merge-base --is-ancestor` 对两个源支头均返回 0（已包含在合后 HEAD）。
- 合后目标头（推送前）：`61d0a61`；beta 随后 fast-forward 至本报告提交。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏）

合后在同一 worktree 真跑：

```text
$ go build ./cmd/... ./internal/...
build_cmd_internal_rc=0

$ go test ./internal/bridgedb -run TestSupply -v
--- PASS: TestSupplyWatermarkTelemetryAndDiskAlerts (0.06s)
--- PASS: TestSupplyRelayFreshnessFromImportedGroupUpdatedAt (0.08s)
PASS
ok  github.com/stickland1101/bridge/internal/bridgedb

$ go test ./internal/dash ./internal/supplyread ./internal/sessionlog ./internal/dashcollect ./internal/bridgedb -count=1 -timeout 900s
ok  github.com/stickland1101/bridge/internal/dash        14.330s
ok  github.com/stickland1101/bridge/internal/supplyread   0.159s
ok  github.com/stickland1101/bridge/internal/sessionlog   0.136s
ok  github.com/stickland1101/bridge/internal/dashcollect  1.724s
ok  github.com/stickland1101/bridge/internal/bridgedb     2.229s
```

真实 dash HTTP 验收（真编译 `bridge`、真 `db import-relay`、真 `db collect-dash`、真启动 dash 并请求 `/api/state?full=1`）：

```text
$ TMPDIR=/tmp/lane-merge-bridge-batch-eq-20261221/tmp-dash \
    bash scripts/acceptance-dash-bypool-verify2-20261221.sh
== build ==
build_rc=0
== producer path: import relay, then real collect-dash ==
collect_ok=true sessions_rows=8 events_rows=12
pool_watermark={"colab": [3, 1], "kaggle": [1, 1], "modelscope": [0, 1], "resident": [2, 1]}
== 1. real GET /api/state?full=1: three overview pools vs relay + transcripts ==
$ curl -fsS 'http://127.0.0.1:36553/api/state?full=1'
overview_three_pool_relay={"colab": 3, "kaggle": 1, "local": 2}
reconcile_relay={"age_s": 3, "by_pool": null, "count": 6, "status": "ok"}
transcripts={"live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "status": "ok"}
session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}}
PASS: three-pool relay numbers sum to relay count; session_registry matches transcripts
== 2. missing relay producer: no relay_agents, never 0 ==
$ curl -fsS 'http://127.0.0.1:46527/api/state?full=1'
missing_relay_source={"by_pool": null, "count": null, "detail": "relay 状态文件尚未上报", "status": "no_data"}
PASS: missing relay is no_data and every unobserved pool omits relay_agents
== 3. missing session source (empty unified DB): no count/by_pool ==
$ curl -fsS 'http://127.0.0.1:49407/api/state?full=1'
missing_registry_source={"by_pool": null, "count": null, "detail": "sessions.jsonl 未配置或不存在", "status": "no_data"}
PASS: missing session/transcript source is no_data with count/by_pool omitted
ALL PASS (three-pool relay/transcript parity + missing!=0)
acceptance_rc=0
```

`curl -fsS` 均成功（`-f` 遇非 2xx 即失败），即 dash HTTP 200。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 关键包构建 | `go build ./cmd/... ./internal/...` | `build_cmd_internal_rc=0` | **PASS** |
| `internal/bridgedb`（7294 修改） | `go test ./internal/bridgedb -run TestSupply -v` | 2 个 supply 用例 PASS，包 ok | **PASS** |
| `internal/dash`/`supplyread`/`sessionlog`/`dashcollect`/`bridgedb`（7296 修改） | `go test ... -count=1 -timeout 900s` | 5 包全部 ok | **PASS** |
| dash HTTP 验收（7296 修改） | `bash scripts/acceptance-dash-bypool-verify2-20261221.sh` | `ALL PASS`，`acceptance_rc=0`，`/api/state?full=1` HTTP 200 | **PASS** |

## 5. 推送与 beta 头

- 自己的分支：`git push origin fix/merge-bridge-batch-eq-20261221` → rc=0。
- beta：`b029b68` → 本报告提交（fast-forward，`git push origin HEAD:beta` 仅一次，无 force）。
- 未直接推 `main`。

## 6. 源支删除尝试

| 源支 | 尝试 | 结果 |
|---|---|---|
| `fix/lease-supply-watermark-verify-20261221` | `git push origin --delete fix/lease-supply-watermark-verify-20261221` | **失败，RC=1**：`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；分支仍在 `971f062` |
| `fix/dash-bypool-verify2-20261221` | `git push origin --delete fix/dash-bypool-verify2-20261221` | **失败，RC=1**：`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；分支仍在 `e131487` |

删除被远端（capability broker）以 403 拒绝，非本地网络问题；不影响已合入内容。

## 7. 新问题

- 无新增代码问题。
- 观察项（非阻塞）：源支删除被 broker 403 拒绝，两源支仍保留在远端，需有删除权限的通道清理。
- 备注：两支均非 beta 祖先（各有 1 个独有提交、beta 侧 8 个独有提交），本次 `--no-ff` 合并无冲突。

## 8. 结算

- MERGE-BRIDGE-EQ-DONE
- 7294、7296 两支均已合入 lane 并随 beta 一次推送；无冲突、无跳过。
- 冒烟：关键包构建 PASS；bridgedb supply 单测 PASS；dash/supplyread/sessionlog/dashcollect/bridgedb 包回归 PASS；dash HTTP 验收 `ALL PASS`（HTTP 200）。
- beta 头：`b029b68` → 本报告提交（fast-forward）。
