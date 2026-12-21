# plug-runtime-20261206：「随接随用」通用运行时适配（resident provider + onboard/offboard 生命周期）

日期：2026-12-06
分支：`feat/plug-runtime-20261206`（基于 `origin/main` @ `18e733aa77b5119161bb50398da8369ce505f7e2`，只推分支，未合 main、未动生产配置）
骨架提交：`7ec3b5d937c7e920f3952fbd1b6f8e50697e6a83`（Gate0 后先推占位并 ls-remote 核对）
实现推送头：`a27c4b5682852b1746146e89ecd45df49c4dfdba`（`git ls-remote https://github.com/stickland1101/bridge.git refs/heads/feat/plug-runtime-20261206` 核对一致；本报告提交为其后续推送，头在任务回报中复核）

## 0. 结论

- leased-runtime 泛化（2026-12-03 合入 main，见 `reports/leased-runtime-20261203.md`）未重做：池准入双来源、relay 组 B、floor 跨池开关默认关全部沿用。本 lane 只补缺口：常驻型 provider（无租约的服务器/厂商 VM，如 Prized Box、任意 VPS）的泛用接入与摘除。
- 策略 v2 是兼容扩展（不升 `version` 语义、不改旧字段含义）：`kind: resident|leased` 两分法落地，旧的具体 leased 值（colab/kaggle/modelscope）与 legacy 空 kind 全部保留原义；`provider` 驱动 register 路径推导；`bootstrap` 与 onboard 元数据可选。
- 新增 `bridge executor onboard|offboard` 生命周期：生成/吊销 token、生成/删除策略、apply 派生 backends、relay 组与 register 别名、bootstrap 包渲染、nginx + canonical 同步清单、验证门清单；两命令均支持 `-dry-run`（不落任何文件）。
- Prized 验收（dry-run）全中：后端 `19021`、relay `18883`、`register-prized`、`max_concurrent 2`、`priority 100`、agents `pi/claude/qoder`、roots `/work,/tmp`。
- 零回归：基线与改动后 `go test ./...` 均为 47 包 `ok`、0 FAIL，失败集对称差为空；legacy/colab/kaggle/modelscope 策略的 apply 产出、policy hash、relay 参数、sched 拒绝文案逐字不变（见 §5 证据）。

## 1. Gate0

1. 凭据：`mkdir -p ~/.config/git && cp /work/credstage/.git-credentials ~/.config/git/credentials && chmod 600`，`git config --global credential.helper store` → `gate1_ok`（凭据文件未打印内容）。
2. 远端（只认显式 URL，不从租约文件推断）：`git ls-remote https://github.com/stickland1101/bridge.git HEAD` → `18e733aa… HEAD`，rc=0。
3. 克隆会话目录、基于 `origin/main` 建分支 `feat/plug-runtime-20261206`，先推骨架提交 `7ec3b5d` 并 `ls-remote` 核对远端头，再写代码；实现批次推后头 `a27c4b5…` 同样经 `ls-remote` 核对（见文首）。

## 2. 审计结论（main @ 18e733a 现状 → 缺口）

| 面 | main 现状 | 缺口（本 lane 补齐） |
| --- | --- | --- |
| 策略模型 | `Kind` 只有空/colab/kaggle/modelscope；`IsLeasedRuntime` 已泛化三池；resident 无显式标记、无 provider | 无 `resident/leased` 两分标记、无 provider、无 register 推导、无 bootstrap/onboard 元数据 → §3 |
| 注册路由 | relay 硬编码单一 `/v1/tunnel/register`；nginx canonical 只有默认 location | 新厂商入口 `register-<provider>` 无从派生与挂载；config-guard 只认默认挂载串 → relay 别名 + nginx snippet + canonical 清单（§3、§6） |
| 准入 | preflight：leased 走池/单租约，resident 走 priority 路径；探活失败时 resident 原因直接用 `ErrText` 原文（拨号细节裸露）；sched `candidateAdmission` 的 resident 原因只有短码（`unhealthy/saturated/resource`） | resident 需要 relay 探活口径下可读、脱敏的原因，外加排空后停新活的开关 → §4 |
| relay 组 | 已按 `listen.relay` 端口从策略派生 group，组内 token_file 须一致（复用，不改） | 新组端口的启动参数需要带上别名 register 路径 → `RelayArgsFor`/`relaygroups` 透传（仅非默认路径时加参数） |
| 接入面 | `bridge executor ls|show|apply|check|relay`；token 由执行端侧自备；端口/策略全靠手写 | 无「给一台机器、一条命令接入」的生命周期 → §6 |
| 摘除面 | Apply 只做 upsert 不删条目；无 deregister 路径；排空开关只有 leased 的 colab-control 路径 | offboard 需要排空→迁移等待→注销后端/relay 组→吊销 token 的闭环 → §6 |

已泛化、不重做：`IsLeasedRuntime` 池准入（双来源租约视图）、relay 组 B（18882）、floor `include_leased_pools` 默认关、`LiveLeasesForPoolKind`、广义成本派发。

## 3. 共享契约实现（策略 v2 兼容扩展）

字段（`internal/executor/policy.go`）：

- `kind: resident|leased`：`KindResident="resident"`、`KindLeased="leased"`（generic leased，池由 `provider` 指明具体值时归到该池）。既有 `colab/kaggle/modelscope` 值不变；空 kind = legacy agent，`IsResidentRuntime()=true`、`RuntimeCategory()="resident"`。
- `provider: string`：小写字母开头、字母/数字/`-`/`_`、最长 32（`providerRe`，`SanitizeProvider` 仅作推导兜底清洗）。`RegisterPath()`：provider 非空 → `/v1/tunnel/register-<provider>`；空 → 默认 `/v1/tunnel/register`（legacy 逐字不变，`DefaultRegisterPath`）；`RegisterPathsFor(group)` 给 relay 组收集非默认别名（去重升序）。
- lease 约束：`IsLeasedRuntime()`（含 generic leased）必须 `lease_file`；resident（含 legacy 空 kind）带 `lease_file` 直接拒绝（文案：健康走 relay 探活、无租约门控）。`sched` 覆盖只允许 leased、`proxy_port` 仍只允许 colab（generic leased + `provider=colab` 时 `IsColab()` 为真，显式推导）。
- `bootstrap: {profile: vm-systemd|kernel-blocking|docker, pi_version, artifacts_manifest}`：类型 `Bootstrap`；profile 非空时必须是三值之一，缺失按 `vm-systemd` 渲染。
- onboard 元数据 `{provisioner, instance_id}`：类型 `OnboardMeta`，策略里 `onboard: {provisioner, instance_id}`；同时支持顶层 `provisioner`/`instance_id` 兼容写法，`normalize()` 双向同步。

零回归要点：

- `desiredBackend`：legacy 空 kind 不写 `kind`、不写 `provider`（删除既有键防残留）；显式 resident 才写 `kind=resident`；provider 非空才写 `provider`。apply 产出对旧策略字节级不变（`TestLegacyApplyByteStable`）。
- `policyHash`：空 `bootstrap`/`onboard` 是 Go struct `omitempty` 的假象（marshal 成 `{}`），hash 入参里剔除，保证升级前后旧策略 hash 不变（apply 不会因升级全量重写状态）。
- `defaultBackendPort/defaultRelayPort`：generic leased 的 relay 默认 18882，后端口按 provider 池兜底；resident/legacy 默认不变。
- `RelayArgsFor`：组内全是 legacy（无 provider）时不加任何参数，命令行逐字不变；只有存在非默认 register 路径时才追加 `-register-paths`。
- `executor ls/show`：类型列对无 provider 的常驻仍显示「常驻」；有 provider 才显示「常驻/<provider>」，show 新增厂商/注册/启动包行（只增行，不改旧行）。

relay 别名：`relay.Config.RegisterPaths` + `Handler()` 在默认路径之外注册别名（同一 `handleRegister`）；路径经 `validRegisterPath` 严格校验（只接受 `/v1/tunnel/register[-<provider>]`，防 ServeMux 通配语义）。单进程模式 `-register-paths`、多 group 模式 `newRelayGroup` 均透传。nginx snippet 的 `proxy_pass` 同时把路径重写回默认 register，故老 relay（未注册别名）也能接新入口，双路兼容。

## 4. Resident 准入

- preflight（`internal/preflight`）：resident 后端（`leasedRuntimeKind()==""`，含 legacy 空 kind 与显式 `kind=resident`）走既有 priority 路径——健康以 router 对后端 URL 的探活为准（后端 URL 即 relay 后端端口，`/v1/health` 经 relay 端口），无租约门控。失败原因脱敏归一化（新增 `residentHealthReason`）：只报失败类别/状态码——`resident unhealthy: relay 健康探活未通过 (http 503)` / 超时 / 被拒（后端未挂载）/ 响应不可读 / 不可达，绝不出现 `dial tcp …` 等 `ErrText` 原文；饱和报 `resident saturated: slots …`；资源不足报 `resident insufficient memory/load: mem_avail=… load1=… est=…`。leased 路径的原因分支逐字保持原样（含旧测试锁定的 503 文案口径：resident 侧保留状态码子串）。
- 排空：resident 复用 `colab-control.json` 的按-backend 键控排空开关（与租约无关）。preflight 与 sched `candidateAdmission` 在健康/槽位/资源闸之后、leased 准入之前查 resident 排空：命中报 `resident drain: <reason>`（码 `WaitReasonLeaseDraining`），只停新会话；`fitForAffinity` 不查排空，已有会话接续不受影响，与 leased manual drain 同语义。
- sched why：`Candidate.Provider` 从 backends.json 透传（`client.Backend.Provider` 新字段，legacy 条目无此键）；`buildSchedCandidates` 给 resident 打排空标志。`sched why` 对 resident 额外打印 `ResidentWhy` 一行可读结论（`resident(prized) ready/unhealthy/slots full/load high/insufficient memory/draining…`，含槽位/负载/内存数字，无原始错误）。核心决策原因串（`unhealthy/saturated/resource`）逐字不动——它们是日志/等待原因码契约，why 的可读行是展示层补充。

## 5. 测试与零回归证据

基线（改动前，骨架提交即 main + 空报告）：Go 1.27.4（本租约现装）`GOMAXPROCS=2 go test -p 2 ./...` → 47 包 `ok`，0 FAIL。
改动后同命令重跑 → 47 包 `ok`，0 FAIL；以包为单位的失败集与基线做对称差 → 空（`SYMDIFF_EMPTY`，双方 47 包口径一致）。`go vet ./...` 仅余 `internal/dash/three_pool.go` 既有 struct tag 提示（未触碰该文件，非本 lane 引入）。

新增用例（均通过）：

- `internal/executor/onboard_test.go`：prized 默认计划全字段（端口/register/max/priority/agents/roots/bootstrap/nginx/canonical/验证门）；端口顺延分配与显式覆盖、同名/冲突拒绝；register 推导三态；resident 禁 lease_file、generic leased 必 lease_file、非法 profile/provider 拒绝、onboard 元数据双写；legacy apply 字节稳定 + hash 零回归；resident apply 写 kind/provider 且不动 sched.json；token 0600 且拒绝覆盖、策略回读、注销摘除；offboard 步骤完整性；三种 bootstrap 渲染。
- `internal/preflight/resident_test.go`：resident 健康经 relay 端口选中且原因可读；503 与拒连两类失败原因脱敏（断言不含 `empty backend`/`dial tcp`）；排空阻断新会话；槽位满原因。
- `internal/sched/resident_test.go`：resident/legacy/generic-leased 归类；准入与排空开关（ColabDrain/Resume）；`ResidentWhy` 五态文案 + leased 不适用。
- `internal/relay/register_path_test.go`：别名与默认路径同路由、未声明别名 404、路径形状校验。
- `cmd/bridge/executor_onboard_test.go`：CLI prized dry-run 输出全口径且策略目录不落盘；真实 onboard→offboard(dry)→offboard 全链路（token 0600 且值不回显、策略/后端/relay 组/token 逐项摘除）。

现有策略回归口径：`agent.json`（无 kind）、`colab-*.json`（kind=colab）、`kaggle-probe.json`（kind=colab+lease_file）、`modelscope-*.json` 的形状由上述单测中的 legacy/colab/generic 用例与全量既有测试覆盖（executor/preflight/sched/relay/cmd/bridge 既有套件全绿）。控制面生产策略文件的 `bridge executor check` 需在控制面由监管复跑（本 lane 未动生产配置，见 §7）。

## 6. 生命周期：onboard / offboard

`bridge executor onboard -provider <p> -name <n> [-backend-port][-relay-port][-dry-run]`（其余可选：`-token-file`、`-relay-host`、`-roots`、`-agents`、`-max-concurrent`、`-priority`、`-profile`、`-pi-version`、`-artifacts-manifest`、`-provisioner`、`-instance-id`）：

1. 生成 token 文件（crypto/rand 32 字节 hex，文件 `0600`、`O_EXCL` 拒绝覆盖，值永远不回显）；默认路径 `~/.config/bridge/<name>.token`。
2. 生成策略（version 2、kind=resident、provider、bootstrap、listen 端口、sessions.max=max_concurrent、idle 45m、roots/agents）——prized 已知默认：后端 19021、relay 18883；未知 provider 在同基址顺延分配（避开已占用）。同名策略存在时拒绝（dry-run 例外：只展示计划、不阻断）。
3. 写策略文件并跑一次 `executor apply` 派生 backends.json 条目（resident 不写 sched 的 leased 段）。
4. relay 组：输出 listen 端口、register 路径与 relay 启动参数（含 `-register-paths`）；新组端口需监管重启 relay 生效（既有组内新后端走策略热加载），命令本身不重启 relay 进程。
5. 输出 nginx `location = /v1/tunnel/register-<provider>` snippet 与 canonical 同步清单（见 §7 红线）。
6. 渲染 bootstrap 包：serve 命令（`-connect wss://<host><register路径>`、token 只经 `BRIDGE_TOKEN`）+ 按 profile 的托管形态（vm-systemd unit / kernel-blocking 阻塞自拉脚本 / docker run）+ artifacts 安装列表（bridge 二进制与各 agent，pi_version/manifest 透传）。
7. 输出验证门清单（relay 端口与后端端口的 `/v1/health`、`executor check`、`sched why`、实测命令、token 权限）。

`bridge executor offboard -name <n> [-dry-run] [-timeout]`：

1. 排空：写 colab-control 排空条目（reason=offboard），停新会话。
2. 迁移等待：轮询后端 `/v1/health` 会话数至归零；超时强制摘除并告警在途会话会被切断；探不通视为已归零（后端已不在，等待无意义）。
3. 注销：删策略文件；`DeregisterBackend` 从 backends.json 与 executors 状态摘条目（Apply 只 upsert，删除走这里）。
4. relay 组：该 relay 端口无其它策略共用时在 relay-control 置 `disabled`（reason=offboard）；仍有共用时只摘本后端、不连坐整组。
5. 吊销：删 token 文件并清排空开关；输出 nginx 移除与三方 canonical 同步清单、执行端停服清单。

两命令 `-dry-run` 只打印计划（策略摘要、端口、register、全部步骤与清单），不生成 token、不写策略、不碰 backends/relay-control/colab-control（单测断言目录不存在/文件未删）。

Prized dry-run 验收摘录（实测输出，token 路径为沙箱 HOME）：

```
onboard prized (provider=prized kind=resident) [dry-run]
  token     <home>/.config/bridge/prized.token（0600，生成时不回显值）
  后端      19021 -> http://127.0.0.1:19021
  relay     18883 register /v1/tunnel/register-prized
  max_concurrent 2 priority 100 agents pi,claude,qoder roots /work,/tmp
步骤: 生成 token → 写策略并 apply → relay 组 18883 → nginx 片段三方同步 → bootstrap 起 serve → 验证门
nginx snippet: location = /v1/tunnel/register-prized { proxy_pass http://127.0.0.1:18883/v1/tunnel/register; … }
[dry-run] 未写入任何文件（token/策略/backends 均未生成）
```

offboard dry-run 同样输出排空/迁移等待/注销后端/注销 relay 组/吊销 token 五步与 nginx 移除清单，并声明未落任何文件。

## 7. 约束与边界

- 只推本分支，未合 main；未改任何生产配置（控制面 apply、nginx、relay 均未动）。真实 onboard 亦只写「命令所在机器」的策略目录与派生文件并经既有 Apply 路径；nginx 编辑与 relay 重启按清单由监管执行。
- canonical 同步清单带红线提醒：宿主 live 版与仓库版 canonical 的 listen 段可能不一致（2026-12-02 漂移事件：宿主为 1443 proxy_protocol 流入口，仓库版仍是旧 `listen 443 ssl`）。同步时只向三方（宿主 live、`/opt/canonical` 黄金副本、仓库 `deploy/watchdog/canonical/code.stickland.top`）各加同一条 register location，禁止用仓库版整文件覆盖宿主 listen 配置；config-guard 校验串须包含新 register 路径，否则恢复逻辑会冲掉新入口。
- token 值未写入代码、报告、输出；dry-run 在 token 生成前以形状校验（`validateShape`）代替密钥长度校验。
- 与 colab-lab lane 的共享契约以 §3 为准：kind 两分法 + provider 推导 register + bootstrap/onboard 元数据；若对方 lane 需要增补字段，须先对齐 §3 口径再改（本 lane 未单方扩展契约外语义）。

## 8. 契约对齐补充（UI/日志 schema，2026-12-06 用户定：UI/日志随接随显示）

对齐推送头：`23515d2df1a96021f9d746afa4f302edd7aac56f`（ls-remote 核对；本节补记于其后的报告提交）。bridge dash UI lane（conv 3526）按本节字段渲染。

### 8.1 状态 schema

```
{provider, kind, updated_at,
 backends:[{name, state, health_ok, load, mem_pct, sessions:{active,max},
            lease:{role,remaining_s,expires_at}|null,
            balance:{amount,currency,runway_h}|null, region, size, instance_id}],
 events:[{ts,event,backend,detail}]}
```

- 类型：`internal/executor` 的 `StatusSnapshot/BackendStatus`（`lifecycle.go`），JSON 键面逐字如上；`Policy.StatusSnapshotFor(state, health, updatedAt, events)` 构造，`HealthView` 由调用方从探活结果投影（executor 不依赖 client 细节）。`ts/updated_at` 为 RFC3339。
- `kind` = `RuntimeCategory()` 两分法（resident/leased）；`state` 是生命周期状态（`planned`→`onboarded`→`registered`，摘除侧 `draining`→`deregistered`），与 `health_ok`（探活布尔）正交；注册态由 relay 上报（§8.2 的 register 事件），onboard 命令本身不冒充已注册。
- `lease`：resident（含 legacy）恒 `null`；leased 在调用方给出租约视图时填 `{role,remaining_s,expires_at}`（expires_at 为 Unix 秒）。
- `balance`：当前无厂商余额数据源，恒 `null`（键存在）；待 provider 余额源接入后由同一字段填，非本 lane 猜测数值。
- `region/size`：策略新增两个可选展示字段（`region`/`size`，不参与调度，空=空串）；onboard 新增 `-region`/`-size` 旗标。`instance_id` 取 onboard 元数据。
- onboard/offboard 输出：文本模式在人类段之后固定附「生命周期日志:」行与「状态快照:」JSON 段；`-json` 模式的 `plan.status`/`plan.logs` 同形（真实执行在完成后回填 executed 事件与 `onboarded`/`deregistered` 状态，失败走 stderr 的 error 事件行）。

### 8.2 日志 schema 与三处发射面

```
{ts, level, provider, backend, kind, event, session_id?, msg}
   event ∈ onboard|register|health|drain|migrate|offboard|error|info
```

同形类型三份（executor/relay/sched 各一份，字段名一致，dash 按字段名解析）：

| 发射面 | 事件 | 说明 |
| --- | --- | --- |
| `bridge executor onboard/offboard` | onboard（planned/executed）、drain/migrate/offboard（planned→executed）、error（失败） | 计划里带 `planned:` 明细；真实执行追加 `executed:`；`register` 不由本命令冒充，待执行端真连上 relay 后由 relay 发 |
| relay（`internal/relay`） | register（注册成功/同名顶替 warn）、error（各类注册拒绝）、health（隧道断开：异常→error、计划内→info） | 旧文本日志（`REGISTER OK …`/`DISCONNECT …` 等）逐字保留，结构化行只是同源追加；msg 避开旧计数断言子串。多 group 模式走无 `relay[<id>]` 前缀的日志通道保持纯 JSON，组内 provider 唯一时填 `provider` |
| sched（`internal/sched`） | drain（排空设置/清除）、error（排空写失败） | `Manager.Lifecyclef` 钩子，默认 nil 不发（行为不变）；`bridge sched drain/resume` CLI 接到 stderr JSON 行。`kind` 由后端有无活跃租约归一（有→leased、无→resident） |

- `session_id`：schema 支持，当前三处发射面均为空（省略键）；会话级事件归 shim/会话日志面，不在本对齐范围冒充。
- relay 的 `/v1/health` 高频探活不逐条发日志（防刷屏）；health 事件只出现在隧道断开分类点（与旧 DISCONNECT-CLASS 同源）。

### 8.3 测试

- `internal/executor/lifecycle_test.go`：快照键面全断言（lease/balance=null、sessions、region/size/instance_id、events）、健康投影（mem_pct=75% 口径、leased lease 填写、resident 恒 null）、日志键面与 session_id 省略/出现、计划 status/logs 与事件枚举。
- `internal/sched/lifecycle_test.go`：drain/resume 两行 JSON 可解析、字段齐、resident/leased kind 归一。
- `internal/relay/lifecycle_test.go`：真实注册（走 register-prized 别名）发 register 行、abrupt 断开发 health/error 行、未白名单拒绝发 error 行；kind 归一与 Logf 回落。
- `cmd/bridge/executor_onboard_test.go`：dry-run 输出含结构化段（`planned`/`draining`、lease/balance=null）、真实 onboard 回填 `executed`+`onboarded`、offboard 三事件 drain→migrate→offboard 有序断言。
- 全量回归重跑：`go test -p 2 ./...` rc=0，47 包 ok、0 FAIL，与 §5 基线对称差仍为空。

## 9. 改动文件

- 一级：`internal/executor/policy.go`、`internal/executor/apply.go`、`internal/executor/onboard.go`（新）
- `internal/preflight/preflight.go`、`internal/sched/{colab,decide}.go`、`internal/relay/relay.go`
- `internal/client/client.go`（`Backend.Provider`）、`cmd/bridge/{executor,executor_onboard,sched,schedwire,relay,relaygroups}.go`
- 测试：`internal/{executor,preflight,sched,relay}` 与 `cmd/bridge` 新增 resident/onboard 用例（见 §5）
- 对齐批次（§8）：`internal/executor/lifecycle.go`（新）、`internal/relay/relay.go` 生命周期行、`internal/sched/{lifecycle,decide,colab}.go`、`cmd/bridge/{executor,executor_onboard,sched,relaygroups}.go` 及对应 `lifecycle*_test.go`

PLUG-RUNTIME-DONE
