# Bridge beta 合批 AF

- Lane：`fix/merge-bridge-batch-af-20261218`
- Marker：`MERGE-BRIDGE-BATCH-AF-DONE`
- Trace / 外部身份：`0b84f038`
- 目标：以 fresh `beta` 为基，逐个语义合入 5 支指定分支；保留 beta 当前逻辑与源支意图，逐项说明冲突解析；相关 Go 测试 + 真启动/关键路径冒烟；源分支删除仅尝试一次并如实记录 403。未部署、未重启生产。

## Gate0 与隔离环境

- `hostname`：`8b6c0c0cbb27`（非拦截主机名 `hcss-ecs-47d5`；12 位 hex 本身不单独作沙箱证明）。
- 正面核实 `/work` 存在且可用：`/work` 位于可写 `overlay`，`df -hP /work` 显示 `108G` 总量、`103G` 可用（>=20G，Gate0 PASS）；隔离目录 `/work/bridge-lane--af-20261218` 为独立 full clone（`git rev-parse --show-toplevel` 指向该隔离目录），未修改共享 checkout。
- 全局 `insteadOf` 核实：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 同时覆盖 `https://github.com/` 与 `git@github.com:`；clone/fetch/push 均经 broker `code.stickland.top` 重写，未匿名直连 GitHub，无需手工补 rewrite。
- 凭据经 capability broker：环境存在 `BRIDGE_CRED_LANE=0b84f038`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（token 值未读取/未回显）。
- 会话临时目录：`/tmp/lane--af-20261218/`；所有构建产物、冒烟 HOME、日志、测试输出均在该目录内。

## 合前远端复核与祖先判定

- fresh fetch / `ls-remote`：`origin/beta=1353794fc7933b917f748bc4d3bcb988ea1e74e2`（已包含任务参考基线 `37b364c`，且为当前最新远端头）。
- 逐支核对远端头与任务给定 SHA 一致；`git merge-base --is-ancestor <src> <beta>` 判定合前均非 beta 祖先，无“已祖先 no-op”支。

| # | 源分支 | 合前远端头 | 合前祖先判定 | 合并提交 | 处理 |
|---|---|---|---|---|---|
| 1 | `fix/dash-envelope-missing-pool2-20261218` | `791400b194014ea3003ee20607441244912bd20b` | 非祖先 | `45f2251` | 9 文件冲突，语义解析后合入；重复新增测试后在 `c8dbb27` 去重 |
| 2 | `fix/relay-hotload-backends-20261218` | `98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513` | 非祖先 | `d862f9e` | 2 文件冲突，保留 beta 热加载逻辑并吸收源支 token 一致性守卫 |
| 3 | `fix/relay-lease-rotate-drain-20261218` | `b9558a1d14c7713a738d5271eb692c1cc1430547` | 非祖先 | `63640c8` | 干净合入 |
| 4 | `fix/dash-sched-admission-ledger-20261218` | `0a9edacb189fc429be17602a4528730015f47a74` | 非祖先 | `f44abd2` | 干净合入 |
| 5 | `fix/deploy-manifest-unknown-20261218` | `e6af281671d3167a6c65c20dca1f54a0178ff50c` | 非祖先 | `a3c9a9f` | 干净合入 |

## 冲突与语义解析

### `fix/dash-envelope-missing-pool2-20261218`（9 文件冲突 + 后续测试去重）

- 冲突文件：`cmd/acp-remote/fatal.go`、`cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`、`cmd/acp-remote/migrate_inbox.go`、`internal/dash/data_envelope.go`、`internal/dash/page.go`、`internal/sched/checkout.go`、`internal/sched/colab.go`、`internal/sched/decide.go`。
- 解析：生产代码冲突保留 beta 当前实现（`--ours`），因 beta 已有等价且更新的 provider-status 缺失池退化与 canonical pool 逻辑（来自 `ef211d0`、`8baacd9`）；分支在 `internal/dash/data_envelope.go` 的生产 diff 语义已由 `ef211d0` 覆盖。未回退 beta 的 `no_data` / 期望池口径。
- 保留源支新增测试与 fixture；首次测试因 3 个合并新增测试文件与 beta 现有测试重名导致编译失败，随后在 `c8dbb27` 移除重复文件（`internal/dash/provider_status_missing_pool_envelope_test.go`、`internal/dash/sched_admission_ledger_test.go`、`internal/sched/plateau_ledger_regression_test.go`），beta 现有等价测试继续执行；源支新增 `internal/sched/checkout_bak1600_fixture_test.go` 与 `internal/sched/testdata/bak_1600_health.json` 保留。

### `fix/relay-hotload-backends-20261218`（2 文件冲突）

- 冲突文件：`cmd/bridge/relaygroups.go`、`cmd/bridge/relaygroups_enroll_hotreload_test.go`。
- 解析：`cmd/bridge/relaygroups.go` 保留 beta 当前热加载/后端组逻辑，同时吸收源支的 `tokenFile` / `sharedToken` 一致性校验与错误路径；测试冲突保留 beta 版本；保留源支新增 `cmd/bridge/relay_hotload_backends_test.go`，验证热加载新增后端/组。

### 其余分支

- `fix/relay-lease-rotate-drain-20261218`：干净合入，带入 `internal/relay/relay.go` 租约轮换 drain 逻辑、集成测试与根因报告。
- `fix/dash-sched-admission-ledger-20261218`：干净合入，保留 `internal/dash/data_envelope.go` 的 `+3` `adaptersErr` 细节；`plateau.go` / `probe.go` 源支改动在 beta 已相同；保留新增 fixture。
- `fix/deploy-manifest-unknown-20261218`：干净合入，带入 UNKNOWN tri-state 验收脚本与报告。

## 相关测试（当前树实跑）

- 首次定向测试暴露上述重复测试函数编译失败；`c8dbb27` 去重后重跑。
- 定向命令：`go test ./cmd/bridge ./internal/dash ./internal/sched ./internal/relay ./internal/executor ./cmd/acp-remote ./internal/deploymanifest ./internal/credbroker ./internal/piauth`
  - 结果：`internal/dash 13.165s`、`internal/sched 3.330s`，其余包 `ok`（含 `cmd/bridge`、`internal/relay`、`internal/executor`、`cmd/acp-remote`、`internal/deploymanifest`、`internal/credbroker`、`internal/piauth`），`rc=0`。
- 全量命令：`go test ./...`
  - 结果：全部包 `ok` / `[no test files]`，`rc=0`；无 `FAIL`。
- Relay 关键集成路径：`go test ./internal/relay -run 'TestLeaseRotationDrainsActiveOldTunnel|TestStaleLeaseRejectDrainsActiveTunnel' -v -count=1`
  - `--- PASS: TestLeaseRotationDrainsActiveOldTunnel (0.21s)`、`--- PASS: TestStaleLeaseRejectDrainsActiveTunnel (0.21s)`、`PASS`、`ok .../internal/relay 0.425s`。

## 冒烟（每修改模块真启动/关键路径/接口真调用）

- 真实构建：`go build -o /tmp/lane--af-20261218/bridge-af ./cmd/bridge` → 产物 27M，`bridge-af --version` 输出 `bridge dev`。

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `cmd/bridge` + `internal/dash`（dash 真启动 + `/healthz` + `/api/state`） | 隔离 `HOME=/tmp/lane--af-20261218/home` 与 `{"backends":[]}`，运行 `bridge-af dash -listen 127.0.0.1:55915 -interval 2 -state /tmp/lane--af-20261218/dash-history.jsonl -queue-state '' -lane-queue '' -events-file '' -tasks '' -exec-queue ''`；随后 `curl -D - http://127.0.0.1:55915/healthz`、`curl -o dash_state.json -w '%{http_code}' 'http://127.0.0.1:55915/api/state?full=1'`、`curl -o /dev/null -w '%{http_code} %{content_type}' http://127.0.0.1:55915/` | 启动日志：`bridge dash 已启动: http://127.0.0.1:55915/ ... 认证 关闭（仅回环）`；`/healthz` → `HTTP/1.1 200 OK`、`Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`、body `{"ok":true}`；`/api/state?full=1` → `http_code=200 bytes=22344`、`data_sources_count=38`；`provider_status` → `no_data ... 未发现 provider-status/*.json`，`provider_status.colab/kaggle` → `no_data ... 不存在（缺失=No Data，不按 0）`；`sched` → `ok ... leases_status=no_data local_cli=10 max_local_cli=1`，`sched_adapters` → `ok status=ok adapters=10`；`/` → `root_http=200 content_type=text/html; charset=utf-8`。 |
| `cmd/bridge`（`relay -policy-dir` 真启动 + 运行期热加载） | `bridge-af relay -listen 127.0.0.1:44249 -policy-dir /tmp/lane--af-20261218/policies -token-policy -policy-refresh 300ms -policy-relay-port 44249`；启动后写入第二个策略 `device-b.json`，用 TCP 探活注册端口与两后端端口 44253/43939 | 启动日志：`relay backend device-a -> 127.0.0.1:44253（热加载）`、`relay register listening on 127.0.0.1:44249`；运行期新增后日志：`relay backend device-b -> 127.0.0.1:43939（热加载）`、`relay 热加载: +[device-b] -[]`；探活结果：`tcp_ok 44249`、`tcp_ok 44253`、`tcp_ok 43939`。 |
| `internal/relay`（二进制真启动关键路径 + drain 集成测试） | `RELAY_TOKEN=smoke-token-0123456789abcdef bridge-af relay -listen 127.0.0.1:52175 -backend dummy=127.0.0.1:39833`，随后 TCP 探活与 `curl -w 'register_http=%{http_code}' http://127.0.0.1:52175/v1/tunnel/register`；并执行上文 `go test ./internal/relay -run ... -v -count=1` | 启动日志：`relay backend dummy -> 127.0.0.1:39833`、`relay register listening on 127.0.0.1:52175`；`register_http=400`（非 WS 升级的预期拒绝）；`register tcp_ok 52175`、`backend tcp_ok 39833`；drain 集成测试两条 `PASS`（真实监听器/隧道，验证轮换不直接杀流）。 |
| `internal/sched`（真实 CLI 关键路径） | `HOME=/tmp/lane--af-20261218/home bridge-af sched status` | `rc=0`；输出 `mode: observe`、`admission: enabled=true ledger=825MB plateau_adapters=1 projected=9694MB tokens=2.00/2 gate=184MB reserve=300MB fallback=0`、`leases live: 0`；stderr 校准事件 `event=sched_admission_calibrate source_status=ok adapters=11 plateau_adapters=1 ledger_mb=825`；同时 dash `/api/state` 中 `sched_adapters ok adapters=10`。 |
| `scripts/acceptance-deploy-manifest-unknown.sh` / deploy manifest 接口 | `bash scripts/acceptance-deploy-manifest-unknown.sh`（真实构建并调用 `deploy-manifest build/validate/precheck`） | `VALIDATE_PASS_RC=0`、`PRECHECK_PASS_RC=0`、`VALIDATE_UNKNOWN_RC=0`、`PRECHECK_UNKNOWN_RC=2`、`PRECHECK_FAIL_RC=1`、`PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN`、`rc=0`。 |

- `reports/relay-streamdrop-root-20261218.md` 与 `reports/deploy-manifest-unknown-20261218.md` 为纯文档报告，无独立运行冒烟；其对应代码/脚本已在上表覆盖。

## 推送与源支删除

- 代码头 `c8dbb27ac79ab865e81bd7caa0a3ce143ed951fd` 已用普通 fast-forward push 同时推到 `fix/merge-bridge-batch-af-20261218` 与 `beta`：
  - `git push origin HEAD:refs/heads/fix/merge-bridge-batch-af-20261218 HEAD:refs/heads/beta`
  - 输出：`1353794..c8dbb27  HEAD -> beta`、`* [new branch] HEAD -> fix/merge-bridge-batch-af-20261218`。
- 推送后 `ls-remote`：`beta` = `c8dbb27ac79ab865e81bd7caa0a3ce143ed951fd`；五支源支仍指向合前原 SHA，且均为合入头祖先。本结算报告提交后再次普通 fast-forward 推送至 `beta` 与本 lane 分支，最终头以推送后 `ls-remote` 及 `lane_notify done` 回执为准。
- 源支删除（5 支均已合入后，一次性仅尝试一次）：
  - 命令：`git push origin --delete fix/dash-envelope-missing-pool2-20261218 fix/relay-hotload-backends-20261218 fix/relay-lease-rotate-drain-20261218 fix/dash-sched-admission-ledger-20261218 fix/deploy-manifest-unknown-20261218`
  - 结果：`DELETE_RC=1`；`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；`send-pack: unexpected disconnect while reading sideband packet`；`fatal: the remote end hung up unexpectedly`；`Everything up-to-date`。
  - 未重试、未放宽权限；随后 `ls-remote` 确认 5 支仍存在且头未变（`791400b` / `98d4cd3` / `b9558a1` / `0a9edac` / `e6af281`）。

## 新问题

- 无遗留新问题。
- 合并过程中曾发现 3 个合并新增测试文件与 beta 现有测试重名导致编译失败（`internal/dash` 2 文件、`internal/sched` 1 文件），已在 `c8dbb27` 语义去重；去重后定向测试与 `go test ./...` 全部通过。
- 源支删除遇 broker 403，按规则保留远端源支，不重试、不扩权。

`MERGE-BRIDGE-BATCH-AF-DONE`
