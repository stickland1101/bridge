# jscpd baseline shadow（第一批，发现层）

- 日期：2026-12-21
- 分支：`fix/jscpd-baseline-shadow-20261221`（只推本分支）
- 基线：从 `origin/beta` 的 `478f2bd89727a8cfd1ef6c27ba47f370cc996dd8` 拉出；本路证据采集时 `beta` 已前进到 `ed80073e102e325f1c8a5205282f73efa3220c34`（+4 commits，`478f2bd8` 是当前 beta 的祖先）
- 范围：只做发现层 shadow。本路不删、不抽、不重构任何业务代码。
- 结论：默认阈值保留 **50 tokens / 5 lines**；baseline 已入库；shadow 默认不卡，`--strict` 才卡；当前全仓 baseline 下 shadow/strict 均 0 新克隆。

## 0. Gate0 与基线

| 项 | 实测 | 结果 |
|---|---|---|
| hostname | `3502d1c1e218` | 不是控制面 `hcss-ecs-47d5`；12 位 hex 主机名不单独当沙箱证明 |
| `/work` | 存在 | `/work/bridge` 等目录可见 |
| 目标仓 | `/work/bridge-jscpd-1341` 为隔离 clone（`git clone` 17.4s） | 是 git 仓；未用共享 checkout |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | 经 `insteadOf` 指向 broker；未直连 github.com |
| df | `overlay 108G 1.6G 107G 2% /` | 充足 |
| 会话 TMPDIR | `/tmp/.pi/agent/sessions/tmp`（会话专属）；本路另用 `/tmp/lane-jscpd-1341/` | 不写共享 checkout |

`git ls-remote --heads origin beta main` 实核（会动，写明头）：

```
478f2bd89727a8cfd1ef6c27ba47f370cc996dd8	refs/heads/beta
f3d96344f2c4161f9efa5454f066d4bbc948657c	refs/heads/main
```

拉支时 beta 头即 `478f2bd8`。证据采集时（2026-12-21T05:58Z）再次 ls-remote，beta 已变为 `ed80073e`；本分支未追着 beta rebase，只推自己分支，等 merge 批核验合入。

`fix/check-sh-entry-20261221`、`fix/check-tracking-db-20261221` 在 origin **不存在**（ls-remote 无匹配 ref），因此本路独立脚本，并写明合并序（见 §8、§9）。

## 1. 工具、版本与配置

- 检测工具：**jscpd 5.4.4**（钉死；`jscpd --version` → `jscpd 5.4.4`），node v22.23.5 / npm 11.21.3。
- 安装（不入仓）：`npm install --prefix /tmp/lane-jscpd-1341/jscpd-tool jscpd@5.4.4 --no-audit --no-fund`
- 配置：仓内 `.jscpd.json`（Go + JSON/YAML/Bash/Python/JS/TS/PowerShell；`ignoreIdentifiers: consistent` 以纳入 T2 改名克隆；`mode: mild`）。
- 排除项及理由写在 `.jscpd.json` 的 `ignore` + `_exclusion_reasons`（jscpd 不支持注释，运行时会提示一次 `unknown field '_exclusion_reasons'`，这是已知的展示性告警，不影响扫描）。
- 排除：node_modules/vendor、testdata/fixtures、`*_test.go`、`test/`、`tests/`（测试默认豁免，可单列）、reports/docs/markdown、`.git`、`.pi`/`.claude`（同一 skill 载荷的 harness 拷贝；`deploy/skills` 作为被扫描的源拷贝保留）、以及本工具自身 4 个文件（避免 baseline 自指）。
- 迁移历史：本仓没有 SQL migration 历史目录；`cmd/acp-remote/migrate*.go` 是运行期迁移逻辑，不是历史，未排除。

## 2. 阈值实测（同一配置，只改 -k/-l）

| minTokens/minLines | 克隆簇（pair） | duplicated lines | 重复率（只记趋势） | 文件数 | 时长 |
|---|---:|---:|---:|---:|---:|
| 20/2 | 26195 | 107737 | 45.6428% | 687 | 3369 ms |
| 30/3 | 6839 | 40821 | 17.3008% | 679 | 1811 ms |
| **50/5（默认）** | **1356** | **13478** | **5.7165%** | **668** | **1974 ms** |
| 100/10 | 165 | 3135 | 1.3316% | 654 | 2756 ms |

重复率只作为趋势记录，**不设全仓目标/帽**。20/2 已明显落到噪声区（2.6 万簇）；50/5 处在数量级拐点；100/10 精度更高但只剩 165 簇，漏掉大量中等克隆。据实测保留 50/5。

### 2.1 抽样误报人工抽查（每档 10 簇，确定性等距抽样）

判定口径：**真嫌疑** = 同一知识/逻辑在两处维护、会一起漂移；**巧合/样板** = 通用样板、平凡胶水、工具自重叠。T1=逐字、T2=改名、T3=近义/结构（本批未启用 `--similarity/--semantic`，不下 T3 结论）。

#### 20/2（10 簇抽样）

| # | kind | 文件对 | 判定 | 初型 | 理由 |
|---|---|---|---|---|---|
| 1 | renamed | `.cnb.yml:24-27` ↔ `.cnb.yml:268-271` | 巧合/样板 | T2 | CI import 块重复 |
| 2 | renamed | `cmd/acp-remote/inflight.go:147-150` ↔ `cmd/acp-remote/migrate.go:662-665` | 巧合/样板 | T2 | map keys 收集小循环 |
| 3 | renamed | `cmd/acp-remote/migrate_preserve.go:119-121` ↔ `internal/dash/executor_install.go:305-307` | 巧合 | T2 | 3 行结构体初始化 |
| 4 | renamed | `cmd/bridge/dynconc.go:321-323` ↔ `internal/server/session.go:887-889` | 巧合/样板 | T2 | MkdirAll + 错误打印 |
| 5 | renamed | `deploy/disk-watermark-governor.py:52-59` ↔ `deploy/image-retention.py:47-54` | 真嫌疑 | T2 | `_truthy/_parse_float` helper 双份 |
| 6 | renamed | `internal/a2aserver/executor.go:250-254` ↔ 同文件 254-258 | 巧合/样板 | T2 | generator 分支胶水 |
| 7 | renamed | `internal/bridgedb/lane_import.go:42-44` ↔ `internal/bridgedb/store.go:784-786` | 巧合/样板 | T2 | degraded 守卫 |
| 8 | renamed | `internal/credbroker/gitrelay.go:1076-1077` ↔ `internal/executor/policy.go:263-264` | 巧合 | T2 | 2 行 PACK 头判断 |
| 9 | renamed | `internal/dash/logparse.go:104-105` ↔ `internal/tasklog/tasklog.go:336-337` | 巧合/样板 | T2 | map 遍历小循环 |
| 10 | renamed | `internal/lanelledger/reconcile.go:436-437` ↔ 同文件 436-438 | 巧合（自重叠伪影） | T2 | 同区域与自身重叠 |

小计：真嫌疑 1/10。

#### 30/3（10 簇抽样）

| # | kind | 文件对 | 判定 | 初型 | 理由 |
|---|---|---|---|---|---|
| 1 | renamed | `.cnb.yml:24-27` ↔ `.cnb.yml:268-271` | 巧合/样板 | T2 | CI import 块 |
| 2 | renamed | `cmd/acp-remote/migrate.go:1711-1715` ↔ `internal/sessionclient/pump.go:530-534` | 巧合/样板 | T2 | 平凡 getter |
| 3 | exact | `cmd/bridge/executor_onboard.go:142-144` ↔ 同文件 274-276 | 真嫌疑 | T1 | 同一打印块两处 |
| 4 | renamed | `deploy/path-selfcheck-timer-accept.sh:81-84` ↔ 同文件 199-202 | 真嫌疑 | T2 | systemd verify 块重复 |
| 5 | renamed | `internal/agents/ops.go:178-181` ↔ `internal/bridgedb/dynconc.go:291-294` | 巧合/样板 | T2 | 通用 scan 错误处理 |
| 6 | renamed | `internal/bridgedb/dynconc.go:288-294` ↔ `internal/bridgedb/relay.go:170-176` | 巧合/样板 | T2 | rows.Err 模式 |
| 7 | renamed | `internal/credbroker/airelay.go:248-253` ↔ `internal/laneqsink/sink.go:243-247` | 真嫌疑（低） | T2 | 响应读取/上限逻辑双份 |
| 8 | renamed | `internal/credtools/cnb.go:22-26` ↔ `internal/credtools/githelper.go:217-221` | 真嫌疑 | T2 | broker URL 前缀 helper 双份 |
| 9 | renamed | `internal/dash/unified_sources.go:319-328` ↔ `internal/lanelledger/analyze.go:253-262` | 巧合/样板 | T2 | JSON number 强转 |
| 10 | renamed | `internal/metrics/memory.go:73-81` ↔ `internal/server/sysinfo.go:59-67` | 真嫌疑 | T2 | cgroup 字段逐项拷贝 |

小计：真嫌疑 5/10。

#### 50/5（10 簇抽样）

| # | kind | 文件对 | 判定 | 初型 | 理由 |
|---|---|---|---|---|---|
| 1 | exact | `.cnb.yml:44-57` ↔ `.cnb.yml:189-202` | 巧合/样板 | T1 | CI docker service 块 |
| 2 | exact | `cmd/bridge/agent.go:1246-1252` ↔ 同文件 1256-1262 | 真嫌疑 | T1 | 相邻保存/错误处理块 |
| 3 | renamed | `deploy/check_mcp_relay_override.py:44-62` ↔ `deploy/test_dockerfile_lane_image.py:41-59` | 真嫌疑 | T2 | `_logical_lines` helper 双份 |
| 4 | renamed | `deploy/test_promote_manifest_check.py:57-62` ↔ 同文件 71-76 | 巧合/样板 | T2 | 测试 setup 样板 |
| 5 | renamed | `internal/bridgedb/dash_sources.go:317-321` ↔ 同文件 594-599 | 真嫌疑 | T2 | 同一 upsert 列清单 |
| 6 | exact | `internal/bridgedb/store.go:385-399` ↔ `internal/credevents/schema.go:472-486` | 真嫌疑 | T1 | close-once 逻辑双份 |
| 7 | renamed | `internal/credbroker/leasebootstrap_http.go:20-29` ↔ 同文件 136-145 | 巧合/样板 | T2 | HTTP JSON decode 样板 |
| 8 | renamed | `internal/dash/keeper.go:16-22` ↔ `internal/dash/lane_ledger.go:44-50` | 巧合/样板 | T2 | GET 守卫样板 |
| 9 | renamed | `internal/executor/apply.go:88-101` ↔ 同文件 171-183 | 真嫌疑 | T2 | load/validate 顺序双份 |
| 10 | exact | `internal/relay/relay.go:1741-1745` ↔ 同文件 1750-1754 | 真嫌疑 | T1 | register dedup ack 块 |

小计：真嫌疑 6/10。

#### 100/10（10 簇抽样）

| # | kind | 文件对 | 判定 | 初型 | 理由 |
|---|---|---|---|---|---|
| 1 | renamed | `.cnb.yml:244-264` ↔ `.cnb.yml:428-448` | 巧合/样板 | T2 | CI job 模板 |
| 2 | renamed | `cmd/acp-remote/main.go:1698-1707` ↔ `cmd/bridge/sched_reap.go:166-175` | 巧合/样板 | T2 | flag 接线 |
| 3 | renamed | `deploy/path-selfcheck-timer.sh:259-272` ↔ 同文件 260-273 | 真嫌疑 | T2 | case 分支几乎自重叠 |
| 4 | renamed | `internal/bridgedb/dash_sources.go:331-346` ↔ 同文件 735-750 | 真嫌疑 | T2 | 两个 Sync 函数同构 |
| 5 | exact | `internal/bridgedb/store.go:1538-1556` ↔ `internal/mailbox/mailbox.go:217-235` | 真嫌疑 | T1 | UUID 生成代码双份 |
| 6 | renamed | `internal/credbroker/keystore_admin.go:59-75` ↔ 同文件 102-118 | 巧合/样板 | T2 | HTTP handler 样板 |
| 7 | renamed | `internal/credgate/gate.go:210-231` ↔ 同文件 213-234 | 巧合（自重叠伪影） | T2 | 同区域与自身重叠 |
| 8 | renamed | `internal/deploymanifest/manifest.go:178-224` ↔ `internal/deployorder/manifest.go:98-144` | 真嫌疑 | T2 | 两套 manifest 读取 |
| 9 | exact | `internal/placement/placement.go:204-224` ↔ `internal/sched/affinity.go:398-418` | 真嫌疑 | T1 | 原子写 helper 双份 |
| 10 | renamed | `internal/sched/colab.go:1982-2006` ↔ `internal/sched/policy.go:545-569` | 真嫌疑 | T2 | 原子写 helper 双份 |

小计：真嫌疑 7/10。

趋势：真嫌疑占比 10% → 50% → 60% → 70%，随阈值升高而升高；20/2 不可用，50/5 是精度/覆盖的折中。

## 3. 克隆簇前列（按 处数 × 疑似事故链，不只按行数）

排序：按同一 fragment 的去重位置数 × 领域优先级（cred/lease/token/keystore/gate=5；error/retry/分类/fallback=4；spawn/probe/health/watchdog=4；dispatch/sched/lane/queue/reconcile/ledger=3；其他=1）。初型按 jscpd kind：exact→T1，renamed→T2；T3 需 `--similarity/--semantic`，本批未跑，只列判真待办。

| 排名 | 位置数 | 优先级域 | 初型 | 家族 | 文件（节选） | 判真待办 |
|---:|---:|---|---|---|---|---|
| 1 | 19 | 5 | T2 | `dashcollect.Options` 字段逐项接线 | `cmd/bridge/db_dash_collect.go`, `internal/credbroker/keystore.go`, `internal/dash/*`, `internal/lanelledger/backfill.go`, `internal/lanequeue/dispatcher.go`, `internal/preflight/preflight.go` | 查是否应复用单一 Options 构造/嵌入；先判真，不抽 |
| 2 | 18 | 5 | T2 | 实体字段 `strings.TrimSpace` 归一化 | `internal/backtest/relations.go`, `internal/channelhealth/config.go`, `internal/credbroker/audit.go`, `internal/lanequeue/store.go` | 判是否共享 normalize helper；注意字段语义可能不同 |
| 3 | 13 | 4 | T2 | dash executor/probe 卡片字段拷贝 | `internal/dash/executors.go`, `internal/dash/probe_tier.go` | 判是否同一视图模型；探活链优先 |
| 4 | 9 | 5 | T2 | SQL upsert 列清单 | `internal/bridgedb/dash_sources.go`, `dynconc.go`, `executor_telemetry.go`, `heartbeat.go`, `sched_telemetry.go`, `internal/credevents/secrets.go`, `internal/lanelledger/eval.go` | 对照 schema 判是否同一 policy 多真相源 |
| 5 | 9 | 5 | T2 | `dashcollect.Options` 第二变体 | `cmd/bridge/db_dash_collect.go`, `internal/dash/settings.go`, `unified_sources.go`, `internal/providerstatus/providerstatus.go` | 同 #1 |
| 6 | 8 | 5 | T2 | 原子临时文件写（CreateTemp/Chmod/Write/Sync/Rename） | `cmd/bridge/transcript.go`, `internal/placement/placement.go`, `internal/sched/{affinity,colab,lease,policy}.go`, `internal/taskqueue/taskqueue.go`, `internal/agents/spec.go` | 最强共享 helper 候选；判真后另行抽取，不在本路做 |
| 7 | 8 | 5 | T2 | 原子写续段（Write/Close 错误路径） | 同上 | 同 #6 |
| 8 | 7 | 5 | T2 | 原子写（`.spec-*.json`） | `internal/agents/spec.go`, `internal/sched/*`, `internal/placement`, `internal/taskqueue` | 同 #6 |
| 9 | 7 | 5 | T2 | 原子写续段 | `internal/execstate/reporter.go`, `internal/relayctl`, `internal/sched/*` | 同 #6 |
| 10 | 6 | 5 | T2 | `dashcollect.Options` 赋值 | `cmd/bridge/db_dash_collect.go`, `internal/dash/*` | 同 #1 |
| 11 | 6 | 5 | T2 | TrimSpace 归一化 | `internal/backtest/*`, `internal/credbroker/audit.go`, `internal/lanequeue/store.go` | 同 #2 |
| 12 | 5 | 5 | T2 | Dockerfile `_logical_lines` helper | `deploy/check_mcp_relay_override.py`, `deploy/test_dockerfile_*.py` | 合并为一个 helper；判真 |
| 13 | 5 | 5 | T2 | session 表 DDL | `internal/bridgedb/schema.go`, `internal/credevents/schema.go` | 两个 schema 真相源，逐列判真 |
| 14 | 4 | 5 | T2 | Dockerfile helper 第二组 | `deploy/test_dockerfile_*.py` | 同 #12 |
| 15 | 4 | 5 | T2 | 原子写续段 | `cmd/acp-remote/artifact_breaker.go`, `internal/placement`, `internal/sched/lease.go`, `internal/taskqueue` | 同 #6 |

只列嫌疑与待办，**不下删除结论**。上表 #1/#2/#4 属于“同一政策在多个真相源”的风险面，token 克隆只能提示，不能代替政策判真。

## 4. Baseline 与门语义

- baseline：`scripts/jscpd-baseline.json`，jscpd 原生格式：

```json
{
  "version": 2,
  "fingerprints": { "<16-hex jscpd clone fingerprint>": 1 },
  "_meta": {
    "schema": "jscpd-shadow-baseline-meta/v1",
    "tool": "jscpd 5.4.4",
    "owner": "bridge-duplicate-lane",
    "reviewed_at": "2026-12-21",
    "expires_at": "2027-03-21",
    "update_command": "scripts/jscpd-shadow.sh --update-baseline",
    "check_command": "scripts/jscpd-shadow.sh [--strict]"
  }
}
```

- 指纹稳定性：jscpd 指纹由**文件对 + 匹配内容**决定，行号漂移不变。selftest 实测：在 `a/orig.go` 顶部插入 4 行后，旧文件对不再报 new；把同一内容复制到新文件对 `c/other.go` 则报 new。
- 当前 baseline：1356 个克隆 pair，去重后 1324 个指纹（部分指纹 count>1）。owner `bridge-duplicate-lane`，复审日期 2026-12-21，过期 2027-03-21（过期只告警，不单独卡门）。
- 更新命令：`scripts/jscpd-shadow.sh --update-baseline`（会把当前全部克隆接受为 baseline，更新前先看新克隆列表）。
- 门语义：
  - 默认 shadow：记录 `FAIL` 但不卡，rc=0；
  - `--strict`：有新增克隆 rc=1；无 baseline 时为 `UNKNOWN`，rc=3；全 PASS rc=0；
  - `UNKNOWN` 不等于 PASS。
- `scripts/jscpd-shadow.sh --scan` 只跑检测、不读 baseline；`--out DIR` 指定结果目录。

## 5. 结果 JSON 与 check DB 7476 对齐

`fix/check-tracking-db-20261221` 分支不存在，取不到 7476 ingest 规格，因此按可映射字段输出，**映射未核验**。本路 schema：`jscpd-shadow-check/v1`，落在 `$OUT/jscpd-shadow-run.json`。

| 本路字段 | 7476（推测/未核验） | 说明 |
|---|---|---|
| `run.tool` / `run.mode` / `run.blocking` | run 元数据 | `mode=shadow|strict`；shadow 时 `blocking=false` |
| `run.started_at` / `run.duration_ms` / `run.rc` | run 时间/耗时/退出码 | rc 0/1/3 |
| `run.min_tokens` / `run.min_lines` | run 配置 | 50/5 |
| `run.baseline.{path,present,fingerprints,reviewed_at,expires_at,expired}` | run 元数据扩展 | 过期只是提示 |
| `summary.{total,PASS,FAIL,UNKNOWN}` | 汇总 | `FAIL`=新增克隆；`UNKNOWN`=无 baseline |
| `cases[].case_id` | case id | `jscpd-<cloneHash>-<n>` |
| `cases[].fingerprint` / `content_hash` | 每簇指纹 | 取自 SARIF `jscpdCloneHash/v1` / `properties.clone_hash` |
| `cases[].files[]` | 文件+行 | 主位置 + relatedLocations |
| `cases[].status` | PASS/FAIL/UNKNOWN | shadow 下 FAIL 也标 `blocking=false`；`cases[]` 只列非 PASS 簇，PASS 只计入 `summary` |
| `cases[].format` / `kind` / `tokens` | 分类/规模 | exact/renamed |

若 7476 落地后字段名不同，按上表改 wrapper 的最后一个 jq 输出即可，检测与 baseline 不受影响。

## 6. 与 7477 `check.sh` 的合并序

- 2026-12-21 实查：`fix/check-sh-entry-20261221` 不存在，仓内也没有 `check.sh`。
- 因此本路先提供独立入口 `scripts/jscpd-shadow.sh`，不另立第二套门定义。
- 合并序：本路可先进；7477 落地后，`check.sh` 把 `scripts/jscpd-shadow.sh` 作为一个步骤调用（shadow 默认，strict 由 check.sh 的策略参数决定），baseline/结果 JSON 格式不变。若 7477 先落，则本路接到其入口/输出规格上。

## 7. 冒烟证据（真跑，命令 + rc + 时长 + 簇数）

jscpd 版本与安装：

```
$ jscpd --version
jscpd 5.4.4
$ npm install --prefix /tmp/lane-jscpd-1341/jscpd-tool jscpd@5.4.4 --no-audit --no-fund
added 2 packages in 2s
```

全仓检测（50/5，最终配置）：

```
$ jscpd . -c .jscpd.json -k 50 -l 5 -o <out>
RC=0 MS=1974 clusters=1356 dup_lines=13478 pct=5.716491216164632 files=668
```

baseline 更新（第一次）：

```
$ scripts/jscpd-shadow.sh --update-baseline --out /tmp/lane-jscpd-1341/baseline-run
Baseline ... updated: 1356 fingerprints added, 0 removed (1356 total)
jscpd-shadow: action=update total=1356 duplicatedLines=13478 percentage=5.716491216164632 sources=668
RC=0 MS=2695
```

baseline 更新（第二次，幂等）：

```
Baseline ... updated: 0 fingerprints added, 0 removed (1356 total)
added=0 removed=0
```

shadow / strict 全仓：

```
$ scripts/jscpd-shadow.sh --out <out>
jscpd-shadow: mode=shadow ... fingerprints=1324
jscpd-shadow: total=1356 PASS=1356 FAIL=0 UNKNOWN=0
jscpd-shadow: SHADOW: 0 new clone(s), not blocking (rc=0)
RC=0 MS=2138
JSON_VALID=yes

$ scripts/jscpd-shadow.sh --strict --out <out>
jscpd-shadow: total=1356 PASS=1356 FAIL=0 UNKNOWN=0
jscpd-shadow: STRICT PASS (no new clones)
RC=0 MS=2134
JSON_VALID=yes
```

无 baseline 的 strict（三态）：

```
$ JSCPD_BASELINE=/tmp/lane-jscpd-1341/nope.json scripts/jscpd-shadow.sh --strict
jscpd-shadow: total=1356 PASS=0 FAIL=0 UNKNOWN=1356
jscpd-shadow: STRICT UNKNOWN (no baseline)
RC=3 MS=2836
```

先失败夹具（实现前）：

```
$ ./scripts/jscpd-shadow-selftest.sh
./scripts/jscpd-shadow-selftest.sh: line 70: /work/bridge-jscpd-1341/scripts/jscpd-shadow.sh: No such file or directory
SELFTEST FAIL: baseline update failed
RC=1
```

同一夹具修后转绿：

```
$ ./scripts/jscpd-shadow-selftest.sh
SELFTEST PASS: new clones named, baseline quiet, shadow rc=0, strict rc=1, line shift stable
RC=0 MS=2124
```

PASS_TO_PASS（逐条真跑）：

| # | 检查 | 结果 |
|---:|---|---|
| 1 | `bash -n scripts/jscpd-shadow.sh` | rc0 |
| 2 | `bash -n scripts/jscpd-shadow-selftest.sh` | rc0 |
| 3 | `jq empty .jscpd.json scripts/jscpd-baseline.json` | rc0 |
| 4 | selftest（新克隆点名/旧克隆不红/shadow 0/strict 1/行号平移） | PASS |
| 5 | 全仓 shadow | rc0，PASS=1356 FAIL=0 |
| 6 | 全仓 strict（有 baseline） | rc0 |
| 7 | strict（无 baseline） | rc3，UNKNOWN=1356 |
| 8 | baseline 更新幂等 | added=0 removed=0 |
| 9 | 结果 JSON `jq -e .` | 通过 |

## 8. 盲区

- **同一政策多个真相源**：如 `dashcollect.Options` 接线、两套 manifest 读取、`bridgedb`/`credevents` 两套 schema DDL。token 克隆只能提示“长得像”，看不出哪个是权威源，也看不全政策语义。
- **T4 语义克隆**：本批未跑 `--semantic`（需要下载 548MB 本地模型或外部 embeddings API；本路未取模型），也没有 T3 的 `--similarity` 证据。只对 T1/T2 token 克隆负责。
- **跨语言 Go↔Python**：jscpd 按语言 tokenize，不跨语言比较；跨语言拷贝靠 7459-7469 盘点 + 帽登记，本路不替代。
- 测试默认豁免（`*_test.go`、`test/`、`tests/`），测试里的克隆不在 baseline；需要时单列跑。
- 生成代码/夹具/vendor/迁移历史按配置排除；`.pi`/`.claude` 的 skill 载荷拷贝只扫描 `deploy/skills` 一份，跨 harness 的重复被当作 vendoring。
- Markdown/docs 不扫，文档代码块不在范围内。
- 阈值下限：<50 tokens 的克隆不可见；20/2 档证明更低阈值噪声极大。
- jscpd 为 linux-x64 原生二进制；其他平台需对应包。
- baseline 是当前状态的棘轮，不是质量判决；它把现有 1356 个 pair 全部视为存量。指纹是 16-hex，理论上可能碰撞，实际未观测。
- 过期日期只是提示，不阻塞。

## 9. 三仓扩法

1. **复用同一个 wrapper**：`scripts/jscpd-shadow.sh` 已支持 `JSCPD_ROOT`、`JSCPD_CONFIG`、`JSCPD_BASELINE`、`JSCPD_OUT`，不需要复制脚本（selftest 就是用临时 root 跑的）。
2. **每仓一份 `.jscpd.json`**：排除项按该仓实际目录写理由（生成物/vendor/夹具/迁移历史/测试策略），不照抄 bridge 的路径。
3. **每仓独立 baseline**：路径相对各仓，绝不跨仓共享 baseline；各自 owner/复审日期。
4. **同一工具版本**：三仓都用 jscpd 5.4.4（同一安装缓存或各自 pin），否则指纹语义不可比。
5. **同一结果 schema**：都用 `jscpd-shadow-check/v1`，接入 7476 ingest 时一仓一条 run，另加聚合视图。
6. **跨仓克隆单列**：单仓扫描看不到仓与仓之间的拷贝；需要时把三仓并到一个扫描根、合并 baseline，或继续用 7459-7469 盘点 + 帽登记。
7. **合并序**：每仓先 shadow，strict 只在新克隆处理完后开；不设全仓重复率帽。

## 10. 新问题与既存红的分开判

- 既存红：本仓没有 `check.sh` 或 jscpd 门，故没有“既存红”可对照；本路不修改业务代码，也没有引入产品侧红。
- 新问题：`.jscpd.json` 的 `_exclusion_reasons` 会触发 jscpd 的一次 `unknown field` 告警（jscpd 不支持注释）；这是已知展示性告警，扫描照常。无阻塞问题。
- beta 在本路期间从 `478f2bd8` 前进到 `ed80073e`（+4 commits）；本分支只推自己，未追 rebase。

## 11. 复用 / 新建

- 复用：jscpd 5.4.4 原生 baseline 指纹与 `--new-only`、SARIF `jscpdCloneHash/v1`、`jq`、现有 `/work` 隔离 clone 与 broker remote。
- 新建：`.jscpd.json`、`scripts/jscpd-shadow.sh`、`scripts/jscpd-shadow-selftest.sh`、`scripts/jscpd-baseline.json`、本报告。
