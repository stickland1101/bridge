# 长 TMPDIR 下 unix socket 路径超限修复验收（20261216）

- 分支：`fix/bridge-long-tmpdir-20261216`
- 合入目标：`beta`（本分支仅推 fix 分支，不直推 `beta`/`main`）
- 基线：`beta` @ `5743d0325a6fce5bff6d6edd5fddf7b0538687bb`（工作期间 `beta` 由 `0037a6836293e1ce7ee80c4c5752295c625deb59` 前进 5 个提交，本分支已 rebase 到最新 `beta`）
- Marker：`BRIDGE-LONG-TMPDIR-0428-DONE`
- 状态：**DONE**（长 TMPDIR 相关测试全部 PASS，分支已推并复核远端头）

## Gate0

- 主机：`2e459e78e3e1`，非控制面 `hcss-ecs-47d5`；未仅凭 12 位 hex 主机名判定沙箱。
- 正面核验：`/work` 存在且可写。
- 磁盘预检：`df -BG /work` 可用 `105G`（>= 20G），满足门槛。
- 隔离目录：`/work/lane0428-06`；临时文件、Go 工具链/模块缓存、测试日志均在会话专属 `/tmp/lane0428-06/` 下。

## 根因与基线现状

Linux `sockaddr_un.sun_path` 可用路径上限为 107 字节；当会话专属 `TMPDIR` 过长时，测试把 socket 放在 `t.TempDir()` 下会得到超长路径并报 `bind: invalid argument`。前任 lane 5294 未完成且分支未推送。

核查当前 `beta` 现状：修复提交 `020598ff836ad17d60fe51ba6d4bfda060a5aeda`（`fix: keep unix socket paths within sun_path limit under long TMPDIR`）已由 `97161f350e733e5b15916e138885395c540df396`（`MERGE-BRIDGE-BETA-0018 long-tmpdir-sunpath`）合入 `beta`，且在最新 `beta` 上 `git merge-base --is-ancestor 020598f HEAD` 仍为真。因此本分支基于最新 `beta` 建立，未重复修改同一修复；交付分支历史包含该修复及其验收报告。

修复面（已在基线中）：

- 产品侧：`internal/credbroker/unixsocket.go` 定义 `maxUnixSocketPathLen = 107` 与 `checkUnixSocketPath`；在 `config.go`（启动/`-admin-socket` 校验）、`dispatch_client.go`、`leasebootstrap_client.go` 等入口提前拒绝超长 socket 路径，返回含 107 字节限制的明确错误，避免不透明的 bind/dial 失败。
- 测试侧：`cmd/acp-remote/cred_stage7_test.go`、`cmd/cred-lease/main_test.go`、`internal/archive/sync_skip_test.go`、`internal/client/push_stream_skip_test.go`、`internal/credbroker/dispatch_test.go`、`internal/credbroker/leasebootstrap_test.go` 使用短路径 `shortSocketDir`（archive/client 树内使用短根目录），使 socket 路径独立于 `TMPDIR` 长度。

## 长 TMPDIR 验收与回测

环境：`go1.27.5 linux/amd64`，`CGO_ENABLED=0`，`GOTOOLCHAIN=local`；会话专属 `GOCACHE`/`GOMODCACHE`/`GOPATH`。测试 `TMPDIR` 为：

```text
/tmp/lane0428-06/tmp/tttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttttt
len=111
```

命令（逐包串行，`-p 1 -count=1`，每包 timeout 300s；rebase 到最新 `beta` 后执行，包含新合入的 `internal/lanequeue`）：

```bash
go test -p 1 -count=1 ./internal/credbroker ./internal/sessiontmp ./internal/archive \
  ./internal/client ./internal/credtools ./internal/lanequeue ./cmd/cred-lease \
  ./cmd/acp-remote ./cmd/bridge
```

最终重跑结果（完整日志：`/tmp/lane0428-06/test-summary-final2.txt` 及各 `final2-*.log`）：

| 包 | 结果 | 耗时 | rc |
|---|---|---:|---:|
| `internal/credbroker` | `ok` | 23.180s | 0 |
| `internal/sessiontmp` | `ok` | 0.003s | 0 |
| `internal/archive` | `ok` | 0.021s | 0 |
| `internal/client` | `ok` | 3.251s | 0 |
| `internal/credtools` | `ok` | 0.028s | 0 |
| `internal/lanequeue` | `ok` | 0.163s | 0 |
| `cmd/cred-lease` | `ok` | 0.043s | 0 |
| `cmd/acp-remote` | `ok` | 80.217s | 0 |
| `cmd/bridge` | `ok` | 24.904s | 0 |

原始输出摘要：

```text
ok  	github.com/stickland1101/bridge/internal/credbroker	23.180s
ok  	github.com/stickland1101/bridge/internal/sessiontmp	0.003s
ok  	github.com/stickland1101/bridge/internal/archive	0.021s
ok  	github.com/stickland1101/bridge/internal/client	3.251s
ok  	github.com/stickland1101/bridge/internal/credtools	0.028s
ok  	github.com/stickland1101/bridge/internal/lanequeue	0.163s
ok  	github.com/stickland1101/bridge/cmd/cred-lease	0.043s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	80.217s
ok  	github.com/stickland1101/bridge/cmd/bridge	24.904s
ALL_RC=0
```

较早基线 `0037a68` 上同长 TMPDIR 的全量重跑也全绿（`/tmp/lane0428-06/test-summary.txt` 与 `test-*.log`：credbroker 28.811s、sessiontmp 0.002s、archive 0.018s、client 3.241s、credtools 0.028s、cmd/cred-lease 0.050s、cmd/acp-remote 80.366s、cmd/bridge 25.207s）。验收结论：**PASS**。

## 交付与远端复核

- 仅推分支 `fix/bridge-long-tmpdir-20261216` 到 `origin`，未推送 `main`/`beta`。
- 推送后以 `git ls-remote origin refs/heads/fix/bridge-long-tmpdir-20261216` 复核远端头与本地 HEAD 一致（见最终回复/工作区证据）。
- `beta` 推送 HTTP 403 为既有未解问题，按要求未尝试合入或推送 `beta`。

## 新问题

1. **lane_notify MCP 工具在迁移后的沙箱不可用**
   - 现象：调用 `mcp__codeg_mcp__lane_notify` 返回 `Tool not found`；仅第一轮（旧主机 `b0b178d31afd`）成功写入 `start`（seq=1），当前主机无法发送 `milestone`/`done` 到控制面收件箱。
   - 证据：`/tmp/.pi/mcp.json` 指向 `/usr/local/bin/codeg-mcp`，但该文件不存在（`ls: cannot access '/usr/local/bin/codeg-mcp': No such file or directory`）；容器内无 `lane-inbox` 目录或可用 MCP socket；`HOME=/tmp`，非控制面 `/home/collin` 状态目录。
   - 影响：控制面 lane 收件箱缺 `milestone`/`done` 事件，需依赖分支/远端头与任务状态交叉核对；本轮按 `deploy/codeg-mcp-workspace.py` 中同一 `lane_notify()` 实现，在隔离 HOME 下写入本地留痕作为降级证据（不冒充控制面投递）。
   - 建议：在迁移/执行端镜像中恢复 `/usr/local/bin/codeg-mcp` 与有效 relay 凭据，或为执行端提供不依赖该二进制的 lane_notify 转发/文件同步通道；并考虑落实 `docs/lane-notify-inbox.md` §9 的 acp-remote marker tap 兜底。

2. **promisor 批量取 blob 时单请求 want 数上限过低（>10 触发 HTTP 400）**
   - 现象：`git fetch --stdin --filter=blob:none` 一次传入 20 或 40 个缺失 blob OID 时失败：`error: RPC failed; HTTP 400 curl 22` / `fatal: expected 'packfile'`；单请求 2/5/10 个 OID 成功。推送分支时也因本地基线落后于远端 `beta` 触发 `pack-objects` 通过 promisor 批量补对象，命中同一 HTTP 400 而 push 失败；rebase 到最新 `origin/beta` 后仅需发送新提交对象，规避了批量补对象。
   - 证据：`/tmp/lane0428-06/fetch-chunks.log` 与 `bulk-fetch.log`；改用 10 个 OID 分块后 111 块全部成功（`chunks_ok=111 chunks_fail=0 remaining_missing=0`），随后 checkout 正常；首次 push 日志 `/tmp/lane0428-06/push.log`、`push2.log` 显示 `git fetch ... --filter=blob:none --stdin` 在 `pack-objects` 期间触发并报 HTTP 400。
   - 影响：控制面 git 代理下按对象批量补齐缺失 blob/推送旧基线分支易整批失败，需要额外分块重试或先 rebase 到最新远端；影响排障效率但可通过 <=10 OID 分块/更新基线绕过。
   - 建议：调整 git 代理/服务端单请求 want 上限或在文档中记录 10 OID 安全分块上限，避免各 lane 重复踩坑。

3. **前任会话 5294 元信息不可查**
   - 现象：`get_session_info(session_id=5294)` 失败：`broker round-trip failed: No such file or directory (os error 2)`。
   - 证据：第一轮工具调用结果；随后以 `/work` 磁盘现状、`ls-remote` 与本地 git 对象核对替代。
   - 影响：无法直接读取前任迁移失败细节，但未阻塞本分支修复核实与验收。
   - 建议：会话迁移后保留/修复 `get_session_info` 的 broker 通道，便于续跑任务读取前任上下文。

BRIDGE-LONG-TMPDIR-0428-DONE
