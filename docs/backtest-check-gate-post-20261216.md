# 回测 check / gate / post 三型与候选树（一期骨架，2026-12-16）

状态：一期骨架，实现于 `internal/backtest`、`internal/lanequeue`（元数据字段）与
`bridge backtest`。本 lane 只定义**三型语义**与**候选树构建/digest**，并把结果接到
lane 队列的 `task_class` / `depends_on` 透传接口；租约、所有权、依赖就绪与失败传播等
关系模型由在飞 lane 5475（`lane-backtest-lease-model`）定调，本 lane 不重复实现。

## 三型语义

`internal/backtest/types.go` 定义 `check` / `gate` / `post` 三型、阶段顺序与工作流契约：

| 类型 | Stage | Phase | `task_class` | 阻塞合入 `blocks_merge` | 需已合入树 `requires_merged_tree` | 咨询性 `advisory` | 喂给 gate `feeds_gate` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `check` | 1 | `pre-merge` | `backtest.check` | 否 | 否 | 是 | 是 |
| `gate` | 2 | `merge-gate` | `backtest.gate` | 是 | 否 | 否 | 否 |
| `post` | 3 | `post-merge` | `backtest.post` | 否 | 是 | 否 | 否 |

语义边界：

- **check（合入前）**：针对变更/候选树做的快速校验，结果可 advisory 并作为 gate 的
  输入；它本身不阻塞合入。
- **gate（门禁）**：合入门槛，运行在候选树上，是唯一 `blocks_merge=true` 的类型；
  具体“谁有权授权合入、租约与门禁结果如何绑定”属于 5475 关系模型，本处只给字段与
  契约。
- **post（合入后）**：合入后的验证任务，要求已合入树（`requires_merged_tree=true`）；
  不反悔阻塞已经发生的合入，失败后的回滚/重跑策略留给 5475 关系模型。

类型解析：`ParseType` 对输入做 trim + 小写归一；`Type.Valid()` 只接受规范小写值
`check` / `gate` / `post`；`Type.TaskClass()` 与 `TaskClassType()` 提供与 lane 队列
元数据的双向映射。

## 候选树构建与 digest

入口：`backtest.BuildTree(backtest.PlanInput) (*backtest.Tree, error)`。

输入 JSON（`bridge backtest plan -config FILE`）：

```json
{
  "changed_paths": ["internal/api/handler.go"],
  "candidates": [
    {
      "id": "check:go",
      "type": "check",
      "selectors": ["**/*.go"],
      "priority": 10,
      "est_mb": 256,
      "agent_type": "pi",
      "prompt_ref": "taskbooks/check-go.md",
      "model": "check-model"
    },
    {
      "id": "gate:api",
      "type": "gate",
      "selectors": ["internal/api/**"],
      "depends_on": ["check:go"],
      "priority": 50
    }
  ]
}
```

构建规则：

1. **路径规范化**：`changed_paths` 必须是仓库相对路径，使用 `/`，拒绝绝对路径、
   `..`、空段与反斜杠；重复变更路径去重。
2. **选择器**：同一段内使用 `path.Match`；整段 `**` 匹配零个或多个路径段。
   `selectors` 为空表示该候选总是被选中；选择器按字典序排序并去重。
3. **依赖闭包**：候选因变更路径被直接选中后，递归补齐其 `depends_on`，即使依赖自身
   的 selector 不匹配；未选中的候选不进入树。
4. **依赖约束**：依赖必须指向已存在的候选、不能自依赖/重复、不得跨到更晚阶段
   （`check < gate < post`），且整张候选图必须无环。注意：这里只校验候选目录的静态
   合法性，不等于队列运行时就绪模型。
5. **规范结构与顺序**：
   - 根节点 `$root`（kind=`root`）；
   - 阶段节点 `$stage:check` / `$stage:gate` / `$stage:post`（kind=`stage`，仅包含
     有选中候选中该阶段的节点）；
   - 候选节点（kind=`candidate`，`parent` 指向阶段节点，携带 `task_class`、
     selectors、depends_on、priority、est_mb、agent_type、prompt_ref、model）。
   - 阶段按 check → gate → post，阶段内候选按 ID 字典序排列；输入顺序不影响结果。
6. **digest**：对规范 JSON
   `{"version":"backtest/candidate-tree/v1","root_id":"$root","nodes":[...]}` 做
   SHA-256 hex。digest 只覆盖**选中的任务树**及其语义字段，不包含 `changed_paths`
   或未选中的候选；因此相同选中任务树即使由不同变更路径触发也得到同一 digest。
   `Tree.VerifyDigest()` 重新计算并校验版本/根节点头；篡改节点或 digest 的树会被
   `EnqueueRequests` 拒绝（fail-closed）。

## 与 lane 队列的衔接（一期透传）

一期只把三型与候选树映射到 lane 队列的**元数据**接口，不改变队列调度状态机。

### 存储与派发字段

- `lanequeue.Ticket` / `EnqueueRequest` 新增 `TaskClass`（`task_class`）和
  `DependsOn`（`depends_on`, JSON 字符串数组）。
- SQLite schema 从 v1 增量迁移到 v2：`tickets` 增加
  `task_class TEXT NOT NULL DEFAULT ''` 与 `depends_on TEXT NOT NULL DEFAULT '[]'`；
  旧库通过 `ALTER TABLE ADD COLUMN` 原位升级，不丢票据。只读 `ReadView` 对未迁移
  v1 库使用兼容列投影，不写库。
- 校验（fail-closed）：`task_class` 可留空；非空时需匹配
  `^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`（≤128 字节）。`depends_on` 最多 128 项，
  每项为非空、无空白的 dispatch_id（≤128 字节），不能等于自身、不能重复。
- `Dispatcher`/`HTTPDispatcher` 的 request 与 HTTP JSON payload 透传
  `task_class`、`depends_on`；`bridge laneq enqueue` 支持 `-task-class` 与
  `-depends-on ID1,ID2`，`bridge laneq list` 增加 `CLASS` 列。

### 候选树到入队请求

`(*backtest.Tree).EnqueueRequests(backtest.EnqueueOptions)` 是**只读规划适配器**，
返回 `[]lanequeue.EnqueueRequest`，不写队列：

- 校验树 digest 与每个候选的 `task_class == type`；
- 按依赖拓扑排序（同层按 Stage、再按 ID 字典序），确保依赖请求先于依赖方出现；
- `dispatch_id` 默认为 `bt-<digest 前 12 位>-<candidate_id>`，可用
  `DispatchPrefix` 覆盖；同一候选树重复规划得到相同 ID，便于幂等；
- 显式 `depends_on` 映射为该前缀下的 dispatch_id 列表；候选自带的
  `agent_type` / `prompt_ref` / `model` / `priority` / `est_mb` 透传，缺省
  `agent_type` 用 `EnqueueOptions.AgentType`，`prompt_ref` 可用
  `PromptRefPrefix + candidate_id` 补齐。

## 与 5475 `lane-backtest-lease-model` 的对齐点

本 lane **不**定义以下内容，接口处明确留给 5475：

| 关注点 | 本 lane 一期 | 5475 关系模型对齐点 |
| --- | --- | --- |
| 租约/所有权 | 不涉及，仅产出入队请求 | 领取、租约续期、过期回收、执行端归属 |
| 依赖就绪 | 仅静态校验候选图无环与阶段方向；队列只存 `depends_on` | 运行时根据 `depends_on` 判定可领取；隐式阶段屏障、超时/跳过策略 |
| 失败传播 | 不定义 | 依赖失败时下游 gate/post 的阻塞、重试、取消与降级 |
| 门禁结果绑定 | `Semantics.BlocksMerge` 仅描述语义 | gate 结果与合入授权、check 汇总输入、post 回滚/告警的关系 |
| 字段所有权 | `task_class`/`depends_on` 作为不透明元数据持久化与透传 | 若关系模型需要扩展字段/索引/状态迁移，在队列 schema 下一版本统一设计 |

对接边界即上述结构体字段与 `Tree.EnqueueRequests` 的返回类型；5475 落地关系模型时
应保持一期字段兼容（可增量加字段，不改变 `check/gate/post` 的 `task_class` 命名与
三型语义）。

## 可运行骨架与用法

```sh
# 只读规划：输出规范树 + digest
bridge backtest plan -config plan.json

# 追加变更路径，并渲染对应的 lanequeue enqueue 请求（不真正入队）
bridge backtest plan -config plan.json -changed internal/api/x.go \
  -requests -dir /work/repo -agent pi

# 也可用 laneq CLI 直接透传元数据
bridge laneq enqueue -dispatch-id bt-check-1 -agent pi -dir /work/repo \
  -prompt-ref taskbooks/check-go.md -task-class backtest.check
bridge laneq enqueue -dispatch-id bt-gate-1 -agent pi -dir /work/repo \
  -prompt-ref taskbooks/gate-api.md -task-class backtest.gate \
  -depends-on bt-check-1
```

主要代码位置：

- `internal/backtest/types.go`：三型语义、task_class 映射；
- `internal/backtest/candidate.go`：候选校验、选择、依赖闭包、规范树与 digest；
- `internal/backtest/lanequeue_adapter.go`：候选树 → `lanequeue.EnqueueRequest`；
- `internal/lanequeue/store.go`、`dispatcher.go`：元数据列/迁移/校验/透传；
- `cmd/bridge/backtest.go`、`cmd/bridge/laneq.go`、`cmd/bridge/main.go`：CLI 接线；
- 测试：`internal/backtest/*_test.go`、`internal/lanequeue/taskclass_test.go`。

## 一期范围与后续

一期已完成：三型语义与校验、候选树确定性构建与 digest、与 lane 队列
`task_class`/`depends_on` 的存储/派发透传、只读 CLI 规划与单元测试。

明确不在本期：真实回测执行器、测试用例/环境镜像管理、租约与依赖就绪调度、门禁
结果自动合入/阻止、post 失败自动回滚，以及任何控制面部署或重启变更。这些由后续
lane（尤其 5475 关系模型与执行端接线）承接。
