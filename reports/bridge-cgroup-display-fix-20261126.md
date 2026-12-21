# Bridge 本地 cgroup 显示修复（2026-11-26）

分支：`bridge-cgroup-display-fix-20261126`（commit `7c13930`，已 push）
前置调查：`reports/bridge-mem-load-investigation-20261126.md`

## 实际落点：local（非 remote）

派发偏好是优先 remote，但这个任务只能在控制面做，原因已实测确认：

1. **工具链只在控制面**：执行端（Colab）实测 `go: not found`，且 `/work/bridge`
   是同步副本、**没有 `.git`**（`fatal: not a git repository`），无法编译、测试、提交。
2. **替换二进制/重启长驻进程/验证本地 cgroup 显示只能在控制面完成**。
3. **执行端 agent 后端当前是断的**（`agent: Get "http://127.0.0.1:19001/v1/health":
   connection refused`，relay group 18880 `agents=0`）。

本次会话所在环境即控制面 codeg 容器（PID 1 = `codeg-server --supervise`），
`/home/collin` 是宿主机 `/dev/vda1` 的 bind mount，`~/.config/bridge` 与
`/home/node/.config/bridge` 是同一 inode。

---

## 一、P0：本地 cgroup 全 0 是假的 —— 已修复

### 根因（比调查报告更具体）

调查说 `ReadCgroup` 对不存在的路径静默返回全 0。实测还发现一层：**控制面本身
跑在容器里**，`/proc/self/cgroup` 是 `0::/`（cgroup 命名空间的根），而不是
宿主机上的 `docker-f78e…scope`。所以：

- 配置写死的 `system.slice/codeg.service` 在容器内不存在（容器里只有 cgroup 根）；
- `ReadCgroup` 读不到时静默返回 0，`HeadroomMB()` 得 -1，被当成"无约束"；
- `scanProcs` 按同一个错路径过滤（`cg != cgroupPath` 恒不成立），进程全被筛掉，
  于是 `adapters=0`。

### 改动

`internal/sysprobe/cgroup.go`
- `CgroupStats` 新增 `Unknown`（读不到的原因）与 `Note`（非致命回退说明），
  新增 `Readable()` 作为唯一判据。**读不到 ≠ 0**：`memory.current` 或
  `memory.stat` 读不到即整体标 `Unknown`，`HeadroomMB()` 返回 -1。
- 新增 `resolveCgroupDirAt`，三层解析：
  1. 配置显式给了路径且目录存在 → 用（宿主机 systemd 部署走这条）；
  2. 否则按 `/proc/self/cgroup` + `/proc/self/mountinfo` 动态映射。Colab 的
     `0::/../../jupyter-children` 会先 `path.Clean` 成 `/jupyter-children`
     再按挂载点映射到 `/var/colab/cgroup/jupyter-children`；容器的 `0::/`
     映射到挂载点本身。**不写死任何 scope id**；
  3. 最后退回 `root+路径`。
- 第 1 层失败但 2/3 层成功时写 `Note`，`sched status` 会提示"配置的 cgroup
  不存在，已自动解析"。
- `readMemMBOK` 区分"文件不存在"（unknown）与 `max` 关键字（合法的 0）。
- 新增 `NormalizeCgroupPath`：根统一为 `/`，供 `scanProcs` 与 reap 对齐口径。

`internal/sched/probe.go`
- `SnapshotLocal` 不再用 `Path == ""` 判断"没解析出来"（根 cgroup 的 Path 是
  `/`），改看 `Cgroup.Readable()`。
- `scanProcs` 改为接收 `CgroupStats`：**cgroup 读不到时退回全机计数**并写
  `ScanErr`/`ScanFilter`，绝不再把所有进程筛掉（这正是 `adapters=0` 的直接原因）。

`internal/sched/decide.go`、`internal/router/router.go`
- 准入保持安全：cgroup 未知时只用宿主 `MemAvailable`；执行端没报 cgroup 时
  `candidateHeadrooms` 返回 cg=-1，**跳过 cgroup 那道闸而不是拿假的 working
  算出满额余量**；`pinLocalOverflowAllowed` 两侧都拿不到数时仍拒绝；
  `router.cgroupHeadroom` 统一两份重复的减法，`cgroup_readable=false` 时返回 0。

`internal/server/server.go`、`internal/client/client.go`
- `/v1/health` 新增 `cgroup_readable`、`cgroup_path`。旧执行端不报（nil）时沿用
  旧口径，新执行端显式 false 时才认为不可信。

展示（`cmd/bridge/sched.go`、`schedwire.go`）
- 读不到整栏显示 `-`；`high/max` 为 0 显示 `max`（内核语义"未设置"），不再
  显示 `0MB`；新增 `filter=` 与 `procs note:` 行。

配置
- `sched.json` 的 `local.cgroup` 从写死的 `system.slice/codeg.service` 改为 `""`
  （自动解析）；`deploy/sched.json.example` 同步。理由：scope id 随容器重启变化，
  写死必然再次失效。

### 修前 / 修后对照（同为控制面 realtime）

`sched status`：

```
# 修前（旧二进制 2.3.0-e1394f8）
cgroup:      system.slice/codeg.service
memory:      current=0MB working=0MB high=0MB max=0MB headroom=352MB
events:      high=0 max=0 oom_kill=0
pressure:    some10=0.00% full10=0.00%
local procs: agents=0(0MB) adapters=0(0MB)

# 修后（新二进制 2.3.0-6adf440）
cgroup:      /
memory:      current=660MB working=420MB high=max max=max headroom=310MB
events:      high=0 max=0 oom_kill=0
pressure:    some10=0.00% full10=0.00%
local procs: agents=0(0MB) adapters=0(0MB) filter=/
```

> 修后的 420MB working 与宿主机实测一致方向（`memory.current` 约 0.55–0.87GB、
> anon+kernel 约 0.36–0.48GB 波动）。`adapters=0` 此刻是**真的**——当时确实没有
> adapter 在跑；用一个假 `acp-remote` 进程验证过计数：新二进制 `adapters=1`，
> 旧二进制在同一时刻是 `adapters=0`。

`sched why /home/collin/bridge`：

```
# 修前
local:      headroom=354MB cli=0 adapters=0 working=0MB
backend agent        ok=false ... working=0MB high=0MB max=0MB ...
backend colab        ok=true  ... working=0MB high=0MB max=0MB ...

# 修后
local:      headroom=306MB cli=0 adapters=0 working=420MB
backend agent        ok=false ... working=- high=- max=- ...
backend colab        ok=true  ... working=- high=- max=- ...
```

> 离线的 agent 与尚未升级的 colab 现在显示 `-`（读不到），不再是骗人的 0MB。

### 测试

- `go vet ./...`：通过（RC=0）
- `go test ./...`：**全绿**（38 个包 ok）
- `make regress`：**全绿**——主回归 24/0、反向模式 10/0、多 group 11/0、
  codeg binaries GC 8/0
  - 注意：直接 `bash test/regress.sh` 会默认撞上线上端口 18881，必须走
    `make regress`（RELAY_PORT=18891 / BACKEND_PORT=19012）。我第一次误跑直连版，
    17 项因端口被线上 relay 占用而失败，随后用 `make regress` 全绿。
- 新增单测：`sysprobe` 覆盖缺失路径→Unknown、命名空间根 `0::/`、Colab 式
  `0::/../../jupyter-children`、缺 `memory.stat`→Unknown、`max` 关键字=合法 0；
  `sched` 覆盖未知 cgroup 退回宿主内存、两侧未知返回 -1、`CgroupKnown=false`
  跳过 cgroup 闸、pin 溢出保守拒绝、`scanProcs` 退回全机；`router` 覆盖
  `cgroup_readable=false` 时余量为 0。

---

## 二、P1：重编部署二进制

**与调查假设不同**：运行中的二进制已经是 `2.3.0-e1394f8`（11-25），不是
`d9bd939`（11-23）。`queueReason` 文案修复（`7bfc255`）已在其中，修前的
`reason` 就已经是"本机内存余量不足"而不是"名额 0/1 已满"：

```
reason: local full（本机内存余量不足：本地 claude 需 650MB，只剩 354MB）…
```

仍按要求重编并替换：

- 构建：`make build VERSION=2.3.0-$(git rev-parse --short HEAD)` → `2.3.0-6adf440`
- 部署：`install -m 755 ./bridge /home/collin/.local/bin/bridge`
  （旧文件备份为 `bridge.bak-20261126-cgroupfix`）
- 验证：`bridge version` → `bridge 2.3.0-6adf440`

> 为什么是 `~/.local/bin/bridge` 而不是 `/usr/local/bin/bridge`：控制面 shim /
> `claude-sched` / `dash` / keepalive 脚本都调 `~/.local/bin/bridge`
> （`deploy/claude-sched:17` 等）。`/usr/local/bin/bridge` 在这个控制面容器里
> **不存在**，其 unit 里的 `/usr/local/bin/bridge` 属于另一套部署视图，
> 本容器无 sudo、无 systemctl、无法写入容器 `/usr/local/bin`。

### 重启清单

| 进程 | 位置 | 是否重启 | 原因 |
|---|---|---|---|
| `bridge sched *` / `bridge version` | 控制面 CLI | 每次新进程 | 新二进制立即生效，已验证 |
| dash（`dash-history.jsonl` 持续更新） | 另一容器（共享 bind mount） | 否 | 本容器看不到其 PID，无法重启；它是只读面板，不参与准入 |
| relay（`relay-status.json` pid=7） | 另一容器 | 否 | 同上；且线上 group 18881 `agents=1` 正在服务，盲目重启会断执行端 |
| 执行端 `bridge serve`（Colab） | 执行端容器 | 否 | 有 1 个 active + 1 个 suspended 会话（不可盲目重启）；且按要求执行端镜像不在本次范围 |

> 已部署的新二进制只被"新起的进程"使用。跑着 live 会话的 relay 与执行端
> 都没有重启。

---

## 三、P2：Colab working=0 —— 已定位并验证修复

**实测结论：不是"确实无约束"，也不只是"读不到"——是路径解析错误。**

在 Colab 上实测（`bridge exec -backend colab`）：

```
/proc/self/cgroup            = 0::/../../jupyter-children
mountinfo cgroup2            = /sys/fs/cgroup（根）  +  /var/colab/cgroup/jupyter-children
/var/colab/cgroup/jupyter-children/memory.max      = 12163481600（11.6GB，不是无限制）
/var/colab/cgroup/jupyter-children/memory.high     = max
/var/colab/cgroup/jupyter-children/memory.current  = 2678484992
anon+kernel                  = 383MB + 169MB = 528MB（working，非 0）
```

旧代码把 `0::/../../jupyter-children` 直接 `filepath.Join("/sys/fs/cgroup", ...)`，
得到 `/sys/fs/cgroup/jupyter-children`——**不存在**，于是静默全 0。

把新编译的探针（同一份 `sysprobe` 代码）推到 Colab 实测：

```
path="jupyter-children" readable=true unknown=""
current=2559MB working=528MB high=0MB max=11600MB headroom=11072MB
```

**所以修复已就绪**：新二进制在 Colab 上能正确解析，working/max 都读得到。

未部署到 Colab 的原因：执行端 `serve` 有活跃会话，且派发说明明确"执行端容器
镜像内的 bridge 不在此次范围内"。下次执行端升级/重建镜像时带上本分支即可。

---

## 四、P3：0/64 瞬时跳变

**未复现。** 本次多次采样（`/v1/health` 的 `capacity_reason`）都是自洽的：

```
2 在用 + 11112MB/282MB（实测=282MB/1会话 …）− 1 余量 = 40，动态上限=256，固定配置=2
```

按公式与实测均值 282MB/会话、reserve 512MB 计算，读数一致，没有出现 64。

下次复现时的抓取方法（事后无法复核，必须当场抓）：
```
curl -s http://127.0.0.1:<colab-port>/v1/health | jq '{sessions,max_sessions,capacity_reason,mem_avail_mb,session_mem_measured_mb,session_mem_samples}'
```
`capacity_reason` 会写明公式里每一项的具体取值。注意：此刻 `session_mem_samples`
只有 1，均值样本少是上限剧烈波动的合理怀疑对象，但本次没有抓到 0/64 的现场，
不做结论。

---

## 五、遗留问题

1. **reap 仍按写死的 cgroup 过滤**：`internal/sched/reap.go` 的
   `DefaultReapCgroup = "system.slice/codeg.service"` 与 `reapCgroupMatch` 有
   同样的失效问题——在容器内它会匹配不到任何进程，回收器实际是空转的。
   本次**没有改**：修好它会让一个原本什么都不做的循环开始真正杀进程，
   影响面远超显示修复，应单独评估（连同"按 PID 动态解析 cgroup"一起做）。
2. **dash / relay 仍是旧二进制**：它们在另一个容器，本次无法重启。它们的
   版本与本次显示修复无关（dash 走 `/v1/sysinfo` 直取），但若要统一版本需
   在能操作那台容器的环境里重启。
3. **执行端镜像未升级**：Colab 上仍是 `2.3.0-e1394f8`，`sched why` 里 colab
   的 cgroup 列暂时显示 `-`（这是正确的"读不到"语义，不是新的错误）。
4. **`cgroupPath` 的 `-1` 余量语义**：`HeadroomMB()` 返回 -1 时准入退回宿主
   内存，这是"保守"方向；但若将来有人把它读成"无限"，会变成不安全。已在
   注释里写明。
