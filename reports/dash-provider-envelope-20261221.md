# DASH-PROVIDER-ENVELOPE-DONE — provider_status 聚合信封缺池/新鲜度修复

- Lane: `fix/dash-provider-envelope-20261221`
- Marker: `DASH-PROVIDER-ENVELOPE-DONE`
- 基线: `origin/beta` @ `4dfc490`
- 隔离目录: `/work/bridge-envelope-0203`（worktree；主 checkout `/work/bridge` 未改动）
- 会话临时目录: `/tmp/lane-dash-provider-envelope-20261221/`
- 未部署：只推本分支待合 beta，未改现网配置/未重启服务。

## Gate0

- 本会话主机名 `8788ec2f0987`（12 位 hex，不是控制面主机名 `hcss-ecs-47d5`）。
- `/work` 存在，`df -h /work` 可用 107G（> 20G）。
- `/work/bridge` 是 git checkout；`origin` 为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，
  `insteadOf` rewrite 与 `credential.helper=!cred-git-helper` 已配置，remote 可达。

## 定位结论

聚合代码在 `internal/dash/data_envelope.go` 的 `buildDataSources()`：

- `provider_status` 聚合信封的期望池固定为 `colab/kaggle`
  （与 `overview.go` 的 `providerSourceChecked` 同口径）。
- 缺 `colab.json`/`kaggle.json` 时 beta 已经降级为 `no_data`，并输出
  `provider_status.<pool>` 规范条目；已有测试
  `TestProviderStatusEnvelopeMissingColabPoolNotOK`、
  `TestProviderStatusEnvelopeMissingKagglePoolNoData`、
  `TestProviderStatusEnvelopeMissingBothPoolsNoData` 覆盖。
- `常驻(resident)` 不是 provider_status 的期望池：`providerSourceChecked`
  只检查 colab/kaggle，概览测试 `TestOverviewBothProviderSourcesMissing`
  明确断言 local/device 非 leased 池不得被标缺源；常驻供给由
  `supply`（`supplyread.PoolResident`）与 `three_pool.residents` 信封覆盖。
- 本轮实际发现的缺口在同一聚合块：
  1. 池文件存在但 `updated_at` 超过 300s 新鲜窗口时，聚合仍报 `ok`；
  2. 聚合年龄取所有 provider 的最大时间戳（最新），一个过期池会被另一个新鲜池掩盖；
  3. `updated_at` 缺失（0）且文件 mtime 不可用时，代码把 `now` 写成更新时间，伪造 `age_s=0`；
  4. 无关 provider 文件（如 resident `acme.json`）会让双期望池全缺的聚合 `observed=true` 并带年龄。

## 先失败测试（修复前原文）

新增 `internal/dash/provider_status_envelope_freshness_test.go`：

```
go test ./internal/dash -run 'TestProviderStatusEnvelope(StalePoolIsNotOK|UnknownUpdatedAtHasNoFakeAge|UnrelatedProviderIsNotObserved)' -count=1 -v
--- FAIL: TestProviderStatusEnvelopeStalePoolIsNotOK
    一个期望池已过期时 provider_status 聚合不得为 ok: {Status:ok AgeS:... Detail:providers=colab,kaggle backends=2}
--- FAIL: TestProviderStatusEnvelopeUnknownUpdatedAtHasNoFakeAge
    任一期望池新鲜度未知时聚合不得伪造年龄: {Status:ok UpdatedAt:<now> AgeS:...}
--- FAIL: TestProviderStatusEnvelopeUnrelatedProviderIsNotObserved
    无关 provider 不能让聚合变成已观测: {Status:no_data Observed:true AgeS:... Detail:providers=acme backends=1 missing=colab,kaggle}
FAIL
```

## 最小修复

`internal/dash/data_envelope.go`：

- `observed` 与聚合年龄只来自期望池；无关 provider 不再参与。
- 聚合年龄取已观测期望池里最旧（最差）的 `updated_at`；任一池时间戳未知时整体年龄未知，省略 `age_s`。
- 任一期望池超过 `providerStatusStaleAfter`（300s）时，聚合与对应池条目显式 `stale`，并输出 `stale=<pool>`。
- 删除“`updated==0` 时把 `now` 当更新时间”的伪造逻辑（聚合与逐 provider/规范条目均不再伪造）。
- 缺池语义保持不变：缺 colab/kaggle 仍为 `no_data` + `missing=<pool>`；齐池且新鲜时仍为 `ok`，逐池数字不变。

## 修复后真跑

```
go test ./internal/dash -run 'TestProviderStatusEnvelope' -count=1
ok  github.com/stickland1101/bridge/internal/dash

go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/supplyread ./internal/keepersnap -count=1 -timeout 600s
ok  internal/dash          16.872s
ok  internal/dashcollect    1.954s
ok  internal/bridgedb       5.016s
ok  internal/supplyread     0.093s
ok  internal/keepersnap     0.309s

go test ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/cmd/bridge  50.729s

go vet ./internal/dash/...
（无输出，rc=0）
```

PASS_TO_PASS：`TestProviderStatusEnvelopeAllPoolsPresentOK` 仍为 `ok/observed/age`；
缺池测试的 `missing=` 明细与已观测池条目保持原样。

## 冒烟

模块：真构建 `bridge`、真启动 `bridge dash`、真调 `GET /api/state?full=1`。
脚本：`/tmp/lane-dash-provider-envelope-20261221/smoke.sh`（临时 HOME，全部状态文件在
`/tmp/lane-dash-provider-envelope-20261221/smoke/`，不碰生产路径）。

```
go build -o /tmp/lane-dash-provider-envelope-20261221/smoke/bridge ./cmd/bridge   # rc=0
HOME=<tmp> bridge dash -listen 127.0.0.1:<free> -interval 1 \
  -config <tmp>/backends.json -events-file '' -provider-status-dir <tmp>/ps-... \
  -state '' -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -executor-telemetry-db '' -relay-control '' -relay-status '' \
  -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file '' \
  -logs-file <tmp>/logsources.json -sched '' -leases '' -colab-lease '' -kaggle-lease '' \
  -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -lease-params '' \
  -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false
```

结果原文（脱敏，节选 `data_sources` provider_status 项）：

```
== smoke 1: one expected pool stale ==
GET /api/state name=stale curl_rc=0 http_status=200
[{"source":"provider_status","status":"stale","observed":true,"age_s":3601,"detail":"providers=colab,kaggle backends=2 stale=kaggle"},
 {"source":"provider_status.colab","status":"ok","observed":true,"age_s":61,...},
 {"source":"provider_status.kaggle","status":"stale","observed":true,"age_s":3601,"detail":"... stale age_s=3601（新鲜窗口 300s）"}]

== smoke 2: kaggle file missing ==
GET /api/state name=missing curl_rc=0 http_status=200
[{"source":"provider_status","status":"no_data","observed":true,"age_s":63,"detail":"providers=colab backends=1 missing=kaggle"},
 {"source":"provider_status.colab","status":"ok","observed":true,"age_s":63,...},
 {"source":"provider_status.kaggle","status":"no_data","observed":false,"age_s":null,"detail":"provider-status/kaggle.json 不存在（缺失=No Data，不按 0；...）"}]

== smoke 3: unrelated provider only ==
GET /api/state name=unrelated curl_rc=0 http_status=200
[{"source":"provider_status","status":"no_data","observed":false,"age_s":null,"detail":"providers=acme backends=1（无期望池） missing=colab,kaggle"},
 {"source":"provider_status.acme","status":"ok","observed":true,"age_s":14,...},
 {"source":"provider_status.colab","status":"no_data","observed":false,"age_s":null,...},
 {"source":"provider_status.kaggle","status":"no_data","observed":false,"age_s":null,...}]

SMOKE_PASS
```

## 新问题

- 无新增阻塞。
- 口径说明：provider_status 聚合仍只检查 colab/kaggle；常驻池的缺失由 supply
  （resident 水位）与 three_pool.residents 信封表达。若未来要求 provider_status
  也把 resident 作为期望池，需要先统一 `providerSourceChecked`/概览 local 池口径，
  否则会把本地常驻执行端误标为 provider-status 缺源；本支未做该行为变更。
