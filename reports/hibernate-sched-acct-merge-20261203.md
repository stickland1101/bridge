# HIB-SCHED-ACCT Lane1 合并报告

## 1. Gate0 与落点

- 远端：`https://github.com/stickland1101/bridge.git`。
- 本次报告使用 `/work/lane1-report` 的独占 `tree:0` clone；凭据仅通过 `/work/credstage/.git-credentials` 提供，未写入报告或 Git。
- Gate0 基线：`origin/main=b720f3fe369f23924a46f76762fcd8242d363b54`。
- 功能分支：`feat/hibernate-sched-acct-20261202=4ddd2253c2ea49c78da398341ad94b8497174a01`。
- L5R6 复测报告已确认 `PASS`，marker 为 `ROOTFIX-L5R6-RETEST-DONE`。
- Go：`go1.27.4 linux/amd64`。
- 合并提交：`d1a9f253356703ef642a00a768c0627c838403ae`。
- 合并提交双父：`b720f3fe369f23924a46f76762fcd8242d363b54` 与 `4ddd2253c2ea49c78da398341ad94b8497174a01`。
- 最终部署头：`63e1154e29d75f64e2950f4f4c2bef70bfd5436d`，为 Lane1 合并提交之上叠加 H2 合并 `a3fc9dd67ba12a08bb19f6d375c35825e71005d5` 及部署报告提交。

## 2. 合并与冲突解决

合入前执行 `git merge-tree --write-tree`。预检临时树为 `296b35cf003c7ceb7ee8eaffde11a724c262d9c3`，自动合并了 `cmd/bridge/sched.go` 和 `internal/sched/decide.go`，唯一内容冲突为 `internal/sched/policy.go`。

冲突按两边调度策略变更同时保留解决：保留 main 的 `Kaggle`、`ModelScope`、`Floor`、`FloorPolicy`、`IncludesLeasedPools` 和 `LeasedRuntime`；保留功能分支的 `Plateau` 字段、Plateau 归一化和 `PlateauPolicy()` 访问器。三个 leased-runtime 段继续共用 main 的 `normalizeLeasedPolicy`，Plateau 在其后独立归一化。冲突文件完成格式化并通过 `git diff --check`。

## 3. 测试证据

- 合并树 Go 包数：51（当前仓库 `go list ./...` 口径）。
- 全量：`go test -count=1 ./...`，51 个包全部 PASS，退出码 0。
- 定向：`go test -count=1 ./internal/sched ./cmd/bridge ./internal/dash`，全部 PASS，退出码 0。
- 基线失败集与 Gate0 失败集测试名集合一致；比较结果为集合差异 0。两份记录中的耗时不同，但没有新增或消失的失败测试。
- 推送前复查 `origin/main` 未漂移，仍为 `b720f3f...`；随后合并提交推送到 `main`，并以 `git ls-remote` 自证。

## 4. GHCR 与部署

部署由监督面接续完成。Lane1 所在租约没有 Docker daemon 访问，未执行本地 Docker build，也未使用 `compose.relay.yml`。

- 部署头：`63e1154e29d75f64e2950f4f4c2bef70bfd5436d`。
- GHCR 镜像：`ghcr.io/stickland1101/bridge-control:63e1154`、`bridge-relay:63e1154`、`bridge-executor:63e1154`；三个 manifest 均存在并已 pull。
- 控制面：8 个 control 容器及 relay 均为 `63e1154` 且 `healthy`。
- relay 按独立容器部署，使用 host network、`--user 1000:1000`、`HOME=/home/bridge`、配置只读、state 可写、restart unless-stopped、init；未使用 `compose.relay.yml`。

## 5. 运行验证

- dash：`8765=401`，为鉴权响应，确认服务在线而非裸 `503`。
- codeg：`3080=200`。
- executor：`/v1/health` 含 `session_suspend_ttl_s=7200` 和 `suspended_mem_mb`。
- scheduler admission ledger 已上线；`sched status` 显示 admission enabled、`plateau_adapters`、tokens `2.00/2`、gate `184MB`。
- `sched why` 含 H2 `cost[shadow-off]` 影子行。
- acp-remote：版本 `0.1.24`；tarball SHA-256 为 `0a1096e975e91eb223f0e661e05c8b4a5b95c2606bfb924f18b82128f8691634`。
- 5 个 live spec 已渲染并包含 SHA、版本和 `GOMEMLIMIT=64MiB`；缓存和 PATH 已安装。

## 6. 清理

监督面接续清理并复核：

- 已删除 `bridge-control:44ae92a` 旧镜像。
- 已删除 acp-binaries `0.1.22` 缓存，保留 `0.1.23`。
- 已清理 `bridge.bak-a94f853` 回滚残留卷。
- 清理后的磁盘空间已由监督面复核并记录。

## 7. 结论

Lane1 合并、测试、GHCR 构建、监督面部署接续和运行验证完成。报告提交后以 `git ls-remote origin refs/heads/main` 自证远端落点。

HIB-SCHED-ACCT-MERGE-DONE
