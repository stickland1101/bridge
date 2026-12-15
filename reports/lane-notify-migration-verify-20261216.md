# lane_notify 迁移后可用性核验（2026-12-16）

分支：`fix/lane-notify-migration-verify-20261216`
marker：`LANE-NOTIFY-MIGRATION-0633-DONE`
lane：`lane-notify0633`

## 背景

问题 5242/5244：lease 迁移后 `lane_notify` 不可用，`done` 从未落到
`~/.local/state/bridge/lane-inbox/<lane_id>/`。任务要求核对工具定义来源
（`deploy/codeg-mcp-workspace.py` 与 mcp-relay 的单文件挂载）、迁移后的
tool-table 重注册链路，并补测试/修复，保证迁移后 `lane_notify` 仍可用。
相关修复 5251（`eaa0f1c`）、5268（`75057b1`）、5262（`26e3f2d`）已合入
beta，等待晋升。

## Gate0 / 隔离

- 执行器 hostname：`0753785ecbf3`，不是控制面 `hcss-ecs-47d5`；正面确认
  `/work` 存在（且 `/home/collin/bridge -> /work/bridge`）。
- 磁盘预检：`/work` 可用约 106 GiB（>= 20 GiB）。
- 隔离工作目录：`/work/lane-notify0633-bae9edf3`；会话目录：
  `/tmp/lane-lane-notify0633/`。
- clone：`git clone --single-branch --branch beta`（该 remote full clone 已知
  HTTP 400 `expected packfile`）；未使用 `--no-filter` / `--unshallow` /
  `--find-object` / 批量 blob 比对。
- 基线 beta HEAD：`ad49480697706b20f1150f2c763bb04e6232259e`。
- 凭据走 capability broker（git remote 经 cred helper）；未匿名 clone 私有仓。
- `lane_notify start` 已发（external_id `07f61afb`，seq 1）。

## beta 现状核对

- `eaa0f1c`（5251，session/load + takeover 保留 `lane_notify` provider）在
  beta 内（经 merge `2cedbe9`）：
  - `session/load` 也执行 MCP server 路径改写；
  - `takeoverMCP` 按目标 lease 当前 `mcpWrapperEffective` 重新改写；
  - 空 restore `mcpServers` 不覆盖 session/new 捕获，object→array 归一化。
- `26e3f2d`（5262，lane feature 标记）在 beta 内：
  - acp-remote 向已有 `--features` 追加 bridge-only `lane`（两种 argv 形式），
    不凭空造 flag；无 `--features` 的条目不动；
  - 聚合器 `_strip_lane_feature` 在 spawn native codeg-mcp 前剥掉 `lane`；
  - `lane_notify` 始终在聚合器 `WORKSPACE_TOOLS` 合并结果中。
- `75057b1`（5268，迁移隧道 fail-closed）在 beta 内：
  `prepareMigrationLease` 的 `ensureMCPTunnel` 失败即返回错误、切 lease，
  不再带着空 `mcpWrapperEffective` 进入无 lane_notify 会话。
- 上述 Go 代码链路逐段读过（`main.go` capture/takeover、`mcp_rewrite.go`、
  `migrate.go`、`mcp_migration_test.go`、`mcp_tunnel_failopen_test.go`），
  **未发现新的代码缺口**；不再改生产 Go/Python 代码，避免重复
  `d70b0c8` 的删除工件风险。

## 根因（部署配置层）

`deploy/docker/compose.control.yml` 的 `mcp-relay` 同时挂了：

1. 整个仓库目录 `/home/collin/bridge:/home/collin/bridge:rw`；
2. 单文件 `/home/collin/bridge/deploy/codeg-mcp-workspace.py:...:ro`。

Docker 的单文件 bind 固定容器创建时的宿主 inode，且该嵌套挂载会遮住目录
挂载。beta `git checkout` / `install` 替换脚本文件（新 inode）后，目录挂载
能看到新文件，但单文件挂载仍指向旧 inode，容器继续执行旧聚合器：

- 旧聚合器没有 `_strip_lane_feature`：升级后的 acp-remote 给 codeg-mcp
  `--features` 加上 `lane` 后，旧聚合器把 `lane` 原样转发给 native
  codeg-mcp，子进程失败 → 整个 tools/list（含 `lane_notify`）消失/超时，
  `done` 自然无法写入 inbox；这与 5242/5244 的现象吻合。
- 同一旧 inode 也遮住了 `d70b0c8` 的 `check_user_feedback` delegation
  socket 恢复修复。
- 宿主启动器 `~/.local/bin/codeg-mcp-workspace` 是 `runpy` 包装，指向仓库
  路径；只要去掉单文件挂载，现有仓库目录挂载即可让容器读到最新脚本。

（本沙箱没有控制面宿主/Docker daemon，无法直接 inspect 生产容器挂载；
上述为配置层确认的缺口，live 结果列入下方部署后验证项。）

## 改动

- `deploy/docker/compose.control.yml`：删除 `mcp-relay` 对
  `deploy/codeg-mcp-workspace.py` 的嵌套单文件 bind，保留仓库目录挂载与
  runpy 启动器单文件挂载，并加注释说明原因。
- `deploy/test_compose_mcp_relay_workspace.py`（新增，5 例）：
  - 静态解析 compose `mcp-relay` 块，要求仓库目录挂载为 rw、启动器挂载存在、
    `CODEG_MCP_BIN` 指向启动器、且 `/home/collin/bridge` 下无嵌套挂载；
  - mutation 测试覆盖：加回旧单文件挂载、删目录挂载、删启动器挂载、把
    `CODEG_MCP_BIN` 指向仓库脚本，四种变异都必须被拒绝。
- `deploy/docker/README.control-compose.md`、`docs/lane-notify-inbox.md`：
  更新部署说明，明确禁止再单文件挂聚合器脚本、说明需重建 mcp-relay 与
  `workspace-mcp.reload` 的顺序；删除旧文档中“用仓库脚本覆盖宿主启动器”的
  误导步骤。
- 未改生产代码；无删除文件/删除工件。

## 测试结果（本沙箱）

```
python3 deploy/test_compose_mcp_relay_workspace.py
# Ran 5 tests ... OK

python3 deploy/test_codeg_mcp_workspace_socket.py
# Ran 22 tests ... OK（含 _strip_lane_feature 两种 argv 形式、lane_notify 保留、
#   check_user_feedback socket 改写/mock round-trip）

python3 deploy/test_lane_notify_inbox.py
# Ran 14 tests ... OK（lane_notify 注册、落盘、幂等、限流、符号链接收紧）

python3 deploy/test_codeg_mcp_relay_filter.py
# FAILS: []（exit 0；lane_notify 不被 relay 封锁）

python3 deploy/test_codeg_mcp_relay_sandbox.py
# FAILS: []（exit 0）

python3 -m unittest discover -s deploy -p 'test_*.py'
# 121 个 unittest 用例通过；discover 把两个 CLI 风格脚本
# （relay_filter / relay_sandbox 的顶层 sys.exit）记作 import SystemExit，
# 直接执行两者均 exit 0（见上）。

python3 -c 'yaml.safe_load(open("deploy/docker/compose.control.yml"))'
# OK，11 个 service；mcp-relay volumes 已无 deploy/codeg-mcp-workspace.py

git diff --check
# 干净
```

Go 侧：本执行器镜像无 `go` 工具链，本 lane 未改 Go 文件；`eaa0f1c` /
`26e3f2d` / `75057b1` 的既有 Go 单测已在 beta，未在本沙箱重跑。

## 回测范围

- **已覆盖（本沙箱、代码/配置级）**：beta 修复代码与测试存在性核对；
  compose 挂载静态回归 + 变异测试；聚合器 `_strip_lane_feature` /
  `lane_notify` 工具集与 inbox 单测；relay 对 `lane_notify` 放行测试；
  YAML 可解析；diff 干净。
- **未覆盖（本沙箱无 Docker daemon/控制面宿主/活跃 lease）**：真实
  `docker compose up` 重建后的挂载视图、live 控制面仓库 checkout 后容器
  内脚本哈希、真实 MCP 握手 tools/list、真实迁移/接管会话、inbox `done`
  落盘。以下部署后验证项必须在上线后单独执行，本报告不声称线上已修复。

## 部署后验证项（上线后单独做）

1. 本分支合入 beta 后，在控制面重新部署并**重建 mcp-relay**，让 compose
   挂载变更生效：
   `bash deploy/docker/run-control-compose.sh`，或至少
   `sudo docker compose -f deploy/docker/compose.control.yml up -d --force-recreate mcp-relay`。
   核对 `docker inspect bridge-mcp-relay` 的 Mounts 中**没有**
   `/home/collin/bridge/deploy/codeg-mcp-workspace.py` 单文件挂载，且容器内
   `/home/collin/bridge/deploy/codeg-mcp-workspace.py` 的 sha256 与宿主 beta
   文件一致、含 `_strip_lane_feature`；同时确认宿主
   `~/.local/bin/codeg-mcp-workspace` 仍是 runpy 启动器。
2. `touch ~/.local/state/bridge/workspace-mcp.reload`，新建 MCP 会话做
   initialize + tools/list，确认出现 `lane_notify`；用一次 `start` +
   `milestone` + `done` 验证 inbox 落盘、seq/幂等与 `done` 可见。
3. 用真实迁移/接管（lease 切换）复测：升级后的 acp-remote 生成带 `lane`
   feature 的 codeg-mcp 配置，迁移后 tools/list 仍含 `lane_notify`，且
   `done` 进入 `~/.local/state/bridge/lane-inbox/<lane_id>/`。
4. 注意 acp-remote 发布链路（见 `docs/acp-remote-control-image-20261214.md`）：
   control 镜像现已构建 `/usr/local/bin/acp-remote`，但需人工从 control 镜像
   提取并发布 tarball 到 `/data/acp-binaries`，再更新 codeg `pi-remote` spec；
   线上当前 lane 仍可能是 `acp-remote 0.1.28`（缺本批迁移/凭据修复）。
   发布新 tarball 后再执行第 3 项。

## 新问题

无新增阻塞问题（未触发 blocked；本 lane 只推自己的分支，不直推 main/beta）。

已知已修/环境性备注（不另立案）：本会话 `check_user_feedback` 返回
`broker round-trip failed: No such file or directory (os error 2)`，与既有
`reports/check-user-feedback-clean-20261216.md` 记录的已修问题一致——修复
（`d70b0c8` 的两文件语义改动）已在 beta，但本沙箱无 codeg delegation broker
socket；同时其部署也受本次单文件挂载问题影响，重建 mcp-relay 后应一并恢复，
按上方部署后验证项核对。
