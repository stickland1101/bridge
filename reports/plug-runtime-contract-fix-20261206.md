# plug-runtime 复验 FAIL 项修复（Item 5/6，20261206，分支-only）

## 身份与边界

- 任务：修复独立复验 3723 `PLUG-RUNTIME-REVERIFY` 的 Item 5（partial FAIL）、Item 6（partial FAIL）；Item 1–4、7 PASS 不回改。修复后第 6 步由独立 lane 复验（本 lane 不自验终局）。
- 被验基线：`feat/plug-runtime-20261206` @ `a80587072554593b0202a6e37d392738b54bc927`
- 修复分支：`fix/plug-runtime-contract-20261206`（分支-only；不合 main、不部署、不重启任何容器/进程）
- 显式远端（唯一认）：`https://github.com/stickland1101/bridge.git`（不从租约文件推断远端）
- 实际后端与主机名：骨架/代码段/探针在执行端 `fb4f7d79cbca`（root）；连接被停放回收误断（转录 cancelled，非任务失败）后，续跑在新执行端租约 `bfc9cc765b0e`（root）以远端现状为准重取并完成双侧回测与终稿。控制面 `hcss-ecs-47d5` 仅作 workspace_info 查询，未在控制面构建/打包。
- Go 工具链（均执行端，go1.27.4 linux/amd64，`GOMAXPROCS=2`）：初段 `/tmp/gosdk/bin/go`；续跑 `/tmp/goroot/bin/go`。
- main 写者：lane 期间为移动端合入刀 3753，续跑时点为 MEM 合入刀（3768 server flake 修复为并行分支-only lane）。本 lane 不碰其文件面（dash 移动端 CSS 面等），交叉面登记见 §5。
- 构建只走执行端或 GitHub Actions；本 lane 全部构建/测试在执行端，禁控制面构建、禁本地打包镜像，未触发。

## Gate0（先行 + 续跑复核，均通过）

- 凭据（两段同口径）：`mkdir -p ~/.config/git` 后从 `/work/credstage/.git-credentials` 复制为 `~/.config/git/credentials` 并 `chmod 600`（源在执行端可达，397 字节，值未回显；双路径任一可达即过）。
- `git ls-remote https://github.com/stickland1101/bridge.git …` rc=0：
  - 初段读回：`main`=`2a109960c59f6e5456ea19dbe7f885e2dfb61d81`，`feat/plug-runtime-20261206`=`a805870…`，`verify/plug-runtime-20261206`=`2ff966b…`，`feat/plug-ui-20261206`=`9b7ad89…`（fix 分支当时不存在）。
  - 独占克隆：`git clone --filter=tree:0 --no-checkout <显式URL> /work/plug-runtime-contract-20261206` rc=0，fetch `feat`/`verify`/`main`，自 `feat` 头建 fix 分支；骨架先推 `b497e3d21af14dabd4effb625808e37694430852` 并回读一致后再实施。
  - 续跑复核读回：`main`=`87f21e581b4745e5c82e2e170d02419c9220309c`，`fix/...`=`712d10658d4fae9561c8e4a3333155436ff724ce`（已推三段完整、以远端为准不重做），其余被验/对照头不变；old 执行端 `fb4f…` 的本地克隆与首轮回测日志随租约丢失，续跑以 `tree:0` 独占重克隆同目录重取（`git checkout fix/...` @ `712d106`），双侧回测按原口径重跑（§4）。

## 1. 复验报告回读（3723）与源码定位

复验报告：`verify/plug-runtime-20261206` @ `2ff966b` 的 `reports/plug-runtime-reverify-20261206.md`（219 行）。Item 1–4、7 PASS；Item 5/6 partial FAIL 要点：

- Item 5：对象字段正确；生产接线 `cmd/bridge/relaygroups.go:106` 用标准 `log.Printf` 给 JSON 行加时间戳前缀，破坏行首纯 JSON；dash 解析器（plug-ui `internal/dash/logparse.go`，不在被验基线/main）把真实注册行与 legacy `REGISTER OK name=prized` 行误判 `provider=colab, inferred=true`。
- Item 6 对照表（复验 §6）与裁决输入：

  | 位置 | plug-runtime（被验） | colab-lab publish |
  | --- | --- | --- |
  | top.updated_at | string RFC3339 | int 秒（另有同值旧键 `updated`） |
  | backends[].health_ok/load/mem_pct/sessions/lease | 有（resident lease=null） | 无 |
  | backends[].balance | `{amount,currency,runway_h}` 或 null | `{amount,runway_h}` 对象（无余额子字段 null），无 currency |
  | backends[] 额外键 | 无 | `provider,kind,profile,exec_endpoint` 镜像键 |
  | events[] | `{ts:string,event,backend,detail}` | `{ts:int,kind,note}` |
  | top 额外键 | 无 | `version,updated,name,profile,state,balance,runway_h,amount,instance_id,region,size,exec_endpoint`（旧扁平镜像） |

源码面定位（实测确认）：Item 5 为 `relaygroups.go:106` 多 group 接线 + `cmd/bridge/relay.go` 单 relay 路径同根回落（原未设 `LifecycleLogf`）；Item 6 为 `internal/executor/lifecycle.go` 的 `StatusSnapshot.UpdatedAt string`/`StatusEvent.TS string`/三发射面 `LifecycleLog.TS string` 及 `cmd/bridge/executor_onboard.go:193`。dash 冻结消费契约（plug-ui `provider_status.go`/`logparse.go`）为 int64：旧 string 使 typed unmarshal 整份失败、`loadProviderStatuses` 整文件跳过，属真实 break 而非风格差异。

## 2. Item 5 修复（代码段 `2e2127f`）

方案选定：**去时间戳前缀（flags=0 logger 直写同一 stderr）**，理由：① JSON 行自带 ts，标准 log 前缀纯重复且必然破坏 dash 行首 `{` 结构化路径（探针实测证伪/证实见下）；② 与旧文本日志同通道同进程，无新文件面，改动最小；③ `log.Print` 非 `Printf`，行内 `%` 按字面输出。

实施：`cmd/bridge/relaygroups.go` 新增 `pureJSONLifecycleLogf(out io.Writer)`（`log.New(out, "", 0)`），多 group 接线改用之（原 :106）；`cmd/bridge/relay.go` 单 relay 路径补同一接线（`Provider` 留空——该路径无策略组厂商语义，dash 按 backend 映射补齐）。

回归单测（提交内）：`cmd/bridge/relaygroups_test.go:TestPureJSONLifecycleLogfRealRegisterLine`，以真实注册行样本（prized/register/resident、int ts、`tunnel registered from 127.0.0.1:42328 mux=v2`）断言输出逐字纯 JSON（行首 `{`、无 `relay[`、无标准 log 日期前缀）、字段与 ts number、及 `%s %d` 行原样输出。初段与续跑两执行端定向运行均 PASS。

dash 侧真探针（初段执行端 detached worktree `/tmp/plugui-probe` @ plug-ui `9b7ad89…` 临时单测，用毕已 remove、未提交、未改其代码）：

| 输入 | 结果 |
| --- | --- |
| 修复后纯 JSON 真实注册行 | `provider=prized backend=prized kind=resident event=register TS=1796523600 inferred=false` ✓ |
| 修复前形态（`2026/12/06 02:20:00 ` 前缀 + JSON） | `provider=colab inferred=true`（复现复验误判，证接线修复为生效点） |
| legacy `relay[18883] REGISTER OK name=prized …` | `provider=colab inferred=true`（处置见下） |

legacy `name=` 行裁决：**解析器侧串行登记 plug-ui lane**（建议在其 `parseTextLogLine` 增 `name=` 提取为 backend 并剥离时间戳/`relay[<id>]` 前缀）；不改 producer legacy 文本格式——`DISCONNECT name=` 等格式被监控计数依赖（测试明示）。结构化注册行已不依赖该路径。

## 3. Item 6 修复（代码段 `2e2127f`）

统一口径：**ts/updated_at 一律 Unix 秒 int64**（snapshot 与三发射面日志同改），对齐 dash int64 与 colab int 秒。逐字段裁决：

| # | 位置 | 裁决 | 理由 |
| --- | --- | --- | --- |
| 1 | top.updated_at | 改实现 string→int64 | dash typed int64 消费，string 使整份解码失败被跳过；colab 同 int |
| 2 | events[].ts | 改实现 string→int64 | 同 #1，复验建议口径 |
| 3 | 生命周期日志 ts | 改实现 string→int64 | 同一 schema 家族统一 int 秒；dash logparse 以 int 为规范示例且双形态兼容 |
| 4 | events 子字段 | 保持 `{ts,event,backend,detail}`（登记 colab 映射） | dash `ProviderEvent` 冻结字段；改名会使 dash event 恒空。`kind→event`/`note→detail` 由 colab 侧串行迁移 |
| 5 | balance.currency | 保持（登记 colab 可选差异） | dash `ProviderBalance.Currency` 契约字段（fixture 带 USD）；by-name 消费者忽略额外键 |
| 6 | health 系字段 | 保持（登记 colab 可选补齐） | dash 卡片/供给承重字段；不得为对齐缺席面删契约字段 |
| 7 | backends 额外镜像键 | 不采纳（登记 colab 兼容额外键） | top 已有 provider/kind；profile/exec_endpoint 无数据源，填空即捏造 |
| 8 | top 旧扁平镜像键 | 不采纳（同 #7） | 与嵌套契约重复，双写即漂移面 |

实施：`internal/executor/lifecycle.go`（`UpdatedAt`/`StatusEvent.TS`/`LifecycleLog.TS` 改 int64、取 `.Unix()`、删 `rfc3339`）、`internal/relay/relay.go` 与 `internal/sched/lifecycle.go`（同形 `TS int64`）、`cmd/bridge/executor_onboard.go:193`（`.Unix()`）；头注释同步契约口径。

契约一致性单测（提交内）：`internal/executor/lifecycle_test.go:TestSnapshotContractAlignment`——resident/leased 两形逐项锁定顶层键集、updated_at int64、backends 11 键（含 health 系）、sessions/lease 键面、balance null 键存在与非 null `{amount,currency,runway_h}`、events `{ts,event,backend,detail}` 且 ts int64、日志键面与 int ts，并以 dash 同形 int64 struct 反解码（旧 string 必失败路径）；relay/sched 单测补 ts number 断言。初段 dash 真加载探针：修复形态 snapshot 经 plug-ui `loadProviderStatuses` 得 1 provider，int 字段与 health/session/lease 全保留 ✓。

## 4. 双侧回测（续跑执行端 `bfc9cc765b0e` 重跑，同步口径）

- 同步快照（ls-remote 回测前后一致、无漂移）：候选分支头 `712d10658d4fae9561c8e4a3333155436ff724ce`（代码段 `2e2127fc9aa0255d518d09a783c46f7d460c3ee6` + 分段报告）、main `87f21e581b4745e5c82e2e170d02419c9220309c`。
- 命令（两边同）：`go test -count=1 ./...`（`GOMAXPROCS=2`，`/tmp/goroot/bin/go` go1.27.4）；候选在独占克隆工作树、main 在 detached worktree @ `87f21e5`，顺序执行（初段 `fb4f…` 的首轮回测随租约丢失、未计入，以下为权威重跑）。
- 结果逐字：候选 rc=0、47 包 `ok`；main rc=0、47 包 `ok`；两边 `--- FAIL:`/`FAIL` 行均为（空）。
- 失败集：候选 `[]`、main `[]`，逐名对称差 = `[]`（0）。本轮同步重跑无失败、无需 flake 隔离复跑；工具链与代码面（`TestSnapshotContractAlignment`/`TestPureJSONLifecycleLogfRealRegisterLine` 等定向用例）此前已在两执行端分别定向 PASS（初段全定向记录 + 续跑复跑 4 包 ok）。

## 5. 交叉面与串行登记

- main 写者面（3753 dash 移动端合入 → 续跑时点 MEM 合入刀；3768 server flake 为并行分支-only）：本 lane 未碰 dash CSS/移动端面与 server flake 面；diff 面仅 §6 所列发射面/接线/测试。main 期间漂移 `2a10996` → `87f21e5` 已在 §4 以同步快照处置（回测前后 ls-remote 复核同头）。后续若 MEM 合入触及 executor/relay/sched/cmd 生命周期文件面，登记第 6 步复验时 rebase 面复核（当前无冲突面证据）。
- dash 解析面归 plug-ui lane：legacy `name=`/前缀剥离补强串行登记（§2）；本 lane 未引入其文件、未制造同名冲突。
- colab-lab publish 侧（外部仓）：events 映射、health 可选补齐、旧扁平镜像保留兼容，登记其 lane 串行收敛（裁决表 #4/#6/#7/#8）；本 producer 已与 dash 冻结契约逐字段对齐。

## 6. 改动文件与推送回读

相对被验基线 `a805870`（fix 分支三段）：

- 代码段 `2e2127f`：`cmd/bridge/relaygroups.go`、`cmd/bridge/relay.go`、`cmd/bridge/relaygroups_test.go`（新）、`cmd/bridge/executor_onboard.go`、`internal/executor/lifecycle.go`、`internal/relay/relay.go`、`internal/sched/lifecycle.go` 及对应 `lifecycle*_test.go`（executor/relay/sched）。
- 报告：骨架 `b497e3d` → 代码段 `2e2127f` → 分段 `712d106` → 本终稿；每段 push 后以显式远端 `git ls-remote` 回读分支头一致（终稿推送后回读值见 lane 交接：`fix/plug-runtime-contract-20261206` 头 = 本终稿提交，复验 lane 请以 ls-remote 读取为准）。分支-only：未合 main、未部署、未重启任何容器/进程。

PLUG-RUNTIME-CONTRACT-FIX-DONE
