# API errclass 统一分类与分流接入（fix/api-errclass-extract-20261223）

- 分支：`fix/api-errclass-extract-20261223`
- 基线：`origin/main` `12e8121`（重建时的当前 main；中断前工作树基于 `3bd59039`，重放补丁在 `12e8121` 上全部唯一匹配）
- checkpoint：`f21edb3` 已推 origin。中途两次会话迁移丢失隔离工作树，本分支由 pi session transcript 中的 write/edit 原样重放恢复，无代码丢失。
- 状态：已结算待合（只推 fix 分支，未合 main/beta）。

## 变更

新增 `internal/errclass`，作为 API 失败的唯一分类点：

- `HTTP(status, body)`：400 永远 `bad_request/permanent` 且不计熔断（即使 body 带 `api_key_disabled` 之类 auth hint）；401/402（以及 403/auth hint）`auth/permanent`，连 1 次转移；429、503 及其余 5xx `transient`，连 2 次；504 有界重试（最多 3 次尝试）后才计一次失败。
- `Transport(timeout)`、`NoData`、`Malformed`、`Forbidden`：分别落到 transient、environment、code_red、permanent。
- `Info` 输出 `Class/Kind/TransferAfter/CountBreaker/MaxAttempts/Alert`，调用方不再各自实现状态码或子串规则。
- `MatchDeadModel1214`：只匹配完整 `deepseek-v4.1-flash-1214` 家族（大小写与 `_` 归一、token 边界），`wanai-1214`、`deepseek-v4.1-flash-12140` 不会被误杀。

接入点：

- `internal/channelhealth`：`ProbeOutcome.ErrClass` + `classificationFromErrClass` + `CountsBreaker()`；400 保持 closed/不计失败；504 走有界重试；转移阈值优先取 errclass 策略。
- 转移链去掉 `openrouter/free`（`DefaultFailoverChain`、`decide.go` 注释与 `failover_v2_test.go` 期望同步）。
- `internal/laneqsink/model.go`：模型校验改用 `MatchDeadModel1214`，删除裸 `1214` 子串与重复的 deepseek flash 判断；`sink_test.go` 增加 `wanai-1214`、`wanai/deepseek-v4.1-flash` 正例。

测试（先夹具后最小模块）：

- `internal/errclass/errclass_test.go`：HTTP 状态表驱动夹具（401/402、429/503、504、400、5xx/未知），以及 1214 全名匹配防误杀夹具。
- `internal/channelhealth/errclass_integration_test.go`：400 连续多次不熔断；504 一次 probe 内有界重试、第二次 probe 才打开。
- `internal/laneqsink/sink_test.go`、`internal/channelhealth/failover_v2_test.go`：wanai 正例与去 OR/free 后的链期望。

## 验证（rc）

| 命令 | rc | 结果 |
| --- | --- | --- |
| `go build ./...` | 0 | 整树通过 |
| `go vet ./...` | 0 | 整树通过 |
| `go build -o $BRIDGE_SESSION_TMP/errclass/bridge ./cmd/bridge` | 0 | 真实二进制 |
| `go test ./internal/errclass/ ./internal/channelhealth/ ./internal/laneqsink/ -count=1` | 0 | 三个包全 ok |
| `bash test/channel_health_smoke.sh $BRIDGE_SESSION_TMP/errclass/bridge` | 0 | 见冒烟节 |
| `go test ./... -count=1` | 日志判定通过 | 110/110 包均 ok 或 no test files，0 FAIL；rc 回显在会话迁移中丢失，按完整日志判定 |

高负载复跑说明：并发整树测试时 `channelhealth_test.go` 的 40ms 超时用例曾偶发 `timeout` 分类；单独复跑 `go test ./internal/channelhealth/ -count=1` rc=0，该文件本路未修改，非本路引入。

## 冒烟（真启动 CLI 关键路径）

- 模块：`internal/channelhealth`（`bridge` 真实二进制 + v2 smoke）
- 确切命令：`bash test/channel_health_smoke.sh $BRIDGE_SESSION_TMP/errclass/bridge`
- 结果原文（脱敏）：`SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed`，`smoke_rc=0`
- 覆盖：missing state => no_data；all ok => observed PASS/quota；401/402 单次确认 vs 429/503 两次；timeout；cooldown/half-open；TEMP_MODEL 失败复位；未观测 TEMP 跳过；forbidden 1214/gpt/apimoor 配置校验；keeper JSON 新鲜度；无 secret/raw body 泄漏。

## 登记面清单（与 8073/8074 冲突面）

新增：

- `internal/errclass/errclass.go`
- `internal/errclass/errclass_test.go`
- `internal/channelhealth/errclass_integration_test.go`

修改：

- `internal/channelhealth/types.go`
- `internal/channelhealth/config.go`
- `internal/channelhealth/decide.go`
- `internal/channelhealth/probe.go`
- `internal/channelhealth/failover_v2_test.go`
- `internal/laneqsink/model.go`
- `internal/laneqsink/sink_test.go`

冲突面：

- **8073**（channel-health@`e1dda32`）：与本路共用 `internal/channelhealth/*`。建议 8073 先合，本路 rebase；预计文本冲突在 `probe.go`（CountsBreaker/failureThreshold 分支）和 `types.go`（Classification const 块）。本路不重复 8073 的 probe/router 工作，只做 errclass 抽取与接入。
- **8074**：仓库内未检索到 8074 的登记引用；若其触碰 channelhealth/laneqsink，冲突面与上相同（`model.go`、`sink_test.go`）。
- `internal/errclass` 为纯新增包，无冲突面。

## 新问题

无代码问题。（观察：共享宿主满载时上述 40ms 超时用例偶发，单独复跑通过；非本路引入。）

## 结算

分支已推、head 以 `git ls-remote` 自核。本报告只表示已结算待合，合并后才算完成。
