# channel-health wiring 后继（0848）结算

- marker：`CHANNEL-HEALTH-NEXT-0848-DONE`
- 任务分支：`fix/channel-health-next-0848-20261223`
- Base / 合入目标：`beta` @ `b30a096`（`docs(reports): record branch deletion 403 for merge 0648`）
- 隔离目录：`/work/bridge-channel-health-next-0848-0848`（独立 clone；remote 为 broker URL）
- 会话目录：`/tmp/channel-health-next-0848-0848`
- 结论：修完任务书列出的两个新问题——(1) 生产 probe 无 timer/cron 接线；(2) `bridge exec` 未接 `router.Logf`。两项都做成真实接线 + 逃生开关，并给出两种部署形态的冷启真行证据。

## 改动

| 文件 | 改动 |
|---|---|
| `cmd/bridge/exec.go` | `installExecRouterLog` 在加载配置前接 `router.Logf` 到 stderr；`-router-log`（默认 `BRIDGE_EXEC_ROUTER_LOG`=true）为逃生开关，关闭时显式置 no-op。 |
| `cmd/bridge/exec_router_log_test.go` | 接线/逃生/flag 优先级单测。 |
| `deploy/channel-health-probe/run-probe.sh` | 单一运行入口：env 文件加载、逃生开关、flock、timeout、`channel-health probe`。 |
| `deploy/channel-health-probe/install.sh` | 幂等安装器：`--ensure/--enable/--disable/--status/--check/--dry-run`；cron 或 systemd 单目标；冲突不覆盖；双调度检查；节奏/入口一致性检查。 |
| `deploy/channel-health-probe/deploy-ensure.sh` | 生产入口：user systemd 可用装 timer，否则 cron；新调度成功后再移除旧调度。 |
| `deploy/systemd/bridge-channel-health-probe.{service,timer}` | 5 分钟 timer 形态。 |
| `deploy/cron/bridge-channel-health-probe.cron` | `*/5` cron 兜底形态。 |
| `deploy/test_channel_health_probe_install.py` | 安装器/运行入口回归 7 例。 |
| `docs/channel-health-probe.md` | 接线、逃生、shadow 切流条件与 ≤24h 出口。 |
| `docs/lifecycle-registry.md` | 登记 6 个 env + 2 个 kill-switch 行。 |
| `Makefile` | `test-channel-health-probe`、`channel-health-probe-{install,check,ensure,status,disable}`。 |

## 验证（逐字命令与结果）

整树门：

```text
$ go test ./... -count=1
go_test_all_rc=0
（输出无 FAIL/panic；末尾为 scripts/acceptance/... 与 test/a2a 各包）
$ go vet ./cmd/bridge ./internal/channelhealth ./internal/router
vet_rc=0
```

安装器/运行入口回归：

```text
$ python3 deploy/test_channel_health_probe_install.py
Ran 7 tests in 1.218s
OK
（ensure 幂等 / 冲突不覆盖后 --enable 采纳 / 逃生移除 / dry-run 零写 /
  systemd 两 unit + 形态一致 / 双调度失败 / wrapper 参数+env 文件+逃生）
```

channel-health 真实本地假上游冒烟：

```text
$ bash test/channel_health_smoke.sh /tmp/channel-health-next-0848-0848/bridge
smoke_rc=0
SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed
（另含 probe ok / 401-402 单确认 / 429-503 双连续 / half-open 双 200 /
  TEMP 观察门槛 / forbidden 族拒绝 / status freshness 等断言）
```

exec router.Logf 真调用（重复后端名触发 router 告警）：

```text
$ bridge exec -why -config /tmp/.../exec-cfg.json          # rc_on=0
[bridge] router: BACKEND-NAME-CONFLICT canonical=unicom names=[unicom agent] action=keep-all exit=2027-01-04
[bridge] router: health probe agent failed (attempt 1/3): ...
$ bridge exec -why -router-log=false -config /tmp/.../exec-cfg.json   # rc_off=0
（无任何 router: 行）
```

部署形态冷启（systemd，租约内，隔离 HOME，本地假上游）：

```text
ExecStart 取自已安装 unit 并把 %h 展开到隔离 HOME：
/bin/sh -c '<home>/bridge/deploy/channel-health-probe/run-probe.sh >> <home>/.local/state/bridge/channel-health-probe.log 2>&1'
coldstart_rc=0
日志：subq state=closed classification=ok http=200 requests=2 ...
state 文件：exists
逃生：escape_rc=0 state_unchanged=yes
日志尾：channel-health probe disabled (BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED)
```

部署形态冷启（cron fallback，同一 wrapper）：

```text
cron 行把 /home/collin 展开到隔离 HOME 后执行
cron_coldstart_rc=0
日志：subq state=closed classification=ok http=200 requests=2 ...
state 文件：exists
```

## 登记面清单

- registry/env 登记：已登记 `BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED`、`BRIDGE_CHANNEL_HEALTH_ENV_FILE`、`BRIDGE_CHANNEL_HEALTH_CONFIG`、`BRIDGE_CHANNEL_HEALTH_LOCK`、`BRIDGE_CHANNEL_HEALTH_TIMEOUT`、`BRIDGE_EXEC_ROUTER_LOG`；kill-switch 行 `channel-health-probe-disabled`、`exec-router-log-off`。`python3 scripts/validate-lifecycle-registry.py` -> `GREEN ... rows=113 ... kill-switch=26`。
- 双写面：无。同一时刻只允许一个调度（timer 或 cron）；`--check` 对并存报 `DUAL-SCHEDULER`。probe state 仍由 `ProbeAll` 单写者持有 state 锁。
- 与在飞/已结算未合支冲突面：远端存在同域在飞分支 `fix/channel-health-probe-ticker-20261223`、`fix/channel-health-router-consume-20261223`、`fix/channel-health-wiring-0803-20261223`、`fix/channel-health-wiring-r2-20261223`。它们改 `internal/channelhealth/*`、`cmd/bridge/channelhealth.go`、router gate；本分支只改 `cmd/bridge/exec.go`（router 日志全局）、新增 deploy 文件、Makefile 与 registry 行，未改上述文件。registry 表格是共享文本面，合入时以重新跑 validator 为准。
- schema/表：无。未新增/修改 DB schema、表、迁移。

## READINESS 轻表

| 资源 | 不存在/空/旧版时行为 |
|---|---|
| cron 目标 | `--ensure` 创建一次；已一致静默；内容不同为冲突，不覆盖。 |
| systemd unit 目录 | `--ensure` 创建；真实 owner 目录才默认激活 timer；自定义目录需 `--activate`。 |
| probe env 文件 | 可选；不存在时直接用进程环境与 CLI 默认值。 |
| probe config | 未设置时用 `bridge channel-health` 内建默认（env 引用）；显式路径缺失则 CLI 报错非零。 |
| probe state | 缺失=空 state，所有 channel `no_data`（不伪装 healthy）。 |
| 旧调度/手装 crontab | 安装器只管理自己的目标；手装行不自动删（owner keeper）。 |
| 旧 bridge 二进制 | wrapper 检查可执行；本机 `/usr/local/bin/bridge` 为旧版时冷启会 `unknown command: channel-health`（冷启证据中显式用本分支构建的二进制）。 |

## Shadow / 切流

本接线不是 shadow-only：装好后就是唯一探活写者，直接写真实 state。若某环境先观察，`docs/channel-health-probe.md` 已写切流条件（连续 3 轮 rc=0、status 无 errors、state_missing=false）与 ≤24h 出口（满足则 24h 内转正式调度；不满足则 24h 内回滚并记录，禁止无限期 shadow）。

## 新问题

- 会话迁移（网关错误）导致上一容器的隔离 clone 消失；本分支已在新宿主从 `beta` 重建 clone 后继续，未丢代码改动。无未解决代码新问题。
