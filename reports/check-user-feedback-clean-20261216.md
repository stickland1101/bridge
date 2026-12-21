# check_user_feedback broker round-trip 干净回归（2026-12-16）

分支：`fix/check-user-feedback-clean-20261216`
marker：`CHECK-USER-FEEDBACK-CLEAN-0604-DONE`
lane：`lane-checkfb0604`

## 背景

`check_user_feedback` 多次复现 `broker round-trip failed: No such file or
directory (os error 2)`。旧提交 `d70b0c8` 的相关改动只有 2 个文件（workspace
aggregator + 单测），但该提交同时带有全仓删除工件；后续由本地 merge 语义化
解入 beta。本任务要求核 beta 现状，禁止把删除工件重新带入。

## Gate0 / 隔离

- 执行器 hostname：`bf2208516727`，不是控制面 `hcss-ecs-47d5`；`/work` 存在。
- 正面核落点：`/work/.executor/evidence.json`、`/work/.executor/state.json`
  存在，`/tmp/bridge-serve.log` 显示 reverse executor `colab-b`；不是仅凭
  12 位 hex 主机名判断。
- 磁盘预检：`/work` 可用约 106 GiB（>= 20 GiB）。
- 隔离目录：`/work/checkfb0604-20261215221225-30868`；会话目录：
  `/tmp/lane-checkfb0604/`。
- 凭据：使用 `cred-git-helper`（capability broker），未匿名 clone、未读取
  真实密钥值。
- clone：full clone 在该 remote 上 HTTP 400 `expected packfile`（既有已知
  现象），改用 `--depth=1 --single-branch --branch beta`；未使用
  `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。

## beta 现状核对

- 任务书写明基线 beta `5743d03`。clone 前 `git ls-remote` 实测 beta 头为
  `8963576f9ca564e3ebb82fdd18b0cc0f58ec64c0`；`5743d03` 是它的祖先，基线已
  前移（新问题节记录）。
- 修复 merge `2d8a8d3`（`fix/check-user-feedback-broker-20261215`）在 beta
  `8963576` 内；对第一父的 diff 只有：
  - `deploy/codeg-mcp-workspace.py`
  - `deploy/test_codeg_mcp_workspace_socket.py`

  无任何删除文件，`d70b0c8` 的全仓删除工件没有进入该 merge。
- 代码已完整：
  - `_all_pids` / `_is_codeg_server_pid`：放宽 containerised codeg-server
    的 argv[0]/exe basename 识别；
  - `_find_socket_via_proc`：codeg-server root 精确路径 → 任意 pid root
    fallback → 唯一 `codeg-delegation-*.sock` 名称漂移恢复；
  - `_rewrite_socket_path_with_diagnostic`：保留诊断并改写 `--socket-path`；
  - `BROKER_TOOLS` / `broker_unavailable`：socket 缺失时本地返回清晰错误，
    socket 恢复后自动放行；
  - `Proxy` 在 spawn 前改写并保存 broker socket/diagnostic。
- 单测已完整：现有 21 例覆盖非标准 codeg-server 路径、任意 pid fallback、
  socket 名称漂移单/多候选、缺失 socket 清晰错误、mock UDS broker round-trip。

结论：beta 代码与单测均已包含修复，没有代码缺口。本 lane 只补一条回归单测，
不再改生产代码，避免重复 `d70b0c8` 的删除工件风险。

## 改动

新增
`SocketRewriteTest.test_check_user_feedback_roundtrip_nonstandard_codeg_path`：

- 用生产故障形态 `/opt/codeg/codeg-server`（旧严格 `/usr/local/bin` 扫描会漏）
  建 fake proc root；
- 断言 socket 被改写为 fake root 下的候选；
- 断言未改写路径 connect 得到 `FileNotFoundError` / errno 2（旧故障）；
- 断言改写路径通过 mock UDS broker 完成 `check_user_feedback` round-trip，
  返回 JSON 且不含 `os error 2`。

## 测试结果

```
python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/test_codeg_mcp_workspace_socket.py
# OK

python3 deploy/test_codeg_mcp_workspace_socket.py
# Ran 22 tests in 0.027s
# OK

python3 deploy/test_codeg_mcp_workspace_socket.py \
  SocketRewriteTest.test_check_user_feedback_roundtrip_nonstandard_codeg_path
# Ran 1 test ... OK
```

本执行器镜像没有 `go` 工具链；本 lane 未改任何 Go 文件，相关验证为上述
Python 测试。`git diff --check` 干净。

## 验收

- `git diff --name-status`：只有测试文件与本报告，无删除。
- 只推 `fix/check-user-feedback-clean-20261216`，不直推 main/beta。
- 推送后 `git ls-remote` 核对分支 head（结果见结算输出）。
- done marker 仅在分支已推后发送。

## 新问题

1. **beta 修复尚未部署，live 仍复现 os error 2**：本会话
   `check_user_feedback` 在 Gate0 与实施中均返回
   `broker round-trip failed: No such file or directory (os error 2)`。
   控制面 `/home/collin/bridge/deploy/codeg-mcp-workspace.py` 仍是旧实现
   （没有 `_all_pids` / `_find_socket_via_proc` / `BROKER_TOOLS` /
   `broker_unavailable`），且控制面仓库当前 checkout 的是
   `bridge-commandcode-keysplit-20261126`，不是 beta。代码修复已在 beta，
   但部署/切换未跟上；需控制面更新到含 `2d8a8d3` 的 beta 并让 relay 新连接
   使用新脚本后复测。
2. **任务基线漂移**：任务书基线 beta `5743d03` 实测已前进到 `8963576`
   （`5743d03` 仍是祖先），修复只在较新的 `8963576` 内。本 lane 以当前 beta
   `8963576` 为基线，避免漏掉已合入的修复。
3. **full clone HTTP 400**：该 remote 对 full clone 返回
   `HTTP 400 expected packfile`，只能用 shallow single-branch clone 绕行；
   与既有报告记录一致，未单独立案。
