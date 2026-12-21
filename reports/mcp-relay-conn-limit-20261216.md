# mcp-relay 连接上限/回收/可观测补缺（MCP-RELAY-CONN-LIMIT-1303-DONE）

- 分支：`fix/mcp-relay-conn-limit-20261216`
- marker：`MCP-RELAY-CONN-LIMIT-1303-DONE`
- 基线：`origin/beta` = `ce5feeb9791454457924d64f5d4bec24ac3eed78`
- 隔离 worktree：`/work/bridge-lane-mcprelay1303`
- 会话目录：`/tmp/lane-lane-mcprelay1303/`
- 性质：只改本分支并只推本分支；**未合入 beta/main，未构建镜像，未部署，未重启，未改控制面 compose/env**。

---

## 0. beta 核对结论（先核已有修复，不重复实现）

`origin/beta` 已包含 `e26bfaba`（`fix(mcp-relay): explicit conn slots, default 64, recycle on exit (MCP-RELAY-CONN-LIMIT-0100)`，经 `78e0c48` / MERGE-BRIDGE-BETA-0128 合入）：

- `ConnLimiter` 显式槽位计数，不再用 `threading.active_count()` 冒充连接数；
- 默认 `MAX_CONN=64`、硬顶 1024、非法回落 64；
- handle 退出路径释放槽位，`shutdown(RDWR)` 唤醒 pump 并有界 join；
- compose 已有 `CODEG_MCP_RELAY_MAX_CONN: "${CODEG_MCP_RELAY_MAX_CONN:-64}"`；
- 已有 `deploy/test_codeg_mcp_relay_conn_limit.py`（15 tests）。

因此本 lane **没有重写槽位/默认上限**，只补 e26bfab 未覆盖的泄漏路径、峰值口径和防刷屏可观测，并补回归测试。

## 1. 背景与审计出的缺口

背景现象：`mcp-relay too many connections` 仍复现（5323；e26bfab 已合 beta 待部署；05:00 轮 `reject bad args` 10 次；09:00–13:00 仍有拒绝证据）。

基于最新 `origin/beta` 审计 `deploy/codeg-mcp-relay.py`，除已有槽位回收外还有三类缺口：

1. **半开连接占槽**
   - header 读取原来是每次 `recv` 重置 15s，慢速分块可无限续命；
   - lazy-spawn 在通过 header 校验后执行 `settimeout(None)` 再等首帧，客户端不发首帧也不关连接时永久占槽；
   - 未开启 TCP keepalive，迁移/断电后的失联对端无法被探测。
2. **旧连接/异常路径占槽**
   - 子进程不响应 stdin EOF（迁移前旧连接/异常 CLI）时，handle 没有 idle/max-age 上限；
   - 客户端 EOF 后 handle 可能一直等子进程自然退出；
   - 工具过滤异常（client/server filter）没有统一归入回收原因，异常路径缺少有界回收与 child terminate；
   - 对端不读时 `conn.sendall` 可能永久阻塞。
3. **可观测缺口**
   - 只有逐连接 reject 日志，没有按原因计数、没有日志聚合，异常风暴会刷屏；
   - 没有 slot peak / acquired / released / denied 计数，无法证明峰值余量；
   - 没有周期 stats 或按需快照。

## 2. 改动

只改 `deploy/codeg-mcp-relay.py`，新增 `deploy/test_codeg_mcp_relay_lifecycle.py`（12 tests）。

### 2.1 回收（有界超时 + 原因归因）

| 配置（env 可覆盖） | 默认 | 行为 |
|---|---:|---|
| `CODEG_MCP_RELAY_HEADER_TIMEOUT` | 15s | 整行 JSON header 的**累计** deadline；超时 `header-timeout`，非法/过大归 `bad-header` / `header-too-large` |
| `CODEG_MCP_RELAY_FIRST_FRAME_TIMEOUT` | 30s | lazy-spawn 等首帧超时 `first-frame-timeout`；首帧先 EOF 归 `first-frame-eof`；不再永久占槽 |
| `CODEG_MCP_RELAY_IDLE_TIMEOUT` | 1800s | 静默连接回收，原因 `idle-timeout`；`0` 关闭 |
| `CODEG_MCP_RELAY_MAX_AGE` | 43200s（12h） | 连接绝对寿命上限，原因 `max-age`；`0` 关闭 |
| `CODEG_MCP_RELAY_EOF_GRACE` | 5s | 客户端 EOF 后给子进程自然退出宽限；超时回收 `client-eof-grace` |
| `CODEG_MCP_RELAY_SEND_TIMEOUT` | 10s | 非阻塞 + `select` 有界发送，对端不读超时回收 `client-send-failed` |

其他：

- 开启 TCP keepalive（`KEEPIDLE=60`、`KEEPINTVL=15`、`KEEPCNT=4`，平台不支持则忽略）；
- 所有超时经 `parse_seconds` 解析：空/非法/负数/NaN/inf 回落默认，正数夹到 `[lo, 7d]`；
- 主循环改为 `select(child.stdout, 0.25s)`，统一检查 idle / max-age / client EOF grace / pump 错误；
- 回收路径统一：关 child stdin → 需回收时 `terminate()` child → `conn.shutdown(RDWR)` 唤醒 pump → 关 child stdout → 有界 join pump(2s) → 有界 wait child（回收 1s / 正常 5s，超时 kill）→ close conn → 幂等 `limiter.release(slot)`；
- 异常路径（含 `filter_server_line` 异常）标记 `handler-error` 并同样回收；filter 异常不再被误吞为 send 失败。

### 2.2 余量口径与可观测

- `ConnLimiter` 追加 `peak` / `acquired_total` / `released_total` / `denied_total`，`stats()` 暴露快照；
- `RelayMetrics`：
  - 精确累加 `accepted_total` / `rejected_total` / `reclaimed_total`；
  - 按原因计数 `rejects_by_reason` / `reclaims_by_reason`（原因包括 `too-many-connections`、`bad-secret`、`bad-args`、`bad-cwd`、`bad-home`、`header-*`、`first-frame-*`、`executor-config-invalid`、`cannot-start-handler`、`idle-timeout`、`max-age`、`client-eof-grace`、`pump-error`、`client-send-failed`、`handler-error` 等）；
  - `CODEG_MCP_RELAY_REJECT_LOG_INTERVAL` 默认 60s：同一原因每窗口首条详打，其余累加 `suppressed` 不刷屏；窗口结束在下一条事件或周期 `flush_due` 时补一行 `<kind>-summary reason=... count=... suppressed=... last_msg=...`；
- 启动日志打印全部超时/周期配置；
- 每 `CODEG_MCP_RELAY_STATS_INTERVAL`（默认 300s，`0` 关闭）在 active>0 时打印一行 `stats active=... limit=... peak=... acquired=... released=... denied=... accepted=... rejected=... reclaimed=... suppressed=... rejects={...} reclaims={...}`；
- 支持 `SIGUSR1` 立即把当前 stats 写入日志（无需重启）；
- `admit_connection` 拒绝日志带 `active/peak/limit`，并计入 `too-many-connections`。

峰值口径：18 路 lane × 每会话 2 条（主连接 + 重连/迁移瞬时叠加）= **36**；默认上限 **64** 保留 28 槽余量（相对峰值基线 1.78x / 约 78% 余量），硬顶 1024；本次不改变默认 64，只用 `peak/denied` 与周期 stats 让实际峰值/拒绝可量化。

## 3. 验证（本机执行）

环境：Gate0 正面复核通过（`/work` 存在、origin=`stickland1101/bridge`、`df` 可用 107G≥20G）。迁移后 worktree 重建，以下均在新 worktree 重新执行：

```text
python3 -m py_compile deploy/codeg-mcp-relay.py deploy/test_codeg_mcp_relay_lifecycle.py  # PASS
python3 deploy/test_codeg_mcp_relay_lifecycle.py   # 12 tests OK（连续 3 次稳定通过）
python3 deploy/test_codeg_mcp_relay_conn_limit.py  # 15 tests OK（原有 e26bfab 回归）
python3 deploy/test_codeg_mcp_relay_memtune.py     # 4 tests OK
python3 deploy/test_codeg_mcp_relay_filter.py      # PASS lines / FAILS: []
GUGU_LANE_TMP=/tmp/lane-lane-mcprelay1303 python3 deploy/test_codeg_mcp_relay_sandbox.py  # PASS / FAILS: []
python3 deploy/test_codeg_mcp_workspace_socket.py  # 28 tests OK
python3 deploy/check_mcp_relay_override.py         # PASS static / OK
python3 deploy/test_mcp_relay_override_persist.py  # 17 tests OK
go test -race -count=1 ./internal/relay/... ./internal/mcpbridge/...  # PASS（relay 5.9s / mcpbridge 1.6s）
git diff --check                                   # PASS
```

新增 lifecycle 测试覆盖：header 累计 deadline（慢速分块不续命且不 spawn）、lazy 首帧超时、idle 回收、client EOF 子进程不退出宽限回收、max-age 回收、client/server filter 异常回收、slot peak/denied、拒绝/回收计数与日志聚合 suppressed/summary、`parse_seconds` 边界、16 并发连接在 limit=4 下恰好 4 准入 12 拒绝且全部回收（线程数回基线）。

## 4. 部署后回测口径（本 lane 未部署）

由 merge lane 合 beta 并按既有流程部署/重建 mcp-relay 后，执行 24h 回测：

1. **确认新版本生效**：启动日志应出现 `header_timeout=`、`first_frame_timeout=`、`idle_timeout=`、`max_age=`、`eof_grace=`、`send_timeout=`、`stats_interval=`、`reject_log_interval=`；周期 stats 行包含 `peak` / `denied`。
2. **24h 零拒绝口径**：
   - `grep -c 'too many connections' <mcp-relay.log>` 为 0；
   - 最新 `stats` 快照 `denied=0`、`rejects={}`，且 `peak <= 64`、`acquired=released`（无滞留槽位）。
3. **拒绝可归因口径（若非零）**：
   - 以 `reject-summary reason=<reason> count=<n> suppressed=<m>` 聚合按原因归因，并用首条详打行核对；
   - `too-many-connections` 非零 = 连接上限/泄漏仍未解决，需继续查 peak 与 active 来源；
   - `bad-args` / `bad-secret` 属于客户端参数/密钥类拒绝，不是连接耗尽；`header-*` / `first-frame-timeout` 属于半开探测/超时；`idle-timeout` / `max-age` / `client-eof-grace` 属于主动回收；均按原因和计数判定。
4. **按需观测**：不重启，`kill -USR1 <mcp-relay-pid>` 立即落一行当前 stats 快照；或等待 `STATS_INTERVAL` 周期行。
5. 如需临时收紧/关闭回收，仅通过 deploy 环境变量覆盖（`CODEG_MCP_RELAY_IDLE_TIMEOUT=0` 关闭 idle、`MAX_AGE=0` 关闭寿命上限等），本分支未改 compose/config。

## 5. 新问题

1. **lazy-spawn 首帧直写绕过 relay 工具过滤（已 milestone 上报，建议另开 lane）**
   - 现象：`handle` 在读取 header 后若已有 `rest`（客户端同一包发送 `header\n首帧`），直接 `child.stdin.write(rest)`，不经过 pump 中的 `LineFilter(filter_client_line)`；pump 从空 buffer 启动，`rest` 中的半行还会与后续半行断裂。
   - 证据：`deploy/codeg-mcp-relay.py` 的 `if rest: child.stdin.write(rest)` 与 pump `LineFilter` 启动位置；lifecycle 测试中首帧 `init\n` 绕过 client filter，仅后续帧被过滤。
   - 影响：被 `BLOCKED_TOOLS` 封禁的 `tools/call` 若与 header 同包作为首帧发送，可绕过 relay 过滤；`rest` 半行存在行边界协议风险。
   - 建议 executor：另开 lane 将 `rest` 先过 `LineFilter`/写入 pump 初始缓冲后再送 child，并补 `header + blocked tools/call` 同包回归。本 lane 属连接上限修复，未改过滤语义。
2. **部署环境限制**：执行器无 docker，无法在本机部署/重启或跑在线 24h 回测；已给出口径，留待部署后验证。
3. **会话迁移**：上一轮执行器会话迁移导致旧 worktree 与 `/tmp` 丢失（未 commit/push 前）；已按上下文重建并 milestone 上报，不影响最终代码/测试结论。

MCP-RELAY-CONN-LIMIT-1303-DONE
