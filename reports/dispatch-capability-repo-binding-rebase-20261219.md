# dispatch capability repo binding 语义 rebase 到 beta — 2026-12-19

- Lane：`lane-dispatch-capability-repo-binding-rebase-20261219`
- 分支：`fix/dispatch-capability-repo-binding-rebase-20261219`
- Marker：`CAP-REPO-BINDING-REBASE-DONE`
- 合入目标：`beta`（本次父基线 `a2abe93a5c522a1b676f9022c884cc1c831a1227`；未合入、未推送 beta/main）
- 代码提交：`60b2e98cb0931d81288e871c9baa4b778eed886b`
- 隔离工作区：`/tmp/lane-dispatch-capability-repo-binding-rebase-20261219/bridge-recover`（非共享 `/work/bridge`）
- 状态：**只推自己的分支；未合 beta/main、未部署、未重启生产**

## 1. Gate0

- `hostname` = `8694f5a398ed`（非控制面主机 `hcss-ecs-47d5`）。
- `/work` 存在；`/work/bridge/.git` 有效，工作树为 `main` @ `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`。
- 共享 checkout 未改动（`git status` 仅有原有未跟踪 `.pi/mcp.json`）。
- origin 为 `https://code.stickland.top/.../stickland1101/bridge.git`；`url.*.insteadOf` 已将 `https://github.com/` 与 `git@github.com:` 重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`；`credential.helper=!cred-git-helper`。
- `df -h /work /tmp`：可用约 105G（≥20G）。
- 隔离 clone 从上述 broker origin 重建；首次隔离目录因会话迁移丢失，见第 6 节。

## 2. 合前拓扑与吸收核对（merge-before verification）

执行于隔离 clone：

```text
merge-base(beta, fix/dispatch-capability-repo-binding-20261218@228772b) = ade3cffa8e4e191ea25b736b383d4dd1fb8b04c9
228772b is ancestor of beta? no
44a0499 is ancestor of beta? no
86f07df is ancestor of beta? yes        # beta 已吸收该分支的 cherry-pick/等价改动
source report blob == beta report blob? yes (3dff46862bc2840481b8227855b9e02eb474c6a4)
merge-base(origin/beta@a2abe93, HEAD) = a2abe93a5c522a1b676f9022c884cc1c831a1227
HEAD^ = a2abe93a5c522a1b676f9022c884cc1c831a1227
```

结论：目标源支 tip `228772b` 不是当前 beta 的祖先，但 beta 已经通过 `86f07df`
吸收了核心 probe/repo-binding 语义与报告；本次不改写/不重复合入历史，只把源支语义
干净落在当前 beta 上。`cred_dispatch.go`、`cred_repo_probe_smoke_test.go`、
`dispatch_cwd_gate_test.go` 及源报告与 beta/本分支一致；`main.go`/`migrate.go`
保留当前 beta 的后续演进（probe 接线与 `takeRepoProbeFailure`/`hasRepoProbeFailure`
调用点仍在，见下）。

## 3. 冲突消解理由（file:line）

本分支父提交为 `a2abe93`，最终代码差异仅涉及 3 个生产文件 + 1 个回归测试 + 1 个验收脚本。

1. **`cmd/acp-remote/cred_repo_probe.go:29,32-44,381-398`（删除 beta 重复兼容层，回到源支语义）**
   - beta 的 `86f07df` 在 probe 文件里额外放了 `clipRunes`、lane/ext 正则和
     `noteRepoProbeBlocked`，实际调用 `laneinbox.NotifyBlocked`。该 writer 在
     `internal/laneinbox/writer.go:123` 硬编码 `marker=SILENT-LENGTH-END-TURN-BLOCKED`，
     且 payload 没有 `error_code`；probe 失败事件虽然写了，但监督侧拿到的是通用
     silent-length marker，不是结构化 `dispatch_repo_probe_failed_blocked`。
   - 恢复源支的 `r.surfaceFatalExhausted(code, backend, msg, false)`
     （`cred_repo_probe.go:387`）与 `r.noteMigrationBlocked(code, detailForInbox, msg)`
     （`:397`），删除重复 helper/import。失败终局仍为
     `error_code=dispatch_repo_probe_failed`、`stop_reason=dispatch_repo_probe_failed_blocked`，
     JSON-RPC error frame / `tasks.jsonl` / lane-inbox 一致。
2. **`cmd/acp-remote/fatal.go:62-73`（删除 beta 平行 helper）**
   - 删除 beta 新增的 `surfaceFatalBlocked`；既有
     `surfaceFatalExhausted(..., recoverable=false)` 已精确产生
     `stop_reason=code+"_blocked"`，无需第二套 fatal helper。
3. **`cmd/acp-remote/migrate_inbox.go:38-44,61-69`（`clipRunes` 回到源支位置）**
   - `clipRunes` 是 `noteMigrationBlocked` 的共用截断函数，放回 `migrate_inbox.go`；
     `writeLaneBlocked` 写入 `marker=code+"_blocked"` 和 `error_code=code`，这正是
     `dispatch_repo_probe_failed_blocked` / `dispatch_repo_probe_failed` 的结构化事件源。
4. **`cmd/acp-remote/main.go:3297-3320,4090-4094`（保留 beta 演进，不改）**
   - deferred 与普通会话返回后消费 `takeRepoProbeFailure()`，以及 `OnWelcome`
     的 `verifyDispatchRepoAccess` 均已在当前 beta 中；本分支未回退 beta 的新逻辑。
5. **`cmd/acp-remote/migrate.go:830,1225-1227,1685-1704,1894-1897`（保留 beta 演进，不改）**
   - 迁移 replacement handle 后 `armDispatchRepoProbe`、迁移失败消费
     `takeRepoProbeFailure`、用 `hasRepoProbeFailure` 中止 load-retry 阶梯、新会话
     `OnWelcome` 探测都在当前 beta 中保持原样。
6. **`cmd/acp-remote/cred_repo_probe_test.go:265-290` 与
   `scripts/fail-to-pass-dispatch-capability-repo-binding-rebase.sh:1-70`**
   - 回归测试从“只要存在 blocked 文件/日志”强化为断言结构化 lane-inbox payload：
     `marker=dispatch_repo_probe_failed_blocked`、`error_code=dispatch_repo_probe_failed`、
     `kind=blocked`、非空 trace、且不泄漏 capability token。
   - FAIL_TO_PASS 脚本在旧 beta 上用 overlay 注入同一强化断言，先证红；在本分支上
     直接跑已提交的强化测试证绿。

## 4. FAIL_TO_PASS（先红后绿，真实输出脱敏）

脚本：`scripts/fail-to-pass-dispatch-capability-repo-binding-rebase.sh <repo>`。
先在 `origin/beta@a2abe93` 的隔离 detached worktree 运行（overlay 只替换测试断言）：

```text
=== F2P ON CURRENT BETA (expect FAIL) ===
=== RUN   TestDispatchRepoProbeFailureMarksBlocked
...
    cred_repo_probe_test.go:280: lane-inbox marker=SILENT-LENGTH-END-TURN-BLOCKED want dispatch_repo_probe_failed_blocked payload={"v":1,"lane_id":"lane-repo-probe-test","external_id":"trace-probe","seq":1,"kind":"blocked","marker":"SILENT-LENGTH-END-TURN-BLOCKED","summary":"dispatch_repo_probe_failed: 派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: repo=stickland1101/colab-lab.git backend=lease-probe lease=lease-probe status=403 denial=repo-not-allowed hint=\"capability is bound to another repository\" ...","trace":"repo=stickland1101/colab-lab.git status=403 ...","branch":"","commit":"","ts":"2026-12-18T21:37:47Z",...}
--- FAIL: TestDispatchRepoProbeFailureMarksBlocked (0.22s)
FAIL
FAIL    github.com/stickland1101/bridge/cmd/acp-remote  0.239s
beta_rc=1
```

再在本分支运行同一脚本（使用已提交强化测试）：

```text
=== F2P ON BRANCH (expect PASS) ===
[acp-remote] trace=trace-probe SESSION-END error_code=dispatch_repo_probe_failed exit=1 stderr=
--- PASS: TestDispatchRepoProbeFailureMarksBlocked (0.66s)
PASS
ok      github.com/stickland1101/bridge/cmd/acp-remote  0.736s
branch_rc=0
```

## 5. PASS_TO_PASS（真跑，全部 PASS）

| 覆盖形态 | 命令 | 结果 |
|---|---|---|
| 四仓 exact repo + 读写 + 跨仓拒绝 | `go test ./internal/credbroker -run 'TestExactRepoFourRepoLeaseReadWriteE2E\|TestDispatchMergeGrantIssueAndAuthorize\|TestE2EDispatchMergeGrant\|TestLeaseDerive' -count=1 -v` | `ok internal/credbroker 2.866s`；四仓 E2E / merge grant / 全部 LeaseDerive 子项 PASS |
| acp-remote 四仓绑定 / 跨仓拒绝 / 租约令牌选择 | `go test ./cmd/acp-remote -run 'TestIssueDispatchFourReposBindTheirOwnLease\|TestIssueDispatchCrossRepoLeaseRejected\|TestRepoFromRemoteURL\|TestLeaseTokenFileForRepo\|TestParseFolderRepoMap' -count=1 -v` | `ok cmd/acp-remote 0.387s`；全部 PASS |
| spawn / cred gate / spawn refusal | `go test ./internal/server -run 'TestHandleExecCredGateRejectsFailClosed\|TestHandleExecCredGateInjectsSevenPerLaneKeys\|TestCredSpawnUsesEffectiveGitConfig\|TestCredSpawnRefusalIsNotBusyOrOrdinaryStartFailure' -count=1 -v` | `ok internal/server 1.745s`；全部 PASS |
| spawn 失败阶梯（acp-remote） | `go test ./cmd/acp-remote -run 'TestCredRefreshFailureStepsToNextLease\|TestCredRefreshFailureTerminalNoLocalFallback\|TestCapabilityFailureTerminalNoLocalFallback\|TestCredFailureInDeferredModeRequeues\|TestSurfaceFatalDrainSkipsAnsweredIDs' -count=1 -v` | `ok cmd/acp-remote 0.103s`；全部 PASS |
| lane_notify / inbox Python 形态 | `python3 deploy/test_lane_notify_inbox.py` | `Ran 14 tests in 0.527s` / `OK`（三事件 dispatch+dedupe、gap、tamper done blocked 等） |
| laneinbox Go 回归 | `go test ./internal/laneinbox -count=1 -v` | `ok internal/laneinbox 0.079s`；全部 PASS |
| 修改包全量 | `go test ./cmd/acp-remote -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 93.408s` |
| 静态检查 | `go vet ./cmd/acp-remote/...`；`gofmt -l ...`；`git diff --check` | 均 rc=0 / 输出为空 |

## 6. Smoke（真实二进制，非 unit/build/vet）

构建产物（隔离 `/tmp/lane-dispatch-capability-repo-binding-rebase-20261219/smoke/`）：

```text
go build -o $SM/cred-broker ./cmd/cred-broker
go build -o $SM/acp-remote ./cmd/acp-remote
-rwxr-xr-x 21308856 acp-remote
-rwxr-xr-x 18920989 cred-broker
```

1. **真实 broker 二进制 + 真实 probe 终局（修改模块 `cmd/acp-remote` 的 probe/fatal/lane-inbox 路径）**

```text
BRIDGE_SMOKE_BROKER_BIN=$SM/cred-broker \
  go test -v ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe$' -count=1
```

脱敏结果：

```text
=== RUN   TestSmokeRealBrokerRepoProbe
2026/12/18 21:41:44 cred-broker: data plane on 127.0.0.1:35747 (entries=1)
2026/12/18 21:41:44 cred-broker: admin plane on unix:/tmp/.../admin.sock (0600)
    cred_repo_probe_smoke_test.go:129: SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace ... repo=stickland1101/colab-lab.git ok=true status=200 ... dur=9ms
    cred_repo_probe_smoke_test.go:158: SMOKE-MISMATCH CRED-DISPATCH-PROBE ... ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" ... dur=7ms
        CRED-DISPATCH-PROBE-BLOCKED ... status=403 code=repo-not-allowed ...
--- PASS: TestSmokeRealBrokerRepoProbe (0.18s)
ok      github.com/stickland1101/bridge/cmd/acp-remote  0.204s
```

2. **编译后的 `acp-remote` 二进制启动/参数面冒烟**

```text
$SM/acp-remote -h                 -> rc=0，输出 69 行 Usage（含 -backend/-adapter/-config/-env 等）
$SM/acp-remote -trace smoke-bin-no-adapter -> rc=2，fail-closed 输出：
用法: acp-remote -backend NAME -adapter /remote/path [adapter args...] ...
```

冒烟未连接生产、未打印 capability/上游密钥；真实 broker smoke 显式断言成功/错绑
两类日志和 blocked 事件均不泄漏 token/upstream secret。

## 7. 新问题

1. **会话迁移造成隔离目录丢失一次（已恢复）**：网关错误/会话迁移后原隔离 clone
   `/tmp/lane-dispatch-capability-repo-binding-rebase-20261219/bridge` 无 `.git`；
   磁盘保留 `.bridge-preserve/d7181a16/work.patch`（3 文件生产改动，5041 bytes）。
   已在同 lane 新隔离 clone `bridge-recover` 中 `git apply` 重构，并重做测试/冒烟/
   F2P；无源码丢失。此前进度报告已及时落盘，但尚未 push 的测试/脚本改动需重做。
2. **`origin/beta` 在结算期间被其他 lane 推进**：开工/基线为 `a2abe93`，最终
   `ls-remote origin refs/heads/beta` 观察到 `a63ef3c`。按任务范围本分支仍以
   `a2abe93` 为父基线、不自行 merge/推送 beta；下一合批合入时请以实时 beta 为准。
3. 未发现本次语义改动引入的产品缺陷。

## 8. 推送与 ls-remote 自检

代码提交后、报告提交前执行：

```text
$ git ls-remote origin refs/heads/fix/dispatch-capability-repo-binding-rebase-20261219 refs/heads/beta refs/heads/main
a63ef3c077562f6ffa48a8d610a35296ac4c66f2    refs/heads/beta
60b2e98cb0931d81288e871c9baa4b778eed886b    refs/heads/fix/dispatch-capability-repo-binding-rebase-20261219
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a    refs/heads/main
```

仅推送 `fix/dispatch-capability-repo-binding-rebase-20261219`；`main` 保持
`7d80b3e`，`beta` 未被本分支修改。报告提交后最终远端分支头以结算消息中的
`ls-remote` 回执为准。

CAP-REPO-BINDING-REBASE-DONE
