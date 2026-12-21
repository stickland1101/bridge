# MERGE-BRIDGE-EU-DONE

- Lane: `fix/merge-bridge-batch-eu-20261221`
- Marker: `MERGE-BRIDGE-EU-DONE`
- Date: 2026-12-20 (UTC)

## 1. Gate 0 / 环境

- Control host: `hcss-ecs-47d5`（workspace_info）；执行 shell 在容器 `05cfc6ffb7b1` 内。
- 正面核对：`/work` 存在，目标仓 checkout `/work/bridge` 存在（`git rev-parse --show-toplevel` = `/work/bridge`）。不是仅凭 hostname 判断。
- 磁盘：`df -h /work` → `107G avail`（> 20G，允许操作）。
- 隔离目录：`/work/merge-bridge-batch-eu-20261221-05cfc6ff`（从已 provision 的 `/work/bridge` 复制；未用共享 checkout）。会话临时目录：`/tmp/mbeu-20261221-05cfc6ff`。
- 隔离目录内 `git config` 已核对：`credential.helper !cred-git-helper`、`url.https://code.stickland.top/.../github/.insteadOf https://github.com/` 均存在；未做匿名克隆或直连 GitHub 认证重试。

## 2. Pre-merge 核对（ls-remote + ancestry + head/smoke section）

`git ls-remote --heads origin` 结果：

| 分支 | 远端 head | 任务给定 | beta ancestor? | 动作 |
|---|---|---|---|---|
| `beta` | `e27651b2bae7` | - | - | 合并基线 |
| `fix/collect-cron-solidify2-20261221` | `3ebd143d3bcb` | `3ebd143` | 否 | 合并 |
| `fix/cred-delete-verify-20261221` | `71f4cbe44899` | `71f4cbe` | 否 | 合并 |
| `fix/merge-bridge-batch-et-20261221` | `e9267911f7df` | 未给定 | 否 | 合并 |

Head 均与任务给定值一致（未给定者记录实际 head）。三者均非 beta ancestor，无缺失分支，无需 skip。

合前 smoke section 核对（逐分支读报告）：

- `fix/collect-cron-solidify2-20261221`：报告含「冒烟测试」节（真实 collect 两轮 + `install.sh --check`）。
- `fix/cred-delete-verify-20261221`：报告含「4. Smoke test (real delete path, E2E)」。
- `fix/merge-bridge-batch-et-20261221`：纯报告分支，报告含「5. 冒烟」节，并明确说明纯报告支 no-smoke 理由。

结论：无 missing smoke，允许合并。

## 3. 合并

在隔离目录 `beta` 上进行，逐个 `git merge --no-ff`（ort），无冲突：

```text
8c8693a Merge branch 'fix/collect-cron-solidify2-20261221' into beta
2f9a59e Merge branch 'fix/cred-delete-verify-20261221' into beta
2b03c97 Merge branch 'fix/merge-bridge-batch-et-20261221' into beta
```

- collect：7 files, +335/-1
- cred：2 files, +94/-5
- ET：1 file, +137（纯报告）

## 4. Push beta（一次）

推前再次 `ls-remote` 确认远端 beta 仍为 `e27651b`（未移动）：

```text
$ git push origin beta:beta
   e27651b..2b03c97  beta -> beta
push_rc=0
```

未推 `main`。

## 5. 合并后冒烟（Post-merge smoke，真实调用）

在合并后的树上（`beta` = `2b03c97`）执行：

### 模块 A：dash / collect-dash（真实二进制、真实进程、真实 SQLite）

```bash
$ TMPDIR=/tmp/mbeu-20261221-05cfc6ff bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

结果原文（节选，脱敏）：

```text
== build ==
build_rc=0
== 1. cron installer idempotence ==
PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target
== 2. collect-dash reads CN + AI ModelScope leases ==
PASS: collect-dash leases=5 including CN and AI ModelScope
== 3a. dash read-side per-pool reconcile: matching fixture ==
PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2
== 3b. dash read-side per-pool reconcile: one legacy colab row missing in DB ==
PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok
== 4. bridge.db row counts change across real collect passes ==
pass1_leases=5 pass2_leases=6
db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0} db_lease_kinds={'colab': 3, 'kaggle': 1, 'modelscope': 2} distinct_lease_ids=6
PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6
== 6. installer --check: cron source + dash DB read ==
dash db read: ok (bridge-dash:.../rowcount/bridge.db)
drift_check_rc=1
PASS: --check matched repo cron, read dash DB via docker exec, and failed closed on drift
ALL PASS
acceptance_rc=0
```

### 模块 B：credbroker（真实 git client + 真实 git-http-backend + broker relay，真实 delete 路径）

```bash
$ go test ./internal/credbroker -run 'TestE2EDeletePolicy' -count=1 -v
```

结果原文（节选）：

```text
=== RUN   TestE2EDeletePolicy
--- PASS: TestE2EDeletePolicy (1.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	1.006s
cred_smoke_rc=0
```

### 模块 C：ET 合并支

纯报告分支（相对 beta 仅 `reports/merge-bridge-batch-et-20261221.md`），无代码改动 → no-smoke（无可冒烟代码模块）。

## 6. 删除源分支

```text
fix/collect-cron-solidify2-20261221   - [deleted]  delete_rc=0
fix/cred-delete-verify-20261221       - [deleted]  delete_rc=0
fix/merge-bridge-batch-et-20261221    - [deleted]  delete_rc=0
```

403 列表：无（三个分支全部删除成功，无 403/拒绝）。

## 7. 验收

- `git ls-remote --heads origin beta` → `2b03c9711d48557148f1cb3f470461797a1eb79c`
- 合并入 beta 的报告 marker 已核对：`COLLECT-CRON-SOLIDIFY2-DONE`、`CRED-DELETE-VERIFY-DONE`、`MERGE-BRIDGE-ET-DONE`。
- 最终 beta head：`2b03c97`。

## 8. 新问题

无。

`MERGE-BRIDGE-EU-DONE`
