# broker fetch/push HTTP 400 族修复（BROKER-FETCH-HTTP400-DONE）

- repo: `bridge`
- branch: `fix/broker-fetch-http400-20261222`（仅推送本支；未合 `beta`/`main`，未部署）
- baseline: `beta@358e4f7937e6c7479b6f30b808e1e6ba461d8ba0`
- code commit: `452f48f6`（修复提交）
- marker: `BROKER-FETCH-HTTP400-DONE`
- 隔离目录: `/work/bridge-broker400-266444e6`；会话 tmp: `/tmp/broker400-266444e6`

## Gate0（执行前正面核）

| 检查 | 取证 | 结论 |
|---|---|---|
| 主机/时间 | hostname `54e7c1bc8ccd`（12 位 hex 仅记录，不单独证明沙箱）；`2026-12-22T12:51Z` | PASS |
| `/work` + 目标仓 | `/work` 存在且可用约 106G；`/work/bridge` 是 git 顶层（`5460d01`，shallow，仅作为来源，不在其内写入） | PASS |
| remote / insteadOf | remote 与 `insteadOf` 将 GitHub HTTPS/SSH、CNB rewrite 到 `https://code.stickland.top/v1/cred/v1/git/git/...` broker；`ls-remote` 首次 522 重试成功（`beta=358e4f79...`，`main=5460d01`） | PASS |
| 磁盘 | `df` `/work` Avail 约 106G，`>= 20G` | PASS |
| 共享 checkout | 使用独立 clone `/work/bridge-broker400-266444e6`（`--depth=200 --single-branch --branch beta`），未在共享 checkout 提交/写入 | 已隔离 |

未读取、未记录、未回显任何凭据值；全程只走 capability broker。检查到本环境 `credential.helper=!cred-git-helper`、git 2.43.0、未设置 `http.version`（客户端默认 HTTP/2）。

## 现象与证据

任务证据指向 7945 merge-oa push 遇 broker transient 502 / 默认 HTTP400，加 `-c http.version=HTTP/1.1` 可绕过；7894 删支遇 broker 502。仓库内未找到 7945 merge-oa 的原始报告，以下三份同现象证据等价覆盖：

- `reports/sched-telemetry-policy-20261220.md`：普通 push 报
  `error: RPC failed; HTTP 400 curl 22` +
  `send-pack: unexpected disconnect while reading sideband packet`；
  broker 原文 `{"code":"bad-request","entry":"git/github","hint":"empty receive-pack command list","op":"push","scope":""}`；
  Git 2.43 remote-curl 在 POST receive-pack 前发 4 字节空命令探针 `0000`；**HTTP/1.1 与 HTTP/2 均复现**，`ls-remote`/GET 正常；绕过方式为同凭据 helper 的认证 stateless `git-receive-pack` POST。
- `reports/executor-docs-visibility-20261216.md:130-195`：请求体超过默认 `http.postBuffer`（1 MiB）触发 `probe_rpc` 的 `0000`。
- `docs/cred-broker-cnb-20261216.md:162-166`：shallow clone 推送首 POST body `0000`、`Content-Length: 4` 被拒 400。
- `reports/acp-envpairs-test-isolation-20261222.md:109`：推送期 502/524/520 三次重试后成功 `PUSH_3_RC=0`；说明瞬时失败需要分类重试。

结论：`-c http.version=HTTP/1.1` 只是副作用绕过，并非根因；根因是 broker `parsePushCommands` 把 flush-only 探针当成空命令表 push 返回 400 `empty receive-pack command list`。

## 失败复现（修前，确切输出）

1. broker 空探针 + 大 pack push（真实 `git` + 真实 `git-http-backend` 上游）：

```bash
go test ./internal/credbroker -run 'TestE2EReceivePackFlushProbeIsAcceptedWithoutAudit|TestE2EPushAboveDefaultPostBuffer' -count=1 -v
```

修前 `RELAY_RC=1`：

```text
=== RUN   TestE2EReceivePackFlushProbeIsAcceptedWithoutAudit
    gitrelay_test.go:416: flush-only receive-pack probe: status=400 body={"code":"bad-request","entry":"git/test","hint":"empty receive-pack command list","op":"push","scope":""}
--- FAIL: TestE2EReceivePackFlushProbeIsAcceptedWithoutAudit (0.60s)
=== RUN   TestE2EPushAboveDefaultPostBuffer
    gitrelay_test.go:441: large push above default http.postBuffer failed: exit status 1
        error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400
        send-pack: unexpected disconnect while reading sideband packet
        fatal: the remote end hung up unexpectedly
--- FAIL: TestE2EPushAboveDefaultPostBuffer (3.68s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/credbroker	4.394s
```

2. 删支瞬时 502（先仅加入分类 helper、未接重试时，行为夹具仍红）：

```bash
go test ./internal/branchcleanup -run 'TestCleanupRetriesTransientHTTP502OnceAfterTipCheck|TestCleanupTransientFailureClassification|TestCleanupTransientRetryStopsWhenTipChanged' -count=1 -v
```

修前 `CLEANUP_PRE_RC=1`：`Status:delete-failed ... DenialCode:delete-failed`（未重试）；tip 变更场景 `calls = 5, want 6`。随后实现重试转绿。

## 修复

- `internal/credbroker/gitrelay.go`：`handleReceivePack` 在 `readPushBody` 后、`parsePushCommands` 前识别 body 恰为 `0000` 的 flush-only 探针，返回 `200` + `application/x-git-receive-pack-result` 空结果，不转发上游、不写 push 审计、不伪造审计事件；真实命令表与畸形 pkt-line 仍走原校验/拒绝。
- `internal/branchcleanup/branchcleanup.go`：
  - 新增 `isTransientDeleteFailure`：5xx/520/522/524/429、transport 断流（`send-pack: unexpected disconnect`、`RPC failed; curl <18/28/52/55/56/92>`）判瞬时；显式 4xx（400/403 等）、`protected-ref`、pkt-line protocol error 判确定性失败，**不重试**。
  - delete 失败且为瞬时后，先 `ls-remote` 复核源支实时 tip：已不存在则直接记 `deleted/verified-absent`（不重试）；tip 未变才等待一次有界 `transientRetryBackoff`（默认 1s，测试置 0）后**一次**重试 `push <remote> --delete <ref>`（无 `--force`/`-f`/`+`）；tip 变化直接终止不重试，保留失败证据。
- 测试：`internal/credbroker/gitrelay_test.go` 新增 flush 探针与 >1 MiB 不可压 pack push 夹具；`internal/branchcleanup/branchcleanup_test.go` 新增 502 一次重试、502 后远端已删、仅重试一次、tip 变化停止、分类矩阵夹具。

## 验收（确切命令 + rc 原文）

| 检查 | 命令 | 结果 |
|---|---|---|
| broker 定向（修后） | `go test ./internal/credbroker -run 'TestE2EReceivePackFlushProbeIsAcceptedWithoutAudit\|TestE2EPushAboveDefaultPostBuffer' -count=1 -v` | `RELAY_POST_RC=0`；两项 PASS；`ok github.com/stickland1101/bridge/internal/credbroker 6.483s` |
| broker 全包 | `go test ./internal/credbroker -count=1 -timeout 360s` | `CREDBROKER_RC=0`；`ok github.com/stickland1101/bridge/internal/credbroker 248.857s` |
| 删支定向（修后） | `go test ./internal/branchcleanup -run 'TestCleanup(RetriesTransientHTTP502OnceAfterTipCheck\|Transient502ButRemoteAbsentIsVerifiedDeleted\|RetriesTransientHTTP502OnlyOnce\|TransientRetryStopsWhenTipChanged\|TransientFailureClassification)' -count=1 -v` | rc=0；5 项 PASS；`ok ... 0.008s` |
| 删支全包（最终） | `go test ./internal/branchcleanup -count=1 -timeout 150s` | `BRANCHCLEANUP_FINAL_RC=0`；`ok github.com/stickland1101/bridge/internal/branchcleanup 3.001s` |
| 相关包 | `go test ./internal/credtools ./cmd/acp-remote -count=1 -timeout 360s` | 组合 `rc=1`；`internal/credtools` `ok ... 98.156s`；`cmd/acp-remote` 仅 `TestSetupIOTransformIgnoresPromptContainingSessionNew` 超时失败（`mcp_ready_test.go:713 input did not contain "\"session/prompt\"" within 2s: ""`，与本次改动无关的时序 flaky）；单独重跑 `go test ./cmd/acp-remote -run '^TestSetupIOTransformIgnoresPromptContainingSessionNew$' -count=1 -v` rc=0 PASS |
| 静态检查 | `go vet ./internal/credbroker ./internal/branchcleanup` | `VET_RC=0` |

## 冒烟节

模块：`internal/credbroker`（真实 `cred-broker` 进程 + 真实 `git-http-backend` 上游 + 真实 `git` CLI；不是仅 unit/build）。隔离脚本与日志在 `/tmp/broker400-266444e6/smoke/`、`/tmp/broker400-266444e6/smoke-broker.out`（临时产物，不入库；不含 token）。

| 步骤 | 确切命令（脱敏） | rc / 结果原文 |
|---|---|---|
| 构建 | `go build -o /tmp/broker400-266444e6/bin/cred-broker ./cmd/cred-broker` / `go build -o .../bin/bridge ./cmd/bridge` | `BUILD_RC=0`；`BRIDGE_REBUILD_RC=0` |
| 启动 broker | `SMOKE_UPSTREAM_TOKEN=<dummy> cred-broker -config .../smoke/broker/config.json` 后 `curl /healthz` | `BROKER_START_RC=0` |
| 签发能力 | `curl --unix-socket .../admin.sock -X POST http://localhost/v1/capability --data @req.json`（输出不落到报告/日志） | `CAP_ISSUE_RC=0` |
| clone/fetch | `git -c http.extraHeader=Authorization: Bearer <redacted> clone <broker-url> work` | `CLONE_RC=0` |
| 大 pack push（默认 http 版本，2 MiB 随机不可压） | 同凭据 `git push -q origin HEAD:refs/heads/fix/large-smoke` | `LARGE_PUSH_RC=0`；`LARGE_PUSH_TIP_RC=0`；`LARGE_SIZE=2097152` |
| shallow 推送 | `git clone --depth=1 <broker-url> shallow` 后新建分支 push | `SHALLOW_CLONE_RC=0`；`SHALLOW_PUSH_RC=0`；`SHALLOW_PUSH_TIP_RC=0` |
| promisor fetch | `git clone --filter=blob:none --no-checkout <broker-url> partial` 后 `git checkout HEAD` | `PARTIAL_CLONE_RC=0`；`PROMISOR_CHECKOUT_RC=0`；`PROMISOR_FILE_RC=0` |
| 空探针 HTTP | `curl -X POST ... --data '0000' <broker-url>/git-receive-pack` | `FLUSH_PROBE_HTTP=200`；`PROBE_AUDIT_DELTA=0` |
| 进程日志 | 上游请求计数 / broker 日志 | `BROKER_UPSTREAM_REQUESTS=16`；`BROKER_LOG_ERRORS=0` |

模块：`internal/branchcleanup` + `cmd/bridge`（真实编译 `bridge` CLI，对真实本地 HTTP smart-HTTP 上游执行 `branch cleanup`，服务器对首个 `git-receive-pack` POST 注入 502，第二次放行；日志 `/tmp/broker400-266444e6/smoke-branch-cleanup.out`）。

| 步骤 | 确切命令（脱敏） | rc / 结果原文 |
|---|---|---|
| CLI 删支重试 | `bridge branch cleanup -dir .../work -remote origin -source fix/topic -merged-into beta -json`（首 POST 注入 502） | `BRANCH_CLEANUP_RC=0`；`CLEANUP_STATUS=deleted OK=True DELETED=True VERIFIED_ABSENT=True DENIAL=None`；`CLEANUP_MARKER=BRANCH-DELETE-VERIFIED refs/heads/fix/topic` |
| 重试证据 | 上游请求日志 / 远端复核 | `RECEIVE_PACK_POSTS=2`；`REMOTE_BRANCH_STILL_EXISTS=0`；`FAIL_INJECTED=1` |

## 登记面清单节

| 面 | 结果 | 说明 |
|---|---|---|
| 环境变量 | 无新增、无默认值变化 | 未改 `BRIDGE_*` env 解析；测试/冒烟未读取或打印凭据值。 |
| registry / 文档 / schema | 无代码面变化 | 未改 lifecycle registry、DDL/迁移、双写、配置 schema；本报告为唯一新增 `reports/` 文件。 |
| HTTP 协议面 | 行为变更 | `POST /v1/git/.../git-receive-pack` body 恰为 `0000`：由 400 `empty receive-pack command list` 改为 200 空 receive-pack result；不发上游、不写 push 审计。非空畸形 body 仍拒绝。 |
| CLI / 库行为面 | 行为变更 | `branch cleanup` 在 delete 遇瞬时 5xx/断流时增加一次有界重试；重试前必须 `ls-remote` 确认 tip 未变；绝不 force；确定性 4xx/403/protocol 不重试。 |
| 权限/凭据面 | 无变化 | capability token 校验、ref allow/delete 策略、upstream secret 注入路径均未改动；未新增日志输出凭据。 |
| 冲突面 | 无重叠 | 改动仅 `internal/credbroker/gitrelay.go`、`internal/credbroker/gitrelay_test.go`、`internal/branchcleanup/branchcleanup.go`、`internal/branchcleanup/branchcleanup_test.go`，加本报告；未触碰共享 checkout/其他 lane 分支。 |
| 部署面 | **待部署** | 生产 broker 镜像此前记录为 `sha-37f345c-git`，落后于 beta；代码合入后仍需 redeploy 才能让本修复对现网 7945/7894 生效。 |

## 新问题节

1. **生产 broker 镜像部署缺口（非本支代码阻塞）**
   - 现象：既有 `reports/cred-broker-promisor-400-20261216.md` 记录生产镜像 `sha-37f345c-git` 落后，缺 `b1a91f1`/`4ea47bc` gzip 修复；本次新增的 flush 探针修复合入后同样需要重新部署。
   - 证据：上述报告与 `scripts/repro-broker-promisor-400.sh`；本环境无法直接操作生产部署，只验证了源码/二进制路径。
   - 影响：代码已修但未部署时，现网大 pack/shallow push 的 HTTP400 与删支 502 行为不会立即改变。
   - 建议 executor/运维：合入 beta 后按既有发布流程构建并部署 broker 镜像，部署后运行 canary gate 与默认 HTTP 版本的 `0000` 探针/大 pack push 复核；在部署前不要宣称现网已修复。
2. **`cmd/acp-remote` 全包单测时序 flaky**
   - 现象：`TestSetupIOTransformIgnoresPromptContainingSessionNew` 在重负载全包运行中 2s 等待超时（`mcp_ready_test.go:713`），单独运行通过。
   - 证据：`/tmp/broker400-266444e6/test-credtools-acp-remote.out` 第 787 行失败，`/tmp/broker400-266444e6/test-acp-flaky1.out` 单独 PASS。
   - 影响：与本支改动无关，但会造成相关包组合测试偶发 rc=1。
   - 建议 executor/后续 lane：评估该测试等待窗口是否应放大或显式同步；本支未改 `cmd/acp-remote`。
3. **7945 merge-oa 原始报告缺失**：本仓库未检索到对应原始报告；已用三份同 `empty receive-pack command list` 证据覆盖，若 7945 有额外上游/仓库差异需在部署后单独复核。

## 结算

- 仅推送 `fix/broker-fetch-http400-20261222`；未合 `beta`/`main`，未部署，未删分支。
- code commit `452f48f6`（测试+修复）；本报告随后提交。
- marker：`BROKER-FETCH-HTTP400-DONE`；已结算待合（合并后才算完成）。
