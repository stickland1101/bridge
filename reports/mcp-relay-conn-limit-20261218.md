# mcp-relay 连接上限核对与边界回归（MCP-RELAY-CONN-LIMIT-DONE）

- 分支：`fix/mcp-relay-conn-limit-20261218`
- marker：`MCP-RELAY-CONN-LIMIT-DONE`
- 基线：`origin/main` = `4c29f40`（`Merge pull request #30 ...`）
- 性质：只改本分支并只推本分支；未直推 main/beta，未删分支，未部署。

## 1. 现行 main 核对（先核已有修复）

现行 `origin/main` **已包含**连接计数修复（5638/5734 族对应实现）：

- `e26bfab`（`fix(mcp-relay): explicit conn slots, default 64, recycle on exit`）：
  `ConnLimiter` 显式槽位计数，默认 `MAX_CONN=64`（硬顶 1024、非法回落 64），
  handle 退出路径回收槽位。
- `bc76a00`（`fix(mcp-relay): bound half-open/old conn reclamation + reject metrics`）：
  半开/旧连接有界回收，拒绝日志带 `active/peak/limit` 与计数聚合。
- `727b367`（`fix(mcp-relay): connection-count observability + 24/25 boundary regressions`）：
  明确 MAX_CONN 语义为并发连接数而非 `threading.active_count()` 线程数，
  并已有 24/25 连接边界与无关线程不干扰准入的回归测试。

核对结论：main 的 `MAX_CONN` 已按连接计数、退出回收、拒绝日志带连接数，
本 lane **不重写槽位/默认上限机制**，只补边界回归测试并在测试中发现并修复
一个回收清理路径缺陷。`origin/fix/mcp-relay-conn-limit-20261217` 上的
`5756a4c` 是未合入的更大规模 teardown 重构，未纳入本 lane（保持单机制）。

## 2. FAIL_TO_PASS（先写验收，现行 main 先失败）

新增 `deploy/test_codeg_mcp_relay_conn_limit.py`：

1. `AdmitConnectionTest.test_default_64_admitted_65th_rejected_and_disconnect_readmits`
   - 默认上限 64：64 条准入、第 65 条拒绝并关闭、断开一条后回收再准入。
2. `HandleRecycleTest.test_pump_thread_start_failure_releases_slot`
   - 回收边界：pump 线程启动失败时必须释放槽位，且清理路径不得因对未启动
     线程 `join()` 抛错而跳过 `limiter.release(slot)`。

修复前在现行 main（`4c29f40` + 仅新增测试）执行：

```text
$ python3 deploy/test_codeg_mcp_relay_conn_limit.py
FAIL: test_pump_thread_start_failure_releases_slot
RuntimeError('cannot join thread before it is started')
Ran 22 tests in 0.065s
FAILED (failures=1)
exit=1
```

根因：`handle()` 的 `finally` 在 `pump_thread.start()` 抛错后仍调用
`pump_thread.join()`；对未启动线程 `join()` 抛 `RuntimeError`，导致后面的
`limiter.release(slot)` 未执行，槽位泄漏。

## 3. 修复（单机制）

`deploy/codeg-mcp-relay.py`：

- 记录 `pump_started`，只对已启动的 pump 线程 `join()`，并捕获 `join` 异常；
- 将整个清理序列包在 `try/finally` 中，最内层 `finally` 无条件
  `limiter.release(slot)`，保证任何清理异常/线程启动失败都不漏槽。

## 4. 验证（修复后）

```text
python3 -m py_compile deploy/codeg-mcp-relay.py deploy/test_codeg_mcp_relay_conn_limit.py  # PASS
python3 deploy/test_codeg_mcp_relay_conn_limit.py   # Ran 22 tests ... OK（新增 2 项）
python3 deploy/test_codeg_mcp_relay_lifecycle.py    # Ran 12 tests ... OK
python3 deploy/test_codeg_mcp_relay_memtune.py      # Ran 4 tests ... OK
python3 deploy/test_codeg_mcp_relay_filter.py       # FAILS: []
GUGU_LANE_TMP=/tmp/lane-22962-mcp-relay-conn-limit-202 python3 deploy/test_codeg_mcp_relay_sandbox.py  # FAILS: []
python3 deploy/test_codeg_mcp_workspace_socket.py   # Ran 28 tests ... OK
python3 deploy/test_mcp_relay_override_persist.py   # Ran 43 tests ... OK
python3 deploy/check_mcp_relay_override.py          # MCP-RELAY-OVERRIDE-CHECK-OK
go test -race -count=1 ./internal/relay/... ./internal/mcpbridge/...  # PASS
git diff --check                                    # PASS
```

## 5. 新问题

无。
