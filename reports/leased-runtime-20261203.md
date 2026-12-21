# P1-S4c：leased-runtime 泛化（colab → colab / kaggle / modelscope）

日期：2026-12-02
分支：`leased-runtime-20261203`（基于 `main` @ `931e7c6`，只推分支，不合 main、不部署）
基线：`origin/main` @ `931e7c6`

## 0. 结论

- `colab` 专属的池准入语义已泛化为 **leased-runtime**：`colab` / `kaggle` /
  `modelscope` 三类共享租约准入、池内算分、在途预留与溢出层排位，差异只在
  各自的 sched 段与默认端口。
- 既有 colab 行为保持逐字节等价：准入/拒绝文案、默认阈值、单源租约加载、
  热轮转与 colab_proxy 仍只作用于 colab；默认配置下 serviceable 计数口径不变。
- 新增组 B relay（18882）由现有「按策略 `listen.relay` 生成 relay group」机制
  自动派生，未改容器形态、未新增启动参数。
- `go test ./...` 全绿（详见 §5；唯一不稳定性来自 `internal/server` 的时序敏感
  用例，单独重跑通过，与本次改动无关）。

## 1. 第 0 步：工作区核实

| 事实 | 结论 |
| --- | --- |
| `/work/bridge` 无 `.git` | 是部署工作区（含 `.bridge-workspace-manifest.json`），不是 git 检出 |
| `/work/bridge` 与 `origin/main` 比对 | **落后**于 main：不含 sec-hardening lane（`f98aeb3` relay 租约校验、`fbf73d5` local cwd 白名单、`af3ec59` compose 加固）等提交 |
| git 操作位置 | 新克隆 `/work/bridge-clone`（`origin/main` @ `931e7c6`），凭据取自 `/work/gitcred-stage/.git-credentials`（未打印） |

因此实现先在 `/work/bridge` 完成并跑通，再把**仅属于本次改动的 hunk** 重新落
到 `main` 基线（`/work/bridge-clone`）上，避免把部署工作区的旧代码误带回 main。
两处的调度/执行端/预检代码一致；例外是 relay 租约校验：它源于 main 的
sec-hardening lane（`f98aeb3`），部署工作区没有该代码，所以
`RequireLease` + `LeaseFiles` 只存在于基于 main 的分支，工作区保持原 relay 实现。

## 2. 设计

### 2.1 kind 类别

- `internal/executor/policy.go` 新增 `KindKaggle` / `KindModelScope`，
  `IsLeasedRuntime()` 替代 colab-only 判定；`IsColab()` 缩小为 Colab 专属
  （热轮转、`colab_proxy`、`ColabRelayBackends`）。
- 默认端口：colab 组 A `relay=18881` / backend `19002`；kaggle/modelscope
  组 B `relay=18882` / backend `19006` / `19007`；常驻执行端 `18880` / `19001`。
- `Validate`：四种 kind 均合法；leased-runtime 必须有 `lease_file`；
  `proxy_port`、`sched` 覆盖仍按类别收口（proxy 仅 colab，sched 仅 leased）。
- `Apply/Check`：`backends.json` 为 leased-runtime 写 `kind`；`sched` 覆盖写入
  `SchedSection()` 对应的 `colab` / `kaggle` / `modelscope` 段。

### 2.2 多源租约视图（`internal/sched/colab.go`）

- `LeaseSource{Kind,Path}`：默认三源
  - colab：`BRIDGE_COLAB_LEASE` 或 `~/.config/bridge/colab-lease.json`（`Kind=""`，保持旧文件语义）
  - kaggle：`BRIDGE_KAGGLE_LEASE` 或 `~/.config/bridge/kaggle-lease.json`
  - modelscope：`BRIDGE_MODELSCOPE_LEASE` 或 `~/.config/bridge/modelscope-lease.json`
- 三份文件同格式；合并进同一 `Leases` map（key=backend），仅对**未写 kind**
  的租约按来源打标。colab 源保持空 Kind，旧行为不变。
- `LoadColabRuntimeStateFrom(leasePath,...)` 仍是单源加载，且不打 kind；
  `LoadColabRuntimeStateFromSources` 是新的多源入口。`LeasePath` 取第一个
  非空来源（在途预留文件仍落在 colab 租约同目录，文件名不变）。
- 类别作用域辅助：`leasesOfKind`、`LiveLeasesForPoolKind`、
  `HealthyPoolLeaseKind`、`fallbackLeaseKind`、`rotationViewKind`、
  `PoolLeasesKind`；旧方法全部委托到 `KindColab`。
- `LeaseForKind`：colab 保留 runtime-id → 轮转 active → 池租约的兜底链；
  kaggle/modelscope 只按 id/后端名精确匹配，**不**借用 colab 的 RotationView。
- `Candidate.LeaseKind()`：`Kind` 优先、`RuntimeKind` 兜底，归一化到三类之一；
  `IsLeasedRuntime()` / `IsColab()` 据此判定。

### 2.3 池准入与 sched 段

- `colabAdmission` 改为按 `Candidate.LeaseKind()` 取
  `Policy.LeasedRuntime(kind)` 的阈值，文案用 `label := kind`：
  colab 的 label 就是 `"colab"`，因此所有既有 reason 字符串逐字节不变。
- 死租约兜底（`fallbackLeaseKind`）仅当 `lease.Backend == label` 时启用，
  且非 colab 的 draining 直接拒绝（无热轮转）。
- `colab_pool.go`：`poolOutcome` 增加 `label`；`poolLabel()` 取首个候选类别，
  空候选默认 `colab`；拒绝文案 `"<kind> pool: all N leases rejected: ..."`。
- `decide.go`：affinity stale-runtime、冷却、候选准入、`fitForAffinity`、
  `prefer_stable` 分层全部改用 `IsLeasedRuntime()` +
  `LeasedRuntime(kind)`；colab 段配置不变时结果不变。
- `Policy` 新增 `kaggle` / `modelscope` 两段（与 `ColabPolicy` 同构），
  默认值与 colab 完全一致（`defaultLeasedPolicy()`，每段独立 `*bool`）；
  `normalizeLeasedPolicy` 统一补齐三段。

### 2.4 preflight

- `isColab` → `leasedRuntimeKind(b,h)`（Kind 优先、RuntimeKind 兜底）。
- 池准入缓存由单个 `*poolCache` 改为 `map[kind]*poolCache`，三类互不串用；
  colab 仍兼容历史无 `kind` 的 executor 策略文件。
- `colabPoolTarget` → `leasedPoolTarget(kind,...)`：只枚举该 kind 的活租约、
  只直探该 kind 的 executor 端口；拒绝文案带 kind 前缀。
- `leaseCandidate` 的 `Kind` 以租约来源为准（`l.Kind` 非空则覆盖
  `backends.json` 的通用行名），保证准入走同类别的 sched 段。

### 2.5 relay 组 B

- `internal/executor/policy.go` 的 `defaultRelayPort` 让 kaggle/modelscope
  默认 `listen.relay=18882`；现有 `RelayPorts` / `RelayGroup` /
  `RelayArgsFor` / `newRelayGroup` 机制自动生成第二个 group 与监听口，
  与组 A 18881 并存，容器形态与启动参数不变。
- `cmd/bridge/relaygroups.go`：group 类型与租约校验从 `IsColab()` 改为
  `IsLeasedRuntime()`，组 B 注册同样绑定活跃租约（`RequireLease`），
  `GroupKind` 取具体 kind（`kaggle` / `modelscope`）。
- `internal/relay`：`Config` 新增 `LeaseFiles []string`，`verifyLease` 逐个
  文件匹配（为空时退回单 `LeaseFile`，组 A 行为不变）。组 B 同时挂 kaggle /
  modelscope 时两者租约文件不同，不再要求合并成同一份。
- 约束（沿用现有 relay 语义）：**同一个 relay 端口只能有一套 token_file**，
  所以组 B 内 kaggle 与 modelscope 的策略必须指向同一个 `token_file`；
  租约文件可以各自独立（由上面的多文件校验支持）。不同账号仍要各自使用
  不同的 `listen.backend` 端口。

### 2.6 floor 跨池计数

- `sched.json` 新增 `floor.include_leased_pools`（`*bool`，**默认 false**）。
- 新增 `Manager.ServiceableCount(now)`：默认只数 colab 活租约；开关打开后
  额外计入 kaggle/modelscope 的活租约（`LiveLeasesForPoolKind`，口径与
  原 colab 计数一致）。该 API 供 S5 启用门消费；本仓库内尚无 S5 门调用点，
  默认配置下数值与改动前完全相同。

## 3. 与既有 colab 行为的等价性

| 维度 | 改动前 | 改动后（colab） | 证据 |
| --- | --- | --- | --- |
| 准入/拒绝文案 | `colab ...` | `label=kind="colab"`，逐字节相同 | `colabAdmission`；preflight/sched 既有用例全绿 |
| 默认阈值 | Enabled/RequireLease/600/900/1/1.0/85/2/300/3600/lease/true | `defaultLeasedPolicy()` 同值 | `TestSchedSectionsGatePerKind`、既有 sched 用例 |
| 单源加载 | `LoadColabRuntimeStateFrom` 不读 kaggle 文件 | 委托到 `LoadColabRuntimeStateFromSources([{Path}])`，Kind 仍为空 | 旧调用方与测试不变 |
| 热轮转 / proxy | colab 专属 | `rotationViewKind("colab")`、`LeaseForKind` 非 colab 不借 RotationView | `TestLoadColabRuntimeStateFromSourcesTagsKind` |
| 池准入 | `LiveLeasesForPool` | 委托到 `LiveLeasesForPoolKind(colab)` | `internal/sched`、`internal/preflight` 全绿 |
| 溢出层排位 | `Policy.Colab.PrefersStable()` | 三类各自 `PrefersStable()`；colab 默认 true，不变 | `decide_test.go` |
| serviceable | colab-only | `floor.include_leased_pools` 默认 false → colab-only | `TestServiceableCountFloorSwitch` |

## 4. 变更文件

修改（16）：

```
cmd/bridge/exec.go              isColabTarget 识别三类租约（冷却记账）
cmd/bridge/executor.go          kindLabel 用 IsLeasedRuntime/具体 kind
cmd/bridge/relaygroups.go       group B 租约校验（RequireLease/GroupKind）
cmd/bridge/sched.go             why 视图打印具体 kind
cmd/bridge/schedwire.go         Draining 查询用 LeaseForKind
cmd/bridge/shim.go              isColabBackend 识别三类租约
internal/executor/apply.go      kind 写入 + sched 段选择
internal/executor/policy.go     kind 常量/默认端口/校验/SchedSection
internal/piauth/piauth.go       认证同步覆盖全部 leased-runtime 后端
internal/preflight/preflight.go 按 kind 的池准入与缓存
internal/relay/relay.go         LeaseFiles 多租约文件校验（组 B）
internal/sched/colab.go         多源租约 + 按类别作用域
internal/sched/colab_pool.go    池决策 label 泛化
internal/sched/decide.go        IsLeasedRuntime + 按类别策略
internal/sched/decide_test.go   隔离 kaggle/modelscope 租约路径
internal/sched/policy.go        kaggle/modelscope 段 + floor 开关
```

新增（4）：

```
internal/sched/leased_runtime.go                     ServiceableCount（floor）
internal/sched/leased_runtime_test.go                类别识别/多源/池/分段/floor
internal/executor/leased_runtime_test.go             默认端口/校验/apply/relay B
internal/preflight/preflight_leased_pool_test.go     kaggle 池准入端到端
```

测试补充：`internal/relay/relay_lease_test.go` 新增
`TestRegisterLeaseAcceptsAcrossMultipleFiles`（kaggle/modelscope 各用自己的
租约文件注册到同一组 B）。

## 5. 测试

### 5.1 基线

- `/tmp/baseline-test.log`（改动前的 main 克隆）：唯一失败
  `cmd/acp-remote TestMigrationIntegrationDualLeases`（`没有同步器`）。
- 任务备注允许失败的 `TestNewRelayGroupErrors` 在基线与本次均为 **PASS**，
  与备注不符，按实际记录。

### 5.2 本次结果

- 目标包（clone，`go test` 非缓存）：
  `internal/sched`、`internal/executor`、`internal/preflight`、`internal/piauth`、
  `internal/relay`、`cmd/bridge` 全部 `ok`。
- 新增 12 个用例全部通过：
  - sched：`TestCandidateLeaseKindDetection`、
    `TestLoadColabRuntimeStateFromSourcesTagsKind`、
    `TestLeasedPoolAdmissionPickAndReject`、`TestLeasedPoolTieBreak`、
    `TestSchedSectionsGatePerKind`、`TestServiceableCountFloorSwitch`
  - executor：`TestLeasedKindValidateAndDefaults`、
    `TestLeasedKindRequiresLeaseFile`、`TestApplyWritesLeasedKindAndSection`、
    `TestRelayGroupBFromPolicies`
  - preflight：`TestChooseLeasedPoolPicksFreeKaggleLease`
  - relay：`TestRegisterLeaseAcceptsAcrossMultipleFiles`
- 全量 `go test ./...`（`/work/bridge-clone`，干净 main 基线 + 本补丁）：
  **EXIT=0，47 个包 `ok`，0 失败**；`cmd/acp-remote` 59.9s 通过。
  说明：在 `/work/bridge` 部署工作区跑全量时，`internal/server` 的
  `TestLifecycleObservableEndToEnd` / `TestRunRecordsTombstoneOnExit` 曾在
  整包并发负载下偶发失败；该包单独 `-count=1` 重跑即通过，且本补丁未触及
  `internal/server`，判定为既有时序敏感性，与本改动无关。

## 6. 部署清单（本次不执行）

1. **执行端策略**（每类至少一份；组 B 共用同一 `token_file`）：
   ```json
   {
     "version": 1, "name": "kaggle-a", "kind": "kaggle",
     "token_file": "~/.config/bridge/relay-token",
     "lease_file": "~/.config/bridge/kaggle-lease.json",
     "tunnel": "wss://<relay-host>/v1/tunnel/register",
     "listen": {"relay": 18882, "backend": 19006},
     "sched": {"min_remaining_s": 900, "reserve_slots": 1}
   }
   ```
   modelscope 同构：`kind=modelscope`、`listen.backend=19007`、同 `token_file`。
   多账号各自用不同的 `listen.backend`（19006 段内递增）。
2. **执行端租约标识**：组 B relay 现在 `RequireLease=true`，kaggle/modelscope
   启动 `bridge serve` 时必须带 `-lease-id` 或 `BRIDGE_LEASE_ID`（bootstrap
   通常已写 `BRIDGE_RUNTIME_ID` 作为回落），否则注册被拒。
3. **租约文件**：kaggle/modelscope 控制器按 colab 同格式发布
   `{"version":1,"leases":[{"backend":"kaggle-a","id":"...","status":"active",...}]}`；
   控制面可用 `BRIDGE_KAGGLE_LEASE` / `BRIDGE_MODELSCOPE_LEASE` 改路径。
4. **relay**：`bridge executor apply` 后重启既有 relay 进程即可；`RelayPorts`
   会自动多出 18882 group。无需新容器、无需新 flag。防火墙放行 18882。
5. **sched.json**：按需增加 `kaggle` / `modelscope` 两段（字段与 `colab` 相同，
   缺省自动补同值）；**启用门翻牌前保持** `"floor": {"include_leased_pools": false}`
   （或省略），serviceable 仍只数 colab。
6. **回滚**：删除 kaggle/modelscope 策略文件并重启 relay；sched 段可留着（无
   租约文件时为空操作）。代码回滚只需回退本分支。

## 7. 已知边界

- 热轮转（active→warm）、`colab_proxy`、`proxy_port` 仍仅 colab；kaggle/modelscope
  的 draining 直接停新会话，不做 warm 切换。
- 在途预留文件仍名 `colab-inflight.json`，位于 colab 租约同目录；按 backend 名
  记账，三类后端名不冲突，因此共用一份文件不会串账（保留文件名是为了不破坏
  现有部署与测试）。
- 池直探按 kind 过滤 executor 策略；若人为让 colab 与 kaggle 共用同一
  `listen.backend` 端口，会触发各自的「共享端口不直探」保护，退回单租约路径。
- 组 B 的 `LeaseFiles` 集合在 relay 建组时从策略读取（与 token 相同）；运行中
  新加 kaggle/modelscope 策略虽能热加载后端名，但其租约文件要重启 relay 才
  纳入校验，届时重启该组即可（不影响组 A）。
- `ServiceableCount` 已提供但本仓库暂无 S5 启用门调用点；开关默认 false，
  不影响现有 floor 语义。
