# MEM-2 RSS 校准数据采集设计 + 定向用例（分支-only 准备）

- 分支：`feat/mem2-rss-calibration-20261206`（**不合 main、不部署**）
- 基线：`origin/merge/mem-20261206` @ `fd2be80`
- 显式远端：`https://github.com/stickland1101/bridge.git`（不以租约文件的 remote 为准）
- 交付物：数据面设计（§3）、汇总裁定（§4）、定向用例（§5）、真机采集 runbook（§7）
- 完成标记：见文末 `MEM2-PREP-DONE`

本 lane 只做**准备**：把「真机 RSS 采集什么、怎么记、怎么判可信、怎么回填」
定死并用定向用例锁定口径，**不接线到准入**，不改任何既有路径行为，不产生
生产流量。真机数据采集与 `mem_profile.lanes` 回填留给 MEM-2 实施 lane。

---

## 0. Gate0（硬门）— PASS

| 项 | 证据 |
|---|---|
| 凭据 | `/work/credstage/.git-credentials` → `~/.git-credentials`，`chmod 600`，`credential.helper=store` |
| 远端连通 | `git ls-remote https://github.com/stickland1101/bridge.git HEAD` → `18e733aa77b5119161bb50398da8369ce505f7e2`，rc=0 |
| 与本地一致 | 该值与 `origin/main` 相同（`git rev-parse origin/main`） |
| 工具链 | `/usr/local/go/bin/go` 缺失 → 安装 `go1.27.4` 到 `$HOME/.local/go`，`go version` = `go1.27.4 linux/amd64` |
| 基线编译 | `go build ./...` rc=0 |
| 基线定向 | `go test ./internal/sched -count=1` → `ok ... 2.895s`，rc=0 |

Gate0 之后才建分支，避免在未知基线上做设计。

## 1. 基线选择：为什么是 `merge/mem-20261206` 而不是 `main`

任务要求「基于 MEM-1 已合入面」。核对结果：

- `origin/main` @ `18e733a` **不含** MEM-1：`git ls-tree -r origin/main | grep memprofile` 结果为空，
  且 `git log origin/main --grep MEM-1` 只有 PIN-1 报告里的协调提及，没有 MEM-1 提交。
- MEM-1 的落地检查点分支是 `origin/merge/mem-20261206` @ `fd2be80`（其父提交
  `7c22495` 即 `MEM1-DONE` 报告）；该分支包含 `internal/sched/memprofile.go`、
  `memprofile_test.go` 与 `reports/mem-reservation-20261204.md`。

因此本分支从 `fd2be80` 切出：这是 MEM-1 的真实「已合入面」（含 PIN 并集 rebase 处置）。
若从 `main` 切出，RSS 校准将无画像表可回填，设计会与实际代码脱节。**本分支不把
自己合入 main，也不把 MEM-1 合入 main**——main 写者仍按既有串行流程处理。

## 2. MEM-1 已合入面里被校准的对象

| 位置 | 现状 | MEM-2 要替换/校准的量 |
|---|---|---|
| `internal/sched/memprofile.go` `laneProfile` | 播种值 = 静态 EstMB × lane 系数（build/test ×1.5） | `mem_profile.lanes[lane][class]` 的真机 p90 |
| `internal/sched/memprofile.go` `LaneBuildTestFactor` | 常量 `1.5`，注释明写「待 MEM-2 RSS 校准后替换」 | 由实测 p90 取代系数播种 |
| `internal/sched/plateau.go` `DefaultPlateauCostMB=100` | 平台期成本，全局常量 | 按 agent 类的平台期 p90 |
| `internal/sched/plateau.go` `DefaultSteadyCostMB=16` | 稳态成本，全局常量 | 按 agent 类的稳态 p90 |
| `internal/sched/plateau.go` `CalibrateIntervalS=15` | 采样节流窗口 | 采集侧采样间隔与之对齐（见 §3.3） |
| `internal/sched/plateau.go` `Refresh` | 已在运行期用实测 RSS 校准**账本** | 本 lane 校准的是**画像/常量**，两者不冲突 |

关键区分：运行期 `Refresh` 校准的是「此刻账本里这台机器上有多少 MB」；MEM-2
校准的是「某 agent × 某 lane 的峰值 RSS 分布 p90 是多少」，用于准入的静态 est_mb。
两者共用 `/proc` 口径，但数据生命周期与用途不同，不能互相替代。

## 3. 采集设计

### 3.1 目标与口径

- **采样单位**：一个会话进程组（pgid）/ 远端进程树的一次 RSS 观测 = 一条记录。
- **RSS 口径**：进程组内所有存活进程 `resident` 之和（MiB 整数），包含子孙进程
  （exec 会在同组起 python/node 子进程）。与 `sysprobe.GroupRSSMB`、
  `procsample.TreeRSS`、`scanProcs` 的 `procRSSMB` 同口径，不新造算法。
- **不采**：命令行内容、环境变量原值、文件路径、token。`Session` 只放 trace/sid
  的哈希或既有匿名 id；`/proc/<pid>/environ` 只解析 `BRIDGE_LANE` /
  `BRIDGE_EST_MB` 两个键，其余字节丢弃。

### 3.2 采哪些进程

| 类别 | 识别方式（复用现有实现） | 计入 |
|---|---|---|
| adapter（控制面） | `isAdapterArgv`：`claude-agent-acp` / `pi-acp` / `acp-remote` | 按 pgid 求和 |
| 远端进程树（执行端） | `client.ProcsFor(ctx, root, 200)` + `procsample.TreeRSS` | root 及子孙求和 |
| CLI（本地 agent） | `agentCLIClass`：`claude` / `pi` | 只用于 lane `local` 对照，不混入远端画像 |
| shim | `isShimArgv` | 不计入会话画像（常驻开销单列） |

### 3.3 采样频率与窗口

- **间隔**：默认 15s，与 `plateau.calibrate_interval_s` 同值（改配置时采集端跟随）。
  15s 对 3 分钟平台期可拿到 ≥12 点；需要更细分辨率时允许 5s，但必须整段一致。
- **单会话窗口**：从进程首次可见到退出，或到 `plateau_window_s`（默认 180s）之后
  再采满 60s 稳态，二者先到为准。
- **lane 最短观测**：每 (agent, lane) 至少 20 个**同相位**有效样本才进入采纳
  （§4）。按 15s 计，平台期需 ≥5 分钟、稳态需 ≥5 分钟。
- **时钟**：记录 `at_ms` 用采集端 UTC Unix 毫秒；跨机汇总前先做时钟偏差检查
  （同一会话相邻样本 `at_ms` 必须严格递增且间隔 ≈ 采样间隔，否则整段标注）。

### 3.4 lane/agent 归因阶梯（按优先级）

1. **envelope（权威）**：会话自己上报 `{agent, lane}`（acp-remote / exec 启动时已从
   `-est-mb` / `BRIDGE_EST_MB` / `BRIDGE_LANE` 读入 `cfg.agent`、`cfg.lane`），
   采样时随记录写入。
2. **env（兜底）**：控制面按 pid 读 `/proc/<pid>/environ`，用
   `ParseLaneEnv` 只取 `BRIDGE_LANE` / `BRIDGE_EST_MB`（同键后值覆盖前值）。
3. **unattributed（不猜）**：读不到归因时 `Lane=""`、`Attribution="unattributed"`，
   只进 agent 默认桶；**不得**按默认 lane 记账，否则 build 类峰值会污染 audit 画像。

未知 lane 值（如 `GPU`）按「未声明」进桶，但保留 `raw_lane` 并在汇总里计
`unknown_lane`，便于发现派发侧拼错。

### 3.5 记录 schema（`rss_sample_v1`，JSONL 一行一条）

| 字段 | 类型 | 说明 |
|---|---|---|
| `v` | int | 固定 `1`；读取端版本不符直接报错（带行号） |
| `at_ms` | int64 | UTC Unix 毫秒 |
| `session` | string | 匿名会话 id（trace/sid） |
| `agent` | string | 原始 agent 名（`claude`/`pi`/…） |
| `class` | string | `sched.Class(agent)` 派生 |
| `lane` | string | `normalizeLane` 后；空=未声明 |
| `raw_lane` | string | 归一化失败的原始值（排障用） |
| `attribution` | string | `envelope` / `env` / `unattributed` |
| `pid` / `start_ticks` | int / uint64 | 进程身份（防 PID 复用） |
| `age_s` | float64 | 进程年龄；`<0` 表示未知 |
| `phase` | string | `plateau` / `steady` / 空（未知） |
| `rss_mb` | int64 | 进程组 resident 之和（MiB） |
| `procs` | int | 参与求和的进程数 |
| `source` | string | `proc` / `proc_group` / `remote_procs` / `cgroup` |
| `ok` | bool | 本次观测是否成功；失败**不得**用 `rss_mb=0` 表达 |
| `err` | string | 失败原因（去敏后的短文本） |

示例（写侧 `WriteRSSSamples` 的实际输出形状）：

```json
{"v":1,"at_ms":1765000000000,"session":"sid-7f3a","agent":"claude","class":"claude","lane":"build-go","attribution":"envelope","pid":1234,"start_ticks":987654,"age_s":42.5,"phase":"plateau","rss_mb":312,"procs":7,"source":"proc_group","ok":true}
{"v":1,"at_ms":1765000015000,"session":"sid-7f3a","agent":"claude","class":"claude","lane":"build-go","attribution":"envelope","pid":1234,"start_ticks":987654,"age_s":57.5,"phase":"plateau","rss_mb":0,"procs":0,"source":"proc_group","ok":false,"err":"process_exited"}
```

### 3.6 落点、保留、去重

- **落点**：控制面 `$HOME/.cache/bridge/rss-cal/<YYYYMMDD>/samples.jsonl`；执行端
  同构路径。只追加，不原地改写；按天切文件，单文件 ≤64MiB。
- **保留**：原始 JSONL 保留 14 天；汇总 `summary.json` 永久保留（仅聚合值，可入库）。
- **去重**：去重放在汇总阶段，键 `(session, pid, start_ticks, at_ms)`；重复投递
  只保留先到者并计 `duplicates`，冲突值不参与统计（`WriteRSSSamples` 保持
  「采到什么写什么」，不做写侧去重）。
- **故障语义**：写盘失败只记本地日志并丢弃该批，不阻塞会话；读取端遇到坏行
  直接报错退出，不做「跳过坏行继续」——校准数据宁可缺一段，不可静默错位。

## 4. 汇总与采纳裁定

入口：`internal/sched/rsscal.go`

- `SummarizeRSS(p Policy, samples []RSSSample, minN int) RSSReport`
- `SummarizeRSSAt(..., now time.Time)`（带生成时间；纯函数默认不带时钟）

规则：

1. **有效样本**：`ok=true && rss_mb>0`；其余计 `rejected`，不按 0MB 统计。
2. **分组**：`(Class, Lane)`；`Lane=""` 与未知 lane 合桶（与 `ProfileMB` 语义一致）。
3. **分位数**：nearest-rank，`index = ceil(q×n)-1`，不插值——MB 为整数，插值会
   造出原始数据里不存在的值，离线复核对不上行。
4. **总 p90**：用于准入 est_mb（峰值口径，含平台期）。
5. **分相位 p90**：`p90_plateau_mb` / `p90_steady_mb` 仅在对应相位有效样本数
   ≥ `minN` 时给出，否则为 0（**调用方不得把 0 当实测 0MB**），用于校准
   `plateau_cost_mb` / `steady_cost_mb`。
6. **采纳（防低估）**：
   - `n < minN` → 不采纳，`adopted = 播种值`，`reason=insufficient_samples`；
   - `p90 < 播种值` → 夹到播种值，`reason=clamped_seed`，`under_seed=true`；
   - 否则 `adopted = p90`，`reason=adopted`，`calibrated=true`。
   播种值取 `Policy.ProfileMB(class, "")`（agent 静态 EstMB：pi 200 / claude 300 /
   qoder 410 / default 300），即 MEM-1 的防低估下限；校准替换的是 lane 系数，
   不是这层下限。
7. **可复现**：`Keys` 按 `(class, lane)` 排序；同一输入重复汇总 `reflect.DeepEqual`。

回填映射（实施 lane 执行，本 lane 不写生产配置）：

```jsonc
// sched.json
"mem_profile": { "lanes": {
  "build-go": { "pi": 312, "claude": 486, "default": 486 },
  "pytest":   { "pi": 280 }
}}
```

只回填 `calibrated=true` 的键；`insufficient_samples` / `clamped_seed` 的键保持
MEM-1 播种值，并在报告里列出缺口。

## 5. 定向用例（`internal/sched/rsscal_test.go`，12/12 PASS）

| 用例 | 锁定的口径 |
|---|---|
| `TestRSSPhaseBoundaries` | 相位边界与 `PlateauPolicy.window()` 同口径（179.999=P，180=S）；`age<0` 不猜；改窗口立即生效 |
| `TestRSSNormalizeAndAttribution` | `Class`/`normalizeLane` 派生唯一实现、幂等；未知 lane 保留 `raw_lane`；缺省归因 `unattributed` |
| `TestRSSSummarizeP90NearestRank` | nearest-rank p90（n=10→9、n=20→18、n=1→本身、同值不漂移、空集 0） |
| `TestRSSSummarizeMinSamplesFallback` | 19 样本不采纳、`adopted=播种值`、p90 仍如实报告 |
| `TestRSSSummarizeClampToSeed` | p90<播种值夹到播种值并 `under_seed`；p90≥播种值采纳实测 |
| `TestRSSSummarizePhaseP90` | 分相位 p90 各自独立门槛；不足留 0；未知相位单独计数 |
| `TestRSSDedupAndRejects` | 失败/0MB 计入 rejected；同一 `(session,pid,start_ticks,at_ms)` 只算一次且不抬高 p90 |
| `TestRSSJSONLRoundTrip` | 写读往返字段一致；未知字段容忍；缺版本/`v=2` 报错带行号 |
| `TestRSSUnknownLaneVisibility` | 未知 lane 与未声明合桶，但 `unknown_lane` 计数可见 |
| `TestRSSParseLaneEnv` | 只认精确键名；同键后值覆盖前值；非法 est 归零 |
| `TestRSSSummarizeDeterministicOrdering` | `Keys` 固定排序、同输入逐字段可复现 |
| `TestRSSSampleFromAdapter` | `AdapterProc` → 采样记录映射；0MB 扫描落 `ok=false`；无 lane 落 unattributed |

设计层面的「定向」体现在：每条规则都有对应用例，改口径必然打破某条用例，
而不是只靠文档约定。

## 6. 执行证据

```
$ go version
go version go1.27.4 linux/amd64

$ go build ./...
rc=0

$ go vet ./internal/sched
rc=0

$ go test ./internal/sched -run 'TestRSS' -count=1 -v
--- PASS: TestRSSPhaseBoundaries
--- PASS: TestRSSNormalizeAndAttribution
--- PASS: TestRSSSummarizeP90NearestRank
--- PASS: TestRSSSummarizeMinSamplesFallback
--- PASS: TestRSSSummarizeClampToSeed
--- PASS: TestRSSSummarizePhaseP90
--- PASS: TestRSSDedupAndRejects
--- PASS: TestRSSJSONLRoundTrip
--- PASS: TestRSSUnknownLaneVisibility
--- PASS: TestRSSParseLaneEnv
--- PASS: TestRSSSummarizeDeterministicOrdering
--- PASS: TestRSSSampleFromAdapter
PASS
ok  github.com/stickland1101/bridge/internal/sched  0.008s

$ go test ./internal/sched -count=1     # 含既有 MEM-1/PIN/HIB 用例
ok  github.com/stickland1101/bridge/internal/sched  4.229s

$ go test ./...                          # 全量回归（基线 fd2be80 + 本 lane 新增）
... 全部包 ok，0 FAIL；rc=0
```

改动面：仅新增 `internal/sched/rsscal.go`、`internal/sched/rsscal_test.go` 与本报告；
既有文件零改动（`git status` 只有这三个新文件 + 未跟踪的 harness 文件 `.pi/mcp.json`）。

## 7. 真机采集 runbook（实施 lane 执行，本 lane 未跑）

1. **准备**：在控制面与执行端各建 `$HOME/.cache/bridge/rss-cal/$(date +%Y%m%d)/`；
   确认二进制含本分支代码（`rsscal.go` 编译进 sched 包即可）。
2. **派发**：按 lane 批次派发，每批 6 类 lane（audit / build-go / test-go /
   build-node / pytest / crawl）× 目标 agent（pi、claude；qoder 有则加）；
   `BRIDGE_LANE` / `BRIDGE_EST_MB` 由派发侧注入；每类至少 3 个并发 × 5 分钟。
3. **采集**：15s 一次，按 §3.2 口径求和；envelope 优先，缺失时 `ParseLaneEnv`
   兜底，再缺失记 unattributed。`ok=false` 必须显式记录原因。
4. **汇总**：对当天 JSONL 跑 `SummarizeRSS(policy, samples, 20)`，输出
   `summary.json`；人工核对 `rejected`/`duplicates`/`unknown_lane` 是否可解释。
5. **回填**：只回填 `calibrated=true`；对照 MEM-1 播种值给出 diff 表；对
   `under_seed` 键单独复核（是真实低占用，还是采样漏了峰值）。
6. **验收标准**：
   - 每个目标 (agent, lane) 平台期与稳态各 ≥20 个有效样本；
   - `unknown_lane=0`（派发侧无拼写错误）；
   - `duplicates` 占比 <1%，`rejected` 占比 <10%（且可解释）；
   - 回填前后同一批压测的 `mem_admit` 投影值与实测峰值偏差在 ±15% 内。

## 8. 边界与未做

- **不做运行期接线**：本分支不启动采样循环、不写生产路径、不改准入/画像行为；
  `SummarizeRSS` 目前无调用方（刻意留白，避免半成品接线改变现网）。
- **不采真机数据**：本 lane 无生产派发权限与真机窗口，只交付口径与用例；
  §7 的真机步骤留给实施 lane，避免用夹具数据冒充 p90。
- **不动 `mem_profile.lanes` 默认值**：播种值仍为 MEM-1 的 1.5 系数估值。
- **不合 main、不部署**：main 上仍无 MEM-1/MEM-2；合入顺序由 main 写者决定。
- **已知取舍**：跨机时钟偏差只做「相邻间隔异常」检测，不做 NTP 校准；
  分相位门槛复用 `minN` 未单独设参（如后续需要更严的平台期门槛，加字段即可）。

MEM2-PREP-DONE
