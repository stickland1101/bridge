# HIB-SUSPEND-TTL — 执行端 SuspendTTL 提升 + 冻结会话内存记账核实

任务：hibernate-wake 调度 Phase 2 的执行端部分（对应看板 id 2023）。
分支：`feat/hibernate-suspend-ttl-20261202`（仅分支，未合入 main）。

## 0. 结论摘要

1. **SuspendTTL 默认 1800s(30m) → 7200s(2h)**。真正落默认值的地点是
   `bridge` 仓库 `cmd/bridge/serve.go`；已同时改 deploy 默认值与 colab-lab
   的执行端 bootstrap 注入，env 覆盖链保持可用。
2. **冻结会话内存记账核实结论：已经全额计入，不存在“冻结折扣”。**
   SIGSTOP 只停 CPU，会话进程组与 RSS 都保留；容量采样 `sessionGroupsMB()`
   仍把它算进实测总量和会话数，预算又直接取 `MemAvailable`（已扣掉这部分
   常驻内存）。因此无需改限额公式。新增回归测试锁死这一行为。
3. **可观测性**：`/v1/health` 新增 `suspended_mem_mb`（冻结会话 RSS 合计，
   含子孙进程；`-1`=测不到，`0`=无冻结），原有 `suspended` 计数保留。
4. 全量测试：bridge `go test ./...` 全绿；colab-lab 与 main 基线逐项一致
   （同 4 failures + 21 errors，均为环境依赖，零新增失败）。

## 1. 仓库映射（重要，先看这里）

任务给出的基线 `46c29de` 是 **`stickland1101/colab-lab`** 的 main（Python：
harness/docs/tests/notebooks，仓库内 0 个 `.go` 文件）。但任务点名的
`internal/server/session.go`、`capacity.go`、`effectiveMaxSessions` 全部在
**`stickland1101/bridge`**（main `34fec3e`）。两边是一次跨仓库改动，故两个
仓库使用**同名分支**分别提交，并各自放一份本报告：

| 仓库 | main 基线 | 工作分支 head（推送后 ls-remote 校验） | 内容 |
|---|---|---|---|
| `stickland1101/bridge` | `34fec3e368e...` | `e90d09d01a761593519fd0a2ce149d75ceffaf86` | TTL 默认值、容量记账测试、health 字段、deploy 默认值 |
| `stickland1101/colab-lab` | `46c29de1501a...` | `ccd90ade3aff7152b7d1b0c16d4326bab848ecc8` | Colab bootstrap 注入 TTL、env/CLI 配置、文档 |

## 2. TTL 注入点与改动

### 2.1 bridge：默认值（最小改动面）

- `cmd/bridge/serve.go:44`：旗标帮助文本 30m → 2h。
- `cmd/bridge/serve.go:87-88`：**默认值唯一落点**：
  `if !flagWasSet("session-suspend-ttl") && *sessionSuspendTTL == 0 { = 2h }`。
- 覆盖优先级保持不变：显式旗标 > `BRIDGE_SESSION_SUSPEND_TTL` >
  内置默认（`serve.go:78-82` 只在旗标未设置时读 env）。因此 env 仍可覆盖。
- `cmd/bridge/shim.go:1310` 注释同步为「90s + 2h」；
  `cmd/bridge/shim_resume_test.go` 的 1800/1890 断言更新为 7200/7290。

### 2.2 deploy 默认值

- `deploy/install-binary.sh:86`：`BRIDGE_SESSION_SUSPEND_TTL=2h`
- `deploy/apply-runner.sh:70`：`ensure_env BRIDGE_SESSION_SUSPEND_TTL 2h`
- `deploy/docker/executor.env.example:31`：`BRIDGE_SESSION_SUSPEND_TTL=2h`
- docker entrypoint 本来就把 env 透传成 `-session-suspend-ttl`，无需改。

### 2.3 colab-lab：Colab 执行端注入

bootstrap 以前完全不传该旗标，只能吃 bridge 内置默认。现在显式下发：

- `harness/executor_lease.py:230`：`LeaseConfig.suspend_ttl = "2h"`；
  `:574` 渲染到模板占位符。
- `harness/colab_templates.py:29`：`SUSPEND_TTL = @@SUSPEND_TTL@@`；
  `:572` 先取远端 env `BRIDGE_SESSION_SUSPEND_TTL`，否则用渲染值；
  `:580` 作为 `-session-suspend-ttl` 传给 `bridge serve`。
  → 即使控制面显式传旗标，运维仍可用远端 env 覆盖，不会被写死。
- `harness/config.py:71,233-235`：`COLAB_LEASE_SUSPEND_TTL`，默认 `2h`。
- `harness/admin_app.py:232,343,4502-4505,4759`：`--lease-suspend-ttl`，
  默认取 env，注入 `LeaseConfig`。
- 文档：`docs/CONFIG.md`、`docs/EXECUTOR.md` 增加 2h 默认值与生效方式。

**有效优先级（Colab）**：远端 `BRIDGE_SESSION_SUSPEND_TTL` >
`COLAB_LEASE_SUSPEND_TTL` / `--lease-suspend-ttl` 渲染值 > bridge 内置 2h。
参数在**租约重建/bootstrap 重新执行**时生效。

## 3. 冻结会话内存记账核实

### 3.1 结论

**已经计入，且是全额 RSS，无折扣。** 证据（bridge，本次分支行号）：

- `internal/server/session.go:585-605`（`freeze`）：只做
  `syscall.Kill(-s.p.pid, SIGSTOP)`、置 `frozen=true`、`releaseSlot()`
  归还**槽位**；`s.p`（进程组）和会话对象仍保留，不销毁。
- `internal/server/capacity.go:75-120`（`sessionGroupsMB` /
  `sessionGroupsSplitMB`）：遍历 `s.smgr.all()`，只跳过 `p == nil`、`exited`
  和未过 warmup 的会话；**没有跳过 `frozen`**，冻结会话的 pgid 照常进入
  `GroupRSSMB` 样本，所以分子（总 RSS）和分母（会话数）都含冻结会话。
- `internal/server/capacity.go:224-233`：预算取 `MemAvailable - reserve`
  与 cgroup headroom 的较小值。冻结进程 RSS 常驻，`MemAvailable` 已经
  扣掉这部分；没有“冻结后打折/返还内存”的代码路径。
- `internal/server/capacity.go:249-256`：`extra = budget / perSessionMB`，
  `limit = sampled + extra - 1`；`sampled` 是占槽数（冻结已归还槽位），
  但每个新会话仍按包含冻结样本的实测均值付费，不会因冻结而低估成本。

因此不需要修改限额公式。唯一新增的是**拆分观测字段**，不参与扣减，避免
把冻结内存从预算里减第二次。

### 3.2 回归测试（锁死行为）

`internal/server/capacity_test.go`
`TestFrozenSessionsCountTowardCapacityBudget`：
注入 active=300MB、frozen=300MB，且冻结后 HostAvail 下降 300MB；
断言冻结会话进入 `MeasuredCount=2`、`MeasuredMB` 不被稀释、
`SuspendedMB=300`，且有效上限从 4 降到 3。
测试用 `Server.capGroupRSS`（仅测试钩子，nil 时走真实
`sysprobe.GroupRSSMB`）保证确定性。

## 4. 可观测性

`internal/server/server.go:396-399`：`/v1/health` 新增

```
"suspended_mem_mb": sc.SuspendedMB
```

语义：所有已冻结、未退出会话的进程组 RSS 合计（MiB，含子孙进程）；
`-1` 表示测不到，`0` 表示当前没有冻结会话。原有 `suspended`（数量）不变。
`internal/client/client.go:237` 增加对应 `Health.SuspendedMemMB` 字段。
实现复用 `sysprobe.GroupRSSMB`，与容量采样同源；仅随容量采样 TTL（默认
5s）多扫一次 `/proc`，不进入每次请求的热路径。动态容量关闭（`session-mem-mb=0`）
时也会采样，固定上限不变，`TestHealthReportsSuspendedMemoryWhenDynamicDisabled`
锁定这一行为。

## 5. 测试结果

### bridge（`go test ./... -count=1`，Go 1.27.4）

- 结果：**全绿，RC=0**；47 个包 `ok`，4 个无测试文件。
- 定向：`internal/server` 的 Capacity/Health/Frozen 用例、`cmd/bridge`
  的 Resume 用例均通过。

### colab-lab（`python3 -m unittest discover -s tests`）

| 运行 | 用例数 | failures | errors |
|---|---|---|---|
| main 基线（46c29de） | 876 | 4 | 21 |
| 本分支 | 877 | 4 | 21 |

失败/错误集合逐项相同（环境依赖，非本次改动）：`test_colab_auth`(7E)、
`test_login_finish`(3E)、`test_login_start`(4E)、`test_remote_runner`(2E)、
`test_run_remote`(5E)、`test_admin_app`(1F)、`test_config`(1F，HOME 与
`Path.home()` 不一致)、`test_env_report`(2F)。**零新增失败**；新增 1 个
bootstrap suspend-TTL 用例。

## 6. 部署生效与回滚

### 生效

- **Colab 执行端**：重新渲染/重建租约（`--ensure-lease` 或下一次 bootstrap），
  或重启远端 `bridge serve`。验证 `/v1/health`：
  `session_suspend_ttl_s == 7200`；有冻结会话时 `suspended_mem_mb > 0`。
- **常驻执行端（systemd/docker）**：更新 env 后重启 `bridge serve`。
  `deploy/install-binary.sh` / `apply-runner.sh` 已把默认写成 2h；已有安装
  若 env 文件里仍是 30m，需要显式改成 2h（env 优先于新默认值）。
- 只想临时调整：`COLAB_LEASE_SUSPEND_TTL=7200s`（控制面）或远端
  `BRIDGE_SESSION_SUSPEND_TTL=2h`（bootstrap 时读取）。

### 回滚

- 行为回滚：把上述 env/旗标设为 `30m`（恢复旧窗口）或 `0`（关闭冻结，
  宽限期到即销毁），重启/重建租约即可；无数据迁移。
- 代码回滚：两个仓库分别 revert 本分支提交即可；不影响 `data/**`。

## 7. 边界与纪律

- 未触碰 rotation/fill（L2FIX3/L2FIX4 面）与 starts 预算推导；改动仅限
  上述 TTL 注入、容量观测/测试、docs/deploy 默认值。
- 两个仓库独立 sparse 克隆，未列 `data/**`，所有 git 子命令均有超时。

## 8. 分支 head 自校验（推送后 `git ls-remote`）

- bridge `feat/hibernate-suspend-ttl-20261202` =
  `e90d09d01a761593519fd0a2ce149d75ceffaf86`
- colab-lab `feat/hibernate-suspend-ttl-20261202` =
  `ccd90ade3aff7152b7d1b0c16d4326bab848ecc8`

（本报告随后以单独提交落到同名分支；上面的 sha 是包含全部代码改动、
并经 ls-remote 校验的 head。）

HIB-SUSPEND-TTL-DONE
