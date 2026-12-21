# MERGE-BRIDGE-EV-DONE

- Lane: `fix/merge-bridge-batch-ev-20261221`
- Marker: `MERGE-BRIDGE-EV-DONE`
- Date: 2026-12-20 (UTC)
- Debt: P0 spawn NOEXT merge batch (EV)

## 1. Gate 0 / 环境

- `hostname` = `fcb60708248d`（12 位 hex，不单独作为沙箱证据）。
- 正面核对：`/work` 存在；目标仓 checkout `/work/bridge` 存在（`git rev-parse --show-toplevel` = `/work/bridge`）。
- 磁盘：`df -h /work` → `107G avail`（> 20G，允许操作）。
- 隔离目录：`/work/bridge-merge-bridge-batch-ev-20261221`（从已 provision 的 `/work/bridge` 复制，未用共享 checkout）。
- 会话临时目录：`/tmp/merge-ev-208fb023`。
- 隔离目录内已核对 `credential.helper !cred-git-helper` 与 `url.https://code.stickland.top/.../github/.insteadOf https://github.com/`；
  未匿名克隆私仓，未直连 GitHub 认证重试。

## 2. Pre-merge 核对（ls-remote + ancestry + head/smoke）

`git ls-remote --heads origin`（合并前）：

| 分支 | 远端 head | 任务给定 | beta ancestor? | 动作 |
|---|---|---|---|---|
| `beta` | `2b03c9711d48` | - | - | 合并基线 |
| `fix/spawn-probe-transient-20261221` | `5968e8f33905` | 未给定 | 否 | 合并 |
| `fix/spawn-noext-postdeploy-20261221` | `367353cd91a8` | 未给定 | 否 | 合并 |
| `fix/merge-bridge-batch-eu-20261221` | `d6309d3e7b3a` | `d6309d3` | 否 | 合并 |

无缺失分支，三者均非 beta ancestor，无需 skip。

合前 smoke section 核对（逐分支读报告）：

- `fix/spawn-probe-transient-20261221`：报告含「必附冒烟」节，真实 cred-broker 二进制 + 真实 data plane + git relay 请求；验收 `SUMMARY pass=7 fail=0`。
- `fix/spawn-noext-postdeploy-20261221`：纯报告分支（仅 `reports/spawn-noext-postdeploy-20261221.md`），无代码修改，故无冒烟；报告本身即根因证据。
- `fix/merge-bridge-batch-eu-20261221`：纯报告分支（仅 `reports/merge-bridge-batch-eu-20261221.md`），报告含其合批的冒烟节。

结论：无 missing smoke，允许合并。

## 3. 合并（隔离目录内）

基线 `beta` = `2b03c971`，逐个 `git merge --no-ff`，无冲突：

```text
e0709ad1 Merge remote-tracking branch 'origin/fix/merge-bridge-batch-eu-20261221' into fix/merge-bridge-batch-ev-20261221
e3557087 Merge remote-tracking branch 'origin/fix/spawn-noext-postdeploy-20261221' into fix/merge-bridge-batch-ev-20261221
3a39c92f Merge remote-tracking branch 'origin/fix/spawn-probe-transient-20261221' into fix/merge-bridge-batch-ev-20261221
```

- EU：1 file, +137（纯报告）
- NOEXT：1 file, +146（纯报告）
- spawn-probe-transient：10 files, +1058/-22（`cmd/acp-remote` 代码 + 报告 + 验收夹具）

## 4. Push beta（一次）

推前 `ls-remote` 确认远端 beta 仍为 `2b03c971`：

```text
$ git push origin HEAD:beta
   2b03c971..3a39c92f  HEAD -> beta
push_rc=0
```

未推 `main`。推后 `ls-remote` beta = `3a39c92ff77407d4c42eb606331e7adfca6064c1`。

## 5. 合并后冒烟（Post-merge smoke，真实调用）

合后树 head = `3a39c92ff77407d4c42eb606331e7adfca6064c1`。

### 模块：`cmd/acp-remote`（spawn / broker repo probe，真实 broker）

确切命令：

```bash
cd /work/bridge-merge-bridge-batch-ev-20261221
TMPDIR=/tmp/merge-ev-208fb023 go build -o /tmp/merge-ev-208fb023/cred-broker ./cmd/cred-broker
env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-ev-208fb023 \
  BRIDGE_SMOKE_BROKER_BIN=/tmp/merge-ev-208fb023/cred-broker \
  go test ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe(TransientRetry)?$' -count=1 -v
```

结果原文（脱敏节选）：

```text
=== RUN   TestSmokeRealBrokerRepoProbe
    cred_repo_probe_smoke_test.go:130: SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git class= ok=true status=200 code= hint="" dur=5ms
    cred_repo_probe_smoke_test.go:159: SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git class=denied ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=6ms
--- PASS: TestSmokeRealBrokerRepoProbe (0.10s)
=== RUN   TestSmokeRealBrokerRepoProbeTransientRetry
    cred_repo_probe_smoke_test.go:287: SMOKE-RETRY attempt=2/32 wait=5ms detail=probe transport error: ... context deadline exceeded
    cred_repo_probe_smoke_test.go:287: SMOKE-RETRY attempt=3/32 wait=10ms detail=probe transport error: ... context deadline exceeded
    cred_repo_probe_smoke_test.go:314: SMOKE-TRANSIENT-RETRY-SUCCESS ...
        CRED-DISPATCH-PROBE-RETRY ... attempt=2/32 wait=5ms budget=5s remaining=5s ...
        CRED-DISPATCH-PROBE-RETRY ... attempt=3/32 wait=10ms budget=5s remaining=4.914s ...
        CRED-DISPATCH-PROBE ... class= ok=true status=200 ...
--- PASS: TestSmokeRealBrokerRepoProbeTransientRetry (0.25s)
PASS
ok  github.com/stickland1101/bridge/cmd/acp-remote  0.365s
smoke_rc=0
```

### 模块：`cmd/acp-remote` 验收（transient 重试 / deterministic 短路 / 7264 breaker）

确切命令与结果：

```bash
cd /work/bridge-merge-bridge-batch-ev-20261221
env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-ev-208fb023 \
  bash scripts/acceptance-spawn-probe-transient-20261221.sh "$PWD"
# rc=0
# === SUMMARY pass=7 fail=0 ===
# p2p_7264_rootfix2_acceptance: === SUMMARY pass=6 fail=0 ===
```

7 个 CASE 全 PASS：`f2p_transient_timeout_candidate_reuse`、`f2p_transient_budget_bounded`、
`p2p_deterministic_401_no_retry`、`p2p_deterministic_403_blocked`、`p2p_normal_200_no_regression`、
`p2p_7264_breaker_unit`、`p2p_7264_rootfix2_acceptance`。

## 6. 删除 source 分支

合并入 beta 后逐个尝试删除，实际均成功（未出现 403）：

```text
git push origin --delete fix/spawn-probe-transient-20261221     -> - [deleted] rc=0
git push origin --delete fix/spawn-noext-postdeploy-20261221     -> - [deleted] rc=0
git push origin --delete fix/merge-bridge-batch-eu-20261221      -> - [deleted] rc=0
```

## 7. 新问题 / 观察

无新问题。

## 8. Beta head / 后续

- **beta head = `3a39c92ff77407d4c42eb606331e7adfca6064c1`**（已推送）。
- 供主会话：从 `beta` 向 `main` 发 PR 后部署。P0 状态解除条件 = 合入并部署 + 连续 20 次零 NOEXT；本任务只完成 beta 合并，未部署、未推 main。
