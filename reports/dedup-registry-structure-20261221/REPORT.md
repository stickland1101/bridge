# 克隆簇登记表 + 代码结构量化 (PLAN §2 两项合并)

- 分支: `fix/bridge-dedup-registry-structure-20261221` (只推本分支)
- 隔离工作区: `/work/bridge-registry-1447`；会话目录 `/tmp/lane-registry-1447/`
- 基线: `origin/beta` = `ed80073e102e325f1c8a5205282f73efa3220c34` (ls-remote 实核, 2026-12-21)
- 输入 (均**未**合入 beta, 按分支头 `git show` 读取, 不复制其分支):
  - 7459 bridge-dedup: `fix/bridge-dedup-inventory-20261221` = `7939c0b40383c2a1d72e57221ede4e3676f042fd`
  - 7474 lifecycle-amnesty: `fix/lifecycle-amnesty-registry-20261221` = `62677ed41e76bffa3155d14c9efc6b08eae075c2`
  - 7479 jscpd baseline: `fix/jscpd-baseline-shadow-20261221` = `0168a7966b214bdc8559e98d94e48b1144972c40`
- 性质: **只新增登记/报告/扫描脚本**。零存量抽取、零删代码、零部署、零 beta/main 合并。本路未执行任何替换。

## Gate0 (正面核落点)

| 项 | 实测 | 结果 |
|---|---|---|
| hostname | `82be358eead6` | 不是控制面 `hcss-ecs-47d5`，继续 |
| `/work` | 存在，含 `bridge` 等隔离 clone | 继续 |
| 目标仓 | `/work/bridge-registry-1447` 由 `/work/bridge` clone | `git rev-parse --show-toplevel` 通过 |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | 经 `url.…insteadOf` 指向 broker，未直连 github.com |
| df | `overlay 108G 4.1G 104G 4% /` | 充足 |
| 凭据 | 只在 broker remote/capability 中；本报告与提交不含任何值 | 未抄、未记 |

基线头实核 (会动，写明):

```
ed80073e102e325f1c8a5205282f73efa3220c34  refs/heads/beta
7939c0b40383c2a1d72e57221ede4e3676f042fd  refs/heads/fix/bridge-dedup-inventory-20261221
62677ed41e76bffa3155d14c9efc6b08eae075c2  refs/heads/fix/lifecycle-amnesty-registry-20261221
0168a7966b214bdc8559e98d94e48b1144972c40  refs/heads/fix/jscpd-baseline-shadow-20261221
```

`git merge-base --is-ancestor <input> origin/beta` 对三条输入均为**否** (NOT_MERGED)，因此没有直接读 beta 里的版本，而是按上述头读取。

---

## 1. 登记表 (交付 ①)

### 1.1 表与格式

- 文件: `docs/clone-registry.md`
- 工具: `scripts/clone-registry.py` (`validate` / `scan` / `selftest`)
- 与 7474 lifecycle registry **同一 9 列行格式**:
  `Name | Type | Owner | Status | Found | Expires | Exit | Evidence | Signal`
- 同表语义也照搬: 到期不登记即默认可拆/删；延期须新证据+新日期；过期只派 lane 不卡构建；owner 是非空链名 (`keeper` = 暂无 owner)；`UNKNOWN` 不等于 PASS。
- 克隆扩展: `Type` 增加 `clone-t1/t2/t3/t4/config/xlang`；`Status` 机器校验为
  `<judgement>; n=…; chg=…; inc=…; prio=…`，其中 `prio = chg * inc`。
  - `n` = 处数 (位置数，不是行数)
  - `chg` = 90 天内触碰 Evidence 所列代码路径的提交数 (只算列出的路径，故是下界)
  - `inc` = 事故关联代理分级 (1 无 fix 提交, 2 = 1-4, 3 = ≥5)；是代理，不是已核实事故链
  - **优先级 = 事故关联 × 变更频率，不按行数**
- `Exit` 以处置开头: `extract` (抽模块) / `single-writer` (单写者) / `generate` (生成) / `keep` (保留+理由) / `delete` (删除)。
- 保留必须给合法理由；例如 `writejson-header` 的 header/status 是契约差异，`session-table-ddl` 的两个 schema 真相源未逐列判定前不能按 token 形状合并。

### 1.2 登记结果

22 簇: `clone-t1=8 clone-t2=9 clone-config=3 clone-t3=1 clone-xlang=1`；
处置: `extract=13 keep=6 single-writer=2 generate=1`。

扫描优先级前列 (`python3 scripts/clone-registry.py scan`，非行数排序):

| PRIO | CHG | INC | N | TYPE | NAME |
|---:|---:|---:|---:|---|---|
| 414 | 138 | 3 | 8 | clone-config | writejson-header |
| 303 | 101 | 3 | 11 | clone-t3 | errclass-taxonomy |
| 180 | 60 | 3 | 19 | clone-t2 | dashcollect-options-wiring |
| 171 | 57 | 3 | 24 | clone-config | sqlite-dsn-open |
| 162 | 54 | 3 | 44 | clone-t2 | atomic-file-write |
| 138 | 46 | 3 | 1 | clone-t1 | executor-probe-health |
| 117 | 39 | 3 | 4 | clone-t1 | sqlite-migration-runner |
| 105 | 35 | 3 | 2 | clone-t1 | errclass-standalone-code |
| 102 | 34 | 3 | 4 | clone-t2 | cred-env-onoff |
| 96 | 32 | 3 | 2 | clone-config | schema-ddl-shape |

读法: 优先级高不等于“应抽取”。`writejson-header` 排第一但处置是 `keep`，因为高变更×高事故关联意味着“若误合并代价最大”，应先证明契约再动。`atomic-file-write` 处数最多 (44) 但优先级第 5，正是“不按行数/处数排序”的体现。

### 1.3 T1-T4 口径与证据边界

- T1 逐字、T2 改名: 7479 已用 jscpd `exact`/`renamed` 给出 token 证据；本表照登。
- T3 近义/结构、T4 语义: 7479 **未跑** `--similarity/--semantic` (语义模型需外取)，本表只登 `clone-t3` 且标 `unknown/looks-alike` + 7 天到期，不宣称已判真。
- 跨语言: jscpd 按语言 tokenize，不能跨语言比较；`xlang-env-truthy` 只作候选登记，处置 `keep`，等 T4 证据。

---

## 2. 结构量化 (交付 ②)

脚本: `scripts/bridge-structure-metrics.py`；完整输出: `reports/dedup-registry-structure-20261221/structure-metrics.txt`。
**复用** 7479 的 jscpd baseline 与 7474 的 lifecycle dead-code 行，**没有重跑全仓 jscpd**。

### 2.1 包数 / 行数

| 指标 | 实测 (beta `ed80073e`) |
|---|---|
| Go 包 | 100 |
| Go 文件 | 1094 (非测试 486，测试 608) |
| Go 行数 | 328,183 (非测试 185,980，测试 142,203) |

与 7459 在旧基线 `e7ce9f6` 的 1089 文件 / 326,391 行相比，beta 已 +5 文件 / +1792 行；结构数字只对本次头有效。

行数 top 10 (总行/产品行/测试行):

```
  41512  19869  21643 cmd/acp-remote
  37875  23326  14549 internal/dash
  28354  17792  10562 cmd/bridge
  27112  12497  14615 internal/credbroker
  26412  14963  11449 internal/sched
  10659   5601   5058 internal/lanequeue
   9997   4827   5170 internal/server
   9978   4919   5059 internal/sessionclient
   9931   7122   2809 internal/bridgedb
   9917   4171   5746 internal/relay
```

### 2.2 依赖边

- 内部 import 边: **254**，涉及 91 个包。
- fan-in 前 5: `fslock` 19、`bridgedb` 12、`client` 12、`credbroker` 8、`proto` 8。
- fan-out 前 5: `cmd/bridge` 57、`cmd/acp-remote` 28、`internal/dash` 27、`internal/server` 14、`internal/dashcollect` 9。

用途: 抽取模块前先看 fan-in/fan-out；例如 `fslock` 已是高 fan-in 的共享底座，配套的原子写原语放进同一层比新建孤岛更合理。

### 2.3 死代码嫌疑

包级嫌疑 (无产品 importer): **11** 个，其中 test-only 2、无任何 importer 9。

```
no-importer internal/infra2accept
no-importer internal/mailbox
no-importer internal/mcpregistry
no-importer internal/memtune
no-importer internal/mode
no-importer internal/skills
 test-only  internal/testsock
 test-only  internal/v1ref
no-importer test/a2a
no-importer test/a2a/cmd/golden
no-importer test/a2a/stub
```

这是**嫌疑不是判决**: build tag、注册式/动态使用、测试专用库、未来接口都会造成假阳性；本路不删任何包。`internal/mailbox` 在 Go 代码里 0 import (仅注释提及)，值得单列复核。

复用输入:

- jscpd baseline (7479): 1356 个 pair / 1324 个去重指纹，owner `bridge-duplicate-lane`，expires `2027-03-21`。
- lifecycle dead-code (7474): 7 行 (`legacy-exec-session-path`、`db-legacy-switches-enable-dual-write-read`、`colab-pool-v1-expires-field`、`cred-audit-jsonl-legacy`、`legacy-lanequeue-sqlite`、`dash-legacy-jsonl-import`、`events-table-unreferenced-kinds`)。

---

## 3. 试点簇全流程计划 (交付 ③，只出计划，不执行替换)

选择: **错误分类簇**。理由: 全仓搜 `ensureDB/EnsureDB/ensure_db` 为 **0 命中** (不缺代码，不硬造)；错误分类有实证的 T1 小簇 `hasStandaloneCode` ×2 (`internal/tasklog/tasklog.go:589`、`internal/sessionclient/pump.go:329`，6 个调用点)，外面套着更大的 T3 分类族 (`errclass-taxonomy`, 11 处)。

### 3.1 不变量 (先写死，后改代码)

1. 每个现有输入的错误码逐字不变；`ClassifyError` 的兜底仍是非空 `remote_error`。
2. `429/503/137` 必须仍是“独立数字”判定，端口/序号里的数字不能误判。
3. 分类优先级不变 (异常断开在 429/503 之前，显式协议类不被 stderr 覆盖)。
4. 不改变任何调用方的默认值、超时、日志字段。
5. 一次只搬“纯函数”，不搬状态机与策略表。

### 3.2 步骤

**S0 夹具 (failing first)**

- 新建 `internal/errclass/testdata/classify_cases.jsonl`，字段: `id, kind(reason|stderr|code), input, want_current, note`。
- 用例来源: 现有代码注释与测试的边界，脱敏后只留错误文本:
  `127.0.0.1:35036` (端口含 503 数字)、`127.0.0.1:42998`、`ws close 1006`、`exit 137 OOM`、`model overloaded 503`、`queued timeout`、`cred spawn rejected:`、`start_failed:`、`unknown_session`、空串、超长 stderr 尾部。
- 采集方式: characterization harness 调用**两处旧实现**并记录输出；夹具先提交、测试先红 (新包不存在)，再实现。
- 等价断言: 对每条用例 `new == old_tasklog == old_sessionclient`；不等即红并打印三者。

**S1 codemod (shim，不删)**

- 新建 `internal/errclass/standalone.go` + `standalone_test.go`，函数体逐字搬 `hasStandaloneCode`，只改包名与注释。
- 两个旧函数保留签名，函数体改为 `return errclass.HasStandaloneCode(s, code)`；旧实现复制进各自 `_test.go` 作 `legacyHasStandaloneCode` 仅供等价测试。
- 不在这一步动 `ClassifyError` / `ClassifyStderr` 的分类表。

**S2 分片 (每片独立可回滚)**

| 片 | 范围 | 门 |
|---|---|---|
| S2a | `internal/tasklog` shim | `go test ./internal/errclass ./internal/tasklog` |
| S2b | `internal/sessionclient` shim | `go test ./internal/errclass ./internal/sessionclient ./cmd/acp-remote` |
| S2c (go/no-go) | T3 分类表是否合并 | 先补 `--similarity`/T3 证据；无证据则 **no-go**，保持 `errclass-taxonomy` 为 keep |

**S3 删除门**

- 前置: S2a+S2b 全绿、等价夹具 100% 相同、`rg 'func hasStandaloneCode'` 恰好 1 处 (共享实现)。
- 门脚本 `scripts/check-errclass-single-source.sh` (计划): 统计定义数、调用点、跑 `go test`，任一不满足 rc=1 并打印 file:line。
- 通过后才删两个旧函数体；删除提交必须只含删除与调用点，不混重构。
- 回滚: 每片一个提交，revert 该片即恢复旧实现；无数据迁移。

**S4 防复活**

- 登记表已有 `errclass-standalone-code` 行 (owner/expiry/处置)；过期由 keeper 派 lane。
- jscpd strict 只能拦住“新指纹”；同一文件对复活可能命中旧 baseline，所以必须加符号级门 (S3 脚本) 作为第二道。
- 新克隆出现时，门输出 file:line 并指向本登记行；不允许“先加 baseline 再说”。

**明确未做**: 本路没有建 `internal/errclass`、没有改任何产品文件、没有删任何代码；以上只是计划。

---

## 4. 冒烟 (真跑，命令 + rc)

登记表自测 (负夹具先红，正夹具后绿):

```
$ python3 scripts/clone-registry.py selftest
GREEN positive fixture: 3 rows valid
RED  missing-field: line 4: expected 9 fields, got 8
RED  bad-prio: mini-clone: prio=7 != chg=3 * inc=2
RED  no-owner: mini-clone: missing Owner (use keeper when unowned)
RED  bad-disposition: mini-clone: Exit must start with one of ('extract', 'single-writer', 'generate', 'keep', 'delete'), got 'maybe: shared helper'
RED  expires-too-far: mini-pending: Expires 2027-01-04 is 14d after 2026-12-21, max for clone-t3 is 7d
RED  no-fileline: mini-clone: Evidence needs file:line, got 'inventory says two places'
rc=0
```

真实登记表:

```
$ python3 scripts/clone-registry.py validate
GREEN registry=docs/clone-registry.md rows=22 clone-config=3 clone-t1=8 clone-t2=9 clone-t3=1 clone-xlang=1
rc=0

$ python3 scripts/clone-registry.py scan
...
drift_rows=0 missing_evidence_files=0 expired_rows=0
rc=0
```

缺字段红夹具 (临时文件，不入仓):

```
$ python3 scripts/clone-registry.py validate /tmp/lane-registry-1447/bad-registry.md
RED line 45: expected 9 fields, got 8
rc=1
```

结构量化:

```
$ python3 scripts/bridge-structure-metrics.py \
    --jscpd-baseline /tmp/lane-registry-1447/inputs/jscpd/jscpd-baseline.json \
    --lifecycle-registry /tmp/lane-registry-1447/inputs/lifecycle/lifecycle-registry.md
rc=0   # 输出见 reports/dedup-registry-structure-20261221/structure-metrics.txt
```

语法:

```
$ python3 -m py_compile scripts/clone-registry.py scripts/bridge-structure-metrics.py
rc=0
```

## 5. PASS_TO_PASS (逐条)

| # | 检查 | 命令 | 结果 |
|---:|---|---|---|
| 1 | 登记表自测 (6 红 + 1 绿) | `python3 scripts/clone-registry.py selftest` | rc0 |
| 2 | 真实登记表校验 | `python3 scripts/clone-registry.py validate` | rc0，22 行 |
| 3 | 缺字段夹具必须红 | `python3 scripts/clone-registry.py validate /tmp/.../bad-registry.md` | rc1 (预期) |
| 4 | 扫描无漂移/无缺文件/无过期 | `python3 scripts/clone-registry.py scan` | rc0，drift=0 missing=0 expired=0 |
| 5 | 结构量化可跑 | `python3 scripts/bridge-structure-metrics.py …` | rc0 |
| 6 | 脚本语法 | `python3 -m py_compile scripts/clone-registry.py scripts/bridge-structure-metrics.py` | rc0 |
| 7 | 空白/冲突标记 | `git diff --check` | rc0 |
| 8 | 零产品代码改动 | `git diff --stat origin/beta -- '*.go'` | 空 |
| 9 | 零输入分支改动/零 beta 合并 | 只在本分支提交；未 push main/beta | 见结算 |

`UNKNOWN` 项 (不当作 PASS): T3/T4 语义判定、跨语言 T4、inc 的真实事故链、beta 后续漂移。

## 6. 全流程节 (资源 / 不存在 / 空 / 旧 / 坏 / 欠账)

**碰的资源**

- 仓库: `/work/bridge` → 隔离 clone `/work/bridge-registry-1447`；只推 `fix/bridge-dedup-registry-structure-20261221`。
- git 对象/历史: 读 4 个分支头、90 天提交历史；**不改写历史**，不 rebase 输入分支。
- 输入文件: 7459 的 3 个报告文件、7474 的 registry+validator、7479 的 baseline+报告+脚本，全部用 `git show` 读到 `/tmp/lane-registry-1447/inputs/`。
- 工具链: go1.27.5、python3.13、git 2.43、jq 1.7；未装/未跑 jscpd。
- 新增仓内文件 (只这 4 个): `docs/clone-registry.md`、`scripts/clone-registry.py`、`scripts/bridge-structure-metrics.py`、`reports/dedup-registry-structure-20261221/{REPORT.md,structure-metrics.txt}`。
- 通知: `lane_notify` 只用 lane id 与摘要，不含凭据。

**不存在怎么办**

- 输入分支未合 beta: 按 ls-remote 头 `git show` 读取；若分支也不存在 → 该输入记 `UNKNOWN`，不填 0。
- `ensureDB` 不存在: 如实记录 0 命中，改用错误分类试点，不硬造。
- jscpd 工具/模型不存在: 不重跑全仓，不下载语义模型；T3/T4 记 pending。

**空怎么办**

- 空登记表: 校验器报 `no registry rows found` (红)。
- 空 jscpd baseline / 空 dead-code: 脚本打印 `EMPTY(... not a pass)`，不当作 0 通过。
- 空 Evidence: 校验器红。

**旧怎么办**

- 输入报告基于旧 beta (`e7ce9f6`/`478f2bd8`)，行号会漂移: 登记表写输入头，`scan` 只核路径存在，不把行号当稳定键。
- 本路基线是当前 beta `ed80073e`；不追着 beta rebase，结算时以推送头为准。

**坏怎么办**

- 坏/缺字段登记行: 校验器 rc1 并给行号；坏 JSON/坏 lifecycle 输入: 结构脚本记 `UNKNOWN (unreadable)`，不中断其它段。
- 坏 remote: 先查 `insteadOf`，手动补 GitHub→broker rewrite 后隔离 clone；仍不通则 blocked 停写 (本路未触发)。
- 坏证据 (路径不存在): `scan` 计入 `missing_evidence_files`，不静默忽略。

**欠账 (不在本路做)**

- T3/T4 语义证据、跨语言 T4；`inc` 只是提交主题代理，需后续接事故/工单数据。
- `chg` 是 Evidence 子集的下界，不是全簇改动量。
- 登记表与 7474 lifecycle registry 仍是两个文件 (7474 未合入)；合入后需决定是否并表或保持 companion。
- 试点未执行: 没有 `internal/errclass`，没有删除门脚本，没有防复活 CI 接线。
- 结构死代码只是包级嫌疑，未做函数级 census；`internal/mailbox` 等需 owner 复核。
- jscpd 门未接到 `check.sh` (7477 分支不存在)。

## 7. 新问题

- 无阻塞/事故级新问题。
- 自查发现并已修复: `scan --update` 首次实现把 Status 写进了 Expires 列 (索引 5 应为 3)，导致 19 行 Expires 被覆盖；已改正索引、按类型恢复 Expires、重跑 `scan --update`，现在 `validate` 绿且 `scan` 0 漂移。该临时状态未推送。
- 结构性观察 (非故障): 7474/7479 未合 beta，登记与量化只能以 companion 文件和可选输入存在；`internal/mailbox` 无 Go importer；`writejson-header` 优先级最高但应保留。

## 8. 结算

- 分支: `fix/bridge-dedup-registry-structure-20261221` (from `origin/beta` `ed80073e`)，只推本分支；未合 beta/main，未部署，未进本班，未碰 7483/7454/7482/7461/7494/7495/7491/7487 的在飞文件。
- 交付: 登记表 + 校验/扫描脚本 (自测含缺字段红夹具) + 结构量化脚本与输出 + 本报告 + 试点全流程计划 (未执行)。
- marker: `BRIDGE-DEDUP-REGISTRY-DONE`
- done 前置: 分支已推且 `ls-remote` 自核头等于本地头之后才发 done。
