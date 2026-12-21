# dash-nodata 合入收尾报告（merge closeout）20261206

- 任务：bridge dash「暂无数据」显示修复合入刀收尾（conv 3959 后续；只补报告与复核，未重复合入代码）。
- 显式远端：`https://github.com/stickland1101/bridge.git`（未从租约文件推断）。
- 实际后端：pi-remote（executor 租约），hostname `544bb8063315`；本地 clone `/tmp/bridge`，控制面未参与构建。
- 环境：Go `go1.27.4 linux/amd64`（租约内 `/tmp/goroot-dash`，tarball sha256 校验 `7226736c…24840`），`GOPATH=/tmp/gopath`、`GOCACHE=/tmp/gocache`、`GOFLAGS=-mod=mod`，node v22.23.4。

## 1. 裁决

DASH-NODATA-MERGE-DONE

## 2. 双侧对账（go test ./...，本租约环境实测）

- 基线侧：worktree `/tmp/dash-base` @ `0dc5f5545809d0aef235636050867ab525a9fcb9`，日志 `/tmp/test-base.log`。
- 合入侧：worktree `/tmp/dash-merge` @ `950cbc255e61ec59c1ed4ff322ae1d834eec7ce6`，日志 `/tmp/test-merge.log`。
- 双侧 rc：`BASE_RC=0`、`MERGE_RC=0`；双侧 `ok` 包数均为 47；`internal/dash` 双侧均 ok（6.584s / 7.443s），`internal/server` 双侧复跑亦均 ok。
- 失败集（`grep '^--- FAIL'` 去时长排序去重）原文：base FAIL 集为空（0 行）；merge FAIL 集为空（0 行）。
- 对称差原文：`comm -3 fails-base fails-merge` 输出为空，`symdiff_lines=0`。
- flake 定性：本轮双侧全量一次即全绿、对称差 0；此前同环境的全量首跑曾出现 `internal/server` 进程树清理测试（`TestDestroyKillsEscapedProcess` 10s 超时等）时序抖动，隔离复跑 3 次双侧均 rc=0、包级复跑双侧均 rc=0——定性为全量负载下的时序 flake，且该合入变更面不含 `internal/server`（见第 3 节），与本次 dash 修复无关。

## 续跑基线确认（conv3963 续跑）

- Gate0 重证：凭据自 `/work/credstage/.git-credentials` 复制至 `~/.config/git/credentials`（0600），`git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main` rc=0，头 `074bf148f65ba4ef948807cca1d8f22d3f5e3a60`（= 报告 s1/s2 两提交之上，无漂移，FF 续写）。
- 实际后端：pi-remote（executor 租约），hostname `544bb8063315`；未使用租约残留 checkout，clone 自显式远端。

## 3. 变更面（合入提交 950cbc2）

- `git diff --name-only 0dc5f55..950cbc2`（变更文件清单，完整 5 个，无其他）：`internal/dash/page.go`、`internal/dash/three_pool.go`、`internal/dash/three_pool_nodata_fix_test.go`（新增）、`internal/dash/three_pool_sessions.go`、`reports/dash-nodata-fields-fix-20261206.md`（候选报告）。
- `git show 950cbc2 --stat`：同上 5 文件，`5 files changed, 705 insertions(+), 18 deletions(-)`；双亲 `%P` = `0dc5f5545809d0aef235636050867ab525a9fcb9 0f87eeec0e4cee3a2cbfe382529dadfa935bf9ad`（祖先复核 `merge-base --is-ancestor` 双侧 rc=0）。
- 与第 2 节呼应：变更面**不含 `internal/server`**、不含任何配置/门控/probe 文件，故第 2 节 `internal/server` 时序 flake 与本合入无关。
- dash 修复落点逐文件：`page.go`（字段名对齐 `effective_start_p95_s`/`interruption_loss_min`、`percentValue` 百分比、`leaseTier`/`leaseCompare` 活租约优先、空态文案）、`three_pool.go`（`metricFor` 合并 events+params MedianRUL、`sortLeasesLiveFirst`、observed 空池 `近24h无会话`）、`three_pool_sessions.go`（EffectiveMinutes 口径注释）、`three_pool_nodata_fix_test.go`（7 个契约/回归测试，双侧 ok）。

## 4. 门控与未触碰面

- 启用门 `floor.include_leased_pools` 未动：`git diff --name-only 0dc5f55..950cbc2` 仅 5 文件（见第 3 节），不含任何 policy/gate 配置，门状态保持「未翻牌」。
- probe spec 未动：diff 不含任何 probe/spec/deploy 配置文件；本刀未改任何代码与配置（报告文件为唯一变更）。
- 无密钥/token/nonce 明文入报告：凭据仅经 `~/.config/git/credentials`（0600）+ git credential helper 或环境注入，报告与日志不含任何 secret 明文。
- 部署状态：GHCR 车待监督执行，deployed 仍 0dc5f55；本刀只核状态未部署、未本地打包。GHCR 登记：`bridge-control:950cbc2` digest `sha256:91d7a9fa317147fa705118baa136113720e101c29a9ade0f0a06c4680a1437f8`、`bridge-relay:950cbc2` digest `sha256:cbeb3385a48d54262c158780e9e4bc2a650dd71ebeee6cdf401af03eab6d7b19`（均 HTTP 200，OCI index）；Actions `docker.yml` 对 950cbc2 的 run 47654277856 为 completed/success（2026-12-06T13:19:17Z）。

## 5. 结论

- 裁决：DASH-NODATA-MERGE-DONE。代码合入 950cbc2 已在 main（双亲 0dc5f55+0f87eee），本刀只补报告与复核，未重复合入、未改代码配置、未部署、未本地打包。
- 双侧对账：基线 0dc5f55 vs 合入树 950cbc2 全量 `go test ./...` 双侧 rc=0、各 47 包 ok、失败集双空，对称差 `symdiff_lines=0`（第 2 节原文）。
- 后续（监督执行 GHCR 车）：拉 main 镜像（bridge-control/bridge-relay:950cbc2，digest 见第 4 节）→ 部署 → 冒烟 → 删旧 0dc5f55。与 `fix/dash-metrics-producers-20261206`（@870c096）的 page.go 小重叠另刀处理，不在本刀范围。
