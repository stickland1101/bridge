# trunk-gate-9 then_hash 单锚裁决落地（2026-12-28，术语 session，禁 SSH、本地不判绿）

依据：`keeper1803-blocked.md` sha256 4a61c76c… #9 行（blocked 误标回红：keeper 先裁
then_hash 双轨单锚，裁后 SSH 双快照出行）；基线 round3 脚本
`trunk-gate9-round3-accept.py` sha256 edac51a3…、then_hash 2e47b823…。

## 三态

- **本裁决单：deliverable（本地裁决+脚本对齐+fixture 实跑齐）**
- **gate-9 行本身：blocked 不变**（生产五表双快照真行未采，本地不判绿、不关门、
  REAL 不翻、beta 不删；真行 Δ0）

## 多锚核清（实测三锚，非双轨）

| 锚 | 出处 | 可复现 | 口径 |
|---|---|---|---|
| `2e47b823b9e9acec87c4968a2c1ba94860366930cb56d56b3f81f9f978aca9e6` | round3 accept 脚本 edac51a3 冻结 THEN | ✅ =sha256(THEN 块 strip 后文本)，本轮重算一致 | 最严：host 钉 8.221.108.244、双快照 ≥60s、五表整数、MISSING→UNKNOWN 不记 0、Δ≥0、三表差=0、基线 2880/12515 不回退、tick age≤300s errors=0 |
| `9caab49ae599e5d5097026b33284501ff0c40f5102ca58badf36a6aa5e9d1e1b` | `red-tests/trunk-gate-9.py`（69d70621…）Then 行 | ✅ =sha256(Then 行) | 阈值同但缺 host 钉/快照间隔/MISSING 语义，单独喂它可绿于弱证据 |
| `b505e9d21058915fce57666214d4eb380e330341945f4b589d9b18b8ab14291e` | verdict12.json / gates-rest report 声称 scenarios canonical | ❌ 孤锚：scenarios.json gate9 then 文本 sha256=46a0f25b…，整行 JSON 两种序列化亦非 b505，本地无 Then 文本哈希到它；且 scenarios then 写 delta>0 与另两锚 Δ≥0 冲突、"caliber A" 未定义 | 不可审计，退役 |

## 裁决：单锚定版

**then_hash 单锚 = `2e47b823b9e9acec87c4968a2c1ba94860366930cb56d56b3f81f9f978aca9e6`**

理由：唯一同时满足「冻结 Then 文本可重算复现 + 口径最严 + successor 采集清单已对齐
该脚本（round3 件 §3）」三条。b505 孤锚退役（verdict12/gates-rest 引用处以本件为准，
keeper 下轮对账时改指单锚，冻结件本身不改）；9caa 红测脚本保留作红证据，
其锚不再 governing，关门判读只认 round3 accept 脚本 rc。

## 脚本对齐 + fixture 红绿蓝（本地实跑，合成输入非真行）

对齐件：`trunk-gate9-anchor-check.py` sha256
`2748e68c282cfbe035192d4250a3bac64e383a32679a04763d70444e349b520e`
（每次运行先重算冻结 THEN 哈希对锚，文本被改即 FAIL；manifest 多锚/异锚 FAIL rc1，
缺失 UNKNOWN rc2，单锚一致 PASS rc0）。

- **红**：旧三锚 manifest → `FAIL: multi-anchor drift [...]` rc=1；单 b505 孤锚 →
  `FAIL: anchor b505… != canonical 2e47…` rc=1；无输入 → UNKNOWN rc=2（不假绿）。
  accept 脚本无真行输入 → `UNKNOWN: no true-row input` rc=2（先红冻结不变）。
- **绿**：单锚 2e47 manifest → `PASS: single anchor 2e47… == sha256(frozen THEN)`
  rc=0，判别力成立（绿的只是锚对齐，不是 gate-9 关门）。
- **蓝**：删冗余锚明示——判读路只剩一条（round3 accept + anchor-check），
  b505/9caa 两锚退役理由如上表，不再有第二判读口径；冻结测文件未改一字，
  无新增判读路，故无进一步蓝步。

## successor（必填）

下一 SSH 单窗持有方（新端 8.221.108.244，单路只读）：先 `.schema` 核 tick 表/列名
（表缺记 MISSING），双快照间隔 ≥60s，每快照五表
changes/trains/train_changes/gate_runs/pipeline_events count(*) + tick max(ts)/errors，
组装 `{host,snap1{ts,counts},snap2{ts,counts,tick{ts,errors}}}` JSON，
先过 `trunk-gate9-anchor-check.py`（manifest then_hash=2e47b823…）再喂
`trunk-gate9-round3-accept.py`：rc=0 才关 #9，rc=1/2 点名缺项回红。
owner：SSH=下一锁持有方；验收复核原始计数句柄=本门协调者。截止随 gate-9 行
（task-table 现截止 2026-12-28 18:50 为本裁决单，关门行截止 keeper 重登记，
建议不晚于 12-31 12:00 原门截止）。

## 无句柄回 ready 换 owner 口径

本单句柄 = 本件 + anchor-check 脚本 sha256（上）；successor 轮若超时无双快照
原始计数句柄（accept 脚本 rc + 输入 JSON sha256），gate-9 行回 ready 换 owner
重派，不沿用旧 successor 文本、不以报告冒充关门；有界 3 轮无新证据过期降级点名，
同证据同判词只判一次。
