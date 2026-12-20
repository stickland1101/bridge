# dash ByPool 对账续跑：bridge.db 事件读侧 SID 回填修复（DASH-BYPOOL2-DONE）

- 任务分支：`fix/dash-bypool-reconcile2-20261221`
- 标记：`DASH-BYPOOL2-DONE`
- 前序 lane：7242 `fix/dash-bypool-reconcile-20261221`（cancelled；其报告
  `reports/dash-bypool-readside-20261221.md` 仍保留在分支上，记录的是修复前回测）。
- 基线：`beta` @ `c4f502ec64782e891ab86e0d9bd8a90d519d91e1`（开工 `ls-remote`）。
- 隔离仓库：`/work/bridge-dash-bypool2-20261221-1797793997`（从租约已 provision 的
  `/work/bridge` 复制，未在共享 checkout 写入）。
- 会话临时目录：`/tmp/bypool2-dash-bypool2-20261221-1797793997/`。

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `df1222a97c47`。**未单独用主机名证明沙箱**；同时正面核验 `/work` 存在可写、`/work/bridge` 为 git checkout（`git status` 正常，origin 指向 broker）。 |
| 磁盘 | `df -h /work`：overlay 108G，可用 **105G**（≥20G）。 |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 前缀）。 |
| insteadOf / 凭据 | 隔离仓 `git config` 含 GitHub https/ssh、cnb https/ssh 四条 rewrite 与 `credential.helper=!cred-git-helper`；未匿名克隆、未直连 GitHub 认证重试。 |
| 目标仓 | `/work/bridge` 存在且是 checkout；隔离仓由它复制而来。 |

## 1. 旧分支祖先关系与取舍

```text
$ git ls-remote origin refs/heads/beta 'refs/heads/fix/dash-bypool-reconcile*'
c4f502ec64782e891ab86e0d9bd8a90d519d91e1  refs/heads/beta
81ff6ac020394978595e5763f42ad42901084b29  refs/heads/fix/dash-bypool-reconcile-20261221
```

- 旧分支头 `81ff6ac` 的 merge-base 是 `35f54f9`（beta 的旧祖先），**不是当前 beta 头**：
  `git merge-base --is-ancestor origin/beta origin/fix-old` 返回非 0。
- 旧分支独有内容只有 `reports/dash-bypool-readside-20261221.md` 与
  `scripts/acceptance-dash-bypool-readside-20261221.sh`（454 行，无生产代码）。
- 处理：把旧分支 rebase 到当前 beta（无冲突，得到 `bf166af`），并按旧报告 §5
  记录的读侧新问题继续完成最小修复。

## 2. 根因与修复

`internal/dash/unified_sources.go` `sessionEventFromRow` 在 payload 是 sessionlog
事件、但事件本身没有 `sid`（shim `START` 只有 trace）时，用行 `SessionID`
（写入侧存的是事件 ID，如 `colab-s1`）回填 `se.SID`。这使
`sessionlog.LiveSessionsAt` 的 trace→SID 归并失效：同一逻辑会话的 shim `START`
与 ACP `CONNECT`（`sid-colab-1`）被拆成两条，`by_pool.local` 与 count 虚高。

修复：仅当 payload **不是** sessionlog 事件（无 `kind`）时，才用行级
`SessionID` 兜底；sessionlog payload 缺 `sid` 时保持为空，交给 trace 归并。

回归测试：`internal/dash/unified_sources_test.go`
`TestSessionEventFromRowKeepsPayloadSIDForTraceMerge`，同时断言异构事件仍保留
行级 SID 兜底。

## 3. 单元测试（模块 / 确切命令 / 结果原文）

```text
$ cd /work/bridge-dash-bypool2-20261221-1797793997
$ go test ./internal/dash -run 'TestSessionEventFromRowKeepsPayloadSIDForTraceMerge|TestUnifiedSessionEventKindKeepsCanonicalCase|TestSetDomainWatermarkShowsActualRowsOnMismatch' -count=1 -v -timeout 180s
--- PASS: TestUnifiedSessionEventKindKeepsCanonicalCase (0.00s)
--- PASS: TestSessionEventFromRowKeepsPayloadSIDForTraceMerge (0.00s)
--- PASS: TestSetDomainWatermarkShowsActualRowsOnMismatch (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/dash  0.083s
```

全包回归：

```text
$ go test ./internal/dash ./internal/dashcollect ./internal/sessionlog -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dash        43.557s
ok  github.com/stickland1101/bridge/internal/dashcollect  8.345s
ok  github.com/stickland1101/bridge/internal/sessionlog   1.076s
```

## 4. 冒烟（模块 + 确切命令 + 结果原文，已脱敏）

模块：`internal/dash`（`session_reconcile` / `GET /api/state?full=1` 读侧）。
真实编译 `bridge` 二进制、真实 `bridge db collect-dash`、真实启动 dash HTTP 服务并
真实请求接口；无生产凭据，`HOME` 与全部状态文件都在 `mktemp` 临时根目录。

```text
$ cd /work/bridge-dash-bypool2-20261221-1797793997
$ TMPDIR=/tmp/bypool2-dash-bypool2-20261221-1797793997 STRICT_PARITY=1 \
    bash scripts/acceptance-dash-bypool-readside-20261221.sh
acceptance_rc=0
```

关键结果原文（端口与临时路径为当次运行值）：

```text
collect_ok=true sessions_rows=8 events_rows=12

by_pool_raw={"colab": 2, "device": 0, "kaggle": 1, "local": 1}
session_registry={"status": "ok", "count": 4, "by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "detail": "event_live=4 stale_sids=0 source=bridge.db"}
relay_agents={"status": "ok", "count": 4, "detail": "groups=2 agents=4 stale=false"}
registry_vs_relay={"key": "registry_vs_relay", "left": "session_registry", "right": "relay_agents", "kind": "presence", "status": "ok", "left_count": 4, "right_count": 4, ...}
bridge_db_rows={"events": 12, "sessions": 8}
PASS: raw ByPool is non-empty, matches live_by_pool and sums to count; relay count=4; presence check ok

missing_db_session_registry_raw={"key": "session_registry", ..., "status": "no_data", ...}
PASS: missing session_registry/bridge.db source is no_data with count/by_pool absent; no fake zero

missing_relay_raw={"key": "relay_agents", ..., "status": "no_data", ...}
PASS: missing relay source is no_data with count absent; by_pool still preserved; no fake zero

direct_jsonl={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "detail": "event_live=4 stale_sids=0 source=<tmp>/fixture/sessions.jsonl"}
bridge_db={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "detail": "event_live=4 stale_sids=0 source=bridge.db"}
PASS: direct sessions.jsonl and bridge.db events read-side ByPool agree

ALL PASS (baseline ByPool + missing!=0 semantics)
```

结论：修复后 bridge.db 读侧与直读 `sessions.jsonl` 的 count/`by_pool` 完全一致
（4 条：colab 2、kaggle 1、local 1、device 0），`registry_vs_relay` 在 4 vs 4 时
存在性一致；缺源仍为 `no_data` 且不伪造 0。

## 5. 新问题

无。旧报告 §5 记录的 SID 回填问题已在本 lane 修复并由上面的严格 parity 冒烟覆盖。

## 6. 结算

- 旧分支已 rebase 到 beta `c4f502e`，保留其回测报告与验收脚本。
- 生产代码最小修复 1 处（`internal/dash/unified_sources.go`）+ 回归测试 1 个。
- 只推送本分支 `fix/dash-bypool-reconcile2-20261221`；合入 beta 由下批 merge 任务执行，未直推 main。
