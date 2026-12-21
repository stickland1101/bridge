# 存量生命周期大赦登记结算（2026-12-21）

- 任务：`fix/lifecycle-amnesty-registry-20261221`，marker `LIFECYCLE-AMNESTY-DONE`
- 仓：`bridge`；隔离 checkout：`/work/bridge-lifecycle-amnesty`；会话临时目录
  `/tmp/lane-lifecycle-amnesty`（`TMPDIR`）
- 基线：`git ls-remote origin refs/heads/beta` → `080e4719e7c6ba822ff49d3392ce705bdbf3a30d`
  （beta 会动，这是本路开工时的实测头；本路从它切出，只推自己的分支）
- 范围：只登记 + 报告 + 校验脚本。没有删生产、没有改帽值、没有改行为代码、
  没有碰在飞路的载荷（7446/7455/7454/7461/7464/7465/7470、冷启 canary）。

## 1. 交付物

| 文件 | 作用 |
|---|---|
| `docs/lifecycle-registry.md` | 单一真相源登记表：83 行，按 shadow/绕行/帽/双写/死代码/kill switch 分节 |
| `scripts/validate-lifecycle-registry.py` | 登记表校验：缺字段、过期日超窗口、无 owner、帽无 source 标记均红；带负例自检 |
| `reports/lifecycle-amnesty-20261221.md` | 本报告：盘点、风险排序、机器门规格、keeper 周扫、红转绿原文、冒烟 |

复用/新建说明：仓内没有现成的 lifecycle/limits registry（`docs/runtime-policy.md`
是执行端接入契约，`reports/no-self-imposed-limits-20261219.md` 是一次性 A/B 清单，
都不是可扩展的登记表）。因此复用该报告的 A/B 分类口径与
`docs/bridge-unified-db-design.md` 的“单真相源”原则，新建上面三件；
没有建第二套平行的 limits 表。

## 2. 总数（校验脚本 GREEN 输出）

```text
GREEN registry=docs/lifecycle-registry.md rows=83 cap=38 dead-code=7 dual-write=10 kill-switch=11 shadow=9 workaround=8
```

| 类型 | 数量 | 7/14 天复审口径 |
|---|---:|---|
| shadow | 9 | 7 天（2026-12-28） |
| workaround | 8 | 7 天（2026-12-28） |
| cap | 38 | 14 天（2027-01-04） |
| dual-write | 10 | 14 天（2027-01-04） |
| dead-code | 7 | 14 天（2027-01-04） |
| kill-switch | 11 | 永久；每月演练，登记行写下次演练检查点 |
| **合计** | **83** | |

## 3. 逾期风险排序前 10

排序依据：是否仓外不可见、是否涉及在飞修复、是否生产值 UNKNOWN、是否影响
部署链、是否有明确读者。

| 排名 | 登记项 | 类型 | 风险 |
|---:|---|---|---|
| 1 | `control-plane-tmp-deploy-scripts` | workaround | 部署脚本只在控制面 `/tmp`，仓内不可见；证据来源=任务书，具体内容 UNKNOWN |
| 2 | `lanequeue-slot-policy-13-18-8` | cap | 18 硬帽仍在；7454 在飞去 18 帽，本路只登记不碰载荷 |
| 3 | `serve-session-ceiling-legacy-256` | cap | 代码默认已 0，但生产 env 可能是 256；无来源有限值 |
| 4 | `serve-max-jobs-sessions-legacy-2-4` | cap | 代码默认已 0，但生产/旧 exe 可能是 2/4；无来源有限值 |
| 5 | `onboard-max-concurrent-legacy-2` | cap | onboard/enrol 旧值可能是 2；无来源有限值 |
| 6 | `lane-queue-db-empty-deprecated` | dual-write | 空库仍被读侧当路径存在；已定废弃但未退役 |
| 7 | `mcp-relay-lane-notify-override-bind` | workaround | lane_notify 覆盖靠单文件 bind；丢 bind 就吃旧聚合器（有启动自检） |
| 8 | `collect-dash-per-minute-cron` | workaround | 采集靠手装每分钟 cron；脚本/环境漂移不可见 |
| 9 | `exec-path-mirror-keepalive` | workaround | 每分钟 nsenter 维持路径镜像；serve 重启后靠 keepalive 重建 |
| 10 | `unified-db-dual-write` | dual-write | 统一 DB 与 legacy 双写面最广；读侧未切前 legacy 仍是权威 |

## 4. 无来源帽清单（`source=none`，按 bug 登记）

| 登记项 | 值 | 证据 | 说明 |
|---|---|---|---|
| `serve-max-jobs-sessions-legacy-2-4` | max-jobs 2 / max-sessions 4 | `cmd/bridge/serve.go:46-47` + 任务书 | 代码默认 0；生产值只在任务书/旧部署，仓内无来源 |
| `serve-session-ceiling-legacy-256` | ceiling 256 | `docs/audit-2026-11-22.md:70,209` + 任务书 | 旧审计文档的值，当前代码默认 0；生产是否仍 256 UNKNOWN |
| `onboard-max-concurrent-legacy-2` | max-concurrent 2 | `internal/executor/onboard.go:155-157` + 任务书 | 代码只把负数归 0；2 的来源不可见 |

这些行不是 PASS：登记只保证它们不会“无记录地僵尸”。延期必须给新证据 + 新日期。

## 5. 机器门三 + keeper 周扫（只规格，不实现，等整提后）

### 门 1：登记缺字段红

- 入口：`python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md`。
- 红：字段数不是 9、Name 重复、Type 未知、Owner 空、Status 空、Exit 空、Signal 空、
  Found/Expires 非 `YYYY-MM-DD`、Expires 超过该类型窗口（shadow/绕行 7 天，其余 14 天）、
  kill-switch 没有“每月演练”、Evidence 没有 `file:line` 或 `任务书`、cap 没有
  `source=...`。
- 不红：已过期本身不阻塞构建；keeper 把过期行变成 lane。
- 不引入估算帽、不引入风格门。

### 门 2：新调用 deprecated 红

- 数据：仓内 `scripts/lifecycle-deprecated-symbols.txt`（新建时由登记表 dead-code
  行的符号生成，一行一个 `pkg.Symbol` 或 `file:line` 基线）。
- 规则：基线内的引用数只允许减少；任何新增 `file:line` 或引用数增加 → 红。
- 最小实现：CI 里 `rg -n --no-heading '<symbol>' --glob '*.go'` 与基线比较；
  不要求引入 deadcode 工具（本机 `deadcode`/`staticcheck` 不可用，UNKNOWN）。
- 例外：只允许登记表里有名字的行；例外必须带 registry 行名。

### 门 3：forbidigo 防复活

- 规则：对已删除/已登记要删的字面量与旧开关加 forbid 模式，例如
  `slot_hard_max.*['\"]18`、`Shadow:\s*true` 的新默认、已退役的
  `BRIDGE_DB_ENABLE` 旧读路径、旧 `Expires` 字段的新写入。
- allowlist：只允许 `docs/lifecycle-registry.md` 与对应测试夹具；生产代码命中 → 红。
- 模式必须窄到具体标识符/字面量，禁止用“估算上限”或风格规则卡派发。

### keeper 周扫

- 读哪张表：`docs/lifecycle-registry.md` 的全部数据行（多张表，按
  `| Name | Type | ... |` 表头识别；`scripts/validate-lifecycle-registry.py`
  的解析器可复用）。
- 怎么判到期：取 Expires 的前 10 位日期 `D`；`D <= today` 且 Status 不是
  done/removed → 入账。按 `Name + Expires` 去重（幂等）。
- 动作：给 Owner 派 lane；Owner=`keeper` 时进 keeper 队列。lane 里附
  Name/Type/Found/Expires/Exit/Evidence/Signal。
- 纪律：只入账，不卡构建、不直接删除；删除由 owner lane 带证据执行。

## 6. 验收先行：先红后绿原文（脱敏）

负例（故意坏表：过期日 2027-01-05 超过 14 天、帽缺 source）：

```text
$ python3 scripts/validate-lifecycle-registry.py /tmp/lane-lifecycle-amnesty/bad-registry.md
RED bad-cap: Expires 2027-01-05 is 15d after 2026-12-21, max for cap is 14d
RED bad-cap: cap Evidence missing source=<estimate|external|measured|none|taskbook|user>
BAD_RC=1
```

自检的四个负例 + 正例：

```text
$ python3 scripts/validate-lifecycle-registry.py --self-test
RED  missing-field: line 4: expected 9 fields, got 8
RED  expired-over-14d: mini-cap: Expires 2027-01-05 is 15d after 2026-12-21, max for cap is 14d
RED  no-owner: mini-cap: missing Owner (use keeper when unowned)
RED  cap-no-source: mini-cap: cap Evidence missing source=<estimate|external|measured|none|taskbook|user>
GREEN positive fixture: 3 rows valid
SELFTEST_RC=0
```

正例（本表真跑）：

```text
$ python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md
GREEN registry=docs/lifecycle-registry.md rows=83 cap=38 dead-code=7 dual-write=10 kill-switch=11 shadow=9 workaround=8
RC=0
```

## 7. 冒烟（模块 + 确切命令 + rc/结果）

| 模块 | 命令 | rc | 结果 |
|---|---|---:|---|
| 校验脚本语法 | `python3 -m py_compile scripts/validate-lifecycle-registry.py` | 0 | 无输出 |
| 校验脚本负例/正例 | `python3 scripts/validate-lifecycle-registry.py --self-test` | 0 | 4 个 RED + 1 个 GREEN（原文见 §6） |
| 校验脚本对登记表真跑 | `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md` | 0 | `GREEN ... rows=83 ...`（原文见 §6） |
| 整树构建 | `go build ./...` | 0 | 无输出（既存红：无） |

这是纯登记 + 脚本任务：没有修改生产模块，所以冒烟就是校验脚本真执行 + 对登记表
真跑；没有启动服务或调用生产接口。

## 8. PASS_TO_PASS（逐条真跑）

1. `python3 -m py_compile scripts/validate-lifecycle-registry.py` → rc 0。
2. `python3 scripts/validate-lifecycle-registry.py --self-test` → rc 0（负例全红、正例绿）。
3. `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md` → rc 0。
4. `go build ./...` → rc 0（整树无既存红；本路零行为代码改动）。
5. `git diff --stat origin/beta...HEAD` → 只新增
   `docs/lifecycle-registry.md`、`reports/lifecycle-amnesty-20261221.md`、
   `scripts/validate-lifecycle-registry.py`（提交后自核）。

## 9. UNKNOWN（不等于 PASS）

- 生产 env 的实际帽值（`max-jobs`/`max-sessions`/`ceiling`/`reserve`/`safety`）：
  控制面文件不可见，只能按仓内代码默认 + 任务书登记。
- 11 个 kill switch 的最近一次真实演练时间/结果：UNKNOWN；登记行只写“每月演练”。
- `events` 表按 kind 的读者普查：没有 deadcode 工具，只有 rg 引用计数法；
  当前登记为 UNKNOWN，待门 2 的符号基线补全。
- 控制面 `/tmp` 部署脚本的内容与版本：仓外，UNKNOWN。
- mcp-relay override 在生产容器里的实际 bind：仓内有 `--live` 检查，未在本隔离
  checkout 执行 live docker 检查。

## 10. 新问题

- 发现 3 个无来源帽（§4），已按 bug 登记，不延期掩盖。
- 发现 11 个 kill switch 全部缺演练记录，已登记为“每月演练 + UNKNOWN”。
- 未发现需要立即修复的构建红；`go build ./...` rc 0。

## 11. 护栏自核

- 没有删除任何生产/代码/分支；没有改帽值；没有碰 7446/7455/7454/7461/7464/7465/7470
  或冷启 canary 载荷；没有存量重构。
- 只推 `fix/lifecycle-amnesty-registry-20261221`，不直推 main/beta。
- 凭据只走 capability broker，未写入日志/报告/提交；本报告没有凭据值。
