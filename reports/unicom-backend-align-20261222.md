# unicom backend 命名对齐 / codeg 摘钉评估 / 真机 probe（2026-12-22）

- lane: `fix/unicom-backend-align-20261222`
- marker: `UNICOM-BACKEND-ALIGN-DONE`
- repo: bridge，base `7b63ea2e`（lane 开始时的 origin/main）
- 结论先说：
  1. **命名对齐已落地并推送**：单真相源 `internal/backendname`，canonical=`unicom`；`agent`、`unicom-win` 是只读别名，owner=`router`，退出日期 `2027-01-04`。
  2. **codeg `-backend colab` 钉子不能安全摘**：本租约没有 codeg 二进制/配置，`installed-cache` 也没有受支持的刷新入口；unicom 从未真跑过 lane。摘钉步骤见下，未改生产启动参数。
  3. **pi-unicom-probe = UNKNOWN（不是 PASS）**：本租约没有 unicom relay 监听，无法真执行回包；未恢复 `backends.json` 条目。

## Gate0

- hostname 观测为容器名（`15d0d82bfbf7`、`96519fc85868`），**不是**控制面 `hcss-ecs-47d5`。
- `/work` 存在，目标仓是 git 仓，`origin` 指向 `code.stickland.top` 的 broker；`insteadOf` 重写存在。
- `df -h /work`：约 105G 可用，足够。
- 未触发 BLOCKED。

## 1. backend 命名错位对齐

### 单真相源

`internal/backendname/backendname.go`：

- `Unicom = "unicom"`（新配置/日志/dash/DB 写入的唯一拼写）
- `UnicomHost = "unicom-win"`（主机名/旧 canary 后端名）
- `LegacyAgent = "agent"`（rename 前的 relay/backend 名）
- `Alias{Name, Canonical, Kind, Owner, Exit, Evidence}`；两个别名均 `Owner=router`、`Exit=2027-01-04`、`Evidence=docs/lifecycle-registry.md backend-name-unicom-alias`
- `Canonical()` 对未知名字原样返回，不发明身份；`Equal()` 是唯一身份比较入口；`Conflicts()` 报告同一 canonical 身份的多个拼写，调用方只能记录或 fail closed，不能静默改名。

### 命名产生/消费面（已 rg 定位并接线）

| 面 | 位置 | 处理 |
| --- | --- | --- |
| routing order/候选 | `internal/sched/policy.go:287`、`internal/sched/decide.go:1568,1736` | `backendname.Equal` |
| sched pin / 候选查找 | `internal/sched/decide.go:1245` | `findCandidate` 用别名相等 |
| preflight want/auto | `internal/preflight/preflight.go:675,693` | `backendname.Equal` |
| preflight 租约/pin 行 | `internal/preflight/preflight.go:879,893,929` | `backendname.Equal` |
| router tier / Only / cache | `internal/router/router.go:107,621,1294,1305` | `backendname.Equal`；`Invalidate` 清同身份全部 key |
| dash 身份判定 | `internal/dash/server_identity.go:355` | `identityVerdict` 用别名相等 |
| dash 卡片分组 | `internal/dash/server_identity.go:198`、`internal/dash/executors.go:1089` | 无 URL 时按 canonical 分组；不同 URL 仍分开 |
| dash 成员折叠 | `internal/dash/executors.go:1252` | `backendname.Equal` |
| relay_agents DB 镜像 | `internal/bridgedb/relay_agents.go:138` | 写入 unique key 前 canonical 化；relay-status JSON 仍是权威原始源 |
| acp-remote 候选集合 | `cmd/acp-remote/main.go`（`remoteTargets`/`pickRemote`） | 排除已选后端时用别名相等 |

### 冲突面与出口

`internal/router/router.go:262` 的 `normalizeConfig` 在同身份多拼写时记录：

```
BACKEND-NAME-CONFLICT canonical=<name> names=<...> action=keep-all exit=2027-01-04
```

不静默改名、不丢后端；exit 日期到期后删除别名表与冲突告警。生命周期登记行：

`docs/lifecycle-registry.md:153` `backend-name-unicom-alias`（dual-write，owner=router，expires=2027-01-04）。

### 失败夹具（先失败，再变绿）

- `internal/preflight/backend_name_align_test.go`：backends 只有 `unicom-win`，legacy `agent` 作为 Want/order。先失败原文：`legacy agent 应命中 unicom-win: 未找到后端 "agent"`；现在候选集包含该常驻且只出现一次。
- `internal/dash/backend_name_align_test.go`：card=`agent`、health=`unicom-win` 先被判 `identity_mismatch`；现在不 mismatch，且 `unicom` vs `colab-a` 仍是 mismatch。同文件还断言 `agent/unicom-win/unicom` 在同一 URL 或无 URL 时只算一张卡，不同 URL 不合并。
- `internal/sched/backend_name_align_test.go`：`findCandidate` 对 `agent/unicom/unicom-win/UNICOM-WIN` 命中同一常驻，`colab` 不命中。
- `internal/router/backend_name_align_test.go`：`Only` 过滤对别名放行、对别的后端不放行、空 Only 全放行。

### 冒烟（真实二进制 + 真实接口调用）

```
$ go build -o /tmp/bridge-smoke3 ./cmd/bridge
BUILD_RC=0
$ /tmp/bridge-smoke3 sched why sid:smoke -config /tmp/unicom-backends3.json -agent pi -pin agent
key:        sid:smoke
agent:      pi (class=pi)
pin:        "agent"
resume:     false
affinity:   -
would be:   remote / unicom-win
reason:     pin:unicom-win
wait_reason: ok（无需等待，可直接运行）
wait:       30s（原因：ok）
local:      headroom=9226MB cli=15 adapters=15 working=2374MB
backend unicom-win   ok=true sessions=0/4 mem_avail=6000MB working=- high=- max=- load=0.10 cpu=4 can_pi=true kind=-
        resident ready：健康探活通过，槽位 0/4，load1 0.10，可用内存 6000MB
SMOKE_RC=0
```

`/tmp/unicom-backends3.json` 只有一行执行端 `unicom-win`；`-pin agent` 是 legacy 拼写。结果候选集包含 `unicom-win`，且 pin 真正解析到它。

### 测试

```
$ go test ./internal/backendname ./internal/sched ./internal/router ./internal/preflight -count=1
ok  .../internal/backendname
ok  .../internal/sched
ok  .../internal/router
ok  .../internal/preflight
$ go test ./internal/dash -run 'TestIdentityVerdictAcceptsBackendAliases|TestServerGroupKeyCountsAliasesOnce' -count=1
ok  .../internal/dash
$ go test ./internal/bridgedb -run '^TestRelaySnapshotMaterializesAgentsAndRetention$' -count=1
ok  .../internal/bridgedb
$ go test ./cmd/acp-remote -run 'TestRemoteTargets|TestParseAcpFlags|TestCanary|TestRemoteTargetsAutoOrdersByRuntimeTier|TestWindowsAutoTargetKeepsWindowsPaths' -count=1
ok  .../cmd/acp-remote
```

## 2. codeg `-backend colab` 钉子评估

### 钉子出处

- 不是 bridge 的 systemd/compose 配置；仓库里没有 codeg 单元文件。`-backend` 是 `acp-remote` 的启动参数（`cmd/acp-remote/main.go:1638`，用法示例 `cmd/acp-remote/main.go:6`）。
- 真实钉子来自 codeg 的 agent spec / 启动 args。仓库内的证据是文档中的真实命令：
  - `docs/unicom-codeg-auto-canary-20261220.md:107`：`-cwd /tmp -backend colab -adapter /work/pi-acp-pkg.cjs -fallback`
  - `reports/sync-local-source-20261217.md:23`：codeg 进程参数 `-cwd /tmp -sync-max-mb 0 -backend colab ...`
- 本租约没有 codeg：`command -v codeg` → rc=1；无法读取生产 spec。因此**没有**猜测修改启动参数。

### 摘钉前置

1. **installed-cache 路径**：codeg 把 `installed_version` 放在服务端内存；远端 custom agent 探测不到远端 adapter 时是 None，UI 预检报“SDK 尚未安装”。已证无效的四条路：直接写库、写库+重启、preferences API、删后重注册。当前唯一可用绕过是 `acp_connect` API；另有 nginx 预检补丁方案（`docs/codeg-ui-sdk-preflight-nginx-patch.md:5-14`）。**没有受支持的“刷新 installed-cache”命令**。
2. **backend 选择逻辑**：`-backend auto`（或空）会合并候选并按 resident > colab > kaggle 严格分层（`cmd/acp-remote/main.go:4919` 附近）。unicom 一旦进入 `backends.json` 且健康，resident 层会优先于 colab。
3. **爆炸半径**：现在所有 codeg 会话都钉在 colab。摘钉后所有兼容会话可能先落 unicom（4C8G、4 个会话槽、Windows 原生、从未真跑 lane），会挤占槽位、影响重型任务，并引入 Windows 路径/工具链差异。没有真机 lane 证据前不能承担这个半径。

### 结论与摘钉步骤

**不能安全摘。** 阻塞证据：本租约无 codeg 二进制/配置；installed-cache 无刷新命令；unicom 无真机 lane 证据。

若要后续摘钉，按顺序：

1. 控制面只读定位 codeg agent spec（`custom-agent-<id>.json` / `acp_save_custom_agent` body），记录路径与 sha256，不打印 credential 值。
2. 解决 installed-cache 预检：按文档打 nginx 预检补丁，或确认会话走 API `acp_connect`；记录 before/after，确认 UI 不再报 SDK-missing。
3. 只有 probe PASS 后，才恢复 `backends.json` 的 unicom 条目，并把动态 routing 候选放到开关后（keeper 合并部署后翻转）。
4. 影子期：保持 `-backend colab`，对同一请求计算并记录 `auto` 的候选顺序，至少覆盖一个有代表性的时间窗，比较差异。
5. 单 lane 翻转 `auto`，观察 `turn_end`、槽位、主机名证据；异常立即回滚。
6. 回滚动作：把 `-backend` 设回 `colab`（不需要改 bridge 代码）。

## 3. pi-unicom-probe 真 canary

**结果：UNKNOWN / FAIL，不是 PASS。** 未恢复 `backends.json`，未改生产 routing。

```
$ curl -sS --max-time 3 -o /tmp/unicom_health.out -w 'http=%{http_code}\n' http://127.0.0.1:19024/v1/health
curl: (7) Failed to connect to 127.0.0.1 port 19024 after 0 ms: Couldn't connect to server
http=000
curl_rc=7

$ ss -ltn | awk '... /:(19024|18881|19001|19002)/'
（无匹配；只有本机其它监听）

$ command -v codeg
codeg_present_rc=1

$ ls -d ~/.config/bridge ~/.local/share/codeg
ls: cannot access '/tmp/.config/bridge': No such file or directory
ls: cannot access '/tmp/.local/share/codeg': No such file or directory
ls_rc=2
```

### installed-cache 刷新命令与结果

- 没有受支持的刷新命令。cache 根目录是 `~/.local/share/codeg/acp-binaries/<agent>/<version>`；`deploy/codeg-acp-binaries-gc.sh` 只做 GC（默认 dry-run），不会刷新 `installed_version`。
- 结果：**UNKNOWN**。`installed_version` 由 codeg 内存维护；按 `docs/codeg-ui-sdk-preflight-nginx-patch.md:5-7`，写库/重启/preferences API/重注册均无效。
- 因不是 PASS，按任务规则不给出/不应用恢复 `backends.json` 的 patch。

## 注册面清单

- **registry**：`docs/lifecycle-registry.md` 行 `backend-name-unicom-alias`；`scripts/validate-lifecycle-registry.py` GREEN。
- **env/config**：没有新增 env；别名常量在 `internal/backendname`；`backends.json` 可读旧拼写，新写入用 canonical。
- **schema/DB**：`relay_agents` 列不变，无 migration；写入 unique key 前 canonical 化；relay-status JSON 在退出日前仍是权威原始源。
- **double-write 面**：只有 canonical 可写；旧名只读。
- **conflict 面**：`BACKEND-NAME-CONFLICT ... action=keep-all exit=2027-01-04`。
- **退出**：owner=router，expires=2027-01-04，证据在 lifecycle 行。

## 全流程

- 触及：`internal/backendname`（新包+测试）、`internal/sched/{policy,decide}`、`internal/preflight`、`internal/router`、`internal/dash/{server_identity,executors}`、`internal/bridgedb/relay_agents.go`、`cmd/acp-remote/main.go`、lifecycle registry、本报告。
- 未触及：生产 `backends.json`、codeg 启动参数、部署脚本、任何 credential 值。
- 若缺资源：本 lane 多次遇到会话迁移删除 worktree `.git`；已从已推送分支和 `.bridge-preserve` 恢复，不影响产品代码。Gate0 前置缺失时按任务规则 BLOCKED，本次未触发。
- 遗留债务：见下。

## 新问题

1. 会话迁移反复移除 worktree 的 `.git` 元数据；本次从远端分支恢复，未丢已推送提交。
2. `internal/dash` 的 `TestTwoPassiveDashboardsLeaveStateUntouched` 在干净 base `7b63ea2e` 上也失败（relay_agents 源 stale），与本分支无关；未在本 lane 修。
3. 本租约没有 codeg/unicom relay，deliverable 2/3 无法闭环。
4. `relay_agents` DB 镜像与 relay-status JSON 仍是 dual-write，直到 2027-01-04 别名退出。

## PLAN debts

1. 在控制面只读核对 codeg spec 的真实 `-backend` 参数与 installed-cache 状态。
2. 解决 installed-cache 预检后做 shadow 对比，再单 lane 翻转。
3. probe PASS 后再恢复 unicom 的 `backends.json` 条目与动态 routing 候选。
4. 到期删除 `internal/backendname` 别名表与冲突告警。
5. 单独处理既有 dash 对账测试失败。
