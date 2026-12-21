# check_user_feedback os error 2 根因复核与 fail-soft 加固（2026-12-16）

- lane：`lane-checkfb1118`
- 分支：`fix/check-user-feedback-oserror-20261216`
- 基线：`bridge beta d1bb7c8`（派发基线，已含 `d70b0c8` 修复与 `fc614cc` 回归锁）
- 隔离 worktree：`/work/bridge-checkfb1118`
- 会话临时目录：`/tmp/lane-checkfb1118`
- Marker：`CHECK-USER-FEEDBACK-OSERROR-1118-DONE`

## Gate0

- 执行器 `hostname=ce8efb8de4b9`；不只凭 12 位 hex 判断沙箱：正面核对
  `/work` 存在，且 `/work/.executor/evidence.json` / `state.json` 存在，
  `/proc/1/cmdline` 为 colab / docker-init 执行器形态。
- 控制面 `workspace_info` 返回 `control_host=hcss-ecs-47d5`、`control_bash=true`，
  路径映射 `/home/collin <-> /work`。
- 磁盘预检：根文件系统可用约 106G（`>= 20G`）。
- 凭据走 capability broker（`BRIDGE_CRED_*` + `cred-git-helper`），未匿名克隆；
  未做全量 fetch/懒取回比对。

## 复现与根因

1. 本会话直接调用 `check_user_feedback` 稳定复现：

   ```text
   broker round-trip failed: No such file or directory (os error 2)
   ```

2. 执行端进程 `/usr/local/bin/codeg-mcp` 是 `bridge-ws-mcp-client`，只把 MCP
   经 WebSocket 转给控制面；参数里的 `/tmp/codeg-delegation-8.sock` 在本执行器
   不存在，真正发起 broker round-trip 的是控制面 `mcp-relay` 拉起的
   `codeg-mcp-workspace` 聚合器及其代理的原生 `codeg-mcp`。

3. 控制面仓库现状：`/home/collin/bridge/.git/HEAD` 是
   `ref: refs/heads/bridge-commandcode-keysplit-20261126`，不是 beta；其
   `deploy/codeg-mcp-workspace.py` 仍是旧实现（严格 `/usr/local/bin/codeg-server`
   扫描、无 `_find_socket_via_proc` / `BROKER_TOOLS` / `broker_unavailable`）。
   因此当前 live 的 os error 2 主因是 **控制面尚未部署 beta 中的修复**
   （部署漂移），不是 beta 源码重复缺口。

4. beta `d1bb7c8` 源码已含缺失 socket 降级与回归测试，但原实现用
   `os.path.exists` 判存在，把 `EACCES/EPERM` 也折叠成“不存在”，会吞掉真实
   权限错误；本次补齐 errno 分流：
   - `ENOENT/ENOTDIR`（缺失文件/目录）→ 明确 unavailable 状态，isError；
   - 存在 → 放行；
   - `EACCES/EPERM`（权限错误）→ 保留原始 Permission denied 详情，明确声明
     不按缺失处理；
   - 其它 `OSError` → 保留原始错误详情，不伪装成不存在。

## 改动

`deploy/codeg-mcp-workspace.py`

- 新增 `_broker_socket_state(socket_path)`，用 `os.stat` + errno 区分
  `present / missing / denied / error`。
- `broker_unavailable` 改为按状态返回：缺失文件或父目录缺失时返回清晰
  `broker socket unavailable ... does not exist`（isError，避免 os error 2
  冒泡）；权限错误返回 `permission denied` 并保留原 OSError 文本；其他 OSError
  同样保留详情。

`deploy/test_codeg_mcp_workspace_socket.py`

- 扩充 `test_broker_gate_missing_socket_clear_error`：同时覆盖缺失文件与缺失
  父目录，以及存在 socket 放行、非 broker 工具不拦截。
- 新增 `test_broker_gate_permission_error_not_masked_as_missing`：mock
  `os.stat` 抛 `PermissionError(EACCES)`，断言返回 isError、含 permission
  denied、不含 “does not exist” / “os error 2”。
- 新增 `test_broker_gate_other_oserror_preserves_detail`：其它 OSError 保留
  原始详情且不伪装缺失。
- 原 nonstandard codeg path / mock UDS round-trip 回归保留。

## 测试

```text
python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/test_codeg_mcp_workspace_socket.py
# OK

python3 deploy/test_codeg_mcp_workspace_socket.py
# Ran 24 tests in 0.114s
# OK

go test -count=1 ./internal/mcpbridge ./cmd/acp-remote
# ok github.com/stickland1101/bridge/internal/mcpbridge 0.321s
# ok github.com/stickland1101/bridge/cmd/acp-remote 84.782s

git diff --check
# 无输出
```

## 验收与部署后复验

- 本分支只推 `fix/check-user-feedback-oserror-20261216`，未直推 main/beta。
- 线上闭环必须部署控制面后实测：
  1. 将控制面仓库更新到包含本修复的 beta（当前控制面 checkout 仍在
     `bridge-commandcode-keysplit-20261126` 旧分支）。
  2. 重建 control 镜像（把 `deploy/codeg-mcp-workspace.py` 烘入
     `/usr/local/bin/codeg-mcp-workspace`），并重建 mcp-relay：

     ```sh
     sudo docker compose -f deploy/docker/compose.control.yml \
       up -d --force-recreate mcp-relay
     ```

     若沿用旧宿主部署，更新仓库后 `touch ~/.local/state/bridge/workspace-mcp.reload`
     让聚合器重启并由 relay 自动重连。
  3. 新开/重连会话后实测 `check_user_feedback`：
     - 缺失 socket 时应返回清晰 unavailable 状态，不再出现
       `broker round-trip failed ... (os error 2)`；
     - socket 恢复时应正常返回反馈；无权访问时应看到 permission denied，
       不被误报为 missing。
  本 lane 不直接部署控制面，线上复验需由部署执行方按上述步骤完成。

## 新问题

- 控制面实际运行版本与 beta 漂移（`bridge-commandcode-keysplit-20261126`
  checkout + 旧 `deploy/codeg-mcp-workspace.py`）是本次线上仍报 os error 2 的
  直接原因；需部署方将控制面切到含 `d70b0c8`/`fc614cc`/本分支修复的 beta 并
  重建 `mcp-relay`。本 lane 按约束未直推/未部署控制面。
- 未发现本次改动引入的新问题。
