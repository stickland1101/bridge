# sched 通用 Colab 后端接棒修复（2026-12-11）

## 结论

P0 不是“执行端被调度器主动迁移失败”，而是**两层仍按旧名字 `colab` 判死/过滤，没有跟随已经接棒的具名租约 `colab-i`**：

1. `1623 (name=colab, role=active)` 停止时 relay 把 `colab` 记为异常死亡（`1006 abnormal closure` / `unexpected EOF`）。
2. colab-lab 的 `rotation.py` 把健康的 pool 成员 `e61986e5894a` 提升为 active，但**名字保持 `colab-i`**：backend name 是稳定标识（也是 notebook hash 与 relay `-backend` 名），并没有匿名改名为 `colab`。
3. `executor-dead.json` 里的旧名字 `colab` 只有同名 `REGISTER` 成功才会清除；`colab-i` 重新注册不会清掉它。旧租约已停止，不会再重连，所以这条标记会一直留着（sched 侧 30 分钟后只是“忽略”，不是清文件）。
4. 消费侧两处先按**通用行名**判死，还没走到能发现 `colab-i` 的池路径：
   - `internal/preflight/preflight.go::Choose` 在 leased-runtime 池准入之前 `ExecutorDead(b.Name)`；
   - `internal/sched/decide.go::candidateAdmission` / `fitForAffinity` 同样先查 `ExecutorDead(c.Name)`；
   - `internal/sched/colab.go::colabAdmissionMem` 同时查 `c.Name` 与实际租约 `lease.Backend`。
   结果：通用行 `colab` 被旧名字的死亡标记挡住，`admit=false / lease empty`，即使租约文件里已有健康的 active `colab-i`。
5. `sched why` 的 headline 又叠加一层 `routing.order=[colab]`：`rankCandidates` 把 `Order` 当候选全集，未列出的 `colab-i` 被过滤。通用行不健康、具名行被过滤，远端候选为空，于是按 `remote_first local fallback` 报 `local`，尽管 `colab-i` 自己 `admit=true`。

`19000` 的 `503` 与 `19002` 的 `503` 是这条链的表现，不是根因：`backends.json` 的通用 `colab` 行通常指向 `127.0.0.1:19000`（`ProxyPort`），真正上游由 `colab-proxy.json` 的 target 决定；`colab_proxy.py` 对 pin 失败/拨号失败直接关连接，不会自动换上游。旧目标 `colab` 死掉且没有新的 control target 时，`19000` 就会持续 503。`relay-status` 里 `colab-i` 健康、`19017/19018` 健康，与“具名槽位活着、通用入口没接上”一致。

## 代码证据

- `harness/rotation_controller.py` / `harness/rotation.py`：backend name 必须稳定；pool 成员提升为 active 是容量接管，不是改名；`no_account` / `min_serving_unmet` / `pool_replace_no_account` 都是没有可用账号或预算/冷却/占用导致的告警。
- `harness/executor_lease.py::_publish`：每条租约按自己的 `rec["name"]` 发布，warm/active/pool 是不同行；没有把具名租约改写回通用 `colab` 的逻辑。
- `internal/relay/death.go::markExecutorDead` / `relay.go::REGISTER`：异常断开按 backend 名标死，只有同名重新注册成功才 `clearExecutorDead`。
- `internal/sched/execdead.go`：`DeadMarkStaleAfter = 30m` 只让 sched 忽略过期标记，不清理 relay 状态文件。
- `internal/sched/policy.go`：`Routing.Order` 非空即候选全集；`internal/router/router.go::CandidatesFor` 同样按 `Order` 过滤。
- `internal/executor/policy.go` / `apply.go`：`proxy_port=19000` 时 `backends.json` 的通用行 URL 是 proxy，而不是某个 Colab 账号的 relay 端口。
- `harness/colab_proxy.py`：pin/拨号失败不会自动 reroute，必须由 control target 或新的注册/探活路径更新落点。

## 本次修复（小范围，已落分支）

分支：`fix/sched-colab-backend-rebind-20261211`（从 `103a2fb` 切出）。

1. 新增通用租约“接棒者”解析：`sched.IsGenericLeaseName` / `ColabRuntimeState.LiveRebindLease` / `Manager.LiveRebindLease`。只有 `colab/kaggle/modelscope` 这类通用类别行、且权威租约已是**另一个仍在服务的具名槽位**（非 warm）时才认定发生了 rebind；具名后端自己的死亡不被洗白。
2. 死亡判定跟随接棒者：
   - `preflight.Choose` 对通用行跳过旧名字的 `ExecutorDead`，直接进入 leased-runtime 池路径；池内仍逐台按真实名字判死。
   - `candidateAdmission` / `fitForAffinity` / `colabAdmissionMem` 在已 rebind 时按接棒者（如 `colab-i`）判死，旧名字 `colab` 的陈旧标记不再锁死整个类别。
3. `routing.order` 跟随接棒者：`rankCandidates` 的候选集与 tier 计算都认“Order 中的通用名 → 当前接棒的具名租约”。`routing.order=[colab]` 下，`colab-i` 能进入候选并被选中；其它具名槽位不因此混入。
4. 回归测试：
   - `internal/sched/colab_rebind_test.go`：旧名字判死时通用行 `admit=true` 且落到 `colab-i`；接棒者自己判死仍拒绝；`order=[colab]` 认接棒者、不认无关具名后端。
   - `internal/preflight/dead_dynamic_test.go`：通用行旧名字判死时，`Choose` 仍能从池里选中 `colab-i`。

验证：`go test ./internal/sched/... ./internal/preflight/... ./cmd/bridge/... -count=1` 全绿；`go test ./... -count=1` 全绿。

## 旋转与 relay 的剩余诊断（不在本次代码修复范围）

- `min_serving=2` 没有 warming 替换：`_capacity_actions` 要求 active 存在、没有正在进行的 active CREATE、且 `not bringup_blocked`；有任何 fresh `STARTING` 或并行额度用尽时不补。`pick_account` 又会排除被 active/warm/pool 占用、冷却、预算不足或近期失败的账号。事故窗口里同时出现 `failed`（bootstrap/staging 失败）、`no_account` / `min_serving_unmet`（没有可用账号或预算）是这套约束的正常结果，不是 `min_serving` 没生效。pool 成员被提升为 active 只补上了“服务数”，不等于 successor staging 成功，所以仍会看到 `successor_staging_failed`。
- relay `1006 EOF` 后能否自愈：异常断开会立刻写死亡标记并停止新绑定；只有同名 `REGISTER` 成功才清标记。sched 30 分钟忽略过期标记只是本地复核，不会替执行端重新注册，也不会修 proxy control target。因此“永久卡住”是可能的，恢复需要具名执行端重新注册并由 rotation/control 把 proxy target 指向健康租约（本次代码修复解决的是“旧名字不再注册时不要挡住接棒者”，不代替这两件运维动作）。

## 未做

未合并 main、未部署、未重启 relay/controller、未改控制面状态文件；分支只做了上述代码与测试改动并推送分支。
