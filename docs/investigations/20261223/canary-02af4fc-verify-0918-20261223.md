# 部署后 canary 独立核验：main 02af4fc（2026-12-23）

- Branch: `fix/canary-02af4fc-verify-0918-20261223`
- Base / deployed claim: `02af4fc3906491071951aaa20bddd9a6ffafc338`（main）
- Marker: `CANARY-02AF4FC-VERIFY-0918-DONE`
- Isolated worktree: `/work/bridge-0918-canary`；专属 session tmp: `/tmp/keeper0918-canary`
- Status: **核验完成；五项目前网内核验均 UNKNOWN（不报 PASS）**。无 FAIL，未触发
  `lane_notify blocked`。spawn P0 解除门 **NOT released**。

## Gate0 / 隔离 / 磁盘

- 执行位置：执行端 lease 容器（`bridge serve -name colab-a`），不是控制面主机
  `hcss-ecs-47d5`；`/work` 存在（Gate0 通过）。
- `df -h /work`：`overlay 108G 2.6G 106G 3% /`（>=20G，允许建 worktree）。
- 独立 worktree 由本地已有对象创建，未匿名克隆私仓，未使用
  `--no-filter/--unshallow/--find-object`；`/work/bridge` 工作树未改动
  （仅 `git worktree add` 的正常 `.git/worktrees` 元数据）。
- 分支自 `02af4fc` 创建，未直推 main。

## 核验对象（keeper 报告，非本 lane 证据）

> bridge main 02af4fc 已部署（11 容器 sha-02af4fc，keeper 09:21 核
> relay/reconciler healthy，真行 2880、pipeline_events 12515、
> dash_snapshots 431 增长）。

本 lane 只在执行端 lease 内，**没有 docker / 控制面 DB / dash 8765 的访问**，
因此上述运行态不能由本 lane 独立复读；下列判定严格区分“已核”与“未核”。

## 五项判定表

| # | 项 | 判定 | 证据句柄 / 说明 |
|---|----|------|-----------------|
| 1 | healthy（11 容器 / 镜像 sha-02af4fc / 健康） | **UNKNOWN** | 执行端无 docker/容器面；公开入口只能证明部分进程在听：`/v1/cred/healthz` HTTP 200 `{"ok":true}`，`/v1/tunnel/register` HTTP 426 `Upgrade Required`。不能证明 11 个容器、镜像 tag 或 healthcheck 状态。keeper 的 09:21 结论不是独立证据。 |
| 2 | relay 台数 | **UNKNOWN** | 无 `relay-status.json` / 控制面 DB。`https://code.stickland.top/v1/agents` 返回 nginx `404`（部署中的 nginx 没有仓内 canonical 的该路由），无法枚举 agent/relay 成员；只能确认 relay 注册端点有监听（426）。 |
| 3 | spawn 证据（部署后新派 external + 转录增长） | **UNKNOWN** | 本 lease 无 `DEPLOY_CANARY_SPAWN_CMD`、无 backends 配置、无生产 transcript root；无法发起或观察部署后的真实 external spawn 与 JSONL 增长。未用占位输出冒充。 |
| 4 | 真行增长（两时点） | **UNKNOWN** | 无控制面 `bridge.db` / dash DB / state-owner socket。t0 仅有 keeper 报告值（2880 / 12515 / 431），t1 无法读取，不能算增长。 |
| 5 | dash applied-diff-timer/shadow | **UNKNOWN（生产态）**；隔离代码核验 **PASS**（不等于生产） | 生产 dash 在控制面 127.0.0.1:8765，执行端不可达，applied/marker/ledger/timer 激活态不可见。在 `02af4fc` 构建的二进制上做隔离 fixture 核验：applied `rc=0 applied=True`、diff `rc=0 all_match=True`、timer `rc=0`（`production_scheduler_state=UNKNOWN`）。 |

**五项中无 PASS、无 FAIL；UNKNOWN 未报成 PASS。**

## 身份与“11 容器”口径（可核部分）

- `git rev-parse HEAD` = `02af4fc3906491071951aaa20bddd9a6ffafc338`；
  `git cat-file -e 02af4fc^{commit}` rc=0（声明的 SHA 在仓内存在）。
- `deploy/docker/containers.spec.json`：`default_order=10`，`services=13`，
  profile-gated=`cred-broker, cred-lease, laneq-owner`；启用 `laneq` profile
  时 desired=11。`deploy/deploy-bridge.py` 的 spec 容差正是 `10,11`，镜像 tag
  默认 `sha-<sha[:7]>`。这与“11 容器、sha-02af4fc”的口径**一致**，但不证明
  实际运行的就是这 11 个容器/该镜像。

## 冒烟（真调用 + rc 原文）

公开现网入口（2026-12-23T01:30Z，`curl_rc` 为 shell 退出码）：

```text
$ curl -sS -m 10 https://code.stickland.top/v1/cred/healthz
{"ok":true}
HTTP=200
curl_rc=0

$ curl -sS -m 10 https://code.stickland.top/v1/tunnel/register
HTTP=426
curl_rc=0
Upgrade Required

$ curl -sS -m 10 https://code.stickland.top/v1/agents
HTTP=404
curl_rc=0
<html>...<title>404 Not Found</title>...nginx/1.30.8...
```

隔离 dash 实跑（`BRIDGE_BIN=/tmp/keeper0918-canary/bridge`，SHA 02af4fc）：

```text
verify-dash-cutover-applied.sh:
  shadow_integrity=OK applied=True read_only=True status=match pools=3
  marker_integrity=OK applied=True reason=enabled
  PASS applied=true and marker present
  APPLIED_VERIFY_RC=0
  SCRIPT_RC=0

verify-dash-shadow-diff-convergence.sh:
  shadow_integrity=OK applied=False read_only=True status=match pools=3
  snapshot_status=match pools={"colab": "match", "kaggle": "match", "local": "match"}
  ledger_integrity=OK rows=1
  window_stats rows=1 ... statuses=['match'] all_match=True
  PASS shadow converged to match
  DIFF_VERIFY_RC=0
  SCRIPT_RC=0

verify-collect-dash-timer-solidify.sh:
  installer_test_rc=0
  unit_integrity=OK timer_keys=6 service_ExecStart_single=1
  install_check_rc=1  # lease 无 systemd bus：“Failed to connect to bus: No medium found”
  SUMMARY pass=2 fail=0 unknown=2
  production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
  TIMER_VERIFY_RC=0
  SCRIPT_RC=0
```

## spawn P0 解除门：计数口径与当前数

- 部署时刻基准：keeper 报告 `09:21`。本会话当前本地时间约 `09:32`，故按
  `+08` 读为 `2026-12-23T01:21Z`（若按 UTC 则会落在未来，不一致）。保守取
  **T0 = 2026-12-23T01:21Z**（部署完成不晚于该时刻）。
- 口径（本 lane 的核验口径，具体字段/实现归 8220 计数通路）：
  1. 取 T0 之后 lane 派发/spawn 账本中的真实 external spawn 尝试，按时间排序；
  2. “一路”= 一次 external spawn 尝试（同一 lane 的重试各算一次）；
  3. 任一次结果为 `cancelled`（含 spawn 即 cancelled / `spawn_no_ext` 空壳）
     即把连续计数清零；非 cancelled 结果 +1；
  4. 目标：连续 20 路零 cancelled，且“部署”本身有独立证据。
- **当前数：UNKNOWN（本 lane 可独立核验的连续零 cancelled = 0）**。没有生产
  账本的读取通路，不能确认任何一路；因此 **解除门 NOT released**。
- 分工：8220 负责计数通路/代码；本 lane 只读现网证据，未改计数代码或文件。

## 新问题节

1. **公开 nginx 行为与仓内 canonical 不一致（观察，UNKNOWN，未判 FAIL）**：
   canonical `deploy/watchdog/canonical/code.stickland.top` 把 `/healthz`
   指向 broker、`/v1/agents` 指向 relay；实测 `/healthz` 返回 codeg SPA
   HTML 200，`/v1/agents` 返回 nginx 404。可能是线上配置落后于仓内版本，
   也可能是入口层差异；无控制面读取权限，无法定因，交 keeper 复核。
2. **本 lane 的独立性边界**：执行端 lease 无容器、DB、dash 访问，五项只能判
   UNKNOWN；keeper 报告的部署事实无法在本环境内独立复现。这是环境限制，不是
   代码/数据缺陷。
3. 未发现新的代码/数据 FAIL；未写生产状态、未改 8218/8220 在飞文件。

## 登记面 / 冲突面

- 登记面：无新表、无 registry/env 改动、无 schema/DDL；仅新增本报告。
- 冲突面：8218 dash-applied、8220 spawn-count 在飞；本 lane 只读，未改其文件。
- 未直推 main；未合并 beta（分支待 keeper 按序合入）。

CANARY-02AF4FC-VERIFY-0918-DONE
