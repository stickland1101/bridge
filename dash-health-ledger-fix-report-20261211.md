# DASH-HEALTH-LEDGER-FIX-DONE — 2026-12-11 台账卡离线诊断与最小修复

分支：`fix/dash-health-ledger-stuck-offline-20261211`（基线 main `5eb20a78`，只推分支，不合入 main）
Marker：`DASH-HEALTH-LEDGER-FIX-DONE`

## 0. 前置检查（Gate0 / 隔离 / 磁盘 / 凭据）

- 控制面身份经控制面 workspace 工具确认：`workspace_info.control_host = hcss-ecs-47d5`，控制面 `/etc/hostname` 读回 `hcss-ecs-47d5`。bash 所在执行沙箱 hostname 为 12-hex `c26e9dda1699`，不作为沙箱证明。
- `/work` 存在；全部仓库工作只在 `/work/bridge-gugu-d/bridge`；未读/写 `/work/bridge` 或其它 lane 目录。
- 临时目录：`/tmp/lane-01a26544-0814-75a0-ae2f-1ba9f08a1c77/`（日志、Go 工具链、模块缓存均在其中）。
- `df -h`：overlay 105G 可用（>2G），符合要求。
- clone 使用 staged 凭据 `/work/gitcred-stage/.git-credentials`，filtered clone（`--filter=blob:none`）；分支核查只用 `git ls-remote`；未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量逐文件 blob 比对。
- 模型：未写死模型名，使用当前默认。

## 1. 诊断（先诊断，后改代码）

### 1.1 三源写入点核查

| 源 | 生产写入点 | 说明 |
|---|---|---|
| `executor_dialin` | **没有任何生产写入点** | 全仓 `HealthExecutorDialin` 仅出现在 `internal/dash/health_source.go`（常量/优先级/标签）与 `lease_identity_health_test.go`。优先级最高但从来无人 Observe，不是本次卡住的原因。 |
| `lease_probe` | `internal/dash/executors.go:paintHealth`（基线 598/608 行）成功/失败各一条 Observe，序号 `uint64(now.UnixNano())` | 台账侧时钟每次探活都前进。 |
| `relay_view` | `internal/dash/executors.go:collectColabCards`（基线 818 行）Observe `bs.Listen` | 序号取 `bs.FailedAt` → `bs.RejectAt` → `now.Unix()`；观察时间取 `time.Unix(seq,0)`。 |
| `HealthLedger.Invalidate()` | `internal/dash/health_source.go`（基线 168 行） | 生产代码无调用方，只有 `lease_identity_health_test.go:109` 调用；它直接写 `relay_view` 的失效凭据，绕过序号门。 |

派生优先级在基线 `health_source.go:34-37`：`executor_dialin > lease_probe > relay_view`，本次**未改动**。

### 1.2 单测复现（修复前）

日志：`/tmp/lane-01a26544-0814-75a0-ae2f-1ba9f08a1c77/diag-before.log`

1. `TestDiagProfileGateDropsSameUpdatedSequence` — **PASS**：同代同 seq 的成功被 `rememberProfileVersioned` 丢弃（`executors.go` 基线 434 行 `else if seq <= p.sequence`），画像缓存里的失效凭据留着。版本门本身是正确的。
2. `TestDiagLedgerSequenceAndStrictlyLaterSuccess` — **PASS**：台账 `Observe` 的序号门（基线 105 行）与"严格晚于失效时间的成功才清凭据"（`health_source.go` 117-120 行）也按设计工作；失败与成功都推进序号。
3. `TestDiag503ThenSuccessWithUnchangedUpdatedRecovers` — **FAIL（修复前）**：真实 `collectColabCards` 路径，租约 `Updated` 在 503 落地后保持不变，下一次 200 探活被丢弃，`paintHealth` 根本不执行 → 台账 `lease_probe` 的失效凭据无人清 → `Derive` 给出 `Online:false / HealthPending:true`。故障现象与 21:13 面板一致。

### 1.3 卡住的是哪一源

**主因：`lease_probe`。** 根因不在派生优先级，也不在 `executor_dialin` 缺写入，而是探活画像序号与台账序号用了不同时钟：

- `collectColabCards`（基线 `executors.go:800`）把 `l.Updated`（秒级，只有租约文件变化才前进）当 `seq` 传给 `applyHealthVersioned`；
- `rememberProfileVersioned`（基线 `executors.go:434`）同代 `seq` 不前进就整次丢弃，连 `paintHealth` 都不进；
- `paintHealth`（基线 `executors.go:598/608`）里的台账 `Observe` 却用 `now.UnixNano()`，每次都前进。

于是"画像缓存序号"停滞、"台账序号"前进：翻转窗口里一次 503 落下失效凭据后，租约 `Updated` 不变的成功探活永远进不了台账，凭据清不掉，`Derive` 只能给出 Pending/离线。`relay_view` 也存在同类隐患：用 `FailedAt`/`RejectAt`（上一次事故的秒级时间戳）当序号和观察时间，抖动手同一秒内成功观察会被序号门丢弃、时间比较也不严格成立；台账原先还没有凭据过期上限，外部 `Invalidate()` 一旦写入就没有自然出口。

**对症修复方向：** (b)-1 探活序号改为每次自增（与台账时钟对齐）+ (b)-2 失效凭据加 90 秒过期上限（含 relay_view 的时间/序号改用当前采集时钟）。不改三源优先级，不加 watchdog。

## 2. 改了什么（最小修复）

1. `internal/dash/executors.go:796-804`：`collectColabCards` 不再用 `l.Updated` 当探活序号，传 `seq=0` 让 `rememberProfileVersioned`（406 行已有"无序号时自增"逻辑）按探活次数自增；`Generation` 仍来自租约代次。
2. `internal/dash/executors.go:813-817`：`relay_view` 的 Observe 改用本次采集的 `now.UnixNano()` 作序号、`now` 作观察时间，不再复用上次事故的 `FailedAt`/`RejectAt` 秒级时间戳。
3. `internal/dash/health_source.go:35`：新增 `healthFreshWindow = 90s`，`Derive`/`View` 共用；`Derive`（158 行）只把**窗口内**的失效凭据标记 Pending 并排除该源，超窗凭据不再无限期压住整源，但旧绿值仍受 `lastSeenAt` 新鲜度约束，不会冒充新值。
4. `internal/dash/health_source.go:123-126`：`Observe` 的成功分支允许清掉已过期的失效凭据（墙钟判定），修复 relay_view 秒级时间戳导致"成功时间不严格晚于失效时间"时凭据清不掉的问题；未过期的旧成功仍不许清凭据，原语义保留。
5. 台账可见性（选调试接口方案，成本更低）：新增 `GET /api/dash/health-ledger`（`dash.go:835` 路由，`health_source.go:247` handler，`View` 在 206 行）。返回每个后端 `executor_dialin/lease_probe/relay_view` 三源的 `ok / seen / generation / sequence / last_seen_at / invalidated_at / invalidation_code / expired`，以及当前派生的 `online / pending / unknown / source`。只读、不推进序号，走 dash 既有认证链。

未改动：三源优先级、卡片派生入口语义、`Invalidate()` 的绕序号门语义、CI/部署配置。

## 3. 判据测试

新增 `internal/dash/health_ledger_stuck_test.go`（7 个用例），全部通过：

| 判据 | 用例 | 结果 |
|---|---|---|
| (a) 画像同 seq 丢弃 / 台账严格晚于成功清凭据 | `TestDiagProfileGateDropsSameUpdatedSequence`, `TestDiagLedgerSequenceAndStrictlyLaterSuccess` | PASS |
| (d)-1 503 → 成功（Updated 不变）恢复在线 | `TestDiag503ThenSuccessWithUnchangedUpdatedRecovers` | 修复前 FAIL → 修复后 PASS |
| (d)-2 隧道翻转演练（交替 503/200 + REGISTER-REPLACED 外部失效 + 旧 FailedAt） | `TestTunnelFlipRecoversWithinFreshWindow` | PASS |
| (d)-3 三源优先级、高优先级失效回落 | `TestHealthSourcePriorityAndInvalidatedHighSource` | PASS |
| (d)-4 凭据超窗过期、旧绿不冒充、下一轮成功可清 | `TestInvalidationCredentialExpiresAfterFreshWindow` | PASS |
| (c) 接口可见性，失效凭据后反映 Pending | `TestHealthLedgerDebugEndpointShowsPending` | PASS |

完整命令与输出（均在 `/tmp/lane-01a26544-0814-75a0-ae2f-1ba9f08a1c77/`）：

- 基线（改代码前）：`go test ./internal/dash/...` → `ok`（6.587s，0 失败）；`go vet ./...` → PASS（`baseline.log`）。基线无既有失败。
- 修复后：`go test ./internal/dash/... -count=1` → `ok`（6.680s，0 失败）；`go vet ./...` → PASS（`after.log`）。无新增失败。
- 附加：`go test ./... -count=1` → 全仓所有包 `ok`（`full-tests.log`）。

环境说明：执行沙箱未预装 Go，按会话专属临时目录下载 go1.27.5（匹配 go.mod 的 `go 1.27`），未污染 `/tmp` 根目录，也未改仓库依赖。

## 4. 完成状态

- 分支：`fix/dash-health-ledger-stuck-offline-20261211`，基于 main `5eb20a78`，只推本分支，未合入 main。
- Marker：`DASH-HEALTH-LEDGER-FIX-DONE`
