# bridge acp-remote 终端工具调用显示归一化 — 20261206

- 分支: `fix/acp-terminal-display-20261206`（branch-only，不合 main、不部署；合入排 plug-runtime 刀之后串行）
- 基线: main `2a10996`（任务指定基线；clone 时远端 main 已前进至 `3034f07`，续跑期间又至 `287abdf`，本分支按指定基线建、未 rebase）
- 远端: https://github.com/stickland1101/bridge.git（显式远端，未从租约文件推断）
- Gate0: `mkdir -p ~/.config/git` + 从 `/work/credstage/.git-credentials` 复制凭据（600，同时置 `~/.git-credentials`）；`git ls-remote https://github.com/stickland1101/bridge.git HEAD` rc=0
- 代码提交: `d744cbf` feat(sessionclient): normalize terminal tool-call display in pump（骨架 `ea2d570`）
- 实际后端/主机: 测试执行面为 GitHub Actions（ubuntu-latest，见下）；定向测试另在执行端租约主机 `ccf032aff9b8` 本地复跑通过。本报告终稿回读主机 `5608afaded70`。Go 1.27.4。
- 范围约束: 只改 `internal/sessionclient` + 本报告；不动 pi-acp、不动 codeg、不部署。

## 改动文件清单（终稿树 vs 基线 2a10996）

- `internal/sessionclient/termdisplay.go`（新增）：显示归一化变换器（按行缓冲、状态机、节流/截断/退出码规则）。
- `internal/sessionclient/termdisplay_test.go`（新增）：定向单测 8 例（含子例）。
- `internal/sessionclient/pump.go`（改）：pump 挂载变换器（随 pump 生命周期、跨重连存活）；`readLoop` 在 seq 去重后、写 `cfg.Stdout` 前接 `feed`（Stderr 不变）；TypeExit 与收尾终态（`resultWith`/`outReload`）冲刷半行，绝不丢行。
- `reports/acp-terminal-display-20261206.md`（本报告）。

注：为在 GitHub Actions 上做双侧全量对账，中间提交曾临时加入 `.github/workflows/termdisplay-fulltest.yml`（commits `2b31eab`/`1d1f702`/`a474a5d`/`2806305`/`083899a`），终稿提交已将其移除——终稿树 diff 不含该文件。

## 变换规则（pump.readLoop 写出前，seq 去重之后）

- 按行缓冲跨 WS 帧拼行：完整行变换后输出；以 `{` 起头的半行缓冲待续帧；普通文本/TUI 半行直通（保 shim 交互流即时性，拼接字节一致）。单行缓冲超 16MiB 原样冲刷防内存耗尽。
- 非 JSON 行、非 `session/update` 的 JSON-RPC 行、解析失败行：原样透传，绝不丢行、不改序。完全不需变换的行返回原字节（不重排键序）。
- 只处理 `params.update.sessionUpdate` 为 `tool_call` / `tool_call_update` 的通知，按 `toolCallId` 维护状态（累积输出、已发 content 长度、已结束标记）；状态随 pump 生命周期存活，重连重放由 seq 去重挡在变换之外、不重复累积。
- `tool_call`：删除 content 中 `{type:"terminal"}` 项（其余保留，全删则去 content 字段）；`kind=="execute"` 且 `rawInput` 缺失/为空对象且 `title` 非空时合成 `rawInput={"command":title}`；同 id 再次 `tool_call` 视为新调用、状态重置。
- `tool_call_update`：累积 `_meta.terminal_output.data`；状态 `completed`/`failed`（最终必注入）或累积较上次已发增长 ≥2048 字节时，注入 `content=[{"type":"content","content":{"type":"text","text":<累积全文>}}]`（含则替换 terminal 项，其余非 terminal 项保留）；小增长不注入。`_meta`（terminal_output/terminal_exit）原样保留。
- 最终状态且 `rawOutput` 缺失时置 `rawOutput=<累积/注入全文>`；累积为空时以 `rawOutput` 字符串为文本源（qoder 型最终更新）。已有文本 content 的更新不改其 content（claude 型整行不变），仅仍累积 `_meta`。
- 退出码：最终文本未含 `Command exited with code` 且非「exit_code=0 且 completed」时，末尾追加 `\n\nCommand exited with code <N>`（取 `_meta.terminal_exit.exit_code`）。
- 内存上限：单 toolCallId 累积封顶 256KB，超出截断（不切多字节字符）并在注入文本末尾加 `...[truncated: output exceeds 256KB 截断]` 标注。最终状态后清理累积、保留已发标记防重复注入；重复最终更新不重复注入，带新数据的同 id 更新按新调用处理。

## 单测结果

新增 `TestTermDisplay*`（执行端 ccf032aff9b8 复跑 + Actions 全量内含）：

- `TestTermDisplayPiSequence` PASS：tool_call(terminal、无 rawInput)→两段 terminal_output→terminal_exit failed(1)；变换后 `rawInput.command` 合成、无 terminal 项、最终 content+rawOutput 为累积全文并带退出码行、`_meta` 保留、重复最终更新不重复注入。
- `TestTermDisplayQoderSequence` PASS（含两子例）：自带 rawInput 不被改写；最终 `content=[terminal]`+`rawOutput` 字符串 → content 为文本（有累积以累积为准；无累积以 rawOutput 为源），completed+exit0 不追加退出行。
- `TestTermDisplayClaudeSequenceUnchanged` PASS：已有文本 content 的 tool_call/update 整行逐字节不变。
- `TestTermDisplaySplitAcrossFrames` PASS：一行切三段/两段 WS 帧，半行不出、拼完正确变换。
- `TestTermDisplayPassthrough` PASS：纯文本（含无换行半行直通）、非 session/update JSON、agent_message_chunk、坏 JSON、空行均原样。
- `TestTermDisplayThrottle` PASS：100B 不注入、2100B(≥2048) 注入全文、+10B 不注入、最终必注入且自带退出行不重复追加。
- `TestTermDisplayCap256KB` PASS：300KB 输入封顶 256KB+截断标注，rawOutput 同步封顶。
- `TestTermDisplayIDReuseAfterFinal` PASS：同 id 新 tool_call 累积重置。

执行端定向复跑：`go test ./internal/sessionclient/... -run TestTermDisplay -count=1` PASS；`go test ./internal/sessionclient/... -count=1` PASS（21.3s）。`gofmt -l` 无输出、`go vet ./internal/sessionclient/` 通过。

## 全仓失败集对账（候选 vs 基线 2a10996，go test ./... -count=1）

执行端全量两次因租约轮换/网关中断未跑毕（2 CPU 冷编译慢），改走任务允许的 GitHub Actions 双侧同环境对账：临时工作流在同一 job 内先 checkout 候选代码树跑全量、再 checkout 基线 `2a10996` 跑全量（51 包）。四轮运行失败名如下：

| Actions run | 候选失败集 | 基线失败集 |
|---|---|---|
| 47612994994 | TestDestroyKillsEscapedProcess, TestLifecycleObservableEndToEnd | ∅ |
| 47613495227 | ∅ | TestRunRecordsTombstoneOnExit |
| 47613983485 | TestRelayDisconnectLogsLiveStreams | ∅ |
| **47614461200** | **∅** | **∅** |

- 前三轮的失败全部落在候选未触碰的时序类测试（`internal/server` 墓碑/生命周期、`internal/relay` 断连日志），且每例在同侧其余轮次均通过，属既有 flake，非本刀引入。
- 终轮 47614461200（工件 15972553738）：候选 47 包 ok + 4 无测试文件、基线 47 包 ok + 4 无测试文件，双侧失败集均为空，**逐名对称差 = 0，零新增失败**。`internal/sessionclient` 双侧均 ok（候选 9.409s / 基线 9.450s）。

全量构建/测试只在执行端与 GitHub Actions 跑，未在控制面构建、未本地打包。

## 远端分支头

- 代码头: `d744cbffd1ae581e9948880abbf9c9df1d72f7a2`
- 终稿头: 本报告提交（推送后以 `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/fix/acp-terminal-display-20261206` 回读为准，见任务终答）。
