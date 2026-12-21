# bridge leased-runtime 泛化合并报告（P1-S4C-MERGE）

- 合入对象：`leased-runtime-20261203` @ `ef691d6`（`feat(sched): leased-runtime 泛化 colab/kaggle/modelscope（P1-S4c）`）
- 前置：独立复验 conv2358 **PASS**，报告 `reports/leased-runtime-verify-20261203.md`（来源分支 `leased-runtime-verify-20261203` @ `e6c648b`）
- 合并时点 `origin/main`：`037ce6e`（提交时 main 已由任务书预期的 `f03989c` 前进一格）
- 合并分支：`leased-runtime-merge-20261203`
- 结论：**合并完成、测试全绿、已推 main**；**未部署**

## 1. 提交谱系（本次落 main 的三个提交）

```
15a1d42  docs(reports): 带入 leased-runtime 泛化独立复验报告（conv2358 PASS）
9b2b3ee  merge: leased-runtime 泛化（S4c）合入 main（leased-runtime-20261203 @ef691d6，独立复验 PASS）
037ce6e  docs(reports): HIB-WAKE-MERGE 合并报告   ← 原 origin/main
```

### 1.1 合并提交（merge commit）

| 项 | 值 |
| --- | --- |
| merge commit | `9b2b3ee39fcccad46e7b93d8569419a7e127d34c` |
| 第一双亲（main 侧） | `037ce6e`  HIB-WAKE 合并报告（原 origin/main） |
| 第二双亲（分支侧） | `ef691d67232fde089bec94114d54f98860e208bb`  `feat(sched): leased-runtime 泛化（P1-S4c）` |
| 合并方式 | `git merge --no-ff`（保留分支单提交与合并记录） |
| 冲突 | 无 |

### 1.2 复验报告带入提交

| 项 | 值 |
| --- | --- |
| 提交 | `15a1d42` |
| 来源 | `git checkout leased-runtime-verify-20261203 -- reports/leased-runtime-verify-20261203.md` |
| 校验 | `git diff leased-runtime-verify-20261203 -- <报告>` 为空（逐字节一致，未做任何改写） |

### 1.3 main 推进与重做说明

- 首次合并按任务书在 `f03989c` 上完成（merge commit `876a2c9`），合并树测试 EXIT=0 / 47 ok / 0 FAIL。
- 推送前 `git ls-remote` 复核发现 `origin/main` 已前进到 `037ce6e`（HIB-WAKE-FIX 合并 + 报告），故按「main 已前进先复核再继续」的口径**丢弃本地旧合并、基于新 main 重做**：
  - `git merge-tree --write-tree origin/main ef691d6` → 退出码 0，无冲突（树 `cbe4e70`）。
  - 真实改动面交集（`931e7c6..ef691d6` 的 22 路径 × `f03989c..037ce6e` 的 16 路径）→ **空集**，无重叠文件，故无需冲突手工解。
  - 重做后的合并提交即上表 `9b2b3ee`，其合并树测试结果见第 2 节。
  - `876a2c9` 为本地被丢弃提交，从未推送，不在任何远端引用上。

## 2. 测试结果（合并树，go1.27.4）

工具链：官方 tarball 解包至 `/tmp/go`，`GOROOT=/tmp/go GOPATH=/tmp/gopath`（未改镜像）。

| 步 | 命令 | 结果 |
| --- | --- | --- |
| 编译 | `go build ./...` | EXIT=0 |
| 全量 | `go test ./... -count=1` | **EXIT=0**，**47 包 ok**，**0 FAIL**，4 包 no test files |

- 数字与基线一致（基线全绿 47 ok），失败集为空，**与基线一致**。
- **flaky 记录：无。** 本次合并树全量首跑即全绿，未出现 `internal/server` 或 `internal/relay` 单点失败，故未触发单包 3 次重跑判定流程。
  （复验 lane 曾各遇一次的两例 flake 本次未复现。）

### 2.1 定向探针（复验报告 5.3 清单节选，合并树）

| # | 探针 | 期望 | 实测 |
| --- | --- | --- | --- |
| 1 | `go test ./... -count=1` | EXIT=0 / 47 ok | ✅ EXIT=0 / 47 ok / 0 FAIL |
| 2 | `go test ./internal/sched -run 'Leased\|Floor\|Sections' -count=1 -v` | 6 例全 PASS | ✅ 6/6 PASS（LeasedPoolAdmissionPickAndReject、LeasedPoolTieBreak、SchedSectionsGatePerKind、ServiceableCountFloorSwitch、ReapPolicyDefaultsAndFloor、ZombieMinAgeFloor） |
| 3 | `go test ./internal/executor ./internal/preflight ./internal/relay -run 'Lease' -count=1 -v` | 全 PASS | ✅ executor 3/3、preflight 5/5、relay 7/7 PASS |
| 9 | `floor.include_leased_pools` 缺省下的 serviceable 计数 | 只数 colab | ✅ `IncludesLeasedPools()` 缺省返回 false（nil→false），`TestServiceableCountFloorSwitch` PASS |

注：探针 4-8、10-11 属 `bridge` 二进制运行态（`sched why` / `executor apply --dry-run` / 组 A、B 注册），涉及运行环境，**按硬约束不在本 lane 执行**（不部署、不重启、不改线上配置），留待 S5 启用车前统一验证。

## 3. 推送与远端核实

| 步 | 命令 | 结果 |
| --- | --- | --- |
| 检查点分支 | `git push origin leased-runtime-merge-20261203` | ✅ `15a1d42` 已上远端 |
| main | `git push origin HEAD:refs/heads/main` | ✅ 快进推送成功（推送前复核 origin/main 仍为 `037ce6e`） |
| ls-remote | `git ls-remote origin refs/heads/main` | ✅ `15a1d4279377260af4e51450be8f139b613cd6d5` |
| 祖先核实 | `git merge-base --is-ancestor ef691d6 origin/main` | ✅ **退出码 0**（ef691d6 是 origin/main 的祖先） |
| 补充 | `git branch -r --contains ef691d6` | ✅ 含 `origin/main`、`origin/leased-runtime-merge-20261203`、`origin/leased-runtime-20261203` |

## 4. 合规声明

- **未部署（等 S5 统一车）**：本节即明确声明，本次合并只动仓库代码与报告。
- **未改 sched.json**：合并 diff（`037ce6e..9b2b3ee`）不含任何 `sched.json`，亦不含 `deploy/` 或任何 `*.json` 配置改动（`git diff --name-only` 过滤为空）。
- **`floor.include_leased_pools` 保持缺省/false**：`internal/sched/policy.go` 中该字段为 `*bool`，`IncludesLeasedPools()` 仅在非 nil 且为 true 时返回 true；合并未引入任何默认开启逻辑，未写入任何配置样例值。合并 diff 中的配置面改动为零。
- 未重启任何容器/服务；未执行本地 `docker build`；未打印任何 token/密钥/nonce/凭据（git 凭据走 `/work/gitcred-stage` 的 credential helper，全程只做脱敏回显）。
- 只动 bridge 仓库；未推 main 之外的非预期引用（推送目标仅 `leased-runtime-merge-20261203` 与 `main`）。
- 失败集与基线一致：基线 47 ok 全绿，本次 47 ok / 0 FAIL。

## 5. 变更规模

`git diff --stat 037ce6e 9b2b3ee`：22 文件，+1450 / −254（含 `reports/leased-runtime-20261203.md` 实施报告；新增 `internal/sched/leased_runtime.go` 与 4 个 `*_test.go`）。

## 6. 后续（S5 启用车待办）

1. 部署前确认 `sched.json` 中 `floor.include_leased_pools` 仍缺省/false；S5 门接线 lane 必须复验 `ServiceableCount` 的调用点传参（当前无生产调用点）。
2. 组 B（`:18882`）仅在配置 kaggle/modelscope 执行端策略时才创建，且两类策略须共用同一 `token_file`（`checkPortConflicts` 会拒绝混用）。
3. 执行第 2.1 节余下运行态探针（4-8、10-11）。
4. 回滚路径：二进制回滚到合并前镜像即可；新增 sched 段与 `floor` 段对旧二进制为未知字段被忽略，无配置回滚负担。
5. 既存 flaky 建议单独 lane 处理：`internal/server TestLifecycleObservableEndToEnd`、`internal/relay TestReplacedTunnelDoesNotMarkDead`。

P1-S4C-MERGE-DONE