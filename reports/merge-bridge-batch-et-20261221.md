# MERGE-BRIDGE-ET-DONE

- lane: `fix/merge-bridge-batch-et-20261221`
- repo: `bridge` (`stickland1101/bridge.git`)
- dispatch: task/trace `516261a9`
- isolated clone: `/work/bridge-merge-et-1797804830`（唯一后缀 `1797804830`，未共享 `/work/bridge` checkout）
- session tmp: `/tmp/mbet-20261221-1797804830`（`TMPDIR`/`GOCACHE`/`GOPATH` 落此；`GOMODCACHE` 复用 `/tmp/go/pkg/mod`）
- marker: `MERGE-BRIDGE-ET-DONE`
- date: 2026-12-20 UTC（分支名窗口 20261221）

## 1. Gate0

| 检查 | 结果 | 判定 |
|---|---|---|
| hostname | `9efa393d72f7`（12 位 hex；非 `hcss-ecs-47d5`） | PASS（不单独作沙箱判据） |
| /work + checkout | `/work` 存在，`/work/bridge` 是 git 仓（remote/insteadOf 已核） | PASS |
| isolation | 独立 `git clone` 到 `/work/bridge-merge-et-1797804830`，唯一后缀 | PASS |
| remote | broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| insteadOf | github https/ssh、cnb https/ssh 四条 rewrite 均在（未打印凭据） | PASS |
| disk | `df -h /work /tmp`：overlay 108G，可用 104G（>= 20G） | PASS |

结论：Gate0 PASS，未触发 BLOCKED/零写报告。

## 2. 合前核验（ls-remote 快照 + 祖先/冲突）

ls-remote（`2026-12-20T22:15Z` 左右）：

```text
4e8dfaa14f7a28ea7c024aae309f864a0c96b60b  refs/heads/beta
41eb4314d632f3057818e123248d7ff406ee512f  refs/heads/fix/dash-bypool-verify3-20261221
89359e204f7efc4e256256bc3159eed6a01fb6ce  refs/heads/fix/merge-bridge-batch-es-20261221
f71f9ec29a75352caf2c5e05992c94081064cec1  refs/heads/main
```

| 源支 | 存在 | head | 与 beta 祖先关系 | merge-tree | 结论 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-es-20261221` | 是 | `89359e2` | beta 是其祖先（YES） | rc=0 | fast-forward 合入 |
| `fix/dash-bypool-verify3-20261221` | 是 | `41eb431` | 非祖先；merge-base `f71f9ec` | rc=0 | 正常 merge 合入 |

- `fix/merge-bridge-batch-es-20261221` 相对 beta 仅 1 个报告提交（`reports/merge-bridge-batch-es-20261221.md` +167），纯报告、无代码变化 → 按规则记 no-smoke（无可冒烟代码模块）。
- `fix/dash-bypool-verify3-20261221` 相对 merge-base 有 3 个提交、6 文件（`internal/dash` 2 处修复 + 测试 + 报告 + acceptance 脚本，+434/-14）；合前在其 head `41eb431` 跑真实 acceptance smoke，`ALL PASS`（详见第 5 节）。
- `main` 未触碰（`f71f9ec` 全程不变）。

## 3. 合并与 beta 推送（一次）

```text
$ git checkout -B fix/merge-bridge-batch-et-20261221 origin/beta   # beta @ 4e8dfaa1
$ git merge --no-edit origin/fix/merge-bridge-batch-es-20261221
Fast-forward  4e8dfaa1..89359e20   reports/merge-bridge-batch-es-20261221.md | 167 +++
MERGE_ES_RC=0
$ git merge --no-edit origin/fix/dash-bypool-verify3-20261221
Merge made by the 'ort' strategy.  reports/... + scripts/acceptance-... | 368 +++
MERGE_DASH_RC=0
合并后 head = 10a4b48b53e44af2db40f9d5b4e84e88af71d00d
```

- `git diff --stat 4e8dfaa1 10a4b48b`：3 文件 +535 行（2 个报告 + acceptance 脚本）。**净代码 diff 为 0**：dash 的两个代码修复在 beta 已存在（来自其他已合支），本次 merge 只带入报告与脚本，没有重复改代码。
- push 前再次 `ls-remote`：`beta` 仍为 `4e8dfaa`，fast-forward 预检 YES。
- **只 push beta 一次**：

```text
$ git push origin HEAD:refs/heads/beta
   4e8dfaa1..10a4b48b  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
10a4b48b53e44af2db40f9d5b4e84e88af71d00d  refs/heads/beta
```

- beta：`4e8dfaa` → `10a4b48`。**403：无**（push rc=0，未出现权限拒绝）。
- 未 push `main`，未强推。

## 4. 源支删除尝试

合入并推送 beta 后，逐支尝试一次，不重试：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-es-20261221` | `git push origin --delete fix/merge-bridge-batch-es-20261221` | 0 | ` - [deleted]  fix/merge-bridge-batch-es-20261221` | 0 行 |
| `fix/dash-bypool-verify3-20261221` | `git push origin --delete fix/dash-bypool-verify3-20261221` | 0 | ` - [deleted]  fix/dash-bypool-verify3-20261221` | 0 行 |

403 清单：**空**（2/2 删除成功）。

## 5. 冒烟（模块 + 确切命令 + 结果）

模块：`internal/dash`（`session_reconcile.go`、`unified_sources.go`）+ 真实 `cmd/bridge` dash HTTP（真实 `db collect-dash` 生产链，仅本地 fixture；无生产凭据/部署）。

确切命令（合后树 `10a4b48`）：

```bash
cd /work/bridge-merge-et-1797804830
TMPDIR=/tmp/mbet-20261221-1797804830/tmp \
GOCACHE=/tmp/mbet-20261221-1797804830/gocache \
GOPATH=/tmp/mbet-20261221-1797804830/gopath \
GOMODCACHE=/tmp/go/pkg/mod \
  bash scripts/acceptance-dash-bypool-verify3-20261221.sh
```

结果原文（节选，`ACCEPT_RC=0`）：

```text
build_rc=0
collect_ok=true sessions_rows=8 events_rows=12
transcripts={"age_s": 3, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "status": "ok"}
session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "transcript_added": null}
reconcile_registry={"age_s": 2, "by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "status": "ok"}
missing_transcripts={"known": false, "live": 0, "live_by_pool": null, "status": "no_data"}
PASS: session_registry matches transcripts per pool (4 = 4; colab 2, kaggle 1, local 1)
PASS: missing transcript dir is no_data with live_by_pool omitted
ALL PASS (by_pool parity + missing!=0)
```

辅助检查（**不算冒烟**）：

| 模块 | 确切命令 | 结果 |
|---|---|---|
| cmd/bridge | `go build -trimpath -o /tmp/mbet-20261221-1797804830/bridge ./cmd/bridge` | rc=0 |
| internal/dash | `go test ./internal/dash -count=1` | `ok github.com/stickland1101/bridge/internal/dash 16.523s`，rc=0 |

判定：**PASS**。真实 dash HTTP smoke 是主证据；build/unit 单独不作为冒烟。合前 dash head `41eb431` 同一 acceptance 命令亦 `ALL PASS`。`fix/merge-bridge-batch-es-20261221` 为纯报告支（无代码变化），no-smoke 原因已列于第 2 节。

## 6. 新问题

1. **部署头仍落后**：`main`/已部署头仍是 `f71f9ec`，不含 dash 逐池修复（verify2/verify3）；这些修复现已在 `beta`（`10a4b48`），需要后续部署/main 合入流程，本 lane 不 push `main`。
2. **本次 dash merge 净代码 diff 为 0**：beta 上已有同一修复，合入只新增报告与 acceptance 脚本；后续不要把它误当成“新代码修复”重复计数。
3. `fix/merge-bridge-batch-es-20261221` 本身是纯报告结算支；其报告内的“7315 未推”结论仅随报告进入 beta，不代表 7315 已有源支。

无需要 `lane_notify blocked` 的新阻塞。

## 7. 结算

- beta：`4e8dfaa` → `10a4b48`（**只 push 一次**，rc=0，无 403）。
- 源支删除：2/2 成功（ES、dash verify3）；403 清单空。
- 本 lane 分支：checkpoint `10a4b48` 已推；本报告提交后再推同一分支（fast-forward，不推 `main`）。
- checkpoint 时间：开工后约 9 分钟（< 30 分钟）。
- `lane_notify done` 仅在本报告分支推送后发送。

`MERGE-BRIDGE-ET-DONE`
