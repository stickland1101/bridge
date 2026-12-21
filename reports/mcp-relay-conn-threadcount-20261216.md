# mcp-relay 连接计数口径核对与 24/25 边界回归（MCP-RELAY-CONN-THREADCOUNT-1948-DONE）

- 分支：`fix/mcp-relay-conn-threadcount-20261216`
- marker：`MCP-RELAY-CONN-THREADCOUNT-1948-DONE`
- 基线：`origin/beta` = `9e56422`（工作区 `origin/beta` 当时最新）
- 隔离 worktree：`/work/bridge/wt-mcprelaytc1948`
- 会话目录：`/tmp/lane-mcprelaytc1948/`
- 性质：只改本分支并只推本分支；**未合入 beta/main，未构建镜像，未部署，未重启生产 mcp-relay**。

---

## 0. Gate0 与环境

- `/work` 存在且可写（实测 probe 文件可写），`df` 可用 **107G ≥ 20G**；
- 主机名为 12 位 hex，按规则不单独作为沙箱证据，以 `/work` 可写 + 磁盘余量为准；
- 空仓自救：`/work/bridge` 无 `.git` 时经 broker git relay 克隆
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`cred-git-helper` + `cbt_` 凭据；未匿名克隆，未直连 github.com）。

## 1. beta 源码计数逻辑核对（先核已有修复，不重复实现）

结论：**当前 `origin/beta` 的 `deploy/codeg-mcp-relay.py` 已按“连接”计数，不再按线程数。**
`threading.active_count()` 只出现在注释和历史说明里，准入路径没有它。

证据（`origin/beta:deploy/codeg-mcp-relay.py`）：

- `ConnLimiter`：显式连接槽位，`acquire()` 满则返回 `None`，`release(token)` 幂等回收；
  另有 `peak/acquired_total/released_total/denied_total` 计数与 `stats()` 快照；
- `admit_connection(limiter, addr, conn)`：槽位成功才准入；失败时关闭连接并打
  `too many connections active=%d peak=%d limit=%d`（本分支追加 `threads/thread_budget`）；
- `main()`：`limiter = ConnLimiter(MAX_CONN)`，accept 后先准入再起 handle 线程；
  handle 的 `finally` 在 shutdown/有界 join/wait child 后 `limiter.release(slot)`；
- `MAX_CONN` 语义：并发**连接数**上限，默认 64（`CODEG_MCP_RELAY_MAX_CONN` /
  别名 `..._MAX_CONNS` 覆盖，非法/非正回落 64，硬顶 1024）。

历史线程口径（仅用于解释旧现象，已不在代码中）：旧版 `MAX_CONN=24` 且按
`threading.active_count() > MAX_CONN + 2` 判门；每条连接占 handle+pump 两个线程，
主线程另占 1 个，故 `1 + 2*N > 26 => N <= 12`，第 13 条即拒（任务描述的“第 14 条”
与此同一数量级，取决于是否算入瞬时线程）。这正是 ~13 路并发压力的来源，而
`e26bfab` / `bc76a00` 已把它改成槽位计数并补了回收与指标。

## 2. 本分支改动（不重复已合 beta 的槽位/回收实现）

### 2.1 计数口径可观测（`deploy/codeg-mcp-relay.py`）

- 新增常量 `THREADS_PER_CONN = 2`、`RELAY_BASE_THREADS = 1` 与
  `relay_thread_budget(limit)`：`1 + 2*limit`，**只做口径换算/观测，绝不参与准入**；
- 拒绝日志追加 `threads=<实际线程数> thread_budget=<连接上限换算值>`，
  便于现场一眼区分“连接上限拒绝”与“线程耗尽”；
- 周期/SIGUSR1 stats 追加 `threads=... thread_budget=...`；
- 启动日志明确 `max_conn=N (connections, not threads; thread_budget=... = 1 base + 2 per conn)`。

### 2.2 边界回归（`deploy/test_codeg_mcp_relay_conn_limit.py`，15 → 20 tests）

- `test_boundary_24_connections_admitted_25th_rejected`：limit=24 时 24 条全准入，
  第 25 条拒绝，`denied_total=1`；
- `test_disconnect_recycles_slot_at_24_boundary`：24 满后释放 1 条（模拟断开回收），
  下一条立即可准入，再满再拒；
- `test_24_connections_admitted_25th_rejected_with_count_log`：走真实
  `admit_connection`，24 条不拒 / 第 25 条拒且关闭连接，拒绝日志含
  `active=24 limit=24 thread_budget=49`；
- `test_admission_counts_connections_not_unrelated_threads`：先起 40 个无关线程，
  仍恰好准入 24 条、第 25 条才拒；若有人回退到 `active_count()` 口径，此用例会立即红；
- `test_thread_budget_is_observability_only`：锁住 `1 + 2*limit` 口径（24→49，64→129）。

测试卫生：`RelayMetrics` 是模块级全局，`AdmitConnectionTest` 增加 setUp/tearDown
`METRICS.reset()`，避免上一个用例的 60s 聚合窗口吞掉下一个用例的首条详打日志。

## 3. 验证（worktree 内执行）

```text
python3 -m py_compile deploy/codeg-mcp-relay.py deploy/test_codeg_mcp_relay_conn_limit.py   # PASS
python3 deploy/test_codeg_mcp_relay_conn_limit.py      # 20 tests OK
python3 deploy/test_codeg_mcp_relay_lifecycle.py       # 12 tests OK
python3 deploy/test_codeg_mcp_relay_memtune.py         # 4 tests OK
python3 deploy/test_codeg_mcp_relay_filter.py          # PASS, FAILS: []
GUGU_LANE_TMP=/tmp/lane-mcprelaytc1948 \
  python3 deploy/test_codeg_mcp_relay_sandbox.py       # PASS, FAILS: []
python3 deploy/check_mcp_relay_override.py             # MCP-RELAY-OVERRIDE-CHECK-OK
python3 deploy/test_mcp_relay_override_persist.py      # 39 tests OK
git diff --check                                      # PASS
```

## 4. 验收口径

- 24 连接不拒、25 拒、断开回收：见上 5 个新用例（限值 24 的连接口径，而非线程口径）；
- 分支头 `ls-remote` 证据：见 lane 结算消息/推送输出；
- 计数口径说明：`MAX_CONN` = 并发连接数；每条连接 2 个 relay 线程（handle+pump），
  `thread_budget = 1 + 2*MAX_CONN` 仅作观测，准入只看 `ConnLimiter` 槽位。

## 5. 新问题

1. **生产 env 仍可能显式设 `MAX_CONN=24`**：仓库 compose 默认是 64，但若宿主 `.env`
   仍是旧值 24，即使计数口径已修，也只有 24 条连接 ≈ 12 个会话的容量。本 lane 未改
   生产 env；部署后应核对启动日志 `max_conn=` 与 `thread_budget=`。
2. **pump 线程可能晚于槽位释放**：`handle` 的 `finally` 在 `pump_thread.join(timeout=2)`
   超时后仍会释放槽位。槽位语义保持可用性优先，但极端情况下会出现“槽已还、pump 仍在”
   的短暂线程滞留；已有 `shutdown(RDWR)` + 有界 join 覆盖主要原因，本次未改该顺序。
3. **本执行环境 broker 不可用**：`check_user_feedback` 返回
   `broker round-trip failed: No such file or directory`，无法读取途中反馈；已按任务
   上下文继续并以 `lane_notify` 记录 lifecycle。

MCP-RELAY-CONN-THREADCOUNT-1948-DONE
