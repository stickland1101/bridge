# codeg-mcp broker 修复合入报告（2026-12-06）— 只合入不部署

Status: **DONE**（合入动作见 §8；本报告随 FF 与其后的 docs 提交并入 main）
Lane: merge lane（串行 main 写者，本仓唯一写者；本合入优先于其他排队合入；只合入、不部署）
远端（任务显式给定，未从租约文件推断）: `https://github.com/stickland1101/bridge`
报告路径: `reports/mcp-broker-merge-20261206.md`
合入对象: `fix/mcp-broker-sock-20261206` @ `397ece70c348b2d577293686db903f93c3c5d46e`（修复 lane conv 3718，报告 `reports/mcp-broker-fix-20261206.md`）
实际后端与 hostname: executor / remote（pi-remote 工作面，`PWD=/work/bridge` 为工作面入口、非 git 工作树）；**hostname=`bfc9cc765b0e`**；控制面 `hcss-ecs-47d5`（workspace_info：control `/home/collin/bridge` ↔ executor `/work/bridge`）。全部构建/测试在 executor 租约内执行，未落控制面本地构建。

## 1. Gate0 凭据自查（首个工具调用，真实 bash）

- 命令口径：`mkdir -p ~/.config/git`；`cp /work/credstage/.git-credentials ~/.config/git/credentials`；`chmod 0600 ~/.config/git/credentials`；再 `git ls-remote https://github.com/stickland1101/bridge refs/heads/main refs/heads/fix/mcp-broker-sock-20261206`。凭据值未打印、未写入仓库或本报告。
- 首调用自证：hostname=`bfc9cc765b0e`，`PI_PROVIDER=gptload`，`PI_MODEL=stealth/tinsel-alpha`（呈现面信息，非合入判据）。
- 实测（rc=0）：

| ref | 实测头 |
|---|---|
| `refs/heads/main` | `3d0fe1a23d1ef3736aa29065d1e86b70bf554200`（与派发时点预期一致，未漂移） |
| `refs/heads/fix/mcp-broker-sock-20261206` | `397ece70c348b2d577293686db903f93c3c5d46e`（与预期 `397ece7…` 一致） |

## 2. 取仓与修复三件核验

- 取仓：独占目录 `/tmp/bridge-broker-merge-20261206`，`git clone --filter=tree:0 --single-branch --branch main <显式远端>` 后仅按显式 refspec fetch `main` 与 `fix/mcp-broker-sock-20261206`（未从租约 `/work/bridge` 副本取仓，该副本非 git 工作树）。
- 先读修复报告 `reports/mcp-broker-fix-20261206.md`（fix 分支版）与分支 diff。三件修复确认都在分支上：

| # | 修复 | 分支证据 |
|---|---|---|
| 1 | `deploy/codeg-mcp-workspace.py` socket-path 经 `/proc/<宿主pid>/root` 改写 | `_proc_root()`（读 `CODEG_PROC_ROOT`，默认 `/proc`）、`_find_codeg_server_pids()`（首 token 严格等于 `/usr/local/bin/codeg-server`）、`_rewrite_socket_path()`（别名 `_rewrite_socket_argv`，处理 `--socket-path 值` 与 `--socket-path=值`，直连存在则 no-op），`Proxy.__init__` 在 `_strip_parent_pid` 后应用改写再 spawn |
| 2 | 退役 `workspace_bash` / `workspace_sync` | `RETIRED_WORKSPACE_TOOLS={"workspace_bash","workspace_sync"}`；二者已从 `WORKSPACE_TOOLS` 暴露（现 7 项：`workspace_info/resolve/read/write/list/grep/control_bash`）；`handle_workspace_tool` 与 `Proxy.run` tools/call 路由均本地返回 retired `isError` 文本；`workspace_write` 只写控制面本地；死符号（`_sync/_rsync/push_file/bridge_exec` 等）已删 |
| 3 | `deploy/docker/compose.control.yml` mcp-relay 补项目目录挂载 | 新增 rw：`/home/collin/bridge`、`/home/collin/okx`、`/home/collin/newapi`、`/home/collin/one-agent`；新增 ro：`/home/collin/.local/go`；文件头注释同步说明 codeg 容器化与 `/proc` 改写、长期共享卷方案 |

- fix 增量（对 merge-base）：4 文件，`+409/−202`：`deploy/codeg-mcp-workspace.py`、`deploy/docker/compose.control.yml`、新增 `deploy/test_codeg_mcp_workspace_socket.py`、新增 `reports/mcp-broker-fix-20261206.md`。

## 3. Rebase（merge-tree 预演先行）

| 项 | 值 |
|---|---|
| merge-base(main, fix) | `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b` |
| 合入前 main 头 | `3d0fe1a23d1ef3736aa29065d1e86b70bf554200`（Gate0 与 FF 前复核一致，未漂移，无需改基） |
| main 在基点后增量 | 仅 `cmd/acp-remote/{migrate.go,fatal.go}` + 两份迁移 FI 测试 + 两份迁移报告（6 文件） |
| 文件面交集 | fix 增量 4 文件与 main 后增量 6 文件**完全不交叠**；候选对 main 的 `.go`/`go.mod`/`go.sum` diff 为 **0**（Go 代码树两侧逐字节相同） |
| merge-tree 预演 | `git merge-tree --write-tree origin/main origin/fix/mcp-broker-sock-20261206` → 树 `b9890a4d6134acc8c5f32c03f9ddbee31208a10a`，rc=0、0 冲突 |
| rebase | `fix/mcp-broker-sock-20261206` 的 3 提交干净重放到 main：`a5c7cd9→0fe54fa`、`29eb31e→482888c`、`397ece7→59ea592`；候选分支 `merge/mcp-broker-sock-20261206` @ `59ea5926ba407bde87e703f5f497a71b8804f5c5`，候选树 = merge-tree 预演树 `b9890a4d…`（逐字节一致） |
| 冲突处理 | **无冲突、无手工改写**（逐处说明：无处可说明，rebase 与 merge-tree 均 rc=0） |
| 检查点纪律 | 候选先推 `refs/heads/merge/mcp-broker-sock-20261206`（59ea592，ls-remote 回读一致）再跑双侧对账；原 fix 分支未改写、不 force-push |

## 4. Aggregator 单测（python，候选树）

- 租约内：`python3 -m py_compile deploy/codeg-mcp-workspace.py` → OK；`python3 deploy/test_codeg_mcp_workspace_socket.py` → **Ran 10 tests OK**（SocketRewrite 6 项：直连存在不改写/`=` 与分离两种改写/无 pid 保留/pid 无候选保留/无 `--socket-path` 不变；RetiredTools 4 项：死符号已删/不再暴露/retired 错误文本/`workspace_write` 只写本地）。
- 附带断言：`WORKSPACE_TOOLS` 名单为上述 7 项，`workspace_bash/workspace_sync` 不在其中且在 `RETIRED_WORKSPACE_TOOLS` 中。
- Actions 门禁 head 侧同测复跑 **10/10 OK**（§6，aggregator.log）。

## 5. 双侧对账 R1（租约内本地，executor）

- 配置（双侧同配置）：租约内 `/tmp/goroot/bin/go` = `go1.27.4 linux/amd64` 自备，`GOTOOLCHAIN=local`，`go test ./... -count=1`；main 树 `3d0fe1a` 与候选树 `59ea592` 各以独立 worktree 运行。
- 结果（双侧同为 51 包：46 ok / 1 FAIL 包 / 4 无测试文件；包级失败集对称差 = **0**，同为 `internal/server`）：

| 侧 | 包总/ok/FAIL包/无测 | 失败用例（逐名） |
|---|---|---|
| main `3d0fe1a` | 51 / 46 / 1（internal/server）/ 4 | `TestOrphanScanSkipsFrozenSession`（冻结状态 R≠T） |
| candidate `59ea592` | 51 / 46 / 1（internal/server）/ 4 | `TestLifecycleObservableEndToEnd`（未进入 EXITED） |

- 用例级失败集对称差 = 2（上述两名互异）；但候选对 main 的 Go diff 为 0（§3），该差在因果上不可能由候选引起。本机 2 vCPU，运行期 loadavg ~12–13，与前序合入（migration-fi-merge §seg2/§11）记载的租约高负载时序 flake 窗口同类。
- 隔离复跑取证：`go test ./internal/server/ -run 'TestOrphanScanSkipsFrozenSession|TestLifecycleObservableEndToEnd' -count=1 -v` 在 **main 与候选两侧均 PASS（2/2，rc=0）**。判为负载时序 flake、不计为候选缺陷；按本仓先例转 Actions 干净环境做终判双侧（R2）。

## 6. 双侧对账 R2（Actions 终判，双侧同配置）

- 门禁分支（分支-only、未合入）：`gate/mcp-broker-gate-20261206` @ `e43fec83e2511e10567ad8502ac4136ee9e57525`（workflow `mcp-broker-gate`，`gate/**` push 触发；双 job 矩阵 base=`3d0fe1a` / head=`59ea592`，`actions/setup-go` 按 `go-version-file=go.mod`，命令 `go test -count=1 -timeout 1800s -json ./...`）。
- R1（run `47598845786`，不计终判）：双侧同为 51 包行（包 PASS 46/FAIL 1）、1833 pass / 4 skip / 1 fail（总 1838）；失败名 base=`TestQueueIsFIFOWithLivePositions`、head=`TestLifecycleObservableEndToEnd`——包级对称差 0、用例级对称差 2，仍为时序 flake 形态；head 侧 aggregator 10/10 OK。
- **R2（run `47599162167`，终判）**：base job `145923140507`（2m19s）与 head job `145923140222`（2m55s）均 `completed success`；artifact：base `15966082690`、head `15966258745`。本 lane 下载两侧 `gotest.json` 后**独立复算**（非仅信 workflow summary）：

| 侧 | ref | 包表 | 包 PASS/FAIL | 用例 pass | 用例 fail | skip | 用例总名数 |
|---|---|---|---|---|---|---|---|
| base（main） | `3d0fe1a` | 51 | 47 / 0 | 1834 | **0** | 4 | 1838 |
| head（候选） | `59ea592` | 51 | 47 / 0 | 1834 | **0** | 4 | 1838 |

- 逐名对称差（独立复算）：包集合、`packages.txt` 两侧逐行一致（51）；包 PASS 集合对称差 **0**、包 FAIL 集合 base=∅/head=∅ 对称差 0；用例 pass 集合对称差 0（pass 差为空——候选新增用例全为 python aggregator 单测、非 Go）；用例 fail 集合 base=∅/head=∅ 对称差 **0**；skip 集合对称差 0。满足「失败集逐名对称差须为 0」才合入的纪律。R2 另含 head 侧 aggregator python 单测 10/10 OK。

## 7. 未执行（硬约束遵守）

- **只合入、不部署**：未拉镜像、未本地构建 Docker 镜像、未重建任何容器、未重启 codeg、未动 codeg 容器、未碰启用门与供给池。部署由看守在合入后另行执行（步骤见修复报告「合并后部署步骤」）。
- 仅写 bridge 仓；报告与提交不含任何密钥值。
- 遗留（不在本刀范围，修复报告已明记）：`deploy/probe/workspace-mcp-probe.py` 仍引用 `workspace_bash/workspace_sync`，探针需另行退役更新。

## 8. 合入动作与交付回读

- 合入前回读：`git ls-remote <显式远端> refs/heads/main` = `3d0fe1a23d1ef3736aa29065d1e86b70bf554200`（与 Gate0 一致，无漂移）；`git merge-base --is-ancestor 3d0fe1a <candidate>` = YES（FF 可行）。
- 推送：`git push origin HEAD:refs/heads/main` → `3d0fe1a..46fc105 HEAD -> main`，rc=0，纯快进（FF），无 merge commit，未 force-push；原 fix 分支 `397ece7` 未改写，rebase 只发生在新 merge 分支。
- 推后回读：`ls-remote refs/heads/main` = `46fc10526f8df460b376a64b31e8c40caf5d5b44`（rc=0）；`merge/mcp-broker-sock-20261206` 同为 `46fc105`；源分支 `fix/mcp-broker-sock-20261206` 仍 `397ece7`；门禁分支 `gate/mcp-broker-gate-20261206` 仍 `e43fec8`（分支-only，未进 main）。
- 本节所在提交为 FF 点之后的 docs-only 正文提交（其 SHA 由紧随的 closeout 提交记录，文件内不自引用）；届时 main 头以推送后 `ls-remote` 回读为准。推 main 连带触发仓库既有 `docker.yml`（build+push GHCR 镜像）属构建而非部署，本 lane 未使用其产物、未本地打包镜像。

| 项 | 值 |
|---|---|
| 合入前 main 头 | `3d0fe1a23d1ef3736aa29065d1e86b70bf554200` |
| fix 头（合入源，未改写） | `397ece70c348b2d577293686db903f93c3c5d46e` |
| 候选（rebased 代码）头 | `59ea5926ba407bde87e703f5f497a71b8804f5c5`（树 `b9890a4d6134acc8c5f32c03f9ddbee31208a10a`） |
| 合入方式 | FF `3d0fe1a..46fc105`（候选 `59ea592` + 本报告 v1 提交 `46fc105` 推 `refs/heads/main`），无 merge commit、未 force-push |
| 合入后 main 头（FF 点回读） | `46fc10526f8df460b376a64b31e8c40caf5d5b44`（`ls-remote` rc=0）；其代码树与门禁 head 树 `b9890a4d…` 的差仅本报告文件（docs），代码一致 |
| 双侧对账结论 | Actions R2（run 47599162167）：51 包，47 PASS 包 / 0 FAIL 包 / 4 无测；1834 pass / 0 fail / 4 skip（总 1838），双侧逐名对称差 **0** |
| aggregator 单测 | 候选树本地 10/10 OK；Actions head 侧 10/10 OK |
| 冲突处理 | 无冲突（merge-tree rc=0，rebase 3/3 干净重放，无手工改写） |
| 实际后端与 hostname | executor/remote（pi-remote），hostname=`bfc9cc765b0e` |
| 报告提交链 | FF 点 `46fc105`（报告 v1 入 main）→ seg3 正文 `f24f6a9`（docs-only，推 main 后回读一致）→ 本收尾节所在提交紧随其后的 docs-only 提交（其 SHA 以推送后 `ls-remote` 回读为准，文件内不自引用） |
| 最终 main 头 | 以本收尾节推送后的 `ls-remote` 回读为准（FF 点 `46fc105…`、正文点 `f24f6a9…` 见上；部署状态仍为未部署） |

MCP-BROKER-MERGE-DONE
