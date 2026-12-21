# SPAWN-ROOTFIX-MAIN-CHERRYPICK-20261221

- Marker: `SPAWN-ROOTFIX-MAIN-CHERRYPICK-DONE`
- repo: `bridge`
- 分支: `fix/spawn-rootfix-main-cherrypick-20261221`（仅本分支）
- 基线: `main` = `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`
- 隔离 worktree: `/work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016`
- 会话专属 tmp: `/tmp/lane-fix-spawn-rootfix-main-cherrypick-20261221/`
- 未直推 `main` / `beta`，未部署。

## Gate0 核对

- 控制面主机: `hcss-ecs-47d5`（workspace_info `control_host`，非仅凭 12 位 hex executor 主机名）。
- `/work` 存在；目标仓 checkout `/work/bridge` 位于 `main` `d7847e4`。
- broker rewrite 与凭据助手均存在（`/tmp/.gitconfig`）：
  - `credential.helper=!cred-git-helper`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=git@github.com:`
  - origin 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- 磁盘: `/work`、`/tmp` 可用约 `105G`，满足 `>=20G`。

## Cherry-pick 顺序与结果

顺序核对：`6f41c89` 的父提交就是 `c5b626d`，先代码修复、后报告落盘。

1. `c5b626d` `fix(okx-spawn): fail over and short-circuit deterministic checkout/probe failures`
   -> 本分支 `ca3668e`（8 文件，`853 insertions(+), 50 deletions(-)`）
2. `6f41c89` `docs(report): settle OKX-SPAWN-ROOTFIX2-DONE`
   -> 本分支 `dfbf066`（1 文件，原报告）

两次 `cherry-pick -x` 均无代码冲突，保留原提交来源记录；未人工改动原补丁内容。

## 与 beta 等价性核对

对本任务两次提交涉及的全部 9 个文件，执行 `git diff` 与逐文件 blob hash 核对：

- 对比 `f0cc59a`（任务指定 beta 定版点）: 9/9 文件 blob 完全一致，`git diff` 为空。
- 对比当前 fetch 的 `origin/beta`（`93a635c`）: 9/9 文件 blob 仍完全一致，`git diff` 为空。

| 文件 | HEAD blob | 与 f0cc59a / origin/beta |
|---|---|---|
| `cmd/acp-remote/main.go` | `3549a484cd28` | 一致 |
| `cmd/acp-remote/spawn_breaker.go` | `22fe4497c815` | 一致 |
| `cmd/acp-remote/workspace_local_source_test.go` | `7be20918ea40` | 一致 |
| `internal/sched/checkout.go` | `006b97226f39` | 一致 |
| `internal/sched/checkout_origin_test.go` | `cff30a697622` | 一致 |
| `reports/okx-spawn-rootfix2-20261221.md` | `2eaf6097e97f` | 一致 |
| `scripts/acceptance-okx-spawn-rootfix2-20261221.sh` | `db04a9d37161` | 一致 |
| `scripts/acceptance/okx-spawn-rootfix2-20261221/checkout_not_ready_fixture_test.go.fixture` | `6bdb0b259db3` | 一致 |
| `scripts/smoke-okx-spawn-rootfix2-20261221.sh` | `3e9190b6be4d` | 一致 |

结论：本 cherry-pick 分支在受影响文件上与 beta 对应版本逐字节等价。

## 冒烟与测试

修改模块：`cmd/acp-remote`、`internal/sched`（含真实二进制 smoke）。

### 真实二进制冒烟（关键路径）

确切命令：

```bash
cd /work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016
TMPDIR=/tmp/lane-fix-spawn-rootfix-main-cherrypick-20261221/smoke \
  ./scripts/smoke-okx-spawn-rootfix2-20261221.sh \
  /work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016
```

结果原文（脱敏）：

```text
== build cmd/acp-remote ==
== run real-binary smoke ==
=== RUN   TestSmokeRealBinaryCheckoutNotReadyFailover
...
    zz_acceptance_okx_rootfix2_test.go:507: SMOKE-BINARY-OK checkout_not_ready switched=unicom->colab session=sid-acc-rootfix2 cancelled=0 exit=0
--- PASS: TestSmokeRealBinaryCheckoutNotReadyFailover (0.33s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.353s
== SMOKE rc=0 ==
```

### 验收脚本

确切命令：

```bash
cd /work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016
env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/lane-fix-spawn-rootfix-main-cherrypick-20261221 \
  ./scripts/acceptance-okx-spawn-rootfix2-20261221.sh \
  /work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016
```

结果原文（脱敏/摘录）：

```text
repo=/work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016 head=dfbf066dda36e413befdbb90f95519fc837ecdd4 branch=fix/spawn-rootfix-main-cherrypick-20261221
=== CASE f2p_checkout_not_ready_to_colab rc=0 ===
=== RESULT f2p_checkout_not_ready_to_colab PASS ===
=== CASE f2p_breaker_skips_second rc=0 ===
=== RESULT f2p_breaker_skips_second PASS ===
=== CASE p2p_unknown_origin_dispatches rc=0 ===
=== RESULT p2p_unknown_origin_dispatches PASS ===
=== CASE f2p_all_candidates_fatal rc=0 ===
=== RESULT f2p_all_candidates_fatal PASS ===
=== CASE p2p_checkout_origin_unknown rc=0 ===
=== RESULT p2p_checkout_origin_unknown PASS ===
=== CASE p2p_spawn_breaker_unit rc=0 ===
=== RESULT p2p_spawn_breaker_unit PASS ===
=== SUMMARY pass=6 fail=0 ===
```

### Go 测试

确切命令：

```bash
cd /work/bridge-spawn-rootfix-main-cherrypick-20261221-20261221-1797801016
env -u BRIDGE_SESSION_TMP -u TMPDIR \
  go test ./cmd/acp-remote ./internal/sched -count=1 -timeout 180s
```

结果原文：

```text
ok  	github.com/stickland1101/bridge/cmd/acp-remote	171.127s
ok  	github.com/stickland1101/bridge/internal/sched	6.002s
```

## 新问题

- 非本分支回归（既有测试环境敏感）：lane 环境自带 `BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp` 时，原有 `cmd/acp-remote/sessiontmp_test.go` 的 `TestEnvPairsForSessionTmpFallback` 失败（测试未清理该环境变量）；`env -u BRIDGE_SESSION_TMP` 后全包通过。本分支未改动该测试，留待后续任务处理。
- 基线漂移观察：远端当前 `origin/beta` 头为 `93a635c`，不是任务文本中的 `f0cc59a`；`f0cc59a` 仍是 `93a635c` 祖先前且包含 `c5b626d`/`6f41c89`。已对两者同时完成受影响文件等价性核对，均一致，不阻塞本 PR。
