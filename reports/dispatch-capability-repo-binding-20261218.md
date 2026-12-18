# dispatch capability repo 绑定根治 — 2026-12-18

- Lane: `lane-dispatch-capability-repo-binding-20261218`
- 分支：`fix/dispatch-capability-repo-binding-20261218`
- Marker: `DISPATCH-CAPABILITY-REPO-BINDING-DONE`
- 基线：`main` @ `ade3cffa8e4e191ea25b736b383d4dd1fb8b04c9`
- 提交：`44a04994db2e096880f4e8d9b8b5ff9af342245a`
- 隔离工作区：`/work/bridge-lane-1218-7b3c`（会话专属；未改共享 `/work/bridge`）
- 状态：**只推分支；未合 main/beta、未部署、未重启生产**

## Gate0

- `hostname` = `6d0d8b981a13`（非 `hcss-ecs-47d5`）
- `/work` 存在，`/work/bridge` 为有效 checkout（`main` @ `ade3cff`）
- `df -h /work /tmp`：总量 108G、可用 107G（≥20G）
- git config：`credential.helper !cred-git-helper`；`github.com` / `git@github.com:`
  已重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`
- 环境确认：`BRIDGE_CRED_URL/ID/EXPIRES/MAX_EXPIRES/LEASE/TOKEN/LANE`、
  `BRIDGE_TRACE_ID`、`BRIDGE_TASK_ID` 存在（值不打印）；`BRIDGE_CRED_REPO`
  本 lane 未设置

## 根因与修复

现场问题：dispatch 以 `cwd=/tmp` 启动且没有显式仓绑定，capability 在多仓部署下
落回 declaration 的 `stickland1101/bridge.git`；访问目标仓时被 broker 以
`403 repo-not-allowed` 拒绝，最终被上报成 `auth_required` 且无 checkpoint。

本次在保持既有 `dispatchCwdGate`（等真实 `session/new.params.cwd` 后精确绑仓）
基础上，增加**spawn 后的真实仓库探测**与结构化 blocked 终局：

1. **显式精确仓不变量**（`cmd/acp-remote/cred_dispatch.go`）
   - 签发前对选中的 `spec.Repo` 再执行
     `credbroker.ValidateExactRepoBinding`；任何 wildcard/畸形仓在签发前即
     `CRED-DISPATCH-REPO-ERR` 拒绝，不落到 declaration 猜测。

2. **真实 `info/refs` 探测**（新增 `cmd/acp-remote/cred_repo_probe.go`）
   - 每次 capability 提交为活动 handle 后（初始派发、deferred 派发、迁移目标
     handle）调用 `armDispatchRepoProbe`，探测只使用交给 adapter 的同一
     capability（`Authorization: Bearer <token>`），不碰 admin socket。
   - 探测 URL 由 `credbroker.NormalizeRepoBinding` +
     `ValidateExactRepoBinding` + `credtools.BrokerRemotePrefix` 构造：
     `<broker>/v1/git/git/github/<owner>/<repo>.git/info/refs?service=git-upload-pack`。
   - 2xx 必须看起来像 git-upload-pack advertisement（`# service=git-upload-pack`
     / content-type / pkt-line）；解析 401/403 denial JSON（`code`/`hint`），
     传输错误、超时、非预期响应全部视为探测失败。
   - 日志 `CRED-DISPATCH-PROBE trace=… backend=… lease=… repo=… id=… ok=…
     status=… code=… hint=… dur=…`；token 不入 URL/日志/输出。

3. **OnWelcome 同步探测 + 结构化 blocked**
   - `runSession` 与迁移 `runMigratedSession` 的 `OnWelcome` 在转发任何 prompt
     前同步执行 `verifyDispatchRepoAccess`；每 handle 只探测一次。
   - 失败立即 `cancelRun()` 阻止继续；迁移路径用 `hasRepoProbeFailure()` 中止
     load-retry/degrade 阶梯，不再把失败当可重试。
   - `takeRepoProbeFailure()` 单次消费，`repoProbeBlockedResult` 统一输出：
     - 日志 `CRED-DISPATCH-TERMINAL … code=dispatch_repo_probe_failed
       stop_reason=dispatch_repo_probe_failed_blocked`
     - JSON-RPC error frame `error_code=dispatch_repo_probe_failed`、
       `recoverable=false`、`stop_reason=dispatch_repo_probe_failed_blocked`
     - `tasks.jsonl` 终态 `error_code=dispatch_repo_probe_failed`
     - lane-inbox `blocked` 事件（`noteMigrationBlocked`）
     - 撤销本次 capability、释放 inflight、`endTaskWithCode(1,…,code)`
   - 不再出现 `auth_required` 终局、不猜仓重试。

4. **三路径覆盖**
   - 初始派发：`main.go` `issueDispatchCredential` 后 arm，`runSession`
     `OnWelcome` 探测，`runTargets` 失败终局。
   - deferred 派发：同一 arm/探测链，`runDeferredSession` 返回后先消费失败再走
     unbound/retry 分支。
   - 迁移：`prepareMigrationLease` 替换 handle 后重新 arm，迁移 `OnWelcome`
     探测；`migrateSessionRound` / `takeoverLease` 中止重试并 blocked。

## 改动文件

- `cmd/acp-remote/cred_repo_probe.go`（新）：探测 URL/HTTP、denial 解析、单次
  arm/verify、失败记录与结构化 blocked 终局。
- `cmd/acp-remote/cred_dispatch.go`：签发前精确仓校验；初始派发 arm 探测。
- `cmd/acp-remote/main.go`：runner 探测状态；初始/deferred 失败终局与 OnWelcome
  探测。
- `cmd/acp-remote/migrate.go`：迁移 handle arm/OnWelcome 探测、retry 阶梯中止、
  迁移失败终局。
- `cmd/acp-remote/cred_repo_probe_test.go`（新）：探测成功/403/传输失败/畸形仓
  单测；端到端 stage7 broker + 真实 stdin/stdout 回归，断言 blocked 错误帧、
  无 `auth_required`、`tasks.jsonl` 错误码、无 token 泄漏。
- `cmd/acp-remote/cred_repo_probe_smoke_test.go`（新，gated）：启动真实
  `cred-broker` 二进制的 smoke。
- `cmd/acp-remote/dispatch_cwd_gate_test.go`：既有端到端测试的 broker 指向
  本地 `httptest` advertisement 服务，避免不可达 `.example` 域名触发新探测。

## 测试结果

均在 `/work/bridge-lane-1218-7b3c` 执行：

| 命令 | 结果 |
|---|---|
| `go test ./cmd/acp-remote -run 'TestProbeDispatchRepoInfoRefs\|TestDispatchRepoProbeFailureMarksBlocked' -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 0.284s` |
| `go test ./cmd/acp-remote/... -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 88.251s` |
| `go test ./internal/credbroker/... ./internal/credtools/... ./internal/credgate/... -count=1` | `ok credbroker 63.231s`、`ok credtools 27.795s`、`ok credgate 0.302s` |
| `go vet ./cmd/acp-remote/... ./internal/credbroker/... ./internal/credtools/...` | exit 0 |
| `go build ./...` | exit 0 |

## Smoke（真实 broker 包 + 真实探测输出）

- 模块：`cmd/acp-remote` 探测 + 真实 `cmd/cred-broker` 二进制（data plane /
  admin unix socket / git relay）+ loopback git smart-HTTP upstream。
- 准备命令：
  ```bash
  mkdir -p /tmp/lane-1218-smoke
  go build -o /tmp/lane-1218-smoke/cred-broker ./cmd/cred-broker
  go build -o /tmp/lane-1218-smoke/acp-remote ./cmd/acp-remote
  ```
- Smoke 命令：
  ```bash
  BRIDGE_SMOKE_BROKER_BIN=/tmp/lane-1218-smoke/cred-broker \
    go test -v ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe$' -count=1
  ```
- 原始输出（已脱敏；rc=0，PASS）：
  ```text
  === RUN   TestSmokeRealBrokerRepoProbe
  2026/12/18 08:37:27 cred-broker: data plane on 127.0.0.1:42637 (entries=1)
  2026/12/18 08:37:27 cred-broker: admin plane on unix:/tmp/.../admin.sock (0600)
      cred_repo_probe_smoke_test.go:129: SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=b7ccc5746988 ok=true status=200 code= hint="" dur=6ms
      cred_repo_probe_smoke_test.go:158: SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=a8cedeee86fd ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=8ms
          CRED-DISPATCH-PROBE-BLOCKED trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=a8cedeee86fd status=403 code=repo-not-allowed hint="capability is bound to a different repository" detail=HTTP 403 code=repo-not-allowed hint=capability is bound to a different repository
  --- PASS: TestSmokeRealBrokerRepoProbe (0.12s)
  PASS
  ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.152s
  ```
- Smoke 覆盖：
  - 真实 admin socket 签发精确绑定 `stickland1101/colab-lab.git` 的 capability，
    经真实 broker git relay 探测 `info/refs`：`ok=true status=200`。
  - 错绑 capability（绑 `bridge.git`）探测 `colab-lab.git`：真实 broker 返回
    `403 repo-not-allowed`，生产日志输出 `CRED-DISPATCH-PROBE-BLOCKED`，无凭据
    值泄漏（测试显式断言 token/upstream secret 不在日志中）。

## 新问题

无。

## 备注

- 未合入 main/beta，未部署、未重启、未改生产配置；部署由主会话按发布流程执行。
- 端到端部署后建议观察：spawn 后应出现
  `CRED-DISPATCH-PROBE … ok=true`；若仓绑定错误应出现
  `CRED-DISPATCH-PROBE … ok=false … code=repo-not-allowed` 与
  `CRED-DISPATCH-TERMINAL … stop_reason=dispatch_repo_probe_failed_blocked`，
  且不再出现 `auth_required`。

DISPATCH-CAPABILITY-REPO-BINDING-DONE
