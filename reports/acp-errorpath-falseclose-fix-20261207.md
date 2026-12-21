# acp-remote 错误路径假关修复（fix/acp-errorpath-falseclose-20261207）

Status: 完成机制核对 / 缺口补齐 / 回归测试（终稿证据见下节）

- 分支：`fix/acp-errorpath-falseclose-20261207`（base origin/main `ba61d69`）
- 远端（显式，未从租约文件推断）：`https://github.com/stickland1101/bridge`
- WIP 起点：`b5f7f5b5f6322b2096452b8273eb97a40f302946`（+62/−1，turnretry.go）
- Gate0（本轮复核）：`mkdir -p ~/.config/git` + 从 `/work/credstage` 复制凭据并
  `chmod 600` 后，`git ls-remote https://github.com/stickland1101/bridge` rc=0
  （main `ba61d69…`，目标分支 `b5f7f5b…`）；凭据值未记录。

## 机制（已钉死）

1. pi 的「Pi auto-retry exhausted; the turn failed」与 provider_freeblock
   终局消息只是**单次 LLM 调用级**失败信号，不是 agent 循环终局。
2. pi-acp/pump 在 `settleTurn` 里立即以 JSON-RPC error 结算 `session/prompt`；
   出口守卫把非法 stopReason 改写为 `-32603`，codeg 记 `turn_end=rejected`
   并把会话标成 cancelled。
3. 同一 `settleTurn` 还发 `session_info_update running:false`，但约 1 秒后
   `agent_thought_chunk` 恢复并持续产出数千行——会话实际仍在跑，用户侧
   显示后台，即假关。错误路径的 `running:false` 不可信。
4. conv 4054 自身五次假关（rejected turn_end 后转录持续增长）；
   stopReason 解析崩溃已根除、end_turn 路径假关 0/20，本缺陷只在错误路径
   **结算时机**。

## 设计（WIP 机制保留，本轮核对后补齐缺口）

- pump settle-grace 扩展到 `error`/`rejected`：当
  `hasPiRetryEvidenceLocked() + sawToolCall + L4 未接管` 时，由
  `holdGraceLocked` 暂缓结算，不注入 continue（agent 已自行续跑）。
- 错误路径扣留打 `graceErrPath=true`：`running:false` 终局行对其不可信，
  只刷新静默窗；可见 fatal 文本也只显形、不当场放行结算。
- 释放条件仅 180s 静默 / 30min 上限 / cancel 后 5s / session-end；放行仍走
  出口守卫，保持合法 JSON-RPC error（S6 不回归）。

### WIP 核对发现的缺口（本轮已补齐，checkpoint `3f232bc`）

1. 首条 error 已删 `pendingMethod`，后续同 id 响应被当 UNTRACKED 直通：
   `retry-exhausted → end_turn` 会双结算且最终结果错。现按 `graceHeldID` /
   `promptID` 认领：后续终局错误替换扣留并重开静默窗，合法 end_turn 则
   `discardGraceLocked("superseded-final")` 后作为唯一最终结算放行。
2. provider_freeblock 命中既有 fatal 分支当场放行结算，绕开新守卫：
   现将 `errorGraceCandidateLocked` 判定前置到 fatal 分支；可见 fatal 文本
   照常显形一次，结算响应同样扣进宽限层。
3. fatal 通知行（`force`）会经 `graceOnUpdateLineLocked` 立刻放行扣留：
   改为 `force && !graceErrPath` 才放行，错误路径只刷新静默窗。

## 回归测试（确定性，无 sleep / retry / Skip / 放宽断言）

新增 `internal/sessionclient/errorpath_falseclose_test.go`，复用 fake clock +
逐帧注入支架，全部断言在 `Advance` 返回后即刻判读：

- `TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn`：retry-exhausted
  后 thought/tool 继续、running:false 不可信、同会话**第二次**注入终局错误
  仍扣住；最终 end_turn 恰好结算一次且为最终结果（静置 20min 不重复）。
- `TestErrorPathFalseCloseProviderFreeblockContinues`：freeblock 可见文本只显形
  一次，error + 第二次 rejected 均扣住，循环继续后 end_turn 唯一结算。
- `TestErrorPathTrueTerminalStillSettlesLegalError`：无后续活动时静默窗到期
  放行原 error，出口改写为 `-32603`（无 `stopReason:error` 出下游）；合法
  end_turn 逐字节原样放行，S6 不回归。

反证：把同一测试文件复制到 WIP `b5f7f5b` 工作树运行，前两例 FAIL
（第二次终局错误当场结算 / freeblock 当场结算），第三例 PASS；终局三例全 PASS。

## 测试执行与双侧对账

执行环境：租约本机 `/usr/local/go/bin/go version go1.27.4`；测试 detached 启动
（`setsid nohup … >/tmp/acperr_*.log 2>&1; echo $? >/tmp/acperr_*.rc`），只轮询
日志行数与 `.rc`；测试代码内无 sleep / retry / Skip / 放宽断言。命令：

```
go test -count=1 -v ./internal/sessionclient/... ./internal/dispatch/... \
  ./cmd/acp-remote/... ./cmd/bridge/...
```

改动前（WIP `b5f7f5b`，改动前既有测试集）：**rc=0**

```
ok  .../internal/sessionclient  11.302s
ok  .../internal/dispatch       0.040s
ok  .../cmd/acp-remote          75.827s
ok  .../cmd/bridge              25.184s
```

改动后（终局代码 + 新增 3 例）：**rc=0**

```
ok  .../internal/sessionclient  11.063s
ok  .../internal/dispatch       0.033s
ok  .../cmd/acp-remote          76.126s
ok  .../cmd/bridge              25.241s
```

失败集（两侧 `grep -E '^--- FAIL:|^[[:space:]]+--- FAIL:' | sort -u`）：前 0 条、
后 0 条；对称差原文（`comm -3 /tmp/fail_before.txt /tmp/fail_after.txt`）：

```
(空，0 行；检查 rc=0)
```

对账口径：两侧均为改动前已存在的同一测试集；新增 3 例单列在上节（WIP 上红、
终局绿），不把「修复使新测试转绿」算成对账退步。

ACP-ERRORPATH-FALSECLOSE-DONE
