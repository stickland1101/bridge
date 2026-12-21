# 可观测性与安全取舍

> 背景：2026-11-24 代码规范审计 Top 10 #8（配置散落、无集中校验）、#9
> （无结构化日志、无 metrics、/v1/health 免签、SSH accept-new）。
> 本文档记录本次修复引入的机制与**有意保留**的取舍；凡是写着“可接受”
> 的地方，都是“在当前部署形态下成立”的结论，部署形态变了要重评。

## 1. 配置集中校验：`internal/config`

- 唯一入口：`config.LoadFromEnv()` / `config.Load(lookup)`，覆盖 43 个
  环境变量（token / relay 监听 / 调度与租约文件路径 / 会话容量与回收
  时限 / reaper 开关 / 运行时租约身份），见 `config.EnvKeys()`。
- fail-closed：类型错误（`BRIDGE_SESSION_MEM_MB=abc`）、范围错误
  （`SessionMemSafety < 1.0`、`SessionMin < 1`、负时长）、非法路径
  （相对路径）、非法日志级别都会返回聚合 error，调用方不得忽略。
- `RELAY_LISTEN` 必须绑回环（127.0.0.1/::1/localhost），端口 1–65535；
  合并模式（`RELAY_POLICY_DIR` 非空）下由策略保证回环，见
  `config.CheckRelayEnv`。`BRIDGE_SCHED=off|0|false` 是策略关闭开关，
  不是路径，不按路径校验。
- `ValidateForServe()` 追加 serve 的必填项：`BRIDGE_TOKEN` 为空或
  短于 24 字符拒绝启动，与 `cmd/bridge/serve.go` 原有规则一致。
- `bridge config check` 已复用：`relayEnvDrift` / `nginxDrift` 现在是
  `config.CheckRelayEnv` / `config.CheckNginx` 的薄 wrapper（行为不变，
  旧单测仍通过），并新增一档 `env` 检查，对当前进程环境跑
  `config.LoadFromEnv()`，非法值与文件漂移同格式报告。
- **未收敛**（仍散落在各调用点，下一步再收）：`cmd/bridge/shim.go`
  （12 处）、`cmd/acp-remote/main.go`（7 处，adapter 侧）、
  `internal/server/exec.go` 的 `BRIDGE_REMOTE_AGENT_DIR` /
  `BRIDGE_REMOTE_SESSION_DIR`、`BRIDGE_TRACE_ID` 等透传类变量。
  透传变量收敛时要小心：它们是“原样透传给子进程”的语义，不是
  “本进程的配置”，校验规则不同，不能直接套 `Validate()`。

## 2. 结构化日志：`internal/logx`

- `logx.Install()` 在 `cmd/bridge/serve.go` 的 `cmdServe` 启动路径安装
  一次（幂等）：`log/slog` + JSON 输出到 stderr，每行含
  `time` / `level` / `msg` 及结构化字段。
- 级别由 `BRIDGE_LOG_LEVEL` 控制（debug|info|warn|error，默认 info；
  非法值回落 info 并写一条告警）。新代码用 `logx.Default().Info(...)`
  记结构化日志。
- **迁移状态（2026-11-24 实测）**：`slog` 在 `internal/logx` 之外
  仍是 0 处。未迁移的 `log.Printf` / `log.Fatalf` 调用点共 54 处
  （不含注释与 wrapper 定义本身）：

  | 文件 | 处数 | 备注 |
  | --- | --- | --- |
  | `cmd/bridge/serve.go` | 19 | 含 4 处 `log.Fatalf`（-connect/token 校验），迁移时须保留“记日志后退出”语义，不能只换成 `slog.Error` |
  | `cmd/bridge/relaygroups.go` | 15 | relay 多 group 日志 |
  | `cmd/bridge/relay.go` | 13 | relay 启动/热加载日志 |
  | `cmd/bridge/mcpbridge.go` | 3 |  |
  | `cmd/bridge/uiproxy.go` | 3 |  |
  | `internal/dash/procs.go` | 1 | kill 审计日志，迁移时优先带上结构化字段 |
  | `internal/server/server.go:735` | 1（定义） | `logf` wrapper，是 server 包全部会话日志的唯一漏斗，迁它一处等于迁一片 |
  | `internal/relay/relay.go:304` | 1（赋值） | `cfg.Logf = log.Printf`，relay 的日志注入点 |

  建议迁移顺序：`logf` wrapper → `serve.go` 的运行期日志 →
  `relay*.go` → 其余。`log.Fatalf` 全部保留退出语义。
  标准 `log` 包的输出未被重定向：迁移完成前新旧两种格式会并存，
  这是有意的（避免一次改动改变全部日志格式）。

## 3. Metrics：`internal/metrics` 与 `GET /metrics`

- 零外部依赖：`sync/atomic` 计数器，不引入 prometheus 客户端
  （执行端是单二进制、反向隧道部署；以后要接 Prometheus 时，在
  `handleMetrics` 里把 `Snapshot` 转成 exposition 格式即可，计数点不用动）。
- 计数器（进程重启即清零，趋势由外部采集方维护）：
  - `sessions_current` / `sessions_total`：`startSession` 成功建好时
    +1，`session.run()` 终点 `smgr.remove` 后 −1，严格配对；
  - `reaps_queued` / `reaps_zombie` / `reaps_remote_idle`：reaper 真实
    断开才记，dry-run 与断开失败不记；
  - `relay_health_checks`：`/v1/health` 访问次数——relay 的健康探活
    就是调它，所以这个数同时是 relay 探活次数。
- 端点：`GET /metrics`（非 GET 返回 405），JSON 输出。执行端返回计数器 +
  嵌套 `memory`（Go runtime / 当前进程 cgroup v2 水位）；relay 也提供
  `GET /metrics`（`name/uptime_s/agents/enabled/memory`）。`memory` 口径与
  字段见 `docs/container-memory-limits.md`。真实采样：

```json
{"max_sessions":2,"name":"bridge","reaps_queued":1,"reaps_remote_idle":1,"reaps_zombie":0,"relay_health_checks":2,"sessions":0,"sessions_current":0,"sessions_total":1,"uptime_s":0,"memory":{"rss_mb":12,"cgroup_readable":true,"gomemlimit_bytes":67108864}}
```

  其中 `sessions` / `max_sessions` 是 server 自身的槽位计数，
  `sessions_current` 是 metrics 的会话计数（两者应一致，可互相校验）。
  `memory.cgroup_readable=false` 时 cgroup 数字不可信，不能当成 0 使用。
- **免签取舍（与 `/v1/health` 同款）**：只读计数器与当前进程内存水位，不含
  token、不含主机画像（不输出 cgroup 路径/主机名/环境）、不含任何写操作；
  执行端只跑在反向隧道上，调用方是同一内网的 relay/控制面。不要在这里加
  高基数标签或主机画像，否则免签的前提不再成立。

## 4. `/v1/health` 免签取舍（显式记录）

- 现状：`internal/server/server.go:197` 的 `/v1/health` 未包 `s.auth`，
  其余 11 个端点全部包了；`/` 首页同样免签。
- 泄露面：会话数/容量/内存水位/负载/租约状态等只读信息；不含 token、
  不含密钥指纹、不含主机画像（画像走签名的 `/v1/sysinfo` 与 `/v1/procs`）。
- 可接受的理由：
  1. 执行端只跑在反向隧道上，不直接监听公网端口，调用方是同一内网
     的 relay/控制面；
  2. 健康探活必须在鉴权建立前就能跑（隧道刚接上时还没有签名上下文），
     给它加签等于让探活依赖探活对象本身。
- 边界：不要往 `handleHealth` 里加 token、密钥指纹或主机画像；
  一旦加了，免签的前提即失效，必须改包 `s.auth`。
  注释已写在 `Handler()` 注册处与 `handleHealth` 函数头。

## 5. SSH host key pinning（替代 `accept-new`）

- 问题：`StrictHostKeyChecking=accept-new` 会在首次连接时无条件信任
  对方出示的 host key，中间人只要抢在第一次连接前就能永久冒充执行端。
- 方案（4 处全改，无功能性 `accept-new` 残留）：
  - `deploy/ssh-known-hosts.sh`（新增）：`ensure_known_hosts <host> [port]`
    用 `ssh-keyscan` 拉取 host key，校验可解析指纹（`ssh-keygen -lf`），
    若设置了 `EXPECTED_HOST_FINGERPRINT`（形如 `SHA256:xxxx`，可从已信任
    的 known_hosts 用 `ssh-keygen -lv -F <host> -f ~/.ssh/known_hosts`
    查到）则逐个比对，不匹配拒绝写入；写入 `~/.ssh/known_hosts`（0600），
    已 pin 则直接复用（幂等，`ssh-keygen -F` 能处理 hashed 主机名）。
  - `deploy/offload-keepalive.sh`（3 处）：每次运行先 `pin_host_key`，
    之后全部连接用 `StrictHostKeyChecking=yes` +
    `UserKnownHostsFile=$HOME/.ssh/known_hosts`。pin 失败不静默回落
    accept-new：本次 ssh 会失败，下次 cron 再试（fail-closed，自愈）。
  - `deploy/docker/entrypoint-path-mirror.sh`（1 处）：容器内只能看到
    baked 的入口脚本与挂载的 `~/.ssh`，拿不到 helper 文件，因此 pin
    逻辑内联在脚本里（canonical 版本见 `deploy/ssh-known-hosts.sh`，
    两处语义一致）。**注意：本文件是 bake 进镜像的，改动需重新构建
    镜像才对运行中容器生效。**
- 验证（2026-11-24 实测）：`ssh-keyscan` 扫到的三个指纹与控制面
  `~/.ssh/known_hosts` 已 pin 的完全一致（ED25519
  `SHA256:Xbveq54KONXXMXz/BIdEsh9pB4S/TKNrWf4zVlmr4lI`、RSA
  `SHA256:4J66kR7TPXicl7ByeGgOnOHO2l/E/IklNykPc7mxmEU`、ECDSA
  `SHA256:E4DcIha/HaM29H2Y8oSgy4kfvmRJynoaGuWyzgo6Z2E`）；空 HOME
  下首次 pin 写入 0600 文件，`StrictHostKeyChecking=yes` 实连
  `root@8.219.203.228 true` 成功，二次运行为 no-op。
- **残留风险（诚实记录）**：未设 `EXPECTED_HOST_FINGERPRINT` 时，
  首次 pin 仍是 TOFU——信任的是当次扫描结果。风险窗口已从“每次
  accept-new”收敛到“首次 pin 的那一次”，且 pin 住之后中间人换 key
  会立刻导致连接失败而不是静默接受。生产上应在首次部署时把
  `EXPECTED_HOST_FINGERPRINT` 写进部署环境做带外校验。
- 行为语义未变：keepalive 的重试/探活/重建逻辑一字未动；live
  `known_hosts` 早已 pin 住执行端 key，日常运行中 `ensure` 是 no-op。
  完整 `offload-keepalive.sh` 未做全量实跑（会触碰 live 隧道），只验
  了 pin 逻辑与 `bash -n` 语法。

## 6. 已知遗留问题

- `bridge config check` 在非 root 用户下跑会报 relay.env“读取失败”
  （`/etc/bridge/relay.env` 是 root 0600），这是权限问题不是漂移；
  systemd timer 里它是以 root 跑的，不受影响。
- `internal/config` 的 `LoadFromEnv` 只在 `config check` 里被调用；
  `serve`/`relay` 的旗标+env 解析尚未改走它（避免一次性改动启动路径），
  下一步是将 `serve.go` 的 `envInt64`/`envFloat64`/`envDuration` 迁移
  到 `config` 包。
- metrics 是进程内计数，重启清零；如需历史趋势，需由控制面/dash
  定期拉 `/metrics` 后外部存储。
- `deploy/docker/entrypoint-path-mirror.sh` 的改动需重新构建镜像才生效；
  在此之前运行中容器仍用旧的 accept-new 入口。
