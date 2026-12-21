# Bridge 一键部署链（设计 + 可实施骨架）

入口：

```bash
python3 deploy/deploy-chain.py --help
```

目标是把下面这条长链路变成可审计、可回滚的固定顺序：

```text
提升门禁 -> 推送 main -> CNB 构建 -> 不可变镜像 smoke -> 预检
        -> 快照 -> 排空检查 -> 拉镜像 -> 按序切换 -> 部署后回测 -> 回滚
```

**本工具绝不本地 `docker build`。** GitHub 是唯一源码事实源，CNB 从 main
构建 `ghcr.io/stickland1101/bridge-{control,relay,executor}:sha-<7>`；部署侧只
`docker pull` 这个不可变 tag，然后 smoke、切换。

## 为什么需要它

- beta 长期领先 main。本次基线实测 `origin/main=ad49480`、
  `origin/beta=96719f0`：`main..beta=248`，`beta..main=0`，即 main 是 beta 的
  祖先、可 fast-forward。任务书给出的约 224 是较早的观测值，门禁以实时
  `rev-list --left-right --count` 为准，不写死数字。
- checkoutgate / capmint / wsync / gitrelay / lane 队列 / dash 等修复都已在
  beta，只有第二次完整部署才会真正上到控制面。
- 2026-12-16 relay 事故：重建时漏掉宿主 uid 与 relay 环境，派发全灭约 35 分钟。
- 5630 调研：旧切换脚本先停旧服务再构建镜像；broker 入口权限不匹配会拒绝启动。
  本链把“先 smoke、后切换”写成硬顺序。

## 不变量（脚本会检查，代码评审也必须检查）

1. **不本地打包。** `switch` 只有 `docker pull`，没有 `docker build`。
2. **不可变候选。** 只用 `sha-<7>`；`latest` 只用于比对 digest，不作为部署输入。
3. **先验证后破坏。** 镜像存在、docker smoke、预检、快照、排空检查全部通过
   之前，不停止任何旧服务。
4. **relay 合约分路径：**
   - 独立 `compose.relay.yml`：必须 `user: "1000:1000"` **且**
     `env_file: relay.env`；
   - 合并控制面 `compose.control.yml`：必须 `user: "1000:1000"` 与
     `HOME=/home/bridge`。仓内 `relay.env.example` 明确写了 relay.env 只用于
     独立单后端部署，不是控制面合并 relay 的重建路径；控制面校验
     `control.env` 的存在与 0600 权限，relay.env 若存在也校验权限但非必需，
     并在运行中核对 relay 容器是否保留了这些环境变量名。
5. **mcp-relay 的 lane_notify 能力不能静默丢。** 当前 beta 已把 aggregator
   烘进 control 镜像，仓内明确禁止再挂旧单文件 override；本工具运行
   `deploy/check_mcp_relay_override.py`（静态 + `--live`）。如果旧容器仍有
   单文件 override 挂载，则重建前必须在新 compose 中保留同一目标路径，否则
   失败；只有显式 `--allow-mcp-override-drop` 才允许丢弃（记 WARN）。
6. **broker 入口先 smoke。** 候选 control 镜像必须以 `--user 1000:1000`
   成功执行 `/usr/local/bin/cred-broker --help` 和 `cred-lease --help`；否则
   不切换。
7. **快照不含凭据。** 环境变量只存名字与 sha256，不存值；回滚前校验
   compose/对应 env 文件/broker 配置哈希未漂移。
8. **回滚顺序是切换顺序的反向。** 每个服务切换后立即健康门禁；任一失败自动
   回滚已切换服务，并再次跑 mcp-relay live 校验。
9. **DB 迁移前必须有 WAL 一致性快照。** `bridge.db` 的 schema v9/v10 是
   forward-only，旧二进制打开新库会 `schema_newer` 降级；控制面 switch 在
   停任何服务前用 SQLite online backup 抓取 `bridge.db`（含未 checkpoint
   的 WAL 帧，写入 `0600` 单文件），把 `known_good` 与五件套组件占位原样
   写入 `rollback-manifest.json`，并只在 `rollback.db_snapshot` 增加指针。
   回滚时先停新服务、原子恢复旧 DB 与清理 `-wal/-shm`、再按反向启动旧容器。
   紧急跳过自动快照只能显式 `switch --no-db-snapshot`（记录 WARN 级检查项）。

## 阶段与命令

### 0. Gate0（本 lane 的落点检查）

在控制面主机 `hcss-ecs-47d5` 上不做本任务；没有 `/work` 也不做。`/work`
存在但 checkout 没有 `.git` 时**不早退**：在会话专属 `/tmp` 子目录里通过
`cred-git-helper` 克隆 bridge 后继续。本次即按此路径执行（`/work/bridge`
不存在，克隆到 `/tmp/bridge-c2f5ecf3-*`）。

部署后回测里的 Gate0 由 `post-backtest` 重新检查：

```bash
python3 deploy/deploy-chain.py post-backtest --skip-lease --skip-clone --skip-dash
```

### 1. 提升门禁

```bash
python3 deploy/deploy-chain.py promote-gate \
  --repo /path/to/bridge \
  --test-cmd 'go build ./...' \
  --test-cmd 'go test ./cmd/bridge ./internal/relay ./internal/dash ./internal/sched ./internal/credgate ./internal/lanequeue'
```

检查项：

- `origin/main` / `origin/beta` 可解析；
- beta 有新提交，且不超过 `--max-ahead`（默认 500，防止误推历史）；
- 默认要求 main 没有独有提交（fast-forward）；否则失败；
- checkout 干净；`git diff --check main..beta` 无残留冲突标记（历史报告中的
  行尾空白只记 WARN，不阻塞已提交历史的提升）；
- `.cnb.yml` 的 main push 流水线仍包含 control/relay/executor 三 target 与
  `sha-${SHORT7}` tag；
- 配置的验证命令全部退出 0。

通过后写 manifest（默认在
`~/.local/state/bridge/deploy-chain/<时间>-promote-gate-<pid>/gate.json`），
其中 `candidate_sha/candidate_short` 就是 CNB 将要构建的提交。

**注意：** 提升后才有镜像；门禁阶段不可能做候选镜像 smoke。

### 2. 提升（默认 dry-run）

```bash
python3 deploy/deploy-chain.py promote --repo /path/to/bridge --no-tests
# 打印：git push origin <beta-sha>:refs/heads/main

python3 deploy/deploy-chain.py promote --repo /path/to/bridge --no-tests --execute
```

只用 fast-forward push，不 force、不 checkout 本地 main；执行前会再次
`ls-remote` 确认 origin/main 没在门禁后前进。若 GitHub 分支保护拒绝直推，
脚本会如实失败，应改走 PR/合并队列，不要绕过保护。

### 3. CNB 构建与不可变镜像 smoke

等 CNB 产出三个 `sha-<7>` tag 后：

```bash
# 只查 registry manifest + latest digest 一致
python3 deploy/deploy-chain.py image-smoke --candidate <beta-sha>

# 再拉镜像做 docker smoke：版本、relay uid、broker/lease 入口
python3 deploy/deploy-chain.py image-smoke --candidate <beta-sha> --docker
```

- `candidate-exists`：每个镜像的 `sha-<7>` 必须 200；
- `latest-matches`：`latest` 与 `sha-<7>` 的 manifest digest 必须相同（可
  `--no-latest-check` 关掉，但部署不应关）；
- `version-label` 必须等于短 sha；
- 镜像内 `bridge version` 必须包含短 sha；
- relay 镜像 `Config.User` 必须是 `1000:1000`；
- control 镜像以 uid 1000 执行 broker/lease 入口必须成功。

### 4. 预检（只读）

```bash
python3 deploy/deploy-chain.py preflight \
  --repo-root /path/to/bridge \
  --compose deploy/docker/compose.control.yml \
  --relay-mode control \
  --broker-config ~/.config/bridge/cred-broker.json \
  --executors-dir ~/.config/bridge/executors
```

覆盖：docker/compose 可用、relay 合约、standalone `relay.env` / control 模式
`control.env` 的权限、executors 目录对 uid 1000 可读、broker 配置 0600 且
uid 1000 可读、mcp-relay 静态/live 校验、旧 mcp override 挂载守卫、旧 relay
容器 uid/env 名保留、磁盘余量。

### 5. 切换（默认 dry-run）

```bash
python3 deploy/deploy-chain.py switch --candidate <beta-sha>
# 只打印顺序；不 pull、不 stop、不 start

python3 deploy/deploy-chain.py switch --candidate <beta-sha> --execute --yes \
  --max-live 0 --drain-timeout 300
```

执行时的固定顺序：

1. `preflight` + `image-smoke`（含 docker smoke）；
2. `drain_check`：从 dash `/api/state?full=1` 读 overview.sessions，超过
   `--max-live` 就等待；读不到即失败（不猜 0）；
3. **先 pull** 所有需要的不可变镜像；
4. 写 sanitized snapshot（容器镜像、mounts、env 名/hash、文件 hash）+ 对
   `bridge.db` 做 SQLite online backup（WAL 一致性、`PRAGMA integrity_check`
   校验、sha256/size/schema_version 记录；控制面默认路径
   `/home/collin/.local/state/bridge/bridge.db`，可用 `--db` 覆盖）；
   传 `--manifest <candidate.json> --manifest-out <path>` 时同时写出保留
   `known_good` 与五件套占位的 rollback manifest；
5. 按下面顺序逐个 `docker compose up -d --no-deps --force-recreate <svc>`，
   每个都等 healthy 并做服务探针，成功后才动下一个：

   | 顺序 | service | 失败时的含义 |
   |---:|---|---|
   | 1 | cred-broker | 凭据面起不来，立即回滚，不碰其它服务 |
   | 2 | cred-lease | 租约写不出来，回滚 |
   | 3 | relay | 派发核心，检查 uid=1000 与策略目录可读 |
   | 4 | mcp-relay | 跑 `check_mcp_relay_override.py --live` |
   | 5 | mcp-bridge | 工具桥 |
   | 6 | dash | 会话数/对账数据源 |
   | 7 | dash-tasks | 任务面板 |
   | 8 | ui-proxy | 面板入口 |
   | 9 | a2a-server | A2A |
   | 10 | executor-link | 执行端链路 |
   | 11 | transcript-sync | 转录同步 |

6. 任一服务失败：按已切换服务的**反向顺序**回滚到 snapshot 镜像，等待
   healthy，并重新校验 mcp-relay。若 snapshot 含 `db_snapshot`，回滚会在
   重启任何旧容器前先停已切换服务、恢复旧 `bridge.db`。`--no-rollback-on-fail`
   只用于调试。

容器不存在时默认跳过；`--include-missing` 才创建（例如首次启用 broker
profile）。

### 6. 部署后回测清单

一条命令：

```bash
python3 deploy/deploy-chain.py post-backtest \
  --expect-live 13 \
  --work-root /work \
  --work-repos repo-a,repo-b,repo-c,repo-d \
  --clone-repos repo-a,repo-b \
  --expect-lease <lease-id> \
  --dash-url http://127.0.0.1:8765
```

逐项证据：

- **新租约**：`bridge cred doctor -json -capability-only` 的 `ready=true`、
  `missing_keys=[]`、所有 fatal check ok；`BRIDGE_CRED_LEASE` 存在且等于期望；
  `BRIDGE_CRED_EXPIRES` 未过期。只打印 lease id/过期时间，不打印 token。
- **Gate0 PASS**：hostname 不是 `hcss-ecs-47d5`（可用
  `--allow-control-host` 显式豁免）、`/work` 存在可写、磁盘余量够、至少一个
  checkout 有 `.git`（`--allow-empty-checkout` 可放宽）。
- **/work 四仓有 `.git`**：传 `--work-repos` 则逐个要求；不传则发现至少
  `--min-work-repos`（默认 4）个真实 git 工作树。
- **多仓克隆通**：对每个 `--clone-repos`，用
  `git -c credential.helper=!cred-git-helper clone --depth 1` 克隆到唯一临时
  目录，验证 `.git` 与 HEAD；失败输出已脱敏，默认清理临时目录。
- **实活回 13**：dash `overview.sessions == --expect-live`，且
  `session_registry.live` 与期望的差不超过 `--max-session-delta`（默认 0）。
- **dash 会话数对账**：`overview.pools[].sessions` 之和等于 overview；
  `session_reconcile.ok=true`、`mismatch=false`、非 degraded（除非
  `--allow-degraded`）、每条 check 为 ok、registry vs codeg 的 delta 为 0。
- 任一项失败退出非 0；`--report` 写 JSON 证据（不含凭据）。

如果 `/work` checkout 为空，不要在这里早退：先按 Gate0 规则在 `/tmp` 克隆，
再跑回测。

### 7. 回滚

```bash
# 先看计划
python3 deploy/deploy-chain.py rollback \
  --snapshot ~/.local/state/bridge/deploy-chain/.../snapshot.json

# 真回滚
python3 deploy/deploy-chain.py rollback \
  --snapshot ~/.local/state/bridge/deploy-chain/.../snapshot.json \
  --execute --yes
```

回滚前校验 compose/对应 env 文件/broker 配置哈希与快照一致，并校验
`db_snapshot` 文件 sha256/size/schema_version/integrity；漂移则拒绝（
`--force` 才继续）。若 snapshot 含 DB 快照，先停对应服务、原子恢复旧
`bridge.db`（当前库改名保存为 `bridge.db.pre-restore-*`，清理旧 `-wal/-shm`），
再按 snapshot 的切换顺序反向恢复旧镜像；旧容器原本不存在的服务会
`docker compose rm -sf`。不 prune 镜像，保留再次回滚的能力。

也可脱离容器单独快照/回滚控制面 DB：

```bash
python3 deploy/db-snapshot.py snapshot --db /path/bridge.db \
  --out /path/run/bridge.db.snapshot \
  --manifest reports/candidate-manifest.json \
  --manifest-out /path/run/rollback-manifest.json

python3 deploy/db-snapshot.py restore --meta /path/run/bridge.db.snapshot.json \
  --db /path/bridge.db --execute --yes
```

## 文件布局

```text
deploy/deploy-chain.py              # 薄入口
deploy/deploy_chain/common.py       # Checks/命令执行/脱敏/状态目录
deploy/deploy_chain/promote.py      # 提升门禁 + fast-forward push
deploy/deploy_chain/images.py       # registry manifest + docker smoke
deploy/deploy_chain/preflight.py    # compose/relay/mcp/broker/权限预检
deploy/deploy_chain/snapshot.py     # sanitized 快照 + DB 快照联动
deploy/deploy_chain/dbsnap.py       # SQLite WAL 一致快照/校验/回滚 + manifest 指针
deploy/db-snapshot.py               # 独立 DB 快照/回滚 CLI
deploy/deploy_chain/switch.py       # 排空/拉取/按序切换/自动回滚
deploy/deploy_chain/backtest.py     # 部署后回测清单
deploy/test_deploy_chain.py         # 离线单测（不依赖 docker/网络）
deploy/test_db_snapshot_rollback.py # DB 快照/回滚回归单测
```

## 已知边界 / 后续

- `switch` 的 CNB“等待构建完成”目前由 operator 在 `image-smoke` 前确认；
  后续可接 CNB API 轮询。
- codeg 本体是宿主 systemd 服务，不在 compose 里，本链不重启它。
- `post-backtest` 的真实租约/多仓克隆必须在拿到新租约的 lane 上跑；本地
  只能用 `--dash-state-file` 等离线证据做静态回归。
- 任务书提到“mcp-relay 重建必须保留单文件挂载”，而当前 beta 的仓内文档
  与静态检查要求“烘入 aggregator、禁止旧单文件挂载”。本链按当前仓内合约
  执行，并额外保留“旧容器若仍有该挂载则不得静默丢失”的守卫；两种口径的
  最终收敛应在部署评审时确认。
