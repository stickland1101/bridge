# mcp-relay lane_notify override 持久化审计 v2（MCP-RELAY-NOTIFY-OVERRIDE-V2-DONE）

- 分支：`fix/mcp-relay-notify-override-v2-20261216`
- marker：`MCP-RELAY-NOTIFY-OVERRIDE-V2-DONE`
- 基线：`origin/beta` = `a7e1e60186f9b8915c1125a85a37b7f00ee4c672`
  （任务所述 `ea22ca9` 已核为其祖先：`git merge-base --is-ancestor ea22ca9 HEAD` 通过；
  PLAN 记 5434 merge 批 3b6d51c 已在该谱系内）
- 隔离目录：`/tmp/lane-lane-notifyovr1448/repo`（git worktree，唯一后缀）
- 性质：只改本分支；**未合入、未构建镜像、未部署、未重启任何容器**，未读真实密钥。
- Gate0：`hostname=f23b6b34a5f3`（非 `hcss-ecs-47d5`），`/work` 可写，
  `df /work` 可用 106G（>20G 门限）。lane-notifyovr1448 start seq=1 已落盘。

---

## 1. 审计结论：beta 已完整部分（前次 MCP-RELAY-OVERRIDE-PERSIST 已落地）

| 契约 | 证据路径 |
|---|---|
| control 镜像烘入 aggregator | `deploy/docker/Dockerfile:351` `COPY deploy/codeg-mcp-workspace.py /usr/local/bin/codeg-mcp-workspace` + `chmod 0755` + `test -x` |
| compose 指向镜像内路径、不依赖旧 checkout | `deploy/docker/compose.control.yml:239` `CODEG_MCP_BIN: /usr/local/bin/codeg-mcp-workspace`；mcp-relay 无单文件/override 挂载（278-280 注释 + 静态校验） |
| BLOCKED_TOOLS 固化三件套、不含 lane_notify | `compose.control.yml:241`；`deploy/codeg-mcp-relay.py` 默认名单一致 |
| 仓内工具表含 lane_notify 定义/handler | `deploy/codeg-mcp-workspace.py` `WORKSPACE_TOOLS` 中 `"name": "lane_notify"`、`def lane_notify(`、`name == "lane_notify"` dispatch |
| check_user_feedback 不被封、broker 门存在 | relay 默认/ compose BLOCKED 均不含它；aggregator `BROKER_TOOLS = frozenset({"check_user_feedback", "get_session_info"})`（`deploy/codeg-mcp-workspace.py:1042`）——其工具**定义**在原生 codeg-mcp 子进程（镜像外挂载的 `/usr/local/bin/codeg-mcp:ro`），aggregator 侧契约即 broker 门 + 转发，见 §5 新问题 |
| 重建命令自包含 | `deploy/docker/README.control-compose.md:100-107`：`docker build --target control`（COPY 来自构建上下文）→ `up -d --force-recreate mcp-relay` → `check_mcp_relay_override.py --live`，不引用控制面旧 checkout/手工挂载 |
| 既有静态/live 校验 | `deploy/check_mcp_relay_override.py`（前次已在 beta）+ `Makefile` 的 `test-mcp-relay-override` 目标 |

即：**重建路径本身完整**。但“缺失时 fail-loud”在四处不完整——工具丢了不会在
构建/启动期炸，只会静默降级，直到 lane 事后发现工具不存在。本分支补这四处。

## 2. 缺口与修复（本分支）

| # | 缺口 | 修复 |
|---|---|---|
| 1 | relay 默认 `CODEG_MCP_BIN` 回落宿主 wrapper `/home/collin/.local/bin/codeg-mcp-workspace`：compose env 一旦丢失就静默依赖旧 checkout | `deploy/codeg-mcp-relay.py` 默认改为 baked `/usr/local/bin/codeg-mcp-workspace`；历史宿主裸跑 `deploy/offload-keepalive.sh` 改为显式 env 指向 wrapper（行为不变、意图显式） |
| 2 | relay `main()` 不校验 aggregator 就 listen：镜像缺文件/旧 override 盖工具表时 TCP 健康检查仍绿（`healthcheck-tcp` 只建连），lane_notify 静默消失 | relay 新增 `aggregator_problems()` 启动门：缺文件/不可执行/缺 lane_notify 定义·handler·dispatch/缺 `BROKER_TOOLS` 中 check_user_feedback/BLOCKED 封禁必备工具 → 打日志 `aggregator check failed` 并退出（不监听）；显式 `CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK=1` 仅测试/调试逃生口（compose 禁设，见下） |
| 3 | Dockerfile 构建期只有 `test -x`：烘入文件丢了工具定义也能构建成功 | control 阶段 RUN 增加 grep 断言：`"name": "lane_notify"`、`def lane_notify(`、`check_user_feedback`、`BROKER_TOOLS`，缺失构建失败 |
| 4 | `check_mcp_relay_override.py` 只验 `WORKSPACE_NAMES` 含 lane_notify：删 handler/dispatch、删 broker 门、relay 默认路径回退宿主、compose 设 skip、删构建断言等变异全部漏检；`run-control-compose.sh` 破坏性步骤（停旧进程/注释 cron）在校验之前 | check 脚本扩展：加载 aggregator facts（WORKSPACE_NAMES + handler callable + BROKER_TOOLS + RETIRED 名单）、文本断言 dispatch/handler、relay 默认路径与启动门存在性、compose 禁 skip、Dockerfile grep 断言存在性、run 脚本 `set -euo pipefail` + 预检在 `=== 1.` 之前 + 末尾 `--live`；live 探针新增 broker_tools/lane_notify_callable/skip-env/封禁 check_user_feedback 断言。run 脚本新增预检段（step 0a）与末尾显式失败退出 |

附带发现并修复的既有测试缺陷：`deploy/test_mcp_relay_override_persist.py`
的 fixture 未拷贝 `executor_target.py`，relay 子进程加载 BLOCKED 名单必失败，
而旧变异断言（`"BLOCKED_TOOLS" in errors`）被加载错误文本误命中——即旧的
relay-default 变异测试是**假绿**。本分支把 `deploy/executor_target.py` 纳入
fixture 后重验，变异均按真实原因被检出。

## 3. 验证（本机执行）

环境：`hostname=f23b6b34a5f3`，executor 无 docker（`docker: command not found`），
Python 3 / Go 1.27.5。镜像构建与 `--live` 留待部署后回测（见 §4）。

```text
python3 deploy/check_mcp_relay_override.py        # PASS static / MCP-RELAY-OVERRIDE-CHECK-OK
python3 deploy/test_mcp_relay_override_persist.py # 39 tests OK（前次 17 + V2 新增 22：
                                                  #  静态变异 x8、live mock x4、relay 启动门单测 x8、子进程 main 拒绝监听 x1 等）
make test-mcp-relay-override                      # PASS（39 tests OK）
python3 deploy/test_lane_notify_inbox.py          # 14 tests OK
python3 deploy/test_codeg_mcp_relay_filter.py     # FAILS: []
python3 deploy/test_codeg_mcp_relay_conn_limit.py # 15 tests OK
python3 deploy/test_codeg_mcp_relay_lifecycle.py  # 12 tests OK（fake bin 走 handle() 不经 main 门，无回归）
python3 deploy/test_codeg_mcp_relay_memtune.py    # 4 tests OK
python3 deploy/test_codeg_mcp_relay_sandbox.py    # FAILS: []
python3 deploy/test_codeg_mcp_workspace_socket.py # 28 tests OK
python3 deploy/test_dockerfile_control_cred_image.py / _control_git / _install / _lane_image  # 全 OK
bash -n deploy/docker/run-control-compose.sh deploy/offload-keepalive.sh  # OK
python3 -c yaml.safe_load(compose.control.yml)    # OK
git diff --check                                  # OK
GOCACHE=/tmp/lane-lane-notifyovr1448/gocache go build ./...  # OK（本分支未改 Go，仅按任务要求全量构建）
```

关键变异均被新校验检出（节选）：relay 默认路径回退宿主、删
`aggregator_problems`、删 broker 中 check_user_feedback、删 lane_notify
dispatch、relay 默认封禁 check_user_feedback、删 Dockerfile grep 断言、
compose 设 `SKIP_AGGREGATOR_CHECK=1`、删 run 脚本预检行；live mock 检出
broker 缺失、handler 不可调用、skip-env、封禁 check_user_feedback；
`RelayStartupGateTest` 子进程验证 relay 在 aggregator 缺失时非零退出且不监听。

## 4. 部署与回测（未执行，待控制面）

顺序不变：先建新 control 镜像（新增 grep 断言会在工具缺失时让构建失败），
再 recreate，最后 `--live`：

```bash
sudo docker build -f deploy/docker/Dockerfile --target control \
  --build-arg VERSION="$(./bridge version 2>/dev/null | awk '{print $NF}' || echo dev)" \
  -t bridge-control:local .
sudo docker compose -f deploy/docker/compose.control.yml up -d --force-recreate mcp-relay
python3 deploy/check_mcp_relay_override.py --live
```

回测：`tools/list` 见 `lane_notify`；`check_user_feedback` 不在 BLOCKED 且
broker socket 可达时正常返回（不可达时应为 aggregator 的清晰 unavailable
文案而非 `os error 2`）；故意把 `CODEG_MCP_BIN` 指向不存在路径时容器应
反复重启并在 mcp-relay.log 留 `aggregator check failed`（fail-loud 验证）。

## 5. 新问题

1. **check_user_feedback 的原生定义不在镜像内**：它的工具定义来自挂载的
   原生 `/usr/local/bin/codeg-mcp` 二进制（`compose.control.yml` 以
   `:ro` 挂载并由静态校验要求存在），aggregator 只负责 BROKER_TOOLS 门与
   转发。本分支校验的是 aggregator 侧契约 + relay 不封禁；原生二进制本身
   的版本/完整性仍靠宿主挂载路径，属既有部署形态，非本次 override 缺口。
2. **broker socket 运行时可达性是另一条线**：本会话起始 `check_user_feedback`
   即报 `broker round-trip failed: No such file or directory (os error 2)`
   （本 executor 的 delegation socket 不可达）；aggregator 已对此给出清晰
   unavailable 错误且不影响 workspace/lane 工具，此为环境问题非工具表缺失。
3. mcp-relay 的 Docker healthcheck 仍只是 TCP 建连（`healthcheck-tcp`）：
   本分支的启动门使“工具表残缺”在启动期即进程退出、表现为反复重启，
   但运行中途 aggregator 被外部改坏仍要靠定期 `--live` 检出——建议后续
   把 `--live` 挂到控制面 cron/keepalive 周期跑（本次未扩大范围）。
4. 旧 fixture 假绿问题（见 §2 附注）已在本分支修复；其他引用
   `executor_target` 的 fixture 若有同类拷贝缺失，建议同法排查——本次
   范围内相关测试全绿，无新增该类问题。

MCP-RELAY-NOTIFY-OVERRIDE-V2-DONE
