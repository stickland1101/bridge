# TEMP-KEY S3 next 补核：支头/登记面/真冒烟复核

- Marker: `TEMP-KEY-S3-VERIFY-0833-DONE`
- Branch: `fix/temp-key-s3-verify-0833-20261223`
- Repo: `bridge`
- 被核对象: `fix/temp-key-s3-next-0733-20261223` @ `a936b3ab53d1ba29c8b8b6b895f64769509e35a8`
- 被核基础: `355bae5`（S3 apply）
- 隔离目录: `/work/bridge-tempkey0833`
- 会话 tmp: `/tmp/tempkey0833-sess`
- Status: **已结算待合**（只有合并后才算完成）

## Gate0

| 条件 | 结果 | 证据 |
|---|---|---|
| 租约宿主 | yes | 在 `/work` 租约工作区运行；hostname `fd4fbc6ecbec` 是 12-hex，**不**单独当作沙箱证明 |
| `/work/bridge` 是 git 仓 | yes | `git rev-parse --is-inside-work-tree` -> `true` |
| remote 经 insteadOf 指 broker | yes | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --show-origin --get-regexp insteadOf` 来自 `/tmp/.gitconfig`，映射 `https://github.com/` 与 `git@github.com:` |
| `df >= 20G` | yes | `df -h /work` -> overlay 108G，Avail 107G |
| 隔离目录唯一 | yes | `/work/bridge-tempkey0833`；未使用共享 checkout |
| 会话专属 `/tmp` | yes | `/tmp/tempkey0833-sess`（harness 另有 `BRIDGE_SESSION_TMP`） |

clone 使用 broker URL；未匿名直连 github.com，未把任何凭据值写入日志或本报告。

## 被核支头（先核）

| 检查 | 结果 |
|---|---|
| remote 支头 | `git ls-remote origin refs/heads/fix/temp-key-s3-next-0733-20261223` -> `a936b3ab53d1ba29c8b8b6b895f64769509e35a8` |
| 本地 HEAD | `a936b3ab53d1ba29c8b8b6b895f64769509e35a8`（与 remote 一致） |
| merge-base vs `origin/main` | `12e812104f1e00832acfe241538cec5ff22c8363` |
| 支头独有提交 | `git rev-list --count origin/main..HEAD` -> **11**（> 0） |
| 本 lane 自身提交 | `355bae5..HEAD` -> `040e3d9`（实现）、`a936b3a`（结算报告） |
| marker | `reports/temp-key-s3-next-0733-20261223.md:3` -> `TEMP-KEY-S3-NEXT-0733-DONE` |
| 登记面节 | 报告 `Registration surface checklist` 五行齐全（registry/env/dual-write/conflict/schema） |
| 报告提交内容 | `a936b3a` 只新增该报告 1 个文件；实现面在 `040e3d9` |

## 复核命令与结果

| 命令 | 结果原文（脱敏） | rc |
|---|---|---|
| `go build ./...` | 无输出 | 0 |
| `go vet ./internal/tempkeygate ./internal/dash ./internal/channelhealth ./internal/bridgedb` | 无输出 | 0 |
| `go test ./internal/tempkeygate ./internal/channelhealth ./internal/dash -count=1` | `ok .../tempkeygate 0.064s`; `ok .../channelhealth 1.247s`; `ok .../dash 21.625s` | 0 |
| `go test ./internal/bridgedb -run 'TestTempKeyPool\|TestSchemaV9MigrationAndRollbackOrder' -count=1` | `ok .../bridgedb 0.502s` | 0 |
| `go test ./internal/dash -run 'TestTempKeyGateApplyKeepsConcurrentlyAddedKey' -count=1 -v` | `--- PASS: TestTempKeyGateApplyKeepsConcurrentlyAddedKey (0.33s)`; `ok .../dash 0.342s` | 0 |
| `go test -race ./internal/dash -run 'TestTempKeyGate(SweepRemovalMatrix\|InFlightDecisionCarriesLeaseEvidence\|ApplyKeepsConcurrentlyAddedKey)' -count=1` | `ok .../dash 29.779s` | 0 |
| `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=116 cap=44 dead-code=7 dual-write=16 kill-switch=25 shadow=16 workaround=8` | 0 |

## Fail-first 独立复现

在 `355bae5` 的临时 worktree 中放入 HEAD 的新测试文件，运行同一测试，独立复现报告中的失败（rc=1）：

```
$ go test ./internal/dash -run 'TestTempKeyGateApplyKeepsConcurrentlyAddedKey' -count=1
--- FAIL: TestTempKeyGateApplyKeepsConcurrentlyAddedKey (0.26s)
    temp_key_gate_next_test.go:207: concurrently added key dropped from models.json: map[keep:map[api:openai-completions apiKey:$KEEP_KEY baseUrl:https://keep.example/v1 models:[map[id:keep-model]]]]
FAIL
FAIL	github.com/stickland1101/bridge/internal/dash	0.268s
```

同样测试在 HEAD `a936b3a` 上 PASS（上表 rc=0），fail-first 证据成立。

## 冒烟

模块：`cmd/bridge` 真实 `dash` 进程 + `internal/dash` temp-key pool/gate + `internal/tempkeygate` + `internal/bridgedb` + 一次性 keystore；mock upstream 只监听 `127.0.0.1`，只用一次性 throwaway key，不读取或打印真实 key。

```
$ SMOKE_DIR=/tmp/tempkey0833-sess/smoke-gate bash test/temp_key_gate_smoke.sh
# 第一次: 无输出, rc=22（readiness 阶段 curl -f 失败; dash.log 已有启动行）
# 立即用新 SMOKE_DIR 重跑:
SMOKE_ADD_OK rc=0
SMOKE_SHADOW_OK rc=0 shadow=true applied=false
SMOKE_SHADOW_LOG_OK rc=0 delta_ms=86400000
SMOKE_APPLY_OK rc=0 applied=true
SMOKE_DB_CLEAN_OK rc=0 entries=0
SMOKE_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0

$ SMOKE_DIR=/tmp/tempkey0833-sess/smoke-auto bash test/temp_key_gate_auto_smoke.sh
SMOKE_AUTO_ADD_OK rc=0
SMOKE_AUTO_TTL_REMOVE_OK rc=0 waited_ms=700
SMOKE_AUTO_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0

$ SMOKE_DIR=/tmp/tempkey0833-sess/smoke-matrix bash test/temp_key_gate_removal_matrix_smoke.sh
SMOKE_PROBE_REMOVE_OK rc=0 db_row=false models=false
SMOKE_AUTH_ISOLATE_OK rc=0 db_row=true models=false
SMOKE_AUTH_GRACE_REMOVE_OK rc=0 db_row=false models=false
rc=0
```

点名缺口：removal-matrix 冒烟只断言 DB 行与 `models.json` 投影，未直接断言 keystore 密文删除；该项由 `TestTempKeyGateSweepRemovalMatrix`（`secretKept`/grace 后 `ksAfter`）覆盖，合并证据无缺口。第一次 rc=22 不是可复现失败（随后 gate 两次、auto、matrix 均 rc=0），若再次出现应提高 readiness 超时。

## 登记面清单

| Surface | Status | Note |
|---|---|---|
| registry | 未改，验证 GREEN | lane diff 未触碰 `docs/lifecycle-registry.md`；无新 env/cap/kill-switch；validator 输出与报告一致 |
| env | 无新增 | `355bae5..HEAD` 新增行扫描只有报告文本和冒烟脚本对既有 `BRIDGE_*` 的使用；无新 `os.Getenv` |
| dual-write | 语义未变 | pool 行=元数据真相，`models.json`=投影，keystore=唯一密文；unit matrix 同时钉住行/投影/密文，冒烟钉住行/投影 |
| conflict surface | 已核 | `applyTempKeyGate` 持 `tempKeyApplyMu` 后经 `InFlight` 取 `gate.mu`；delete 先取 `gate.mu` 释放后再取 apply；add 在 probe/lease 之后取 apply；不存在 `gate.mu -> apply` 嵌套，无锁环；`-race` 绿 |
| schema | 无 | lane diff 无 migration/table/column；沿用已结算 S3 列 |

## 新问题

无未决新问题。非阻塞观察：`temp_key_gate_smoke.sh` 第一次 readiness `rc=22`，随后 4 次冒烟全部 rc=0，未能复现；建议若复现则加长 readiness 等待并记录 dash.log。

## 结算

- 只推 `fix/temp-key-s3-verify-0833-20261223`；`main`/`beta` 未动；未删分支。
- 推送后用 `git ls-remote --heads origin fix/temp-key-s3-verify-0833-20261223` 自核头；done 通知携带该 commit。
- 仍需合并；marker 只表示已结算并已推送。
