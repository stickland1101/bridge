# Resource profiles (Phase A) — lane record4

- Lane: `fix/resource-profiles-record4-20261221`
- Marker: `RESOURCE-PROFILES-RECORD4-DONE`
- Baseline: `53f7c50853d79db53b334b8c034315c16dfea26e` (`main` before this lane)
- Branch commits: `298aa35`（checkpoint）→ `da807bb`（实现）→ `e89409f`（报告证据）→ 本证据补录提交（最终头以结算 `ls-remote` 为准）
- Status: 实现完成，**零行为变化**（仅新增观察表/新包/新 CLI，不接准入、调度、派发、dash 消费）
- 隔离工作区：`/tmp/lane-profiles4-1933/bridge`（经 broker URL 隔离 clone，避免共享 `/work/bridge` 被其他 lane checkout 干扰）

## 交付范围与落点

1. **防撞迁移（不使用新的整数版本号，不占 v12）**
   - `bridge-schema gen --slug resource-profiles-phase-a --now 2026-12-21T11:48:00Z`
     生成 timestamp id `20261221114800_resource-profiles-phase-a`，文件
     `internal/bridgedb/migration_20261221114800_resource-profiles-phase-a.go`。
   - 兼容号由 executor 分配：空库/旧库应用后 `schema_migrations` 最高 version 为 14；
     legacy `CurrentSchemaVersion` 仍为 13，旧 v13 语义测试保留并改为允许 timestamp 高水位。
   - 新表 `resource_samples`：原始观测（进程树 RSS/CPU、`rusage_user/sys/max_rss_ms/minflt/majflt/nvcsw/nivcsw`、
     `proc_count`、`sample_source`、`censored`、`censor_reason`、`ok/err`）与索引
     `idx_resource_samples_bucket`、`idx_resource_samples_session`。
   - 新表 `resource_profiles`：物化结果（`estimate_mb`、**`estimate_ref`**、**`sample_source`**、**`censored`**、
     `censor_reason`、`sample_n/accepted_n`、`p50_mb/p90_mb/max_rss_mb`、`cpu_ms`、`rusage_max_rss_mb`、
     `peak_procs`、`materialized_at_ms`、`content_hash`）与索引 `idx_resource_profiles_agent_lane`。
   - `internal/bridgedb/schema_verify.go` 扩展为同时校验 timestamp ledger 行 checksum 与两张新表/三索引，
     半完成库 fail closed（`ErrSchemaIncomplete` / `ErrMigrationChanged`）。
   - `internal/bridgedb/resource_profiles.go`：样本/画像 CRUD、过滤、语义 `content_hash`（排除 `materialized_at_ms`）。

2. **本地进程树采样 + rusage 聚合（新包 `internal/resprofile`，复用 `procsample` 与 `sched`）**
   - `internal/procsample`：抽出通用 `Node`/`TreeStats`/`TreeAggregate`（RSS+CPU+进程数），`TreeRSS` 委托复用。
   - `rusage.go`：`Rusage`、`FromSyscallRusage`、`FromProcessState`、`AggregateRusages`
     （CPU/fault/context switch 求和，`MaxRSSMB` 取最大）。
   - `sampler.go`：解析 `/proc/<pid>/stat`（兼容 comm 含空格/括号）、扫描本地 `/proc`、
     `SnapshotLocal`、`ParseMemoryEventsOOM`/`ReadCgroupOOMKills` 识别 OOM 并写 `censored=1` +
     `censor_reason=oom_kill_detected`；`Collect` 支持按间隔/时长采样；
     `RunCommand` 实际启动命令、采样其进程树并在退出后附加 wait4/rusage 聚合样本
     （`sample_source=proc_tree+rusage`）。
   - `materialize.go`：`Materialize` 从原始样本全量重算画像（事务内替换 `resource_profiles`，原始样本保留）；
     复用 `sched.NormalizeRSSSample` / `sched.SummarizeRSS`，样本不足回落种子并写
     `estimate_ref=sched.mem1:seed:<agent>/<lane>`；达标写 `estimate_ref=sched.rsscal:p90:<agent>/<lane>`；
     OOM/失败样本不进入 accepted 统计，同时把画像标为 `censored`。

3. **查询/操作 CLI（`cmd/bridge/resource_profile.go` + `main.go` 分派）**
   - `bridge resource-profile sample [-db] [-root PID] [-interval] [-duration] [-session] [-trace] [-agent] [-lane] [-json] [-- cmd ...]`
   - `bridge resource-profile materialize [-db] [-policy] [-min-samples] [-json]`
   - `bridge resource-profile query [-db] [-agent] [-lane] [-censored any|true|false] [-limit] [-json]`
   - `bridge resource-profile samples [-db] [-session] [-agent] [-lane] [-since-ms] [-limit] [-json]`

## 验证与冒烟证据

### 单元/包测试（在隔离 clone 内）

- `go test ./internal/resprofile ./internal/procsample -count=1` → `ok ...`，`RC=0`
  （含 `TestTreeAggregateSumsRSSAndCPU`、`TestParseProcStatAndAggregateRusage`、
  `TestSnapshotLocalAndRunCommand`、`TestMaterializeSamplesRecomputableAndOOMPrecedence`）。
- `go test ./internal/bridgedb ./internal/dashcollect ./internal/infra2accept -count=1` → 全 `ok`，`RC=0`
  （含新增 `TestResourceProfilesSchemaColumnsAndRecompute` 与既有 schema 回归）。
- `go test ./cmd/bridge -count=1` → `ok github.com/stickland1101/bridge/cmd/bridge`，`RC=0`。
- OOM 删失专项：`go test ./internal/resprofile -run TestMaterializeSamplesRecomputableAndOOMPrecedence -count=1 -v` → `PASS`，`RC=0`
  （OOM 样本使 `censored=true`、`censor_reason` 含 `oom_kill_detected`、`accepted_n` 不计入该样本）。
- `go vet ./internal/resprofile ./internal/bridgedb ./internal/procsample ./cmd/bridge` → 无输出，`RC=0`。
- 整树门（隔离既有环境失败后）：`go test -skip "^TestEnvPairsForSessionTmpFallback$" ./...` → 全部包 `ok`/无测试文件，`RC=0`
  （日志 `/tmp/lane-profiles4-1933/go-test-all.log`，`go-test-all.rc=0`）。
- 既有环境失败原样复现（非本分支改动）：`go test ./cmd/acp-remote -run "^TestEnvPairsForSessionTmpFallback$" -count=1` → `RC=1`，
  输出 `回退环境 = []string{"A=1", "TMPDIR=/tmp/.pi/agent/sessions/tmp", "BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp"}, want []string{"A=1", "TMPDIR=/tmp"}`；
  `git diff --name-only 53f7c50..HEAD -- cmd/acp-remote` 为空（本分支未改该包）。

### 模块冒烟（真实启动/关键路径/真实接口调用，非纯报告）

模块：`cmd/bridge`（`resource-profile sample/materialize/query/samples`）+ `internal/resprofile` + `internal/bridgedb` 迁移重放。

确切命令与原始 rc（日志在 `/tmp/lane-profiles4-1933/smoke/rc.log`）：

```text
go build -o /tmp/lane-profiles4-1933/bridge-bin ./cmd/bridge
  build_rc=0

# 3 次真实子进程采样（/bin/sh -c 'sleep 0.06; exit 0'，10ms 间隔，proc tree + wait4/rusage）
/tmp/lane-profiles4-1933/bridge-bin resource-profile sample -db /tmp/lane-profiles4-1933/smoke/smoke.db \
  -agent pi -lane build-go -session smoke-1 -interval 10ms -json -- /bin/sh -c 'sleep 0.06; exit 0'
  sample_rc_1=0
  (同样 smoke-2 / smoke-3：sample_rc_2=0 sample_rc_3=0)

/tmp/lane-profiles4-1933/bridge-bin resource-profile materialize -db /tmp/lane-profiles4-1933/smoke/smoke.db \
  -policy /tmp/lane-profiles4-1933/smoke/sched.json -min-samples 3 -json
  materialize1_rc=0
  (重复物化：materialize2_rc=0；两次 content_hash 均为 1f8216b87ed5……，可重算一致)

/tmp/lane-profiles4-1933/bridge-bin resource-profile query -db /tmp/lane-profiles4-1933/smoke/smoke.db -json
  query_rc=0
/tmp/lane-profiles4-1933/bridge-bin resource-profile samples -db /tmp/lane-profiles4-1933/smoke/smoke.db \
  -agent pi -limit 3 -json
  samples_rc=0

go run ./cmd/bridge-schema replay --db /tmp/lane-profiles4-1933/smoke/replay.db --runs 2 --json
  replay_rc=0
  run1: {"applied":14,"binary_schema_version":13,"ok":true,"schema_version":14,"status":"ok"}
  run2: {"applied":14,"binary_schema_version":13,"ok":true,"schema_version":14,"status":"ok"}
```

真实采样/物化结果摘要：30 条原始样本；profile `pi/build-go`，
`estimate_mb=15`，`estimate_ref=sched.rsscal:p90:pi/build-go`，`sample_source=proc_tree+rusage`，
`censored=false`，`sample_n=30`，`accepted_n=22`。`query` 在只读打开路径返回同一画像；
`replay` 两次幂等 rc=0。

## 逐项验收

| 要求 | 结论 | 证据 |
|---|---|---|
| 画像期 A 零行为变化 | PASS | 仅新增两张表/新包/新 CLI；未改既有准入/调度/派发/消费路径；现有测试全绿 |
| 资源列 `estimate_ref` / `sample_source` / `censored` | PASS | 新表 DDL + `resource_profiles_test.go` 检查 `pragma_table_info` |
| 迁移号防撞 v12 | PASS | 使用 timestamp id `20261221114800_resource-profiles-phase-a`，不占 v12（v12 仍 `dynconc`） |
| 进程树采样 + rusage 聚合 | PASS | `internal/procsample` 通用聚合 + `internal/resprofile` 单测与真实 `/bin/sh` 冒烟 |
| 画像物化可重算 | PASS | 两次 materialize `content_hash` 一致；原始样本保留 |
| OOM 删失 | PASS | `TestMaterializeSamplesRecomputableAndOOMPrecedence` + cgroup memory.events 解析 |
| 查询 CLI | PASS | `query`/`samples` 真实调用 rc=0 |
| 15 分钟 checkpoint | PASS | 11:46 推 `298aa35`；12:2x 推 `da807bb`（均在 30 分钟内） |
| 整树门 | PASS（隔离既知环境失败） | `go test -skip "^TestEnvPairsForSessionTmpFallback$" ./...` rc=0；失败项在基线代码同样存在，未改 `cmd/acp-remote` |
| 仅推本支，不合 beta/main，不部署 | PASS | 未操作 beta/main/发布 |

## 全流程节（资源/缺失处理/欠账）

碰到/使用的资源：

- `/tmp/lane-profiles4-1933/bridge`：隔离 clone（从 broker 拉取本分支），所有代码、测试、冒烟在此完成；
  未写 `/work/bridge` 的生产/共享状态（曾发现共享 `/work/bridge` 被其他 lane checkout 回 baseline 并冲掉未提交
  修改，已改为独立 clone 并把修改提交推送）。
- `/tmp/lane-profiles4-1933/`：smoke DB、sched policy 夹具、测试日志、构建出的 `bridge-bin`。
- 仓库内文件：`internal/resprofile/*`、`internal/bridgedb/{migration_20261221114800_resource-profiles-phase-a.go,
  resource_profiles.go, resource_profiles_test.go, schema_verify.go, ...}`、
  `internal/procsample/{procsample.go, procsample_test.go}`、`cmd/bridge/{resource_profile.go, main.go}`、
  `reports/resource-profiles-record4-20261221.md`。
- 远端：仅 `origin` broker URL 上 `fix/resource-profiles-record4-20261221`；未触碰 `beta`/`main`。
- `lane_notify`：lane `resource-profiles-record4-20261221`。

资源不存在/异常时怎么办：

- hostname 为控制面 `hcss-ecs-47d5` 或 `/work` 缺失 → Gate0 立即 BLOCKED + `lane_notify blocked`，零写停。
  本沙箱 hostname 非控制面，`/work` 存在，远端经 insteadOf 指向 broker，`df` 充足。
- 隔离目录不存在/被清空 → 从 broker 分支重新 clone 恢复（本次会话迁移后已按此恢复，远端 `da807bb` 完整）。
- `PLAN.md`/`BRIDGE_PLAN_PATH` 缺失 → 不伪造 PLAN 文件；在报告“PLAN 欠账”节和 `lane_notify` 记录，交 keeper/PLAN 维护者入账。
- 既有全仓测试环境依赖 `TMPDIR`/`BRIDGE_SESSION_TMP` 导致 `cmd/acp-remote TestEnvPairsForSessionTmpFallback` 失败 →
  该失败与本分支无关，全树门用 `-skip` 隔离记录，并列入 PLAN 欠账/新问题，不冒充全绿。
- 冒烟失败/依赖缺失 → 保持原始 rc 与 stderr 日志，不写假 DONE。

PLAN 欠账（建议入 PLAN；仓库内未找到 PLAN 原文/路径）：

1. **全树门环境修复**：`cmd/acp-remote TestEnvPairsForSessionTmpFallback` 依赖外层 `TMPDIR`/`BRIDGE_SESSION_TMP`
   与测试期望不一致（`TMPDIR=/tmp` vs 继承 `/tmp/.pi/agent/sessions/tmp`），需在 CI/测试内显式隔离环境后复跑；
   责任：全树门/CI。
2. **画像期 B 接线**：本分支仅观察与物化，`resource_profiles` 尚未被调度/准入/`sched` 消费（`sched` 仍读既有种子/样本）；
   等画像期 B 单独任务设计灰度与回滚后再接，责任：调度/画像期 B。
3. **画像保留与清理策略**：`resource_samples` 目前只追加，无 TTL/聚合清理；后续需按容量与审计要求加轮转或归档，责任：存储/dash 运维。
4. **多 lane 共享 `/work/bridge` 工作树干扰**：本会话期间共享 checkout 被其他 lane 切换分支导致未提交改动丢失
   （已通过隔离 clone + 及时推送规避）；建议后续 lane 统一在独立 clone/worktree 工作，责任：lane 调度/工具链。
5. **OOM 删失依赖 cgroup v2 `memory.events`**：无 cgroup v2 或非 Linux 环境只能依赖命令失败/缺样本标志，无法从内核
   读取 OOM kill 计数；需在 Phase B 明确跨平台降级语义，责任：resprofile/执行端。
6. **文案/CLI 文档**：`bridge resource-profile` 尚未写入 README/运维文档（当前只有 `--help`），后续合并时统一补文档。

## 新问题

1. **共享 `/work/bridge` 被并发 lane checkout 冲掉未提交修改**（本次实际发生）：ref log 显示其他 lane 在
   `fix/bridge-baseline-red2-20261221` 与 `fix/resource-profiles-record4-20261221` 间切换并重置工作树；已改为在
   `/tmp/lane-profiles4-1933/bridge` 独立 clone 完成并推送 `da807bb`。建议后续任务严格使用各自隔离 clone。
2. **会话迁移网关错误导致隔离目录临时被清空**（本次实际发生）：已从 broker 远端重新 clone 恢复，无代码丢失；
   远端分支 `da807bb` 可自核。
3. **全仓既有环境失败**：`cmd/acp-remote TestEnvPairsForSessionTmpFallback` 受外层 `TMPDIR`/`BRIDGE_SESSION_TMP`
   影响（非本分支改动）；见 PLAN 欠账 #1。
4. **仓内缺少 PLAN 原文**：无法直接追加 PLAN 行，已在本报告和 `lane_notify` 记账，待 keeper 合并入 PLAN。
