# stale investigate/* 注释 / UI placeholder 清理（20261218）

STALE-CRED-COMMENTS-DONE

- 分支：`fix/stale-cred-comments-20261218`
- 基线：`4c29f40`（main）
- 任务：只改注释 / placeholder 文案，使其与现行 ref policy 一致；不改逻辑。

## 现行 ref policy（证据）

- `DefaultLaneRefAllow()` = `refs/heads/fix/*, refs/heads/feat/*`
  （`internal/credbroker/refpolicy_sync_test.go:11`，同一单源也供 `DefaultGrants`、
  `normalizePolicy` 与 `ValidateLaneRefSync` 使用）。
- 集成 ref 只有 `beta` 与 `crawl/*`（`laneRefPolicy = DefaultLaneRefAllow() + beta + crawl/*`，
  `internal/credbroker/capability.go:259`；`BridgeLeaseRefAllow()` 同）。
- `investigate/*` 已不在 lane policy：`deletableSourceRef` 明确排除、
  mint/push/lease 测试均按 `scope-exceeded` 断言。

## 修改（仅注释 / placeholder）

| 文件 | 位置 | 改动 |
| --- | --- | --- |
| `cmd/cred-broker/main.go` | 153 | `(fix/feat/investigate/*)` → `(fix/feat/*)` |
| `internal/credbroker/gitrelay.go` | 491 | `fix/feat/investigate source refs` → `fix/feat source refs` |
| `internal/credbroker/cnb_config_test.go` | 49 | `keystore default: fix/*, feat/*, investigate/*` → `fix/*, feat/*` |
| `internal/dash/page.go` | 1587 | `credRefs` placeholder 去掉 `refs/heads/investigate/*` |
| `internal/credbroker/capability.go` | 961 | `(fix/*, feat/*, investigate/*)` → `(fix/*, feat/*)` |
| `internal/credbroker/bundle.go` | 39, 533 | `fix/feat/investigate source` → `fix/feat source` |

共 6 文件 7 行，逻辑零改动。`investigate` 在测试里作为“应被拒绝”的用例、
在历史 docs/reports 里的记录均保留不动。

## 冒烟（真构建 + 真跑，含 rc）

模块 `cmd/cred-broker`：

```
$ go build -o /tmp/lane-stalecred/bin/cred-broker ./cmd/cred-broker   # BUILD_OK
$ /tmp/lane-stalecred/bin/cred-broker --help
Usage of .../cred-broker:
  -admin-socket string ...
  -config string ...
  -data-addr string ...
  -state-dir string ...
rc=0
```

模块 `internal/dash`（`cmd/bridge dash`）：

```
$ /tmp/lane-stalecred/bin/bridge dash --help    # 打印完整 flag 列表
rc=0
$ HOME=/tmp/lane-stalecred/home TMPDIR=/tmp/lane-stalecred/tmp \
    ./bin/bridge dash -listen 127.0.0.1:18765 -state '' -queue-state '' \
    -events-file '' -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' \
    -sched '' -leases '' -agents=false
bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
$ curl -fsS http://127.0.0.1:18765/
curl rc=0
$ grep -o 'id="credRefs"[^>]*' page.html
id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"
# 服务出的页面中 investigate 出现次数：0
```

## 测试

```
$ go test ./cmd/cred-broker ./internal/dash
?   .../cmd/cred-broker  [no test files]
ok  .../internal/dash    10.707s
rc=0

$ go test ./internal/credbroker -count=1
ok  .../internal/credbroker  30.216s
rc=0

$ go test ./internal/credbroker -count=1 -run \
  'TestLaneRefAllowSingleSource|TestBridgeLeaseRefAllowIsLanePlusIntegrationOnly|TestValidateLaneRefSync|TestExampleLeaseGrantsKeepRefAllowSync|TestExampleLeaseGrantNamesCNBEntry|TestCheckPushCommand|TestDelete|TestBundle'
ok  .../internal/credbroker  4.706s
rc=0
```

## 新问题

- 任务点名的 4 处之外，`internal/credbroker/capability.go:961` 与
  `internal/credbroker/bundle.go:39,533` 也有同类 stale `investigate/*` 文案；
  已按同一标准一并只改文案。
- 未发现“逻辑与文案不一致”需要上报的情形：现行逻辑（fix/feat + beta/crawl）
  与清理后的文案一致。
- 历史 docs/reports 中仍有多处 `investigate/*` 记录，属历史存档，不在本任务范围，未改。

## 远端核对

```
$ git ls-remote origin refs/heads/fix/stale-cred-comments-20261218
afccbbfb465e2ba3b208b2f26a743b87661f93a6  refs/heads/fix/stale-cred-comments-20261218
```

与本地 HEAD `afccbbf` 一致；未推 main，未 force。
