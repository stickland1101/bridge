# bridge-relay 重建规格守卫报告（2026-12-11）

完成标记：`RELAY-SPEC-GUARD-DONE`

## 1. 任务与边界

- 任务：`lab：启动` / `bridge-relay 重建规格守卫`（分支-only lane）。
- 显式远端：`https://github.com/stickland1101/bridge.git`（所有 fetch/push/ls-remote 均显式给出；未从租约文件推断远端）。
- 工作目录：`/home/collin/bridge`（控制面映射为 `/work/bridge`）。
- 实际隔离工作树：`/work/bridge/relay-spec-guard-20261211`。
- 分支：`fix/relay-spec-guard-20261211`，基于 `7a8f6c1618b090342ce145fb47a0cc4c5a949d22`。
- 执行端 hostname：`3d208985b378`；控制面 host：`hcss-ecs-47d5`（仅用于说明，未在其上重建容器）。
- 边界：未合 main、未部署、未重建生产容器、未改生产 docker；所有自愈/注入验证均在 fake docker/curl shim 下完成。

## 2. Gate0（凭据不回显）

| 检查项 | 结果 |
| --- | --- |
| `mkdir -p ~/.config/git` | rc=0 |
| 凭据复制到 `~/.config/git/credentials` | 已完成；`stat` 显示 `mode=600 size=397`，未输出内容 |
| `chmod 600 ~/.config/git/credentials` | rc=0，权限 `-rw-------` |
| `git config --global credential.helper store` | 已设置，读取值 `store` |
| `git ls-remote https://github.com/stickland1101/bridge.git HEAD` | rc=0，`7a8f6c1618b090342ce145fb47a0cc4c5a949d22 HEAD` |

报告中不含任何凭据值、token 或 header。

## 3. 两次坏规格重建的来源判定

### 3.1 结论

- **00:38 CST 与 15:29 CST 两次坏规格重建的来源是控制面上的「人工/临时直接操作路径」，不是 peer 车 agent lane，也不是仓库脚本自动触发。**
- 具体命令原文无法从当前执行端取证恢复（执行端无 docker CLI/daemon audit；`docker --version` 返回 `command not found`）。因此给出的是**路径级判定**，置信度中高；终端证据需控制面 docker audit / journal，但不在本 lane 权限范围内。
- 该人工路径最可能踩中的仓库陷阱是 `deploy/docker/compose.relay.yml` 及其 README：文件自身明确写出用它会丢掉合并 Cmd、只起 agent 后端，导致 `19002-19005` 与 `18881` 全灭，且镜像默认 uid `10001`，需要 `--user 1000:1000` 才能读宿主策略目录。这与两次事故表现（健康检查/注册端口掉线、HOME/uid 规格丢失后人工恢复）一致。

### 3.2 证据

1. **时点无代码变更**
   - 从显式远端 fetch 全量 refs 到 `refs/remotes/explicit/*` 后，`git rev-list --count HEAD` 由浅克隆计数变为 `825`。
   - 00:38 CST 对应 2026-12-10 16:38 UTC；15:29 CST 对应 2026-12-11 07:29 UTC。
   - `git log --all --since/--until ...` 在这两个窗口内**无任何提交**；限定 `-- deploy/docker deploy/watchdog` 同样为空。故不存在“脚本在事故时点被改坏后自动执行”的仓库内来源。
   - 相关提交时间：
     - `2459f33 2026-12-10T13:59:18+00:00 fix(dash): collapse offline backend cards by default`
     - `f174336 2026-12-10T18:22:08+00:00 fix(agents): converge gateway flash model pin...`
     - `242059d 2026-12-11T09:02:37+00:00 fix(docker): rename RCLONE_VERSION build arg...`
     - `7a8f6c1 2026-12-11T09:03:10+00:00 ci(cnb): report all docker target results before failing`
   - 15:38 的“恢复”使用的是旧 tag `sha-2459f33`，而非当时更新的 `f174336`，符合“人工按旧规格恢复”的描述。

2. **peer 车排除**
   - `/tmp/lane-bridge-rclone-argfix/docker-calls.log` 共 4 行，仅含 `docker login ghcr.io` 与 `docker buildx build ... --push`，无 `docker run`、`docker compose`、`docker exec`、`docker rm`，也无 `bridge-relay` 运行时调用。
   - agent lease 环境无 docker CLI（`docker: command not found`），不能对控制面容器执行 run/compose；因此 peer lane 不是来源。
   - 前探针 lane 4560 在 15:30 变为 `cancelled`、转录 2 行 0 tool 调用，说明当时派发/控制链路异常，而不是它发起了重建。

3. **15:29 事故与恢复时序**
   - 会话 `/tmp/.pi/agent/sessions/2026-12-11T07-48-09-338Z_01a26412-e3f4-725d-9cce-ab9378718467.jsonl` 的 user 背景记录：
     - “2026-12-11 15:39 solver 轮核实”：bridge-relay 于 **15:38:20 CST 重建回 sha-2459f33（非 f174336）**，`Docker health=healthy`，容器内 healthcheck `rc=0`。
     - **15:38:48** relay 日志出现 `REGISTER OK name=colab-i ... mux=v2`，执行端重新注册到 18881 组。
     - **15:16–15:33** 期间 relay 零注册、dash `adapters:0`。
     - 前一探针 lane 4560 于 **15:30** cancelled。
   - 即：15:29 坏重建 → 15:30 派发失败/探针取消 → 15:38 人工回退旧规格 → 15:38:48 注册恢复。该链条支持“坏重建发生在控制面且由人工修正”。

4. **仓库内存在可误用的非规范路径**
   - `deploy/docker/compose.relay.yml:5`：`bridge-relay 会丢弃合并 Cmd、只起 agent 后端，导致 19002-19005 与 18881 全灭。`
   - `deploy/docker/compose.relay.yml:6`：`relay 镜像默认以 uid 10001 运行，宿主挂载的 700 策略目录对其不可读 ...`
   - `deploy/docker/compose.relay.yml:10,16` 给出 `docker compose -f compose.relay.yml up -d --build` / `--profile tls` 手动命令。
   - `deploy/docker/README.control-compose.md:21` 把 relay 行描述为 `bridge executor relay -all` 且端口 `18880/18881/19001/19002`，但正确入口是 `run-control-docker.sh` 的合并 Cmd（含 `colab` 与 relay 双组），README 口径与 canonical 规格不一致。
   - `git grep -n 'compose.relay.yml' HEAD -- deploy/systemd deploy/cron deploy/watchdog` 无自动化引用（除本次新增的 canonical 禁止清单），说明它只能被人手动调用。
   - `deploy/docker/run-control-docker.sh` 的 docker run 块虽有 `--user 1000:1000`、`--network host` 等良好参数，但其 entrypoint 为 `/usr/local/bin/bridge`、Cmd 为 `control` 系列，服务于控制面而非本任务钉死的 relay 入口 `/usr/local/bin/entrypoint` + `relay`；不能直接当成 relay canonical 重建入口。

5. **取证限制**
   - 执行端 `docker: command not found`，无法运行 `docker ps/inspect` 读取事故后残留；会话转录也不含被回显的完整 docker 命令行。
   - 因此“精确操作者/精确 argv”不可恢复；本 lane 不猜测人名，只锁定路径：控制面人工临时 `docker run` / `docker compose -f compose.relay.yml` 类路径。

## 4. 单一重建入口与 canonical 规格

### 4.1 落点

- 单一入口：`deploy/relay-spec-guard.py`（可执行；唯一被支持的重建/自愈命令入口）。
- canonical 规格数据：`deploy/watchdog/canonical/relay-rebuild-spec.json`（golden copy，schema `bridge-relay-rebuild-spec/v1`）。
- 回归套件：`deploy/relay-spec-guard-regress.py`、`deploy/relay-spec-guard-regress.sh`（detached 运行器）。
- 证据：`reports/relay-spec-guard-20261211-evidence/plan-output.txt`、`regression-final.log`。

入口模式：

| 命令 | 作用 |
| --- | --- |
| `python3 deploy/relay-spec-guard.py plan` | 校验规格并打印数据化 docker-run 计划 |
| `... check` | 重建前逐项断言当前容器与 canonical 规格一致（只读） |
| `... snapshot` | 保存旧容器 inspect / ps 快照 |
| `... probe` | 启动后探针 uid/HOME/token_file/18880/18881 |
| `... rebuild` | 唯一 canonical 重建：校验 → 快照 → rm → run → probe |
| `... guard` | 漂移检测 + 告警 + 自愈重建 + 探针 |
| `... manual-plan --manual-bypass '<ticket/reason>'` | 手动兜底路径；必须显式绕过标记 + `RELAY_SPEC_GUARD_MANUAL_BYPASS=1`，否则 rc=2 |

> 直接写 `docker run`/`docker compose ...` 不受支持；手动兜底只能通过上述带标记的入口生成计划，且仍强制校验同一份 canonical 规格。

### 4.2 规格表（数据声明，逐项）

来源：用户任务给定的良好规格；仓内 `AGENTS.md` 在本 checkout 不存在（`find . -name AGENTS.md` 与 `git ls-tree HEAD | grep -x AGENTS.md` 均无结果），故以任务描述为规格源，并与仓库历史警告交叉核对。

| 项 | canonical 值 | 守卫执行点 |
| --- | --- | --- |
| 容器 | `bridge-relay` | plan/check/rebuild/guard 统一使用 |
| 镜像来源 | 仅 GHCR：`ghcr.io/stickland1101/bridge-relay:latest`，前缀 `ghcr.io/stickland1101/`；禁止 `bridge-relay:local` / `bridge-control:local`；禁止本地 build | `image.source/forbid_local_build/required_prefix` 校验；`BRIDGE_RELAY_IMAGE` 覆盖仍须满足前缀 |
| 网络 | `host` | spec 校验 + inspect `HostConfig.NetworkMode` + run `--network host` |
| 用户 | `1000:1000` | spec 校验 + inspect `Config.User` + run `--user` + 容器内 `id -u` 探针 |
| HOME | `/home/bridge` | `env.HOME == runtime.home == probes.home`；inspect Env；run `-e HOME`；容器内 `${HOME}` 探针 |
| 健康端口 | `RELAY_HEALTH_PORTS=18880,18881` | spec 校验 + inspect Env；curl `127.0.0.1:18880/v1/health` 与 `:18881/v1/health` 均须 200 |
| restart | `unless-stopped` | inspect + run |
| init | `true` | inspect + run `--init` |
| entrypoint | `/usr/local/bin/entrypoint` | inspect `Config.Entrypoint` + run `--entrypoint` |
| Cmd | `["relay"]` | inspect `Config.Cmd` + run 尾参 `relay` |
| 配置挂载 | `/home/collin/.config/bridge:/home/bridge/.config/bridge:ro` | inspect Binds + run `-v ...:ro` |
| 状态挂载 | `/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw` | inspect Binds + run `-v ...:rw` |
| 只读根 + 加固 | `read_only=true`、`tmpfs=/tmp`、`cap_drop=ALL`、`no-new-privileges:true`、`pids_limit=256`、`stop_timeout=15`、healthcheck `CMD /usr/local/bin/healthcheck` | spec 校验 + inspect + run |
| 禁止路径 | `compose.relay.yml`、`local-docker-build`、`docker-compose` | spec 校验；`build_source` 必须为 `docker-run`；compose label 视为漂移 |
| token_file | `$HOME/.config/bridge/*.token` 至少一个可读（不回显内容） | 容器内 `sh -c` 探针，依赖 HOME 展开正确 |

`plan` 输出（完整见 `reports/relay-spec-guard-20261211-evidence/plan-output.txt`）：

```text
SPEC-OK: all pinned fields present and consistent
DOCKER-RUN docker run -d --name bridge-relay --network host --user 1000:1000 --restart unless-stopped --init --read-only -e HOME=/home/bridge -e RELAY_HEALTH_PORTS=18880,18881 --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges:true --pids-limit 256 --stop-timeout 15 --health-cmd /usr/local/bin/healthcheck --health-interval 15s --health-timeout 3s --health-retries 3 --health-start-period 5s -v /home/collin/.config/bridge:/home/bridge/.config/bridge:ro -v /home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw --entrypoint /usr/local/bin/entrypoint ghcr.io/stickland1101/bridge-relay:latest relay
```

## 5. 重建前校验 / 启动后探针 / 漂移自愈

1. **重建前逐项断言**：`validate_spec()` 先校验 canonical 数据自身；`check_container()` 对 `docker inspect` 逐字段比较，输出 `DIFF field: want=... got=...`。任一差异 → `DRIFT-DETECTED` rc=1；`rebuild`/`guard` 在校验失败时**不执行 docker 变更**。
2. **启动后探针**：`probe_container()` 一次执行容器内 uid/HOME/token_file 检查，再各一次 curl 18880 与 18881（即使首个端口失败也检查第二个，避免掩盖状态）。任一失败 rc=1；`rebuild` 返回探针结果，无重复尝试。
3. **漂移告警与自愈**：`guard` 模式在 drift 时打印 `GUARD-ALERT` + 差异，`snapshot()` 保留旧 `inspect.json` 与 `ps.txt` 到 evidence 目录，然后按 canonical 规格 rm/run，再探针；失败保留快照并返回非 0。
4. **手动兜底**：`manual-plan` 缺 `--manual-bypass` 或缺 `RELAY_SPEC_GUARD_MANUAL_BYPASS=1` 均 rc=2；带标记时输出 `MANUAL-BYPASS-ACK` 且仍走同一 spec 校验。
5. **无放宽机制**：入口没有 `--force`、`--ignore-check`、`--relax` 等参数；`--spec` 仅在 `RELAY_SPEC_GUARD_TEST_MODE=1` 下允许，用于注入回归，生产路径固定读取 canonical 文件。

## 6. 坏规格注入回归与双侧对账

执行方式（detached + 日志跟随，运行器本身无定时等待）：

```bash
bash deploy/relay-spec-guard-regress.sh
REGRESSION-RC=0
LOG=reports/relay-spec-guard-20261211-evidence/regression-final.log
```

回归全部使用 fake docker/curl shim，**未接触真实容器**。结果（完整日志见 evidence）：

| 用例 | 结果 |
| --- | --- |
| 注入缺 `env.HOME` | 被 `SPEC-REJECT` 拦截，rc=1，输出含 `env.HOME` |
| 注入 `runtime.user=0:0`（root） | 被拦截，rc=1，输出含 `runtime.user` |
| 注入 `build_source=compose` + `compose_file=compose.relay.yml` | 被拦截，rc=1，输出含 `compose` |
| 漂移容器（root + 缺 HOME + compose label）→ `guard` | rc=0；告警、快照保留、canonical run 恰好 1 次、run args 无 compose 路径 |
| 无漂移容器 → `guard` | rc=0；不重建（run_count=0） |
| 探针 HTTP 500 | rc=1；两个端口各探测 1 次（curl_calls=2），无额外尝试 |
| 手动兜底无标记 / 有显式标记 | rc=2 / rc=0，输出分别含 `MANUAL-BYPASS-REJECT` / `MANUAL-BYPASS-ACK` |

双侧对账（基线 = 旧的无规格校验 ad-hoc 路径模型；候选 = 本次守卫）：

```text
BILATERAL baseline_rc=1 candidate_rc=0
BILATERAL baseline_failures=['compose_path', 'missing_HOME', 'user_root']
BILATERAL candidate_failures=[]
SYMMETRIC_DIFF baseline_only=['compose_path', 'missing_HOME', 'user_root'] candidate_only=[]
[PASS] bilateral diff is baseline-only
REGRESSION-OK
```

解读：基线会接受全部三类坏规格（故对“应拒绝”断言全失败，rc=1）；候选全部拒绝（rc=0）。对称差只存在于 `baseline_only`，候选侧没有新增失败或放宽断言。

## 7. 与现行规格逐项对照（AGENTS.md 口径说明）

本 checkout 不存在 `AGENTS.md`（已检索工作树与 `HEAD` tree），因此“现行规格”按任务文本中列出的良好规格执行；仓库内历史文档作为交叉证据：

| 任务给定规格 | canonical 数据 | 仓库史料印证 |
| --- | --- | --- |
| 独立 `docker run`，无 compose | `build_source=docker-run`，禁止清单含 compose | `deploy/docker/compose.relay.yml:5-10` 警告 compose 会灭端口/uid 错 |
| `--network host` | `runtime.network=host` | `deploy/docker/run-control-docker.sh` 使用 host 网络 |
| `--user 1000:1000` | `runtime.user=1000:1000` | `compose.relay.yml:6` 明确镜像默认 uid 10001 需显式覆盖 |
| `-e HOME=/home/bridge` | `env.HOME`/`runtime.home` 一致 | `reports/release-*`、`reports/security-*` 多处写明 relay 重建必须带 HOME |
| `RELAY_HEALTH_PORTS=18880,18881` | `env.RELAY_HEALTH_PORTS` 固定 | `README.control-compose.md:21` 端口表含 18880/18881 |
| `restart unless-stopped` | `runtime.restart` | run-control-docker.sh 同型 |
| `init true` | `runtime.init=true` | 新增显式 pin（史料未逐字出现，按任务规格执行） |
| entrypoint `/usr/local/bin/entrypoint`，Cmd `relay` | 固定字段 | 史料中控制面入口为 `/usr/local/bin/bridge` + `control`，故本任务 relay 入口单独钉死 |
| config ro + state rw | 两条 Binds 固定 | 任务给定，回归校验 Binds 字符串 |
| 镜像只来自 GHCR | 前缀 + 禁本地 tag | `docker-calls.log` 中构建产物均推送 GHCR |

## 8. 提交与推送记录

| 步骤 | SHA | push 结果 |
| --- | --- | --- |
| 骨架分支 | `7a8f6c1618b090342ce145fb47a0cc4c5a949d22` | rc=0，`ls-remote` 命中该 SHA |
| 实现 + 证据（6 files） | `9fee3ac3d410602eb6a132f16cf463ef883b93d4` | rc=0，`ls-remote` 命中该 SHA |
| 本报告最终提交 | 以本提交 push 后 `ls-remote` 结果为准（任务返回中给出） | rc=0，远端头 == 本地 HEAD |

推送命令均使用显式远端 `https://github.com/stickland1101/bridge.git`，目标 ref `refs/heads/fix/relay-spec-guard-20261211`；未推送/合并 `main`。

RELAY-SPEC-GUARD-DONE
