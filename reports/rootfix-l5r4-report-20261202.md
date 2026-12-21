# ROOTFIX-L5R4 会话失败根治 · 故障注入复验报告

> **保全说明（重建来源）**：原件为控制面 `/tmp/l5r4/ROOTFIX-L5R4-REPORT.md`（**243 行**，`sha256=88250baa322989eff5435dd110ed1a7f3c4a72b06fcd748bee2533fac674d9c7`）。控制面与租约间无共享可写路径（`/home/collin/bridge` 只读、凭据不可跨面传输），故本文件系按会话转录**逐节等价重建**后入库（本文件 **236 行**：逐节等价重建，含首部保全说明区与末行 marker；非逐字节副本）。判定未改判，阈值未放宽。

- 复验时间（UTC）：2026-12-02T10:01:40Z 起，注入窗口 **10:07:00Z – 11:09:31Z**（约 62 分钟），核账至 11:16Z
- 验收方角色：只注入 + 判定，不改代码
- 判定：**ROOTFIX-L5-FAIL**（1 PASS / 2 FAIL / 3 FAIL / 4 FAIL / 5 PASS / 6 PASS / 7 FAIL）
- 被验修复：L3FIX5（bridge 派发排队降级 + 批量分流）、L2FIX3（colab-lab successor 提速 + 容量标定）

## 0. 环境与基线

| 项 | 值 | 取证 |
|---|---|---|
| 控制面主机 | hcss-ecs-47d5，local_root `/home/collin/bridge`，executor 映射 `/work/bridge` | workspace_info |
| bridge 二进制 | `/usr/local/bin/bridge` = `bridge 44ae92a`（不在检出历史内，验收以运行时行为为准） | `bridge --version` |
| acp-remote | 0.1.20，sha256 `195e9141…`，mtime 2026-12-02 09:36；运行中 11×0.1.20 / 10×0.1.19 | `ps` + `sha256sum` |
| codeg-server | PID 1195813，DB `/proc/1195813/root/data/codeg.db` | `ps` |
| 基线（10:01:40Z） | max conv id=**2063**，总数 2063；pending_review 1371 / cancelled **645** / in_progress 47 | 快照 sqlite 查询 |
| 收尾核对（11:16Z） | max conv id=**2098**；pending_review 1406 / cancelled **653** / in_progress 39 | 同上 |
| 采样 | `sample.py` 15s（249 样本）、`watch.py` 2s 时间线 | `/tmp/l5r4/cap_samples.jsonl` / `timeline.jsonl` |
| 凭据 | `/work/gitcred-stage/.git-credentials`、`CODEG_TOKEN`（13 字符）全程未打印 | — |

路径注意：默认 `/home/bridge/.config/bridge/backends.json` 在控制面缺失，所有 `bridge` 命令用 `BRIDGE_CONFIG=/tmp/l5r4/backends.json` 驱动；长动作后台化（MCP 单次 60s 上限）。

---

## 1. 双租约与容量 —— **PASS**

### 1a. serviceable ≥3 占比（阈值 ≥99%）
- 采样窗口 **10:07:30Z → 11:09:31Z**，**249** 个 15s 样本（`/tmp/l5r4/cap_samples.jsonl`）
- serviceable：min **4** / max 6 / mean **4.90**；分布 `{4:54, 5:166, 6:29}`
- **≥3 占比 = 100.0%**（below3 = 0）→ **PASS**

### 1b. warm 租约死后 successor 同 tick 分配（≪900s）
- 10:55:10.4Z kill colab-g（warm）pid 4758
  - 10:55:12.1Z `executor death event name=colab-g reason=abnormal: 1006 abnormal closure (unexpected EOF) probe_failures=3->lost-next`（死亡确认 **4.0s**）
  - 10:55:23Z `death backoff account=cozzy1174 lifetime_s=408 delay_s=120`
  - 10:55:27.8Z `rotation action=UnassignLease` + `action=Alert kind=successor_failed` + **`action=CreateLease lease_id=98a8d540bfb8 backend=colab-h role=warm`**（proxy targets → `colab-e,colab-g,colab-h,colab-i`）
- 实测：**kill→CreateLease = 17.4s**；死亡确认→CreateLease = **15.7s**，≪900s → **PASS**

### 1c. 同因 successor_failed ≤1 次/900s + 告警聚合
`rotation.jsonl`（10:07 之后）行数统计：

| 类别 | 行数 |
|---|---|
| `rotation alert suppressed summary key=successor_failed count=N first=… last=…` | **5**（每 ~15–17min 一行，count 15/28/28/28） |
| `rotation alert suppressed`（逐条重复抑制行） | **0** |
| `rotation alert kind=…`（实际告警） | 13（含 4 条 successor_failed + kill 触发的 lease_unreachable/active_lost） |
| `action=CreateLease` / `UnassignLease` / `executor death` / `death backoff` | 11 / 10 / 10 / 10 |

- 结论①（聚合）：原始条件重复 15–28 次/窗口，全部折进 1 行 summary，**逐条刷屏 0 行** → **PASS**
- 结论②（≤1 次/900s）：实际发射 4 条 / 62min ≈ 1 条/15.5min → **PASS**
- 诚实标注：底层是**同一 warm 租约 id 反复判 lost**（28 次同一 lease_id），属环境 churn（§8），非 28 次独立 successor 失败。

---

## 2. 迁移回归（2a/2b）—— **FAIL**（子用例 PASS，真实会话反例 FAIL）

### 2a. 运行中 kill，迁移 ≤120s + 自动续跑 + 上下文完整（口令 L5R4-KE9Q）—— PASS
- 2 探针（12 步 `sleep 6`，口令 `L5R4-KE9Q`）落 **colab-h**；10:26:24.5Z kill colab-h pid 15856
- `MIGRATE phase=start from=colab **to=colab-d** **dur=750ms** result=transport_abnormal_close`（10:27:19）
- `MIGRATE phase=resume from=- to=colab-d dur=0s result=continue prompt injected: tool_call_without_result`（10:27:31）；另见 `to=colab-g … empty_assistant`
- 两探针均输出 `DONE L5R4-KE9Q`，`STEP-1-12`/`STEP-2-12` 齐全；迁移完成 **66.5s < 120s**；conv 2070/2071 → pending_review

### 2b. 首轮即 kill，同样续跑 + 上下文完整 —— PASS
- 2 探针（STEP-B1/B2）落 **colab-g**，`TURN_ENDS_BEFORE_KILL 0`；kill colab-g pid 2062（prompt 后 20.6s）
- `MIGRATE phase=start to=colab-f dur=739ms/740ms` → `phase=resume result=continue prompt injected: empty_assistant / empty_transcript`
- 两探针 `ALL_DONE 79.5s`、`DONE L5R4-KE9Q`，STEP 序列到 12（eid 01a23653-b49e/e4e1 → pending_review）

### 反例（判 FAIL 依据）：3 条真实会话迁移预算耗尽 → cancelled
| conv | eid | 被 kill 租约 | sessions.jsonl 尾行 | db 终态 |
|---|---|---|---|---|
| 2068 | 01a23647-b3af | colab-g 10:36:49 | 10:36:53/58/37:13/37:43 `DISCONNECT dial … 503`（全打向同一 19015）→ 10:37:43 `phase=done result=resumed` / `phase=died result=transport_abnormal_close` / **`phase=exhausted result=budget_exhausted`**（`to=colab-g`，从未换租约） | **cancelled 10:37:43** |
| 2069 | 01a23648-718d | colab-d 10:46:29 | 10:48:34 `DISCONNECT dial 127.0.0.1:19005: bad handshake (http 503)` ×2 → 10:49:04 `phase=done result=resumed` → `phase=died` → **`phase=exhausted result=budget_exhausted`**（`to=colab-d dur=21m44.6s`） | **cancelled 10:49:04** |
| 2072 | 01a2364a-24b0 | colab-d 10:46:29 | 同上（10:48:34/10:49:04）→ `phase=exhausted result=budget_exhausted` | **cancelled 10:49:04** |

- 共同特征：**没有任何 `phase=start`**（即未选到新租约），重连始终打向已死端口，随后 done→died→exhausted 同秒连发，会话被 cancelled。
- 疑似层：**L3**（`cmd/acp-remote/migrate.go` 迁移目标选择/预算记账：重连重试耗掉预算后不再选新租约，`migrationTarget` 返回 !ok 直接 exhausted）。当时 L2 有 5 条可准入租约（b/e/f/g/h），排除“无候选=环境无容量”。

---

## 3. 批量死亡与分流 —— **FAIL**

### 3a. 批量派 6 探针落 ≥3 不同租约 —— PASS
- 6 探针（`sleep 25; echo P<i>-DONE`），**PLACEMENT = `{colab-d:3, colab-f:1, colab-b:1}`**；探针 3 先 `eid=null` 后补 `01a2365d-6ef2` → conv 2082（延迟绑定成功）

### 3b. kill 承载最多的 executor，全部迁移后完成 —— PASS
- `BUSIEST colab-d 3`；10:46:29.6Z kill colab-d pid 2278
- 探针 1/2/4：`MIGRATE phase=start to=colab-b dur=4.22s/4.23s`；探针 3/5/6 不在该 backend
- 6 条全部 `P1..P6-DONE`；probe5 死后 15.9s、probe6 死后 36.3s 完成；conv 2080–2085 全 pending_review（external_id 非 NULL）

### 3c. 窗口内 infra 造成 cancelled = 0 —— 不成立
- 同一注入（kill colab-d 10:46:29.6Z）导致 **conv 2069、2072 于 10:49:04 被 cancelled**（`phase=exhausted result=budget_exhausted`）
- 综合：**本项判 FAIL**（分流与探针完成达标；infra cancelled=0 被 2069/2072 打破）

---

## 4. 无租约排队（针对 L3FIX5）—— **FAIL**（60s NULL 空壳复现）

### 注入手法
- `bridge sched drain colab-b/e/f/h/i/g/d -for 10m -reason L5R4-item4-no-capacity` → `ADMIT_AFTER_DRAIN` 全 false（colab-a/c cooldown、colab-d/g dead-by-relay、b/e/f/h/i `lease_draining`）
- `DISPATCHED t0=1796209125.25`（**10:58:45.25Z**）；**72.4s** 后 `resume_all`（设计为“短暂无容量，注入后立即恢复”）

### 观测（`/tmp/l5r4/item4.out`）
```
SNAP  0/6/12/18/24/48/54  {"eid": null, "conv": 2091, "status": "connecting", "cfg": false}
SNAP 60  {"eid": null, "conv": null,   "status": null}      ← 连接在 60s 处消失
INIT_TIMEOUT_TOTAL 5      (此前 4)
RESUMED 72.4 → 之后 eid 恒为 None（绑定从未发生）
```
- codeg 日志：`10:59:45.28 INFO [ACP][Pi Remote] Initialize TIMED OUT after 60.005…s`（当日第 5 次）
- DB（快照 sqlite）：
  - conv **2091** `cancelled, external_id=NULL, 10:58:45.250 → 10:59:45.282`（**60.03s**）
  - conv **2092** `cancelled, external_id=NULL, 10:59:10.410 → 11:00:10.478`（**60.07s**，他人派发撞同一无容量窗口）
- 结论：排队未换来“容量恢复后绑定完成”，而是两个 `external_id=NULL` 的 60s cancelled 空壳——本项所禁模式。**FAIL**。

### 根因（代码面）
`cmd/acp-remote/main.go:2113`：
```go
if len(targets) == 0 && dispatchDeferEnabled() && r.waitBudget(f) > 0 {
        r.enableDeferredHandshake()
}
```
- 延迟绑定只在**一个 target 都没有**时启用；本场景是「target 存在但全不可准入（draining）」→ `targets` 非空 → **不进 defer 路径** → 老 `waitForTargets`（静默排队、不应答 `initialize`）→ codeg 60s 握手超时 → NULL 空壳。
- 旁证（无注入时段）：conv **2065** 10:12:24.825 → 10:13:24.849，同样 `external_id=NULL`、恰好 60s；codeg 当日 `03:00:39/03:01:50/03:09:37/10:13:24` 共 4 次 `Initialize TIMED OUT`。
- 疑似层：**L3**（`len(targets)==0` 判定口径过窄 + `waitForTargets` 静默等待无本地应答）。

---

## 5. 网关中断（租约本地封锁 180s）—— **PASS**

### 手法
- 探针落 **colab-g**（eid `01a2366d-cb4f-7631-8a1b-9d09c4ca46c6`，conv 2096，12 步 `sleep 10`）
- 容器内无 iptables，改用 **`/etc/hosts` 覆盖网关域名**（等价“租约本地封锁”，root）：`127.0.0.1 gptload.stickland.top`（真实网关 `https://gptload.stickland.top/v1`，取自 `~/.pi/agent/models.json` providers.gptload.baseUrl）

### 观测（`/tmp/l5r4/item5.out`）
```
11:05:11.1 BLOCK_ON   (hosts 追加 127.0.0.1 gptload.stickland.top)
11:05:15.5 DURING_BLOCK_CURL 000 rc=7  (Failed to connect … Couldn't connect to server)
           代理侧重试：Retrying (attempt 1/8..8/8, waiting 10s/20s/30s…)
11:08:15.6 BLOCK_OFF   (=180.4s)
11:08:19.9 UNBLOCK OK  → CURL_AFTER 401 rc=0（网关恢复可达）
11:08:46.3 turn_end {"stopReason":"end_turn","durationMs":228741,"model":"gptload/deepseek-flash"}
```
- DB：conv 2096 → `pending_review`（11:08:46.33）
- 结论：会话在 180s 网关不可达期间未被中断、未迁移，封锁解除后同一 turn 正常结束（`end_turn`，228.7s 覆盖封锁窗口；agent 文本含 `Retry finished, resuming` 后续跑）→ **PASS**
- 保留说明：8 次重试后恢复；最终消息以步骤汇报为主（未逐字回显 echo token 文本），turn 终态为正常 `end_turn`。

---

## 6. 死亡判定（kill → 确认 ≤60s；确认后不绑死租约）—— **PASS**

- 10:51:54.7Z kill colab-h pid 1706（`/tmp/l5r4/item6_state.json`）
  - `HEALTH_DOWN 4.3s (503)`（`/v1/health` 直探）
  - `SCHED_LOST **8.4s** lost`（`colab-lease.json` 状态翻转）
  - `bridge sched colab`：`admit: false reason=executor dead by relay (abnormal: 1006 abnormal closure (unexpected EOF), 24s ago) wait_reason=backend_unhealthy`
- 确认后派发（10:55:36）落 **colab-e**：`PLACEMENT {'01a23665-3de5…': 'colab-e'} bound_to_dead False` → conv 2087 pending_review
- 判定：死亡确认 **≤8.4s ≪ 60s**，确认后不复用死租约 → **PASS**

---

## 7. 窗口 soak（new cancelled infra=0）—— **FAIL**

窗口（10:07:00Z 起）内新建并 cancelled 的会话共 **7** 条，逐条归因：

| conv | created → cancelled | external_id | 归因 | 层级 |
|---|---|---|---|---|
| 2065 | 10:12:24.83 → 10:13:24.85 | **NULL** | 派发 `initialize` 握手 60s 超时（空壳） | L3 |
| 2068 | 10:23:00 → 10:37:43 | 01a23647-b3af | **kill colab-g** → 迁移 `budget_exhausted` | L3（触发=infra） |
| 2069 | 10:23:58 → 10:49:04 | 01a23648-718d | **kill colab-d** → 迁移 `budget_exhausted` | L3（触发=infra） |
| 2072 | 10:25:39 → 10:49:04 | 01a2364a-24b0 | **kill colab-d** → 迁移 `budget_exhausted` | L3（触发=infra） |
| 2073 | 10:26:30 → 10:37:52 | 01a2364b-6a0e | 客户端 `disconnect requested during prompting` | 计划外/客户端 |
| 2091 | 10:58:45.25 → 10:59:45.28 | **NULL** | **drain 无容量** → 60s 握手超时空壳 | L3（触发=infra） |
| 2092 | 10:59:10.41 → 11:00:10.48 | **NULL** | 同上（他人派发撞窗口） | L3（触发=infra） |

（另有 conv 2037：10:09:03 创建、10:07:31 被 cancel —— 创建早于窗口，属上一窗口残留，未计入。）
- **infra 造成 cancelled = 5（2068/2069/2072/2091/2092）≠ 0** → **FAIL**
- 计划内可解释的仅 2073（客户端主动断开）；2065 非注入触发但同属“60s NULL 空壳”缺陷族。
- serviceable 采样合并判定见 §1a（249 样本，≥3 = 100%）。

---

## 8. 环境上限 vs 工程缺陷（分开取证）

### 8a. 实测寿命分布
- `executor-events.jsonl` 全量 66 条 uptime：min **43s** / 中位 **319s** / 均值 1830s / max 11374s
- 最近 8 次：`800, 1406, 833, 339, 294, 288, 276, 286`（近期自然寿命已退化到 ~280–340s）
- `rotation.json` 标定：`accounts:9 floor:5 mean_lifetime_s:**2457.6** safety:1.45 per_account_starts:20 total:**180** samples:81`；各账号 `starts_budget` 8–20（primary 8）

### 8b. starts 配额数学
维持 S 条常驻所需：`S ≤ B·L/86400`（B=180 starts/24h，L=平均寿命）
- 目标 **S=3**：需 `L ≥ 3·86400/180 = **1440s**` → 实测 2457.6s，余量 **1.7×**（可行）
- 目标 **S=5**：需 `L ≥ 5·86400/180 = **2400s**` → 实测 2457.6s，余量仅 **1.02×**（贴边，任何寿命抖动都会破线）
- 若寿命退化到近期中位 319s：`S_max = 180·319/86400 ≈ **0.66**` → 数学上不可能维持 5 条，也不可能维持 3 条

### 8c. 结论
- 本次 **serviceable ≥3 占比 100%** 未破线 ⇒ 第 1 项 PASS **不是**靠放宽阈值取得的。
- **warm 租约反复 lost（successor_failed 条件每窗口 15–28 次）主要由环境寿命 + starts 配额贴边造成**，属「环境上限」，与 L2FIX3 的提速修复（kill→CreateLease 17.4s）分开看。
- 但第 4 项/第 7 项的 NULL 空壳、第 2/3 项的 `budget_exhausted` **不是环境上限**：同一时刻有 5 条可准入租约（`bridge sched colab` 显示 b/e/f/g/h `admit: true`），纯属工程缺陷。

---

## 9. 清理与恢复确认

| 对象 | 动作 | 确认 |
|---|---|---|
| drain（colab-b/e/f/h/i/g/d + 逻辑 backend `colab`） | `bridge sched resume <be>`（含 `resume colab`，该条目曾在 resume 列表外被遗漏，已补） | `colab-control.json` 仅余 **colab-a** 历史条目（`drain_until 1795981859`，端口共享遗留，非本次注入）；b/e/f/g `admit: true` ✔ |
| **colab-f**（item4 被 drain，重点） | 已 resume | `admit: true reason=colab ready via pool（10h11m left）` ✔ |
| 网关封锁（colab-g `/etc/hosts`） | `cp /tmp/hosts.l5r4.bak /etc/hosts` | colab-g / colab-b `grep -c "127.0.0.1 gptload"` = **0**；`curl https://gptload…/v1/models` = 401（可达） ✔ |
| 后台脚本 | 无残留 | `pgrep -af item[0-9]` = 空 ✔ |
| 探针会话 | 未删除（保留 `pending_review` 作证据） | conv 2070/2071、01a23653-b49e/e4e1、2080–2085、2087、2096 等 |
| 被 kill 的 lease | colab-lab 已重建 | `proxy targets -> colab-e,colab-g,colab-h,colab-i`；colab-d/i 由控制器继续重建 |
| 收尾稳定性 | 11:00:10 之后无新增 cancelled | cancelled 总数稳定 653，无新空壳 ✔ |

---

## 10. 判定汇总与修复优先级

| # | 项 | 判定 | 关键证据 | 疑似层 |
|---|---|---|---|---|
| 1 | 双租约与容量 | **PASS** | serviceable 249 样本 ≥3=100%（min 4）；kill→CreateLease 17.4s；successor_failed 发射 4/62min、逐条刷屏 0 | — |
| 2 | 迁移回归 | **FAIL** | 2a/2b 探针 PASS（to=/dur= 真实、口令完整、66.5s/79.5s）；反例 2068/2069/2072 `phase=exhausted result=budget_exhausted` → cancelled | **L3** |
| 3 | 批量死亡与分流 | **FAIL** | 6 探针落 3 租约、迁走并全部 DONE；同窗口 infra（kill colab-d）致 2069/2072 cancelled | **L3** |
| 4 | 无租约排队 | **FAIL** | drain 后 2091/2092 均 `external_id=NULL` 60s 后 cancelled；`main.go:2113` 仅 `len(targets)==0` 才 defer | **L3** |
| 5 | 网关中断 | **PASS** | 封锁 180.4s（curl rc=7），解除后 401；conv 2096 `end_turn` 228.7s → pending_review | — |
| 6 | 死亡判定 | **PASS** | health down 4.3s / sched lost 8.4s；确认后派发落 colab-e，`bound_to_dead False` | — |
| 7 | 窗口 soak | **FAIL** | new cancelled 7 条，其中 infra=5（2068/2069/2072/2091/2092） | **L3** |

**总结论：`ROOTFIX-L5-FAIL`**

修复优先级（按证据强度）：
1. **L3 / 排队口径**：`cmd/acp-remote/main.go:2113` 的 defer 触发条件应由「无 target」改为「**无任何可准入租约**」（含 draining/full/cooldown），使排队期本地应答 `initialize`；否则每个无容量窗口都会产出 `external_id=NULL` 的 60s 空壳（本案 2091/2092，另有 2065 同形）。
2. **L3 / 迁移预算**：`migrate.go` 必须在 `budget_exhausted` 之前**真正尝试换租约**（2068/2069/2072 全程 `to=` 都是已死租约、无一条 `phase=start`，说明目标选择从未成功）。
3. **L2 / 环境**：starts 配额 180/24h 对「5 条常驻」是 1.02× 贴边，建议提高 `per_account_starts` 或降低目标，否则 warm churn → successor_failed 会持续出现（虽有聚合，但持续消耗容量余量）。

ROOTFIX-L5-FAIL
