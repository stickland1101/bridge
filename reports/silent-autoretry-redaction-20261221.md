# Silent auto-retry + transcript redaction (SILENT-AUTORETRY-REDACTION-DONE)

- 分支：`fix/silent-autoretry-redaction-20261221`
- 基线：`main` @ `f3d9634`（Merge PR #50）
- 工作目录：`/work/bridge-silent-1547`（隔离 clone）
- 会话目录：`/tmp/lane-silent-1547/`
- 只推本分支，不合并 `beta/main`。

## Gate0

- `hostname=840e3cbf3571`，不是控制面 `hcss-ecs-47d5`。
- `/work` 存在；`/work/bridge` 是 git 仓；remote 经 `insteadOf` 指向 `code.stickland.top` broker。
- `/work` 所在 overlay 起始可用约 107G。
- `/work/bridge-silent-1547`、`/tmp/lane-silent-1547` 起始都不存在；已自行创建（见下）。

## 资源与「资源不存在怎么办」

- 隔离 clone：`git clone /work/bridge /work/bridge-silent-1547`（rc=0），再 `git switch -c fix/silent-autoretry-redaction-20261221`。
- 会话目录：`mkdir -p /tmp/lane-silent-1547`。
- 如果 `/work/bridge` 不存在：先按部署文档恢复控制面仓，不能退回共享树硬改。
- 如果隔离 clone 不存在：重新本地 clone；不要为了拿历史而 `--unshallow` / `--no-filter` / `--find-object` / 批量 blob 比对。本次 clone 是 shallow，排查只依赖当前文件、夹具和既有报告。
- 共享树 `/work/bridge` 未被修改；其未跟踪 `.pi/mcp.json` 未动。

## 变更

### 1. 结算门主动续跑（`internal/lanequeue/settle.go`, `store.go`, `cmd/bridge/laneq.go`）

- 转录尾部判据改为「最后 `turn_end`」而不是「末事件」：尾部允许 `usage_update` 等元数据；只有 `turn_end` 之后又出现新的 agent 文本/工具/`turn_start` 才标记 `TurnStale` 并跳过。
- 同时识别 `p.content.text` 与标准 ACP `params.update.content.text`，工具名同理。
- 新增 `emptyEndTurn()`：`stopReason=end_turn` 且本轮文本 `<100` 且无完成 marker。
- 新增 `Repeated`：连续 3 个完全相同的文本块，或 4 次相同工具调用且无文本。两块相同不算，夹具专门锁误报。
- `SettleConfig.AutoContinue` 打开时：
  - `done` inbox 带已推分支 → completed（已推分支强于尾部）。
  - 否则若 `emptyEndTurn` 或 `Repeated`：
    - 未到上限 → `RequeueContinueFenced`：保留原 prompt，追加 checkpoint/未推分支提醒，写 `settle_continue` 事件，票据回 `queued`。
    - 到上限 → 写 `settle_shadow_resplit`（`shadow=true dispatched=false`，只记账不重派），随后按 `silent` 终态 `failed`，并写 refill。
- 上限默认 `DefaultSettleContinueLimit=2`，退避默认 30s；`-settle-auto-continue`（默认 true）、`-settle-continue-limit`、`-settle-continue-backoff` 可配。
- 说明：`-settle-continue-limit<=0` 使用默认上限，而不是项目常见的「0=不限」。静默重试必须永远有上限，这是有意的偏离。

### 2. 重复循环判据

并入上面的 `Repeated`，只在 `AutoContinue` 打开时生效；要求完全相同内容连续 3 次或相同工具连续 4 次，低误报。7462 型若误报，可用上限和 shadow 记录回收。

### 3. pi-acp dist 的 `length` 映射残留

- `python3 scripts/sync_pi_acp_dist.py check`：rc=0，`PASS source: dist_sha256=63afc889... max_tokens=4 five_pins=5`。
- 仓内 pin `deploy/docker/pi-acp-mcp-patched-dist.js`：sha256 `63afc889...fc1a06`，`turnLength=5`，`max_tokens=4`。
- 现网运行 bundle `/work/pi-acp-pkg.cjs`：sha256 `1477fc85...c3f549`，`turnLength=0`，`max_tokens=2`。
- 结论：残留不在本仓源码，而在已部署运行 bundle；本 lane 无法重发布。Go 层兜底已存在并加强：`internal/sessionclient` 的 silent-length 探测 + 本 lane 的结算门续跑。`check-consumers` 需要 `--colab-root`/`--artifacts-root`，本环境没有完整布局，未强行跑。

### 4. 转录写入层脱敏（`internal/transcriptredact/`, `cmd/bridge/transcript.go`）

- 新增 `internal/transcriptredact`：流式逐行脱敏，无限行长度、不整读文件。
- 规则（只替换秘密段，保留结构）：
  - `https://user:pass@host` → `https://[redacted]@host`
  - `/v1/cred/...`、`/v1/git/...` → 保留 host 与 plane，路径变 `[redacted]`
  - `x-access-token:`、`Authorization: Bearer/Basic/Token`、裸 `Bearer`、`cbt_/cbk_/cba_/cnb_` token
- 归档命令 `transcript archive` 新增 `-redact`（默认 true）：gzip 前脱敏；索引/状态记录 `redacted` 与 `redactions` 计数（只有 reason 名和次数，不含原值）。
- 存量明文转录按既有 retention 处理：本 lane 不改写、不删除；归档时脱敏，未归档的明文等 retention 到期。
- 脱敏不破坏结构：替换文本不含引号/反斜杠/换行；夹具验证行数与每行 JSON 仍可解析。

## 夹具（先失败后通过）

`internal/lanequeue/settle_test.go`：

- FAIL_TO_PASS 四型：空 `end_turn`、短文本 `<100`、重复块、`turn_end` 非末事件（后跟 `usage_update`）。
- FAIL_TO_PASS 上限：`ContinueLimit=1`，首轮续跑，重派后第二轮 `failed` + `settle_shadow_resplit`。
- PASS_TO_PASS：180 字正常短结算（100-500 带）不续跑、完成；带 marker 短轮完成；inbox 带已推分支完成；仅两块相同不判重复。

`internal/transcriptredact/redact_test.go` 与 `cmd/bridge/transcript_test.go`：

- broker URL userinfo + capability path、capability token、Authorization/Bearer。
- 普通文本逐字节不变。
- 归档后行数不变、每行仍是合法 JSON、状态有 reason 计数。

## 验收指标（夹具口径）

- silent 率：4/4 silent 型在首轮被续跑，0 个直接终态；达到上限后 1/1 终态，并留 shadow 证据。
- 续跑救回率：结算门介入率 4/4（真正「救回」需线上真实模型观测，本 lane 不虚报）。
- 误触发：正常短结算、marker、已推分支、两块相同四类夹具均为 0 次续跑。
- 脱敏泄漏：0（3 类秘密全部消失），JSON 结构 100% 保留。

## 冒烟（真组件，附 rc）

- `bridge laneq serve -once`（真实二进制、临时 SQLite、临时转录/inbox、最小 backends.json）：

  ```
  tick: dispatched=0 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=0
  settle: scanned=0 completed=0 failed=0 unknown=0 baseline=0 live=0 annotated=0 continued=0 shadowed=0
  laneq_smoke_rc=0
  ```

- `bridge transcript archive -apply`（真实二进制，含 userinfo/capability/token 夹具）：

  ```
  archived day=2026-12-17 agent=pi id=x bytes_in=161 bytes_out=130 ratio=0.8075 ...
  summary mode=apply ... archived=1 ... errors=0
  archive_smoke_rc=0
  ```

  解压后：

  ```
  {"k":"update","p":{"content":{"text":"https://[redacted]@code.stickland.top/v1/cred/[redacted] cbt_[redacted]"}}}
  leak grep count = 0
  status redactions = {"broker-capability-path":1,"capability-token":1,"url-userinfo":1}
  ```

## 测试

- `go vet ./internal/lanequeue/ ./internal/transcriptredact/ ./cmd/bridge/`：rc=0。
- `go test ./internal/lanequeue/ ./internal/transcriptredact/ ./cmd/bridge/ -count=1`：全部 ok。
- `go test ./... -count=1`：rc=1，唯一失败是 `cmd/acp-remote TestEnvPairsForSessionTmpFallback`，原因是当前 shell 环境自带 `BRIDGE_SESSION_TMP`（期望 `TMPDIR=/tmp`）。`env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote/ -run TestEnvPairsForSessionTmpFallback` rc=0。与本次改动无关，其余包全部 ok。

## 凭据 / 日志 / 提交

- 未打印、未写入任何 token/凭据；脱敏计数只含 reason 与次数。
- 提交只含本次改动的显式路径，不包含环境生成的 `.bridge-preserve/`。
- 未执行 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对；未整读大文件或整仓。

## 欠账（入 PLAN）

1. 重新发布运行期 pi-acp bundle（`/work/pi-acp-pkg.cjs`），补齐 `turnLength`/`max_tokens` 映射，并在有 `--colab-root`/`--artifacts-root` 的环境跑 `check-consumers`。
2. codeg 实时转录写入层的脱敏：本仓只覆盖归档写入；实时明文落盘与 retention 需 codeg 侧处理。
3. `settle_shadow_resplit` 目前只是审计事件，不自动拆票/重派；需要 keeper/operator 消费，或后续接入 shadow 队列。
4. 线上 13-18 路小模型的真实救回率与误触发率需要在部署后观测，再决定 N=2 是否合适。
5. marker 识别是拉丁字母 `*-DONE` 形态；中文完成语不算 marker（只会多续跑一次，不会提前终态），可考虑显式 marker 协议。
6. `-settle-continue-limit<=0` 用默认上限而非「0=不限」，若统一约定需要另行评审。
