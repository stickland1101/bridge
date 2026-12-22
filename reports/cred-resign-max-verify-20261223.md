# cred resign / 到期告警 / 续期路径核验与最小修复 (CRED-RESIGN-MAX-VERIFY-DONE)

- Status: **已结算待合** (`settled-pending-merge`)
- Lane: `fix/cred-resign-max-verify-20261223`
- Base: `main@493e724`（隔离克隆时 main；隔离目录 `/work/bridge-credresign-20261222205629`）
- Trace: `1e6e7055`
- Marker: `CRED-RESIGN-MAX-VERIFY-DONE`
- Scope: 只读核验现网形态 + fail-first 证明 + 最小修复（到期告警默认开带逃生；renew 自链补齐 id/轮换 token 回传）。**未对生产 broker 执行 renew/issue/revoke**。

## 1. Gate0 与隔离

- `workspace_info` 映射：control `hcss-ecs-47d5` 的 `/home/collin` → executor `/work`；hostname `11b55cf0efbd`（仅 12-hex 不作为沙箱证明）。
- `/work` overlay `108G total / 105G avail`（≥20G）。
- `/work/bridge` 为 git repo（branch `main`, HEAD `493e724`），但为共享脏 checkout（`cmd/bridge/flags.go`、`cmd/bridge/relay.go`、`internal/dash/session_reconcile_test.go`、`internal/relay/relay.go`、`.bridge-preserve/`、`.pi/mcp.json`），**未触碰**。
- 隔离目录 `/work/bridge-credresign-20261222205629`，session tmp `/tmp/credresign-20261222205629-8afd66`，仅通过 capability broker 的 `insteadOf` 远端 clone/fetch/push（`https://code.stickland.top/...`），未使用匿名 GitHub。
- 仅推送本 lane 分支 `fix/cred-resign-max-verify-20261223`；未推 main/beta、未删分支。

## 2. 现网形态（只读）

### 2.1 resign 自链（自链 = 到期前续租，续租不可行时重新 bootstrap）

- 已在 main 的链路：colab-lab `gitcred_capability.py` `ensure_fresh` → `_renew_via_cli` → `bridge cred lease renew -lease ... -lane ...` → 解析 stdout JSON（`expires_at` / `max_expires_at` / 可选 `token`）→ 更新内存/env；到期或续租失败后走 `_bootstrap_via_cli`（需 admin unix socket + `BRIDGE_CRED_LEASE_BOOTSTRAP=on`）。
- bridge 侧 `credtools.RunLease renew`（`internal/credtools/lease.go` `cmdRenew`）→ `credbroker.LeaseSession.Renew` POST `/v1/lease/renew` → broker `handleLeaseRenew`/`LeaseIssuer.Renew`。
- **发现断点（已修）**：
  1. `LeaseSession.Renew` 丢弃响应中的 `id`，`cmdRenew` 输出 `"id":""`，colab-lab 无法从空字段更新能力 id。
  2. 若 broker 在续租响应中轮换 `token`，`cmdRenew` JSON 未回传新 token，调用方继续用旧 token 会立刻失败（watcher 路径会重写 env，one-shot colab 路径不会）。
- 生产自链限制：本机没有 `/work` 下管理员 socket 证明，且 `/tmp/.colab-lab/cred-broker/` 只有 0600 env 文件、无 `lease.token`。到期后靠 bootstrap 重新签发需要 admin socket/spec，本次按只读约束**未触发**。

### 2.2 到期告警

- 既有门禁：`deploy/deploy_agent.py` 的 cred window gate（缺任一时间或剩余不足直接 UNKNOWN/REFUSED）；`scripts/path-selfcheck` 一类部署检查。无专门常驻到期告警守护进程；告警通道 `lane_notify`。
- **发现缺口（fail-first）**：`bridge cred doctor`（已安装二进制版本 `4c29f40`）只判断“已过期 / max-before-expires”，窗口内仍 `ok=true, ready=true, rc=0`：
  - fail-first 现场：合成 `EXPIRES=+2m`、`MAX_EXPIRES=+3m`、假 `cbt_` token，`-capability-only -no-broker` → `pre-fix rc=0`，`ok=true ready=true`，checks 中根本没有到期告警项。
  - 同时 prep N3 的行为在修复前仍成立：doctor 近到期/MAX 不告警，且不比较 lane.env。

### 2.3 续期路径

- watcher：`cred-lease watch` / `bridge cred lease watch` 周期续租，成功后原子重写 7 键 env 与 token 文件；续租被拒不撤销/退出的 `renew-too-soon` 退避保留能力；其他拒签撤销能力并退出；重复 watcher 用 `watch.lock` 阻止烧 `MaxRenews`。
- 派发/心跳：`cmd/acp-remote` `credHeartbeat`（租约模式复用 0600 token file，按 `retry_after` 退避续租），`credgate` 在 spawn/refresh 前校验形状与到期；`docs/lifecycle-registry.md` 登记的是 deploy-agent 侧 `BRIDGE_CRED_EXPIRES/MAX_EXPIRES` 窗口门禁。
- 生产 broker `GET https://code.stickland.top/v1/cred/healthz` → HTTP 200（只读探活）。
- 本 session env（仅元数据）：`BRIDGE_CRED_EXPIRES=2026-12-22T21:54:17Z`，`BRIDGE_CRED_MAX_EXPIRES=2026-12-23T04:12:01Z`，lease `lease-cred-prod-20261214`；当前距窗口尚远，live-env 修复版 doctor `rc=0 ready=true`。生产真续签 **UNKNOWN / NOT RUN**（与 prep §10 一致）。

## 3. 最小修复（真开 + 逃生）

1. `internal/credtools/doctor.go`
   - 新增 `expiry-alert` 检查，**默认开启（真开）**：`EXPIRES` 剩余 ≤300s 或 `MAX_EXPIRES` 剩余 ≤900s 时 `ok=false, fatal=true, ready=false`，CLI rc=1；细节只输出剩余秒数与阈值，不输出 token/原始时间戳。
   - 逃生：`BRIDGE_CRED_EXPIRY_ALERT=off|0|false|no` → 检查 skipped/ok，恢复原行为；`BRIDGE_CRED_EXPIRY_ALERT_S` / `BRIDGE_CRED_MAX_ALERT_S` 可调阈值（非法值 fail-closed 报配置错误）。
2. `internal/credbroker/leasebootstrap_client.go`
   - `LeaseSession.Renew` 采纳响应 `id`（非空时），补齐 one-shot 自链能力 id。
3. `internal/credtools/lease.go` (`cmdRenew`)
   - 仅在 broker 实际轮换 token 时，把新 token 放入协议 stdout JSON `token` 字段（与 bootstrap `-print-env` 同一信任通道）；未轮换时摘要不含 token。
4. 文档登记：`docs/cred-dispatch-lane-env-20261214.md` 增加三个可选 doctor env 说明。

## 4. 测试与冒烟（Smoke）

### 4.1 自动化测试

- `TMPDIR=/tmp/credresign-20261222205629-8afd66 go test ./internal/credtools -count=1 -timeout 8m` → `ok ... 125.069s`
- `TMPDIR=/tmp/credresign-20261222205629-8afd66 go test ./internal/credbroker -count=1 -timeout 8m` → `ok ... 191.814s`
- `TMPDIR=/tmp/credresign-20261222205629-8afd66 go test ./cmd/cred-lease -count=1 -timeout 5m` → `ok ... 1.193s`
- fail-first 用例：
  - `internal/credtools/expiry_alert_test.go:TestDoctorExpiryAlertBeforeMax`（修复前缺 `expiry-alert` 检查 → fail；修复后通过，healthy/逃生分支均覆盖）
  - `internal/credbroker/lease_renew_id_test.go:TestLeaseSessionRenewAdoptsID`（修复前 `Cap.ID` 为空 → fail；修复后通过）
  - `cmd/cred-lease/renew_contract_test.go:TestRunRenewEmitsIDAndOnlyRotatedToken`（覆盖 id 采纳、轮换 token 回传、稳定 token 不回传）

### 4.2 真实 CLI 冒烟（修改模块 exact key path，均已脱敏）

构建：`TMPDIR=/tmp/credresign-20261222205629-8afd66 go build -o /tmp/credresign-20261222205629-8afd66/bridge ./cmd/bridge` → rc=0（`-rwxr-xr-x ... bridge`）。

1. fail-first（安装的旧二进制 `4c29f40`，合成窗口，假 fixture token）：
   `env BRIDGE_CRED_EXPIRES=<now+2m> BRIDGE_CRED_MAX_EXPIRES=<now+3m> BRIDGE_CRED_TOKEN=<fixture-cbt> BRIDGE_CRED_ID=fixture-id BRIDGE_CRED_LANE=fixture-lane BRIDGE_CRED_LEASE=fixture-lease /usr/local/bin/bridge cred doctor -json -capability-only -no-broker`
   → `rc=0`，`ok=true ready=true`，无 `expiry-alert`（缺口复现）。
2. 修复后同一合成窗口：
   `env ... /tmp/credresign-20261222205629-8afd66/bridge cred doctor -json -capability-only -no-broker > post-fix-alert.json`
   → `rc=1`，`ok=false ready=false`，`expiry-alert` detail=`near expiry: expires-in 119s <= 300s, max-expires-in 179s <= 900s ...`。
3. 逃生开关同一合成窗口：
   `env BRIDGE_CRED_EXPIRY_ALERT=off ... ./bridge cred doctor ...`
   → `rc=0`，`ok=true ready=true`，`expiry-alert` skipped/ok。
4. 真实 session env（不打印任何 env 值）：
   `./bridge cred doctor -json -capability-only -no-broker`
   → `rc=0`，`ok=true ready=true`，`expiry-alert` detail=`outside alert window (expires > 300s, max > 900s)`。
5. 生产只读探活：`curl -sS -o /dev/null -w 'healthz_http=%{http_code}\n' --max-time 10 https://code.stickland.top/v1/cred/healthz` → `healthz_http=200`。
6. 输出文件中未出现 fixture token 或 `PI_CRED_KEY_*` 值（脚本仅打印 JSON 摘要字段/check 列表）。

## 5. 登记面 / 双写 / 冲突 / Schema

- registry（生命周期/DB/任务表）：**无**。不新增持久化状态、不写 DB、不改 lifecycle-registry（该表仅登记 deploy-agent/pipeline env；本次 env 是 lane 侧 `bridge cred doctor` 读点，已写入 lane env 文档）。
- env：新增 3 个可选读点（`BRIDGE_CRED_EXPIRY_ALERT`、`BRIDGE_CRED_EXPIRY_ALERT_S`、`BRIDGE_CRED_MAX_ALERT_S`），仅 `bridge cred doctor` 消费；默认开/300s/900s；未改 deploy-agent/env 注入器或 broker 配置。无生产配置改动。
- 双写面：**无**（未改 lane.env/token 写入逻辑与 broker；`cmdRenew` stdout 仅在轮换时回传 token，不落盘、不写日志）。
- 冲突面：**无新增冲突**；已知外部冲突见 §6（N1 三个 MAX 时间源、N2 进程 env 与 lane.env 身份不一致），本修复不覆盖/不静默选择数据源。
- schema：**无**（无 DB/schema/API 字段变更；doctor JSON 仅新增一个 checks 条目，字段结构不变）。

## 6. New issues / 未决（已 `lane_notify` milestone）

1. **N1 MAX 时间源冲突（prep 既有，仍需 owner）**：任务 prose `2026-12-23 10:05:52 CST` vs `/tmp/.colab-lab/cred-broker/lane.env` `2026-12-23T03:13:29Z`（11:13:29 CST）vs 本 session env `BRIDGE_CRED_MAX_EXPIRES=2026-12-23T04:12:01Z`（12:12:01 CST）。不同 lease/会话值不同；建议确认唯一权威来源（lease watcher 写入值），并按 live `MAX_EXPIRES` 排程，勿按 prose 固定时间。
2. **N2 lane.env 与进程 env 身份不一致（prep #8）**：TOKEN/ID/LANE 不同（URL/LEASE/MAX 一致）；当前 doctor 不比较 lane.env，本次未改，避免掩盖冲突。建议由 authoritative watcher 刷新 lane.env 或显式选择源，再真续签。
3. **N4 无 `lease.token`**：`/tmp/.colab-lab/cred-broker/` 只有 lane.env（0600），无配对 lease.token；依赖 token file 的路径可能继续失败，需 lease watcher/bootstrap 产出。
4. 已安装 `/usr/local/bin/bridge` 仍是旧版 `4c29f40`（无 `expiry-alert` 修复）；本次只在隔离目录构建/冒烟，**未替换生产二进制**，待合入/部署生效。
5. 生产 broker 真续签/轮换仍 UNKNOWN / NOT RUN；本 lane 未改动凭证/租约状态。

## 7. Landing

- 分支：`fix/cred-resign-max-verify-20261223`（已推 checkpoint `b994fa0`，最终结算 commit 见推送记录/HEAD）
- 只改：`internal/credtools/doctor.go`、`internal/credbroker/leasebootstrap_client.go`、`internal/credtools/lease.go`、测试、`docs/cred-dispatch-lane-env-20261214.md`、本报告。
- 未启用 `BRIDGE_CRED_DIRECT_FETCH`，未改生产配置/nft 限额，未打印凭证，未删分支。
- 合入要求：由 merge lane 合入 main 后生效；本 lane 状态 = 已结算待合。
