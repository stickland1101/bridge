# Bridge merge lane EA 结算（7137 watermark-wiring + 7141 merge-DZ 报告 -> beta）

- Lane：`fix/merge-bridge-batch-ea-20261220`；Marker：`MERGE-BRIDGE-EA-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-ea-2218`（唯一后缀）；会话临时目录：`/tmp/merge-ea-2218`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；凭据由 capability broker 提供，凭据值未入日志/报告）
- 任务：合 7137 `fix/lease-supply-watermark-wiring-20261220`（核冒烟节；水位口径 relay agents、禁 provider active 充当供给）与 7141 `fix/merge-bridge-batch-dz-20261220`（merge-DZ 报告附带，不占名额）；逐支祖先核对；冲突跳过；只 push beta 一次；合后真构建/关键包测试/受影响模块冒烟三态；源支删除尝试并记录 403；发现新问题即通知。

## 1. Gate0

- 主机名 `7aeb22205940` 为 12 位 hex，未单独作为沙箱证明；结合 `/work` 存在、隔离 clone、会话专属 `/tmp/merge-ea-2218` 作业。
- `/work/bridge` 是 git 仓：`git rev-parse --show-toplevel` -> `/work/bridge`。
- `/work/bridge` remote：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push 同）；`git config --get-regexp insteadOf` 确认 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 均 rewrite 到 broker。未匿名直连 GitHub 私仓。
- `df -h /work`：overlay size `108G`，avail `107G`（>= 20G）。
- 隔离 clone：`git clone --filter=blob:none --no-checkout https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-ea-2218` -> rc=0；未使用/修改共享 checkout。

## 2. 源支核对（合并前）

派发前 `git ls-remote --heads origin` 核源支均存在：

```text
9b3bc6128f2f069a55da172b324c50f83747a88a  refs/heads/beta
b75415cae0e83fc2dce764d919db6b0dae25b544  refs/heads/fix/lease-supply-watermark-wiring-20261220
ce8b122236dc691a920becae78b34feadb5a2383  refs/heads/fix/merge-bridge-batch-dz-20261220
```

| 源支 | 头 / 祖先核对 | 独有内容 | 冒烟节 | 处置 |
|---|---|---|---|---|
| `fix/lease-supply-watermark-wiring-20261220`（7137） | 头 `b75415cae0e83fc2dce764d919db6b0dae25b544`；merge-base `b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb`；beta 非其祖先（`merge-base --is-ancestor origin/beta <源支>` rc=1） | 独有 2 提交（`30d3a13` 并入 beta + `b75415c` 接线）；diff 15 文件（+2089/-9）：`cmd/bridge/db.go`、`cmd/bridge/db_supply.go`、`internal/bridgedb/{dash_sources,store,schema,schema_v9_test,supply_watermark,supply_watermark_test,lane_authority_test}.go`、`internal/dashcollect/{collect,supply}.go`、`internal/dashcollect/supply_watermark_acceptance_test.go`、`internal/laneinbox/writer.go`、两份 watermark 报告 | 有：`reports/lease-supply-watermark-wiring-20261220.md` §冒烟（真二进制、真 DB 读写、直连与 owner socket 两条路径） | **合入**（无冲突） |
| `fix/merge-bridge-batch-dz-20261220`（7141） | 头 `ce8b122236dc691a920becae78b34feadb5a2383`；merge-base `9b3bc6128f2f069a55da172b324c50f83747a88a`；beta 是其祖先（rc=0） | 独有 1 提交 `ce8b122 docs(report): settle MERGE-BRIDGE-DZ-DONE`；diff 1 文件（+111）：`reports/merge-bridge-batch-dz-20261220.md` | 纯报告支：无冒烟（报告本身即 DZ 结算；不占合并名额） | **合入**（无冲突） |

- 7137 口径核对：`relay_agents` 为主水位（relay 接受的 executor 注册数），`provider_active` 仅作诊断差值 `active_minus_agents`；`relay_observed=0` 只记样本、不因缺失数据开/关低水位告警；代码中未用 `provider-status active` 充当供给。冒烟节存在，故合入。
- 已祖先 no-op 清理清单：无（两源支合并前均非 beta 祖先；7141 的父提交是 beta，但其报告提交本身不在 beta）。
- 冲突跳过：无。
- 7137 的 `internal/laneinbox/writer.go` 只新增 `NotifyLifecycle`，未改 `NotifyBlocked` 既有语义。

## 3. 合并

合前 `beta` 头：`9b3bc6128f2f069a55da172b324c50f83747a88a`。

```bash
git checkout -B beta origin/beta
git merge --no-ff -m "merge(beta): batch EA 7137 fix/lease-supply-watermark-wiring-20261220 (MERGE-BRIDGE-EA)" origin/fix/lease-supply-watermark-wiring-20261220
git merge --no-ff -m "merge(beta): batch EA 7141 fix/merge-bridge-batch-dz-20261220 report (MERGE-BRIDGE-EA)" origin/fix/merge-bridge-batch-dz-20261220
```

结果原文（脱敏）：

```text
Merge made by the 'ort' strategy.   # 7137
 15 files changed, 2089 insertions(+), 9 deletions(-)
MERGE_RC=0
Merge made by the 'ort' strategy.   # 7141
 reports/merge-bridge-batch-dz-20261220.md | 111 ++++++++++++++++++++++++++++++
 1 file changed, 111 insertions(+)
MERGE_RC=0
```

- 7137 合并提交：`133895c`；7141 合并提交（合后目标头）：`8a948fa0ead5579601248f5f30c79dda17262246`。
- 逐支合后祖先核：`fix/lease-supply-watermark-wiring-20261220` -> ancestor OK；`fix/merge-bridge-batch-dz-20261220` -> ancestor OK。

## 4. 合后验证（目标头 `8a948fa`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 全仓构建 | `env TMPDIR=/tmp/merge-ea-2218 go build ./...` | 无错误输出；`BUILD_RC=0` | PASS |
| Go 关键包 | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-ea-2218 go test -count=1 ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap ./internal/laneinbox ./internal/stateowner ./cmd/bridge` | `ok .../internal/bridgedb 5.888s`；`ok .../internal/dashcollect 3.294s`；`ok .../internal/supplyread 0.052s`；`ok .../internal/keepersnap 0.333s`；`ok .../internal/laneinbox 0.034s`；`ok .../internal/stateowner 1.430s`；`ok .../cmd/bridge 44.316s`；`GO_TEST_RC=0` | PASS |

## 5. 冒烟（受影响模块，真实 CLI / 真实 DB）

模块：`cmd/bridge` + `internal/bridgedb` supply 写读路径。会话无生产 relay socket，`relay-status.json` 为 fixture，但经真实 `bridge db import-relay` 路径导入（明确注明，非真实 relay 进程数据）；DB、二进制与 CLI 路径均为真实。`BRIDGE_STATE_DIR=/tmp/merge-ea-2218/smoke/state`（会话专属，inbox hint 不写共享 `/tmp/.local`）。命令均无凭据。

```text
go build -o /tmp/merge-ea-2218/smoke/bridge ./cmd/bridge            # BUILD_BIN_RC=0
bridge db import-relay -db smoke.db -relay-status relay-status.json -json
# => imported_groups=3, ok=true; IMPORT_RELAY_RC=0
bridge db collect-dash -db smoke.db -relay-status relay-status.json -backends backends.json \
  -leases leases.json -colab-lease colab-lease.json -kaggle-lease kaggle-lease.json \
  -modelscope-lease missing-modelscope.json -sessions sessions.jsonl -once -json
# => ok=true, skipped=["modelscope-leases:missing-modelscope.json"]; COLLECT_RC=0
bridge db supply -db smoke.db
# => supply ts=2026-12-20T14:35:14Z colab=2 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]; SUPPLY_TEXT_RC=0
bridge db supply -db smoke.db -json
# => relay_agents colab=2/kaggle=1/resident=2; relay_observed=true;
#    provider_active=0, provider_observed=false（仅诊断，active_minus_agents=-2/-1/-2）;
#    open_alerts=[pool_agents_low:kaggle]; SUPPLY_JSON_RC=0
bridge db health -db smoke.db -json
# => health.status=ok, schema_version=9, binary_schema_version=9; HEALTH_RC=0
# 第二轮 collect 后：COLLECT2_RC=0；supply 仍 open=1；inbox 仅
# /tmp/merge-ea-2218/smoke/state/lane-inbox/supply-watermark-alerts/1-milestone-20261220T143514Z.json（无重复告警）
```

冒烟综合判定：**PASS**（真实二进制、真实 SQLite v9 写入/读取、真实 `import-relay`/`collect-dash`/`supply`/`health` CLI；水位以 relay agents 为准且 `provider_active` 未充当供给；非仅 unit/build）。

## 6. 只 push beta 一次

push 前自核：

```text
$ git ls-remote origin refs/heads/beta
9b3bc6128f2f069a55da172b324c50f83747a88a  refs/heads/beta
```

```text
$ git push origin beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   9b3bc61..8a948fa  beta -> beta
PUSH_BETA_RC=0
```

push 后自核：`8a948fa0ead5579601248f5f30c79dda17262246  refs/heads/beta`（`git ls-remote origin refs/heads/beta`）。

## 7. 源支删除尝试与清理清单

```text
$ git push origin --delete fix/lease-supply-watermark-wiring-20261220
 - [deleted]         fix/lease-supply-watermark-wiring-20261220
RC=0
$ git push origin --delete fix/merge-bridge-batch-dz-20261220
 - [deleted]         fix/merge-bridge-batch-dz-20261220
RC=0
```

- 删除尝试结果：两支均**成功（rc=0，非 403）**；删除后 `git ls-remote origin <两支>` 无输出。
- 403 清单：无（本次未遇 403）。
- 已祖先 no-op 清理清单：无。

## 8. 新问题

无。

## 9. 结论

- 7137（冒烟节存在；relay agents 主口径、provider active 仅诊断）与 7141（DZ 报告附带，不占名额）均无冲突合入 beta；冲突跳过无。
- beta 只 push 一次：`9b3bc61..8a948fa`，远端自核一致。
- 合后真构建、关键包测试、受影响模块真实 CLI 冒烟均 PASS。
- 源支删除均成功；本结算分支为 `fix/merge-bridge-batch-ea-20261220`，已结算待合。

MERGE-BRIDGE-EA-DONE
