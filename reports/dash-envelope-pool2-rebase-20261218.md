# dash provider_status 聚合信封缺池 no_data 修复 rebase（DASH-ENVELOPE-POOL2-REBASE）

- 分支：`fix/dash-envelope-pool2-rebase-20261218`
- 基线：起支时最新 `origin/beta` = `c8dbb27ac79ab865e81bd7caa0a3ce143ed951fd`；结算前 `origin/beta` 前进至 `5960c7b`（仅 AF 报告提交），已合入本支（merge `7fdb5ae974f315a048ba8d4a7b81e8a21fc7704e`，无代码变化）
- 语义来源：`fix/dash-envelope-missing-pool2-20261218@791400b194014ea3003ee20607441244912bd20b`
- 验收测试提交：`c35d2939e5939a16fe6346330555589e4ce2527e`
- 隔离目录：`/work/bridge-pool2-2233`；会话 tmp：`/tmp/lane-pool2-2233`

## 基线核对与语义移植

1. Gate0：`/work/bridge` 为 git 仓；`url.*.insteadOf` 指向 `code.stickland.top`，`credential.helper=!cred-git-helper` 存在；`/work` 剩余 102G；按配方隔离 clone 到 `/work/bridge-pool2-2233`，仅操作本 fix 分支。
2. 最新 beta 已把 791400b 作为祖先合入：`git show --stat 45f2251` 为
   `merge: fix/dash-envelope-missing-pool2-20261218 into beta (9 conflicts resolved semantically, keep beta+canonical pool logic)`。
   当前 `internal/dash/data_envelope.go` 的 `buildDataSources` 已保留缺池降级语义：
   期望池固定 `colab/kaggle`；任一池未被观测到则聚合信封强制 `no_data`、detail 附 `missing=...`，
   并为缺失池输出 `provider_status.<pool>` 的 expected/unobserved/no_data 规范条目；
   同时保留 beta 既有“backend 归属命中时输出规范池条目”的 canonical 逻辑。
   因此本次按“语义移植”原则**不整支 cherry-pick 791400b、不回退 beta canonical 逻辑**；
   基线代码已满足 791400b 缺池 no_data 语义，未重复改写既有修复逻辑。
3. 现有 beta 测试覆盖缺 colab 场景；本次补充 791400b 语义中尚未覆盖的两个验收维度（自带夹具，可在修复前历史提交独立复现失败）：
   - 缺 `kaggle.json`（仅 `colab.json`）：聚合不得 ok，须 `no_data` + `missing=kaggle`，`provider_status.kaggle` 显式 expected/no_data，`provider_status.colab` 保持 ok/观测。
   - `colab` 与 `kaggle` 同时缺失：聚合与两条规范条目均显式 expected/no_data，且不伪造年龄/时间戳。

## 先失败后绿证据

新增测试：`internal/dash/provider_status_missing_pool_rebase_test.go`
（`TestProviderStatusEnvelopeMissingKagglePoolNoData`、`TestProviderStatusEnvelopeMissingBothPoolsNoData`）。

1. 修复前历史基线 `791400b^`（`b4ce142`，隔离 worktree，仅拷入同款验收测试）真跑失败：
   ```bash
   go test ./internal/dash -run 'TestProviderStatusEnvelopeMissingKagglePoolNoData|TestProviderStatusEnvelopeMissingBothPoolsNoData' -count=1 -v -timeout 120s
   ```
   结果原文（节选）：
   - `缺 kaggle 池时 provider_status 聚合不得为 ok: {Source:provider_status ... Status:ok ... Detail:providers=colab backends=1}` → `--- FAIL: TestProviderStatusEnvelopeMissingKagglePoolNoData`
   - `聚合明细应指出缺 colab,kaggle: "未发现 provider-status/*.json..."` → `--- FAIL: TestProviderStatusEnvelopeMissingBothPoolsNoData`
   - `FAIL github.com/stickland1101/bridge/internal/dash 0.093s`（rc=1）

2. 本分支（含最新 beta 语义修复 + 验收测试）真跑通过：
   ```bash
   go test ./internal/dash -run 'TestProviderStatusEnvelopeMissingKagglePoolNoData|TestProviderStatusEnvelopeMissingBothPoolsNoData' -count=1 -v -timeout 120s
   ```
   结果：两条均 `--- PASS`，`PASS` / `ok github.com/stickland1101/bridge/internal/dash 0.031s`（rc=0）。

## 相关测试（真跑）

| 命令 | 结果 |
|---|---|
| `go test ./internal/dash -run 'TestProviderStatusEnvelope|TestRefreshDataSource|TestDataSourceEnvelope|TestOverviewProviderMissing' -count=1 -v -timeout 240s` | 全部 PASS，`ok github.com/stickland1101/bridge/internal/dash 0.177s`（rc=0；含缺 colab、缺 kaggle、两池都缺、齐池、canonical 归属命中用例） |
| `go test ./internal/dash -count=1 -timeout 360s` | `ok github.com/stickland1101/bridge/internal/dash 14.153s`（rc=0，整包绿） |

## 冒烟（模块：dash 真启动 + 真接口）

模块：`internal/dash`（打包 `cmd/bridge` 真二进制启动 `bridge dash`，请求真实 `/api/state?full=1`）。
夹具：`provider-status/` 仅放 `kaggle.json`（`updated_at=now-60`），缺 `colab.json`；隔离 `HOME` 与空状态路径。

确切命令（节选为实际执行形式，`S=/tmp/lane-pool2-2233/smoke-missing-colab`，`PORT=18931`）：
```bash
go build -o /tmp/lane-pool2-2233/bridge ./cmd/bridge
HOME=$S/home /tmp/lane-pool2-2233/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 \
 -config $S/backends.json -provider-status-dir $S/provider-status \
 -colab-lease "" -kaggle-lease "" -modelscope-lease "" -modelscope-cn-lease "" -modelscope-ai-lease "" \
 -sched "" -leases "" -colab-control "" -colab-health "" \
 -queue-state "" -tasks "" -exec-queue "" -lane-queue "" \
 -bridge-db "" -lane-ledger-db "" -relay-control "" -relay-status "" \
 -executors "" -executor-dead "" -proxy-status "" -placement "" \
 -events-file "" -logs-file "" -admin-file "" -state "" \
 -device-state "" -enroll-store "" -executor-config "" -agents=false \
 -bridge-db-socket "" -executor-telemetry-db "" \
 -snapshot-state-dir $S/home/state -snapshot-inbox $S/home/inbox -snapshot-transcripts $S/home/transcripts
curl -s -o $S/state.json -w '%{http_code}' "http://127.0.0.1:$PORT/api/state?full=1"
```

结果原文（脱敏，无凭据）：
- 真启动进程就绪，`curl` 得到 `HTTP 200`（冒烟脚本退出 rc=0）
- `provider_status status=no_data observed=True age_s=61 detail=providers=kaggle backends=1 missing=colab`
- `provider_status.kaggle status=ok observed=True age_s=61 detail=kind=leased backends=1 events=0 ...`
- `provider_status.colab status=no_data observed=False age_s=None detail=provider-status/colab.json 不存在（缺失=No Data，不按 0；...）`

## 新问题

无。

`DASH-ENVELOPE-POOL2-REBASE-DONE`
