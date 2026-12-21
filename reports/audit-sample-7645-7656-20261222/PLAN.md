# PLAN / 债务 — audit-sample-7645-7656-20261222

1. **7645 分支状态漂移**：原 lane 分支 `fix/owner-entrypoint-race-a-20261221` 远端已不存在；`6217a43` 经外部 merge 进入 `beta` `77e0890`。控制面应补记合并者/时间/删除分支动作；若要求保留样本原分支，应恢复远端 ref 或调整 done 收据口径。
2. **7651 `scripts/migrate.py:389` 双逗号语法错误未清**：7656 报告已退回，但本次 newapi 403 无法确认 beta 是否仍携带该文件；需修复、补 Python `py_compile`/入口执行门禁并复审。若 beta 仍为 `be666b5`，属生产迁移入口阻断。
3. **7650 gap93 / 7652 colab-promote-check 复核权限**：默认 lane shell 对 newapi/colab broker 均 403，本地无目标对象；需控制面授予只读能力或提供可信只读镜像后重做 `ls-remote` head/unique/marker/diff/smoke 复核。当前保持 UNKNOWN，不得转 PASS。
4. **7625 真二进制三态冒烟夹具入库**：将 `/tmp/term4_smoke_test.go` + overlay 索引纳入仓库 `scripts/acceptance/...` 或测试目录，避免会话迁移/临时清理后无法独立重放；后续审计应能直接执行该真实二进制冒烟。
5. **7645/7646 Docker 真部署验证**：当前审计主机无 `docker` CLI，`docker compose up`、健康检查、真实容器挂载与 canary/背压均为 UNKNOWN；部署 lane 需在具备 Docker daemon 的主机验证 compose/systemd/legacy 三条入口形态。
6. **整树门与 Go 缓存持久化**：本次 `go build ./...` 因代理下载 `a2a-go`/gRPC 依赖停滞未完成；建议持久化完整 Go module cache 或提供离线 mirror，并把整树 build/vet/逐包日志纳入可复核产物。
7. **两套 owner 路线并存取舍**：7645 独立 `reconciler-owner` 服务与 7646 dash 内嵌 owner 若同时部署，虽然后者会与独立 CLI 共用 leader 锁避免双写，但会有一路 idle follower；keeper 部署时需明确选一路并在控制面文档写明。
8. **7645 外部 deploy 脚本刷新**：若控制面 `deploy-bridge-with-acpbin.py` 维护独立容器清单，需同步仓库 compose/deploy-chain 的 `reconciler-owner` 默认服务与开关，避免部署形态漂移。
9. **远端 main 漂移记录**：审计期间 `main` 从 `6e16c99` 前移到 `2fc3e39`；建议控制面记录推进来源并让样本基线/审计分支基线自动快照。
10. **跨仓审计证据边界**：本地 `.bridge-preserve`/manifest 只能作为线索；任何跨仓 head/marker/diff/smoke 结论必须有远端或独立仓库对象证明，否则保持 UNKNOWN。
