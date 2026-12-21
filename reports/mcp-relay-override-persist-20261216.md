# mcp-relay override 固化（MCP-RELAY-OVERRIDE-0639R-DONE）

- 分支：`fix/mcp-relay-override-persist-20261216`
- marker：`MCP-RELAY-OVERRIDE-0639R-DONE`
- 基线：`beta` = `ad49480697706b20f1150f2c763bb04e6232259e`
- 隔离目录：`/tmp/lane-lane-mcpoverride0639r/`（repo + 会话 GOCACHE/GOMODCACHE/TMP）
- 性质：只改本分支；**未合入、未构建镜像、未部署、未重启任何容器**。

---

## 1. 问题与根因

`lane_notify` 的工具定义一直在仓内 `deploy/codeg-mcp-workspace.py`，但
`mcp-relay` 容器实际运行的 `CODEG_MCP_BIN` 是宿主
`/home/collin/.local/bin/codeg-mcp-workspace`，并且 compose 还把控制面旧
checkout 的 `deploy/codeg-mcp-workspace.py` 单文件挂进容器。线上能拿到
`lane_notify` 靠的是手工 `deploy-overrides/codeg-mcp-workspace.py` 挂载。

按仓内文档重建 `mcp-relay` 时，这个手工挂载不在部署定义里；一旦丢掉，
`lane_notify` 会静默从工具表消失，且没有测试/校验会失败。

## 2. 改动（仓内部署正道）

| 文件 | 内容 |
|---|---|
| `deploy/docker/Dockerfile` | control 阶段 `COPY deploy/codeg-mcp-workspace.py /usr/local/bin/codeg-mcp-workspace`，加入 `chmod 0755` 和 build 期 `test -x` 冒烟。 |
| `deploy/docker/compose.control.yml` | `CODEG_MCP_BIN` 指向镜像内 `/usr/local/bin/codeg-mcp-workspace`；显式固化 `CODEG_MCP_RELAY_BLOCKED_TOOLS=workspace_bash,workspace_sync,workspace_control_bash`（不含 `lane_notify`）；删除宿主 wrapper / 旧 checkout 单文件挂载。 |
| `deploy/check_mcp_relay_override.py` | 新增静态校验；`--live` 进容器核对 aggregator sha256 与仓内文件一致、`WORKSPACE_NAMES` 含 `lane_notify`、relay `BLOCKED_TOOLS` 为三件套且不含它、无旧 override 挂载。 |
| `deploy/test_mcp_relay_override_persist.py` | 17 个回归：静态契约 + 关键变异必须被抓住 + 用假 `docker inspect/exec` 覆盖 live 校验（哈希过期、缺 `lane_notify`、旧挂载、误封 `lane_notify`、容器不存在 fail-closed）。 |
| `deploy/docker/README.control-compose.md` | 写明重建命令、`--live` 校验、mcp-relay 挂载契约。 |
| `docs/lane-notify-inbox.md` | §10 从“手工 install + reload”改为“重建 control 镜像 + recreate mcp-relay + 自动校验”。 |
| `docs/claude-offload-mcp-tunnel.md` | 标注现行 compose 走镜像烘入；旧宿主 runpy 路径仅作历史部署说明。 |
| `Makefile` | 新增 `make test-mcp-relay-override`。 |
| `deploy/docker/run-control-compose.sh` | 全栈启动末尾自动跑 `check_mcp_relay_override.py --live`。 |

重建顺序很重要：先构建新 control 镜像，再 `up -d --force-recreate mcp-relay`。
旧镜像没有 `/usr/local/bin/codeg-mcp-workspace`，顺序颠倒会因
`CODEG_MCP_BIN` 找不到而启动失败。

## 3. 验证（本机执行）

环境：`hostname=e87305091666`，执行器无 docker/docker-compose；Python 3.13，
PyYAML 6.0.4；Go 1.27.5（会话目录工具链）。

全部 PASS：

```text
python3 deploy/test_mcp_relay_override_persist.py        # 17 tests OK
python3 deploy/check_mcp_relay_override.py               # PASS static / MCP-RELAY-OVERRIDE-CHECK-OK
python3 deploy/test_lane_notify_inbox.py                 # 14 tests OK
python3 deploy/test_codeg_mcp_relay_filter.py            # FAILS: []
python3 deploy/test_codeg_mcp_relay_conn_limit.py        # 15 tests OK
python3 deploy/test_codeg_mcp_relay_sandbox.py           # FAILS: []
python3 deploy/test_codeg_mcp_workspace_socket.py        # 22 tests OK
python3 deploy/test_dockerfile_control_cred_image.py     # 8 tests OK
python3 deploy/test_dockerfile_control_git.py            # 8 tests OK
python3 deploy/test_dockerfile_install.py                # 2 tests OK
python3 deploy/test_dockerfile_lane_image.py             # 6 tests OK
python3 deploy/test_gitcred_guard.py                     # all probes PASS
make test-mcp-relay-override test-lane-notify test-control-image  # PASS
python3 -c 'yaml.safe_load(...)'                         # compose YAML OK
bash -n deploy/docker/run-control-compose.sh             # PASS
git diff --check                                         # PASS
go vet ./...                                             # PASS
go build -o /tmp/lane-lane-mcpoverride0639r/bridge ./cmd/bridge  # PASS
```

## 4. 部署与回测（未执行）

控制面 repo 根目录：

```bash
sudo docker build -f deploy/docker/Dockerfile --target control \
  --build-arg VERSION="$(./bridge version 2>/dev/null | awk '{print $NF}' || echo dev)" \
  -t bridge-control:local .
sudo docker compose -f deploy/docker/compose.control.yml up -d --force-recreate mcp-relay
python3 deploy/check_mcp_relay_override.py --live
```

全栈重建用 `bash deploy/docker/run-control-compose.sh`，末尾也会跑同一校验。
部署后回测：`tools/list` 看到 `lane_notify`；发一条 `start` 事件确认落盘与幂等；
`check_mcp_relay_override.py --live` 输出 `PASS live`。

## 5. 新问题

无新增产品问题。执行器会话迁移导致上一路 `/tmp` 工作区丢失；本路已按重派说明
从 capability broker 重新 clone 基线并重建改动，未影响结论。执行器没有 docker，
所以镜像构建与 `--live` 只能留待部署后回测；这是部署环境限制，不是仓内缺陷。

MCP-RELAY-OVERRIDE-0639R-DONE
