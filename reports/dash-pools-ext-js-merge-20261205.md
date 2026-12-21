# DASH-D1 JS 修复合入报告

- 任务：bridge dash D1 JS 修复合入 main；本刀不处理移动端修复。
- 显式远端：`https://github.com/stickland1101/bridge.git`。
- 独占取仓：`tree:0 + sparse`；工作目录见本地 lane，未使用租约目录推断远端。

## Seg0 骨架

- Gate0：凭据安装、权限 `600`、`credential.helper=store`、显式 `ls-remote HEAD` 均通过。
- Gate0 远端 HEAD：`24731042e1abe8365f58bc2fed6b527b94860ac3`。
- 被验修复分支：`fix/dash-pools-ext-js-20261205`；原验收记录头 `ad51251f`，本次远端回读头为 `bb385aa97b615e801aad1d8b64b48ee22c1b31a5`。
- 验收报告：`verify/dash-pools-ext-js-fix-20261205` @ `c81787b07308d578a56bcd3b93b6c696b33f5f8f`。
- 验收报告 marker：`DASH-D1-VERIFY-DONE`；报告 VERDICT：PASS。
- 本检查点：`merge/dash-pools-ext-js-20261205` 基于 main @ `24731042`。
- 后续段：修复分支 rebase、双侧 `go test ./...` 失败集对账、`--no-ff` 合入、push 回读、Actions GHCR 镜像、390px 三池页冒烟、删旧镜像。
- 当前状态：合入已完成，GHCR Actions 已成功；部署/认证冒烟受当前租约能力阻塞，未本地打包 Docker。

## Seg1：rebase 检查点核验

- 显式远端回读：`main=24731042e1abe8365f58bc2fed6b527b94860ac3`，`merge/dash-pools-ext-js-20261205=7e7fed293a01017cac4efcde02093b2c6497341a`，`fix/dash-pools-ext-js-20261205=bb385aa97b615e801aad1d8b64b48ee22c1b31a5`。
- 远端检查点 `7e7fed2` 的代码树相对 main 无差异，只有本报告骨架；报告中记录的 `6a91206196a6d1a4d6289ec08cf19c4adbc11951` 无法从显式远端取得（GitHub `not our ref`）。
- 未重做 rebase。实际远端 fix 头 `bb385aa` 已以 main 为 merge-base，包含 17 个 D1 提交；按监督续跑指令将该既有修复树接入 merge 检查点。
- 新 merge 检查点：`bcd225b8041ac987f1166b5ef6b07694e270b603`，已推送并回读。

## Seg2：双侧全量对账

- 工作仓：独占 `tree:0 + sparse`，materialize `go.mod`、`go.sum`、`cmd/**`、`internal/**`、`test/**`、`reports/**`、`deploy/**`、`scripts/**`；两侧 `deploy` 各 80 文件。
- 命令：`GOTOOLCHAIN=local /work/bridge-d1-rerun-20261205/tools/go/bin/go test ./... -count=1`，两侧均用 `setsid nohup` detached，日志为 `/tmp/bridge-d1-main-test.out` 和 `/tmp/bridge-d1-fix-test.out`，独立 exit 文件均为 `TEST_RC=0`。
- `main@24731042`：47 个 `ok` 包，失败集为空。
- `fix@bb385aa`：47 个 `ok` 包，失败集为空。
- 失败集对称差：0。`? [no test files]` 四个 test/a2a 辅助包为正常输出，不计失败。
- 首次共同 setup 失败（sparse 初始遗漏根 `go.mod`/`go.sum`）已修正后重跑；不计入业务失败集。
- `floor.include_leased_pools` 未修改，启用门保持关闭。

## Seg3：合入与发布

- 合入前远端 main 再核对仍为 `24731042e1abe8365f58bc2fed6b527b94860ac3`，未前移。
- `merge/dash-pools-ext-js-20261205` 以 `--no-ff` 合入 main，合入头：`191f6224c75b17c5ddbed95be440532f9082faa7`。
- main 已推送并回读为 `191f6224c75b17c5ddbed95be440532f9082faa7`。
- GHCR workflow：`Docker images` run `47510683917`，head `191f6224c75b17c5ddbed95be440532f9082faa7`；relay、control、executor jobs 均 `completed success`（control/executor 于 10:45:05/06Z 完成）。镜像短 revision 预期为 `191f622`，未在本租约本地打包。

## Seg4：部署阻塞与冒烟状态

- 本租约没有可用 Docker CLI/daemon：`docker` 命令解析到 `/usr/bin/docker` 但文件不存在，Docker socket 也不可用；systemd bus 同样不可用。
- 受此限制，无法在本租约执行 `docker pull`、更新 `bridge-dash`、读取当前/旧容器 image ID、删除旧镜像或构建缓存；严格遵守未本地打包 Docker。
- `https://bridge-dash.uglycat.cc/`、`/api/pools`、`/api/three-pool`、`/healthz` 均返回 HTTP 401 Basic realm=bridge dash；无部署宿主凭据时不能安全取得页面数据或运行认证后的 390px 浏览器冒烟。
- GHCR registry manifest/API 在本租约返回 401/403，无法独立记录 digest；Actions 三 job 已成功是镜像发布完成证据。
- 因部署宿主与认证冒烟不可达，本报告状态为 `PARTIAL`，不伪造容器 revision、旧镜像清理或冒烟 PASS。

DASH-POOLS-EXT-JS-MERGE-PARTIAL
