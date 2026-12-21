# Bridge 集成批 B（20261218）

- 分支：`fix/integrate-bridge-batch-b-20261218`（仅推此集成支；不推 `beta`/`main`）
- Marker：`INTEGRATE-BRIDGE-BATCH-B-DONE`
- Trace：`9bb05f8e`
- 基线：`origin/main` = `4c29f4071923f937ac4be9c7ca7b4feb0636055c`

## Gate0

- `hostname` = `503e82045e6c`（12 位 hex 不单独作为沙箱证明；已配合隔离 clone 实证）。
- `/work` 存在；隔离目录 `/work/bridge-integrate-bridge-batch-b-20261218` 已从 broker rewrite 克隆成功。
- `df -h /work`：overlay 108G，107G 可用（> 20G）。
- `git config --global --get-regexp '^url\.'`：存在 GitHub→`https://code.stickland.top/v1/cred/v1/git/git/github/`（及 cnb）insteadOf rewrite。
- `credential.helper` 存在（仅核对有无，未打印凭据值）。
- 会话专属 `TMPDIR=/tmp/lane-integrate-bridge-batch-b-20261218`（已创建并 export）。

## 逐支合入状态（按指定顺序，全部 `--no-ff`）

| 源支 | 源头（合入前独立核对） | 合入结果 | 合并提交 |
|---|---|---|---|
| `fix/relay-lease-register-reject-20261218` | `5f80401fdb4490ea86db07540eedaf7f23735dce` | 成功，无冲突 | `7dc624ecaf7711d836d068d9f0e8ff1dc031d19d` |
| `fix/merge-delete-branch-20261218` | `0cebd9f7ec8b03592dc55b8d9548adfb573c2fd8` | 成功，无冲突 | `678d4cca9e1e46ba15f13765a71cac22a4d815d3` |
| `fix/dash-colab-overview-20261218` | `43d800bdd56d465dd879b47f4fc6463a3e5a47df` | 成功，无冲突 | `9dde47d4f0e95bc048a2e537fe4bb57b74da6beb` |
| `feat/deploy-manifest-split-a-20261218` | `2f8c7127c6ba64217a15fac43b28e85a4fd01d6c` | 成功，无冲突 | `4aeff1659742412771074dcc909947f7111eb780` |
| `feat/deploy-manifest-split-b-20261218` | `7d0829531a13b04d02c8d78b9949a537622e826e` | 成功，无冲突（堆叠在 split-a 上） | `2cde6f886b03cd7e2f8332d81fecb4c6404b43dc` |

- 未跳过任何分支；未删除任何源分支；未推 `beta`/`main`；未部署/重启。

## UNKNOWN 语义（manifest split-a/b）

- split-a `deploy/deploy-manifest.py` 对缺件输出 `UNKNOWN`，`overall_status()` 判 `UNKNOWN`；split-b
  `deploy/manifest_compare.py` 将缺失/`UNKNOWN`/非法 sha256 判 `UNKNOWN`（exit 2，FAIL 优先 exit 1）。
- 本批未包含 `feat/deploy-manifest-schema-20261217`；split-a 报告的已知跨分支契约提醒仍然成立：
  后续合入 schema/precheck/编排时须允许不完整 manifest 的 `UNKNOWN` 并可判 `UNKNOWN`，不得被
  `validateComponent` 的 `sha256Re` 直接拒绝。本集成批未发现 a/b 之间新的 UNKNOWN 语义冲突。

## 验收（先失败，后通过）

### FAIL_TO_PASS（基线上复跑，原文脱敏节选）

在 `origin/main` 临时 worktree 上仅放入各支测试文件后复跑：

```text
# relay
internal/relay/relay_lease_register_reject_test.go:15:12: undefined: leaseRejectLogWindow
internal/relay/relay_lease_register_reject_test.go:45:14: rs.leaseRejectLog undefined (type *Server has no field or method leaseRejectLog)
FAIL github.com/stickland1101/bridge/internal/relay [build failed]  (exit 1)

# branchcleanup
internal/branchcleanup/branchcleanup_test.go:444:63: res.IntegrationTip undefined (type Result has no field or method IntegrationTip)
FAIL github.com/stickland1101/bridge/internal/branchcleanup [build failed]  (exit 1)

# cmd/bridge
--- FAIL: TestBranchCleanupCLIErrorJSONKeepsExplicitMarker (0.00s)
    branch_test.go:95: json error must expose report_marker, got {Status:error OK:false Error:git ls-remote preflight failed: chdir /nonexistent: no such file or directory ReportMarker:}
FAIL github.com/stickland1101/bridge/cmd/bridge  (exit 1)

# deploy split-a
FileNotFoundError: [Errno 2] No such file or directory: '.../deploy/deploy-manifest.py'  (exit 1)

# deploy split-b
FileNotFoundError: [Errno 2] No such file or directory: '.../deploy/manifest_compare.py'  (exit 1)
```

说明：`fix/dash-colab-overview-20261218` 仅新增回归测试，基线上该测试已通过（`ok internal/dash`，
非 FAIL_TO_PASS 型缺陷修复支），记录为回归基线通过。

### PASS_TO_PASS / 集成后测试（全绿）

```text
$ python3 -m py_compile deploy/deploy-manifest.py deploy/manifest_compare.py deploy/test_deploy_manifest.py deploy/test_manifest_compare.py
EXIT=0

$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py -v
Ran 22 tests in 3.831s
OK  (exit 0)

$ go test -count=1 -timeout 60s ./internal/relay
ok github.com/stickland1101/bridge/internal/relay 2.658s  (exit 0)

$ go test -count=1 -timeout 60s ./internal/branchcleanup
ok github.com/stickland1101/bridge/internal/branchcleanup 2.523s  (exit 0)

$ go test -count=1 -timeout 60s ./cmd/bridge
ok github.com/stickland1101/bridge/cmd/bridge 32.095s  (exit 0)

$ go test -count=1 -timeout 60s ./internal/dash
ok github.com/stickland1101/bridge/internal/dash 13.127s  (exit 0)
```

- 自写自测：本批未新增自写测试，仅复跑各源支自带测试与基线对照；按任务约定自写自测最高 C，
  此处 PASS 证据来自分支自带测试套件。

## 推送与远端核对

- 仅推送集成支 `fix/integrate-bridge-batch-b-20261218`；推送后以 broker `ls-remote` 核对本支及五支源头，
  最终 head 与源支保留证据见最终结算回执。
- 未推 `beta`/`main`，未删除源支。

## 新问题

无本批新增阻塞问题。已知非本批新增提醒：`origin/feat/deploy-manifest-schema-20261217`
的 schema 校验会拒绝 `UNKNOWN`，后续同族合流时需按上文允许不完整 manifest 判 `UNKNOWN`。
