# 迁移冷却等待吃光预算 / attempts=0（MIGRATION-COOLDOWN-0019）— 20261216

Lane: `lane-migpi-1010` · Branch: `fix/migration-cooldown-attempts0-20261216`
Marker: `MIGRATION-COOLDOWN-ATTEMPTS0-1010-DONE`
Baseline: `beta` @ `a6786a2`（含 `edcaa13`/`d84b966` 的 MIGRATION-COOLDOWN-0018；`migrate.go`/`main.go` 自 `503225c` 起无变化）
工作区: `/work/bridge-migpi-1010`（隔离克隆，仅推本分支；合入目标 `beta`，不碰 `main`）
注：本会话中途经历一次租约迁移（旧沙箱 `/work/bridge-migpi-1010` 随旧租约消失），本报告与代码均在新租约重建并重新跑测。

## 用户报障

2026-12-16 10:07，`trace=efe75720`：迁移预算 10m/3 leases 耗尽，
`attempts=0 retries=0 cooldown_waits=1 cooldown=9m50.151s wall=9m58s`，
唯一候选 `colab-h` 到期时还剩 2s 冷却。一次冷却等待吃光整段预算，零次迁移尝试。
（-0018 已部署于 sha-`ad49480`；该 trace 本身 ~07:53，属部署前。）

## Task 1 — 已部署 beta 代码验证 + 残余缺口修复

### 1.1 已部署 0018 代码对 `efe75720` 原值的结论

`cmd/acp-remote/migrate.go`（`edcaa13` 起在 beta 中）：

- 最短冷却从 targets/拒绝文案/刷新后的健康账本统一取；等待按
  `maxMigrationCooldownWait=30s` 分段，每段重算剩余预算与余量。
- 对现场原值（冷却 `9m50.151s` + 余量 `5s` = `9m55.151s` < `10m`）：
  0018 会分 ~20 段睡到冷却解冻，解冻时剩 ~9.8s 余量并选中 `colab-h`，
  选中即由调用方记账 ⇒ `attempts>=1`。**该精确原值在已部署代码上已被修复**
  （回归钉子：`TestMigCoolAttempts0TraceWaitsOutCooldownThenSelects`）。

### 1.2 残余缺口（已在本分支修复：MIGRATION-COOLDOWN-0019）

当 `最短冷却 + cooldownReserve > 剩余预算`（如 10m 预算下冷却 ≥ 9m55s，
或冷却越过 deadline）时，0018 会把 wait 钳到 `left - reserve` 并**睡穿整段预算**，
随后在循环头判 `now >= deadline` 返回耗尽，仍然 `attempts=0` —— 与报障同形。
基线复现（仅临时禁用新增守卫，虚拟时钟）：
`attempts=0(round=0/3) retries=0 cooldown_waits=24 cooldown=9m59s wall=1s/10m0s`。

修复（`cmd/acp-remote/migrate.go`）：

- `cooldownReserve` 判定前置：`coolWait + reserve > left` 时不再睡，立即返回
  `false`，`lastWhy` 追加明细
  `冷却等不起: 最短解冻后只剩 <grace>，需 ≥ <reserve> 才算一次有效尝试`，
  且不记冷却等待账（`cooldownWaits==0`）。
- 守卫只在「冷却阻塞选路」时生效（`coolBlocking`：targets 里有未试过的冷却候选，
  或预检过滤后 targets 为空）；「候选都已试过、只是 recheck 等新租约」不因无关
  后端长冷却提前终止（护栏测试 `TestMigCoolAllTriedNotFastFailedByUnrelatedCooldown`）。
- 选路循环时间源/等待改为 `r.migrationNow()` / `r.migrationSleep(d)`，
  `acpRunner` 增加测试注入字段 `nowFn`/`sleepFn`（`cmd/acp-remote/main.go`），
  默认仍为 `time.Now`/`sleepWithin(r.ctx, d)`，生产语义不变。
  否则分钟级冷却预算场景无法确定性单测（真睡 10 分钟）。

### 1.3 新增回归 `cmd/acp-remote/migrate_migcool0019_test.go`（虚拟时钟）

1. `TestMigCoolAttempts0TraceWaitsOutCooldownThenSelects` — 现场原值
   （10m 预算 / `colab-h` `9m50.151s`）：分段等、解冻时选中、留 ≥5s 余量、
   日志含 `MIGRATE-COOLDOWN-WAIT`/`colab-h`、选路阶段不自行记名额。
2. `TestMigCoolSingleWaitNeverExceedsChunkCap` — 单次等待 ≤30s，长冷却分段 ≥2 次。
3. `TestMigCoolFutileWaitFailsFastWithoutEatingBudget` — 冷却 9m59.5s vs 10m 预算：
   立即终止（等待 ≤30s，`cooldownWaits==0`），原因含 `colab-h`/`cooldown`/`left`/`冷却等不起`。
   基线禁用守卫时该测试 FAIL（见 §1.2 复现）。
4. `TestMigCoolWaitJustFitsReserveStillWaits` — 冷却 9m55s 贴边仍等并选中。
5. `TestMigCoolAllTriedNotFastFailedByUnrelatedCooldown` — 上面 §1.2 的护栏。

## Task 2 — pi 版本 pin 定位（1.8.0 → 1.10.0）

### 2.1 事实

- 租约实际 `pi`：`/usr/local/bin/pi` = **1.8.0**；npm `@earendil-works/pi-coding-agent`
  `latest` = **1.10.0**（`legacy-node20` = 0.74.2）。
- **bridge 仓内没有 pi CLI 的版本 pin/安装**：
  - `deploy/docker/compose.executor.yml:39`：`/opt/bridge/docker/hostbin/pi:/usr/local/bin/pi:ro`
    （`pi` 由宿主/镜像挂载，bridge 不安装）；
  - `deploy/docker/Dockerfile` 只装 `pi-acp@0.0.35`（`:151`,`:169`），无 `pi-coding-agent` 安装；
  - `internal/executor/policy.go:70` 的 `pi_version` 只是 bootstrap 清单字段；
  - `internal/dash/executor_install.go:47-100` `executorBuiltinDoc` 是 colab-lab
    `executor.yaml` 的只读镜像（`:54,:62,:70,:83,:94` `"default_model": "pi/1.8.0"`），
    不是安装 pin，本次未改（与 colab-lab 实际 yaml 保持镜像一致）。
- **真实 pin 在 colab-lab**（本租约实测证据）：
  - `/work/.executor/state.json`：`units` 有 `{"kind":"agent","name":"pi","installer":"npm","version":"1.8.0"}`；
  - `/work/.executor/evidence.json`：`config_path=/app/executor.yaml`、`source=image`、
    `manifests` 中 `agents/pi.json` **`via: embedded`**（嵌在执行端镜像里，无磁盘路径）；
  - `/work/.executor/executor.snapshot.json`：`profiles.*.default_model = "pi/1.8.0"`。
  - colab-lab 仓库克隆仍 **403**（已知，lane 5444 修复中），**无法给出 colab-lab 源码精确 file+line**；
    据上述证据，pin 在 colab-lab 的嵌入式 `agents/pi.json` manifest（installer=npm, version=1.8.0）
    及 `executor.yaml` 的 `default_model: pi/1.8.0` 引用。
- **1.10.0 兼容核查**：包 `engines.node = ">=22.19.0"`。租约宿主 node `v22.23.5`；
  executor 镜像 `alpine:3.22` 的 `nodejs` 现为 `22.24.0-r0`（`apk add nodejs`，Dockerfile:300）→ 均满足。
  CHANGELOG 1.9/1.10 相关项（`aborted` 加入 `agent_settled`、session cwd/session-dir 修复、
  MCP `direct` 参数名修复）未发现破坏 bridge `pi-acp` 补丁的项；升版后需部署复验。
- 本次**未在 bridge 改任何版本号**：bridge 无 pin 可改，镜像 doc 不应领先于 colab-lab 实际 pin。

## 验证

| 命令 | 结果 |
|---|---|
| `go test ./cmd/acp-remote/ -run TestMigCool -count=1` | ok（3.27s，含 0018 旧测 + 0019 新测） |
| 基线反证：临时禁用 0019 守卫后 `-run TestMigCoolFutileWaitFailsFastWithoutEatingBudget` | FAIL（`cooldown_waits=24 cooldown=9m59s attempts=0`）；恢复后 PASS |
| `gofmt -l cmd/acp-remote/` / `go vet ./cmd/acp-remote/` | 空 / 通过 |
| `go test ./cmd/acp-remote/ -count=1` | 首跑/带 `-json` 跑命中既有 flake `TestDeferredQueueWhenPreflightTargetsAllDraining`（隔离单跑 3/3、`-count=3` 与 `-count=5` 均通过；整包负载下偶发）；整包隔离复跑 ok（80.9s） |
| `go test ./... -count=1 -json`（全仓） | 唯一失败 `internal/server`：`TestSnapshotSessionTreeIncludesSelfGroupedDescendant`、`TestOrphanScanMaxKillsTruncates`（既有 flake 族；`-run` 3 连跑 ok 2.5s）；与本次改动无调用关系 |
| `git ls-remote` 本分支 | 见收尾（推送后核验） |

## New problems（新问题，需控制面/其他 lane 跟进）

1. **colab-lab pi pin 需升到 1.10.0（blocked）**：colab-lab 仓库 403，无法读取/修改源码，
   无法给出精确 file+line。证据指向：嵌入式 `agents/pi.json` manifest（`installer:npm`,
   `version:1.8.0`，无磁盘路径）与 `executor.yaml` 的 `default_model: "pi/1.8.0"`。
   建议 lane 5444 修复凭据后：colab-lab `agents/pi.json` 升 `1.10.0`，同步 `default_model`
   （模型 id 也含版本），重建 executor 镜像后以 `/work/.executor/state.json` `units[pi].version==1.10.0` 复验。
2. **bridge 镜像文档会滞后**：`internal/dash/executor_install.go` `executorBuiltinDoc`
   `default_model: pi/1.8.0` 是 colab-lab `executor.yaml` 的镜像；colab-lab 升版后需同步，
   否则 dash 安装页/默认模型与实际不一致。
3. **`pi-acp` pin 0.0.35 vs npm latest 0.0.36**（仅记录，未改）：与 pi 1.10.0 的
   会话/事件对接（`agent_settled.aborted` 等）应在升 pi 时一并评估。
4. **本迁移租约上 `lane_notify` 不可用**：无 `/usr/local/bin/codeg-mcp`、
   无 `/tmp/.bridge-mcp.{url,secret}`（MCP 隧道未建），恢复后的会话工具集也无 MCP 工具，
   因此本次 milestone/blocked 通知**未能投递**。按 `docs/lane-notify-inbox.md` 契约，
   本应在控制面收件箱 `~/.local/state/bridge/lane-inbox/<lane>/` 落：
   - `kind=milestone`, marker `MIGRATION-COOLDOWN-ATTEMPTS0-1010-MILESTONE`,
     summary: 0018 对 efe75720 原值已修复；残余「冷却+余量>剩余预算仍睡穿预算」由 0019 修复并有回归。
   - `kind=blocked`, marker `PI-PIN-COLAB-403`, summary: bridge 无 pi pin；真实 pin 在 colab-lab
     （403 不可读），需 5444 修复后升 1.10.0 并同步 bridge executorBuiltinDoc 镜像；
     1.10.0 engines node>=22.19.0 与 Alpine 3.22 nodejs 22.24.0 兼容。
5. **既有测试 flake（非本分支引入）**：`cmd/acp-remote/TestDeferredQueueWhenPreflightTargetsAllDraining`
   整包负载下偶发；`internal/server/TestSnapshotSessionTreeIncludesSelfGroupedDescendant`、
   `TestOrphanScanMaxKillsTruncates` 在全仓并发跑时偶发，单跑通过。已在多份既有 report 记录同族 flake。

## 结论

- Task 1：已部署 beta 代码对 `efe75720` 精确数值已修复；残余边界缺口（冷却等不起仍睡穿预算 → attempts=0）
  已在本分支修复并加确定性回归，单测与基线反证均完成。
- Task 2：bridge 无 pi 版本 pin 可改；真实 pin 在 colab-lab（403 不可读，已记录证据与准确位置形态），
  兼容性核查通过。
- 本分支仅含 `cmd/acp-remote/{migrate.go,main.go,migrate_migcool0019_test.go}` 与本报告，目标 `beta`。

`MIGRATION-COOLDOWN-ATTEMPTS0-1010-DONE`
