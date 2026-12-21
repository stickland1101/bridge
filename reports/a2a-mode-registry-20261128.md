# A2A mode 注册表包（internal/mode/）收尾报告

- 任务：MODE-REGISTRY-20261128
- 日期：2026-11-28
- 执行 agent：qoder-cn-remote（Colab 租约落点）
- 分支：`a2a-mode-registry-20261128`
- 基线：远端 `main` `ef8296d693da2e34d76a1189874f014960b4ee38`（已从该点切出）
- 设计依据：设计文档 §3.6 / §2.2、A2A 深研 §6.2（映射：ACP session ↔ A2A contextId，ACP turn ↔ A2A Task）

## 一、实际落点（remote，未落 local）

| 项 | 值 |
|---|---|
| 落点类型 | Colab 执行面容器（qoder-cn-remote 租约） |
| hostname | `6407ff2ad5bf` |
| 容器 IP | `172.28.0.12` |
| Colab tunnel / 租约标识 | `cc48301118ce562b961b3c22d803539adc1e0c19`（`COLAB_KERNEL_MANAGER_PROXY` 的 tunnel url 中的 `m/cc4830…`） |
| bridge 后端注册名 | `colab-c`（`bridge serve -connect wss://colab.uglycat.cc/v1/tunnel/register -name colab-c`） |
| 会话启动时间 | 2026-11-28 07:04:15 UTC（kernel 进程 lstart） |
| 到期时间 | Colab 未暴露固定到期时间戳（GCE metadata `169.254.169.254` 不可达，环境变量无 expiry）。租约以 Colab 会话存活为准，非固定墙钟到期。 |
| 工作副本 | `/work/bridge-a2a-mode`（带 .git，clone 自远端分支；`/work/bridge` 运行时副本无 .git 未触碰） |
| Git 凭据落点 | `/work/gitcred-stage/.git-credentials`（`~/.gitconfig` 的 `credential.helper = store --file …`），与当前落点为同一执行面租约；`git ls-remote origin` 与 `git push` 均成功，确认凭据属于当前落点租约。 |

Go 运行时：执行面原本无 Go，使用已下载的 `go1.27.4` 官方 tarball（`~/goroot`，`~/goroot/bin/go`），按会话临时 `export PATH=$HOME/goroot/bin:$PATH` 使用，未落系统 PATH。

## 二、分支与提交

| 提交 | 说明 |
|---|---|
| `ef8296d` | 基线（远端 main 上切出点） |
| `c1c420a` | `feat(mode): mode 注册表包 + 快照核对校验 helper`（本包全部代码 + 测试） |
| （本报告提交） | 报告落盘 |

每次推送后均以 `git ls-remote origin refs/heads/a2a-mode-registry-20261128` 核对远端分支头与本地一致。

## 三、选址：`internal/mode/verify.go`（未选 `cmd/bridge/mode-verify.go`）

任务要求二选一。最终落在 **`internal/mode/verify.go`**，理由：

1. **`internal/mode/` 本就必须新建**（任务要求“新建 mode 注册表包 internal/mode/”），校验 helper 与注册表同包，内聚、无跨包暴露面。
2. **可用 fake snapshot 单测**：任务硬要求“非法 mode 用 fake snapshot 测，不要连真实 codeg”。`Verifier` 把 `SetMode` / `ReadSnapshot` 以函数注入，测试完全不连真实 codeg；这正是必须放在库层、而非 CLI 层的原因。
3. **`cmd/bridge/mode-verify.go` 不可达**：`cmd/bridge/main.go` 是显式 `switch os.Args[1]` 分发，新增一个子命令文件必须改 `main.go` 加 `case`——而 `main.go` 属于“不改现有业务文件”的禁改范围。不加 `case` 的独立文件无法被调用，形同死代码。
4. **可被 Go 侧 acp-remote 直接 import**：`cmd/acp-remote` 与 `internal/*` 同为 Go 包，`import "github.com/stickland1101/bridge/internal/mode"` 即可用，无需改 acp-remote 主流程。
5. 关于 Python 侧（codeg_sessions.py）：它不能 import Go。对其暴露需要一个薄 CLI 子命令，而那要求改 `cmd/bridge/main.go`（禁改）。因此本包交付“可 import 的校验核心 + 可 `ParseSnapshot` 的快照解码”，把 Python 侧的 CLI 包装留作后续独立改动，本包不越界。

> 说明：全程未改 `cmd/acp-remote/main.go` 主流程（presync-manifest / mcp-rewrite 区域），未改任何现有业务文件。

## 四、实现概要

### 4.1 `internal/mode/mode.go` —— 注册表（数据，不是 if-else）

- 类型：`SetMethod`（`acp_set_mode` / `cli-flag` / `none`）、`Mode{ID,Name}`、`Snapshot{CurrentModeID, AvailableModes}`、`Spec`。
- `Spec` 字段：`Agent`、`Aliases`、`ModeID`、`SetMethod`、`NeedsSetMode`、`Verify`（核对方式）、`SilentFailure`（已知静默失效形态）。
- `Lookup(agent)`：规范名 + 别名（不区分大小写/空白）命中。
- `All()`：按规范名排序的全部行。
- `Snapshot.BypassID()`：返回 `available_modes` 中 `name` 含 `bypass`（不区分大小写）的项 id；供未知 agent 推断，**不猜 modeId**。
- `ParseSnapshot([]byte)`：兼容扁平 `{current_mode_id, available_modes}` 与 ACP 嵌套 `{modes:{...}}` 两种快照 JSON。

### 4.2 `internal/mode/verify.go` —— 校验 helper

`Verifier{Agent, SetMode, ReadSnapshot, Settle, Sleep}`，`NewVerifier(...)` 默认 `Settle=DefaultSettle(3s)`、`Sleep=time.Sleep`。

`Ensure(ctx)` 逻辑：

1. `Lookup(agent)` 取规范 modeId / 设 mode 方式。
2. 未知 agent：读快照 `BypassID()`，选到含 Bypass 的项再做；无 Bypass 项 → 明确报错，绝不猜。
3. `SetNone`（pi）/`SetCLIFlag`（CodeBuddy）：**不调用 set_mode**，直接返回 nil（pi 无 bypass；CodeBuddy 走启动 flag）。
4. `SetACP`：调用 `SetMode(expected)`。**返回 nil 只代表传输/协议层没报错，不代表成功**——ACP 对无效 modeId 也返回 200/null。
5. **隔 `Settle`（默认 3 秒）重读快照**，比较 `snap.CurrentModeID == expected`。
6. 不等 → 返回 `*MismatchError{Agent, Expected, Actual, Available}`，错误串含 agent、期望 mode、实际 mode、available 列表；不静默通过。
7. 传输错误 / 读取错误 / 未知 agent 无 Bypass 均返回带上下文的明确错误（`errors.Is/As` 可判别）。

这直接实现任务要求的“acp_set_mode 返回 200 null 不算成功；无效 modeId 也返回 200，必须重读快照核对；核对失败返回明确错误”。

## 五、测试与构建（全绿，已实跑）

环境：`go version go1.27.4 linux/amd64`，工作副本 `/work/bridge-a2a-mode`。

| 命令 | 结果 |
|---|---|
| `gofmt -l internal/mode/` | 空（格式干净） |
| `go build ./...` | 通过（`BUILD_OK`） |
| `go vet ./...` | 通过（`VET_EXIT=0`，全仓） |
| `go test ./internal/mode/...` | `ok  github.com/stickland1101/bridge/internal/mode` |

`go test -v` 共 **14 个测试函数全部 PASS**。必须覆盖的三项：

- `TestEnsureInvalidModeIDReturns200StillFails` —— set_mode 返回 200/null、`current_mode_id` 不变，判为 `*MismatchError`（agent=command_code 期望 bypass 实际 default）。**无效 modeId 返回 200 也判失败**。
- `TestEnsurePiDoesNotSetMode` —— pi（`custom:pi-remote`）Ensure 不调用 `SetMode`、不读快照即返回 nil。**pi 不设 mode**。
- `TestEnsureQoderYoloPasses` —— qoder 设 `yolo` 后快照 `current_mode_id==yolo`，核对通过；断言 set_mode 恰调用一次 `yolo`。**qoder yolo 核对通过**。

其余：未知 agent 按 Bypass name 推断并核对通过、未知 agent 无 Bypass 明确失败、传输错误包装（`errors.Is`）、set 后读快照失败包装、重读前等待精确为 3s、CodeBuddy CLI flag 不调 acp_set_mode、`NewVerifier` 默认值、Lookup 规范名/别名、注册表一致性（NeedsSetMode⇔SetACP、SetNone 的 ModeID 为空、Verify/SilentFailure 非空）、BypassID 大小写不敏感、ParseSnapshot 扁平/嵌套/非法 JSON。

全部用 fake snapshot / fake set+read，未连真实 codeg。

## 六、mode 表全文（已核实）

| agent 名 | modeId | 是否需要设 mode | 设 mode 方式 | 核对方式 | 已知静默失效形态 |
|---|---|---|---|---|---|
| claude（custom:claude-remote） | `bypassPermissions` | 是 | acp_set_mode | 设完隔几秒重读快照，`current_mode_id == bypassPermissions` | 对 command_code 用 `bypassPermissions` 会静默无效 |
| command_code（command-code-remote） | `bypass` | 是 | acp_set_mode | 设完隔几秒重读快照，`current_mode_id == bypass` | 对它用 `bypassPermissions` 返回 200 但不生效 |
| pi（custom:pi-remote） | 无 bypass | 否 | 不设 mode，直接发 prompt 即可跑工具 | `available_modes` 只有思考档位 `off/minimal/low/medium/high/xhigh/max` | 对它调 `bypassPermissions` 返回 200 但 `current_mode_id` 不变（2026-11-25 实测） |
| qoder-cn-remote（qoder / qoder-cn） | `yolo` | 是 | acp_set_mode | 快照 `available_modes` 中 name 为 `Bypass Permissions` 的项 id 即 `yolo`；设完重读 `current_mode_id == yolo`（2026-11-28 15:12 live 核实，set-mode yolo 后 verified=true） | 无效/错误 id 也返回 200，须重读核对 |
| CodeBuddy（codebuddy-remote） | `bypassPermissions` | 否（非 acp_set_mode） | 启动参数 `--permission-mode bypassPermissions`（CLI flag） | 启动参数核对 | 误当 ACP mode 设置不会生效 |
| Antigravity（antigravity-remote） | `yolo` | 是 | acp_set_mode | 设完隔几秒重读快照，`current_mode_id == yolo` | `default`/`auto_edit` 需人工确认工具；无效 id 也返回 200，需重读核对 |
| 未知 agent（兜底） | 读快照推断 | 是（若存在 Bypass 项） | acp_set_mode | 读 `modes.available_modes`，选 name 含 `Bypass` 的项，设完再重读核对 | 不要猜 modeId；无 Bypass 项时明确失败 |

另：默认 `auto` 会挡 shell 与联网，因此需要 bypass 类 mode 才能在无人工确认下跑工具。

## 七、合规性

- 未合 main、未部署、未重启任何服务、未重建 dist。
- 未触碰禁碰文件：colab-lab 的 `rotation.py` / `rotation_controller.py` / `rotation_rescue.py` / `session_backup_cron.sh`、`cmd/bridge/shim.go`、`rotation.json` / pool 配置 / proxy，以及 `internal/agents` 等其他 A2A 包的文件。
- 未改 `cmd/acp-remote/main.go` 主流程。
- 改动仅：新增 `internal/mode/`（4 文件：mode.go、verify.go、2 个 _test.go）+ 本报告。`go.mod`/`go.sum` 未改（纯标准库，无新依赖）。
- 全程在带 .git 的 `/work/bridge-a2a-mode` 工作副本中操作，未在无版本控制副本里干活；未使用 force push。

## 八、未完成项 / 后续

1. **Python 侧 CLI 包装**：codeg_sessions.py 不能 import Go；如需其直接调用，需在 `cmd/bridge` 加一个薄子命令（须改 `main.go` 的 switch，属禁改的现有业务文件），留作后续独立改动。
2. **acp-remote 接线**：本包提供可 import 的核心；把 `mode.Verifier` 接入 acp-remote 的 session 流程（提供真实的 `SetMode`/`ReadSnapshot`）是另一条线的工作，本包刻意未动其主流程。
3. **其他 agent**：`internal/agents` 里 Codex/OpenCode/traecli 等的权限 mode 尚未核实（表中未列，避免猜测）；待取证后作为新行加入注册表。
4. 未做真实 codeg 联调（任务要求用 fake snapshot 测，不连真实 codeg）。