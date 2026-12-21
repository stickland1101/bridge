# mcp-relay lazy-spawn 首帧过滤绕过修复（MCP-RELAY-FIRST-FRAME-FILTER-1345-DONE）

- lane：`lane-firstframe1345`
- 分支：`fix/mcp-relay-first-frame-filter-20261216`
- marker：`MCP-RELAY-FIRST-FRAME-FILTER-1345-DONE`
- 隔离 worktree：`/work/bridge-lane-firstframe1345-uniq`
- 会话 tmp：`/tmp/lane-firstframe1345/`
- 基线：`origin/fix/mcp-relay-conn-limit-20261216` @ `bc76a00`（conn-limit 分支尚未合入 `origin/beta`，`git merge-base --is-ancestor` 返回 NO，故按指示基于该分支并保留其连接上限/回收工作）
- 性质：只改本分支并只推本分支；未合入 beta/main，未部署/重启，未改 compose/env/config，未改控制面。

---

## 1. 新问题来源与现象

来源：`lane-mcprelay1303` seq3 上报的新问题（lazy-spawn 首帧过滤绕过）。

现象：`deploy/codeg-mcp-relay.py` 的 `handle()` 在读取并校验 header 后，若同一 TCP 包中 header 换行后还带有 `rest`（客户端首帧与 header 同包），旧代码直接：

```python
if rest:
    child.stdin.write(rest)
    child.stdin.flush()
```

这段 `rest` 绕过了 pump 中 `LineFilter(filter_client_line)`；pump 随后以空 buffer 启动自己的新 `LineFilter`。后果：

1. 与 header 同包发送的 `BLOCKED_TOOLS` `tools/call` 直接到达 child，不经过 `filter_client_line`，被禁工具可绕过 relay 过滤；
2. 若 `rest` 只包含半行（无换行），旧代码把半行原样写入 child，续行再由 pump 的独立 `LineFilter` 当新行处理，破坏行边界并按错误边界做过滤。

## 2. 修复

只改 `deploy/codeg-mcp-relay.py`：

- `handle()` 在 spawn 后创建共享的 `send_lock` 与 `client_lf = LineFilter(filter_client_line)`；
- `rest` 先经 `client_lf.feed(rest)` 逐行过滤：放行行写 child stdin 并 flush，拒绝行通过 `send_all()` 回客户端且不写 child；
- 同一个 `client_lf` 传给 `pump()`，`pump` 复用该 `LineFilter`（新增可选参数 `lf=None` 保持兼容），因此 `rest` 末尾的半行缓冲会与后续 chunk 的续行拼接后再判定，跨包行边界保持完整；
- 保留 conn-limit 分支的 lazy-spawn、首帧超时、槽位回收、非阻塞 select 循环与 child 回收逻辑不变。

## 3. 回归测试

- `deploy/test_codeg_mcp_relay_filter.py` 新增真实 `handle` + 假 child 集成回归：
  - header + blocked `tools/call` 同包：blocked 调用不到达 child，客户端收到带原 id 的 `tool-blocked` 回复，槽位回收；
  - blocked `tools/call` 半行放在 header 同包 rest、续行后发：按整行过滤，不到达 child，回复原 id，槽位回收；
  - allowed `lane_notify` 半行 rest + 续行：拼回完整一整行原样到达 child 并 echo 返回，行边界完整。
- `deploy/test_codeg_mcp_relay_lifecycle.py` 同步调整既有过滤异常回收测试：因首帧现在也经过 `filter_client_line`，改为首帧 `init` 放行、后续帧 `hello` 触发过滤异常，继续验证 `pump-error` 回收槽位/线程。

## 4. 验证（本机执行）

Gate0 正面复核通过：`/work` 存在、origin=`stickland1101/bridge`、`df` 可用 107G ≥ 20G；worktree 为指定的 `/work/bridge-lane-firstframe1345-uniq`。

```text
python3 -m py_compile deploy/codeg-mcp-relay.py deploy/test_codeg_mcp_relay_filter.py  # PASS
python3 deploy/test_codeg_mcp_relay_filter.py      # PASS / FAILS: []（含 3 组新集成回归）
python3 deploy/test_codeg_mcp_relay_conn_limit.py  # 15 tests OK
python3 deploy/test_codeg_mcp_relay_lifecycle.py   # 12 tests OK
python3 deploy/test_codeg_mcp_relay_memtune.py     # 4 tests OK
python3 deploy/test_codeg_mcp_relay_sandbox.py     # PASS / FAILS: []
python3 deploy/test_mcp_relay_override_persist.py  # 17 tests OK
```

## 5. 新问题

无（none）。本 lane 即 `lane-mcprelay1303` seq3 新问题的修复，已 immediate `lane_notify` milestone 上报现象/证据/影响/建议 executor。

MCP-RELAY-FIRST-FRAME-FILTER-1345-DONE
