# Bridge beta 合批 X

- Lane：`fix/merge-bridge-batch-x-20261218`
- Marker：`MERGE-BRIDGE-BATCH-X-DONE`
- 目标：基于 `beta=cbac788ec08af701b09f2839c0c9c724d8c7838f`（批 W 后账本头）逐个合入三支指定分支；冲突支跳过不强解，不 force、不推 `main`，`beta` 只 push 一次；合后复核 `beta` 新头与三支祖先，源支删除各试一次，403 如实回报不扩权。未部署、未重启生产。

## Gate0 与隔离环境

- `hostname=2eb2fddd80b3`：12 位 hex 不能单独证明沙箱；已正面核实 `/work` 存在、`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` -> `/work/bridge`），且 `url.*.insteadOf` 将 GitHub/CNB 重写到 broker `code.stickland.top`（未回显凭据值）。
- `df -h /work /tmp` 可用约 `107G`（>=20G）：磁盘预检 PASS。
- 隔离克隆：`/work/bridge-lane-batchx18/bridge`（`git clone https://github.com/stickland1101/bridge.git`，经 insteadOf 走 broker，未匿名克隆、未直连 GitHub、未做控制面懒取回）；会话临时目录：`/tmp/lane-batchx18/`（`TMPDIR` 指向它）。
- 合前 fresh `git ls-remote`：`beta=cbac788ec08af701b09f2839c0c9c724d8c7838f`；三支头与任务给定一致：`63ce06c1d0ad9c8840d0f237233ed4bbaea205a5`、`5287380ac7f8b1e2c51e4110edbe1f84b3b7c993`、`f72d8028242be9c4fba613615f5e10f30e35fc98`。三支合前均非 `beta` 祖先（`git merge-base --is-ancestor` 均为 no）。

## 逐支合入结果

| 源支 | 源 SHA | 结果 | 说明 |
|---|---|---|---|
| `fix/cred-install-rewrite-20261218-rebased-beta` | `63ce06c` | 跳过（语义冲突，未强解） | `git merge --no-ff` 文本上 clean；但合后 `go build ./cmd/acp-remote` 失败：`migrate_inbox.go:38:6: clipRunes redeclared`（`cred_repo_probe.go:410` 已有）、`fatal.go:79:13: no new variables on left side of :=`、`fatal.go:95:21: method acpRunner.surfaceFatalFrame already declared at fatal.go:75`。根因：源支基于批 W 之前的 beta，`cmd/acp-remote` 与 `internal/sched` 的提交（`ab529c4`/`2bf877c`）与 beta 现有的 dispatch capability repo probe 变更重叠。按“不强解”要求跳过，未手改代码。 |
| `fix/relay-entrypoint-perm-test-20261218-rebased-beta` | `5287380` | 冲突跳过（未强解） | `CONFLICT (content): Merge conflict in cmd/acp-remote/fatal.go`；已 `git merge --abort`，未强解。该支同时含与上一支等价的 `bb7221e`（acp-remote）与 `52c7304`（sched）提交；单独合入 beta 后同样触发上述 `clipRunes`/`surfaceFatalFrame` 重复声明（`go build ./cmd/acp-remote` rc=1）。需源支作者 rebase。 |
| `fix/relay-entrypoint-root-test-20261218` | `f72d802` | 已合入 `a20efa7` | `git merge --no-ff` 无冲突；仅改 `cmd/bridge/relay_rebuild_deploy_test.go`（权限测试在 TMPDIR 不可被镜像 uid 10001 穿越时回退 `/tmp`，并真跑子进程校验）。 |

合入后代码头（报告提交前）：`a20efa7`。相对合前 `beta=cbac788` 的最终代码差仅 `cmd/bridge/relay_rebuild_deploy_test.go`：`1 file changed, 28 insertions(+), 6 deletions(-)`（不含本报告）。未跳过的源支只有 `f72d802`。推进 `beta` 前先把结果作为 checkpoint 推送到 `fix/merge-bridge-batch-x-20261218`，再从该已验证提交普通 push `beta`。

## 相关测试（最终合入树实跑）

```
$ go test -count=1 ./cmd/bridge
ok  github.com/stickland1101/bridge/cmd/bridge  61.054s
GO_TEST_RC=0
```

合并尝试期间的失败证据（含被跳过的 `63ce06c` 时）：

```
$ go test -count=1 ./internal/credgate ./internal/credtools ./internal/sched ./cmd/bridge ./cmd/acp-remote
ok  github.com/stickland1101/bridge/internal/credgate  0.213s
ok  github.com/stickland1101/bridge/internal/credtools  35.951s
ok  github.com/stickland1101/bridge/internal/sched     4.600s
ok  github.com/stickland1101/bridge/cmd/bridge         43.172s
# github.com/stickland1101/bridge/cmd/acp-remote [github.com/stickland1101/bridge/cmd/acp-remote.test]
cmd/acp-remote/migrate_inbox.go:38:6: clipRunes redeclared in this block
  cmd/acp-remote/cred_repo_probe.go:410:6: other declaration of clipRunes
cmd/acp-remote/fatal.go:79:13: no new variables on left side of :=
cmd/acp-remote/fatal.go:95:21: method acpRunner.surfaceFatalFrame already declared at cmd/acp-remote/fatal.go:75:21
FAIL github.com/stickland1101/bridge/cmd/acp-remote [build failed]
GO_TEST_RC=1
```

另在隔离 worktree 核验：`beta`、`63ce06c`、`5287380` 各自单独 `go build ./cmd/acp-remote` 均 rc=0，说明失败来自与当前 beta 的组合，而非单支自身。

## 冒烟

### `cmd/bridge` relay entrypoint 权限路径（合入支 `f72d802`，真启动 + 真调用）

- 模块：`cmd/bridge/relay_rebuild_deploy_test.go` -> relay entrypoint 启动脚本。
- 真实构建与 CLI 启动：

```text
$ go build -o /tmp/lane-batchx18/bin/bridge ./cmd/bridge   -> BUILD_RC=0
$ /tmp/lane-batchx18/bin/bridge --help                     -> HELP_RC=0
bridge dev — 通用执行端 / 分流代理
用法:
  bridge relay    -listen :8780 -backend agent=:19001 -token-env RELAY_TOKEN       # 控制面：反向中继
  bridge serve    -connect ws://relay:8780/v1/tunnel/register -name agent ...      # 执行端：主动挂载（唯一模式）
```

- 关键路径真调用（TMPDIR 故意设为 root 0700，复现修复场景；测试以镜像 uid 10001 真跑 entrypoint 子进程）：

```bash
chmod 700 /tmp/lane-batchx18/smoke-tmp
TMPDIR=/tmp/lane-batchx18/smoke-tmp go test -count=1 -v ./cmd/bridge \
  -run 'TestRelayEntrypoint|TestRelayDeployScriptsSyntax'
```

- 结果原文（摘，脱敏）：`RELAY_SMOKE_RC=0`
  - `relay_rebuild_deploy_test.go:213: TMPDIR /tmp/lane-batchx18/smoke-tmp is not traversable by uid 10001; using /tmp`
  - `--- PASS: TestRelayDeployScriptsSyntax (0.02s)`
  - `--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.09s)`
  - `--- PASS: TestRelayEntrypointFailsLoudWhenExplicitPolicyDirMissing (0.02s)`
  - `--- PASS: TestRelayEntrypointReadableMergedPolicyStartsAll (0.03s)`
  - `--- PASS: TestRelayEntrypointExplicitPolicyDirDoesNotFallBackWithoutRelayMatch (0.03s)`
  - `--- PASS: TestRelayEntrypointMissingDefaultPolicyDirAllowsStandalone (0.02s)`
  - `PASS` / `ok github.com/stickland1101/bridge/cmd/bridge 0.250s`

- 跳过支 `63ce06c`、`5287380`：未合入，不适用合后冒烟；其目标包 `cmd/acp-remote`/`internal/credgate`/`internal/credtools`/`internal/sched` 保持 beta 原状，需 rebase 后另跑。

## 源支删除

- 推送并复核 `beta` 后对已合入的 `fix/relay-entrypoint-root-test-20261218` 尝试删除一次；结果（成功或 403）在 lane 结算回执逐支列明，不在推送前预称已删。
- 跳过的 `fix/cred-install-rewrite-20261218-rebased-beta`、`fix/relay-entrypoint-perm-test-20261218-rebased-beta` 未合入，不删除，保留给源支作者 rebase。

## 新问题

- `fix/cred-install-rewrite-20261218-rebased-beta@63ce06c` 与 `fix/relay-entrypoint-perm-test-20261218-rebased-beta@5287380` 均基于批 W 之前的 beta：与 `beta=cbac788` 的 `cmd/acp-remote`（`cred_repo_probe.go` 的 `clipRunes`、`fatal.go` 的 `surfaceFatalFrame`/`surfaceFatalBlocked`）及 `internal/sched` 变更重叠。合入会得到不可编译的 `cmd/acp-remote`，故按任务要求跳过并点名，未强解；建议源支 rebase 到 `cbac788` 后重跑 `go test ./cmd/acp-remote ./internal/sched ./internal/credtools ./internal/credgate`。
- 其余无。

`MERGE-BRIDGE-BATCH-X-DONE`
