# bridge MEM D135+D4 联合第6步独立复验报告

- 性质：独立复验（只测不修，分支-only `verify/mem-d135-d4-step6-20261206`，禁写 main、禁部署）
- 显式远端：https://github.com/stickland1101/bridge.git（不从租约文件推断）
- 被验实施：
  - 3680 MEM-D135-FIX-DONE：`feat/mem-d135-fix-20261206` @ `2adf6cc9bed1b6b51f63a801feea7867f9a51a05`（报告 `reports/mem-d135-fix-20261206.md`）
  - 3632 MEM-D4-DONE：`feat/mem-d4-executor-dist-20261206` @ `e89bbfab4ad11f9d7b752f981b723735264d58aa`（执行端二进制已切 `f0f697a`，sha `4cfc0f3b…`）
- 基线：main `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`（目标定向取；候选 merge-base 为 `f0f697a16d4da83d03f7e14d63e65c1c700774bb`，双侧对账口径块4定）
- 落点：hostname `fb4f7d79cbca`，后端 `PI_PROVIDER=gptload`，`PI_MODEL=stealth/tinsel-alpha`（pi harness）
- Go 工具链：`/tmp/gosdk/bin/go`（实测 `go version go1.27.4 linux/amd64`）；不在控制面编译

## Gate0 凭据与连通性
- 首个工具调用为真实 bash：复制 `/work/credstage/.git-credentials` -> `~/.config/git/credentials`（chmod 600）+ `credential.helper store`（凭据不打印）
- `timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD` -> `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`, rc=0
- 定向复核：candidate=`2adf6cc…`、main=`7b4adb2…`、mem-d4=`e89bbfa…` 均与背景一致，rc=0
- 取仓：独占目录 `/work/bridge-memverify-20261206`，`--filter=tree:0 --sparse --no-checkout --single-branch` 定向取 candidate 后定向 fetch main 与 mem-d4 refs；未用 raw clone / blob:none / fetch --all
Gate0 结论: PASS

## 复验面（待逐块回填实测原文）
- 块1 D1：`poolDecidePinMem` 直调、整池过滤保留 pin 码、生产预过滤路径不变（定向复跑）
- 块2 D3：PIN+MEM 6 用例常驻复跑（strict/prefer x 放行/拒绝/代次/预留含记账断言）
- 块3 D5：`defaultConfigPath` 三档 + `BRIDGE_CONFIG` 最高优、二进制 fakehome e2e 复跑
- 块4 双侧对账：候选 vs 基线 main 同步重跑全量 51 包，失败集逐名对称差=0 才 PASS（flake 须双侧隔离+重复定性）
- 块5 D4 面：`/dl/bridge/4cfc0f3b…` 回读 200+X-Bridge-Sha256、新租约 mem_* 上报抽查（health 只读）、`stage_bridge_bin.sh --check` dry-run（不真回滚、不重启）

## 块1 D1 定向复跑（hostname fb4f7d79cbca）
工具链：`/tmp/gosdk/bin/go`（go1.27.4 linux/amd64，`GOTOOLCHAIN=local CGO_ENABLED=0`）；对象 = candidate `2adf6cc…` 工作树。
- 直调透出 MEM 码：`go test -count=1 -run 'TestPoolDecidePinMem|TestColabAdmissionReservedPinMem' -v ./internal/sched` → 3 项 PASS，`ok ... 0.026s`，rc=0。
  - `TestPoolDecidePinMemUnfilteredMemNotMaskedByPin`：未预过滤 [colab-a 非pin, colab-d pin 且 6000+900=6900>6800] → `rejectCode=resource_pressure_mem`（断言内），`mem_admit admitted=false used=6000 reserved=0 est=900 projected=6900 limit=6800`。
  - `TestColabAdmissionReservedPinMemUnfilteredCodeIsMem`：准入入口同场景码=`resource_pressure_mem`、不记账（断言内）。
- 整池过滤保留 pin 码：`TestPoolDecidePinMemAllFilteredKeepsPinCode` PASS——整池未命中=`pin_mismatch`、整池代次不符=`pin_generation_mismatch`（断言内），未回归成“pin 码永不出现”。
- 生产预过滤路径不变：candidate vs 同步基线 `f0f697a` 的 diff 仅 `cmd/bridge/{exec,shim}.go`、`internal/sched/colab_pool.go`、2 测试文件与实施报告，`internal/preflight` 零改动；`preflight.go:560` 仍先 `FilterLeasesForPinStrict` 缩租约再进决策。复跑 `go test -count=1 -run 'Mem|Pin|Strict|PoolDecide' ./internal/sched/ ./internal/preflight/` → 双 `ok`（0.218s/0.657s），rc=0。
块1 结论: PASS

## 块2 D3 PIN+MEM 6 用例常驻复跑
- `go test -count=1 -run 'TestPinMem' -v ./internal/sched` → 6 项 PASS，`ok ... 0.025s`，rc=0。逐项（断言均在用例内）：
  - `TestPinMemStrictHitAndMemAdmit`：strict 命中+放行（5000+200=5200≤6800），只准入 colab-d，`MemProjectedMB=5200/MemEstMB=200`，预留记账 `InflightReservedMB[colab-d]==200`。
  - `TestPinMemStrictHitAndMemReject`：strict 命中+拒绝（6000+900=6900>6800），码 `resource_pressure_mem`，不记账（预留==0）。
  - `TestPinMemStrictGenerationMismatchWithMemPressure`：代次不符+MEM 压力，码 `pin_generation_mismatch`。
  - `TestPinMemPreferHitAndMemAdmit`：prefer 命中+放行，两台保留、pin 目标 `PinAffinity=5.0` 排第一、两台投影均 5200（日志双 `mem_admit admitted=true`）。
  - `TestPinMemPreferMissAndMemReject`：prefer 代次失效降级+MEM 拒绝，码 `resource_pressure_mem`，`pinNote` 含失效/降级。
  - `TestPinMemStrictReservedMBBoundary`：仅预留顶限——reserved 1500→投影 6700 放行且 `MemReservedMB=1500`；reserved 1700→6900 拒绝（日志两行 `mem_admit` 对应）。
块2 结论: PASS

## 块3 D5：defaultConfigPath 三档 + BRIDGE_CONFIG 最高优（单元 + 二进制 e2e）
- 单元：`go test -count=1 -run 'TestDefaultConfigPath|TestSchedWhyRunsUnderFakeHome' -v ./cmd/bridge` → 3 项 PASS，`ok ... 0.142s`，rc=0。
  - `TestDefaultConfigPathFollowsFakeHome`：$HOME 下有配置 → 默认路径即 fakehome 配置，`loadRouterConfig("")` 同路径。
  - `TestDefaultConfigPathEnvWinsOverFakeHome`：`BRIDGE_CONFIG` 压过 $HOME 解析。
  - `TestSchedWhyRunsUnderFakeHome`：fakehome 不带 `-config` 跑完 why（key/agent/would be/wait_reason/local 全在）且不写租约文件。
- 二进制 e2e（本 lane 自编 `/tmp/memstep6-evidence/bridge-verify`，`go build ./cmd/bridge`，源码=candidate；状态 env 全指 temp 目录）：
  - 档A $HOME 命中：`HOME=<fakeA>`（配置在 fakeA）→ rc=0，`would be: local / local`、`wait_reason: ok`，`LEASE_WRITTEN=no`。
  - 档B 生产回退：`HOME=/root`（`/root/.config/bridge/backends.json` 不存在）、配置临时放 `/home/collin/.config/bridge/backends.json` → rc=0，同上输出；测后已删该临时配置并回读 `/home/collin/.config` 不存在（未污染 `/work/bridge`）。
  - 档C 缺配置报错：`HOME=<emptyC>`、collin/root 两处均无配置 → rc=1，报错路径=`$HOME/.config/bridge/backends.json`（`加载配置 /tmp/memstep6-evidence/emptyC/.config/bridge/backends.json 失败: ... no such file or directory`），不再是 `/root` 固定路径。
  - 档D `BRIDGE_CONFIG` 最高优（二进制）：`HOME=<emptyC>` 且 `BRIDGE_CONFIG=<fakeA 配置>` → rc=0，`would be: local / local`，不写租约。
块3 结论: PASS

## 块4 双侧对账：候选 vs 基线 main 同步重跑全量（51 包）
- 口径：候选侧 = 本 verify 分支 HEAD（代码与 `2adf6cc…` 一致，仅本报告 .md 增量）；基线侧 = main `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`（同仓 detached 定向 checkout 同步重跑，工具链/环境同块1：go1.27.4，`GOTOOLCHAIN=local CGO_ENABLED=0`，`-count=1 ./...`）。
- 包名单对账：双侧 `go list ./...` 各 51 包且逐名一致（`diff` rc=0），其中 47 个有测试包 + 4 个 `[no test files]`（`test/a2a/{cmd/golden,harness,stub,stubserver}`）。
- 正式首轮作废说明（如实登记，不入对账）：首次候选全量在稀疏 cone 未含 `deploy/` 时跑出 `cmd/a2a-server`/`cmd/bridge` 13 项读 `deploy/docker/*` 文件失败，定位为取仓稀疏面不全而非代码行为；扩稀疏含 `deploy/docs/.github/.claude/.pi` 后双侧正式重跑，以下为正式结果。
| 侧 | HEAD | rc | ok 包 | FAIL 包 | FAIL 用例 |
|----|------|----|-------|---------|-----------|
| 候选 | verify `8729eb4…`（代码=`2adf6cc…`） | 0 | 47 | 无 | 无 |
| 基线 main | `7b4adb2…` | 0 | 47 | 无 | 无 |
- 失败集逐名对称差：包级 cand=∅、main=∅，对称差=∅；用例级 `--- FAIL` cand=∅、main=∅，对称差=∅。两轮正式跑均在宿主高负载下完成（loadavg ~17–19），无 flake 触发，故本块无需隔离/重复定性，不以 flake 口径冒充通过。
- 触碰包在正式全量中双侧均为 ok：候选 `cmd/bridge 30.789s`、`internal/sched 7.620s`、`internal/preflight 11.674s`；基线 `cmd/bridge 29.085s`、`internal/sched 5.442s`、`internal/preflight 12.406s`。
块4 结论: PASS（正式双侧全量 rc 均为 0，失败集对称差=0）

## 块5 D4 面：/dl 回读、新租约 mem_* 抽查、stage --check dry-run
### 5.1 /dl 全量回读（200 + X-Bridge-Sha256 + 字节校验）
- `curl -fsS -D headers -o bridge-dl https://colab.uglycat.cc/dl/bridge/4cfc0f3b93576474904c03670878de46e5558391b7ad350bbfec00f6f705ba77` → rc=0，响应 `HTTP/2 200`、`content-length: 11542688`、`x-bridge-sha256: 4cfc0f3b…`（与 URL sha 一致）。
- 本地校验：下载文件 11542688B，`sha256sum` = `4cfc0f3b93576474904c03670878de46e5558391b7ad350bbfec00f6f705ba77`；`./bridge-dl version` = `bridge f0f697a`；与本机 `/usr/local/bin/bridge` `cmp` 逐字节一致。
### 5.2 新租约 mem_* 上报抽查（health 面只读）
- 本宿主即 staging 后新租约实例：运行中 serve 为 `/usr/local/bin/bridge serve -name colab-h … -session-mem-mb 300`，二进制 mtime `2026-12-05 23:29:27Z`（bootstrap 时刻）、size 11542688、`version=f0f697a`、sha=`4cfc0f3b…`（同 5.1）；serve 日志首行 `2026-12-05T23:30:25Z bridge serve [reverse] name=colab-h …` 及 `session capacity: dynamic session_mem=300MB reserve=512MB safety=1.30 …`。非 secret 环境字段：`BRIDGE_RUNTIME_KIND=colab`、`BRIDGE_RUNTIME_ID=b94caf7c0da9`、`BRIDGE_LEASE_STATUS=active`。
- health 代码面（同版二进制源码 `internal/server/server.go` handleHealth）：输出 `session_mem_mb` (:382)、`mem_headroom_mb` (:387)、`mem_total_mb=sysprobe.MemTotalMB()` (:413)、`mem_avail_mb=sysprobe.MemAvailableMB()` (:414)、`mem_working_mb=cg.WorkingMB` (:419) 等；安装二进制内 `mem_total_mb/mem_avail_mb/mem_working_mb/session_mem_mb/mem_headroom_mb` 字段串均存在。定向复跑 `go test -count=1 -run 'TestHealth|TestMetrics|TestSysinfo' -v ./internal/server` → 6 项 PASS（Health dynamic capacity/suspended/session capacity/resilience/child-home + Metrics），rc=0。
- 本机同源只读采样（health 字段的 sysprobe 源）：`MemTotal=13286924kB (12975MB)`、`MemAvailable=2794032kB (2721MB)`（采样时刻，宿主高负载）、cgroup `memory.current=317616128`、`memory.max=max`；serve 日志近期仍有 session/exec 活动（累计 `exec start` 369 次），隧道与 handler 活面一致。
- 限定（如实登记）：health 的 HTTP 字面响应由控制面经隧道轮询（relay backend 端口在控制宿主 127.0.0.1:1900x），本 lease 无本地 HTTP 监听、公网网关 `/v1/health` 与 `/api/leases` 均回 401，控制面 token 不在此宿主，故本次以“新租约二进制字节 + 同版 health 代码/测试 + 本机同源 sysprobe 采样 + 运行日志”做只读抽查，未冒充控制侧 HTTP 回读；全程只读，未发写请求、未重启任何服务。
### 5.3 stage_bridge_bin.sh --check dry-run（不真回滚、不重启）
- 脚本来源：colab-lab `feat/mem-d4-executor-dist-20261206` @ `2f6afc4d4496a051cddd1d5fc97e3faa585f9fee` 的 `harness/stage_bridge_bin.sh`（D4 报告所载路径；稀疏定向取 harness/docs）。
- 无参 `--check` 在本执行端宿主如实失败：`找不到 admin 进程，也无法定位 /opt/bridge-bin/bridge`（该暂存面在控制面，本宿主无 /opt/bridge-bin）——未伪造默认路径结果。
- 以回读字节做等价 dry-run：`TARGET=/tmp/memstep6-evidence/bridge-dl bash harness/stage_bridge_bin.sh --check` → rc=0，输出 `version: bridge f0f697a`、`sha256: 4cfc0f3b…`、` /dl/bridge/4cfc0f3b… -> HTTP 200`。脚本 `--check` 分支仅执行 version/sha256/curl，未写目标文件；本块未执行 `--rollback`/`--from-*`，未重启 admin/relay/serve。
块5 结论: PASS（/dl 与新租约字节、stage --check dry-run 三面成立；health 抽查按上述限定口径只读完成）

## 块6 终稿定性（独立复验，只测不修）
- D1: PASS。未预过滤直调 `poolDecidePinMem`/准入入口透出 `resource_pressure_mem`（6900>6800），整池被过滤时保留 `pin_mismatch`/`pin_generation_mismatch`，生产 preflight 预过滤路径零改动且回归全过。
- D3: PASS。PIN+MEM 常驻 6 用例复跑全过，strict/prefer × 放行/拒绝/代次/预留边界齐全，含投影字段与预留记账断言。
- D5: PASS。`defaultConfigPath` $HOME命中/生产collin回退/缺配置报$HOME路径三档与 `BRIDGE_CONFIG` 最高优在单元与二进制 e2e 均成立，fakehome 不写租约。
- 双侧对账: PASS。候选（正式跑时 verify `8729eb4…`，代码=`2adf6cc…`）与基线 main `7b4adb2…` 同步全量重跑同为 51 包名单、47 ok+4 无测试包、rc 均为 0，包级与用例级失败集对称差=0；无 flake 触发，未以隔离/重复定性冒充。首轮稀疏不全的作废跑已在块4 如实登记。
- D4: PASS（限定口径见块5）。`/dl/bridge/4cfc0f3b…` 全量回读 200+`X-Bridge-Sha256`、11542688B sha 与URL一致且与本新租约（colab-h，staging后bootstrap）安装字节逐字节相同；`stage_bridge_bin.sh --check` 以回读字节 dry-run rc=0（无参默认路径在本宿主不可达已如实登记）；mem_* health 面以同版代码/测试/本机同源采样只读抽查，未冒充控制侧HTTP字面回读。
- 相邻未修项（登记，不属被验面）：实施报告载明的 `defaultLogPath()` 与 `cmd/acp-remote` 同名配置 helper 本次未复验、未改动。
- 纪律：分支-only `verify/mem-d135-d4-step6-20261206`，未写 main、未部署、未真回滚、未重启任何服务；测试二进制仅为本机 /tmp 临时产物。逐块 push 并 ls-remote 回读，骨架 `be5f396…` 起各块头均回读一致，终稿头以 push 后 ls-remote 回读为准。
- 落点：hostname `fb4f7d79cbca`，后端 `PI_PROVIDER=gptload`，`PI_MODEL=stealth/tinsel-alpha`（pi harness）；被验头 candidate=`2adf6cc9bed1b6b51f63a801feea7867f9a51a05`，基线 main=`7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`，D4 分支=`e89bbfab4ad11f9d7b752f981b723735264d58aa`。
- 后续：verdict PASS 后 MEM 合入准备排 bridge 串行（本 lane 不合入）。

MEM-D135D4-STEP6-PASS
