# check 结果入 DB（最小版）— fix/check-tracking-db-20261221

CHECK-TRACKING-DB-DONE

- 分支：`fix/check-tracking-db-20261221`
- 基线：beta `080e4719e7c6ba822ff49d3392ce705bdbf3a30d`（开工实测；lane 期间 beta 已移动到 `ed80073e102e325f1c8a5205282f73efa3220c34`，会动）
- 隔离目录：`/work/bridge-checkdb-1325`（从 broker 单支 clone，不共享 checkout）
- 会话 TMPDIR：`/tmp/lane-checkdb-1325/`
- 只推自己的分支；未直推 main/beta。

## Gate0

| 项 | 实测 | 判定 |
|---|---|---|
| hostname | `89810aa63dc1`（12 位 hex 不单独证明沙箱，仅记录） | 非控制面 `hcss-ecs-47d5`，PASS |
| /work | 存在，`drwxr-xr-x` | PASS |
| 目标仓 | `/work/bridge` 及隔离 clone 均为 git 仓 | PASS |
| remote | `origin https://code.stickland.top/v1/cred/.../stickland1101/bridge.git`（broker） | PASS |
| df | `/work` 96G 可用（开工 106G） | PASS |
| 凭据 | 走 broker，未入日志/报告/提交 | PASS |

## 做了什么

复用现有统一 DB 机制，没有第二套执行器：

- 复用：`internal/bridgedb` 的 `migrations`/checksum 账本/`Open`/`WithTx`/`fslock` 写者锁、`cmd/bridge db` 子命令分发、`writeJSON`、既有 `ErrInvalid/ErrConflict/ErrNotFound`、modernc SQLite。
- 新建：
  - `internal/bridgedb/schema.go`：`schemaV14` + `checkTrackingSchemaVersion = 14`（只追加，不改 v1-v13 SQL）。
  - `internal/bridgedb/check_tracking.go`：三表读写、幂等/冲突、dead-man、flaky 候选、统计。
  - `internal/bridgedb/check_ingest.go`：Go `test -json`、JUnit XML、统一 JSON 三种解析。
  - `cmd/bridge/db_check.go`：`check-ingest/check-last/check-reds/check-deadman/check-expected-set/check-expected-list/check-flaky/check-stats`。
  - `internal/bridgedb/testdata/checktrack/*`：可复用样例（脚本和 Go 夹具同一份）。
  - `scripts/acceptance/check-tracking-db-20261221.sh`：端到端验收。
  - `internal/bridgedb/check_tracking_test.go`：DB 夹具矩阵。

## schema 版本与撞号

- beta 现行实测：v13（`lane_events`，头 `080e471` 上 `CurrentSchemaVersion=13`）。
- 本路取下一个空号 **v14**（`check_tracking`），迁移名/checksum 入现有 `schema_migrations`。
- **合并序冲突风险**：在飞的 7465 schema 改制 / 7455 也可能占用 v14。两边都改 `migrations` 列表时，后合入的一方必须改号（不改已应用的 SQL），合并批需按序核验。本路不动存量迁移。
- 因现行测试硬编码 `CurrentSchemaVersion=13`，同步更新了 `schema_v13_test.go` 的期望值和 `schema_v9_test.go` 的回滚顺序夹具（先 drop v14 三表再 drop v13）；这是测试期望调整，不是存量迁移改写。

## 三表（最小版）

- `check_runs`：run_id、started/finished、repo、head_sha、suite、trigger_source（lane|merge|deploy|nightly|weekly）、lane_id、duration、conclusion（PASS|FAIL|UNKNOWN）、input_format、source_ref（原文指针）、ingested_at。
- `check_cases`：run 外键（CASCADE）、case_name、module、attempt、conclusion（PASS|FAIL|UNKNOWN|SKIP）、duration、failure_fingerprint（sha256 64hex）、source_ref；`UNIQUE(run_id,module,case_name,attempt)`，重试是独立行不覆盖。
- `expected_runs`：name、expected_interval_ms、grace_ms、last_run_id、last_seen_at_ms、enabled、updated_at。无行 = `never_seen` = 超期，绝不等于绿；晚到的旧 run 不会把 last_seen 回退。

不存失败原文：只存指纹和指针。查询口径：

- `check-last`：模块最近一次真实 run 的时间+结论；无行输出 `NO DATA`，UNKNOWN 原样返回。
- `check-reds`：最近 N 次 run 中红的次数。
- `check-deadman`：超期清单；有超期 rc=1。
- `check-flaky`：同 repo/head/suite 结论不一 = flaky 候选（仅候选视图，不自动重试/关闭）。
- `check-stats`：runs/cases/expected/conclusion 分布。

## 统一 JSON 规格

先查 `fix/check-sh-entry-20261221`：origin 无此分支（`git ls-remote` 无匹配），故按本任务给出的最小规格定版并在此注明。`run` 接受字符串 id 或对象：

```json
{
  "run": {"id":"r1","repo":"bridge","head":"sha","suite":"check","trigger":"lane",
           "lane_id":"lane-x","started_at_ms":1700000000000,"duration_ms":1234,
           "source_ref":"file:/path/to/transcript"},
  "cases": [{"name":"TestA","module":"internal/x","attempt":1,
             "conclusion":"PASS","duration_ms":10,
             "failure_fingerprint":"<64hex>","source_ref":"file:/path#L1"}],
  "conclusion": "PASS"
}
```

`run` 可省略，由 CLI `-repo/-head/-suite/-trigger/-lane/-run-id/-started-at-ms` 补齐。case 的 `failure` 文本只用于本地计算指纹，不入库。`conclusion` 三态；若输入自称 PASS 但 case 有 FAIL/UNKNOWN，按“不能更绿”原则拒绝（坏输入整体回滚）。

## 先失败夹具（原文脱敏）

实现前在同一验收脚本上真跑，第一步即失败：

```
$ bridge db check-stats -db <tmp>/bridge.db -json
未知 db 子命令 "check-stats"
...usage...
rc=2
ACCEPT FAIL: rc=2 want=0
```

同脚本在实现后转绿（见下）。

## 夹具矩阵（Go，真跑）

命令：`go test ./internal/bridgedb/ -run 'TestCheckTracking' -v`

| 夹具 | 覆盖 | 结果 |
|---|---|---|
| `TestCheckTrackingSchemaFreshAndEmpty/{missing,empty}` | 库不存在建库建表 / 空库 / 二次打开幂等 / v14 checksum | PASS |
| `TestCheckTrackingSchemaV13Upgrade` | 旧库 v13 加三表，lane_events 旧行保留 | PASS |
| `TestCheckTrackingIngestIdempotentAndConflict` | 同 run 二次 ingest 不双计；同 id 异内容 ErrConflict 且不改行 | PASS |
| `TestCheckTrackingBadInputNoPartialWrite` | 坏 JSON / 坏 trigger / 坏 case 结论 / 坏指纹 / 自称作假绿，均拒绝且零写入 | PASS |
| `TestCheckTrackingQueriesUnknownAndFlaky` | last/reds/UNKNOWN/无行/flaky 候选 | PASS |
| `TestCheckTrackingDeadmanNeverGreen` | 无行超期、fresh、stale、晚到旧 run 不回退、disabled 不评估 | PASS |
| `TestCheckTrackingConcurrentIngest` | 并发 8 个不同 run 全落；同一 run 并发只计 1 次 | PASS |
| `TestCheckTrackingFailureTextIsHashedOnly` | 只存 64hex 指纹，无原文列 | PASS |

## 冒烟（模块 + 确切命令 + rc/结果）

模块：`internal/bridgedb` + `cmd/bridge` + 真 CLI。

1. `go build -o <tmp>/bridge ./cmd/bridge` → rc=0。
2. `scripts/acceptance/check-tracking-db-20261221.sh`（临时库，`TMPDIR=/tmp/lane-checkdb-1325`）→ **rc=0，ACCEPT PASS: 56 assertions, 0 failures**。其中真跑：
   - Go `test -json` ingest → rc=0；重复 ingest → `"ingested": false` 且 runs 仍 1。
   - JUnit XML ingest（重复 testcase 名 → attempt 1/2，error/failure/skipped）→ rc=0。
   - 统一 JSON 三态：FAIL run、UNKNOWN run → rc=0；`check-last` 对 UNKNOWN 模块返回 `"conclusion":"UNKNOWN"`，不返回 PASS。
   - 坏 JSON：`{"command":"check-ingest","error":"bridgedb: invalid input: unified check json: unexpected end of JSON input","ok":false}`，rc=2；前后 runs/cases 不变。
   - dead-man：`nightly-x` 在记录时刻 `reason=fresh` rc=0；`-now-ms 1700007200000` 时 `nightly-x reason=stale` + `never-seen reason=never_seen`，`overdue=2` rc=1。
   - flaky：同 `flakyhead/flaky-suite` 出现 `["FAIL","PASS"]` 两个 run。
   - 并发：两个 CLI ingest 同时写（`-lock-timeout 20s`）都 rc=0，runs +2。
3. `go test ./internal/bridgedb/ ./cmd/bridge/` → 两包均 `ok`（PASS_TO_PASS）。

PASS_TO_PASS 基线：改动前同样两包已全绿；本路未引入既存红外的新红。改后全绿。

## 保留口径（retention）

本路不写保留/清理逻辑：配置口径为 **0 = 不限**，check 行当前不自动过期。PASS 行将来可聚合/过期，具体数值上限必须由保留来源（在飞 7470）登记，本路不估算硬帽、不碰 7470。失败原文本就不入库，过期压力仅为元数据行。

## dash

本路不做 dash 格子（dash 一格欠账，后续补）；无 dash 代码改动。

## 新问题

1. **合并序（非阻塞）**：v14 可能与 7465/7455 的 schema 改制撞号；后合入者改号，已应用迁移不可改 SQL/checksum。
2. **查询口径**：`-module` 为精确匹配（Go 包路径/JUnit classname/统一 JSON module）；模糊或后缀匹配未做。
3. **时间戳缺失**：Go/JUnit 输入没有时间戳时必须给 `-started-at-ms`，否则明确报错而不是猜当前时间（保证幂等）。
4. **flaky 视图粒度**：当前按 run 级 repo/head/suite；case 级 flaky 聚合未做。

无阻塞性问题；未 `blocked`。

## 收尾

- 分支已推：`fix/check-tracking-db-20261221`，`ls-remote` 自核头 `70f76f1a6e5c0ad1aaaee014eb13a98e6343a915`（报告提交前；报告/标记提交后会更新并再核）。
- 只使用临时库（`/tmp/lane-checkdb-1325/...`），**未写生产 bridge.db**。
- 等 merge 批核验后合入，不直推 main/beta。
