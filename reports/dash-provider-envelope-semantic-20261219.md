# dash provider_status 聚合信封缺池语义合入检查（DASH-PROVIDER-ENVELOPE-SEMANTIC）

- 分支：`fix/dash-provider-envelope-semantic-20261219`（仅报告提交，no-op）
- 隔离目录：`/work/bridge-envelope-0533`
- 基线：起支时 `git ls-remote origin refs/heads/beta` = `a63ef3c077562f6ffa48a8d610a35296ac4c66f2`
- 语义来源：`fix/dash-envelope-missing-pool2-20261218@791400b194014ea3003ee20607441244912bd20b`

## Gate0

- 宿主正面核验：`hostname` = `9a6d10f0bbfa`（非 `hcss-ecs-47d5`）；`/work/bridge` 存在且 `git rev-parse --is-inside-work-tree` = `true`。
- remote 核验：`/work/bridge` 的 `origin` 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  `git config --get-regexp 'url\..*\.insteadof'` 存在 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/` 与 `git@github.com:`。
- 磁盘：`df -h /work/bridge` 可用 `107G`（>=20G）。
- 以 broker remote 隔离 clone 到 `/work/bridge-envelope-0533`；未直连 github、未记录凭据；仅操作本 fix 分支，禁推 beta/main。

## 语义吸收结论（已吸收，no-op）

1. `git merge-base --is-ancestor 791400b beta` = YES：791400b 已通过 merge
   `45f2251`（`merge: fix/dash-envelope-missing-pool2-20261218 into beta (9 conflicts resolved semantically, keep beta+canonical pool logic)`）
   成为当前 beta 祖先；`git log beta..origin/fix/dash-envelope-missing-pool2-20261218` 为空。
2. 当前 `internal/dash/data_envelope.go` 的 `buildDataSources` 已保留缺池降级语义：
   - 期望池固定 `colab`/`kaggle`；任一期望池无观测时聚合信封强制 `no_data`，detail 附 `missing=...`；
   - 缺失池输出显式 `provider_status.<pool>` expected/未观测/`no_data`，不伪造时间戳与年龄；
   - 同时保留 beta 新增 canonical `provider_status.<pool>` 条目逻辑及 6311/6322 owner/collect 改动。
3. 现有 beta 验收测试已在位：`internal/dash/provider_status_missing_pool_rebase_test.go`
   （缺 kaggle 对称场景、两池皆缺场景）及 `provider_status_envelope_test.go` / `provider_status_envelope_canonical_test.go`。
   本次不改代码，仅推报告分支记录已吸收。

## 相关测试（真跑）

| 命令 | 结果原文（节选） |
|---|---|
| `go test ./internal/dash -run 'TestProviderStatusEnvelope\|TestRefreshDataSourceEnvelopes\|TestProviderStatusDedupe\|TestOverview.*ProviderStatus\|TestProviderStatusEnvelopeMissing\|TestProviderStatusEnvelopeCanonical' -count=1` | `ok  github.com/stickland1101/bridge/internal/dash  0.067s`（rc=0） |
| `go test ./internal/dash ./internal/stateowner ./internal/dashcollect ./internal/bridgedb -count=1` | `ok .../internal/dash 15.026s`；`ok .../internal/stateowner 0.596s`；`ok .../internal/dashcollect 0.689s`；`ok .../internal/bridgedb 2.820s`（rc=0） |
| `go test ./cmd/bridge -count=1` | `ok  github.com/stickland1101/bridge/cmd/bridge  47.246s`（rc=0） |

## 冒烟

模块：`internal/dash` 聚合信封 + `cmd/bridge dash` 真二进制启动、真实 HTTP `/api/state?full=1`。

确切命令（会话 tmp `/tmp/dash-envelope-0533.kLgpHb`，随机回环端口；`provider-status/` 仅放 `colab.json`、缺 `kaggle.json`，隔离 HOME/XDG）：
```bash
go build -o /tmp/dash-envelope-0533.kLgpHb/bridge ./cmd/bridge
HOME=$TMP/home XDG_CONFIG_HOME=$TMP/home/.config XDG_STATE_HOME=$TMP/home/.local/state XDG_CACHE_HOME=$TMP/home/.cache \
  $TMP/bridge dash -listen 127.0.0.1:$PORT -config $TMP/backends.json -state "" \
  -provider-status-dir $TMP/provider-status -admin-file "" -audit-file $TMP/audit.jsonl \
  -logs-file $TMP/logsources.json -events-file "" -snapshot-state-dir $TMP/snapstate \
  -agents=false -enroll-store "" -device-state ""
curl -sS --max-time 5 -o $TMP/state.json -w '%{http_code}' "http://127.0.0.1:$PORT/api/state?full=1"
```

结果原文（脱敏，无凭据；脚本 rc=0）：
- `HTTP_CODE=200`
- `AGG {"source": "provider_status", "status": "no_data", "expected": true, "observed": true, "updated_at": 1797630522, "age_s": 60, "detail": "providers=colab backends=1 missing=kaggle"}`
- `provider_status.colab {"source": "provider_status.colab", "status": "ok", "expected": true, "observed": true, "updated_at": 1797630522, "age_s": 60, "detail": "kind=leased backends=1 events=0 path=.../provider-status/colab.json"}`
- `provider_status.kaggle {"source": "provider_status.kaggle", "status": "no_data", "expected": true, "observed": false, "updated_at": null, "age_s": null, "detail": "provider-status/kaggle.json 不存在（缺失=No Data，不按 0；目录: .../provider-status）"}`
- `SMOKE_ASSERTIONS=OK`

## 新问题

无。

`DASH-PROVIDER-ENVELOPE-SEMANTIC-DONE`
