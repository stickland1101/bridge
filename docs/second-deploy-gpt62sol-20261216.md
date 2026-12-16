# 第二次部署：候选、切换、回测与回滚

**这是源码交付，不是上线回执。** 本 lane 只改 GitHub feature 分支；不在 `hcss-ecs-47d5` 上写入、不启动 CNB、不拉生产镜像、不改 cron/租约。以下现场步骤仅由 keeper 在授权窗口执行。

## 基线与制品

- 首轮现场版本按派单：Bridge `sha-ad49480`、Colab `6b1c968`。进窗口前回读当前运行容器 `.Image`（本地 ID）、`.Config.Image`、健康与版本；不把仓库 HEAD 当现场版本。
- GitHub（经获准的 Bridge repo-scoped Git relay）首次回读 `main=ad49480697706b20f1150f2c763bb04e6232259e`、`beta=96719f0daa5506d85925507338d0c88a9681f55c`，`main...beta` 为 `0 248`。续跑回读 `main=beta=96719f0daa5506d85925507338d0c88a9681f55c`，`main...beta` 为 `0 0`；相对首轮 Bridge 仍为 `0 248`。上线评审时重查 `git ls-remote`，用完整 SHA 做对账；有新增提交重新评审/构建，不追移动标签。
- Colab 私仓的 `main`、Codex adapter 根治提交及产物目前未独立核实。由有 **Colab 仓作用域**的 keeper 回读 GitHub、审查修复提交和 bootstrap/续租路径，记录 `fix_sha`、候选 `colab_sha`、`main_sha`；验证 `fix_sha` 是 `colab_sha` 的祖先、候选在 `main_sha` 历史内。不得使用 Bridge 租约代替、猜测提交或回用 `6b1c968`/历史镜像。无法核实即停在预检。
- GitHub 是唯一源码真源。把**最终已评审**的 `feat/second-deploy-gpt62sol-20261216` 同名分支/完整 SHA 同步给 CNB，核对 CNB checkout SHA；仅由 CNB `second-deploy-candidate-images` 构建 `bridge-control`/`bridge-relay`/`bridge-executor`。检查同一成功 run 的三条 `CANDIDATE revision=… image=…@sha256:…` 和 OCI `source`/`revision`；不会覆盖 `latest` 或 `sha-*`。Colab 用其获准的 CNB 流水线做同样绑定，确认实际仓库、架构、健康检查、镜像内隔离 probe。缺回执、标签或 digest 就不切。**禁止本地 Docker build、`compose --build`、用 `latest` 或 `:candidate-*` 标签切换。** CNB 地址字段仅作回执索引，keeper 须人工查证成功状态及输出，脚本不验证 CNB 的签名。

## 现场资料与变更边界

1. 先确定拓扑与所有启动所有者：canonical `docker run` 的 `bridge-relay`、原 control Compose 项目、Colab 原项目（历史线索 `~/colab`，不能凭此推断 Compose 文件/服务/健康端口）。查宿主 systemd/cron/watchdog 是否会重建、自动调度或刷新租约；检查 release 任务不会重启旧镜像。这个入口只接管已运行的单副本 Compose 服务，不黑箱接收 standalone legacy control、迁移项目名、开新服务/租约或切 ingress。若现场拓扑不符，保持旧服务，先给 keeper 一份适用拓扑的审阅变更与回滚方案。
2. 约 1.8 GiB / 8.7 GiB 是派单时值，不是本次实测。检查 `free`、Docker root `df`、`docker stats --no-stream`、OOM/磁盘日志、活跃/暂停的会话、正在执行或状态 `unknown` 的 lane 派发、当前 lease epoch 与轮换。预检至少 4 GiB 初始 Docker root 空间，pull/smoke/切换保留至少 2 GiB，串行 smoke 时至少 512 MiB `MemAvailable`。control/Colab 的 site 覆盖按实测限定并发和容器上限；不并跑两套生产栈，不 `docker system prune`，保留旧容器和镜像。仅在短维护窗口且能恢复旧栈才继续。
3. 用原项目目录、原 `-f` 链、原 `--env-file`、原 `-p` 及相同 Compose v2 版本导出两份 `docker compose … --profile '*' config --format json`。保留 Compose 输出的 `$$`，不用 `--no-interpolate` / `--no-env-resolution`，不要手工反转义。脚本将回放规格算出的 hash 与旧容器 `com.docker.compose.config-hash` 比较；不匹配须查清，不能绕过。记录原部署命令、健康入口与运行规格；只切单副本，不改项目、网络或命名卷，匿名/继承卷另行制定回滚方案。若须调整 Colab 健康/launch spec，提供同项目经评审的 `--candidate-colab` JSON；不从 Bridge 端口推断 Colab 健康。control 的 `--control-env` 是 **Compose 插值**，不是将任意 env 导入容器；必要的宿主 site 覆盖用 `--control-site`（例如 dash 对 Colab executor 配置目录、必要的挂载或资源上限）。确认各服务保留其权限/用户、必要的状态卷/配置/密钥文件及入口。不要把 site 配置或 secrets 添加到 Git。
4. `umask 077`，以同一部署用户、默认本地 Docker context 建持久私有目录（别用 `/tmp`，切换后 mcp-relay 仍挂载其中的单文件）。备份原站点文件与原始启动入口，记录每个启动用户及 root 的 cron/timer 状态；脚本保存调用用户的 `crontab -l` 或“无表”记录，**不改任何 cron**。实际 `relay.env` 与 `control` 插值文件自动备份；用 `--track-config` 补关键小文件（relay 控制/lease 相关配置、实际 ingress/canonical 配置、现用 override 等）。另由 keeper 安全备份 Colab 的未渲染 compose/env、原挂载目标、相关凭据文件、启动配置；若将另升 ACP 包，保留 `$DIST/rollback-$OLD_VER/` 内原 tarball、校验和及分发指针（见 `docs/acp-remote-control-image-20261214.md`）。证据目录不可对外共享：`docker inspect`、Compose JSON 和 cron 可能包含密钥。保留现有 `mcp-relay.secret`、`ui-proxy.auth`、`dash-tasks.auth` 的文件模式/所有权，不把值放进命令行或日志。
5. 统一 DB、cred/capability bootstrap、gitrelay ingress、lane 消费与热加载 **不随二进制替换自动开启**。先保持与首轮兼容的权威 JSON，评审 `BRIDGE_DB_ENABLE`/`BRIDGE_DB_DUAL_WRITE`、读写域和 SQLite 一致性快照（在线用 SQLite backup，不能单拷贝正在写的 DB 文件）。确认新旧组件可并存，避免旧写入者踩新状态；先影子比对再读切换。按 `docs/cred-broker-control-image-20261214.md` 和 `reports/cred-beta-push-scope-20261216.md` 单独评审启用/回退；cap mint 只开已审定的仓/分支范围。`/v1/git/` 上线须审阅 canonical nginx 的回环 `127.0.0.1:18996`、流式转发和 Authorization 透传，先做配置检查，未获准不 reload。热加载验证只重读 control/策略，不拿 SIGHUP 替代镜像切换。

## 源码层回归（无需 Docker daemon）

```sh
python3 -B deploy/relay-spec-guard-regress.py
python3 -B -m unittest deploy.test_second_deploy deploy.test_mcp_relay_override_persist deploy.test_lane_notify_inbox
# 可选：用现场同版本的 Compose v2 独立可执行文件检查渲染往返。
SECOND_DEPLOY_TEST_COMPOSE=/path/to/docker-compose python3 -B -m unittest deploy.test_second_deploy
```

离线 Compose 检查只调用 `config`（已用 v2.39.4 验证），另用模拟 Docker 检查切换顺序和 journal；都不能替代现场候选 smoke、生产验收或回滚演练。

## 预检 → 明确切换

候选清单只放非机密信息；替换下列占位值。`colab_smoke` 是从已核实源码/镜像确认的**无网络、自足、退出码可判定**镜像内命令，不是任意生产启动命令或含 key 的检查；不能提供就 BLOCKED。

```json
{
  "bridge_revision": "<完整 GitHub Bridge feature SHA>",
  "bridge_cnb_run": "https://cnb.cool/<成功 run>",
  "colab_revision": "<完整 GitHub Colab 候选 SHA>",
  "colab_fix_revision": "<完整 Codex 修复 SHA>",
  "colab_cnb_run": "https://cnb.cool/<成功 run>",
  "colab_service": "<核实后的既有服务名>",
  "colab_smoke": ["/<镜像内已核实的检查程序>", "<如有则填公开参数>"],
  "images": {
    "control": "ghcr.io/stickland1101/bridge-control@sha256:<digest>",
    "relay": "ghcr.io/stickland1101/bridge-relay@sha256:<digest>",
    "executor": "ghcr.io/stickland1101/bridge-executor@sha256:<digest>",
    "colab": "ghcr.io/stickland1101/colab-lab@sha256:<digest>"
  }
}
```

```sh
# 授权的 keeper；从已评审 GitHub feature checkout，变量显式赋真实值。
umask 077
python3 deploy/docker/second-deploy.py preflight --host "$HOST" --bundle "$BUNDLE" \
  --manifest "$MANIFEST" --colab-checkout "$COLAB_CHECKOUT" \
  --current-control "$OLD_CONTROL_JSON" --current-colab "$OLD_COLAB_JSON" \
  --control-env "$CONTROL_ENV" --control-services mcp-relay dash
# 示例只列两项；显式列全本窗口要更新的已运行 control 服务。
# 按需要加 --control-site、--candidate-colab、重复 --track-config。
```

预检不停止/重建旧服务，不改 cron。验证 GitHub SHA/Colab 祖先、逐个 `docker pull` by digest + OCI/ID 校验；串行跑 `(relay, executor)` 注册/转发/可写 workspace、control 假 key 及默认关闭、baked aggregator SHA/只读挂载的 MCP `tools/list` 和 `lane_notify` 去重、Colab 隔离 probe，以及 canonical relay 真入口的 `network=none` + 独立状态 tmpfs（生产 env/config 仅读；无外部联通）。隔离 MCP **无真实 key、无 broker socket、无宿主 PID**。`SECOND-DEPLOY-PREFLIGHT-OK` 后核对 receipt、全部旧 ID/启动规格、旧镜像 rollback tag、旧 relay 保留名和现场 diff。任何一项失败都不要切换。

确认现场 drain：暂停新派发/轮换，已在途 lane 结算或显式留 `unknown` 并人工对账；不要将 `unknown` 自动重试。记录未恢复的会话/暂停租约及其 owner。只有预检通过后才允许按现场计划暂停会与切换竞态的 cron/timer 或旧 launcher（保留 Colab 无关 keepalive），确认不会由外部重建；无需自动批量改 cron。核对配置未变、旧容器仍健康，有备用维护通道后：

```sh
python3 deploy/docker/second-deploy.py switch --host "$HOST" --bundle "$BUNDLE" --drained
```

先 canonical relay，以 `--user 1000:1000 --env-file /home/collin/.config/bridge/relay.env`、512 MiB、预拉 digest 重建；不经 Compose 接管 relay。先做隔离复查，旧容器改名保留，健康/inspect 和生产 18880/18881/18882 `/v1/health` 逐组通过才继续（任何合法子集须有 18881，规格与实际策略需一致）。然后逐一切选定 control 服务与原 Colab 服务（`--no-deps --no-build --pull never --wait`），不动无关服务；mcp-relay 保留 `deploy-overrides/codeg-mcp-workspace.py` 只读单文件挂载、broker 所需的 `/tmp`/宿主 PID，并通过 live env/mount/hash 检查。`SECOND-DEPLOY-SWITCHED` 只证明容器阶段过关。不要调用会先停服务、改 cron、再本地 build 的 legacy `run-control-compose.sh`。

Executor digest 的通道是与 Colab 已审阅的租约发布配置一致；container smoke 不会替换任何执行端。若现场走 `/data/acp-binaries` 或另一份 executor bootstrap 工件，须有单独的 CNB 制品/校验、旧配置及回退票据。先建一个 canary 新租约，通过下表再放量；旧租约不能当部署验证。

## 生产验收（逐项留 UTC、版本/ID、结果、证据路径；敏感字段脱敏）

| 关卡 | 通过标准 |
| --- | --- |
| 四仓 beta push | `bridge`、`colab-lab`、`one-agent`、`newapi` 各自使用自己精确绑定本仓 `beta` 的短租约；keeper 事先批准各仓测试提交。在隔离 checkout 依次验证实际正常 push，逐仓 `ls-remote refs/heads/beta` 核对提交；只读 `ls-remote` 或 `--dry-run` 不算 push 通过。不跨仓复用、不用 wildcard、不 force；负向范围检查按 `reports/cred-beta-push-scope-20261216.md`，不尝试改无授权分支。 |
| dash 会话数 | 对账 `/api/state` 和 UI 四池 active live 去重会话/总和，对照 relay/codeg 实时会话事实。覆盖断开/stale、重连；不把 agent 数与 `health.active`/exec 槽位算入，缺数据显式标 degraded（`reports/dash-session-count-v2-20261216.md`）。 |
| lane 队列补位 | 用获准的空闲 canary 队列、受控容量上限和可核验的小任务，提交超过 cap 的队列，证明满槽时排队、完成（没有自动回调时按已核对的回执调用 `bridge laneq complete`）释放一个槽后，下一项自动补位且只派发一次。保存 `bridge laneq list -json`、dispatch/runner receipt 与任务 ID；`unknown` 人工对账而非自动重试（`docs/lane-queue-mvp-20261216.md`）。 |
| units 证据行 | 用切换后新建租约的 bootstrap stdout `__EXECUTOR_UNITS__`、`/work/.executor/evidence.line`、`evidence.json` 和 `/work/.executor/units/` 对账所选 profile、单元版本/来源、执行端 `bridge --version` 和新 lease id/epoch/时间，不拿旧文件存在当通过。 |
| `lane_notify` | 真实新 lane session 走生产 MCP `tools/list` 有 `lane_notify`，三个 blocked tools 不可见；调 `start`/`milestone`（canary，唯一 lane/attempt），同 seq 重发返回 `dedup` 且控制面 inbox 只落一条。核对 id/marker 与任务回执；另外验证 `check_user_feedback` 的真实 broker round-trip，报 ENOENT 时不可用隔离 smoke 抵销。 |
| Codex adapter | 从实际已核验修复 SHA 的 Colab 新租约启动 Codex ACP canary，验证 adapter 注册、一次完成 turn 和 lease 轮换/重连后再次成功，记录脱敏 session/lease ID、bootstrap 版本和退出状态；green health/旧租约/Codex 二进制存在均不算。 |
| Checkout readiness | canary 测合法 repo 的 `.git`、HEAD、origin 可达后才绑定；模拟缺失/坏 checkout 验证只修一次、失败报 `checkout_not_ready` 且不派发，与 rollback/same-lane receipt 对账（`reports/checkout-readiness-gate-v2-20261216.md`）。 |
| epoch/heartbeat/mailbox、热加载和 DB/gitrelay | canary 核对新旧 lease epoch 切换、心跳/陈旧写入与 mailbox 收件去重；交叉核验 JSON/DB（未启用记待验）和可逆 SIGHUP policy 改动；需启用 gitrelay 才验经 nginx 的实际 credential-scope 请求、有效/无效授权及大响应流式转发。不得以 TCP 200 代替功能回测。 |

## 回滚

1. 任一前置失败：保留旧栈和 cron，只留预检失效记录/镜像；不要运行 switch。切换子项明确失败时按 journal 回退；遇 `CUTOVER STATE UNKNOWN`、relay guard 的 `RELAY-STATE-UNKNOWN`、超时或中断，先看 `$BUNDLE/receipt.json`、私有 `relay-*.log` 和现场 Docker，确认没有未完成的变更后再回退。处理过的服务、旧容器 ID、保留名、旧镜像和 JSON 固化在 `$BUNDLE`。崩溃/租约迁移/验收失败时，由 keeper 持相同持久 bundle 恢复；先停止新派发与新租约轮换，确认没有另一个重建进程。
2. 恢复站点实配/原挂载路径（如有改动，经变更评审先恢复；不要覆盖在线状态/secret），再执行 `python3 deploy/docker/second-deploy.py rollback --host "$HOST" --bundle "$BUNDLE"`。按记录倒序复原旧 Compose 规格和旧 image ID；relay 校验保留容器 ID、移除本次替换容器、给旧 relay 改回原名并启动；不重拼旧 env、不从可变标签 pull。不要清理有回退用途的 tag、保留容器或 mcp override 路径。
3. `ROLLBACK INCOMPLETE` 或保留容器/镜像、文件校验失败：保留故障证据，不重复暴力重建。由 keeper 对照 `*.inspect.json`、`*.old.json` 和现场 ID 逐项恢复（Compose 仅明确服务、`--pull never --no-build --no-deps`）；若异常容器占名，先识别所有者，不删除未知实例。最后重跑旧健康/鉴权/端口，核对新旧 lease、任务 dedup、dash 计数和当前用户及 root 的 cron/timer；仅还原本窗口变更的条目，避免批量覆盖其他作业。SQLite/持久数据按有写入的变更单独对账，不把镜像回滚当数据回滚。恢复旧执行端分发指针（若曾更新），用新旧版本报告确认；验收以前不要恢复全量派发。
