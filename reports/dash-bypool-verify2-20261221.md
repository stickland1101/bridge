# dash 逐池对账复验 2（DASH-BYPOOL-VERIFY2-DONE）

- 任务分支：`fix/dash-bypool-verify2-20261221`（repo `bridge`）
- 标记：`DASH-BYPOOL-VERIFY2-DONE`
- 基线：`origin/beta` = `f0cc59a8c6777d09b1623f5de038b31f46e47147`（开工 `ls-remote`）
- 隔离仓库：`/work/dash-bypool-verify2-20261221`（从租约已 provision 的 `/work/bridge` 复制，未在共享 checkout 写入）
- 会话临时目录：`/tmp/dash-bypool-verify2-20261221/`

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `1da10b127e75`（12 位 hex）。**未单独用主机名证明沙箱**；同时正面核验 `/work` 存在可写、`/work/bridge` 是 git checkout（origin 指向 broker），并确认目标仓 `bridge` 已 provision。 |
| 磁盘 | `df -h /work`：overlay 108G，可用 **106G**（≥20G）。 |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 前缀）。 |
| insteadOf / 凭据 | 隔离仓 `git config` 含 GitHub https/ssh、cnb https/ssh 四条 rewrite 与 `credential.helper=!cred-git-helper`；未匿名克隆私仓、未直连 GitHub 认证重试。 |
| 目标仓 | `/work/bridge` 存在且是 checkout；隔离仓由它复制而来。 |

## 1. 7267 结算是否在 beta 头

`7267` 的结算提交是 `e0a5d610`（`fix(dash,supplyread): 逐池对账缺失不合成 0，聚合年龄取最旧源`，
其报告 `reports/dash-bypool-verify-20261221.md` 自述前序 7255 `dash-bypool2` 已结算）。
它经 `24023b4c Merge ... 'origin/fix/dash-bypool-verify-20261221' into merge/merge-bridge-eo-20261221`
（7284 EO 合并批）进入 beta：

```text
$ git merge-base --is-ancestor e0a5d610 origin/beta; echo $?
0
$ git merge-base --is-ancestor 24023b4c origin/beta; echo $?
0
$ git cat-file -e origin/beta:reports/dash-bypool-verify-20261221.md && echo present
present
```

结论：beta 头 `f0cc59a` **包含** 7267 的结算（祖先关系成立，报告文件在 beta 树上）。

## 2. 三池数字与 relay 对账

口径：概览里有供给映射的三个池 `colab` / `kaggle` / `local`（`local` 映射 `resident`；
`device` 无映射，必须 `no_data`）。本复验不再手写 `pool_watermark`，而是走真实生产链：

```text
$ bridge db import-relay -db <tmp>/bridge.db -relay-status <tmp>/relay-status.json -json
$ bridge db collect-dash -once -json -db <tmp>/bridge.db -backends <tmp>/backends.json ...
```

fixture：3 个 relay group、共 6 agents（19001→colab 3；19002→kaggle 1 + local 1；
19003→local 1），backends 分别归 colab/kaggle/resident。真实写入的水位行：

```text
pool_watermark={"colab": [3, 1], "kaggle": [1, 1], "modelscope": [0, 1], "resident": [2, 1]}
```

真实 `GET /api/state?full=1`：

```text
overview_three_pool_relay={"colab": 3, "kaggle": 1, "local": 2}
reconcile_relay={"age_s": 6, "by_pool": null, "count": 6, "status": "ok"}
```

结论：三池 `relay_agents` 之和 `3+1+2=6` 等于 relay 源 count；`device` 为 `no_data`
且无 `relay_agents`。relay 源只给总台数、没有 `by_pool`，逐池数来自 `pool_watermark`
供给口径，两者不混加。

## 3. transcript 对账与本次修复

fixture 写 4 个真实 `acp-transcripts/agent-a/<sid>.jsonl`（mtime 新鲜、尾部非
`turn_end`/`usage_update`），对应 4 条逻辑会话：colab 2、kaggle 1、local 1。

修复前（beta `f0cc59a`，用 beta 上已有的验收脚本实测）：

```text
session_registry={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 5},
 "count": 8, "detail": "event_live=8 stale_sids=0 source=bridge.db"}
```

即 registry 8 条、local 5 条，而转录只有 4 条、local 1 条。根因是 beta 的
`sessionEventFromRow` 对 sessionlog payload 无条件用行 `SessionID` 回填 `SID`，
把同一逻辑会话的 shim `START`（只有 trace）与 ACP `CONNECT`（有 sid）拆成两条。
这是 7255 `fix/dash-bypool-reconcile2-20261221` 已结算但**尚未合入 beta** 的修复。

本分支处理：

1. cherry-pick 已结算修复 `c6b614dc`（`internal/dash/unified_sources.go` + 回归测试
   `TestSessionEventFromRowKeepsPayloadSIDForTraceMerge`）。修复后同一冒烟：

   ```text
   transcripts={"status": "ok", "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}}
   session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}}
   ```

   registry 与转录逐池完全一致（4 = 4）。

2. 新发现：转录目录缺失时 `scanTranscriptSessions` 仍发布
   `live_by_pool={"colab":0,...}`，会被误读成“观测到 0 个会话”。改为只在扫描成功
   （`Known`）时发布逐池数字，`no_data`/`error` 一律省略；回归断言加在
   `TestScanTranscriptSessionsRulesDedupeAndPools` 的缺失目录分支。

## 4. 缺失不报 0

| 场景 | 结果原文（节选） |
| --- | --- |
| relay 生产者缺失（未 import-relay） | 三池 `relay_agents` 均省略，`supply_status=stale`；`missing_relay_source={"status":"no_data","detail":"relay 状态文件尚未上报"}`，无 `count`/`by_pool`。 |
| 会话源缺失（空统一 DB） | `missing_registry_source={"status":"no_data","detail":"sessions.jsonl 未配置或不存在"}`，无 `count`/`by_pool`；`session_transcripts` 为 `no_data` 且 `live_by_pool` 省略。 |
| device 池 | 永远 `supply_status=no_data`，无 `relay_agents`。 |

## 5. 冒烟（模块 + 确切命令 + 结果）

模块：`internal/dash`（overview supply / session_reconcile / transcript）、
`internal/supplyread`；真实编译 `bridge`、真实 `db import-relay`、真实
`db collect-dash`、真实启动 dash HTTP 并真实请求 `/api/state?full=1`。
`HOME`、转录目录和全部状态文件都在 `mktemp` 临时根目录，无生产凭据。

```text
$ cd /work/dash-bypool-verify2-20261221
$ TMPDIR=/tmp/dash-bypool-verify2-20261221 \
    bash scripts/acceptance-dash-bypool-verify2-20261221.sh
...
PASS: three-pool relay numbers sum to relay count; session_registry matches transcripts
PASS: missing relay is no_data and every unobserved pool omits relay_agents
PASS: missing session/transcript source is no_data with count/by_pool omitted
ALL PASS (three-pool relay/transcript parity + missing!=0)
acceptance_rc=0
```

单元/包回归：

```text
$ go build ./cmd/... ./internal/... && echo build_cmd_internal_rc=0
build_cmd_internal_rc=0

$ go test ./internal/dash ./internal/supplyread ./internal/sessionlog ./internal/dashcollect ./internal/bridgedb -count=1 -timeout 900s
ok  github.com/stickland1101/bridge/internal/dash        42.761s
ok  github.com/stickland1101/bridge/internal/supplyread  0.211s
ok  github.com/stickland1101/bridge/internal/sessionlog   1.580s
ok  github.com/stickland1101/bridge/internal/dashcollect  5.865s
ok  github.com/stickland1101/bridge/internal/bridgedb    12.302s
```

## 6. 新问题

- beta 仍缺 7255 的 SID 回填修复，导致 transcript 对账 `8 vs 4`（local `5 vs 1`）。
  这是 7267 报告已指出的已知问题，但复验时仍未修复；本分支已 cherry-pick
  `c6b614dc` 并在真实接口冒烟中验证一致。
- 转录源 `no_data` 时暴露 `live_by_pool` 的 0（本次新发现，已修复）。
- 口径提醒（非缺陷）：概览只暴露 colab/kaggle/local 三个供给池；若 relay 上有
  `modelscope` agents，三池之和不会包含它，对账时必须先看 relay 源的池构成。

## 7. 结算

- 只推送本分支 `fix/dash-bypool-verify2-20261221`；未直推 `main`/`beta`，合入 beta 由 merge 批执行。
- 分支改动：`internal/dash/unified_sources.go`（cherry-pick `c6b614dc`）、
  `internal/dash/session_reconcile.go`（缺失转录不报 0）、对应回归测试、
  本报告与验收脚本。

DASH-BYPOOL-VERIFY2-DONE
