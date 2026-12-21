# dash 三池页面（colab / kaggle / modelscope）：S6 预备刀

日期：2026-12-03
分支：`feat/dash-three-pool-20261203`（基于 `main` @ `74fbe58`，只推分支，不合 main、不部署、不本地打包）
基线：`origin/main` @ `74fbe58`（本刀不改变基线）
接续：conv2725 的三池设计结论（本刀直接采用，不再复议）

## 0. 目标

把「三池服务容量」从 sched/leased-runtime 的内部口径，变成一个**看得见**的
dash 页面：

- 用同一份快照同时给出 **colab-only** 与 **跨池** 两个 serviceable 计数，避免
  运维在「floor 到底数了谁」上靠猜；
- 明确标注 floor 的**储备口径**（kaggle/魔搭是否计入）；
- 给出 S3（真实租约观测）与 S5（启用门翻牌状态）各**一句话**人话状态，
  读不到就写「未知」，不猜测；
- 展示 Colab 账号分档分布（来自 `lease-params.json` 的 `params.accounts.colab`）。

本刀是 **S6 的预备**：页面只读、不改冻结的 gate 路径；S6 正式完成仍等
**S5 PASS + 启用门翻牌**。

## 1. 设计结论（conv2725，直接采用）

### 1.1 三池计数

| 字段 | 含义 |
| --- | --- |
| `colabOnlyServiceable` | Colab 活租约数（沿用既有 floor 口径） |
| `allPoolsServiceable` | Colab + Kaggle + ModelScope 活租约数（跨池口径） |
| `currentFloorCount` | `floor.include_leased_pools=false` 时取 `colabOnly`；`true` 时取 `allPools` |

「活租约」定义沿用 `sched.LiveLeasesForPoolKind`：状态 `active/starting`、
未过期、未 degraded、未 draining；role 不限。

### 1.2 储备口径标注

- `include_leased_pools=false`：「储备（Kaggle/魔搭）不计入 floor（当前口径：仅 Colab）」
- `include_leased_pools=true`：「储备已计入 floor（跨池口径）」

### 1.3 S5 一句话

读 sched 策略 `floor.include_leased_pools`：

- `false` →「启用门未翻牌（include_leased_pools=false，仅 Colab 计入 floor）」
- `true` →「已翻牌（跨池计入）」
- 策略文件读不到 →「未知（未读到策略文件）」，不猜测

### 1.4 S3 一句话

由真实租约数据存在性派生：

- 有 →「已有真实租约观测（N 条租约 / M 个来源有数据）」
- 无租约状态文件 →「未知（无租约状态文件）」

### 1.5 数据面

`lease-params.json`：

```json
{
  "generated_at": 0,
  "now": 0,
  "params": {
    "accounts": {
      "colab": {
        "<slug>": {"median_min": 0, "frailty": 0, "measured": true}
      }
    }
  },
  "leases": [
    {"provider": "", "account": "", "backend": "", "id": "", "status": "",
     "age_s": 0, "busy": false, "S_30m": 0, "S_2h": 0, "rul_median_s": 0}
  ]
}
```

Colab 账号分档分布读 `params.accounts.colab`。

### 1.6 接线计划

- `Snapshot` 增 `ThreePool *ThreePoolState`；
- `Refresh` 中 `out.Sched` 之后：`out.ThreePool = c.collectThreePool(...)`；
- `Snapshot()` 深拷贝；
- `api.go` 增 `/api/three-pool` 端点；
- `page.go` 渲染三池页（真实功能排版、移动优先、人话状态，无装饰填充）。

## 2. 段计划

| 段 | 内容 | 完成判据 |
| --- | --- | --- |
| 0 | Gate0 + 独占克隆 + 残留回收 + 报告骨架 | Gate0 自证 rc=0；骨架已推 |
| 1 | 后端数据组装最小闭环（结构/采集/端点/单测） | `go build` + 定向测试绿 |
| 2 | `page.go` 三池页渲染 + 冒烟证据 + 全量测试 | 全量失败集与基线一致（47 ok / 0 FAIL） |
| 3 | 报告收尾（设计/数据面/测试数字/冒烟/与 S6 关系） | 报告齐、分支已推 |

## 3. Gate0 自证（段0）

- 环境：执行端 `/work/bridge`，独立克隆 `/work/bridge/lane-dash3pool-r2`
  （`--filter=blob:none --no-checkout` + cone sparse：`cmd internal reports deploy docs`）。
- 凭据：`git config --get credential.helper` =
  `store --file=/work/credstage/.git-credentials`（**只以路径形式自证**，未读取/未打印任何凭据内容；文件权限 600）。
- 连通性：`timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD`
  → `74fbe586a7b964d489d3338ae7b4703e22d78dce`，`rc=0`。
- 分支：远端已存在 `refs/heads/feat/dash-three-pool-20261203` @ `e7bdbfd`
  （「Gate0 worktree ready」检查点，内容与 `main` @ `74fbe58` 等价，无代码改动）；
  本刀在该分支上续写。
- 工具链：执行端镜像未预装 Go；为跑 `go build`/`go test` 在
  `/work/toolchains/go1.27.4` 安装官方 Go 1.27.4（与 `go.mod` 的 `go 1.27` 对齐）。
  该目录不进仓库、不进产物，仅作本地验证工具链；**未做任何本地打包**。

## 4. 2725 残留回收

- `/work/dash3pool`：**不存在**。
- `/work/bridge/lane-dash3pool-2725`：**不存在**。
- `/work/bridge`（同步工作区）非 git 工作树，`grep -rn "ThreePool\|three-pool"`
  无命中，说明没有未推的三池代码残留。
- 结论：**无残留可回收**（未做 cherry-pick/复制）。

段1 起的设计与实现均在本分支新写。

## 5. 段A缓存与降级证据

- 实现：`internal/dash/three_pool.go` 增加三池数据层 60 秒 TTL 缓存；缓存由互斥锁保护，每次返回都做完整深拷贝，包含切片和指针字段。
- 降级：刷新采集返回错误或 panic 时回退最近一次成功快照，并设置 `stale=true` 与人话错误；没有旧快照时返回可解析的空结构并标记 stale。
- 测试：`internal/dash/three_pool_test.go` 覆盖深拷贝隔离、TTL 到期刷新、采集失败/ panic 回退 stale、并发读；`go test -race ./internal/dash/...` 返回 0。
- 全量：`go test ./...` 返回 0，47 个包 `ok`、4 个包无测试文件、0 个失败包；`go vet ./...` 返回 0。
- 段A检查点：`161aef988a8c7a74ab6cf00a8bbd009c7dcb5f76`（远端 `feat/dash-three-pool-20261203` 已自证）。
