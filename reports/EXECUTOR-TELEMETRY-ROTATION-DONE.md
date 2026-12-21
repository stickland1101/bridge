# EXECUTOR-TELEMETRY-ROTATION-DONE

- lane: `fix/executor-telemetry-rotation-20261220`
- repo: bridge
- marker: `EXECUTOR-TELEMETRY-ROTATION-DONE`
- date: 2026-12-20
- integration target: `beta`（`main`/`beta` 永不删；已合并 lane beta 一次）
- 隔离目录（唯一后缀）: `/work/bridge-telemetry-rot-1303`

## 1. 结论摘要

| 项目 | 结果 |
| --- | --- |
| 轮转机制 | 源码级 size/age 轮转，新增 `internal/telemetry/rotation.go` |
| 消费者兼容 | `Record` wire shape 与 `telemetry.Snapshot` JSON tags 一致（`bridgedb.UpsertExecutorTelemetry` / `dash.telemetryViewOf` 兼容） |
| Fail-first 验收 | 构造超限 fixture（10 字节阈值）触发轮转，`ReadAllRecords` 真读全部记录（rotated 旧先 + base 后） |
| 单机制 checkpoint | 已推 `fix/executor-telemetry-rotation-20261220` 至 remote；无推 main/beta 直推 |
| lane beta 合并 | 已合并至 `beta`，remote head `82c98f03` |
| 相关测试 | `go test ./internal/telemetry/` 所有 15 个测试 pass（含 13 个 `TestJSONL*` + 原有 `telemetry_test.go`） |
| 构建 | `go build ./...` rc=0 |

结论：`executor-telemetry.jsonl`（原 617MB 无轮转，PLAN 入账）现已具备源码级 size/age 转；消费者兼容已通过测试校验；checkpoint 已推 branch 并合并 lane beta。

## 2. Gate0

| 检查 | 结果 |
| --- | --- |
| workdir git 仓 | PASS：`/work/bridge` 为 git 工作树 |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，经 `/tmp/.gitconfig` insteadOf 从 github 重写） |
| url.*.insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:` |
| 磁盘 | overlay 108G，Avail 102G >= 20G |
| 隔离目录唯一后缀 | PASS：`/work/bridge-telemetry-rot-1303` |
| 会话专属 tmp 子目录 | `/tmp` 专属，禁共享 checkout |

结论：Gate0 PASS。

## 3. 冒烟（smoke）

| 模块 | 确切命令 | 结果原文脱敏 rc |
| --- | --- | --- |
| `internal/telemetry`（JSONLRotator） | `go test ./internal/telemetry/ -run TestJSONL -v -count=1` | PASS，13/13 |
| `internal/telemetry`（全量） | `go test ./internal/telemetry/ -count=1` | PASS，ok rc=0 |
| 全仓构建 | `go build ./...` | rc=0，无输出 |

冒烟验证结论：旋转器在 size 阈值（10 字节）与 age 阈值下均可正确轮转；`ReadAllRecords` 按 rotated 旧先+base 后顺序读回全部记录；wire shape 与 `telemetry.Snapshot` 兼容（可消费于 `bridgedb.UpsertExecutorTelemetry` / `dash.telemetryViewOf`）；nil pointer 字段保持 JSON null，不伪造 zero 值。

## 4. 新问题

无
