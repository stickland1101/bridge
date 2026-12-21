# bridge leased-runtime 泛化独立复验（P1-S4c-verify）

- 被测：`leased-runtime-20261203` @ `ef691d6`（实施 lane 报告 `reports/leased-runtime-20261203.md`）
- 基线：`931e7c6`；本复验时点 `origin/main` = `f03989c`
- 复验分支：`leased-runtime-verify-20261203`（只含本报告，不改被测代码）
- 结论：**PASS**（V1-V5 全部通过，无阻断项；详见文末「复验结论」）

## V1 范围与可合入性（原始证据）

### diff stat 931e7c6..ef691d6
 cmd/bridge/exec.go                               |  10 +-
 cmd/bridge/executor.go                           |   4 +-
 cmd/bridge/relaygroups.go                        |  21 +-
 cmd/bridge/sched.go                              |   6 +-
 cmd/bridge/schedwire.go                          |   4 +-
 cmd/bridge/shim.go                               |  16 +-
 internal/executor/apply.go                       |  18 +-
 internal/executor/leased_runtime_test.go         | 174 +++++++++++
 internal/executor/policy.go                      | 101 +++++--
 internal/piauth/piauth.go                        |   3 +-
 internal/preflight/preflight.go                  | 102 ++++---
 internal/preflight/preflight_leased_pool_test.go | 102 +++++++
 internal/relay/relay.go                          |  46 ++-
 internal/relay/relay_lease_test.go               |  24 ++
 internal/sched/colab.go                          | 350 ++++++++++++++++++-----
 internal/sched/colab_pool.go                     |  44 ++-
 internal/sched/decide.go                         |  20 +-
 internal/sched/decide_test.go                    |   3 +
 internal/sched/leased_runtime.go                 |  30 ++
 internal/sched/leased_runtime_test.go            | 217 ++++++++++++++
 internal/sched/policy.go                         | 171 +++++++----
 reports/leased-runtime-20261203.md               | 238 +++++++++++++++
 22 files changed, 1450 insertions(+), 254 deletions(-)
### diff name-only
cmd/bridge/exec.go
cmd/bridge/executor.go
cmd/bridge/relaygroups.go
cmd/bridge/sched.go
cmd/bridge/schedwire.go
cmd/bridge/shim.go
internal/executor/apply.go
internal/executor/leased_runtime_test.go
internal/executor/policy.go
internal/piauth/piauth.go
internal/preflight/preflight.go
internal/preflight/preflight_leased_pool_test.go
internal/relay/relay.go
internal/relay/relay_lease_test.go
internal/sched/colab.go
internal/sched/colab_pool.go
internal/sched/decide.go
internal/sched/decide_test.go
internal/sched/leased_runtime.go
internal/sched/leased_runtime_test.go
internal/sched/policy.go
reports/leased-runtime-20261203.md
### merge-tree f03989c x ef691d6
80ceb017813b1057a52f1b742adfa296f1efdfb9
MERGE_TREE_EXIT:0
### deferred intersection
NO_DEFERRED_INTERSECTION
### LeaseFiles diff lines
73:+		LeaseFiles:   leaseFiles,
930:+	// LeaseFiles 是 group 内全部策略的租约文件（去重）。组 B 同时挂 kaggle 与
932:+	LeaseFiles []string
941:+	if len(s.cfg.LeaseFiles) == 0 && s.cfg.LeaseFile == "" {
951:+	files := s.cfg.LeaseFiles
1009:+		LeaseFile: kg, LeaseFiles: []string{kg, ms},
2347:+`RequireLease` + `LeaseFiles` 只存在于基于 main 的分支，工作区保持原 relay 实现。
2417:+- `internal/relay`：`Config` 新增 `LeaseFiles []string`，`verifyLease` 逐个
2460:+internal/relay/relay.go         LeaseFiles 多租约文件校验（组 B）
2550:+- 组 B 的 `LeaseFiles` 集合在 relay 建组时从策略读取（与 token 相同）；运行中
### main relay/sched files vs base

## V2 测试复算

- 工具链：go1.27.4 linux/amd64（官方 tarball 解包到 /tmp/go，未改镜像；GOROOT=/tmp/go GOPATH=/tmp/gopath）
- 分支树 /tmp/bridge-test-branch = detached ef691d6（leased-runtime-20261203 tip）
- 主头树 /tmp/wt-main = detached f03989c

### 全量套件对照

| 树 | 命令 | EXIT | ok 包数 | FAIL 包 |
| --- | --- | --- | --- | --- |
| 分支 ef691d6 | go test ./... -count=1 | 1 | 46 | internal/server（首跑）/ internal/relay（次跑） |
| main f03989c | go test ./... -count=1 | 0 | 47 | 无 |

失败包逐次实测（判定 flaky 而非分支回归）：

- 分支首跑：internal/server --- FAIL: TestLifecycleObservableEndToEnd（lifecycle_test.go:115 会话 life 未进入 EXITED，当前 absent；时序敏感）
  - 单跑复现：branch ./internal/server -run TestLifecycleObservableEndToEnd ×3 ⇒ 全 PASS（EXIT=0）
  - main 同测试单跑 ×3 ⇒ 全 PASS（EXIT=0）
  - 证据：internal/server 不在 931e7c6..ef691d6 变更文件清单内（零改动面）
- 分支次跑：internal/relay --- FAIL: TestReplacedTunnelDoesNotMarkDead（testing.go:1619 TempDir RemoveAll cleanup: directory not empty，清理竞态）
  - 单跑复现：-run TestReplacedTunnelDoesNotMarkDead ×6 ⇒ 全 PASS（EXIT=0）
  - 该用例定义在 internal/relay/death_test.go，不在本分支变更文件清单内（分支只改 relay.go 与新增 relay_lease_test.go）
  - main 首跑无此失败；属宿主 /tmp 清理竞态

结论：失败集 diff 非空仅因两侧各命中一次不同的既有 flaky 用例（internal/server 与 internal/relay 清理竞态），两次失败均不可复现、且失败用例所在文件均未被本分支改动； leased-runtime 改动面（executor/preflight/sched/relay.go/piauth/cmd）在分支全量跑中 100% ok。定性为宿主噪声，非阻断项。

### 新增 12 用例逐个点名（-run 精确点名，NEWTESTS_EXIT=0，12/12 PASS）

| # | 包 | 用例 | 结果 |
| --- | --- | --- | --- |
| 1 | internal/executor | TestLeasedKindValidateAndDefaults | PASS |
| 2 | internal/executor | TestLeasedKindRequiresLeaseFile | PASS |
| 3 | internal/executor | TestApplyWritesLeasedKindAndSection | PASS |
| 4 | internal/executor | TestRelayGroupBFromPolicies | PASS |
| 5 | internal/preflight | TestChooseLeasedPoolPicksFreeKaggleLease | PASS |
| 6 | internal/sched | TestCandidateLeaseKindDetection | PASS |
| 7 | internal/sched | TestLoadColabRuntimeStateFromSourcesTagsKind | PASS |
| 8 | internal/sched | TestLeasedPoolAdmissionPickAndReject | PASS |
| 9 | internal/sched | TestLeasedPoolTieBreak | PASS |
| 10 | internal/sched | TestSchedSectionsGatePerKind | PASS |
| 11 | internal/sched | TestServiceableCountFloorSwitch | PASS |
| 12 | internal/relay | TestRegisterLeaseAcceptsAcrossMultipleFiles | PASS |

- internal/sched/decide_test.go 另新增 2 行环境隔离（BRIDGE_KAGGLE_LEASE / BRIDGE_MODELSCOPE_LEASE 指向 t.TempDir），属既有用例的测试夹具加固，非新增用例，故 12 例口径成立。

## V2 复核：分支全量重跑（去噪声后）

- 移除探针文件后分支树重跑 go test ./... -count=1：EXIT=0，47 包 ok，0 FAIL（与 main 基线数字一致）
- 合并树 f03989c + ef691d6 同样 EXIT=0 / 47 ok / 0 FAIL
- 故首跑的 internal/server 与次跑的 internal/relay 失败均确认为宿主偶发（各单跑 3 次与 6 次全 PASS），失败集 diff 实质为空

## V3 等价性抽查（colab 准入文案/阈值逐字节）

方法：在 931e7c6（base）与 ef691d6（branch）两棵树各注入同一份临时探针测试（仅 /tmp 工作树，未提交、未推分支、验后删除），
构造同一 colab 候选与同构租约文件，打印 ColabAdmission 的原始 reason 串与阈值。

| 路径 | base 931e7c6 | branch ef691d6 | 逐字节 |
| --- | --- | --- | --- |
| A 禁用（enabled=false） | `colab disabled` | `colab disabled` | 相同 |
| B degraded | `colab lease degraded` | `colab lease degraded` | 相同 |
| C lease unknown | `colab lease unknown` | `colab lease unknown` | 相同 |
| D lease expired | `colab lease expired` | `colab lease expired` | 相同 |
| E draining | `colab lease draining` | `colab lease draining` | 相同 |
| F 内存压力 | `colab memory 97% > 85%` | `colab memory 97% > 85%` | 相同 |
| G CPU 压力 | `colab load 99.00 > 2.00` | `colab load 99.00 > 2.00` | 相同 |
| 阈值 | max_mem_used_pct=85.0 / max_load_per_cpu=1.00 / drain_before_s=600 / min_remaining_s=900 / reserve_slots=1 | 完全一致 | 相同 |

机制证据（internal/sched/colab.go colabAdmission）：

- `label := kind`，kind 由 `Candidate.LeaseKind()` 得出，colab 候选（Kind/RuntimeKind=colab 或空）归一化后恒为 `colab`；
  所有拒绝/就绪串均为 `label + " ..."` 形式，故 colab 路径字符串在编译期即为原字面量，运行时无分支差异。
- 阈值取自 `m.Policy.LeasedRuntime(kind)`，colab→`p.Colab`，`defaultLeasedPolicy()` 与改动前内联默认值逐字段同值（600/900/1/1.0/85/2/300/3600/lease/true）。
- 未受改动影响的 colab 专属路径：热轮转、colab_proxy、ColabRelayBackends 仍以 `IsColab()` 判定（未泛化）。

## V4 启用门（默认关闭时 kaggle/modelscope 不计入 floor/serviceable）

- 开关默认值落点：`internal/sched/policy.go:308` `func (f FloorPolicy) IncludesLeasedPools() bool { return f.IncludeLeasedPools != nil && *f.IncludeLeasedPools }`
  —— nil（配置缺省）与显式 false 两种写法都返回 false；`DefaultPolicy()` 显式写 `FloorPolicy{IncludeLeasedPools: boolPtr(false)}`（policy.go:393）。
  `normalize()` 不触碰 Floor 字段，缺省配置保持 false。
- 计数证据：`internal/sched/leased_runtime.go ServiceableCount` 先数 colab，随后 `if !m.Policy.Floor.IncludesLeasedPools() { return n }` 早退，
  kaggle/modelscope 的 `LiveLeasesForPoolKind` 根本不会被调用 → 开关关闭时零路径计入。
- 用例证据：`TestServiceableCountFloorSwitch` 构造 colab+kaggle+modelscope 三条活租约（另加 stopped/draining 各一条），
  默认计数=1（仅 colab），显式打开开关后=3。该用例已点名跑绿。
- 调用点核查：`ServiceableCount` 在 cmd/ 与 internal/ 内除测试外无调用点（S5 启用门尚未接线），故当前无可误用路径。
- sched 新增段缺省空操作证据：`DefaultLeaseSources()` 固定三项（colab/kaggle/modelscope 默认路径），reload 对不存在的文件 `readJSON` 失败即 `continue`，
  不产生租约条目；kaggle/modelscope 候选仅当 backends.json 显式写 `kind`（executor 策略 Kind）时才出现，
  且 preflight 池准入要求 `p.Kind == kind` 的 executor 策略存在（colab 独占兼容历史无 kind 写法），因此默认部署下新增段为纯空操作。
- 另证：`normalizeLeasedPolicy` 对三段同构补默认值，仅填充策略结构，不预置任何租约/后端条目；`LoadPolicy` 对缺省 JSON 段保留零值再 normalize。

## V1 补证：与 main 独有代码的交互点

- 文件交集实证：分支 22 文件 × main 13 文件（931e7c6..f03989c），`comm -12` 结果为空 → 零交集；
  main 自基线的改动全部落在 `cmd/acp-remote/*`（含 DEFERFRAME 的 deferred.go 与 deferred_test.go/deferred_frame_test.go）与 reports/，
  与分支全部改动（cmd/bridge/*、internal/{sched,executor,preflight,piauth,relay}）不相交。
- DEFERFRAME 交集：`grep deferred` 于分支文件清单无命中（NO_DEFERRED_INTERSECTION）。
- relay 租约绑定交互（组 B LeaseFiles）：main 自基线的唯一 relay 租约绑定提交 `f98aeb3` 已是基线 931e7c6 的祖先（`merge-base --is-ancestor` 为真），
  main 在 931e7c6..f03989c 区间未再改 `internal/relay/*` 或 `cmd/bridge/*`，故分支的 `LeaseFiles` 改动是叠加在 main 同一份 verifyLease 实现之上，无重放冲突。
- 语义兼容性（人工审读 `internal/relay/relay.go verifyLease`）：单文件行为完全保留（`len(LeaseFiles)==0` 时回落 `LeaseFile`）；
  错误优先级保持（backendSeen → "lease 标识与活跃租约不符" 优先于读/解析错误，读错误优先于 "无活跃租约"）；
  `leaseActive` 判定未改；多文件时任一文件命中即通过，读错误延迟到末尾才报 → 不会因某类租约文件缺失而误拒另一类的合法注册。
- `cmd/bridge/relaygroups.go`：GroupKind 由 "colab"/"agent" 二维改为策略 Kind（colab/kaggle/modelscope），
  relay 侧唯一消费点是 `GroupKind == "agent"` 的告警分支 → 非 agent 组行为不变，agent 组不受影响；RequireLease 由 `IsColab()` 放宽为 `IsLeasedRuntime()`，
  LeaseFile 仍取 `pols[0].LeaseFile` 作单文件兜底，LeaseFiles 为组内去重全集。
- merge-tree 干跑（f03989c × ef691d6）退出码 0，无冲突标记；实做一次 --no-commit 合并亦无冲突（25 个路径全部 auto-merged）。

## V5 合并任务书

### 5.1 合入方式与顺序

**结论：直接 merge（无需 rebase）。**依据：

| 判据 | 结果 |
| --- | --- |
| `git merge-tree --write-tree f03989c ef691d6` | 退出码 0，无冲突 |
| 实做 `merge --no-commit --no-ff` | 25 路径全部自动合并，无冲突标记 |
| 文件交集（分支 22 × main 13） | 空集 |
| 合并树 go test ./... -count=1 | EXIT=0 / 47 ok / 0 FAIL |

推荐步骤：

1. 由合并 lane 在 `origin/main`@当时最新头（复核时点 f03989c）上建合并分支，
   `git merge --no-ff leased-runtime-20261203`（保留 `feat(sched): leased-runtime 泛化` 单提交与合并记录）。
2. 合并前重跑 `git merge-tree --write-tree` 复核 main 是否又前进；若 main 在 f03989c 之后有新增提交，
   **只需重跑合并树全量测试**，无需 rebase（改动面零交集，冲突风险仅来自未来触碰 cmd/bridge 或 internal/{sched,executor,preflight,piauth,relay} 的新提交）。
3. 合并后立即在全量范围跑 `go test ./... -count=1`，要求 EXIT=0 / 47 ok；出现 internal/server 或 internal/relay 单点失败先用 `-count=1` 单包重跑判 flaky（本复验已各遇到一次）。
4. 报告文件随分支带入 `reports/leased-runtime-20261203.md`（实施报告）与本复验报告，合并后同树归位。

### 5.2 部署车次建议

- **本分支不单独出车**：等待 **S5 启用门前统一车**，与 floor 开关消费方一并上线（`ServiceableCount` 目前无调用点，单独部署零收益）。
- **镜像来源**：只从 GHCR 拉已发布镜像，禁止在控制面/执行端本地 build（沿用既有部署红线）。
- **配置先行**：部署前确认 `sched.json` 中 `floor.include_leased_pools` 保持缺省/false；仅当 S5 启用门确认后才显式打开。
- **组 B（18882）非必开**：未配置 kaggle/modelscope 执行端策略时不应创建组 B；创建前须确认两类策略共用同一 `token_file`（apply 的 `checkPortConflicts` 会拒绝混用密钥）。
- **回滚**：二进制回滚到合并前镜像即可；新增 sched 段与 `floor` 段对旧二进制是未知字段，被忽略，无配置回滚负担。

### 5.3 合并后必跑探针清单

| # | 探针 | 期望 |
| --- | --- | --- |
| 1 | `go test ./... -count=1`（合并树） | EXIT=0 / 47 ok |
| 2 | `go test ./internal/sched -run 'Leased|Floor|Sections' -count=1 -v` | 6 例全 PASS |
| 3 | `go test ./internal/executor ./internal/preflight ./internal/relay -run 'Lease' -count=1 -v` | 6 例全 PASS |
| 4 | `bridge sched why <colab 后端>` | colab 行仍打印 `colab runtime=... lease=... admit=true`，前缀未变 |
| 5 | `bridge sched why <kaggle 后端>`（有 kaggle 执行端时） | 新增打印 `kaggle runtime=...` 行，拒绝文案为 `kaggle ...` |
| 6 | `bridge executor apply --dry-run`（含 kaggle/modelscope 策略） | 变更目标为 `sched.kaggle` / `sched.modelscope`，不写 `sched.colab` |
| 7 | `bridge executor check`（默认部署，无 kaggle/ms 策略） | 无 drift；sched.json 不新增 kaggle/modelscope/floor 段（除非策略显式给出） |
| 8 | 通用临时运行时准入回归 | colab 拒绝文案逐字节与合并前一致（disabled/unknown/expired/degraded/draining/memory/load 7 条） |
| 9 | `floor.include_leased_pools` 缺省下的 serviceable 计数 | 只数 colab（构造 kaggle 活租约时计数不变） |
| 10 | relay 组 A 注册（colab） | 租约校验行为与合并前一致；错误优先级不变 |
| 11 | relay 组 B 注册（同时挂 kaggle+modelscope） | 两类租约各自文件均可通过；单类文件缺失不误拒另一类 |

## 复验结论

**PASS**

| 项 | 结论 | 关键证据 |
| --- | --- | --- |
| V1 范围与可合入性 | PASS | diff 22 文件 +1450/−254；merge-tree 退出 0 无冲突；与 main 13 文件交集为空；DEFERFRAME 零交集；LeaseFiles 叠加在基线已含的 f98aeb3 之上，单文件语义与错误优先级保留 |
| V2 测试复算 | PASS | 分支去噪声后 EXIT=0 / 47 ok；main 基线 EXIT=0 / 47 ok；合并树 EXIT=0 / 47 ok；12 新用例点名 12/12 PASS；首跑两次失败经单跑 3/6 次复现为假，且失败用例所在文件均未被本分支触及 |
| V3 等价性 | PASS | 7 条 colab 拒绝/准入文案 + 5 项阈值在 base 与分支逐字节/逐值相同；label=kind 机制保证编译期即原字面量 |
| V4 启用门 | PASS | IncludesLeasedPools 缺省/false 双路径返回 false；ServiceableCount 早退，关闭时零调用 kaggle/ms 计数；用例默认 1 / 开启 3；仓库内无消费调用点；sched 新增段在默认部署为空操作 |
| V5 合并任务书 | PASS | 直接 merge、等 S5 统一车、GHCR 拉镜像、11 项探针已列 |

### 非阻断观察（不构成 FAIL，供后续 lane 记录）

1. `internal/server TestLifecycleObservableEndToEnd` 与 `internal/relay TestReplacedTunnelDoesNotMarkDead` 为宿主 flaky（时序/TempDir 清理竞态），建议后续单独 lane 加 `t.Cleanup` 重试或放宽超时；与本分支无关。
2. `ServiceableCount` 目前无生产调用点（S5 门未接线），V4 的"开关关闭时不计数"当前靠早退保证；S5 接线 lane 必须复验调用点传参。
3. 组 B 的多租约校验依赖组内策略 `lease_file` 去重集合；若未来组内含非 leased-runtime 策略混合，LeaseFiles 会带入其空 lease_file（已被 `p.LeaseFile == ""` 过滤），当前无该形态。
4. `GroupKind` 取值域从 {colab, agent} 扩为 {colab,kaggle,modelscope,agent}，若有外部日志告警规则精确匹配 "colab" 需一并复核（仓库内仅 `== "agent"` 一处消费）。

### 复验环境与合规声明

- 复验树：`/tmp/bridge-clone`（报告分支）、`/tmp/bridge-test-branch`（ef691d6）、`/tmp/wt-main`（f03989c）、`/tmp/wt-base`（931e7c6）、`/tmp/wt-merge`（合并树）；均未修改被测代码。
- 探针测试仅存在于 /tmp 工作树并已删除，未提交、未推入任何远端分支。
- 工具链：go1.27.4 官方 tarball 解包至 /tmp/go（未改镜像）。
- 合规：全程只推 `leased-runtime-verify-20261203`；未推 main；未部署；未打印任何凭据/token；复查结束时无遗留后台进程。
