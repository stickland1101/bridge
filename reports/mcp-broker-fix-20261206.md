# codeg-mcp broker 失效修复（2026-12-06）

分支：`fix/mcp-broker-sock-20261206`（branch-only，禁写 main、禁部署、禁重启容器——本任务均未执行）
远端：https://github.com/stickland1101/bridge
实际落点：hostname=`47c331fcc1c7`；backend/provider=`gptload`（`PI_PROVIDER=gptload`，`PI_MODEL=stealth/tinsel-alpha`，session `01a24903-eeae-72d5-af9e-f586c9e043cf`）；工作目录 `/tmp/mcp-broker-fix`（按任务要求由远端 clone，非租约 `/work/bridge`）。

## 根因（一句话）

codeg 已容器化，其 delegation broker UDS 在容器私有 `/tmp/codeg-delegation-8.sock`（容器内 pid 8），而 bridge-mcp-relay 挂的是宿主 `/tmp`，spawn 的 codeg-mcp 按 `--socket-path /tmp/codeg-delegation-8.sock` 直连恒 ENOENT，broker 类 MCP 工具 100% 失败（近 48h 实证：check_user_feedback 462/462、get_session_info 76/76、delegate_to_agent 34/34）。

## 改动清单

### 1. `deploy/codeg-mcp-workspace.py` — socket-path 改写（仿 `_strip_parent_pid`）

- 新增 `_proc_root()`（读环境变量 `CODEG_PROC_ROOT`，默认 `/proc`，每次调用时读、便于单测注入）、`_find_codeg_server_pids()`、`_rewrite_socket_path(argv)`（别名 `_rewrite_socket_argv`），只用标准库。
- `_find_codeg_server_pids`：扫描 proc 根下数字目录的 `cmdline`（NUL 分隔），首个 token 严格等于 `/usr/local/bin/codeg-server` 者为 codeg-server 宿主 pid（升序）。
- `_rewrite_socket_path` 处理两种 argv 形式（`--socket-path 值` 与 `--socket-path=值`）：直连路径存在则原样保留；否则拼 `<proc_root>/<pid>/root + 原 socket 路径`，存在则改写并 `log` 一行；找不到 pid 或候选路径不存在则原样保留并 `log` 一行；无 `--socket-path`（或无值）时原样返回、不扫 proc。多个出现逐个处理。
- `Proxy.__init__` 里在 `_strip_parent_pid(sys.argv[1:])` 之后对 child argv 应用 `_rewrite_socket_path` 再 spawn codeg-mcp。

### 2. 同文件 — 退役死执行端工具

- 从 `WORKSPACE_TOOLS` 暴露列表移除 `workspace_bash`、`workspace_sync`（`WORKSPACE_NAMES` 随之不再含）；`workspace_write` 描述改为 control-plane only。
- `handle_workspace_tool` 顶部对这两个名字返回 `isError=True` 的 retired 文本（提示用原生 terminal 工具 / `workspace_control_bash`）；并在 `Proxy.run` 的 tools/call 路由中一并拦截 retired 名字本地回答（否则会被转发给 codeg-mcp 子进程，拿不到 retired 文本）。
- `workspace_write` 改为只写控制面本地文件：删除 `push_file` 推送调用，结果文本保持兼容的成功格式 `wrote <path>`。
- `workspace_control_bash`：删除可选的执行端 sync 前后同步逻辑与 schema 里的 `sync` 属性；handler 仍接受旧客户端传入的 `sync` 并忽略。
- 删除已无用代码（删除前全文件 grep 结果）：`_sync/_rsync/_rsync_one/push_file/bridge_exec` 的引用原本只在已退役的 `workspace_bash/workspace_sync/workspace_write` 推送及 `workspace_control_bash` 可选 sync 分支；断开后无其他引用，故整段删除，并连带删除仅供其使用的 `EXECUTOR`、`BRIDGE_BIN` 常量及 `SSH_E`、`AUTO_SYNC`、`SYNC_LOCK`、`SYNC_ROOT`、`syncable()`、`fcntl` 导入；`workspace_info` 随之去掉 `syncable`/`auto_sync` 两键。文件头 docstring、`INSTRUCTIONS`、`RETIRED_WORKSPACE_TOOLS` 已同步更新（执行端 IP 字面量亦已从注释去除）。
- 保留说明：`translate_command`/`translate_output` 不在任务删除清单内，予以保留（退役后已无调用者，仅路径翻译辅助函数）；`deploy/probe/workspace-mcp-probe.py` 仍引用 `workspace_bash/workspace_sync`，不在本任务改动范围，探针需另行退役更新。

### 3. `deploy/docker/compose.control.yml` — mcp-relay volumes 与文件头注释

- `mcp-relay` volumes 增加（rw）：`/home/collin/bridge:/home/collin/bridge:rw`、`/home/collin/okx:/home/collin/okx:rw`、`/home/collin/newapi:/home/collin/newapi:rw`、`/home/collin/one-agent:/home/collin/one-agent:rw`；增加 `/home/collin/.local/go:/home/collin/.local/go:ro`。
- 文件头 mcp-relay 注释更新：codeg 已容器化、delegation UDS 在 codeg 容器 `/tmp`、aggregator 经 `/proc/<宿主pid>/root` 改写 socket 路径；长期方案是 codeg 重建时给 `/tmp` 加与 mcp-relay 共享的卷，届时改写自动成为 no-op。

### 4. 新增单测 `deploy/test_codeg_mcp_workspace_socket.py`

用临时目录伪造 proc 树（`CODEG_PROC_ROOT` 指向它），覆盖：直连存在不改写；直连不存在且 `/proc` 改写存在则改写（`--socket-path 值` 与 `--socket-path=值` 两种形式，含非严格 token 的 decoy pid 陷阱）；找不到 codeg pid 时原样保留（另含 pid 在但候选缺失）；无 `--socket-path` 时原样保留；以及 tools 列表不再含 `workspace_bash`/`workspace_sync`、retired 错误文本、`workspace_write` 只写本地、死符号已删等断言。

## 测试输出（真实运行，落点 hostname=47c331fcc1c7）

```text
$ python3 -m py_compile deploy/codeg-mcp-workspace.py && echo py_compile OK
py_compile OK
$ python3 deploy/test_codeg_mcp_workspace_socket.py
test_dead_executor_symbols_removed (__main__.RetiredToolsTest.test_dead_executor_symbols_removed) ... ok
test_retired_tools_not_exposed (__main__.RetiredToolsTest.test_retired_tools_not_exposed) ... ok
test_retired_tools_return_retired_error (__main__.RetiredToolsTest.test_retired_tools_return_retired_error) ... ok
test_workspace_write_local_only (__main__.RetiredToolsTest.test_workspace_write_local_only) ... ok
test_codeg_pid_without_candidate_keeps_original (__main__.SocketRewriteTest.test_codeg_pid_without_candidate_keeps_original) ... ok
test_direct_exists_not_rewritten (__main__.SocketRewriteTest.test_direct_exists_not_rewritten) ... ok
test_missing_direct_rewritten_equals_form (__main__.SocketRewriteTest.test_missing_direct_rewritten_equals_form) ... ok
test_missing_direct_rewritten_separate_form (__main__.SocketRewriteTest.test_missing_direct_rewritten_separate_form) ... ok
test_no_codeg_pid_keeps_original (__main__.SocketRewriteTest.test_no_codeg_pid_keeps_original) ... ok
test_no_socket_path_unchanged (__main__.SocketRewriteTest.test_no_socket_path_unchanged) ... ok

----------------------------------------------------------------------
Ran 10 tests in 0.062s

OK
$ tools-list assertion script
WORKSPACE_TOOLS names: ['workspace_info', 'workspace_resolve', 'workspace_read', 'workspace_write', 'workspace_list', 'workspace_grep', 'workspace_control_bash']
assert ok: workspace_bash/workspace_sync absent from tools list
workspace_bash isError= True text= workspace_bash is retired: the executor backend is offline; use the native terminal tool to run shell commands (or workspace_control_bash for control-plane commands; workspace_write now writes control-plane files only).
workspace_sync isError= True text= workspace_sync is retired: the executor backend is offline; use the native terminal tool to run shell commands (or workspace_control_bash for control-plane commands; workspace_write now writes control-plane files only).
$ compose volumes assert (pyyaml)
present: /home/collin/bridge:/home/collin/bridge:rw
present: /home/collin/okx:/home/collin/okx:rw
present: /home/collin/newapi:/home/collin/newapi:rw
present: /home/collin/one-agent:/home/collin/one-agent:rw
present: /home/collin/.local/go:/home/collin/.local/go:ro
compose volumes assert OK
```

## 合并后部署步骤（供监督执行，本任务未执行任何部署/重启）

1. 合 main：将 `fix/mcp-broker-sock-20261206` 合入 `main`（`git ls-remote https://github.com/stickland1101/bridge refs/heads/fix/mcp-broker-sock-20261206` 核对远端头）。
2. 控制面 checkout 同步：控制面 `~/bridge` checkout 到合并后的 main（使 `/home/collin/bridge/deploy/...` 与新 compose 生效）。
3. `touch ~/.local/state/bridge/workspace-mcp.reload`（使既存 aggregator 退出重拉）。
4. compose 重建 bridge-mcp-relay：`docker compose -f deploy/docker/compose.control.yml up -d --force-recreate mcp-relay`（或等价重建命令）。
5. （原任务编号）第 6 步复验：新开 pi 会话实测 `check_user_feedback`、`get_session_info`、`workspace_write` 三个工具均可用（前两者走 broker、后者走新挂卷的控制面写路径）。

## 过程记录

- Gate0：`git ls-remote https://github.com/stickland1101/bridge refs/heads/main` rc=0（`7b4adb2`）；凭据按任务要求置于 `~/.config/git/credentials`（0600）。
- 骨架检查点：`a5c7cd9` 已推远端并以 `ls-remote` 核对一致。
- 代码批次：`29eb31e` 已推远端并以 `ls-remote` 核对一致（含 `deploy/codeg-mcp-workspace.py`、`deploy/docker/compose.control.yml`、新增 `deploy/test_codeg_mcp_workspace_socket.py`）。

MCP-BROKER-FIX-DONE
