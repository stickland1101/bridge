# DASH-POOLS-EXT-DONE

状态：实现中。

## 链路记录

- 远端：`https://github.com/stickland1101/bridge.git`
- 工作分支：`feat/dash-pools-ext-20261204`
- 开工基线：`fix/dash-policy-known-20261204`，头 `c12ed32`（rebase 目标，含 a3eb7ed 与 0f93bc6）
- 三池父分支头：`feat/dash-three-pool-20261203`，头 `e0b1fd99289bde67c5d109f3a18f1d4a6f82b3db`
- Gate0：通过，`git ls-remote` rc=0。
- 骨架：已建立；恢复会话 checkpoint 已推送，实现分块进行中（resume2：工作树已对齐远端头 74036c6，基线 c12ed32 在祖先链）。

## 范围

本 lane 只扩展 `internal/dash/` 的只读三池展示，并维护本报告；不改 sched/floor/admission 逻辑，不合 main，不部署。

## 测试对账

待实现后填写。

## 部署后 agent-browser 复验清单

待实现后填写路径、元素和预期文案。
- resume1 续跑：已对齐远端头 9bdc4af，c12ed32 仍为祖先；推送链自证检查点。
- resume2 续跑（本回合）：Gate0 复验 rc=0；远端头 cfb17a8（基于 main 4da252d，merge-base --is-ancestor 4da252d 实测 YES，c12ed32 仍为祖先，无需 rebase）；工作树已 reset --hard 至 cfb17a8，基线 `go test ./internal/dash/` 实跑绿；sentinel.go 尚未落地，从第一块起分块写。

## 本回合实现（resume4，微步推送链 ff3ae89 → 825bf1b）

- `internal/dash/sentinel.go`（246 行，4 块提交）：哨兵标记双格式解析（SNT-3 `leases` 字典 + 旧 `{"lease_id":...}`），来源状态 missing/legacy/current/invalid，缺失/损坏静默降级不报错；路径 `~/.local/state/colab-lab/kaggle-sentinel.json`（env `COLAB_LAB_SENTINEL_STATE` 覆盖，与 colab-lab `harness/sentinel.py` 对齐）；Kaggle 预算加载（`kaggle-lease-budget.json`，env `BRIDGE_KAGGLE_BUDGET` 覆盖，cap 默认 10/天，出 used/cap/剩余）；`humanDuration` 人话时长（queue_latency 用）；REGISTER 三件套由租约文件字段推导。
- `internal/dash/three_pool.go`：ThreePoolState 增加 `sentinel`/`kaggle_budget`；LeaseDetail 增加哨兵徽标+模式、site、queue_latency 人话、register 三件套；FloorGate 增加 `configured`（键是否显式配置）与 `contribs`（各池 floor 贡献，哨兵明确排除、标注「哨兵不计」）；clone 同步深拷贝。
- `internal/dash/page.go`：租约表新增「哨兵」徽标列；新增 floor 段（开关状态：已配置开/关 或 未配置（默认关）、Colab floor 对照、跨池计数、各池贡献 chips、标记来源与 Kaggle 预算摘要）；移动优先沿用既有媒体查询。
- 只读口径：魔搭两站健康（19019/19020 预留口）与 Kaggle 健康（19018）均由租约文件字段推导（probe_failures/last_error/status/degraded），dash 不新增探测；报告据此注明口径。

## 数据来源清单

| 字段 | 文件/字段出处 |
|---|---|
| 哨兵标记 | `~/.local/state/colab-lab/kaggle-sentinel.json`（`leases` 字典 / 旧 `lease_id`），格式对齐 colab-lab 分支 `feat/snt3-sentinel-slots-20261204` `harness/sentinel.py` |
| Kaggle 预算 | `~/.local/state/colab-lab/kaggle-lease-budget.json` 的 `day`/`accounts{slug:used}`，cap=默认每日 10 次 |
| queue_latency | 租约发布文件 `kaggle-lease.json` 行的 `queue_latency_s` |
| REGISTER 三件套 | 租约行 `status`/`degraded`/`probe_failures`/`last_error` 推导（active=已进入 active；healthy=live 且无探活失败；claim 已消费=已过 REGISTER 进入 active） |
| 魔搭两站状态 | `modelscope-lease-*.json` 行的 `site`/`status`/`probe_failures`/`last_error`（19019/19020 为本地预留口，健康以租约文件字段推导，不新增探测） |
| floor 开关 | sched 策略文件 `floor.include_leased_pools`（实 grep 定位于 `internal/sched/policy.go`，键不存在 → 未配置（默认关）） |
| 各池 floor 贡献 | 各租约文件 live 计数减去哨兵租约（标记命中的 active/starting），哨兵不计 |

## 标记格式对齐结论

双格式解析与 colab-lab SNT-3 一致：`{"leases":{"<id>":{provider,slot,mode,since}}}` 为 current，`{"lease_id":...}` 为 legacy 单租约（mode 默认 busy，since 回退 started）；损坏 JSON → invalid 静默无徽标。魔搭/Colab 标记读不到时按同一双格式通用解析。

## 基线与测试对账（本回合实跑）

- Gate0：rc=0，凭据 397B/0600；远端 main 头 4da252d，`merge-base --is-ancestor 4da252d HEAD` = YES（分支头 825bf1b）。
- 基线 4da252d（独立 worktree 实跑）：`go test ./...` 46 个 ok 包、0 FAIL。
- 本分支 825bf1b 实跑：`go test ./...` 47 行 ok 输出、0 FAIL；ok 包集合与基线 diff rc=0（完全一致），失败集差异 = 无。
- 新增用例全部绿：标记双格式/损坏降级、floor 贡献排除哨兵、预算 used/cap/剩余、queue_latency 人话（3725s→1小时2分）、页面含「哨兵」「floor 段」「未配置（默认关）」「哨兵不计」。

## 检查点清单

ff3ae89(resume3) → 046e299(sentinel块1) → f792bb8(块2路径+人话时长） → c18ea0c(块3预算） → f99e2bf(块4查找+三件套） → 34b07a1(状态字段+clone) → cdb113e(采集接线） → c80608c(页面徽标+floor段） → 825bf1b(测试）。全部已推送并经 `git ls-remote` 回读自证。

## 部署后 agent-browser 复验清单（未部署，待后置）

- 路径 `/` 三池区：总览卡片 4 池 → 租约表（含「哨兵」徽标列）→ floor 段分区顺序。
- 元素 `#threePoolFloor`：预期文案「floor 段」、开关状态（未配置（默认关）或已配置）、Colab floor 数字、各池 chips 含「哨兵不计」。
- 租约行：标记命中行显示「哨兵」徽标+模式（busy 占用中/idle 空闲/record 仅记录）；标记缺失时整列为「—」。
- Kaggle 行：queue_latency 人话（如 1小时2分）；预算行 slug used/cap（剩余）；空状态「暂无租约观测」「暂无 floor 贡献数据」。

DASH-POOLS-EXT-DONE
