# gugu Ask + 沙箱防线借用（bridge 分支专用）

- 基线：`origin/main` @ `438977d5eae94d398ea0163149cf7297c03f02ac`（任务给定 438977d，逐字一致）。
- 分支：`fix/gugu-ask-sandbox-20261211`（Gate0 时 `ls-remote` 无此分支，本轮新建）。
- 范围：只改 bridge 仓代码；未合 main、未推 main、未部署、未重启 relay、未改控制面 live 配置。

## Gate0（零写通过后才开工）

| 项 | 实测 |
| --- | --- |
| 主机隔离 | `hostname` = `3d208985b378`（非控制面 `hcss-ecs-47d5`）；不把 12 位 hex 主机名单独当沙箱证明，另核 `/work` 存在且本轮目录隔离 |
| 工作目录 | `/work/bridge-gugu-c/bridge`；临时目录 `/tmp/lane-01a264a0-9c3c-7551-b9c6-2f1c39947a81/`（会话 id 派生，未写 `/tmp` 根） |
| 磁盘 | `df -h /work`：overlay 108G，used 5.0G，avail 103G（>20G） |
| 凭据 | 只用 `git -c credential.helper='store --file=/work/gitcred-stage/.git-credentials'`；未用 `/work/credstage`，未打印/入库凭据明文 |
| 远端前提 | `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/fix/gugu-ask-sandbox-20261211` → `438977d5… refs/heads/main`，目标分支不存在 |
| 取仓 | `git clone --filter=tree:0 --branch main <显式远端> /work/bridge-gugu-c/bridge`，再建本分支；无 `--no-filter`、无 `--unshallow`、无 `--find-object`、无批量 blob 比对 |
| Go 工具链 | 系统 PATH 无 go；Go 1.27.0 下载/解压在会话 `/tmp/lane-…/go`，GOPATH/GOCACHE 同目录，未写系统路径 |

## 改动

### 1. 统一 Ask 记录（`internal/dispatch/ledger.go`）

- 新增 `KindAsk` / `KindAskClosed` 两种事件；所有“等人/等授权”只通过 `AskRecord` + `OpenAsk`/`CloseAsk`/`ReadAsks` 记录，append-only，关闭不删原行。
- `AskRecord` 必填：ask_id、dispatch_id（可选）、requester（谁在等）、wait_for（等什么）、source + source_kind（哪条任务书/规则）、timeout_ms（必须 >0）、withdraw_path（撤回路径）。缺项 `Validate()` 直接失败并逐项列出。
- `CloseAsk` 校验撤回/超时路径必须与声明的 `withdraw_path` 一致；`resolved` 也需显式 action，旁路撤回不写成功行。
- `CapabilityCheck.Verify()` 对“后端没返回 capability / 凭据没配好 / 预算未知”返回结构化显式失败：unknown 或 unauthorized，错误带 field 与 source，绝不输出“无待办/全部通过”。
- `AuthorityCheck.Verify()` 拒绝无权威来源、旧值顶替、未核实空成功/空列表；只有 `EmptyVerified=true` 才允许空结果。

### 2. relay 沙箱 fail-closed（`internal/relay/` + `deploy/codeg-mcp-relay.py`）

- `Declaration.CheckTool/CheckDomain/CheckArguments`：lane 的 tools[]/domains[] 白名单以声明为准；未声明工具/域名返回 `sandbox-denied`，错误含 `code`、`field=tools[]|domains[]`、值、`declaration source`，可定位到缺哪条声明。
- `CredentialFingerprint` / `VerifyStagedCredential` / `CredentialGuard.Use()`：对账“同意的指纹 vs 装进去的指纹”和来源，换内容或换源都返回 `credential-fingerprint-mismatch` 并拒用；错误信息只含哈希，不含明文。
- `LaneRegistry` + `ToolPolicy`：blocked-tools 变成按工具单项开关（`Revoke`/`Restore`/`SetTool`）；收权只改一项，`DowngradeUsing` 把所有在飞 lane 原地置 `BLOCKED` 并写原因，会话记录不删、不可重新 Open 绕过。
- Python relay 同步实现上述声明白名单、凭据指纹对账、单项收权与 lane 降级；声明文件读不到/解析失败也拒绝，不静默全放行。legacy `CODEG_MCP_RELAY_BLOCKED_TOOLS` 语义保留（未配置声明时逐字兼容）。

## 判据与证据

| 判据 | 证据 |
| --- | --- |
| 未声明工具被拒且能定位缺哪条声明 | `TestDeclarationRejectsUndeclaredToolWithLocation`；探针 `undeclared-tool-denied` / `undeclared-tool-locator`（错误含 `tool-not-declared`, `tools[]`, `workspace_bash`, 声明路径） |
| 凭据被换后拒用 | `TestStagedCredentialFingerprintMismatchRejectsUse`；探针 `credential-after-swap-rejected` / `swapped-credential-denies-use` |
| 单项收权不影响其他工具；在飞 lane 原地降级且记录保留 | `TestRevokeSingleToolDowngradesInflightLanesOnly`；探针 `single-revoke-downgrade`, `other-lane-untouched`, `session-record-preserved`, `other-tool-still-allowed` |
| Ask 字段完整 | `TestAskRecordFieldsCompleteAndPersisted` / `TestAskRecordIncompleteFailsClosed` |
| 能力缺失显式失败 | `TestCapabilityMissingExplicitFailure` / `TestAuthorityEmptyAndStaleNeverBecomeSuccess` |

## 校验结果（本轮实跑）

```text
gofmt -l internal/dispatch/ledger.go internal/dispatch/ask_test.go \
      internal/relay/policy.go internal/relay/policy_test.go   # 空输出
go vet ./internal/dispatch/... ./internal/relay/...           # VET-OK
go test -count=1 ./internal/dispatch/... ./internal/relay/...
ok  github.com/stickland1101/bridge/internal/dispatch  0.074s
ok  github.com/stickland1101/bridge/internal/relay     0.477s
python3 deploy/test_codeg_mcp_relay_filter.py           # FAILS: []
python3 deploy/test_codeg_mcp_relay_sandbox.py          # FAILS: []
```
